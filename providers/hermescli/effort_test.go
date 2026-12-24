package hermescli

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// hermes-acp 0.22.2 has no effort surface on the wire: its session/new
// result carries models + modes and no configOptions at all, so no
// category-"thought_level" option exists for acprpc to drive. Pinned by the
// 2026-12-23 capture (testdata/captures/README.md, effort-session-new).
func TestEffortCaptureHasNoThoughtLevelOption(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "captures", "effort-session-new.wire.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<22)
	var found bool
	for sc.Scan() {
		var line struct {
			Dir string `json:"dir"`
			Msg struct {
				ID     json.RawMessage            `json:"id"`
				Result map[string]json.RawMessage `json:"result"`
			} `json:"msg"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if line.Dir != "in" || string(line.Msg.ID) != "2" {
			continue
		}
		found = true
		if _, ok := line.Msg.Result["configOptions"]; ok {
			t.Fatalf("session/new result has configOptions; re-check hermes effort support: %s", line.Msg.Result["configOptions"])
		}
		for _, k := range []string{"sessionId", "models", "modes"} {
			if _, ok := line.Msg.Result[k]; !ok {
				t.Errorf("session/new result lacks %q", k)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("capture has no session/new response (id 2)")
	}
	if got := New(Config{}).Matrix()[provider.BehaviorEffort]; got != provider.Unsupported {
		t.Fatalf("BehaviorEffort = %s, want unsupported (no ACP, flag or env surface)", got)
	}
}

// StartOptions.Effort is ignored rather than failing the session, and the
// engine sends nothing for it (the stand-in answers an unknown method
// -32601, which would fail Start). The wrapper offers no live setter.
func TestStartIgnoresEffort(t *testing.T) {
	p := testProvider(t)
	sess := startSession(t, p, provider.StartOptions{Effort: "high"})
	if _, ok := sess.(provider.EffortSetter); ok {
		t.Fatalf("%T implements EffortSetter; hermes has no effort surface", sess)
	}
	if err := sess.Send(context.Background(), "echo hi"); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, ev := range drainTurnWithin(t, sess, 10*time.Second) {
		if ev.Kind == provider.EventText {
			text.WriteString(ev.Text)
		}
	}
	if !strings.Contains(text.String(), "you said hi") {
		t.Fatalf("reply = %q", text.String())
	}
}
