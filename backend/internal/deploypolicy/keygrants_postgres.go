package deploypolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Nickpap21/toft/backend/db/sqlcdb"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// keyGrantRow is either sqlc row of a grant (same columns).
type keyGrantRow = sqlcdb.ListServiceComposeKeyGrantsRow

func toKeyGrant(r keyGrantRow) KeyGrant {
	return KeyGrant{ID: r.ID, Key: r.Key, Value: r.Value, Reason: r.Reason, GrantedBy: r.GrantedBy, GrantedByName: r.GrantedByName,
		GrantedByEmail: r.GrantedByEmail, CreatedAt: r.CreatedAt.Time, Fingerprint: r.Fingerprint}
}

func (r *postgresRepository) ListServiceKeyGrants(ctx context.Context, serviceID string) ([]KeyGrant, error) {
	if _, err := uuid.Parse(serviceID); err != nil {
		return nil, nil
	}
	rows, err := sqlcdb.New(r.db).ListServiceComposeKeyGrants(ctx, pgUUID(serviceID))
	if err != nil {
		return nil, fmt.Errorf("list the service's compose key grants: %w", err)
	}
	out := make([]KeyGrant, 0, len(rows))
	for _, row := range rows {
		out = append(out, toKeyGrant(row))
	}
	return out, nil
}

func (r *postgresRepository) ListProjectKeyGrants(ctx context.Context, projectID string, beforeAt time.Time, beforeID string, limit int) ([]KeyGrant, error) {
	if _, err := uuid.Parse(projectID); err != nil {
		return []KeyGrant{}, nil
	}
	arg := sqlcdb.ListProjectComposeKeyGrantsParams{ProjectID: pgUUID(projectID), Lim: int32(limit)} //nolint:gosec // limit is 1 to 201
	if !beforeAt.IsZero() {
		arg.BeforeAt = pgtype.Timestamptz{Time: beforeAt, Valid: true}
		arg.BeforeID = pgUUID(beforeID)
	}
	rows, err := sqlcdb.New(r.db).ListProjectComposeKeyGrants(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("list the project's compose key grants: %w", err)
	}
	out := make([]KeyGrant, 0, len(rows))
	for _, row := range rows {
		out = append(out, toKeyGrant(keyGrantRow(row)))
	}
	return out, nil
}

// keyGrantAudit is audit_log.metadata for grant changes. Never the
// fingerprint.
type keyGrantAudit struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	Reason    string `json:"reason"`
	ServiceID string `json:"service_id,omitempty"`
	Field     string `json:"field,omitempty"`
}

func (r *postgresRepository) writeKeyGrantAudit(ctx context.Context, q *sqlcdb.Queries, orgID, actorID, action, projectID string, meta keyGrantAudit) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("encode audit metadata: %w", err)
	}
	resource := "project:" + projectID
	if err := q.WriteAuditEntry(ctx, sqlcdb.WriteAuditEntryParams{OrgID: pgUUID(orgID), ActorID: pgUUID(actorID), Action: action,
		Resource: &resource, Metadata: raw}); err != nil {
		return fmt.Errorf("write audit log: %w", err)
	}
	return nil
}

func (r *postgresRepository) CreateKeyGrant(ctx context.Context, g NewKeyGrant) (*KeyGrant, error) {
	if _, err := uuid.Parse(g.ProjectID); err != nil {
		return nil, ErrProjectNotFound
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlcdb.New(tx)
	orgID, err := q.GetProjectOrg(ctx, pgUUID(g.ProjectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("resolve the project's workspace: %w", err)
	}
	if orgID == "" {
		return nil, ErrNoWorkspace
	}
	row, err := q.InsertComposeKeyGrant(ctx, sqlcdb.InsertComposeKeyGrantParams{ProjectID: pgUUID(g.ProjectID), Key: g.Key,
		Fingerprint: g.Fingerprint, Value: g.Value, Reason: g.Reason, GrantedBy: pgUUID(g.ActorID)})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrKeyGrantExists
	}
	if err != nil {
		return nil, fmt.Errorf("insert compose key grant: %w", err)
	}
	if err := r.writeKeyGrantAudit(ctx, q, orgID, g.ActorID, ActionKeyGrantGranted, g.ProjectID,
		keyGrantAudit{Key: g.Key, Value: g.Value, Reason: g.Reason, ServiceID: g.ServiceID, Field: g.Field}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit transaction: %w", err)
	}
	return &KeyGrant{ID: row.ID, Key: g.Key, Value: g.Value, Reason: g.Reason, GrantedBy: g.ActorID, GrantedByName: row.GrantedByName,
		GrantedByEmail: row.GrantedByEmail, CreatedAt: row.CreatedAt.Time}, nil
}

func (r *postgresRepository) RevokeKeyGrant(ctx context.Context, projectID, grantID, actorID, reason string) error {
	if _, err := uuid.Parse(projectID); err != nil {
		return ErrKeyGrantNotFound
	}
	if _, err := uuid.Parse(grantID); err != nil {
		return ErrKeyGrantNotFound
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlcdb.New(tx)
	row, err := q.DeleteComposeKeyGrant(ctx, sqlcdb.DeleteComposeKeyGrantParams{ID: pgUUID(grantID), ProjectID: pgUUID(projectID)})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrKeyGrantNotFound
	}
	if err != nil {
		return fmt.Errorf("delete compose key grant: %w", err)
	}
	// As RevokeException: removing a grant only takes power away, so a
	// project without a workspace loses it without an audit row
	// (audit_log.org_id is NOT NULL).
	orgID, err := q.GetProjectOrg(ctx, pgUUID(projectID))
	if err != nil {
		return fmt.Errorf("resolve the project's workspace: %w", err)
	}
	if orgID != "" {
		if err := r.writeKeyGrantAudit(ctx, q, orgID, actorID, ActionKeyGrantRevoked, projectID,
			keyGrantAudit{Key: row.Key, Value: row.Value, Reason: reason}); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
