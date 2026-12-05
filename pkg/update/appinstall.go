package update

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// HashFile is the lowercase hex sha256 of the file at path.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ErrAppDamaged: the staged package doesn't match its checksum.
var ErrAppDamaged = errors.New("update: the downloaded app doesn't match its checksum")

// InstallAppImage replaces the AppImage file dest with the staged package
// src, the way the shell does for itself (ui/electron/appUpdate.ts):
//
//  1. src is hashed against sha256 (the signed manifest's);
//  2. it is copied beside dest as a temp file (same directory, so the final
//     rename is atomic), mode 0755, and hashed again;
//  3. dest is kept as dest+".previous" (one copy; a hard link, or a copy where
//     links aren't allowed) and the temp file is renamed over dest;
//  4. dest is hashed once more, and the previous file put back if it differs.
//
// A running app keeps its old inode mounted, so replacing the file under it
// is safe. Success is judged by dest's sha256, never by running the new app.
func InstallAppImage(src, dest, sha256hex string) error {
	want := strings.ToLower(sha256hex)
	dir := filepath.Dir(dest)
	if got, err := HashFile(src); err != nil || got != want {
		return ErrAppDamaged
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.new-%d", filepath.Base(dest), os.Getpid()))
	prev := dest + ".previous"
	cleanup := func() { _ = os.Remove(tmp) }
	if err := copyExcl(src, tmp); err != nil {
		cleanup()
		return fmt.Errorf("update: couldn't copy the app next to %s: %w", dest, err)
	}
	if got, err := HashFile(tmp); err != nil || got != want {
		cleanup()
		return errors.New("update: the copy next to the app doesn't match (disk full?)")
	}
	_ = os.Remove(prev)
	if err := os.Link(dest, prev); err != nil {
		if err := copyExcl(dest, prev); err != nil {
			cleanup()
			return fmt.Errorf("update: couldn't keep the previous app: %w", err)
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		cleanup()
		return fmt.Errorf("update: couldn't replace the app: %w", err)
	}
	if got, err := HashFile(dest); err != nil || got != want {
		_ = os.Rename(prev, dest)
		return errors.New("update: the app file doesn't match the release after replacing it; the previous one was put back")
	}
	return nil
}

func copyExcl(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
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
	return os.Chmod(dst, 0o755)
}
