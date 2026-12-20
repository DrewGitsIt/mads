package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/provider"
)

type turnEndedPayload struct {
	Delta      string `json:"delta"`
	DigestOnly bool   `json:"digest_only"`
	Origin     string `json:"origin"`
}

// finishTurn has the harness answer and end the turn in flight, then waits
// for the nth session.turn_ended and returns it.
func finishTurn(t *testing.T, rig peerRig, n int, reply string) turnEndedPayload {
	t.Helper()
	rig.sess.events <- provider.Event{Kind: provider.EventText, Text: reply}
	rig.sess.events <- provider.Event{Kind: provider.EventTurnEnd}
	var turns []turnEndedPayload
	waitFor(t, "turn_ended", func() bool {
		turns = eventsOfType[turnEndedPayload](t, rig.data, rig.id, contracts.TurnEnded)
		return len(turns) >= n
	})
	return turns[n-1]
}

func TestTurnEndedOrigin(t *testing.T) {
	ctx := context.Background()
	link := contracts.Attribution{LinkID: "l1", SourceName: "Leader"}
	sig := contracts.Attribution{SourceName: "MADS", Kind: "signal"}
	notice := contracts.Attribution{SourceName: "MADS", Kind: "notice"}
	dig := contracts.Attribution{LinkID: "l1", SourceName: "Mon", Kind: "digest", DigestAttributed: true}

	cases := []struct {
		name       string
		start      func(t *testing.T, rig peerRig)
		want       string
		digestOnly bool
	}{
		{"user send", func(t *testing.T, rig peerRig) {
			if err := rig.r.Send(ctx, "hi"); err != nil {
				t.Fatal(err)
			}
		}, "user", false},
		{"link inject", func(t *testing.T, rig peerRig) {
			if err := rig.r.Inject(ctx, "hi", link); err != nil {
				t.Fatal(err)
			}
		}, "link", false},
		{"signal inject", func(t *testing.T, rig peerRig) {
			if err := rig.r.Inject(ctx, "hi", sig); err != nil {
				t.Fatal(err)
			}
		}, "signal", false},
		{"notice inject", func(t *testing.T, rig peerRig) {
			if err := rig.r.Inject(ctx, "hi", notice); err != nil {
				t.Fatal(err)
			}
		}, "signal", false},
		{"digest inject", func(t *testing.T, rig peerRig) {
			if err := rig.r.Inject(ctx, "hi", dig); err != nil {
				t.Fatal(err)
			}
		}, "digest", true},
		{"inbound peer message", func(t *testing.T, rig peerRig) {
			rig.sess.events <- provider.Event{Kind: provider.EventInbound, Text: "hi",
				Inbound: &provider.Inbound{Channel: "peer", From: "addr-x", FromName: "a-6f"}}
			waitFor(t, "busy", rig.r.isBusy)
		}, "inbound", false},
		{"multi-part signal and link", func(t *testing.T, rig peerRig) {
			if err := rig.r.InjectParts(ctx, []contracts.InjectPart{
				{Text: "a", Attribution: sig}, {Text: "b", Attribution: link}}); err != nil {
				t.Fatal(err)
			}
		}, "link", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := startPeer(t)
			tc.start(t, rig)
			got := finishTurn(t, rig, 1, "ok")
			if got.Origin != tc.want {
				t.Errorf("origin = %q, want %q", got.Origin, tc.want)
			}
			if got.DigestOnly != tc.digestOnly {
				t.Errorf("digest_only = %v, want %v", got.DigestOnly, tc.digestOnly)
			}
			if !strings.Contains(got.Delta, "assistant: ok") && !strings.Contains(got.Delta, "ok") {
				t.Errorf("delta = %q, want the reply", got.Delta)
			}
		})
	}
}

// A turn the runner never started and no inbound message announced (a
// harness self-wake) has no recorded prompt: origin inbound.
func TestTurnEndedOriginSelfWake(t *testing.T) {
	rig := startPeer(t)
	got := finishTurn(t, rig, 1, "woke")
	if got.Origin != "inbound" || got.DigestOnly {
		t.Errorf("got origin %q digest_only %v, want inbound/false", got.Origin, got.DigestOnly)
	}
}

