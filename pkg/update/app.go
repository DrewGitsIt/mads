package update

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/upctl"
)

// The app layer (docs/RELEASES-DESIGN.md decisions 20 and 21): the Update
// Service downloads the Electron package that matches the running shell
// into $MADS_HOME/staged/app/<version>/, verified against the signed
// manifest, and leaves a sidecar (app.json) saying what it is. The shell
// installs it (ui/electron/appUpdate.ts); nothing here installs anything.

const (
	appDir     = "app"
	appSidecar = "app.json"
	appPartial = ".partial"
)

// ErrNoAppPackage: the manifest has no app package for this shell.
var ErrNoAppPackage = errors.New("no app package")

// AppExt is the package file extension for an app kind ("" when none).
func AppExt(kind string) string {
	switch kind {
	case upctl.AppAppImage:
		return ".AppImage"
	case upctl.AppDeb:
		return ".deb"
	case upctl.AppMac:
		return ".zip"
	}
	return ""
}

// PickApp returns the app package in m for a shell of this kind on
// goos/goarch. The error wraps ErrNoAppPackage when the release has none (a
// release that predates the platform's packages, or a kind with no package
// at all, e.g. macOS before it is signed).
func PickApp(m *Manifest, goos, goarch, kind string) (Artifact, error) {
	ext := AppExt(kind)
	if m != nil && ext != "" {
		for _, a := range m.Artifacts {
			if a.Kind == KindApp && a.OS == goos && a.Arch == goarch && strings.HasSuffix(a.Name, ext) {
				return a, nil
			}
		}
	}
	v := ""
	if m != nil {
		v = m.Version
	}
	return Artifact{}, fmt.Errorf("update: release %s has no %s app package for %s/%s: %w", v, kind, goos, goarch, ErrNoAppPackage)
}

// StagedApp is the sidecar beside a staged app package.
type StagedApp struct {
	Version string `json:"version"` // the release, as the manifest names it (v0.1.0-rc.3)
	Kind    string `json:"kind"`    // upctl.AppAppImage, ...
	Name    string `json:"name"`    // the package's file name
	SHA256  string `json:"sha256"`  // from the signed manifest
	Size    int64  `json:"size"`
	// Dir is where it lives; not stored in the sidecar.
	Dir string `json:"-"`
}

// Path is the staged package.
func (s StagedApp) Path() string { return filepath.Join(s.Dir, s.Name) }

// StagedAppRoot is where staged app packages live.
func StagedAppRoot(home string) string { return filepath.Join(home, stagedDir, appDir) }

// ReadStagedApp reads the sidecar in dir and checks the package is there at
// its declared size. It does not re-hash: the shell does that before it
// installs.
func ReadStagedApp(dir string) (StagedApp, error) {
	var s StagedApp
	b, err := os.ReadFile(filepath.Join(dir, appSidecar))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("update: %s: %w", filepath.Join(dir, appSidecar), err)
	}
	s.Dir = dir
	if s.Name == "" || filepath.Base(s.Name) != s.Name || s.Version == "" {
		return s, fmt.Errorf("update: %s names no package", filepath.Join(dir, appSidecar))
	}
	st, err := os.Stat(s.Path())
	if err != nil {
		return s, err
	}
	if !st.Mode().IsRegular() || st.Size() != s.Size {
		return s, fmt.Errorf("update: staged %s is not the %d bytes the manifest says", s.Name, s.Size)
	}
	return s, nil
}

// ListStagedApps returns every intact staged app package under home.
func ListStagedApps(home string) []StagedApp {
	ents, err := os.ReadDir(StagedAppRoot(home))
	if err != nil {
		return nil
	}
	var out []StagedApp
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if s, err := ReadStagedApp(filepath.Join(StagedAppRoot(home), e.Name())); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// StageApp downloads art (one of m's app packages, see PickApp) into
// <home>/staged/app/<m.Version>/, verifies size and sha256 against the
// manifest, and writes the sidecar last, so a directory with a sidecar is a
// verified package. Staging an already staged package is a no-op. Other
// versions' staged packages are removed once this one is in place.
func StageApp(ctx context.Context, client *http.Client, m *Manifest, art Artifact, kind, home string, progress func(done, total int64)) (StagedApp, error) {
	var res StagedApp
	if m == nil || m.Version == "" {
		return res, errors.New("update: manifest has no version")
	}
	if buildinfo.IsDirty(m.Version) {
		return res, fmt.Errorf("update: release %s has uncommitted changes (active work); not staging it", m.Version)
	}
	if art.Kind != KindApp {
		return res, fmt.Errorf("update: artifact %q is %q, not an app package", art.Name, art.Kind)
	}
	if v := m.Version; v == "." || v == ".." || strings.ContainsAny(v, `/\`) || strings.HasPrefix(v, ".") {
		return res, fmt.Errorf("update: release version %q can't name a directory", v)
	}
	want, base, err := checkArtifact(art)
	if err != nil {
		return res, err
	}
	if ext := AppExt(kind); ext == "" || !strings.HasSuffix(base, ext) {
		return res, fmt.Errorf("update: %s is not a package for a %q app", base, kind)
	}
	dir := filepath.Join(StagedAppRoot(home), m.Version)
	if s, err := ReadStagedApp(dir); err == nil && s.SHA256 == want && s.Name == base {
		return s, nil
	}
	// A stale or half-written directory of this version starts over.
	if err := os.RemoveAll(dir); err != nil {
		return res, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	partial := filepath.Join(dir, base+appPartial)
	if _, err := download(ctx, client, art, want, partial, progress); err != nil {
		return res, err
	}
	if err := os.Chmod(partial, 0o600); err != nil {
		return res, err
	}
	if err := os.Rename(partial, filepath.Join(dir, base)); err != nil {
		return res, err
	}
	res = StagedApp{Version: m.Version, Kind: kind, Name: base, SHA256: want, Size: art.Size, Dir: dir}
	b, _ := json.MarshalIndent(res, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, appSidecar), append(b, '\n'), 0o600); err != nil {
		return StagedApp{}, err
	}
	ok = true
	PruneStagedApps(home, m.Version)
	return res, nil
}

// PruneStagedApps removes every staged app package but keep's ("" removes
// all), and anything in the folder that isn't a staged package.
func PruneStagedApps(home, keep string) {
	root := StagedAppRoot(home)
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.Name() != keep || keep == "" {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

// ReadProvenance returns the signed manifest kept beside an installed
// version (RELEASE-MANIFEST.json and its .sig in dir), verified again
// against trusted: the files are on disk where anything running as the user
// could have changed them. An error means there is nothing to trust.
func ReadProvenance(dir string, trusted []ed25519.PublicKey) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, manifestFile+".sig"))
	if err != nil {
		return nil, err
	}
	return Verify(b, sig, trusted)
}

// SameAppVersion compares an app's version spellings: the manifest's
// "v0.1.0-rc.3", Electron's "0.1.0-rc.3" and dpkg's "0.1.0~rc.3" are one.
func SameAppVersion(a, b string) bool {
	return normAppVersion(a) == normAppVersion(b) && a != "" && b != ""
}

func normAppVersion(v string) string {
	return strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(v), "v"), "~", "-")
}

// AppLags reports whether an app at version have is older than the release
// want. An app whose version can't be read as a release (a dev run) never
// lags: there is nothing to say about it.
func AppLags(have, want string) bool {
	h, w := normAppVersion(have), normAppVersion(want)
	if h == "" || w == "" {
		return false
	}
	c, err := CompareVersions(h, w)
	return err == nil && c < 0
}
