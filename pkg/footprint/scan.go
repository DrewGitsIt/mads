package footprint

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// Concurrency bounds. Repos scan in parallel, and inside a repo the
// per-branch and per-folder work fans out too, so the real limits are on the
// shared resources: git processes and disk walkers.
const (
	repoWorkers = 4
	gitWorkers  = 8
	walkWorkers = 4
	// sizeTTL is how long a folder's measured size is reused. Sizes change
	// slowly and walking node_modules is the most expensive part of a scan.
	sizeTTL = 10 * time.Minute
)

// scanner is Scanner's implementation: the caches and the shared bounds.
type scanner struct {
	gitSem  chan struct{}
	walkSem chan struct{}

	mu sync.Mutex
	// verdicts holds the content rungs of the verdict ladder (everything
	// but landed and contained, which depend on inputs and on other
	// branches), keyed by what they depend on.
	verdicts map[verdictKey]contentVerdict
	sizes    map[string]sizeEntry

	// patchIDs caches `git patch-id --stable` of single central commits by
	// commit SHA ("" for a commit with no patch). A commit's patch never
	// changes, so entries never expire (the map is reset past patchIDCap).
	patchIDs map[string]string

	// onGit, when set (tests), sees every git command a scan runs.
	onGit func(args []string)
}

func newScanner() *scanner {
	return &scanner{
		gitSem:   make(chan struct{}, gitWorkers),
		walkSem:  make(chan struct{}, walkWorkers),
		verdicts: map[verdictKey]contentVerdict{},
		sizes:    map[string]sizeEntry{},
		patchIDs: map[string]string{},
	}
}

// gitIn is git with stdin, under the same process bound.
func (s *scanner) gitIn(ctx context.Context, dir string, stdin io.Reader, args ...string) (string, error) {
	select {
	case s.gitSem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.gitSem }()
	if s.onGit != nil {
		s.onGit(args)
	}
	return gitStdin(ctx, gitTimeout, dir, stdin, args...)
}

// git runs one git command under the scanner's process bound.
func (s *scanner) git(ctx context.Context, dir string, args ...string) (string, error) {
	select {
	case s.gitSem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.gitSem }()
	if s.onGit != nil {
		s.onGit(args)
	}
	return git(ctx, dir, args...)
}

func (in Inputs) now() time.Time {
	if in.Now != nil {
		return in.Now()
	}
	return time.Now()
}

func (s *scanner) scan(ctx context.Context, in Inputs) contracts.Footprint {
	locs := resolveLocs(ctx, in.Repos)
	results := make([]repoResult, len(locs))
	forEach(len(locs), repoWorkers, func(i int) {
		results[i] = s.scanLoc(ctx, locs[i], in)
	})
	fp := contracts.Footprint{Repos: make([]contracts.FootprintRepo, 0, len(results))}
	for _, r := range results {
		fp.Repos = append(fp.Repos, r.repo)
		if r.repo.Error != "" {
			fp.Notes = append(fp.Notes, fmt.Sprintf("%s couldn't be read: %s", r.repo.Name, r.repo.Error))
		}
		fp.Notes = append(fp.Notes, r.notes...)
	}
	sort.SliceStable(fp.Repos, func(i, j int) bool {
		if fp.Repos[i].Name != fp.Repos[j].Name {
			return fp.Repos[i].Name < fp.Repos[j].Name
		}
		return fp.Repos[i].Path < fp.Repos[j].Path
	})
	fp.Totals = totals(fp.Repos)
	fp.ScannedAt = in.now()
	return fp
}

func (s *scanner) scanRepo(ctx context.Context, repo string, in Inputs) contracts.FootprintRepo {
	loc, err := resolveRepo(ctx, repo)
	if err != nil {
		p := canonPath(repo)
		return contracts.FootprintRepo{Path: p, Name: filepath.Base(p), Items: []contracts.FootprintItem{}, Error: err.Error()}
	}
	return s.scanLoc(ctx, loc, in).repo
}

// repoResult is one repo's scan plus the caveats worth a Footprint note.
type repoResult struct {
	repo  contracts.FootprintRepo
	notes []string
}

// forEach runs f(0..n-1) with at most limit running at once.
func forEach(n, limit int, f func(i int)) {
	if n == 0 {
		return
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			f(i)
		}(i)
	}
	wg.Wait()
}

func totals(repos []contracts.FootprintRepo) contracts.FootprintTotals {
	var t contracts.FootprintTotals
	for _, r := range repos {
		for _, it := range r.Items {
			var c *contracts.FootprintTotal
			switch it.Safety {
			case contracts.SafetySafe:
				c = &t.Safe
			case contracts.SafetyReview:
				c = &t.Review
			case contracts.SafetyKeep:
				c = &t.Keep
			case contracts.SafetyCheckout:
				c = &t.Checkout
			default:
				continue
			}
			c.Items++
			if it.Folder != nil {
				c.Folders++
				if it.Folder.Bytes > 0 {
					c.Bytes += it.Folder.Bytes
				}
			}
		}
	}
	return t
}
