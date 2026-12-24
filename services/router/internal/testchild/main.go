// Command testchild is a minimal spawn target for services/router tests: it
// follows the same "-addr" + "listening on <addr>" contract as the real
// mads services, but starts instantly (no "go run" compile step), so
// child/supervisor tests can spawn and kill real OS processes quickly and
// deterministically.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/pkg/contracts"
)

var (
	injectionsMu sync.Mutex
	injections   []contracts.InjectRequest

	// transportMu/transportMode back GET /transport (the read side
	// router-level tests use to confirm a POST /transport switch stuck) —
	// mirrors the real Session Service's runner-held mode, starting at
	// "chat" like a freshly started runner.
	transportMu   sync.Mutex
	transportMode = "chat"

	// modelMu/lastModel back GET /model — the read side router-level tests
	// use to confirm a POST /sessions/{id}/model actually reached the child,
	// not just the session record.
	modelMu   sync.Mutex
	lastModel string
	// lastEffort/effortSet back GET /effort the same way, under modelMu.
	// Written by POST /effort and by a POST /model that carries an effort
	// (the Router clearing a level the new model doesn't take); effortSet
	// tells "never sent" from a sent "".
	lastEffort string
	effortSet  bool

	// permModeMu/permMode steer GET /permission-requests for the Router's
	// window-wide aggregation tests: "" answers two canned pending
	// requests, "fail" a 500, "garbage" an unreadable body, and "slow"
	// nothing until the caller gives up.
	permModeMu sync.Mutex
	permMode   string

	// worktreeRefreshes counts POST /worktree/refresh (read back over GET
	// /test/worktree-refreshes) — the Router routes a session's refresh to
	// its live child. worktreeRefreshMissing makes the route answer 404, as
	// a child started before it had the route would.
	worktreeRefreshMu      sync.Mutex
	worktreeRefreshes      int
	worktreeRefreshMissing bool
)

