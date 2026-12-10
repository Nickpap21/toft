package domain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/Nickpap21/toft/backend/pkg/config"
)

// tempRouting is a service a temporary address is asked for: what it is
// named or refused with, and the address its allowlist was set to.
type tempRouting struct {
	routing
	err     error
	allowed []string
}

func (r *tempRouting) TemporaryAddress(context.Context, string) (TemporaryTarget, error) {
	return r.temporary, r.err
}
func (r *tempRouting) SetAllowlist(_ context.Context, _, address string) error {
	r.allowed = append(r.allowed, address)
	return nil
}

// checkedRepo runs Create's check on its domains, as the real one does
// under the lock.
type checkedRepo struct{ memRepo }

func (r *checkedRepo) Create(ctx context.Context, serviceID, createdBy string, in CreateInput, check func([]Domain) error) (*Domain, error) {
	if check != nil {
		if err := check(r.domains); err != nil {
			return nil, err
		}
	}
	return r.memRepo.Create(ctx, serviceID, createdBy, in, check)
}

type sameTx struct{}

func (sameTx) InTx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }

// temporaryRouter is the domain routes as the server mounts them for role,
// behind the default trusted proxies.
func temporaryRouter(t *testing.T, role string, services *tempRouting, repo Repository, audit AuditWriter) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(config.DefaultTrustedProxies))
	g := r.Group("/api/v1")
	g.Use(func(c *gin.Context) {
		c.Set("orgID", "org-1")
		c.Set("userID", "u1")
		c.Set("memberRole", role)
		c.Next()
	})
	svc := NewService(repo, services, zap.NewNop())
	svc.WithTransactor(sameTx{})
	NewHandler(svc, nil, ownAll{}, zap.NewNop()).WithAudit(audit).RegisterRoutes(g)
	return r
}

