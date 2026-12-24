package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/footprint"
)

// Ask the session (docs/FOOTPRINT-DESIGN.md, "Asking the session"; P10).
//
//	POST /footprint/ask                 {repo, bag_key} → 202 FootprintAskState
//	POST /sessions/{id}/footprint/reply {work, answer, reason}: the footprint_reply tool
//
// State machine (one row per work in the Data Service, footprint_asks):
//
//	(none | any older state) --ask--> waiting
//	waiting --footprint_reply tool------------> replied
//	waiting --its next turn ends, FastModel---> replied | unclear
//	waiting --its turn ended with no text-----> unclear
//	waiting --30 minutes (asked_at)-----------> no_reply
//	waiting --wake/send failed, crash---------> failed
//	(expired conversation, before waiting)----> failed
//
// Each exit from waiting is one compare-and-set in the Data Service on
// (repo, bag_key, asked_at, status=waiting), so the tool, the turn-end
// fallback, the timeout and a failure can race and exactly one wins.
// Nothing here is a queued note: the question wakes the session on purpose.

// FootprintAskSender is the wake-and-send half of Ask the session: what the
// Router's session machinery gives Footprint. The Router wires its own;
// tests fake it.
type FootprintAskSender interface {
	// Deliver wakes the session if it sleeps and puts req into its
	// conversation as a turn of its own. An error's text is a human clause
	// ("it couldn't be woken: ..."), shown on the card.
	Deliver(ctx context.Context, sessionID string, req contracts.InjectRequest) error
	// RefreshTools tells a running session to re-check which MCP tools it
	// mounts (the footprint_reply tool appears while an ask is waiting).
	RefreshTools(sessionID string)
}

// FootprintAskClassifier is the plain-text fallback (job.FootprintAskClassifier
// satisfies it): answer is a contracts.Reply* value or "unclear".
type FootprintAskClassifier interface {
	Classify(ctx context.Context, work, reply string) (answer, reason string, err error)
}

const (
	// footprintAskPoll paces the sweep while asks are waiting (never otherwise).
	footprintAskPoll = 5 * time.Second
	// footprintAskDeliverTimeout bounds waking a session and sending it the
	// question.
	footprintAskDeliverTimeout = 3 * time.Minute
	// footprintAskFrom is the Footprint system sender's name
	// (docs/FOOTPRINT-DESIGN.md, "Notes from cleanup").
	footprintAskFrom = "mads-system-footprint"
	// FootprintAskKind is the wrapper kind of the question.
	FootprintAskKind = "question"
	// footprintAskBranchesMax is how many branches the question lists.
	footprintAskBranchesMax = 6
)

// BindAskSender gives Footprint the means to wake sessions (the Router's
// api.New calls it). Without one, Ask answers 503.
func (f *Footprint) BindAskSender(s FootprintAskSender) {
	f.mu.Lock()
	f.sender = s
	f.mu.Unlock()
}

func (f *Footprint) askSender() FootprintAskSender {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sender
}

