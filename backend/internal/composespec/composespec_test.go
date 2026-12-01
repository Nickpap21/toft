package composespec_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/composespec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const inlineRoot = "/srv/paas-inline"

func validateInline(t *testing.T, content string, env map[string]string) []composespec.Violation {
	t.Helper()
	return composespec.Validate(context.Background(), composespec.Source{
		Root:        inlineRoot,
		Content:     content,
		ProjectName: "paas-test-12345678",
		Env:         env,
	})
}

func rulesOf(vs []composespec.Violation) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, string(v.Rule))
	}
	sort.Strings(out)
	return out
}

func TestValidate_CleanComposePasses(t *testing.T) {
	vs := validateInline(t, `
services:
  web:
    image: nginx:alpine
    ports: ["8080:80"]
    volumes:
      - data:/var/lib/data
      - ./conf:/etc/app:ro
      - type: tmpfs
        target: /tmp
    labels:
      app.example/team: web
    security_opt: ["no-new-privileges:true"]
    sysctls:
      net.core.somaxconn: "1024"
    cap_drop: [ALL]
    network_mode: "service:sidecar"
  sidecar:
    image: busybox
  worker:
    image: busybox
    volumes_from: [web]
networks:
  paas-network:
    external: true
volumes:
  data: {}
  scratch:
    driver: local
    driver_opts: {type: tmpfs, device: tmpfs, o: "size=64m"}
`, nil)
	assert.Empty(t, vs)
}

