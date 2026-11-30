package deployment

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/observability"
	"github.com/Nickpap21/toft/backend/internal/rollout"
	"github.com/Nickpap21/toft/backend/internal/rollout/fakedocker"
	"github.com/Nickpap21/toft/backend/internal/server"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
)

// lokiQuerier answers with the project's Loki when one is set, else the
// workspace's, as the repository does.
type lokiQuerier struct {
	workspace, project map[string]string
	local              map[string]observability.LokiTarget // a workspace's catalog Loki, no address
}

func (q lokiQuerier) LokiFor(_ context.Context, orgID, projectID string) (observability.LokiTarget, error) {
	if u := q.project[projectID]; u != "" {
		return observability.LokiTarget{URL: u}, nil
	}
	if u := q.workspace[orgID]; u != "" {
		return observability.LokiTarget{URL: u}, nil
	}
	return q.local[orgID], nil
}

// lokiOrch is an Orchestrator that says whether it has the Loki driver.
type lokiOrch struct {
	Orchestrator
	has bool
}

func (o lokiOrch) HasLokiDriver(context.Context) (bool, error) { return o.has, nil }

func TestLokiForEveryDeploy(t *testing.T) {
	q := lokiQuerier{
		workspace: map[string]string{"org": "https://loki.example.com", "aliased": "http://loki:3100"},
		project:   map[string]string{"own": "https://loki.own.example.com"},
	}
	s := &Service{observabilityQuerier: q, log: zap.NewNop()}
	var lines []string
	log := func(l string) { lines = append(lines, l) }

	assert.Equal(t, "https://loki.own.example.com", s.lokiFor(context.Background(), TriggerInput{OrgID: "org", ProjectID: "own"}, lokiOrch{has: true}, log),
		"a project's own Loki comes first")
	assert.Equal(t, "https://loki.example.com", s.lokiFor(context.Background(), TriggerInput{OrgID: "org", ProjectID: "other"}, lokiOrch{has: true}, log))
	assert.Empty(t, lines)

	assert.Empty(t, s.lokiFor(context.Background(), TriggerInput{OrgID: "aliased"}, lokiOrch{has: true}, log), "an alias never resolves in the log driver")
	assert.Contains(t, lines[0], "is a container alias")

	assert.Empty(t, s.lokiFor(context.Background(), TriggerInput{OrgID: "org"}, lokiOrch{has: false}, log), "no driver: the container would not start")
	assert.Contains(t, lines[1], "no Loki log driver")

	assert.Empty(t, (&Service{log: zap.NewNop()}).lokiFor(context.Background(), TriggerInput{OrgID: "org"}, lokiOrch{has: true}, log))
}

