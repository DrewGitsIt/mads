package claudecode

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/drewkidwell/mads/providers/provider"
)

var _ provider.SignInFlow = (*Provider)(nil)

// SignIn is `claude auth login` run headless (provider.SignInFlow,
// docs/SIGNIN-ANYWHERE-DESIGN.md): the same command and environment as
// LoginCommand. claude hands $BROWSER the authorize URL whose redirect_uri
// is its own listener on 127.0.0.1 (the OpenURL with a Loopback), prints a
// manual URL whose page shows a code to paste (the fallback OpenURL and
// AskCode), and reads that code, as `code#state`, from stdin.
func (p *Provider) SignIn(account string) (provider.SignIn, bool) {
	cmd, ok := p.LoginCommand(account)
	if !ok {
		return provider.SignIn{}, false
	}
	seen := map[string]bool{}
	return provider.SignIn{
		Argv: cmd.Argv,
		Env:  cmd.Env,
		Watch: func(src provider.Source, chunk string) []provider.Prompt {
			out := watchSignIn(src, chunk)
			kept := out[:0]
			for _, pr := range out {
				if k := string(pr.Kind) + " " + pr.URL; !seen[k] {
					seen[k] = true
					kept = append(kept, pr)
				}
			}
			return kept
		},
		Paste: pasteSignInCode,
	}, true
}

// watchSignIn reads one chunk of `claude auth login`'s output, or one URL it
// opened. As claude 2.1.285 does it (the spike in the design doc; the
// cases in signin_test.go): it calls
// `$BROWSER <authorize URL>` with redirect_uri http://localhost:<port>/callback,
// then prints "If the browser didn't open, visit: <URL>" with the same
// authorize URL redirecting to claude's own code page, and "Paste code here
// if prompted > ".
func watchSignIn(src provider.Source, chunk string) []provider.Prompt {
	if src == provider.SourceBrowser {
		u, ok := authorizeURL(strings.TrimSpace(chunk))
		if !ok {
			return nil
		}
		if lb, ok := loopbackOf(u); ok {
			return []provider.Prompt{{Kind: provider.PromptOpenURL, URL: u.String(), Loopback: lb}}
		}
		return nil
	}
	text, links := provider.PlainText(chunk)
	for _, raw := range append(links, strings.Fields(text)...) {
		u, ok := authorizeURL(raw)
		if !ok {
			continue
		}
		if lb, ok := loopbackOf(u); ok {
			return []provider.Prompt{{Kind: provider.PromptOpenURL, URL: u.String(), Loopback: lb}}
		}
		// The manual URL: its page shows the code to paste.
		return []provider.Prompt{
			{Kind: provider.PromptOpenURL, URL: u.String()},
			{Kind: provider.PromptAskCode, URL: u.String()},
		}
	}
	return nil
}

// authorizeURL parses raw as an https OAuth authorize URL: one with a
// redirect_uri and a state.
func authorizeURL(raw string) (*url.URL, bool) {
	if !strings.HasPrefix(raw, "https://") {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, false
	}
	q := u.Query()
	if q.Get("redirect_uri") == "" || q.Get("state") == "" {
		return nil, false
	}
	return u, true
}

// loopbackOf is the listener u's redirect_uri names when it is claude's own:
// http://localhost:<port>/callback or http://127.0.0.1:<port>/callback.
func loopbackOf(u *url.URL) (*provider.Loopback, bool) {
	r, err := url.Parse(u.Query().Get("redirect_uri"))
	if err != nil || r.Scheme != "http" || r.Path != "/callback" || r.RawQuery != "" || r.User != nil {
		return nil, false
	}
	if h := r.Hostname(); h != "localhost" && h != "127.0.0.1" {
		return nil, false
	}
	port, err := strconv.Atoi(r.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, false
	}
	return &provider.Loopback{Port: port, Path: r.Path}, true
}

// pasteSignInCode is the line claude reads at "Paste code here if prompted":
// the code exactly as its page shows it, `code#state`.
func pasteSignInCode(code string) (string, bool) {
	code = strings.TrimSpace(code)
	c, state, ok := strings.Cut(code, "#")
	if !ok || c == "" || state == "" || len(code) > 4096 {
		return "", false
	}
	for _, r := range code {
		if r <= ' ' || r > '~' {
			return "", false
		}
	}
	return code, true
}
