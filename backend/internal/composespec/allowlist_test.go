package composespec

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/schema"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schemaPaths returns every key path compose-go's JSON schema describes (the
// file as an author writes it: the raw walk's shape), below a path only
// where descend says so.
func schemaPaths(t *testing.T, descend func(string) bool) map[string]bool {
	t.Helper()
	var root map[string]any
	require.NoError(t, json.Unmarshal([]byte(schema.Schema), &root))
	defs, _ := root["$defs"].(map[string]any)
	out := map[string]bool{}
	var walk func(node map[string]any, pattern string, stack []string)
	key := func(sub any, pattern string, stack []string) {
		out[pattern] = true
		if m, ok := sub.(map[string]any); ok && descend(pattern) {
			walk(m, pattern, stack)
		}
	}
	walk = func(node map[string]any, pattern string, stack []string) {
		if ref, ok := node["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/$defs/")
			for _, s := range stack {
				if s == name {
					return
				}
			}
			def, ok := defs[name].(map[string]any)
			require.True(t, ok, "schema $ref %s", ref)
			walk(def, pattern, append(stack, name))
		}
		for _, combo := range []string{"oneOf", "anyOf", "allOf"} {
			branches, _ := node[combo].([]any)
			for _, b := range branches {
				if m, ok := b.(map[string]any); ok {
					walk(m, pattern, stack)
				}
			}
		}
		props, _ := node["properties"].(map[string]any)
		for k, sub := range props {
			if !strings.HasPrefix(k, "x-") {
				key(sub, join(pattern, k), stack)
			}
		}
		pp, _ := node["patternProperties"].(map[string]any)
		for re, sub := range pp {
			if re != "^x-" {
				key(sub, join(pattern, "*"), stack)
			}
		}
		if ap, ok := node["additionalProperties"].(map[string]any); ok {
			key(ap, join(pattern, "*"), stack)
		}
		if items, ok := node["items"].(map[string]any); ok {
			walk(items, join(pattern, "[]"), stack)
		}
	}
	walk(root, "", nil)
	return out
}

// modelPaths returns every key path of compose-go's model (types.Project
// down, by YAML names: the loaded walk's shape), below a path only where
// descend says so.
func modelPaths(descend func(string) bool) map[string]bool {
	out := map[string]bool{}
	var walk func(t reflect.Type, pattern string, stack []reflect.Type)
	key := func(t reflect.Type, pattern string, stack []reflect.Type) {
		out[pattern] = true
		if descend(pattern) {
			walk(t, pattern, stack)
		}
	}
	walk = func(t reflect.Type, pattern string, stack []reflect.Type) {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		for _, s := range stack {
			if s == t && t.Kind() == reflect.Struct {
				return
			}
		}
		switch t.Kind() {
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				if name := yamlName(t.Field(i)); name != "" {
					key(t.Field(i).Type, join(pattern, name), append(stack, t))
				}
			}
		case reflect.Map:
			key(t.Elem(), join(pattern, "*"), stack)
		case reflect.Slice, reflect.Array:
			if t.Elem().Kind() != reflect.Uint8 {
				walk(t.Elem(), join(pattern, "[]"), stack)
			}
		}
	}
	walk(reflect.TypeOf(types.Project{}), "", nil)
	return out
}

func sortedPaths(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// underOpen descends only below open rows: nothing below another class has
// a row.
func underOpen(p string) bool { return keyTable[p] == classOpen }

func TestKeyTableCoversSchema(t *testing.T) {
	for _, p := range sortedPaths(schemaPaths(t, underOpen)) {
		_, ok := keyTable[p]
		assert.True(t, ok, "compose-go's schema has %s and the key table has no row for it", p)
	}
}

func TestKeyTableCoversModel(t *testing.T) {
	for _, p := range sortedPaths(modelPaths(underOpen)) {
		_, ok := keyTable[p]
		assert.True(t, ok, "compose-go's model has %s and the key table has no row for it", p)
	}
}

func TestKeyTableHasNoStaleRow(t *testing.T) {
	known := schemaPaths(t, underOpen)
	for p := range modelPaths(underOpen) {
		known[p] = true
	}
	for p := range keyTable {
		assert.True(t, known[p], "the key table's row %s is in neither compose-go's schema nor its model (or sits below a row that isn't open)", p)
	}
}

// writeRepo writes files under a new folder and returns it.
func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	}
	return root
}

