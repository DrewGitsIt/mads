// Package installdir manages the versioned install layout under MADS_HOME
// (docs/RELEASES-DESIGN.md, "Install layout" and R3):
//
//	$MADS_HOME/versions/<name>/bin/{mads,data,router,session,pipeline,mesh,update}
//	                          /ui/
//	                          /VERSION.json
//	$MADS_HOME/current  -> versions/<name>     (relative symlink)
//	$MADS_HOME/previous -> versions/<name>     (rollback target)
//
// A process started from versions/<name>/bin keeps starting its children
// from that directory (os.Executable resolves the symlink), so flipping
// current never mixes versions in a running install (E1).
package installdir

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/localauth"
)

// Programs are the seven binaries an install holds, mads first.
var Programs = []string{"mads", "data", "router", "session", "pipeline", "mesh", "update"}

const (
	versionsDir  = "versions"
	currentLink  = "current"
	previousLink = "previous"
	versionFile  = "VERSION.json"
	// Unreadable is a service version when its binary has no readable build info.
	Unreadable = "unreadable"
)

// ErrNoCurrent: nothing is installed (no current pointer).
var ErrNoCurrent = errors.New("no current install")

// Info is VERSION.json.
type Info struct {
	Version     string            `json:"version"`
	Dirty       bool              `json:"dirty"`
	Commit      string            `json:"commit,omitempty"`
	InstalledAt time.Time         `json:"installed_at"`
	Services    map[string]string `json:"services"`
}

// composed: some program's version differs from the install's, so the
// version alone doesn't identify these bytes (decision 8).
func (in Info) composed() bool {
	for _, v := range in.Services {
		if v != in.Version {
			return true
		}
	}
	return false
}

// Version is one installed version directory.
type Version struct {
	Name     string `json:"name"`
	Info     Info   `json:"info"`
	Current  bool   `json:"current"`
	Previous bool   `json:"previous"`
	InUse    bool   `json:"in_use"`
	// Err is set when VERSION.json is missing or unreadable.
	Err string `json:"error,omitempty"`
}

// Store is an install under Home.
type Store struct {
	Home string
	// Running lists the executable paths of running processes. Tests
	// replace it; nil means this machine's processes.
	Running func() ([]string, error)
}

// New returns the Store for home; "" means $MADS_HOME, else ~/.mads.
func New(home string) *Store {
	if home == "" {
		home = localauth.DefaultHome()
	}
	return &Store{Home: home}
}

func (s *Store) versionsPath() string { return filepath.Join(s.Home, versionsDir) }

// Dir is the directory of version name.
func (s *Store) Dir(name string) string { return filepath.Join(s.versionsPath(), name) }