func TestValidate_OneCasePerRule(t *testing.T) {
	cases := []struct {
		name    string
		service string // YAML under services.app (indented 4 spaces)
		extra   string // top-level YAML appended
		want    composespec.Rule
		field   string
	}{
		{"privileged", "privileged: true", "", composespec.RulePrivileged, "services.app.privileged"},
		{"cap_add", "cap_add: [SYS_ADMIN]", "", composespec.RuleCapAdd, "services.app.cap_add"},
		{"group_add", "group_add: [\"0\"]", "", composespec.RuleGroupAdd, "services.app.group_add"},
		{"devices", "devices: [\"/dev/kvm:/dev/kvm\"]", "", composespec.RuleDevices, "services.app.devices"},
		{"device_cgroup_rules", "device_cgroup_rules: [\"c 1:3 mr\"]", "", composespec.RuleDevices, "services.app.device_cgroup_rules"},
		{"gpus", "gpus: all", "", composespec.RuleDevices, "services.app.gpus"},
		{"pid host", "pid: host", "", composespec.RuleHostNamespace, "services.app.pid"},
		{"ipc host", "ipc: host", "", composespec.RuleHostNamespace, "services.app.ipc"},
		{"uts host", "uts: host", "", composespec.RuleHostNamespace, "services.app.uts"},
		{"userns host", "userns_mode: host", "", composespec.RuleHostNamespace, "services.app.userns_mode"},
		{"cgroup host", "cgroup: host", "", composespec.RuleHostNamespace, "services.app.cgroup"},
		{"network host", "network_mode: host", "", composespec.RuleNetworkModeHost, "services.app.network_mode"},
		{"network container", "network_mode: \"container:paas-postgres\"", "", composespec.RuleContainerNamespace, "services.app.network_mode"},
		{"pid container", "pid: \"container:paas-postgres\"", "", composespec.RuleContainerNamespace, "services.app.pid"},
		{"volumes_from container", "volumes_from: [\"container:paas-postgres\"]", "", composespec.RuleContainerNamespace, "services.app.volumes_from[0]"},
		{"runtime", "runtime: runc", "", composespec.RuleRuntime, "services.app.runtime"},
		{"seccomp unconfined", "security_opt: [\"seccomp:unconfined\"]", "", composespec.RuleSecurityOpt, "services.app.security_opt[0]"},
		{"apparmor unconfined", "security_opt: [\"apparmor=unconfined\"]", "", composespec.RuleSecurityOpt, "services.app.security_opt[0]"},
		{"sysctls kernel", "sysctls: {kernel.core_pattern: \"|/tmp/x\"}", "", composespec.RuleSysctls, "services.app.sysctls.kernel.core_pattern"},
		{"cgroup_parent", "cgroup_parent: /system.slice", "", composespec.RuleCgroupParent, "services.app.cgroup_parent"},
		{"use_api_socket", "use_api_socket: true", "", composespec.RuleDockerSocket, "services.app.use_api_socket"},
		{"docker.sock short", "volumes: [\"/var/run/docker.sock:/var/run/docker.sock\"]", "", composespec.RuleDockerSocket, "services.app.volumes[0]"},
		{"docker.sock long", "volumes: [{type: bind, source: /run/docker.sock, target: /var/run/docker.sock}]", "", composespec.RuleDockerSocket, "services.app.volumes[0]"},
		{"host bind mount", "volumes: [\"/etc:/host-etc:ro\"]", "", composespec.RuleHostBindMount, "services.app.volumes[0]"},
		{"home bind mount", "volumes: [\"~/.ssh:/root/.ssh\"]", "", composespec.RuleHostBindMount, "services.app.volumes[0]"},
		{"relative escape", "volumes: [\"../../etc:/x\"]", "", composespec.RuleHostBindMount, "services.app.volumes[0]"},
		{"volume driver bind", "volumes: [\"hostroot:/host\"]", "volumes:\n  hostroot:\n    driver: local\n    driver_opts: {type: none, o: bind, device: /}", composespec.RuleHostBindMount, "volumes.hostroot.driver_opts.device"},
		{"volume driver host disk", "volumes: [\"disk:/host\"]", "volumes:\n  disk:\n    driver: local\n    driver_opts: {type: ext4, device: /dev/vda1}", composespec.RuleHostBindMount, "volumes.disk.driver_opts.type"},
		{"volume driver overlay", "volumes: [\"ov:/host\"]", "volumes:\n  ov:\n    driver_opts: {type: overlay, device: overlay, o: \"lowerdir=/etc,upperdir=/tmp/u,workdir=/tmp/w\"}", composespec.RuleHostBindMount, "volumes.ov.driver_opts.type"},
		// "bind" inside a path is no bind option: the type still decides.
		{"volume driver overlay, bind in a path", "volumes: [\"ov:/host\"]", "volumes:\n  ov:\n    driver_opts: {type: overlay, device: " + inlineRoot + "/ov, o: \"lowerdir=/etc:/srv/bindl\"}", composespec.RuleHostBindMount, "volumes.ov.driver_opts.type"},
		{"volume driver nfs as a bind", "volumes: [\"n:/host\"]", "volumes:\n  n:\n    driver_opts: {type: nfs, device: /etc, o: \"rw,rbind\"}", composespec.RuleHostBindMount, "volumes.n.driver_opts.device"},
		{"volume nfs share", "volumes: [\"share:/data\"]", "volumes:\n  share:\n    driver_opts: {type: nfs, o: \"addr=10.0.0.5,rw\", device: \":/exports/data\"}", composespec.RuleVolumeDriver, "volumes.share.driver_opts.type"},
		{"volume cifs share", "volumes: [\"share:/data\"]", "volumes:\n  share:\n    driver: local\n    driver_opts: {type: cifs, o: \"addr=10.0.0.5\", device: \"//10.0.0.5/data\"}", composespec.RuleVolumeDriver, "volumes.share.driver_opts.type"},
		{"volume nfs as a bind is also a share", "volumes: [\"n:/host\"]", "volumes:\n  n:\n    driver_opts: {type: nfs, device: /etc, o: \"rw,rbind\"}", composespec.RuleVolumeDriver, "volumes.n.driver_opts.type"},
		{"volume plugin", "volumes: [\"p:/data\"]", "volumes:\n  p:\n    driver: rexray/ebs", composespec.RuleVolumeDriver, "volumes.p.driver"},
		{"log driver loki", "logging: {driver: loki, options: {loki-url: \"http://127.0.0.1:39101/loki/api/v1/push\"}}", "", composespec.RuleLogDriver, "services.app.logging.driver"},
		{"log options for the server's default driver", "logging: {options: {max-size: 10m, syslog-address: \"tcp://10.0.0.5:514\"}}", "", composespec.RuleLogDriver, "services.app.logging.options"},
		{"log driver syslog", "logging: {driver: syslog, options: {syslog-address: \"tcp://10.0.0.5:514\"}}", "", composespec.RuleLogDriver, "services.app.logging.driver"},
		{"external volume", "volumes: [\"pg:/data\"]", "volumes:\n  pg:\n    external: true\n    name: paas-postgres-data", composespec.RuleExternalVolume, "volumes.pg.external"},
		{"volume explicit name", "volumes: [\"pg:/data\"]", "volumes:\n  pg:\n    name: control-panel-paas_postgres_data", composespec.RuleExternalVolume, "volumes.pg.name"},
		{"secret file outside", "secrets: [creds]", "secrets:\n  creds:\n    file: /etc/shadow", composespec.RuleHostBindMount, "secrets.creds.file"},
		{"config file outside", "configs: [c]", "configs:\n  c:\n    file: /app/.env", composespec.RuleHostBindMount, "configs.c.file"},
		{"env_file outside", "env_file: /app/.env", "", composespec.RuleExternalRef, "services.app.env_file[0]"},
		{"build context absolute", "build: {context: /}", "", composespec.RuleExternalRef, "services.app.build.context"},
		{"build context dotdot", "build: {context: ../..}", "", composespec.RuleExternalRef, "services.app.build.context"},
		// A remote context is fetched by the builder itself, without Toft's
		// checkout of the repository: an operator grants each one.
		{"build context git https", "build: {context: \"https://example.com/x.git#main\"}", "", composespec.RuleRemoteBuildContext, "services.app.build.context"},
		{"build context git scp", "build: {context: \"git@example.com:x.git\"}", "", composespec.RuleRemoteBuildContext, "services.app.build.context"},
		{"build context git ssh", "build: {context: \"ssh://git@example.com/x.git\"}", "", composespec.RuleRemoteBuildContext, "services.app.build.context"},
		{"build context github", "build: {context: \"github.com/example/x\"}", "", composespec.RuleRemoteBuildContext, "services.app.build.context"},
		{"build context tarball", "build: {context: \"http://example.com/x.tar.gz\"}", "", composespec.RuleRemoteBuildContext, "services.app.build.context"},
		{"build additional context git", "build: {context: ., additional_contexts: {x: \"https://example.com/x.git\"}}", "", composespec.RuleRemoteBuildContext, "services.app.build.additional_contexts.x"},
		{"build dockerfile url", "build: {context: ., dockerfile: \"https://example.com/Dockerfile\"}", "", composespec.RuleRemoteBuildContext, "services.app.build.dockerfile"},
		// Any other scheme is not an address: cwd:// and oci-layout:// name
		// files on the server the build runs on. Refused, and never granted.
		{"build context cwd", "build: {context: \"cwd:///etc\"}", "", composespec.RuleExternalRef, "services.app.build.context"},
		{"build context scheme in capitals", "build: {context: \"HTTPS://example.com/x.git\"}", "", composespec.RuleExternalRef, "services.app.build.context"},
		{"build additional context cwd", "build: {context: ., additional_contexts: {x: \"cwd:///root\"}}", "", composespec.RuleExternalRef, "services.app.build.additional_contexts.x"},
		{"build additional context oci layout", "build: {context: ., additional_contexts: {x: \"oci-layout:///var/lib/x\"}}", "", composespec.RuleExternalRef, "services.app.build.additional_contexts.x"},
		{"build additional context image in capitals", "build: {context: ., additional_contexts: {x: \"DOCKER-IMAGE://alpine\"}}", "", composespec.RuleExternalRef, "services.app.build.additional_contexts.x"},
		{"build dockerfile cwd", "build: {context: ., dockerfile: \"cwd:///etc/Dockerfile\"}", "", composespec.RuleExternalRef, "services.app.build.dockerfile"},
		{"build privileged", "build: {context: ., privileged: true}", "", composespec.RulePrivileged, "services.app.build.privileged"},
		{"build entitlement", "build: {context: ., entitlements: [security.insecure]}", "", composespec.RulePrivileged, "services.app.build.entitlements[0]"},
		{"build network host", "build: {context: ., network: host}", "", composespec.RuleNetworkModeHost, "services.app.build.network"},
		{"build ssh key", "build: {context: ., ssh: [\"deploy=/root/.ssh/id_rsa\"]}", "", composespec.RuleExternalRef, "services.app.build.ssh[0]"},
		{"build local cache", "build: {context: ., cache_to: [\"type=local,dest=/etc/cron.d\"]}", "", composespec.RuleExternalRef, "services.app.build.cache_to[0]"},
		{"label paas", "labels: {paas.service_id: other}", "", composespec.RuleReservedLabel, "services.app.labels.paas.service_id"},
		{"label paas deployment", "labels: {paas.deployment_id: other}", "", composespec.RuleReservedLabel, "services.app.labels.paas.deployment_id"},
		{"label traefik", "labels: [\"traefik.http.routers.x.rule=Host(`victim.example`)\"]", "", composespec.RuleReservedLabel, "services.app.labels.traefik.http.routers.x.rule"},
		{"label compose", "labels: {com.docker.compose.project: paas-other}", "", composespec.RuleReservedLabel, "services.app.labels.com.docker.compose.project"},
		{"label case", "labels: {Traefik.Enable: \"true\"}", "", composespec.RuleReservedLabel, "services.app.labels.Traefik.Enable"},
		{"build label", "build: {context: ., labels: {traefik.enable: \"true\"}}", "", composespec.RuleReservedLabel, "services.app.build.labels.traefik.enable"},
		{"container name", "container_name: paas-postgres", "", composespec.RuleReservedName, "services.app.container_name"},
		{"host network external", "networks: [hostnet]", "networks:\n  hostnet:\n    name: host\n    external: true", composespec.RuleNetworkModeHost, "networks.hostnet"},
		{"macvlan", "networks: [lan]", "networks:\n  lan:\n    driver: macvlan", composespec.RuleNetworkModeHost, "networks.lan.driver"},
		{"provider", "provider: {type: some-binary}", "", composespec.RuleHostExec, "services.app.provider"},
		{"privileged hook", "post_start: [{command: [id], privileged: true}]", "", composespec.RulePrivileged, "services.app.post_start[0].privileged"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			image := "    image: alpine\n"
			if strings.Contains(tc.service, "build:") || strings.Contains(tc.service, "provider:") {
				image = ""
			}
			content := "services:\n  app:\n" + image + "    " + tc.service + "\n" + tc.extra + "\n"
			vs := validateInline(t, content, nil)
			require.NotEmpty(t, vs, "expected a %s violation", tc.want)
			found := false
			for _, v := range vs {
				if v.Rule == tc.want && v.Field == tc.field {
					found = true
				}
			}
			assert.True(t, found, "want %s at %s, got %+v", tc.want, tc.field, vs)
		})
	}
}

