package update

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

const sampleManifest = `{"version":"v1.2.3","published_at":"2026-12-02T00:00:00Z","notes":"n","shell_api":1,"mesh_api":2,"artifacts":[{"kind":"services","os":"linux","arch":"amd64","name":"a.tar.gz","url":"https://x/a","sha256":"ab","size":5}]}`

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func pubPEM(t *testing.T, pub ed25519.PublicKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func TestVerifyRoundTrip(t *testing.T) {
	pub, priv := newKey(t)
	m := []byte(sampleManifest)
	got, err := Verify(m, ed25519.Sign(priv, m), []ed25519.PublicKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v1.2.3" || got.MeshAPI != 2 || len(got.Artifacts) != 1 || got.Artifacts[0].Size != 5 || got.Artifacts[0].Kind != KindServices {
		t.Fatalf("parsed %+v", got)
	}
}

func TestVerifyFailures(t *testing.T) {
	pub, priv := newKey(t)
	other, _ := newKey(t)
	m := []byte(sampleManifest)
	sig := ed25519.Sign(priv, m)

	tampered := append([]byte(nil), m...)
	tampered[10] ^= 1
	badSig := append([]byte(nil), sig...)
	badSig[0] ^= 1

	for name, c := range map[string]struct {
		m, sig  []byte
		trusted []ed25519.PublicKey
	}{
		"tampered manifest": {tampered, sig, []ed25519.PublicKey{pub}},
		"tampered sig":      {m, badSig, []ed25519.PublicKey{pub}},
		"wrong key":         {m, sig, []ed25519.PublicKey{other}},
		"no keys":           {m, sig, nil},
		"short sig":         {m, sig[:10], []ed25519.PublicKey{pub}},
	} {
		if got, err := Verify(c.m, c.sig, c.trusted); err == nil || got != nil {
			t.Errorf("%s: verified (%v, %v)", name, got, err)
		}
	}
}

// Unsigned garbage must be rejected by the signature, not by the parser.
func TestVerifyChecksSignatureBeforeParsing(t *testing.T) {
	pub, _ := newKey(t)
	_, err := Verify([]byte("not json"), make([]byte, ed25519.SignatureSize), []ed25519.PublicKey{pub})
	if err != ErrUntrusted {
		t.Fatalf("err = %v, want ErrUntrusted", err)
	}
}

func TestVerifyEitherOfTwoKeys(t *testing.T) {
	a, _ := newKey(t)
	b, bpriv := newKey(t)
	m := []byte(sampleManifest)
	sig := ed25519.Sign(bpriv, m)
	for _, trusted := range [][]ed25519.PublicKey{{a, b}, {b, a}} {
		if _, err := Verify(m, sig, trusted); err != nil {
			t.Errorf("trusted %d keys: %v", len(trusted), err)
		}
	}
}

func TestParsePublicKeysConcatenated(t *testing.T) {
	a, _ := newKey(t)
	b, _ := newKey(t)
	ks, err := ParsePublicKeys(append(pubPEM(t, a), pubPEM(t, b)...))
	if err != nil {
		t.Fatal(err)
	}
	if len(ks) != 2 || !ks[0].Equal(a) || !ks[1].Equal(b) {
		t.Fatalf("got %d keys", len(ks))
	}
	if _, err := ParsePublicKeys([]byte("junk")); err == nil {
		t.Error("junk parsed")
	}
	if _, err := ParsePublicKeys(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1}})); err == nil {
		t.Error("private key block parsed")
	}
}

