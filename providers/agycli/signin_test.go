package agycli

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/providers/provider"
)

// readLines is a recorded login output (testdata/login/, agy 1.6.3 on the
// Mac, 2026-12-23, with a scratch HOME and no sign-in completed; state,
// code_challenge and client_id redacted), split as the sign-in runner
// hands Watch its lines.
func readLines(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "login", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// The URL line of no-browser.stdout.
const noBrowserURL = "https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=CLIENT_ID&code_challenge=REDACTED&code_challenge_method=S256&prompt=consent&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fflexible-api&state=REDACTED"

func TestSignInWatch(t *testing.T) {
	stdout, stderr := readLines(t, "no-browser.stdout"), readLines(t, "no-browser.stderr")
	browser := append(readLines(t, "browser.stdout"), readLines(t, "browser.stderr")...)
	want := []provider.Prompt{
		{Kind: provider.PromptOpenURL, URL: noBrowserURL},
		{Kind: provider.PromptAskCode, URL: noBrowserURL},
	}
	type line struct {
		src  provider.Source
		text string
	}
	from := func(src provider.Source, lines ...string) []line {
		out := make([]line, len(lines))
		for i, l := range lines {
			out[i] = line{src, l}
		}
		return out
	}
	recorded := append(from(provider.SourceStdout, stdout...), from(provider.SourceStderr, stderr...)...)
	for _, tc := range []struct {
		name  string
		lines []line
		want  []provider.Prompt
	}{
		{"as recorded", recorded, want},
		{"in colour", from(provider.SourceStdout, "\x1b[1m"+stdout[0]+"\x1b[0m", "  \x1b[4;34m"+noBrowserURL+"\x1b[0m"), want},
		{"as an OSC 8 link", from(provider.SourceStdout, "  \x1b]8;;"+noBrowserURL+"\x1b\\Sign in\x1b]8;;\x1b\\"), want},
		{"on stderr", from(provider.SourceStderr, stdout...), want},
		{"printed twice yields one", append(slices.Clone(recorded), recorded...), want},
		// What doesn't parse yields no prompt.
		{"agy's browser flow (a loopback, nothing to paste)", from(provider.SourceStdout, browser...), nil},
		{"a URL handed to the browser", from(provider.SourceBrowser, noBrowserURL), nil},
		{"another host", from(provider.SourceStdout, strings.Replace(noBrowserURL, "accounts.google.com", "accounts.google.com.example", 1)), nil},
		{"plain http", from(provider.SourceStdout, strings.Replace(noBrowserURL, "https://", "http://", 1)), nil},
		{"no state", from(provider.SourceStdout, strings.Replace(noBrowserURL, "&state=REDACTED", "", 1)), nil},
		{"an http redirect", from(provider.SourceStdout, strings.Replace(noBrowserURL, "https%3A%2F%2Fantigravity", "http%3A%2F%2Fantigravity", 1)), nil},
		{"only the error", from(provider.SourceStderr, stderr...), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New(Config{Bin: "/opt/agy/bin/agy"})
			s, ok := p.SignIn(p.DefaultAccount())
			if !ok {
				t.Fatal("no sign-in")
			}
			var got []provider.Prompt
			for _, l := range tc.lines {
				got = append(got, s.Watch(l.src, l.text)...)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("prompts = %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestSignInPaste(t *testing.T) {
	s, ok := New(Config{Bin: "/opt/agy/bin/agy"}).SignIn(New(Config{Bin: "/opt/agy/bin/agy"}).DefaultAccount())
	if !ok || s.Paste == nil {
		t.Fatal("no paste")
	}
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"4/0AbCdEf-gh_IJ", "4/0AbCdEf-gh_IJ", true},
		{"  4/0AbCdEf-gh_IJ\n", "4/0AbCdEf-gh_IJ", true},
		{"https://antigravity.google/oauth-callback?code=4/0Ab&state=xyz", "https://antigravity.google/oauth-callback?code=4/0Ab&state=xyz", true},
		{"", "", false},
		{"two words", "", false},
		{"line\nbreak", "", false},
		{"café", "", false},
		{strings.Repeat("a", 4097), "", false},
	} {
		got, ok := s.Paste(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Paste(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// The account is agy's config home under the spawn's HOME: a path, never
// read. The login commands are for that login only, with the binary
// sessions spawn.
func TestAccountAndSignInCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(binlocate.EnvAgentBinDir, t.TempDir())
	def := "antigravity:" + filepath.Join(home, ".gemini", "antigravity-cli")

	p := New(Config{Bin: "/opt/agy/bin/agy"})
	if got := p.DefaultAccount(); got != def {
		t.Fatalf("DefaultAccount = %q, want %q", got, def)
	}
	login, ok := p.LoginCommand(def)
	if !ok || !slices.Equal(login.Argv, []string{"/opt/agy/bin/agy", "login"}) || login.Env == nil || len(login.Env) != 0 {
		t.Fatalf("LoginCommand = %+v, %v", login, ok)
	}
	s, ok := p.SignIn(def)
	if !ok || !slices.Equal(s.Argv, []string{"/opt/agy/bin/agy", "login", "--no-browser"}) || len(s.Env) != 0 || s.Watch == nil {
		t.Fatalf("SignIn = %+v, %v", s, ok)
	}
	for _, account := range []string{"", "antigravity:/elsewhere/.gemini/antigravity-cli", "codex:" + filepath.Join(home, ".codex")} {
		if _, ok := p.LoginCommand(account); ok {
			t.Errorf("LoginCommand(%q) ok, want only the default login", account)
		}
		if _, ok := p.SignIn(account); ok {
			t.Errorf("SignIn(%q) ok, want only the default login", account)
		}
	}

	// Config.Env moving HOME moves the login, and the commands follow it.
	moved := t.TempDir()
	p = New(Config{Bin: "/opt/agy/bin/agy", Env: []string{"HOME=" + moved}})
	want := "antigravity:" + filepath.Join(moved, ".gemini", "antigravity-cli")
	if got := p.DefaultAccount(); got != want {
		t.Fatalf("DefaultAccount with HOME moved = %q, want %q", got, want)
	}
	if s, ok := p.SignIn(want); !ok || !slices.Equal(s.Env, []string{"HOME=" + moved}) {
		t.Fatalf("SignIn with HOME moved = %+v, %v", s, ok)
	}

	// No binary configured or found: no command.
	p = New(Config{})
	if _, ok := p.LoginCommand(p.DefaultAccount()); ok {
		t.Error("LoginCommand without a binary ok")
	}
	// Found through MADS_AGENT_BIN_DIR, as sessions resolve it.
	dir := t.TempDir()
	t.Setenv(binlocate.EnvAgentBinDir, dir)
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if login, ok := p.LoginCommand(p.DefaultAccount()); !ok || login.Argv[0] != bin {
		t.Errorf("LoginCommand = %+v, %v; want %s", login, ok, bin)
	}
}