// An exception for a share is pinned to the whole share: another address,
// export or option is another value, which an operator grants again.
func TestValidate_VolumeDriverValueIsTheWholeSource(t *testing.T) {
	vs := validateInline(t, "services:\n  app:\n    image: alpine\n    volumes: [\"share:/data\"]\nvolumes:\n  share:\n    driver_opts: {type: nfs, o: \"addr=10.0.0.5,rw\", device: \":/exports/data\"}\n", nil)
	require.Len(t, vs, 1)
	assert.Equal(t, `local {"device":":/exports/data","o":"addr=10.0.0.5,rw","type":"nfs"}`, vs[0].Value)

	// The same for a host disk: an exception for /dev/sdb1 doesn't cover /dev/vda1.
	vs = validateInline(t, "services:\n  app:\n    image: alpine\n    volumes: [\"disk:/data\"]\nvolumes:\n  disk:\n    driver_opts: {type: ext4, device: /dev/sdb1}\n", nil)
	require.Len(t, vs, 1)
	assert.Equal(t, `local {"device":"/dev/sdb1","type":"ext4"}`, vs[0].Value)
}

// The exception for a log driver is pinned to the driver and its options:
// another address is another value, which an operator grants again.
func TestValidate_LogDriverValueIsTheDriverAndItsOptions(t *testing.T) {
	vs := validateInline(t, "services:\n  app:\n    image: alpine\n    logging: {driver: syslog, options: {syslog-address: \"tcp://10.0.0.5:514\", tag: app}}\n", nil)
	require.Len(t, vs, 1)
	assert.Equal(t, `syslog {"syslog-address":"tcp://10.0.0.5:514","tag":"app"}`, vs[0].Value)
}

// The exception for a remote build context is pinned to its URL: another
// address or ref is another value, which an operator grants again.
func TestValidate_RemoteBuildContextValueIsTheURL(t *testing.T) {
	vs := validateInline(t, "services:\n  app:\n    build:\n      context: \"https://example.com/x.git#main\"\n      additional_contexts: {lib: \"https://example.com/lib.tar.gz\"}\n", nil)
	require.Len(t, vs, 2)
	assert.Equal(t, "https://example.com/lib.tar.gz", vs[0].Value)
	assert.Equal(t, "https://example.com/x.git#main", vs[1].Value)
}

// An additional context that names an image, as FROM does, or a service of
// the same stack downloads no build context.
func TestValidate_ImageAndServiceBuildContextsAreFine(t *testing.T) {
	for _, extra := range []string{"docker-image://alpine", "service:base"} {
		t.Run(extra, func(t *testing.T) {
			assert.Empty(t, validateInline(t, "services:\n  base:\n    build: {context: ./base}\n  app:\n    build: {context: ., additional_contexts: {x: \""+extra+"\"}}\n", nil))
		})
	}
}

