package deploypolicy_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	"github.com/Nickpap21/toft/backend/internal/testdb"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const dnsCompose = "services:\n  web:\n    image: nginx\n    mem_limit: 64m\n    dns: [1.1.1.1]\n"

type stackFixture struct {
	db                                        *pgxpool.Pool
	repo                                      deploypolicy.Repository
	user, orgA, orgB, projectA, envA, envB    string
	inline, preview, fromURL, fromRepo, other string
}

// newStackFixture: workspace A has a stored compose file, its preview's
// copy, a stack from a repository URL and one from the project's own
// repository; workspace B a stored file.
func newStackFixture(t testing.TB) *stackFixture {
	t.Helper()
	db := testdb.New(t)
	ctx := context.Background()
	q := func(sql string, args ...any) string {
		t.Helper()
		var id string
		require.NoError(t, db.QueryRow(ctx, sql, args...).Scan(&id))
		return id
	}
	f := &stackFixture{db: db, repo: deploypolicy.NewPostgresRepository(db)}
	f.user = q(`INSERT INTO users (email, name, password_hash) VALUES ('op@toft.test', 'Op', 'x') RETURNING id::text`)
	f.orgA = q(`INSERT INTO organizations (name) VALUES ('Acme') RETURNING id::text`)
	f.orgB = q(`INSERT INTO organizations (name) VALUES ('Beta') RETURNING id::text`)
	f.projectA = q(`INSERT INTO projects (user_id, org_id, name) VALUES ($1, $2, 'shop') RETURNING id::text`, f.user, f.orgA)
	projectB := q(`INSERT INTO projects (user_id, org_id, name) VALUES ($1, $2, 'blog') RETURNING id::text`, f.user, f.orgB)
	f.envA = q(`INSERT INTO environments (project_id, name) VALUES ($1, 'production') RETURNING id::text`, f.projectA)
	f.envB = q(`INSERT INTO environments (project_id, name) VALUES ($1, 'production') RETURNING id::text`, projectB)
	repoID := q(`INSERT INTO repositories (org_id, project_id, name) VALUES ($1, $2, 'shop') RETURNING id::text`, f.orgA, f.projectA)
	compose := `INSERT INTO services (environment_id, name, source_type, compose_content) VALUES ($1, $2, 'docker-compose', $3) RETURNING id::text`
	f.inline = q(compose, f.envA, "web", dnsCompose)
	f.preview = q(`INSERT INTO services (environment_id, name, source_type, compose_content, preview_of) VALUES ($1, 'web-pr-1', 'docker-compose', $2, $3) RETURNING id::text`,
		f.envA, dnsCompose, f.inline)
	f.fromURL = q(`INSERT INTO services (environment_id, name, source_type, compose_repo_url) VALUES ($1, 'api', 'docker-compose', 'https://git.example/api.git') RETURNING id::text`, f.envA)
	f.fromRepo = q(`INSERT INTO services (environment_id, name, source_type, repository_id) VALUES ($1, 'worker', 'docker-compose', $2) RETURNING id::text`, f.envA, repoID)
	f.other = q(compose, f.envB, "web", dnsCompose)
	return f
}

func (f *stackFixture) service() *deploypolicy.Service {
	return deploypolicy.NewService(f.repo, deploypolicy.ModeEnforce, nil).
		WithEnvProvider(fakeEnv{}).
		WithOperatorChecker(fakeOperators{f.user: true}).
		WithHashKey([]byte("instance-key"))
}

func ids(stacks []deploypolicy.ComposeStack) []string {
	out := make([]string, 0, len(stacks))
	for _, st := range stacks {
		out = append(out, st.ServiceID)
	}
	return out
}

