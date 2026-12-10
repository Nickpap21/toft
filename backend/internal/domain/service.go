package domain

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/Nickpap21/toft/backend/pkg/netcheck"
	"go.uber.org/zap"
)

// ServiceRouting is what the domains of a service need of the service.
// Satisfied by *service.ServiceManager, defined here to avoid a circular
// import.
type ServiceRouting interface {
	CheckOwnership(ctx context.Context, id, orgID string) (bool, error)
	// DomainTarget is where the service's domains go: the port Traefik
	// routes them to (0: none) and its server ("" the panel host).
	DomainTarget(ctx context.Context, serviceID string) (port int, serverID string, err error)
	// RoutedHosts are the hostnames the service's running containers are
	// routed for now, as their labels say, each with the hostname it
	// redirects to ("" when it serves the app); running is false when none
	// runs.
	RoutedHosts(ctx context.Context, serviceID string) (hosts map[string]string, running bool, err error)
	// TemporaryAddress is the service as a temporary address needs it:
	// ErrNoHTTPPort when it can't have one, and no Hostname when its
	// server has no public IPv4 for Toft to name one at.
	TemporaryAddress(ctx context.Context, serviceID string) (TemporaryTarget, error)
	// IsPreviewCopy reports whether the service is one of a preview's.
	IsPreviewCopy(ctx context.Context, serviceID string) (bool, error)
	// SetGeneratedLogin puts basic auth in front of the service, with a
	// password it makes; SetAllowlist allows it only address. Each joins
	// the context's transaction.
	SetGeneratedLogin(ctx context.Context, serviceID string) (Login, error)
	SetAllowlist(ctx context.Context, serviceID, address string) error
}

// Transactor runs a use case's writes in one transaction (dbtx.Runner).
type Transactor interface {
	InTx(ctx context.Context, fn func(ctx context.Context) error) error
}

type Service struct {
	repo     Repository
	services ServiceRouting
	tx       Transactor // AddTemporary's; nil refuses it
	log      *zap.Logger
	// certificateErr is CertificateError; tests replace it.
	certificateErr func(ctx context.Context, hostname string) error
	redeployer     Redeployer // nil: a certificate redeploys nothing
	// failing is what the certificate poll last logged of each name still
	// waiting, and of its own list ("" key), so each failure is logged when
	// it changes, not every round. The poll's goroutine alone touches it.
	failing map[string]string
}

func NewService(repo Repository, services ServiceRouting, log *zap.Logger) *Service {
	return &Service{repo: repo, services: services, log: log, certificateErr: CertificateError}
}

// WithTransactor lets AddTemporary set a service's protection and add its
// address in one transaction.
func (s *Service) WithTransactor(t Transactor) { s.tx = t }

// WithRedeployer redeploys a service when a temporary name of its first
// has a certificate (D-150).
func (s *Service) WithRedeployer(r Redeployer) { s.redeployer = r }

