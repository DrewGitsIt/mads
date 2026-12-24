package claudecode

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

func plantTranscript(t *testing.T, settings string, age time.Duration) *Provider {
	t.Helper()
	cfgDir := t.TempDir()
	proj := filepath.Join(cfgDir, "projects", "-tmp-x")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(proj, "sess1.jsonl")
	if err := os.WriteFile(f, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := time.Now().Add(-age)
	if err := os.Chtimes(f, mt, mt); err != nil {
		t.Fatal(err)
	}
	if settings != "" {
		if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return New(Config{TranscriptDir: filepath.Join(cfgDir, "projects")})
}

const day = 24 * time.Hour

func TestCanResume(t *testing.T) {
	for _, c := range []struct {
		name, settings string
		age            time.Duration
		want           string
		days           int
	}{
		{"fresh default", "", day, provider.ResumeAvailable, 30},
		{"old but within 90", `{"cleanupPeriodDays": 90}`, 60 * day, provider.ResumeAvailable, 90},
		{"past default", "", 40 * day, provider.ResumeExpiring, 30},
		{"past setting", `{"cleanupPeriodDays": 7}`, 8 * day, provider.ResumeExpiring, 7},
		{"unreadable settings", `{not json`, 40 * day, provider.ResumeExpiring, 30},
		{"zero setting is default", `{"cleanupPeriodDays": 0}`, day, provider.ResumeAvailable, 30},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := plantTranscript(t, c.settings, c.age)
			st, err := p.CanResume(context.Background(), "sess1")
			if err != nil || st.Status != c.want {
				t.Fatalf("got %+v, %v; want %s", st, err, c.want)
			}
			if st.ExpiresAt == nil {
				t.Fatal("no ExpiresAt")
			}
			if r := p.TranscriptRetention(); r.Days != c.days || r.DefaultDays != 30 {
				t.Fatalf("retention %+v, want days %d", r, c.days)
			}
		})
	}
}

func TestCanResumeExpiredAndEmpty(t *testing.T) {
	p := plantTranscript(t, "", day)
	if st, err := p.CanResume(context.Background(), "other"); err != nil || st.Status != provider.ResumeExpired {
		t.Fatalf("got %+v, %v; want expired", st, err)
	}
	if _, err := p.CanResume(context.Background(), ""); err == nil {
		t.Fatal("empty ref: want error")
	}
}
