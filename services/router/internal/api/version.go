package api

import (
	"net/http"

	"github.com/drewkidwell/mads/pkg/buildinfo"
)

// VersionInfo is this Router's build (pkg/buildinfo): its stamped version,
// commit, and whether it was built with uncommitted edits (active work).
type VersionInfo = buildinfo.Info

func (s *server) handleVersion(w http.ResponseWriter, r *http.Request) {
	info := buildinfo.Get()
	if s.version != "" {
		info.Version = s.version // Options.Version, which tests set
	}
	writeJSON(w, http.StatusOK, info)
}
