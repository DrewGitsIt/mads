package mesh

import (
	"context"
	"testing"

	"github.com/drewkidwell/mads/pkg/buildinfo"
)

// A peer's stamped version rides its hello into the peer's status, compared
// with this device's own (docs/RELEASES-DESIGN.md R1, decisions 5 and 7).
func TestPeerVersionIsReportedAndCompared(t *testing.T) {
	old := localVersion
	t.Cleanup(func() { localVersion = old })
	localVersion = "v0.4.0"

	h := newHarness(t)
	p := newFakePeer(t, "pop-os")
	h.addPeer(t, p)

	for _, c := range []struct {
		theirs, mine, want string
	}{
		{"v0.4.0", "v0.4.0", buildinfo.CompareSame},
		{"v0.4.1", "v0.4.0", buildinfo.CompareDifferent},
		{"v0.4.0-2-g1a2b3c4-dirty", "v0.4.0", buildinfo.ComparePeerActiveWork},
		{"v0.4.0", "v0.4.0-2-g1a2b3c4-dirty", buildinfo.CompareLocalActiveWork},
		{"", "v0.4.0", buildinfo.CompareUnknown}, // a peer too old to send one
	} {
		localVersion = c.mine
		setPeer(p, func(p *fakePeer) { p.hello.MadsVersion = c.theirs })
		h.mgr.ProbeAll(context.Background())
		st, ok := h.mgr.Status("pop-os")
		if !ok {
			t.Fatal("pop-os not listed")
		}
		if st.MadsVersion != c.theirs || st.VersionCompare != c.want {
			t.Errorf("peer %q, this device %q: version %q, compare %q, want %q", c.theirs, c.mine, st.MadsVersion, st.VersionCompare, c.want)
		}
	}
}
