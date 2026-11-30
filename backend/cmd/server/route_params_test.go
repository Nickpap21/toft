package main

import (
	"strings"
	"testing"
)

// nonUUIDParams are the route parameters that hold no UUID, so
// middleware.CanonicalIDs must leave them as sent.
var nonUUIDParams = map[string]bool{
	"sha":   true,
	"key":   true,
	"token": true,
	"slug":  true,

	"issueNumber": true, // numbers
	"pullNumber":  true,
	"cycleNumber": true,
	"version":     true,
	"step":        true,

	"workspace": true, // git smart HTTP: /:workspace/:repo
	"repo":      true,
	"container": true, // a panel container's name
	"mount":     true, // a volume's mount name
}

// Every path parameter is either one CanonicalIDs rewrites (:id, or a name
// ending in ID) or a known non-UUID name. A new :serviceId or :project_id
// would reach its handler in whatever spelling the caller chose
// (GHSA-p74h-rj9c-xrm5), so it fails here until it's renamed or listed.
func TestRouteParamsAreCanonicalOrListed(t *testing.T) {
	for _, ri := range testRouter().Routes() {
		for _, seg := range strings.Split(ri.Path, "/") {
			if !strings.HasPrefix(seg, ":") && !strings.HasPrefix(seg, "*") {
				continue
			}
			name := seg[1:]
			if name == "id" || strings.HasSuffix(name, "ID") || nonUUIDParams[name] {
				continue
			}
			t.Errorf("%s %s: parameter %q is neither :id, nor a name ending in ID, nor in nonUUIDParams", ri.Method, ri.Path, name)
		}
	}
}
