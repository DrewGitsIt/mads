package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/devicekey"
	"github.com/drewkidwell/mads/pkg/presence"
	"github.com/drewkidwell/mads/services/mesh/internal/authz"
)

// Presence (docs/NOTIFICATIONS-DESIGN.md, "Presence rides the check"). A
// viewer's hello may carry its presence report; this host passes it to its
// Router, which decides whom to notify. The hello is only the carrier: it
// never waits for the report to be delivered, and a report that can't be
// read or delivered changes nothing about its answer.

// presenceDrift is how far a device's last input may move, between two
// reports with the same everything else, before the Router is told again.
// Idle ages tick one second per second, so this is clock noise, not news.
const presenceDrift = 5 * time.Second

// presenceLogEvery bounds the log lines presence may write.
const presenceLogEvery = time.Minute

// forwarded is what was last queued for a device, and when.
type forwarded struct {
	p  contracts.PeerPresence
	at time.Time
}

func newPresenceFwd() presenceFwd {
	return presenceFwd{
		last:    map[devicekey.Fingerprint]forwarded{},
		pending: map[devicekey.Fingerprint]contracts.PeerPresence{},
		wake:    make(chan struct{}, 1),
	}
}

// presenceFwd decides which reports are news and holds the latest of them
// for the sender (RunPresence). One per Server.
type presenceFwd struct {
	// malformed counts headers that weren't a readable report.
	malformed atomic.Int64
	// logged is when presence last wrote a log line (Unix nanoseconds).
	logged atomic.Int64

	mu sync.Mutex
	// last is what was last forwarded, per device. Paired devices only, so
	// it holds one small entry for each at most.
	last map[devicekey.Fingerprint]forwarded
	// pending is what the sender hasn't delivered yet: the latest report
	// per device.
	pending map[devicekey.Fingerprint]contracts.PeerPresence
	// wake tells the sender pending isn't empty.
	wake chan struct{}
}

// logOnce reports whether presence may write a log line at now.
func (f *presenceFwd) logOnce(now time.Time) bool {
	prev := f.logged.Load()
	n := now.UnixNano()
	return n-prev >= int64(presenceLogEvery) && f.logged.CompareAndSwap(prev, n)
}

// helloPresence reads the presence report off a hello, if the caller may
// send one (view or more), and passes it on. It never fails: what isn't a
// report is counted and ignored. No header costs one map lookup.
func (s *Server) helloPresence(r *http.Request, c caller, now time.Time) {
	v := r.Header[presence.Header]
	if len(v) == 0 || !authz.Allows(c.level, authz.View) {
		return
	}
	p, ok := presence.Parse(v[0])
	if !ok {
		s.pres.malformed.Add(1)
		if s.pres.logOnce(now) {
			log.Printf("mesh: %s sent a presence header that isn't readable; ignored (%d so far)", c.label(), s.pres.malformed.Load())
		}
		return
	}
	s.pres.heard(c.fp, p, now)
}

// heard notes fp's report p, arriving at now, and queues it for the Router
// if it's news: a change, a departure, or the refresh due. It runs on the
// hello's path: a short lock and no I/O.
func (f *presenceFwd) heard(fp devicekey.Fingerprint, p presence.Presence, now time.Time) {
	pp := contracts.PeerPresence{Fingerprint: string(fp), Kind: string(p.Kind), Focus: p.Focus, Gone: p.Gone}
	if p.HasIdle {
		pp.LastInputAt = now.Add(-time.Duration(p.Idle) * time.Second)
	}
	f.mu.Lock()
	last, seen := f.last[fp]
	if seen && !pp.Gone && !presenceNews(last.p, pp) && now.Sub(last.at) < contracts.PeerPresenceRefresh {
		f.mu.Unlock()
		return
	}
	f.last[fp] = forwarded{pp, now}
	f.pending[fp] = pp
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// presenceNews reports whether b differs from the last forwarded a enough
// to tell the Router.
func presenceNews(a, b contracts.PeerPresence) bool {
	if a.Kind != b.Kind || a.Focus != b.Focus || a.Gone != b.Gone || a.LastInputAt.IsZero() != b.LastInputAt.IsZero() {
		return true
	}
	return b.LastInputAt.Sub(a.LastInputAt).Abs() > presenceDrift
}

// take hands the sender what's pending, and empties it.
func (f *presenceFwd) take() map[devicekey.Fingerprint]contracts.PeerPresence {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pending) == 0 {
		return nil
	}
	batch := f.pending
	f.pending = map[devicekey.Fingerprint]contracts.PeerPresence{}
	return batch
}

// RunPresence delivers queued presence reports to this host's Router (POST
// /peers/presence) until ctx ends. It's the only sender: a slow Router
// makes reports wait here, holding only the latest per device, and never
// holds up a hello. A report that can't be delivered is forgotten, so the
// device's next hello (seconds away) counts as news and sends it again.
func (s *Server) RunPresence(ctx context.Context) {
	f := &s.pres
	wake := f.wake
	for {
		for batch := f.take(); len(batch) > 0; batch = f.take() {
			for _, pp := range batch {
				if ctx.Err() != nil {
					return
				}
				s.sendPresence(ctx, pp)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

// sendPresence tells this host's Router pp (POST /peers/presence). Best
// effort, like ring.
func (s *Server) sendPresence(ctx context.Context, pp contracts.PeerPresence) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	body, _ := json.Marshal(pp)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(s.opts.RouterURL.String(), "/")+"/peers/presence", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Host = s.opts.RouterURL.Host
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.router.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			err = fmt.Errorf("router answered %s", resp.Status)
		}
	}
	if err != nil {
		s.pres.forget(devicekey.Fingerprint(pp.Fingerprint), pp)
		if s.pres.logOnce(s.opts.Now()) {
			log.Printf("mesh: tell the Router %s's presence: %v", pp.Fingerprint, err)
		}
	}
}

// forget drops fp's last forwarded report if it's still pp, so the next
// hello re-sends it.
func (f *presenceFwd) forget(fp devicekey.Fingerprint, pp contracts.PeerPresence) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if last, ok := f.last[fp]; ok && last.p == pp {
		delete(f.last, fp)
	}
}
