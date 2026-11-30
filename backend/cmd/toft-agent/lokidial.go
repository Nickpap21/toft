package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Nickpap21/toft/backend/pkg/netcheck"
	"golang.org/x/net/idna"
)

// lokiClient is the shipper's HTTP client. A Loki address that leads to
// this machine or to one of its containers is refused, written as an IP
// (in any form: [::ffff:0.0.0.0] is this machine too) or as a name that
// resolves to one: there it is another workspace's Loki on a shared server
// (D-148), or a service nothing outside should reach. The one exception is
// 127.0.0.1 as written, which is Toft's to give, where the catalog Loki of
// the service's own workspace listens (observability.LokiTarget.ShipTo);
// the panel hands out no other address of this machine. The machine's other
// own addresses (ownAddrs: its interfaces') are refused too, except on
// ports 80 and 443, Traefik's, which route by name to the workspace's own
// Loki. subnets are the Docker networks' here. Redirects aren't followed, or a Loki elsewhere
// could send the push on to 127.0.0.1.
func lokiClient(lookup func(ctx context.Context, network, host string) ([]netip.Addr, error), subnets func(context.Context) ([]netip.Prefix, error), ownAddrs func() ([]net.Addr, error)) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil // a proxy would dial for us, unchecked
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if host == "127.0.0.1" {
			return d.DialContext(ctx, network, addr)
		}
		ip, err := netip.ParseAddr(host)
		ips := []netip.Addr{ip}
		if err != nil {
			if ips, err = lookup(ctx, "ip", host); err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%s has no address", host)
			}
		}
		nets, err := subnets(ctx)
		if err != nil {
			return nil, fmt.Errorf("list this server's Docker networks: %w", err)
		}
		addrs, err := ownAddrs()
		if err != nil {
			return nil, fmt.Errorf("list this server's interface addresses: %w", err)
		}
		var own []netip.Addr
		for _, a := range addrs {
			text, _, _ := strings.Cut(a.String(), "/") // an *net.IPNet prints address/length
			ip, err := netip.ParseAddr(text)
			if err != nil {
				return nil, fmt.Errorf("read this server's interface address %s: %w", a, err)
			}
			own = append(own, ip.Unmap())
		}
		for i, ip := range ips {
			ip = ip.Unmap().WithZone("") // a zone names the same address, and matches no list
			ips[i] = ip
			// Ports 80 and 443 are Traefik's, which routes by name to the
			// workspace's own services: the server's own address passes
			// there, a Docker network's (a bridge's gateway is an interface
			// address too) never.
			ownRefused := port != "80" && port != "443" && slices.Contains(own, ip)
			if netcheck.IsLocal(ip) || ownRefused || slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(ip) }) {
				return nil, fmt.Errorf("Loki's address %s is this server (%s): only the Loki Toft wires itself is reached on 127.0.0.1", host, ip)
			}
		}
		// The addresses checked are the ones dialled: no second lookup.
		var last error
		for _, ip := range ips {
			c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: asciiHost{t},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// asciiHost refuses a Loki URL whose host is an IP address written in
// other characters: the transport maps the host to ASCII (IDNA) before it
// dials, so http://１２７.０.０.１:39100 would reach the dialer above as
// 127.0.0.1, the address it lets through as Toft's own. A name in other
// characters still goes, as the xn-- name the dialer resolves and checks.
type asciiHost struct{ http.RoundTripper }

func (a asciiHost) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	for i := 0; i < len(host); i++ {
		if host[i] < utf8.RuneSelf {
			continue
		}
		ascii, err := idna.Lookup.ToASCII(host)
		if _, ipErr := netip.ParseAddr(ascii); err != nil || ipErr == nil {
			return nil, fmt.Errorf("Loki's address %q is an IP address written in other characters: write it in ASCII", host)
		}
		break
	}
	return a.RoundTripper.RoundTrip(r)
}
