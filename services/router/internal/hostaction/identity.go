package hostaction

import (
	"net/http"
	"slices"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
)

// Identify is who is asking: the paired device whose request the Mesh
// Service relayed (it names the device), or this device's user. False for a
// relayed request that names no device, which the caller must refuse (403).
func Identify(r *http.Request) (Starter, bool) {
	node, relayed := dataclient.MeshRelay(r.Context())
	if !relayed {
		return Starter{}, true
	}
	fp, ok := dataclient.MeshDevice(r.Context())
	if !ok {
		return Starter{}, false
	}
	return Starter{Device: fp, Name: node}, true
}

// RelayedLevel is the effective grant level of the device a relayed request
// came from (the Mesh Service's contracts.MeshLevelHeader), and whether the
// request was relayed at all. An unreadable level is GrantNone.
func RelayedLevel(r *http.Request) (contracts.GrantLevel, bool) {
	if _, relayed := dataclient.MeshRelay(r.Context()); !relayed {
		return contracts.GrantNone, false
	}
	l := contracts.GrantLevel(r.Header.Get(contracts.MeshLevelHeader))
	if !l.Valid() {
		l = contracts.GrantNone
	}
	return l, true
}

// HasLevel reports whether r's caller may do what needs: this device's own
// user always may; a relayed device only at or above need.
func HasLevel(r *http.Request, need contracts.GrantLevel) bool {
	level, relayed := RelayedLevel(r)
	return !relayed || levelRank(level) >= levelRank(need)
}

// levelRank orders levels; none (and anything unknown) is below view.
func levelRank(l contracts.GrantLevel) int { return slices.Index(contracts.GrantLevels, l) }