// D-148's 1.0: with no address, a service on Loki's own server sends to its
// 127.0.0.1 port; elsewhere its logs stay put and the deploy log says why;
// Loki keeps its own logs.
func TestLokiForOnLokisServer(t *testing.T) {
	loki := observability.LokiTarget{ServiceID: "loki-svc", ServerID: "srv-1", Server: "fsn1-prod-01", Port: 39100}
	panel := observability.LokiTarget{ServiceID: "loki-svc", Port: 39101}
	legacy := observability.LokiTarget{URL: "http://loki:3100", ServiceID: "loki-svc", ServerID: "srv-1", Port: 39102} // an alias from before D-48
	q := lokiQuerier{local: map[string]observability.LokiTarget{"org": loki, "single": panel, "legacy": legacy}}
	s := &Service{observabilityQuerier: q, log: zap.NewNop()}
	var lines []string
	log := func(l string) { lines = append(lines, l) }
	ctx := context.Background()

	assert.Equal(t, "http://127.0.0.1:39100", s.lokiFor(ctx, TriggerInput{OrgID: "org", ServiceID: "app", ServerID: "srv-1"}, lokiOrch{has: true}, log))
	assert.Equal(t, "→ Logs go to Loki on this server (127.0.0.1:39100)", lines[0])

	assert.Empty(t, s.lokiFor(ctx, TriggerInput{OrgID: "org", ServiceID: "app", ServerID: "srv-2"}, lokiOrch{has: true}, log))
	assert.Contains(t, lines[1], "Loki runs on fsn1-prod-01, and central logs from other servers need an external Loki address")

	assert.Empty(t, s.lokiFor(ctx, TriggerInput{OrgID: "org", ServiceID: "app"}, lokiOrch{has: true}, log), "the panel's server is another server")
	assert.Empty(t, s.lokiFor(ctx, TriggerInput{OrgID: "org", ServiceID: "loki-svc", ServerID: "srv-1"}, lokiOrch{has: true}, log), "Loki's own logs stay local")
	assert.Len(t, lines, 3, "and Loki's deploy says nothing about it")

	assert.Equal(t, "http://127.0.0.1:39101", s.lokiFor(ctx, TriggerInput{OrgID: "single", ServiceID: "app"}, lokiOrch{has: true}, log),
		"a single-server install: Loki and the app on the panel's server")
	assert.Equal(t, "http://127.0.0.1:39102", s.lokiFor(ctx, TriggerInput{OrgID: "legacy", ServiceID: "app", ServerID: "srv-1"}, lokiOrch{has: true}, log),
		"an old alias address doesn't hide Loki on this server")
	assert.Empty(t, s.lokiFor(ctx, TriggerInput{OrgID: "org", ServiceID: "app", ServerID: "srv-1"}, lokiOrch{has: false}, log), "no driver: the container would not start")
	assert.Equal(t, "→ Logs stay on this server: it has no Loki log driver plugin (Re-provision installs it)", lines[len(lines)-1],
		"and the log says only that")
}

func TestIsContainerAlias(t *testing.T) {
	for raw, want := range map[string]bool{
		"http://loki:3100":                  true,
		"https://loki.example.com":          false,
		"http://10.0.0.5:3100":              false,
		"http://[2a01:4f8::1]:3100":         false,
		"http://localhost:3100":             false,
		"https://loki.example.com/push?x=1": false,
	} {
		assert.Equal(t, want, IsContainerAlias(raw), raw)
	}
}

// subnetOrch is an Orchestrator that lists its server's Docker networks.
type subnetOrch struct {
	Orchestrator
	subnets []netip.Prefix
	err     error
}

func (o subnetOrch) DockerSubnets(context.Context) ([]netip.Prefix, error) { return o.subnets, o.err }

