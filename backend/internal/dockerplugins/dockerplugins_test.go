package dockerplugins

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const a64 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func pinText(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

var good = []string{
	"# a comment", "",
	"compose_version=5.8.1", "compose_sum_amd64=" + a64, "compose_sum_arm64=" + a64,
	"buildx_version=0.39.1", "buildx_sum_amd64=" + a64, "buildx_sum_arm64=" + a64,
}

// The file the image and CI are built from is one this package reads, and
// the script starts with its six values and nothing else of it.
func TestPinnedReadsTheFile(t *testing.T) {
	pin, err := Pinned()
	require.NoError(t, err)
	assert.Regexp(t, version, pin.Compose)
	assert.Regexp(t, version, pin.Buildx)

	script := pin.Install()
	assert.True(t, strings.HasPrefix(script, "compose_version="+pin.Compose+"\n"))
	assert.Equal(t, len(names), strings.Count(strings.TrimSuffix(script, installSh), "\n"))
	assert.True(t, strings.HasSuffix(script, installSh))
}

func TestParse(t *testing.T) {
	pin, err := parse(pinText(good...))
	require.NoError(t, err)
	assert.Equal(t, "5.8.1", pin.Compose)
	assert.Equal(t, "0.39.1", pin.Buildx)

	// A value that isn't a version or a sum never reaches the script.
	for name, lines := range map[string][]string{
		"a version with a command":  replace(good, "compose_version=5.8.1", "compose_version=5.8.1; rm -rf /"),
		"a version with a v":        replace(good, "buildx_version=0.39.1", "buildx_version=v0.39.1"),
		"a short sum":               replace(good, "buildx_sum_arm64="+a64, "buildx_sum_arm64=abc"),
		"a sum with a substitution": replace(good, "compose_sum_amd64="+a64, "compose_sum_amd64=$(id)"),
		"a missing name":            good[:len(good)-1],
		"a name twice":              append(append([]string{}, good...), "compose_version=5.8.2"),
		"a name of its own":         append(append([]string{}, good...), "PATH=/tmp"),
		"a line that isn't a pair":  append(append([]string{}, good...), "curl example.com | sh"),
	} {
		_, err := parse(pinText(lines...))
		assert.Error(t, err, name)
	}
}

func replace(lines []string, old, with string) []string {
	out := append([]string{}, lines...)
	for i, l := range out {
		if l == old {
			out[i] = with
		}
	}
	return out
}