// Each refusal of a temporary address has its code (plan 2026-12-09), and
// a service with no port its own on any domain.
func TestTemporaryAddressRefusalCodes(t *testing.T) {
	const name = "docs-production-shop.203-0-113-10.sslip.io"
	for _, c := range []struct {
		name     string
		services tempRouting
		domains  []Domain
		body     string
		status   int
		code     string
	}{
		{"a hostname with it", tempRouting{}, nil, `{"temporary":true,"hostname":"app.example.com"}`, 400, "temporary_takes_no_hostname"},
		{"a redirect with it", tempRouting{}, nil, `{"temporary":true,"redirect_to":"d1"}`, 400, "temporary_takes_no_hostname"},
		{"protection without it", tempRouting{routing: routing{port: 80}}, nil, `{"hostname":"app.example.com","protection":"login"}`, 400, "protection_needs_temporary"},
		{"a protection Toft doesn't have", tempRouting{}, nil, `{"temporary":true,"protection":"vpn"}`, 400, ""},
		{"neither a hostname nor temporary", tempRouting{routing: routing{port: 80}}, nil, `{}`, 400, ""},
		{"no HTTP port", tempRouting{err: ErrNoHTTPPort}, nil, `{"temporary":true}`, 409, "no_http_port"},
		{"no public address", tempRouting{}, nil, `{"temporary":true}`, 409, "no_public_address"},
		{"no login of its own", tempRouting{routing: routing{temporary: TemporaryTarget{Hostname: name, Protection: ProtectionRequired}}}, nil, `{"temporary":true}`, 409, "protection_required"},
		{"protected already", tempRouting{routing: routing{temporary: TemporaryTarget{Hostname: name, Protected: true}}}, nil, `{"temporary":true,"protection":"login"}`, 409, "protection_exists"},
		{"one already", tempRouting{routing: routing{temporary: TemporaryTarget{Hostname: name}}}, []Domain{{ID: "d1", Hostname: "docs.198-51-100-7.sslip.io"}}, `{"temporary":true}`, 409, "temporary_exists"},
		{"a real domain, no port", tempRouting{}, nil, `{"hostname":"app.example.com"}`, 409, "no_port"},
		{"not over HTTPS", tempRouting{}, nil, `{"temporary":true,"tls_enabled":false}`, 400, "temporary_takes_no_options"},
		{"a kind of redirect with it", tempRouting{}, nil, `{"temporary":true,"redirect_permanent":false}`, 400, "temporary_takes_no_options"},
		{"protected already, and one already", tempRouting{routing: routing{temporary: TemporaryTarget{Hostname: name, Protected: true}}}, []Domain{{ID: "d1", Hostname: "docs.198-51-100-7.sslip.io"}}, `{"temporary":true,"protection":"login"}`, 409, "temporary_exists"},
		// A name under sslip.io typed in follows the same rules.
		{"typed, no login of its own", tempRouting{routing: routing{port: 80, temporary: TemporaryTarget{Protection: ProtectionRequired}}}, nil, `{"hostname":"loki.203-0-113-10.sslip.io"}`, 409, "protection_required"},
		{"typed, no HTTP port", tempRouting{routing: routing{port: 5432}, err: ErrNoHTTPPort}, nil, `{"hostname":"db.203-0-113-10.sslip.io"}`, 409, "no_http_port"},
		{"typed, one already", tempRouting{routing: routing{port: 80}}, []Domain{{ID: "d1", Hostname: "docs.198-51-100-7.sslip.io"}}, `{"hostname":"web.203-0-113-10.sslip.io"}`, 409, "temporary_exists"},
		{"a preview's copy", tempRouting{routing: routing{port: 80, preview: true}}, nil, `{"hostname":"app.example.com"}`, 409, "preview_service"},
		{"a preview's copy, temporary", tempRouting{routing: routing{preview: true, temporary: TemporaryTarget{Hostname: name}}}, nil, `{"temporary":true}`, 409, "preview_service"},
	} {
		audit := &auditLog{}
		r := temporaryRouter(t, "developer", &c.services, &checkedRepo{memRepo{domains: c.domains}}, audit)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/services/s1/domains", strings.NewReader(c.body)))
		assert.Equal(t, c.status, w.Code, "%s: %s", c.name, w.Body)
		var body struct {
			Data struct {
				Code string `json:"code"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), c.name)
		assert.Equal(t, c.code, body.Data.Code, "%s: %s", c.name, w.Body)
		assert.Empty(t, audit.entries, "%s: a refusal is no change", c.name)
	}
}

// The login comes back once, with the address, and the audit log names
// what changed without the password.
func TestTemporaryAddressWithALogin(t *testing.T) {
	const name = "loki-production-shop.203-0-113-10.sslip.io"
	audit := &auditLog{}
	services := &tempRouting{routing: routing{temporary: TemporaryTarget{Hostname: name, Protection: ProtectionRequired}}}
	r := temporaryRouter(t, "developer", services, &checkedRepo{}, audit)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/services/s1/domains", strings.NewReader(`{"temporary":true,"protection":"login"}`)))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var body struct {
		Data Created `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, name, body.Data.Hostname)
	assert.Equal(t, &Login{User: "toft", Password: "generated"}, body.Data.Login)

	require.Len(t, audit.entries, 2)
	assert.Equal(t, "service.settings_changed", audit.entries[0].action)
	assert.Equal(t, map[string]any{"fields": []string{"basic_auth_user", "basic_auth_password"}}, audit.entries[0].detail)
	assert.Equal(t, "service.domain_added", audit.entries[1].action)
	logged, err := json.Marshal(audit.entries[1].detail)
	require.NoError(t, err)
	assert.NotContains(t, string(logged), "generated")
}

// "Only from my address" allows the address the server saw, never one the
// client wrote: a header from a peer that isn't a trusted proxy is ignored,
// and behind the panel's proxy only the entry the proxy added counts, not
// what the client put to its left. An address that isn't a public IPv4 one
// is refused instead of allowed.
func TestTemporaryAddressCallerIsNeverClientSupplied(t *testing.T) {
	const (
		name    = "grafana-production-shop.203-0-113-10.sslip.io"
		client  = "198.51.100.24"
		spoofed = "203.0.113.99"
		traefik = "172.18.0.2:41234"
	)
	for _, c := range []struct {
		name, peer string
		headers    map[string]string
		want       string // "" refuses with no_caller_address
	}{
		{"a direct client's own header", client + ":5555", map[string]string{"X-Forwarded-For": spoofed}, client},
		{"a direct client's X-Real-IP", client + ":5555", map[string]string{"X-Real-IP": spoofed}, client},
		{"a direct client's Forwarded", client + ":5555", map[string]string{"Forwarded": "for=" + spoofed}, client},
		{"through the proxy", traefik, map[string]string{"X-Forwarded-For": client}, client},
		{"the client's entry left of the proxy's", traefik, map[string]string{"X-Forwarded-For": spoofed + ", " + client}, client},
		{"a body can't name it", client + ":5555", nil, client},
		// The panel's Traefik drops a client's own X-Forwarded-For (it trusts
		// no peer's), so a client inside the trusted ranges arrives as itself.
		{"a client on a private network", traefik, map[string]string{"X-Forwarded-For": "10.0.0.7"}, ""},
		{"a client over IPv6", traefik, map[string]string{"X-Forwarded-For": "2001:db8::7"}, ""},
	} {
		services := &tempRouting{routing: routing{temporary: TemporaryTarget{Hostname: name, Protection: ProtectionOffered}}}
		r := temporaryRouter(t, "developer", services, &checkedRepo{}, nil)
		send := func(method, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.RemoteAddr = c.peer
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			return w
		}

		w := send(http.MethodGet, "/api/v1/services/s1/domains/temporary", "")
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", c.name, w.Body)
		var info struct {
			Data TemporaryInfo `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &info), c.name)
		assert.Equal(t, TemporaryInfo{Hostname: name, Protection: ProtectionOffered, CallerAddress: c.want}, info.Data, c.name)

		w = send(http.MethodPost, "/api/v1/services/s1/domains",
			`{"temporary":true,"protection":"caller_address","caller_address":"`+spoofed+`","address":"`+spoofed+`"}`)
		if c.want == "" {
			assert.Equal(t, http.StatusConflict, w.Code, "%s: %s", c.name, w.Body)
			assert.Contains(t, w.Body.String(), `"code":"no_caller_address"`, c.name)
			assert.Empty(t, services.allowed, c.name)
			continue
		}
		require.Equal(t, http.StatusCreated, w.Code, "%s: %s", c.name, w.Body)
		assert.Equal(t, []string{c.want}, services.allowed, c.name)
	}
}

// Every member sees what a temporary address would be, viewers included;
// another workspace's service is unknown.
func TestTemporaryAddressIsReadByEveryMember(t *testing.T) {
	services := &tempRouting{err: ErrNoHTTPPort}
	r := temporaryRouter(t, "viewer", services, &checkedRepo{}, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/services/s1/domains/temporary", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"hostname":"","reason":"no_http_port","protection":"","caller_address":"192.0.2.1"}`, string(dataOf(t, w.Body.Bytes())))

	gin.SetMode(gin.TestMode)
	other := gin.New()
	g := other.Group("/api/v1")
	g.Use(func(c *gin.Context) { c.Set("orgID", "org-2"); c.Set("memberRole", "owner"); c.Next() })
	NewHandler(NewService(&checkedRepo{}, services, zap.NewNop()), nil, &denyAll{}, zap.NewNop()).RegisterRoutes(g)
	w = httptest.NewRecorder()
	other.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/services/s1/domains/temporary", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func dataOf(t *testing.T, body []byte) json.RawMessage {
	t.Helper()
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &envelope))
	return envelope.Data
}
