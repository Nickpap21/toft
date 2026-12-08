package deployment

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/Nickpap21/toft/backend/internal/composespec"
	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	domainPkg "github.com/Nickpap21/toft/backend/internal/domain"
	"github.com/Nickpap21/toft/backend/internal/gitstore"
	orgPkg "github.com/Nickpap21/toft/backend/internal/org"
	serverPkg "github.com/Nickpap21/toft/backend/internal/server"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/Nickpap21/toft/backend/internal/testenv"
)

// repoStack is a compose stack whose file is in url's repository, on
// server ("" = the control-plane server).
type repoStack struct {
	guestService
	url, server string
}

func (r repoStack) Get(_ context.Context, id string) (*service.Service, error) {
	return &service.Service{ID: id, Name: "infra", ServerID: r.server, SourceType: service.SourceTypeDockerCompose, ComposeRepoURL: r.url, GitBranch: "main"}, nil
}

// brokenVars can't read a service's env vars.
type brokenVars struct{}

func (brokenVars) ListAllForDeployment(context.Context, string) ([]string, error) {
	return nil, errors.New("decrypt: cipher: message authentication failed")
}

// ownRepo reads the project's repositories through the executor's socket
// and fails a test that reports a commit status.
type ownRepo struct {
	t *testing.T
	c *gitstore.Client
}

func (r ownRepo) Archive(ctx context.Context, _, repositoryID, ref string) (*gitstore.Archive, error) {
	return r.c.Archive(ctx, repositoryID, ref)
}

func (r ownRepo) ReportDeploy(context.Context, string, string, string, string, string, string, string, bool) {
	r.t.Error("Check now reported a commit status")
}

func (r ownRepo) FailDeployChecks(context.Context, []string, string) {
	r.t.Error("Check now failed a commit's checks")
}

// ownStack is a compose stack built from the project's repository id.
type ownStack struct {
	guestService
	id string
}

func (o ownStack) Get(_ context.Context, id string) (*service.Service, error) {
	return &service.Service{ID: id, Name: "infra", ProjectID: "p1", SourceType: service.SourceTypeDockerCompose, RepositoryID: o.id, GitBranch: "main"}, nil
}

// someVars are a service's env vars.
type someVars []string

func (v someVars) ListAllForDeployment(context.Context, string) ([]string, error) { return v, nil }

// noServers fails a test that reaches a server's Docker.
type noServers struct{ t *testing.T }

func (f noServers) ForServer(*serverPkg.Server) (Orchestrator, func(), error) {
	f.t.Error("Check now reached a server")
	return nil, nil, errors.New("no servers here")
}

func (f noServers) ForDeploy(context.Context, *serverPkg.Server, Builds) (Orchestrator, func(), error) {
	f.t.Error("Check now reached a server")
	return nil, nil, errors.New("no servers here")
}

// checksRepo records the deploy policy's last checks.
type checksRepo struct {
	deploypolicy.Repository
	mu      sync.Mutex
	checks  map[string]*deploypolicy.LastCheck
	saveErr error
}

func (*checksRepo) GetException(context.Context, string) (*deploypolicy.Exception, error) {
	return nil, deploypolicy.ErrNotFound
}

func (*checksRepo) ListServiceKeyGrants(context.Context, string) ([]deploypolicy.KeyGrant, error) {
	return nil, nil
}

func (r *checksRepo) SaveLastCheck(_ context.Context, id, sha, by string, values []deploypolicy.PinnedValue, unreviewed []deploypolicy.UnreviewedFinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saveErr != nil {
		return r.saveErr
	}
	r.checks[id] = &deploypolicy.LastCheck{CommitSHA: sha, CheckedBy: by, Values: values, Unreviewed: unreviewed}
	return nil
}

func (r *checksRepo) last(id string) *deploypolicy.LastCheck {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checks[id]
}

// endingPolicy says when each Check now ends, and with what.
type endingPolicy struct {
	*deploypolicy.Service
	ended chan error
}

func (p endingPolicy) StartComposeCheck(id string) (deploypolicy.ComposeCheckRun, func(error), error) {
	run, done, err := p.Service.StartComposeCheck(id)
	if err != nil {
		return run, nil, err
	}
	return run, func(err error) { done(err); p.ended <- err }, nil
}

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("init", "-q", "-b", "main")
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	run("add", ".")
	run("commit", "-q", "-m", "init")
	return testenv.GitURL(t, dir)
}

