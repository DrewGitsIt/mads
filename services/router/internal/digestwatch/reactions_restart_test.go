package digestwatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/data/datatest"
)

// countingWaker "starts" every session at addr and counts the wakes.
type countingWaker struct {
	addr string

	mu    sync.Mutex
	woken int
}

func (w *countingWaker) WakeSession(context.Context, string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.woken++
	if w.addr == "" {
		return "", errors.New("no address")
	}
	return w.addr, nil
}

func (w *countingWaker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.woken
}

func appendEvent(t *testing.T, data *dataclient.Client, typ contracts.EventType, sessionID string, payload any) int64 {
	t.Helper()
	raw, _ := json.Marshal(payload)
	env := &contracts.Envelope{Type: typ, SessionID: sessionID, Payload: raw}
	if err := data.Append(context.Background(), env); err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
	return env.Seq
}

func setStatus(t *testing.T, data *dataclient.Client, task *contracts.Task, status contracts.TaskStatus) {
	t.Helper()
	task.Status = status
	if err := data.UpdateTask(context.Background(), task); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
}

func setSynthesisDebounce(t *testing.T, data *dataclient.Client, ms int) {
	t.Helper()
	cfg, err := data.Config(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg.SynthesisDebounceMS = ms
	if err := data.UpdateConfig(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
}

func proposals(t *testing.T, data *dataclient.Client, sessionID string) int {
	t.Helper()
	ps, err := data.Proposals(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return len(ps)
}

// Signals, folder notices and synthesis happen once, live; a Router
// restart on that log does none of them again — no notice, no wake, no
// Fast Model call, no proposal.
func TestRestartRepeatsNoSignalNoticeOrSynthesis(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 0)
	setSynthesisDebounce(t, data, 0)
	p := newLinkedPair(t, data, contracts.CadenceOnSignal)
	worker := newCaptureServer(t) // the watched session's live child
	leader := newCaptureServer(t) // the leader, once woken
	waker := &countingWaker{addr: leader.addr()}
	resolver := stubResolver{p.watched.ID: worker.addr()}
	task := contracts.Task{SessionID: p.watched.ID, Title: "wire the adapter", Source: "test", Status: contracts.StatusInProgress}
	if err := data.CreateTask(context.Background(), &task); err != nil {
		t.Fatal(err)
	}

	first := startRouterWaking(t, data, logs, resolver, waker, "DIGEST: once")
	appendEvent(t, data, contracts.SessionCrashed, p.watched.ID, map[string]string{"reason": "exit status 2"})
	eventually(t, 5*time.Second, func() bool { return leader.count() == 1 })
	setStatus(t, data, &task, contracts.StatusBlocked)
	eventually(t, 5*time.Second, func() bool { return leader.count() == 2 })
	appendEvent(t, data, contracts.MergeCompleted, p.watched.ID, map[string]any{"task_title": "t", "waited_out": true, "files": []string{"a.go"}})
	eventually(t, 5*time.Second, func() bool { return worker.count() == 1 })
	endTurn(t, data, p.watched.ID, `{"delta":"user: add a rate limiter\ntool: edit login.go\n"}`)
	eventually(t, 5*time.Second, func() bool { return proposals(t, data, p.watched.ID) == 1 })
	time.Sleep(200 * time.Millisecond)
	first.stop()
	wakes, notices := waker.count(), leader.count()
	head, _ := data.EventsHead(context.Background())

	second := startRouterWaking(t, data, logs, resolver, waker, "DIGEST: again")
	time.Sleep(300 * time.Millisecond)
	if waker.count() != wakes || leader.count() != notices {
		t.Fatalf("restart: %d wakes, %d notices; want none", waker.count()-wakes, leader.count()-notices)
	}
	if worker.count() != 1 {
		t.Fatalf("restart re-sent the folder notice (%d deliveries)", worker.count())
	}
	if n := second.backend.count() + second.backend.synthCount(); n != 0 {
		t.Fatalf("restart made %d Fast Model calls, want 0", n)
	}
	if n := proposals(t, data, p.watched.ID); n != 1 {
		t.Fatalf("proposals after restart = %d, want still 1", n)
	}
	evs, _ := data.Events(context.Background(), head, "", []string{"job.queued", "synthesis.proposal_created", "session.updated"})
	if len(evs) != 0 {
		t.Fatalf("restart appended %d job/proposal/mailbox events: %+v", len(evs), evs)
	}
}

// The 2026-11-25 shape, across Router downtime: a crash the session has
// recovered from (started since), a resolved permission request and a task
// no longer blocked are owed nothing at boot — no notice, no wake. A crash
// with no start since is owed exactly once, however many restarts follow.
func TestBootOwesOnlySignalsStillTrue(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 0)
	p := newLinkedPair(t, data, contracts.CadenceOnSignal)
	leader := newCaptureServer(t)
	waker := &countingWaker{addr: leader.addr()}
	task := contracts.Task{SessionID: p.watched.ID, Title: "wire the adapter", Source: "test", Status: contracts.StatusInProgress}
	if err := data.CreateTask(context.Background(), &task); err != nil {
		t.Fatal(err)
	}

	// While the Router is down:
	appendEvent(t, data, contracts.SessionCrashed, p.watched.ID, map[string]string{"reason": "exit status 1"})
	appendEvent(t, data, contracts.SessionProvisioning, p.watched.ID, contracts.SessionProvisioningPayload{Step: "agent_starting"})
	appendEvent(t, data, contracts.SessionPermissionRequested, p.watched.ID, map[string]string{"request_id": "req_1", "tool": "Bash"})
	appendEvent(t, data, contracts.SessionPermissionResolved, p.watched.ID, map[string]string{"request_id": "req_1", "status": "allowed"})
	setStatus(t, data, &task, contracts.StatusBlocked)
	setStatus(t, data, &task, contracts.StatusInProgress)
	head, _ := data.EventsHead(context.Background())

	boot := startRouterWaking(t, data, logs, stubResolver{}, waker, "unused")
	eventually(t, 5*time.Second, func() bool {
		cur, err := data.ReactorCursor(context.Background(), contracts.ReactorSignal, p.link.ID)
		return err == nil && cur.ThroughSeq == head
	})
	boot.stop()
	if waker.count() != 0 || leader.count() != 0 {
		t.Fatalf("boot: %d wakes, %d notices for signals no longer true; want none", waker.count(), leader.count())
	}

	appendEvent(t, data, contracts.SessionCrashed, p.watched.ID, map[string]string{"reason": "exit status 2"})
	boot = startRouterWaking(t, data, logs, stubResolver{}, waker, "unused")
	eventually(t, 5*time.Second, func() bool { return leader.count() == 1 })
	boot.stop()
	boot = startRouterWaking(t, data, logs, stubResolver{}, waker, "unused")
	time.Sleep(300 * time.Millisecond)
	boot.stop()
	if waker.count() != 1 || leader.count() != 1 {
		t.Fatalf("an unrecovered crash over two boots: %d wakes, %d notices; want exactly 1 each", waker.count(), leader.count())
	}
}
