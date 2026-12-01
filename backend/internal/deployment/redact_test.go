package deployment

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// textRepo keeps the text a deploy records: its log lines and its errors.
type textRepo struct {
	Repository
	logs, errs []string
}

func (r *textRepo) InsertLog(_ context.Context, _, msg string) (*Log, error) {
	r.logs = append(r.logs, msg)
	return &Log{Message: msg}, nil
}

func (r *textRepo) UpdateStatus(_ context.Context, _ string, _ Status, _, _, errMsg string) (*Deployment, error) {
	r.errs = append(r.errs, errMsg)
	return &Deployment{}, nil
}

func (r *textRepo) RecordRecovery(_ context.Context, _, _, summary string) error {
	r.errs = append(r.errs, summary)
	return nil
}

// A build prints the URL it fetches as the stack wrote it, token included
// (BuildKit's "load git source" line, an HTTP error's query string). What
// a deploy records, its log lines and its error, carries neither.
func TestADeployRecordsNoURLCredentials(t *testing.T) {
	repo := &textRepo{}
	s := NewService(repo, nil, nil, zap.NewNop())
	ctx := context.Background()

	_, err := s.repo.InsertLog(ctx, "d1", "#2 [internal] load git source https://ci:tok3n-user@git.example/x.git#main")
	require.NoError(t, err)
	_, err = s.repo.InsertLog(ctx, "d1", `#2 ERROR: Get "http://10.0.0.1/x.tar.gz?token=tok3n-query": connection refused`)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"#2 [internal] load git source https://git.example/x.git#main",
		`#2 ERROR: Get "http://10.0.0.1/x.tar.gz?…": connection refused`,
	}, repo.logs)

	_, err = s.repo.UpdateStatus(ctx, "d1", StatusFailed, "", "", "compose up: fetch https://ci:tok3n-user@git.example/x.git")
	require.NoError(t, err)
	require.NoError(t, s.repo.RecordRecovery(ctx, "d1", "", `Get "http://10.0.0.1/x.tar.gz?token=tok3n-query"`))
	assert.Equal(t, []string{"compose up: fetch https://git.example/x.git", `Get "http://10.0.0.1/x.tar.gz?…"`}, repo.errs)
}

func (r *textRepo) ListLogs(context.Context, string) ([]Log, error) {
	return []Log{{Message: "load git source https://ci:tok3n-old@git.example/x.git"}}, nil
}

func (r *textRepo) ListLogsAfter(ctx context.Context, id string, _ int64) ([]Log, error) {
	return r.ListLogs(ctx, id)
}

func (r *textRepo) ListLogsFiltered(ctx context.Context, id, _ string) ([]Log, error) {
	return r.ListLogs(ctx, id)
}

func (r *textRepo) GetByID(context.Context, string) (*Deployment, error) {
	return &Deployment{ErrorMsg: "fetch https://ci:tok3n-old@git.example/x.git"}, nil
}

func (r *textRepo) ListByService(context.Context, string) ([]Deployment, error) {
	return []Deployment{{ErrorMsg: "fetch https://ci:tok3n-old@git.example/x.git"}}, nil
}

func (r *textRepo) ListByServicePaginated(ctx context.Context, id string, _ int32, _ *time.Time, _ string) ([]Deployment, error) {
	return r.ListByService(ctx, id)
}

// A deploy an earlier release recorded kept the token: it is read without.
func TestADeployRecordedEarlierIsReadWithoutURLCredentials(t *testing.T) {
	s := NewService(&textRepo{}, nil, nil, zap.NewNop())
	ctx := context.Background()
	var read []any
	for _, list := range []func() ([]Log, error){
		func() ([]Log, error) { return s.repo.ListLogs(ctx, "d1") },
		func() ([]Log, error) { return s.repo.ListLogsAfter(ctx, "d1", 0) },
		func() ([]Log, error) { return s.repo.ListLogsFiltered(ctx, "d1", "git") },
	} {
		logs, err := list()
		require.NoError(t, err)
		read = append(read, logs)
	}
	d, err := s.repo.GetByID(ctx, "d1")
	require.NoError(t, err)
	all, err := s.repo.ListByService(ctx, "s1")
	require.NoError(t, err)
	page, err := s.repo.ListByServicePaginated(ctx, "s1", 10, nil, "")
	require.NoError(t, err)
	read = append(read, d, all, page)
	assert.Len(t, read, 6)
	assert.NotContains(t, fmt.Sprintf("%+v", read), "tok3n")
	assert.Contains(t, fmt.Sprintf("%+v", read), "https://git.example/x.git")
}

// failureText keeps what a failed deploy tells the outside: the commit
// check, the alert and the event.
type failureText struct {
	RepoSource
	told []string
}

func (f *failureText) ReportDeploy(_ context.Context, _, _, _, _, _, description, _ string, _ bool) {
	f.told = append(f.told, description)
}
func (f *failureText) DeployFailed(_, _, errMsg string)    { f.told = append(f.told, errMsg) }
func (f *failureText) Publish(_ string, e DeploymentEvent) { f.told = append(f.told, e.Error) }

// A failed deploy's error goes to a commit check, to the alert channels
// and to every member's event stream, with no credential of a URL in it.
func TestAFailedDeployTellsNobodyAURLsCredentials(t *testing.T) {
	out := &failureText{}
	s := NewService(&textRepo{}, nil, nil, zap.NewNop())
	s.repos, s.alerts, s.eventPublisher = out, out, out

	s.publishFailed(TriggerInput{OrgID: "o1", ServiceID: "s1", RepositoryID: "r1", CommitSHA: "abc"}, "d1",
		"compose up: fetch https://ci:tok3n-user@git.example/x.git")

	want := "compose up: fetch https://git.example/x.git"
	assert.Equal(t, []string{want, want, want}, out.told)
}

// A service without a repository has none, not a wrapper around nothing.
func TestNewServiceWithoutARepository(t *testing.T) {
	assert.Nil(t, NewService(nil, nil, nil, zap.NewNop()).repo)
}