// Check now fetches the repository as a deploy would and records the
// policy's check of it, by who, and writes nothing else: the Service has no
// deployments repository or orchestrator to write with.
func TestCheckCompose(t *testing.T) {
	gin.SetMode(gin.TestMode)
	url := gitRepo(t, map[string]string{"docker-compose.yml": "services:\n  a:\n    image: nginx\n    mem_limit: 64m\n    dns: [1.1.1.1]\n"})
	checks := &checksRepo{checks: map[string]*deploypolicy.LastCheck{}}
	policy := endingPolicy{deploypolicy.NewService(checks, deploypolicy.ModeEnforce, nil), make(chan error, 1)}
	stack := repoStack{url: url}

	route := func(role string, sm ServiceManagerOps) (int, map[string]any) {
		s := NewService(nil, nil, nil, zap.NewNop())
		s.WithPolicyChecker(policy)
		s.WithDeployUseCase(sm, nil, domainPkg.NewService(noDomains{}, nil, zap.NewNop()), noVars{}, nil, nil, &auditLog{})
		r := gin.New()
		g := r.Group("/api/v1")
		g.Use(func(c *gin.Context) {
			c.Set("orgID", "guest")
			c.Set("userID", "bob")
			c.Set("memberRole", role)
			c.Next()
		})
		NewHandler(s, sm, zap.NewNop()).RegisterRoutes(g)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/services/svc-1/deploy-policy/check", nil))
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return w.Code, body
	}

	code, _ := route(orgPkg.RoleViewer, stack)
	assert.Equal(t, http.StatusForbidden, code, "a viewer")
	code, body := route(orgPkg.RoleDeveloper, composeStack{})
	assert.Equal(t, http.StatusConflict, code)
	assert.Equal(t, "not_repository_stack", body["code"], "an inline compose file is checked when it is saved")

	_, done, err := policy.Service.StartComposeCheck("svc-1")
	require.NoError(t, err)
	code, body = route(orgPkg.RoleDeveloper, stack)
	assert.Equal(t, http.StatusConflict, code)
	assert.Equal(t, "check_running", body["code"], "one check per service at a time")
	done(nil)
	assert.Nil(t, checks.last("svc-1"))

	code, body = route(orgPkg.RoleDeveloper, stack)
	require.Equal(t, http.StatusAccepted, code, body)
	assert.Equal(t, deploypolicy.CheckRunning, body["data"].(map[string]any)["state"])
	require.NoError(t, waitEnded(t, policy.ended))
	last := checks.last("svc-1")
	require.NotNil(t, last)
	assert.True(t, isFullSHA(last.CommitSHA), last.CommitSHA)
	assert.Equal(t, "bob", last.CheckedBy)
	require.Len(t, last.Unreviewed, 1)
	assert.Equal(t, "services.a.dns", last.Unreviewed[0].Field)

	// A repository that can't be fetched says so, and the last check stays.
	code, _ = route(orgPkg.RoleOwner, repoStack{url: url + "-gone"})
	require.Equal(t, http.StatusAccepted, code)
	err = waitEnded(t, policy.ended)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git clone failed")
	assert.Same(t, last, checks.last("svc-1"))
}

func waitEnded(t *testing.T, ended <-chan error) error {
	t.Helper()
	select {
	case err := <-ended:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the check didn't end")
		return nil
	}
}

