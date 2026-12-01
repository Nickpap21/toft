package composespec

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/Nickpap21/toft/backend/internal/builder"
)

// ReservedLabelPrefixes are label key prefixes only the platform may set.
var ReservedLabelPrefixes = []string{"paas.", "traefik.", "com.docker.compose."}

// ReservedContainerNamePrefixes are the container name prefixes the
// platform uses: paas- for its own containers (paas-postgres, paas-traefik,
// ...) and for every service's, buildx_buildkit_ for its builders', toft
// for the rest (toft-migrate-<deployment>, ...).
var ReservedContainerNamePrefixes = []string{"paas-", "buildx_buildkit_", "toft"}

// containerNamePattern is Docker's own pattern for a container's name.
// Docker also takes one leading "/" and drops it, so a name is compared
// with the reserved prefixes only once it is written as Docker keeps it.
var containerNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)

// isBuilderNetwork reports whether name is the network of one of the
// platform's builders. A container on it would be held to a build's
// firewall rules and could pass for the builder.
func isBuilderNetwork(name string) bool {
	n := strings.TrimSpace(name)
	return strings.EqualFold(n, builder.Trusted.Name) || strings.EqualFold(n, builder.Untrusted.Name)
}

// networkIDPattern is what Docker can read as a network's ID or the start
// of one. Docker takes an ID wherever it takes a network's name, so a name
// of this shape is never compared with the reserved ones: it is refused.
var networkIDPattern = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

// bridgeNameOpt is the driver option that names a network's bridge
// interface on the host. The platform's own bridges start with "toft-",
// and the host firewall knows the builders' by that name.
const bridgeNameOpt = "com.docker.network.bridge.name"

// IsReservedLabel reports whether key is a label only the platform may set.
// The comparison ignores case and surrounding space.
func IsReservedLabel(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, p := range ReservedLabelPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// engineSocketNames are file names of container engine API sockets.
var engineSocketNames = map[string]bool{
	"docker.sock":     true,
	"containerd.sock": true,
	"podman.sock":     true,
	"buildkitd.sock":  true,
	"crio.sock":       true,
	"dockershim.sock": true,
}

// engineSocketDirs are directories that hold an engine socket and nothing a
// container needs.
var engineSocketDirs = map[string]bool{
	"/var/run/docker":     true,
	"/run/docker":         true,
	"/var/run/containerd": true,
	"/run/containerd":     true,
	"/run/podman":         true,
	"/var/run/podman":     true,
	"/run/buildkit":       true,
}

// IsEngineSocket reports whether a host path is a container engine socket or
// a directory that exists to hold one.
func IsEngineSocket(p string) bool {
	clean := path.Clean(filepath.ToSlash(p))
	if engineSocketNames[path.Base(clean)] {
		return true
	}
	return engineSocketDirs[clean]
}

// hostMountRule classifies a host path that is mounted into a container.
func hostMountRule(p string) Rule {
	if IsEngineSocket(p) {
		return RuleDockerSocket
	}
	return RuleHostBindMount
}

// namespacedSysctl reports whether Docker accepts the sysctl as namespaced
// (it applies to the container only). Docker refuses the others anyway; they
// are reported so the message names the field.
func namespacedSysctl(key string) bool {
	switch {
	case strings.HasPrefix(key, "net."),
		strings.HasPrefix(key, "fs.mqueue."),
		strings.HasPrefix(key, "kernel.shm"),
		strings.HasPrefix(key, "kernel.msg"),
		key == "kernel.sem":
		return true
	}
	return false
}

// fileLogOptions are the log options that name no destination: json-file's
// and local's own, and the ones every driver takes.
var fileLogOptions = []string{"max-size", "max-file", "compress", "labels", "labels-regex", "env", "env-regex", "tag", "mode", "max-buffer-size"}

// allowedSecurityOpt reports whether a security_opt entry only tightens the
// container. Everything else (seccomp, apparmor and SELinux label overrides,
// systempaths=unconfined) can loosen it.
func allowedSecurityOpt(opt string) bool {
	o := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(opt), "=", ":"))
	return o == "no-new-privileges" || o == "no-new-privileges:true"
}

