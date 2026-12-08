package deploypolicy_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	"github.com/Nickpap21/toft/backend/internal/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Compose key grants against the real schema: a project's grants reach its
// services only, each change is audited in the project's workspace without
// the fingerprint, and a deploy check keeps its findings' fingerprints.
func TestPostgres_ComposeKeyGrants(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	repo := deploypolicy.NewPostgresRepository(db)

	q := func(sql string, dest *string, args ...any) {
		t.Helper()
		require.NoError(t, db.QueryRow(ctx, sql, args...).Scan(dest))
	}
	var userID, orgID, projectA, projectB, envA, envB, serviceA, serviceB string
	q(`INSERT INTO users (email, name, password_hash) VALUES ('op@toft.test', 'Op', 'x') RETURNING id::text`, &userID)
	q(`INSERT INTO organizations (name) VALUES ('Acme') RETURNING id::text`, &orgID)
	q(`INSERT INTO projects (user_id, org_id, name) VALUES ($1, $2, 'a') RETURNING id::text`, &projectA, userID, orgID)
	q(`INSERT INTO projects (user_id, org_id, name) VALUES ($1, $2, 'b') RETURNING id::text`, &projectB, userID, orgID)
	q(`INSERT INTO environments (project_id, name) VALUES ($1, 'production') RETURNING id::text`, &envA, projectA)
	q(`INSERT INTO environments (project_id, name) VALUES ($1, 'production') RETURNING id::text`, &envB, projectB)
	q(`INSERT INTO services (environment_id, name, source_type) VALUES ($1, 'web', 'compose') RETURNING id::text`, &serviceA, envA)
	q(`INSERT INTO services (environment_id, name, source_type) VALUES ($1, 'web', 'compose') RETURNING id::text`, &serviceB, envB)

	fp := func(c string) string { return strings.Repeat(c, 64) }
	grant := func(project, key, fingerprint, value string) (*deploypolicy.KeyGrant, error) {
		return repo.CreateKeyGrant(ctx, deploypolicy.NewKeyGrant{ProjectID: project, Key: key, Fingerprint: fingerprint, Value: value,
			Reason: "resolver", ActorID: userID, ServiceID: serviceA, Field: "services.web.dns"})
	}
	first, err := grant(projectA, "services.*.dns", fp("a"), `["1.1.1.1"]`)
	require.NoError(t, err)
	assert.Equal(t, "Op", first.GrantedByName, "the answer names who granted it")
	_, err = grant(projectA, "services.*.dns", fp("a"), `["1.1.1.1"]`)
	assert.ErrorIs(t, err, deploypolicy.ErrKeyGrantExists)
	_, err = grant("00000000-0000-0000-0000-000000000000", "services.*.dns", fp("a"), `[]`)
	assert.ErrorIs(t, err, deploypolicy.ErrProjectNotFound)

	var audit string
	q(`SELECT resource || ' ' || metadata::text FROM audit_log WHERE action = $1 AND org_id = $2`, &audit, deploypolicy.ActionKeyGrantGranted, orgID)
	assert.Contains(t, audit, "project:"+projectA)
	assert.Contains(t, audit, `"reason": "resolver"`)
	assert.NotContains(t, audit, fp("a"), "fingerprints stay out of the audit log")

	gs, err := repo.ListServiceKeyGrants(ctx, serviceA)
	require.NoError(t, err)
	require.Len(t, gs, 1)
	assert.Equal(t, fp("a"), gs[0].Fingerprint)
	assert.Equal(t, "Op", gs[0].GrantedByName)
	gs, err = repo.ListServiceKeyGrants(ctx, serviceB)
	require.NoError(t, err)
	assert.Empty(t, gs, "another project's grant")

	// Pages, newest first.
	_, err = grant(projectA, "services.*.dns", fp("b"), `["8.8.8.8"]`)
	require.NoError(t, err)
	_, err = grant(projectA, "services.*.ports", fp("c"), `[]`)
	require.NoError(t, err)
	page, err := repo.ListProjectKeyGrants(ctx, projectA, time.Time{}, "", 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	rest, err := repo.ListProjectKeyGrants(ctx, projectA, page[1].CreatedAt, page[1].ID, 2)
	require.NoError(t, err)
	require.Len(t, rest, 1)
	assert.Equal(t, first.ID, rest[0].ID)
	none, err := repo.ListProjectKeyGrants(ctx, projectB, time.Time{}, "", 2)
	require.NoError(t, err)
	assert.Empty(t, none)

	assert.ErrorIs(t, repo.RevokeKeyGrant(ctx, projectB, first.ID, userID, "r"), deploypolicy.ErrKeyGrantNotFound)
	assert.ErrorIs(t, repo.RevokeKeyGrant(ctx, projectA, "nope", userID, "r"), deploypolicy.ErrKeyGrantNotFound)
	require.NoError(t, repo.RevokeKeyGrant(ctx, projectA, first.ID, userID, "moved"))
	q(`SELECT metadata::text FROM audit_log WHERE action = $1`, &audit, deploypolicy.ActionKeyGrantRevoked)
	assert.Contains(t, audit, `"value": "[\"1.1.1.1\"]"`)
	assert.Contains(t, audit, `"reason": "moved"`)
	assert.ErrorIs(t, repo.RevokeKeyGrant(ctx, projectA, first.ID, userID, "r"), deploypolicy.ErrKeyGrantNotFound)

	// A deploy check keeps its findings with their fingerprints, without
	// grants.
	f := deploypolicy.UnreviewedFinding{Rule: "unreviewed_key", Service: "web", Field: "services.web.dns", Key: "services.*.dns",
		Value: `["1.1.1.1"]`, Message: "m", Fingerprint: fp("a"), Grant: first}
	require.NoError(t, repo.SaveLastCheck(ctx, serviceA, &deploypolicy.LastCheck{CommitSHA: "abc", Source: deploypolicy.CheckSourceDeploy, Unreviewed: []deploypolicy.UnreviewedFinding{f}}))
	c, err := repo.GetLastCheck(ctx, serviceA)
	require.NoError(t, err)
	f.Grant = nil
	assert.Equal(t, []deploypolicy.UnreviewedFinding{f}, c.Unreviewed)
	var stored string
	q(`SELECT unreviewed::text FROM service_deploy_policy_checks WHERE service_id = $1`, &stored, serviceA)
	assert.NotContains(t, stored, `"grant": {`)

	// A project whose workspace is gone can't gain a grant, and loses one
	// without an audit row (audit_log.org_id is NOT NULL).
	gone, err := grant(projectB, "services.*.dns", fp("d"), `[]`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE projects SET org_id = NULL WHERE id = $1`, projectB)
	require.NoError(t, err)
	_, err = grant(projectB, "services.*.dns", fp("e"), `[]`)
	assert.ErrorIs(t, err, deploypolicy.ErrNoWorkspace)
	require.NoError(t, repo.RevokeKeyGrant(ctx, projectB, gone.ID, userID, "r"))
}
