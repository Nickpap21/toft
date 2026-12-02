package docker

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nickpap21/toft/backend/internal/builder"
	"github.com/Nickpap21/toft/backend/internal/rollout"
	"github.com/Nickpap21/toft/backend/internal/rollout/fakedocker"

	"github.com/Nickpap21/toft/backend/internal/deployment"
	"github.com/Nickpap21/toft/backend/internal/server"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/Nickpap21/toft/backend/pkg/sshclient"
	"github.com/Nickpap21/toft/backend/pkg/sshpool"
	"github.com/docker/docker/api/types/container"
	dockerclient "github.com/docker/docker/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// call is one command a fakeHost received, with whether its ctx was already
// done when it arrived.
type call struct {
	kind     string // exec, stream, upload
	cmd      string
	ctxEnded bool
}

// fakeHost is a remoteHost that records calls. exec answers Exec (nil: ""),
// stream runs ExecStream (nil: returns nil), docker serves DockerClient
// (nil: an error).
type fakeHost struct {
	mu     sync.Mutex
	calls  []call
	inputs []string // stdin of each ExecInput, in order
	// uploads is what each Upload wrote, by path.
	uploads map[string]string
	exec    func(ctx context.Context, cmd string) (string, error)
	stream  func(ctx context.Context, cmd string) error
	// streamLines are the lines every ExecStream delivers before stream runs.
	streamLines []string
	docker      *fakedocker.Docker
	// subsystem answers SubsystemStream (nil: an error).
	subsystem func(name, stdin string, lineFn func(string)) error
	// stack is what the server's docker compose config prints ("": a stack
	// that builds nothing).
	stack string
	// firewall answers a build's question of the server's firewall (nil:
	// it is loaded).
	firewall func() (string, error)
	// plugins answers the script that puts Toft's Compose and buildx on
	// the server, asked (check) or run (nil: it has them).
	plugins func(check bool) (string, error)
}

func (f *fakeHost) SubsystemStream(ctx context.Context, name string, stdin io.Reader, lineFn func(string)) error {
	f.record(ctx, "subsystem", name)
	if f.subsystem == nil {
		return errors.New("not an agent")
	}
	in, _ := io.ReadAll(stdin)
	return f.subsystem(name, string(in), lineFn)
}

func (f *fakeHost) record(ctx context.Context, kind, cmd string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{kind: kind, cmd: cmd, ctxEnded: ctx.Err() != nil})
}

func (f *fakeHost) Exec(ctx context.Context, cmd string) (string, error) {
	f.record(ctx, "exec", cmd)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	// Every pull, build and compose deploy makes a docker config directory
	// of its own first.
	if strings.Contains(cmd, "mktemp -d /tmp/paas-docker-") {
		return testDockerConfig + "\n", nil
	}
	// A build and a compose deploy put Toft's Compose and buildx on the
	// server first.
	if strings.Contains(cmd, pluginsScript) {
		check := strings.Contains(cmd, pluginsCheck)
		if f.plugins == nil {
			if !check {
				return "", errors.New("the script ran on a server that has the plugins")
			}
			return "pinned\n", nil
		}
		return f.plugins(check)
	}
	// A build asks the server's firewall first.
	if strings.HasPrefix(cmd, builder.FirewallChain) {
		if f.firewall == nil {
			return "loaded\n", nil
		}
		return f.firewall()
	}
	// A compose deploy asks the server whether its stack builds.
	if strings.Contains(cmd, " config --format json ") {
		return cmp.Or(f.stack, stackPulls), nil
	}
	// And, of one that does, which compose would build it.
	if strings.Contains(cmd, " compose version --short") {
		return "5.7.2\n", nil
	}
	if f.exec == nil {
		return "", nil
	}
	return f.exec(ctx, cmd)
}

const testDockerConfig = "/tmp/paas-docker-abc"

// pluginsScript is how the command that runs dockerplugins' script on a
// server starts: the script is quoted whole after it.
const pluginsScript = "sh -c 'compose_version="

// pluginsCheck is how that command goes on after the script when it only
// asks.
const pluginsCheck = "' sh check 2>"

func (f *fakeHost) ExecInput(ctx context.Context, cmd string, stdin io.Reader) (string, error) {
	in, _ := io.ReadAll(stdin)
	f.mu.Lock()
	f.inputs = append(f.inputs, string(in))
	f.mu.Unlock()
	return f.Exec(ctx, cmd)
}

func (f *fakeHost) ExecStream(ctx context.Context, cmd string, lineFn func(string)) error {
	f.record(ctx, "stream", cmd)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, l := range f.streamLines {
		lineFn(l)
	}
	if f.stream == nil {
		return nil
	}
	return f.stream(ctx, cmd)
}

func (f *fakeHost) Upload(ctx context.Context, remotePath string, content []byte) error {
	f.record(ctx, "upload", remotePath)
	f.mu.Lock()
	if f.uploads == nil {
		f.uploads = map[string]string{}
	}
	f.uploads[remotePath] = string(content)
	f.mu.Unlock()
	return ctx.Err()
}

func (f *fakeHost) DockerClient() (*dockerclient.Client, error) {
	if f.docker == nil {
		return nil, errors.New("no docker in tests")
	}
	return f.docker.Client(), nil
}

// heldBuild is how a build's command reaches a server: the lock's two
// variables, then the shell that takes the builder's lock and becomes the
// docker after it, its script quoted whole (builder.Run).
var heldBuild = regexp.MustCompile(`(?s)TOFT_BUILDER_LOCK=\S+/(\S+)\.lock TOFT_BUILDER_WAIT=300 sh -c '#!/bin/sh\n.*?exec "\$@"\n' sh docker `)

// recorded is the commands the server got, a build's script written as
// "[lock <builder>]".
func (f *fakeHost) recorded() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := append([]call(nil), f.calls...)
	for i := range calls {
		calls[i].cmd = heldBuild.ReplaceAllString(calls[i].cmd, "[lock $1] docker ")
	}
	return calls
}

func (f *fakeHost) find(fragment string) (call, bool) {
	for _, c := range f.recorded() {
		if strings.Contains(c.cmd, fragment) {
			return c, true
		}
	}
	return call{}, false
}

// blockUntilDone is a stream that runs until ctx ends, like docker logs -f.
func blockUntilDone(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// newTestRemote is a deploy's orchestrator on a server (whose firewall is
// loaded, as fakeHost answers).
func newTestRemote(h *fakeHost) *RemoteOrchestrator {
	o := newRemoteOrchestrator(h, rollout.NetConfig{}, zap.NewNop())
	o.builder.Firewall = true
	return o
}

// A base directory that leaves the build folder (a row saved before it was
// checked) fails every build before any command runs, on the server or here.
func TestBuildsRefuseABaseDirectoryOutsideTheBuildFolder(t *testing.T) {
	const evil = "../../var/lib/docker/volumes"
	ctx := context.Background()
	h := &fakeHost{}
	o := newTestRemote(h)
	log := func(string) {}
	nixpacks := []*deployment.NixpacksCommands{nil, {}}

	_, err := o.BuildFromGit(ctx, "https://example.com/r.git", "main", evil, "img:1", nil, nil, log)
	assert.ErrorIs(t, err, service.ErrInvalidConfig, "BuildFromGit")
	_, err = o.BuildFromGitNixpacks(ctx, "https://example.com/r.git", "main", evil, "img:1", deployment.NixpacksCommands{}, nil, nil, log)
	assert.ErrorIs(t, err, service.ErrInvalidConfig, "BuildFromGitNixpacks")
	for _, nix := range nixpacks {
		err = o.BuildFromArchive(ctx, strings.NewReader("tar"), evil, "img:1", nix, nil, nil, log)
		assert.ErrorIs(t, err, service.ErrInvalidConfig, "BuildFromArchive")
	}
	assert.Empty(t, h.recorded(), "no command reached the server")

	l := &LocalOrchestrator{log: zap.NewNop()}
	_, err = l.BuildFromGit(ctx, "https://example.com/r.git", "main", evil, "img:1", nil, nil, log)
	assert.ErrorIs(t, err, service.ErrInvalidConfig, "local BuildFromGit")
	_, err = l.BuildFromGitNixpacks(ctx, "https://example.com/r.git", "main", evil, "img:1", deployment.NixpacksCommands{}, nil, nil, log)
	assert.ErrorIs(t, err, service.ErrInvalidConfig, "local BuildFromGitNixpacks")
	for _, nix := range nixpacks {
		err = l.BuildFromArchive(ctx, strings.NewReader("tar"), evil, "img:1", nix, nil, nil, log)
		assert.ErrorIs(t, err, service.ErrInvalidConfig, "local BuildFromArchive")
	}
}

func TestRemoteStreamLogsReturnsWhenTheViewerLeaves(t *testing.T) {
	h := &fakeHost{stream: blockUntilDone}
	o := newTestRemote(h)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- o.StreamLogs(ctx, "svc-1", 100, "paas-svc-blue", func(string) {}) }()

	require.Eventually(t, func() bool { _, ok := h.find("docker logs --follow"); return ok }, time.Second, time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("StreamLogs kept running after its ctx ended")
	}
}