// A remote include or extends file is refused where the file is loaded.
func TestValidate_RemoteIncludeAndExtendsAreExternalRefs(t *testing.T) {
	vs := validateInline(t, "include:\n  - https://example.com/compose.yml\nservices:\n  app:\n    image: alpine\n", nil)
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))

	vs = validateInline(t, "services:\n  app:\n    extends:\n      file: https://example.com/base.yml\n      service: x\n", nil)
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))
}

// docker compose sets PWD itself, to the folder it runs in, whatever
// environment it was started with: a file that reads it gets a value on
// the server that the check never saw.
func TestValidate_PWDIsThePlatforms(t *testing.T) {
	for _, field := range []string{
		`network_mode: "${PWD:+host}"`,
		`pid: "${PWD:+host}"`,
		`volumes: [".${PWD:+/../../../../../etc}:/h"]`,
	} {
		vs := validateInline(t, "services:\n  app:\n    image: alpine\n    "+field+"\n", nil)
		assert.Equal(t, []string{"reserved_env"}, rulesOf(vs), field)
	}
	assert.True(t, composespec.IsReservedCLIEnv("PWD"), "nor is it a service's to set")
}

// docker compose hands a build to bake, which evaluates ${...} in a build
// context and a Dockerfile path after this check has read it as text: a
// "$${...}" in the file, or a variable's value. Bake refuses a path that
// leaves the project; this check doesn't lean on that. An argument and an
// inline Dockerfile are escaped by compose and keep theirs.
func TestValidate_ABuildPathHoldsNothingTheBuildWouldEvaluate(t *testing.T) {
	for _, build := range []string{
		`{context: '$${".."}/$${".."}/etc'}`,
		`{context: "${CTX}"}`,
		`{context: ., dockerfile: '$${"Dockerfile"}'}`,
		`{context: ., additional_contexts: {r: '$${".."}'}}`,
		`{context: ., additional_contexts: {r: 'docker-image://$${X}'}}`,
	} {
		vs := validateInline(t, "services:\n  app:\n    build: "+build+"\n", map[string]string{"CTX": `${".."}`})
		assert.Equal(t, []string{"external_ref"}, rulesOf(vs), build)
	}
	kept := "services:\n  app:\n    build:\n      context: .\n      args: {V: '$${HOME}'}\n      dockerfile_inline: \"FROM alpine\\nARG V\\nRUN echo $${V}\\n\"\n"
	assert.Empty(t, validateInline(t, kept, nil))
}

// Without a home folder compose-go leaves a leading ~ as it is, and the
// path counts as one inside the project; docker compose on the server has
// a home folder and mounts that. The check refuses to run blind.
func TestValidate_NoHomeFolderIsNoCheck(t *testing.T) {
	t.Setenv("HOME", "")
	for _, field := range []string{`volumes: ["~/x:/x"]`, `env_file: ["~/x.env"]`, `build: {context: "~/x"}`} {
		assert.NotEmpty(t, validateInline(t, "services:\n  app:\n    image: alpine\n    "+field+"\n", nil), field)
	}
}

func TestValidate_LogDriversThatStayOnTheServerAreFine(t *testing.T) {
	for _, logging := range []string{
		"",
		"logging: {driver: json-file, options: {max-size: 10m, max-file: \"3\"}}",
		"logging: {driver: local}",
		"logging: {driver: none}",
		"logging: {options: {max-size: 10m, max-file: \"3\", compress: \"true\", tag: app, mode: non-blocking, max-buffer-size: 4m}}",
	} {
		t.Run(logging, func(t *testing.T) {
			assert.Empty(t, validateInline(t, "services:\n  app:\n    image: alpine\n    "+logging+"\n", nil))
		})
	}
}

func TestValidate_PrivilegedFalseIsFine(t *testing.T) {
	assert.Empty(t, validateInline(t, "services:\n  app:\n    image: alpine\n    privileged: false\n", nil))
}

// A pre_start hook is an init container. From compose-go v2.16 it takes a
// whole container specification (mounts, networks, capabilities, runtime),
// which Check doesn't look at: only v2.15's schema refusing those fields
// keeps them out. A compose-go upgrade that lets one through fails here.
func TestValidate_PreStartHookCantEscapeThePolicy(t *testing.T) {
	assert.Empty(t, validateInline(t, "services:\n  app:\n    image: alpine\n    pre_start: [{command: [\"true\"]}]\n", nil))
	for _, hook := range []string{
		`{image: alpine, volumes: ["/:/host"]}`,
		`{image: alpine, network_mode: host}`,
		`{image: alpine, cap_add: [SYS_ADMIN]}`,
		`{image: alpine, runtime: runc}`,
		`{image: alpine, pid: host}`,
		`{image: alpine, devices: ["/dev/sda:/dev/sda"]}`,
		`{image: alpine, use_api_socket: true}`,
		`{image: alpine, security_opt: ["seccomp=unconfined"]}`,
		`{image: alpine, ipc: host}`,
		`{image: alpine, uts: host}`,
		`{image: alpine, userns_mode: host}`,
		`{image: alpine, cgroup: host}`,
		`{image: alpine, cgroup_parent: /}`,
		`{image: alpine, network_mode: "container:paas-postgres"}`,
		`{image: alpine, volumes_from: ["container:paas-postgres"]}`,
		`{image: alpine, sysctls: ["kernel.domainname=x"]}`,
		`{image: alpine, group_add: ["0"]}`,
		`{image: alpine, device_cgroup_rules: ["a *:* rwm"]}`,
		`{image: alpine, gpus: all}`,
		`{image: alpine, labels: ["traefik.enable=true"]}`,
	} {
		t.Run(hook, func(t *testing.T) {
			assert.NotEmpty(t, validateInline(t, "services:\n  app:\n    image: alpine\n    pre_start: ["+hook+"]\n", nil))
		})
	}
}

