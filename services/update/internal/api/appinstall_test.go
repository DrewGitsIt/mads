package api_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
)

// oldAppImage writes a stand-in for an installed rc.2 AppImage: the type-2 magic and some bytes.
func oldAppImage(t *testing.T) (string, []byte) {
	t.Helper()
	body := append([]byte("\x7fELF\x02\x01\x01\x00AI\x02"), []byte("old app")...)
	p := filepath.Join(t.TempDir(), "mads.AppImage")
	if err := os.WriteFile(p, body, 0o755); err != nil {
		t.Fatal(err)
	}
	return p, body
}

func (e *appEnv) install(t *testing.T) (int, string) {
	t.Helper()
	resp := postJSON(t, e.url+"/update/app/install", nil)
	code := resp.StatusCode
	b := decodeJSON[struct {
		Error string `json:"error"`
	}](t, resp)
	return code, b.Error
}

func TestAppInstallForShellWithoutBridge(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{AppKinds: []string{upctl.AppAppImage}})
	dest, old := oldAppImage(t)
	e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{
		Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1, Path: dest, Installer: upctl.InstallerServices,
	})
	e.check(t)
	if code, msg := e.install(t); code != http.StatusConflict {
		t.Fatalf("install before download = %d %q, want 409", code, msg)
	}
	e.stage(t)
	if a := e.app(t); a == nil || a.Action != "install" || a.Installer != upctl.InstallerServices {
		t.Fatalf("status = %+v", a)
	}
	// The staged package stands in for the AppImage; the destination must be a real one.
	want := rel.Apps[upctl.AppAppImage]
	if code, msg := e.install(t); code != http.StatusOK {
		t.Fatalf("install = %d %q", code, msg)
	}
	sum, err := update.HashFile(dest)
	if err != nil || sum != want.SHA256 {
		t.Fatalf("dest hash = %s (%v), want %s", sum, err, want.SHA256)
	}
	if prev, err := os.ReadFile(dest + ".previous"); err != nil || !bytes.Equal(prev, old) {
		t.Errorf(".previous = %q (%v), want the old app", prev, err)
	}
	if fi, _ := os.Stat(dest); fi.Mode().Perm() != 0o755 {
		t.Errorf("mode = %v", fi.Mode())
	}
	// Installing again changes nothing, and the previous one stays the old app.
	if code, _ := e.install(t); code != http.StatusConflict {
		t.Errorf("second install = %d, want 409", code)
	}
	if prev, _ := os.ReadFile(dest + ".previous"); !bytes.Equal(prev, old) {
		t.Errorf(".previous was overwritten by a repeat install")
	}
}

func TestAppInstallRefusals(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{AppKinds: []string{upctl.AppAppImage}})
	t.Run("a shell that installs itself", func(t *testing.T) {
		dest, _ := oldAppImage(t)
		e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1, Path: dest})
		e.check(t)
		e.stage(t)
		if code, _ := e.install(t); code != http.StatusConflict {
			t.Errorf("code = %d, want 409", code)
		}
	})
	t.Run("no shell", func(t *testing.T) {
		e := newAppEnv(t, "v1.0.0", rel, nil)
		if code, _ := e.install(t); code != http.StatusConflict {
			t.Errorf("code = %d, want 409", code)
		}
	})
	t.Run("the file is not an AppImage any more", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "mads.AppImage")
		if err := os.WriteFile(dest, []byte("not an appimage"), 0o755); err != nil {
			t.Fatal(err)
		}
		e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1, Path: dest, Installer: upctl.InstallerServices})
		e.check(t)
		e.stage(t)
		code, msg := e.install(t)
		if code != http.StatusConflict || msg == "" {
			t.Errorf("= %d %q, want 409 with a reason", code, msg)
		}
		if b, _ := os.ReadFile(dest); string(b) != "not an appimage" {
			t.Errorf("the file was touched")
		}
	})
	t.Run("the folder is read-only", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes anywhere")
		}
		dest, _ := oldAppImage(t)
		if err := os.Chmod(filepath.Dir(dest), 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(dest), 0o755) })
		e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1, Path: dest, Installer: upctl.InstallerServices})
		e.check(t)
		e.stage(t)
		if code, _ := e.install(t); code != http.StatusConflict {
			t.Errorf("code = %d, want 409", code)
		}
	})
}
