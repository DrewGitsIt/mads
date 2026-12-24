package acprpc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// LoadTranscript against goose 1.50.1's own load replay
// (goosecli testdata/captures/acp-load-replay.jsonl): the fake fails on any
// request the capture didn't see next, and the capture goes initialize →
// session/load → session/close, so the reader sends nothing that writes —
// no mode, model or persona. The rows are the live projection keyed: user
// messages unkeyed, the shell call and its result under the call id, the
// replies under messageId@created:run.
func TestLoadTranscriptGooseCapture(t *testing.T) {
	e := replayEngine(t, "acp-load-replay.jsonl", gooseConfig())
	rows, err := e.LoadTranscript(context.Background(), "20261020_3", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range rows {
		got = append(got, m.Role+"="+m.Key)
	}
	summary := strings.Join(got, " ")
	if !strings.HasPrefix(summary, "user= tool=") || !strings.Contains(summary, "agent=chatcmpl-885@") || strings.Count(summary, "user=") != 2 {
		t.Fatalf("rows = %s", summary)
	}
	for i, m := range rows {
		if m.Role == "tool" {
			if m.Tool == nil || m.Key == "" || i+1 >= len(rows) || rows[i+1].Role != "tool_result" || rows[i+1].Key != m.Key {
				t.Fatalf("tool row %d not followed by its keyed result: %+v", i, rows)
			}
		}
	}
}

func TestLoadTranscriptNeedsLoadSession(t *testing.T) {
	e := testEngine(t, gooseConfig(), "synthetic", t.TempDir())
	if _, err := e.LoadTranscript(context.Background(), "any", t.TempDir()); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	if _, err := e.LoadTranscript(context.Background(), "", t.TempDir()); err == nil {
		t.Fatal("an empty ref must fail")
	}
}
