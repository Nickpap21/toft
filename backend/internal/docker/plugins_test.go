package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/deployment"
	"github.com/Nickpap21/toft/backend/internal/dockerplugins"
	"github.com/Nickpap21/toft/backend/internal/rollout"
	"github.com/Nickpap21/toft/backend/internal/rollout/fakedocker"
	"github.com/Nickpap21/toft/backend/pkg/sshpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// composeHostFor is a server a compose deploy of slotSvcID runs on.
func composeHostFor(t *testing.T) *fakeHost {
	release := rollout.ComposeDir(slotSvcID) + "/r-abc"
	return &fakeHost{docker: fakedocker.New(t), exec: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "mktemp -d") {
			return release + "\n", nil
		}
		return "", nil
	}}
}

func runCompose(t *testing.T, o *RemoteOrchestrator, lines *[]string) error {
	hooks := rollout.Hooks{Log: func(l string) { *lines = append(*lines, l) }, HandOff: func() error { return nil }}
	return o.RunCompose(t.Context(), "dep-1", slotSvcID, "web", "services: {web: {image: example/web}}\n",
		nil, nil, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, hooks)
}

// usesDocker is a command that runs docker's compose or buildx, or makes
// the config they are found through.
func usesDocker(c call) bool {
	return !strings.Contains(c.cmd, pluginsScript) &&
		(strings.Contains(c.cmd, "docker compose") || strings.Contains(c.cmd, "docker buildx") ||
			strings.Contains(c.cmd, "TOFT_BUILDER=") || strings.Contains(c.cmd, "cli-plugins"))
}

// pluginCommand is the command the pin's script runs in on a server, with
// what follows the script.
func pluginCommand(t *testing.T, after string) string {
	pin, err := dockerplugins.Pinned()
	require.NoError(t, err)
	return "e=$(mktemp) && { " + remoteCleanEnvPrefix + "sh -c " + shellEscape(pin.Install()) + after + ` 2>"$e"; s=$?; [ $s = 0 ] || cat "$e"; rm -f "$e"; exit $s; }`
}

func indexOf(calls []call, cmd string) int {
	return slices.IndexFunc(calls, func(c call) bool { return c.cmd == cmd })
}

var deploys = map[string]func(*testing.T, *RemoteOrchestrator, *[]string) error{
	"a build": func(t *testing.T, o *RemoteOrchestrator, lines *[]string) error {
		return o.dockerBuild(t.Context(), testImageTag, nil, nil, "", "/tmp/paas-build-abc", func(l string) { *lines = append(*lines, l) })
	},
	"a compose deploy": runCompose,
}

// A build and a compose deploy on a server start by asking it for the
// Compose and buildx Toft pins: the pin's own script, in the clean
// environment, before the first command that uses either. A server that
// has both is asked and nothing more: no install runs and the log says
// nothing of it.
func TestAServerIsAskedForThePinnedPluginsBeforeABuildAndAComposeDeploy(t *testing.T) {
	for name, run := range deploys {
		h := composeHostFor(t)
		var lines []string
		require.NoError(t, run(t, newTestRemote(h), &lines), name)
		calls := h.recorded()
		asked := indexOf(calls, pluginCommand(t, " sh check"))
		require.NotEqual(t, -1, asked, "%s: the pin's script, asking", name)
		first := slices.IndexFunc(calls, usesDocker)
		require.NotEqual(t, -1, first, name)
		assert.Less(t, asked, first, "%s: before %s", name, calls[first].cmd)
		assert.Equal(t, -1, indexOf(calls, pluginCommand(t, "")), "%s: nothing is installed", name)
		for _, l := range lines {
			assert.NotContains(t, l, "installing them", name)
		}
	}
}

// A server that doesn't have them gets them: the log says so before the
// download, the script runs, and what it says goes in the log, all before
// the first command that uses either.
func TestAServerGetsThePinnedPluginsBeforeABuildAndAComposeDeploy(t *testing.T) {
	pin, err := dockerplugins.Pinned()
	require.NoError(t, err)
	for name, run := range deploys {
		h := composeHostFor(t)
		h.plugins = func(check bool) (string, error) {
			if check {
				return "", errors.New("/root/.docker/cli-plugins/docker-compose isn't the Docker Compose Toft pins.")
			}
			return "Replacing /root/.docker/cli-plugins/docker-compose with Docker Compose " + pin.Compose + ": Toft manages this file.\n", nil
		}
		var lines []string
		require.NoError(t, run(t, newTestRemote(h), &lines), name)
		calls := h.recorded()
		asked, installed := indexOf(calls, pluginCommand(t, " sh check")), indexOf(calls, pluginCommand(t, ""))
		require.NotEqual(t, -1, asked, name)
		require.NotEqual(t, -1, installed, name)
		first := slices.IndexFunc(calls, usesDocker)
		require.NotEqual(t, -1, first, name)
		assert.Less(t, asked, installed, name)
		assert.Less(t, installed, first, "%s: before %s", name, calls[first].cmd)
		said := slices.Index(lines, "This server doesn't have the Docker Compose "+pin.Compose+" and buildx "+pin.Buildx+" Toft builds and deploys with yet: installing them...")
		replaced := slices.Index(lines, "Replacing /root/.docker/cli-plugins/docker-compose with Docker Compose "+pin.Compose+": Toft manages this file.")
		require.NotEqual(t, -1, said, "%s: %v", name, lines)
		assert.Less(t, said, replaced, "%s: %v", name, lines)
	}
}

