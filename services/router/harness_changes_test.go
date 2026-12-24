package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/data/datatest"
)

// A harness change reaches the event log as a system-level harness.changed
// the Data Service accepts, payload intact.
func TestAppendHarnessChanges(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	ctx := context.Background()
	appendHarnessChanges(data)(ctx, []contracts.HarnessChangedPayload{{
		Harness: "codex", Adapter: "codex", Change: contracts.HarnessUpdated,
		Path: "/home/u/.local/bin/codex", Version: "0.173.0", PrevPath: "/home/u/.local/bin/codex", PrevVersion: "0.172.0",
	}})
	evs, err := data.Events(ctx, 0, "", []string{string(contracts.HarnessChanged)})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].SessionID != "" || evs[0].Actor != "router" {
		t.Fatalf("events = %+v", evs)
	}
	var p contracts.HarnessChangedPayload
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil || p.Version != "0.173.0" || p.PrevVersion != "0.172.0" || p.Change != "updated" {
		t.Errorf("payload = %+v, %v", p, err)
	}
}

type invalidations []string

func (i *invalidations) Invalidate(name string) { *i = append(*i, name) }

// A harness change invalidates the model catalog of the provider it
// backs, once per provider, by the change's Adapter (not its harness id).
func TestInvalidateModelsOnHarnessChange(t *testing.T) {
	var got invalidations
	var order []string
	fn := onHarnessChanges(
		func(context.Context, []contracts.HarnessChangedPayload) { order = append(order, "append") },
		invalidateModels(&got),
	)
	fn(context.Background(), []contracts.HarnessChangedPayload{
		{Harness: "claude", Adapter: "claude-code", Change: contracts.HarnessUpdated},
		{Harness: "claude", Adapter: "claude-code", Change: contracts.HarnessSwitched},
		{Harness: "codex", Adapter: "codex", Change: contracts.HarnessRemoved},
		{Harness: "other", Change: contracts.HarnessInstalled},
	})
	if len(order) != 1 {
		t.Errorf("event append ran %d times", len(order))
	}
	if len(got) != 2 || got[0] != "claude-code" || got[1] != "codex" {
		t.Errorf("invalidated %v, want [claude-code codex]", got)
	}
}