func repoSrc(root string) Source {
	return Source{Root: root, File: "compose.yml", ProjectName: "paas-test-12345678", Env: map[string]string{"SECRET_ENV": "s", "CONF_ENV": "c"}}
}

// walked loads src and returns the rows each walk looked up.
func walked(t *testing.T, src Source) (raw, loaded map[string]bool) {
	t.Helper()
	p, vs, err := Load(context.Background(), src)
	require.NoError(t, err)
	require.Empty(t, vs)
	raw, loaded = map[string]bool{}, map[string]bool{}
	walkRaw(src, func(pattern, _, _ string, _ keyClass, _ func() any) { raw[pattern] = true })
	walkLoaded(p, func(pattern, _, _ string, _ keyClass, _ func() any) { loaded[pattern] = true })
	return raw, loaded
}

// everyKey sets every key compose-go's schema has below an open row, once.
var everyKey = map[string]string{
	"compose.yml": `
version: "3.9"
name: every
include:
  - path: inc.yml
models:
  llm:
    model: ai/smollm2
services:
  web:
    image: alpine
    build:
      context: .
      dockerfile: Dockerfile
      args: {A: b}
      ssh: [default]
      cache_from: [x]
      cache_to: [y]
      additional_contexts: {b: ./ctx}
      extra_hosts: {h: 1.2.3.4}
      isolation: default
      labels: {a: b}
      network: none
      no_cache: true
      no_cache_filter: [a]
      platforms: [linux/amd64]
      privileged: true
      provenance: true
      pull: true
      sbom: true
      secrets: [{source: s1, target: t, uid: "1", gid: "1", mode: 0400}]
      shm_size: 1g
      tags: [x]
      target: prod
      ulimits: {nofile: {soft: 1, hard: 2}}
      entitlements: [network.host]
    command: ["true"]
    entrypoint: [sh]
    environment: {A: b}
    depends_on:
      res: {condition: service_started, restart: true, required: true}
    healthcheck:
      test: [CMD, "true"]
      interval: 10s
      timeout: 1s
      retries: 3
      start_period: 1s
      start_interval: 1s
    init: true
    mem_limit: 64m
    restart: always
    ulimits: {nofile: {soft: 1, hard: 2}, nproc: 10}
    configs: [{source: c1, target: /c, uid: "1", gid: "1", mode: 0400}]
    secrets: [{source: s1, target: /s, uid: "1", gid: "1", mode: 0400}]
    volumes:
      - type: bind
        source: ./data
        target: /data
        read_only: true
        consistency: cached
        bind: {create_host_path: true, propagation: rprivate, selinux: z, recursive: enabled}
      - type: volume
        source: v1
        target: /v
        volume: {nocopy: true, subpath: sub, labels: {a: b}}
      - type: tmpfs
        target: /t
        tmpfs: {size: 1000, mode: 0755}
      - type: image
        source: alpine
        target: /i
        image: {subpath: etc}
    networks:
      n1:
        aliases: [w]
        priority: 1
        ipv4_address: 172.28.0.5
        ipv6_address: "fd00::5"
        link_local_ips: [169.254.0.5]
        mac_address: 02:42:ac:11:00:05
        driver_opts: {a: b}
        interface_name: eth9
        gw_priority: 1
    pull_policy: always
    pull_refresh_after: 1h
    working_dir: /app
    user: "1000"
    hostname: web
    labels: {a: b}
    annotations: {a: b}
    expose: ["80"]
    env_file: [{path: ./web.env, required: true, format: raw}]
    label_file: [./web.labels]
    platform: linux/amd64
    read_only: true
    cap_drop: [ALL]
    stop_signal: SIGTERM
    stop_grace_period: 10s
    tty: true
    stdin_open: true
    tmpfs: [/tmp]
    logging: {driver: json-file, options: {max-size: 1m}}
    security_opt: ["no-new-privileges:true"]
    sysctls: {net.core.somaxconn: 1024}
    pre_start: [{command: ["true"], image: alpine, per_replica: true, privileged: true, user: root, working_dir: /, environment: {A: b}}]
    post_start: [{command: ["true"], privileged: true, user: root, working_dir: /, environment: {A: b}}]
    pre_stop: [{command: ["true"], privileged: true, user: root, working_dir: /, environment: {A: b}}]
    privileged: true
    cap_add: [NET_ADMIN]
    group_add: [users]
    devices: [{source: /dev/null, target: /dev/null, permissions: rwm}]
    device_cgroup_rules: ["c 1:3 mr"]
    gpus: [{driver: nvidia, count: 1}]
    cgroup_parent: x
    runtime: runc
    isolation: default
    use_api_socket: true
    pid: host
    ipc: shareable
    uts: host
    userns_mode: host
    cgroup: private
    container_name: web1
    ports: ["8080:80"]
    models: [llm]
    dns: [1.1.1.1]
    dns_opt: [use-vc]
    dns_search: [x]
    extra_hosts: ["h:1.2.3.4"]
    domainname: x
    links: [res]
    external_links: ["x:y"]
    oom_score_adj: 100
    oom_kill_disable: true
    storage_opt: {size: 1G}
    blkio_config: {weight: 300}
    attach: false
    develop: {watch: [{path: ., action: sync, target: /app}]}
    credential_spec: {config: x}
  res:
    image: alpine
    cpus: 0.5
    cpu_shares: 512
    cpu_count: 1
    cpu_percent: 50
    cpu_period: 100000
    cpu_quota: 50000
    cpu_rt_period: 1000
    cpu_rt_runtime: 500
    cpuset: "0"
    mem_reservation: 32m
    memswap_limit: 128m
    mem_swappiness: 10
    pids_limit: 100
    shm_size: 64m
    mac_address: 02:42:ac:11:00:06
  dep:
    image: alpine
    deploy:
      mode: replicated
      replicas: 2
      endpoint_mode: vip
      labels: {a: b}
      placement: {constraints: ["a==b"]}
      update_config: {parallelism: 1}
      rollback_config: {parallelism: 1}
      restart_policy: {condition: on-failure, delay: 1s, max_attempts: 3, window: 10s}
      resources:
        limits: {cpus: "0.5", memory: 64m, pids: 100}
        reservations:
          cpus: "0.1"
          memory: 32m
          devices: [{capabilities: [gpu]}]
          generic_resources: [{discrete_resource_spec: {kind: gpu, value: 1}}]
  inl:
    build: {context: ., dockerfile_inline: "FROM alpine"}
  sc:
    image: alpine
    scale: 2
    profiles: [extra]
    healthcheck: {disable: true}
  nm:
    image: alpine
    network_mode: none
    volumes_from: [web]
  ext:
    extends: {file: base.yml, service: base}
  prov:
    provider: {type: model, options: {model: ai/smollm2}}
networks:
  n1:
    name: n1x
    driver: bridge
    driver_opts: {a: b}
    attachable: true
    enable_ipv4: true
    enable_ipv6: true
    internal: true
    labels: {a: b}
    ipam: {driver: default, config: [{subnet: 172.28.0.0/16}]}
  n2: {external: true, name: shared}
  n3: {external: {name: legacy}}
volumes:
  v1: {name: v1x, driver: local, driver_opts: {type: none}, labels: {a: b}}
  v2: {external: true}
secrets:
  s1: {file: ./s.txt, name: s1x, labels: {a: b}, driver: x, driver_opts: {a: b}, template_driver: golang}
  s2: {environment: SECRET_ENV}
  s3: {external: true}
  s4: {external: {name: legacy}}
configs:
  c1: {file: ./c.txt, name: c1x, labels: {a: b}, template_driver: golang}
  c2: {environment: CONF_ENV}
  c3: {content: hello}
  c4: {external: true}
  c5: {external: {name: legacy}}
`,
	"inc.yml":    "services:\n  inc:\n    image: alpine\n",
	"base.yml":   "services:\n  base:\n    image: alpine\n",
	"web.env":    "A=b\n",
	"web.labels": "a=b\n",
	"s.txt":      "s",
	"c.txt":      "c",
	"Dockerfile": "FROM alpine\n",
}