// An address a person set never leads Docker's log driver to the server
// itself or to one of its containers, written as an IP or as a name; an
// http name is pinned to the address checked, an https one is left to its
// certificate; Toft's own 127.0.0.1 and an agent server pass untouched.
func TestLokiChecked(t *testing.T) {
	names := map[string][]netip.Addr{
		"loki.example.com":   {netip.MustParseAddr("2001:db8::7"), netip.MustParseAddr("203.0.113.7")},
		"v6.example.com":     {netip.MustParseAddr("2001:db8::7")},
		"loop.example.com":   {netip.MustParseAddr("127.0.0.1")},
		"mapped.example.com": {netip.MustParseAddr("::ffff:0.0.0.0")},
		"meta.example.com":   {netip.MustParseAddr("169.254.169.254")},
		"bridge.example.com": {netip.MustParseAddr("172.18.0.5")},
		"both.example.com":   {netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("::ffff:127.0.0.1")},
	}
	s := &Service{log: zap.NewNop(), lookupIP: func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if ips, ok := names[host]; ok {
			return slices.Clone(ips), nil
		}
		return nil, errors.New("no such host")
	}}
	s.hostAddrs = hostAddrs{own: []netip.Addr{netip.MustParseAddr("198.51.100.9")}}
	orch := subnetOrch{subnets: []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}}
	var lines []string
	check := func(in TriggerInput) (string, string) {
		lines = nil
		return s.lokiChecked(context.Background(), in, orch, func(l string) { lines = append(lines, l) })
	}

	for _, refused := range []string{
		"http://loop.example.com:39100", "https://loop.example.com", "http://mapped.example.com:39100", "http://meta.example.com",
		"http://bridge.example.com:3100", "http://both.example.com:3100", "http://172.18.0.5:3100", "https://172.18.0.5",
		"http://[::ffff:0.0.0.0]:39100", "http://[::ffff:127.0.0.1]:39100", "http://nowhere.example.com:3100",
	} {
		addr, pin := check(TriggerInput{LokiURL: refused})
		assert.Empty(t, addr+pin, refused)
		if assert.Len(t, lines, 1, refused) {
			assert.Contains(t, lines[0], "→ Logs stay on this server: Loki's address, "+refused, refused)
		}
	}

	addr, pin := check(TriggerInput{LokiURL: "http://loki.example.com:3100"})
	assert.Equal(t, "http://loki.example.com:3100", addr, "the name stays, for the request")
	assert.Equal(t, "203.0.113.7:3100", pin, "the IPv4 address checked is the one connected to")
	assert.Equal(t, []string{"→ Logs go to Loki at loki.example.com, reached at 203.0.113.7 until the next deploy"}, lines)

	_, pin = check(TriggerInput{LokiURL: "http://v6.example.com"})
	assert.Equal(t, "[2001:db8::7]:80", pin)

	for _, unpinned := range []string{"https://loki.example.com", "https://nowhere.example.com", "http://203.0.113.7:3100", "http://10.0.0.5:3100", "http://127.0.0.1:39100", ""} {
		addr, pin := check(TriggerInput{LokiURL: unpinned})
		assert.Equal(t, unpinned, addr)
		assert.Empty(t, pin, unpinned)
		assert.Empty(t, lines, unpinned)
	}

	addr, pin = check(TriggerInput{LokiURL: "http://loop.example.com:39100", Server: &server.Server{Connection: server.ConnectionAgent}})
	assert.Equal(t, "http://loop.example.com:39100", addr, "an agent server's agent checks as it dials")
	assert.Empty(t, pin)

	orch.err = errors.New("docker is away")
	addr, _ = check(TriggerInput{LokiURL: "http://loki.example.com:3100"})
	assert.Empty(t, addr, "unchecked is refused")

	addr, _ = s.lokiChecked(context.Background(), TriggerInput{LokiURL: "http://loki.example.com:3100"}, lokiOrch{}, func(string) {})
	assert.Empty(t, addr, "a server whose Docker networks can't be listed is unchecked too")
	addr, _ = check(TriggerInput{LokiURL: "http://[::1"})
	assert.Empty(t, addr, "an address that can't be read is refused")

	slot := rolloutSpec("d-1", TriggerInput{LokiURL: "http://loki.example.com:3100", LokiPin: "203.0.113.7:3100"}, "t", false).Slot
	assert.Equal(t, "203.0.113.7:3100", slot.LokiPin, "the pin reaches the container's log options")
}

// hostAddrs is a HostAddrReader with a fixed answer.
type hostAddrs struct {
	own []netip.Addr
	err error
}

func (h hostAddrs) HostAddrs(context.Context, *server.Server) ([]netip.Addr, error) {
	return h.own, h.err
}

