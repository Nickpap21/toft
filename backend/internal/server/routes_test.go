package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/agenthub"
	"github.com/Nickpap21/toft/backend/internal/rollout"
	"github.com/Nickpap21/toft/backend/pkg/agentproto"
	"github.com/Nickpap21/toft/backend/pkg/sshpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// routesHost is a server whose agent writes the routes, its Traefik
// started by Toft with args.
type routesHost struct {
	sshpool.RemoteHost
	sh     *fakeShell
	synced int  // len(sh.cmds) when the agent was asked to write the routes
	refuse bool // the agent is frozen
}

func newRoutesHost(args string) *routesHost {
	return &routesHost{synced: -1, sh: &fakeShell{answer: func(cmd string) string {
		switch {
		case cmd == "uname -m":
			return "aarch64"
		case strings.Contains(cmd, "{{json .Args}}"):
			return args + "|" + traefikAcmeVolume + ","
		case strings.HasPrefix(cmd, "docker ps --filter name=paas-traefik"):
			return "Up 3 days"
		case strings.HasPrefix(cmd, "docker container inspect"):
			_, hash, _ := traefikConfig("", nil, strings.Contains(args, traefikFileFlag))
			return hash + "|" + traefikAcmeVolume + ","
		}
		return ""
	}}}
}

func (h *routesHost) Exec(_ context.Context, cmd string) (string, error) { return h.sh.Exec(cmd) }
func (h *routesHost) ExecInput(_ context.Context, cmd string, in io.Reader) (string, error) {
	return h.sh.ExecInput(cmd, in)
}
func (h *routesHost) ExecStream(_ context.Context, cmd string, logFn func(string)) error {
	return h.sh.ExecStream(cmd, logFn)
}
func (h *routesHost) Upload(context.Context, string, []byte) error { return nil }

// Ensure refuses: a Provision on this host fails at its first step.
func (h *routesHost) Ensure(context.Context, sshpool.EnsureOpts) (sshpool.ConnInfo, error) {
	return sshpool.ConnInfo{}, errors.New("no SSH connection in this test")
}
func (h *routesHost) Subsystem(_ context.Context, name string, _ io.Reader) (string, error) {
	if name != agentproto.SubsystemRoutes {
		return "", io.EOF
	}
	h.synced = len(h.sh.cmds)
	if h.refuse {
		return "", errors.New(agentproto.ErrEpochFrozen + ": the panel was restored from a backup")
	}
	return `{"services":4}` + "\n", nil
}

type routesConn struct{ h *routesHost }

func (c routesConn) Handle(sshpool.Target) sshpool.RemoteHost { return c.h }
func (routesConn) Invalidate(string)                          {}

// An agent that writes the routes has its server's Traefik switched to its
// files when it connects, once, recorded as a provisioning run by no one;
// one that can't is left alone.
func TestAgentThatWritesRoutesHasTraefikSwitchedToThem(t *testing.T) {
	svc, _, hub := agentService(t)
	repo := svc.repo.(*fakeRepo)
	now := time.Now()
	repo.servers["s1"].Connection, repo.servers["s1"].ProvisionedAt = ConnectionAgent, &now
	ctx := context.Background()
	srv, _ := repo.GetByID(ctx, "s1")

	host := newRoutesHost(`["--providers.docker=true","` + traefikConstraintFlag + `x","` + traefikRedirectPriority + `","` + traefikMetricsEntrypoint + `"]`)
	svc.WithSSH(routesConn{host}, nil)
	hub.known, hub.state = true, agenthub.State{Connected: true, Caps: []string{agentproto.CapRollout, agentproto.CapDesired}}
	svc.cutOverRoutes(ctx, srv)
	assert.Equal(t, -1, indexOf(host.sh.cmds, "docker rm -f paas-traefik"), "an agent that doesn't write the routes")
	assert.Nil(t, repo.runs)

	// The last Provision left the firewall out; the switch doesn't set it up.
	ok := true
	repo.runs = map[string]*ProvisionRun{"s1": {FinishedAt: &now, OK: &ok, Warnings: []string{warningFirewall}}}
	hub.state.Caps = append(hub.state.Caps, agentproto.CapRoutes)
	svc.cutOverRoutes(ctx, srv)
	run := repo.runs["s1"]
	require.NotNil(t, run)
	require.NotNil(t, run.OK)
	assert.True(t, *run.OK, run.Log+run.Error)
	assert.Equal(t, "", run.StartedBy)
	assert.Equal(t, []string{warningFirewall}, run.Warnings, "what the last run left out is still missing")
	assert.Contains(t, run.Log, "The agent wrote the routes of 4 services")
	rm := indexOf(host.sh.cmds, "docker rm -f paas-traefik")
	assert.True(t, host.synced >= 0 && host.synced < rm, "the agent writes the routes before Traefik restarts")
	assert.Contains(t, host.sh.cmds[indexOf(host.sh.cmds, "docker run -d")], traefikFileFlag)

	// Switched already: nothing runs, and the last run stays.
	repo.runs = nil
	host = newRoutesHost(`["` + traefikFileFlag + `/etc/traefik/dynamic","` + traefikRedirectPriority + `","` + traefikMetricsEntrypoint + `"]`)
	svc.WithSSH(routesConn{host}, nil)
	svc.cutOverRoutes(ctx, srv)
	assert.Nil(t, repo.runs)
	assert.Len(t, host.sh.cmds, 1)
}

