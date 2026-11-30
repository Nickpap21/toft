package code

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/gitstore"
	"github.com/Nickpap21/toft/backend/pkg/crypto"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// The audit log, every member's to read, keeps a webhook's host, never its
// URL, which the webhook routes show owners alone: a chat's incoming-webhook
// URL is the key that posts to it.
func TestAuditKeepsAWebhooksHostOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &fakeRepo{
		stored: []StoredRepo{{ID: testRepoID, Name: "shop", OrgSlug: "acme", CreatedAt: time.Now()}},
		items:  map[string][]StoredItem{},
	}
	svc := NewService(repo, gitstore.NewClient(filepath.Join(t.TempDir(), "none.sock")), fakeMembers{"own": {"o1": "owner"}},
		func() string { return "panel.test" }, 2222, zap.NewNop()).WithEgress(nil, crypto.NewKeys("test-encryption-key-32-bytes-long!!", ""))
	audit := &fakeAudit{}
	g := gin.New()
	NewHandler(svc, projectsIn{"p1": "o1"}, audit, zap.NewNop()).RegisterRoutes(g.Group("/api/v1", func(c *gin.Context) {
		c.Set("userID", "own")
		c.Set("orgID", "o1")
		c.Set("memberRole", "owner")
		c.Next()
	}))
	base := "/api/v1/projects/p1/repositories/" + testRepoID + "/webhooks"
	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		g.ServeHTTP(rec, req)
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	st, out := call("POST", base, map[string]any{"url": "https://chat.example.com/hooks/T0/B0/s3cr3t", "events": []string{"push"}})
	if st != http.StatusCreated {
		t.Fatalf("create: %d %v", st, out)
	}
	id, _ := out["data"].(map[string]any)["id"].(string)
	if st, out := call("PATCH", base+"/"+id, map[string]any{"url": "https://chat.example.com/hooks/T0/B0/an0ther"}); st != http.StatusOK {
		t.Fatalf("update: %d %v", st, out)
	}
	if st, out := call("DELETE", base+"/"+id, nil); st != http.StatusNoContent {
		t.Fatalf("delete: %d %v", st, out)
	}
	if len(audit.entries) != 3 {
		t.Fatalf("audit entries: %v", audit.entries)
	}
	for _, e := range audit.entries {
		if strings.Contains(e, "/hooks/") || !strings.Contains(e, `"chat.example.com"`) {
			t.Errorf("an audit entry keeps more of the URL than its host: %s", e)
		}
	}
}
