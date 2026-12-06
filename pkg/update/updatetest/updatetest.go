// Package updatetest serves a signed release from an httptest server, for
// tests of the update flow (the Router's endpoints, `mads update`) that must
// not reach GitHub. It builds a real stamped binary, so a staged tree passes
// the same checks a real release does.
package updatetest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
)

// Release is one published version.
type Release struct {
	// ManifestURL is the signed manifest's URL; its signature is beside it.
	ManifestURL string
	// Keys is the one key that signed it, to pass as the trusted keys.
	Keys []ed25519.PublicKey
	// Client is the server's HTTP client.
	Client *http.Client

	// Apps is the app packages served, by kind: their file name and bytes.
	Apps map[string]App

	srv *httptest.Server
}

// App is one served app package.
type App struct {
	Name   string
	Body   []byte
	SHA256 string
}

// Options shape the release. The zero value is a plain services-only release.
type Options struct {
	// WithApp adds an AppImage package for this platform to the manifest.
	WithApp bool
	// AppKinds adds an app package of each kind ("appimage", "deb") for
	// this platform; WithApp is AppKinds: {"appimage"}.
	AppKinds []string
	// CorruptApp serves app packages whose bytes differ from the manifest's hash.
	CorruptApp bool
	// ShellAPI is the manifest's shell_api (default 1).
	ShellAPI int
	// Notes is the manifest's release notes.
	Notes string
	// Delay holds the tarball response for this long, so a test can see a
	// download in progress.
	Delay time.Duration
	// NoServices leaves this platform's services build out of the manifest.
	NoServices bool
}

var (
	fixOnce sync.Once
	fixDir  string
	fixErr  error
)

// Serve publishes version.
func Serve(t testing.TB, version string, o Options) *Release {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tarball := tarball(t, version)
	sum := sha256.Sum256(tarball)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/mads-services.tar.gz", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(o.Delay)
		_, _ = w.Write(tarball)
	})
	shellAPI := o.ShellAPI
	if shellAPI == 0 {
		shellAPI = 1
	}
	m := update.Manifest{Version: version, PublishedAt: time.Now().UTC(), Notes: o.Notes, ShellAPI: shellAPI}
	if !o.NoServices {
		m.Artifacts = append(m.Artifacts, update.Artifact{
			Kind: update.KindServices, OS: runtime.GOOS, Arch: runtime.GOARCH, Name: "mads-services.tar.gz",
			URL: srv.URL + "/mads-services.tar.gz", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(tarball)),
		})
	}
	kinds := o.AppKinds
	if o.WithApp {
		kinds = append(kinds[:len(kinds):len(kinds)], upctl.AppAppImage)
	}
	apps := map[string]App{}
	for _, kind := range kinds {
		name := "mads-app_" + version + "_" + runtime.GOOS + "_" + runtime.GOARCH + update.AppExt(kind)
		b := []byte("fake " + kind + " package of " + version + "\n")
		sum := sha256.Sum256(b)
		apps[kind] = App{Name: name, Body: b, SHA256: hex.EncodeToString(sum[:])}
		served := b
		if o.CorruptApp {
			served = bytes.ToUpper(b)
		}
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(served) })
		m.Artifacts = append(m.Artifacts, update.Artifact{
			Kind: update.KindApp, OS: runtime.GOOS, Arch: runtime.GOARCH, Name: name,
			URL: srv.URL + "/" + name, SHA256: apps[kind].SHA256, Size: int64(len(b)),
		})
	}
	body, _ := json.Marshal(m)
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	mux.HandleFunc("/manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(ed25519.Sign(priv, body))
	})
	return &Release{ManifestURL: srv.URL + "/manifest.json", Keys: []ed25519.PublicKey{pub}, Client: srv.Client(), Apps: apps, srv: srv}
}

// Key generates a signing key that signs nothing here: trust it to prove an
// untrusted manifest is refused.
func Key(t testing.TB) ed25519.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

var (
	tarballMu    sync.Mutex
	tarballCache = map[string][]byte{}
)

// tarball is version's services tree as a tar.gz. It depends on nothing but
// version, and compressing seven copies of a ~2 MB binary is slow under
// -race, so each version is built once per process; callers only read it.
func tarball(t testing.TB, version string) []byte {
	t.Helper()
	tarballMu.Lock()
	defer tarballMu.Unlock()
	if b, ok := tarballCache[version]; ok {
		return b
	}
	b := buildTarball(t, version)
	tarballCache[version] = b
	return b
}

// buildTarball is the tree as tar.gz bytes, gzipped in members: headers and
// small files share one, and each program's identical ~2 MB binary is
// compressed once and its member repeated. gzip allows concatenated members
// and the unpacker reads them as one stream.
func buildTarball(t testing.TB, version string) []byte {
	t.Helper()
	bin := stampedBinary(t, version)
	var out []byte
	var pending bytes.Buffer // tar bytes not yet compressed
	member := func(b []byte) []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		if _, err := gz.Write(b); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	flush := func() {
		if pending.Len() > 0 {
			out = append(out, member(pending.Bytes())...)
			pending.Reset()
		}
	}
	// entry is h's tar header bytes and, apart, its data blocks.
	entry := func(h tar.Header, body []byte) (head, data []byte) {
		var raw bytes.Buffer
		tw := tar.NewWriter(&raw)
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		head = append([]byte{}, raw.Bytes()...)
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
		if err := tw.Flush(); err != nil {
			t.Fatal(err)
		}
		return head, raw.Bytes()[len(head):]
	}
	add := func(h tar.Header, body []byte) {
		head, data := entry(h, body)
		pending.Write(head)
		pending.Write(data)
	}
	add(tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}, nil)
	var binData []byte // the binary's data blocks, compressed
	for _, p := range installdir.Programs {
		h := tar.Header{Name: "bin/" + p, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(bin))}
		head, data := entry(h, bin)
		if binData == nil {
			binData = member(data)
		}
		pending.Write(head)
		flush()
		out = append(out, binData...)
	}
	add(tar.Header{Name: "ui/", Typeflag: tar.TypeDir, Mode: 0o755}, nil)
	body := []byte("<html>")
	add(tar.Header{Name: "ui/index.html", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}, body)
	body = []byte(`{"version":"` + version + `"}`)
	add(tar.Header{Name: "VERSION.json", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}, body)
	var end bytes.Buffer
	if err := tar.NewWriter(&end).Close(); err != nil {
		t.Fatal(err)
	}
	pending.Write(end.Bytes())
	flush()
	return out
}

// stampedBinary builds a tiny Go program stamped with version, so the
// installer's debug/buildinfo reads have a real binary.
func stampedBinary(t testing.TB, version string) []byte {
	t.Helper()
	fixOnce.Do(func() {
		fixDir, fixErr = os.MkdirTemp("", "updatetest")
		if fixErr != nil {
			return
		}
		_ = os.WriteFile(filepath.Join(fixDir, "go.mod"), []byte("module fixture\n\ngo 1.21\n"), 0o644)
		fixErr = os.WriteFile(filepath.Join(fixDir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
	})
	if fixErr != nil {
		t.Fatal(fixErr)
	}
	out := filepath.Join(fixDir, "bin-"+strings.ReplaceAll(version, "/", "_"))
	if _, err := os.Stat(out); err != nil {
		cmd := exec.Command("go", "build", "-o", out, "-ldflags", "-X github.com/drewkidwell/mads/pkg/buildinfo.version="+version)
		cmd.Dir = fixDir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build fixture: %v\n%s", err, b)
		}
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Close stops the server, for a test of a host that goes away mid-update.
func (r *Release) Close() { r.srv.Close() }
