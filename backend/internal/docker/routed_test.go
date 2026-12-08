package docker

import (
	"testing"

	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/assert"
)

func TestRoutedHostsOf(t *testing.T) {
	id := "8f14e45f-0000-0000-0000-000000000000"
	labels := buildTraefikLabels(id, []string{"api.example.com", "*.api.example.com"}, 8080, service.AccessControl{})
	// A label an image might carry for another service's router is not read.
	labels["traefik.http.routers.paas-deadbeef-0.rule"] = "Host(`evil.example.com`)"
	list := []container.Summary{
		{State: "running", Labels: labels},
		{State: "exited", Labels: map[string]string{"traefik.http.routers.paas-8f14e45f-0.rule": "Host(`old.example.com`)"}},
	}
	hosts, running := routedHostsOf(list, id)
	assert.True(t, running)
	assert.Equal(t, map[string]string{"*.api.example.com": "", "api.example.com": ""}, hosts)

	hosts, running = routedHostsOf(list[1:], id)
	assert.False(t, running, "a stopped container routes nothing")
	assert.Empty(t, hosts)
}

// A redirecting name's router names the middleware that sends it on
// (buildTraefikLabels); its target is read from it.
func TestRoutedRedirects(t *testing.T) {
	id := "8f14e45f-0000-0000-0000-000000000000"
	labels := buildTraefikLabels(id, []string{"example.com", "www.example.com"}, 8080, service.AccessControl{
		Redirects: map[string]service.Redirect{"www.example.com": {Target: "example.com", Permanent: true}}})
	// A middleware outside the service's own names is not read.
	labels["traefik.http.routers.paas-8f14e45f-2-redirect.rule"] = "Host(`shop.example.com`)"
	labels["traefik.http.routers.paas-8f14e45f-2-redirect.middlewares"] = "evil-to-x"
	labels["traefik.http.middlewares.evil-to-x.redirectregex.replacement"] = "https://evil.test/${1}"

	hosts, _ := routedHostsOf([]container.Summary{{State: "running", Labels: labels}}, id)
	assert.Equal(t, map[string]string{"example.com": "", "www.example.com": "example.com", "shop.example.com": ""}, hosts)
}

// While a deploy's two slots run, one serving a name and one redirecting
// it, the name reads as redirecting whichever container is listed first.
func TestRoutedRedirectsAcrossSlots(t *testing.T) {
	id := "8f14e45f-0000-0000-0000-000000000000"
	names := []string{"example.com", "www.example.com"}
	serves := container.Summary{State: "running", Labels: buildTraefikLabels(id, names, 8080, service.AccessControl{})}
	redirects := container.Summary{State: "running", Labels: buildTraefikLabels(id, names, 8080, service.AccessControl{
		Redirects: map[string]service.Redirect{"www.example.com": {Target: "example.com", Permanent: true}}})}
	want := map[string]string{"example.com": "", "www.example.com": "example.com"}
	for _, list := range [][]container.Summary{{serves, redirects}, {redirects, serves}} {
		hosts, _ := routedHostsOf(list, id)
		assert.Equal(t, want, hosts)
	}
}

// A temporary (sslip.io) name serves over HTTP, with the same middlewares as
// over HTTPS, while its certificate waits (D-150); every other name's HTTP
// router redirects.
func TestTemporaryNamesServeHTTP(t *testing.T) {
	const id = "0123456789abcdef"
	labels := buildTraefikLabels(id, []string{"shop.example.com", "web-production-shop.203-0-113-10.sslip.io"}, 8080,
		service.AccessControl{IPAllowlist: []string{"10.0.0.0/8"}})
	assert.Equal(t, "redirect-to-https@file", labels["traefik.http.routers.paas-01234567-0-http.middlewares"])
	assert.Equal(t, "secure-headers@file,paas-01234567-ipallow", labels["traefik.http.routers.paas-01234567-1-plain-http.middlewares"])
	assert.Equal(t, labels["traefik.http.routers.paas-01234567-1.middlewares"], labels["traefik.http.routers.paas-01234567-1-plain-http.middlewares"],
		"no less protected over HTTP")
	assert.NotContains(t, labels, "traefik.http.routers.paas-01234567-1-http.rule", "one HTTP router a name")

	labels = buildTraefikLabels(id, []string{"web-production-shop.203-0-113-10.sslip.io"}, 8080,
		service.AccessControl{BasicAuthUser: "admin", BasicAuthPassword: "s3cret"})
	assert.Equal(t, "redirect-to-https@file", labels["traefik.http.routers.paas-01234567-0-http.middlewares"],
		"behind basic auth a temporary name redirects: no password over plain HTTP")

	labels = buildTraefikLabels(id, []string{"web-production-shop.203-0-113-10.sslip.io"}, 8080,
		service.AccessControl{Certified: []string{"web-production-shop.203-0-113-10.sslip.io"}})
	assert.Equal(t, "redirect-to-https@file", labels["traefik.http.routers.paas-01234567-0-http.middlewares"],
		"once its certificate is out a temporary name redirects like any other")
}
