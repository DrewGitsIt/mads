// Package updateservicetest runs the real Update Service handler in-process
// for other services' tests (the Router's remote-update tests, the mesh
// gate's): the same check, stage, apply and watcher code `mads up` starts,
// pointed at a signed test release (pkg/update/updatetest), with a temp mads
// home and a stubbed busy count. Like services/data/datatest it is the one
// exported doorway to the service's internals. It never reaches GitHub.
package updateservicetest

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// Options configures Start.
type Options struct {
	// Version is what the service thinks it runs ("v1.0.0"; "test" is a dev build).
	Version string
	// Home is the mads home (versions/, run/); a temp dir when empty.
	Home string
	// DataURL is the host's Data Service, where milestones go; "" writes none.
	// Token is its install token when it is guarded.
	DataURL, Token string
	// ManifestURL, Keys and HTTP point the check at a signed test release.
	ManifestURL string
	Keys        []ed25519.PublicKey
	HTTP        *http.Client
	// WatchEvery is how often the switch watcher reads run/up.json (fast in tests).
	WatchEvery time.Duration
}

// Service is a running Update Service.
type Service struct {
	URL  string
	Home string
	srv  *api.Server
	busy atomic.Value
}

// SetBusy is what the (stubbed) Router says is working.
func (s *Service) SetBusy(b upctl.Busy) { s.busy.Store(b) }

// Start serves the Update Service on 127.0.0.1 for the test's lifetime,
// and runs its switch watcher.
func Start(t *testing.T, o Options) *Service {
	t.Helper()
	if o.Home == "" {
		o.Home = t.TempDir()
	}
	s := &Service{Home: o.Home}
	s.busy.Store(upctl.Busy{})
	var data *dataclient.Client
	if o.DataURL != "" {
		var dopts []dataclient.Option
		if o.Token != "" {
			dopts = append(dopts, dataclient.WithToken(o.Token))
		}
		data = dataclient.New(o.DataURL, "update", dopts...)
	}
	s.srv = api.New(api.Options{
		Data: data, Home: o.Home, Version: o.Version,
		Busy:   func(context.Context) (upctl.Busy, error) { return s.busy.Load().(upctl.Busy), nil },
		Update: api.UpdateOptions{ManifestURL: o.ManifestURL, Keys: o.Keys, HTTP: o.HTTP, WatchEvery: o.WatchEvery},
	})
	ts := httptest.NewServer(s.srv.Handler(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	ctx, cancel := context.WithCancel(context.Background())
	go s.srv.Watch(ctx)
	t.Cleanup(func() { cancel(); ts.Close() })
	s.URL = ts.URL
	return s
}
