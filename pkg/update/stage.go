package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/installdir"
)

// Staging (docs/RELEASES-DESIGN.md, R4 step 2): fetch the signed manifest,
// download a services tarball, check it against the manifest's sha256,
// unpack it safely and install it as versions/<v> without switching
// `current`. Everything fetched is untrusted until the signature and the
// hash check pass, and the tarball is untrusted even after that: the
// unpacker only creates plain files and directories under its own root.

const (
	maxManifestBytes = 1 << 20 // manifest.json
	maxDownloadBytes = 2 << 30 // a declared artifact size above this is refused
	maxUnpackBytes   = 1 << 30 // total uncompressed size of the tarball
	maxUnpackEntries = 10000   // files and directories in the tarball
	manifestFile     = "RELEASE-MANIFEST.json"
	stagedDir        = "staged"
	progressEvery    = 250 * time.Millisecond
)

// SignedManifest is the raw bytes of manifest.json and its .sig.
type SignedManifest struct {
	JSON, Sig []byte
}

// FetchManifest downloads manifestURL and manifestURL+".sig" (redirects are
// followed: GitHub's releases/latest/download/... redirects to the asset),
// verifies the signature and returns the parsed manifest with the raw bytes
// of both files, which are kept next to the staged version.
func FetchManifest(ctx context.Context, client *http.Client, manifestURL string, trusted []ed25519.PublicKey) (*Manifest, SignedManifest, error) {
	body, err := getCapped(ctx, client, manifestURL, maxManifestBytes)
	if err != nil {
		return nil, SignedManifest{}, fmt.Errorf("update: fetch manifest: %w", err)
	}
	sig, err := getCapped(ctx, client, manifestURL+".sig", ed25519.SignatureSize)
	if err != nil {
		return nil, SignedManifest{}, fmt.Errorf("update: fetch manifest signature: %w", err)
	}
	m, err := Verify(body, sig, trusted)
	if err != nil {
		return nil, SignedManifest{}, err
	}
	return m, SignedManifest{JSON: body, Sig: sig}, nil
}

// getCapped returns the body of url, failing if it is longer than limit.
func getCapped(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is longer than %d bytes", url, limit)
	}
	return b, nil
}

// PickServices returns the services artifact for goos/goarch.
func PickServices(m *Manifest, goos, goarch string) (Artifact, error) {
	if m != nil {
		for _, a := range m.Artifacts {
			if a.Kind == KindServices && a.OS == goos && a.Arch == goarch {
				return a, nil
			}
		}
	}
	v := ""
	if m != nil {
		v = m.Version
	}
	return Artifact{}, fmt.Errorf("update: release %s has no services build for %s/%s", v, goos, goarch)
}

// StageOptions tune Stage.
type StageOptions struct {
	// Progress, if set, is called while downloading, at most a few times a
	// second and once at the end. total is the artifact's declared size.
	Progress func(done, total int64)
	// Signed is what FetchManifest returned. If set, it is written to
	// versions/<name>/ as RELEASE-MANIFEST.json and RELEASE-MANIFEST.json.sig.
	Signed SignedManifest
}

// StageResult says what Stage did.
type StageResult struct {
	Name          string
	Version       string
	AlreadyStaged bool
	Bytes         int64 // downloaded; 0 when AlreadyStaged
}