// handleAsk serves POST /footprint/ask {repo, bag_key}.
func (f *Footprint) handleAsk(w http.ResponseWriter, r *http.Request) {
	var ref footprintBagRef
	if !decode(w, r, &ref) {
		return
	}
	if verr := ref.validate(); verr != nil {
		writeError(w, verr)
		return
	}
	if f.data == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the Data Service isn't available"})
		return
	}
	sender := f.askSender()
	if sender == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "sessions can't be woken from here"})
		return
	}
	snap := f.Snapshot(true)
	plan, snap := f.plan(r.Context(), snap)
	var bag contracts.FootprintBag
	found := false
	for _, b := range plan.Bags {
		if b.Repo == ref.Repo && b.Key == ref.BagKey {
			bag, found = b, true
		}
	}
	switch {
	case !found:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such work in the plan"})
		return
	case bag.Card == nil:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "that work isn't waiting on a question"})
		return
	case bag.Owner.SessionID == "" || bag.Owner.Deleted:
		writeJSON(w, http.StatusConflict, map[string]string{"error": orReason(bag.Card.Ask.Reason, "No session made this")})
		return
	}
	ctx := r.Context()
	// One ask at a time per work; a stale waiting row (past 30 minutes) is
	// already "No reply yet", so asking again is allowed.
	existing, err := f.data.FootprintAsks(ctx, ref.Repo, "", contracts.AskWaiting)
	if err != nil {
		writeError(w, err)
		return
	}
	now := f.now().UTC()
	for _, a := range existing {
		if a.BagKey == ref.BagKey && !a.Expired(now) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "already waiting for the session's reply"})
			return
		}
	}
	sess, err := f.data.Session(ctx, bag.Owner.SessionID)
	if err != nil {
		if errors.Is(err, dataclient.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Session was deleted"})
			return
		}
		writeError(w, err)
		return
	}
	work := bag.Name
	if work == "" {
		work = bag.Key
	}
	rec := contracts.FootprintAskRecord{Repo: bag.Repo, BagKey: bag.Key, Work: work,
		FootprintAskState: contracts.FootprintAskState{Status: contracts.AskWaiting, SessionID: sess.ID, AskedAt: now}}

	// Can the conversation still resume? An expired one is a card state, and
	// nothing is woken (P3). A running session has nothing to resume.
	if sess.Activity != contracts.SessionActive && f.resume != nil && sess.Provider != "" && sess.ProviderRef != "" {
		if st, err := f.resume(ctx, sess.Provider, sess.ProviderRef); err == nil && st.Status == footprint.ResumeExpired {
			rec.Status, rec.Reason = contracts.AskFailed, "its conversation expired"
			stored, err := f.data.PutFootprintAsk(ctx, rec)
			if err != nil {
				writeError(w, err)
				return
			}
			f.emitUpdated(snap.ScannedAt)
			writeJSON(w, http.StatusAccepted, stored.FootprintAskState)
			return
		}
	}
	if !bag.Card.Ask.Available {
		writeJSON(w, http.StatusConflict, map[string]string{"error": orReason(bag.Card.Ask.Reason, "Ask the session isn't available for this work")})
		return
	}

	head, err := f.data.EventsHead(ctx)
	if err != nil {
		writeError(w, err)
		return
	}
	rec.TurnSeq = head
	// Recorded before the wake: a session that starts for this question finds
	// the pending ask and mounts the footprint_reply tool.
	stored, err := f.data.PutFootprintAsk(ctx, rec)
	if err != nil {
		writeError(w, err)
		return
	}
	req := contracts.InjectRequest{
		Text:        buildFootprintQuestion(work, bag, repoOf(snap, bag.Repo)),
		Attribution: contracts.Attribution{SourceName: footprintAskFrom, Kind: FootprintAskKind},
	}
	f.kickAsks()
	f.jobs.Add(1)
	go func() {
		defer f.jobs.Done()
		f.deliverAsk(sender, stored, req)
	}()
	f.emitUpdated(snap.ScannedAt)
	writeJSON(w, http.StatusAccepted, stored.FootprintAskState)
}

func orReason(reason, fallback string) string {
	if reason != "" {
		return reason
	}
	return fallback
}

func repoOf(snap contracts.Footprint, path string) contracts.FootprintRepo {
	for _, r := range snap.Repos {
		if r.Path == path {
			return r
		}
	}
	return contracts.FootprintRepo{Path: path}
}

// deliverAsk wakes the session and sends it the question; a failure is the
// card's "failed" state, never a crash.
func (f *Footprint) deliverAsk(sender FootprintAskSender, rec contracts.FootprintAskRecord, req contracts.InjectRequest) {
	ctx, cancel := context.WithTimeout(f.base, footprintAskDeliverTimeout)
	defer cancel()
	sender.RefreshTools(rec.SessionID)
	err := sender.Deliver(ctx, rec.SessionID, req)
	if err == nil {
		return
	}
	if f.base.Err() != nil {
		return // shutting down: the 30-minute rule settles it
	}
	log.Printf("router: footprint: ask %s/%s: deliver to %s: %v", rec.Repo, rec.BagKey, rec.SessionID, err)
	f.resolveAsk(context.WithoutCancel(ctx), rec, contracts.AskFailed, "", "", orReason(err.Error(), "it couldn't be reached"))
}

