package job_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/fastmodelevent"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/job"
)

// A Router job's Fast Model call lands on the event log as fastmodel.call,
// scoped to the job's session and carrying its job id and kind.
func TestRouterJobEmitsFastModelCall(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	fm := testFastModel(t)
	fm.SetObserver(fastmodelevent.Observer(data, "router", ""))
	runner := job.New(data, fm, registryclient.New(""))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id, err := runner.Spawn(ctx, job.NoopKind, "ses_fm", job.Noop)
	if err != nil {
		t.Fatal(err)
	}

	var evs []contracts.Envelope
	eventually(t, 5*time.Second, func() bool {
		evs, err = data.Events(ctx, 0, "ses_fm", []string{string(contracts.FastModelCall)})
		if err != nil {
			t.Fatal(err)
		}
		return len(evs) > 0
	})
	if len(evs) != 1 {
		t.Fatalf("got %d fastmodel.call events, want 1", len(evs))
	}
	var p contracts.FastModelCallPayload
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p.Service != "router" || p.Kind != "noop" || p.JobID != id || p.Outcome != contracts.FastModelOutcomeOK ||
		p.Provider != "endpoint" || p.Attempts != 1 {
		t.Fatalf("payload = %+v (job %s)", p, id)
	}
}
