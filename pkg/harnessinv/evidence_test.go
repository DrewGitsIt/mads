package harnessinv

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEvidenceRoundTrip(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, r := range []StartRecord{
		{Harness: "goose", Version: "1.57.1", OK: true, At: day},
		{Harness: "goose", Version: "1.57.1", OK: true, At: day.Add(time.Hour)},
		{Harness: "goose", Version: "1.58.0", OK: false, At: day.Add(2 * time.Hour), Error: strings.Repeat("x", 500)},
		{Harness: "goose", Version: "", OK: true}, // unjudgeable: dropped
	} {
		if err := RecordStart(home, r); err != nil {
			t.Fatal(err)
		}
	}
	ev := LoadEvidence(home)
	if v := ev["goose"]["1.57.1"]; v == nil || v.OK != 2 || !v.LastOK.Equal(day.Add(time.Hour)) {
		t.Errorf("1.57.1 = %+v", v)
	}
	if v := ev["goose"]["1.58.0"]; v == nil || v.Failed != 1 {
		t.Errorf("1.58.0 = %+v", v)
	}
	if len(ev["goose"]) != 2 {
		t.Errorf("versions = %v", ev["goose"])
	}
	data, _ := os.ReadFile(filepath.Join(home, StartsFile))
	if strings.Contains(string(data), strings.Repeat("x", 301)) {
		t.Error("a long error was stored whole")
	}
}

func TestConcurrentRecordsDontInterleave(t *testing.T) {
	home := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = RecordStart(home, StartRecord{Harness: "codex", Version: "0.173.0", OK: true})
		}()
	}
	wg.Wait()
	if v := LoadEvidence(home)["codex"]["0.173.0"]; v == nil || v.OK != 50 {
		t.Errorf("after 50 concurrent records: %+v", v)
	}
}

func TestJudge(t *testing.T) {
	day := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ev := Evidence{"goose": {
		"1.57.1": {OK: 3, LastOK: day},
		"1.58.0": {Failed: 2, LastFailed: day.Add(time.Hour)},
	}}
	if _, ok := ev.judge("goose", "goose", "1.57.1"); ok {
		t.Error("a version that worked was flagged")
	}
	n, ok := ev.judge("goose", "goose", "1.58.0")
	if !ok || n.Code != NoticeVersionFailing || !strings.Contains(n.Text, "failed to start 2 sessions") || !strings.Contains(n.Text, "1.57.1 last worked") {
		t.Errorf("failing version: %+v, %v", n, ok)
	}
	n, ok = ev.judge("goose", "goose", "1.59.0")
	if !ok || n.Code != NoticeVersionUntried || !strings.Contains(n.Text, "hasn't started a session on this device yet; 1.57.1 has") {
		t.Errorf("untried version: %+v, %v", n, ok)
	}
	// No success anywhere: a fresh install says nothing, even with failures.
	fresh := Evidence{"codex": {"0.173.0": {Failed: 1}}}
	if _, ok := fresh.judge("codex", "Codex", "0.173.0"); ok {
		t.Error("judged without any successful start")
	}
	if _, ok := (Evidence{}).judge("codex", "Codex", ""); ok {
		t.Error("judged an unknown version")
	}
}

// The inventory carries the evidence notice on the chosen copy's harness.
func TestInventoryNoticesFromEvidence(t *testing.T) {
	d := newDevice(t)
	goose := d.install(filepath.Join(d.path1, "goose"))
	if err := RecordStart(d.madsHome, StartRecord{Harness: "goose", Version: "1.57.1", OK: true}); err != nil {
		t.Fatal(err)
	}
	p := newProbe(map[string]string{goose: " 1.58.0"})
	g := find(t, NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Scan(context.Background()), "goose")
	if !hasNotice(g, NoticeVersionUntried) {
		t.Errorf("notices = %+v; want version_untried", g.Notices)
	}
}
