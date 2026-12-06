package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
)

var (
	fixOnce sync.Once
	fixMu   sync.Mutex
	fixDir  string
	fixErr  error
)

// stampedBinary builds a tiny Go program stamped with version, so
// installdir's debug/buildinfo reads have a real binary.
func stampedBinary(t *testing.T, version string) []byte {
	t.Helper()
	fixOnce.Do(func() {
		fixDir, fixErr = os.MkdirTemp("", "update-fixture")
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
	fixMu.Lock() // tests run in parallel: build each version once
	_, err := os.Stat(out)
	if err != nil {
		cmd := exec.Command("go", "build", "-o", out, "-ldflags", "-X github.com/drewkidwell/mads/pkg/buildinfo.version="+version)
		cmd.Dir = fixDir
		if b, err := cmd.CombinedOutput(); err != nil {
			fixMu.Unlock()
			t.Fatalf("go build fixture: %v\n%s", err, b)
		}
	}
	fixMu.Unlock()
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type tarEntry struct {
	hdr  tar.Header
	body []byte
}

func file(name string, mode int64, body []byte) tarEntry {
	return tarEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(body))}, body: body}
}

// releaseEntries is a valid services tree stamped binVersion whose
// VERSION.json says jsonVersion.
func releaseEntries(t *testing.T, binVersion, jsonVersion string) []tarEntry {
	bin := stampedBinary(t, binVersion)
	es := []tarEntry{{hdr: tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}}}
	for _, p := range installdir.Programs {
		es = append(es, file("bin/"+p, 0o755, bin))
	}
	es = append(es,
		tarEntry{hdr: tar.Header{Name: "ui/", Typeflag: tar.TypeDir, Mode: 0o755}},
		file("ui/index.html", 0o644, []byte("<html>")),
		file("VERSION.json", 0o644, []byte(`{"version":"`+jsonVersion+`"}`)))
	return es
}

// memberCache holds the gzip member for each distinct tar entry. A release
// carries the same ~2 MB binary once per program, and compressing it again
// for every test is most of the suite's time under -race. gzip allows
// concatenated members and the unpacker reads them as one stream, so each
// distinct entry is compressed once per process.
var memberCache sync.Map // sha256 of header and body -> []byte

func gzipMember(t *testing.T, write func(*tar.Writer) error) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := write(tw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// makeTarball is the entries as a tar.gz: one gzip member per entry and a
// last one for the end-of-archive marker.
func makeTarball(t *testing.T, es []tarEntry) []byte {
	t.Helper()
	var out []byte
	for _, e := range es {
		h := e.hdr
		sum := sha256.New()
		_, _ = fmt.Fprintf(sum, "%+v\x00", h)
		sum.Write(e.body)
		key := string(sum.Sum(nil))
		if m, ok := memberCache.Load(key); ok {
			out = append(out, m.([]byte)...)
			continue
		}
		m := gzipMember(t, func(tw *tar.Writer) error {
			if err := tw.WriteHeader(&h); err != nil {
				return err
			}
			if _, err := tw.Write(e.body); err != nil {
				return err
			}
			return tw.Flush() // pad to the block size; no end marker yet
		})
		memberCache.Store(key, m)
		out = append(out, m...)
	}
	return append(out, gzipMember(t, func(tw *tar.Writer) error { return tw.Close() })...)
}

// release is a signed manifest and a tarball served by an httptest server.
type release struct {
	srv      *httptest.Server
	key      ed25519.PublicKey
	manifest Manifest
	art      Artifact
	tarballs atomic.Int32 // requests for the tarball
}

// serve publishes tarball as version's services artifact; edit may change
// the artifact (a wrong hash, say) before the manifest is signed, and
// handler wraps the tarball handler.
func serve(t *testing.T, version string, tarball []byte, edit func(*Artifact), wrap func(http.Handler) http.Handler) *release {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r := &release{key: pub}
	sum := sha256.Sum256(tarball)
	r.art = Artifact{Kind: KindServices, OS: runtime.GOOS, Arch: runtime.GOARCH, Name: "mads-services.tar.gz",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(tarball))}
	mux := http.NewServeMux()
	var tb http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.tarballs.Add(1)
		_, _ = w.Write(tarball)
	})
	if wrap != nil {
		tb = wrap(tb)
	}
	mux.Handle("/mads-services.tar.gz", tb)
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	r.art.URL = r.srv.URL + "/mads-services.tar.gz"
	if edit != nil {
		edit(&r.art)
	}
	r.manifest = Manifest{Version: version, PublishedAt: time.Now().UTC(), Artifacts: []Artifact{r.art}}
	body, _ := json.Marshal(r.manifest)
	mux.HandleFunc("/real/manifest.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	mux.HandleFunc("/real/manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(ed25519.Sign(priv, body))
	})
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/real/manifest.json", http.StatusFound)
	})
	mux.HandleFunc("/manifest.json.sig", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/real/manifest.json.sig", http.StatusFound)
	})
	mux.HandleFunc("/tampered/manifest.json", func(w http.ResponseWriter, _ *http.Request) {
		b := append([]byte{}, body...)
		b[len(b)-3] ^= 1
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/tampered/manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(ed25519.Sign(priv, body))
	})
	return r
}

