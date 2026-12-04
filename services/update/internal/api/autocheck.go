package api

import (
	"context"
	"log"
	"math/rand/v2"
	"time"
)

// The automatic check (docs/RELEASES-DESIGN.md decision 15): the Update
// Service checks its manifest when it starts and then about daily, unless
// Settings' "Check for updates automatically" is off. It is the same check a
// click makes (runCheck), at the same manifest URL, so it records what it
// finds the same way; downloading and switching still start only from a click.
const (
	// DefaultAutoCheckEvery is the gap between automatic checks.
	DefaultAutoCheckEvery = 24 * time.Hour
	// DefaultAutoCheckJitter spreads devices: each gap is Every plus or
	// minus up to this much.
	DefaultAutoCheckJitter = 2 * time.Hour
	// autoCheckOffPoll is how often the off switch is re-read while it is
	// off, so turning it back on checks promptly rather than at the next
	// daily slot.
	autoCheckOffPoll = 15 * time.Minute
	// autoCheckRetry is the wait after the config could not be read (the
	// Data Service may still be starting).
	autoCheckRetry = time.Minute
)

// AutoCheck runs the scheduled check until ctx ends. The off switch is read
// from the config at every wake, so changing it needs no restart.
func (s *Server) AutoCheck(ctx context.Context) {
	var wait time.Duration // the first pass is at once: the start check
	for {
		if wait > 0 && !s.autoSleep(ctx, wait) {
			return
		}
		if ctx.Err() != nil {
			return
		}
		wait = s.autoCheckOnce(ctx)
	}
}

// autoCheckOnce does one pass and returns how long to wait before the next.
func (s *Server) autoCheckOnce(ctx context.Context) time.Duration {
	cfg, err := s.data.Config(ctx)
	if err != nil {
		log.Printf("update: automatic check: reading the config: %v", err)
		return autoCheckRetry
	}
	if !cfg.UpdateAutoCheckOn() {
		return autoCheckOffPoll
	}
	if _, err := s.runCheck(ctx); err != nil && ctx.Err() == nil {
		log.Printf("update: automatic check: %v", err)
		return autoCheckRetry
	}
	return s.autoGap()
}

// autoGap is Every plus a uniform jitter in [-Jitter, +Jitter].
func (s *Server) autoGap() time.Duration {
	every, jitter := s.opts.AutoCheckEvery, s.opts.AutoCheckJitter
	if every <= 0 {
		every = DefaultAutoCheckEvery
	}
	if jitter < 0 {
		jitter = 0
	} else if jitter == 0 && s.opts.AutoCheckEvery == 0 {
		jitter = DefaultAutoCheckJitter
	}
	unit := s.opts.AutoCheckRand
	if unit == nil {
		unit = rand.Float64
	}
	d := every + time.Duration((unit()*2-1)*float64(jitter))
	if d < time.Minute {
		d = time.Minute
	}
	return d
}

// autoSleep waits d (on the injected clock when a test set one) and reports
// whether the wait finished rather than ctx ending.
func (s *Server) autoSleep(ctx context.Context, d time.Duration) bool {
	after := s.opts.AutoCheckAfter
	if after == nil {
		after = time.After
	}
	select {
	case <-after(d):
		return true
	case <-ctx.Done():
		return false
	}
}
