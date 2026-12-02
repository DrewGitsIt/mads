// Command signincli stands in for an agent CLI's login in tests and the
// e2e suite (docs/SIGNIN-ANYWHERE-DESIGN.md): never the real `claude auth
// login` or `codex login`, and it never opens a browser.
//
//	signincli auth login              acts as claude: a listener on a random
//	                                  127.0.0.1 port, $BROWSER called with an
//	                                  authorize URL redirecting there, the
//	                                  manual URL printed, a `code#state` line
//	                                  read from stdin
//	signincli login --device-auth     acts as codex's device flow: prints the
//	                                  page and a code
//
// The sign-in finishes on a callback or pasted line carrying the state and
// a code: exit 0, or exit 1 for the code "bad" or a callback carrying an
// OAuth error (claude's page shows success either way). The device flow finishes when $FAKE_SIGNIN_DONE exists (its
// content "bad" fails it). $FAKE_SIGNIN_LOG, when set, gets a JSON line
// with its pid and environment, and one per callback request (method,
// path, headers).
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() {
	args := strings.Join(os.Args[1:], " ")
	switch args {
	case "auth login":
		claude()
	case "login --device-auth":
		deviceAuth()
	default:
		fmt.Fprintf(os.Stderr, "signincli: unknown command %q\n", args)
		os.Exit(2)
	}
}

func logLine(v any) {
	path := os.Getenv("FAKE_SIGNIN_LOG")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	b, _ := json.Marshal(v)
	_, _ = f.Write(append(b, '\n'))
}

func random() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func claude() {
	logLine(map[string]any{"pid": os.Getpid(), "env": os.Environ()})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	state := random()
	authorize := func(redirect string) string {
		q := url.Values{}
		q.Set("code", "true")
		q.Set("client_id", "fake-client")
		q.Set("response_type", "code")
		q.Set("redirect_uri", redirect)
		q.Set("code_challenge", random())
		q.Set("code_challenge_method", "S256")
		q.Set("state", state)
		return "https://claude.example/oauth/authorize?" + q.Encode()
	}
	// result is how the sign-in ended: "" signed in, else claude's error.
	result := make(chan string, 1)
	finish := func(code string) {
		reason := ""
		if code == "bad" {
			reason = "OAuth error: Request failed with status code 400"
		}
		select {
		case result <- reason:
		default:
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		logLine(map[string]any{"method": r.Method, "path": r.URL.Path, "host": r.Host, "headers": r.Header})
		q := r.URL.Query()
		if e := q.Get("error"); e != "" && q.Get("state") == state {
			// A denial on the authorize page: the sign-in fails at once.
			http.Redirect(w, r, "https://claude.example/oauth/code/success", http.StatusFound)
			select {
			case result <- "OAuth error: " + e:
			default:
			}
			return
		}
		if q.Get("state") != state || q.Get("code") == "" {
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "https://claude.example/oauth/code/success", http.StatusFound)
		finish(q.Get("code"))
	})
	go func() { _ = http.Serve(ln, mux) }()

	if b := os.Getenv("BROWSER"); b != "" {
		_ = exec.Command(b, authorize(fmt.Sprintf("http://localhost:%d/callback", port))).Run()
	}
	fmt.Println("Opening browser to sign in…")
	fmt.Println("If the browser didn't open, visit: " + authorize("https://platform.claude.example/oauth/code/callback"))
	fmt.Print("Paste code here if prompted > ")
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			code, got, ok := strings.Cut(strings.TrimSpace(sc.Text()), "#")
			if !ok || got != state || code == "" {
				fmt.Fprintln(os.Stderr, "Invalid code. Please make sure the full code was copied")
				continue
			}
			finish(code)
		}
	}()
	if reason := <-result; reason != "" {
		// Let the redirect reach the caller first, as claude does.
		time.Sleep(100 * time.Millisecond)
		fmt.Fprintln(os.Stderr, reason)
		os.Exit(1)
	}
	time.Sleep(100 * time.Millisecond)
	fmt.Println("Login successful.")
}

func deviceAuth() {
	logLine(map[string]any{"pid": os.Getpid(), "env": os.Environ()})
	fmt.Print("\nWelcome to Codex [v\x1b[90m0.154.0\x1b[0m]\n\x1b[90mOpenAI's command-line coding agent\x1b[0m\n\n" +
		"Follow these steps to sign in with ChatGPT using device code authorization:\n\n" +
		"1. Open this link in your browser and sign in to your account\n   \x1b[94mhttps://auth.openai.com/codex/device\x1b[0m\n\n" +
		"2. Enter this one-time code \x1b[90m(expires in 15 minutes)\x1b[0m\n   \x1b[94mK7QF-3ZP9M\x1b[0m\n\n" +
		"\x1b[90mDevice codes are a common phishing target. Never share this code.\x1b[0m\n\n")
	done := os.Getenv("FAKE_SIGNIN_DONE")
	for {
		if b, err := os.ReadFile(done); done != "" && err == nil {
			if strings.TrimSpace(string(b)) == "bad" {
				fmt.Fprintln(os.Stderr, "Error logging in with device code: device code expired")
				os.Exit(1)
			}
			fmt.Println("Successfully logged in")
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