// Queued messages keep their origin through the drain, and one user prompt
// among several makes the turn the user's.
func TestTurnEndedOriginPrecedenceAndQueue(t *testing.T) {
	ctx := context.Background()
	link := contracts.Attribution{LinkID: "l1", SourceName: "Leader"}
	dig := contracts.Attribution{LinkID: "l1", SourceName: "Mon", Kind: "digest", DigestAttributed: true}

	t.Run("queued user message", func(t *testing.T) {
		rig := startPeer(t)
		if err := rig.r.Inject(ctx, "first", link); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.r.SendOrQueue(ctx, "later"); err != nil {
			t.Fatal(err)
		}
		if got := finishTurn(t, rig, 1, "one"); got.Origin != "link" {
			t.Errorf("first origin = %q, want link", got.Origin)
		}
		waitFor(t, "queued send", func() bool { return len(rig.sess.sentTexts()) == 2 })
		if got := finishTurn(t, rig, 2, "two"); got.Origin != "user" {
			t.Errorf("drained user origin = %q, want user", got.Origin)
		}
	})

	t.Run("queued link message", func(t *testing.T) {
		rig := startPeer(t)
		if err := rig.r.Send(ctx, "first"); err != nil {
			t.Fatal(err)
		}
		if err := rig.r.Inject(ctx, "later", link); err != nil {
			t.Fatal(err)
		}
		if got := finishTurn(t, rig, 1, "one"); got.Origin != "user" {
			t.Errorf("first origin = %q, want user", got.Origin)
		}
		waitFor(t, "queued inject", func() bool { return len(rig.sess.sentTexts()) == 2 })
		if got := finishTurn(t, rig, 2, "two"); got.Origin != "link" {
			t.Errorf("drained link origin = %q, want link", got.Origin)
		}
	})

	t.Run("queued digest", func(t *testing.T) {
		rig := startPeer(t)
		if err := rig.r.Send(ctx, "first"); err != nil {
			t.Fatal(err)
		}
		if err := rig.r.Inject(ctx, "d1", dig); err != nil {
			t.Fatal(err)
		}
		finishTurn(t, rig, 1, "one")
		waitFor(t, "queued digest", func() bool { return len(rig.sess.sentTexts()) == 2 })
		got := finishTurn(t, rig, 2, "two")
		if got.Origin != "digest" || !got.DigestOnly {
			t.Errorf("got origin %q digest_only %v, want digest/true", got.Origin, got.DigestOnly)
		}
	})

	t.Run("user and link prompts in one turn", func(t *testing.T) {
		rig := startPeer(t)
		// The peer's inbound wake holds the turn open; a link message and a
		// user message are both recorded into it as the harness reports
		// them, via the accumulator the Send/Inject paths feed.
		rig.r.digest.recordUser("from link", false, originLink)
		rig.r.digest.recordUser("from user", false, originUser)
		rig.r.digest.recordUser("from signal", false, originSignal)
		got := finishTurn(t, rig, 1, "ok")
		if got.Origin != "user" || got.DigestOnly {
			t.Errorf("got origin %q digest_only %v, want user/false", got.Origin, got.DigestOnly)
		}
	})

	t.Run("link and signal in one turn", func(t *testing.T) {
		rig := startPeer(t)
		rig.r.digest.recordUser("from signal", false, originSignal)
		rig.r.digest.recordUser("from link", false, originLink)
		if got := finishTurn(t, rig, 1, "ok"); got.Origin != "link" {
			t.Errorf("origin = %q, want link", got.Origin)
		}
	})

	t.Run("origin resets between turns", func(t *testing.T) {
		rig := startPeer(t)
		if err := rig.r.Send(ctx, "one"); err != nil {
			t.Fatal(err)
		}
		finishTurn(t, rig, 1, "a")
		if err := rig.r.Inject(ctx, "two", link); err != nil {
			t.Fatal(err)
		}
		if got := finishTurn(t, rig, 2, "b"); got.Origin != "link" {
			t.Errorf("second origin = %q, want link", got.Origin)
		}
	})
}