// A fixture made once by real openssl, so the raw-signature format is
// pinned against what release signing actually produces.
func TestVerifyOpenSSLFixture(t *testing.T) {
	pubb, _ := os.ReadFile("testdata/openssl_pub.pem")
	m, _ := os.ReadFile("testdata/openssl_manifest.json")
	sig, _ := os.ReadFile("testdata/openssl_manifest.json.sig")
	keys, err := ParsePublicKeys(pubb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(m, sig, keys); err != nil {
		t.Fatal(err)
	}
	m[0] ^= 1
	if _, err := Verify(m, sig, keys); err == nil {
		t.Fatal("tampered fixture verified")
	}
}

// The same, signing live with whatever openssl this machine has.
func TestVerifyLiveOpenSSL(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}
	dir := t.TempDir()
	key, pub, in, sigf := filepath.Join(dir, "k.pem"), filepath.Join(dir, "p.pem"), filepath.Join(dir, "m.json"), filepath.Join(dir, "m.sig")
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("openssl", args...).CombinedOutput(); err != nil {
			t.Skipf("openssl %v: %v: %s", args[0], err, out)
		}
	}
	run("genpkey", "-algorithm", "ed25519", "-out", key)
	run("pkey", "-in", key, "-pubout", "-out", pub)
	if err := os.WriteFile(in, []byte(sampleManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	run("pkeyutl", "-sign", "-rawin", "-inkey", key, "-in", in, "-out", sigf)
	pb, _ := os.ReadFile(pub)
	sig, _ := os.ReadFile(sigf)
	keys, err := ParsePublicKeys(pb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify([]byte(sampleManifest), sig, keys); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedKeysWithNoPEM(t *testing.T) {
	ks, err := TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	// Whatever is embedded must parse; with none, Verify fails closed.
	if len(ks) == 0 {
		if _, err := Verify([]byte(sampleManifest), make([]byte, 64), ks); err == nil {
			t.Fatal("verified with no keys")
		}
	}
}

func TestTrustedKeysFromFiltersPEM(t *testing.T) {
	a, _ := newKey(t)
	fsys := fstest.MapFS{
		"keys/README.md": {Data: []byte("not a key")},
		"keys/a.pem":     {Data: pubPEM(t, a)},
	}
	ks, err := trustedKeysFrom(fsys, "keys")
	if err != nil || len(ks) != 1 || !ks[0].Equal(a) {
		t.Fatalf("keys %v, err %v", ks, err)
	}
	fsys["keys/bad.pem"] = &fstest.MapFile{Data: []byte("garbage")}
	if _, err := trustedKeysFrom(fsys, "keys"); err == nil {
		t.Fatal("a bad .pem was ignored")
	}
}

func TestCheckNotOlder(t *testing.T) {
	m := func(v string) *Manifest { return &Manifest{Version: v} }
	for _, c := range []struct {
		installed, manifest string
		rollback, wantErr   bool
		errHas              string
	}{
		{"v1.2.3", "v1.2.4", false, false, ""},
		{"v1.2.3", "v1.2.3", false, false, ""},
		{"v1.2.3", "v1.10.0", false, false, ""}, // numeric, not lexical
		{"v1.2.3", "v1.2.2", false, true, "downgrade"},
		{"v1.2.3", "v1.2.2", true, false, ""},
		{"v1.2.3", "v1.2.3-rc.1", false, true, "downgrade"}, // a prerelease is older
		{"v1.2.3-rc.1", "v1.2.3", false, false, ""},
		{"v1.2.3-rc.2", "v1.2.3-rc.10", false, false, ""},
		{"v1.2.3-3-g561a23b", "v1.2.3", false, true, "downgrade"}, // 3 commits past the tag
		{"v1.2.3-3-g561a23b", "v1.2.4", false, false, ""},
		{"v1.2.3-3-g561a23b-dirty", "v1.2.4", false, true, "active work"},
		{"v1.2.3-3-g561a23b-dirty", "v1.2.4", true, true, "active work"},
		{"unstamped", "v1.2.4", false, true, "unstamped"},
		{"", "v1.2.4", false, true, "unstamped"},
		{"v1.2.3", "v1.2.4-3-g561a23b-dirty", false, true, "no clean version"},
		{"v1.2.3", "nonsense", false, true, "manifest version"},
	} {
		err := CheckNotOlder(c.installed, m(c.manifest), c.rollback)
		if (err != nil) != c.wantErr || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
			t.Errorf("CheckNotOlder(%q, %q, %v) = %v", c.installed, c.manifest, c.rollback, err)
		}
	}
}
