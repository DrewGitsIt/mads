package api_test

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// countingTransport records each manifest URL fetched.
type countingTransport struct {
	next http.RoundTripper
	mu   sync.Mutex
	urls []string
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	// A check fetches the manifest and its signature; count the manifest.
	if !strings.HasSuffix(r.URL.Path, ".sig") {
		c.mu.Lock()
		c.urls = append(c.urls, r.URL.String())
		c.mu.Unlock()
	}
	return c.next.RoundTrip(r)
}

func (c *countingTransport) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.urls)
}

// autoEnv is an Update Service whose scheduler runs on a clock the test
// turns: each wait the scheduler asks for arrives on waits, and is released
// by sending on the returned channel.
type autoEnv struct {
	e     *updateEnv
	tr    *countingTransport
	waits chan wait
}

type wait struct {
	d       time.Duration
	release chan time.Time
}

func startAuto(t *testing.T, version, defaultURL string, keys []ed25519.PublicKey, client *http.Client, rnd float64) *autoEnv {
	t.Helper()
	return startAutoJitter(t, version, defaultURL, keys, client, rnd, nil)
}

func startAutoWith(t *testing.T, version, defaultURL string, keys []ed25519.PublicKey, client *http.Client, prepare func(base string)) *autoEnv {
	t.Helper()
	return startAutoJitter(t, version, defaultURL, keys, client, 0.5, prepare)
}

