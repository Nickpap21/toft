package deploypolicy

import "time"

// SetNow replaces the clock, for grace-period tests.
func (s *Service) SetNow(f func() time.Time) { s.now = f }

// VersionOf is what a grant must send for an exception as stored.
var VersionOf = versionOf

// SetAllowlistVersion stands in for a release whose allowlist changed.
func (s *Service) SetAllowlistVersion(v string) { s.allowlistVersion = v }

// AllowlistVersionForTest is the version s records.
func AllowlistVersionForTest(s *Service) string { return s.allowlistVersion }
