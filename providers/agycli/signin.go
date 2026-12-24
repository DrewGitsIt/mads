package agycli

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/providers/provider"
)

var (
	_ provider.AccountKeyer  = (*Provider)(nil)
	_ provider.Authenticator = (*Provider)(nil)
	_ provider.SignInFlow    = (*Provider)(nil)
)

// accountPrefix starts every antigravity account key (accountKey).
const accountPrefix = Name + ":"

// accountKey names the login a spawn with env runs on: agy keeps one login
// per OS user's home, under ~/.gemini/antigravity-cli (in the macOS
// Keychain on the Mac, keyed by that home: an empty HOME is signed out,
// mac-auth-required.jsonl), so the key is that directory, from the last
// HOME in env, else the process's own home. A path only, never opened: the
// login's files are agy's (design doc "Compliance"). Not `agy login
// --status`, which names the e-mail but verifies the token over the
// network (oauth2.googleapis.com). Empty when no home is known.
func accountKey(env []string) string {
	home := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			home = v
		}
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	return accountPrefix + filepath.Join(filepath.Clean(home), ".gemini", "antigravity-cli")
}

// DefaultAccount implements provider.AccountKeyer: the login a session
// started with no extra environment runs on.
func (p *Provider) DefaultAccount() string { return accountKey(p.spawnEnv(nil)) }

// LoginCommand is `agy login` for the default login (provider.Authenticator),
// the terminal fallback: agy opens the browser itself (`open`/`xdg-open`)
// and waits on its own listener. Only the default login: agy has no flag or
// variable that picks another, and mads never points it at another data
// dir. HOME goes in only when Config.Env moves it, so the login lands where
// the sessions look. argv[0] is the binary sessions spawn: Config.Bin, else
// binlocate.Find (which honours $MADS_AGENT_BIN_DIR); no absolute, existing
// binary, no command.
func (p *Provider) LoginCommand(account string) (provider.LoginCommand, bool) {
	bin := p.cfg.Bin
	if bin == "" {
		bin, _ = binlocate.Find("agy")
	}
	if account == "" || account != p.DefaultAccount() || !filepath.IsAbs(bin) {
		return provider.LoginCommand{}, false
	}
	cmd := provider.LoginCommand{Argv: []string{bin, "login"}, Env: []string{}}
	for _, kv := range p.cfg.Env {
		if strings.HasPrefix(kv, "HOME=") {
			cmd.Env = []string{kv}
		}
	}
	return cmd, true
}

// SignIn is `agy login --no-browser` run headless (provider.SignInFlow,
// docs/SIGNIN-ANYWHERE-DESIGN.md), with LoginCommand's binary and
// environment. agy 1.6.3 then prints a Google authorize URL whose
// redirect_uri is a Google page (https://antigravity.google/oauth-
// callback), not a listener on the host, and reads "the authorization code
// (or full callback URL)" as a line on stdin (testdata/login/no-browser.*).
// One OpenURL and one AskCode, the same on every device, the phone
// included, with no listener and no callback forward.
//
// Not agy's browser flow (testdata/login/browser.*): it hands `open` a URL
// redirecting to its own listener on localhost:<random port>/auth/callback,
// which the forward could carry, but it prints no paste fallback and reads
// nothing from stdin — a port taken on the viewer, or a phone, would leave
// no way to finish (codex's precedent: one flow that works everywhere over
// a shortcut that works locally). Nor ACP `authenticate` (methodId
// oauth-personal): SignIn is a command and its output, not a JSON-RPC
// conversation, and agy opens the browser itself there (design doc
// "Sign-in"), on the host's own screen.
func (p *Provider) SignIn(account string) (provider.SignIn, bool) {
	cmd, ok := p.LoginCommand(account)
	if !ok {
		return provider.SignIn{}, false
	}
	done := false
	return provider.SignIn{
		Argv: append(cmd.Argv, "--no-browser"),
		Env:  cmd.Env,
		Watch: func(src provider.Source, chunk string) []provider.Prompt {
			if done || src == provider.SourceBrowser {
				return nil
			}
			u, ok := watchNoBrowser(chunk)
			if !ok {
				return nil
			}
			done = true
			return []provider.Prompt{
				{Kind: provider.PromptOpenURL, URL: u},
				{Kind: provider.PromptAskCode, URL: u},
			}
		},
		Paste: pasteSignInCode,
	}, true
}

// watchNoBrowser reads one line of `agy login --no-browser`: the authorize
// URL, indented on a line of its own under "Open this URL in a browser to
// sign in with Google:". Only Google's https authorize URL with a state and
// an https redirect_uri — the page that shows the code to paste; a
// loopback redirect (the browser flow) has no code to paste back.
func watchNoBrowser(chunk string) (string, bool) {
	text, links := provider.PlainText(chunk)
	for _, raw := range append(links, strings.Fields(text)...) {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() != "accounts.google.com" {
			continue
		}
		q := u.Query()
		if q.Get("state") == "" {
			continue
		}
		r, err := url.Parse(q.Get("redirect_uri"))
		if err != nil || r.Scheme != "https" || r.Host == "" {
			continue
		}
		return u.String(), true
	}
	return "", false
}

// pasteSignInCode is the line agy reads at "Paste the authorization code
// (or full callback URL) and press Enter:": what the page showed, as given.
// One token of printable ASCII, which an OAuth authorization code and the
// callback URL both are; the code's exact shape is Google's, unverified
// here (no sign-in was completed to see one).
func pasteSignInCode(code string) (string, bool) {
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 4096 {
		return "", false
	}
	for _, r := range code {
		if r <= ' ' || r > '~' {
			return "", false
		}
	}
	return code, true
}
