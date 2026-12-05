// Package api is the Update Service's HTTP API: the self-update flow's check,
// stage, status, apply and cancel (docs/RELEASES-DESIGN.md R4), moved out of
// the Router. The Router reverse-proxies its public /update/* routes here.
package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
)

// DefaultManifestURL is the latest stable release's signed manifest. GitHub's
// "latest" never serves a prerelease (decision 17).
const DefaultManifestURL = "https://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json"

// releasePageURL is where the app-layer notice points (decision 18).
const releasePageURL = "https://github.com/DrewGitsIt/mads/releases/tag/"

// Stage phases, as /update/status reports them.
const (
	stageIdle        = "idle"
	stageDownloading = "downloading"
	stageStaged      = "staged"
	stageFailed      = "failed"
)

// What a download in flight is fetching (updateStage.Part).
const (
	partServices = "services"
	partApp      = "app"
)

const (
	checkTimeout = 20 * time.Second
	stageTimeout = 30 * time.Minute
)

// UpdateOptions are the update flow's seams. The zero value is production:
// the default manifest URL, the built-in release keys, the default HTTP
// client. Tests set all three so nothing reaches GitHub.
type UpdateOptions struct {
	ManifestURL string // used unless the developer flag is on and Config.UpdateFeedURL is set
	Keys        []ed25519.PublicKey
	HTTP        *http.Client
	// AppInstalled replaces the check of whether a staged app package is
	// what is installed on disk (app.go); tests set it.
	AppInstalled AppProbe
	// WatchEvery is how often Watch reads run/up.json (DefaultWatchEvery
	// when zero); tests shorten it.
	WatchEvery time.Duration
	// The automatic check's clock (autocheck.go). The zero values are
	// production: a gap of DefaultAutoCheckEvery with DefaultAutoCheckJitter
	// either side, time.After to wait, and math/rand to jitter. Tests inject
	// all three so no real time passes.
	AutoCheckEvery  time.Duration
	AutoCheckJitter time.Duration
	AutoCheckAfter  func(time.Duration) <-chan time.Time
	AutoCheckRand   func() float64 // uniform in [0, 1)
}

// updateCheck is the last POST /update/check, kept in memory for
// /update/status. Detail is data, not an error: a dev build, an unreachable
// manifest and a bad signature all land there.
type updateCheck struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Notes           string `json:"notes,omitempty"`
	Detail          string `json:"detail,omitempty"`
	// DevBuild: this Router isn't a release build, so there is nothing to
	// update it to (decision 7).
	DevBuild bool `json:"dev_build,omitempty"`
	// AppUpdateAvailable: an update is available and its manifest lists an
	// app package for this platform. The Router doesn't know the app's own
	// version, so this is the manifest's word, not a comparison.
	AppUpdateAvailable bool      `json:"app_update_available,omitempty"`
	AppReleaseURL      string    `json:"app_release_url,omitempty"`
	CheckedAt          time.Time `json:"checked_at"`
}

