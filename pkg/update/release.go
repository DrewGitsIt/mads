package update

import (
	"crypto/ed25519"
	"crypto/x509"
	"embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
)

// Release manifest (docs/RELEASES-DESIGN.md, R2 and decision 14): the file
// a release publishes as manifest.json, next to manifest.json.sig, a raw
// Ed25519 signature over the manifest's exact bytes.

// Artifact kinds.
const (
	KindServices = "services" // mads-services_<v>_<os>_<arch>.tar.gz
	KindApp      = "app"      // the Electron package
)

// Artifact is one downloadable file of a release.
type Artifact struct {
	Kind   string `json:"kind"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest describes one release.
type Manifest struct {
	Version     string     `json:"version"`
	PublishedAt time.Time  `json:"published_at"`
	Notes       string     `json:"notes"`
	ShellAPI    int        `json:"shell_api"`
	MeshAPI     int        `json:"mesh_api"`
	Artifacts   []Artifact `json:"artifacts"`
}

//go:embed keys
var keysFS embed.FS

// TrustedKeys returns the release public keys built into this binary
// (keys/*.pem). It is empty until a real key is added, and Verify then
// refuses everything.
//
// A release build trusts these and nothing else. Only a binary built with
// -tags updatetest (keys_testtag.go) also trusts the test keys named by
// MADS_UPDATE_TEST_KEYS; there is no runtime switch for that.
func TrustedKeys() ([]ed25519.PublicKey, error) {
	keys, err := trustedKeysFrom(keysFS, "keys")
	if err != nil {
		return nil, err
	}
	extra, err := extraTrustedKeys()
	if err != nil {
		return nil, err
	}
	return append(keys, extra...), nil
}

func trustedKeysFrom(fsys fs.FS, dir string) ([]ed25519.PublicKey, error) {
	names, err := fs.Glob(fsys, dir+"/*.pem")
	if err != nil {
		return nil, err
	}
	var out []ed25519.PublicKey
	for _, n := range names {
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, err
		}
		ks, err := ParsePublicKeys(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		out = append(out, ks...)
	}
	return out, nil
}

// ParsePublicKeys reads every PEM "PUBLIC KEY" block in b (PKIX, Ed25519).
// Anything else in b is an error rather than skipped: a key that was meant
// to be trusted and silently wasn't would only show up as failed updates.
func ParsePublicKeys(b []byte) ([]ed25519.PublicKey, error) {
	var out []ed25519.PublicKey
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		if blk.Type != "PUBLIC KEY" {
			return nil, fmt.Errorf("update: PEM block %q is not a PUBLIC KEY", blk.Type)
		}
		k, err := x509.ParsePKIXPublicKey(blk.Bytes)
		if err != nil {
			return nil, fmt.Errorf("update: parse public key: %w", err)
		}
		ek, ok := k.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("update: public key is %T, want Ed25519", k)
		}
		out = append(out, ek)
	}
	if len(strings.TrimSpace(string(b))) > 0 {
		return nil, errors.New("update: trailing data that is not a PEM block")
	}
	return out, nil
}

// ErrUntrusted: the signature doesn't verify under any trusted key.
var ErrUntrusted = errors.New("update: manifest signature not valid under any trusted key")

// Verify checks sig (raw 64-byte Ed25519, as `openssl pkeyutl -sign
// -rawin` writes it) over manifest's exact bytes, and only then parses
// them. It fails closed when no keys are trusted.
func Verify(manifest, sig []byte, trusted []ed25519.PublicKey) (*Manifest, error) {
	if len(trusted) == 0 {
		return nil, errors.New("update: no trusted release keys; refusing to trust the manifest")
	}
	if len(sig) != ed25519.SignatureSize {
		return nil, fmt.Errorf("update: signature is %d bytes, want %d", len(sig), ed25519.SignatureSize)
	}
	ok := false
	for _, k := range trusted {
		if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, manifest, sig) {
			ok = true
			break
		}
	}
	if !ok {
		return nil, ErrUntrusted
	}
	var m Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, fmt.Errorf("update: parse manifest: %w", err)
	}
	return &m, nil
}

// semver is a release version: vMAJOR.MINOR.PATCH[-prerelease], or git
// describe output past a tag (v0.4.0-3-g561a23b), which sorts just after
// its tag.
type semver struct {
	core [3]int
	pre  string // prerelease, "" for a release
	post int    // commits past the tag, from describe output
}

var (
	semverRE   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$`)
	describeRE = regexp.MustCompile(`^(.*)-(\d+)-g[0-9a-f]{7,}$`)
)

func parseSemver(v string) (semver, error) {
	var s semver
	if m := describeRE.FindStringSubmatch(v); m != nil {
		v = m[1]
		s.post, _ = strconv.Atoi(m[2])
	}
	m := semverRE.FindStringSubmatch(v)
	if m == nil {
		return s, fmt.Errorf("update: %q is not a release version", v)
	}
	for i := range s.core {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return s, err
		}
		s.core[i] = n
	}
	s.pre = m[4]
	return s, nil
}

// cmp is -1, 0 or 1 by semver precedence (prerelease identifiers compared
// as semver.org says), then by commits past the tag.
func (a semver) cmp(b semver) int {
	for i := range a.core {
		if a.core[i] != b.core[i] {
			return sign(a.core[i] - b.core[i])
		}
	}
	if c := cmpPre(a.pre, b.pre); c != 0 {
		return c
	}
	return sign(a.post - b.post)
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

func cmpPre(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1 // a release is newer than its prereleases
	case b == "":
		return -1
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] == bs[i] {
			continue
		}
		an, aerr := strconv.Atoi(as[i])
		bn, berr := strconv.Atoi(bs[i])
		switch {
		case aerr == nil && berr == nil:
			return sign(an - bn)
		case aerr == nil:
			return -1 // numeric identifiers sort before text ones
		case berr == nil:
			return 1
		}
		return sign(strings.Compare(as[i], bs[i]))
	}
	return sign(len(as) - len(bs))
}

// CheckNotOlder refuses a manifest older than the installed release
// (downgrade protection, decision 14) unless allowRollback. An installed
// version that is dirty or unstamped is active work or unknown, and an
// update never replaces that (decision 7); so is a dirty manifest version.
func CheckNotOlder(installed string, m *Manifest, allowRollback bool) error {
	if installed == "" || installed == buildinfo.Unstamped {
		return errors.New("update: this build is unstamped, so it is not known to be a release; not updating it")
	}
	if buildinfo.IsDirty(installed) {
		return fmt.Errorf("update: installed version %s has uncommitted changes (active work); not updating it", installed)
	}
	if m == nil || buildinfo.IsDirty(m.Version) {
		return errors.New("update: manifest has no clean version")
	}
	have, err := parseSemver(installed)
	if err != nil {
		return fmt.Errorf("update: installed version: %w", err)
	}
	want, err := parseSemver(m.Version)
	if err != nil {
		return fmt.Errorf("update: manifest version: %w", err)
	}
	if want.cmp(have) < 0 && !allowRollback {
		return fmt.Errorf("update: manifest version %s is older than the installed %s; refusing to downgrade", m.Version, installed)
	}
	return nil
}
