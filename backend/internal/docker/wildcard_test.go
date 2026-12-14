package docker

import (
	"regexp"
	"strings"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/deployment"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWildcardDomainLabels(t *testing.T) {
	const id = "0a1b2c3d-1111-2222-3333-444455556666"
	l := buildTraefikLabels(id, []string{"app.example.org", "*.studio.example.org"}, 8080, service.AccessControl{})

	// An exact host: as before.
	assert.Equal(t, "Host(`app.example.org`)", l["traefik.http.routers.paas-0a1b2c3d-0.rule"])
	assert.Equal(t, "letsencrypt", l["traefik.http.routers.paas-0a1b2c3d-0.tls.certresolver"])
	assert.NotContains(t, l, "traefik.http.routers.paas-0a1b2c3d-0.priority")

	// The wildcard: a regexp at the lowest priority, the DNS-01 resolver and
	// the certificate name given.
	rule := l["traefik.http.routers.paas-0a1b2c3d-1.rule"]
	assert.Equal(t, "HostRegexp(`^[^.]+\\.studio\\.example\\.org$`)", rule)
	assert.Equal(t, "1", l["traefik.http.routers.paas-0a1b2c3d-1.priority"])
	assert.Equal(t, "1", l["traefik.http.routers.paas-0a1b2c3d-1-http.priority"])
	assert.Equal(t, rule, l["traefik.http.routers.paas-0a1b2c3d-1-http.rule"])
	assert.Equal(t, dnsResolver, l["traefik.http.routers.paas-0a1b2c3d-1.tls.certresolver"])
	assert.Equal(t, "*.studio.example.org", l["traefik.http.routers.paas-0a1b2c3d-1.tls.domains[0].main"])

	// The regexp matches one label in front, nothing else.
	re := regexp.MustCompile(strings.TrimSuffix(strings.TrimPrefix(rule, "HostRegexp(`"), "`)"))
	for host, want := range map[string]bool{
		"acme.studio.example.org": true, "studio.example.org": false, "a.b.studio.example.org": false,
		"acme.studioxexample.org": false, "acme.studio.example.org.evil.com": false,
	} {
		assert.Equal(t, want, re.MatchString(host), host)
	}
}

// A name that redirects gets routers and a middleware of its own in place
// of the serving pair: its own certificate, the path and query kept, and the
// redirect before basic auth and the allowlist, which are the target's. A
// request the redirect's regex doesn't match goes on to the next handler
// (Traefik's redirectregex), so over HTTPS the service's basic auth and
// allowlist come after it, and over HTTP the redirect to HTTPS (SEC-031).
func TestRedirectLabels(t *testing.T) {
	const id = "0a1b2c3d-1111-2222-3333-444455556666"
	ac := service.AccessControl{BasicAuthUser: "u", BasicAuthPassword: "p", IPAllowlist: []string{"10.0.0.0/8"},
		Redirects: map[string]service.Redirect{
			"www.example.org": {Target: "example.org", Permanent: true},
			"old.example.org": {Target: "example.org"},
		}}
	l := buildTraefikLabels(id, []string{"example.org", "www.example.org", "old.example.org"}, 8080, ac)
	const routers, middlewares = "traefik.http.routers.paas-0a1b2c3d-", "traefik.http.middlewares."

	assert.Equal(t, "secure-headers@file,paas-0a1b2c3d-basicauth,paas-0a1b2c3d-ipallow", l[routers+"0.middlewares"], "the target serves behind the whole chain")
	assert.NotContains(t, l, routers+"1.rule", "a redirecting name has no serving router")
	assert.NotContains(t, l, routers+"1-http.rule")

	www := redirectRouter(t, l, "www.example.org")
	require.Regexp(t, `^traefik\.http\.routers\.paas-0a1b2c3d-[0-9a-f]{8}-redirect$`, www)
	mw, _, _ := strings.Cut(l[www+"-http.middlewares"], ",")
	require.Regexp(t, `^paas-0a1b2c3d-to-[0-9a-f]{8}$`, mw)
	assert.Equal(t, mw+",redirect-to-https@file", l[www+"-http.middlewares"], "over HTTP nothing reaches the app, and no password is asked")
	assert.Equal(t, "websecure", l[www+".entrypoints"])
	assert.Equal(t, "letsencrypt", l[www+".tls.certresolver"], "its own certificate")
	assert.Equal(t, "secure-headers@file,"+mw+",paas-0a1b2c3d-basicauth,paas-0a1b2c3d-ipallow", l[www+".middlewares"],
		"the redirect first; what it doesn't match meets the service's basic auth and allowlist")
	assert.Equal(t, "Host(`www.example.org`)", l[www+"-http.rule"])
	assert.Equal(t, "web", l[www+"-http.entrypoints"])
	assert.Equal(t, "true", l[middlewares+mw+".redirectregex.permanent"])
	assert.Equal(t, "8080", l["traefik.http.services.paas-svc-0a1b2c3d.loadbalancer.server.port"])

	// Over HTTP or HTTPS, to the same path and query on the target.
	re := regexp.MustCompile(l[middlewares+mw+".redirectregex.regex"])
	for _, from := range []string{"http://www.example.org/a/b?c=d", "https://www.example.org/a/b?c=d"} {
		assert.Equal(t, "https://example.org/a/b?c=d", re.ReplaceAllString(from, l[middlewares+mw+".redirectregex.replacement"]))
	}
	assert.Equal(t, "https://example.org/", re.ReplaceAllString("https://www.example.org/", l[middlewares+mw+".redirectregex.replacement"]))

	// A temporary redirect to the same name is another middleware.
	temporary := strings.Split(l[redirectRouter(t, l, "old.example.org")+".middlewares"], ",")[1]
	assert.NotEqual(t, mw, temporary)
	assert.Equal(t, "false", l[middlewares+temporary+".redirectregex.permanent"])

	// The routers and the middleware are named by what they do: the
	// service's other names don't change them.
	alone := buildTraefikLabels(id, []string{"www.example.org", "example.org"}, 8080, ac)
	assert.Equal(t, l[www+"-http.middlewares"], alone[www+"-http.middlewares"])

	// A compose stack: each router names the service, and "$" is doubled
	// for compose's interpolation.
	route := &deployment.ComposeRoute{Service: "web", Port: 8080, Domains: []string{"example.org", "www.example.org"}, Access: ac}
	assert.Equal(t, "paas-svc-0a1b2c3d", composeRouteLabels(id, "paas-network", route)[www+".service"])
	out, err := composeRouteOverride(id, "", "paas-network", route)
	require.NoError(t, err)
	assert.Contains(t, string(out), "https://example.org/$${1}")
}