// Check inspects a loaded project and returns every violation, sorted by
// field. root is the Source.Root the project was loaded from: paths inside it
// are the deployment's own files.
func Check(p *types.Project, root string) []Violation {
	if p == nil {
		return nil
	}
	c := checker{root: filepath.Clean(root), project: p}
	for _, name := range sortedServiceNames(p) {
		svc, ok := p.Services[name]
		if !ok {
			svc = p.DisabledServices[name]
		}
		c.service(svc)
	}
	c.volumes()
	c.networks()
	c.fileObjects("secrets", secretsAsFiles(p.Secrets))
	c.buildSecrets()
	c.fileObjects("configs", configsAsFiles(p.Configs))
	sort.SliceStable(c.out, func(i, j int) bool { return c.out[i].Field < c.out[j].Field })
	return c.out
}

func sortedServiceNames(p *types.Project) []string {
	names := make([]string, 0, len(p.Services)+len(p.DisabledServices))
	for n := range p.Services {
		names = append(names, n)
	}
	for n := range p.DisabledServices {
		if _, dup := p.Services[n]; !dup {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

type checker struct {
	root    string
	project *types.Project
	out     []Violation
}

func (c *checker) add(rule Rule, service, field, format string, args ...any) {
	c.addValue(rule, service, field, "", format, args...)
}

// addValue adds a violation with the offending value; a grantable rule's
// violations need one (K3).
func (c *checker) addValue(rule Rule, service, field, value, format string, args ...any) {
	c.out = append(c.out, Violation{Rule: rule, Service: service, Field: field, Message: fmt.Sprintf(format, args...),
		Value: value, Image: c.image(service)})
}

// image is what a compose service runs: its image, or its build context
// and Dockerfile relative to the project (the clone's directory changes
// with every deploy). "" outside a service.
func (c *checker) image(service string) string {
	if service == "" {
		return ""
	}
	s, ok := c.project.Services[service]
	if !ok {
		s = c.project.DisabledServices[service]
	}
	if s.Image != "" || s.Build == nil {
		return s.Image
	}
	return "build " + c.relative(s.Build.Context) + " " + c.relative(s.Build.Dockerfile)
}

func (c *checker) relative(p string) string {
	if c.inside(p) {
		if rel, err := filepath.Rel(c.root, p); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return p
}

// asJSON renders a structured value (a GPU request, a provider) the same
// way every time: struct fields in order, map keys sorted.
func asJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func (c *checker) inside(p string) bool {
	return filepath.IsAbs(p) && Within(c.root, p)
}

func (c *checker) service(s types.ServiceConfig) {
	n := s.Name
	f := func(field string) string { return "services." + n + "." + field }

	if s.Privileged {
		c.addValue(RulePrivileged, n, f("privileged"), "true", "privileged containers are not allowed")
	}
	if len(s.CapAdd) > 0 {
		c.addValue(RuleCapAdd, n, f("cap_add"), strings.Join(s.CapAdd, ", "), "adding capabilities is not allowed (%s)", strings.Join(s.CapAdd, ", "))
	}
	if len(s.GroupAdd) > 0 {
		c.addValue(RuleGroupAdd, n, f("group_add"), strings.Join(s.GroupAdd, ", "), "adding supplementary groups is not allowed (%s); a host group ID can unlock host files and devices", strings.Join(s.GroupAdd, ", "))
	}
	if len(s.Devices) > 0 {
		devices := make([]string, len(s.Devices))
		for i, d := range s.Devices {
			devices[i] = strings.TrimSuffix(d.Source+":"+d.Target+":"+d.Permissions, ":")
		}
		c.addValue(RuleDevices, n, f("devices"), strings.Join(devices, ", "), "host devices are not allowed")
	}
	if len(s.DeviceCgroupRules) > 0 {
		c.addValue(RuleDevices, n, f("device_cgroup_rules"), strings.Join(s.DeviceCgroupRules, ", "), "device cgroup rules are not allowed")
	}
	if len(s.Gpus) > 0 {
		c.addValue(RuleDevices, n, f("gpus"), asJSON(s.Gpus), "GPU devices are not allowed")
	}
	if s.Deploy != nil && s.Deploy.Resources.Reservations != nil && len(s.Deploy.Resources.Reservations.Devices) > 0 {
		c.addValue(RuleDevices, n, f("deploy.resources.reservations.devices"), asJSON(s.Deploy.Resources.Reservations.Devices), "device reservations are not allowed")
	}

	for field, val := range map[string]string{"pid": s.Pid, "ipc": s.Ipc, "uts": s.Uts, "userns_mode": s.UserNSMode, "cgroup": s.Cgroup} {
		v := strings.ToLower(strings.TrimSpace(val))
		switch {
		case v == "host":
			c.addValue(RuleHostNamespace, n, f(field), val, "the host %s namespace is not allowed", field)
		case strings.HasPrefix(v, types.ContainerPrefix):
			c.addValue(RuleContainerNamespace, n, f(field), val, "joining another container's namespace is not allowed (%s)", val)
		}
	}
	for field, val := range map[string]string{"network_mode": s.NetworkMode, "net": s.Net} {
		v := strings.ToLower(strings.TrimSpace(val))
		switch {
		case v == "host":
			c.addValue(RuleNetworkModeHost, n, f(field), val, "host networking is not allowed")
		case strings.HasPrefix(v, types.ContainerPrefix):
			c.addValue(RuleContainerNamespace, n, f(field), val, "joining another container's network is not allowed (%s)", val)
		case isBuilderNetwork(v):
			c.add(RuleReservedName, n, f(field), "the network %q is reserved for the platform's builders", val)
		case networkIDPattern.MatchString(v):
			c.add(RuleReservedName, n, f(field), "%q reads as a network's ID: a network is given by its name", val)
		}
	}
	for i, vf := range s.VolumesFrom {
		if strings.HasPrefix(strings.TrimSpace(vf), types.ContainerPrefix) {
			c.addValue(RuleContainerNamespace, n, fmt.Sprintf("%s[%d]", f("volumes_from"), i), vf, "mounting another container's volumes is not allowed (%s)", vf)
		}
	}

	if s.Runtime != "" {
		c.addValue(RuleRuntime, n, f("runtime"), s.Runtime, "runtime overrides are not allowed (%s)", s.Runtime)
	}
	if s.Isolation != "" && s.Isolation != "default" {
		c.addValue(RuleRuntime, n, f("isolation"), s.Isolation, "isolation overrides are not allowed (%s)", s.Isolation)
	}
	for i, opt := range s.SecurityOpt {
		if !allowedSecurityOpt(opt) {
			c.addValue(RuleSecurityOpt, n, fmt.Sprintf("%s[%d]", f("security_opt"), i), opt, "security_opt %q is not allowed; only no-new-privileges is", opt)
		}
	}
	for _, key := range sortedKeys(s.Sysctls) {
		if !namespacedSysctl(key) {
			c.addValue(RuleSysctls, n, f("sysctls."+key), key+"="+s.Sysctls[key], "non-namespaced sysctls are not allowed")
		}
	}
	if s.CgroupParent != "" {
		c.addValue(RuleCgroupParent, n, f("cgroup_parent"), s.CgroupParent, "cgroup_parent is not allowed")
	}
	if s.Logging != nil {
		switch s.Logging.Driver {
		case "":
			// No driver named is the server's default one, which an
			// operator may have set to one that ships logs: only options
			// that name no destination pass.
			for _, k := range sortedKeys(s.Logging.Options) {
				if !slices.Contains(fileLogOptions, k) {
					c.addValue(RuleLogDriver, n, f("logging.options"), " "+asJSON(s.Logging.Options), "log option %q with no driver named goes to the server's default log driver", k)
					break
				}
			}
		case "json-file", "local", "none":
		default:
			// The daemon ships the logs from the server's network: the value
			// is the driver and every option, so a grant for one address
			// doesn't cover another.
			c.addValue(RuleLogDriver, n, f("logging.driver"), s.Logging.Driver+" "+asJSON(s.Logging.Options), "log driver %q sends the service's logs from the server's network", s.Logging.Driver)
		}
	}
	if s.UseAPISocket {
		c.addValue(RuleDockerSocket, n, f("use_api_socket"), "true", "use_api_socket exposes the Docker API to the container")
	}
	if s.Provider != nil {
		c.addValue(RuleHostExec, n, f("provider"), asJSON(s.Provider), "provider services run a program on the host (%s)", s.Provider.Type)
	}
	for _, hooks := range []struct {
		name  string
		hooks []types.ServiceHook
	}{{"pre_start", s.PreStart}, {"post_start", s.PostStart}, {"pre_stop", s.PreStop}} {
		for i, h := range hooks.hooks {
			if h.Privileged {
				c.addValue(RulePrivileged, n, fmt.Sprintf("%s[%d].privileged", f(hooks.name), i), asJSON(h.Command), "privileged hooks are not allowed")
			}
		}
	}

	if s.ContainerName != "" && !containerNamePattern.MatchString(s.ContainerName) {
		c.add(RuleReservedName, n, f("container_name"), "container name %q is not allowed: a name is letters, digits, '_', '.' and '-', starting with a letter or a digit", s.ContainerName)
	} else {
		for _, prefix := range ReservedContainerNamePrefixes {
			if strings.HasPrefix(strings.ToLower(s.ContainerName), prefix) {
				c.add(RuleReservedName, n, f("container_name"), "container names starting with %q are reserved for the platform", prefix)
				break
			}
		}
	}
	c.labels(n, f("labels"), s.Labels)
	if s.Deploy != nil {
		c.labels(n, f("deploy.labels"), s.Deploy.Labels)
	}

	for i, v := range s.Volumes {
		c.serviceVolume(n, fmt.Sprintf("%s[%d]", f("volumes"), i), v)
	}
	for i, ef := range s.EnvFiles {
		if ef.Path != "" && !c.inside(ef.Path) {
			c.add(RuleExternalRef, n, fmt.Sprintf("%s[%d]", f("env_file"), i), "env file %s is outside the project", ef.Path)
		}
	}
	if s.Extends != nil && s.Extends.File != "" && !c.inside(s.Extends.File) {
		c.add(RuleExternalRef, n, f("extends.file"), "extends file %s is outside the project", s.Extends.File)
	}
	if s.Build != nil {
		c.build(n, f("build"), s.Build)
	}
}

func (c *checker) labels(service, field string, labels types.Labels) {
	for _, key := range sortedKeys(labels) {
		if !IsReservedLabel(key) {
			continue
		}
		msg := "label %q is reserved for the platform (paas.*, traefik.* and com.docker.compose.* cannot be set)"
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(key)), "traefik.") {
			msg += "; the platform routes the service's domains itself: choose the compose service and port under Settings → Domain Routing, and remove the traefik.* labels"
		}
		c.add(RuleReservedLabel, service, field+"."+key, msg, key)
	}
}

func (c *checker) serviceVolume(service, field string, v types.ServiceVolumeConfig) {
	switch v.Type {
	case types.VolumeTypeBind:
		if c.inside(v.Source) {
			// The deployment's own files (a config shipped in the repo).
			// ScanRepo has already refused symlinks that leave the repo.
			return
		}
		rule := hostMountRule(v.Source)
		value := v.Source + " → " + v.Target
		if rule == RuleDockerSocket {
			c.addValue(rule, service, field, value, "mounting the container engine socket (%s) is not allowed", v.Source)
			return
		}
		c.addValue(rule, service, field, value, "bind-mounting host path %s is not allowed", v.Source)
	case types.VolumeTypeVolume, types.VolumeTypeTmpfs, types.VolumeTypeImage, "":
		// Named, anonymous and tmpfs volumes. Named volumes are checked
		// where they are declared (top-level volumes).
	default:
		c.addValue(RuleHostBindMount, service, field, v.Type+" "+v.Source+" → "+v.Target, "volume type %q is not allowed", v.Type)
	}
}

func (c *checker) build(service, field string, b *types.BuildConfig) {
	// docker compose hands the build to bake, which evaluates ${...} in
	// these fields after this check has read it as text: "${".."}" is one
	// folder name here and the parent folder there.
	paths := map[string]string{field + ".context": b.Context, field + ".dockerfile": b.Dockerfile}
	for name, v := range b.AdditionalContexts {
		paths[field+".additional_contexts."+name] = v
	}
	for _, f := range sortedKeys(paths) {
		if strings.Contains(paths[f], "${") {
			c.add(RuleExternalRef, service, f, "%s holds ${...}, which the build would evaluate after this check", paths[f])
		}
	}
	localContext := ""
	if b.Context != "" && !strings.Contains(b.Context, "://") && !isRemoteContext(b.Context) {
		localContext = b.Context
		if !c.inside(b.Context) {
			c.add(RuleExternalRef, service, field+".context", "build context %s is outside the project", b.Context)
		}
	} else if b.Context != "" {
		c.remoteBuild(service, field+".context", "build context", b.Context)
	}
	if strings.Contains(b.Dockerfile, "://") {
		c.remoteBuild(service, field+".dockerfile", "Dockerfile", b.Dockerfile)
	} else if b.Dockerfile != "" {
		df := b.Dockerfile
		if !filepath.IsAbs(df) && localContext != "" {
			df = filepath.Join(localContext, df)
		}
		if (filepath.IsAbs(df) && !c.inside(df)) || (!filepath.IsAbs(df) && hasDotDot(df)) {
			c.add(RuleExternalRef, service, field+".dockerfile", "Dockerfile %s is outside the project", b.Dockerfile)
		}
	}
	for _, name := range sortedKeys(b.AdditionalContexts) {
		v := b.AdditionalContexts[name]
		// docker-image:// names a base image, as FROM does.
		if strings.HasPrefix(v, types.ServicePrefix) || strings.HasPrefix(v, "docker-image://") {
			continue
		}
		if strings.Contains(v, "://") || isRemoteContext(v) {
			c.remoteBuild(service, field+".additional_contexts."+name, "build context", v)
			continue
		}
		if !c.inside(v) {
			c.add(RuleExternalRef, service, field+".additional_contexts."+name, "build context %s is outside the project", v)
		}
	}
	for i, key := range b.SSH {
		if key.Path == "" {
			continue
		}
		if (filepath.IsAbs(key.Path) && !c.inside(key.Path)) || (!filepath.IsAbs(key.Path) && hasDotDot(key.Path)) {
			c.add(RuleExternalRef, service, fmt.Sprintf("%s.ssh[%d]", field, i), "SSH key %s is outside the project", key.Path)
		}
	}
	for _, list := range []struct {
		name    string
		entries types.StringList
	}{{"cache_from", b.CacheFrom}, {"cache_to", b.CacheTo}} {
		for i, e := range list.entries {
			if strings.Contains(strings.ToLower(e), "type=local") {
				c.add(RuleExternalRef, service, fmt.Sprintf("%s.%s[%d]", field, list.name, i), "local build caches read and write host paths")
			}
		}
	}
	if b.Privileged {
		c.addValue(RulePrivileged, service, field+".privileged", "true", "privileged builds are not allowed")
	}
	for i, ent := range b.Entitlements {
		e := strings.ToLower(strings.TrimSpace(ent))
		if e == "network.host" {
			c.addValue(RuleNetworkModeHost, service, fmt.Sprintf("%s.entitlements[%d]", field, i), ent, "host networking during the build is not allowed")
		} else {
			c.addValue(RulePrivileged, service, fmt.Sprintf("%s.entitlements[%d]", field, i), ent, "build entitlement %q is not allowed", ent)
		}
	}
	if strings.EqualFold(strings.TrimSpace(b.Network), "host") {
		c.addValue(RuleNetworkModeHost, service, field+".network", b.Network, "host networking during the build is not allowed")
	}
	if b.Isolation != "" && b.Isolation != "default" {
		c.addValue(RuleRuntime, service, field+".isolation", b.Isolation, "isolation overrides are not allowed (%s)", b.Isolation)
	}
	c.labels(service, field+".labels", b.Labels)
}

// remoteBuild raises remote_build_context for a context or Dockerfile the
// builder fetches itself, from a git or http address. The value an exception
// pins is the URL as written, with any token in it. Every other scheme is
// refused: cwd:// and oci-layout:// name files on the server the build runs
// on, and one nobody knows is not let through.
func (c *checker) remoteBuild(service, field, what, url string) {
	if !isRemoteContext(url) {
		c.add(RuleExternalRef, service, field, "%s %s is read from outside the repository", what, url)
		return
	}
	c.addValue(RuleRemoteBuildContext, service, field, url, "%s %s is fetched by the builder, not taken from the repository", what, url)
}

// urlUserinfo is the userinfo of a URL's authority, up to its last "@";
// urlQuery a URL up to its query string, and that query string.
var (
	urlUserinfo = regexp.MustCompile(`[A-Za-z0-9+.-]*://[^/?#\s]*@`)
	urlQuery    = regexp.MustCompile(`(://[^\s?#"']*\?)[^\s#"']+`)
)

// RedactURLSecrets is s with what a URL in it carries of a credential
// removed, for showing: its userinfo and its query string
// (https://user:token@host/x.git?key=1 becomes https://host/x.git?…).
func RedactURLSecrets(s string) string {
	s = urlUserinfo.ReplaceAllStringFunc(s, func(m string) string {
		scheme, _, _ := strings.Cut(m, "://")
		if scheme == "docker-image" {
			return m // alpine@sha256:... is a digest, not a login
		}
		return scheme + "://"
	})
	return urlQuery.ReplaceAllString(s, "$1…")
}

// buildSecrets refuses a build's secret that is a variable the build tools
// read as a setting (isBuildEnv): compose starts the build with each such
// secret in the build's own environment, under the variable's name. A
// variable of RunEnv is fileObjects' to refuse, for a build or not.
func (c *checker) buildSecrets() {
	used := map[string]bool{}
	for _, services := range []types.Services{c.project.Services, c.project.DisabledServices} {
		for _, svc := range services {
			if svc.Build == nil {
				continue
			}
			for _, s := range svc.Build.Secrets {
				used[s.Source] = true
			}
		}
	}
	for _, name := range sortedKeys(used) {
		if v := c.project.Secrets[name].Environment; v != "" && isBuildEnv(v) && !slices.Contains(RunEnv, v) {
			c.add(RuleReservedEnv, "", "secrets."+name+".environment",
				"%s is a setting of the build tools and cannot be a build's secret under that name", v)
		}
	}
}

// networkVolumeTypes are the local driver's network share types. The host
// mounts the share, as root and from its own network: an operator grants
// each one (volume_driver). tmpfs is the only other type a stack may name
// freely; any other mounts a device or directories of the host itself.
var networkVolumeTypes = map[string]bool{"nfs": true, "nfs4": true, "cifs": true, "smb3": true}

// volumeSource is what a volume mounts, which an exception pins: its driver
// and every driver option, as JSON so no option's text reads as another's.
func volumeSource(v types.VolumeConfig) string {
	return firstNonEmpty(v.Driver, "local") + " " + asJSON(v.DriverOpts)
}

// passwordOption is an option that holds a password: cifs's names, which
// volume plugins use too.
const passwordOption = `pass(?:word2?)?`

// mountPassword is a share's password in a mount's options: up to the next
// comma, where a doubled comma is the kernel's escape for one inside it.
var (
	mountPassword     = regexp.MustCompile(`(?i)(?:^|,)` + passwordOption + `=(?:[^,]|,,)*`)
	passwordOptionKey = regexp.MustCompile(`(?i)^` + passwordOption + `$`)
)

// RedactVolumeSource is a volumeSource value with its passwords replaced by
// mask, for showing: a driver option of that name (a plugin's), and one
// among the mount options in "o". Any other value comes back as it is.
func RedactVolumeSource(value, mask string) string {
	driver, opts, ok := strings.Cut(value, " ")
	var m map[string]string
	if !ok || json.Unmarshal([]byte(opts), &m) != nil {
		return value
	}
	for k, v := range m {
		if passwordOptionKey.MatchString(k) {
			m[k] = mask
		} else if k == "o" {
			m[k] = mountPassword.ReplaceAllStringFunc(v, func(opt string) string {
				name, _, _ := strings.Cut(opt, "=")
				return name + "=" + mask
			})
		}
	}
	return driver + " " + asJSON(m)
}

func (c *checker) volumes() {
	for _, name := range sortedKeys(c.project.Volumes) {
		v := c.project.Volumes[name]
		field := "volumes." + name
		if v.External {
			c.addValue(RuleExternalVolume, "", field+".external", firstNonEmpty(v.Name, name), "external volumes can hold another stack's data (%s)", firstNonEmpty(v.Name, name))
		} else if own := c.project.Name + "_" + name; v.Name != "" && v.Name != own {
			// An explicit name reuses whatever volume already has it, as
			// external: true would (compose only warns).
			c.addValue(RuleExternalVolume, "", field+".name", v.Name, "volume name %q is outside this project (it would be %q); an explicit name can reuse another stack's volume", v.Name, own)
		}
		driver := strings.ToLower(v.Driver)
		if driver == "" || driver == "local" {
			device := v.DriverOpts["device"]
			o := strings.ToLower(v.DriverOpts["o"])
			typ := strings.ToLower(v.DriverOpts["type"])
			switch {
			case typ != "" && typ != "none" && typ != "tmpfs" && !networkVolumeTypes[typ]:
				// The local driver mounts device as this filesystem type on
				// the host, as root: a host disk (ext4, xfs, btrfs...) or an
				// overlay of host directories, which a container then reads
				// and writes like any volume. Whatever o holds: "bind" in it
				// may be part of a path, which is no bind option to Docker.
				// The value is the whole source: an exception for one disk
				// must not cover another.
				c.addValue(RuleHostBindMount, "", field+".driver_opts.type", volumeSource(v), "volume type %q can mount a host disk or host directories; a volume's type may be tmpfs, or nfs or cifs with an operator's exception", v.DriverOpts["type"])
			case device != "" && (strings.Contains(o, "bind") || typ == "none" || typ == ""):
				if !c.inside(device) {
					rule := hostMountRule(device)
					c.addValue(rule, "", field+".driver_opts.device", device, "a volume backed by host path %s is a bind mount", device)
				}
			}
			// Beside the bind check, not instead of it: an exception for the
			// share must not also cover "o: bind" of a host path.
			if networkVolumeTypes[typ] {
				c.addValue(RuleVolumeDriver, "", field+".driver_opts.type", volumeSource(v), "volume type %q mounts a network share on the server's host, from the server's network", v.DriverOpts["type"])
			}
		} else {
			// A volume plugin runs on the host with the engine's trust: what
			// it mounts, and from where, is the plugin's to decide.
			c.addValue(RuleVolumeDriver, "", field+".driver", volumeSource(v), "volume driver %q is a plugin that runs on the server's host", v.Driver)
		}
		for _, key := range sortedKeys(v.Labels) {
			if IsReservedLabel(key) {
				c.add(RuleReservedLabel, "", field+".labels."+key, "label %q is reserved for the platform", key)
			}
		}
	}
}

func (c *checker) networks() {
	for _, name := range sortedKeys(c.project.Networks) {
		nw := c.project.Networks[name]
		field := "networks." + name
		driver := strings.ToLower(nw.Driver)
		switch {
		case strings.EqualFold(nw.Name, "host") || (bool(nw.External) && nw.Name == "" && strings.EqualFold(name, "host")):
			c.addValue(RuleNetworkModeHost, "", field, firstNonEmpty(nw.Name, name), "attaching to the host network is not allowed")
		case driver == "host" || driver == "macvlan" || driver == "ipvlan":
			c.addValue(RuleNetworkModeHost, "", field+".driver", nw.Driver, "network driver %q attaches to the host's network", nw.Driver)
		}
		if nwName := firstNonEmpty(nw.Name, name); isBuilderNetwork(nwName) {
			c.add(RuleReservedName, "", field, "the network %q is reserved for the platform's builders", nwName)
		} else if n := strings.ToLower(strings.TrimSpace(nwName)); len(n) == 64 && networkIDPattern.MatchString(n) {
			c.add(RuleReservedName, "", field, "%q reads as a network's ID: a network is given by its name", nwName)
		}
		if bridge := nw.DriverOpts[bridgeNameOpt]; strings.HasPrefix(strings.ToLower(strings.TrimSpace(bridge)), "toft-") {
			c.add(RuleReservedName, "", field+".driver_opts."+bridgeNameOpt, "bridge names starting with %q are reserved for the platform", "toft-")
		}
		for _, key := range sortedKeys(nw.Labels) {
			if IsReservedLabel(key) {
				c.add(RuleReservedLabel, "", field+".labels."+key, "label %q is reserved for the platform", key)
			}
		}
	}
}

type fileObject struct {
	file, env string
	labels    types.Labels
}

func secretsAsFiles(m types.Secrets) map[string]fileObject {
	out := make(map[string]fileObject, len(m))
	for k, v := range m {
		out[k] = fileObject{file: v.File, env: v.Environment, labels: v.Labels}
	}
	return out
}

func configsAsFiles(m types.Configs) map[string]fileObject {
	out := make(map[string]fileObject, len(m))
	for k, v := range m {
		out[k] = fileObject{file: v.File, env: v.Environment, labels: v.Labels}
	}
	return out
}

// fileObjects checks top-level secrets and configs: a file source is a bind
// mount of that host file into the container, and a variable compose runs
// with (RunEnv) as the source is the platform's own value in the
// container's file.
func (c *checker) fileObjects(kind string, objs map[string]fileObject) {
	for _, name := range sortedKeys(objs) {
		o := objs[name]
		field := kind + "." + name
		if o.file != "" && !c.inside(o.file) {
			rule := hostMountRule(o.file)
			c.addValue(rule, "", field+".file", o.file, "%s file %s is outside the project", strings.TrimSuffix(kind, "s"), o.file)
		}
		if slices.Contains(RunEnv, o.env) {
			c.add(RuleReservedEnv, "", field+".environment",
				"%s is a variable docker compose runs with, the platform's own, and cannot be a %s's source", o.env, strings.TrimSuffix(kind, "s"))
		}
		for _, key := range sortedKeys(o.labels) {
			if IsReservedLabel(key) {
				c.add(RuleReservedLabel, "", field+".labels."+key, "label %q is reserved for the platform", key)
			}
		}
	}
}

// isRemoteContext mirrors compose-go's test for git and HTTP build contexts.
func isRemoteContext(v string) bool {
	for _, prefix := range []string{"https://", "http://", "git://", "ssh://", "github.com/", "git@"} {
		if strings.HasPrefix(v, prefix) {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