// rawOnly are the rows the loaded walk can't see, and why.
var rawOnly = map[string]string{
	"version":                       "compose-go drops it",
	"include":                       "compose-go merges the included files and drops it",
	"include.[].path":               "as include",
	"networks.*.external.name":      "the loaded project holds it as the network's name",
	"secrets.*.external.name":       "as networks.*.external.name",
	"configs.*.external.name":       "as networks.*.external.name",
	"services.*.pull_refresh_after": "compose-go v2.15.0's model has no field for it",
	"services.*.extends":            "compose-go merges the base service and drops it",
	"services.*.extends.file":       "as services.*.extends",
	"services.*.extends.service":    "as services.*.extends",
}

// loadRefuses are the rows Load refuses already, so no walk sees them.
var loadRefuses = map[string]string{
	"include.[].env_file":          "include:\n  - path: inc.yml\n    env_file: inc.env\n",
	"include.[].project_directory": "include:\n  - path: inc.yml\n    project_directory: .\n",
}

func TestEveryKeyIsLookedUpByBothWalks(t *testing.T) {
	raw, loaded := walked(t, repoSrc(writeRepo(t, everyKey)))
	assert.False(t, raw[""], "the raw walk couldn't read a file")
	for p, file := range loadRefuses {
		root := writeRepo(t, map[string]string{"compose.yml": file + "services:\n  web:\n    image: alpine\n", "inc.yml": everyKey["inc.yml"], "inc.env": ""})
		_, vs, err := Load(context.Background(), repoSrc(root))
		assert.True(t, err != nil || len(vs) > 0, "Load takes %s: give it a row of its own class and set it in everyKey", p)
	}
	for _, p := range sortedPaths(schemaPaths(t, underOpen)) {
		if _, ok := loadRefuses[p]; ok {
			continue
		}
		assert.True(t, raw[p], "the raw walk didn't look up %s: set it in everyKey", p)
		if _, ok := rawOnly[p]; !ok {
			assert.True(t, loaded[p], "the loaded walk didn't look up %s; if compose-go drops it, list it in rawOnly with the reason", p)
		} else {
			assert.False(t, loaded[p], "the loaded walk looked up %s: take it out of rawOnly", p)
		}
	}
}