func startAutoJitter(t *testing.T, version, defaultURL string, keys []ed25519.PublicKey, client *http.Client, rnd float64, prepare func(base string)) *autoEnv {
	t.Helper()
	base := datatest.Start(t)
	if prepare != nil {
		prepare(base)
	}
	home := t.TempDir()
	tr := &countingTransport{next: client.Transport}
	if tr.next == nil {
		tr.next = http.DefaultTransport
	}
	hc := &http.Client{Transport: tr}
	a := &autoEnv{tr: tr, waits: make(chan wait, 16), e: &updateEnv{home: home, base: base}}
	a.e.busy.Store(upctl.Busy{})
	srv := api.New(api.Options{
		Data: dataclient.New(base, "update"), Home: home, Version: version,
		Busy: func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, nil },
		Update: api.UpdateOptions{
			ManifestURL: defaultURL, Keys: keys, HTTP: hc,
			AutoCheckAfter: func(d time.Duration) <-chan time.Time {
				w := wait{d: d, release: make(chan time.Time)}
				a.waits <- w
				return w.release
			},
			AutoCheckRand: func() float64 { return rnd },
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.AutoCheck(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	ts := httptest.NewServer(srv.Handler(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(ts.Close)
	a.e.url = ts.URL
	return a
}

func (a *autoEnv) nextWait(t *testing.T) wait {
	t.Helper()
	select {
	case w := <-a.waits:
		return w
	case <-time.After(10 * time.Second):
		t.Fatal("the scheduler never asked to wait")
		return wait{}
	}
}

func (a *autoEnv) setAuto(t *testing.T, v *bool) {
	t.Helper()
	cfg := a.getConfig(t)
	cfg.UpdateAutoCheck = v
	if resp := putJSON(t, a.e.base+"/config", cfg); resp.StatusCode != http.StatusOK {
		t.Fatalf("put config: %d", resp.StatusCode)
	}
}

func (a *autoEnv) getConfig(t *testing.T) contracts.Config {
	t.Helper()
	resp, err := http.Get(a.e.base + "/config") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return decodeJSON[contracts.Config](t, resp)
}

func ptr(b bool) *bool { return &b }

func TestAutoCheckRunsAtStartThenAboutDaily(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	a := startAuto(t, "v1.0.0", rel.ManifestURL, rel.Keys, rel.Client, 0.5)
	// The start check happens before the first wait.
	w := a.nextWait(t)
	if a.tr.count() != 1 {
		t.Fatalf("fetches before the first wait = %d, want 1 (the start check)", a.tr.count())
	}
	if w.d != 24*time.Hour {
		t.Errorf("gap = %v, want 24h at the jitter midpoint", w.d)
	}
	// What it found is the last check, as if clicked: available, and kept.
	st := a.e.status(t)
	if st.Check == nil || !st.Check.UpdateAvailable || st.Check.LatestVersion != "v1.1.0" {
		t.Fatalf("status check = %+v", st.Check)
	}
	if nk := a.e.newest(t); nk == nil || nk.Version != "v1.1.0" {
		t.Fatalf("newest known = %+v", nk)
	}
	// Nothing is downloaded by a check.
	if st.Stage.Phase != "idle" {
		t.Errorf("stage = %q after an automatic check, want idle", st.Stage.Phase)
	}
	w.release <- time.Now()
	a.nextWait(t)
	if a.tr.count() != 2 {
		t.Errorf("fetches after the daily wake = %d, want 2", a.tr.count())
	}
}

func TestAutoCheckJitterBounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		rnd  float64
		want time.Duration
	}{
		{"lowest", 0, 22 * time.Hour},
		{"middle", 0.5, 24 * time.Hour},
		{"highest", 0.999999999, 26 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rel := updatetest.Serve(t, "v1.0.0", updatetest.Options{})
			a := startAuto(t, "v1.0.0", rel.ManifestURL, rel.Keys, rel.Client, tc.rnd)
			w := a.nextWait(t)
			if diff := w.d - tc.want; diff < -time.Second || diff > time.Second {
				t.Errorf("gap = %v, want about %v", w.d, tc.want)
			}
			if w.d < 22*time.Hour || w.d > 26*time.Hour {
				t.Errorf("gap %v outside 24h +/- 2h", w.d)
			}
		})
	}
}

func TestAutoCheckOffSwitchIsLive(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	a := startAutoOff(t, rel)
	// Off from the start: no fetch, and the scheduler comes back soon to
	// look at the switch again rather than waiting a day.
	w := a.nextWait(t)
	if a.tr.count() != 0 {
		t.Fatalf("fetched %d times while off", a.tr.count())
	}
	if w.d > time.Hour {
		t.Errorf("off poll = %v, want well under a day", w.d)
	}
	w.release <- time.Now()
	w = a.nextWait(t)
	if a.tr.count() != 0 {
		t.Fatalf("fetched while still off")
	}
	// Turn it on: the next wake checks at once.
	a.setAuto(t, ptr(true))
	w.release <- time.Now()
	w = a.nextWait(t)
	if a.tr.count() != 1 {
		t.Fatalf("fetches after switching on = %d, want 1", a.tr.count())
	}
	if w.d < 22*time.Hour {
		t.Errorf("after a check the gap = %v, want about a day", w.d)
	}
	// Turn it off while waiting out the day: the wake skips the fetch.
	a.setAuto(t, ptr(false))
	w.release <- time.Now()
	a.nextWait(t)
	if a.tr.count() != 1 {
		t.Errorf("fetched after being switched off: %d", a.tr.count())
	}
}

// startAutoOff is startAuto with the switch off before the scheduler starts.
func startAutoOff(t *testing.T, rel *updatetest.Release) *autoEnv {
	t.Helper()
	return startAutoWith(t, "v1.0.0", rel.ManifestURL, rel.Keys, rel.Client, func(base string) {
		cfg := contracts.DefaultConfig()
		cfg.UpdateAutoCheck = ptr(false)
		if resp := putJSON(t, base+"/config", cfg); resp.StatusCode != http.StatusOK {
			t.Fatalf("put config: %d", resp.StatusCode)
		}
	})
}

func TestAutoCheckUsesTheResolvedManifestURL(t *testing.T) {
	stable := updatetest.Serve(t, "v1.0.5", updatetest.Options{})
	rc := updatetest.Serve(t, "v1.1.0-rc.1", updatetest.Options{})
	keys := append(append([]ed25519.PublicKey{}, stable.Keys...), rc.Keys...)
	client := stable.Client // both are httptest TLS servers sharing a CA
	for _, dev := range []bool{false, true} {
		name := "developer off"
		want := stable.ManifestURL
		if dev {
			name, want = "developer on", rc.ManifestURL
		}
		t.Run(name, func(t *testing.T) {
			a := startAutoWith(t, "v1.0.0", stable.ManifestURL, keys, client, func(base string) {
				cfg := contracts.DefaultConfig()
				cfg.UpdateFeedURL = rc.ManifestURL
				cfg.FeatureFlags.Developer = dev
				if resp := putJSON(t, base+"/config", cfg); resp.StatusCode != http.StatusOK {
					t.Fatalf("put config: %d", resp.StatusCode)
				}
			})
			a.nextWait(t)
			if got := a.tr.urls; len(got) != 1 || got[0] != want {
				t.Fatalf("fetched %v, want [%s]", got, want)
			}
			if nk := a.e.newest(t); nk == nil || nk.ManifestURL != want {
				t.Errorf("newest known = %+v, want manifest_url %s", nk, want)
			}
		})
	}
}

func TestAutoCheckOnADevBuildRecordsButOffersNothing(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	a := startAuto(t, "dev", rel.ManifestURL, rel.Keys, rel.Client, 0.5)
	a.nextWait(t)
	if a.tr.count() != 1 {
		t.Fatalf("a dev build should check too: %d fetches", a.tr.count())
	}
	if nk := a.e.newest(t); nk == nil || nk.Version != "v1.1.0" {
		t.Fatalf("newest known = %+v, want v1.1.0 (what peers are offered)", nk)
	}
	st := a.e.status(t)
	if st.Check == nil || st.Check.UpdateAvailable || st.Check.AppUpdateAvailable || !st.Check.DevBuild {
		t.Fatalf("a dev build must not offer itself an update: %+v", st.Check)
	}
	resp := postJSON(t, a.e.url+"/update/stage", nil)
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK {
		t.Errorf("a dev build staged an update: %d", resp.StatusCode)
	}
}