func newStore(t *testing.T) *installdir.Store {
	s := installdir.New(t.TempDir())
	s.Running = func() ([]string, error) { return nil, nil }
	return s
}

// stageAll fetches and stages, returning the Stage error.
func stageAll(t *testing.T, r *release, s *installdir.Store) (StageResult, error) {
	t.Helper()
	m, raw, err := FetchManifest(context.Background(), r.srv.Client(), r.srv.URL+"/manifest.json", []ed25519.PublicKey{r.key})
	if err != nil {
		t.Fatal(err)
	}
	art, err := PickServices(m, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	return Stage(context.Background(), r.srv.Client(), m, art, s, StageOptions{Signed: raw})
}

// assertClean: a failed stage leaves no download, no unpacked tree and no
// installed version behind.
func assertClean(t *testing.T, s *installdir.Store) {
	t.Helper()
	if ents, _ := os.ReadDir(filepath.Join(s.Home, "staged")); len(ents) != 0 {
		t.Errorf("staged/ not empty: %v", ents)
	}
	vs, _ := s.List()
	if len(vs) != 0 {
		t.Errorf("versions installed: %v", vs)
	}
	if ents, _ := os.ReadDir(filepath.Join(s.Home, "versions")); len(ents) != 0 {
		t.Errorf("versions/ not empty: %v", ents)
	}
}

func TestStageHappyPath(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	r := serve(t, v, makeTarball(t, releaseEntries(t, v, v)), nil, nil)
	s := newStore(t)
	var calls int
	m, raw, err := FetchManifest(context.Background(), r.srv.Client(), r.srv.URL+"/manifest.json", []ed25519.PublicKey{r.key})
	if err != nil {
		t.Fatal(err)
	}
	art, _ := PickServices(m, runtime.GOOS, runtime.GOARCH)
	res, err := Stage(context.Background(), r.srv.Client(), m, art, s, StageOptions{Signed: raw, Progress: func(done, total int64) { calls++ }})
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != v || res.Version != v || res.AlreadyStaged || res.Bytes != art.Size {
		t.Errorf("result = %+v", res)
	}
	if calls == 0 {
		t.Error("no progress callback")
	}
	vs, _ := s.List()
	if len(vs) != 1 || vs[0].Name != v || vs[0].Current {
		t.Fatalf("versions = %+v", vs)
	}
	if _, err := s.Current(); err == nil {
		t.Error("staging switched current")
	}
	for _, f := range []string{"bin/mads", "bin/mesh", "ui/index.html", "VERSION.json", "RELEASE-MANIFEST.json", "RELEASE-MANIFEST.json.sig"} {
		if _, err := os.Stat(filepath.Join(s.Dir(v), f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	if st, _ := os.Stat(filepath.Join(s.Dir(v), "bin/mads")); st.Mode().Perm()&0o100 == 0 {
		t.Error("bin/mads is not executable")
	}
	if b, _ := os.ReadFile(filepath.Join(s.Dir(v), "RELEASE-MANIFEST.json")); !bytes.Equal(b, raw.JSON) {
		t.Error("kept manifest differs")
	}
	if ents, _ := os.ReadDir(filepath.Join(s.Home, "staged")); len(ents) != 0 {
		t.Errorf("staged/ not empty: %v", ents)
	}
	// Extra files in a version dir don't confuse listing or GC.
	if _, err := s.GC(5); err != nil {
		t.Fatal(err)
	}
	if vs, _ := s.List(); len(vs) != 1 {
		t.Errorf("after GC: %+v", vs)
	}
}

func TestStageAlreadyStaged(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	r := serve(t, v, makeTarball(t, releaseEntries(t, v, v)), nil, nil)
	s := newStore(t)
	if _, err := stageAll(t, r, s); err != nil {
		t.Fatal(err)
	}
	r.tarballs.Store(0)
	res, err := stageAll(t, r, s)
	if err != nil {
		t.Fatal(err)
	}
	if !res.AlreadyStaged || res.Bytes != 0 || r.tarballs.Load() != 0 {
		t.Errorf("res = %+v, tarball requests = %d", res, r.tarballs.Load())
	}
}

func TestStageDirtyRefused(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3-dirty"
	r := serve(t, v, makeTarball(t, releaseEntries(t, v, v)), nil, nil)
	s := newStore(t)
	if _, err := stageAll(t, r, s); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("err = %v", err)
	}
	if r.tarballs.Load() != 0 {
		t.Error("downloaded a dirty release")
	}
	assertClean(t, s)
}

func TestFetchManifestTampered(t *testing.T) {
	t.Parallel()
	r := serve(t, "v1.2.3", []byte("x"), nil, nil)
	_, _, err := FetchManifest(context.Background(), r.srv.Client(), r.srv.URL+"/tampered/manifest.json", []ed25519.PublicKey{r.key})
	if err == nil {
		t.Fatal("tampered manifest accepted")
	}
}

func TestFetchManifestSizeCaps(t *testing.T) {
	t.Parallel()
	r := serve(t, "v1.2.3", []byte("x"), nil, nil)
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := maxManifestBytes + 1
		if strings.HasSuffix(req.URL.Path, ".sig") {
			n = 65
		}
		_, _ = w.Write(bytes.Repeat([]byte("a"), n))
	}))
	defer big.Close()
	if _, _, err := FetchManifest(context.Background(), big.Client(), big.URL+"/manifest.json", []ed25519.PublicKey{r.key}); err == nil {
		t.Fatal("oversized manifest accepted")
	}
}

