package deploypolicy

import (
	"context"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"
)

// ComposeStack is a compose stack on Needs you: the keys no grant of its
// project allows, or NotChecked.
type ComposeStack struct {
	ServiceID   string `json:"service_id"`
	Service     string `json:"service"`
	ProjectID   string `json:"project_id"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	OrgID       string `json:"org_id"`
	Org         string `json:"org"`
	// FromRepository: Check now can check it.
	FromRepository bool     `json:"from_repository"`
	NotChecked     bool     `json:"not_checked"`
	Keys           []string `json:"keys"`
}

// ReviewStack is a compose stack with its last check, nil without one.
type ReviewStack struct {
	Stack ComposeStack
	Last  *LastCheck
}

// findings are a compose stack's allowlist findings as its last check
// recorded them, and false when this release's allowlist didn't make that
// check: no row, one from before the allowlist or of another version, or
// one of the other kind of stack (it moved to or from a repository since).
func (s *Service) findings(fromRepo bool, last *LastCheck) ([]UnreviewedFinding, bool) {
	if last == nil || last.Unreviewed == nil || last.AllowlistVersion != s.allowlistVersion || (last.Source == CheckSourceSave) == fromRepo {
		return nil, false
	}
	return last.Unreviewed, true
}

// fromRepository: its compose file is read from a repository, another or
// the project's own (D-77), when it deploys or is checked.
func (svc *StoredService) fromRepository() bool {
	return svc.ComposeRepoURL != "" || svc.RepositoryID != ""
}

// repoCheck is last unless a stored file's record left it: the deploy or
// Check now that read a compose file from a repository.
func repoCheck(last *LastCheck) *LastCheck {
	if last == nil || last.Source == CheckSourceSave {
		return nil
	}
	return last
}

// NeedsReview returns the compose stacks Needs you lists for a workspace
// ("" for every workspace): each with a finding no grant of its project
// allows, by short key, or not checked by this release's allowlist. at is
// the latest check of those listed (zero when none has one). Two queries,
// whatever the number of stacks.
func (s *Service) NeedsReview(ctx context.Context, orgID string) (stacks []ComposeStack, at time.Time, err error) {
	rows, err := s.repo.ListReviewStacks(ctx, orgID)
	if err != nil {
		return nil, time.Time{}, err
	}
	grants, err := s.repo.ListReviewGrants(ctx, orgID)
	if err != nil {
		return nil, time.Time{}, err
	}
	stacks = make([]ComposeStack, 0, len(rows))
	for _, row := range rows {
		st := row.Stack
		fs, ok := s.findings(st.FromRepository, row.Last)
		st.NotChecked, st.Keys = !ok, []string{}
		for _, f := range matchGrants(fs, grants[st.ProjectID]) {
			if k := shortKey(f); f.Grant == nil && !slices.Contains(st.Keys, k) {
				st.Keys = append(st.Keys, k)
			}
		}
		if ok && len(st.Keys) == 0 {
			continue
		}
		if row.Last != nil && row.Last.CheckedAt.After(at) {
			at = row.Last.CheckedAt
		}
		stacks = append(stacks, st)
	}
	return stacks, at, nil
}

// shortKey names a finding's key without its service or list positions:
// ports, build.cache_to.
func shortKey(f UnreviewedFinding) string {
	k := listPosition.ReplaceAllString(f.Field, "")
	if f.Service != "" {
		k = strings.TrimPrefix(k, "services."+f.Service+".")
	}
	return k
}

// RecordStored records the allowlist's findings for a compose file stored
// in Toft on its check row, as its next deploy would see them: when it or
// its variables are saved, when it deploys and at the panel's start. Not a
// stored compose file: nothing. A failure is logged; the row keeps what it
// had.
//
// ponytail: two records at once may land out of order, the older last,
// until the next save; order them by a counter on the row if it is ever
// seen.
func (s *Service) RecordStored(ctx context.Context, serviceID string) {
	svc, err := s.repo.GetStoredService(ctx, serviceID)
	if err != nil {
		s.log.Warn("read a compose stack to record its allowlist findings", zap.String("service_id", serviceID), zap.Error(err))
		return
	}
	if svc.SourceType != SourceCompose || svc.fromRepository() {
		return
	}
	ev := s.storedEval(ctx, svc, nil, nil)
	if err := s.repo.SaveLastCheck(ctx, svc.ID, &LastCheck{Source: CheckSourceSave, Unreviewed: ev.unreviewed, AllowlistVersion: s.allowlistVersion}); err != nil {
		s.log.Warn("record a compose stack's allowlist findings", zap.String("service_id", serviceID), zap.Error(err))
	}
}

// RecordEnvironment records every compose file stored in Toft in an
// environment, whose variables changed.
//
// ponytail: one record per stack, each reading its own variables; an
// environment has a handful. Batch the reads if one ever has hundreds.
func (s *Service) RecordEnvironment(ctx context.Context, environmentID string) {
	ids, err := s.repo.ListInlineStacks(ctx, environmentID, "")
	if err != nil {
		s.log.Warn("list an environment's compose stacks to record", zap.String("environment_id", environmentID), zap.Error(err))
		return
	}
	for _, id := range ids {
		s.RecordStored(ctx, id)
	}
}

// RecordStale records each compose file stored in Toft that this release
// hasn't: run once at the panel's start, it returns when done or when ctx
// ends.
func (s *Service) RecordStale(ctx context.Context) {
	ids, err := s.repo.ListInlineStacks(ctx, "", s.allowlistVersion)
	if err != nil {
		s.log.Warn("list compose stacks to record", zap.Error(err))
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		s.RecordStored(ctx, id)
	}
	if len(ids) > 0 {
		s.log.Info("recorded the compose allowlist's findings", zap.Int("stacks", len(ids)))
	}
}