// A server moved from SSH to the agent has its Traefik switched to the
// agent's files once the move is done: the agent connected while the
// server was still reached over SSH.
func TestMovingToTheAgentSwitchesTraefik(t *testing.T) {
	svc, store, hub := agentService(t)
	repo := svc.repo.(*fakeRepo)
	store.moved = func(id, c string) { repo.servers[id].Connection = c }
	now := time.Now()
	repo.servers["s1"].Connection, repo.servers["s1"].ProvisionedAt = ConnectionSSH, &now
	require.NoError(t, os.WriteFile(filepath.Join(svc.agents.binDir, "toft-agent-linux-arm64"), []byte("bin"), 0o600))
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	block, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	svc.agents.keyPEM = string(pem.EncodeToMemory(block))
	host := newRoutesHost(`["--providers.docker=true"]`)
	svc.WithSSH(routesConn{host}, nil)
	hub.known, hub.state = true, agenthub.State{Connected: true, Caps: []string{agentproto.CapRollout, agentproto.CapRoutes}}

	require.NoError(t, svc.InstallAgent(context.Background(), "u1", "s1", AgentOrigin{URL: "https://panel.example"}, true, func(string) {}))
	run := repo.runs["s1"]
	require.NotNil(t, run, "the switch is recorded as a provisioning run")
	assert.Contains(t, run.Log, "The agent wrote the routes of 4 services")
	assert.Contains(t, host.sh.cmds[indexOf(host.sh.cmds, "docker run -d")], traefikFileFlag)
}

// A frozen agent's refusal records no run: nothing changed, and the agent
// is asked again on its next connect. A server moved to SSH has its
// Traefik back on the labels, with the Loki plugin for its deploys.
func TestTraefikFollowsTheServersConnection(t *testing.T) {
	svc, _, hub := agentService(t)
	repo := svc.repo.(*fakeRepo)
	now := time.Now()
	repo.servers["s1"].Connection, repo.servers["s1"].ProvisionedAt = ConnectionAgent, &now
	ctx := context.Background()
	srv, _ := repo.GetByID(ctx, "s1")
	hub.known, hub.state = true, agenthub.State{Connected: true, Caps: []string{agentproto.CapRoutes}}

	host := newRoutesHost(`["--providers.docker=true"]`)
	host.refuse = true
	svc.WithSSH(routesConn{host}, nil)
	svc.cutOverRoutes(ctx, srv)
	assert.Nil(t, repo.runs["s1"])
	assert.Equal(t, -1, indexOf(host.sh.cmds, "docker rm -f paas-traefik"))

	srv.Connection = ConnectionSSH
	host = newRoutesHost(`["` + traefikFileFlag + `/etc/traefik/dynamic"]`)
	svc.WithSSH(routesConn{host}, nil)
	svc.cutOverRoutes(ctx, srv)
	run := repo.runs["s1"]
	require.NotNil(t, run)
	require.NotNil(t, run.OK)
	assert.True(t, *run.OK, run.Log+run.Error)
	assert.Contains(t, run.Log, "This server moved to SSH")
	assert.Equal(t, -1, host.synced, "the agent isn't asked")
	assert.NotContains(t, host.sh.cmds[indexOf(host.sh.cmds, "docker run -d")], traefikFileFlag)
	assert.GreaterOrEqual(t, indexOf(host.sh.cmds, "x86_64) docker plugin install grafana/loki-docker-driver:3.7.9-amd64@sha256:"), 0)
	assert.GreaterOrEqual(t, indexOf(host.sh.cmds, "aarch64 | arm64) docker plugin install grafana/loki-docker-driver:3.7.9-arm64@sha256:"), 0)
}

