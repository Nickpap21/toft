package preview

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

type ownsAll struct{}

func (ownsAll) CheckOwnership(context.Context, string, string) (bool, error) { return true, nil }

// A pull request's number is an int4. 4294967297 (2³² + 1) narrows to 1, so
// it is refused where it is read, never handed on as another pull request's.
func TestPullNumberFitsTheColumn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const big = "4294967297"
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Params = gin.Params{{Key: "projectID", Value: "p1"}, {Key: "pullNumber", Value: big}}
	h := &Handler{projects: ownsAll{}, log: zap.NewNop()}
	if n, ok := h.pull(c); ok || w.Code != http.StatusNotFound {
		t.Errorf("pull request %s: %d %v, status %d", big, n, ok, w.Code)
	}
}
