// Package harnesspin stores which copy of a harness the user chose on this
// device, when more than one is installed
// (docs/HARNESS-DETECTION-DESIGN.md D3). A pin is a catalog id → absolute
// path, kept in $MADS_HOME/harness-pins.json. It's a file rather than a
// Data Service row because pins are per device anyway, and
// pkg/binlocate reads them in every process that resolves a harness
// (router, session and pipeline children, `mads run`), some of which run
// without a Data Service.
//
// A pin whose path no longer holds an executable is ignored by lookups
// and reported by pkg/harnessinv; it isn't deleted, so reinstalling the
// pinned copy brings it back.
package harnesspin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// File is the pin file's name under $MADS_HOME.
const File = "harness-pins.json"

// Home is $MADS_HOME, else ~/.mads: the same rule as every mads binary's
// defaultMadsHome. The router exports the -mads-home it runs with as
// $MADS_HOME, so children agree with it.
func Home() string {
	if dir := os.Getenv("MADS_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".mads"
	}
	return filepath.Join(home, ".mads")
}

type fileShape struct {
	Pins map[string]string `json:"pins"`
}

// Load returns the pins under madsHome: none, not an error, when the file
// doesn't exist.
func Load(madsHome string) (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(madsHome, File))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f fileShape
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("harnesspin: %s: %w", File, err)
	}
	if f.Pins == nil {
		f.Pins = map[string]string{}
	}
	return f.Pins, nil
}

// Lookup returns the pinned path for id under madsHome, "" when none. A
// pin file that can't be read counts as no pins: lookups fall back to the
// normal choice rather than fail a spawn.
func Lookup(madsHome, id string) string {
	pins, err := Load(madsHome)
	if err != nil {
		return ""
	}
	return pins[id]
}

var writeMu sync.Mutex

// Set pins id to path (absolute) under madsHome; an empty path removes
// the pin. The file is replaced atomically.
func Set(madsHome, id, path string) error {
	if path != "" && !filepath.IsAbs(path) {
		return fmt.Errorf("harnesspin: pin for %s must be an absolute path, got %q", id, path)
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	pins, err := Load(madsHome)
	if err != nil {
		return err
	}
	if path == "" {
		delete(pins, id)
	} else {
		pins[id] = path
	}
	data, err := json.MarshalIndent(fileShape{Pins: pins}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(madsHome, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(madsHome, File+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(madsHome, File))
}