// Needs you's stacks against the real schema: a workspace's, or every
// one; never a preview's copy; a stack from either kind of repository
// isn't recorded on a save and reads as not checked until it deploys or is
// checked; a row from before 0093 (NULL findings) or of another version
// reads as not checked, as does one the previous release deployed over;
// a grant takes a stack off.
func TestPostgres_NeedsReview(t *testing.T) {
	f := newStackFixture(t)
	ctx := context.Background()
	svc := f.service()

	stale, err := f.repo.ListInlineStacks(ctx, "", deploypolicy.AllowlistVersionForTest(svc))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{f.inline, f.preview, f.other}, stale, "stored files only, a preview's copy included")
	svc.RecordStale(ctx)
	stale, err = f.repo.ListInlineStacks(ctx, "", deploypolicy.AllowlistVersionForTest(svc))
	require.NoError(t, err)
	assert.Empty(t, stale, "all recorded")
	envA, err := f.repo.ListInlineStacks(ctx, f.envA, "")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{f.inline, f.preview}, envA)

	stacks, at, err := svc.NeedsReview(ctx, f.orgA)
	require.NoError(t, err)
	assert.Equal(t, []string{f.fromURL, f.inline, f.fromRepo}, ids(stacks), "by project, then name")
	assert.False(t, at.IsZero())
	byID := map[string]deploypolicy.ComposeStack{}
	for _, st := range stacks {
		byID[st.ServiceID] = st
	}
	assert.Equal(t, deploypolicy.ComposeStack{ServiceID: f.inline, Service: "web", ProjectID: f.projectA, Project: "shop", Environment: "production",
		OrgID: f.orgA, Org: "Acme", Keys: []string{"dns"}}, byID[f.inline])
	for _, id := range []string{f.fromURL, f.fromRepo} {
		assert.True(t, byID[id].FromRepository, id)
		assert.True(t, byID[id].NotChecked, id)
	}

	all, _, err := svc.NeedsReview(ctx, "")
	require.NoError(t, err)
	assert.Contains(t, ids(all), f.other)
	assert.NotContains(t, ids(all), f.preview)
	none, _, err := svc.NeedsReview(ctx, "not-a-uuid")
	require.NoError(t, err)
	assert.Empty(t, none, "a malformed workspace matches nothing")

	// A deploy's row on each repository stack: clean, so off the list.
	for _, id := range []string{f.fromURL, f.fromRepo} {
		require.NoError(t, f.repo.SaveLastCheck(ctx, id, &deploypolicy.LastCheck{Source: deploypolicy.CheckSourceDeploy, CommitSHA: "abc",
			Unreviewed: []deploypolicy.UnreviewedFinding{}, AllowlistVersion: deploypolicy.AllowlistVersionForTest(svc)}))
	}
	// The previous release's row: no findings, no version.
	_, err = f.db.Exec(ctx, `UPDATE service_deploy_policy_checks SET unreviewed = NULL, allowlist_version = NULL WHERE service_id = $1`, f.fromURL)
	require.NoError(t, err)
	stacks, _, err = svc.NeedsReview(ctx, f.orgA)
	require.NoError(t, err)
	assert.Equal(t, []string{f.fromURL, f.inline}, ids(stacks))
	assert.True(t, stacks[0].NotChecked)
	// The previous release's deploy over this release's row: v1.2.8's
	// upsert, word for word. Its findings stay but are another commit's.
	time.Sleep(2 * time.Millisecond)
	_, err = f.db.Exec(ctx, `INSERT INTO service_deploy_policy_checks (service_id, commit_sha, checked_at, violations)
VALUES ($1, $2, NOW(), $3)
ON CONFLICT (service_id) DO UPDATE
SET commit_sha = EXCLUDED.commit_sha, checked_at = EXCLUDED.checked_at, violations = EXCLUDED.violations`, f.fromRepo, "def", "[]")
	require.NoError(t, err)
	stacks, _, err = svc.NeedsReview(ctx, f.orgA)
	require.NoError(t, err)
	assert.Equal(t, []string{f.fromURL, f.inline, f.fromRepo}, ids(stacks))
	assert.True(t, stacks[2].NotChecked, "findings from before the previous release's deploy")
	require.NoError(t, f.repo.SaveLastCheck(ctx, f.fromRepo, &deploypolicy.LastCheck{Source: deploypolicy.CheckSourceDeploy, CommitSHA: "def",
		Unreviewed: []deploypolicy.UnreviewedFinding{}, AllowlistVersion: deploypolicy.AllowlistVersionForTest(svc)}))
	stacks, _, err = svc.NeedsReview(ctx, f.orgA)
	require.NoError(t, err)
	assert.Equal(t, []string{f.fromURL, f.inline}, ids(stacks), "this release's next check counts again")

	_, err = svc.GrantComposeKey(ctx, f.user, f.projectA, deploypolicy.KeyGrantInput{ServiceID: f.inline, Field: "services.web.dns", Value: `["1.1.1.1"]`, Reason: "resolver"})
	require.NoError(t, err)
	stacks, _, err = svc.NeedsReview(ctx, f.orgA)
	require.NoError(t, err)
	assert.Equal(t, []string{f.fromURL}, ids(stacks), "the grant covers the stored file")

	svc.SetAllowlistVersion("the next release's")
	stacks, _, err = svc.NeedsReview(ctx, f.orgA)
	require.NoError(t, err)
	assert.Len(t, stacks, 3, "every row reads as not checked")
}

// BenchmarkNeedsReview is Needs you's read for an operator: every
// workspace's compose stacks, each with a recorded row. Two queries and a
// match in Go, whatever the number of stacks.
func BenchmarkNeedsReview(b *testing.B) {
	f := newStackFixture(b)
	ctx := context.Background()
	for i := range 500 {
		_, err := f.db.Exec(ctx, `INSERT INTO services (environment_id, name, source_type, compose_content) VALUES ($1, $2, 'docker-compose', $3)`,
			f.envA, fmt.Sprintf("s%03d", i), dnsCompose)
		require.NoError(b, err)
	}
	svc := f.service()
	svc.RecordStale(ctx)
	b.ResetTimer()
	for b.Loop() {
		stacks, _, err := svc.NeedsReview(ctx, "")
		if err != nil || len(stacks) < 500 {
			b.Fatal(err, len(stacks))
		}
	}
}