// resolveAsk moves rec out of waiting, once. It reports whether this call
// won.
func (f *Footprint) resolveAsk(ctx context.Context, rec contracts.FootprintAskRecord, status, answer, text, reason string) bool {
	_, ok, err := f.data.ResolveFootprintAsk(ctx, contracts.FootprintAskResolve{
		Repo: rec.Repo, BagKey: rec.BagKey, AskedAt: rec.AskedAt,
		Status: status, ReplyAnswer: answer, ReplyText: clipRunes(text, contracts.AskReplyMax), Reason: reason,
	})
	if err != nil {
		log.Printf("router: footprint: resolve ask %s/%s as %s: %v", rec.Repo, rec.BagKey, status, err)
		return false
	}
	if ok {
		f.emitUpdated(f.Snapshot(false).ScannedAt)
	}
	return ok
}

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// --- the question ---

// buildFootprintQuestion is the one message the session gets. It is
// attributed to Footprint (the runner wraps it in <mads-message
// kind="question" from="mads-system-footprint">), and says so: it is not
// the user speaking.
func buildFootprintQuestion(work string, bag contracts.FootprintBag, repo contracts.FootprintRepo) string {
	items := map[string]contracts.FootprintItem{}
	for _, it := range repo.Items {
		items[it.ID] = it
	}
	var b strings.Builder
	b.WriteString("This is an automated question from mads Footprint, which tidies up leftover git branches. It is not a message from the user.\n\n")
	name := repo.Name
	if name == "" {
		name = bag.Repo
	}
	fmt.Fprintf(&b, "Work of yours that may be finished: %q (repo %s, root branch %s).\n", oneLineText(work, 120), oneLineText(name, 80), oneLineText(bag.Key, 100))
	b.WriteString("Its branches, against main:\n")
	shown := 0
	for _, id := range bag.Members {
		if shown == footprintAskBranchesMax {
			fmt.Fprintf(&b, "- and %d more\n", len(bag.Members)-shown)
			break
		}
		shown++
		it, ok := items[id]
		if !ok {
			fmt.Fprintf(&b, "- %s\n", oneLineText(strings.TrimPrefix(id, bag.Repo+"#"), 100))
			continue
		}
		fmt.Fprintf(&b, "- %s: %s", oneLineText(it.Branch, 100), verdictWords(it.Verdict))
		if it.Subject != "" {
			fmt.Fprintf(&b, "; last commit %q", oneLineText(it.Subject, 80))
		}
		if !it.MovedAt.IsZero() {
			fmt.Fprintf(&b, ", last moved %s", it.MovedAt.UTC().Format("Jan 2"))
		}
		b.WriteString("\n")
	}
	b.WriteString("\nHas this work shipped (landed in main, by any route)? Should it be dropped (abandoned or superseded, safe to remove)? Or kept (still wanted or in progress)?\n\n")
	fmt.Fprintf(&b, "Answer by calling the footprint_reply tool with work=%q, answer set to \"ship\", \"drop\" or \"keep\", and a one-line reason. ", oneLineText(work, 120))
	b.WriteString("If you don't have that tool, answer in plain text instead: ship, drop or keep in your first sentence, then a one-line reason. ")
	b.WriteString("Only answer; don't change any branch, folder or file.")
	return b.String()
}

func verdictWords(v contracts.FootprintVerdict) string {
	switch v.Kind {
	case contracts.VerdictInMain:
		return "already in main"
	case contracts.VerdictEquivalent:
		return "equivalent to what main has"
	case contracts.VerdictKept:
		return "contained in another local branch"
	case contracts.VerdictDiverged:
		return "not in main, and merging it would conflict"
	case contracts.VerdictNotInMain:
		return "not in main"
	}
	return "state against main unknown"
}