func inlineSource(content string) Source {
	return Source{Root: "/nonexistent/toft-test", Content: content, ProjectName: "paas-test-12345678"}
}

// found returns the fields each walk would report, by file ("" for the
// stack's own).
func found(t *testing.T, src Source) (raw, loaded map[string]string) {
	t.Helper()
	p, vs, err := Load(context.Background(), src)
	require.NoError(t, err)
	require.Empty(t, vs)
	raw, loaded = map[string]string{}, map[string]string{}
	keep := func(into map[string]string) emitFunc {
		return func(_, file, field string, c keyClass, _ func() any) {
			if c != classOpen && c != classFree && c != classRuled {
				into[field] = file
			}
		}
	}
	walkRaw(src, keep(raw))
	walkLoaded(p, keep(loaded))
	return raw, loaded
}

func TestUnreviewedByClass(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		key, field, message, grantKey, value string
	}{
		"open":  {key: "hostname: web"},
		"free":  {key: "environment: {ANYTHING: x}"},
		"ruled": {key: "cap_add: [NET_ADMIN]"},
		"grant": {key: "dns: [1.1.1.1]", field: "services.web.dns", message: "Toft doesn't run this key yet. Remove it, or ask an operator of this instance to allow it for this project",
			grantKey: "services.*.dns", value: `["1.1.1.1"]`},
		"never": {key: "oom_kill_disable: true", field: "services.web.oom_kill_disable", message: "Toft doesn't run this key. Remove it"},
	} {
		t.Run(name, func(t *testing.T) {
			vs := Unreviewed(ctx, inlineSource("services:\n  web:\n    image: alpine\n    "+tc.key+"\n"))
			if tc.field == "" {
				assert.Empty(t, vs)
				return
			}
			assert.Equal(t, []Violation{{Rule: RuleUnreviewedKey, Service: "web", Field: tc.field, Message: tc.message, Key: tc.grantKey, Value: tc.value}}, vs)
		})
	}
	t.Run("top level", func(t *testing.T) {
		vs := Unreviewed(ctx, inlineSource("services:\n  web:\n    image: alpine\nmodels:\n  llm:\n    model: ai/smollm2\n"))
		require.Len(t, vs, 1)
		assert.Equal(t, "models", vs[0].Field)
		assert.Empty(t, vs[0].Service)
	})
	t.Run("no row", func(t *testing.T) {
		pattern, c := child("services.*", "not_a_key")
		assert.Equal(t, keyClass(0), c)
		f := &findings{seen: map[string]bool{}}
		f.add(pattern, "", "services.web.not_a_key", c, nil)
		assert.Equal(t, []Violation{{Rule: RuleUnreviewedKey, Service: "web", Field: "services.web.not_a_key",
			Message: "Toft doesn't run this key yet. Remove it, or ask an operator of this instance to allow it for this project"}}, f.vs)
	})
	t.Run("a file that doesn't load", func(t *testing.T) {
		assert.Empty(t, Unreviewed(ctx, inlineSource("services:\n  web:\n    dns: [1.1.1.1]\n    not_a_key: x\n")))
	})
}

