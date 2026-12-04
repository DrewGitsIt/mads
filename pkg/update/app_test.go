package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/upctl"
)

func appManifest(version string, arts ...Artifact) *Manifest {
	return &Manifest{Version: version, Artifacts: arts}
}

func appArt(name string, body []byte, url string) Artifact {
	sum := sha256.Sum256(body)
	return Artifact{Kind: KindApp, OS: "linux", Arch: "amd64", Name: name, URL: url, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}
}

func TestPickApp(t *testing.T) {
	m := appManifest("v1.0.0",
		Artifact{Kind: KindServices, OS: "linux", Arch: "amd64", Name: "mads-services_v1.0.0_linux_amd64.tar.gz"},
		Artifact{Kind: KindApp, OS: "linux", Arch: "amd64", Name: "mads-app_v1.0.0_linux_amd64.AppImage"},
		Artifact{Kind: KindApp, OS: "linux", Arch: "amd64", Name: "mads-app_v1.0.0_linux_amd64.deb"},
		Artifact{Kind: KindApp, OS: "linux", Arch: "arm64", Name: "mads-app_v1.0.0_linux_arm64.deb"},
		Artifact{Kind: KindApp, OS: "darwin", Arch: "arm64", Name: "mads-app_v1.0.0_darwin_arm64.dmg"},
		Artifact{Kind: KindApp, OS: "darwin", Arch: "arm64", Name: "mads-app_v1.0.0_darwin_arm64.zip"},
	)
	for kind, want := range map[string]string{
		upctl.AppAppImage: "mads-app_v1.0.0_linux_amd64.AppImage",
		upctl.AppDeb:      "mads-app_v1.0.0_linux_amd64.deb",
	} {
		a, err := PickApp(m, "linux", "amd64", kind)
		if err != nil || a.Name != want {
			t.Errorf("%s: %q %v, want %q", kind, a.Name, err, want)
		}
	}
	// The mac shell updates from the zip, never the dmg.
	if a, err := PickApp(m, "darwin", "arm64", upctl.AppMac); err != nil || a.Name != "mads-app_v1.0.0_darwin_arm64.zip" {
		t.Errorf("mac: %q %v, want the zip", a.Name, err)
	}
	for _, c := range []struct{ os, arch, kind string }{
		{"linux", "amd64", upctl.AppMac},  // a mac package is not for a Linux host
		{"darwin", "amd64", upctl.AppMac}, // this release has no Intel mac package
		{"linux", "amd64", upctl.AppNone},
		{"linux", "amd64", "snap"},
		{"linux", "riscv64", upctl.AppDeb},
	} {
		if _, err := PickApp(m, c.os, c.arch, c.kind); err == nil || !errorsIs(err, ErrNoAppPackage) {
			t.Errorf("%+v: err = %v, want ErrNoAppPackage", c, err)
		}
	}
	if _, err := PickApp(nil, "linux", "amd64", upctl.AppDeb); err == nil {
		t.Error("nil manifest picked a package")
	}
}

func errorsIs(err, target error) bool { return strings.Contains(err.Error(), target.Error()) }

func serveApp(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(srv.Close)
	return srv
}

func TestStageAppHappyPathIdempotentAndPrunes(t *testing.T) {
	home := t.TempDir()
	body := []byte("an appimage, honest")
	srv := serveApp(t, body)
	art := appArt("mads-app_v1.1.0_linux_amd64.AppImage", body, srv.URL)
	got, err := StageApp(context.Background(), srv.Client(), appManifest("v1.1.0", art), art, upctl.AppAppImage, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v1.1.0" || got.Kind != upctl.AppAppImage || got.SHA256 != art.SHA256 {
		t.Fatalf("staged %+v", got)
	}
	if b, err := os.ReadFile(got.Path()); err != nil || string(b) != string(body) {
		t.Fatalf("staged bytes: %q %v", b, err)
	}
	if fi, _ := os.Stat(got.Path()); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("staged package is group or world accessible: %v", fi.Mode())
	}
	if ents, _ := os.ReadDir(got.Dir); len(ents) != 2 {
		t.Errorf("dir holds %d entries, want the package and its sidecar", len(ents))
	}
	// Again: nothing is fetched.
	srv.Close()
	again, err := StageApp(context.Background(), srv.Client(), appManifest("v1.1.0", art), art, upctl.AppAppImage, home, nil)
	if err != nil || again.Path() != got.Path() {
		t.Fatalf("restage: %+v %v", again, err)
	}
	if l := ListStagedApps(home); len(l) != 1 || l[0].Version != "v1.1.0" {
		t.Errorf("list = %+v", l)
	}
	// A newer release replaces it.
	body2 := []byte("a newer appimage")
	srv2 := serveApp(t, body2)
	art2 := appArt("mads-app_v1.2.0_linux_amd64.AppImage", body2, srv2.URL)
	if _, err := StageApp(context.Background(), srv2.Client(), appManifest("v1.2.0", art2), art2, upctl.AppAppImage, home, nil); err != nil {
		t.Fatal(err)
	}
	if l := ListStagedApps(home); len(l) != 1 || l[0].Version != "v1.2.0" {
		t.Errorf("after v1.2.0: %+v, want only v1.2.0", l)
	}
	PruneStagedApps(home, "")
	if l := ListStagedApps(home); len(l) != 0 {
		t.Errorf("after prune: %+v", l)
	}
}

