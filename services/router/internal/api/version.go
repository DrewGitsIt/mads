package api

import (
	"net/http"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/shellapi"
)

// VersionInfo is this Router's build (pkg/buildinfo): its stamped version,
// commit, and whether it was built with uncommitted edits (active work).
type VersionInfo struct {
	buildinfo.Info
	// ShellAPI is the lowest Electron shell API these services work with
	// (pkg/shellapi): the UI the Router serves compares it with the shell's own.
	ShellAPI int `json:"shell_api"`
}

func (s *server) handleVersion(w http.ResponseWriter, r *http.Request) {
	info := buildinfo.Get()
	if s.version != "" {
		info.Version = s.version // Options.Version, which tests set
	}
	writeJSON(w, http.StatusOK, VersionInfo{Info: info, ShellAPI: shellapi.Required})
}