// A Traefik Toft started before 7f, whose redirect outranks every router,
// is restarted with the new settings on the health poll, once, recorded as
// a provisioning run, in the mode it is in (D-150). Not during a
// provisioning run, and never one Toft didn't start.
func TestTraefikBefore7fRestartsSoTemporaryNamesAnswerOverHTTP(t *testing.T) {
	svc, _, _ := agentService(t)
	repo := svc.repo.(*fakeRepo)
	now := time.Now()
	repo.servers["s1"].Connection, repo.servers["s1"].ProvisionedAt = ConnectionSSH, &now
	ctx := context.Background()

	old := func(mounts string) *routesHost {
		h := newRoutesHost(`["--providers.docker=true"]`)
		answer := h.sh.answer
		h.sh.answer = func(cmd string) string {
			switch {
			case strings.Contains(cmd, "{{json .Args}}"):
				return `["--providers.docker=true"]|` + mounts
			case strings.HasPrefix(cmd, "docker container inspect"):
				return "a-hash-from-before-7f|" + mounts
			}
			return answer(cmd)
		}
		return h
	}

	repo.runs = map[string]*ProvisionRun{"s1": {StartedAt: now}} // a provisioning run under way
	host := old(traefikAcmeVolume + ",")
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	assert.Empty(t, host.sh.cmds, "never during a provisioning run")

	repo.runs = nil
	host = old("some-other-volume,")
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	assert.Nil(t, repo.runs, "a Traefik Toft didn't start is left as it is")

	host = old(traefikAcmeVolume + ",")
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	run := repo.runs["s1"]
	require.NotNil(t, run)
	require.NotNil(t, run.OK)
	assert.True(t, *run.OK, run.Log+run.Error)
	assert.Equal(t, "", run.StartedBy)
	assert.Contains(t, run.Log, "temporary sslip.io address answer over HTTP")
	assert.Less(t, indexOf(host.sh.cmds, "docker pull -q "+traefikImage), indexOf(host.sh.cmds, "docker rm -f paas-traefik"), "pulled before the old one goes")
	start := host.sh.cmds[indexOf(host.sh.cmds, "docker run -d")]
	assert.Contains(t, start, traefikRedirectPriority)
	assert.NotContains(t, start, traefikFileFlag, "it stays on the labels")
	assert.Equal(t, -1, indexOf(host.sh.cmds, "docker plugin install"), "nothing else changes")

	// A pull that fails leaves the running Traefik, and the failed run
	// waits for a person's Re-provision: the next poll doesn't retry.
	repo.runs = nil
	host = old(traefikAcmeVolume + ",")
	host.sh.fails = func(cmd string) bool { return strings.HasPrefix(cmd, "docker pull") }
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	require.NotNil(t, repo.runs["s1"].OK)
	assert.False(t, *repo.runs["s1"].OK)
	assert.Equal(t, -1, indexOf(host.sh.cmds, "docker rm -f paas-traefik"))
	// Without the redirect and without the metrics, and no wait in the way
	// (cutoverRetry): the failed run alone stops both restarts.
	svc.retries.Delete("s1")
	host = newRoutesHost(`["--providers.docker=true","` + traefikConstraintFlag + `x"]`)
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	assert.Len(t, host.sh.cmds, 1, "not after a failed run")

	// Current already: nothing restarts.
	repo.runs = nil
	host = newRoutesHost(`["--providers.docker=true","` + traefikConstraintFlag + `x","` + traefikRedirectPriority + `","` + traefikMetricsEntrypoint + `"]`)
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	assert.Nil(t, repo.runs)
}

