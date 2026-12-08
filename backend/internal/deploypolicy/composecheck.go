package deploypolicy

import (
	"errors"
	"time"

	"github.com/Nickpap21/toft/backend/internal/composespec"
)

// ErrCheckRunning: Check now is already running for the service.
var ErrCheckRunning = errors.New("a check of this service's compose file is already running")

// Check now's states.
const (
	CheckRunning = "checking"
	CheckFailed  = "failed"
	CheckRefused = "refused"
)

// ComposeCheckRun is Check now running, failed before CheckComposeRepo
// could record a check (the repository couldn't be fetched), or refused by
// the policy as a deploy would be, with the violations that refuse it (the
// last check keeps only those an operator could grant). The panel process
// keeps it: a restart forgets it, and stops the check with it.
type ComposeCheckRun struct {
	State      string      `json:"state"`
	StartedAt  time.Time   `json:"started_at"`
	Error      string      `json:"error"`
	Violations []Violation `json:"violations"`
}

// StartComposeCheck marks a check of the service running, or refuses with
// ErrCheckRunning. done ends it: nil when the check was recorded and the
// policy allows the file, the decision's error when it refuses it, otherwise
// why it couldn't run; the service's policy shows either until the next one.
func (s *Service) StartComposeCheck(serviceID string) (ComposeCheckRun, func(error), error) {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	if s.runs[serviceID].State == CheckRunning {
		return ComposeCheckRun{}, nil, ErrCheckRunning
	}
	run := ComposeCheckRun{State: CheckRunning, StartedAt: s.now(), Violations: []Violation{}}
	s.runs[serviceID] = run
	return run, func(err error) {
		s.runsMu.Lock()
		defer s.runsMu.Unlock()
		if err == nil {
			delete(s.runs, serviceID)
			return
		}
		run.State, run.Error = CheckFailed, err.Error()
		if ve := (*composespec.ViolationsError)(nil); errors.As(err, &ve) {
			run.State = CheckRefused
			if ve.Violations != nil {
				run.Violations = ve.Violations
			}
		}
		s.runs[serviceID] = run
	}, nil
}

func (s *Service) composeCheck(serviceID string) *ComposeCheckRun {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	r, ok := s.runs[serviceID]
	if !ok {
		return nil
	}
	return &r
}
