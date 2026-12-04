package job_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

// appendMerge appends a pipeline task's merge.completed into sessionID's
// folder, as the pipeline does, and returns its seq.
func appendMerge(t *testing.T, data *dataclient.Client, sessionID, title string, waitedOut bool, files ...string) int64 {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{
		"branch": "mads/" + title, "task_title": title, "waited_out": waitedOut, "files": files,
	})
	env := &contracts.Envelope{Type: contracts.MergeCompleted, SessionID: sessionID, Payload: payload}
	if err := data.Append(context.Background(), env); err != nil {
		t.Fatalf("append merge.completed: %v", err)
	}
	return env.Seq
}

// startAgent appends the session.provisioning step a session's runner
// appends once its harness has started.
func startAgent(t *testing.T, data *dataclient.Client, sessionID string) {
	t.Helper()
	payload, _ := json.Marshal(contracts.SessionProvisioningPayload{Step: "agent_starting"})
	if err := data.Append(context.Background(), &contracts.Envelope{
		Type: contracts.SessionProvisioning, SessionID: sessionID, Payload: payload,
	}); err != nil {
		t.Fatalf("append session.provisioning: %v", err)
	}
}

func reconcileFolderNotice(t *testing.T, data *dataclient.Client, runner *job.Runner, sessionID string) reaction.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return reaction.ReconcileOnce(ctx, data, job.NewFolderNoticeReactor(runner), sessionID)
}

func reactorMarker(t *testing.T, data *dataclient.Client, r contracts.Reactor, key string) int64 {
	t.Helper()
	cur, err := data.ReactorCursor(context.Background(), r, key)
	if err != nil {
		t.Fatalf("ReactorCursor: %v", err)
	}
	return cur.ThroughSeq
}

// A folder notice is for the run that was live when the merge landed: a
// live session that hasn't started since is told, once; one that has
// restarted since, or isn't running, is owed nothing — and either way the
// marker moves past the merge. A Land and a merge that didn't wait out the
// agent are never notices.
func TestFolderNoticeOnlyToTheRunLiveAtMerge(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	sess := mustCreateSession(t, data, contracts.Session{Name: "worker"})
	srv := newCaptureServer(t, http.StatusAccepted)
	runner := job.New(data, fastmodel.NewWithBackend(&countingBackend{}, fastmodel.Config{}), registryclient.New(""))
	resolver := stubResolver{sess.ID: srv.addr()}
	runner.SetResolver(resolver)

	startAgent(t, data, sess.ID)
	appendMerge(t, data, sess.ID, "first", true, "a.go")
	if _, ok := reconcileFolderNotice(t, data, runner, sess.ID).(reaction.Consumed); !ok || srv.count() != 1 {
		t.Fatalf("live run at merge: %d deliveries, want 1", srv.count())
	}
	if !strings.Contains(srv.requests()[0].Text, "- a.go") {
		t.Errorf("notice %q doesn't name the file", srv.requests()[0].Text)
	}
	reconcileFolderNotice(t, data, runner, sess.ID)
	if srv.count() != 1 {
		t.Fatalf("a second reconcile delivered again: %d deliveries", srv.count())
	}

	// Restarted since the merge: the agent it was for is gone.
	appendMerge(t, data, sess.ID, "second", true, "b.go")
	startAgent(t, data, sess.ID)
	// Neither waited out, nor a Land, is a notice.
	appendMerge(t, data, sess.ID, "third", false, "c.go")
	payload, _ := json.Marshal(map[string]any{"kind": "land", "waited_out": true, "files": []string{"d.go"}})
	land := &contracts.Envelope{Type: contracts.MergeCompleted, SessionID: sess.ID, Payload: payload}
	if err := data.Append(context.Background(), land); err != nil {
		t.Fatal(err)
	}
	reconcileFolderNotice(t, data, runner, sess.ID)
	if srv.count() != 1 {
		t.Fatalf("a notice went to a later run, or for a non-notice merge: %d deliveries", srv.count())
	}
	if got := reactorMarker(t, data, contracts.ReactorFolderNotice, sess.ID); got != land.Seq {
		t.Fatalf("marker = %d, want %d (all consumed)", got, land.Seq)
	}

	// Not running: consumed.
	delete(resolver, sess.ID)
	last := appendMerge(t, data, sess.ID, "fourth", true, "e.go")
	reconcileFolderNotice(t, data, runner, sess.ID)
	if srv.count() != 1 || reactorMarker(t, data, contracts.ReactorFolderNotice, sess.ID) != last {
		t.Fatalf("not-running session: %d deliveries, marker %d; want none delivered and the merge consumed", srv.count(), reactorMarker(t, data, contracts.ReactorFolderNotice, sess.ID))
	}
}

// A failed delivery to a live session is a Retry: the merge stays owed,
// and the retry delivers it.
func TestFolderNoticeDeliveryFailureRetries(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	sess := mustCreateSession(t, data, contracts.Session{Name: "worker"})
	failing := newCaptureServer(t, http.StatusInternalServerError)
	runner := job.New(data, fastmodel.NewWithBackend(&countingBackend{}, fastmodel.Config{}), registryclient.New(""))
	runner.SetResolver(stubResolver{sess.ID: failing.addr()})
	before := reactorMarker(t, data, contracts.ReactorFolderNotice, sess.ID)

	seq := appendMerge(t, data, sess.ID, "task", true, "a.go")
	if out, ok := reconcileFolderNotice(t, data, runner, sess.ID).(reaction.Retry); !ok {
		t.Fatalf("outcome = %#v, want a Retry", out)
	}
	if got := reactorMarker(t, data, contracts.ReactorFolderNotice, sess.ID); got != before {
		t.Fatalf("marker moved to %d on a failed delivery, want %d", got, before)
	}

	ok := newCaptureServer(t, http.StatusAccepted)
	runner.SetResolver(stubResolver{sess.ID: ok.addr()})
	reconcileFolderNotice(t, data, runner, sess.ID)
	if ok.count() != 1 || reactorMarker(t, data, contracts.ReactorFolderNotice, sess.ID) != seq {
		t.Fatalf("retry: %d deliveries, marker %d; want 1 and %d", ok.count(), reactorMarker(t, data, contracts.ReactorFolderNotice, sess.ID), seq)
	}
}
