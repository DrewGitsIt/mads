package footprint

import (
	"context"
	"path"
	"strings"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// The rules for what Footprint may clear inside a folder. Both only ever
// apply to paths git reports as *ignored*, so tracked or untracked work is
// never at risk (docs/FOOTPRINT-DESIGN.md, Decisions).

// rebuildableDirNames are directories a tool regenerates (an install or a
// build). Matched by base name at any depth, but a match's own contents are
// not searched further.
var rebuildableDirNames = map[string]bool{
	"node_modules": true,
	"build":        true,
	"dist":         true,
	".next":        true,
	"target":       true,
	".gradle":      true,
}

// testOutputDirNames are directories test runners write reports into.
var testOutputDirNames = map[string]bool{
	"test-results":      true,
	"playwright-report": true,
	"blob-report":       true,
	"coverage":          true,
}

// ignoredPath is one path `git status --ignored` reports, relative to the
// folder. Dir paths have no trailing slash.
type ignoredPath struct {
	Rel string
	Dir bool
}

// listIgnored lists the ignored paths in folder (a worktree root): each path
// that itself matches an ignore pattern (--ignored=matching), so an ignored
// dir is one entry and a parent holding only ignored content doesn't swallow
// it. Nested repos and linked worktrees inside folder are not descended into.
func listIgnored(ctx context.Context, folder string) ([]ignoredPath, error) {
	out, err := git(ctx, folder, "status", "--porcelain=v1", "-z", "--ignored=matching", "--untracked-files=normal")
	if err != nil {
		return nil, err
	}
	var res []ignoredPath
	for _, rec := range strings.Split(out, "\x00") {
		if !strings.HasPrefix(rec, "!! ") {
			continue
		}
		p := strings.TrimPrefix(rec, "!! ")
		dir := strings.HasSuffix(p, "/")
		res = append(res, ignoredPath{Rel: strings.TrimSuffix(p, "/"), Dir: dir})
	}
	return res, nil
}

// classifyIgnored sorts ignored paths into artifacts (logs, test output) and
// rebuildable dirs. A path can be at most one of the two; anything else is
// left alone (e.g. .env, caches mads doesn't know).
//
// A test-output or rebuildable dir inside an ignored parent dir (build/ under
// an ignored out/) isn't listed separately: the parent is what matched.
func classifyIgnored(paths []ignoredPath) (artifacts []contracts.FootprintArtifact, rebuildables []string) {
	for _, p := range paths {
		base := path.Base(p.Rel)
		switch {
		case p.Dir && rebuildableDirNames[base]:
			rebuildables = append(rebuildables, p.Rel)
		case p.Dir && testOutputDirNames[base]:
			artifacts = append(artifacts, contracts.FootprintArtifact{Path: p.Rel + "/", Kind: contracts.ArtifactTestOutput})
		case !p.Dir && strings.HasSuffix(base, ".trace.zip"):
			artifacts = append(artifacts, contracts.FootprintArtifact{Path: p.Rel, Kind: contracts.ArtifactTestOutput})
		case !p.Dir && strings.HasSuffix(base, ".log"):
			artifacts = append(artifacts, contracts.FootprintArtifact{Path: p.Rel, Kind: contracts.ArtifactLog})
		}
	}
	return artifacts, rebuildables
}
