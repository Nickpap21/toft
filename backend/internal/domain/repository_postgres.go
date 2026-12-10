package domain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Nickpap21/toft/backend/db/sqlcdb"
	"github.com/Nickpap21/toft/backend/internal/dbtx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresRepository struct {
	db      *pgxpool.Pool
	queries *sqlcdb.Queries
}

func NewPostgresRepository(pool *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{
		db:      pool,
		queries: sqlcdb.New(pool),
	}
}

func (r *PostgresRepository) Create(ctx context.Context, serviceID, createdBy string, input CreateInput, check func([]Domain) error) (*Domain, error) {
	parsedServiceID, err := uuid.Parse(serviceID)
	if err != nil {
		return nil, fmt.Errorf("invalid service id %q: %w", serviceID, err)
	}
	service := pgtype.UUID{Bytes: parsedServiceID, Valid: true}

	var by pgtype.UUID
	if u, err := uuid.Parse(createdBy); err == nil {
		by = pgtype.UUID{Bytes: u, Valid: true}
	}
	save := func(q *sqlcdb.Queries) (*Domain, error) {
		to, err := redirectTarget(input.RedirectTo)
		if err != nil {
			return nil, err
		}
		row, err := q.SaveNewDomain(ctx, sqlcdb.SaveNewDomainParams{
			ServiceID:         service,
			Hostname:          input.Hostname,
			TlsEnabled:        input.TLSEnabled,
			CreatedBy:         by,
			RedirectTo:        to,
			RedirectPermanent: input.RedirectPermanent,
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "domains_hostname_key" {
			return nil, ErrHostnameTaken
		}
		if err := redirectRefused(err); err != nil {
			return nil, fmt.Errorf("SaveNewDomain: %w", err)
		}
		d := mapDBDomainToDomain(row)
		return &d, nil
	}
	if check == nil {
		return save(sqlcdb.New(dbtx.On(ctx, r.db)))
	}
	return r.locked(ctx, service, check, save)
}

func (r *PostgresRepository) SetRedirect(ctx context.Context, serviceID, id string, input RedirectInput, check func([]Domain) error) (*Domain, error) {
	parsedServiceID, err := uuid.Parse(serviceID)
	if err != nil {
		return nil, fmt.Errorf("invalid service id %q: %w", serviceID, err)
	}
	parsedID, err := uuid.Parse(id)
	if err != nil {
		return nil, ErrNotFound
	}
	service := pgtype.UUID{Bytes: parsedServiceID, Valid: true}
	return r.locked(ctx, service, check, func(q *sqlcdb.Queries) (*Domain, error) {
		to, err := redirectTarget(input.RedirectTo)
		if err != nil {
			return nil, err
		}
		row, err := q.SetDomainRedirect(ctx, sqlcdb.SetDomainRedirectParams{
			RedirectTo:        to,
			RedirectPermanent: input.RedirectPermanent,
			ID:                pgtype.UUID{Bytes: parsedID, Valid: true},
			ServiceID:         service,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err := redirectRefused(err); err != nil {
			return nil, fmt.Errorf("SetDomainRedirect: %w", err)
		}
		d := mapDBDomainToDomain(row)
		return &d, nil
	})
}

// locked runs check on the service's domains, then write, in one
// transaction holding the service's redirect lock (LockServiceRedirects):
// two changes to one service's redirects run one after the other, each
// seeing the other's domains, the ones just added included.
func (r *PostgresRepository) locked(ctx context.Context, service pgtype.UUID, check func([]Domain) error, write func(*sqlcdb.Queries) (*Domain, error)) (*Domain, error) {
	tx, err := dbtx.On(ctx, r.db).Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck — a no-op after Commit
	q := sqlcdb.New(tx)
	if err := q.LockServiceRedirects(ctx, service); err != nil {
		return nil, fmt.Errorf("LockServiceRedirects: %w", err)
	}
	rows, err := q.ListServiceRedirects(ctx, service)
	if err != nil {
		return nil, fmt.Errorf("ListServiceRedirects: %w", err)
	}
	domains := make([]Domain, 0, len(rows))
	for _, row := range rows {
		domains = append(domains, Domain{ID: uuidString(row.ID), Hostname: row.Hostname, RedirectTo: uuidPtr(row.RedirectTo)})
	}
	if err := check(domains); err != nil {
		return nil, err
	}
	d, err := write(q)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return d, nil
}

// redirectTarget is a redirect's target id as a column (nil: none).
func redirectTarget(id *string) (pgtype.UUID, error) {
	if id == nil {
		return pgtype.UUID{}, nil
	}
	u, err := uuid.Parse(*id)
	if err != nil {
		return pgtype.UUID{}, ErrRedirectTargetInvalid
	}
	return pgtype.UUID{Bytes: u, Valid: true}, nil
}

// redirectRefused is err, or ErrRedirectTargetInvalid when the foreign key
// refused the target: deleted since check, another service's, or (never
// under the service's lock) one that redirects.
func redirectRefused(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "domains_redirect_to_fkey" {
		return ErrRedirectTargetInvalid
	}
	return err
}

func (r *PostgresRepository) ListByService(ctx context.Context, serviceID string) ([]Domain, error) {
	parsedServiceID, err := uuid.Parse(serviceID)
	if err != nil {
		return nil, fmt.Errorf("invalid service id %q: %w", serviceID, err)
	}

	// On the context's transaction: a deploy reads them in its snapshot.
	rows, err := sqlcdb.New(dbtx.On(ctx, r.db)).ListDomainsForService(ctx, pgtype.UUID{Bytes: parsedServiceID, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("ListDomainsForService: %w", err)
	}

	domains := make([]Domain, len(rows))
	for i, row := range rows {
		domains[i] = Domain{
			ID:         uuidString(row.ID),
			ServiceID:  uuidString(row.ServiceID),
			Hostname:   row.Hostname,
			TLSEnabled: row.TlsEnabled,
			Status:     Status(row.Status),
			CreatedAt:  row.CreatedAt.Time,
			UpdatedAt:  row.UpdatedAt.Time,
			CreatedBy:  row.CreatedByName,
			RoutedAt:   timePtr(row.RoutedAt),

			CertificateAt: timePtr(row.CertificateAt),
			Temporary:     IsTemporary(row.Hostname),

			RedirectTo:        uuidPtr(row.RedirectTo),
			RedirectPermanent: row.RedirectPermanent,
		}
	}

	return domains, nil
}

func (r *PostgresRepository) ListByOrg(ctx context.Context, orgID string) ([]WorkspaceDomain, error) {
	oid, err := uuid.Parse(orgID)
	if err != nil {
		return nil, fmt.Errorf("invalid workspace id %q: %w", orgID, err)
	}
	rows, err := r.queries.ListOrgDomains(ctx, pgtype.UUID{Bytes: oid, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("ListOrgDomains: %w", err)
	}
	out := make([]WorkspaceDomain, 0, len(rows))
	for _, row := range rows {
		out = append(out, WorkspaceDomain{
			ID: uuidString(row.ID), Hostname: row.Hostname, CreatedAt: row.CreatedAt.Time, CreatedBy: row.CreatedByName,
			RoutedAt: timePtr(row.RoutedAt), CertificateAt: timePtr(row.CertificateAt), Temporary: IsTemporary(row.Hostname),
			RedirectTo: uuidPtr(row.RedirectTo), RedirectPermanent: row.RedirectPermanent,
			ServiceID: uuidString(row.ServiceID), Service: row.ServiceName, Scope: row.Scope,
			ProjectID: uuidString(row.ProjectID), Project: row.ProjectName, Environment: row.EnvironmentName, ServerID: uuidString(row.ServerID),
		})
	}
	return out, nil
}

func (r *PostgresRepository) Delete(ctx context.Context, serviceID, id string) (string, error) {
	parsedID, err := uuid.Parse(id)
	if err != nil {
		return "", ErrNotFound
	}
	parsedService, err := uuid.Parse(serviceID)
	if err != nil {
		return "", fmt.Errorf("invalid service id %q: %w", serviceID, err)
	}
	hostname, err := r.queries.DeleteDomain(ctx, sqlcdb.DeleteDomainParams{
		ID:        pgtype.UUID{Bytes: parsedID, Valid: true},
		ServiceID: pgtype.UUID{Bytes: parsedService, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "domains_redirect_to_fkey" {
		return "", ErrRedirectTarget
	}
	if err != nil {
		return "", fmt.Errorf("DeleteDomain: %w", err)
	}
	return hostname, nil
}

func (r *PostgresRepository) UpdateStatus(ctx context.Context, id string, status Status) error {
	parsedID, err := uuid.Parse(id)
	if err != nil {
		return fmt.Errorf("invalid domain id %q: %w", id, err)
	}

	if err := r.queries.UpdateDomainStatus(ctx, sqlcdb.UpdateDomainStatusParams{
		ID:     pgtype.UUID{Bytes: parsedID, Valid: true},
		Status: string(status),
	}); err != nil {
		return fmt.Errorf("UpdateDomainStatus: %w", err)
	}
	return nil
}

func (r *PostgresRepository) ActivateForService(ctx context.Context, serviceID string) error {
	parsedID, err := uuid.Parse(serviceID)
	if err != nil {
		return fmt.Errorf("invalid service id %q: %w", serviceID, err)
	}
	if err := r.queries.ActivateDomainsForService(ctx, pgtype.UUID{Bytes: parsedID, Valid: true}); err != nil {
		return fmt.Errorf("ActivateDomainsForService: %w", err)
	}
	return nil
}

func (r *PostgresRepository) AwaitingCertificate(ctx context.Context) ([]Domain, error) {
	rows, err := r.queries.ListDomainsAwaitingCertificate(ctx)
	if err != nil {
		return nil, fmt.Errorf("ListDomainsAwaitingCertificate: %w", err)
	}
	out := make([]Domain, 0, len(rows))
	for _, row := range rows {
		out = append(out, Domain{ID: uuidString(row.ID), ServiceID: uuidString(row.ServiceID), Hostname: row.Hostname, Temporary: IsTemporary(row.Hostname)})
	}
	return out, nil
}

func (r *PostgresRepository) SetCertificate(ctx context.Context, id string) (bool, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return false, fmt.Errorf("invalid domain id %q: %w", id, err)
	}
	n, err := r.queries.SetDomainCertificate(ctx, pgtype.UUID{Bytes: parsed, Valid: true})
	if err != nil {
		return false, fmt.Errorf("SetDomainCertificate: %w", err)
	}
	return n > 0, nil
}

func (r *PostgresRepository) Taken(ctx context.Context, hostname string) (bool, error) {
	taken, err := r.queries.HostnameTaken(ctx, hostname)
	if err != nil {
		return false, fmt.Errorf("HostnameTaken: %w", err)
	}
	return taken, nil
}

// ─── Mapper ───────────────────────────────────────────────────────────────────

func mapDBDomainToDomain(row sqlcdb.Domain) Domain {
	return Domain{
		ID:         uuidString(row.ID),
		ServiceID:  uuidString(row.ServiceID),
		Hostname:   row.Hostname,
		TLSEnabled: row.TlsEnabled,
		Status:     Status(row.Status),
		CreatedAt:  row.CreatedAt.Time,
		UpdatedAt:  row.UpdatedAt.Time,
		RoutedAt:   timePtr(row.RoutedAt),

		CertificateAt: timePtr(row.CertificateAt),
		Temporary:     IsTemporary(row.Hostname),

		RedirectTo:        uuidPtr(row.RedirectTo),
		RedirectPermanent: row.RedirectPermanent,
	}
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

func uuidPtr(p pgtype.UUID) *string {
	if !p.Valid {
		return nil
	}
	s := uuidString(p)
	return &s
}

func uuidString(p pgtype.UUID) string {
	val, _ := p.Value()
	if val == nil {
		return ""
	}
	return val.(string)
}