func TestValidate_AnchorAndMergeKeyBypass(t *testing.T) {
	vs := validateInline(t, `
x-base: &base
  image: alpine
  privileged: true
services:
  app:
    <<: *base
`, nil)
	assert.Equal(t, []string{"privileged"}, rulesOf(vs))
}

func TestValidate_InterpolationDefaultBypass(t *testing.T) {
	vs := validateInline(t, "services:\n  app:\n    image: alpine\n    privileged: ${P:-true}\n", nil)
	assert.Equal(t, []string{"privileged"}, rulesOf(vs))
}

func TestValidate_EnvVarFlipsValueAtDeployTime(t *testing.T) {
	content := "services:\n  app:\n    image: alpine\n    network_mode: ${NET:-bridge}\n    volumes: [\"${SRC:-./data}:/data\"]\n"
	assert.Empty(t, validateInline(t, content, nil), "safe with the defaults")

	vs := validateInline(t, content, map[string]string{"NET": "host", "SRC": "/var/run/docker.sock"})
	assert.Equal(t, []string{"docker_socket", "network_mode_host"}, rulesOf(vs))
}

// docker compose interpolates with its own process environment as well as the
// service's env vars. The check must refuse a file that reads the platform's
// variables, or it checks a different file from the one compose runs.
func TestValidate_PlatformEnvIsRefused(t *testing.T) {
	cases := map[string]string{
		"home bind default":   "volumes: [\"${HOME:-.}:/h\"]",
		"home flips network":  "network_mode: ${HOME:+host}",
		"home flips pid":      "pid: ${HOME:+host}",
		"path flips userns":   "userns_mode: ${PATH:+host}",
		"docker plugin var":   "network_mode: ${DOCKER_CLI_PLUGIN_ORIGINAL_CLI_COMMAND:+host}",
		"otel set by the cli": "network_mode: ${OTEL_RESOURCE_ATTRIBUTES:+host}",
		"in an x- field too":  "x-note: ${XDG_RUNTIME_DIR}",
	}
	for name, field := range cases {
		t.Run(name, func(t *testing.T) {
			content := "services:\n  app:\n    image: alpine\n    " + field + "\n"
			// Setting OTEL_RESOURCE_ATTRIBUTES does not help: the docker CLI
			// rewrites it for its plugins.
			vs := validateInline(t, content, map[string]string{"OTEL_RESOURCE_ATTRIBUTES": ""})
			require.Equal(t, []string{"reserved_env"}, rulesOf(vs), "%+v", vs)
			assert.Contains(t, vs[0].Field, "${")
		})
	}
}

func TestValidate_OrdinaryVariablesAndEscapesAreFine(t *testing.T) {
	content := "services:\n  app:\n    image: \"nginx:${TAG:-latest}\"\n    labels: {app.project: \"${COMPOSE_PROJECT_NAME}\"}\n    command: [\"sh\", \"-c\", \"echo $$HOME\"]\n"
	assert.Empty(t, validateInline(t, content, nil))
}

func TestValidate_DisabledProfilesAreChecked(t *testing.T) {
	vs := validateInline(t, `
services:
  app:
    image: alpine
  evil:
    image: alpine
    profiles: [later]
    privileged: true
`, nil)
	assert.Equal(t, []string{"privileged"}, rulesOf(vs))
	assert.Equal(t, "evil", vs[0].Service)
}

func TestValidate_InlineCannotIncludeOrExtend(t *testing.T) {
	vs := validateInline(t, "include:\n  - ./other.yml\nservices:\n  app:\n    image: alpine\n", nil)
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))

	vs = validateInline(t, "services:\n  app:\n    extends:\n      file: /etc/compose.yml\n      service: x\n", nil)
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))
}

func TestValidate_InvalidComposeIsAViolation(t *testing.T) {
	vs := validateInline(t, "services:\n  app:\n    image: alpine\n    privileged: notabool\n", nil)
	assert.Equal(t, []string{"compose_invalid"}, rulesOf(vs))

	vs = validateInline(t, "services: [", nil)
	assert.Equal(t, []string{"compose_invalid"}, rulesOf(vs))
}

// A required variable with no value is refused with the file's own message.
func TestValidate_RequiredVariableGivesItsMessage(t *testing.T) {
	file := "services:\n  app:\n    image: alpine\n    mem_limit: 64m\n    environment:\n      URL: \"${TOFT_URL:?the app needs the service’s address, so add a domain}\"\n"
	vs := validateInline(t, file, nil)
	require.Len(t, vs, 1)
	assert.Equal(t, "compose_invalid", string(vs[0].Rule))
	assert.Equal(t, "the app needs the service’s address, so add a domain", vs[0].Message)
	assert.Empty(t, validateInline(t, file, map[string]string{"TOFT_URL": "https://a.example.com"}))
}

// The message of a file that cannot be loaded is not cut here: it may quote
// an interpolated secret, and the deploy policy must see all of it to redact
// it (it cuts long messages itself, afterwards).
func TestValidate_InvalidMessageIsNotCut(t *testing.T) {
	secret := "s3cr\"et\\value"
	vs := validateInline(t, "services:\n  web:\n    image: nginx\n    cpus: \""+strings.Repeat("x", 600)+"${S}\"\n", map[string]string{"S": secret})
	require.Equal(t, []string{"compose_invalid"}, rulesOf(vs))
	assert.Contains(t, vs[0].Message, strings.Repeat("x", 600)+strconv.Quote(secret)[1:len(strconv.Quote(secret))-1])
}

