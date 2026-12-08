package webhook

import (
	"context"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/deployment"
	"github.com/Nickpap21/toft/backend/internal/deploypolicy"
	domainPkg "github.com/Nickpap21/toft/backend/internal/domain"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type certDomains struct {
	domainPkg.Repository
	domains []domainPkg.Domain
}

func (r certDomains) ListByService(context.Context, string) ([]domainPkg.Domain, error) {
	return r.domains, nil
}

// A deploy routes a temporary name over HTTPS, and gives it as TOFT_URL,
// once its certificate is out (D-150): certificate_at decides it.
func TestInputForCertifiedNames(t *testing.T) {
	at := time.Now()
	h := &Handler{log: zap.NewNop(), domainSvc: domainPkg.NewService(certDomains{domains: []domainPkg.Domain{
		{Hostname: "shop.example.com"},
		{Hostname: "web-production-shop.203-0-113-10.sslip.io", CertificateAt: &at},
	}}, nil, zap.NewNop())}
	in := h.inputFor(context.Background(), &service.Service{ID: "0123456789abcdef"}, "org-a", nil, "")
	assert.Equal(t, []string{"shop.example.com", "web-production-shop.203-0-113-10.sslip.io"}, in.Domains)
	assert.Equal(t, []string{"web-production-shop.203-0-113-10.sslip.io"}, in.AccessControl.Certified)
}

// A push deploy and a preview pull with the service's registry login as a
// deploy from the panel does: a token saved without a username is a login.
func TestInputForTokenOnlyRegistryLogin(t *testing.T) {
	h := &Handler{log: zap.NewNop(), domainSvc: domainPkg.NewService(certDomains{}, nil, zap.NewNop())}
	in := h.inputFor(context.Background(), &service.Service{ID: "0123456789abcdef", RegistryServer: "ghcr.io", RegistryPassword: "tok"}, "org-a", nil, "")
	require.NotNil(t, in.RegistryAuth)
	assert.Equal(t, deployment.RegistryAuth{Server: "ghcr.io", Password: "tok"}, *in.RegistryAuth)

	in = h.inputFor(context.Background(), &service.Service{ID: "0123456789abcdef", RegistryUsername: "bot"}, "org-a", nil, "")
	assert.Nil(t, in.RegistryAuth, "a username alone is no login")
}

// A deploy learns which names redirect and where (their target's hostname),
// and TOFT_URL is a name that serves, never one that redirects.
func TestInputForRedirects(t *testing.T) {
	apex := "d-apex"
	h := &Handler{log: zap.NewNop(), domainSvc: domainPkg.NewService(certDomains{domains: []domainPkg.Domain{
		{ID: "d-www", Hostname: "www.shop.example.com", RedirectTo: &apex, RedirectPermanent: true},
		{ID: apex, Hostname: "shop.example.com"},
	}}, nil, zap.NewNop())}
	in := h.inputFor(context.Background(), &service.Service{ID: "0123456789abcdef"}, "org-a", nil, "")
	assert.Equal(t, []string{"www.shop.example.com", "shop.example.com"}, in.Domains)
	assert.Equal(t, map[string]service.Redirect{"www.shop.example.com": {Target: "shop.example.com", Permanent: true}}, in.AccessControl.Redirects)
	assert.Equal(t, "https://shop.example.com", deploypolicy.ServiceURL(in.AccessControl.Serving(in.Domains), in.AccessControl.Certified))
}
