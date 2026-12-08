package deploypolicy_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/composespec"
	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Check now's run shows on the service's policy while it runs and when it
// failed; a check it recorded shows as a check, by who ran it.
func TestComposeCheckRun(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = &deploypolicy.StoredService{ID: "a1", Name: "web", ProjectID: "pa", SourceType: deploypolicy.SourceCompose,
		ComposeRepoURL: "https://git.example/infra.git"}
	svc := keyGrantService(repo)
	ctx := context.Background()
	policy := func() *deploypolicy.ServicePolicy {
		t.Helper()
		p, err := svc.ServicePolicy(ctx, "member", "org-a", "a1")
		require.NoError(t, err)
		return p
	}
	assert.Nil(t, policy().ComposeCheck)

	_, done, err := svc.StartComposeCheck("a1")
	require.NoError(t, err)
	_, _, err = svc.StartComposeCheck("a1")
	assert.ErrorIs(t, err, deploypolicy.ErrCheckRunning)
	_, other, err := svc.StartComposeCheck("a2")
	require.NoError(t, err, "another service's")
	other(nil)
	require.NotNil(t, policy().ComposeCheck)
	assert.Equal(t, deploypolicy.CheckRunning, policy().ComposeCheck.State)

	done(errors.New("git clone failed: repository not found"))
	run := policy().ComposeCheck
	require.NotNil(t, run)
	assert.Equal(t, deploypolicy.CheckFailed, run.State)
	assert.Equal(t, "git clone failed: repository not found", run.Error)

	// The policy's refusal is shown with its violations.
	_, done, err = svc.StartComposeCheck("a1")
	require.NoError(t, err, "a failed check can run again")
	refusal := deploypolicy.Violation{Rule: composespec.RuleExternalRef, Field: "include[0]", Message: "fetched"}
	done(fmt.Errorf("check: %w", &composespec.ViolationsError{Violations: []deploypolicy.Violation{refusal}}))
	run = policy().ComposeCheck
	require.NotNil(t, run)
	assert.Equal(t, deploypolicy.CheckRefused, run.State)
	assert.Equal(t, []deploypolicy.Violation{refusal}, run.Violations)

	_, done, err = svc.StartComposeCheck("a1")
	require.NoError(t, err, "a refused check can run again")
	assert.Equal(t, []deploypolicy.Violation{}, policy().ComposeCheck.Violations, "an empty list, not null")
	svc.CheckComposeRepo(ctx, deploypolicy.RepoCheck{ServiceID: "a1", ServiceName: "web", RepoDir: t.TempDir(), CommitSHA: "abc", CheckedBy: "member"})
	done(nil)
	p := policy()
	assert.Nil(t, p.ComposeCheck)
	require.NotNil(t, p.LastDeployCheck)
	assert.Equal(t, deploypolicy.CheckSourceCheck, p.LastDeployCheck.Source)
	require.NotNil(t, p.LastDeployCheck.CheckedBy)
	assert.Equal(t, "member", *p.LastDeployCheck.CheckedBy)

	svc.CheckComposeRepo(ctx, deploypolicy.RepoCheck{ServiceID: "a1", ServiceName: "web", RepoDir: t.TempDir(), CommitSHA: "def"})
	p = policy()
	assert.Equal(t, deploypolicy.CheckSourceDeploy, p.LastDeployCheck.Source)
	assert.Nil(t, p.LastDeployCheck.CheckedBy)
}
