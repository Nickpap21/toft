package composespec

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// valueFindings loads a stack of one service web (plus db) and returns the
// value findings by field.
func valueFindings(t *testing.T, web string, more string) map[string]string {
	t.Helper()
	src := inlineSource("services:\n  web:\n    image: alpine\n" + web + "  db:\n    image: alpine\n" + more)
	p, vs, err := Load(context.Background(), src)
	require.NoError(t, err)
	require.Empty(t, vs)
	got := map[string]string{}
	for _, v := range unreviewedValues(p) {
		got[v.Field] = v.Value
	}
	return got
}

func TestUnreviewedValues(t *testing.T) {
	for name, tc := range map[string]struct {
		web, more string
		want      map[string]string
	}{
		"namespaces accepted": {
			web:  "    pid: service:db\n    ipc: shareable\n    uts: private\n    cgroup: private\n",
			want: map[string]string{},
		},
		"namespaces outside the set": {
			web: "    pid: weird\n    ipc: none\n    uts: shareable\n    userns_mode: service:nope\n",
			want: map[string]string{"services.web.pid": "weird", "services.web.ipc": "none",
				"services.web.uts": "shareable", "services.web.userns_mode": "service:nope"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, valueFindings(t, tc.web, tc.more))
		})
	}
}

// A value unreviewedValues leaves to a named rule is one Check refuses.
func TestValuesLeftToRulesAreRefused(t *testing.T) {
	for _, web := range []string{
		"    pid: host\n", "    ipc: container:x\n", "    uts: HOST\n", "    userns_mode: host\n", "    cgroup: host\n",
	} {
		t.Run(web, func(t *testing.T) {
			src := inlineSource("services:\n  web:\n    image: alpine\n" + web)
			p, vs, err := Load(context.Background(), src)
			require.NoError(t, err)
			require.Empty(t, vs)
			assert.Empty(t, unreviewedValues(p))
			assert.NotEmpty(t, Check(p, src.Root))
		})
	}
}