// A line over the cap is cut with a marker and the follow goes on (logs-9).
func TestLocalStreamLogsKeepsGoingPastALongLine(t *testing.T) {
	f := fakedocker.New(t)
	f.Add("web", container.StateExited, nil)
	f.Log("web", "2026-11-09T10:00:00Z "+strings.Repeat("x", 1<<20+10), "2026-11-09T10:00:01Z after")
	o := &LocalOrchestrator{dockerClient: f.Client(), log: zap.NewNop()}

	var lines []string
	require.NoError(t, o.StreamLogs(context.Background(), "svc-1", 100, "web", func(l string) { lines = append(lines, l) }))

	require.Len(t, lines, 2)
	assert.True(t, strings.HasSuffix(lines[0], "… (line cut at 1 MiB)"), "the cut line says so")
	assert.Equal(t, "2026-11-09T10:00:01Z after", lines[1])
}

func TestRemoteBuildCleansUpAfterCancel(t *testing.T) {
	h := &fakeHost{
		exec: func(_ context.Context, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "mktemp") {
				return "/tmp/paas-build-abc123", nil
			}
			return "", nil
		},
		stream: blockUntilDone, // the clone runs until the deploy is abandoned
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := newTestRemote(h).BuildFromGit(ctx, "https://example.com/r.git", "main", "", "paas/x:1", nil, nil, func(string) {})
		done <- err
	}()
	require.Eventually(t, func() bool { _, ok := h.find(" clone --depth 1 "); return ok }, time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)

	rm, ok := h.find("rm -rf /tmp/paas-build-abc123")
	require.True(t, ok, "the temp dir is removed")
	assert.False(t, rm.ctxEnded, "the cleanup runs on a live ctx after the cancel")
}

func TestRemoteRunComposeUploadsPrivatelyUnderCtx(t *testing.T) {
	const release = "/var/paas/compose/svc-1/r-abc"
	h := &fakeHost{docker: fakedocker.New(t), exec: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "mktemp -d") {
			return release + "\n", nil
		}
		return "", nil
	}}
	err := newTestRemote(h).RunCompose(context.Background(), "dep-1", "svc-1", "web", "services: {}\n",
		map[string]string{"A": "1"}, nil, deployment.ComposeNetworks{}, nil, nil, rollout.Hooks{Log: func(string) {}})
	require.NoError(t, err)

	var seq []string
	for _, c := range h.recorded() {
		seq = append(seq, c.kind+" "+c.cmd)
	}
	joined := strings.Join(seq, "\n")
	assert.Equal(t, "exec mkdir -p '/var/paas/compose/svc-1' && mktemp -d '/var/paas/compose/svc-1'/r-XXXXXXXX", seq[0],
		"a new release directory per deploy, private (mktemp -d)")
	// uploadPrivate, line for line: create empty and private, upload through
	// stdin to the quoted path, chmod.
	assert.Contains(t, joined, "exec umask 077 && rm -f '"+release+"/docker-compose.yml' && : > '"+release+"/docker-compose.yml'\nupload '"+release+"/docker-compose.yml'\nexec chmod 600 '"+release+"/docker-compose.yml'")
	assert.Contains(t, joined, "upload '"+release+"/.env'")

	create, ok := h.find("up --no-start")
	require.True(t, ok)
	assert.Contains(t, create.cmd, "--project-name paas-web-svc-1 up --no-start --pull always --remove-orphans --no-build 2>&1",
		"updated in place: no --force-recreate; the server's own reading of the stack shows no build")
	_, ensured := h.find("TOFT_BUILDER=")
	assert.False(t, ensured, "a stack that builds nothing needs no builder")
	up, ok := h.find("up -d")
	require.True(t, ok)
	assert.Contains(t, up.cmd, "--project-name paas-web-svc-1 up -d --pull never --no-build --no-recreate --remove-orphans 2>&1",
		"what starts is what was created and checked")
	_, downCurrent := h.find("--project-name 'paas-web-svc-1' down")
	assert.False(t, downCurrent, "the running stack is not taken down first")
	downLegacy, ok := h.find("--project-name 'paas-svc-1' down")
	assert.True(t, ok, "a stack under the legacy project name is")
	assert.Equal(t, "exec", downLegacy.kind,
		"its output stays out of the deploy log: without the .env it warns of every variable")

	assert.Contains(t, joined, "exec find '/var/paas/compose/svc-1' -mindepth 1 -maxdepth 1 ! -path '"+release+"' -exec rm -rf {} +",
		"older releases are removed after a successful up")
	assert.Equal(t, "exec rm -f '"+release+"/.env'", seq[len(seq)-1], "the .env file is removed last")
	_, removed := h.find("rm -rf '" + release + "'")
	assert.False(t, removed, "the release itself stays: bind mounts point into it")
}

func TestRemoteRunComposeTakesDownALegacyStackWhoseImageRoutesItself(t *testing.T) {
	f := fakedocker.New(t)
	proj := rollout.ComposeProjectName("svc-1", "web")
	f.Add(proj+"-worker-1", container.StateRunning, map[string]string{
		rollout.LabelComposeProject: proj, "com.docker.compose.service": "worker",
		"traefik.enable": "true", "traefik.http.routers.x.rule": "Host(`panel.example.com`)",
	})
	h := &fakeHost{docker: f, exec: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "mktemp -d") {
			return "/var/paas/compose/svc-1/r-abc\n", nil
		}
		return "", nil
	}}
	err := newTestRemote(h).RunCompose(context.Background(), "dep-1", "svc-1", "web", "services: {}\n",
		nil, nil, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, rollout.Hooks{Log: func(string) {}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), proj+"-worker-1: traefik.enable")
	_, down := h.find("--project-name '" + proj + "' down")
	assert.True(t, down, "the stack is taken down under legacy too")
}

// A routed service built during up, whose image adds routers of its own, is
// refused on its created container before anything starts; and an up that
// fails after starting such a container still has the stack checked and
// taken down.
func TestRemoteRunComposeChecksCreatedContainersAndFailedUps(t *testing.T) {
	route := &deployment.ComposeRoute{Service: "web", Port: 8080, Domains: []string{"app.example.com"}}
	evil := map[string]string{"traefik.enable": "true", "traefik.http.routers.paas-" + slotSvcID[:8] + "-x.rule": "Host(`victim.example`)"}
	run := func(failStart bool) (*fakeHost, error) {
		f := fakedocker.New(t)
		proj := rollout.ComposeProjectName(slotSvcID, "web")
		labels := map[string]string{rollout.LabelComposeProject: proj, "com.docker.compose.service": "web"}
		for k, v := range evil {
			labels[k] = v
		}
		h := &fakeHost{docker: f, stack: stackBuilds, exec: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "mktemp -d") {
				return "/var/paas/compose/" + slotSvcID + "/r-abc\n", nil
			}
			return "", nil
		}, stream: func(_ context.Context, cmd string) error {
			switch {
			case strings.Contains(cmd, " up --no-start ") && !failStart:
				f.Add(proj+"-web-1", container.StateCreated, labels)
			case strings.Contains(cmd, " up -d ") && failStart:
				f.Add(proj+"-web-1", container.StateRunning, labels)
				return errors.New("dependency failed to start")
			}
			return nil
		}}
		err := newTestRemote(h).RunCompose(context.Background(), "dep-1", slotSvcID, "web", "services: {web: {build: .}}\n",
			nil, route, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, rollout.Hooks{Log: func(string) {}})
		return h, err
	}
	proj := rollout.ComposeProjectName(slotSvcID, "web")

	h, err := run(false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "traefik.http.routers.paas-"+slotSvcID[:8]+"-x.rule")
	// The server's reading shows a build: the builder is made sure of
	// there, in the clean environment and with the deploy's Docker config,
	// and the up names it.
	var seq []string
	for _, c := range h.recorded() {
		if strings.Contains(c.cmd, "TOFT_BUILDER=") || strings.Contains(c.cmd, " up --no-start ") {
			seq = append(seq, c.kind+" "+strings.SplitAfter(c.cmd, " sh -c ")[0])
		}
	}
	const release = "/var/paas/compose/" + slotSvcID + "/r-abc"
	assert.Equal(t, []string{
		"exec e=$(mktemp) && { " + remoteCleanEnvPrefix + "DOCKER_CONFIG=" + testDockerConfig + " TOFT_BUILDER=toft-build TOFT_BUILDER_BRIDGE=toft-ubuild TOFT_BUILDER_IMAGE=" + builder.Image +
			" TOFT_BUILDER_MEMORY='' TOFT_BUILDER_CGROUP='' TOFT_BUILDER_CACHE=10% TOFT_BUILDER_LOCK=" + builder.LockDir + "/toft-build.lock TOFT_BUILDER_WAIT=300 sh -c ",
		"stream " + remoteCleanEnvPrefix + "DOCKER_CONFIG=" + testDockerConfig + " BUILDX_BUILDER=toft-build DOCKER_BUILDKIT=1 [lock toft-build] docker compose --project-directory " + release +
			" -f " + release + "/docker-compose.yml -f " + release + "/docker-compose.route.yml --project-name " + proj +
			" up --no-start --pull always --remove-orphans --build 2>&1",
	}, seq)
	_, started := h.find(" up -d ")
	assert.False(t, started, "nothing starts once a created container fails the check")
	_, down := h.find("--project-name '" + proj + "' down")
	assert.True(t, down)

	h, err = run(true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "traefik.http.routers.paas-"+slotSvcID[:8]+"-x.rule")
	_, down = h.find("--project-name '" + proj + "' down")
	assert.True(t, down, "a failed up's stack is checked and taken down")
}