func TestStageWrongHash(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	r := serve(t, v, makeTarball(t, releaseEntries(t, v, v)), func(a *Artifact) { a.SHA256 = strings.Repeat("0", 64) }, nil)
	s := newStore(t)
	if _, err := stageAll(t, r, s); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v", err)
	}
	assertClean(t, s)
}

func TestStageSizeMismatch(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	tb := makeTarball(t, releaseEntries(t, v, v))
	for name, delta := range map[string]int64{"larger than declared": -1, "truncated": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Declared size is off by one from what the server sends. The
			// handler hides Content-Length so the body-length check, not the
			// early header check, is what fires for "larger".
			r := serve(t, v, tb, func(a *Artifact) { a.Size += delta }, func(h http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					w.(http.Flusher).Flush() // chunked: no Content-Length
					h.ServeHTTP(w, req)
				})
			})
			s := newStore(t)
			if _, err := stageAll(t, r, s); err == nil {
				t.Fatal("size mismatch accepted")
			}
			assertClean(t, s)
		})
	}
}

func TestStageServerStopsEarly(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	tb := makeTarball(t, releaseEntries(t, v, v))
	r := serve(t, v, tb, nil, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000000")
			_, _ = w.Write(tb[:10])
		})
	})
	s := newStore(t)
	if _, err := stageAll(t, r, s); err == nil {
		t.Fatal("truncated body accepted")
	}
	assertClean(t, s)
}

