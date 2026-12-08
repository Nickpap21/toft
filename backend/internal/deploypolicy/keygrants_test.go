package deploypolicy_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dnsService(id, project, dns string) *deploypolicy.StoredService {
	return &deploypolicy.StoredService{ID: id, Name: "web", ProjectID: project, SourceType: deploypolicy.SourceCompose,
		ComposeContent: "services:\n  web:\n    image: nginx\n    mem_limit: 64m\n    dns: [" + dns + "]\n"}
}

func keyGrantService(repo *fakeRepo) *deploypolicy.Service {
	return deploypolicy.NewService(repo, deploypolicy.ModeEnforce, nil).
		WithOperatorChecker(fakeOperators{"op": true}).
		WithOwnershipChecker(fakeOwnership{"a1": "org-a", "a2": "org-a", "a3": "org-a", "b1": "org-b"}).
		WithProjectOwnership(fakeOwnership{"pa": "org-a", "pb": "org-b"}).
		WithEnvProvider(fakeEnv{"a3": {"SECRET_DNS=9.9.9.9"}}).
		WithHashKey([]byte("instance-key"))
}

// A grant allows the project the value the operator saw: every service of
// the project with that value (a preview's copy is one), and no other value
// or project.
func TestComposeKeyGrant(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = dnsService("a1", "pa", "1.1.1.1")
	repo.services["a2"] = dnsService("a2", "pa", "1.1.1.1") // the preview's copy
	repo.services["a3"] = dnsService("a3", "pa", "8.8.8.8")
	repo.services["b1"] = dnsService("b1", "pb", "1.1.1.1")
	svc := keyGrantService(repo)
	ctx := context.Background()
	svc.RecordStale(ctx) // as the panel's start does

	p, err := svc.ServicePolicy(ctx, "member", "org-a", "a1")
	require.NoError(t, err)
	require.Len(t, p.Unreviewed, 1)
	f := p.Unreviewed[0]
	assert.Equal(t, "services.web.dns", f.Field)
	assert.Equal(t, "services.*.dns", f.Key)
	assert.Equal(t, `["1.1.1.1"]`, f.Value)
	assert.Nil(t, f.Grant)

	in := deploypolicy.KeyGrantInput{ServiceID: "a1", Field: f.Field, Value: f.Value, Reason: "our resolver"}
	_, err = svc.GrantComposeKey(ctx, "member", "pa", in)
	assert.ErrorIs(t, err, deploypolicy.ErrNotOperator)
	g, err := svc.GrantComposeKey(ctx, "op", "pa", in)
	require.NoError(t, err)
	assert.Equal(t, "services.*.dns", g.Key)
	_, err = svc.GrantComposeKey(ctx, "op", "pa", in)
	assert.ErrorIs(t, err, deploypolicy.ErrKeyGrantExists)

	for id, covered := range map[string]bool{"a1": true, "a2": true, "a3": false, "b1": false} {
		org := "org-a"
		if id == "b1" {
			org = "org-b"
		}
		p, err := svc.ServicePolicy(ctx, "member", org, id)
		require.NoError(t, err)
		require.Len(t, p.Unreviewed, 1, id)
		assert.Equal(t, covered, p.Unreviewed[0].Grant != nil, id)

		d := svc.CheckDeploy(ctx, deploypolicy.DeployCheck{ServiceID: id, SourceType: deploypolicy.SourceCompose, ComposeContent: repo.services[id].ComposeContent})
		want := "compose allowlist, not enforced yet: services.web.dns: Toft doesn't run this key yet. Remove it, or ask an operator of this instance to allow it for this project"
		if covered {
			want = `compose allowlist: services.web.dns is allowed for this project at ["1.1.1.1"]`
		}
		assert.Equal(t, []string{want}, d.Warnings, id)
	}

	gs, more, err := svc.ListComposeKeyGrants(ctx, "member", "org-a", "pa", time.Time{}, "", 50)
	require.NoError(t, err)
	assert.False(t, more)
	require.Len(t, gs, 1)
	assert.False(t, gs[0].Stale)
	_, _, err = svc.ListComposeKeyGrants(ctx, "member", "org-b", "pa", time.Time{}, "", 50)
	assert.ErrorIs(t, err, deploypolicy.ErrProjectNotFound, "another workspace's project")

	require.ErrorIs(t, svc.RevokeComposeKey(ctx, "member", "pa", gs[0].ID, ""), deploypolicy.ErrNotOperator)
	require.ErrorIs(t, svc.RevokeComposeKey(ctx, "op", "pb", gs[0].ID, ""), deploypolicy.ErrKeyGrantNotFound)
	require.NoError(t, svc.RevokeComposeKey(ctx, "op", "pa", gs[0].ID, "moved"))
	p, err = svc.ServicePolicy(ctx, "member", "org-a", "a2")
	require.NoError(t, err)
	assert.Nil(t, p.Unreviewed[0].Grant)
}

