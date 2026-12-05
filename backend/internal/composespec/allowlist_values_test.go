package composespec

import (
	"context"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// valueFindings loads a stack of one service web (plus db) and returns the
// value findings by field.
func valueFindings(t *testing.T, web, more string, isolated bool) map[string]string {
	t.Helper()
	src := inlineSource("services:\n  web:\n    image: alpine\n" + web + "  db:\n    image: alpine\n" + more)
	p, vs, err := Load(context.Background(), src)
	require.NoError(t, err)
	require.Empty(t, vs)
	got := map[string]string{}
	for _, v := range unreviewedValues(p, isolated) {
		got[v.Field] = v.Value
	}
	return got
}

func TestUnreviewedValues(t *testing.T) {
	for name, tc := range map[string]struct {
		web, more string
		isolated  bool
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
		"network_mode bridge":  {web: "    network_mode: bridge\n", want: map[string]string{}},
		"network_mode none":    {web: "    network_mode: none\n", isolated: true, want: map[string]string{}},
		"network_mode service": {web: "    network_mode: service:db\n", isolated: true, want: map[string]string{}},
		"network_mode default": {web: "    network_mode: default\n", want: map[string]string{}},
		"network_mode spelled otherwise": {
			web:  "    network_mode: None\n",
			more: "    network_mode: \" service:web\"\n",
			want: map[string]string{"services.web.network_mode": "None", "services.db.network_mode": " service:web"},
		},
		"namespaces spelled otherwise": {web: "    ipc: Private\n",
			want: map[string]string{"services.web.ipc": "Private"}},
		"network_mode a network's name": {web: "    network_mode: someones_net\n",
			want: map[string]string{"services.web.network_mode": "someones_net"}},
		"network driver bridge": {more: "networks:\n  a:\n    driver: bridge\n  b: {}\n", want: map[string]string{}},
		"network driver Bridge": {more: "networks:\n  a:\n    driver: Bridge\n",
			want: map[string]string{"networks.a.driver": "Bridge"}},
		"network driver overlay": {more: "networks:\n  a:\n    driver: overlay\n",
			want: map[string]string{"networks.a.driver": "overlay"}},
		"build caches accepted": {
			web: "    build:\n      context: .\n      cache_from: [\"type=registry,ref=r.example/app:cache\", r.example/app:latest, \"r.example/a,r.example/b\"]\n" +
				"      cache_to: [type=inline]\n",
			want: map[string]string{},
		},
		"build caches outside the set": {
			web: "    build:\n      context: .\n      cache_from: [\"ref=r.example/app\", \"type=registry,type=s3\", \"\\\"type=s3\\\"\"]\n" +
				"      cache_to: [\"type=s3,bucket=b\", \"type=gha\", \"type=inline\\n,type=gha\"]\n",
			want: map[string]string{
				"services.web.build.cache_from[0]": "ref=r.example/app",
				"services.web.build.cache_from[1]": "type=registry,type=s3",
				"services.web.build.cache_from[2]": "\"type=s3\"",
				"services.web.build.cache_to[0]":   "type=s3,bucket=b",
				"services.web.build.cache_to[1]":   "type=gha",
				"services.web.build.cache_to[2]":   "type=inline\n,type=gha",
			},
		},
		"restart, pull_policy and conditions accepted": {
			web:  "    restart: on-failure:5\n    pull_policy: every_2h30m\n    depends_on:\n      db:\n        condition: service_healthy\n",
			more: "    restart: \"no\"\n    pull_policy: if_not_present\n",
			want: map[string]string{},
		},
		"restart and pull_policy outside the set": {
			web:  "    restart: sometimes\n    pull_policy: always\n",
			more: "    restart: on-failure:-1\n",
			want: map[string]string{"services.web.restart": "sometimes", "services.db.restart": "on-failure:-1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, valueFindings(t, tc.web, tc.more, tc.isolated))
		})
	}
}

// A value unreviewedValues leaves to a named rule is one Check refuses.
func TestValuesLeftToRulesAreRefused(t *testing.T) {
	for _, web := range []string{
		"    pid: host\n", "    ipc: container:x\n", "    uts: HOST\n", "    userns_mode: host\n", "    cgroup: host\n",
		"    network_mode: host\n", "    network_mode: container:x\n", "    network_mode: cafe12\n",
		"    network_mode: toft-build\n", "networks:\n  a:\n    driver: macvlan\n", "networks:\n  a:\n    driver: Host\n",
		"    build:\n      context: .\n      cache_to: [\"type=local,dest=/tmp/c\"]\n",
	} {
		t.Run(web, func(t *testing.T) {
			src := inlineSource("services:\n  web:\n    image: alpine\n" + web)
			p, vs, err := Load(context.Background(), src)
			require.NoError(t, err)
			require.Empty(t, vs)
			assert.Empty(t, unreviewedValues(p, false))
			assert.NotEmpty(t, Check(p, src.Root))
		})
	}
}

// compose-go's schema refuses these today; the check holds if a later one
// widens it.
func TestPullPolicyAndConditionPastTheSchema(t *testing.T) {
	assert.False(t, reviewedPullPolicy("hourly"))
	p := &types.Project{Services: types.Services{"web": {Name: "web", PullPolicy: "hourly", DependsOn: types.DependsOnConfig{
		"db": {Condition: "service_whenever"}}}, "db": {Name: "db"}}}
	var fields []string
	for _, v := range unreviewedValues(p, false) {
		fields = append(fields, v.Field+"="+v.Value)
	}
	assert.Equal(t, []string{"services.web.pull_policy=hourly", "services.web.depends_on.db.condition=service_whenever"}, fields)
}

// Under isolated networking, a value CheckAppNetworks refuses is its own.
func TestIsolatedValuesLeftToAppNetworks(t *testing.T) {
	for _, content := range []string{
		"services:\n  web:\n    image: alpine\n    network_mode: bridge\n",
		"services:\n  web:\n    image: alpine\n    network_mode: someones_net\n",
		"services:\n  web:\n    image: alpine\nnetworks:\n  a:\n    driver: overlay\n",
	} {
		t.Run(content, func(t *testing.T) {
			p, vs, err := Load(context.Background(), inlineSource(content))
			require.NoError(t, err)
			require.Empty(t, vs)
			assert.Empty(t, unreviewedValues(p, true))
			assert.NotEmpty(t, CheckAppNetworks(p, nil))
		})
	}
}
