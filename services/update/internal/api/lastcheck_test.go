package api_test

import (
	"crypto/ed25519"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/pkg/update/updatetest"
)

type nkJSON struct {
	Version     string `json:"version"`
	CheckedAt   string `json:"checked_at"`
	ManifestURL string `json:"manifest_url"`
	Notes       string `json:"notes"`
}

type nkStatus struct {
	NewestKnown *nkJSON `json:"newest_known"`
}

type behindJSON struct {
	NewestKnown *nkJSON  `json:"newest_known"`
	Behind      []string `json:"behind"`
}

func (e *updateEnv) newest(t *testing.T) *nkJSON {
	t.Helper()
	resp, err := http.Get(e.url + "/update/status") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return decodeJSON[nkStatus](t, resp).NewestKnown
}

func (e *updateEnv) behind(t *testing.T, versions ...string) behindJSON {
	t.Helper()
	q := url.Values{"v": versions}
	resp, err := http.Get(e.url + "/update/behind?" + q.Encode()) //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return decodeJSON[behindJSON](t, resp)
}

// Decision 24: the last verified check survives a restart, privately.
func TestNewestKnownPersistsAcrossRestart(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{Notes: "n"})
	e := newReleaseEnv(t, "v1.0.0", rel)
	if nk := e.newest(t); nk != nil {
		t.Fatalf("before any check: %+v", nk)
	}
	e.check(t)
	nk := e.newest(t)
	if nk == nil || nk.Version != "v1.1.0" || nk.ManifestURL != rel.ManifestURL || nk.CheckedAt == "" || nk.Notes != "n" {
		t.Fatalf("after a check: %+v", nk)
	}
	fi, err := os.Stat(filepath.Join(e.home, "run", "update-check.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}

	again := newUpdateEnvAt(t, "v1.0.0", rel.ManifestURL, rel.Keys, rel.Client, e.home)
	if got := again.newest(t); got == nil || got.Version != "v1.1.0" || got.CheckedAt != nk.CheckedAt {
		t.Fatalf("after restart: %+v, want %+v", got, nk)
	}
}

// Up to date is still a verified check, and a failed one never replaces it.
func TestNewestKnownFailedCheckKeepsIt(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.1.0", rel) // up to date
	e.check(t)
	if nk := e.newest(t); nk == nil || nk.Version != "v1.1.0" {
		t.Fatalf("up-to-date check: %+v", nk)
	}
	before := e.newest(t)

	// Same home, a feed that no longer verifies: the old answer stays.
	bad := newUpdateEnvAt(t, "v1.1.0", rel.ManifestURL, []ed25519.PublicKey{updatetest.Key(t)}, rel.Client, e.home)
	if c := bad.check(t); c.Detail == "" {
		t.Fatalf("untrusted check had no detail: %+v", c)
	}
	if got := bad.newest(t); got == nil || *got != *before {
		t.Errorf("after a failed check: %+v, want %+v", got, before)
	}
	dead := newUpdateEnvAt(t, "v1.1.0", rel.ManifestURL, rel.Keys, &http.Client{Transport: failingTransport{}}, e.home)
	dead.check(t)
	if got := dead.newest(t); got == nil || *got != *before {
		t.Errorf("after an unreachable check: %+v, want %+v", got, before)
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, http.ErrHandlerTimeout
}

// A different manifest URL is a different feed: its answer isn't ours.
func TestNewestKnownIgnoredForAnotherManifestURL(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	e.check(t)
	other := updatetest.Serve(t, "v1.0.5", updatetest.Options{})
	setUpdateFeedURL(t, e.base, other.ManifestURL)
	if nk := e.newest(t); nk != nil {
		t.Errorf("another feed's status shows %+v", nk)
	}
	if b := e.behind(t, "v0.9.0"); b.NewestKnown != nil || len(b.Behind) != 0 {
		t.Errorf("another feed's behind = %+v", b)
	}
}

// A dev build never takes a release, but it learns the newest one: an admin
// dev device must be able to tell its paired devices they are behind, and
// offer to update them (Drew, 2026-12-03).
func TestDevBuildKeepsNewestKnown(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	for _, v := range []string{"v1.0.0-dirty", "test", "unstamped"} {
		e := newReleaseEnv(t, v, rel)
		c := e.check(t)
		if !c.DevBuild || c.UpdateAvailable || c.LatestVersion != "v1.1.0" {
			t.Errorf("%s: check = %+v, want a dev build that names v1.1.0 and offers nothing", v, c)
		}
		nk := e.newest(t)
		if nk == nil || nk.Version != "v1.1.0" {
			t.Fatalf("%s: newest known = %+v, want v1.1.0", v, nk)
		}
		if b := e.behind(t, "v1.0.0", v); len(b.Behind) != 1 || b.Behind[0] != "v1.0.0" {
			t.Errorf("%s: behind = %v, want [v1.0.0] (a dev build itself is never behind)", v, b.Behind)
		}
	}
}

func TestBehindListsOnlyOlderCleanReleases(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	if b := e.behind(t, "v1.0.0"); b.NewestKnown != nil || len(b.Behind) != 0 {
		t.Fatalf("before a check: %+v", b)
	}
	e.check(t)
	b := e.behind(t, "v1.0.0", "v1.1.0", "v1.2.0", "v1.0.0-rc.1", "v1.0.0-dirty", "v1.0.0-3-gabc1234", "unstamped", "", "test", "v1.0.0")
	if b.NewestKnown == nil || b.NewestKnown.Version != "v1.1.0" {
		t.Fatalf("newest = %+v", b.NewestKnown)
	}
	want := map[string]bool{"v1.0.0": true, "v1.0.0-rc.1": true, "v1.0.0-3-gabc1234": true}
	if len(b.Behind) != len(want) {
		t.Fatalf("behind = %v, want %v", b.Behind, want)
	}
	for _, v := range b.Behind {
		if !want[v] {
			t.Errorf("behind has %q", v)
		}
	}
}

// newest_newer is what the Settings dot reads from the saved check alone: a
// release build behind the newest known, never a dev build, never the newest.
func TestStatusNewestNewer(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{"v1.0.0", true},
		{"v1.1.0", false},
		{"v1.2.0", false},
		{"dev", false},
		{"v1.0.0-3-gabc-dirty", false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			e := newReleaseEnv(t, tc.version, rel)
			e.check(t)
			resp, err := http.Get(e.url + "/update/status") //nolint:noctx // local httptest server
			if err != nil {
				t.Fatal(err)
			}
			got := decodeJSON[struct {
				NewestNewer bool `json:"newest_newer"`
			}](t, resp)
			if got.NewestNewer != tc.want {
				t.Errorf("newest_newer = %v, want %v", got.NewestNewer, tc.want)
			}
		})
	}
}
