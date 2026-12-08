package deployment_test

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/deployment"
	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	"github.com/Nickpap21/toft/backend/internal/gitstore"
	"github.com/Nickpap21/toft/backend/internal/testenv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectRepository serves a project's own repository (D-77) holding files
// on main, as code.Service does, and returns its id and source.
func projectRepository(t *testing.T, files map[string]string) (string, *repoSource) {
	t.Helper()
	if _, err := gitstore.CheckVersion(context.Background()); err != nil {
		testenv.Skip(t, "needs git %d.%d or newer: %v", gitstore.MinVersion[0], gitstore.MinVersion[1], err)
	}
	root := t.TempDir()
	const id = "0b6f9c4e-2a51-4f0e-9d6e-6f0c2a7b9d11"
	bare, _ := gitstore.RepoPath(root, id)
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@example.com", "GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=ada@example.com"}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(bare), 0o755))
	git(root, "init", "-q", "--bare", "-b", "main", bare)
	w := t.TempDir()
	git(w, "init", "-q", "-b", "main")
	for name, body := range files {
		require.NoError(t, os.WriteFile(filepath.Join(w, name), []byte(body), 0o644))
	}
	git(w, "add", ".")
	git(w, "commit", "-qm", "The stack")
	git(w, "push", "-q", bare, "main")

	sockDir, err := os.MkdirTemp("", "td")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "g.sock")
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	srv := &http.Server{Handler: gitstore.NewExecutor(root).Handler()}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return id, &repoSource{c: gitstore.NewClient(sock)}
}

// A compose stack from the project's own repository is checked at deploy
// as cloned, by the enforcing rules: the save-time and pre-deploy checks
// see no file for it (no compose_repo_url), so this is the check that
// refuses a host mount of / or a fetched include, and compose never runs.
func TestComposeFromTheProjectsRepositoryEnforced(t *testing.T) {
	for name, c := range map[string]struct {
		file, refusal string
	}{
		"bind mount of /": {"services:\n  a:\n    image: nginx\n    mem_limit: 64m\n    volumes:\n      - /:/host\n", "services.a.volumes[0]: bind-mounting host path / is not allowed"},
		"fetched include": {"include:\n  - https://example.com/compose.yml\nservices:\n  a:\n    image: nginx\n    mem_limit: 64m\n", "include/extends: https://example.com/compose.yml is outside the project"},
		"clean (deploys)": {"services:\n  a:\n    image: nginx\n    mem_limit: 64m\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			id, src := projectRepository(t, map[string]string{"docker-compose.yml": c.file})
			repo := &mockRepo{createdID: "dep-own"}
			orch := &composeTrackingOrchestrator{}
			svc := newTestService(repo, &mockFactory{orch: orch}, &mockStatusUpdater{})
			svc.WithRepositories(src)
			svc.WithPolicyChecker(deploypolicy.NewService(noExceptions{}, deploypolicy.ModeEnforce, nil))

			_, err := svc.Trigger(context.Background(), deployment.TriggerInput{
				ServiceID: "svc-1", ProjectID: "p1", ServiceName: "stack", EnvironmentName: "production",
				SourceType: "docker-compose", RepositoryID: id, GitBranch: "main",
			})
			require.NoError(t, err)
			if c.refusal == "" {
				waitForStatus(t, repo, deployment.StatusRunning, 10*time.Second)
				orch.mu.Lock()
				assert.True(t, orch.composeRan)
				orch.mu.Unlock()
				return
			}
			waitForStatus(t, repo, deployment.StatusFailed, 10*time.Second)
			orch.mu.Lock()
			assert.False(t, orch.composeRan, "compose never runs")
			orch.mu.Unlock()
			repo.mu.Lock()
			defer repo.mu.Unlock()
			require.NotEmpty(t, repo.errMsgs)
			assert.Contains(t, repo.errMsgs[len(repo.errMsgs)-1], "the deploy policy does not allow this: "+c.refusal)
		})
	}
}
