// Package appdiscover finds, from outside, the AppImage file that a running
// mads app shell was started from, for shells from before the update bridge
// (rc.3 and earlier). Those shells never tell `mads up` what they are
// (MADS_APP_*), and they clean APPIMAGE out of the environment of the
// services they start, so `mads up` has to look for it.
//
// What makes it reliable: `mads up`'s parent is the shell's Electron main
// process, a child of the AppImage runtime's mount (/tmp/.mount_XXXX, a FUSE
// mount whose filesystem type is "fuse.<AppImage file name>"). The runtime
// puts APPIMAGE (the file's path) and APPDIR (the mount) into Electron's
// environment, and /proc/<pid>/environ keeps them as they were at exec. The
// answer is accepted only when all of these agree: Electron's executable lies
// under APPDIR, APPDIR is a fuse mount named for the file, the file is a
// regular AppImage (ELF with the type-2 magic) owned by this user in a
// directory this user can write, and the mount says which version it is
// (mads.desktop's X-AppImage-Version). Anything else is "not found", and the
// caller falls back to the old "download the new app by hand".
//
// Linux only: /proc is the source.
package appdiscover

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Found is an AppImage shell discovered from outside.
type Found struct {
	// Path is the AppImage file (symlinks resolved).
	Path string
	// Version is the app's own version, e.g. 0.1.0-rc.2, from the mount.
	Version string
	// Mount is the shell's APPDIR.
	Mount string
}

// Env is where discovery reads the world: a fake of /proc for the tests.
type Env struct {
	ProcDir string // "/proc"
	UID     int
}

// DefaultEnv reads the real /proc as the current user.
func DefaultEnv() Env { return Env{ProcDir: "/proc", UID: os.Geteuid()} }

// ErrNotFound: no AppImage shell was found behind this process; the reason is in the message.
var ErrNotFound = errors.New("appdiscover: no AppImage shell found")

func notFound(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrNotFound, fmt.Sprintf(format, a...))
}

// Parent finds the AppImage shell that is the parent process of this one.
func Parent() (Found, error) { return Find(DefaultEnv(), os.Getppid()) }

// Find finds the AppImage shell whose Electron main process is pid.
func Find(e Env, pid int) (Found, error) {
	if pid <= 1 {
		return Found{}, notFound("no parent process")
	}
	proc := filepath.Join(e.ProcDir, fmt.Sprint(pid))
	raw, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		return Found{}, notFound("can't read the parent's environment: %v", err)
	}
	vars := envMap(raw)
	img, dir := vars["APPIMAGE"], vars["APPDIR"]
	if img == "" || dir == "" || !filepath.IsAbs(img) || !filepath.IsAbs(dir) {
		return Found{}, notFound("the parent isn't running from an AppImage")
	}
	dir = filepath.Clean(dir)
	exe, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil {
		return Found{}, notFound("can't read the parent's program: %v", err)
	}
	if !within(dir, exe) {
		return Found{}, notFound("the parent's program %s isn't inside %s", exe, dir)
	}
	mounts, err := os.ReadFile(filepath.Join(e.ProcDir, "self", "mountinfo"))
	if err != nil {
		return Found{}, notFound("can't read the mount table: %v", err)
	}
	fstype, ok := mountType(mounts, dir)
	if !ok || fstype != "fuse."+filepath.Base(img) {
		return Found{}, notFound("%s isn't a mount of %s", dir, filepath.Base(img))
	}
	path, err := CheckFile(img, e.UID)
	if err != nil {
		return Found{}, err
	}
	ver := mountVersion(dir)
	if ver == "" {
		return Found{}, notFound("the app's version isn't readable from %s", dir)
	}
	return Found{Path: path, Version: ver, Mount: dir}, nil
}

// CheckFile says whether path is an AppImage this user can replace, and
// returns it with symlinks resolved: a regular file, ELF with the AppImage
// type-2 magic, owned by uid, in a directory uid can write. The Update
// Service runs it again right before it replaces the file.
func CheckFile(path string, uid int) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", notFound("the app file %s isn't there: %v", path, err)
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", notFound("%v", err)
	}
	if !fi.Mode().IsRegular() {
		return "", notFound("%s isn't a regular file", real)
	}
	if owner, ok := fileOwner(fi); ok && owner != uid {
		return "", notFound("%s belongs to another user", real)
	}
	f, err := os.Open(real)
	if err != nil {
		return "", notFound("%v", err)
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 11)
	if _, err := f.ReadAt(head, 0); err != nil || !IsAppImageHeader(head) {
		return "", notFound("%s isn't an AppImage", real)
	}
	if err := unix.Access(filepath.Dir(real), unix.W_OK|unix.X_OK); err != nil {
		return "", notFound("the folder %s isn't writable by you", filepath.Dir(real))
	}
	return real, nil
}

// IsAppImageHeader: the first 11 bytes of a type-2 AppImage, an ELF whose
// e_ident padding carries "AI" and the type (2) at offsets 8 to 10.
func IsAppImageHeader(head []byte) bool {
	return len(head) >= 11 && bytes.Equal(head[:4], []byte("\x7fELF")) && head[8] == 'A' && head[9] == 'I' && head[10] == 2
}

func envMap(raw []byte) map[string]string {
	out := map[string]string{}
	for _, kv := range bytes.Split(raw, []byte{0}) {
		if k, v, ok := bytes.Cut(kv, []byte{'='}); ok {
			switch string(k) {
			case "APPIMAGE", "APPDIR":
				out[string(k)] = string(v)
			}
		}
	}
	return out
}

func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, filepath.Clean(p))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

// mountType is the filesystem type of the mount at dir in a mountinfo table.
func mountType(mountinfo []byte, dir string) (string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(mountinfo))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		// id parent major:minor root mountpoint opts [optional...] - fstype source superopts
		line := sc.Text()
		pre, post, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		f := strings.Fields(pre)
		if len(f) < 5 || unescapeMount(f[4]) != dir {
			continue
		}
		if g := strings.Fields(post); len(g) > 0 {
			return g[0], true
		}
	}
	return "", false
}

// unescapeMount undoes mountinfo's octal escapes (\040 for a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var n int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%03o", &n); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mountVersion reads X-AppImage-Version from the .desktop file at the top of
// the mount, which electron-builder writes from package.json's version.
func mountVersion(dir string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".desktop") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "X-AppImage-Version="); ok {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}
