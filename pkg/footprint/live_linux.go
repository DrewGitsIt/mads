//go:build linux

package footprint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// processCwds reads every visible process's cwd from /proc/<pid>/cwd.
// Processes that exit mid-scan, or that this user may not inspect, are
// skipped; failing to read /proc itself is an error.
func processCwds(ctx context.Context) (map[int]string, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("read /proc: %w", err)
	}
	out := make(map[int]string, len(ents))
	for _, e := range ents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd"))
		if err != nil {
			// Gone (ENOENT) or not ours to inspect (EACCES): invisible.
			continue
		}
		out[pid] = filepath.Clean(cwd)
	}
	return out, nil
}
