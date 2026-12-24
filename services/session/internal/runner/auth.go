package runner

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/provider"
)

// authTally is what the runner knows about the login its session runs on
// (docs/AUTH-SIGNIN-DESIGN.md): the account key the harness last reported,
// for the auth reports whose event doesn't name it.
type authTally struct {
	mu      sync.Mutex
	account string
}

// observeAuth reports the login's sign-in state as the provider reveals it:
// a turn refused for auth signs the login out; a turn that got a real
// answer (token usage, so the API took the request) shows it works, which
// clears a sign-out another session on the same login reported. The store
// ignores the second on a login that isn't signed out, so reporting every
// answered turn costs a round trip and nothing else.
func (r *Runner) observeAuth(ev provider.Event) {
	switch {
	case ev.Kind == provider.EventAccount && ev.Account != nil && ev.Account.Account != "":
		r.auth.mu.Lock()
		r.auth.account = ev.Account.Account
		r.auth.mu.Unlock()
	case ev.Kind == provider.EventError && ev.ErrorKind == provider.ErrorKindAuth:
		account := ""
		if ev.Account != nil {
			account = ev.Account.Account
		}
		r.reportAuthFailed(account)
	case ev.Kind == provider.EventTurnEnd && ev.Usage != nil && !tokenCounts(ev.Usage).IsZero():
		r.reportAuthOK()
	}
}

// authAccount is the login to report against: the event's own, else the
// last one the harness reported, else the provider's default login. Empty
// when none of them can say.
func (r *Runner) authAccount(fromEvent string) (account, providerName string) {
	r.mu.Lock()
	prov := r.prov
	providerName = r.providerName
	r.mu.Unlock()
	return r.accountFor(prov, fromEvent), providerName
}

// accountFor is authAccount's fallback chain for a given provider: one the
// runner hasn't installed yet, at a first Start, as well as its own.
func (r *Runner) accountFor(prov provider.Provider, fromEvent string) string {
	if fromEvent != "" {
		return fromEvent
	}
	r.auth.mu.Lock()
	account := r.auth.account
	r.auth.mu.Unlock()
	if account == "" {
		if k, ok := prov.(provider.AccountKeyer); ok {
			account = k.DefaultAccount()
		}
	}
	return account
}

func (r *Runner) reportAuthFailed(fromEvent string) {
	account, providerName := r.authAccount(fromEvent)
	r.postAuthFailed(account, providerName)
}

// reportSignInRequired signs the login out for a Start the harness refused
// because it is signed out (provider.ErrSignInRequired): the start-time
// twin of an auth EventError, which a harness refusing before any turn
// never sends. The account is the error's own, else authAccount's chain on
// prov. False for any other error, which the caller handles as before.
func (r *Runner) reportSignInRequired(prov provider.Provider, providerName string, err error) bool {
	if !errors.Is(err, provider.ErrSignInRequired) {
		return false
	}
	account := ""
	var e *provider.SignInRequiredError
	if errors.As(err, &e) {
		account = e.Account
	}
	r.postAuthFailed(r.accountFor(prov, account), providerName)
	return true
}

func (r *Runner) postAuthFailed(account, providerName string) {
	if r.data == nil {
		return
	}
	if account == "" {
		log.Printf("runner: auth failure on an unknown login: not reported")
		return
	}
	err := r.data.AccountAuthFailed(context.Background(), contracts.AccountAuthFailed{
		Account: account, Provider: providerName, SessionID: r.sessionID, At: time.Now().UTC(),
	})
	if err != nil {
		log.Printf("runner: report auth failure: %v", err)
	}
}

func (r *Runner) reportAuthOK() {
	if r.data == nil {
		return
	}
	account, _ := r.authAccount("")
	if account == "" {
		return
	}
	if err := r.data.AccountAuthOK(context.Background(), contracts.AccountAuthOK{Account: account, At: time.Now().UTC()}); err != nil {
		log.Printf("runner: report auth ok: %v", err)
	}
}