// A Traefik Toft started before latency was measured (D-156) restarts once
// with the metrics entrypoint on the health poll, as one before 7f does,
// in the mode it is in; then it is current. One Toft didn't start is
// never touched, and the failed run rule holds as for D-150.
func TestTraefikWithoutMetricsRestartsOnceToMeasureLatency(t *testing.T) {
	svc, _, hub := agentService(t)
	repo := svc.repo.(*fakeRepo)
	now := time.Now()
	ctx := context.Background()
	for _, files := range []bool{false, true} {
		repo.runs = nil
		args := `["--providers.docker=true","` + traefikConstraintFlag + `x","` + traefikRedirectPriority + `"]`
		repo.servers["s1"].Connection, repo.servers["s1"].ProvisionedAt = ConnectionSSH, &now
		if files {
			args = `["` + traefikFileFlag + `/etc/traefik/dynamic","` + traefikRedirectPriority + `"]`
			repo.servers["s1"].Connection = ConnectionAgent
			hub.known, hub.state = true, agenthub.State{Connected: true, Caps: []string{agentproto.CapRoutes}}
		}
		host := newRoutesHost(args)
		answer := host.sh.answer
		host.sh.answer = func(cmd string) string {
			if strings.HasPrefix(cmd, "docker container inspect") && !strings.Contains(cmd, "{{json .Args}}") {
				return "a-hash-from-v0.36|" + traefikAcmeVolume + ","
			}
			return answer(cmd)
		}
		svc.WithSSH(routesConn{host}, nil)
		require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
		run := repo.runs["s1"]
		require.NotNil(t, run, "files=%v", files)
		require.NotNil(t, run.OK)
		assert.True(t, *run.OK, run.Log+run.Error)
		assert.Contains(t, run.Log, "measures each service's request latency")
		start := host.sh.cmds[indexOf(host.sh.cmds, "docker run -d")]
		assert.Contains(t, start, traefikMetricsEntrypoint)
		assert.Equal(t, files, strings.Contains(start, traefikFileFlag), "it stays in its mode")
		assert.Equal(t, 1, countOf(host.sh.cmds, "docker rm -f paas-traefik"), "restarted once")

		// Restarted: current.
		repo.runs = nil
		host = newRoutesHost(strings.TrimSuffix(args, "]") + `,"` + traefikMetricsEntrypoint + `"]`)
		svc.WithSSH(routesConn{host}, nil)
		require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
		assert.Nil(t, repo.runs, "files=%v", files)
	}

	// An adopted Traefik stays as it is.
	repo.runs = nil
	repo.servers["s1"].Connection = ConnectionSSH
	host := newRoutesHost(`["--providers.docker=true"]`)
	answer := host.sh.answer
	host.sh.answer = func(cmd string) string {
		if strings.Contains(cmd, "{{json .Args}}") {
			return `["--providers.docker=true"]|some-other-volume,`
		}
		return answer(cmd)
	}
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	assert.Nil(t, repo.runs)
}

