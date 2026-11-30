package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/rollout/fakedocker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func noOwnAddrs() ([]net.Addr, error) { return nil, nil }

// A Loki address that leads to this server is refused, as a name that
// resolves to it or written as an IP in any form (D-148: 127.0.0.1 is
// another workspace's Loki on a shared server), and so is one of its
// Docker networks' addresses; the 127.0.0.1 address Toft gives the catalog
// Loki itself is dialled, and no redirect is followed to one.
func TestLokiClientRefusesANameForThisServer(t *testing.T) {
	pushed := 0
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/loki/api/v1/push", http.StatusTemporaryRedirect)
			return
		}
		pushed++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer loki.Close()
	u, err := url.Parse(loki.URL)
	require.NoError(t, err)
	port := u.Port()

	names := map[string][]netip.Addr{
		"loki.example":   {netip.MustParseAddr("127.0.0.1")},
		"mapped.example": {netip.MustParseAddr("::ffff:127.0.0.1")},
		"any.example":    {netip.MustParseAddr("0.0.0.0")},
		"mapany.example": {netip.MustParseAddr("::ffff:0.0.0.0")},
		"meta.example":   {netip.MustParseAddr("169.254.169.254")},
		"bridge.example": {netip.MustParseAddr("172.18.0.5")},
		"both.example":   {netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("127.0.0.1")},
	}
	lookup := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if ips, ok := names[host]; ok {
			return ips, nil
		}
		return nil, errors.New("no such host")
	}
	c := lokiClient(lookup, func(context.Context) ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}, nil
	}, noOwnAddrs)
	post := func(raw string) (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPost, raw, strings.NewReader("{}"))
		require.NoError(t, err)
		return c.Do(req)
	}

	for name := range names {
		_, err := post("http://" + name + ":" + port + "/loki/api/v1/push")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "is this server", name)
	}
	for _, host := range []string{"[::ffff:0.0.0.0]", "[::ffff:127.0.0.1]", "0.0.0.0", "[::]", "[::1]", "127.0.0.2", "169.254.169.254", "172.18.0.5"} {
		_, err := post("http://" + host + ":" + port + "/loki/api/v1/push")
		require.Error(t, err, host)
		assert.Contains(t, err.Error(), "is this server", host)
	}
	// The transport maps a host to ASCII (IDNA) before it dials: written in
	// fullwidth digits, 127.0.0.1 would reach the dialer as 127.0.0.1.
	for _, host := range []string{"１２７.０.０.１", "127.0.0.１", "１２７．０．０．１"} {
		_, err := post("http://" + host + ":" + port + "/loki/api/v1/push")
		require.Error(t, err, host)
		assert.Contains(t, err.Error(), "written in other characters", host)
	}
	assert.Zero(t, pushed, "nothing reached the loopback Loki by a name or another form of its address")

	resp, err := post("http://127.0.0.1:" + port + "/loki/api/v1/push")
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	assert.Equal(t, 1, pushed, "the address Toft gives is dialled")

	resp, err = post("http://127.0.0.1:" + port + "/redirect")
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode, "a redirect is an answer, not followed")
	assert.Equal(t, 1, pushed)
}

// The Docker networks unread, nothing a person set is dialled.
func TestLokiClientNeedsTheDockerNetworks(t *testing.T) {
	c := lokiClient(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.7")}, nil
	}, func(context.Context) ([]netip.Prefix, error) { return nil, errors.New("docker is away") }, noOwnAddrs)
	_, err := c.Post("http://loki.example:3100/loki/api/v1/push", "application/json", strings.NewReader("{}"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Docker networks")
}

// The machine's own interface addresses are refused as a Loki address,
// written as an IP or as a name, except on ports 80 and 443 (Traefik's, which
// route by name to the workspace's own Loki); a Docker network's address
// (a bridge's gateway is an interface address too) and AWS's IPv6 metadata
// address are refused on any port, and unread interfaces refuse everything.
func TestLokiClientRefusesOwnAddressesExceptWebPorts(t *testing.T) {
	names := map[string][]netip.Addr{"own.example": {netip.MustParseAddr("203.0.113.50")}}
	lookup := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if ips, ok := names[host]; ok {
			return ips, nil
		}
		return nil, errors.New("no such host")
	}
	subnets := func(context.Context) ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16"), netip.MustParsePrefix("fd00:dead::/64")}, nil
	}
	own := func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("203.0.113.50"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("172.18.0.1"), Mask: net.CIDRMask(16, 32)},
			&net.IPNet{IP: net.ParseIP("2001:db8::50"), Mask: net.CIDRMask(64, 128)},
			&net.IPAddr{IP: net.ParseIP("10.0.0.9")},
		}, nil
	}
	post := func(c *http.Client, raw string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, strings.NewReader("{}"))
		require.NoError(t, err)
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	c := lokiClient(lookup, subnets, own)

	for _, refused := range []string{
		"http://203.0.113.50:3100", "https://203.0.113.50:8443", "http://own.example:3100", "http://10.0.0.9:3100",
		"http://[2001:db8::50]:3100", "http://203.0.113.50:8080", "http://[2001:db8::50%25eth0]:3100", "http://[fd00:dead::2%25x]:3100",
		"https://172.18.0.1", "http://172.18.0.1:80", "https://172.18.0.5", "https://[fd00:ec2::254]", "http://[fd00:ec2::254]:3100",
	} {
		err := post(c, refused)
		if assert.Error(t, err, refused) {
			assert.Contains(t, err.Error(), "is this server", refused)
		}
	}
	for _, allowed := range []string{"https://203.0.113.50", "http://203.0.113.50", "https://own.example:443", "http://10.0.0.9:80", "https://[2001:db8::50]"} {
		if err := post(c, allowed); err != nil { // dialled, and nothing listens there: not refused
			assert.NotContains(t, err.Error(), "is this server", allowed)
		}
	}

	c = lokiClient(lookup, subnets, func() ([]net.Addr, error) { return nil, errors.New("no interfaces") })
	err := post(c, "https://203.0.113.50")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interface")
}

// The agent's shipper reads its Docker's networks at each dial: with no
// address pool set, a container's address on a network that exists is
// refused, and a private address outside every one of them is dialled.
func TestShipperRefusesAContainersAddressWithNoAddressPool(t *testing.T) {
	f := fakedocker.New(t)
	f.AddNetwork("paas-env-other-workspace", nil).Subnet = "172.19.0.0/16"
	c := newShipper(f.Client()).http
	post := func(raw string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, strings.NewReader("{}"))
		require.NoError(t, err)
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	for _, refused := range []string{"http://172.19.0.7:3100/loki/api/v1/push", "https://172.19.0.7/loki/api/v1/push"} {
		err := post(refused)
		if assert.Error(t, err, refused) {
			assert.Contains(t, err.Error(), "is this server", refused)
		}
	}
	// 198.18.0.0/15 is for benchmarks: no machine's own, and on no network here.
	if err := post("http://198.18.255.1:3100/loki/api/v1/push"); err != nil {
		assert.NotContains(t, err.Error(), "is this server")
		assert.NotContains(t, err.Error(), "Docker networks")
	}
}