func TestLoad_ReturnsInterpolatedProject(t *testing.T) {
	p, vs, err := composespec.Load(context.Background(), composespec.Source{
		Root:        inlineRoot,
		Content:     "services:\n  app:\n    image: ${IMG}\n",
		ProjectName: "paas-test-12345678",
		Env:         map[string]string{"IMG": "nginx:1.27"},
	})
	require.NoError(t, err)
	assert.Empty(t, vs)
	require.NotNil(t, p)
	assert.Equal(t, "nginx:1.27", p.Services["app"].Image)
	assert.Equal(t, "paas-test-12345678", p.Name)
}

// ─── Repository-based compose ────────────────────────────────────────────────

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	}
}

func validateRepo(t *testing.T, root, file, projectDir string, env map[string]string) []composespec.Violation {
	t.Helper()
	scan, err := composespec.ScanRepo(root)
	require.NoError(t, err)
	if len(scan) > 0 {
		return scan
	}
	return composespec.Validate(context.Background(), composespec.Source{
		Root:        root,
		ProjectDir:  projectDir,
		File:        file,
		ProjectName: "paas-test-12345678",
		Env:         env,
		ReadDotEnv:  true,
	})
}

func TestRepo_RelativeFilesInsideRepoAreFine(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"deploy/docker-compose.yml": `
include:
  - ./db.yml
services:
  web:
    extends:
      file: base.yml
      service: base
    volumes: ["../nginx/site.conf:/etc/nginx/conf.d/site.conf:ro"]
    env_file: [app.env]
    build:
      context: ..
      dockerfile: deploy/Dockerfile
`,
		"deploy/base.yml":   "services:\n  base:\n    image: nginx:alpine\n",
		"deploy/db.yml":     "services:\n  db:\n    image: postgres:16\n    volumes: [\"./pgdata:/var/lib/postgresql/data\"]\n",
		"deploy/app.env":    "A=1\n",
		"nginx/site.conf":   "server {}\n",
		"deploy/Dockerfile": "FROM nginx\n",
	})
	vs := validateRepo(t, root, "deploy/docker-compose.yml", filepath.Join(root, "deploy"), nil)
	assert.Empty(t, vs)
}

func TestRepo_IncludeOutsideRepoIsRejected(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "include:\n  - ../outside.yml\nservices:\n  web:\n    image: nginx\n",
	})
	vs := validateRepo(t, root, "docker-compose.yml", "", nil)
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))
}

// docker compose fetches an include or an extends file it reads as a git
// repository or an OCI artifact, before it looks for a file of that name.
// A repository that holds such a file would have the check read one stack
// and the server run another.
func TestRepo_RemoteIncludeAndExtendsAreRejectedThoughAFileHasTheName(t *testing.T) {
	for _, ref := range []string{
		"oci://registry.example/x:y", "https://git.example/x.git", "HTTPS://git.example/x.git",
		"ssh://git@git.example/x.git", "git://git.example/x.git", "git@git.example:x/y",
		"user@git.example:x/y", "github.com/x/y",
	} {
		for name, stack := range map[string]string{
			"include": "include:\n  - \"" + ref + "\"\nservices:\n  a:\n    image: alpine\n",
			"extends": "services:\n  a:\n    extends: {file: \"" + ref + "\", service: b}\n",
		} {
			t.Run(name+" "+ref, func(t *testing.T) {
				root := t.TempDir()
				writeFiles(t, root, map[string]string{"docker-compose.yml": stack, ref: "services:\n  b:\n    image: alpine\n"})
				assert.Equal(t, []string{"external_ref"}, rulesOf(validateRepo(t, root, "docker-compose.yml", "", nil)))
			})
		}
	}
}

func TestRepo_ExtendsAbsoluteIsRejected(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    extends:\n      file: /etc/x.yml\n      service: x\n",
	})
	vs := validateRepo(t, root, "docker-compose.yml", "", nil)
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))
}

func TestRepo_IncludeEnvFileAndProjectDirAreRejected(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "include:\n  - path: ./sub/a.yml\nservices:\n  web:\n    image: nginx\n",
		// Nested and written with a YAML escape so a text search would miss it.
		"sub/a.yml": "include:\n  - path: ./b.yml\n    \"env\\x5ffile\": /app/.env\nservices:\n  a:\n    image: alpine\n",
		"sub/b.yml": "services:\n  b:\n    image: alpine\n",
	})
	vs := validateRepo(t, root, "docker-compose.yml", "", nil)
	require.Equal(t, []string{"external_ref"}, rulesOf(vs))
	assert.Contains(t, vs[0].Field, "include.env_file")
}

// The include restriction is enforced by the load itself, so a file too large
// for any text scan cannot carry an env_file.
func TestRepo_IncludeEnvFileInLargeFileIsRejected(t *testing.T) {
	root := t.TempDir()
	padding := "# " + strings.Repeat("x", 2<<20) + "\n"
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": padding + "include:\n  - path: sub.yml\n    env_file: /etc/hostname\nservices:\n  web:\n    image: nginx\n",
		"sub.yml":            "services:\n  sub:\n    image: alpine\n",
	})
	vs := validateRepo(t, root, "docker-compose.yml", "", nil)
	require.Equal(t, []string{"external_ref"}, rulesOf(vs))
	assert.Equal(t, "include.env_file", vs[0].Field)

	writeFiles(t, root, map[string]string{
		"docker-compose.yml": padding + "include:\n  - path: sub.yml\n    project_directory: /\nservices:\n  web:\n    image: nginx\n",
	})
	vs = validateRepo(t, root, "docker-compose.yml", "", nil)
	require.Equal(t, []string{"external_ref"}, rulesOf(vs))
	assert.Equal(t, "include.project_directory", vs[0].Field)
}

