package service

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
)

// addressedRepo is a service with a temporary address.
type addressedRepo struct{ fakeRepo }

func (addressedRepo) HasTemporaryAddress(context.Context, string) (bool, error) { return true, nil }

// A save that would leave a service with no login of its own open under
// its temporary address is refused: 409 protection_required, saying what
// to do first, and nothing is saved (plan 2026-12-09).
func TestHandler_ProtectionStaysUnderATemporaryAddress(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &addressedRepo{fakeRepo{svc: &Service{
		ID: "svc-1", EnvironmentID: "env-a", Name: "loki", SourceType: SourceTypeDockerImage, AddonSlug: "loki",
		DockerImage: "grafana/loki:3.2.1", Port: 3100, BasicAuthUser: "toft", BasicAuthPassword: "s3cret", MemoryLimit: "512m",
	}}}
	h := NewHandler(NewServiceManager(repo, zap.NewNop()), nil, orgEnvs{}, &auditLog{}, nil, zap.NewNop())
	r := gin.New()
	g := r.Group("/api/v1")
	g.Use(func(c *gin.Context) { c.Set("orgID", "org-a"); c.Set("memberRole", "developer"); c.Next() })
	h.RegisterRoutes(g)
	put := func(body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/services/svc-1/config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
		return w.Code, out
	}

	code, body := put(`{"basic_auth_user":""}`)
	require.Equal(t, http.StatusConflict, code, body)
	assert.Equal(t, "protection_required", body["code"])
	assert.True(t, strings.HasPrefix(body["error"].(string), "Remove the temporary address first"), body["error"])
	assert.Zero(t, repo.updated)

	// Another setting, or an allowlist in the login's place, saves.
	for _, ok := range []string{`{"start_command":"-config.file=/etc/loki/local-config.yaml"}`, `{"basic_auth_user":"","ip_allowlist":["198.51.100.24"]}`} {
		code, body = put(ok)
		assert.Equal(t, http.StatusOK, code, "%s: %v", ok, body)
	}
}