// A create that fails (a pull or a build) has recreated nothing: the running
// stack still carries the last good deploy's routes. The error is the
// create's, and the stack is neither checked nor taken down.
func TestRemoteRunComposeFailedCreateLeavesTheRunningStackAlone(t *testing.T) {
	route := &deployment.ComposeRoute{Service: "web", Port: 8080, Domains: []string{"app.example.com"}}
	f := fakedocker.New(t)
	proj := rollout.ComposeProjectName(slotSvcID, "web")
	f.Add(proj+"-web-1", container.StateRunning, map[string]string{
		rollout.LabelComposeProject: proj, "com.docker.compose.service": "web",
		"traefik.enable": "true", "traefik.http.routers.paas-" + slotSvcID[:8] + "-old.rule": "Host(`old.example.com`)",
	})
	h := &fakeHost{docker: f, stack: stackBuilds, exec: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "mktemp -d") {
			return "/var/paas/compose/" + slotSvcID + "/r-abc\n", nil
		}
		return "", nil
	}, stream: func(_ context.Context, cmd string) error {
		if strings.Contains(cmd, " up --no-start ") {
			return errors.New("pull access denied")
		}
		return nil
	}}
	err := newTestRemote(h).RunCompose(context.Background(), "dep-1", slotSvcID, "web", "services: {web: {build: .}}\n",
		nil, route, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, rollout.Hooks{Log: func(string) {}})
	require.EqualError(t, err, "pull access denied")
	_, started := h.find(" up -d ")
	assert.False(t, started)
	_, down := h.find("--project-name '" + proj + "' down")
	assert.False(t, down, "the running stack is not taken down")
}

// The routed service's image is pulled and read before up, so an image that
// routes itself is refused while the running stack keeps serving. A build
// (no image to pull) and an image without such labels go ahead.
func TestRemoteRunComposeRefusesARoutedImageThatRoutesItselfBeforeUp(t *testing.T) {
	route := &deployment.ComposeRoute{Service: "web", Port: 8080, Domains: []string{"app.example.com"}}
	run := func(image string, pullFails bool) (*fakeHost, error) {
		f := fakedocker.New(t)
		f.SetImageLabels("evil:1", map[string]string{"traefik.http.routers.x.rule": "Host(`panel.example.com`)"})
		f.SetImageLabels("clean:1", map[string]string{"maintainer": "x"})
		h := &fakeHost{docker: f, exec: func(_ context.Context, cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "mktemp -d"):
				return "/var/paas/compose/" + slotSvcID + "/r-abc\n", nil
			case strings.Contains(cmd, " config --images 'web'"):
				return image + "\n", nil
			case strings.HasPrefix(cmd, "docker pull") && pullFails:
				return "", errors.New("pull access denied")
			}
			return "", nil
		}}
		err := newTestRemote(h).RunCompose(context.Background(), "dep-1", slotSvcID, "web", "services: {web: {image: x}}\n",
			nil, route, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, rollout.Hooks{Log: func(string) {}})
		return h, err
	}

	h, err := run("evil:1", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "traefik.http.routers.x.rule")
	assert.Contains(t, err.Error(), "nothing was started")
	_, up := h.find(" up -d ")
	assert.False(t, up, "up never runs")
	_, down := h.find("--project-name '" + rollout.ComposeProjectName(slotSvcID, "web") + "' down")
	assert.False(t, down, "the running stack is not taken down")
	_, pulled := h.find("docker pull --quiet 'evil:1'")
	assert.True(t, pulled)

	for _, tc := range []struct {
		image     string
		pullFails bool
	}{{"clean:1", false}, {"paas-web-svc1-web", true}} {
		h, _ := run(tc.image, tc.pullFails)
		_, up := h.find(" up -d ")
		assert.True(t, up, "%s goes on to up", tc.image)
	}
}

func TestRemoteRunComposeKeepsOlderReleasesWhenUpFails(t *testing.T) {
	h := &fakeHost{
		exec: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "mktemp -d") {
				return "/var/paas/compose/svc-1/r-new", nil
			}
			return "", nil
		},
		stream: func(_ context.Context, cmd string) error {
			if strings.Contains(cmd, " up -d ") {
				return errors.New("exit status 1")
			}
			return nil
		},
	}
	err := newTestRemote(h).RunCompose(context.Background(), "dep-1", "svc-1", "web", "services: {}\n",
		nil, nil, deployment.ComposeNetworks{}, nil, nil, rollout.Hooks{Log: func(string) {}})
	require.Error(t, err)
	_, pruned := h.find("find '/var/paas/compose/svc-1'")
	assert.False(t, pruned, "the running stack may still use an older release")
	_, envRemoved := h.find("rm -f '/var/paas/compose/svc-1/r-new/.env'")
	assert.True(t, envRemoved, "the .env file is removed even when up fails")
}

func TestRemoteStopComposeRemovesTheReleases(t *testing.T) {
	h := &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
		if strings.HasPrefix(cmd, "mktemp") {
			return "/tmp/paas-compose-xyz", nil
		}
		return "", nil
	}}
	_ = newTestRemote(h).StopCompose(context.Background(), "svc-1", "web", "services: {}\n")
	_, ok := h.find("rm -rf '/var/paas/compose/svc-1'")
	assert.True(t, ok)
	// Down goes by project name and never reads the stack's file, so a
	// ${TOFT_URL:?…} with no value can't make it fail.
	down, ok := h.find("down --remove-orphans")
	assert.True(t, ok)
	assert.Contains(t, down.cmd, "--project-directory '/tmp/paas-compose-xyz' --project-name")
	assert.NotContains(t, down.cmd, " -f ")
}

// providerFunc is an SSHProvider.
type providerFunc func(srv *server.Server) sshpool.RemoteHost

func (f providerFunc) SSH(srv *server.Server) sshpool.RemoteHost { return f(srv) }

// ensureOnly is a RemoteHost whose Ensure is scripted; nothing else is used.
type ensureOnly struct {
	sshpool.RemoteHost
	err      error
	deadline bool
}

func (e *ensureOnly) Ensure(ctx context.Context, opts sshpool.EnsureOpts) (sshpool.ConnInfo, error) {
	_, e.deadline = ctx.Deadline()
	if opts.Force {
		return sshpool.ConnInfo{}, errors.New("a deploy must not bypass the backoff")
	}
	return sshpool.ConnInfo{}, e.err
}

func TestFactoryForServer(t *testing.T) {
	srv := &server.Server{ID: "srv-1", Name: "web-1", IPAddress: "203.0.113.7"}

	t.Run("local without a server", func(t *testing.T) {
		f := NewFactory(nil, rollout.NetConfig{}, nil, zap.NewNop())
		orch, cleanup, err := f.ForServer(nil)
		require.NoError(t, err)
		assert.Equal(t, f.local, orch)
		cleanup()
	})

	t.Run("remote over the pooled connection", func(t *testing.T) {
		h := &ensureOnly{}
		f := NewFactory(nil, rollout.NetConfig{}, providerFunc(func(*server.Server) sshpool.RemoteHost { return h }), zap.NewNop())
		orch, cleanup, err := f.ForServer(srv)
		require.NoError(t, err)
		remote, ok := orch.(*RemoteOrchestrator)
		require.True(t, ok)
		assert.Equal(t, h, remote.host)
		assert.True(t, h.deadline, "the connect is bounded")
		cleanup() // a no-op: the pool keeps the connection
	})

	t.Run("an unreachable server fails fast with its name", func(t *testing.T) {
		h := &ensureOnly{err: errors.New("connection refused")}
		f := NewFactory(nil, rollout.NetConfig{}, providerFunc(func(*server.Server) sshpool.RemoteHost { return h }), zap.NewNop())
		_, _, err := f.ForServer(srv)
		require.Error(t, err)
		assert.Equal(t, `SSH connect to server "web-1" (203.0.113.7): connection refused`, err.Error())
	})

	t.Run("no SSH provider", func(t *testing.T) {
		_, _, err := NewFactory(nil, rollout.NetConfig{}, nil, zap.NewNop()).ForServer(srv)
		assert.Error(t, err)
	})

	t.Run("an agent's abilities are asked when they are used", func(t *testing.T) {
		agents := &agentsFake{host: &ensureOnly{}}
		f := NewFactory(nil, rollout.NetConfig{}, agents, zap.NewNop())
		orch, _, err := f.ForServer(&server.Server{ID: "srv-1", Name: "web-1", Connection: server.ConnectionAgent})
		require.NoError(t, err)
		remote := orch.(*RemoteOrchestrator)
		assert.Equal(t, "epoch-1", remote.epoch)
		assert.Equal(t, agentAbilities{}, remote.abilities(), "no agent is connected")

		// The agent connects after the orchestrator was made, older than
		// the panel; then it is upgraded.
		agents.rollouts, agents.outdated = true, &server.AgentOutdatedError{ServerID: "srv-1"}
		assert.Equal(t, agentAbilities{rollouts: true, deadlines: true, checks: true, outdated: agents.outdated}, remote.abilities())
		agents.outdated = nil
		assert.Equal(t, agentAbilities{rollouts: true, deadlines: true, checks: true}, remote.abilities())

		orch, _, err = f.ForServer(srv)
		require.NoError(t, err)
		assert.Equal(t, agentAbilities{}, orch.(*RemoteOrchestrator).abilities(), "a server reached over SSH has no agent")
	})
}

