package footprint

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// central is the resolved central branch plus the SHA verdicts compare
// against (the contract only carries names).
type central struct {
	contracts.FootprintCentral
	Tip string
}

// resolveCentral picks the branch "in main" is measured against
// (docs/FOOTPRINT-DESIGN.md): origin/HEAD's target; else, with a remote,
// local main then master ("guessed"); else local main/master ("local
// only"). ok is false when there's nothing to measure against.
func resolveCentral(refs []ref, hasRemote bool) (c central, ok bool) {
	tips := map[string]string{}
	var originHead string
	for _, r := range refs {
		tips[r.Name] = r.Tip
		if r.Name == "refs/remotes/origin/HEAD" {
			originHead = r.Symref
		}
	}
	if tip, found := tips[originHead]; originHead != "" && found {
		ref := strings.TrimPrefix(originHead, "refs/remotes/")
		c.Ref = ref
		c.Local = strings.TrimPrefix(ref, "origin/")
		c.Source = contracts.CentralOriginHead
		c.Tip = tip
		return c, true
	}
	c.Source = contracts.CentralLocalOnly
	if hasRemote {
		c.Source = contracts.CentralGuessed
	}
	for _, name := range []string{"main", "master"} {
		if tip, found := tips["refs/heads/"+name]; found {
			c.Ref, c.Local, c.Tip = name, name, tip
			return c, true
		}
	}
	return c, false
}

// fillCentral adds the local counterpart's ahead/behind and the last fetch
// time.
func (s *scanner) fillCentral(ctx context.Context, repo, commonDir string, c *central, localTip string) {
	if fi, err := os.Stat(filepath.Join(commonDir, "FETCH_HEAD")); err == nil {
		t := fi.ModTime()
		c.FetchedAt = &t
	}
	if c.Ref == c.Local || localTip == "" || localTip == c.Tip {
		return
	}
	out, err := s.git(ctx, repo, "rev-list", "--left-right", "--count", localTip+"..."+c.Tip)
	if err != nil {
		return
	}
	f := strings.Fields(out)
	if len(f) == 2 {
		c.Ahead, _ = strconv.Atoi(f[0])
		c.Behind, _ = strconv.Atoi(f[1])
	}
}

// rootTime is the commit time of central's oldest root commit, the
// fallback for History's MainStart.
func (s *scanner) rootTime(ctx context.Context, repo, tip string) time.Time {
	out, err := s.git(ctx, repo, "log", "--max-parents=0", "--format=%cI", tip)
	if err != nil {
		return time.Time{}
	}
	var first time.Time
	for _, l := range lines(out) {
		if t, err := time.Parse(time.RFC3339, l); err == nil && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	return first
}
