package footprint

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// sizeEntry is one folder's measured disk use, cached for sizeTTL.
type sizeEntry struct {
	At          time.Time
	Bytes       int64
	Rebuildable int64
	// Newest is the most recent write under the folder, skipping .git and
	// node_modules (see walkSize); zero when nothing was readable.
	Newest    time.Time
	Artifacts []contracts.FootprintArtifact
}

// folderSize measures folder (from cache when fresh). skip are other
// worktree roots of the same repo nested inside it, which are their own
// items and must not be counted twice.
func (s *scanner) folderSize(ctx context.Context, folder string, skip map[string]bool, now time.Time) (sizeEntry, error) {
	s.mu.Lock()
	e, ok := s.sizes[folder]
	s.mu.Unlock()
	if ok && now.Sub(e.At) < sizeTTL {
		return e, nil
	}
	ignored, err := s.listIgnored(ctx, folder)
	if err != nil {
		return sizeEntry{}, err
	}
	arts, rebuild := classifyIgnored(ignored)

	select {
	case s.walkSem <- struct{}{}:
	case <-ctx.Done():
		return sizeEntry{}, ctx.Err()
	}
	defer func() { <-s.walkSem }()

	buckets := map[string]int{} // rel path → bucket; 0 = rebuildable, i+1 = artifact i
	for _, r := range rebuild {
		buckets[r] = 0
	}
	for i, a := range arts {
		buckets[strings.TrimSuffix(a.Path, "/")] = i + 1
	}
	total, per, newest := walkSize(ctx, folder, skip, buckets, len(arts)+1)
	e = sizeEntry{At: now, Bytes: total, Rebuildable: per[0], Newest: newest}
	s.pruneSizes(now)
	for i := range arts {
		arts[i].Bytes = per[i+1]
	}
	e.Artifacts = arts
	s.mu.Lock()
	s.sizes[folder] = e
	s.mu.Unlock()
	return e, nil
}

// pruneSizes drops size entries past their TTL (folders since removed
// would otherwise linger).
func (s *scanner) pruneSizes(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.sizes {
		if now.Sub(e.At) >= sizeTTL {
			delete(s.sizes, k)
		}
	}
}

// listIgnored is rules.go's listIgnored under the scanner's git bound.
func (s *scanner) listIgnored(ctx context.Context, folder string) ([]ignoredPath, error) {
	select {
	case s.gitSem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-s.gitSem }()
	if s.onGit != nil {
		s.onGit([]string{"status", "--ignored=matching"})
	}
	return listIgnored(ctx, folder)
}

// walkSize sums disk use under root without following symlinks, skipping
// .git, the roots in skip, and any directory holding its own .git (another
// repo or worktree). Paths in buckets (relative, slash-separated) also sum
// into per[bucket]. Hard-linked files count once.
//
// newest is the latest modification time of any file or directory outside
// .git and node_modules: the folder's "last written" for per-folder
// liveness (docs/FOOTPRINT-DESIGN.md, B-live). Package installs and git
// operations rewrite those trees without anyone working in the folder.
//
// It relies on WalkDir's lexical depth-first order: everything under a
// bucket dir is visited right after it, so one "current bucket" suffices.
func walkSize(ctx context.Context, root string, skip map[string]bool, buckets map[string]int, n int) (total int64, per []int64, newest time.Time) {
	per = make([]int64, n)
	seen := map[inodeKey]bool{}
	cur, curIdx := "", -1
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() && p != root {
				return fs.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == root {
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel := filepath.ToSlash(p[len(root)+1:])
		if cur != "" && !strings.HasPrefix(rel, cur+"/") {
			cur, curIdx = "", -1
		}
		if d.IsDir() {
			if skip[p] {
				return fs.SkipDir
			}
			if cur == "" {
				if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
					return fs.SkipDir
				}
			}
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if mt := info.ModTime(); mt.After(newest) && !underNodeModules(rel) {
			newest = mt
		}
		size, key, linked := diskUsage(info)
		if linked {
			if seen[key] {
				size = 0
			}
			seen[key] = true
		}
		total += size
		bucket := curIdx
		if bucket < 0 {
			if b, ok := buckets[rel]; ok {
				bucket = b
				if d.IsDir() {
					cur, curIdx = rel, b
				}
			}
		}
		if bucket >= 0 {
			per[bucket] += size
		}
		return nil
	})
	return total, per, newest
}

// underNodeModules reports whether the slash-separated relative path is in
// (or is) a node_modules directory at any depth.
func underNodeModules(rel string) bool {
	return strings.Contains("/"+rel+"/", "/node_modules/")
}