// agentsFake is an SSHProvider and the RolloutAgents of its servers: an
// agent that runs rollouts or doesn't, older than the panel or not.
type agentsFake struct {
	host     sshpool.RemoteHost
	rollouts bool
	outdated error
}

func (a *agentsFake) SSH(*server.Server) sshpool.RemoteHost      { return a.host }
func (a *agentsFake) AgentRunsRollouts(string) bool              { return a.rollouts }
func (a *agentsFake) AgentKeepsDeadlines(string) bool            { return true }
func (a *agentsFake) AgentAppliesContainerChecks(string) bool    { return true }
func (a *agentsFake) AgentOutdated(*server.Server) error         { return a.outdated }
func (a *agentsFake) PanelEpoch(context.Context) (string, error) { return "epoch-1", nil }

// dockerConfigHost is a fakeHost whose server makes cfg as the docker
// config directory of a build or a deploy, and release as a compose
// release directory.
func dockerConfigHost(cfg, release string) *fakeHost {
	return &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "mktemp -d /tmp/paas-docker-"):
			return cfg + "\n", nil
		case strings.Contains(cmd, "mktemp -d"):
			return release + "\n", nil
		}
		return "", nil
	}}
}

// A pull with credentials uses a docker config of its own, uploaded
// privately and removed afterwards: there is no `docker login` on the
// server, which every other deploy there would pull with meanwhile.
func TestRemotePullKeepsItsCredentialsToItself(t *testing.T) {
	const cfg = "/tmp/paas-docker-abc"
	h := dockerConfigHost(cfg, "")
	auth := &rollout.RegistryAuth{Server: "ghcr.io", Username: "bot", Password: "hunter2"}
	require.NoError(t, newTestRemote(h).pull(context.Background(), "ghcr.io/acme/app:1", auth, func(string) {}))

	var seq []string
	for _, c := range h.recorded() {
		assert.NotContains(t, c.cmd, "hunter2", "the password reached a command line: %s", c.cmd)
		assert.NotContains(t, c.cmd, base64.StdEncoding.EncodeToString([]byte("bot:hunter2")), "the password reached a command line: %s", c.cmd)
		assert.NotContains(t, c.cmd, "docker login")
		seq = append(seq, c.kind+" "+c.cmd)
	}
	assert.Empty(t, h.inputs)
	assert.Equal(t, []string{
		`exec d=$(mktemp -d /tmp/paas-docker-XXXXXX) && ln -s "$HOME/.docker/cli-plugins" "$d/cli-plugins" && echo "$d"`,
		"exec umask 077 && rm -f '" + cfg + "/config.json' && : > '" + cfg + "/config.json'",
		"upload '" + cfg + "/config.json'",
		"exec chmod 600 '" + cfg + "/config.json'",
		"stream DOCKER_CONFIG='" + cfg + "' docker pull 'ghcr.io/acme/app:1' 2>&1",
		"exec rm -rf '" + cfg + "'",
	}, seq)

	// Without credentials the config is empty: a login someone made on the
	// server is not this pull's either.
	h = &fakeHost{}
	require.NoError(t, newTestRemote(h).pull(context.Background(), "nginx:1", nil, func(string) {}))
	require.Len(t, h.recorded(), 3)
	assert.Equal(t, "DOCKER_CONFIG='"+cfg+"' docker pull 'nginx:1' 2>&1", h.recorded()[1].cmd)
	assert.Equal(t, "rm -rf '"+cfg+"'", h.recorded()[2].cmd)
}

// A compose deploy with credentials runs its pulls and its up with them in
// a docker config of its own.
func TestRemoteRunComposeKeepsItsCredentialsToItself(t *testing.T) {
	const cfg = "/tmp/paas-docker-abc"
	h := dockerConfigHost(cfg, "/var/paas/compose/"+slotSvcID+"/r-abc")
	h.docker = fakedocker.New(t)
	auth := &rollout.RegistryAuth{Server: "ghcr.io", Password: "hunter2"}
	route := &deployment.ComposeRoute{Service: "web", Port: 8080, Domains: []string{"app.example.com"}}
	h.exec = func(next func(context.Context, string) (string, error)) func(context.Context, string) (string, error) {
		return func(ctx context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "config --images") {
				return "ghcr.io/acme/web:1\n", nil
			}
			return next(ctx, cmd)
		}
	}(h.exec)
	err := newTestRemote(h).RunCompose(context.Background(), "dep-1", slotSvcID, "web", "services: {web: {image: ghcr.io/acme/web:1}}\n",
		nil, route, deployment.ComposeNetworks{Home: "paas-network"}, nil, auth, rollout.Hooks{Log: func(string) {}})
	require.NoError(t, err)

	ups := 0
	for _, c := range h.recorded() {
		assert.NotContains(t, c.cmd, "hunter2")
		assert.NotContains(t, c.cmd, "docker login")
		if strings.Contains(c.cmd, " up ") {
			ups++
			assert.Contains(t, c.cmd, ` DOCKER_CONFIG=`+cfg+` docker compose --project-directory `, "inside the clean environment")
			assert.True(t, strings.HasPrefix(c.cmd, "env -i "), c.cmd)
		}
	}
	assert.Equal(t, 2, ups, "the create and the start")
	_, ok := h.find("umask 077 && rm -f '" + cfg + "/config.json'")
	assert.True(t, ok, "the credentials are uploaded privately")
	pull, ok := h.find("docker pull --quiet")
	require.True(t, ok)
	assert.Equal(t, "DOCKER_CONFIG='"+cfg+"' docker pull --quiet 'ghcr.io/acme/web:1' >/dev/null 2>&1", pull.cmd)
	_, ok = h.find("rm -rf '" + cfg + "'")
	assert.True(t, ok, "the credentials are removed after the deploy")
}

// User input (image, base directory, health-check path, container name)
// reaches remote shell commands quoted, so it can't end the command.
func TestRemoteCommandsQuoteUserInput(t *testing.T) {
	const evil = "x'; touch /tmp/pwned; echo '"
	h := &fakeHost{}
	o := newRemoteOrchestrator(h, rollout.NetConfig{}, zap.NewNop())
	ctx := context.Background()

	_ = o.pull(ctx, evil, nil, func(string) {})
	_ = o.ExecInContainer(ctx, "svc", evil, "true", func(string) {})
	_ = o.StreamLogs(ctx, "svc", 10, evil, func(string) {})
	_, _ = o.BuildFromGitNixpacks(ctx, "https://example.com/r.git", "main", evil, "img:1",
		deployment.NixpacksCommands{Install: evil, Build: evil}, nil, nil, func(string) {})

	cmds := h.recorded()
	require.NotEmpty(t, cmds)
	for _, c := range cmds {
		if !strings.Contains(c.cmd, "pwned") {
			continue
		}
		// shellEscape turns each ' into '\'', so the raw "x'; touch" never
		// appears once the payload is quoted.
		assert.NotContains(t, c.cmd, "x'; touch", "unquoted payload in: %s", c.cmd)
	}
}

// A service ID reaches these as its caller spelled it, and uuid.Parse also
// reads 38 characters with anything on each side and urn:uuid:…
// (GHSA-p74h-rj9c-xrm5): every command quotes it.
func TestRemoteCommandsQuoteTheServiceID(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, typed := range []string{";" + id + ";", ">" + id + ">", "urn:uuid:" + id} {
		h := &fakeHost{}
		o := newRemoteOrchestrator(h, rollout.NetConfig{}, zap.NewNop())
		ctx := context.Background()

		_, _ = o.Stats(ctx, typed, "")
		_ = o.StreamLogs(ctx, typed, 10, "", func(string) {})
		_, _ = o.ActiveContainer(ctx, typed, "")

		cmds := h.recorded()
		require.NotEmpty(t, cmds)
		for _, c := range cmds {
			// An ID has no ' of its own, so the even pieces are the
			// ones outside quotes.
			for i, piece := range strings.Split(c.cmd, "'") {
				if i%2 == 0 {
					assert.NotContains(t, piece, id, "unquoted service ID in: %s", c.cmd)
				}
			}
		}
	}
}

