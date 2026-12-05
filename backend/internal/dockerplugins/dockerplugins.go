// Package dockerplugins is the Docker Compose and buildx Toft runs: the
// one file that names their versions and sums (docker-plugins.pin, which
// the panel's image and CI are built from too), and the script that puts
// those releases on a server.
package dockerplugins

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
)

var (
	//go:embed docker-plugins.pin
	pinFile string
	//go:embed install.sh
	installSh string
)

// Pin is the pinned releases.
type Pin struct {
	// Compose is Docker Compose's version, as `docker compose version
	// --short` prints it; Buildx is buildx's, without the v.
	Compose, Buildx string
	// vars is the pin as shell assignments, each value checked.
	vars string
}

// The pin's names, and what each one's value looks like. No other
// character reaches the script.
var (
	version = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	sum     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	names   = []struct {
		name string
		form *regexp.Regexp
	}{
		{"compose_version", version},
		{"compose_sum_amd64", sum},
		{"compose_sum_arm64", sum},
		{"buildx_version", version},
		{"buildx_sum_amd64", sum},
		{"buildx_sum_arm64", sum},
	}
)

// Pinned reads the pin this binary was built with.
func Pinned() (Pin, error) { return parse(pinFile) }

func parse(file string) (Pin, error) {
	got := map[string]string{}
	for line := range strings.Lines(file) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		if _, twice := got[name]; twice {
			return Pin{}, fmt.Errorf("docker-plugins.pin: %s is there twice", name)
		}
		got[name] = value
	}
	var vars strings.Builder
	for _, n := range names {
		value, ok := got[n.name]
		if !ok || !n.form.MatchString(value) {
			return Pin{}, fmt.Errorf("docker-plugins.pin: %s is missing or not what one looks like", n.name)
		}
		vars.WriteString(n.name + "=" + value + "\n")
	}
	if len(got) != len(names) {
		return Pin{}, fmt.Errorf("docker-plugins.pin: a name in it is not one of the %d it has", len(names))
	}
	return Pin{Compose: got["compose_version"], Buildx: got["buildx_version"], vars: vars.String()}, nil
}

// Install is the sh script that puts the pinned Compose and buildx on the
// server it runs on, as root (install.sh). It reads nothing of a request.
func (p Pin) Install() string { return p.vars + installSh }
