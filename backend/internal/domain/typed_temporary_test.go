package domain_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/dbtx"
	"github.com/Nickpap21/toft/backend/internal/domain"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/Nickpap21/toft/backend/internal/testdb"
	"github.com/Nickpap21/toft/backend/pkg/crypto"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// A name under sslip.io typed into the ordinary create is the service's
// temporary address, by the rules of one Toft names (the founders,
// 2026-12-10): an HTTP port, at most one per service, and basic auth or an
// allowlist in front of an app with no login of its own. It names its own
// address, so its server needs no public one; the rows there before it are
// left as they are. A preview's copy takes no domain, typed or temporary.
func TestATypedSslipNameFollowsTheTemporaryRules(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	var envID string
	require.NoError(t, db.QueryRow(ctx, `WITH u AS (INSERT INTO users (email, name, password_hash) VALUES ('dev@toft.test', 'Dev', 'x') RETURNING id),
		p AS (INSERT INTO projects (user_id, name) SELECT id, 'shop' FROM u RETURNING id)
		INSERT INTO environments (project_id, name) SELECT id, 'production' FROM p RETURNING id::text`).Scan(&envID))
	m := service.NewServiceManager(service.NewPostgresRepository(db, crypto.NewKeys("test-encryption-key", "")), zap.NewNop())
	m.WithAddresser(shopAddresses{raced: new(atomic.Bool)})
	d := domain.NewService(domain.NewPostgresRepository(db), m, zap.NewNop())
	d.WithTransactor(dbtx.NewRunner(db))

	add := func(name, slug, image string, port int) string {
		t.Helper()
		var id string
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO services (environment_id, name, type, source_type, addon_slug, docker_image, port)
			VALUES ($1, $2, 'web', 'docker-image', NULLIF($3, ''), $4, $5) RETURNING id::text`, envID, name, slug, image, port).Scan(&id))
		return id
	}
	typed := func(id, hostname string) error {
		_, err := d.Create(ctx, id, "", domain.CreateInput{Hostname: hostname, TLSEnabled: true})
		return err
	}
	hostnames := func(id string) []string {
		t.Helper()
		domains, err := d.List(ctx, id)
		require.NoError(t, err)
		out := make([]string, len(domains))
		for i, d := range domains {
			out[i] = d.Hostname
		}
		return out
	}

	// No login of its own: refused until something stands in front of it.
	loki := add("loki", "loki", "grafana/loki:3.2.1", 3100)
	require.ErrorIs(t, typed(loki, "loki.203-0-113-10.sslip.io"), domain.ErrProtectionRequired)
	require.ErrorIs(t, typed(loki, "*.203-0-113-10.sslip.io"), domain.ErrProtectionRequired)
	require.Empty(t, hostnames(loki))
	require.NoError(t, typed(loki, "loki.example.com"), "a domain of one's own, as before")
	_, err := m.UpdateConfig(ctx, loki, service.UpdateConfigInput{Name: "loki", Port: 3100, IPAllowlist: []string{"198.51.100.0/24"}})
	require.NoError(t, err)
	require.NoError(t, typed(loki, "loki.203-0-113-10.sslip.io"))

	// One per service, typed or named by Toft, and the read says the same
	// as the refusal whatever the request asked for.
	require.ErrorIs(t, typed(loki, "logs.203-0-113-10.sslip.io"), domain.ErrTemporaryExists)
	for _, protection := range []string{"", domain.ProtectionLogin, domain.ProtectionCallerAddress} {
		_, err = d.AddTemporary(ctx, loki, "", protection, caller)
		require.ErrorIs(t, err, domain.ErrTemporaryExists, protection)
	}
	info, err := d.Temporary(ctx, loki, caller)
	require.NoError(t, err)
	require.Equal(t, "temporary_exists", info.Reason)
	require.ElementsMatch(t, []string{"loki.example.com", "loki.203-0-113-10.sslip.io"}, hostnames(loki))
	// Two at once: the one that read the domains before the other's was
	// saved is refused by the check under the service's lock.
	racing := domain.NewService(readBefore{domain.NewPostgresRepository(db)}, m, zap.NewNop())
	_, err = racing.Create(ctx, loki, "", domain.CreateInput{Hostname: "logs.203-0-113-10.sslip.io", TLSEnabled: true})
	require.ErrorIs(t, err, domain.ErrTemporaryExists)

	// A port that doesn't speak HTTP takes none; a domain of one's own is
	// still accepted there (queued, README §1 item 31).
	postgres := add("postgres", "postgres", "postgres:16", 5432)
	require.ErrorIs(t, typed(postgres, "db.203-0-113-10.sslip.io"), domain.ErrNoHTTPPort)
	require.NoError(t, typed(postgres, "db.example.com"))

	// The name says where it points: no public address is needed for it.
	offline := add("offline", "", "ghcr.io/acme/web:1", 8080)
	require.NoError(t, typed(offline, "offline.10-0-0-5.sslip.io"))

	// Rows from before the rule stay, and count as the one.
	docs := add("docs", "", "ghcr.io/acme/docs:1", 3000)
	_, err = db.Exec(ctx, `INSERT INTO domains (service_id, hostname) VALUES ($1, 'a.203-0-113-10.sslip.io'), ($1, 'b.203-0-113-10.sslip.io')`, docs)
	require.NoError(t, err)
	require.ErrorIs(t, typed(docs, "c.203-0-113-10.sslip.io"), domain.ErrTemporaryExists)
	require.ElementsMatch(t, []string{"a.203-0-113-10.sslip.io", "b.203-0-113-10.sslip.io"}, hostnames(docs))

	// A preview's copy keeps the address Toft gave it.
	var preview string
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO services (environment_id, name, type, source_type, docker_image, port, preview_of)
		VALUES ($1, 'docs-pr-7', 'web', 'docker-image', 'ghcr.io/acme/docs:1', 3000, $2) RETURNING id::text`, envID, docs).Scan(&preview))
	require.ErrorIs(t, typed(preview, "pr-7.example.com"), domain.ErrPreviewService)
	require.ErrorIs(t, typed(preview, "pr-7.203-0-113-10.sslip.io"), domain.ErrPreviewService)
	_, err = d.AddTemporary(ctx, preview, "", "", caller)
	require.ErrorIs(t, err, domain.ErrPreviewService)
	require.Empty(t, hostnames(preview))
}

// readBefore is the domains' repository as a request that read a service's
// domains before any was saved sees it: its plain read finds none.
type readBefore struct{ domain.Repository }

func (readBefore) ListByService(context.Context, string) ([]domain.Domain, error) {
	return []domain.Domain{}, nil
}