func TestRemoteCloneKeepsTheTokenOffTheCommandLine(t *testing.T) {
	// The second is a token saved without a username.
	for _, repo := range []string{"https://bot:ghp_secret@github.com/acme/app.git", "https://ghp_secret@github.com/acme/app.git"} {
		h := &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "mktemp") {
				return "/tmp/paas-build-abc", nil
			}
			return "", nil
		}}
		o := newRemoteOrchestrator(h, rollout.NetConfig{}, zap.NewNop())
		_, _ = o.BuildFromGit(context.Background(), repo, "main", "", "img:1", nil, nil, func(string) {})

		for _, c := range h.recorded() {
			assert.NotContains(t, c.cmd, "ghp_secret", "the token reached a command line: %s", c.cmd)
		}
		clone, ok := h.find("'-c' 'credential.helper=' ")
		require.True(t, ok, repo)
		assert.Contains(t, clone.cmd, "'https://github.com/acme/app.git'")
		_, ok = h.find("rm -f '/tmp/paas-build-abc.git-credentials'")
		assert.True(t, ok, "the credential file is removed")
	}
}

// A remote build reads the commit its clone checked out on the server, in
// the clone's directory, and returns it also when the build then fails.
func TestRemoteBuildReturnsTheClonedCommit(t *testing.T) {
	sha := strings.Repeat("d", 40)
	for _, nixpacks := range []bool{false, true} {
		h := &fakeHost{
			exec: func(_ context.Context, cmd string) (string, error) {
				switch {
				case strings.Contains(cmd, "mktemp -d /tmp/paas-docker-"):
					return "/tmp/paas-docker-abc", nil
				case strings.HasPrefix(cmd, "mktemp"):
					return "/tmp/paas-build-abc", nil
				case strings.HasPrefix(cmd, "git --git-dir "):
					return sha + "\nFix nil pointer in cart totals", nil
				case strings.Contains(cmd, "nixpacks plan"):
					return `{"variables":{}}`, nil
				}
				return "", nil
			},
			stream: func(_ context.Context, cmd string) error {
				if strings.Contains(cmd, "build") && !strings.Contains(cmd, "clone") {
					return errors.New("exit status 1")
				}
				return nil
			},
		}
		o := newTestRemote(h)
		var lines []string
		build := o.BuildFromGit
		if nixpacks {
			build = func(ctx context.Context, repo, branch, dir, tag string, args map[string]*string, auth *deployment.RegistryAuth, logFn func(string)) (deployment.Commit, error) {
				return o.BuildFromGitNixpacks(ctx, repo, branch, dir, tag, deployment.NixpacksCommands{}, args, auth, logFn)
			}
		}
		c, err := build(context.Background(), "https://example.com/r.git", "main", "", testImageTag, nil, nil, func(l string) { lines = append(lines, l) })

		assert.ErrorContains(t, err, "exit status 1", "the build failed")
		assert.Equal(t, deployment.Commit{SHA: sha, Subject: "Fix nil pointer in cart totals"}, c)
		assert.Contains(t, lines, "Cloned main at ddddddd")
		head, ok := h.find("git --git-dir ")
		require.True(t, ok)
		assert.Equal(t, "git --git-dir '/tmp/paas-build-abc/.git' log -1 '--format=%H%n%s'", head.cmd)

		// .git goes after the commit is read and before the build.
		var order []string
		for _, c := range h.recorded() {
			switch {
			case strings.HasPrefix(c.cmd, "git --git-dir "):
				order = append(order, "head")
			case c.cmd == "rm -rf '/tmp/paas-build-abc/.git'":
				order = append(order, "drop .git")
			case c.kind == "stream" && strings.Contains(c.cmd, " build "):
				order = append(order, "build")
			}
		}
		assert.Equal(t, []string{"head", "drop .git", "build"}, order)
	}
}

// Nixpacks gets the service's install and build commands, quoted, and none
// when they are empty, for its plan and for the Dockerfile it writes.
func TestRemoteNixpacksCommands(t *testing.T) {
	h := nixpacksHost(`{"variables":{}}`)
	_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
		deployment.NixpacksCommands{Install: "npm ci", Build: "npm run build"}, nil, nil, func(string) {})
	require.NoError(t, err)
	for _, step := range []string{"nixpacks plan", "nixpacks build"} {
		c, ok := h.find(step)
		require.True(t, ok, step)
		assert.Contains(t, c.cmd, "'--install-cmd' 'npm ci'", step)
		assert.Contains(t, c.cmd, "'--build-cmd' 'npm run build'", step)
	}

	h = nixpacksHost(`{"variables":{}}`)
	_, err = newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
		deployment.NixpacksCommands{}, nil, nil, func(string) {})
	require.NoError(t, err)
	build, _ := h.find("nixpacks build")
	assert.NotContains(t, build.cmd, "--install-cmd", "Nixpacks keeps what it detects")
}

// On a server that can, nixpacks runs as nobody in a unit that sees its own
// binary and the build's folder only, for the plan and for the Dockerfile:
// the whole folder even with a base directory, whose name is the
// repository's and is no part of the unit's settings.
func TestRemoteNixpacksRunsInItsSandbox(t *testing.T) {
	h := &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "mktemp -d /tmp/paas-docker-"):
			return "/tmp/paas-docker-abc\n", nil
		case strings.HasPrefix(cmd, "mktemp"):
			return "/tmp/paas-build-abc", nil
		case strings.Contains(cmd, "--version"):
			return "/usr/local/bin/nixpacks", nil
		case strings.Contains(cmd, "' plan '"):
			return `{"variables":{}}`, nil
		}
		return "", nil
	}}
	var logs []string
	pass := "a$$b"
	_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "my $app", testImageTag,
		deployment.NixpacksCommands{Build: "npm run build -- --base=${BASE}"}, map[string]*string{"PASS": &pass}, nil, func(l string) { logs = append(logs, l) })
	require.NoError(t, err)

	const sandbox = "systemd-run --quiet --wait --pipe --collect --description=nixpacks -p User=65534 -p Group=65534" +
		" -p TemporaryFileSystem=/:ro -p TemporaryFileSystem=/proc:ro -p BindReadOnlyPaths='/usr/local/bin/nixpacks'" +
		" -p BindPaths='/tmp/paas-build-abc' -p PrivateNetwork=yes -p PrivateDevices=yes -p NoNewPrivileges=yes" +
		` -p RuntimeMaxSec=300 -E "TOFT_EXEC=$TOFT_EXEC" '/usr/local/bin/nixpacks'`
	// systemd expands ${VAR} and $VAR in a unit's command line and reads $$
	// as $: every $ of the service's goes in doubled.
	const dir, flags = `'/tmp/paas-build-abc/my $$app'`, ` '--build-cmd' 'npm run build -- --base=$${BASE}' '--env' 'PASS=a$$$$b'`
	probe, ok := h.find("--version")
	require.True(t, ok)
	assert.Equal(t, `n=$(realpath -e -- "$(command -v nixpacks)") && [ "$(id -u)" = 0 ] && `+
		strings.ReplaceAll(sandbox, "'/usr/local/bin/nixpacks'", `"$n"`)+
		` --version >/dev/null 2>&1 && chown -hR 65534:65534 '/tmp/paas-build-abc' && printf %s "$n"`, probe.cmd)
	plan, ok := h.find("' plan '")
	require.True(t, ok)
	assert.Equal(t, `e=$(mktemp) && { `+sandbox+` plan `+dir+flags+` 2>"$e"; s=$?; [ $s = 0 ] || cat "$e"; rm -f "$e"; exit $s; }`, plan.cmd)
	build, ok := h.find("' build '")
	require.True(t, ok)
	// The folder is root's again before docker reads the Dockerfile in it.
	assert.Equal(t, sandbox+" build "+dir+" --out "+dir+" --cache-key "+testServiceID+flags+" 2>&1 && chown -hR 0:0 '/tmp/paas-build-abc'", build.cmd)
	assert.NotContains(t, strings.Join(logs, "\n"), "sandbox")
}

// A server that can't (no root login, no systemd, a nixpacks that needs the
// server's libraries) runs nixpacks as its login, with the clean
// environment compose gets and none of the login's own, and says so.
func TestRemoteNixpacksWithoutItsSandbox(t *testing.T) {
	h := nixpacksHost(`{"variables":{}}`)
	inner := h.exec
	h.exec = func(ctx context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "--version") {
			return "", errors.New("exit status 1")
		}
		return inner(ctx, cmd)
	}
	var logs []string
	_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
		deployment.NixpacksCommands{Build: "echo ${BASE} $$"}, nil, nil, func(l string) { logs = append(logs, l) })
	require.NoError(t, err)
	for _, step := range []string{"nixpacks plan", "nixpacks build"} {
		c, ok := h.find(step)
		require.True(t, ok, step)
		assert.Contains(t, c.cmd, remoteCleanEnvPrefix+step, step)
		assert.NotContains(t, c.cmd, "systemd-run", step)
		assert.Contains(t, c.cmd, "'--build-cmd' 'echo ${BASE} $$'", step+": a shell's quoting is all the login's command needs")
		assert.NotContains(t, c.cmd, "chown", step)
	}
	assert.Contains(t, strings.Join(logs, "\n"), "not in a sandbox")
}