type updateStage struct {
	Phase   string `json:"phase"`
	Part    string `json:"part,omitempty"` // while downloading: partServices or partApp
	Version string `json:"version,omitempty"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Detail  string `json:"detail,omitempty"`
}

type updateSupervisor struct {
	Present bool               `json:"present"`
	Version string             `json:"version,omitempty"`
	Switch  *upctl.SwitchState `json:"switch"`
}

// updateStatus is GET /update/status. busy is what `mads up` polls to decide
// when a when_idle switch may happen.
type updateStatus struct {
	CurrentVersion string       `json:"current_version"`
	ManifestURL    string       `json:"manifest_url"`
	Check          *updateCheck `json:"check"`
	// NewestKnown is the last verified check, kept across restarts; nil
	// until one has verified (or when the manifest URL has changed since).
	NewestKnown *NewestKnown `json:"newest_known"`
	// NewestNewer: this is a release build and the newest known release is
	// newer than it. The one place that ordering is applied for the UI, so
	// the Settings dot can say "available" from the saved check alone (a dev
	// build never reads as behind).
	NewestNewer    bool             `json:"newest_newer"`
	Stage          updateStage      `json:"stage"`
	Supervisor     updateSupervisor `json:"supervisor"`
	PendingRequest *upctl.Request   `json:"pending_request"`
	Busy           upctl.Busy       `json:"busy"`
	// App is the Electron shell's part of the update; null without a shell.
	App *appStatus `json:"app"`
}

// Server is the update flow: the last check (with the manifest Stage needs)
// and the one stage in flight, in memory.
type Server struct {
	opts    UpdateOptions
	data    *dataclient.Client
	home    string
	version string
	// Busy is decision 16's idle test. Only the Router knows which sessions
	// have a live child, so the Update Service asks it (GET /update/internal/busy).
	Busy func(ctx context.Context) (upctl.Busy, error)

	upd    *updater
	hashes fileHashes

	appInstall sync.Mutex // one install of the old shell's app file at a time

	milestones sync.Mutex // check, append and mark of a milestone are one step (events.go)
}

// appFailure is why the app package for a version could not be staged.
type appFailure struct{ version, msg string }

type updater struct {
	mu       sync.Mutex
	check    *updateCheck
	manifest *update.Manifest
	signed   update.SignedManifest
	known    *NewestKnown // the last verified check, kept on disk (decision 24)
	stage    updateStage  // idle, downloading or failed; "staged" is derived from disk
	appErr   *appFailure  // the last app package download that failed

	by       *contracts.UpdateBy // who asked for the download in flight; nil: a local user, or no one (automatic)
	autoKey  string              // what the automatic download last acted on (autostage.go)
	autoLast time.Time           // when it last looked, to keep its config reads rare
}

// Options builds a Server.
type Options struct {
	Data    *dataclient.Client
	Home    string
	Version string
	Busy    func(ctx context.Context) (upctl.Busy, error)
	Update  UpdateOptions
}

// New returns the update flow's handler.
func New(o Options) *Server {
	u := &updater{}
	if o.Home != "" {
		u.known = loadNewestKnown(o.Home)
	}
	return &Server{opts: o.Update, data: o.Data, home: o.Home, version: o.Version, Busy: o.Busy, upd: u}
}

// Handler is the Update Service's routes (without the front door).
func (s *Server) Handler(health http.HandlerFunc) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", health)
	mux.HandleFunc("POST /update/check", s.handleUpdateCheck)
	mux.HandleFunc("GET /update/status", s.handleUpdateStatus)
	mux.HandleFunc("GET /update/behind", s.handleUpdateBehind)
	mux.HandleFunc("POST /update/stage", s.handleUpdateStage)
	mux.HandleFunc("POST /update/apply", s.handleUpdateApply)
	mux.HandleFunc("DELETE /update/apply", s.handleUpdateCancel)
	mux.HandleFunc("POST /update/app/install", s.handleAppInstall)
	mux.HandleFunc("POST /update/countdown", s.handleCountdown)
	mux.HandleFunc("POST /update/milestones/flush", s.handleFlushMilestone)
	return mux
}

func (s *Server) store() *installdir.Store {
	if s.home == "" {
		return nil
	}
	return installdir.New(s.home)
}

// manifestURL: the Settings value wins, but only while the developer feature
// flag is on (every stable device follows the one releases source; a value
// stored while testing a prerelease is kept, just not used). Then the injected
// one (-manifest-url), then the default. Read fresh each time so a Settings
// edit needs no restart.
func (s *Server) manifestURL(ctx context.Context) (string, error) {
	cfg, err := s.data.Config(ctx)
	if err != nil {
		return "", err
	}
	switch {
	case cfg.FeatureFlags.Developer && cfg.UpdateFeedURL != "":
		return cfg.UpdateFeedURL, nil
	case s.opts.ManifestURL != "":
		return s.opts.ManifestURL, nil
	}
	return DefaultManifestURL, nil
}

func (s *Server) trustedKeys() ([]ed25519.PublicKey, error) {
	if s.opts.Keys != nil {
		return s.opts.Keys, nil
	}
	return update.TrustedKeys()
}

// handleUpdateCheck is a click or a Settings open: a check on request. The
// service also runs one on its own schedule (autocheck.go).
func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	res, err := s.runCheck(r.Context())
	if err != nil {
		writeErrMsg(w, http.StatusInternalServerError, "update check: ", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// runCheck fetches and verifies the manifest at the URL now in force, records
// what it said (newest known, the last check), and returns it. An unreachable
// or untrusted manifest is data in the result; only not knowing the URL is an
// error. Both the click path and the scheduled check come through here.
func (s *Server) runCheck(ctx context.Context) (updateCheck, error) {
	url, err := s.manifestURL(ctx)
	if err != nil {
		return updateCheck{}, err
	}
	s.pruneApps(s.appInfo()) // packages the running app has caught up with
	res := updateCheck{CurrentVersion: s.version, CheckedAt: time.Now().UTC()}
	var m *update.Manifest
	var signed update.SignedManifest
	dev := !update.IsRelease(s.version)
	if keys, kerr := s.trustedKeys(); kerr != nil {
		res.Detail = "could not load the release keys: " + kerr.Error()
	} else {
		ctx, cancel := context.WithTimeout(ctx, checkTimeout)
		m, signed, err = update.FetchManifest(ctx, s.opts.HTTP, url, keys)
		cancel()
		switch {
		case err != nil:
			// Unreachable or untrusted is data, not a 500.
			m = nil
			res.Detail = "could not check for updates: " + err.Error()
		case dev:
			// A dev build never takes a release itself (decision 7), but it
			// still learns which release is newest: that is what tells its
			// paired devices they are behind, and what an admin dev device
			// offers to update them to.
			s.recordVerified(url, m, res.CheckedAt)
			res.LatestVersion = m.Version
			m = nil
		default:
			s.recordVerified(url, m, res.CheckedAt)
			s.judgeManifest(&res, m)
		}
	}
	if dev {
		res.DevBuild = true
		res.Detail = "This is a dev build; updates are for releases."
	}

	u := s.upd
	u.mu.Lock()
	u.check = &res
	if res.UpdateAvailable || res.AppUpdateAvailable {
		u.manifest, u.signed = m, signed
	} else {
		u.manifest, u.signed = nil, update.SignedManifest{}
	}
	u.mu.Unlock()
	// Decision 27: a release found is a release downloaded (unless switched off).
	s.autoStage(ctx, true)
	return res, nil
}

// judgeManifest fills in what a verified manifest means for this Router.
func (s *Server) judgeManifest(res *updateCheck, m *update.Manifest) {
	res.LatestVersion = m.Version
	cmp, err := update.CompareVersions(m.Version, s.version)
	if err == nil {
		// Same rule the switch will apply: no downgrade by replay.
		err = update.CheckNotOlder(s.version, m, false)
	}
	switch {
	case err != nil && cmp < 0:
		res.Detail = "The latest release (" + m.Version + ") is older than this one."
		return
	case err != nil:
		res.Detail = "could not compare versions: " + err.Error()
		return
	case cmp == 0:
		// The services are current, but the app may lag them (the services
		// were switched without it): the app alone is an update.
		s.judgeApp(res, m, false)
		return
	}
	if _, err := update.PickServices(m, runtime.GOOS, runtime.GOARCH); err != nil {
		res.Detail = err.Error()
		return
	}
	res.UpdateAvailable = true
	res.Notes = m.Notes
	s.judgeApp(res, m, true)
}

// judgeApp says whether the manifest has an app update for this device.
// With a shell known (up.json), that is a package for its kind and an app
// older than the release; with none known, the manifest merely listing an app
// package for this platform (decision 18's notice) when services update too.
func (s *Server) judgeApp(res *updateCheck, m *update.Manifest, servicesUpdate bool) {
	info := s.appInfo()
	switch {
	case info == nil:
		if !servicesUpdate {
			return
		}
		for _, a := range m.Artifacts {
			if a.Kind == update.KindApp && a.OS == runtime.GOOS && a.Arch == runtime.GOARCH {
				res.AppUpdateAvailable = true
				break
			}
		}
	case info.HasApp():
		if _, err := update.PickApp(m, runtime.GOOS, runtime.GOARCH, info.Kind); err == nil && update.AppLags(info.Version, m.Version) {
			res.AppUpdateAvailable = true
		}
	}
	if res.AppUpdateAvailable {
		res.AppReleaseURL = releasePageURL + m.Version
	}
}

// stagedVersion is the installed release an apply would switch to: the
// checked version if it is installed, else the newest installed one newer
// than this Router. Derived from disk, so it survives a Router restart.
func (s *Server) stagedVersion() string {
	st := s.store()
	if st == nil || !update.IsRelease(s.version) {
		return ""
	}
	s.upd.mu.Lock()
	c := s.upd.check
	s.upd.mu.Unlock()
	if c != nil && c.UpdateAvailable {
		if in, err := installdir.ReadInfo(st.Dir(c.LatestVersion)); err == nil && in.Version == c.LatestVersion {
			return c.LatestVersion
		}
	}
	vs, err := st.List()
	if err != nil {
		return ""
	}
	best := ""
	for _, v := range vs {
		if v.Err != "" || v.Current || !update.IsRelease(v.Info.Version) || v.Info.Version != v.Name {
			continue
		}
		if cmp, err := update.CompareVersions(v.Info.Version, s.version); err != nil || cmp <= 0 {
			continue
		}
		if best == "" {
			best = v.Name
		} else if cmp, err := update.CompareVersions(v.Name, best); err == nil && cmp > 0 {
			best = v.Name
		}
	}
	return best
}

func (s *Server) updateStatus(ctx context.Context) (updateStatus, error) {
	url, err := s.manifestURL(ctx)
	if err != nil {
		return updateStatus{}, err
	}
	b, err := s.Busy(ctx)
	if err != nil {
		return updateStatus{}, err
	}
	st := updateStatus{CurrentVersion: s.version, ManifestURL: url, Busy: b, NewestKnown: s.newestKnown(url)}
	if nk := st.NewestKnown; nk != nil && update.IsRelease(s.version) {
		if cmp, err := update.CompareVersions(nk.Version, s.version); err == nil && cmp > 0 {
			st.NewestNewer = true
		}
	}

	u := s.upd
	u.mu.Lock()
	if u.check != nil {
		c := *u.check
		st.Check = &c
	}
	st.Stage = u.stage
	u.mu.Unlock()
	if st.Stage.Phase == "" {
		st.Stage.Phase = stageIdle
	}
	if st.Stage.Phase != stageDownloading {
		if v := s.stagedVersion(); v != "" {
			st.Stage = updateStage{Phase: stageStaged, Version: v}
		}
	}

	if s.home != "" {
		if us, err := upctl.ReadState(s.home); err == nil && us.Alive() {
			st.Supervisor = updateSupervisor{Present: true, Version: us.Version, Switch: us.Switch}
		}
		if req, err := upctl.ReadRequest(s.home); err == nil {
			st.PendingRequest = req
		}
	}
	st.App = s.appState()
	return st, nil
}

func (s *Server) writeUpdateStatus(w http.ResponseWriter, r *http.Request, code int) {
	st, err := s.updateStatus(r.Context())
	if err != nil {
		// Not knowing the busy count must never read as idle to mads up.
		writeErrMsg(w, http.StatusBadGateway, "update status: ", err)
		return
	}
	writeJSON(w, code, st)
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	s.writeUpdateStatus(w, r, http.StatusOK)
}

// handleUpdateBehind says which of ?v=<version> (repeatable) are releases
// older than the newest known. Local only: it never reaches the network.
func (s *Server) handleUpdateBehind(w http.ResponseWriter, r *http.Request) {
	url, err := s.manifestURL(r.Context())
	if err != nil {
		writeErrMsg(w, http.StatusInternalServerError, "update behind: ", err)
		return
	}
	writeJSON(w, http.StatusOK, s.behind(url, r.URL.Query()["v"]))
}

// stageBody is POST /update/stage's optional body. A local request has none.
// The Router sends one for a paired device's update (docs/RELEASES-DESIGN.md
// decision 25): the version the device asked for, which must be what this
// host's own verified check offers, and who asked. Only the install token's
// holder reaches this service, and the mesh denies /update/*, so By is the
// Router's word and a paired device can't forge it.
type stageBody struct {
	Version string    `json:"version,omitempty"`
	By      *upctl.By `json:"by,omitempty"`
}

// readOptionalBody decodes a JSON body into v; no body is fine.
func readOptionalBody(r *http.Request, v any) error {
	err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// handleUpdateStage downloads the checked release in the background: the
// click path of an update whose automatic download is off (or has not
// happened yet), and the one a paired device's request comes through.
func (s *Server) handleUpdateStage(w http.ResponseWriter, r *http.Request) {
	var body stageBody
	if err := readOptionalBody(r, &body); err != nil {
		writeErrMsg(w, http.StatusBadRequest, "update stage: ", fmt.Errorf(`want {"version":"…","by":{…}} or nothing: %w`, err))
		return
	}
	started, serr := s.beginStage(body)
	if serr != nil {
		writeErrMsg(w, serr.code, "update stage: ", serr.err)
		return
	}
	if started {
		s.writeUpdateStatus(w, r, http.StatusAccepted)
		return
	}
	s.writeUpdateStatus(w, r, http.StatusOK)
}

// stageError is a refusal to stage, with the HTTP status it answers.
type stageError struct {
	code int
	err  error
}

func stageErr(code int, err error) *stageError { return &stageError{code: code, err: err} }

// beginStage starts the download of what the last check offered and has not
// yet been fetched: the services unless installed, and the app package the
// running shell takes unless staged. It returns at once; started says a
// download is now running (false: nothing was left to fetch). Both the click
// (handleUpdateStage) and the automatic download (autostage.go) come through
// here, so they cannot disagree about what "already staged" means.
func (s *Server) beginStage(body stageBody) (started bool, _ *stageError) {
	st := s.store()
	if st == nil {
		return false, stageErr(http.StatusInternalServerError, errors.New("the Update Service has no mads home"))
	}
	u := s.upd
	u.mu.Lock()
	if u.stage.Phase == stageDownloading {
		// A download is already on its way (the automatic one, or an earlier
		// click): this request is for the same thing, so it joins it. A paired
		// device's asking is remembered for the staged milestone.
		if body.By != nil && u.by == nil {
			u.by = eventBy(body.By)
		}
		u.mu.Unlock()
		return false, nil
	}
	m, signed, c := u.manifest, u.signed, u.check
	u.mu.Unlock()
	if body.Version != "" {
		// A named version is only ever the one this host's own check offers
		// (decision 10: published releases, verified here; never a version the
		// asker names on its own authority).
		if !update.IsRelease(s.version) || (c != nil && c.DevBuild) {
			return false, stageErr(http.StatusConflict, errors.New("this device runs a dev build; updates are for releases"))
		}
		if c == nil || !c.UpdateAvailable || m == nil || c.LatestVersion != body.Version {
			offered := "no newer release"
			if c != nil && c.UpdateAvailable {
				offered = c.LatestVersion
			}
			return false, stageErr(http.StatusConflict, fmt.Errorf("%s is not the release this device's own check offers (%s)", body.Version, offered))
		}
	}
	if c == nil || (!c.UpdateAvailable && !c.AppUpdateAvailable) || m == nil {
		return false, stageErr(http.StatusConflict, errors.New("no update to download; check for updates first"))
	}
	// What is left to fetch: the services unless they are installed, and
	// the app package the running shell takes unless it is staged.
	var services *update.Artifact
	if c.UpdateAvailable && s.stagedVersion() != m.Version {
		art, err := update.PickServices(m, runtime.GOOS, runtime.GOARCH)
		if err != nil {
			return false, stageErr(http.StatusConflict, err)
		}
		services = &art
	}
	var app *update.Artifact
	appKind := ""
	if art, kind, ok := s.appToStage(m); ok {
		app, appKind = &art, kind
	}
	if services == nil && app == nil {
		// Already staged: a paired device's request still gets its milestone
		// (its requested one was the Router's); a local repeat has nothing new.
		if c.UpdateAvailable && body.By != nil {
			s.emitBestEffort(contracts.UpdateStaged, contracts.UpdateStagedPayload{Version: m.Version, By: eventBy(body.By)})
		}
		return false, nil
	}
	// update.requested is not written here: nobody has asked for anything
	// yet when the download is automatic. A local request's milestone is the
	// apply (handleUpdateApply); a paired device's was the Router's runner's.
	u.mu.Lock()
	if u.stage.Phase == stageDownloading { // lost a race with another request: join it
		if body.By != nil && u.by == nil {
			u.by = eventBy(body.By)
		}
		u.mu.Unlock()
		return false, nil
	}
	u.by = eventBy(body.By)
	if services != nil {
		u.stage = updateStage{Phase: stageDownloading, Part: partServices, Version: m.Version, Total: services.Size}
	} else {
		u.stage = updateStage{Phase: stageDownloading, Part: partApp, Version: m.Version, Total: app.Size}
	}
	u.mu.Unlock()

	go s.runStage(st, m, signed, services, app, appKind)
	return true, nil
}

// runStage fetches the services (if any) and then the app package (if any).
// A services failure ends it; an app failure leaves the staged services
// alone and is recorded for the status (app.failed).
func (s *Server) runStage(st *installdir.Store, m *update.Manifest, signed update.SignedManifest, services, app *update.Artifact, appKind string) {
	ctx, cancel := context.WithTimeout(context.Background(), stageTimeout)
	defer cancel()
	u := s.upd
	if services != nil {
		_, err := update.Stage(ctx, s.opts.HTTP, m, *services, st, update.StageOptions{
			Signed: signed,
			Progress: func(done, total int64) {
				u.mu.Lock()
				u.stage.Done, u.stage.Total = done, total
				u.mu.Unlock()
			},
		})
		if err != nil {
			log.Printf("update: stage %s: %v", m.Version, err)
			u.mu.Lock()
			u.stage = updateStage{Phase: stageFailed, Version: m.Version, Detail: err.Error()}
			u.mu.Unlock()
			return
		}
	}
	if services != nil {
		u.mu.Lock()
		by := u.by // a paired device may have joined the download after it began
		u.mu.Unlock()
		s.emitBestEffort(contracts.UpdateStaged, contracts.UpdateStagedPayload{Version: m.Version, By: by})
	}
	if app != nil {
		s.stageApp(ctx, m, *app, appKind) // leaves the stage idle
		return
	}
	// "staged" is read off the disk from here on.
	u.mu.Lock()
	u.stage = updateStage{Phase: stageIdle}
	u.mu.Unlock()
}

type applyBody struct {
	Mode string `json:"mode"`
	// Version, when set, must be the staged release (a paired device's
	// request names what it asked for), and By who asked (stageBody).
	Version string    `json:"version,omitempty"`
	By      *upctl.By `json:"by,omitempty"`
}

// handleUpdateApply asks `mads up` to switch to the staged release. The
// Router never switches itself; with no live `mads up` the request is still
// written (a later `mads up` may act on it) and the status says nobody is
// listening.
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	var body applyBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeErrMsg(w, http.StatusBadRequest, "update apply: ", fmt.Errorf(`want {"mode":"when_idle"}: %w`, err))
		return
	}
	// Decision 29: an update always waits for running work, so there is no
	// "now" over this API, for the UI or a paired device. (`mads versions
	// install --apply --now` writes the request file itself, for a developer
	// at the terminal; it never comes through here.)
	if body.Mode == "" {
		body.Mode = upctl.ModeWhenIdle
	}
	if body.Mode != upctl.ModeWhenIdle {
		writeErrMsg(w, http.StatusBadRequest, "update apply: ", fmt.Errorf("mode %q is not when_idle; an update always waits for running work", body.Mode))
		return
	}
	if s.home == "" {
		writeErrMsg(w, http.StatusInternalServerError, "update apply: ", errors.New("the Update Service has no mads home"))
		return
	}
	name := s.stagedVersion()
	if name == "" {
		writeErrMsg(w, http.StatusConflict, "update apply: ", errors.New("no staged update; download one first"))
		return
	}
	if body.Version != "" && body.Version != name {
		writeErrMsg(w, http.StatusConflict, "update apply: ", fmt.Errorf("%s is not the staged release (%s)", body.Version, name))
		return
	}
	// Decision 22: not onto services that need a newer app than the one running.
	if ok, why := s.switchGate(name); !ok {
		writeErrMsg(w, http.StatusConflict, "update apply: ", errors.New(why))
		return
	}
	// A local update's first milestone is this request (a paired device's was
	// written by the Router's runner, as that device). Once per request: a
	// repeat of the same pending one says nothing new.
	repeat := false
	if pend, err := upctl.ReadRequest(s.home); err == nil && pend != nil && pend.Name == name && sameBy(pend.By, body.By) {
		repeat = true
	}
	if err := upctl.WriteRequest(s.home, upctl.Request{Name: name, Mode: body.Mode, By: body.By}); err != nil {
		writeErrMsg(w, http.StatusInternalServerError, "update apply: ", err)
		return
	}
	if body.By == nil && !repeat {
		s.emitBestEffort(contracts.UpdateRequested, contracts.UpdateRequestedPayload{Version: name})
	}
	s.writeUpdateStatus(w, r, http.StatusOK)
}

func sameBy(a, b *upctl.By) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// handleUpdateCancel withdraws a pending request ("Later"). Once `mads up`
// has begun switching it has already taken the request, and this is a no-op.
func (s *Server) handleUpdateCancel(w http.ResponseWriter, r *http.Request) {
	if s.home != "" {
		if err := upctl.ClearRequest(s.home); err != nil {
			writeErrMsg(w, http.StatusInternalServerError, "update cancel: ", err)
			return
		}
	}
	s.writeUpdateStatus(w, r, http.StatusOK)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("update: encode response: %v", err)
	}
}

func writeErrMsg(w http.ResponseWriter, code int, format string, err error) {
	writeJSON(w, code, map[string]string{"error": format + err.Error()})
}
