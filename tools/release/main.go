// Command release is the release pipeline's Go helper (docs/RELEASES-DESIGN.md,
// R2a). It lives under tools/ so no release binary can link it
// (scripts/release-gate.sh and scripts/releasegate enforce that), and the
// shell scripts call it with `go run ./tools/release`.
//
//	release versionjson [-expect V] [-o FILE] BINDIR      VERSION.json for the programs in BINDIR
//	release pack -o OUT.tar.gz [-mtime SECS] STAGEDIR
//	release manifest -dir OUTDIR -version V [-notes-file F] [-mesh-api N] [-shell-api N]
//	release verify [-keys PEMFILE] [-artifacts DIR] MANIFEST SIG
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/shellapi"
	"github.com/drewkidwell/mads/pkg/update"
)

// downloadBase is where a release's files are published.
const downloadBase = "https://github.com/DrewGitsIt/mads/releases/download"

func main() {
	if len(os.Args) < 2 {
		fatalf("usage: release versionjson|pack|manifest|verify ...")
	}
	var err error
	switch os.Args[1] {
	case "versionjson":
		err = versionJSON(os.Args[2:])
	case "pack":
		err = pack(os.Args[2:])
	case "manifest":
		err = manifest(os.Args[2:])
	case "verify":
		err = verify(os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fatalf("release %s: %v", os.Args[1], err)
	}
}

func fatalf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(1)
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

// versionJSON writes the VERSION.json a tarball carries. installed_at is
// left out: it is when a machine installs the release, and `mads versions
// install` sets it.
func versionJSON(args []string) error {
	f := newFlags("versionjson")
	out := f.String("o", "", "write here instead of stdout")
	expect := f.String("expect", "", "fail unless every program carries exactly this version")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("want one argument: BINDIR")
	}
	in, err := installdir.Describe(f.Arg(0))
	if err != nil {
		return err
	}
	// A release is one version across all seven programs (decision 8's
	// composed versions are for local builds, not tarballs).
	for p, v := range in.Services {
		if *expect != "" && v != *expect {
			return fmt.Errorf("bin/%s reads as version %q, want %q (was it built without the version stamp, or with -trimpath?)", p, v, *expect)
		}
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	delete(m, "installed_at")
	b, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if *out == "" {
		_, err = os.Stdout.Write(b)
		return err
	}
	return os.WriteFile(*out, b, 0o644)
}

// pack writes the contents of STAGEDIR as a tar.gz with sorted entries,
// root ownership and one fixed mtime, so the same inputs make the same
// bytes (and the same sha256 in the manifest).
func pack(args []string) error {
	f := newFlags("pack")
	out := f.String("o", "", "output .tar.gz (required)")
	mtime := f.Int64("mtime", 0, "mtime for every entry, Unix seconds")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 || *out == "" {
		return errors.New("want -o OUT.tar.gz and one argument: STAGEDIR")
	}
	root := f.Arg(0)
	var rels []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(rels)
	of, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer func() { _ = of.Close() }()
	gz, _ := gzip.NewWriterLevel(of, gzip.BestCompression)
	tw := tar.NewWriter(gz)
	mt := time.Unix(*mtime, 0).UTC()
	for _, rel := range rels {
		p := filepath.Join(root, rel)
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		link := ""
		if st.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		h, err := tar.FileInfoHeader(st, link)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if st.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		h.ModTime, h.AccessTime, h.ChangeTime = mt, time.Time{}, time.Time{}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if st.Mode().IsRegular() {
			src, err := os.Open(p)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, src)
			_ = src.Close()
			if err != nil {
				return err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return of.Close()
}

var servicesName = regexp.MustCompile(`^mads-services_(.+)_([a-z0-9]+)_([a-z0-9]+)\.tar\.gz$`)

// appName matches the Electron packages (ui/electron-builder.yml's
// artifactName): mads-app_<v>_linux_<arch>.AppImage or .deb, and
// mads-app_<v>_darwin_<arch>.dmg (first install) or .zip (what the app's update
// installs).
var appName = regexp.MustCompile(`^mads-app_(.+)_([a-z0-9]+)_([a-z0-9]+)\.(?:AppImage|deb|dmg|zip)$`)

// manifest builds manifest.json and SHA256SUMS from the services tarballs
// and app packages in -dir. At least one services tarball must be there; the
// app packages are optional, so a services-only build still works.
func manifest(args []string) error {
	f := newFlags("manifest")
	dir := f.String("dir", "", "release output directory (required)")
	version := f.String("version", "", "release version, e.g. v0.4.0 (required)")
	notesFile := f.String("notes-file", "", "file holding the release notes")
	meshAPI := f.Int("mesh-api", 0, "mesh wire contract version (required)")
	shellAPI := f.Int("shell-api", shellapi.Required, "shell-services contract version (default: pkg/shellapi.Required)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *version == "" || *meshAPI == 0 {
		return errors.New("-dir, -version and -mesh-api are required")
	}
	m := update.Manifest{Version: *version, PublishedAt: time.Now().UTC().Truncate(time.Second), ShellAPI: *shellAPI, MeshAPI: *meshAPI, Artifacts: []update.Artifact{}}
	if *notesFile != "" {
		b, err := os.ReadFile(*notesFile)
		if err != nil {
			return err
		}
		m.Notes = strings.TrimSpace(string(b))
	}
	var sums strings.Builder
	for _, kind := range []struct {
		glob string
		re   *regexp.Regexp
		kind string
	}{
		{"mads-services_*.tar.gz", servicesName, update.KindServices},
		{"mads-app_*", appName, update.KindApp},
	} {
		names, err := filepath.Glob(filepath.Join(*dir, kind.glob))
		if err != nil {
			return err
		}
		sort.Strings(names)
		for _, p := range names {
			name := filepath.Base(p)
			sm := kind.re.FindStringSubmatch(name)
			if sm == nil || sm[1] != *version {
				return fmt.Errorf("%s is not a %s file of %s", name, kind.kind, *version)
			}
			sum, size, err := hashFile(p)
			if err != nil {
				return err
			}
			m.Artifacts = append(m.Artifacts, update.Artifact{
				Kind: kind.kind, OS: sm[2], Arch: sm[3], Name: name,
				URL: downloadBase + "/" + *version + "/" + name, SHA256: sum, Size: size,
			})
			fmt.Fprintf(&sums, "%s  %s\n", sum, name)
		}
	}
	if !slices.ContainsFunc(m.Artifacts, func(a update.Artifact) bool { return a.Kind == update.KindServices }) {
		return fmt.Errorf("no mads-services_*.tar.gz in %s", *dir)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, "manifest.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(*dir, "SHA256SUMS"), []byte(sums.String()), 0o644)
}

func hashFile(p string) (sum string, size int64, err error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	size, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), size, err
}

// verify checks a manifest's signature the way the updater will, and with
// -artifacts also that every listed file next to it matches its hash.
func verify(args []string) error {
	f := newFlags("verify")
	keys := f.String("keys", "", "PEM file of trusted public keys (default: the keys built into pkg/update)")
	artDir := f.String("artifacts", "", "directory holding the artifacts, to check their sha256 and size")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 2 {
		return errors.New("want two arguments: MANIFEST SIG")
	}
	var trusted, err = update.TrustedKeys()
	if *keys != "" {
		var b []byte
		if b, err = os.ReadFile(*keys); err == nil {
			trusted, err = update.ParsePublicKeys(b)
		}
	}
	if err != nil {
		return err
	}
	mb, err := os.ReadFile(f.Arg(0))
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(f.Arg(1))
	if err != nil {
		return err
	}
	m, err := update.Verify(mb, sig, trusted)
	if err != nil {
		return err
	}
	for _, a := range m.Artifacts {
		if *artDir == "" {
			break
		}
		sum, size, err := hashFile(filepath.Join(*artDir, filepath.Base(a.Name)))
		if err != nil {
			return err
		}
		if sum != a.SHA256 || size != a.Size {
			return fmt.Errorf("%s does not match the signed manifest", a.Name)
		}
	}
	fmt.Printf("verified: %s, %d artifacts, signed by 1 of %d trusted keys\n", m.Version, len(m.Artifacts), len(trusted))
	return nil
}
