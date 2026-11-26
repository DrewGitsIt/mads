package api

import (
	"context"
	"net/http"
	"path/filepath"
	"sort"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/router/internal/dircomplete"
)

// maxCompletionRoots bounds how many folders one relative lookup reads.
const maxCompletionRoots = 12

// handleFSDirs serves GET /fs/dirs?prefix=: folder completions for the
// Launchpad's folder pill (internal/dircomplete). A request relayed from
// another device over the mesh is held to this host's home folder, as the
// Mesh Service's own folder browser is (/mesh/fs/list); the user's own may
// complete anywhere they can read.
func (s *server) handleFSDirs(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	req := dircomplete.Request{Prefix: prefix, WithinHome: meshRelayed(r)}
	if dircomplete.IsRelative(prefix) {
		req.Roots = s.completionRoots(r.Context())
	}
	writeJSON(w, http.StatusOK, dircomplete.Response{Completions: s.dirs.Complete(r.Context(), req)})
}

// meshRelayed reports a request a peer's Mesh Service forwarded. The
// header's presence is the signal (contracts.MeshRelayHeader); the mesh
// layer also marks the context with it. A local caller setting it only
// narrows its own answer.
func meshRelayed(r *http.Request) bool {
	if _, ok := dataclient.MeshRelay(r.Context()); ok {
		return true
	}
	_, ok := r.Header[contracts.MeshRelayHeader]
	return ok
}

// completionRoots are where a relative name is looked up, best first: the
// parents of the folders recent sessions started in (newest first), then
// of the workspaces' repos, then of the default folder. Each once. Best
// effort: a Data Service hiccup just leaves its roots out.
func (s *server) completionRoots(ctx context.Context) []string {
	var roots []string
	seen := map[string]bool{}
	add := func(dir string) {
		dir = contracts.ExpandHome(dir)
		if dir == "" || !filepath.IsAbs(dir) || len(roots) == maxCompletionRoots {
			return
		}
		parent := filepath.Dir(filepath.Clean(dir))
		if !seen[parent] {
			seen[parent] = true
			roots = append(roots, parent)
		}
	}
	if sessions, err := s.data.Sessions(ctx, ""); err == nil {
		sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].CreatedAt.After(sessions[j].CreatedAt) })
		for _, sess := range sessions {
			add(sess.Dir)
		}
	}
	if workspaces, err := s.data.Workspaces(ctx); err == nil {
		for _, ws := range workspaces {
			for _, repo := range ws.Repos {
				add(repo.AbsPath())
			}
		}
	}
	if cfg, err := s.data.Config(ctx); err == nil {
		add(cfg.DefaultDir)
	}
	return roots
}
