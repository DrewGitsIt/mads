package signin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/signin"
)

const (
	fwdSession = "ses_abc123"
	fwdSignIn  = "0123456789abcdef0123456789abcdef"
)

// hostSide stands in for the session's host, as the viewer Router's own
// session-routed requests reach it: a waiting sign-in whose CLI listens at
// port, and the callbacks it was handed.
type hostSide struct {
	port  int
	state signin.State
	// answer is the CLI's answer to a callback; nil is a 302.
	answer *signin.CallbackAnswer
	ended  chan struct{}
	mu     sync.Mutex
	calls  []map[string]any
}

func newHostSide(t *testing.T) *hostSide {
	return &hostSide{port: freePort(t), state: signin.Waiting, ended: make(chan struct{})}
}

func (h *hostSide) view(state signin.State, version int64) []byte {
	b, _ := json.Marshal(signin.View{
		ID: fwdSignIn, SessionID: fwdSession, State: state, Version: version,
		Prompts: []provider.Prompt{{Kind: provider.PromptOpenURL, URL: "https://claude.example/authorize", Loopback: &provider.Loopback{Port: h.port, Path: "/callback"}}},
	})
	return b
}

func (h *hostSide) relay(ctx context.Context, method, path string, body any) (int, []byte, error) {
	base := "/sessions/" + fwdSession + "/auth/sign-in/" + fwdSignIn
	switch {
	case method == "GET" && path == base+"?after=0":
		return 200, h.view(h.state, 2), nil
	case method == "GET" && strings.HasPrefix(path, base+"?after="):
		select {
		case <-h.ended:
			return 200, h.view(signin.Cancelled, 3), nil
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	case method == "POST" && path == base+"/callback":
		b, _ := json.Marshal(body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		h.mu.Lock()
		h.calls = append(h.calls, m)
		h.mu.Unlock()
		a := signin.CallbackAnswer{Status: 302, Location: "https://claude.example/success", ContentType: "text/html", Body: "<p>ok</p>"}
		if h.answer != nil {
			a = *h.answer
		}
		ans, _ := json.Marshal(a)
		return 200, ans, nil
	}
	return 404, []byte(`{"code":"sign_in_not_found"}`), nil
}

func (h *hostSide) callbacks() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]any{}, h.calls...)
}

