package deploypolicy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Nickpap21/toft/backend/internal/composespec"
	"go.uber.org/zap"
)

// Compose key grants (private/plans/2026-12-02-compose-allowlist.md section
// 3.6): an instance operator allows a project to use a compose key the
// allowlist hasn't reviewed, at one value. Every service of the project
// whose value at the key is that one is covered, a preview's copy too.

// Audit actions written to audit_log for compose key grants.
const (
	ActionKeyGrantGranted = "compose_key_grant.granted"
	ActionKeyGrantRevoked = "compose_key_grant.revoked"
)

// maxKeyGrantValue bounds a granted value (compose_key_grants' CHECK).
const maxKeyGrantValue = 65536

var (
	ErrProjectNotFound  = errors.New("project not found")
	ErrKeyGrantNotFound = errors.New("this project has no such compose key grant")
	ErrKeyGrantExists   = errors.New("this project already allows this value of the key")
	// ErrNotGrantable: the service's compose file has no finding at the
	// field that a grant can allow.
	ErrNotGrantable = errors.New("the service's compose file has nothing at this field that an operator can allow for the project")
)

// KeyGrant is a project's grant of a compose key at one value.
type KeyGrant struct {
	ID             string    `json:"id"`
	Key            string    `json:"key"`
	Value          string    `json:"value"`
	Reason         string    `json:"reason"`
	GrantedBy      string    `json:"granted_by"`
	GrantedByName  string    `json:"granted_by_name"`
	GrantedByEmail string    `json:"granted_by_email"`
	CreatedAt      time.Time `json:"created_at"`
	// Stale: the key is no longer one an operator allows (the allowlist
	// opened it, or refuses it outright), so the grant does nothing.
	Stale       bool   `json:"stale"`
	Fingerprint string `json:"-"`
}

// NewKeyGrant is the input to Repository.CreateKeyGrant.
type NewKeyGrant struct {
	ProjectID, Key, Fingerprint, Value, Reason, ActorID string
	// ServiceID and Field are where the operator allowed it, for the audit
	// log.
	ServiceID, Field string
}

// UnreviewedFinding is a finding of the compose allowlist (an unreviewed
// key or value), with the project's grant that allows it, if one does.
type UnreviewedFinding struct {
	Rule    Rule   `json:"rule"`
	Service string `json:"service,omitempty"`
	Field   string `json:"field"`
	// Key is the allowlist's row when an operator can allow it for the
	// project, with Value its value as canonical JSON; "" otherwise.
	Key         string    `json:"key,omitempty"`
	Value       string    `json:"value,omitempty"`
	Message     string    `json:"message"`
	Grant       *KeyGrant `json:"grant"`
	Fingerprint string    `json:"-"`
}

func (f UnreviewedFinding) violation() Violation {
	return Violation{Rule: f.Rule, Service: f.Service, Field: f.Field, Message: f.Message}
}

