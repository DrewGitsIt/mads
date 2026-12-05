package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/upctl"
)

// The update's milestones (docs/RELEASES-DESIGN.md decision 26), as durable
// session-less events in this host's log, for a local update as for one a
// paired device asked for:
//
//	update.requested  the Router's runner for a paired device (its actor is that
//	                  device); this service at POST /update/stage for a local one
//	update.staged     this service, when the release is installed
//	update.waiting    this service, once per waiting episode, from `mads up`'s state
//	update.switched   this service, once per switch, after the restart
//	update.rolled_back  likewise
//
// The switch and the rollback happen across a restart of every service, so
// nothing in memory can say whether they were written. `mads up` records each
// outcome in run/up.json (with the request it acted on: upctl.SwitchState.By
// and RequestedAt), and this service's watcher turns a new outcome into one
// event and remembers that it did in run/update-events.json (written after the
// event is appended, so a crash between the two repeats one event rather than
// losing it). An episode is told from another by its request's time.

const eventsMarkerFile = "update-events.json"

// markerKeep bounds the remembered keys; only the newest matter.
const markerKeep = 32

// DefaultWatchEvery is how often the watcher reads run/up.json (a local file,
// as `mads up` itself polls its request file every 2 s).
const DefaultWatchEvery = 2 * time.Second

type eventsMarker struct {
	Emitted []string `json:"emitted"`
}

func (s *Server) markerPath() string { return filepath.Join(s.home, "run", eventsMarkerFile) }

func (s *Server) loadMarker() eventsMarker {
	var m eventsMarker
	if b, err := os.ReadFile(s.markerPath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (s *Server) saveMarker(m eventsMarker) error {
	if len(m.Emitted) > markerKeep {
		m.Emitted = m.Emitted[len(m.Emitted)-markerKeep:]
	}
	dir := filepath.Dir(s.markerPath())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+eventsMarkerFile+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.markerPath())
}

// emit appends one update.* event. Without a Data client it does nothing.
func (s *Server) emit(ctx context.Context, t contracts.EventType, payload any) error {
	if s.data == nil {
		return nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.data.Append(ctx, &contracts.Envelope{Type: t, Payload: b})
}

// emitBestEffort is emit for a milestone no one else can repeat: a failure is
// logged, never the request's failure.
func (s *Server) emitBestEffort(t contracts.EventType, payload any) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.emit(ctx, t, payload); err != nil {
		log.Printf("update: write %s: %v", t, err)
	}
}

func eventBy(b *upctl.By) *contracts.UpdateBy {
	if b == nil || b.Device == "" {
		return nil
	}
	return &contracts.UpdateBy{Device: b.Device, Name: b.Name}
}

// switchKey names one milestone of one request: the same request's waiting
// and its outcome are different keys; two requests for the same versions are
// told apart by when they were made.
func switchKey(sw *upctl.SwitchState) string {
	return fmt.Sprintf("%s|%s|%s>%s", sw.Phase, sw.RequestedAt.UTC().Format(time.RFC3339Nano), sw.From, sw.To)
}

// Watch follows `mads up`'s switch state until ctx ends, writing the waiting,
// switched and rolled-back milestones as each appears (see the file's
// comment). It is a local file read; nothing here reaches the network.
func (s *Server) Watch(ctx context.Context) {
	if s.home == "" || s.data == nil {
		return
	}
	every := s.opts.WatchEvery
	if every <= 0 {
		every = DefaultWatchEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.watchOnce(ctx)
		s.autoStage(ctx, false) // the supervisor or its shell may only just have appeared (autostage.go)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// milestoneFor is the milestone the state file's switch calls for: its key,
// type and payload. ok is false for a phase that has none (switching, failed
// to read, a waiting switch whose busy count isn't known yet).
func milestoneFor(sw *upctl.SwitchState) (key string, typ contracts.EventType, payload any, ok bool) {
	by := eventBy(sw.By)
	switch sw.Phase {
	case upctl.PhaseWaitingIdle:
		if sw.Busy == nil {
			return "", "", nil, false // couldn't read the busy count: nothing to say yet
		}
		typ = contracts.UpdateWaiting
		payload = contracts.UpdateWaitingPayload{Version: sw.To, Busy: contracts.UpdateBusy{Turns: sw.Busy.Turns, PipelineTasks: sw.Busy.PipelineTasks}, By: by}
	case upctl.PhaseDone:
		typ = contracts.UpdateSwitched
		payload = contracts.UpdateSwitchedPayload{From: sw.From, To: sw.To, By: by, At: sw.At}
	case upctl.PhaseRolledBack, upctl.PhaseFailed:
		// A switch `mads up` refused or couldn't make (still on From) ends the
		// asker's wait as a rollback does: nothing is running To.
		typ = contracts.UpdateRolledBack
		payload = contracts.UpdateRolledBackPayload{From: sw.From, To: sw.To, Reason: sw.Detail, By: by}
	default:
		return "", "", nil, false
	}
	return switchKey(sw), typ, payload, true
}

// watchOnce writes the milestone the state file's switch calls for, if it
// hasn't been written. It returns whether it wrote one.
func (s *Server) watchOnce(ctx context.Context) bool {
	st, err := upctl.ReadState(s.home)
	if err != nil || st == nil || st.Switch == nil {
		return false
	}
	wrote, _ := s.recordMilestone(ctx, st.Switch)
	return wrote
}

// recordMilestone writes sw's milestone unless the marker says it was
// already written. wrote: this call appended it; recorded: it is in the log
// now (by this call or an earlier one), or sw has none to write. The watcher
// and a flush (FlushMilestone) can both be here, so the check, the append and
// the marker are one step under a lock: an event is written once.
func (s *Server) recordMilestone(ctx context.Context, sw *upctl.SwitchState) (wrote, recorded bool) {
	key, typ, payload, ok := milestoneFor(sw)
	if !ok {
		return false, true
	}
	s.milestones.Lock()
	defer s.milestones.Unlock()
	m := s.loadMarker()
	for _, k := range m.Emitted {
		if k == key {
			return false, true
		}
	}
	if err := s.emit(ctx, typ, payload); err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("update: write %s (will retry): %v", typ, err)
		}
		return false, false
	}
	m.Emitted = append(m.Emitted, key)
	if err := s.saveMarker(m); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("update: remember %s: %v", typ, err)
	}
	return true, true
}

// FlushMilestone writes the current switch's milestone now, instead of at the
// watcher's next tick, and says whether it is in the log. `mads up` calls it
// (POST /update/milestones/flush) the moment a switch is done, so the shell
// that wants to relaunch has a signal it can trust: quitting clears run/up.json
// before a 2 s watcher would have read it (the spike measured 0 of 3 events
// written when the relaunch followed "done" at once).
func (s *Server) FlushMilestone(ctx context.Context) (recorded bool) {
	st, err := upctl.ReadState(s.home)
	if err != nil || st == nil || st.Switch == nil {
		return false
	}
	_, recorded = s.recordMilestone(ctx, st.Switch)
	return recorded
}

// WatchOnce is one pass of Watch, for tests: whether it wrote a milestone.
func (s *Server) WatchOnce(ctx context.Context) bool { return s.watchOnce(ctx) }