func TestRepo_DotEnvReadingPlatformEnvIsRefused(t *testing.T) {
	compose := "services:\n  web:\n    image: nginx\n    network_mode: ${NET:-bridge}\n"
	for name, dotEnv := range map[string]string{
		"expansion": "NET=${HOME:+host}\n",
		"inherited": "HOME\nNET=${HOME:+host}\n",
		"quoted":    "NET=\"${PATH:+host}\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{"docker-compose.yml": compose, ".env": dotEnv})
			vs := validateRepo(t, root, "docker-compose.yml", "", nil)
			require.NotEmpty(t, vs)
			assert.Equal(t, "reserved_env", string(vs[0].Rule))
			assert.Contains(t, vs[0].Field, "./.env")
		})
	}
}

// A command on a server added over SSH carries TOFT_EXEC, the mark a
// cancelled command is ended by (pkg/sshclient), and compose there would
// read it: a file that is one thing with it and another without is refused.
func TestRepo_ReadingTheCancelMarkIsRefused(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"compose file": {"docker-compose.yml": "services:\n  web:\n    image: nginx\n    privileged: ${TOFT_EXEC:+true}${TOFT_EXEC:-false}\n"},
		".env": {
			"docker-compose.yml": "services:\n  web:\n    image: nginx\n    network_mode: ${NET:-bridge}\n",
			".env":               "NET=${TOFT_EXEC:+host}\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, files)
			vs := validateRepo(t, root, "docker-compose.yml", "", nil)
			require.NotEmpty(t, vs)
			assert.Equal(t, "reserved_env", string(vs[0].Rule))
			assert.Contains(t, vs[0].Field, "${TOFT_EXEC}")
		})
	}
}

// compose reads <dir>/.env for an included file; ScanRepo covers every .env.
func TestRepo_IncludedDirDotEnvReadingPlatformEnvIsRefused(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "include:\n  - sub/compose.yml\n",
		"sub/compose.yml":    "services:\n  web:\n    image: nginx\n    network_mode: ${NET:-bridge}\n",
		"sub/.env":           "NET=${HOME:+host}\n",
	})
	vs, err := composespec.ScanRepo(root)
	require.NoError(t, err)
	require.Equal(t, []string{"reserved_env"}, rulesOf(vs))
	assert.Equal(t, "./sub/.env: ${HOME}", vs[0].Field)
}

func TestRepo_SymlinkOutsideIsRejected(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    image: nginx\n    volumes: [\"./data:/data\"]\n",
	})
	require.NoError(t, os.Symlink("/", filepath.Join(root, "data")))
	vs := validateRepo(t, root, "docker-compose.yml", "", nil)
	require.Equal(t, []string{"external_ref"}, rulesOf(vs))
	assert.Equal(t, "./data", vs[0].Field)
}

func TestRepo_SymlinkInsideIsFine(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    image: nginx\n    volumes: [\"./current:/data\"]\n",
		"releases/v1/x":      "x",
	})
	require.NoError(t, os.Symlink("releases/v1", filepath.Join(root, "current")))
	assert.Empty(t, validateRepo(t, root, "docker-compose.yml", "", nil))
}

func TestRepo_DotEnvDrivesInterpolation(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    image: nginx\n    privileged: ${PRIV:-false}\n",
		".env":               "PRIV=true\n",
	})
	assert.Equal(t, []string{"privileged"}, rulesOf(validateRepo(t, root, "docker-compose.yml", "", nil)))
	// The service's env vars win over the repo's .env.
	assert.Empty(t, validateRepo(t, root, "docker-compose.yml", "", map[string]string{"PRIV": "false"}))
}

func TestRepo_ComposePathOutsideRepo(t *testing.T) {
	root := t.TempDir()
	vs := composespec.Validate(context.Background(), composespec.Source{Root: root, File: "../etc/compose.yml", ProjectName: "p"})
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))
}

func TestRepo_LabelFileIsResolvedAndChecked(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    image: nginx\n    label_file: ./labels\n",
		"labels":             "traefik.http.routers.x.rule=Host(`victim.example`)\n",
	})
	vs := validateRepo(t, root, "docker-compose.yml", "", nil)
	assert.Equal(t, []string{"reserved_label"}, rulesOf(vs))

	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    image: nginx\n    label_file: /app/labels\n",
	})
	vs = validateRepo(t, root, "docker-compose.yml", "", nil)
	assert.Equal(t, []string{"external_ref"}, rulesOf(vs))
}

func TestGrantable(t *testing.T) {
	assert.True(t, composespec.Grantable(composespec.RuleDockerSocket))
	assert.True(t, composespec.Grantable(composespec.RuleHostExec))
	assert.False(t, composespec.Grantable(composespec.RuleReservedLabel))
	assert.False(t, composespec.Grantable(composespec.RuleExternalRef))
	assert.False(t, composespec.Grantable(composespec.Rule("made_up")))
}

func TestIsEngineSocket(t *testing.T) {
	for _, p := range []string{"/var/run/docker.sock", "/run/docker.sock", "/run/containerd/containerd.sock", "/var/run/docker", "/home/u/.docker/run/docker.sock"} {
		assert.True(t, composespec.IsEngineSocket(p), p)
	}
	for _, p := range []string{"/", "/var/run", "/etc", "/srv/data"} {
		assert.False(t, composespec.IsEngineSocket(p), p)
	}
}

func TestRepo_DotEnvReservedKeys(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": "services:\n  web:\n    image: nginx\n",
		".env":               "COMPOSE_PROFILES=evil\nOK=1\n",
	})
	vs := validateRepo(t, root, "docker-compose.yml", "", nil)
	require.Equal(t, []string{"reserved_env"}, rulesOf(vs))
	assert.Contains(t, vs[0].Field, "COMPOSE_PROFILES")
}

func TestIsPlatformEnv(t *testing.T) {
	for _, k := range []string{"HOME", "PATH", "DOCKER_HOST", "XDG_RUNTIME_DIR", "DOCKER_CLI_PLUGIN_ORIGINAL_CLI_COMMAND", "OTEL_RESOURCE_ATTRIBUTES", "COMPOSE_FILE", "TOFT_EXEC"} {
		assert.True(t, composespec.IsPlatformEnv(k), k)
	}
	for _, k := range []string{"COMPOSE_PROJECT_NAME", "TAG", "OTEL_SERVICE_NAME", "home"} {
		assert.False(t, composespec.IsPlatformEnv(k), k)
	}
}