// A Traefik reading labels that Toft started before it passed over a
// container with a service's label and a compose project restarts once on
// the health poll, with the constraint: a route such a container had from
// its image is gone with it. One reading the agent's files has no labels
// to read and stays.
func TestTraefikReadingLabelsRestartsOnceToPassOverLookAlikes(t *testing.T) {
	svc, _, hub := agentService(t)
	repo := svc.repo.(*fakeRepo)
	now := time.Now()
	ctx := context.Background()
	repo.servers["s1"].Connection, repo.servers["s1"].ProvisionedAt = ConnectionSSH, &now

	args := `["--providers.docker=true","` + traefikRedirectPriority + `","` + traefikMetricsEntrypoint + `"]`
	host := newRoutesHost(args)
	answer := host.sh.answer
	host.sh.answer = func(cmd string) string {
		if strings.HasPrefix(cmd, "docker container inspect") && !strings.Contains(cmd, "{{json .Args}}") {
			return "a-hash-from-v1.2.3|" + traefikAcmeVolume + ","
		}
		return answer(cmd)
	}
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	run := repo.runs["s1"]
	require.NotNil(t, run)
	require.NotNil(t, run.OK)
	assert.True(t, *run.OK, run.Log+run.Error)
	assert.Contains(t, run.Log, "a service's label and a compose project")
	start := host.sh.cmds[indexOf(host.sh.cmds, "docker run -d")]
	assert.Contains(t, start, "'"+traefikConstraintFlag+rollout.LookAlikeConstraint+"'", "quoted for the shell")
	assert.Equal(t, 1, countOf(host.sh.cmds, "docker rm -f paas-traefik"), "restarted once")

	// Restarted: current.
	repo.runs = nil
	host = newRoutesHost(strings.TrimSuffix(args, "]") + `,"` + traefikConstraintFlag + `x"]`)
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	assert.Nil(t, repo.runs)

	// The agent's files: no labels are read.
	repo.servers["s1"].Connection = ConnectionAgent
	hub.known, hub.state = true, agenthub.State{Connected: true, Caps: []string{agentproto.CapRoutes}}
	host = newRoutesHost(`["` + traefikFileFlag + `/etc/traefik/dynamic","` + traefikRedirectPriority + `","` + traefikMetricsEntrypoint + `"]`)
	svc.WithSSH(routesConn{host}, nil)
	require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
	assert.Nil(t, repo.runs)
	files, _, err := traefikConfig("", nil, true)
	require.NoError(t, err)
	assert.NotContains(t, files, traefikConstraintFlag)
}

