package domain

import (
	"errors"
	"strings"
	"time"
)

type Status string

const (
	StatusPending  Status = "pending"
	StatusVerified Status = "verified"
	StatusFailed   Status = "failed"
)

// Domain represents a custom domain attached to a Service.
type Domain struct {
	ID         string    `json:"id"`
	ServiceID  string    `json:"service_id"`
	Hostname   string    `json:"hostname"`
	TLSEnabled bool      `json:"tls_enabled"`
	Status     Status    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// CreatedBy is who added it: a name, "" when not recorded (before 0023).
	CreatedBy string `json:"created_by"`
	// RoutedAt is the first successful deploy that routed it; nil until then.
	RoutedAt *time.Time `json:"routed_at"`
	// CertificateAt is when a valid certificate first answered for it; nil
	// while one is pending (D-150).
	CertificateAt *time.Time `json:"certificate_at"`
	// Temporary: under sslip.io (D-150).
	Temporary bool `json:"temporary"`
	// RedirectTo is the id of the service's domain its visitors are sent
	// to, keeping the path and query; nil serves the app (0090).
	RedirectTo        *string `json:"redirect_to"`
	RedirectPermanent bool    `json:"redirect_permanent"`
}

// WorkspaceDomain is a domain on the workspace's Domains page (D-48),
// with where it routes to.
type WorkspaceDomain struct {
	ID        string     `json:"id"`
	Hostname  string     `json:"hostname"`
	CreatedAt time.Time  `json:"created_at"`
	CreatedBy string     `json:"created_by"`
	RoutedAt  *time.Time `json:"routed_at"`
	// CertificateAt and Temporary as on Domain.
	CertificateAt *time.Time `json:"certificate_at"`
	Temporary     bool       `json:"temporary"`
	// RedirectTo and RedirectPermanent as on Domain.
	RedirectTo        *string `json:"redirect_to"`
	RedirectPermanent bool    `json:"redirect_permanent"`
	ServiceID         string  `json:"service_id"`
	Service           string  `json:"service_name"`
	// Scope is the service's: environment, project or org (a workspace
	// service, which has no project).
	Scope       string `json:"scope"`
	ProjectID   string `json:"project_id"`
	Project     string `json:"project_name"`
	Environment string `json:"environment_name"`
	// ServerID is "" for the panel host.
	ServerID string `json:"server_id"`
}

// IsTemporary reports whether a name is under sslip.io: an address for a
// first look, whose certificates Let's Encrypt limits for everyone at once
// (D-150).
func IsTemporary(hostname string) bool {
	return strings.HasSuffix(hostname, ".sslip.io")
}

// TemporarySuffix is what ends the temporary names pointing at an IPv4
// address: ".203-0-113-10.sslip.io".
func TemporarySuffix(ip string) string {
	return "." + strings.ReplaceAll(ip, ".", "-") + ".sslip.io"
}

// MoveTemporary is hostname moved from the server at fromIP to the one at
// toIP (D-150): a temporary name pointing at fromIP points at toIP; any
// other name is unchanged.
func MoveTemporary(hostname, fromIP, toIP string) string {
	if fromIP == "" || toIP == "" {
		return hostname
	}
	if label, ok := strings.CutSuffix(hostname, TemporarySuffix(fromIP)); ok {
		return label + TemporarySuffix(toIP)
	}
	return hostname
}

var (
	// ErrNotFound is a domain that is not the service's.
	ErrNotFound = errors.New("domain not found")
	// ErrNoPort: Traefik routes a domain to the port a service listens on.
	ErrNoPort = errors.New("this service has no port, so it can't take a domain: set its port in Settings first")
	// ErrHostnameTaken: a hostname belongs to one service on the instance.
	ErrHostnameTaken = errors.New("this hostname already belongs to a service: each hostname can belong to only one service on the instance")

	// ErrPreviewService: a preview's copy has the address Toft gave it and
	// no other.
	ErrPreviewService = errors.New("a preview's service keeps the address Toft gave it: add the domain to the service it copies")

	// A temporary address refused (AddTemporary), or a name under sslip.io
	// typed in (Create).
	ErrNoHTTPPort               = errors.New("this service has no HTTP port, so a web address would have nothing to open")
	ErrNoPublicAddress          = errors.New("this service's server has no public IPv4 address for an sslip.io name to point at: a domain of your own still works")
	ErrTemporaryExists          = errors.New("this service already has a temporary address: remove it to get a new one")
	ErrProtectionRequired       = errors.New("this service has no login of its own: set basic auth or an IP allowlist under Access control first, or add its temporary address with protection login or caller_address")
	ErrProtectionExists         = errors.New("this service already has basic auth or an IP allowlist under Access control: add the address without protection")
	ErrNoCallerAddress          = errors.New("Toft doesn't see you at a public IPv4 address, so it can't allow only yours: add the address with a login instead")
	ErrTemporaryTakesNoHostname = errors.New("a temporary address takes no hostname or redirect: Toft names it")
	ErrTemporaryTakesNoOptions  = errors.New("a temporary address is served over HTTPS and redirects nowhere: leave tls_enabled and redirect_permanent out")
	ErrProtectionNeedsTemporary = errors.New("protection goes with temporary: true")
)

// What stands in front of a service with a temporary address: a request's
// protection, and what TemporaryTarget.Protection asks for.
const (
	ProtectionLogin         = "login"
	ProtectionCallerAddress = "caller_address"
	ProtectionRequired      = "required"
	ProtectionOffered       = "offered"
)

// TemporaryTarget is a service as its temporary address needs it: the name
// it would get, whether basic auth or an IP allowlist is in front of it
// (Protected), and when not, whether one must be (ProtectionRequired: the
// app has no login of its own) or is offered (an admin tool).
type TemporaryTarget struct {
	Hostname   string
	Protected  bool
	Protection string
}

// TemporaryInfo is what adding a temporary address to a service would do
// now: Hostname, or Reason for none (no_http_port, no_public_address,
// temporary_exists, with the name it has). CallerAddress is the caller's
// address as Toft sees it, "" when it isn't a public IPv4 one.
type TemporaryInfo struct {
	Hostname      string `json:"hostname"`
	Reason        string `json:"reason"`
	Protection    string `json:"protection"`
	CallerAddress string `json:"caller_address"`
}

// Login is a basic auth Toft generated, its password shown once.
type Login struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

// Created is a temporary address just added, with the login generated for
// it (ProtectionLogin).
type Created struct {
	Domain
	Login *Login `json:"login,omitempty"`
}

type CreateInput struct {
	// Hostname is checked by ValidHostname (lowercased first): a DNS name,
	// or a wildcard "*.example.com".
	Hostname   string `json:"hostname" binding:"max=253"`
	TLSEnabled bool   `json:"tls_enabled"`
	// Temporary asks for the service's sslip.io name instead of Hostname
	// (AddTemporary), with Protection in front of the service.
	Temporary  bool   `json:"temporary"`
	Protection string `json:"protection" binding:"omitempty,oneof=login caller_address"`
	// RedirectTo makes it redirect to another of the service's domains
	// (checkRedirect); RedirectPermanent nil is permanent.
	RedirectTo        *string `json:"redirect_to"`
	RedirectPermanent *bool   `json:"redirect_permanent"`
}

// RedirectInput sets where a domain's visitors go: RedirectTo nil serves
// the app; RedirectPermanent nil keeps the kind it had.
type RedirectInput struct {
	RedirectTo        *string
	RedirectPermanent *bool
}