// Create adds a hostname to a service (ErrInvalidHostname). A wildcard
// ("*.example.com") routes every subdomain without its own route, and needs
// its server to have a DNS provider (server.DNSProvider). A service with no
// port can't take one (ErrNoPort): Traefik would have nowhere to send it.
// A name under sslip.io is the service's temporary address whoever names
// it, so it follows AddTemporary's rules (temporaryTarget), and needs
// basic auth or an allowlist already where the app has no login of its
// own (ErrProtectionRequired). A preview's copy takes none
// (ErrPreviewService).
func (s *Service) Create(ctx context.Context, serviceID, createdBy string, input CreateInput) (*Domain, error) {
	input.Hostname = strings.ToLower(strings.TrimSpace(input.Hostname))
	if !ValidHostname(input.Hostname) {
		return nil, ErrInvalidHostname
	}
	if err := s.notPreview(ctx, serviceID); err != nil {
		return nil, err
	}
	port, _, err := s.services.DomainTarget(ctx, serviceID)
	if err != nil {
		return nil, fmt.Errorf("get the service's port: %w", err)
	}
	if port == 0 {
		return nil, ErrNoPort
	}
	// As a redirect it is refused for what it is (checkRedirect).
	if IsTemporary(input.Hostname) && input.RedirectTo == nil {
		target, err := s.temporaryTarget(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if target.Protection == ProtectionRequired {
			return nil, ErrProtectionRequired
		}
		return s.repo.Create(ctx, serviceID, createdBy, input, noTemporary)
	}
	if input.RedirectTo == nil {
		return s.repo.Create(ctx, serviceID, createdBy, input, nil)
	}
	return s.repo.Create(ctx, serviceID, createdBy, input, func(domains []Domain) error {
		return checkRedirect(Domain{Hostname: input.Hostname}, *input.RedirectTo, domains)
	})
}

// notPreview refuses a preview's copy (ErrPreviewService).
func (s *Service) notPreview(ctx context.Context, serviceID string) error {
	copied, err := s.services.IsPreviewCopy(ctx, serviceID)
	if err != nil {
		return fmt.Errorf("read the service: %w", err)
	}
	if copied {
		return ErrPreviewService
	}
	return nil
}

// noTemporary refuses when one of a service's domains is a temporary
// address already (ErrTemporaryExists).
func noTemporary(domains []Domain) error {
	for _, d := range domains {
		if IsTemporary(d.Hostname) {
			return ErrTemporaryExists
		}
	}
	return nil
}

// temporaryTarget is the service as a temporary address needs it, by the
// rules a name Toft makes and one typed in share, in the order Temporary
// reports them: none yet (ErrTemporaryExists), and an HTTP port
// (ErrNoHTTPPort).
func (s *Service) temporaryTarget(ctx context.Context, serviceID string) (TemporaryTarget, error) {
	domains, err := s.repo.ListByService(ctx, serviceID)
	if err != nil {
		return TemporaryTarget{}, fmt.Errorf("list the service's domains: %w", err)
	}
	if err := noTemporary(domains); err != nil {
		return TemporaryTarget{}, err
	}
	target, err := s.services.TemporaryAddress(ctx, serviceID)
	if err != nil {
		return TemporaryTarget{}, fmt.Errorf("name the temporary address: %w", err)
	}
	return target, nil
}

// Temporary is what AddTemporary would do for the service now, for a
// caller Toft sees at callerAddress.
func (s *Service) Temporary(ctx context.Context, serviceID, callerAddress string) (TemporaryInfo, error) {
	info := TemporaryInfo{CallerAddress: publicIPv4(callerAddress)}
	domains, err := s.repo.ListByService(ctx, serviceID)
	if err != nil {
		return info, fmt.Errorf("list the service's domains: %w", err)
	}
	for _, d := range domains {
		if IsTemporary(d.Hostname) {
			info.Hostname, info.Reason = d.Hostname, "temporary_exists"
			return info, nil
		}
	}
	target, err := s.services.TemporaryAddress(ctx, serviceID)
	switch {
	case errors.Is(err, ErrNoHTTPPort):
		info.Reason = "no_http_port"
	case err != nil:
		return info, fmt.Errorf("name the temporary address: %w", err)
	case target.Hostname == "":
		info.Reason = "no_public_address"
	default:
		info.Hostname, info.Protection = target.Hostname, target.Protection
	}
	return info, nil
}

// AddTemporary gives a service its temporary (sslip.io) address, at most
// one (ErrTemporaryExists): for a service with an HTTP port on a server
// with a public IPv4 (ErrNoHTTPPort, ErrNoPublicAddress). protection puts
// a generated login in front of the service (ProtectionLogin, returned
// this once) or allows it only callerAddress (ProtectionCallerAddress):
// the caller's address as the server saw it, never one the request named,
// and a public IPv4 one (ErrNoCallerAddress), as the name is. A service
// with no login of its own needs one of them, or basic auth or an
// allowlist already (ErrProtectionRequired); one that has either takes no
// protection (ErrProtectionExists). The protection and the address are
// saved together or not at all. A preview's copy takes none
// (ErrPreviewService).
func (s *Service) AddTemporary(ctx context.Context, serviceID, createdBy, protection, callerAddress string) (*Created, error) {
	if s.tx == nil {
		return nil, errors.New("add a temporary address: no transactor")
	}
	if err := s.notPreview(ctx, serviceID); err != nil {
		return nil, err
	}
	callerAddress = publicIPv4(callerAddress)
	var created *Created
	// A name another service took between naming and adding is named again, once.
	for attempt := 0; ; attempt++ {
		target, err := s.temporaryTarget(ctx, serviceID)
		switch {
		case err != nil:
			return nil, err
		case target.Hostname == "":
			return nil, ErrNoPublicAddress
		case protection != "" && target.Protected:
			return nil, ErrProtectionExists
		case protection == "" && target.Protection == ProtectionRequired:
			return nil, ErrProtectionRequired
		case protection == ProtectionCallerAddress && callerAddress == "":
			return nil, ErrNoCallerAddress
		}
		err = s.tx.InTx(ctx, func(ctx context.Context) error {
			created = &Created{}
			switch protection {
			case ProtectionLogin:
				login, err := s.services.SetGeneratedLogin(ctx, serviceID)
				if err != nil {
					return fmt.Errorf("set the login: %w", err)
				}
				created.Login = &login
			case ProtectionCallerAddress:
				if err := s.services.SetAllowlist(ctx, serviceID, callerAddress); err != nil {
					return fmt.Errorf("set the allowlist: %w", err)
				}
			}
			d, err := s.repo.Create(ctx, serviceID, createdBy, CreateInput{Hostname: target.Hostname, TLSEnabled: true}, noTemporary)
			if err != nil {
				return err
			}
			created.Domain = *d
			return nil
		})
		if err == nil {
			return created, nil
		}
		if !errors.Is(err, ErrHostnameTaken) || attempt > 0 {
			return nil, err
		}
	}
}

// publicIPv4 is address when it is a public IPv4 address, else "": a
// temporary name points at an IPv4 address, so that is how its visitors
// reach its server.
func publicIPv4(address string) string {
	a, err := netip.ParseAddr(address)
	if err != nil || !a.Unmap().Is4() || !netcheck.IsPublic(a) {
		return ""
	}
	return a.Unmap().String()
}

// SetRedirect sends the visitors of the service's domain id to another of
// its domains (checkRedirect), or serves the app again (RedirectTo nil).
// It returns the domain and its target's hostname ("" none), for the
// audit log. Traefik follows at the service's next deploy.
func (s *Service) SetRedirect(ctx context.Context, serviceID, id string, input RedirectInput) (*Domain, string, error) {
	var target string
	d, err := s.repo.SetRedirect(ctx, serviceID, id, input, func(domains []Domain) error {
		var source *Domain
		for i := range domains {
			if domains[i].ID == id {
				source = &domains[i]
			}
		}
		if source == nil {
			return ErrNotFound
		}
		if input.RedirectTo == nil {
			return nil
		}
		for _, d := range domains {
			if d.ID == *input.RedirectTo {
				target = d.Hostname
			}
		}
		return checkRedirect(*source, *input.RedirectTo, domains)
	})
	return d, target, err
}

func (s *Service) List(ctx context.Context, serviceID string) ([]Domain, error) {
	return s.repo.ListByService(ctx, serviceID)
}

// ListForOrg lists every domain of the workspace's services.
func (s *Service) ListForOrg(ctx context.Context, orgID string) ([]WorkspaceDomain, error) {
	return s.repo.ListByOrg(ctx, orgID)
}

// Delete removes one of the service's domains (ErrNotFound for another's)
// and returns its hostname, for the audit log.
func (s *Service) Delete(ctx context.Context, serviceID, id string) (string, error) {
	return s.repo.Delete(ctx, serviceID, id)
}

// ActivateForService marks all domains for a service as verified after a successful deployment.
func (s *Service) ActivateForService(ctx context.Context, serviceID string) error {
	return s.repo.ActivateForService(ctx, serviceID)
}

// Taken reports whether any service has hostname (a new service's address
// takes the next free name, D-150).
func (s *Service) Taken(ctx context.Context, hostname string) (bool, error) {
	return s.repo.Taken(ctx, hostname)
}