// freePort is a port free on both loopbacks just now.
func freePort(t *testing.T) int {
	t.Helper()
	for range 20 {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln6, err := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", port))
		_ = ln.Close()
		if err == nil {
			_ = ln6.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func noRedirects() *http.Client {
	return &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func get(t *testing.T, method, u string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, nil)
	resp, err := noRedirects().Do(req)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// closed waits for nothing to listen at addr any more.
func closed(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatalf("%s still listens", addr)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func openForward(t *testing.T, fs *signin.Forwards, h *hostSide) signin.Forward {
	t.Helper()
	f, err := fs.Open(context.Background(), signin.ForwardRequest{SessionID: fwdSession, SignInID: fwdSignIn, Port: h.port, Path: "/callback"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(fs.Close)
	return f
}

// One GET on each loopback (the redirect says localhost; a browser may try
// either), handed to the host as {port, path, query}, its answer passed
// back as is; then the forward is gone.
func TestForwardOnBothLoopbacks(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "[::1]"} {
		t.Run(host, func(t *testing.T) {
			h := newHostSide(t)
			fs := signin.NewForwards(h.relay, 0)
			f := openForward(t, fs, h)
			if f.Port != h.port || time.Until(f.ExpiresAt) < time.Minute {
				t.Errorf("forward = %+v", f)
			}
			code, hdr, body := get(t, "GET", fmt.Sprintf("http://%s:%d/callback?code=c1&state=s1", host, h.port))
			// The CLI's answer, served as inert text from this localhost.
			if code != 302 || hdr.Get("Location") != "https://claude.example/success" || hdr.Get("Content-Type") != "text/plain; charset=utf-8" ||
				hdr.Get("Content-Security-Policy") != "sandbox" || hdr.Get("X-Content-Type-Options") != "nosniff" || body != "<p>ok</p>" {
				t.Fatalf("browser got %d %v %q", code, hdr, body)
			}
			calls := h.callbacks()
			if len(calls) != 1 || calls[0]["path"] != "/callback" || calls[0]["query"] != "code=c1&state=s1" || calls[0]["port"] != float64(h.port) {
				t.Errorf("host got %+v", calls)
			}
			closed(t, fmt.Sprintf("127.0.0.1:%d", h.port))
			closed(t, fmt.Sprintf("[::1]:%d", h.port))
		})
	}
}

// Another path, method or Host, or an oversized query, is 404 and changes
// nothing; the one right request still goes through, and a second doesn't.
func TestForwardTakesOneMatchingGET(t *testing.T) {
	h := newHostSide(t)
	fs := signin.NewForwards(h.relay, 0)
	openForward(t, fs, h)
	base := fmt.Sprintf("http://localhost:%d", h.port)
	for _, c := range []struct{ method, url string }{
		{"GET", base + "/"},
		{"GET", base + "/favicon.ico"},
		{"GET", base + "/callback/x?code=1"},
		{"POST", base + "/callback?code=1&state=s"},
		{"HEAD", base + "/callback?code=1&state=s"},
		{"GET", base + "/callback?code=" + strings.Repeat("a", signin.MaxCallbackQuery) + "&state=s"},
		// Not a redirect carrying both: a stray hit doesn't use it up.
		{"GET", base + "/callback"},
		{"GET", base + "/callback?code=1"},
		{"GET", base + "/callback?state=s"},
		{"GET", base + "/callback?error=access_denied"},
	} {
		if code, _, _ := get(t, c.method, c.url); code != 404 {
			t.Errorf("%s %.60s = %d, want 404", c.method, c.url, code)
		}
	}
	// A page on another name (DNS rebinding) is no browser redirect.
	req, _ := http.NewRequest("GET", base+"/callback?code=1&state=s", nil)
	req.Host = "evil.example"
	if resp, err := noRedirects().Do(req); err != nil || resp.StatusCode != 404 {
		t.Errorf("another Host = %v %v", resp, err)
	}
	if n := len(h.callbacks()); n != 0 {
		t.Fatalf("forwarded %d", n)
	}
	if code, _, _ := get(t, "GET", base+"/callback?code=c&state=s"); code != 302 {
		t.Fatalf("the right request = %d", code)
	}
	if code, _, _ := get(t, "GET", base+"/callback?code=c&state=s"); code == 302 {
		t.Error("a second request went through")
	}
	if n := len(h.callbacks()); n != 1 {
		t.Errorf("forwarded %d, want 1", n)
	}
}

func TestForwardPortInUse(t *testing.T) {
	for _, network := range []string{"tcp4", "tcp6"} {
		t.Run(network, func(t *testing.T) {
			h := newHostSide(t)
			addr := fmt.Sprintf("127.0.0.1:%d", h.port)
			if network == "tcp6" {
				addr = fmt.Sprintf("[::1]:%d", h.port)
			}
			held, err := net.Listen(network, addr)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Close() }()
			fs := signin.NewForwards(h.relay, 0)
			_, err = fs.Open(context.Background(), signin.ForwardRequest{SessionID: fwdSession, SignInID: fwdSignIn, Port: h.port, Path: "/callback"})
			if !errors.Is(err, signin.ErrPortInUse) {
				t.Fatalf("open = %v, want ErrPortInUse", err)
			}
			// Nothing left listening on the other loopback.
			if network == "tcp6" {
				closed(t, fmt.Sprintf("127.0.0.1:%d", h.port))
			}
		})
	}
}

func TestForwardClosesWhenTheSignInEnds(t *testing.T) {
	h := newHostSide(t)
	fs := signin.NewForwards(h.relay, 0)
	openForward(t, fs, h)
	addr := fmt.Sprintf("127.0.0.1:%d", h.port)
	if c, err := net.Dial("tcp", addr); err != nil {
		t.Fatalf("not listening: %v", err)
	} else {
		_ = c.Close()
	}
	close(h.ended)
	closed(t, addr)
	closed(t, fmt.Sprintf("[::1]:%d", h.port))
}

func TestForwardClosesAtTheDeadline(t *testing.T) {
	h := newHostSide(t)
	fs := signin.NewForwards(h.relay, 300*time.Millisecond)
	openForward(t, fs, h)
	closed(t, fmt.Sprintf("127.0.0.1:%d", h.port))
}

// Only the loopback a waiting sign-in's own CLI named.
func TestForwardOnlyForTheSignInsLoopback(t *testing.T) {
	h := newHostSide(t)
	fs := signin.NewForwards(h.relay, 0)
	var nl *signin.NoLoopbackError
	for name, req := range map[string]signin.ForwardRequest{
		"another port":    {SessionID: fwdSession, SignInID: fwdSignIn, Port: h.port + 1, Path: "/callback"},
		"another path":    {SessionID: fwdSession, SignInID: fwdSignIn, Port: h.port, Path: "/admin"},
		"a bad path":      {SessionID: fwdSession, SignInID: fwdSignIn, Port: h.port, Path: "/../callback"},
		"another sign-in": {SessionID: fwdSession, SignInID: strings.Repeat("f", 32), Port: h.port, Path: "/callback"},
		"not a session":   {SessionID: "../config", SignInID: fwdSignIn, Port: h.port, Path: "/callback"},
		"port zero":       {SessionID: fwdSession, SignInID: fwdSignIn, Port: 0, Path: "/callback"},
	} {
		if _, err := fs.Open(context.Background(), req); !errors.As(err, &nl) {
			t.Errorf("%s: %v, want NoLoopbackError", name, err)
		}
	}
	h.state = signin.Finishing
	if _, err := fs.Open(context.Background(), signin.ForwardRequest{SessionID: fwdSession, SignInID: fwdSignIn, Port: h.port, Path: "/callback"}); !errors.As(err, &nl) {
		t.Errorf("a sign-in not waiting: %v", err)
	}
	closed(t, fmt.Sprintf("127.0.0.1:%d", h.port))
}

// A Location rides only on a redirect, and a large answer reaches the
// browser whole though the forward closes right after it.
func TestForwardAnswerIsWholeAndInert(t *testing.T) {
	h := newHostSide(t)
	big := strings.Repeat("0123456789abcdef", 4<<10) // 64 KiB, the runner's cap
	h.answer = &signin.CallbackAnswer{Status: 200, Location: "https://evil.example/", ContentType: "text/html", Body: big}
	fs := signin.NewForwards(h.relay, 0)
	openForward(t, fs, h)
	code, hdr, body := get(t, "GET", fmt.Sprintf("http://127.0.0.1:%d/callback?code=c&state=s", h.port))
	if code != 200 || hdr.Get("Location") != "" || hdr.Get("Content-Type") != "text/plain; charset=utf-8" || hdr.Get("Content-Security-Policy") != "sandbox" {
		t.Errorf("browser got %d %v", code, hdr)
	}
	if body != big {
		t.Errorf("body: %d bytes, want %d", len(body), len(big))
	}
	closed(t, fmt.Sprintf("127.0.0.1:%d", h.port))
}

// An OAuth denial (error and state) is the browser's one redirect too: it
// goes to the host, so the CLI ends at once rather than at the deadline.
func TestForwardTakesADenial(t *testing.T) {
	h := newHostSide(t)
	fs := signin.NewForwards(h.relay, 0)
	openForward(t, fs, h)
	base := fmt.Sprintf("http://127.0.0.1:%d", h.port)
	if code, _, _ := get(t, "GET", base+"/callback?error=access_denied"); code != 404 {
		t.Errorf("an error without its state = %d, want 404", code)
	}
	if code, _, _ := get(t, "GET", base+"/callback?error=access_denied&state=s1"); code != 302 {
		t.Fatalf("the denial = %d", code)
	}
	calls := h.callbacks()
	if len(calls) != 1 || calls[0]["query"] != "error=access_denied&state=s1" {
		t.Errorf("host got %+v", calls)
	}
	closed(t, fmt.Sprintf("127.0.0.1:%d", h.port))
}
