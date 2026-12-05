package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/devicekey"
)

// The doorbell (docs/MESH-MODE-DESIGN.md, "Reachability"). A paired
// device's Router says hello here every few seconds while its mads runs, so
// a hello after a quiet spell means it's back: from sleep, a restart, a lost
// network. This host's Router is told, to check it now rather than at its
// next tick. The hello is only a prompt: reachability can be one-way, so the
// Router's own check, in its own direction, decides.

// quietSpell is how long without a hello makes the next one news: three of
// a Router's 5 s intervals.
const quietSpell = 15 * time.Second

type doorbell struct {
	mu   sync.Mutex
	last map[devicekey.Fingerprint]time.Time
}

// heard notes a hello from fp at now, and reports whether it ends a quiet
// spell (the first since this service started does). Only paired devices
// say hello, so the map holds one entry per paired device at most.
func (d *doorbell) heard(fp devicekey.Fingerprint, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.last == nil {
		d.last = map[devicekey.Fingerprint]time.Time{}
	}
	last, seen := d.last[fp]
	d.last[fp] = now
	return !seen || now.Sub(last) >= quietSpell
}

// ring tells this host's Router that fp said hello after a quiet spell
// (POST /peers/heard). Best effort: a Router that's down, or too old to
// know the route, checks the device at its next tick as before.
func (s *Server) ring(fp devicekey.Fingerprint) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	body, _ := json.Marshal(contracts.PeerHeard{Fingerprint: string(fp)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(s.opts.RouterURL.String(), "/")+"/peers/heard", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Host = s.opts.RouterURL.Host
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.router.Do(req)
	if err != nil {
		log.Printf("mesh: tell the Router %s is back: %v", fp, err)
		return
	}
	_ = resp.Body.Close()
}