// A server that can't get them is refused with the reason: no builder is
// made, nothing is built, no compose command runs and nothing goes to the
// server's agent.
func TestNothingRunsOnAServerWithoutThePinnedPlugins(t *testing.T) {
	pin, err := dockerplugins.Pinned()
	require.NoError(t, err)
	const reason = "Couldn't download Docker Compose to this server from https://github.com/…: curl: (6) Could not resolve host: github.com."
	cannot := func(bool) (string, error) { return "", errors.New(reason) }
	refused := func(name string, err error, h *fakeHost) {
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "nothing was started: this server doesn't have the Docker Compose "+pin.Compose+" and buildx "+pin.Buildx, name)
		assert.Contains(t, err.Error(), reason, name)
		for _, c := range h.recorded() {
			assert.False(t, usesDocker(c), "%s: ran after the refusal: %s", name, c.cmd)
			assert.NotEqual(t, "subsystem", c.kind, "%s: handed to the agent after the refusal", name)
		}
	}

	var lines []string
	for name, run := range deploys {
		h := composeHostFor(t)
		h.plugins = cannot
		refused(name, run(t, newTestRemote(h), &lines), h)
	}
	h := composeHostFor(t)
	h.plugins = cannot
	refused("a compose deploy on the agent", runCompose(t, agentOrchestrator(t, h), &lines), h)
}

// A connection lost during the install is one the install runs again for,
// once what it left running is ended. A deploy that is cancelled, or a
// connection that stays lost, is said as that: not as a server that can't
// get the plugins.
func TestTheInstallRunsAgainAfterALostConnection(t *testing.T) {
	lost := fmt.Errorf("session: %w", sshpool.ErrConnectionLost)
	installs := 0
	h := composeHostFor(t)
	h.plugins = func(check bool) (string, error) {
		if check {
			return "", lost
		}
		if installs++; installs == 1 {
			return "", lost
		}
		return "", nil
	}
	var lines []string
	require.NoError(t, runCompose(t, newTestRemote(h), &lines))
	assert.Equal(t, 2, installs)
	assert.Contains(t, lines, "Lost the connection to the server; running this step again once it is back...")

	h = composeHostFor(t)
	h.plugins = func(bool) (string, error) { return "", lost }
	err := runCompose(t, newTestRemote(h), &lines)
	require.ErrorIs(t, err, sshpool.ErrConnectionLost)
	assert.NotContains(t, err.Error(), "doesn't have")

	ctx, cancel := context.WithCancel(t.Context())
	h = composeHostFor(t)
	h.plugins = func(bool) (string, error) { cancel(); return "", errors.New("signal: terminated") }
	err = newTestRemote(h).dockerBuild(ctx, testImageTag, nil, nil, "", "/tmp/paas-build-abc", func(string) {})
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), "doesn't have")
	for _, c := range h.recorded() {
		assert.False(t, usesDocker(c), "ran after the cancel: %s", c.cmd)
	}
}

// On a server whose agent runs the up, the panel still asks for the
// plugins first, and names the Compose in what it hands over: the agent asks
// its own docker for it (cmd/toft-agent).
func TestTheAgentIsToldWhichComposeThePanelPutThere(t *testing.T) {
	pin, err := dockerplugins.Pinned()
	require.NoError(t, err)
	h := composeHostFor(t)
	var req rollout.Request
	h.subsystem = func(_, stdin string, lineFn func(string)) error {
		require.NoError(t, json.Unmarshal([]byte(stdin), &req))
		lineFn(event(t, rollout.Event{Result: &rollout.Result{Changed: true}}))
		return nil
	}
	var lines []string
	require.NoError(t, runCompose(t, agentOrchestrator(t, h), &lines))

	require.NotNil(t, req.Compose)
	assert.Equal(t, pin.Compose, req.Compose.ComposeVersion)
	calls := h.recorded()
	script := slices.IndexFunc(calls, func(c call) bool { return strings.Contains(c.cmd, pluginsScript) })
	handed := slices.IndexFunc(calls, func(c call) bool { return c.kind == "subsystem" })
	require.NotEqual(t, -1, script)
	assert.Less(t, script, handed, "the plugins are there before the agent runs up")
}