// The server's own public and private addresses are refused as a Loki
// address, as an IP or as a name, except on ports 80 and 443 (Traefik's,
// which route by name to the workspace's own Loki); a Docker network's
// address and AWS's IPv6 metadata address are refused on any port.
func TestLokiCheckedOwnAddresses(t *testing.T) {
	names := map[string][]netip.Addr{"own.example.com": {netip.MustParseAddr("203.0.113.50")}}
	s := &Service{log: zap.NewNop(), lookupIP: func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if ips, ok := names[host]; ok {
			return slices.Clone(ips), nil
		}
		return nil, errors.New("no such host")
	}}
	// A bridge's gateway is an interface address too: its network refuses it.
	s.hostAddrs = hostAddrs{own: []netip.Addr{netip.MustParseAddr("203.0.113.50"), netip.MustParseAddr("10.0.0.9"), netip.MustParseAddr("2001:db8::5"), netip.MustParseAddr("172.18.0.1")}}
	orch := subnetOrch{subnets: []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16"), netip.MustParsePrefix("fd00:dead::/64")}}
	check := func(raw string) string {
		var lines []string
		addr, _ := s.lokiChecked(context.Background(), TriggerInput{LokiURL: raw}, orch, func(l string) { lines = append(lines, l) })
		if addr == "" && assert.Len(t, lines, 1, raw) {
			assert.Contains(t, lines[0], "→ Logs stay on this server: Loki's address, "+raw, raw)
		}
		return addr
	}

	for _, refused := range []string{
		"http://203.0.113.50:3100", "https://203.0.113.50:3100", "http://10.0.0.9:3100", "http://own.example.com:3100",
		"https://own.example.com:8443", "http://203.0.113.50:8080",
		"http://[2001:db8::5]:3100", "https://172.18.0.1", "http://172.18.0.1:80",
		"http://[2001:db8::5%25eth0]:3100", "http://[fd00:dead::2%25x]:3100", "http://[::1%25lo]:3100", // a zone names the same address
		"http://172.18.0.5:443", "https://172.18.0.5", "http://172.18.0.5:80", "http://127.0.0.2:443", "https://[::1]",
		"http://[fd00:ec2::254]:3100", "https://[fd00:ec2::254]",
	} {
		assert.Empty(t, check(refused), refused)
	}
	for _, allowed := range []string{
		"https://203.0.113.50", "https://203.0.113.50:443", "http://203.0.113.50:80", "http://203.0.113.50", "http://10.0.0.9:443",
		"https://own.example.com", "http://own.example.com:80", "https://own.example.com:443", "https://[2001:db8::5]",
		"http://192.168.1.50:3100", "http://172.20.3.4:3100", // private addresses that aren't this server's
	} {
		assert.Equal(t, allowed, check(allowed), allowed)
	}

	// Behind a 1:1 NAT a server's public address is on no interface: the
	// address the panel reaches it at counts as its own.
	nat := TriggerInput{Server: &server.Server{IPAddress: "198.51.100.7"}}
	nat.LokiURL = "http://198.51.100.7:3100"
	addr, _ := s.lokiChecked(context.Background(), nat, orch, func(string) {})
	assert.Empty(t, addr)
	nat.LokiURL = "https://198.51.100.7"
	addr, _ = s.lokiChecked(context.Background(), nat, orch, func(string) {})
	assert.Equal(t, "https://198.51.100.7", addr)

	// The panel's own server has no record: there the address is
	// TOFT_PANEL_IP.
	s.panelIP = "198.51.100.8"
	panel := TriggerInput{LokiURL: "http://198.51.100.8:3100"}
	addr, _ = s.lokiChecked(context.Background(), panel, orch, func(string) {})
	assert.Empty(t, addr)
	panel.LokiURL = "https://198.51.100.8"
	addr, _ = s.lokiChecked(context.Background(), panel, orch, func(string) {})
	assert.Equal(t, "https://198.51.100.8", addr)
	// It is the panel's server's address, not an added server's.
	nat.LokiURL = "http://198.51.100.8:3100"
	addr, _ = s.lokiChecked(context.Background(), nat, orch, func(string) {})
	assert.Equal(t, "http://198.51.100.8:3100", addr)
}

