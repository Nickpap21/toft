package deploypolicy_test

import (
	"context"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A row recorded under another allowlist version reads as not checked since
// the upgrade, on the card and in Needs you; the start's RecordStale
// re-records a stored file, and a repository stack waits for Check now.
func TestChangedAllowlistVersionReadsAsNotChecked(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = dnsService("a1", "pa", "1.1.1.1")
	repo.services["a1"].OrgID = "org-a"
	repo.checks["a2"] = &deploypolicy.LastCheck{Source: deploypolicy.CheckSourceCheck, Unreviewed: []deploypolicy.UnreviewedFinding{}}
	repo.services["a2"] = &deploypolicy.StoredService{ID: "a2", Name: "api", ProjectID: "pa", OrgID: "org-a", SourceType: deploypolicy.SourceCompose,
		ComposeRepoURL: "https://git.example/a2.git"}
	svc := keyGrantService(repo)
	ctx := context.Background()
	svc.RecordStale(ctx)
	repo.checks["a2"].AllowlistVersion = repo.checks["a1"].AllowlistVersion

	p, err := svc.ServicePolicy(ctx, "member", "org-a", "a1")
	require.NoError(t, err)
	assert.False(t, p.NotChecked)
	require.Len(t, p.Unreviewed, 1)
	stacks, _, err := svc.NeedsReview(ctx, "org-a")
	require.NoError(t, err)
	require.Len(t, stacks, 1, "the clean repository stack isn't listed")
	assert.Equal(t, []string{"dns"}, stacks[0].Keys)

	svc.SetAllowlistVersion("the next release's")
	for _, id := range []string{"a1", "a2"} {
		p, err = svc.ServicePolicy(ctx, "member", "org-a", id)
		require.NoError(t, err)
		assert.True(t, p.NotChecked, id)
		assert.Empty(t, p.Unreviewed, id)
	}
	stacks, _, err = svc.NeedsReview(ctx, "org-a")
	require.NoError(t, err)
	require.Len(t, stacks, 2)
	for _, st := range stacks {
		assert.True(t, st.NotChecked, st.ServiceID)
		assert.Empty(t, st.Keys, st.ServiceID)
	}

	svc.RecordStale(ctx)
	p, err = svc.ServicePolicy(ctx, "member", "org-a", "a1")
	require.NoError(t, err)
	assert.False(t, p.NotChecked, "the stored file is re-recorded at the start")
	p, err = svc.ServicePolicy(ctx, "member", "org-a", "a2")
	require.NoError(t, err)
	assert.True(t, p.NotChecked, "a repository stack waits for a deploy or Check now")
}

// Needs you lists a stack by the short names of the keys no grant of its
// project allows; a granted value drops off, another project's grant
// doesn't count, and a stack with nothing left isn't listed.
func TestNeedsReviewMatchesGrants(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = dnsService("a1", "pa", "1.1.1.1")
	repo.services["b1"] = dnsService("b1", "pb", "1.1.1.1")
	repo.services["a1"].OrgID, repo.services["b1"].OrgID = "org-a", "org-b"
	svc := keyGrantService(repo)
	ctx := context.Background()
	svc.RecordStale(ctx)

	stacks, _, err := svc.NeedsReview(ctx, "")
	require.NoError(t, err)
	require.Len(t, stacks, 2)
	assert.Equal(t, []string{"dns"}, stacks[0].Keys)

	_, err = svc.GrantComposeKey(ctx, "op", "pa", deploypolicy.KeyGrantInput{ServiceID: "a1", Field: "services.web.dns", Value: `["1.1.1.1"]`, Reason: "our resolver"})
	require.NoError(t, err)
	stacks, _, err = svc.NeedsReview(ctx, "")
	require.NoError(t, err)
	require.Len(t, stacks, 1)
	assert.Equal(t, "b1", stacks[0].ServiceID)
}

// Saving a stored compose file records it; a repository stack's row is its
// deploy's or Check now's, never a save's.
func TestRecordStoredOnlyStoredFiles(t *testing.T) {
	repo := newFakeRepo()
	repo.services["a1"] = dnsService("a1", "pa", "1.1.1.1")
	repo.services["r1"] = &deploypolicy.StoredService{ID: "r1", Name: "api", ProjectID: "pa", SourceType: deploypolicy.SourceCompose,
		ComposeRepoURL: "https://git.example/r1.git"}
	svc := keyGrantService(repo)
	ctx := context.Background()
	svc.RecordStored(ctx, "a1")
	svc.RecordStored(ctx, "r1")
	svc.RecordStored(ctx, "missing")

	require.NotNil(t, repo.checks["a1"])
	assert.Equal(t, deploypolicy.CheckSourceSave, repo.checks["a1"].Source)
	assert.NotEmpty(t, repo.checks["a1"].AllowlistVersion)
	require.Len(t, repo.checks["a1"].Unreviewed, 1)
	assert.Nil(t, repo.checks["r1"])
}
