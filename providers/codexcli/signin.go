package codexcli

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/drewkidwell/mads/providers/provider"
)

var _ provider.SignInFlow = (*Provider)(nil)

// SignIn is `codex login --device-auth` (provider.SignInFlow,
// docs/SIGNIN-ANYWHERE-DESIGN.md), with LoginCommand's binary and
// environment. Not codex's browser flow: its listener is on a fixed port
// (1455), and on macOS it opens the browser itself, ignoring $BROWSER. The
// device flow prints a page and a code to type there, so it works the same
// from any device: one ShowCode, and no pasted code back.
func (p *Provider) SignIn(account string) (provider.SignIn, bool) {
	cmd, ok := p.LoginCommand(account)
	if !ok {
		return provider.SignIn{}, false
	}
	var page, code string
	done := false
	return provider.SignIn{
		Argv: append(cmd.Argv, "--device-auth"),
		Env:  cmd.Env,
		Watch: func(src provider.Source, chunk string) []provider.Prompt {
			if done || src == provider.SourceBrowser {
				return nil
			}
			p, c := watchDeviceAuth(chunk)
			if page == "" {
				page = p
			}
			if code == "" {
				code = c
			}
			if page == "" || code == "" {
				return nil
			}
			done = true
			return []provider.Prompt{{Kind: provider.PromptShowCode, URL: page, Code: code}}
		},
	}, true
}

// deviceCodeRe is the one-time code's line: codex 0.154.0 prints it alone,
// indented, as four and five letters or digits ("ABCD-12EFG").
var deviceCodeRe = regexp.MustCompile(`^[A-Z0-9]{4,8}-[A-Z0-9]{4,8}$`)

// watchDeviceAuth reads one line of `codex login --device-auth`: the device
// page (https://auth.openai.com/codex/device) and the code, each on a line
// of its own under a numbered step, in colour (signin_test.go).
func watchDeviceAuth(chunk string) (page, code string) {
	text, links := provider.PlainText(chunk)
	for _, raw := range append(links, strings.Fields(text)...) {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.User != nil {
			continue
		}
		if h := u.Hostname(); (h == "openai.com" || strings.HasSuffix(h, ".openai.com")) && strings.Contains(u.Path, "/device") {
			page = u.String()
			break
		}
	}
	if t := strings.TrimSpace(text); deviceCodeRe.MatchString(t) {
		code = t
	}
	return page, code
}