// A remote stack's check stages its .env in a directory of its own, removed
// after, and never reaches the server: the live stack and its .env stay as
// they are. A file the raw walk refuses (a fetched include) is reported as
// refused, with the violation, before anything else reads it.
func TestCheckCompose_RemoteStaysOffTheServer(t *testing.T) {
	url := gitRepo(t, map[string]string{"docker-compose.yml": "include:\n  - https://example.com/compose.yml\nservices:\n  a:\n    image: nginx\n"})
	live := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(live, []byte("TOKEN=live\n"), 0o600))
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)

	checks := &checksRepo{checks: map[string]*deploypolicy.LastCheck{}}
	policy := endingPolicy{deploypolicy.NewService(checks, deploypolicy.ModeEnforce, nil), make(chan error, 1)}
	s := NewService(nil, noServers{t}, nil, zap.NewNop())
	s.WithPolicyChecker(policy)
	s.WithDeployUseCase(repoStack{url: url, server: "srv-1"}, nil, domainPkg.NewService(noDomains{}, nil, zap.NewNop()), someVars{"TOKEN=checked"}, nil, nil, &auditLog{})
	who := service.DeployCaller{OrgID: "guest", UserID: "bob", Role: orgPkg.RoleDeveloper}

	_, err := s.CheckCompose(context.Background(), who, "svc-1")
	require.NoError(t, err)
	var refused *composespec.ViolationsError
	require.ErrorAs(t, waitEnded(t, policy.ended), &refused)
	require.Len(t, refused.Violations, 1)
	assert.Equal(t, composespec.RuleExternalRef, refused.Violations[0].Rule)

	// One that can't be fetched cleans up after itself too.
	s.WithDeployUseCase(repoStack{url: url + "-gone", server: "srv-1"}, nil, domainPkg.NewService(noDomains{}, nil, zap.NewNop()), someVars{"TOKEN=checked"}, nil, nil, &auditLog{})
	_, err = s.CheckCompose(context.Background(), who, "svc-1")
	require.NoError(t, err)
	require.Error(t, waitEnded(t, policy.ended))

	left, err := filepath.Glob(filepath.Join(scratch, "paas-check-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "the check's copy and its .env are removed")
	b, err := os.ReadFile(live)
	require.NoError(t, err)
	assert.Equal(t, "TOKEN=live\n", string(b))
}

// The project's own repository is read from its archive, at the branch's
// head, without a commit status.
func TestCheckCompose_TheProjectsRepository(t *testing.T) {
	if _, err := gitstore.CheckVersion(context.Background()); err != nil {
		testenv.Skip(t, "needs git %d.%d or newer: %v", gitstore.MinVersion[0], gitstore.MinVersion[1], err)
	}
	root := t.TempDir()
	const id = "0b6f9c4e-2a51-4f0e-9d6e-6f0c2a7b9d11"
	bare, _ := gitstore.RepoPath(root, id)
	require.NoError(t, os.MkdirAll(filepath.Dir(bare), 0o755))
	require.NoError(t, exec.Command("git", "init", "-q", "--bare", "-b", "main", bare).Run())
	u, err := url.Parse(gitRepo(t, map[string]string{"docker-compose.yml": "services:\n  a:\n    image: nginx\n    dns: [1.1.1.1]\n"}))
	require.NoError(t, err)
	work := u.Path
	out, err := exec.Command("git", "-C", work, "push", "-q", bare, "main").CombinedOutput()
	require.NoError(t, err, string(out))
	head, err := exec.Command("git", "-C", work, "rev-parse", "HEAD").Output()
	require.NoError(t, err)

	sockDir, err := os.MkdirTemp("", "td")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	ln, err := net.Listen("unix", filepath.Join(sockDir, "g.sock"))
	require.NoError(t, err)
	srv := &http.Server{Handler: gitstore.NewExecutor(root).Handler()}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	checks := &checksRepo{checks: map[string]*deploypolicy.LastCheck{}}
	policy := endingPolicy{deploypolicy.NewService(checks, deploypolicy.ModeEnforce, nil), make(chan error, 1)}
	s := NewService(nil, noServers{t}, nil, zap.NewNop())
	s.WithPolicyChecker(policy)
	s.WithRepositories(ownRepo{t, gitstore.NewClient(filepath.Join(sockDir, "g.sock"))})
	s.WithDeployUseCase(ownStack{id: id}, nil, domainPkg.NewService(noDomains{}, nil, zap.NewNop()), noVars{}, nil, nil, &auditLog{})
	who := service.DeployCaller{OrgID: "guest", UserID: "bob", Role: orgPkg.RoleOwner}

	_, err = s.CheckCompose(context.Background(), who, "svc-1")
	require.NoError(t, err)
	require.NoError(t, waitEnded(t, policy.ended))
	last := checks.last("svc-1")
	require.NotNil(t, last)
	assert.Equal(t, strings.TrimSpace(string(head)), last.CommitSHA)
	require.Len(t, last.Unreviewed, 1)
	assert.Equal(t, "services.a.dns", last.Unreviewed[0].Field)

	// A check that can't be recorded says so, not done.
	checks.saveErr = errors.New("conn closed")
	_, err = s.CheckCompose(context.Background(), who, "svc-1")
	require.NoError(t, err)
	err = waitEnded(t, policy.ended)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "couldn't be recorded")
	assert.NotContains(t, err.Error(), "conn closed")
	assert.Same(t, last, checks.last("svc-1"))

	// Without its variables it isn't checked at all.
	s.WithDeployUseCase(ownStack{id: id}, nil, domainPkg.NewService(noDomains{}, nil, zap.NewNop()), brokenVars{}, nil, nil, &auditLog{})
	_, err = s.CheckCompose(context.Background(), who, "svc-1")
	var r *refusal
	require.ErrorAs(t, err, &r)
	assert.Equal(t, refusedFailed, r.kind)
	assert.NotContains(t, r.msg, "cipher")
	_, done, err := policy.Service.StartComposeCheck("svc-1")
	require.NoError(t, err, "no check was started")
	done(nil)
}