func TestGrantComposeKeyRefusals(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = dnsService("a1", "pa", "1.1.1.1")
	repo.services["a3"] = &deploypolicy.StoredService{ID: "a3", Name: "web", ProjectID: "pa", SourceType: deploypolicy.SourceCompose,
		ComposeContent: "services:\n  web:\n    image: nginx\n    mem_limit: 64m\n    dns: [\"${SECRET_DNS}\"]\n    restart: sometimes\n"}
	svc := keyGrantService(repo)
	ctx := context.Background()
	svc.RecordStale(ctx) // as the panel's start does
	grant := func(project, service, field, value, reason string) error {
		_, err := svc.GrantComposeKey(ctx, "op", project, deploypolicy.KeyGrantInput{ServiceID: service, Field: field, Value: value, Reason: reason})
		return err
	}

	assert.ErrorIs(t, grant("pb", "a1", "services.web.dns", `["1.1.1.1"]`, "r"), deploypolicy.ErrServiceNotFound, "a service of another project")
	assert.ErrorIs(t, grant("pa", "a1", "services.web.dns", `["8.8.8.8"]`, "r"), deploypolicy.ErrValuesChanged)
	assert.ErrorIs(t, grant("pa", "a1", "services.web.dns", `["1.1.1.1"]`, "  "), deploypolicy.ErrReasonRequired)
	assert.ErrorIs(t, grant("pa", "a1", "services.web.dns_search", `[]`, "r"), deploypolicy.ErrNotGrantable)
	assert.ErrorIs(t, grant("pa", "a3", "services.web.restart", "sometimes", "r"), deploypolicy.ErrNotGrantable, "a value finding has no grant")

	// A secret in the value is shown, and pinned, redacted.
	p, err := svc.ServicePolicy(ctx, "op", "", "a3")
	require.NoError(t, err)
	require.NotEmpty(t, p.Unreviewed)
	assert.NotContains(t, p.Unreviewed[0].Value, "9.9.9.9")
	require.NoError(t, grant("pa", "a3", "services.web.dns", p.Unreviewed[0].Value, "r"))
	assert.NotContains(t, repo.keyGrants[0].Value, "9.9.9.9")
	assert.Empty(t, repo.grants, "no service exception was written")

	// The deploy interpolates with the same secret, so the grant the view
	// made covers it.
	d := svc.CheckDeploy(ctx, deploypolicy.DeployCheck{ServiceID: "a3", SourceType: deploypolicy.SourceCompose,
		ComposeContent: repo.services["a3"].ComposeContent, EnvVars: []string{"SECRET_DNS=9.9.9.9"}})
	require.NotEmpty(t, d.Warnings)
	assert.Equal(t, "compose allowlist: services.web.dns is allowed for this project at "+p.Unreviewed[0].Value, d.Warnings[0])
}

