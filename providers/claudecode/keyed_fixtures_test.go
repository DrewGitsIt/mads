package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/conformance"
)

// Every stored-transcript fixture, read the keyed way, keeps the stable_keys
// contract on every row (conformance.KeylessRows), not just the roles the
// live probe's scripted turns produce: an inbound message, a task notice, a
// compaction. The live probe never sees those, so the fixtures are where a
// keyless one shows (an unkeyed inbound row piled up at the chat's bottom).
func TestKeyedFixturesKeyEveryRow(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, path := range files {
		name := filepath.Base(path)
		// Stream captures and prompt history aren't stored transcripts.
		if strings.HasPrefix(name, "stream-") || strings.HasPrefix(name, "history-") || strings.HasSuffix(name, ".stdout.jsonl") {
			continue
		}
		n++
		t.Run(name, func(t *testing.T) {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			msgs, err := normalizeKeyed(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range conformance.KeylessRows(msgs) {
				t.Error(e)
			}
		})
	}
	if n == 0 {
		t.Fatal("no transcript fixtures found")
	}
}
