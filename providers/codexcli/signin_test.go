package codexcli

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// codex-cli 0.154.0's `codex login --device-auth`, as the spike saw it: in
// colour whether or not stdout is a TTY. The code is made up.
var deviceAuthOutput = strings.Split("\n"+
	"Welcome to Codex [v\x1b[90m0.154.0\x1b[0m]\n"+
	"\x1b[90mOpenAI's command-line coding agent\x1b[0m\n"+
	"\n"+
	"Follow these steps to sign in with ChatGPT using device code authorization:\n"+
	"\n"+
	"1. Open this link in your browser and sign in to your account\n"+
	"   \x1b[94mhttps://auth.openai.com/codex/device\x1b[0m\n"+
	"\n"+
	"2. Enter this one-time code \x1b[90m(expires in 15 minutes)\x1b[0m\n"+
	"   \x1b[94mK7QF-3ZP9M\x1b[0m\n"+
	"\n"+
	"\x1b[90mDevice codes are a common phishing target. Never share this code.\x1b[0m\n", "\n")

func TestSignInWatch(t *testing.T) {
	want := []provider.Prompt{{Kind: provider.PromptShowCode, URL: "https://auth.openai.com/codex/device", Code: "K7QF-3ZP9M"}}
	plain := make([]string, len(deviceAuthOutput))
	for i, l := range deviceAuthOutput {
		plain[i], _ = provider.PlainText(l)
	}
	osc8 := slices.Clone(plain)
	osc8[7] = "   \x1b]8;;https://auth.openai.com/codex/device\x1b\\Open the device page\x1b]8;;\x1b\\"
	for _, tc := range []struct {
		name  string
		lines []string
		want  []provider.Prompt
	}{
		{"colour", deviceAuthOutput, want},
		{"plain", plain, want},
		{"the page as an OSC 8 link", osc8, want},
		{"the code before the page", []string{plain[10], plain[7]}, want},
		{"printed twice yields one prompt", append(slices.Clone(plain), plain...), want},
		// What doesn't parse yields no prompt.
		{"no code", plain[:9], nil},
		{"no page", []string{plain[10]}, nil},
		{"another host's device page", []string{"https://auth.openai.com.example/codex/device", plain[10]}, nil},
		{"an http page", []string{"http://auth.openai.com/codex/device", plain[10]}, nil},
		{"a code in a sentence", []string{plain[7], "Enter K7QF-3ZP9M there"}, nil},
		{"an error", []string{"Error: device code login is not enabled for this workspace"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ok := New(Config{Bin: "/opt/codex/bin/codex"}).SignIn("codex:/home/me/.codex-work")
			if !ok {
				t.Fatal("no sign-in")
			}
			var got []provider.Prompt
			for i, l := range tc.lines {
				src := provider.SourceStdout
				if i%2 == 1 {
					src = provider.SourceStderr
				}
				got = append(got, s.Watch(src, l)...)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("prompts = %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestSignInCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	p := New(Config{Bin: "/opt/codex/bin/codex"})
	s, ok := p.SignIn("codex:/home/me/.codex-work")
	if !ok || !slices.Equal(s.Argv, []string{"/opt/codex/bin/codex", "login", "--device-auth"}) ||
		!slices.Equal(s.Env, []string{"CODEX_HOME=/home/me/.codex-work"}) {
		t.Errorf("sign-in = %+v, %v; want `codex login --device-auth` on its home", s, ok)
	}
	if s.Paste != nil {
		t.Error("codex's device flow takes no pasted code")
	}
	if got := s.Watch(provider.SourceBrowser, "https://auth.openai.com/codex/device"); got != nil {
		t.Errorf("a browser URL = %+v; the device flow opens none", got)
	}
	if _, ok := p.SignIn("claude-code:/home/me/.claude"); ok {
		t.Error("another provider's account got a codex sign-in")
	}
}