func oneLineText(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

// --- the reply tool ---

// handleFootprintReply serves POST /sessions/{id}/footprint/reply, the
// footprint_reply tool's route: only the session that was asked, only for a
// pending ask.
func (f *Footprint) handleFootprintReply(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var body contracts.FootprintAskReply
	if !decode(w, r, &body) {
		return
	}
	var v contracts.ValidationError
	if !contracts.ValidReplyAnswer(body.Answer) {
		v.Add("answer", `must be "ship", "drop" or "keep"`)
	}
	if strings.TrimSpace(body.Reason) == "" {
		v.Add("reason", "required: one line saying why")
	}
	if !v.Empty() {
		writeError(w, &v)
		return
	}
	if f.data == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the Data Service isn't available"})
		return
	}
	pending, err := f.data.FootprintAsks(r.Context(), "", sessionID, contracts.AskWaiting)
	if err != nil {
		writeError(w, err)
		return
	}
	now := f.now().UTC()
	live := pending[:0]
	for _, a := range pending {
		if !a.Expired(now) {
			live = append(live, a)
		}
	}
	if len(live) == 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "there is no question from Footprint waiting for your answer"})
		return
	}
	ask, ok := pickAsk(live, body.Work)
	if !ok {
		names := make([]string, len(live))
		for i, a := range live {
			names[i] = fmt.Sprintf("%q", a.Work)
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "work doesn't match a question waiting for you; the work asked about: " + strings.Join(names, ", ")})
		return
	}
	if !f.resolveAsk(r.Context(), ask, contracts.AskReplied, body.Answer, body.Reason, "") {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "that question was already answered or has run out"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "recorded", "work": ask.Work, "answer": body.Answer})
}

// pickAsk finds the pending ask a reply is for: its work argument names the
// bag (by name or root branch), or is empty and only one is pending.
func pickAsk(pending []contracts.FootprintAskRecord, work string) (contracts.FootprintAskRecord, bool) {
	work = strings.ToLower(strings.TrimSpace(work))
	if work == "" && len(pending) == 1 {
		return pending[0], true
	}
	for _, a := range pending {
		if work != "" && (strings.ToLower(strings.TrimSpace(a.Work)) == work || strings.ToLower(strings.TrimSpace(a.BagKey)) == work) {
			return a, true
		}
	}
	return contracts.FootprintAskRecord{}, false
}

// --- turn end, crash and timeout ---

// kickAsks makes sure the sweep is running. There is no constant poller: the
// sweep runs only while asks are waiting. It is started when an ask is
// recorded and once at boot (that first pass finds any ask a previous Router
// left waiting), and it exits as soon as a pass finds nothing waiting, so an
// idle Router makes no Data Service calls for asks. While it runs, each pass
// reads the waiting asks, settles the ones whose session ended a turn or
// crashed (events the Data Service already holds, read per waiting session),
// and stores no_reply for those past 30 minutes. A kick that lands while the
// loop is deciding to stop is not lost (again).
func (f *Footprint) kickAsks() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.askRunning {
		f.askAgain = true
		return
	}
	f.askRunning = true
	f.jobs.Add(1)
	go f.runAsks()
}

func (f *Footprint) runAsks() {
	defer f.jobs.Done()
	for {
		waiting := f.SweepAsks(f.base)
		f.mu.Lock()
		if (waiting == 0 && !f.askAgain) || f.base.Err() != nil {
			f.askRunning = false
			f.mu.Unlock()
			return
		}
		f.askAgain = false
		f.mu.Unlock()
		select {
		case <-f.base.Done():
		case <-time.After(f.askPoll):
		}
	}
}

// SweepAsks makes one pass over the waiting asks and returns how many are
// still waiting after it. One pass at a time.
func (f *Footprint) SweepAsks(ctx context.Context) int {
	if f.data == nil || !f.askSweep.TryLock() {
		return 1 // another pass is running: keep going
	}
	defer f.askSweep.Unlock()
	waiting, err := f.data.FootprintAsks(ctx, "", "", contracts.AskWaiting)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("router: footprint: list waiting asks: %v", err)
			return 1 // try again shortly
		}
		return 0
	}
	now := f.now().UTC()
	left := 0
	for _, a := range waiting {
		if ctx.Err() != nil {
			return left
		}
		if a.Expired(now) {
			f.resolveAsk(ctx, a, contracts.AskNoReply, "", "", "")
			continue
		}
		if !f.settleAsk(ctx, a) {
			left++
		}
	}
	return left
}