// A server whose own addresses can't be read (no shell on the panel's
// host, a failed read, no reader at all) ships to no address a person set,
// an https name the panel can't resolve included: only the Loki Toft wires
// passes, and the deploy's log says the addresses couldn't be checked.
func TestLokiCheckedRefusesWhereTheServersAddressesCantBeRead(t *testing.T) {
	s := &Service{log: zap.NewNop(), lookupIP: func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "loki.example.com" {
			return []netip.Addr{netip.MustParseAddr("203.0.113.7")}, nil
		}
		return nil, errors.New("no such host")
	}}
	orch := subnetOrch{subnets: []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}}
	for name, reader := range map[string]HostAddrReader{
		"no shell":    hostAddrs{err: errors.New("no shell reaches the panel's host")},
		"failed read": hostAddrs{err: errors.New("ssh is away")},
		"none listed": hostAddrs{}, // a server has an address: none is unread
		"no reader":   nil,
	} {
		s.hostAddrs = reader
		for _, refused := range []string{"http://203.0.113.7:3100", "https://203.0.113.7", "http://loki.example.com:3100", "https://loki.example.com", "https://nowhere.example.com", "http://10.0.0.5:3100"} {
			var lines []string
			addr, pin := s.lokiChecked(context.Background(), TriggerInput{LokiURL: refused}, orch, func(l string) { lines = append(lines, l) })
			assert.Empty(t, addr+pin, name+": "+refused)
			if assert.Len(t, lines, 1, name+": "+refused) {
				assert.Equal(t, "→ Logs stay on this server: Loki's address, "+refused+", couldn't be checked against this server's own addresses", lines[0])
			}
		}
		addr, _ := s.lokiChecked(context.Background(), TriggerInput{LokiURL: "http://127.0.0.1:39100"}, orch, func(string) { t.Error("Toft's own Loki needs no check") })
		assert.Equal(t, "http://127.0.0.1:39100", addr, name)
	}
}

// dockerOrch is an Orchestrator that reads its Docker's networks as the
// local and the SSH one do (rollout.Subnets).
type dockerOrch struct {
	Orchestrator
	f *fakedocker.Docker
}

func (o dockerOrch) DockerSubnets(ctx context.Context) ([]netip.Prefix, error) {
	return rollout.Subnets(ctx, o.f.Client())
}

// On a server whose Docker has no address pool set (Docker was there before
// Toft), a container's address on a network that exists is still refused:
// the networks are read from the Docker itself at each deploy. A private
// address outside every one of them is somebody's Loki, and passes.
func TestLokiCheckedRefusesAContainersAddressWithNoAddressPool(t *testing.T) {
	f := fakedocker.New(t)
	f.AddNetwork("paas-env-other-workspace", nil).Subnet = "172.19.0.0/16"
	f.AddNetwork("stack_default", nil).Subnet = "192.168.32.0/20"
	f.AddNetwork("v6", nil).Subnet = "fd00:19::/64"
	s := &Service{log: zap.NewNop(), hostAddrs: hostAddrs{own: []netip.Addr{netip.MustParseAddr("10.0.0.9")}}}
	orch := dockerOrch{f: f}
	check := func(raw string) string {
		addr, _ := s.lokiChecked(context.Background(), TriggerInput{LokiURL: raw}, orch, func(string) {})
		return addr
	}
	for _, refused := range []string{"http://172.19.0.7:3100", "https://172.19.0.7", "http://172.19.0.7:80", "http://192.168.32.5:3100", "http://[fd00:19::7]:3100"} {
		assert.Empty(t, check(refused), refused)
	}
	for _, allowed := range []string{"http://10.0.0.5:3100", "http://172.20.3.4:3100", "http://192.168.1.50:3100", "http://[fd00:20::7]:3100"} {
		assert.Equal(t, allowed, check(allowed), allowed)
	}
}

// An address of the server itself saved before it was refused counts as
// none on the next deploy, and the log says so.
func TestLokiForAnAddressOfTheServerItself(t *testing.T) {
	s := &Service{observabilityQuerier: lokiQuerier{workspace: map[string]string{"org": "http://[::ffff:0.0.0.0]:39101"}}, log: zap.NewNop()}
	var lines []string
	assert.Empty(t, s.lokiFor(context.Background(), TriggerInput{OrgID: "org"}, lokiOrch{has: true}, func(l string) { lines = append(lines, l) }))
	if assert.Len(t, lines, 1) {
		assert.Contains(t, lines[0], "is this server itself")
	}
}
