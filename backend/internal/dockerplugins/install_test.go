package dockerplugins

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// server is a folder that stands in for a server: a home, and a curl, a
// docker and a uname before the real ones on PATH. curl copies a release's
// file from releases and records the address; docker runs a plugin as the
// CLI finds it, in before (a directory it reads first, as one named in a
// config.json) and then in the home's cli-plugins.
type server struct {
	t                      *testing.T
	home, releases, before string
	arch                   string
	pin                    Pin
	// path replaces the PATH after the stand-ins ("": this machine's).
	path string
}

const (
	fakeCurl = `#!/bin/sh
while [ $# -gt 1 ]; do
	[ "$1" != -o ] || out=$2
	shift
done
echo "$1" >>"$FAKE_RELEASES/asked"
[ -f "$FAKE_RELEASES/${1##*/}" ] || { echo "curl: (6) Could not resolve host: github.com" >&2; exit 6; }
cp "$FAKE_RELEASES/${1##*/}" "$out"
`
	fakeDocker = `#!/bin/sh
for d in "$FAKE_BEFORE" "${DOCKER_CONFIG:-$HOME/.docker}/cli-plugins"; do
	[ ! -x "$d/docker-$1" ] || exec "$d/docker-$1" "$@"
done
echo "docker: unknown command: docker $1" >&2
exit 1
`
	fakeUname = "#!/bin/sh\necho \"$FAKE_ARCH\"\n"
)

// A release's file answers as the plugin does; arch makes each
// architecture's a file of its own.
func composeFile(version, arch string) string {
	return "#!/bin/sh\n# " + arch + "\necho " + version + "\n"
}

func buildxFile(version, arch string) string {
	return "#!/bin/sh\n# " + arch + "\necho github.com/docker/buildx v" + version + " abc1234\n"
}

func sumOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func newServer(t *testing.T, arch string) *server {
	t.Helper()
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum here")
	}
	root := t.TempDir()
	s := &server{t: t, home: filepath.Join(root, "home"), releases: filepath.Join(root, "releases"), before: filepath.Join(root, "before"), arch: arch}
	for _, d := range []string{s.home, s.releases, s.before, filepath.Join(root, "bin")} {
		require.NoError(t, os.Mkdir(d, 0o755))
	}
	for name, text := range map[string]string{"curl": fakeCurl, "docker": fakeDocker, "uname": fakeUname} {
		require.NoError(t, os.WriteFile(filepath.Join(root, "bin", name), []byte(text), 0o755))
	}
	for name, text := range map[string]string{
		"docker-compose-linux-x86_64":  composeFile("5.8.1", "amd64"),
		"docker-compose-linux-aarch64": composeFile("5.8.1", "arm64"),
		"buildx-v0.39.1.linux-amd64":   buildxFile("0.39.1", "amd64"),
		"buildx-v0.39.1.linux-arm64":   buildxFile("0.39.1", "arm64"),
	} {
		require.NoError(t, os.WriteFile(filepath.Join(s.releases, name), []byte(text), 0o644))
	}
	pin, err := parse(pinText(
		"compose_version=5.8.1",
		"compose_sum_amd64="+sumOf(composeFile("5.8.1", "amd64")),
		"compose_sum_arm64="+sumOf(composeFile("5.8.1", "arm64")),
		"buildx_version=0.39.1",
		"buildx_sum_amd64="+sumOf(buildxFile("0.39.1", "amd64")),
		"buildx_sum_arm64="+sumOf(buildxFile("0.39.1", "arm64")),
	))
	require.NoError(t, err)
	s.pin = pin
	return s
}

