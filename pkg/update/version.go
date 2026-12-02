package update

import "github.com/drewkidwell/mads/pkg/buildinfo"

// IsRelease reports whether v names a release build, one that updates apply
// to: stamped, not "-dirty" (active work, decision 7) and a version number.
// A dev checkout, an unstamped build and a dirty build are not.
func IsRelease(v string) bool {
	if v == "" || v == buildinfo.Unstamped || buildinfo.IsDirty(v) {
		return false
	}
	_, err := parseSemver(v)
	return err == nil
}

// CompareVersions orders two release versions, -1, 0 or 1 for a older than,
// equal to, or newer than b, with the same rules CheckNotOlder uses.
func CompareVersions(a, b string) (int, error) {
	x, err := parseSemver(a)
	if err != nil {
		return 0, err
	}
	y, err := parseSemver(b)
	if err != nil {
		return 0, err
	}
	return x.cmp(y), nil
}