// Stage installs the release m into store as versions/<m.Version> without
// switching current. art must be one of m's artifacts (see PickServices).
func Stage(ctx context.Context, client *http.Client, m *Manifest, art Artifact, store *installdir.Store, opts StageOptions) (StageResult, error) {
	var res StageResult
	if m == nil || m.Version == "" {
		return res, errors.New("update: manifest has no version")
	}
	if buildinfo.IsDirty(m.Version) {
		return res, fmt.Errorf("update: release %s has uncommitted changes (active work); not staging it", m.Version)
	}
	if art.Kind != KindServices {
		return res, fmt.Errorf("update: artifact %q is %q, not a services tarball", art.Name, art.Kind)
	}
	res.Version = m.Version
	// The version is a directory name; installdir checks it again, but
	// refusing here keeps a bad manifest from reaching the filesystem.
	if v := m.Version; v == "" || v == "." || v == ".." || strings.ContainsAny(v, `/\`) || strings.HasPrefix(v, ".") {
		return res, fmt.Errorf("update: release version %q can't name a directory", v)
	}

	if in, err := installdir.ReadInfo(store.Dir(m.Version)); err == nil && in.Version == m.Version {
		res.Name, res.AlreadyStaged = m.Version, true
		return res, nil
	}

	want, base, err := checkArtifact(art)
	if err != nil {
		return res, err
	}

	staged := filepath.Join(store.Home, stagedDir)
	if err := os.MkdirAll(staged, 0o700); err != nil {
		return res, err
	}
	partial := filepath.Join(staged, base+".partial")
	tarball := filepath.Join(staged, base)
	defer func() { _ = os.Remove(partial); _ = os.Remove(tarball) }()

	n, err := download(ctx, client, art, want, partial, opts.Progress)
	if err != nil {
		return res, err
	}
	res.Bytes = n
	// Rename only after the hash matched, so staged/<name> is always a
	// verified file.
	if err := os.Rename(partial, tarball); err != nil {
		return res, err
	}

	dir, err := os.MkdirTemp(staged, "unpack-")
	if err != nil {
		return res, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := unpack(ctx, tarball, dir); err != nil {
		return res, fmt.Errorf("update: unpack %s: %w", art.Name, err)
	}
	if err := checkTree(dir, m.Version); err != nil {
		return res, err
	}

	ir, err := store.Install(dir, installdir.InstallOptions{})
	if err != nil {
		return res, err
	}
	res.Name = ir.Name
	if ir.AlreadyInstalled {
		return res, nil // lost a race with another stager; theirs is the same version
	}
	if err := writeProvenance(store.Dir(ir.Name), opts.Signed.JSON, opts.Signed.Sig); err != nil {
		return res, err
	}
	return res, nil
}

// checkArtifact validates what a manifest says about one download before
// anything is fetched: a sane size, a sha256, and a plain file name. It
// returns the lowercase hash and the name.
func checkArtifact(art Artifact) (want, base string, err error) {
	if art.Size <= 0 || art.Size > maxDownloadBytes {
		return "", "", fmt.Errorf("update: artifact %s declares size %d", art.Name, art.Size)
	}
	want = strings.ToLower(art.SHA256)
	if b, err := hex.DecodeString(want); err != nil || len(b) != sha256.Size {
		return "", "", fmt.Errorf("update: artifact %s has no valid sha256", art.Name)
	}
	base = filepath.Base(art.Name)
	if art.Name == "" || base != art.Name || base == "." || base == ".." || strings.HasPrefix(base, ".") {
		return "", "", fmt.Errorf("update: artifact name %q is not a plain file name", art.Name)
	}
	return want, base, nil
}

// download fetches art.URL into dest, which it removes on any failure. The
// body must be exactly art.Size bytes with sha256 want.
func download(ctx context.Context, client *http.Client, art Artifact, want, dest string, progress func(done, total int64)) (int64, error) {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, art.URL, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("update: download %s: %w", art.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("update: download %s returned %d", art.URL, resp.StatusCode)
	}
	if resp.ContentLength > art.Size {
		return 0, fmt.Errorf("update: %s is %d bytes, the manifest says %d", art.Name, resp.ContentLength, art.Size)
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(dest)
		}
	}()

	h := sha256.New()
	var done int64
	last := time.Now()
	buf := make([]byte, 64<<10)
	// Read one byte past the declared size so a longer body is noticed.
	body := io.LimitReader(resp.Body, art.Size+1)
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		k, rerr := body.Read(buf)
		if k > 0 {
			done += int64(k)
			if done > art.Size {
				return 0, fmt.Errorf("update: %s is longer than the %d bytes the manifest says", art.Name, art.Size)
			}
			h.Write(buf[:k])
			if _, err := f.Write(buf[:k]); err != nil {
				return 0, err
			}
			if progress != nil && time.Since(last) >= progressEvery {
				progress(done, art.Size)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return 0, fmt.Errorf("update: download %s: %w", art.Name, rerr)
		}
	}
	if done != art.Size {
		return 0, fmt.Errorf("update: %s is %d bytes, the manifest says %d (truncated?)", art.Name, done, art.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return 0, fmt.Errorf("update: %s sha256 is %s, the manifest says %s", art.Name, got, want)
	}
	if progress != nil {
		progress(done, art.Size)
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	ok = true
	return done, nil
}

// unpack extracts the .tar.gz at tarball into dir (which exists). It makes
// only regular files and directories, none outside dir, and refuses
// anything else: a release tarball has no use for links or devices, and
// they are how an archive writes outside its own tree.
func unpack(ctx context.Context, tarball, dir string) error {
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)

	var total int64
	for entries := 0; ; entries++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if entries >= maxUnpackEntries {
			return fmt.Errorf("more than %d entries", maxUnpackEntries)
		}
		rel, err := safeName(h.Name)
		if err != nil {
			return err
		}
		if rel == "" { // "./"
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if h.Size < 0 || h.Size > maxUnpackBytes-total {
				return fmt.Errorf("uncompressed size is over %d bytes", int64(maxUnpackBytes))
			}
			total += h.Size
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			// Keep the permission bits, drop setuid/setgid/sticky, and make
			// sure we can read and remove what we wrote.
			mode := os.FileMode(h.Mode).Perm() | 0o600
			// O_EXCL: a duplicate name is an error, and nothing is ever
			// followed through an existing link.
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			_, cerr := io.Copy(out, io.LimitReader(&ctxReader{ctx, tr}, h.Size))
			if err := out.Close(); cerr == nil {
				cerr = err
			}
			if cerr != nil {
				return cerr
			}
			if err := os.Chmod(target, mode); err != nil { // the umask may have cut it
				return err
			}
		default:
			return fmt.Errorf("%q is not a regular file or directory (type %q)", h.Name, string(h.Typeflag))
		}
	}
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// safeName cleans a tar entry name into a slash-separated path relative to
// the root, "" for the root itself. Absolute names and any ".." are errors.
func safeName(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\x00\\") || strings.HasPrefix(name, "/") || filepath.IsAbs(name) {
		return "", fmt.Errorf("unsafe name %q", name)
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return "", fmt.Errorf("unsafe name %q", name)
		}
	}
	c := path.Clean(name)
	if c == "." {
		return "", nil
	}
	if c == ".." || strings.HasPrefix(c, "../") || strings.HasPrefix(c, "/") {
		return "", fmt.Errorf("unsafe name %q", name)
	}
	return c, nil
}

// checkTree confirms the unpacked archive is the release the manifest
// names: it has bin/mads and VERSION.json, VERSION.json says version, and
// every program binary carries that version stamp. installdir names the
// install after the stamp in the binaries, so a tarball whose binaries
// disagree would otherwise land under a different name.
func checkTree(dir, version string) error {
	if st, err := os.Stat(filepath.Join(dir, "bin", "mads")); err != nil || !st.Mode().IsRegular() {
		return errors.New("update: the archive has no bin/mads")
	}
	in, err := installdir.ReadInfo(dir)
	if err != nil {
		return fmt.Errorf("update: the archive has no readable VERSION.json: %w", err)
	}
	if in.Version != version {
		return fmt.Errorf("update: the archive is version %q, but the manifest names %q", in.Version, version)
	}
	got, err := installdir.Describe(filepath.Join(dir, "bin"))
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	if got.Version != version {
		return fmt.Errorf("update: bin/mads is stamped %q, but the manifest names %q", got.Version, version)
	}
	for p, v := range got.Services {
		if v != version {
			return fmt.Errorf("update: bin/%s is %q, but the manifest names %q", p, v, version)
		}
	}
	return nil
}

// writeProvenance keeps the signed manifest next to the version it
// installed. Skipped when the caller didn't pass the bytes.
func writeProvenance(dir string, manifest, sig []byte) error {
	for name, b := range map[string][]byte{manifestFile: manifest, manifestFile + ".sig": sig} {
		if b == nil {
			continue
		}
		tmp, err := os.CreateTemp(dir, ".prov-")
		if err != nil {
			return err
		}
		_, werr := tmp.Write(b)
		if err := tmp.Close(); werr == nil {
			werr = err
		}
		if werr == nil {
			werr = os.Chmod(tmp.Name(), 0o644)
		}
		if werr == nil {
			werr = os.Rename(tmp.Name(), filepath.Join(dir, name))
		}
		if werr != nil {
			_ = os.Remove(tmp.Name())
			return werr
		}
	}
	return nil
}