// The raw walk reads YAML as compose-go does: each case's key reaches the
// loaded project, and the raw walk finds it too.
func TestRawWalkReadsYAMLAsComposeGoDoes(t *testing.T) {
	for name, tc := range map[string]struct{ content, field string }{
		"merge key":    {"x-dns: &dns\n  dns: [1.1.1.1]\nservices:\n  web:\n    <<: *dns\n    image: alpine\n", "services.web.dns"},
		"merge list":   {"x-a: &a\n  image: alpine\nx-b: &b\n  dns: [1.1.1.1]\nservices:\n  web:\n    <<: [*a, *b]\n", "services.web.dns"},
		"alias":        {"services:\n  web: &w\n    image: alpine\n    dns: [1.1.1.1]\n  api: *w\n", "services.api.dns"},
		"nested merge": {"x-a: &a\n  dns: [1.1.1.1]\nx-b: &b\n  <<: *a\n  image: alpine\nservices:\n  web:\n    <<: *b\n", "services.web.dns"},
		"documents":    {"services:\n  web:\n    image: alpine\n---\nservices:\n  web:\n    dns: [1.1.1.1]\n", "services.web.dns"},
		"json":         {`{"services": {"web": {"image": "alpine", "dns": ["1.1.1.1"]}}}`, "services.web.dns"},
	} {
		t.Run(name, func(t *testing.T) {
			raw, loaded := found(t, inlineSource(tc.content))
			assert.Contains(t, loaded, tc.field, "compose-go's answer")
			assert.Contains(t, raw, tc.field)
		})
	}
	// compose-go refuses these, so no walk runs on them.
	for name, content := range map[string]string{
		"duplicate key": "services:\n  web:\n    image: alpine\n    dns: [1.1.1.1]\n    dns: [8.8.8.8]\n",
		"number key":    "services:\n  1:\n    image: alpine\n    dns: [1.1.1.1]\n",
	} {
		_, _, err := Load(context.Background(), inlineSource(content))
		assert.Error(t, err, name)
	}
}

