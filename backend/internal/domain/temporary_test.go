package domain_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/dbtx"
	"github.com/Nickpap21/toft/backend/internal/domain"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/Nickpap21/toft/backend/internal/testdb"
	"github.com/Nickpap21/toft/backend/pkg/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// shopAddresses names <service>-production-shop on one server; a service
// called offline is on a server with no public address, and one called
// raced is named grafana's address first: a name taken meanwhile.
type shopAddresses struct{ raced *atomic.Bool }

func (shopAddresses) Address(context.Context, string, string, string) (string, error) {
	return "", errors.New("not used")
}
func (shopAddresses) AddressIn(context.Context, string, string, string, string) (string, error) {
	return "", errors.New("not used")
}
func (shopAddresses) ServerAddress(context.Context, string) (string, error) { return "", nil }
func (s shopAddresses) AddressOf(_ context.Context, _, _, _, _, name string) (string, error) {
	if name == "offline" {
		return "", service.ErrNoPublicAddress
	}
	if name == "raced" && !s.raced.Swap(true) {
		name = "grafana"
	}
	return name + "-production-shop.203-0-113-10.sslip.io", nil
}

const caller = "198.51.100.24"

// A temporary address (plan 2026-12-09): for a service with an HTTP port
// only, one per service, behind basic auth or an allowlist when the app has
// no login of its own; the protection is set with it or not at all, and
// can't be taken off under it.
func TestTemporaryAddress(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	var envID string
	require.NoError(t, db.QueryRow(ctx, `WITH u AS (INSERT INTO users (email, name, password_hash) VALUES ('dev@toft.test', 'Dev', 'x') RETURNING id),
		p AS (INSERT INTO projects (user_id, name) SELECT id, 'shop' FROM u RETURNING id)
		INSERT INTO environments (project_id, name) SELECT id, 'production' FROM p RETURNING id::text`).Scan(&envID))
	repo := service.NewPostgresRepository(db, crypto.NewKeys("test-encryption-key", ""))
	m := service.NewServiceManager(repo, zap.NewNop())
	m.WithAddresser(shopAddresses{raced: new(atomic.Bool)})
	d := domain.NewService(domain.NewPostgresRepository(db), m, zap.NewNop())
	d.WithTransactor(dbtx.NewRunner(db))

	add := func(name, typ, slug, image string, port int) string {
		t.Helper()
		var id string
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO services (environment_id, name, type, source_type, addon_slug, docker_image, port)
			VALUES ($1, $2, $3, 'docker-image', NULLIF($4, ''), $5, $6) RETURNING id::text`, envID, name, typ, slug, image, port).Scan(&id))
		return id
	}
	access := func(id string) (user string, allowlist []string) {
		t.Helper()
		s, err := m.Get(ctx, id)
		require.NoError(t, err)
		return s.BasicAuthUser, s.IPAllowlist
	}

	for name, s := range map[string]struct {
		typ, slug, image string
		port             int
	}{
		"a catalog database":      {"web", "postgres", "postgres:16", 5432},
		"rabbitmq, on 5672":       {"web", "rabbitmq", "rabbitmq:3-management", 5672},
		"a cache typed in":        {"web", "", "valkey/valkey:8", 6379},
		"a worker":                {"worker", "", "ghcr.io/acme/jobs:1", 8080},
		"a service with no port":  {"web", "", "ghcr.io/acme/web:1", 0},
		"a database on port 8080": {"web", "mysql", "mysql:8", 8080},
	} {
		id := add("nohttp-"+s.typ+s.slug+s.image[:2], s.typ, s.slug, s.image, s.port)
		_, err := d.AddTemporary(ctx, id, "", "", caller)
		require.ErrorIs(t, err, domain.ErrNoHTTPPort, name)
		info, err := d.Temporary(ctx, id, caller)
		require.NoError(t, err, name)
		require.Equal(t, domain.TemporaryInfo{Reason: "no_http_port", CallerAddress: caller}, info, name)
	}

	offline := add("offline", "web", "", "ghcr.io/acme/web:1", 8080)
	_, err := d.AddTemporary(ctx, offline, "", "", caller)
	require.ErrorIs(t, err, domain.ErrNoPublicAddress)
	info, err := d.Temporary(ctx, offline, caller)
	require.NoError(t, err)
	require.Equal(t, "no_public_address", info.Reason)

	// An app: no protection asked for, one address, a second refused.
	web := add("docs", "web", "", "ghcr.io/acme/docs:1", 3000)
	info, err = d.Temporary(ctx, web, caller)
	require.NoError(t, err)
	require.Equal(t, domain.TemporaryInfo{Hostname: "docs-production-shop.203-0-113-10.sslip.io", CallerAddress: caller}, info)
	created, err := d.AddTemporary(ctx, web, "", "", caller)
	require.NoError(t, err)
	require.Equal(t, info.Hostname, created.Hostname)
	require.True(t, created.Temporary)
	require.True(t, created.TLSEnabled)
	require.Nil(t, created.Login)
	_, err = d.AddTemporary(ctx, web, "", "", caller)
	require.ErrorIs(t, err, domain.ErrTemporaryExists)
	info, err = d.Temporary(ctx, web, caller)
	require.NoError(t, err)
	require.Equal(t, domain.TemporaryInfo{Hostname: created.Hostname, Reason: "temporary_exists", CallerAddress: caller}, info)

	// Redirects still refuse it (0090), and a move still renames it (D-150).
	_, err = d.Create(ctx, web, "", domain.CreateInput{Hostname: "www.example.com", RedirectTo: &created.ID})
	require.ErrorIs(t, err, domain.ErrRedirectTemporary)
	renamed, err := repo.RenameTemporaryAddresses(ctx, web, "203.0.113.10", "198.51.100.7")
	require.NoError(t, err)
	require.EqualValues(t, 1, renamed)
	domains, err := d.List(ctx, web)
	require.NoError(t, err)
	require.Equal(t, "docs-production-shop.198-51-100-7.sslip.io", domains[0].Hostname)

	// No login of its own: refused without protection, whatever made it.
	for name, s := range map[string]struct{ slug, image string }{
		"loki":         {"loki", "grafana/loki:3.2.1"},
		"prometheus":   {"prometheus", "prom/prometheus:v2"},
		"mailpit":      {"mailpit", "axllent/mailpit:v1"},
		"mailhog":      {"mailhog", "mailhog/mailhog:v1"},
		"redisinsight": {"redisinsight", "redis/redisinsight:2"},
		"typed-in":     {"", "redis/redisinsight:2"},
		"typed-loki":   {"", "registry.example.com/grafana/loki:3"},
		"typed-prom":   {"", "prom/prometheus"},
	} {
		id := add(name, "web", s.slug, s.image, 8025)
		_, err := d.AddTemporary(ctx, id, "", "", caller)
		require.ErrorIs(t, err, domain.ErrProtectionRequired, name)
		info, err := d.Temporary(ctx, id, caller)
		require.NoError(t, err, name)
		require.Equal(t, "required", info.Protection, name)
		user, allowlist := access(id)
		require.Empty(t, user, name)
		require.Empty(t, allowlist, name)
	}

	// With a login: user toft and a password Toft makes, returned once and
	// stored sealed; the config save can't take it off under the address.
	var loki string
	require.NoError(t, db.QueryRow(ctx, `SELECT id::text FROM services WHERE name = 'loki'`).Scan(&loki))
	created, err = d.AddTemporary(ctx, loki, "", domain.ProtectionLogin, caller)
	require.NoError(t, err)
	require.NotNil(t, created.Login)
	require.Equal(t, "toft", created.Login.User)
	require.Len(t, created.Login.Password, 24)
	s, err := m.Get(ctx, loki)
	require.NoError(t, err)
	require.Equal(t, "toft", s.BasicAuthUser)
	require.Equal(t, created.Login.Password, s.BasicAuthPassword)
	var stored string
	require.NoError(t, db.QueryRow(ctx, `SELECT basic_auth_password FROM services WHERE id = $1`, loki).Scan(&stored))
	require.NotContains(t, stored, created.Login.Password, "sealed at rest")
	info, err = d.Temporary(ctx, loki, caller)
	require.NoError(t, err)
	require.Empty(t, info.Protection, "it has its login now")

	_, err = m.UpdateConfig(ctx, loki, service.UpdateConfigInput{Name: "loki", Port: 8025})
	require.ErrorIs(t, err, service.ErrProtectionRequired)
	user, _ := access(loki)
	require.Equal(t, "toft", user, "the refused save changed nothing")
	_, err = m.UpdateConfig(ctx, loki, service.UpdateConfigInput{Name: "loki", Port: 8025, IPAllowlist: []string{"10.0.0.0/8"}})
	require.NoError(t, err, "an allowlist in place of the login is protection too")
	_, err = m.UpdateConfig(ctx, web, service.UpdateConfigInput{Name: "docs", Port: 3000})
	require.NoError(t, err, "an app with a login of its own saves as before")

	// Only from the caller's address: a one-address allowlist, no login.
	var prometheus string
	require.NoError(t, db.QueryRow(ctx, `SELECT id::text FROM services WHERE name = 'prometheus'`).Scan(&prometheus))
	for _, from := range []string{"", "not-an-address", "10.0.0.5", "127.0.0.1", "100.64.0.9", "2001:db8::1", "::1"} {
		_, err = d.AddTemporary(ctx, prometheus, "", domain.ProtectionCallerAddress, from)
		require.ErrorIs(t, err, domain.ErrNoCallerAddress, from)
		info, err := d.Temporary(ctx, prometheus, from)
		require.NoError(t, err)
		require.Empty(t, info.CallerAddress, from)
	}
	_, allowlist := access(prometheus)
	require.Empty(t, allowlist)
	created, err = d.AddTemporary(ctx, prometheus, "", domain.ProtectionCallerAddress, "::ffff:"+caller)
	require.NoError(t, err)
	require.Nil(t, created.Login)
	user, allowlist = access(prometheus)
	require.Empty(t, user)
	require.Equal(t, []string{caller}, allowlist)

	// Protection on a service that has one already is refused: it would
	// replace a login or an allowlist someone set. With its address added,
	// the refusal is the one the read gives: it has one.
	var mailhog string
	require.NoError(t, db.QueryRow(ctx, `SELECT id::text FROM services WHERE name = 'mailhog'`).Scan(&mailhog))
	_, err = m.UpdateConfig(ctx, mailhog, service.UpdateConfigInput{Name: "mailhog", Port: 8025, IPAllowlist: []string{"10.0.0.0/8"}})
	require.NoError(t, err)
	for _, p := range []string{domain.ProtectionLogin, domain.ProtectionCallerAddress} {
		_, err = d.AddTemporary(ctx, mailhog, "", p, caller)
		require.ErrorIs(t, err, domain.ErrProtectionExists, p)
		_, err = d.AddTemporary(ctx, prometheus, "", p, caller)
		require.ErrorIs(t, err, domain.ErrTemporaryExists, p)
	}
	info, err = d.Temporary(ctx, prometheus, caller)
	require.NoError(t, err)
	require.Equal(t, "temporary_exists", info.Reason)

	// An admin tool is offered protection and may go without: Grafana is one.
	grafana := add("grafana", "web", "grafana", "grafana/grafana:11.3.0", 3001)
	info, err = d.Temporary(ctx, grafana, caller)
	require.NoError(t, err)
	require.Equal(t, "offered", info.Protection)
	_, err = d.AddTemporary(ctx, grafana, "", "", caller)
	require.NoError(t, err)

	// A refused add leaves no login behind: two at once on one service, one
	// address and the one login that came back with it.
	var mailpit string
	require.NoError(t, db.QueryRow(ctx, `SELECT id::text FROM services WHERE name = 'mailpit'`).Scan(&mailpit))
	var wg sync.WaitGroup
	results := make([]*domain.Created, 2)
	errs := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = d.AddTemporary(ctx, mailpit, "", domain.ProtectionLogin, caller)
		}()
	}
	wg.Wait()
	won := 0
	if errs[0] != nil {
		won = 1
	}
	require.NoError(t, errs[won])
	assert.True(t, errors.Is(errs[1-won], domain.ErrTemporaryExists) || errors.Is(errs[1-won], domain.ErrProtectionExists), "%v", errs[1-won])
	s, err = m.Get(ctx, mailpit)
	require.NoError(t, err)
	require.Equal(t, results[won].Login.Password, s.BasicAuthPassword, "the login shown is the one in front of it")
	var n int
	require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM domains WHERE service_id = $1`, mailpit).Scan(&n))
	require.Equal(t, 1, n)

	// A name another service took between naming and adding is named
	// again, and the login kept is the one that came back.
	raced := add("raced", "web", "loki", "grafana/loki:3.2.1", 3100)
	created, err = d.AddTemporary(ctx, raced, "", domain.ProtectionLogin, caller)
	require.NoError(t, err)
	require.Equal(t, "raced-production-shop.203-0-113-10.sslip.io", created.Hostname)
	s, err = m.Get(ctx, raced)
	require.NoError(t, err)
	require.Equal(t, created.Login.Password, s.BasicAuthPassword)
}
