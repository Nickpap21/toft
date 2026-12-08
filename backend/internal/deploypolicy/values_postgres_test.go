package deploypolicy_test

import (
	"context"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/composespec"
	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	"github.com/Nickpap21/toft/backend/internal/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An exception's values and a service's last deploy check (K3), against the
// real schema: fingerprints are kept, an exception from before keeps
// covering any value.
func TestPostgres_ExceptionValuesAndChecks(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	repo := deploypolicy.NewPostgresRepository(db)

	var userID, orgID, projectID, envID, serviceID string
	q := func(sql string, dest *string, args ...any) {
		t.Helper()
		require.NoError(t, db.QueryRow(ctx, sql, args...).Scan(dest))
	}
	q(`INSERT INTO users (email, name, password_hash) VALUES ('op@toft.test', 'Op', 'x') RETURNING id::text`, &userID)
	q(`INSERT INTO organizations (name) VALUES ('Acme') RETURNING id::text`, &orgID)
	q(`INSERT INTO projects (user_id, org_id, name) VALUES ($1, $2, 'storefront') RETURNING id::text`, &projectID, userID, orgID)
	q(`INSERT INTO environments (project_id, name) VALUES ($1, 'production') RETURNING id::text`, &envID, projectID)
	q(`INSERT INTO services (environment_id, name, source_type, docker_image) VALUES ($1, 'agent', 'docker-image', 'agent:1') RETURNING id::text`, &serviceID, envID)

	stored, err := repo.GetStoredService(ctx, serviceID)
	require.NoError(t, err)
	assert.Equal(t, "agent:1", stored.DockerImage)

	value := deploypolicy.PinnedValue{Fingerprint: "f1", Rule: composespec.RuleHostBindMount, Field: "volumes[0]", Value: "/srv/a → /data", Image: "agent:1", Message: "bind mount"}
	_, err = repo.GrantException(ctx, deploypolicy.Grant{ServiceID: serviceID, AllowedRules: []deploypolicy.Rule{composespec.RuleHostBindMount},
		AllowedValues: []deploypolicy.PinnedValue{value}, Reason: "data", ActorID: userID, Version: deploypolicy.VersionOf(nil)})
	require.NoError(t, err)
	e, err := repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	assert.False(t, e.AnyValue)
	assert.Equal(t, []deploypolicy.PinnedValue{value}, e.AllowedValues)
	all, err := repo.ListExceptions(ctx)
	require.NoError(t, err)
	assert.Equal(t, []deploypolicy.PinnedValue{value}, all[serviceID].AllowedValues)

	var audit string
	q(`SELECT metadata::text FROM audit_log WHERE action = $1`, &audit, deploypolicy.ActionExceptionGranted)
	assert.Contains(t, audit, `"allowed_values"`)
	assert.NotContains(t, audit, "f1", "fingerprints stay out of the audit log")

	// A deploy rewrites a plain pin to its keyed fingerprint (D-126): the
	// matched one only, in place, the rest of the exception as it was.
	second := value
	second.Fingerprint, second.Value = "f2", "/srv/b → /data"
	_, err = repo.GrantException(ctx, deploypolicy.Grant{ServiceID: serviceID, AllowedRules: []deploypolicy.Rule{composespec.RuleHostBindMount},
		AllowedValues: []deploypolicy.PinnedValue{value, second}, Reason: "data", ActorID: userID, Version: deploypolicy.VersionOf(e)})
	require.NoError(t, err)
	before, err := repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	require.NoError(t, repo.RepinValues(ctx, serviceID, []string{"f1", "gone"}, []string{"k1", "k-gone"}))
	e, err = repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	keyed := value
	keyed.Fingerprint = "k1"
	assert.Equal(t, []deploypolicy.PinnedValue{keyed, second}, e.AllowedValues)
	assert.Equal(t, before.UpdatedAt, e.UpdatedAt)
	assert.Equal(t, before.Reason, e.Reason)
	require.NoError(t, repo.RepinValues(ctx, serviceID, []string{"f1"}, []string{"other"}), "a pin rewritten already stays")
	e, err = repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	assert.Equal(t, "k1", e.AllowedValues[0].Fingerprint)

	// No values is no value approved (0089), whoever wrote the row, and
	// the mark of an exception from before v0.25.0 counts only without
	// values.
	_, err = db.Exec(ctx, `UPDATE service_deploy_policy_exceptions SET any_value = true`)
	require.NoError(t, err)
	e, err = repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	assert.False(t, e.AnyValue, "marked, with values")
	_, err = db.Exec(ctx, `UPDATE service_deploy_policy_exceptions SET allowed_values = NULL, any_value = false`)
	require.NoError(t, err)
	e, err = repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	assert.False(t, e.AnyValue, "no values and no mark")
	assert.Nil(t, e.AllowedValues)
	all, err = repo.ListExceptions(ctx)
	require.NoError(t, err)
	assert.False(t, all[serviceID].AnyValue)

	// Granted before v0.25.0, as the upgrade marks it: any value.
	_, err = db.Exec(ctx, `UPDATE service_deploy_policy_exceptions SET any_value = true`)
	require.NoError(t, err)
	e, err = repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	assert.True(t, e.AnyValue)
	assert.Nil(t, e.AllowedValues)
	all, err = repo.ListExceptions(ctx)
	require.NoError(t, err)
	assert.True(t, all[serviceID].AnyValue)
	require.NoError(t, repo.RepinValues(ctx, serviceID, []string{"k1"}, []string{"k2"}))
	e, err = repo.GetException(ctx, serviceID)
	require.NoError(t, err)
	assert.True(t, e.AnyValue, "an exception for any value stays one")

	// Granting again approves values and ends the mark.
	_, err = repo.GrantException(ctx, deploypolicy.Grant{ServiceID: serviceID, AllowedRules: []deploypolicy.Rule{composespec.RuleHostBindMount},
		AllowedValues: []deploypolicy.PinnedValue{value}, Reason: "data", ActorID: userID, Version: deploypolicy.VersionOf(e)})
	require.NoError(t, err)
	var marked bool
	require.NoError(t, db.QueryRow(ctx, `SELECT any_value FROM service_deploy_policy_exceptions`).Scan(&marked))
	assert.False(t, marked)

	_, err = repo.GetLastCheck(ctx, serviceID)
	assert.ErrorIs(t, err, deploypolicy.ErrNotFound)
	require.NoError(t, repo.SaveLastCheck(ctx, serviceID, &deploypolicy.LastCheck{CommitSHA: "abc", Source: deploypolicy.CheckSourceDeploy, Values: []deploypolicy.PinnedValue{value}}))
	require.NoError(t, repo.SaveLastCheck(ctx, serviceID, &deploypolicy.LastCheck{CommitSHA: "def", Source: deploypolicy.CheckSourceDeploy}))
	c, err := repo.GetLastCheck(ctx, serviceID)
	require.NoError(t, err)
	assert.Equal(t, "def", c.CommitSHA)
	assert.Equal(t, []deploypolicy.PinnedValue{}, c.Values)
	require.NoError(t, repo.SaveLastCheck(ctx, serviceID, &deploypolicy.LastCheck{CommitSHA: "ghi", Source: deploypolicy.CheckSourceDeploy, Values: []deploypolicy.PinnedValue{value}}))
	checks, err := repo.ListLastChecks(ctx)
	require.NoError(t, err)
	require.Contains(t, checks, serviceID)
	assert.Equal(t, []deploypolicy.PinnedValue{value}, checks[serviceID].Values)
	assert.Equal(t, deploypolicy.CheckSourceDeploy, checks[serviceID].Source)
	assert.Empty(t, checks[serviceID].CheckedBy)

	// Check now's is a check, by who ran it; the user's delete leaves it a
	// check by no one.
	var devID string
	q(`INSERT INTO users (email, name, password_hash) VALUES ('dev@toft.test', 'Dev', 'x') RETURNING id::text`, &devID)
	require.NoError(t, repo.SaveLastCheck(ctx, serviceID, &deploypolicy.LastCheck{CommitSHA: "jkl", Source: deploypolicy.CheckSourceCheck, CheckedBy: devID}))
	c, err = repo.GetLastCheck(ctx, serviceID)
	require.NoError(t, err)
	assert.Equal(t, deploypolicy.CheckSourceCheck, c.Source)
	assert.Equal(t, devID, c.CheckedBy)
	assert.Equal(t, "Dev", c.CheckedByName)
	_, err = db.Exec(ctx, `DELETE FROM users WHERE id = $1`, devID)
	require.NoError(t, err)
	checks, err = repo.ListLastChecks(ctx)
	require.NoError(t, err)
	assert.Equal(t, deploypolicy.CheckSourceCheck, checks[serviceID].Source)
	assert.Empty(t, checks[serviceID].CheckedBy)
	assert.Empty(t, checks[serviceID].CheckedByName)
	require.NoError(t, repo.SaveLastCheck(ctx, serviceID, &deploypolicy.LastCheck{CommitSHA: "mno", Source: deploypolicy.CheckSourceDeploy}))
	c, err = repo.GetLastCheck(ctx, serviceID)
	require.NoError(t, err)
	assert.Equal(t, deploypolicy.CheckSourceDeploy, c.Source)
}
