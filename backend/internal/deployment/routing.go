package deployment

import (
	"context"

	"go.uber.org/zap"

	serviceManager "github.com/Nickpap21/toft/backend/internal/service"
)

// Snapshot runs reads as of one moment. Satisfied by dbtx.Runner.
type Snapshot interface {
	InSnapshot(ctx context.Context, fn func(ctx context.Context) error) error
}

// AccessReader reads the access control in front of a service's routes.
// Satisfied by service.ServiceManager.
type AccessReader interface {
	AccessControl(ctx context.Context, serviceID string) (serviceManager.AccessControl, error)
}

// RoutingSnapshot reads what a deploy routes, a service's access control
// and its domains, as of one moment: a name added together with its
// protection is routed with it or not yet, never in front of the access
// control from before it. A nil one reads the domains as they are now
// beside the access control the caller's service row had.
type RoutingSnapshot struct {
	snapshot Snapshot
	access   AccessReader
}

func NewRoutingSnapshot(snapshot Snapshot, access AccessReader) *RoutingSnapshot {
	return &RoutingSnapshot{snapshot: snapshot, access: access}
}

// Read returns svc's access control, and runs domains, which reads svc's
// domains on its context, in the same moment. That access control goes
// onto svc too: what the deploy records as deployed (its settings'
// fingerprint) is what it routes. When that moment can't be
// read domains doesn't run: the deploy routes no name, as when its domains
// can't be read, behind the access control svc had.
func (r *RoutingSnapshot) Read(ctx context.Context, svc *serviceManager.Service, log *zap.Logger, domains func(ctx context.Context)) serviceManager.AccessControl {
	access := svc.ToAccessControl()
	if r == nil {
		domains(ctx)
		return access
	}
	err := r.snapshot.InSnapshot(ctx, func(ctx context.Context) error {
		now, err := r.access.AccessControl(ctx, svc.ID)
		if err != nil {
			return err
		}
		access = now
		svc.BasicAuthUser, svc.BasicAuthPassword, svc.IPAllowlist = now.BasicAuthUser, now.BasicAuthPassword, now.IPAllowlist
		domains(ctx)
		return nil
	})
	if err != nil {
		log.Warn("could not read a service's routing for deployment", zap.Error(err), zap.String("service_id", svc.ID))
	}
	return access
}

// WithRoutingSnapshot makes a deploy read what it routes as of one moment.
func (s *Service) WithRoutingSnapshot(r *RoutingSnapshot) { s.routing = r }