// Without basic auth or an allowlist a redirect router has nothing after
// the redirect over HTTPS: what it doesn't match is served as by the target.
func TestRedirectLabelsWithoutAccessControl(t *testing.T) {
	const id = "0a1b2c3d-1111-2222-3333-444455556666"
	l := buildTraefikLabels(id, []string{"example.org", "www.example.org"}, 8080, service.AccessControl{
		Redirects: map[string]service.Redirect{"www.example.org": {Target: "example.org", Permanent: true}}})
	www := redirectRouter(t, l, "www.example.org")
	mw, _, _ := strings.Cut(l[www+"-http.middlewares"], ",")
	assert.Equal(t, "secure-headers@file,"+mw, l[www+".middlewares"])
	assert.Equal(t, mw+",redirect-to-https@file", l[www+"-http.middlewares"])
}

// Compose interpolates $, so the override doubles it; the stack's container
// gets the rule with a single $.
func TestWildcardRuleSurvivesComposeEscaping(t *testing.T) {
	out, err := composeRouteOverride("0a1b2c3d-1111-2222-3333-444455556666", "", "paas-network", &deploymentRouteForTest)
	require.NoError(t, err)
	assert.Contains(t, string(out), "example\\.org$$`)")
}

var deploymentRouteForTest = deployment.ComposeRoute{Service: "web", Port: 8080, Domains: []string{"*.example.org"}}

// A preview's routers share one certificate for all its addresses, or its
// wildcard from the DNS-01 resolver (D-97).
func TestPreviewCertificateLabels(t *testing.T) {
	id := "11111111-2222-3333-4444-555555555555"
	l := buildTraefikLabels(id, []string{"pr-42-web.preview.example.com"}, 3000, service.AccessControl{
		TLSDomains: []string{"pr-42-web.preview.example.com", "pr-42-api.preview.example.com"}})
	if l["traefik.http.routers.paas-11111111-0.tls.domains[0].main"] != "pr-42-web.preview.example.com" ||
		l["traefik.http.routers.paas-11111111-0.tls.domains[0].sans"] != "pr-42-api.preview.example.com" ||
		l["traefik.http.routers.paas-11111111-0.tls.certresolver"] != "letsencrypt" {
		t.Fatalf("labels = %v", l)
	}
	l = buildTraefikLabels(id, []string{"pr-42-web.preview.example.com"}, 3000, service.AccessControl{
		TLSDomains: []string{"*.preview.example.com"}, TLSResolver: "letsencrypt-dns"})
	if l["traefik.http.routers.paas-11111111-0.tls.domains[0].main"] != "*.preview.example.com" ||
		l["traefik.http.routers.paas-11111111-0.tls.certresolver"] != "letsencrypt-dns" ||
		l["traefik.http.routers.paas-11111111-0.rule"] != "Host(`pr-42-web.preview.example.com`)" {
		t.Fatalf("wildcard labels = %v", l)
	}
}

// redirectRouter is the label prefix of hostname's redirect router over
// HTTPS in l.
func redirectRouter(t *testing.T, l map[string]string, hostname string) string {
	t.Helper()
	for k, v := range l {
		if r, ok := strings.CutSuffix(k, "-redirect.rule"); ok && v == "Host(`"+hostname+"`)" {
			return r + "-redirect"
		}
	}
	t.Fatalf("no redirect router for %s", hostname)
	return ""
}
