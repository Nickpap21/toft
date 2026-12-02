package domain

import "errors"

// The redirect rules' refusals (plan 2026-12-02-domain-redirects). That a
// target is the same service's, and that a target can't be deleted, the
// database holds too (0090).
var (
	ErrRedirectTargetInvalid = errors.New("a domain can only redirect to another domain of the same service")
	ErrRedirectWildcard      = errors.New("a wildcard can't redirect or be redirected to: it isn't one address")
	ErrRedirectTemporary     = errors.New("a temporary sslip.io name can't redirect or be redirected to: it is renamed when its service moves")
	ErrRedirectSelf          = errors.New("a domain can't redirect to itself")
	ErrRedirectLoop          = errors.New("the target redirects back to this domain")
	ErrRedirectChain         = errors.New("redirects don't chain: the target must serve the app, and a domain others redirect to can't redirect")
	ErrRedirectTarget        = errors.New("other domains redirect to this one: make them serve the app, or remove them, first")
)

// checkRedirect applies the rules to source redirecting to targetID, among
// the service's domains as they are; source.ID is "" when it isn't saved
// yet. A redirect goes one hop, to a name that serves the app.
func checkRedirect(source Domain, targetID string, domains []Domain) error {
	if IsWildcard(source.Hostname) {
		return ErrRedirectWildcard
	}
	if IsTemporary(source.Hostname) {
		return ErrRedirectTemporary
	}
	if source.ID != "" && targetID == source.ID {
		return ErrRedirectSelf
	}
	var target *Domain
	for i := range domains {
		if domains[i].ID == targetID {
			target = &domains[i]
		}
	}
	if target == nil {
		return ErrRedirectTargetInvalid
	}
	if IsWildcard(target.Hostname) {
		return ErrRedirectWildcard
	}
	if IsTemporary(target.Hostname) {
		return ErrRedirectTemporary
	}
	if target.RedirectTo != nil {
		if *target.RedirectTo == source.ID {
			return ErrRedirectLoop
		}
		return ErrRedirectChain
	}
	if source.ID != "" {
		for _, d := range domains {
			if d.RedirectTo != nil && *d.RedirectTo == source.ID {
				return ErrRedirectChain
			}
		}
	}
	return nil
}
