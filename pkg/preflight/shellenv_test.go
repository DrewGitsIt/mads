package preflight

import (
	"errors"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/shellenv"
)

func TestCheckShellEnv(t *testing.T) {
	if _, ok := checkShellEnv(nil); ok {
		t.Error("nil result produced a row")
	}
	if _, ok := checkShellEnv(&shellenv.Result{Source: shellenv.SourceSkipped, Err: errors.New("hermetic")}); ok {
		t.Error("a skipped capture produced a row; hermetic runs must not grow one")
	}

	ok := &shellenv.Result{Source: shellenv.SourceCache, Snapshot: shellenv.Snapshot{Shell: "/bin/zsh"}, AddedPATH: []string{"/a", "/b"}}
	c, shown := checkShellEnv(ok)
	if !shown || !c.Healthy || !strings.Contains(c.Detail, "/bin/zsh") || !strings.Contains(c.Detail, "added 2 dirs") {
		t.Errorf("captured row = %+v; want healthy, naming the shell and what it added", c)
	}

	failed := &shellenv.Result{Source: shellenv.SourceFailed, Snapshot: shellenv.Snapshot{Shell: "/bin/zsh"}, Err: errors.New("timed out")}
	c, shown = checkShellEnv(failed)
	if !shown || c.Healthy || !c.Warning || c.FixHint == "" {
		t.Errorf("failed row = %+v; want an unhealthy warning with a fix hint", c)
	}
}
