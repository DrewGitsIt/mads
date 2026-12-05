package api

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/drewkidwell/mads/pkg/upctl"
)

// The automatic download (docs/RELEASES-DESIGN.md decision 27). When a check,
// the scheduled one or a click on "Check", finds a release this device can
// take, the Update Service stages it (the services, and the app package for
// the shell that started `mads up`) without a click, unless Settings'
// "Download updates automatically" (update_auto_download, absent means on) is
// off. It stages through beginStage, the same code POST /update/stage runs, so
// "already staged" means the same thing in both and a download is never
// repeated.
//
//   - A dev build never stages itself (decision 7): its check records no
//     manifest, so there is nothing for beginStage to find.
//   - It stages only while a live `mads up` supervises this device. Without
//     one there is nothing to carry out a switch (`not_supervised`, which
//     already refuses a remote request before anything downloads), and about
//     200 MB would sit on disk for nothing. The click path (POST
//     /update/stage) does not ask: staging is harmless, the switch is what
//     is gated.
//   - `mads up` writes run/up.json when its services are ready, and the
//     service's first check at start can come before that, and the shell's
//     identity is in the same file. So the watcher's tick looks again
//     (autoStageTick): the same offer is acted on once per (check, shell kind),
//     which also means the app package is picked up when the shell appears
//     after the services were staged.
//   - A failed download is not retried until the next check (a manual one
//     included): the status says it failed, and a loop against a dead mirror
//     would be worse than a stale dot.

// autoStageEvery bounds how often the tick re-reads the config while the
// switch is off (the same offer, once acted on, costs a file read per tick).
const autoStageEvery = 10 * time.Second

// autoStage looks at the last check and starts a download if one is due.
// force skips the config-read throttle (a check has just finished).
func (s *Server) autoStage(ctx context.Context, force bool) {
	if s.home == "" || s.data == nil {
		return
	}
	u := s.upd
	u.mu.Lock()
	c, m := u.check, u.manifest
	if c == nil || m == nil || c.DevBuild || (!c.UpdateAvailable && !c.AppUpdateAvailable) || u.stage.Phase == stageDownloading {
		u.mu.Unlock()
		return
	}
	u.mu.Unlock()

	us, err := upctl.ReadState(s.home)
	if err != nil || !us.Alive() {
		return // nothing to switch with; looked at again on the next tick
	}
	kind := ""
	if us.App.HasApp() {
		kind = us.App.Kind
	}
	key := fmt.Sprintf("%s|%s|%s", c.LatestVersion, c.CheckedAt.UTC().Format(time.RFC3339Nano), kind)

	u.mu.Lock()
	if u.autoKey == key || (!force && time.Since(u.autoLast) < autoStageEvery) {
		u.mu.Unlock()
		return
	}
	u.autoLast = time.Now()
	u.mu.Unlock()

	cfg, err := s.data.Config(ctx)
	if err != nil || !cfg.UpdateAutoDownloadOn() {
		return // off (read again at the next tick, so turning it on acts at once), or unreadable
	}
	u.mu.Lock()
	u.autoKey = key
	u.mu.Unlock()
	started, serr := s.beginStage(stageBody{})
	switch {
	case serr != nil:
		log.Printf("update: automatic download of %s: %v", c.LatestVersion, serr.err)
	case started:
		log.Printf("update: downloading %s in the background", c.LatestVersion)
	}
}

// AutoStageTick is autoStage for a test to drive without the watcher's clock.
func (s *Server) AutoStageTick(ctx context.Context) { s.autoStage(ctx, true) }
