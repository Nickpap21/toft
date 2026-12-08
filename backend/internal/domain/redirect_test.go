package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/Nickpap21/toft/backend/internal/testdb"
)

type auditEntry struct {
	action string
	detail map[string]any
}

type auditLog struct{ entries []auditEntry }

func (a *auditLog) WriteAuditLogDetail(_ context.Context, _, _, action, _ string, detail map[string]any) {
	a.entries = append(a.entries, auditEntry{action, detail})
}

// A refusal answers the rule's own sentence, whatever wrapped it on the
// way up: never the name of a query.
func TestRefusalDoesNotNameTheQuery(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	require.True(t, refuseRedirect(c, fmt.Errorf("SaveNewDomain: %w", ErrRedirectTargetInvalid)))
	assert.Contains(t, w.Body.String(), ErrRedirectTargetInvalid.Error())
	assert.NotContains(t, w.Body.String(), "SaveNewDomain")
}

// Each refusal of the redirect rules is a stable code; the database keeps
// targets in the service and refuses deleting one others redirect to, and
// a service's delete still removes both (plan 2026-12-02-domain-redirects).
func TestRedirects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.New(t)
	ctx := context.Background()
	var web, api string
	require.NoError(t, db.QueryRow(ctx, `WITH u AS (INSERT INTO users (email, name, password_hash) VALUES ('dev@toft.test', 'Dev', 'x') RETURNING id),
		p AS (INSERT INTO projects (user_id, name) SELECT id, 'Shop' FROM u RETURNING id),
		e AS (INSERT INTO environments (project_id, name) SELECT id, 'production' FROM p RETURNING id),
		s AS (INSERT INTO services (environment_id, name, type, source_type, port) SELECT id, n, 'web', 'docker-image', 80 FROM e, (VALUES ('web'), ('api')) v(n) RETURNING id, name)
		SELECT (SELECT id::text FROM s WHERE name = 'web'), (SELECT id::text FROM s WHERE name = 'api')`).Scan(&web, &api))

	audit := &auditLog{}
	r := gin.New()
	g := r.Group("/api/v1")
	g.Use(func(c *gin.Context) { c.Set("orgID", "org-1"); c.Set("memberRole", "developer"); c.Next() })
	NewHandler(NewService(NewPostgresRepository(db), routing{port: 80}, zap.NewNop()), nil, ownAll{}, zap.NewNop()).WithAudit(audit).RegisterRoutes(g)
	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body)))
		var out map[string]any
		if w.Body.Len() > 0 {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
		}
		return w.Code, out
	}
	add := func(service, body string) (int, map[string]any) {
		return call(http.MethodPost, "/services/"+service+"/domains", body)
	}
	id := func(service, hostname string) string {
		t.Helper()
		code, out := add(service, `{"hostname":"`+hostname+`"}`)
		require.Equal(t, http.StatusCreated, code, "%v", out)
		return out["data"].(map[string]any)["id"].(string)
	}
	code := func(out map[string]any) string {
		if d, ok := out["data"].(map[string]any); ok {
			s, _ := d["code"].(string)
			return s
		}
		return ""
	}

	apex := id(web, "shop.example.com")
	other := id(web, "b.example.com")
	wild := id(web, "*.w.example.com")
	temp := id(web, "web.203-0-113-10.sslip.io")
	foreign := id(api, "api.example.com")

	// www → apex, permanent by default.
	st, out := add(web, `{"hostname":"www.shop.example.com","redirect_to":"`+apex+`"}`)
	require.Equal(t, http.StatusCreated, st, "%v", out)
	www := out["data"].(map[string]any)
	assert.Equal(t, apex, www["redirect_to"])
	assert.Equal(t, true, www["redirect_permanent"])
	wwwID := www["id"].(string)

	st, out = add(web, `{"hostname":"old.shop.example.com","redirect_to":"`+apex+`","redirect_permanent":false}`)
	require.Equal(t, http.StatusCreated, st, "%v", out)
	assert.Equal(t, false, out["data"].(map[string]any)["redirect_permanent"])

	recorded := len(audit.entries)
	for _, c := range []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{"wildcard source", http.MethodPost, "/services/" + web + "/domains", `{"hostname":"*.x.example.com","redirect_to":"` + apex + `"}`, 400, "redirect_wildcard"},
		{"wildcard target", http.MethodPost, "/services/" + web + "/domains", `{"hostname":"c.example.com","redirect_to":"` + wild + `"}`, 400, "redirect_wildcard"},
		{"temporary source", http.MethodPost, "/services/" + web + "/domains", `{"hostname":"web-2.203-0-113-10.sslip.io","redirect_to":"` + apex + `"}`, 400, "redirect_temporary"},
		{"temporary target", http.MethodPost, "/services/" + web + "/domains", `{"hostname":"d.example.com","redirect_to":"` + temp + `"}`, 400, "redirect_temporary"},
		{"another service's target", http.MethodPost, "/services/" + web + "/domains", `{"hostname":"e.example.com","redirect_to":"` + foreign + `"}`, 400, "redirect_target_invalid"},
		{"no such target", http.MethodPost, "/services/" + web + "/domains", `{"hostname":"f.example.com","redirect_to":"not-an-id"}`, 400, "redirect_target_invalid"},
		{"target redirects", http.MethodPost, "/services/" + web + "/domains", `{"hostname":"g.example.com","redirect_to":"` + wwwID + `"}`, 409, "redirect_chain"},
		{"to itself", http.MethodPatch, "/services/" + web + "/domains/" + apex, `{"redirect_to":"` + apex + `"}`, 400, "redirect_loop"},
		{"back to its source", http.MethodPatch, "/services/" + web + "/domains/" + apex, `{"redirect_to":"` + wwwID + `"}`, 409, "redirect_loop"},
		{"names redirect to the source", http.MethodPatch, "/services/" + web + "/domains/" + apex, `{"redirect_to":"` + other + `"}`, 409, "redirect_chain"},
		{"wildcard source, patched", http.MethodPatch, "/services/" + web + "/domains/" + wild, `{"redirect_to":"` + other + `"}`, 400, "redirect_wildcard"},
		{"another service's domain", http.MethodPatch, "/services/" + api + "/domains/" + wwwID, `{"redirect_to":null}`, 404, ""},
		{"a target can't go", http.MethodDelete, "/services/" + web + "/domains/" + apex, ``, 409, "domain_is_redirect_target"},
	} {
		st, out := call(c.method, c.path, c.body)
		assert.Equal(t, c.status, st, "%s: %v", c.name, out)
		assert.Equal(t, c.code, code(out), c.name)
	}
	assert.Len(t, audit.entries, recorded, "a refusal records nothing")

	// Serve the app, then the other way round, temporarily.
	st, out = call(http.MethodPatch, "/services/"+web+"/domains/"+wwwID, `{"redirect_to":null}`)
	require.Equal(t, http.StatusOK, st, "%v", out)
	assert.Nil(t, out["data"].(map[string]any)["redirect_to"])
	assert.Equal(t, auditEntry{"service.domain_redirect_changed", map[string]any{"hostname": "www.shop.example.com", "redirect_to_hostname": nil, "permanent": true}}, audit.entries[len(audit.entries)-1])
	_, err := db.Exec(ctx, `DELETE FROM domains WHERE hostname = 'old.shop.example.com'`)
	require.NoError(t, err)
	st, out = call(http.MethodPatch, "/services/"+web+"/domains/"+apex, `{"redirect_to":"`+wwwID+`","redirect_permanent":false}`)
	require.Equal(t, http.StatusOK, st, "%v", out)
	assert.Equal(t, wwwID, out["data"].(map[string]any)["redirect_to"])
	assert.Equal(t, false, out["data"].(map[string]any)["redirect_permanent"])
	assert.Equal(t, auditEntry{"service.domain_redirect_changed", map[string]any{"hostname": "shop.example.com", "redirect_to_hostname": "www.shop.example.com", "permanent": false}}, audit.entries[len(audit.entries)-1])

	// The lists carry it.
	st, out = call(http.MethodGet, "/services/"+web+"/domains", ``)
	require.Equal(t, http.StatusOK, st)
	for _, d := range out["data"].([]any) {
		d := d.(map[string]any)
		if d["id"] == apex {
			assert.Equal(t, wwwID, d["redirect_to"])
		}
	}

	// The database's own: a target in another service is impossible, and a
	// service's delete removes source and target together.
	_, err = db.Exec(ctx, `UPDATE domains SET redirect_to = $1 WHERE id = $2`, foreign, other)
	require.Error(t, err, "the composite foreign key keeps targets in the service")
	_, err = db.Exec(ctx, `UPDATE domains SET redirect_to = id WHERE id = $1`, other)
	require.Error(t, err, "the CHECK refuses a domain redirecting to itself")
	_, err = db.Exec(ctx, `DELETE FROM services WHERE id = $1`, web)
	require.NoError(t, err, "the service's cascade deletes source and target in one statement")
}