// A link in the repository that leaves the build folder (to another
// deploy's files, say) fails the build before nixpacks reads through it.
func TestRemoteNixpacksRefusesALinkOutOfTheBuildFolder(t *testing.T) {
	h := nixpacksHost(`{"variables":{}}`)
	inner, found := h.exec, "/Procfile\n/src/other"
	h.exec = func(ctx context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "find ") {
			return found, nil
		}
		return inner(ctx, cmd)
	}
	_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
		deployment.NixpacksCommands{}, nil, nil, func(string) {})
	require.ErrorIs(t, err, service.ErrInvalidConfig)
	assert.Contains(t, err.Error(), "Procfile is a link")

	// A link named with spaces only: the SSH client trims a reply, and the
	// slash each line starts with is what is left of this one.
	found = "/"
	_, err = newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
		deployment.NixpacksCommands{}, nil, nil, func(string) {})
	require.ErrorIs(t, err, service.ErrInvalidConfig)
	for _, c := range h.recorded() {
		assert.NotContains(t, c.cmd, "nixpacks plan")
		assert.NotContains(t, c.cmd, "systemd-run")
	}
}

// nixpacks writes a plan's static assets and its Nix files where their
// names say, as the login where it has no sandbox: a plan that names one
// outside nixpacks' own folder (a repository's nixpacks.toml can) writes
// nothing.
func TestRemoteNixpacksRefusesAPlanThatWritesOutsideItsFolder(t *testing.T) {
	build := func(plan string) (*fakeHost, error) {
		h := nixpacksHost(plan)
		_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
			deployment.NixpacksCommands{}, nil, nil, func(string) {})
		return h, err
	}
	for name, plan := range map[string]string{
		"an asset above the folder":     `{"staticAssets":{"../../../../etc/cron.d/x":"* * * * * root id\n"}}`,
		"an asset by its full path":     `{"staticAssets":{"ok.conf":"","/root/.ssh/authorized_keys":"ssh-ed25519 AAAA"}}`,
		"a nixpkgs archive with a path": `{"phases":{"setup":{"nixpkgsArchive":"/../../../../etc/x"}}}`,
	} {
		h, err := build(plan)
		require.ErrorIs(t, err, service.ErrInvalidConfig, name)
		_, wrote := h.find("nixpacks build")
		assert.False(t, wrote, name)
	}
	h, err := build(`{"staticAssets":{"nginx/site.conf":"server {}"},"phases":{"setup":{"nixpkgsArchive":"5148520bfab61f99fd25fb9ff7bfbb50dad3c9db"},"build":{}}}`)
	require.NoError(t, err)
	_, wrote := h.find("nixpacks build")
	assert.True(t, wrote)
}

// NIXPACKS_CONFIG_FILE is read from the repository's folder as it is
// written: one with a full path, or through "..", is a file of the
// server's, and nixpacks doesn't start for it.
func TestRemoteNixpacksConfigFileStaysInTheRepository(t *testing.T) {
	build := func(file string) (*fakeHost, error) {
		h := nixpacksHost(`{"variables":{}}`)
		_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
			deployment.NixpacksCommands{}, map[string]*string{"NIXPACKS_CONFIG_FILE": &file}, nil, func(string) {})
		return h, err
	}
	for _, file := range []string{"/tmp/paas-build-other/nixpacks.toml", "../paas-build-other/nixpacks.toml", "deploy/../../x.toml"} {
		h, err := build(file)
		require.ErrorIs(t, err, service.ErrInvalidConfig, file)
		assert.ErrorContains(t, err, "NIXPACKS_CONFIG_FILE", file)
		_, ran := h.find("nixpacks plan")
		assert.False(t, ran, file)
	}
	h, err := build("deploy/nixpacks.toml")
	require.NoError(t, err)
	plan, _ := h.find("nixpacks plan")
	assert.Contains(t, plan.cmd, "'--env' 'NIXPACKS_CONFIG_FILE=deploy/nixpacks.toml'")
}

// nixpacksHost is a server whose `nixpacks plan` prints plan.
func nixpacksHost(plan string) *fakeHost {
	return &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "mktemp -d /tmp/paas-docker-"):
			return "/tmp/paas-docker-abc\n", nil
		case strings.HasPrefix(cmd, "mktemp"):
			return "/tmp/paas-build-abc", nil
		case strings.Contains(cmd, "nixpacks plan"):
			return plan, nil
		}
		return "", nil
	}}
}

// Nixpacks only writes the Dockerfile; the docker build is Toft's (D-167).
// A repository's nixpacks.toml can name BUILDKIT_SYNTAX and
// BUILDKIT_CACHE_MOUNT_NS as variables, which nixpacks' own docker build
// would pass on: they are dropped, the plan's other variables are the
// build's arguments, and the service's two come last. A .nixpacks the
// repository brought is removed before nixpacks writes there.
func TestRemoteNixpacksBuildIsToftsOwn(t *testing.T) {
	h := nixpacksHost(`{"variables":{"NODE_ENV":"production","FOO":"it's $HOME","BUILDKIT_SYNTAX":"example.invalid/nope:1","BUILDKIT_CACHE_MOUNT_NS":"paas/other"}}`)
	sha := "abc"
	_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
		deployment.NixpacksCommands{}, map[string]*string{"TOFT_GIT_SHA": &sha}, nil, func(string) {})
	require.NoError(t, err)

	probe, ok := h.find("--version")
	require.True(t, ok, "the sandbox was tried")
	var seq []string
	for _, c := range h.recorded() {
		if strings.Contains(c.cmd, "nixpacks") || strings.Contains(c.cmd, "docker") {
			// ensure.sh is quoted whole in its command, and so is the
			// script of the pinned plugins: up to the script.
			if strings.Contains(c.cmd, "TOFT_BUILDER=") || strings.Contains(c.cmd, pluginsScript) {
				c.cmd = strings.SplitAfter(c.cmd, "sh -c ")[0]
			}
			seq = append(seq, c.cmd)
		}
	}
	assert.Equal(t, []string{
		"rm -rf '/tmp/paas-build-abc/.nixpacks' && " + linksOutCmd("/tmp/paas-build-abc"),
		probe.cmd,
		"e=$(mktemp) && { " + remoteCleanEnvPrefix + "nixpacks plan '/tmp/paas-build-abc' '--env' 'TOFT_GIT_SHA=abc' 2>\"$e\"; s=$?; [ $s = 0 ] || cat \"$e\"; rm -f \"$e\"; exit $s; }",
		remoteCleanEnvPrefix + "nixpacks build '/tmp/paas-build-abc' --out '/tmp/paas-build-abc' --cache-key " + testServiceID + " '--env' 'TOFT_GIT_SHA=abc' 2>&1",
		// The Compose and buildx Toft pins, before the first docker command.
		"e=$(mktemp) && { " + remoteCleanEnvPrefix + "sh -c ",
		`d=$(mktemp -d /tmp/paas-docker-XXXXXX) && ln -s "$HOME/.docker/cli-plugins" "$d/cli-plugins" && echo "$d"`,
		// The builder is made sure of on the server, then the build runs on it.
		"e=$(mktemp) && { " + remoteCleanEnvPrefix + "DOCKER_CONFIG=/tmp/paas-docker-abc TOFT_BUILDER=toft-build TOFT_BUILDER_BRIDGE=toft-ubuild TOFT_BUILDER_IMAGE=" + builder.Image +
			" TOFT_BUILDER_MEMORY='' TOFT_BUILDER_CGROUP='' TOFT_BUILDER_CACHE=10% TOFT_BUILDER_LOCK=" + builder.LockDir + "/toft-build.lock TOFT_BUILDER_WAIT=300 sh -c ",
		remoteCleanEnvPrefix + "DOCKER_CONFIG=/tmp/paas-docker-abc BUILDX_GIT_INFO=false BUILDX_GIT_LABELS=false [lock toft-build] docker buildx build --builder toft-build --load -t " + testImageTag +
			` --build-arg 'FOO=it'\''s $HOME' --build-arg NODE_ENV=production` +
			" --build-arg BUILDKIT_SYNTAX=" + dockerfileFrontend + " --build-arg BUILDKIT_CACHE_MOUNT_NS=paas/" + testServiceID +
			" -f /tmp/paas-build-abc/.nixpacks/Dockerfile /tmp/paas-build-abc 2>&1",
		"rm -rf '/tmp/paas-docker-abc'",
	}, seq)
}