func TestStageAppRefusals(t *testing.T) {
	body := []byte("x-package")
	srv := serveApp(t, body)
	good := appArt("mads-app_v1.1.0_linux_amd64.deb", body, srv.URL)
	bad := func(edit func(*Artifact)) Artifact { a := good; edit(&a); return a }
	cases := []struct {
		name string
		m    *Manifest
		art  Artifact
		kind string
		want string
	}{
		{"wrong hash", appManifest("v1.1.0"), bad(func(a *Artifact) { a.SHA256 = strings.Repeat("ab", 32) }), upctl.AppDeb, "sha256"},
		{"short hash", appManifest("v1.1.0"), bad(func(a *Artifact) { a.SHA256 = "ab" }), upctl.AppDeb, "no valid sha256"},
		{"wrong size", appManifest("v1.1.0"), bad(func(a *Artifact) { a.Size = 3 }), upctl.AppDeb, "the manifest says 3"},
		{"zero size", appManifest("v1.1.0"), bad(func(a *Artifact) { a.Size = 0 }), upctl.AppDeb, "declares size"},
		{"path name", appManifest("v1.1.0"), bad(func(a *Artifact) { a.Name = "../x.deb" }), upctl.AppDeb, "plain file name"},
		{"kind mismatch", appManifest("v1.1.0"), good, upctl.AppAppImage, "not a package for"},
		{"services artifact", appManifest("v1.1.0"), bad(func(a *Artifact) { a.Kind = KindServices }), upctl.AppDeb, "not an app package"},
		{"dirty release", appManifest("v1.1.0-dirty"), good, upctl.AppDeb, "uncommitted"},
		{"bad version", appManifest("../v1"), good, upctl.AppDeb, "can't name a directory"},
	}
	for _, c := range cases {
		home := t.TempDir()
		_, err := StageApp(context.Background(), srv.Client(), c.m, c.art, c.kind, home, nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
		if l := ListStagedApps(home); len(l) != 0 {
			t.Errorf("%s: left %+v staged", c.name, l)
		}
		if ents, _ := os.ReadDir(StagedAppRoot(home)); len(ents) != 0 {
			t.Errorf("%s: left %d entries on disk", c.name, len(ents))
		}
	}
}

func TestReadStagedAppNoticesDamage(t *testing.T) {
	home := t.TempDir()
	body := []byte("package")
	srv := serveApp(t, body)
	art := appArt("mads-app_v1.1.0_linux_amd64.deb", body, srv.URL)
	got, err := StageApp(context.Background(), srv.Client(), appManifest("v1.1.0", art), art, upctl.AppDeb, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(got.Path(), []byte("truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadStagedApp(got.Dir); err == nil {
		t.Error("a package of the wrong size was read as staged")
	}
	if err := os.Remove(filepath.Join(got.Dir, appSidecar)); err != nil {
		t.Fatal(err)
	}
	if l := ListStagedApps(home); len(l) != 0 {
		t.Errorf("a directory without a sidecar is listed: %+v", l)
	}
}

func TestAppVersions(t *testing.T) {
	same := [][2]string{{"v0.1.0-rc.3", "0.1.0-rc.3"}, {"0.1.0~rc.3", "v0.1.0-rc.3"}, {"1.0.0", "v1.0.0"}}
	for _, p := range same {
		if !SameAppVersion(p[0], p[1]) {
			t.Errorf("%q != %q", p[0], p[1])
		}
	}
	if SameAppVersion("", "") || SameAppVersion("1.0.0", "1.0.1") {
		t.Error("SameAppVersion too generous")
	}
	for _, c := range []struct {
		have, want string
		lags       bool
	}{
		{"0.1.0-rc.2", "v0.1.0-rc.3", true},
		{"0.1.0-rc.3", "v0.1.0-rc.3", false},
		{"0.1.0", "v0.1.0-rc.3", false}, // a release is newer than its rc
		{"0.2.0", "v0.1.0", false},
		{"dev", "v0.1.0", false},
		{"", "v0.1.0", false},
		{"0.1.0~rc.1", "v0.1.0-rc.3", true},
	} {
		if got := AppLags(c.have, c.want); got != c.lags {
			t.Errorf("AppLags(%q, %q) = %v", c.have, c.want, got)
		}
	}
}
