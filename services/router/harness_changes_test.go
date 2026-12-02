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