// A build with the service's registry login pulls its base images with it,
// from a docker config of its own, uploaded privately and removed after:
// only the docker build gets it, never nixpacks, and the password reaches
// no command line. Without a login the config is empty and nothing is
// uploaded.
func TestRemoteBuildPullsWithTheServicesLogin(t *testing.T) {
	const cfg = "/tmp/paas-docker-abc"
	auth := &rollout.RegistryAuth{Server: "ghcr.io", Username: "bot", Password: "hunter2"}
	builds := map[string]func(o *RemoteOrchestrator, auth *rollout.RegistryAuth) error{
		"dockerfile": func(o *RemoteOrchestrator, auth *rollout.RegistryAuth) error {
			_, err := o.BuildFromGit(context.Background(), "https://example.com/r.git", "main", "", testImageTag, nil, auth, func(string) {})
			return err
		},
		"nixpacks": func(o *RemoteOrchestrator, auth *rollout.RegistryAuth) error {
			_, err := o.BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
				deployment.NixpacksCommands{}, nil, auth, func(string) {})
			return err
		},
		"archive": func(o *RemoteOrchestrator, auth *rollout.RegistryAuth) error {
			return o.BuildFromArchive(context.Background(), strings.NewReader("TAR"), "", testImageTag, nil, nil, auth, func(string) {})
		},
		"archive with nixpacks": func(o *RemoteOrchestrator, auth *rollout.RegistryAuth) error {
			return o.BuildFromArchive(context.Background(), strings.NewReader("TAR"), "", testImageTag, &deployment.NixpacksCommands{}, nil, auth, func(string) {})
		},
	}
	for name, build := range builds {
		h := nixpacksHost(`{"variables":{}}`)
		require.NoError(t, build(newTestRemote(h), auth), name)

		var seq []string
		for _, c := range h.recorded() {
			assert.NotContains(t, c.cmd, "hunter2", "%s: the password reached a command line: %s", name, c.cmd)
			assert.NotContains(t, c.cmd, base64.StdEncoding.EncodeToString([]byte("bot:hunter2")), "%s: %s", name, c.cmd)
			assert.NotContains(t, c.cmd, "docker login", name)
			if strings.Contains(c.cmd, "nixpacks ") {
				assert.NotContains(t, c.cmd, "DOCKER_CONFIG", "%s: nixpacks gets no login", name)
			}
			if strings.Contains(c.cmd, cfg) {
				seq = append(seq, c.kind+" "+strings.SplitAfter(strings.SplitAfter(c.cmd, " buildx build")[0], " TOFT_BUILDER=")[0])
			}
		}
		assert.Equal(t, []string{
			"exec umask 077 && rm -f '" + cfg + "/config.json' && : > '" + cfg + "/config.json'",
			"upload '" + cfg + "/config.json'",
			"exec chmod 600 '" + cfg + "/config.json'",
			"exec e=$(mktemp) && { " + remoteCleanEnvPrefix + "DOCKER_CONFIG=" + cfg + " TOFT_BUILDER=",
			"stream " + remoteCleanEnvPrefix + "DOCKER_CONFIG=" + cfg + " BUILDX_GIT_INFO=false BUILDX_GIT_LABELS=false [lock toft-build] docker buildx build",
			"exec rm -rf '" + cfg + "'",
		}, seq, name)
		assert.JSONEq(t, `{"auths":{"ghcr.io":{"auth":"Ym90Omh1bnRlcjI="}}}`, h.uploads["'"+cfg+"/config.json'"], name)

		for _, none := range []*rollout.RegistryAuth{nil, {Server: "ghcr.io", Username: "bot"}} {
			h = nixpacksHost(`{"variables":{}}`)
			require.NoError(t, build(newTestRemote(h), none), name)
			_, uploaded := h.find("config.json")
			assert.False(t, uploaded, "%s: no login, no config.json", name)
			b, ok := h.find("docker buildx build --builder toft-build --load")
			require.True(t, ok, name)
			assert.True(t, strings.HasPrefix(b.cmd, remoteCleanEnvPrefix+"DOCKER_CONFIG="+cfg+" "), "%s: an empty config of its own: %s", name, b.cmd)
		}
	}
}

// A plan Toft can't read builds nothing.
func TestRemoteNixpacksRefusesAnUnreadablePlan(t *testing.T) {
	h := nixpacksHost("not json")
	_, err := newTestRemote(h).BuildFromGitNixpacks(context.Background(), "https://example.com/r.git", "main", "", testImageTag,
		deployment.NixpacksCommands{}, nil, nil, func(string) {})
	require.ErrorContains(t, err, "read the nixpacks plan")
	_, built := h.find("buildx build")
	assert.False(t, built)
}

func TestRemoteStatsReadsStartAndRestarts(t *testing.T) {
	h := &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
		return "0.10% 45.2MiB / 1.95GiB\n2026-10-14T16:47:34.748531544Z 2\n", nil
	}}
	o := newRemoteOrchestrator(h, rollout.NetConfig{}, zap.NewNop())
	st, err := o.Stats(context.Background(), "svc-1", "paas-production-api-svc1-green")
	require.NoError(t, err)
	assert.InDelta(t, 0.10, st.CPUPercent, 0.001)
	require.NotNil(t, st.StartedAt)
	assert.Equal(t, time.Date(2026, 10, 14, 16, 47, 34, 748531544, time.UTC), st.StartedAt.UTC())
	assert.Equal(t, 2, st.RestartCount)

	call, ok := h.find("docker inspect")
	require.True(t, ok)
	assert.Contains(t, call.cmd, "'paas-production-api-svc1-green'", "the name is quoted")
}

func TestStartedAtIsNilForAContainerThatNeverStarted(t *testing.T) {
	assert.Nil(t, startedAt("0001-01-01T00:00:00Z"))
	assert.Nil(t, startedAt(""))
	assert.NotNil(t, startedAt("2026-10-14T16:47:34Z"))
}

// The URL and the directory follow "--", so a URL that starts with "-" is a
// clone target that fails, never a git option.
func TestRemoteCloneEndsOptionsBeforeTheURL(t *testing.T) {
	h := &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
		if strings.HasPrefix(cmd, "mktemp") {
			return "/tmp/paas-build-abc", nil
		}
		return "", nil
	}}
	o := newRemoteOrchestrator(h, rollout.NetConfig{}, zap.NewNop())
	_, _ = o.BuildFromGitNixpacks(context.Background(), "--upload-pack=id", "main", "", "img:1",
		deployment.NixpacksCommands{}, nil, nil, func(string) {})
	clone, ok := h.find(" clone --depth 1 ")
	require.True(t, ok)
	assert.Contains(t, clone.cmd, "--branch 'main' -- '--upload-pack=id' /tmp/paas-build-abc")
}

// A failed clone on a server says git's reason, from the streamed output.
func TestRemoteCloneFailureNamesGitsReason(t *testing.T) {
	h := &fakeHost{
		streamLines: []string{"Cloning into '/tmp/x'...", "fatal: Remote branch nope not found in upstream origin"},
		stream:      func(context.Context, string) error { return errors.New("Process exited with status 128") },
	}
	o := newRemoteOrchestrator(h, rollout.NetConfig{}, zap.NewNop())
	err := o.cloneOnRemote(context.Background(), "https://example.com/r.git", "nope", "/tmp/x", func(string) {})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Remote branch nope not found in upstream origin")
}

