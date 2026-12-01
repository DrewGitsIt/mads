package claudecode

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// claude 2.1.285's `claude auth login` with stdout and stderr on pipes (no
// TTY, as mads runs it), as the spike saw it; the code challenge and state
// are made up. The browser helper receives browserURL.
const (
	browserURL = "https://claude.ai/oauth/authorize?code=true&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e&response_type=code&redirect_uri=http%3A%2F%2Flocalhost%3A54123%2Fcallback&scope=org%3Acreate_api_key+user%3Aprofile+user%3Ainference+user%3Asessions%3Aclaude_code&code_challenge=Zm9vYmFyYmF6cXV4cXV1eGZvb2JhcmJhenF1eHF1dXg&code_challenge_method=S256&state=c3RhdGUtb2YtdGhlLXNpZ24taW4"
	manualURL  = "https://claude.ai/oauth/authorize?code=true&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e&response_type=code&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback&scope=org%3Acreate_api_key+user%3Aprofile+user%3Ainference+user%3Asessions%3Aclaude_code&code_challenge=Zm9vYmFyYmF6cXV4cXV1eGZvb2JhcmJhenF1eHF1dXg&code_challenge_method=S256&state=c3RhdGUtb2YtdGhlLXNpZ24taW4"
)

var pipedOutput = []string{
	"Opening browser to sign in…",
	"If the browser didn't open, visit: " + manualURL,
	"Paste code here if prompted > ",
}

// The same on a TTY: colour, and the URL as an OSC 8 hyperlink (with ST,
// and with BEL as some terminals' builds end it).
var ttyOutput = []string{
	"\x1b[2mOpening browser to sign in…\x1b[22m",
	"If the browser didn't open, visit: \x1b]8;;" + manualURL + "\x1b\\\x1b[4m" + manualURL + "\x1b[24m\x1b]8;;\x1b\\",
	"\x1b[1mPaste code here if prompted >\x1b[22m ",
}

var ttyLabelledLink = "If the browser didn't open, \x1b]8;;" + manualURL + "\x07click here\x1b]8;;\x07"

func TestSignInWatch(t *testing.T) {
	open := provider.Prompt{Kind: provider.PromptOpenURL, URL: browserURL, Loopback: &provider.Loopback{Port: 54123, Path: "/callback"}}
	fallback := []provider.Prompt{{Kind: provider.PromptOpenURL, URL: manualURL}, {Kind: provider.PromptAskCode, URL: manualURL}}
	type chunk struct {
		src  provider.Source
		text string
	}
	for _, tc := range []struct {
		name   string
		chunks []chunk
		want   []provider.Prompt
	}{
		{"piped: the browser URL, then the manual URL", append([]chunk{{provider.SourceBrowser, browserURL}},
			chunk{provider.SourceStdout, pipedOutput[0]}, chunk{provider.SourceStdout, pipedOutput[1]}, chunk{provider.SourceStdout, pipedOutput[2]}),
			append([]provider.Prompt{open}, fallback...)},
		{"the helper's line ends with a newline", []chunk{{provider.SourceBrowser, browserURL + "\n"}}, []provider.Prompt{open}},
		{"tty colour and OSC 8", []chunk{{provider.SourceStderr, ttyOutput[0]}, {provider.SourceStderr, ttyOutput[1]}, {provider.SourceStderr, ttyOutput[2]}}, fallback},
		{"an OSC 8 link labelled other than its URL", []chunk{{provider.SourceStdout, ttyLabelledLink}}, fallback},
		{"the manual URL twice yields it once", []chunk{{provider.SourceStdout, pipedOutput[1]}, {provider.SourceStdout, pipedOutput[1]}}, fallback},
		{"a printed localhost URL is the loopback one", []chunk{{provider.SourceStdout, "visit: " + browserURL}}, []provider.Prompt{open}},
		// What doesn't parse yields no prompt.
		{"nothing recognizable", []chunk{{provider.SourceStdout, "Login successful."}, {provider.SourceStderr, "Error: something new"}, {provider.SourceStdout, ""}}, nil},
		{"a URL without redirect_uri", []chunk{{provider.SourceStdout, "visit: https://claude.ai/login"}}, nil},
		{"an http authorize URL", []chunk{{provider.SourceStdout, "visit: " + strings.Replace(manualURL, "https:", "http:", 1)}}, nil},
		{"a browser URL redirecting elsewhere", []chunk{{provider.SourceBrowser, manualURL}}, nil},
		{"a browser URL redirecting to another host's port", []chunk{{provider.SourceBrowser, strings.Replace(browserURL, "localhost", "evil.example", 1)}}, nil},
		{"a browser URL redirecting to another path", []chunk{{provider.SourceBrowser, strings.Replace(browserURL, "%2Fcallback", "%2Fadmin", 1)}}, nil},
		{"a browser URL with no port", []chunk{{provider.SourceBrowser, strings.Replace(browserURL, "%3A54123", "", 1)}}, nil},
		{"a browser URL with a port out of range", []chunk{{provider.SourceBrowser, strings.Replace(browserURL, "54123", "70000", 1)}}, nil},
		{"a browser argument that isn't a URL", []chunk{{provider.SourceBrowser, "--new-window"}}, nil},
		{"a truncated URL", []chunk{{provider.SourceStdout, "visit: https://claude.ai/oauth/authorize?code=true&client_id=9d1c"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New(Config{Bin: "/opt/claude/bin/claude"})
			s, ok := p.SignIn("claude-code:/home/me/.claude-work")
			if !ok {
				t.Fatal("no sign-in")
			}
			var got []provider.Prompt
			for _, c := range tc.chunks {
				got = append(got, s.Watch(c.src, c.text)...)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("prompts = %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestSignInCommandAndPaste(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	p := New(Config{Bin: "/opt/claude/bin/claude"})
	s, ok := p.SignIn("claude-code:" + filepath.Join(home, ".claude"))
	if !ok || !slices.Equal(s.Argv, []string{"/opt/claude/bin/claude", "auth", "login"}) || len(s.Env) != 0 {
		t.Errorf("default login = %+v, %v; want `claude auth login`, no env", s, ok)
	}
	s, ok = p.SignIn("claude-code:/home/me/.claude-work")
	if !ok || !slices.Equal(s.Env, []string{"CLAUDE_CONFIG_DIR=/home/me/.claude-work"}) {
		t.Errorf("other login env = %v, %v", s.Env, ok)
	}
	if _, ok := p.SignIn("codex:/home/me/.codex"); ok {
		t.Error("another provider's account got a claude sign-in")
	}
	if _, ok := New(Config{Bin: "claude"}).SignIn("claude-code:/x"); ok {
		t.Error("a bare binary name got a sign-in")
	}

	for code, want := range map[string]string{
		"abc123#state456":     "abc123#state456",
		"  abc123#state456\n": "abc123#state456",
		"abc123":              "",
		"#state":              "",
		"abc#":                "",
		"abc 123#state":       "",
		"abc#st\x1bate":       "",
		"abc#state\nrm -rf /": "",
		"":                    "",
	} {
		line, ok := s.Paste(code)
		if ok != (want != "") || line != want {
			t.Errorf("Paste(%q) = %q, %v; want %q", code, line, ok, want)
		}
	}
}
