package code

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// A pull request's number is an int4. 4294967297 (2³² + 1) narrows to 1, so
// it is refused where it is read, never handed on as another pull request's.
func TestPullNumbersFitTheColumn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const big = "4294967297"
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "pullNumber", Value: big}}
	if n, ok := pullNumber(c); ok || w.Code != http.StatusNotFound {
		t.Errorf("pull request %s: %d %v, status %d", big, n, ok, w.Code)
	}
	cursor := base64.RawURLEncoding.EncodeToString([]byte("n" + big))
	if n, err := parseNumberCursor(cursor); !errors.Is(err, ErrBadCursor) {
		t.Errorf("a cursor of %s: %d %v", big, n, err)
	}
}