func TestRawWalkFindsWhatTheLoadedWalkCant(t *testing.T) {
	t.Run("a zero value", func(t *testing.T) {
		raw, loaded := found(t, inlineSource("services:\n  web:\n    image: alpine\n    oom_score_adj: 0\n"))
		assert.Contains(t, raw, "services.web.oom_score_adj")
		assert.NotContains(t, loaded, "services.web.oom_score_adj")
	})
	t.Run("extends and include", func(t *testing.T) {
		root := writeRepo(t, map[string]string{
			"compose.yml": "include: [sub/inc.yml]\nservices:\n  web:\n    extends: {file: base.yml, service: base}\n",
			"base.yml": "services:\n  base:\n    extends: mid\n    image: alpine\n  mid:\n    domainname: x\n" +
				"  other:\n    image: alpine\n    dns_search: [x]\n",
			"sub/inc.yml":    "include: [deeper.yml]\nservices:\n  inc:\n    image: alpine\n    pull_refresh_after: 1h\n",
			"sub/deeper.yml": "services:\n  deep:\n    image: alpine\n    dns: [1.1.1.1]\n",
		})
		raw, loaded := found(t, repoSrc(root))
		assert.Equal(t, map[string]string{
			"services.mid.domainname":         "./base.yml",
			"services.inc.pull_refresh_after": "./sub/inc.yml",
			"services.deep.dns":               "./sub/deeper.yml",
		}, raw, "base.yml's other service isn't read: compose-go doesn't read it either")
		assert.NotContains(t, loaded, "services.inc.pull_refresh_after")

		vs := Unreviewed(context.Background(), repoSrc(root))
		fields := map[string]string{}
		for _, v := range vs {
			fields[v.Field] = v.Message
		}
		assert.Contains(t, fields["services.deep.dns"], "(in ./sub/deeper.yml)")
		assert.Contains(t, fields, "services.web.domainname", "the loaded walk's find, in the service that extends it")
		assert.NotContains(t, fields, "services.mid.domainname", "a grant key is the loaded walk's to report")
		assert.Contains(t, fields["services.inc.pull_refresh_after"], "(in ./sub/inc.yml)")
	})
	t.Run("a path it can't follow", func(t *testing.T) {
		root := writeRepo(t, map[string]string{
			"compose.yml": "include: [\"${INC:-inc.yml}\"]\nservices:\n  web:\n    image: alpine\n",
			"inc.yml":     "services:\n  inc:\n    image: alpine\n",
		})
		raw, _ := found(t, repoSrc(root))
		assert.Equal(t, map[string]string{"${INC:-inc.yml}": ""}, raw)
	})
}

// Production's stack today (ergo-db, 2026-12-02): every key is open.
func TestProductionKeySetIsOpen(t *testing.T) {
	root := writeRepo(t, map[string]string{
		"compose.yml": `name: ergo
services:
  db:
    image: postgres:16
    environment:
      POSTGRES_PASSWORD: x
    healthcheck:
      test: [CMD, pg_isready]
      interval: 5s
      start_period: 10s
    restart: unless-stopped
    volumes: [data:/var/lib/postgresql/data]
    networks: [app]
  api:
    build: .
    pull_policy: build
    restart: unless-stopped
    networks: [app]
volumes:
  data:
networks:
  app:
    external: true
`,
		"Dockerfile": "FROM alpine\n",
	})
	assert.Empty(t, Unreviewed(context.Background(), repoSrc(root)))
}

