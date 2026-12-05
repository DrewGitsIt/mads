package main

// Picking a request up at once. The Update Service (and `mads update apply`)
// write run/update-request.json; `mads up` used to notice it on a 2 s poll,
// which was up to 2 s of the click's latency. A filesystem watch on run/ turns
// that into milliseconds. The poll stays as the fallback: a watch can't be
// set up (no inotify instances left, a network home), or an event is missed.

import (
	"context"
	"path/filepath"

	"github.com/fsnotify/fsnotify"

	"github.com/drewkidwell/mads/pkg/upctl"
)

// watchRequests sends on the returned channel (capacity 1, never blocking the
// watcher) whenever the request file in home's run/ is created, replaced or
// removed. It returns nil when no watch could be set up; a nil channel never
// fires, so the caller's select needs no special case. The watch ends with ctx.
func watchRequests(ctx context.Context, home string, logf func(string, ...any)) <-chan struct{} {
	noWatch := func(err error) <-chan struct{} {
		logf("update requests: no file watch (%v); polling only", err)
		return nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return noWatch(err)
	}
	if err := upctl.EnsureRunDir(home); err != nil {
		_ = w.Close()
		return noWatch(err)
	}
	dir := upctl.RunDir(home)
	if err := w.Add(dir); err != nil {
		_ = w.Close()
		return noWatch(err)
	}
	out := make(chan struct{}, 1)
	want := filepath.Join(dir, upctl.RequestFileName)
	go func() {
		defer func() { _ = w.Close() }()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				if filepath.Clean(ev.Name) != want {
					continue
				}
				select {
				case out <- struct{}{}:
				default:
				}
			case _, ok := <-w.Errors:
				if !ok {
					return
				}
			}
		}
	}()
	return out
}