// settleAsk looks for the asked session's first turn end (or crash) after
// the ask.
func (f *Footprint) settleAsk(ctx context.Context, a contracts.FootprintAskRecord) (done bool) {
	envs, err := f.data.Events(ctx, a.TurnSeq, a.SessionID, []string{string(contracts.TurnEnded), string(contracts.SessionCrashed)})
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("router: footprint: events for %s: %v", a.SessionID, err)
		}
		return false
	}
	sort.SliceStable(envs, func(i, j int) bool { return envs[i].Seq < envs[j].Seq })
	for _, env := range envs {
		switch env.Type {
		case contracts.SessionCrashed:
			reason := "it stopped unexpectedly"
			var p struct {
				Reason string `json:"reason"`
			}
			if json.Unmarshal(env.Payload, &p) == nil && strings.TrimSpace(p.Reason) != "" {
				reason += ": " + oneLineText(p.Reason, 120)
			}
			f.resolveAsk(ctx, a, contracts.AskFailed, "", "", reason)
			return true
		case contracts.TurnEnded:
			var p struct {
				Delta string `json:"delta"`
			}
			_ = json.Unmarshal(env.Payload, &p)
			return f.classifyTurn(ctx, a, p.Delta)
		}
	}
	return false
}

// classifyTurn is the fallback: the turn ended and no tool reply is
// recorded. An empty turn, no classifier, or an unclear reading is unclear
// ("read it in the session").
func (f *Footprint) classifyTurn(ctx context.Context, a contracts.FootprintAskRecord, delta string) bool {
	delta = strings.TrimSpace(delta)
	if delta == "" || f.classifier == nil {
		f.resolveAsk(ctx, a, contracts.AskUnclear, "", "", "")
		return true
	}
	answer, reason, err := f.classifier.Classify(ctx, a.Work, delta)
	if err != nil {
		if ctx.Err() != nil {
			return false // shutting down: a later sweep reads the turn again
		}
		log.Printf("router: footprint: classify reply for %s/%s: %v", a.Repo, a.BagKey, err)
		answer = ""
	}
	if !contracts.ValidReplyAnswer(answer) || strings.TrimSpace(reason) == "" {
		f.resolveAsk(ctx, a, contracts.AskUnclear, "", "", "")
		return true
	}
	f.resolveAsk(ctx, a, contracts.AskReplied, answer, reason, "")
	return true
}

// --- the plan ---

// applyAsks puts each card's ask state on the plan. The rule: an ask belongs
// to its bag key and shows only while that work is a card. A waiting ask
// past 30 minutes reads as no_reply even if nothing has swept it. An ask
// that isn't waiting whose work is no longer a card (kept, cleaned up, gone)
// is cleared so it can't reappear if the work comes back with new commits;
// a waiting one stays until it resolves.
func (f *Footprint) applyAsks(ctx context.Context, plan *contracts.FootprintPlan, snap contracts.Footprint) {
	if f.data == nil {
		return
	}
	asks, err := f.data.FootprintAsks(ctx, "", "", "")
	if err != nil {
		log.Printf("router: footprint: read asks: %v", err)
		return
	}
	if len(asks) == 0 {
		return
	}
	now := f.now().UTC()
	cards := map[[2]string]int{}
	for i, b := range plan.Bags {
		if b.Card != nil {
			cards[[2]string{b.Repo, b.Key}] = i
		}
	}
	complete := !snap.ScannedAt.IsZero() && !snap.Scanning
	for _, a := range asks {
		i, isCard := cards[[2]string{a.Repo, a.BagKey}]
		if isCard {
			st := a.FootprintAskState
			if st.Expired(now) {
				st.Status = contracts.AskNoReply
			}
			plan.Bags[i].Card.AskState = &st
			continue
		}
		if complete && a.Status != contracts.AskWaiting && snapshotHasRepo(snap, a.Repo) {
			if err := f.data.DeleteFootprintAsk(ctx, a.Repo, a.BagKey); err != nil && !errors.Is(err, dataclient.ErrNotFound) {
				log.Printf("router: footprint: clear ask %s/%s: %v", a.Repo, a.BagKey, err)
			}
		}
	}
}

func snapshotHasRepo(snap contracts.Footprint, path string) bool {
	for _, r := range snap.Repos {
		if r.Path == path {
			return true
		}
	}
	return false
}