// run runs the pin's script as the provisioner and a deploy do, and
// returns what it printed, what it said on stderr and whether it failed.
func (s *server) run(args ...string) (stdout, stderr string, err error) {
	cmd := s.command(args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err = cmd.Run()
	return out.String(), errs.String(), err
}

func (s *server) command(args ...string) *exec.Cmd {
	cmd := exec.Command("sh", append([]string{"-c", s.pin.Install(), "sh"}, args...)...)
	cmd.Env = []string{
		"PATH=" + filepath.Join(filepath.Dir(s.home), "bin") + string(os.PathListSeparator) + cmp.Or(s.path, os.Getenv("PATH")),
		"HOME=" + s.home, "FAKE_RELEASES=" + s.releases, "FAKE_BEFORE=" + s.before, "FAKE_ARCH=" + s.arch,
		// One a login's profile exports: the script asks docker with
		// root's own directory, as Toft's commands do, whatever it says.
		"DOCKER_CONFIG=" + s.releases,
	}
	return cmd
}

func (s *server) plugin(name string) string {
	return filepath.Join(s.home, ".docker", "cli-plugins", name)
}

// asked is the addresses curl was given.
func (s *server) asked() []string {
	b, err := os.ReadFile(filepath.Join(s.releases, "asked"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(s.t, err)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (s *server) read(path string) string {
	b, err := os.ReadFile(path)
	require.NoError(s.t, err)
	return string(b)
}

// leftovers is what is in the plugin directory besides the two plugins.
func (s *server) leftovers() []string {
	entries, err := os.ReadDir(filepath.Dir(s.plugin("x")))
	require.NoError(s.t, err)
	var names []string
	for _, e := range entries {
		if e.Name() != "docker-compose" && e.Name() != "docker-buildx" {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestInstallOnACleanServer(t *testing.T) {
	for arch, assets := range map[string][2]string{
		"x86_64":  {"docker-compose-linux-x86_64", "buildx-v0.39.1.linux-amd64"},
		"aarch64": {"docker-compose-linux-aarch64", "buildx-v0.39.1.linux-arm64"},
	} {
		t.Run(arch, func(t *testing.T) {
			s := newServer(t, arch)
			_, _, err := s.run("check")
			require.Error(t, err, "nothing is there yet")
			assert.Empty(t, s.asked(), "a check downloads nothing")
			assert.NoFileExists(t, s.plugin("docker-compose"))

			out, stderr, err := s.run()
			require.NoError(t, err, stderr)
			assert.Contains(t, out, "Installing Docker Compose 5.8.1 in "+filepath.Dir(s.plugin("x")))
			assert.Contains(t, out, "Installing Docker buildx 0.39.1 in ")
			assert.Equal(t, []string{
				"https://github.com/docker/compose/releases/download/v5.8.1/" + assets[0],
				"https://github.com/docker/buildx/releases/download/v0.39.1/" + assets[1],
			}, s.asked())
			assert.Equal(t, s.read(filepath.Join(s.releases, assets[0])), s.read(s.plugin("docker-compose")))
			assert.Equal(t, s.read(filepath.Join(s.releases, assets[1])), s.read(s.plugin("docker-buildx")))
			assert.Empty(t, s.leftovers())

			// A server that has both: nothing is downloaded and nothing said.
			out, stderr, err = s.run()
			require.NoError(t, err, stderr)
			assert.Empty(t, out)
			assert.Len(t, s.asked(), 2)
			out, _, err = s.run("check")
			require.NoError(t, err)
			assert.Equal(t, "pinned\n", out)
		})
	}
}

// A file that was there, an operator's own or an earlier pin's, is
// replaced, and the log says so.
func TestInstallReplacesAnotherVersion(t *testing.T) {
	s := newServer(t, "x86_64")
	require.NoError(t, os.MkdirAll(filepath.Dir(s.plugin("x")), 0o755))
	require.NoError(t, os.WriteFile(s.plugin("docker-compose"), []byte(composeFile("2.39.1", "amd64")), 0o755))

	out, stderr, err := s.run()
	require.NoError(t, err, stderr)
	assert.Contains(t, out, "Replacing "+s.plugin("docker-compose")+" with Docker Compose 5.8.1: Toft manages this file.")
	assert.Equal(t, composeFile("5.8.1", "amd64"), s.read(s.plugin("docker-compose")))
}

// A download whose sha256 isn't the pin's installs nothing: the file that
// was there stays, and the deploy is refused with the reason.
func TestInstallRefusesADownloadThatIsNotThePin(t *testing.T) {
	s := newServer(t, "x86_64")
	require.NoError(t, os.MkdirAll(filepath.Dir(s.plugin("x")), 0o755))
	old := composeFile("2.39.1", "amd64")
	require.NoError(t, os.WriteFile(s.plugin("docker-compose"), []byte(old), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(s.releases, "docker-compose-linux-x86_64"), []byte(composeFile("5.8.1", "someone else's")), 0o644))

	_, stderr, err := s.run()
	require.Error(t, err)
	assert.Contains(t, stderr, "isn't the Docker Compose 5.8.1 Toft pins: its sha256 differs. Nothing was installed.")
	assert.Equal(t, old, s.read(s.plugin("docker-compose")))
	assert.NoFileExists(t, s.plugin("docker-buildx"), "nothing after the refusal")
	assert.Empty(t, s.leftovers(), "the download is removed")
}

func TestInstallSaysWhenTheServerCannotDownload(t *testing.T) {
	s := newServer(t, "aarch64")
	require.NoError(t, os.Remove(filepath.Join(s.releases, "docker-compose-linux-aarch64")))

	_, stderr, err := s.run()
	require.Error(t, err)
	assert.Contains(t, stderr, "Couldn't download Docker Compose 5.8.1 to this server from https://github.com/docker/compose/releases/download/v5.8.1/docker-compose-linux-aarch64: curl: (6) Could not resolve host: github.com.")
	assert.Contains(t, stderr, "try again when it does")
	assert.NoFileExists(t, s.plugin("docker-compose"))
	assert.Empty(t, s.leftovers())
}

// A deploy that is cancelled ends the script, and what it started, with a
// signal in the middle of a download: the part that arrived is removed.
func TestInstallLeavesNothingWhenItIsEndedDuringADownload(t *testing.T) {
	s := newServer(t, "x86_64")
	slow := "#!/bin/sh\nwhile [ $# -gt 1 ]; do [ \"$1\" != -o ] || out=$2; shift; done\necho part > \"$out\"\nexec sleep 60\n"
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(s.home), "bin", "curl"), []byte(slow), 0o755))

	cmd := s.command()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	require.Eventually(t, func() bool {
		entries, _ := os.ReadDir(filepath.Dir(s.plugin("x")))
		return len(entries) == 1
	}, 10*time.Second, 20*time.Millisecond, "the download starts")
	// The script and its curl, as sshclient's reaper ends them.
	require.NoError(t, syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM))
	require.Error(t, cmd.Wait())
	assert.Empty(t, s.leftovers())
	assert.NoFileExists(t, s.plugin("docker-compose"))
}

// A server without curl (one that came with Docker, so nothing fetched
// get.docker.com) is told that, not that github.com is out of reach.
func TestInstallSaysWhenTheServerHasNoCurl(t *testing.T) {
	s := newServer(t, "x86_64")
	require.NoError(t, os.Remove(filepath.Join(filepath.Dir(s.home), "bin", "curl")))
	s.path = t.TempDir()
	for _, tool := range []string{"sh", "sha256sum", "mktemp", "mkdir", "chmod", "mv", "rm", "cut"} {
		at, err := exec.LookPath(tool)
		require.NoError(t, err)
		require.NoError(t, os.Symlink(at, filepath.Join(s.path, tool)))
	}

	out, stderr, err := s.run()
	require.Error(t, err)
	assert.Equal(t, "curl isn't installed on this server, and Toft downloads Docker Compose 5.8.1 with it. Install curl, then try again.\n", stderr)
	assert.Empty(t, out)
	assert.NoDirExists(t, filepath.Dir(s.plugin("x")), "nothing was made")
}

func TestInstallRefusesAnotherArchitecture(t *testing.T) {
	s := newServer(t, "riscv64")
	_, stderr, err := s.run()
	require.Error(t, err)
	assert.Contains(t, stderr, "this server's architecture (riscv64)")
	assert.Empty(t, s.asked())
}

// Both files are the pin's and docker still runs another Compose, one it
// finds before root's directory: that is refused, not deployed with.
func TestInstallRefusesWhenDockerRunsAnotherPlugin(t *testing.T) {
	s := newServer(t, "x86_64")
	_, stderr, err := s.run()
	require.NoError(t, err, stderr)
	require.NoError(t, os.WriteFile(filepath.Join(s.before, "docker-compose"), []byte(composeFile("2.39.1", "amd64")), 0o755))

	for _, args := range [][]string{nil, {"check"}} {
		out, stderr, err := s.run(args...)
		require.Error(t, err)
		assert.Contains(t, stderr, `docker compose on this server answers "2.39.1", not the 5.8.1 Toft installed in `)
		assert.Empty(t, out)
	}
}