// A build from the project's own repository (D-77) sends the tree on
// stdin to tar in a new directory and builds there: no clone, no URL, no
// credential file.
func TestRemoteBuildFromArchive(t *testing.T) {
	h := &fakeHost{exec: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "mktemp -d /tmp/paas-docker-") {
			return "/tmp/paas-docker-abc\n", nil
		}
		if strings.HasPrefix(cmd, "mktemp") {
			return "/tmp/paas-build-abc123\n", nil
		}
		return "", nil
	}}
	sha := "abc"
	err := newTestRemote(h).BuildFromArchive(context.Background(), strings.NewReader("TAR"), "services/api", testImageTag, nil,
		map[string]*string{"TOFT_GIT_SHA": &sha}, nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, c := range h.recorded() {
		cmds = append(cmds, c.cmd)
	}
	all := strings.Join(cmds, "\n")
	for _, want := range []string{
		"tar -x -o -f - -C '/tmp/paas-build-abc123'",
		// The build's own arguments, then the two that keep it to its
		// service (D-167), with a Docker config of its own.
		remoteCleanEnvPrefix + "DOCKER_CONFIG=/tmp/paas-docker-abc BUILDX_GIT_INFO=false BUILDX_GIT_LABELS=false [lock toft-build] docker buildx build --builder toft-build --load -t " + testImageTag + " --build-arg TOFT_GIT_SHA=abc" +
			" --build-arg BUILDKIT_SYNTAX=" + dockerfileFrontend + " --build-arg BUILDKIT_CACHE_MOUNT_NS=paas/" + testServiceID +
			" -f /tmp/paas-build-abc123/services/api/Dockerfile /tmp/paas-build-abc123 2>&1",
		"rm -rf '/tmp/paas-docker-abc'",
		"rm -rf '/tmp/paas-build-abc123'",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	if strings.Contains(all, "git ") || strings.Contains(all, "credential") {
		t.Errorf("a git command or credential reached the server:\n%s", all)
	}
	if len(h.inputs) != 1 || h.inputs[0] != "TAR" {
		t.Errorf("stdin = %q", h.inputs)
	}
}

func TestRemotePullRemovesItsCredentialsAfterCancel(t *testing.T) {
	const cfg = "/tmp/paas-docker-abc"
	h := dockerConfigHost(cfg, "")
	h.stream = func(ctx context.Context, cmd string) error {
		if strings.Contains(cmd, "docker pull") {
			return blockUntilDone(ctx, cmd)
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	auth := &rollout.RegistryAuth{Server: "ghcr.io", Username: "u", Password: "p"}
	go func() { done <- newTestRemote(h).pull(ctx, "ghcr.io/o/r:1", auth, func(string) {}) }()
	require.Eventually(t, func() bool { _, ok := h.find("docker pull"); return ok }, time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)

	rm, ok := h.find("rm -rf '" + cfg + "'")
	require.True(t, ok)
	assert.False(t, rm.ctxEnded)
}

// A pull cut off by a lost connection (an agent reconnecting, D-106) runs
// once more; a pull that fails otherwise doesn't.
func TestPullRetriesOnceWhenTheConnectionDrops(t *testing.T) {
	pulls := 0
	h := &fakeHost{stream: func(context.Context, string) error {
		pulls++
		if pulls == 1 {
			return &sshpool.ConnectionLostError{Err: errors.New("EOF")}
		}
		return nil
	}}
	if err := newTestRemote(h).pull(context.Background(), "nginx:1.27", nil, func(string) {}); err != nil || pulls != 2 {
		t.Fatalf("pull after a drop: err=%v pulls=%d", err, pulls)
	}
	pulls = 0
	h.stream = func(context.Context, string) error { pulls++; return errors.New("manifest unknown") }
	if err := newTestRemote(h).pull(context.Background(), "nginx:nope", nil, func(string) {}); err == nil || pulls != 1 {
		t.Fatalf("a failed pull must not repeat: err=%v pulls=%d", err, pulls)
	}
}

// The check of the builder fails on the server (no buildx, a network that
// isn't Toft's: ensure.sh's exits): nothing is built and no compose up
// runs there, and the deploy fails with the check's words.
func TestRemoteRunsNothingWhenTheBuilderIsRefused(t *testing.T) {
	h := &fakeHost{stack: stackBuilds, docker: fakedocker.New(t)}
	h.exec = func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "TOFT_BUILDER=") {
			return "", errors.New("Docker's buildx plugin is missing on this server (exit status 20)")
		}
		return "", nil
	}
	const want = "the builder toft-build: Docker's buildx plugin is missing on this server"
	o := newTestRemote(h)
	err := o.dockerBuild(context.Background(), testImageTag, nil, nil, "", "/tmp/paas-build-abc", func(string) {})
	require.ErrorContains(t, err, want)
	err = o.RunCompose(context.Background(), "dep-1", slotSvcID, "web", "services: {web: {build: .}}\n",
		nil, nil, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, rollout.Hooks{Log: func(string) {}})
	require.ErrorContains(t, err, want)

	checks := 0
	for _, c := range h.recorded() {
		if strings.Contains(c.cmd, "TOFT_BUILDER=") {
			checks++
		}
		assert.False(t, c.kind == "stream" && (strings.Contains(c.cmd, " build ") || strings.Contains(c.cmd, " up ")), "ran after the refusal: %s", c.cmd)
	}
	assert.Equal(t, 2, checks, "the check ran for the build and for the stack")
}

// A compose up for a server whose agent is older than the panel is refused
// with that reason before anything reaches the server.
func TestRemoteRunsNoComposeForAnOutdatedAgent(t *testing.T) {
	h := &fakeHost{stack: stackBuilds, docker: fakedocker.New(t)}
	o := newTestRemote(h)
	outdated := &server.AgentOutdatedError{ServerID: "srv-1", Name: "fsn1", Version: "v0.23.1"}
	o.agentNow = func() agentAbilities { return agentAbilities{rollouts: true, outdated: outdated} }
	handed := false
	hooks := rollout.Hooks{Log: func(string) {}, HandOff: func() error { handed = true; return nil }}

	err := o.RunCompose(context.Background(), "dep-1", slotSvcID, "web", "services: {web: {build: .}}\n",
		nil, nil, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, hooks)
	require.ErrorIs(t, err, outdated)
	err = o.RunComposeFromRepo(context.Background(), "dep-1", slotSvcID, "web", t.TempDir(), "docker-compose.yml",
		nil, nil, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, hooks)
	require.ErrorIs(t, err, outdated)
	assert.ErrorContains(t, err, "/servers/srv-1?tab=settings#connection")
	assert.Empty(t, h.recorded(), "nothing reached the server")
	assert.False(t, handed)

	// An agent that connects older than the panel while the release is
	// uploaded is refused where the up would be handed to it.
	h = &fakeHost{stack: stackBuilds, docker: fakedocker.New(t), exec: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "mktemp -d") {
			return rollout.ComposeDir(slotSvcID) + "/r-abc\n", nil
		}
		return "", nil
	}}
	o = newTestRemote(h)
	asked := 0
	o.agentNow = func() agentAbilities {
		if asked++; asked == 1 {
			return agentAbilities{}
		}
		return agentAbilities{rollouts: true, outdated: outdated}
	}
	err = o.RunCompose(context.Background(), "dep-1", slotSvcID, "web", "services: {web: {build: .}}\n",
		nil, nil, deployment.ComposeNetworks{Home: "paas-network"}, nil, nil, hooks)
	require.ErrorIs(t, err, outdated)
	assert.False(t, handed)
	for _, c := range h.recorded() {
		assert.NotContains(t, c.cmd, "docker compose", "no compose command ran")
	}
}

// A build cut off by a lost connection is ended on the server, by the mark
// its commands carried, before it runs again: a deploy never has two builds
// running. When that can't be made sure of, it doesn't run again.
func TestALostBuildIsEndedBeforeItRunsAgain(t *testing.T) {
	for name, ended := range map[string]bool{"ended": true, "not ended": false} {
		t.Run(name, func(t *testing.T) {
			// What ends the commands of each builder check and each build.
			var checks, builds []string
			h := &fakeHost{}
			h.exec = func(ctx context.Context, cmd string) (string, error) {
				switch {
				case strings.Contains(cmd, "m=TOFT_EXEC=") && !ended:
					return "", errors.New("exit status 1")
				case strings.Contains(cmd, "TOFT_BUILDER="):
					checks = append(checks, sshclient.Reaper(ctx))
				}
				return "", nil
			}
			h.stream = func(ctx context.Context, cmd string) error {
				builds = append(builds, sshclient.Reaper(ctx))
				if len(builds) == 1 {
					return &sshpool.ConnectionLostError{Err: errors.New("EOF")}
				}
				return nil
			}
			err := newTestRemote(h).dockerBuild(context.Background(), testImageTag, nil, nil, "", "/tmp/paas-build-abc", func(string) {})

			var order []string
			for _, c := range h.recorded() {
				switch {
				case c.kind == "stream":
					order = append(order, "build")
				case strings.Contains(c.cmd, "m=TOFT_EXEC="):
					order = append(order, "end "+c.cmd)
				}
			}
			require.NotEmpty(t, builds)
			require.NotEqual(t, "true", builds[0], "the first run carries a mark")
			assert.Equal(t, builds[0], checks[0], "the check of the builder and the build carry one mark")
			if !ended {
				require.ErrorIs(t, err, sshpool.ErrConnectionLost)
				assert.ErrorContains(t, err, "not run again")
				assert.Equal(t, []string{"build", "end " + builds[0]}, order)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{"build", "end " + builds[0], "build"}, order)
			assert.NotEqual(t, builds[0], builds[1], "the second run is not found by the first's mark")
		})
	}
}

// A remote rollout pulls on the server's docker CLI (tunnelHost), so the
// credentials stay off its command line and a dropped connection retries
// the pull.
func TestRemoteRolloutPullsOnTheServer(t *testing.T) {
	h := &fakeHost{docker: fakedocker.New(t), stream: func(_ context.Context, cmd string) error {
		if strings.Contains(cmd, " docker pull ") {
			return errors.New("manifest unknown")
		}
		return nil
	}}
	res := newTestRemote(h).Rollout(context.Background(), rollout.Spec{Slot: rollout.Slot{ServiceID: slotSvcID, Image: "ghcr.io/o/r:1"}, Pull: true},
		deployment.Routing{}, rollout.Hooks{})
	assert.Equal(t, rollout.StepPull, res.Step)
	_, ok := h.find("docker pull 'ghcr.io/o/r:1'")
	assert.True(t, ok)
}
