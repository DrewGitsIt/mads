package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/drewkidwell/mads/pkg/appdiscover"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
)

// Installing the app for a shell that can't (docs/RELEASES-DESIGN.md,
// "Shells from before the update bridge"). An app up to rc.3 has no
// window.mads.app, so it can't replace its own AppImage; `mads up` found the
// file from outside (pkg/appdiscover) and recorded it in up.json with
// installer "services". This service runs as the same user, so it does the
// swap the shell would have done: the staged, signed-manifest-hashed package
// replaces the file atomically, one `.previous` is kept, success is the
// file's sha256. The old app keeps running from its mount; the person quits
// and reopens it (such a shell can't relaunch itself).

// handleAppInstall installs the staged app package over the old shell's AppImage.
func (s *Server) handleAppInstall(w http.ResponseWriter, r *http.Request) {
	info := s.appInfo()
	if !info.HasApp() || info.Installer != upctl.InstallerServices || info.Kind != upctl.AppAppImage {
		writeErrMsg(w, http.StatusConflict, "update app install: ", errors.New("this app installs its own updates; there is nothing for the Update Service to do"))
		return
	}
	if err := s.installLegacyAppImage(info); err != nil {
		code := http.StatusInternalServerError
		var ue *installUserError
		if errors.As(err, &ue) {
			code = http.StatusConflict
		}
		log.Printf("update: app install: %v", err)
		writeErrMsg(w, code, "update app install: ", err)
		return
	}
	s.writeUpdateStatus(w, r, http.StatusOK)
}

// installUserError is a refusal the person can act on (not a fault here).
type installUserError struct{ msg string }

func (e *installUserError) Error() string { return e.msg }

func (s *Server) installLegacyAppImage(info *upctl.AppInfo) error {
	s.appInstall.Lock()
	defer s.appInstall.Unlock()
	u := s.upd
	u.mu.Lock()
	busy := u.stage.Phase == stageDownloading
	u.mu.Unlock()
	if busy {
		return &installUserError{"a download is still running; try again when it finishes"}
	}
	var best *update.StagedApp
	for _, sa := range update.ListStagedApps(s.home) {
		sa := sa
		if sa.Kind != info.Kind || !update.AppLags(info.Version, sa.Version) {
			continue
		}
		if best == nil {
			best = &sa
		} else if c, err := update.CompareVersions(sa.Version, best.Version); err == nil && c > 0 {
			best = &sa
		}
	}
	if best == nil {
		return &installUserError{"there is no downloaded app update to install"}
	}
	// The file is looked at again now, not trusted from when `mads up` started.
	dest, err := appdiscover.CheckFile(info.Path, os.Geteuid())
	if err != nil {
		return &installUserError{strings.TrimPrefix(err.Error(), appdiscover.ErrNotFound.Error()+": ")}
	}
	if sum, err := update.HashFile(dest); err == nil && sum == strings.ToLower(best.SHA256) {
		return &installUserError{"the app update is already installed; quit and reopen mads to use it"}
	}
	if err := update.InstallAppImage(best.Path(), dest, best.SHA256); err != nil {
		return fmt.Errorf("%s: %w", best.Name, err)
	}
	log.Printf("update: installed app %s over %s (previous kept as %s.previous)", best.Version, dest, dest)
	return nil
}
