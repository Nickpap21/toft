package doc

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// int4 fails the test when the repository is asked for a version its int4
// column can't hold: Postgres would be asked for another version's row.
type int4 struct {
	Repository
	t *testing.T
}

func (r int4) Version(ctx context.Context, pageID string, version int) (*VersionDetail, error) {
	if version > math.MaxInt32 {
		r.t.Errorf("the repository was asked for version %d", version)
	}
	return r.Repository.Version(ctx, pageID, version)
}

// A version's number is an int4. 4294967297 (2³² + 1) narrows to 1, so it is
// refused where it is read, never handed on as another version's.
func TestVersionNumbersFitTheColumn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const big = "4294967297"
	var ran, actions []string
	svc := NewService(int4{newFake(), t}, fakeKeys{}, fakeChanges{}, fakeExec{&ran}, zap.NewNop())
	ctx := context.Background()
	page, err := svc.Create(ctx, "o1", "p1", "dev", CreateInput{Title: "Restore"})
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Set("orgID", "o1")
	c.Params = gin.Params{{Key: "projectID", Value: "p1"}, {Key: "pageID", Value: page.ID}, {Key: "version", Value: big}}
	NewHandler(svc, projectsIn{"p1": "o1"}, audits{&actions}, zap.NewNop()).version(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("version %s: status %d", big, w.Code)
	}

	if _, _, err := svc.Versions(ctx, "p1", page.ID, big, 10); !errors.Is(err, ErrBadCursor) {
		t.Errorf("a cursor of %s: %v", big, err)
	}
}
