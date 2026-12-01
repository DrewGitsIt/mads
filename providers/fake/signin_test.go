package fake_test

import (
	"context"
	"slices"
	"testing"

	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
)

// "authfail" is a turn refused for auth on fake.Account, as claude-code's
// signed-out turn reads: the event names the login, the stored row is
// tagged auth.
func TestAuthFailedTurn(t *testing.T) {
	f := fake.New()
	sess, err := f.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	if err := sess.Send(context.Background(), "authfail"); err != nil {
		t.Fatal(err)
	}
	events, ended := collect(t, sess)
	if !ended || len(events) != 2 {
		t.Fatalf("events %+v", events)
	}
	if ev := events[0]; ev.Kind != provider.EventError || ev.ErrorKind != provider.ErrorKindAuth || ev.Account == nil || ev.Account.Account != fake.Account {
		t.Errorf("error event %+v", ev)
	}
	msgs, err := f.Transcript(context.Background(), sess.Ref())
	if err != nil {
		t.Fatal(err)
	}
	if last := msgs[len(msgs)-1]; !last.IsError || last.ErrorKind != provider.ErrorKindAuth {
		t.Errorf("stored row %+v", last)
	}
}

func TestSignInOnlyWithTheStandIn(t *testing.T) {
	if _, ok := fake.New().SignIn(fake.Account); ok {
		t.Error("a sign-in without the stand-in CLI")
	}
	f := fake.New(fake.WithSignInCLI("/opt/mads/signincli"))
	s, ok := f.SignIn(fake.Account)
	if !ok || !slices.Equal(s.Argv, []string{"/opt/mads/signincli", "auth", "login"}) || len(s.Env) != 0 || s.Watch == nil || s.Paste == nil {
		t.Errorf("sign-in = %+v, %v", s, ok)
	}
	if _, ok := f.SignIn("claude-code:/home/me/.claude"); ok {
		t.Error("another provider's login")
	}
}