func TestRawWalkFollowsComposeGosFolders(t *testing.T) {
	t.Run("an include of several files reads them from the first one's folder", func(t *testing.T) {
		root := writeRepo(t, map[string]string{
			"compose.yml": "include:\n  - path: [a/x.yml, b/y.yml]\nservices:\n  web:\n    image: alpine\n",
			"a/x.yml":     "services:\n  x:\n    image: alpine\n",
			"b/y.yml":     "include: [z.yml]\nservices:\n  y:\n    image: alpine\n",
			"a/z.yml":     "services:\n  z:\n    image: alpine\n    oom_score_adj: 0\n",
		})
		raw, _ := found(t, repoSrc(root))
		assert.Equal(t, map[string]string{"services.z.oom_score_adj": "./a/z.yml"}, raw)
	})
	t.Run("a resource named x-", func(t *testing.T) {
		raw, loaded := found(t, inlineSource("services:\n  x-web:\n    image: alpine\n    dns: [1.1.1.1]\n"+
			"configs:\n  x-c:\n    content: hi\n    template_driver: golang\n"))
		for _, field := range []string{"services.x-web.dns", "configs.x-c.template_driver"} {
			assert.Contains(t, loaded, field, "compose-go's answer")
			assert.Contains(t, raw, field)
		}
	})
}

// A file compose-go never parsed can still reach the raw walk; nothing in
// one stops it or lets it run unbounded.
func TestRawWalkIsBounded(t *testing.T) {
	for name, content := range map[string]string{
		"a merge of itself":             "services:\n  web:\n    <<: &a [*a]\n",
		"an extends that merges itself": "services:\n  web:\n    extends: &e\n      <<: *e\n",
		"aliases of aliases": "x-a: &a [x, x, x, x, x, x, x, x, x, x]\nx-b: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]\n" +
			"x-c: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b, *b]\nx-d: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c, *c]\n" +
			"x-e: &e [*d, *d, *d, *d, *d, *d, *d, *d, *d, *d]\nservices:\n  web:\n    command: *e\n",
	} {
		t.Run(name, func(t *testing.T) {
			var unread []string
			walkRaw(inlineSource(content), func(pattern, _, field string, _ keyClass, _ func() any) {
				if pattern == "" {
					unread = append(unread, field)
				}
			})
			assert.Equal(t, []string{"the compose file"}, unread)
		})
	}
}

// A symlink inside the repository that leads out of it isn't read.
func TestRawWalkStaysInRoot(t *testing.T) {
	outside := writeRepo(t, map[string]string{"x.yml": "services:\n  x:\n    image: alpine\n    dns: [1.1.1.1]\n"})
	root := writeRepo(t, map[string]string{"compose.yml": "include: [inc.yml]\nservices:\n  web:\n    image: alpine\n"})
	if err := os.Symlink(filepath.Join(outside, "x.yml"), filepath.Join(root, "inc.yml")); err != nil {
		t.Fatal(err)
	}
	got := map[string]keyClass{}
	walkRaw(repoSrc(root), func(_, _, field string, c keyClass, _ func() any) { got[field] = c })
	assert.NotContains(t, got, "services.x.dns")
	assert.Contains(t, got, "./inc.yml", "the link is a file it couldn't read")
}

