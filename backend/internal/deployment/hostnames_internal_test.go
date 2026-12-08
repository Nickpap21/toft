package deployment

import (
	"context"
	"reflect"
	"testing"
	"time"

	"go.uber.org/zap"

	domainPkg "github.com/Nickpap21/toft/backend/internal/domain"
	serviceManager "github.com/Nickpap21/toft/backend/internal/service"
)

// serviceDomains answers ListByService only.
type serviceDomains struct {
	domainPkg.Repository
	domains []domainPkg.Domain
}

func (r serviceDomains) ListByService(context.Context, string) ([]domainPkg.Domain, error) {
	return r.domains, nil
}

// A deploy and a rollback learn the service's names, the ones a
// certificate answered for, and the ones that redirect with their
// target's hostname: without the last, a redirecting name serves the app.
func TestHostnamesForService(t *testing.T) {
	at, apex, gone := time.Now(), "d-apex", "d-gone"
	s := &Service{log: zap.NewNop(), domainSvc: domainPkg.NewService(serviceDomains{domains: []domainPkg.Domain{
		{ID: "d-www", Hostname: "www.shop.example.com", RedirectTo: &apex},
		{ID: apex, Hostname: "shop.example.com", CertificateAt: &at},
		{ID: "d-old", Hostname: "old.example.com", RedirectTo: &apex, RedirectPermanent: true},
		{ID: "d-lost", Hostname: "lost.example.com", RedirectTo: &gone},
	}}, nil, zap.NewNop())}
	hostnames, certified, redirects := s.hostnamesForService(context.Background(), "svc")
	if want := []string{"www.shop.example.com", "shop.example.com", "old.example.com", "lost.example.com"}; !reflect.DeepEqual(hostnames, want) {
		t.Errorf("hostnames %v", hostnames)
	}
	if !reflect.DeepEqual(certified, []string{"shop.example.com"}) {
		t.Errorf("certified %v", certified)
	}
	want := map[string]serviceManager.Redirect{
		"www.shop.example.com": {Target: "shop.example.com"},
		"old.example.com":      {Target: "shop.example.com", Permanent: true},
	}
	if !reflect.DeepEqual(redirects, want) {
		t.Errorf("redirects %v, want %v (a target that isn't the service's serves)", redirects, want)
	}
}
