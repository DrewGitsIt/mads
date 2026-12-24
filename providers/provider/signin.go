package provider

import (
	"errors"
	"regexp"
	"strings"
)

// ErrSignInRequired marks a Start or OneShot the harness refused before any
// turn because its login is signed out — antigravity answers session/new
// with ACP's -32000 when signed out, so no turn ever runs to carry an
// ErrorKindAuth event. The session runner reads it as that event's
// start-time twin: it signs the login out (docs/AUTH-SIGNIN-DESIGN.md) and
// does not count the start against the harness version's learned
// compatibility, since the binary ran and the login refused. Adapters
// return a *SignInRequiredError, which matches it under errors.Is, so the
// login can ride along; match with errors.Is, never by text.
var ErrSignInRequired = errors.New("provider: sign-in required")

// SignInRequiredError is ErrSignInRequired with the login it names and the
// harness's own refusal.
type SignInRequiredError struct {
	// Account is the login the refused start ran on, the same key as
	// AccountStatus.Account; empty when the adapter can't say, and the
	// runner then falls back as for an auth event without one.
	Account string
	// Err is the harness's refusal (its text, its typed cause).
	Err error
}

func (e *SignInRequiredError) Error() string {
	if e.Err == nil {
		return ErrSignInRequired.Error()
	}
	return ErrSignInRequired.Error() + ": " + e.Err.Error()
}

func (e *SignInRequiredError) Unwrap() error { return e.Err }

// Is makes errors.Is(err, ErrSignInRequired) match.
func (e *SignInRequiredError) Is(target error) bool { return target == ErrSignInRequired }

// SignInFlow is a provider whose login a mads host can run headless and
// finish in a browser on any device (docs/SIGNIN-ANYWHERE-DESIGN.md). A
// provider without it keeps Authenticator's LoginCommand in a terminal.
type SignInFlow interface {
	// SignIn is the command for one login (AccountStatus.Account) and how
	// to read it; false for a key it doesn't recognize or a binary it
	// can't find, as LoginCommand.
	SignIn(account string) (SignIn, bool)
}

// SignIn is one login run headless: the command, and how to read what it
// prints and opens.
type SignIn struct {
	// Argv[0] is absolute, as LoginCommand's.
	Argv []string
	// Env holds only the login-selecting overrides, as LoginCommand's.
	Env []string
	// Watch reads one line of the CLI's stdout or stderr, or one URL the
	// mads browser helper received, and returns what it found. Called in
	// order, never concurrently, so it may remember earlier lines. Output
	// it doesn't recognize yields nothing.
	Watch func(src Source, chunk string) []Prompt
	// Paste formats a code the user pasted for the CLI's stdin, one line
	// without its newline; false for a code that can't be it. Nil when the
	// CLI takes no pasted code.
	Paste func(code string) (line string, ok bool)
}

// Source is where a Watch chunk came from.
type Source int

const (
	SourceStdout Source = iota
	SourceStderr
	// SourceBrowser is a URL the CLI asked the browser to open ($BROWSER,
	// open, xdg-open), caught by the mads helper.
	SourceBrowser
)

// PromptKind is what the user is asked to do.
type PromptKind string

const (
	// PromptOpenURL: open URL in a browser and finish there.
	PromptOpenURL PromptKind = "open_url"
	// PromptShowCode: open URL and type Code there (a device code).
	PromptShowCode PromptKind = "show_code"
	// PromptAskCode: open URL, then paste back the code the page shows.
	PromptAskCode PromptKind = "ask_code"
)

// Prompt is one thing a sign-in asks of the user.
type Prompt struct {
	Kind PromptKind `json:"kind"`
	URL  string     `json:"url,omitempty"`
	Code string     `json:"code,omitempty"`
	// Loopback is set on an OpenURL whose redirect comes back to the CLI's
	// own listener on the host.
	Loopback *Loopback `json:"loopback,omitempty"`
}

// Loopback is the CLI's callback listener, from the URL's redirect_uri.
type Loopback struct {
	Port int    `json:"port"`
	Path string `json:"path"`
}

// escapeRe matches terminal escapes: CSI sequences (colour), and OSC
// sequences (an OSC 8 hyperlink's target among them) ended by BEL or ST.
var escapeRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// osc8Re captures an OSC 8 hyperlink's target.
var osc8Re = regexp.MustCompile(`\x1b\]8;[^;\x07\x1b]*;([^\x07\x1b]*)(?:\x07|\x1b\\)`)

// PlainText is chunk as a terminal would show it, with colour and OSC
// sequences removed, plus the targets of any OSC 8 hyperlinks in it (a CLI
// on a TTY may print a link whose visible text isn't the URL).
func PlainText(chunk string) (text string, links []string) {
	for _, m := range osc8Re.FindAllStringSubmatch(chunk, -1) {
		if m[1] != "" {
			links = append(links, m[1])
		}
	}
	text = escapeRe.ReplaceAllString(chunk, "")
	text = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' {
			return -1
		}
		return r
	}, text)
	return text, links
}