// A grant pins a key's value as the loaded project holds it: one value
// however it is written, merged as compose-go merges it, and nothing for a
// zero value. A key compose-go has no field for is pinned by its YAML.
func TestGrantKeyValues(t *testing.T) {
	ctx := context.Background()
	grants := func(t *testing.T, src Source) map[string]string {
		t.Helper()
		got := map[string]string{}
		for _, v := range Unreviewed(ctx, src) {
			if v.Key != "" {
				got[v.Field] = v.Key + "=" + v.Value
			}
		}
		return got
	}
	short := grants(t, inlineSource("services:\n  web:\n    image: alpine\n    ports: [\"8080:80\"]\n"))
	long := grants(t, inlineSource("services:\n  web:\n    image: alpine\n    ports:\n      - target: 80\n        published: \"8080\"\n        protocol: tcp\n        mode: ingress\n"))
	require.Contains(t, short, "services.web.ports")
	assert.Equal(t, short, long)

	root := writeRepo(t, map[string]string{
		"compose.yml": "services:\n  web:\n    extends: {file: base.yml, service: base}\n    dns: [8.8.8.8]\n  api:\n    image: alpine\n    oom_score_adj: 0\n    pull_refresh_after: 1h\n" +
			"networks:\n  a:\n    enable_ipv4: false\n",
		"base.yml": "services:\n  base:\n    image: alpine\n    dns: [1.1.1.1]\n",
	})
	assert.Equal(t, map[string]string{
		"services.web.dns":                `services.*.dns=["1.1.1.1","8.8.8.8"]`,
		"services.api.pull_refresh_after": `services.*.pull_refresh_after="1h"`,
		"networks.a.enable_ipv4":          "networks.*.enable_ipv4=false",
	}, grants(t, repoSrc(root)), "dns merged with the base's, as Docker runs it; a zero oom_score_adj runs nothing; false isn't zero")

	// A value that holds ${...} has no grant, as a build field's: a key
	// pinned by its YAML is read before interpolation, and $${X} loads as
	// ${X}.
	src := inlineSource("services:\n  web:\n    image: alpine\n    pull_refresh_after: \"${EVERY}\"\n    dns: [\"$${X}\"]\n")
	src.Env = map[string]string{"EVERY": "1h"}
	assert.Empty(t, grants(t, src))
	messages := map[string]string{}
	for _, v := range Unreviewed(ctx, src) {
		messages[v.Field] = v.Message
	}
	for _, f := range []string{"services.web.pull_refresh_after", "services.web.dns"} {
		assert.Contains(t, messages[f], "an operator can't allow a value that holds ${...}", f)
	}
}

// noLoadedField is every grant row the loaded walk can't see.
func TestNoLoadedFieldIsTheRawOnlyGrantKeys(t *testing.T) {
	for p := range rawOnly {
		assert.Equal(t, keyTable[p] == classGrant, noLoadedField[p], p)
	}
	for p := range noLoadedField {
		assert.Contains(t, rawOnly, p)
	}
}

// A grant pins the value, so it must not depend on where the stack is
// checked out (each deploy clones into a new directory), and every grant
// row gives one.
func TestGrantValuesDontDependOnTheCheckout(t *testing.T) {
	values := func() map[string]string {
		got := map[string]string{}
		for _, v := range Unreviewed(context.Background(), repoSrc(writeRepo(t, everyKey))) {
			if v.Rule == RuleUnreviewedKey && keyTable[v.Key] == classGrant {
				got[v.Field] = v.Value
			}
		}
		return got
	}
	first := values()
	assert.Equal(t, first, values())
	keys := map[string]bool{}
	for _, v := range Unreviewed(context.Background(), repoSrc(writeRepo(t, everyKey))) {
		keys[v.Key] = keys[v.Key] || v.Value != ""
	}
	for row, c := range keyTable {
		if c == classGrant {
			assert.True(t, keys[row], "%s gives no key and value", row)
		}
	}
}

// A change to the key table changes AllowlistVersion: rows checked before
// it read as not checked since the upgrade.
func TestAllowlistVersionFollowsTheTable(t *testing.T) {
	v := AllowlistVersion()
	assert.Len(t, v, 64)
	assert.Equal(t, v, AllowlistVersion(), "stable")
	old := keyTable["services.*.dns"]
	t.Cleanup(func() { keyTable["services.*.dns"] = old })
	keyTable["services.*.dns"] = classOpen
	assert.NotEqual(t, v, AllowlistVersion())
}
