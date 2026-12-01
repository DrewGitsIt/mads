package fake

import (
	"strings"

	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/provider"
)

// Account is the login the built-in "authfail" prompt reports signed out.
const Account = "fake:default"

var _ provider.SignInFlow = (*Fake)(nil)

// WithSignInCLI gives the fake a headless sign-in (provider.SignInFlow,
// docs/SIGNIN-ANYWHERE-DESIGN.md) run by bin, the stand-in CLI
// (providers/fake/signincli), acting as `claude auth login` and read as
// claude-code reads it. Never the real claude.
func WithSignInCLI(bin string) Option {
	return func(f *Fake) { f.signInCLI = bin }
}

// SignIn is claude-code's flow over the stand-in CLI, for a fake login
// ("fake:..."); none without WithSignInCLI.
func (f *Fake) SignIn(account string) (provider.SignIn, bool) {
	dir, ok := strings.CutPrefix(account, "fake:")
	if f.signInCLI == "" || !ok || dir == "" {
		return provider.SignIn{}, false
	}
	s, ok := claudecode.New(claudecode.Config{Bin: f.signInCLI}).SignIn("claude-code:/" + dir)
	if !ok {
		return provider.SignIn{}, false
	}
	s.Env = []string{}
	return s, true
}
