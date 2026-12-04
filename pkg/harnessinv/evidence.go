package harnessinv

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// StartsFile is the start-evidence log under $MADS_HOME: one JSON line per
// session start, appended by the session runner that started it
// (docs/HARNESS-DETECTION-DESIGN.md decision 6).
const StartsFile = "harness-starts.jsonl"

// maxEvidenceLines bounds how much of the log is read: the newest lines
// are the ones that matter, and the log is never rewritten.
const maxEvidenceLines = 20000

// StartRecord is one session start's outcome for one harness version.
type StartRecord struct {
	Harness string    `json:"harness"`
	Version string    `json:"version"`
	OK      bool      `json:"ok"`
	At      time.Time `json:"at"`
	Error   string    `json:"error,omitempty"`
}

// RecordStart appends rec to the evidence log under madsHome. A record
// with no version can't be judged and is dropped. Best effort: the error
// is for logging only. One short O_APPEND write per record, so concurrent
// session processes don't interleave lines on a local filesystem.
func RecordStart(madsHome string, rec StartRecord) error {
	if madsHome == "" || rec.Harness == "" || rec.Version == "" {
		return nil
	}
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	if len(rec.Error) > 300 {
		rec.Error = rec.Error[:300]
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(madsHome, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(madsHome, StartsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// VersionEvidence is what this device has seen of one harness version.
type VersionEvidence struct {
	OK, Failed         int
	LastOK, LastFailed time.Time
}

// Evidence maps harness id → version → what was seen.
type Evidence map[string]map[string]*VersionEvidence

// LoadEvidence reads the evidence log under madsHome (its newest lines).
// A missing or unreadable log is no evidence.
func LoadEvidence(madsHome string) Evidence {
	ev := Evidence{}
	if madsHome == "" {
		return ev
	}
	f, err := os.Open(filepath.Join(madsHome, StartsFile))
	if err != nil {
		return ev
	}
	defer func() { _ = f.Close() }()
	var lines [][]byte
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, append([]byte(nil), sc.Bytes()...))
		if len(lines) > maxEvidenceLines {
			lines = lines[1:]
		}
	}
	for _, l := range lines {
		var r StartRecord
		if json.Unmarshal(l, &r) != nil || r.Harness == "" || r.Version == "" {
			continue
		}
		if ev[r.Harness] == nil {
			ev[r.Harness] = map[string]*VersionEvidence{}
		}
		v := ev[r.Harness][r.Version]
		if v == nil {
			v = &VersionEvidence{}
			ev[r.Harness][r.Version] = v
		}
		if r.OK {
			v.OK++
			if r.At.After(v.LastOK) {
				v.LastOK = r.At
			}
		} else {
			v.Failed++
			if r.At.After(v.LastFailed) {
				v.LastFailed = r.At
			}
		}
	}
	return ev
}

// Notice codes from evidence.
const (
	NoticeVersionUntried = "version_untried" // the chosen version hasn't started a session here; another has
	NoticeVersionFailing = "version_failing" // ...and it has failed to
)

// judge returns the evidence notice for running version of harness
// (display name name), if any: only when some other version has started a
// session on this device and this one never has.
func (ev Evidence) judge(harness, name, version string) (Notice, bool) {
	if version == "" {
		return Notice{}, false
	}
	byVersion := ev[harness]
	if v := byVersion[version]; v != nil && v.OK > 0 {
		return Notice{}, false
	}
	// The most recent version that worked.
	var worked string
	var at time.Time
	versions := make([]string, 0, len(byVersion))
	for ver := range byVersion {
		versions = append(versions, ver)
	}
	sort.Strings(versions)
	for _, ver := range versions {
		if v := byVersion[ver]; v.OK > 0 && v.LastOK.After(at) {
			worked, at = ver, v.LastOK
		}
	}
	if worked == "" {
		return Notice{}, false
	}
	if v := byVersion[version]; v != nil && v.Failed > 0 {
		return Notice{Code: NoticeVersionFailing, Text: fmt.Sprintf(
			"%s %s failed to start %s on this device; %s last worked on %s",
			name, version, plural(v.Failed, "session"), worked, at.Local().Format("Jan 2"))}, true
	}
	return Notice{Code: NoticeVersionUntried, Text: fmt.Sprintf(
		"%s %s hasn't started a session on this device yet; %s has (last on %s)",
		name, version, worked, at.Local().Format("Jan 2"))}, true
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