// A server whose last provisioning run failed still gets the constraint:
// the protection against a look-alike doesn't wait for a person's
// Re-provision. While the runs fail the health poll asks less often, 5
// minutes doubling to an hour, and a run that works starts that over. A
// new Traefik that doesn't start has the old one put back. An adopted
// Traefik is never restarted.
func TestTraefikWithoutTheConstraintRestartsAfterAFailedRun(t *testing.T) {
	svc, _, hub := agentService(t)
	repo := svc.repo.(*fakeRepo)
	now := time.Now()
	ctx := context.Background()
	repo.servers["s1"].Connection, repo.servers["s1"].ProvisionedAt = ConnectionSSH, &now

	// poll is one health poll of a Traefik that lacks the constraint.
	poll := func(mounts string, fails func(string) bool) *routesHost {
		h := newRoutesHost("")
		answer := h.sh.answer
		h.sh.answer = func(cmd string) string {
			switch {
			case strings.Contains(cmd, "{{json .Args}}"):
				return `["--providers.docker=true","` + traefikRedirectPriority + `","` + traefikMetricsEntrypoint + `"]|` + mounts
			case strings.HasPrefix(cmd, "docker container inspect"):
				return "a-hash-from-v1.2.3|" + mounts
			}
			return answer(cmd)
		}
		h.sh.fails = fails
		svc.WithSSH(routesConn{h}, nil)
		require.NoError(t, svc.KeepTraefikCurrent(ctx, "s1"))
		return h
	}
	pull := func(cmd string) bool { return strings.HasPrefix(cmd, "docker pull") }
	// waitOver moves s1's wait to its end and returns how long it was.
	waitOver := func() time.Duration {
		v, ok := svc.retries.Load("s1")
		require.True(t, ok)
		r := v.(cutoverRetry)
		assert.WithinDuration(t, time.Now().Add(r.wait-time.Minute), r.next, 5*time.Second)
		svc.retries.Store("s1", cutoverRetry{wait: r.wait, next: time.Now()})
		return r.wait
	}

	// A person's run failed. Every pull fails: each failed run doubles the
	// wait, and a poll inside it leaves the server alone.
	failed := false
	repo.runs = map[string]*ProvisionRun{"s1": {FinishedAt: &now, OK: &failed, Warnings: []string{warningFirewall}}}
	var waits []time.Duration
	for range 6 {
		host := poll(traefikAcmeVolume+",", pull)
		assert.Equal(t, 1, countOf(host.sh.cmds, "docker pull"), "asked again after a failed run")
		assert.Equal(t, -1, indexOf(host.sh.cmds, "docker stop"), "a pull that fails leaves the running Traefik")
		require.NotNil(t, repo.runs["s1"].OK)
		assert.False(t, *repo.runs["s1"].OK)
		record := repo.runs["s1"]
		assert.Len(t, poll(traefikAcmeVolume+",", pull).sh.cmds, 1, "not before the wait is over")
		assert.Same(t, record, repo.runs["s1"], "and the failed run's record stays")
		waits = append(waits, waitOver())
	}
	assert.Equal(t, []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour}, waits)

	// The new Traefik doesn't start: the old one is put back and kept.
	host := poll(traefikAcmeVolume+",", func(cmd string) bool { return strings.HasPrefix(cmd, "docker run -d") })
	assert.False(t, *repo.runs["s1"].OK)
	assert.Less(t, indexOf(host.sh.cmds, "docker run -d"), indexOf(host.sh.cmds, "docker rm -f paas-traefik >/dev/null 2>&1; docker rename paas-traefik-old paas-traefik && docker start paas-traefik"))
	assert.Equal(t, 0, countOf(host.sh.cmds, "docker rm -f paas-traefik-old"), "the old one is not removed")
	assert.Contains(t, repo.runs["s1"].Log, "The Traefik that ran before is running again")
	assert.Equal(t, time.Hour, waitOver())

	// It starts: one restart, with the constraint, and the wait is gone.
	host = poll(traefikAcmeVolume+",", nil)
	run := repo.runs["s1"]
	require.NotNil(t, run.OK)
	assert.True(t, *run.OK, run.Log+run.Error)
	assert.Equal(t, []string{warningFirewall}, run.Warnings, "what the failed run left out is still missing")
	assert.Contains(t, host.sh.cmds[indexOf(host.sh.cmds, "docker run -d")], traefikConstraintFlag+rollout.LookAlikeConstraint)
	assert.Equal(t, 1, countOf(host.sh.cmds, "docker rm -f paas-traefik"), "restarted once")
	_, waiting := svc.retries.Load("s1")
	assert.False(t, waiting)

	// The next failure starts at 5 minutes again.
	repo.runs = map[string]*ProvisionRun{"s1": {FinishedAt: &now, OK: &failed}}
	host = poll(traefikAcmeVolume+",", pull)
	assert.Contains(t, host.sh.cmds[0], "docker rename paas-traefik-old paas-traefik && docker start paas-traefik", "a restart that stopped halfway is undone first")
	assert.Equal(t, 5*time.Minute, waitOver())

	// A person's Provision ends the wait, whatever comes of it.
	poll(traefikAcmeVolume+",", pull)
	_ = svc.Provision(ctx, "s1", "u1", func(string) {})
	_, waiting = svc.retries.Load("s1")
	assert.False(t, waiting)
	repo.runs = map[string]*ProvisionRun{"s1": {FinishedAt: &now, OK: &failed}}

	// An adopted Traefik stays as it is, and so does the failed run's record.
	record := repo.runs["s1"]
	host = poll("some-other-volume,", nil)
	assert.Len(t, host.sh.cmds, 1, "a Traefik Toft didn't start is left as it is")
	assert.Same(t, record, repo.runs["s1"])

	// A switch to the agent's files that failed waits as the retry does:
	// each try stops the running Traefik.
	repo.runs = nil
	svc.retries.Delete("s1")
	repo.servers["s1"].Connection = ConnectionAgent
	hub.known, hub.state = true, agenthub.State{Connected: true, Caps: []string{agentproto.CapRoutes}}
	host = poll(traefikAcmeVolume+",", pull)
	assert.Equal(t, 1, countOf(host.sh.cmds, "docker pull"))
	assert.False(t, *repo.runs["s1"].OK)
	assert.Len(t, poll(traefikAcmeVolume+",", pull).sh.cmds, 1, "not before the wait is over")
	assert.Equal(t, 5*time.Minute, waitOver())
	assert.Equal(t, 1, countOf(poll(traefikAcmeVolume+",", pull).sh.cmds, "docker pull"))
}

func countOf(cmds []string, prefix string) int {
	n := 0
	for _, c := range cmds {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}
