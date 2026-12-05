package composespec

import (
	"encoding/csv"
	"fmt"
	"regexp"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// RuleUnreviewedValue: a value of a key with a reviewed set of values
// (private/plans/2026-12-02-compose-allowlist.md section 3.4) that is outside
// it and that no named rule owns. Report-only for now, like
// RuleUnreviewedKey; it has no grant: a new value is reviewed and added here.
const RuleUnreviewedValue Rule = "unreviewed_value"

// unreviewedValues reads the loaded project (the raw text may still hold
// ${…}), services of inactive profiles included. isolated is
// TOFT_APP_NETWORKS=isolated. A value a named rule owns is left to Check
// (or CheckAppNetworks), which refuses it unless an exception allows it: it
// is matched as the rule matches it, while an accepted value is matched
// exactly, as Docker reads it (" None" is a network's name to Docker).
func unreviewedValues(p *types.Project, isolated bool) []Violation {
	var vs []Violation
	add := func(service, field, val, accepted string) {
		vs = append(vs, Violation{Rule: RuleUnreviewedValue, Service: service, Field: field, Value: val,
			Message: fmt.Sprintf("Toft doesn't run %q here. Use %s", val, accepted)})
	}
	stack := map[string]bool{}
	for _, name := range sortedServiceNames(p) {
		stack[name] = true
	}
	ofStack := func(v string) bool {
		name, ok := strings.CutPrefix(v, types.ServicePrefix)
		return ok && stack[name]
	}
	for _, name := range sortedServiceNames(p) {
		s, ok := p.Services[name]
		if !ok {
			s = p.DisabledServices[name]
		}
		f := func(k string) string { return "services." + name + "." + k }

		for _, ns := range []struct{ field, val string }{
			{"pid", s.Pid}, {"ipc", s.Ipc}, {"uts", s.Uts}, {"userns_mode", s.UserNSMode}, {"cgroup", s.Cgroup},
		} {
			v := strings.ToLower(strings.TrimSpace(ns.val))
			switch {
			case v == "host", strings.HasPrefix(v, types.ContainerPrefix): // host_namespace, container_namespace
			case ns.val == "", ns.val == "private", ns.val == "shareable" && ns.field == "ipc", ofStack(ns.val):
			default:
				accepted := "private or service:<a service of this stack>, or leave it unset"
				if ns.field == "ipc" {
					accepted = "private, shareable or service:<a service of this stack>, or leave it unset"
				}
				add(name, f(ns.field), ns.val, accepted)
			}
		}

		mode := s.NetworkMode
		v := strings.ToLower(strings.TrimSpace(mode))
		switch {
		case v == "host", strings.HasPrefix(v, types.ContainerPrefix): // network_mode_host, container_namespace
		case isBuilderNetwork(v), networkIDPattern.MatchString(v): // reserved_name
		case isolated && v != "" && v != "none" && !strings.HasPrefix(strings.TrimSpace(mode), types.ServicePrefix): // app_network
		case mode == "", mode == "none", (mode == "bridge" || mode == "default") && !isolated, ofStack(mode):
		default:
			accepted := "none or service:<a service of this stack>, or leave it unset"
			if !isolated {
				accepted = "bridge, default, none or service:<a service of this stack>, or leave it unset"
			}
			add(name, f("network_mode"), mode, accepted)
		}
		if !reviewedRestart(s.Restart) {
			add(name, f("restart"), s.Restart, `"no", always, on-failure, on-failure:<retries> or unless-stopped`)
		}
		if !reviewedPullPolicy(s.PullPolicy) {
			add(name, f("pull_policy"), s.PullPolicy, "always, never, missing, build, refresh, daily, weekly or every_<duration>")
		}
		for _, dep := range sortedKeys(s.DependsOn) {
			switch c := s.DependsOn[dep].Condition; c {
			case "", types.ServiceConditionStarted, types.ServiceConditionHealthy, types.ServiceConditionCompletedSuccessfully:
			default:
				add(name, f("depends_on."+dep+".condition"), c, "service_started, service_healthy or service_completed_successfully")
			}
		}
		if s.Build != nil {
			for _, list := range []struct {
				name    string
				entries types.StringList
			}{{"cache_from", s.Build.CacheFrom}, {"cache_to", s.Build.CacheTo}} {
				for i, e := range list.entries {
					if !reviewedCache(e) {
						add(name, fmt.Sprintf("%s[%d]", f("build."+list.name), i), e, "type=registry, type=inline or an image reference")
					}
				}
			}
		}
	}
	for _, key := range sortedKeys(p.Networks) {
		nw := p.Networks[key]
		d := nw.Driver
		switch l := strings.ToLower(d); {
		case l == "host", l == "macvlan", l == "ipvlan": // network_mode_host
		case isolated && !bool(nw.External) && l != "" && l != "bridge": // app_network
		case d == "", d == "bridge":
		default:
			add("", "networks."+key+".driver", d, "bridge, or leave it unset")
		}
	}
	return vs
}

// reviewedCache reports whether a build cache entry is image references
// (no "=": buildx reads each CSV field as one) or, in buildx's CSV form, of
// type registry or inline. type=local stays with its rule (external_ref).
// buildx reads a line break as a character of a field, where encoding/csv
// would stop: an entry with one isn't reviewed.
func reviewedCache(e string) bool {
	if strings.Contains(strings.ToLower(e), "type=local") {
		return true
	}
	if strings.ContainsAny(e, "\r\n") {
		return false
	}
	if !strings.Contains(e, "=") {
		return true
	}
	fields, err := csv.NewReader(strings.NewReader(e)).Read()
	if err != nil {
		return false
	}
	typ := ""
	for _, field := range fields {
		k, v, _ := strings.Cut(field, "=")
		if strings.EqualFold(strings.TrimSpace(k), "type") {
			if typ != "" {
				return false
			}
			typ = strings.ToLower(strings.TrimSpace(v))
		}
	}
	return typ == "registry" || typ == "inline"
}

// reviewedRestart: Compose's restart policies.
func reviewedRestart(r string) bool {
	switch r {
	case "", types.RestartPolicyNo, types.RestartPolicyAlways, types.RestartPolicyOnFailure, types.RestartPolicyUnlessStopped:
		return true
	}
	n, ok := strings.CutPrefix(r, types.RestartPolicyOnFailure+":")
	return ok && retriesPattern.MatchString(n)
}

var retriesPattern = regexp.MustCompile(`^[0-9]+$`)

// everyPattern is compose-spec.json's pull_policy every_<duration>.
var everyPattern = regexp.MustCompile(`^every_([0-9]+[wdhms])+$`)

// reviewedPullPolicy: Compose's pull policies (compose-go reads
// if_not_present as missing).
func reviewedPullPolicy(p string) bool {
	switch p {
	case "", types.PullPolicyAlways, types.PullPolicyNever, types.PullPolicyMissing, types.PullPolicyBuild,
		types.PullPolicyRefresh, "daily", "weekly":
		return true
	}
	return everyPattern.MatchString(p)
}