// keyFingerprint identifies a key's value for a grant: the instance's HMAC
// (D-126) over the key and the value before secrets are redacted. Not the
// service or the image: a grant is the project's.
func keyFingerprint(key, value string, hashKey []byte) string {
	h := sha256.New()
	if hashKey != nil {
		h = hmac.New(sha256.New, hashKey)
	}
	for _, part := range []string{"compose_key_grant", key, value} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// unreviewed fingerprints the findings a grant can allow and redacts them
// as violations are.
func (s *Service) unreviewed(vs []Violation, secrets []string) []UnreviewedFinding {
	for i := range vs {
		if vs[i].Key != "" {
			vs[i].Fingerprint = keyFingerprint(vs[i].Key, vs[i].Value, s.hashKey)
		}
	}
	vs = finish(vs, secrets, "", s.hashKey)
	out := make([]UnreviewedFinding, len(vs))
	for i, v := range vs {
		out[i] = UnreviewedFinding{Rule: v.Rule, Service: v.Service, Field: v.Field, Key: v.Key, Value: v.Value, Message: v.Message, Fingerprint: v.Fingerprint}
	}
	return out
}

// withKeyGrants gives ev's findings their grants, and puts them first in
// its warnings.
func (s *Service) withKeyGrants(ctx context.Context, serviceID string, ev evaluation) evaluation {
	ev.unreviewed = s.withGrants(ctx, serviceID, ev.unreviewed)
	ev.warnings = append(unreviewedWarnings(ev.unreviewed), ev.warnings...)
	return ev
}

// withGrants gives each finding the grant that allows it. A read error is
// logged and allows nothing.
func (s *Service) withGrants(ctx context.Context, serviceID string, fs []UnreviewedFinding) []UnreviewedFinding {
	if serviceID == "" || !slices.ContainsFunc(fs, func(f UnreviewedFinding) bool { return f.Fingerprint != "" }) {
		return fs
	}
	grants, err := s.repo.ListServiceKeyGrants(ctx, serviceID)
	if err != nil {
		s.log.Warn("read the project's compose key grants; checking without them", zap.String("service_id", serviceID), zap.Error(err))
		return fs
	}
	return matchGrants(fs, grants)
}

// matchGrants gives each finding the grant of grants that allows it.
func matchGrants(fs []UnreviewedFinding, grants []KeyGrant) []UnreviewedFinding {
	for i := range fs {
		for j := range grants {
			g := &grants[j]
			if fs[i].Fingerprint != "" && g.Key == fs[i].Key && g.Fingerprint == fs[i].Fingerprint && composespec.GrantKey(g.Key) {
				fs[i].Grant = g
				break
			}
		}
	}
	return fs
}

// unreviewedWarnings are the findings as the deploy log shows them. They
// are only reported for one release (the plan's section 6).
func unreviewedWarnings(fs []UnreviewedFinding) []string {
	var ws []string
	for _, f := range fs {
		if f.Grant != nil {
			ws = append(ws, "compose allowlist: "+f.Field+" is allowed for this project at "+f.Value)
		} else {
			ws = append(ws, "compose allowlist, not enforced yet: "+f.violation().String())
		}
	}
	return ws
}

// ListComposeKeyGrants returns a project's grants, newest first, a page of
// limit before (beforeAt, beforeID) (zero: the first page), and whether
// there are more. Members of the project's workspace and instance operators
// may read them.
func (s *Service) ListComposeKeyGrants(ctx context.Context, actorID, orgID, projectID string, beforeAt time.Time, beforeID string, limit int) ([]KeyGrant, bool, error) {
	isOp, err := s.isOperator(ctx, actorID)
	if err != nil {
		return nil, false, fmt.Errorf("check operator: %w", err)
	}
	if !isOp {
		owned := false
		if s.projects != nil && orgID != "" {
			// As ServicePolicy: an error (a malformed ID) is not owned.
			if owned, err = s.projects.CheckOwnership(ctx, projectID, orgID); err != nil {
				owned = false
			}
		}
		if !owned {
			return nil, false, ErrProjectNotFound
		}
	}
	gs, err := s.repo.ListProjectKeyGrants(ctx, projectID, beforeAt, beforeID, limit+1)
	if err != nil {
		return nil, false, err
	}
	more := len(gs) > limit
	if more {
		gs = gs[:limit]
	}
	for i := range gs {
		gs[i].Stale = !composespec.GrantKey(gs[i].Key)
	}
	return gs, more, nil
}

// KeyGrantInput is what an operator allows: the finding at field of a
// service of the project, at the value they were shown.
type KeyGrantInput struct {
	ServiceID, Field, Value, Reason string
}

// GrantComposeKey allows a project the value a service of it has at a
// compose key now: its saved file, checked as the service view checks it,
// or for a file from a repository what its last deploy found. The value
// must be the one the operator was shown (ErrValuesChanged). Audited in the
// project workspace's log in the same transaction. Instance operators only;
// the project need not be in their active workspace.
func (s *Service) GrantComposeKey(ctx context.Context, actorID, projectID string, in KeyGrantInput) (*KeyGrant, error) {
	if err := s.RequireOperator(ctx, actorID); err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return nil, ErrReasonRequired
	}
	if utf8.RuneCountInString(reason) > MaxReasonLength {
		return nil, fmt.Errorf("%w: keep it under %d characters", ErrReasonRequired, MaxReasonLength)
	}
	svc, err := s.repo.GetStoredService(ctx, in.ServiceID)
	if err != nil {
		return nil, err
	}
	if svc.ProjectID != projectID {
		return nil, ErrServiceNotFound
	}
	fs, err := s.currentFindings(ctx, svc)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(fs, func(f UnreviewedFinding) bool { return f.Field == in.Field && f.Key != "" && f.Fingerprint != "" })
	if i < 0 {
		return nil, ErrNotGrantable
	}
	f := fs[i]
	if f.Value != in.Value {
		return nil, ErrValuesChanged
	}
	if utf8.RuneCountInString(f.Value) > maxKeyGrantValue {
		return nil, fmt.Errorf("%w: its value is over %d characters", ErrNotGrantable, maxKeyGrantValue)
	}
	g, err := s.repo.CreateKeyGrant(ctx, NewKeyGrant{ProjectID: projectID, Key: f.Key, Fingerprint: f.Fingerprint, Value: f.Value,
		Reason: reason, ActorID: actorID, ServiceID: svc.ID, Field: f.Field})
	if err != nil {
		return nil, err
	}
	s.log.Info("compose key granted", zap.String("project_id", projectID), zap.String("actor_id", actorID), zap.String("key", f.Key))
	return g, nil
}

// currentFindings are a stored service's allowlist findings now.
func (s *Service) currentFindings(ctx context.Context, svc *StoredService) ([]UnreviewedFinding, error) {
	ev := s.storedEval(ctx, svc, nil, nil)
	if !ev.atDeploy {
		return ev.unreviewed, nil
	}
	last, err := s.repo.GetLastCheck(ctx, svc.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("read the last deploy check: %w", err)
	}
	fs, _ := s.findings(true, last)
	return fs, nil
}

// RevokeComposeKey removes a project's grant, audited with its key, value
// and the given reason. Instance operators only.
func (s *Service) RevokeComposeKey(ctx context.Context, actorID, projectID, grantID, reason string) error {
	if err := s.RequireOperator(ctx, actorID); err != nil {
		return err
	}
	reason = truncateRunes(strings.TrimSpace(reason), MaxReasonLength)
	if err := s.repo.RevokeKeyGrant(ctx, projectID, grantID, actorID, reason); err != nil {
		return err
	}
	s.log.Info("compose key grant revoked", zap.String("project_id", projectID), zap.String("actor_id", actorID), zap.String("grant_id", grantID))
	return nil
}