func main() {
	addr := flag.String("addr", "localhost:0", "TCP listen address, for running by hand (ignored with -socket)")
	socket := flag.String("socket", "", "Unix socket to listen on — what the Router's Supervisor passes")
	_ = flag.String("session-id", "", "ignored — matches the real session service's argv shape")
	_ = flag.String("router-url", "", "ignored — matches the real session service's argv shape")
	_ = flag.String("data-url", "", "ignored — matches the real session/pipeline service's argv shape")
	_ = flag.String("run-id", "", "ignored — matches the real pipeline service's argv shape")
	_ = flag.String("template", "", "ignored — matches the real pipeline service's argv shape")
	_ = flag.String("token-file", "", "ignored — matches the real services' argv shape")
	_ = flag.String("exclude-task-ids", "", "ignored — matches the real pipeline service's argv shape")
	_ = flag.String("fastmodel-base-url", "", "ignored — matches the real session service's argv shape")
	_ = flag.String("fastmodel-api-key-env", "", "ignored — matches the real session service's argv shape")
	_ = flag.String("fastmodel-model", "", "ignored — matches the real session service's argv shape")
	flag.Parse()

	// TESTCHILD_TERM_DELAY makes SIGTERM a graceful stop that takes that
	// long, then writes TESTCHILD_TERM_MARKER (if set) and exits 0 — the
	// shape of a real child's own shutdown, for tests that it gets its grace.
	// Installed before the "listening on" line: that line is what the
	// supervisor takes as ready, and a SIGTERM before the handler would
	// kill the child outright.
	if d, err := time.ParseDuration(os.Getenv("TESTCHILD_TERM_DELAY")); err == nil {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGTERM)
		go func() {
			<-sigs
			time.Sleep(d)
			if marker := os.Getenv("TESTCHILD_TERM_MARKER"); marker != "" {
				_ = os.WriteFile(marker, []byte("stopped"), 0o600)
			}
			os.Exit(0)
		}()
	}

	ln, err := childsock.ListenChild("testchild", *socket, *addr)
	if err != nil {
		log.Fatalf("testchild: listen %s: %v", *addr, err)
	}
	log.Printf("testchild: listening on %s", ln.Addr())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /output", func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if r.URL.Query().Get("v") == "2" {
			serveV2(w, flusher, r)
			return
		}
		for _, tok := range []string{"token-1", "token-2", "token-3"} {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", tok); err != nil {
				return
			}
			flusher.Flush()
		}
	})
	// Echoes the request body back with 202, mirroring the real session
	// service's POST /messages "accepted" contract closely enough for
	// router-level proxy tests (TestSessionMessagesForwarding) without
	// needing the real runner/provider stack.
	// X-Testchild-Status makes it answer that status instead, for tests of
	// a refused send (the Router re-queues held updates it attached).
	mux.HandleFunc("POST /messages", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		status := http.StatusAccepted
		if v, err := strconv.Atoi(r.Header.Get("X-Testchild-Status")); err == nil {
			status = v
		}
		// What reached the child of the mesh's stamps, for the Router's
		// actor tests.
		w.Header().Set("X-Testchild-Actor", r.Header.Get("X-Mads-Actor"))
		w.Header().Set("X-Testchild-Relay", strconv.Quote(r.Header.Get("X-Mads-Mesh-Peer")+r.Header.Get("X-Mads-Mesh-Device")))
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("POST /interrupt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("POST /compact", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"status":"accepted"}`)
	})
	// The "mode" value doubles as a way for router tests to force the
	// child's documented switch-failure responses (409 busy, 502 resume
	// failed) through the proxy without a real runner/provider stack.
	mux.HandleFunc("POST /transport", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Mode {
		case "busy":
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprint(w, `{"error":"cannot switch transport mid-turn","code":"busy","retryable":true}`)
		case "resume_failed":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprint(w, `{"error":"resume failed","code":"resume_failed","retryable":true}`)
		default:
			transportMu.Lock()
			transportMode = req.Mode
			transportMu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, `{"mode":%q,"ref":"test-ref"}`, req.Mode)
		}
	})
	// Mirrors the real Session Service's POST /model. The model value
	// doubles as a switch for the branches router tests need to reach
	// without a real runner: "queued" reports the mid-turn deferral
	// (queued: true), "not_ready" the child's failure response.
	mux.HandleFunc("POST /model", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string  `json:"model"`
			Effort *string `json:"effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Model {
		case "not_ready":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"error":"session not ready","code":"not_ready","retryable":true}`)
		default:
			modelMu.Lock()
			lastModel = req.Model
			if req.Effort != nil {
				lastEffort, effortSet = *req.Effort, true
			}
			modelMu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, `{"model":%q,"queued":%t}`, req.Model, req.Model == "queued")
		}
	})
	// Mirrors the real Session Service's POST /effort, with POST /model's
	// cues: "queued" answers queued: true, "not_ready" the child's failure.
	mux.HandleFunc("POST /effort", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Effort string `json:"effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Effort == "not_ready" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"error":"session not ready","code":"not_ready","retryable":true}`)
			return
		}
		modelMu.Lock()
		lastEffort, effortSet = req.Effort, true
		modelMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"effort":%q,"queued":%t}`, req.Effort, req.Effort == "queued")
	})
	mux.HandleFunc("GET /effort", func(w http.ResponseWriter, r *http.Request) {
		modelMu.Lock()
		effort, set := lastEffort, effortSet
		modelMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"effort":%q,"set":%t}`, effort, set)
	})
	// Test-only read-back, same rationale as GET /injections.
	mux.HandleFunc("GET /model", func(w http.ResponseWriter, r *http.Request) {
		modelMu.Lock()
		model := lastModel
		modelMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"model":%q}`, model)
	})
	// The session's worktree routes (Commit, Land): each answers with a
	// marker naming the route, the query the Router attached and the body
	// it forwarded, so router tests can tell a forwarded call from one the
	// Router ran itself.
	for _, route := range []string{"GET /worktree", "POST /commit", "POST /commit/undo", "POST /land"} {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"via": "child", "route": route, "query": r.URL.RawQuery, "body": string(body),
			})
		})
	}
	mux.HandleFunc("GET /transport", func(w http.ResponseWriter, r *http.Request) {
		transportMu.Lock()
		mode := transportMode
		transportMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"mode":%q}`, mode)
	})
	mux.HandleFunc("POST /input", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("POST /resize", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Cols int `json:"cols"`
			Rows int `json:"rows"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"status":"ok"}`)
	})
	// Trailing newline matches the real Session Service's writeJSON, which
	// goes through json.Encoder.Encode (always newline-terminated) — router
	// tests assert this literal body.
	mux.HandleFunc("GET /transcript", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "[]\n")
	})
	// Mirrors the real Session Service's POST /inject contract (decode
	// contracts.InjectRequest, 202 Accepted) so router-level tests can
	// observe digest delivery landing on a monitor session's child.
	mux.HandleFunc("POST /inject", func(w http.ResponseWriter, r *http.Request) {
		var body contracts.InjectRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		injectionsMu.Lock()
		injections = append(injections, body)
		injectionsMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"status":"accepted"}`)
	})
	mux.HandleFunc("POST /worktree/refresh", func(w http.ResponseWriter, r *http.Request) {
		worktreeRefreshMu.Lock()
		missing := worktreeRefreshMissing
		if !missing {
			worktreeRefreshes++
		}
		worktreeRefreshMu.Unlock()
		if missing {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /test/worktree-refreshes", func(w http.ResponseWriter, r *http.Request) {
		worktreeRefreshMu.Lock()
		n := worktreeRefreshes
		worktreeRefreshMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, "%d\n", n)
	})
	mux.HandleFunc("POST /test/worktree-refresh-missing", func(w http.ResponseWriter, r *http.Request) {
		worktreeRefreshMu.Lock()
		worktreeRefreshMissing = true
		worktreeRefreshMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	// Test-only read-back: the real Session Service has no equivalent, but
	// boot_test.go runs testchild as a separate OS process and can't share
	// in-memory state, so it polls this over HTTP instead.
	mux.HandleFunc("GET /injections", func(w http.ResponseWriter, r *http.Request) {
		injectionsMu.Lock()
		body, err := json.Marshal(injections)
		injectionsMu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	// Test-only read-back: lets supervisor tests, which spawn this as a
	// separate OS process and so can't share in-memory state, assert on the
	// process's actual OS environment (credential injection, spec §13).
	// Reports presence only, never the value, mirroring the vault's own
	// values-never-cross-the-wire invariant even in this test fixture.
	mux.HandleFunc("GET /env", func(w http.ResponseWriter, r *http.Request) {
		_, present := os.LookupEnv(r.URL.Query().Get("name"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"present":%t}`, present)
	})
	mux.HandleFunc("POST /test/permission-mode", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		permModeMu.Lock()
		permMode = string(body)
		permModeMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /permission-requests", func(w http.ResponseWriter, r *http.Request) {
		permModeMu.Lock()
		mode := permMode
		permModeMu.Unlock()
		switch mode {
		case "fail":
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		case "slow":
			<-r.Context().Done()
			return
		case "garbage":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"not":"a list"`)
			return
		}
		// Out of id order, so the Router's own sort is what the test sees.
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"id":"req-2","tool":"Edit","status":"pending","input":{"file_path":"a.go"}},{"id":"req-1","tool":"Bash","status":"pending","input":{"command":"ls"}}]`)
	})
	log.Fatal(http.Serve(ln, mux))
}

