package deploypolicy

import (
	"context"
	"time"
)

// Repository is the data access for exceptions and for the stored service
// configuration the policy re-checks.
type Repository interface {
	// GetException returns the service's exception, or ErrNotFound.
	GetException(ctx context.Context, serviceID string) (*Exception, error)
	// ListExceptions returns every exception, keyed by service ID.
	ListExceptions(ctx context.Context) (map[string]*Exception, error)
	// GrantException creates or replaces the service's exception and writes
	// the audit_log row (ActionExceptionGranted, metadata {allowed_rules,
	// allowed_values, reason}) in one transaction. ErrServiceNotFound when the service does
	// not exist, ErrNoWorkspace when it resolves to no workspace.
	GrantException(ctx context.Context, g Grant) (*Exception, error)
	// RevokeException deletes the exception and writes the audit_log row
	// (ActionExceptionRevoked, metadata {allowed_rules: the revoked rules,
	// reason}) in one transaction. ErrNotFound when there is none.
	RevokeException(ctx context.Context, serviceID, actorID, reason string) (*Exception, error)
	// RepinValues rewrites the exception's pinned fingerprints, each of old
	// to the one at the same position in keyed (D-126); a pin that no longer
	// holds old is left.
	RepinValues(ctx context.Context, serviceID string, old, keyed []string) error

	// GetStoredService returns one service's stored configuration and
	// owner, or ErrServiceNotFound.
	GetStoredService(ctx context.Context, serviceID string) (*StoredService, error)
	// ListStoredServices returns every service on the instance.
	ListStoredServices(ctx context.Context) ([]StoredService, error)
	// ListEnvKeys returns env var and secret keys by service ID; an empty
	// serviceID means every service.
	ListEnvKeys(ctx context.Context, serviceID string) (map[string][]string, error)
	// ListConfigFilePaths returns config file paths by service ID; an empty
	// serviceID means every service.
	ListConfigFilePaths(ctx context.Context, serviceID string) (map[string][]string, error)

	// GetLastCheck returns a compose stack's last check, or ErrNotFound;
	// ListLastChecks every one, keyed by service ID; SaveLastCheck replaces
	// it (all of c but CheckedAt, now, and CheckedByName).
	GetLastCheck(ctx context.Context, serviceID string) (*LastCheck, error)
	ListLastChecks(ctx context.Context) (map[string]*LastCheck, error)
	SaveLastCheck(ctx context.Context, serviceID string, c *LastCheck) error
	// ListInlineStacks returns the IDs of the compose stacks stored in
	// Toft: an environment's ("" for every one), and with staleFor set only
	// those whose row is missing, left from a repository, or of another
	// allowlist version.
	ListInlineStacks(ctx context.Context, environmentID, staleFor string) ([]string, error)
	// ListReviewStacks returns a workspace's compose stacks ("" for every
	// workspace's), preview copies left out, each with its last check (nil
	// without one); ListReviewGrants their projects' compose key grants,
	// keyed by project ID, with Key and Fingerprint only.
	ListReviewStacks(ctx context.Context, orgID string) ([]ReviewStack, error)
	ListReviewGrants(ctx context.Context, orgID string) (map[string][]KeyGrant, error)

	// ListServiceKeyGrants returns the compose key grants of a service's
	// project; ListProjectKeyGrants a project's, newest first, limit
	// before (beforeAt, beforeID) when beforeAt is set.
	ListServiceKeyGrants(ctx context.Context, serviceID string) ([]KeyGrant, error)
	ListProjectKeyGrants(ctx context.Context, projectID string, beforeAt time.Time, beforeID string, limit int) ([]KeyGrant, error)
	// CreateKeyGrant adds a grant and its audit row in one transaction:
	// ErrKeyGrantExists when the project has it, ErrProjectNotFound.
	CreateKeyGrant(ctx context.Context, g NewKeyGrant) (*KeyGrant, error)
	// RevokeKeyGrant removes a project's grant and writes its audit row in
	// one transaction, or ErrKeyGrantNotFound.
	RevokeKeyGrant(ctx context.Context, projectID, grantID, actorID, reason string) error
}
