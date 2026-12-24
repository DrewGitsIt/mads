package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
)

// asCodex is the fake provider registered under codex's name, so the
// runner treats it as the catalog's codex harness.
type asCodex struct{ *fake.Fake }

func (asCodex) Name() string { return "codex" }

// provider_ready records which binary the agent runs and its version, so a
// later harness update can be told apart from what the session started with.
func TestProviderReadyRecordsTheHarness(t *testing.T) {
	binDir, madsHome := t.TempDir(), t.TempDir()
	t.Setenv(binlocate.EnvAgentBinDir, binDir)
	t.Setenv("MADS_HOME", madsHome)
	codex := filepath.Join(binDir, "codex")
	if err := os.WriteFile(codex, []byte("#!/bin/sh\necho 'codex-cli 0.173.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	base := datatest.Start(t)
	sess := contracts.Session{Name: "test", Provider: "codex", Dir: t.TempDir()}
	if err := dataclient.New(base, "test-bootstrap").CreateSession(context.Background(), &sess); err != nil {
		t.Fatal(err)
	}
	reg := provider.NewRegistry()
	if err := reg.Register(asCodex{fake.New()}); err != nil {
		t.Fatal(err)
	}
	data := dataclient.New(base, sess.ID)
	r := New(sess.ID, data, reg)
	if err := r.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })

	evs, err := data.Events(context.Background(), 0, sess.ID, []string{string(contracts.SessionProvisioning)})
	if err != nil {
		t.Fatal(err)
	}
	var ready *contracts.SessionProvisioningPayload
	for _, ev := range evs {
		var p contracts.SessionProvisioningPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.Step == "provider_ready" {
			ready = &p
		}
	}
	if ready == nil || ready.Provider != "codex" || ready.HarnessPath != codex || ready.HarnessVersion != "0.173.0" {
		t.Fatalf("provider_ready = %+v; want codex at %s, version 0.173.0", ready, codex)
	}
	// ...and the start is evidence that 0.173.0 works here.
	if v := harnessinv.LoadEvidence(madsHome)["codex"]["0.173.0"]; v == nil || v.OK != 1 {
		t.Errorf("evidence = %+v; want one successful start", v)
	}
}

// asFailingCodex fails every Start, as a harness version that's broken.
type asFailingCodex struct{ asCodex }

func (asFailingCodex) Start(context.Context, provider.StartOptions) (provider.Session, error) {
	return nil, errors.New("handshake: unknown method thread/start")
}

func TestFailedStartIsEvidence(t *testing.T) {
	binDir, madsHome := t.TempDir(), t.TempDir()
	t.Setenv(binlocate.EnvAgentBinDir, binDir)
	t.Setenv("MADS_HOME", madsHome)
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte("#!/bin/sh\necho 'codex-cli 0.174.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := datatest.Start(t)
	sess := contracts.Session{Name: "test", Provider: "codex", Dir: t.TempDir()}
	if err := dataclient.New(base, "test-bootstrap").CreateSession(context.Background(), &sess); err != nil {
		t.Fatal(err)
	}
	reg := provider.NewRegistry()
	if err := reg.Register(asFailingCodex{asCodex{fake.New()}}); err != nil {
		t.Fatal(err)
	}
	data := dataclient.New(base, sess.ID)
	r := New(sess.ID, data, reg)
	if err := r.Start(context.Background()); err == nil {
		t.Fatal("start succeeded")
	}
	if v := harnessinv.LoadEvidence(madsHome)["codex"]["0.174.0"]; v == nil || v.Failed != 1 || v.OK != 0 {
		t.Errorf("evidence = %+v; want one failed start", v)
	}
	// ...and says nothing about the login.
	if rows := authRows(t, data); len(rows) != 0 {
		t.Errorf("auth rows = %+v; want none for a start that wasn't refused for sign-in", rows)
	}
}

// asSignedOutCodex refuses every Start the way a signed-out harness does
// before any turn (agy's -32000 at session/new): a sign-in-required error.
// Under codex's name, so the evidence log would record it if it counted.
type asSignedOutCodex struct {
	asCodex
	account string
}

func (p asSignedOutCodex) Start(context.Context, provider.StartOptions) (provider.Session, error) {
	return nil, fmt.Errorf("adapter: %w", &provider.SignInRequiredError{Account: p.account, Err: errors.New("session/new: Authentication required")})
}

func (asSignedOutCodex) DefaultAccount() string { return "codex:/default" }

// A start refused because the login is signed out signs that login out,
// against this session, and is no evidence about the harness version. The
// login comes from the error, else the provider's default.
func TestSignInRequiredStartSignsOutWithoutEvidence(t *testing.T) {
	for _, tc := range []struct{ name, fromErr, want string }{
		{"the error's login", "codex:/Users/me/.codex-work", "codex:/Users/me/.codex-work"},
		{"the default login", "", "codex:/default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir, madsHome := t.TempDir(), t.TempDir()
			t.Setenv(binlocate.EnvAgentBinDir, binDir)
			t.Setenv("MADS_HOME", madsHome)
			if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte("#!/bin/sh\necho 'codex-cli 0.174.0'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			base := datatest.Start(t)
			sess := contracts.Session{Name: "test", Provider: "codex", Dir: t.TempDir()}
			if err := dataclient.New(base, "test-bootstrap").CreateSession(context.Background(), &sess); err != nil {
				t.Fatal(err)
			}
			reg := provider.NewRegistry()
			if err := reg.Register(asSignedOutCodex{asCodex{fake.New()}, tc.fromErr}); err != nil {
				t.Fatal(err)
			}
			data := dataclient.New(base, sess.ID)
			r := New(sess.ID, data, reg)
			err := r.Start(context.Background())
			if !errors.Is(err, provider.ErrSignInRequired) {
				t.Fatalf("start err = %v, want it to keep ErrSignInRequired", err)
			}
			if ev := harnessinv.LoadEvidence(madsHome)["codex"]; len(ev) != 0 {
				t.Errorf("evidence = %+v; want none for a signed-out start", ev)
			}
			rows := authRows(t, data)
			if row, ok := rows[tc.want]; !ok || !row.SignedOut || row.Provider != "codex" || row.FailedSession != sess.ID || len(rows) != 1 {
				t.Errorf("auth rows = %+v; want only %s signed out by this session", rows, tc.want)
			}
		})
	}
}