// serveV2 mimics the session service's keyed stream closely enough for the
// Router's proxy tests: an id-less hello echoing the cursor it was given
// (Last-Event-ID, else ?after=), then three numbered frames after it, each
// flushed on its own — and the connection held open, so a proxy that
// buffered would deliver nothing.
func serveV2(w http.ResponseWriter, flusher http.Flusher, r *http.Request) {
	last := r.Header.Get("Last-Event-ID")
	if last == "" {
		last = r.URL.Query().Get("after")
	}
	from := 0
	if _, n, ok := strings.Cut(last, ":"); ok {
		from, _ = strconv.Atoi(n)
	}
	resume := "fresh"
	if last != "" {
		resume = "resumed"
	}
	_, _ = fmt.Fprintf(w, "event: hello\ndata: {\"kind\":\"hello\",\"epoch\":\"e1\",\"resume\":%q,\"cursor\":%q}\n\n", resume, last)
	flusher.Flush()
	for seq := from + 1; seq <= from+3; seq++ {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
		if _, err := fmt.Fprintf(w, "id: e1:%d\nevent: text_delta\ndata: {\"kind\":\"text_delta\",\"key\":\"k\",\"text\":\"t%d\"}\n\n", seq, seq); err != nil {
			return
		}
		flusher.Flush()
	}
	<-r.Context().Done()
}
