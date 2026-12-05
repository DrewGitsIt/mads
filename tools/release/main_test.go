package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
)

func stage(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for p, body := range map[string]string{"bin/mads": "x", "ui/index.html": "<html>", "VERSION.json": "{}"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(d, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, p), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestPackIsDeterministic(t *testing.T) {
	d, out := stage(t), t.TempDir()
	a, b := filepath.Join(out, "a.tar.gz"), filepath.Join(out, "b.tar.gz")
	for _, o := range []string{a, b} {
		if err := pack([]string{"-o", o, "-mtime", "1000", d}); err != nil {
			t.Fatal(err)
		}
	}
	ha, _, _ := hashFile(a)
	hb, _, _ := hashFile(b)
	if ha != hb {
		t.Fatal("same inputs, different tarballs")
	}
	f, _ := os.Open(a)
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.Uid != 0 || h.ModTime.Unix() != 1000 {
			t.Errorf("%s: uid %d mtime %v", h.Name, h.Uid, h.ModTime)
		}
	}
	want := []string{"VERSION.json", "bin/", "bin/mads", "ui/", "ui/index.html"}
	if len(names) != len(want) {
		t.Fatalf("entries %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("entries %v, want %v", names, want)
		}
	}
}

func TestManifestAndVerify(t *testing.T) {
	out := t.TempDir()
	if err := pack([]string{"-o", filepath.Join(out, "mads-services_v1.0.0_linux_amd64.tar.gz"), stage(t)}); err != nil {
		t.Fatal(err)
	}
	if err := manifest([]string{"-dir", out, "-version", "v1.0.0", "-mesh-api", "2"}); err != nil {
		t.Fatal(err)
	}
	mb, _ := os.ReadFile(filepath.Join(out, "manifest.json"))

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(pub)
	keyf := filepath.Join(out, "pub.pem")
	_ = os.WriteFile(keyf, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644)
	sigf := filepath.Join(out, "manifest.json.sig")
	_ = os.WriteFile(sigf, ed25519.Sign(priv, mb), 0o644)

	mf := filepath.Join(out, "manifest.json")
	if err := verify([]string{"-keys", keyf, "-artifacts", out, mf, sigf}); err != nil {
		t.Fatal(err)
	}
	if _, err := update.Verify(mb, ed25519.Sign(priv, mb), []ed25519.PublicKey{pub}); err != nil {
		t.Fatal(err)
	}
	// One flipped byte in the manifest must fail.
	mb[len(mb)/2] ^= 1
	_ = os.WriteFile(mf, mb, 0o644)
	if err := verify([]string{"-keys", keyf, mf, sigf}); err == nil {
		t.Fatal("tampered manifest verified")
	}
}

func TestManifestListsAppPackages(t *testing.T) {
	out := t.TempDir()
	if err := pack([]string{"-o", filepath.Join(out, "mads-services_v1.0.0_linux_amd64.tar.gz"), stage(t)}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"mads-app_v1.0.0_linux_amd64.AppImage", "mads-app_v1.0.0_linux_amd64.deb"} {
		if err := os.WriteFile(filepath.Join(out, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := manifest([]string{"-dir", out, "-version", "v1.0.0", "-mesh-api", "2"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(out, "manifest.json"))
	var m update.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var apps int
	for _, a := range m.Artifacts {
		if a.Kind == update.KindApp {
			apps++
			if a.OS != "linux" || a.Arch != "amd64" || a.Size == 0 || a.SHA256 == "" {
				t.Errorf("bad app artifact %+v", a)
			}
		}
	}
	if apps != 2 || len(m.Artifacts) != 3 {
		t.Fatalf("want 1 services + 2 app artifacts, got %+v", m.Artifacts)
	}
	sums, _ := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if n := bytes.Count(sums, []byte("\n")); n != 3 {
		t.Errorf("SHA256SUMS has %d lines, want 3", n)
	}
}

func TestManifestListsMacPackages(t *testing.T) {
	out := t.TempDir()
	for _, a := range []string{"amd64", "arm64"} {
		if err := pack([]string{"-o", filepath.Join(out, "mads-services_v1.0.0_darwin_"+a+".tar.gz"), stage(t)}); err != nil {
			t.Fatal(err)
		}
		for _, ext := range []string{"dmg", "zip"} {
			if err := os.WriteFile(filepath.Join(out, "mads-app_v1.0.0_darwin_"+a+"."+ext), []byte(a+ext), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := manifest([]string{"-dir", out, "-version", "v1.0.0", "-mesh-api", "2"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(out, "manifest.json"))
	var m update.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"amd64", "arm64"} {
		z, err := update.PickApp(&m, "darwin", a, upctl.AppMac)
		if err != nil || z.Name != "mads-app_v1.0.0_darwin_"+a+".zip" || z.OS != "darwin" {
			t.Errorf("%s: picked %+v, %v", a, z, err)
		}
	}
	if len(m.Artifacts) != 6 {
		t.Fatalf("want 2 services + 4 app artifacts, got %d", len(m.Artifacts))
	}
}

func TestManifestRejectsStrayAppFiles(t *testing.T) {
	out := t.TempDir()
	if err := pack([]string{"-o", filepath.Join(out, "mads-services_v1.0.0_linux_amd64.tar.gz"), stage(t)}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"mads-app_v0.9.0_linux_amd64.deb", "mads-app_v1.0.0_linux_amd64.AppImage.blockmap"} {
		_ = os.WriteFile(filepath.Join(out, n), []byte("x"), 0o644)
		if err := manifest([]string{"-dir", out, "-version", "v1.0.0", "-mesh-api", "2"}); err == nil {
			t.Errorf("%s: manifest accepted it", n)
		}
		_ = os.Remove(filepath.Join(out, n))
	}
}

func TestManifestNeedsServices(t *testing.T) {
	out := t.TempDir()
	_ = os.WriteFile(filepath.Join(out, "mads-app_v1.0.0_linux_amd64.deb"), []byte("x"), 0o644)
	if err := manifest([]string{"-dir", out, "-version", "v1.0.0", "-mesh-api", "2"}); err == nil {
		t.Fatal("a manifest with only app packages was written")
	}
}