func TestStageRejectsUnsafeTarballs(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	extra := map[string]tarEntry{
		"dotdot":    file("../x", 0o644, []byte("x")),
		"nested":    file("ui/../../x", 0o644, []byte("x")),
		"absolute":  file("/tmp/x", 0o644, []byte("x")),
		"symlink":   {hdr: tar.Header{Name: "ui/l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
		"hardlink":  {hdr: tar.Header{Name: "ui/h", Typeflag: tar.TypeLink, Linkname: "bin/mads"}},
		"device":    {hdr: tar.Header{Name: "ui/d", Typeflag: tar.TypeChar}},
		"fifo":      {hdr: tar.Header{Name: "ui/f", Typeflag: tar.TypeFifo}},
		"duplicate": file("ui/index.html", 0o644, []byte("again")),
	}
	for name, e := range extra {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := serve(t, v, makeTarball(t, append(releaseEntries(t, v, v), e)), nil, nil)
			s := newStore(t)
			if _, err := stageAll(t, r, s); err == nil {
				t.Fatal("unsafe tarball accepted")
			}
			assertClean(t, s)
			if _, err := os.Stat(filepath.Join(s.Home, "x")); err == nil {
				t.Error("wrote outside the unpack dir")
			}
		})
	}
}

func TestStageVersionMismatch(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	for name, es := range map[string][]tarEntry{
		"VERSION.json differs": releaseEntries(t, v, "v9.9.9"),
		"binaries differ":      releaseEntries(t, "v9.9.9", v),
		"no VERSION.json":      releaseEntries(t, v, v)[:len(installdir.Programs)+3],
		"no bin/mads": func() []tarEntry {
			var out []tarEntry
			for _, e := range releaseEntries(t, v, v) {
				if e.hdr.Name != "bin/mads" {
					out = append(out, e)
				}
			}
			return out
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := serve(t, v, makeTarball(t, es), nil, nil)
			s := newStore(t)
			if _, err := stageAll(t, r, s); err == nil {
				t.Fatal("mismatched archive accepted")
			}
			assertClean(t, s)
		})
	}
}

func TestStageStripsSpecialBits(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	dir := t.TempDir()
	es := append(releaseEntries(t, v, v), file("ui/suid", 0o4755, []byte("x")))
	tb := filepath.Join(dir, "t.tar.gz")
	if err := os.WriteFile(tb, makeTarball(t, es), 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := unpack(context.Background(), tb, out); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(out, "ui", "suid"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || st.Mode().Perm() != 0o755 {
		t.Errorf("mode = %v", st.Mode())
	}
}

func TestStageContextCancel(t *testing.T) {
	t.Parallel()
	const v = "v1.2.3"
	r := serve(t, v, makeTarball(t, releaseEntries(t, v, v)), nil, nil)
	s := newStore(t)
	m, _, err := FetchManifest(context.Background(), r.srv.Client(), r.srv.URL+"/manifest.json", []ed25519.PublicKey{r.key})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Stage(ctx, r.srv.Client(), m, r.art, s, StageOptions{}); err == nil {
		t.Fatal("cancelled context ignored")
	}
	assertClean(t, s)
}

func TestPickServices(t *testing.T) {
	t.Parallel()
	m := &Manifest{Version: "v1", Artifacts: []Artifact{{Kind: KindApp, OS: "linux", Arch: "amd64"}, {Kind: KindServices, OS: "linux", Arch: "amd64", Name: "a"}}}
	if a, err := PickServices(m, "linux", "amd64"); err != nil || a.Name != "a" {
		t.Errorf("got %+v, %v", a, err)
	}
	if _, err := PickServices(m, "darwin", "arm64"); err == nil {
		t.Error("expected an error for a missing platform")
	}
}

func TestSafeName(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"", "/a", "../a", "a/../../b", `a\b`, "a/.."} {
		if _, err := safeName(n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
	for n, want := range map[string]string{"./": "", "./bin/mads": "bin/mads", "ui/": "ui", "a//b": "a/b"} {
		if got, err := safeName(n); err != nil || got != want {
			t.Errorf("%q = %q, %v", n, got, err)
		}
	}
}
