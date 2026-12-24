//go:build darwin

package footprint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// processCwds lists every process's cwd with `lsof -d cwd -Fpn` (one
// p<pid> line, then n<path> for its cwd). lsof exits 1 when it couldn't
// read some processes (other users'), so a non-zero exit with output is
// still a usable answer; one with no output at all is an error.
func processCwds(ctx context.Context) (map[int]string, error) {
	cmd := exec.CommandContext(ctx, "lsof", "-n", "-P", "-w", "-d", "cwd", "-Fpn")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("lsof: %w", ctx.Err())
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || stdout.Len() == 0 {
			return nil, fmt.Errorf("lsof: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
	}
	return parseLsofCwds(stdout.String()), nil
}

// parseLsofCwds parses `lsof -Fpn` output into pid → cwd.
func parseLsofCwds(out string) map[int]string {
	res := map[int]string{}
	pid := 0
	for _, l := range strings.Split(out, "\n") {
		if l == "" {
			continue
		}
		switch l[0] {
		case 'p':
			n, err := strconv.Atoi(l[1:])
			if err != nil {
				pid = 0
				continue
			}
			pid = n
		case 'n':
			if pid > 0 && strings.HasPrefix(l[1:], "/") {
				res[pid] = filepath.Clean(l[1:])
			}
		}
	}
	return res
}