func validName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, `/\`) && name != "." && name != ".."
}

// pointerName is the version a pointer ("current"/"previous") names, "" if
// it is absent or not a versions/<name> link.
func (s *Store) pointerName(link string) string {
	t, err := os.Readlink(filepath.Join(s.Home, link))
	if err != nil {
		return ""
	}
	t = filepath.ToSlash(t)
	if filepath.ToSlash(filepath.Dir(t)) != versionsDir {
		return ""
	}
	return filepath.Base(t)
}

// CurrentDir is the resolved directory current points at, ErrNoCurrent if none.
func (s *Store) CurrentDir() (string, error) {
	name := s.pointerName(currentLink)
	if name == "" {
		return "", ErrNoCurrent
	}
	d := s.Dir(name)
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return "", fmt.Errorf("current points at %s, which is missing: %w", name, ErrNoCurrent)
	}
	return d, nil
}

// ReadInfo reads dir's VERSION.json.
func ReadInfo(dir string) (Info, error) {
	var in Info
	b, err := os.ReadFile(filepath.Join(dir, versionFile))
	if err != nil {
		return in, err
	}
	return in, json.Unmarshal(b, &in)
}

// Current is the current version.
func (s *Store) Current() (Version, error) {
	name := s.pointerName(currentLink)
	if name == "" {
		return Version{}, ErrNoCurrent
	}
	d, err := s.CurrentDir()
	if err != nil {
		return Version{}, err
	}
	in, err := ReadInfo(d)
	if err != nil {
		return Version{}, fmt.Errorf("current (%s): %w", name, err)
	}
	return Version{Name: name, Info: in, Current: true, Previous: s.pointerName(previousLink) == name}, nil
}

// List returns every installed version, newest first. InUse is best-effort
// (false when running processes can't be listed).
func (s *Store) List() ([]Version, error) {
	ents, err := os.ReadDir(s.versionsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cur, prev := s.pointerName(currentLink), s.pointerName(previousLink)
	inUse, _ := s.InUse()
	var out []Version
	for _, e := range ents {
		if !e.IsDir() || !validName(e.Name()) {
			continue
		}
		v := Version{Name: e.Name(), Current: e.Name() == cur, Previous: e.Name() == prev, InUse: inUse[e.Name()]}
		in, err := ReadInfo(s.Dir(e.Name()))
		if err != nil {
			v.Err = err.Error()
		}
		v.Info = in
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Info.InstalledAt.Equal(out[j].Info.InstalledAt) {
			return out[i].Info.InstalledAt.After(out[j].Info.InstalledAt)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// InstallOptions tune Install.
type InstallOptions struct {
	// Force reinstalls a clean version whose directory already exists.
	Force bool
}

// InstallResult says what Install did.
type InstallResult struct {
	Name             string
	AlreadyInstalled bool
	Info             Info
}

// Install stages the programs and UI under from (from/bin/<program>,
// from/ui) into versions/.staging-*, then renames it to versions/<name>.
// Anything missing from from is taken from current (hard-linked, else
// copied): decision 8, a composed version. It is an error to have to fill
// from a current that doesn't exist.
func (s *Store) Install(from string, opt InstallOptions) (InstallResult, error) {
	var res InstallResult
	if err := os.MkdirAll(s.versionsPath(), 0o755); err != nil {
		return res, err
	}
	stage, err := os.MkdirTemp(s.versionsPath(), ".staging-")
	if err != nil {
		return res, err
	}
	defer func() { _ = os.RemoveAll(stage) }() // a no-op once renamed into place

	curDir, curErr := s.CurrentDir()
	fill := func(what string) (string, error) {
		if curErr != nil {
			return "", fmt.Errorf("%s is missing from %s and there is no current install to take it from (build all of it, or install a complete one first)", what, from)
		}
		return curDir, nil
	}

	if err := os.MkdirAll(filepath.Join(stage, "bin"), 0o755); err != nil {
		return res, err
	}
	for _, p := range Programs {
		src := filepath.Join(from, "bin", p)
		link := false
		if st, err := os.Stat(src); err != nil || !st.Mode().IsRegular() {
			d, err := fill("bin/" + p)
			if err != nil {
				return res, err
			}
			src, link = filepath.Join(d, "bin", p), true
			if _, err := os.Stat(src); err != nil {
				return res, fmt.Errorf("bin/%s is missing from %s and from current: %w", p, from, err)
			}
		}
		if err := copyFile(src, filepath.Join(stage, "bin", p), link); err != nil {
			return res, err
		}
	}
	uiSrc, link := filepath.Join(from, "ui"), false
	if st, err := os.Stat(uiSrc); err != nil || !st.IsDir() {
		d, err := fill("ui/")
		if err != nil {
			return res, err
		}
		uiSrc, link = filepath.Join(d, "ui"), true
	}
	if err := copyTree(uiSrc, filepath.Join(stage, "ui"), link); err != nil {
		return res, err
	}

	info, err := buildInfo(filepath.Join(stage, "bin"))
	if err != nil {
		return res, err
	}
	name := info.Version
	if info.Dirty || info.Version == buildinfo.Unstamped || info.composed() {
		h, err := hashBin(filepath.Join(stage, "bin"))
		if err != nil {
			return res, err
		}
		name += "+" + h
	}
	if !validName(name) {
		return res, fmt.Errorf("version %q can't name a directory", name)
	}
	res.Name = name
	dest := s.Dir(name)
	_, statErr := os.Stat(dest)
	exists := statErr == nil
	if exists && !opt.Force {
		// A clean version is the same build as itself; a dirty one's name
		// carries its content hash, so it is the same bytes too.
		res.AlreadyInstalled = true
		if in, err := ReadInfo(dest); err == nil {
			res.Info = in
		}
		return res, nil
	}
	info.InstalledAt = time.Now().UTC().Truncate(time.Second)
	res.Info = info
	b, _ := json.MarshalIndent(info, "", "  ")
	if err := os.WriteFile(filepath.Join(stage, versionFile), append(b, '\n'), 0o644); err != nil {
		return res, err
	}
	if err := os.Chmod(stage, 0o755); err != nil { // MkdirTemp makes it 0700
		return res, err
	}
	if exists {
		// --force: move the old directory aside first (running processes
		// keep their open files), then put the new one in its place.
		old, err := os.MkdirTemp(s.versionsPath(), ".old-")
		if err != nil {
			return res, err
		}
		defer func() { _ = os.RemoveAll(old) }()
		if err := os.Rename(dest, filepath.Join(old, "v")); err != nil {
			return res, err
		}
	}
	if err := os.Rename(stage, dest); err != nil {
		return res, err
	}
	return res, nil
}

// Switch repoints current at versions/<name> and sets previous to what
// current pointed at. Both are atomic renames of a fresh relative symlink.
func (s *Store) Switch(name string) error {
	if !validName(name) {
		return fmt.Errorf("invalid version name %q", name)
	}
	if st, err := os.Stat(s.Dir(name)); err != nil || !st.IsDir() {
		return fmt.Errorf("version %q is not installed (mads versions list)", name)
	}
	if runtime.GOOS == "windows" {
		return errors.New("switching versions is not supported on Windows yet (symlinks need privileges; the pointer file is a later phase)")
	}
	old := s.pointerName(currentLink)
	if old == name {
		return nil
	}
	if old != "" {
		if err := s.setPointer(previousLink, old); err != nil {
			return err
		}
	}
	return s.setPointer(currentLink, name)
}

func (s *Store) setPointer(link, name string) error {
	tmp := filepath.Join(s.Home, fmt.Sprintf(".%s.tmp-%d", link, time.Now().UnixNano()))
	if err := os.Symlink(filepath.Join(versionsDir, name), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(s.Home, link)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// GCResult is what GC did.
type GCResult struct {
	Removed []string
	// Kept maps each kept version to why.
	Kept map[string]string
}

// GC deletes versions that are not current, not previous, not among the
// keep newest by installed_at, and not in use by a running process. If it
// can't tell what is running it deletes nothing and says so. Directories
// without a readable VERSION.json aren't ours to judge and are kept.
func (s *Store) GC(keep int) (GCResult, error) {
	res := GCResult{Kept: map[string]string{}}
	inUse, err := s.InUse()
	if err != nil {
		return res, fmt.Errorf("can't tell which versions are running (%v); deleted nothing", err)
	}
	vs, err := s.List()
	if err != nil {
		return res, err
	}
	s.sweepStale()
	for i, v := range vs { // newest first
		why := ""
		switch {
		case v.Err != "":
			why = "no readable VERSION.json"
		case v.Current:
			why = "current"
		case v.Previous:
			why = "previous"
		case inUse[v.Name]:
			why = "in use by a running process"
		case i < keep:
			why = fmt.Sprintf("among the %d newest", keep)
		}
		if why != "" {
			res.Kept[v.Name] = why
			continue
		}
		if err := os.RemoveAll(s.Dir(v.Name)); err != nil {
			return res, err
		}
		res.Removed = append(res.Removed, v.Name)
	}
	return res, nil
}

// sweepStale removes leftover staging/old directories from interrupted
// installs, once they are an hour old.
func (s *Store) sweepStale() {
	ents, _ := os.ReadDir(s.versionsPath())
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".staging-") && !strings.HasPrefix(e.Name(), ".old-") {
			continue
		}
		if st, err := e.Info(); err == nil && time.Since(st.ModTime()) > time.Hour {
			_ = os.RemoveAll(filepath.Join(s.versionsPath(), e.Name()))
		}
	}
}

// InUse reports which versions have a running process whose executable is
// inside their directory.
func (s *Store) InUse() (map[string]bool, error) {
	list := s.Running
	if list == nil {
		list = runningExecutables
	}
	exes, err := list()
	if err != nil {
		return nil, err
	}
	root := s.versionsPath()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	out := map[string]bool{}
	for _, exe := range exes {
		for _, p := range []string{exe, evalOr(exe)} {
			rel, err := filepath.Rel(root, p)
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
				continue
			}
			out[strings.Split(filepath.ToSlash(rel), "/")[0]] = true
		}
	}
	return out, nil
}

func evalOr(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func hashBin(bin string) (string, error) {
	h := sha256.New()
	for _, p := range Programs {
		f, err := os.Open(filepath.Join(bin, p))
		if err != nil {
			return "", err
		}
		_, _ = io.WriteString(h, p+"\x00")
		_, err = io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:8], nil
}

// copyFile hard-links src to dst when link is set (falling back to a copy),
// else copies; either way the exec bits are kept.
func copyFile(src, dst string, link bool) error {
	if link {
		if err := os.Link(src, dst); err == nil {
			return nil
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, st.Mode().Perm())
}

func copyTree(src, dst string, link bool) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, target)
		default:
			return copyFile(p, target, link)
		}
	})
}
