package composespec

import (
	"fmt"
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
// TOFT_APP_NETWORKS=isolated. A value a named rule owns
// is left to Check, which refuses it unless an exception allows it.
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
			case v == "", v == "private", v == "shareable" && ns.field == "ipc", ofStack(strings.TrimSpace(ns.val)):
			default:
				accepted := "private or service:<a service of this stack>, or leave it unset"
				if ns.field == "ipc" {
					accepted = "private, shareable or service:<a service of this stack>, or leave it unset"
				}
				add(name, f(ns.field), ns.val, accepted)
			}
		}

		v := strings.ToLower(strings.TrimSpace(s.NetworkMode))
		switch {
		case v == "host", strings.HasPrefix(v, types.ContainerPrefix): // network_mode_host, container_namespace
		case isBuilderNetwork(v), networkIDPattern.MatchString(v): // reserved_name
		case v == "", v == "none", v == "bridge" && !isolated, ofStack(strings.TrimSpace(s.NetworkMode)):
		default:
			accepted := "none or service:<a service of this stack>, or leave it unset"
			if !isolated {
				accepted = "bridge, none or service:<a service of this stack>, or leave it unset"
			}
			add(name, f("network_mode"), s.NetworkMode, accepted)
		}
	}
	for _, key := range sortedKeys(p.Networks) {
		switch d := p.Networks[key].Driver; strings.ToLower(d) {
		case "host", "macvlan", "ipvlan": // network_mode_host
		case "", "bridge":
		default:
			add("", "networks."+key+".driver", d, "bridge, or leave it unset")
		}
	}
	return vs
}