type failingOwnership struct{}

func (failingOwnership) CheckOwnership(context.Context, string, string) (bool, error) {
	return false, errors.New(`invalid input syntax for type uuid: "x"`)
}

// A project ID the database can't read is a project not found, not a 500.
func TestListComposeKeyGrantsMalformedProject(t *testing.T) {
	svc := deploypolicy.NewService(newFakeRepo(), deploypolicy.ModeEnforce, nil).
		WithOperatorChecker(fakeOperators{}).WithProjectOwnership(failingOwnership{})
	_, _, err := svc.ListComposeKeyGrants(context.Background(), "member", "org-a", "x", time.Time{}, "", 50)
	assert.ErrorIs(t, err, deploypolicy.ErrProjectNotFound)
}

// A grant whose key the allowlist no longer has as an operator's to allow
// is stale and allows nothing; a failed read of the grants allows nothing.
func TestComposeKeyGrantStaleAndUnreadable(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = dnsService("a1", "pa", "1.1.1.1")
	svc := keyGrantService(repo)
	ctx := context.Background()
	svc.RecordStale(ctx) // as the panel's start does
	p, err := svc.ServicePolicy(ctx, "op", "", "a1")
	require.NoError(t, err)
	f := p.Unreviewed[0]
	_, err = svc.GrantComposeKey(ctx, "op", "pa", deploypolicy.KeyGrantInput{ServiceID: "a1", Field: f.Field, Value: f.Value, Reason: "r"})
	require.NoError(t, err)

	repo.grantsErr = errors.New("db down")
	p, err = svc.ServicePolicy(ctx, "op", "", "a1")
	require.NoError(t, err)
	assert.Nil(t, p.Unreviewed[0].Grant)
	repo.grantsErr = nil

	repo.keyGrants[0].Key = "services.*.image"
	p, err = svc.ServicePolicy(ctx, "op", "", "a1")
	require.NoError(t, err)
	assert.Nil(t, p.Unreviewed[0].Grant)
	gs, _, err := svc.ListComposeKeyGrants(ctx, "op", "", "pa", time.Time{}, "", 50)
	require.NoError(t, err)
	assert.True(t, gs[0].Stale)
}

// A compose file from a repository is granted from its last deploy's check.
func TestComposeKeyGrantFromTheLastDeploy(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = &deploypolicy.StoredService{ID: "a1", Name: "web", ProjectID: "pa", SourceType: deploypolicy.SourceCompose,
		ComposeRepoURL: "https://git.example/infra.git"}
	svc := keyGrantService(repo)
	ctx := context.Background()
	in := deploypolicy.KeyGrantInput{ServiceID: "a1", Field: "services.web.dns", Value: `["1.1.1.1"]`, Reason: "r"}

	_, err := svc.GrantComposeKey(ctx, "op", "pa", in)
	assert.ErrorIs(t, err, deploypolicy.ErrNotGrantable, "not deployed yet")

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "docker-compose.yml"),
		[]byte("services:\n  web:\n    image: nginx\n    mem_limit: 64m\n    dns: [1.1.1.1]\n"), 0o644))
	check := deploypolicy.RepoCheck{ServiceID: "a1", ServiceName: "web", RepoDir: root, ComposeFilePath: "docker-compose.yml", CommitSHA: "abc"}
	svc.CheckComposeRepo(ctx, check)
	_, err = svc.GrantComposeKey(ctx, "op", "pa", in)
	require.NoError(t, err)

	p, err := svc.ServicePolicy(ctx, "op", "", "a1")
	require.NoError(t, err)
	require.Len(t, p.Unreviewed, 1)
	assert.NotNil(t, p.Unreviewed[0].Grant)
	d := svc.CheckComposeRepo(ctx, check)
	assert.Equal(t, []string{`compose allowlist: services.web.dns is allowed for this project at ["1.1.1.1"]`}, d.Warnings)
}