func TestIsReservedCLIEnv(t *testing.T) {
	for _, k := range []string{"DOCKER_CONFIG", "DOCKER_HOST", "COMPOSE_ENV_FILES", "PATH", "HOME", "LD_PRELOAD", "GIT_CONFIG_COUNT", "GIT_SSH_COMMAND", "SSH_AUTH_SOCK", "TOFT_EXEC"} {
		assert.True(t, composespec.IsReservedCLIEnv(k), k)
	}
	for _, k := range []string{"DATABASE_URL", "GIT_SHA", "NODE_ENV", "docker_host", "MY_PATH"} {
		assert.False(t, composespec.IsReservedCLIEnv(k), k)
	}
}

func TestViolationsError(t *testing.T) {
	err := &composespec.ViolationsError{Violations: []composespec.Violation{
		{Rule: composespec.RulePrivileged, Field: "services.a.privileged", Message: "no"},
		{Rule: composespec.RuleCapAdd, Field: "services.a.cap_add", Message: "no"},
	}}
	assert.Equal(t, "the deploy policy does not allow this: services.a.privileged: no (and 1 more)", err.Error())
	assert.Equal(t, composespec.ViolationCode, err.Body().Code)
}

func TestInspectLimits_MemoryFromTheFile(t *testing.T) {
	src := composespec.Source{
		Root: inlineRoot, ProjectName: "paas-test-12345678",
		Content: `services:
  db:
    image: postgres
    mem_limit: 512m
  app:
    image: app
    deploy:
      resources:
        limits:
          memory: 1g
  worker:
    image: worker
  cache:
    image: redis
    mem_limit: 256m
    deploy:
      resources:
        limits:
          memory: 256m
  off:
    image: x
    profiles: [never]
    mem_limit: 64m
`,
	}
	// compose-go v2.15.0 refuses distinct values for both, so the brief's
	// 256m vs 128m cannot load: that file is the compose-invalid path.
	distinct := src
	distinct.Content = "services:\n  cache:\n    image: redis\n    mem_limit: 256m\n    deploy: {resources: {limits: {memory: 128m}}}\n"
	dvs, _, dlimits, _ := composespec.InspectLimits(context.Background(), distinct)
	assert.Equal(t, []string{"compose_invalid"}, rulesOf(dvs))
	assert.Nil(t, dlimits)

	// Equal values load; compose runs the service with mem_limit.
	p, _, err := composespec.Load(context.Background(), src)
	require.NoError(t, err)
	t.Logf("cache: MemLimit=%d deploy.limits.memory=%d", p.Services["cache"].MemLimit, p.Services["cache"].Deploy.Resources.Limits.MemoryBytes)
	require.EqualValues(t, 256<<20, p.Services["cache"].MemLimit, "compose runs the cache with mem_limit")

	vs, services, limits, deployLimits := composespec.InspectLimits(context.Background(), src)
	assert.Empty(t, vs)
	assert.Equal(t, []string{"app", "cache", "db", "off", "worker"}, services)
	assert.Equal(t, map[string]int64{"db": 512, "app": 1024, "worker": 0, "cache": 256, "off": 64}, limits)
	assert.Equal(t, map[string]bool{"app": true, "cache": true}, deployLimits,
		"the services that declare deploy.resources.limits; mem_limit alone (db, off) is not one")

	_, svcs := composespec.Inspect(context.Background(), src)
	assert.Equal(t, services, svcs)
}

// A build a service gets from another file (extends, include) or keeps in
// a profile that is off is one of the stack's builds: a deploy gives each
// its build arguments by name, and one it missed would build without them.
func TestBuiltServicesFollowsExtendsIncludesAndProfiles(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"docker-compose.yml": `
include:
  - ./extra.yml
services:
  web:
    extends:
      file: base.yml
      service: base
  db:
    image: postgres:16
  tools:
    build: ./tools
    profiles: [debug]
`,
		"base.yml":  "services:\n  base:\n    build: .\n",
		"extra.yml": "services:\n  worker:\n    build:\n      context: ./worker\n",
	})
	built, err := composespec.BuiltServices(context.Background(), composespec.Source{Root: root, File: "docker-compose.yml", ProjectName: "paas-test-12345678"})
	require.NoError(t, err)
	assert.Equal(t, []string{"tools", "web", "worker"}, built)

	_, err = composespec.BuiltServices(context.Background(), composespec.Source{Root: root, File: "missing.yml", ProjectName: "paas-test-12345678"})
	assert.Error(t, err, "a file that can't be read has unknown builds")
}

// A URL's credentials are its userinfo and its query string: neither is
// shown, in a value or in the middle of a line a build printed.
func TestRedactURLSecrets(t *testing.T) {
	for in, want := range map[string]string{
		"https://ci:tok3n@git.example/x.git#main":                          "https://git.example/x.git#main",
		"https://git.example/x.tar.gz?token=tok3n":                         "https://git.example/x.tar.gz?…",
		"https://ci:tok3n@git.example/x.git?token=tok3n&ref=main#sub":      "https://git.example/x.git?…#sub",
		`Get "http://10.0.0.1/x.tgz?sig=tok3n": dial tcp: refused`:         `Get "http://10.0.0.1/x.tgz?…": dial tcp: refused`,
		"#2 [internal] load git source https://ci:tok3n@git.example/x.git": "#2 [internal] load git source https://git.example/x.git",
		"Is it up? yes: https://example.com/health":                        "Is it up? yes: https://example.com/health",
		"./app":                            "./app",
		"docker-image://alpine@sha256:abc": "docker-image://alpine@sha256:abc",
	} {
		assert.Equal(t, want, composespec.RedactURLSecrets(in))
	}
}
