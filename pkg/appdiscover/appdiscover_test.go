package appdiscover

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var magic = []byte("\x7fELF\x02\x01\x01\x00AI\x02rest")

type world struct {
	proc, mount, img string
	pid              int
	env              Env
}

// newWorld lays out a fake /proc and a fake AppImage mount around a real file.
func newWorld(t *testing.T) *world {
	t.Helper()
	root := t.TempDir()
	w := &world{proc: filepath.Join(root, "proc"), mount: filepath.Join(root, ".mount_mads-abc"), img: filepath.Join(root, "apps", "mads.AppImage"), pid: 4242}
	for _, d := range []string{filepath.Join(w.proc, "4242"), filepath.Join(w.proc, "self"), w.mount, filepath.Dir(w.img)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	must(t, os.WriteFile(w.img, magic, 0o755))
	must(t, os.WriteFile(filepath.Join(w.mount, "mads.desktop"), []byte("[Desktop Entry]\nName=mads\nX-AppImage-Version=0.1.0-rc.2\n"), 0o644))
	w.set(t, "environ", fmt.Sprintf("HOME=/h\x00APPIMAGE=%s\x00APPDIR=%s\x00", w.img, w.mount))
	must(t, os.Symlink(filepath.Join(w.mount, "mads"), filepath.Join(w.proc, "4242", "exe")))
	w.setMounts(t, fmt.Sprintf("990 33 0:124 / %s ro,nosuid shared:1 - fuse.mads.AppImage mads.AppImage ro,user_id=1\n", w.mount))
	w.env = Env{ProcDir: w.proc, UID: os.Geteuid()}
	return w
}

func (w *world) set(t *testing.T, name, content string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(w.proc, "4242", name), []byte(content), 0o644))
}

func (w *world) setMounts(t *testing.T, s string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(w.proc, "self", "mountinfo"), []byte(s), 0o644))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestFindsTheShellsAppImage(t *testing.T) {
	w := newWorld(t)
	f, err := Find(w.env, w.pid)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(w.img)
	if f.Path != want || f.Version != "0.1.0-rc.2" || f.Mount != w.mount {
		t.Errorf("found %+v", f)
	}
}

func TestFindRefusals(t *testing.T) {
	tests := []struct {
		name   string
		break_ func(t *testing.T, w *world)
		why    string
	}{
		{"not an AppImage run", func(t *testing.T, w *world) { w.set(t, "environ", "HOME=/h\x00") }, "isn't running from an AppImage"},
		{"parent's program is elsewhere", func(t *testing.T, w *world) {
			must(t, os.Remove(filepath.Join(w.proc, "4242", "exe")))
			must(t, os.Symlink("/bin/zsh", filepath.Join(w.proc, "4242", "exe")))
		}, "isn't inside"},
		{"program is the mount itself, not under it", func(t *testing.T, w *world) {
			must(t, os.Remove(filepath.Join(w.proc, "4242", "exe")))
			must(t, os.Symlink(w.mount+"-evil/mads", filepath.Join(w.proc, "4242", "exe")))
		}, "isn't inside"},
		{"no such mount", func(t *testing.T, w *world) { w.setMounts(t, "") }, "isn't a mount"},
		{"mount of another file", func(t *testing.T, w *world) {
			w.setMounts(t, fmt.Sprintf("1 2 0:1 / %s ro - fuse.other.AppImage x ro\n", w.mount))
		}, "isn't a mount of mads.AppImage"},
		{"mount is not fuse", func(t *testing.T, w *world) {
			w.setMounts(t, fmt.Sprintf("1 2 0:1 / %s ro - tmpfs x ro\n", w.mount))
		}, "isn't a mount"},
		{"file is not an AppImage", func(t *testing.T, w *world) { must(t, os.WriteFile(w.img, []byte("#!/bin/sh\n"), 0o755)) }, "isn't an AppImage"},
		{"file is gone", func(t *testing.T, w *world) { must(t, os.Remove(w.img)) }, "isn't there"},
		{"file is a directory", func(t *testing.T, w *world) {
			must(t, os.Remove(w.img))
			must(t, os.Mkdir(w.img, 0o755))
		}, "isn't a regular file"},
		{"version unreadable", func(t *testing.T, w *world) { must(t, os.Remove(filepath.Join(w.mount, "mads.desktop"))) }, "version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			tc.break_(t, w)
			_, err := Find(w.env, w.pid)
			if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), tc.why) {
				t.Errorf("err = %v, want not found containing %q", err, tc.why)
			}
		})
	}
	t.Run("init", func(t *testing.T) {
		if _, err := Find(newWorld(t).env, 1); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("someone else's file", func(t *testing.T) {
		w := newWorld(t)
		w.env.UID = os.Geteuid() + 1
		if _, err := Find(w.env, w.pid); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestFindFollowsASymlinkedAppImage(t *testing.T) {
	w := newWorld(t)
	link := filepath.Join(t.TempDir(), "mads.AppImage")
	must(t, os.Symlink(w.img, link))
	w.set(t, "environ", fmt.Sprintf("APPIMAGE=%s\x00APPDIR=%s\x00", link, w.mount))
	f, err := Find(w.env, w.pid)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.EvalSymlinks(w.img); f.Path != want {
		t.Errorf("path = %s, want the target %s", f.Path, want)
	}
}

func TestReadOnlyFolderIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	w := newWorld(t)
	must(t, os.Chmod(filepath.Dir(w.img), 0o555))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(w.img), 0o755) })
	if _, err := Find(w.env, w.pid); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want not found", err)
	}
}

func TestMountEscapes(t *testing.T) {
	typ, ok := mountType([]byte(`5 1 0:9 / /tmp/.mount_a\040b rw - fuse.x.AppImage s rw`+"\n"), "/tmp/.mount_a b")
	if !ok || typ != "fuse.x.AppImage" {
		t.Errorf("= %q %v", typ, ok)
	}
}

func TestHeader(t *testing.T) {
	if !IsAppImageHeader(magic) || IsAppImageHeader([]byte("\x7fELF\x02\x01\x01\x00\x00\x00\x00")) || IsAppImageHeader(nil) {
		t.Error("header check")
	}
}