func TestViewersCannotRedirect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	owner := &denyAll{}
	r := gin.New()
	g := r.Group("/api/v1")
	g.Use(func(c *gin.Context) { c.Set("orgID", "org-1"); c.Set("memberRole", "viewer"); c.Next() })
	NewHandler(nil, nil, owner, zap.NewNop()).RegisterRoutes(g)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/api/v1/services/s1/domains/d1", strings.NewReader(`{"redirect_to":null}`)))
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Zero(t, owner.checks)
}

// A redirect change waits for another on the same service and then sees
// what it added: without the service's lock, apex could start redirecting
// while a new name redirects to it, a chain.
func TestRedirectLockSeesConcurrentInsert(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	var web, apex, other string
	require.NoError(t, db.QueryRow(ctx, `WITH u AS (INSERT INTO users (email, name, password_hash) VALUES ('dev@toft.test', 'Dev', 'x') RETURNING id),
		p AS (INSERT INTO projects (user_id, name) SELECT id, 'Shop' FROM u RETURNING id),
		e AS (INSERT INTO environments (project_id, name) SELECT id, 'production' FROM p RETURNING id),
		s AS (INSERT INTO services (environment_id, name, type, source_type, port) SELECT id, 'web', 'web', 'docker-image', 80 FROM e RETURNING id),
		d AS (INSERT INTO domains (service_id, hostname) SELECT id, h FROM s, (VALUES ('shop.example.com'), ('b.example.com')) v(h) RETURNING id, hostname)
		SELECT (SELECT id::text FROM s), (SELECT id::text FROM d WHERE hostname = 'shop.example.com'), (SELECT id::text FROM d WHERE hostname = 'b.example.com')`).Scan(&web, &apex, &other))
	svc := NewService(NewPostgresRepository(db), routing{port: 80}, zap.NewNop())

	tx, err := db.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	_, err = tx.Exec(ctx, `SELECT id FROM services WHERE id = $1 FOR NO KEY UPDATE`, web)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO domains (service_id, hostname, redirect_to) VALUES ($1, 'www.shop.example.com', $2)`, web, apex)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, _, err := svc.SetRedirect(ctx, web, apex, RedirectInput{RedirectTo: &other})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("SetRedirect didn't wait for the other change: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-done:
		require.ErrorIs(t, err, ErrRedirectChain, "it sees the name added while it waited")
	case <-time.After(10 * time.Second):
		t.Fatal("SetRedirect still waits after the other change committed")
	}
}

// The database refuses a chain whatever the application checked (0090): a
// redirect to a name that redirects, and a redirect set on a name others
// redirect to.
func TestTheDatabaseRefusesAChain(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	var apex, www, other string
	require.NoError(t, db.QueryRow(ctx, `WITH u AS (INSERT INTO users (email, name, password_hash) VALUES ('dev@toft.test', 'Dev', 'x') RETURNING id),
		p AS (INSERT INTO projects (user_id, name) SELECT id, 'Shop' FROM u RETURNING id),
		e AS (INSERT INTO environments (project_id, name) SELECT id, 'production' FROM p RETURNING id),
		s AS (INSERT INTO services (environment_id, name, type, source_type, port) SELECT id, 'web', 'web', 'docker-image', 80 FROM e RETURNING id),
		d AS (INSERT INTO domains (service_id, hostname) SELECT id, h FROM s, (VALUES ('shop.example.com'), ('www.shop.example.com'), ('b.example.com')) v(h) RETURNING id, hostname)
		SELECT (SELECT id::text FROM d WHERE hostname = 'shop.example.com'), (SELECT id::text FROM d WHERE hostname = 'www.shop.example.com'), (SELECT id::text FROM d WHERE hostname = 'b.example.com')`).Scan(&apex, &www, &other))
	redirect := func(id, to string) error {
		_, err := db.Exec(ctx, `UPDATE domains SET redirect_to = $2 WHERE id = $1`, id, to)
		return err
	}
	refused := func(err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		assert.Equal(t, "23503", pgErr.Code)
		assert.Equal(t, "domains_redirect_to_fkey", pgErr.ConstraintName)
	}
	require.NoError(t, redirect(www, apex))

	refused(redirect(other, www)) // to a name that redirects
	_, err := db.Exec(ctx, `INSERT INTO domains (service_id, hostname, redirect_to) SELECT service_id, 'c.example.com', id FROM domains WHERE id = $1`, www)
	refused(err)
	refused(redirect(apex, other)) // a name others redirect to

	// Once www serves again, the apex may redirect.
	_, err = db.Exec(ctx, `UPDATE domains SET redirect_to = NULL WHERE id = $1`, www)
	require.NoError(t, err)
	require.NoError(t, redirect(apex, other))
}
