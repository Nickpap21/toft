package issue

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/Nickpap21/toft/backend/pkg/respond"
)

// int4 fails the test when the repository is asked for a number its int4
// column can't hold: Postgres would be asked for another row's.
type int4 struct {
	Repository
	t *testing.T
}

func (r int4) IssueByKey(ctx context.Context, orgID, key string, number int) (string, error) {
	if number > math.MaxInt32 {
		r.t.Errorf("the repository was asked for issue %d", number)
	}
	return r.Repository.IssueByKey(ctx, orgID, key, number)
}

func (r int4) CycleByNumber(ctx context.Context, orgID string, number int) (*StoredCycle, error) {
	if number > math.MaxInt32 {
		r.t.Errorf("the repository was asked for cycle %d", number)
	}
	return r.Repository.CycleByNumber(ctx, orgID, number)
}

// An issue's number, a cycle's number and a list cursor's rank are int4.
// 4294967297 (2³² + 1) narrows to 1, so each is refused where it is read,
// never handed on as another row's: a PATCH of cycle 4294967297 renamed
// cycle 1.
func TestNumbersFitTheirColumns(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const big = "4294967297"
	for name, parse := range map[string]func(*gin.Context) (int, bool){"issueNumber": number, "cycleNumber": cycleNumber} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: name, Value: big}}
		if n, ok := parse(c); ok || w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %v, status %d", name, big, n, ok, w.Code)
		}
	}

	svc := NewService(int4{newFake(), t}, fakeCode{}, zap.NewNop())
	ctx := context.Background()
	if _, err := svc.byKey(ctx, "o1", "VLB-"+big); !errors.Is(err, ErrIssueNotFound) {
		t.Errorf("the key VLB-%s: %v", big, err)
	}
	if _, err := svc.cycleFor(ctx, &Project{ID: "p1", OrgID: "o1", Cycles: true}, TypeRef{}, math.MaxInt32+2); !errors.Is(err, ErrBadCycle) {
		t.Errorf("an issue's cycle above an int4: %v", err)
	}
	lq, err := Query("p1", "dev", "", "", "", "", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.List(ctx, lq, respond.Cursor(time.Now(), big+":i1"), 50); !errors.Is(err, ErrBadCursor) {
		t.Errorf("a cursor with the rank %s: %v", big, err)
	}
}
