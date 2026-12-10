package deployment_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/Nickpap21/toft/backend/internal/dbtx"
	"github.com/Nickpap21/toft/backend/internal/deployment"
	domainPkg "github.com/Nickpap21/toft/backend/internal/domain"
	envPkg "github.com/Nickpap21/toft/backend/internal/environment"
	"github.com/Nickpap21/toft/backend/internal/envvar"
	orgPkg "github.com/Nickpap21/toft/backend/internal/org"
	"github.com/Nickpap21/toft/backend/internal/rollout"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/Nickpap21/toft/backend/internal/testdb"
	"github.com/Nickpap21/toft/backend/pkg/crypto"
)

// routedRollout records what each deploy was told to route.
type routedRollout struct {
	mockOrchestrator
	routed chan deployment.Routing
}

func (o *routedRollout) Rollout(ctx context.Context, spec rollout.Spec, routing deployment.Routing, hooks rollout.Hooks) rollout.Result {
	o.routed <- routing
	return o.mockOrchestrator.Rollout(ctx, spec, routing, hooks)
}

// domainsWithAMoment is the domains' repository with a moment in it:
// meanwhile runs once, just before a service's domains are first read.
type domainsWithAMoment struct {
	domainPkg.Repository
	once      sync.Once
	meanwhile func()
}

func (r *domainsWithAMoment) ListByService(ctx context.Context, serviceID string) ([]domainPkg.Domain, error) {
	r.once.Do(r.meanwhile)
	return r.Repository.ListByService(ctx, serviceID)
}

// A deploy routes a service's names behind the access control of the same
// moment. An address added with its login in one transaction, while a
// deploy is between reading the service and reading its domains, is either
// not routed by that deploy or routed behind the login: never the new name
// with the access control from before it. The next deploy routes both.
func TestADeployNeverRoutesANewNameWithTheOldAccessControl(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.New(t)
	ctx := context.Background()
	keys := crypto.NewKeys("test-encryption-key", "")
	var orgID, userID, id string
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO organizations (name) VALUES ('Founders') RETURNING id::text`).Scan(&orgID))
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO users (email, name, password_hash) VALUES ('dev@toft.test', 'Dev', 'x') RETURNING id::text`).Scan(&userID))
	require.NoError(t, db.QueryRow(ctx, `WITH p AS (INSERT INTO projects (org_id, user_id, name) VALUES ($1, $2, 'shop') RETURNING id),
		e AS (INSERT INTO environments (project_id, name) SELECT id, 'production' FROM p RETURNING id)
		INSERT INTO services (environment_id, name, type, source_type, docker_image, port)
		SELECT id, 'logs', 'web', 'docker-image', 'ghcr.io/acme/logs:1', 3100 FROM e RETURNING id::text`, orgID, userID).Scan(&id))

	const name = "logs-production-shop.203-0-113-10.sslip.io"
	runner := dbtx.NewRunner(db)
	vars := envvar.NewService(envvar.NewPostgresRepository(db, keys), zap.NewNop())
	mgr := service.NewServiceManager(service.NewPostgresRepository(db, keys), zap.NewNop())
	mgr.WithVariables(vars)
	mgr.WithTransactor(runner)
	// What AddTemporary saves with protection login: the login and the
	// name, together.
	var login domainPkg.Login
	domains := &domainsWithAMoment{Repository: domainPkg.NewPostgresRepository(db)}
	domains.meanwhile = func() {
		assert.NoError(t, runner.InTx(context.Background(), func(ctx context.Context) error {
			var err error
			if login, err = mgr.SetGeneratedLogin(ctx, id); err != nil {
				return err
			}
			_, err = domains.Repository.Create(ctx, id, "", domainPkg.CreateInput{Hostname: name, TLSEnabled: true}, nil)
			return err
		}))
	}

	orch := &routedRollout{routed: make(chan deployment.Routing, 2)}
	deploys := deployment.NewService(deployment.NewPostgresRepository(db), &mockFactory{orch: orch}, &mockStatusUpdater{}, zap.NewNop())
	deploys.WithHashKey([]byte("k"))
	t.Cleanup(func() {
		require.Eventually(t, func() bool { return deploys.InFlightCount() == 0 }, 10*time.Second, 10*time.Millisecond)
	})
	deploys.WithDeployUseCase(mgr, nil, domainPkg.NewService(domains, nil, zap.NewNop()), vars, vars,
		envPkg.NewService(envPkg.NewPostgresRepository(db)), &audited{})
	deploys.WithRoutingSnapshot(deployment.NewRoutingSnapshot(runner, mgr))

	r := gin.New()
	g := r.Group("/api/v1")
	g.Use(func(c *gin.Context) {
		c.Set("orgID", orgID)
		c.Set("userID", userID)
		c.Set("memberRole", orgPkg.RoleOwner)
		c.Next()
	})
	deployment.NewHandler(deploys, mgr, zap.NewNop()).RegisterRoutes(g)
	deploy := func() deployment.Routing {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/services/"+id+"/deployments?force=true", strings.NewReader(`{}`)))
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		select {
		case routing := <-orch.routed:
			require.Eventually(t, func() bool { return deploys.InFlightCount() == 0 }, 10*time.Second, 10*time.Millisecond)
			return routing
		case <-time.After(10 * time.Second):
			t.Fatal("the deploy never reached its rollout")
			return deployment.Routing{}
		}
	}

	first := deploy()
	require.NotEmpty(t, login.Password, "the address was added during the deploy")
	if len(first.Domains) > 0 {
		assert.Equal(t, login.Password, first.Access.BasicAuthPassword, "the new name is routed, so behind its login")
	}
	assert.Empty(t, first.Domains, "the deploy read the moment before the address")
	assert.Empty(t, first.Access.BasicAuthUser)

	second := deploy()
	assert.Equal(t, []string{name}, second.Domains)
	assert.Equal(t, "toft", second.Access.BasicAuthUser)
	assert.Equal(t, login.Password, second.Access.BasicAuthPassword)
}

type noMoment struct{}

func (noMoment) InSnapshot(context.Context, func(context.Context) error) error {
	return assert.AnError
}

// When the moment can't be read the domains aren't read outside it: the
// deploy routes no name, behind the access control its service row had.
func TestRoutingThatCannotBeReadRoutesNoName(t *testing.T) {
	read := false
	access := deployment.NewRoutingSnapshot(noMoment{}, nil).Read(context.Background(),
		&service.Service{ID: "s1", BasicAuthUser: "toft"}, zap.NewNop(), func(context.Context) { read = true })
	assert.False(t, read)
	assert.Equal(t, "toft", access.BasicAuthUser)
}

type thisMoment struct{}

func (thisMoment) InSnapshot(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

type accessNow service.AccessControl

func (a accessNow) AccessControl(context.Context, string) (service.AccessControl, error) {
	return service.AccessControl(a), nil
}

// What a deploy records as deployed is what it routed: the access control
// of the moment it read goes onto its service row, which its settings'
// fingerprint is taken from (a row read before a login was added would
// otherwise say the settings changed since).
func TestTheRoutedAccessControlIsTheRecordedOne(t *testing.T) {
	row := &service.Service{ID: "s1"}
	now := accessNow{BasicAuthUser: "toft", BasicAuthPassword: "pw", IPAllowlist: []string{"198.51.100.7/32"}}
	access := deployment.NewRoutingSnapshot(thisMoment{}, now).Read(context.Background(), row, zap.NewNop(), func(context.Context) {})
	assert.Equal(t, "toft", access.BasicAuthUser)
	assert.Equal(t, row.ToAccessControl(), access)
}
