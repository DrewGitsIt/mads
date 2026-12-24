package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/sessionwt"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/services/router/internal/gitstate"
)

// The session's Commit and Land actions (docs/SESSION-WORKTREES-DESIGN.md
// D3, D5, D6):
//
//	GET  /sessions/{id}/worktree      status: files, counts, Land's blocker
//	POST /sessions/{id}/worktree/refresh  recompute git state (counts, repos, change set)
//	POST /sessions/{id}/commit        commit session files
//	POST /sessions/{id}/commit/undo   take the last Commit back
//	POST /sessions/{id}/commit/draft  Fast Model commit message
//	POST /sessions/{id}/land          land the session branch into its base
//
// With a live child, status, commit, undo and land go to it: only it knows
// whether the agent is mid-turn, and it holds the user's messages back
// while a Land runs. With none, the Router runs the same sessionwt.Ops
// itself: commit, undo and land holding the session's wake lock so nothing
// can start the child (and an agent turn) underneath them, and waiting only
// briefly for git's locks (routerLockWait); status, read-only, without it.
// Either way the bodies are the
// contracts.* shapes; the active-pipeline gate is the Router's to add,
// since only its supervisor knows. Drafting needs no live state and always
// runs here, where the Fast Model is.

// routerLockWait bounds how long a Router-direct Commit, Undo or Land
// waits for the session's or the repo's lock. It runs holding the
// session's wake lock, so a long wait (a pipeline merge, another session's
// Land running its git) would hold up waking the session too; past this it
// refuses "locked" and the user tries again.
const routerLockWait = 5 * time.Second

// worktreeOps is sessionwt.Ops over the Router's own Data Service client:
// the inactive-session path.
func (s *server) worktreeOps() sessionwt.Ops {
	return sessionwt.Ops{Store: s.data, LockWait: routerLockWait, Home: s.home}
}

// worktreeRoute runs a worktree route against the live child when there is
// one, else directly under the session's wake lock, re-checking for a
// child once it holds the lock.
func (s *server) worktreeRoute(w http.ResponseWriter, r *http.Request, live func(addr string), direct func()) {
	id := r.PathValue("id")
	if _, err := s.data.Session(r.Context(), id); err != nil {
		writeError(w, err) // 404 before anything else
		return
	}
	if addr, ok := s.sup.SessionAddr(id); ok {
		live(addr)
		return
	}
	unlock := s.lockWake(id)
	if addr, ok := s.sup.SessionAddr(id); ok {
		unlock()
		live(addr)
		return
	}
	defer unlock()
	direct()
}

// childPath is a child route with the Router's pipeline gate attached.
func (s *server) childPath(id, path string) string {
	if s.sup.HasPipeline(id) {
		return path + "?pipeline=1"
	}
	return path
}

// withRepo adds a repo query parameter to a child path (childPath's or a
// bare one), when there is one.
func withRepo(path, repo string) string {
	if repo == "" {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "repo=" + url.QueryEscape(repo)
}

// handleSessionWorktree is the session's worktree status, plus what only
// the Router knows: who else works in the folder, and whether a pipeline
// run is active — either keeps the folder through a delete.
//
// Read-only and lock-free, so it takes no wake lock: git status on a large
// checkout can take seconds, and a wake shouldn't wait on it. A child
// starting meanwhile is harmless — the answer is a snapshot either way.
func (s *server) handleSessionWorktree(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.data.Session(r.Context(), id); err != nil {
		writeError(w, err) // 404 before anything else
		return
	}
	repo := r.URL.Query().Get("repo")
	if addr, ok := s.sup.SessionAddr(id); ok {
		status, raw, err := callChild(r.Context(), addr, http.MethodGet, withRepo(s.childPath(id, "/worktree"), repo), nil)
		if err != nil {
			writeErrMsg(w, http.StatusBadGateway, "session child: ", err)
			return
		}
		if status == http.StatusOK {
			raw = s.withFolderKeepers(r.Context(), id, raw)
		}
		writeRaw(w, status, raw)
		return
	}
	st, err := s.worktreeOps().Status(r.Context(), id, repo, sessionwt.Gates{Pipeline: s.sup.HasPipeline(id)})
	if errors.Is(err, sessionwt.ErrUnknownRepo) {
		writeErrMsg(w, http.StatusNotFound, "worktree status: ", err)
		return
	}
	if err != nil {
		writeErrMsg(w, http.StatusInternalServerError, "worktree status: ", err)
		return
	}
	raw, err := json.Marshal(st)
	if err != nil {
		writeErrMsg(w, http.StatusInternalServerError, "worktree status: ", err)
		return
	}
	writeRaw(w, http.StatusOK, s.withFolderKeepers(r.Context(), id, raw))
}

// handleSessionWorktreeRefresh asks for some of the session's git state
// to be recomputed (docs/GIT-STATE-DESIGN.md): 202 at once, the end
// announced as session.git_state_updated (and new counts arriving as
// session.updated). Without a body — a window opening the session or
// regaining focus, for a commit, merge or edit made outside mads — it is
// the header counts (D4) and repo facts, and the change set against
// session start when the kept one is older than 30 s. With one,
// refreshRequest says which parts (a window's first read of a change set;
// its Retry). The recount runs in the gitstate service, routed by recount.
func (s *server) handleSessionWorktreeRefresh(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		writeErrMsg(w, http.StatusBadRequest, "worktree refresh: ", err)
		return
	}
	var req refreshRequest
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
			return
		}
	}
	ask, err := req.ask()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if _, err := s.data.Session(r.Context(), id); err != nil {
		writeError(w, err)
		return
	}
	if len(ask.Parts) == 0 {
		s.gitState.Refresh(id)
	} else {
		s.gitState.Revalidate(id, ask)
	}
	w.WriteHeader(http.StatusAccepted)
}

// refreshRequest is POST /worktree/refresh's optional body: the parts to
// recompute ("repos", "changeset", "counts"), the change set's baseline
// (vs, as GET /changeset's; empty: session start), and max_age_ms, a kept
// answer computed within which is left as is (0 or absent: recompute).
// No parts: the bodiless refresh.
type refreshRequest struct {
	Parts    []string `json:"parts"`
	VS       string   `json:"vs"`
	MaxAgeMS int64    `json:"max_age_ms"`
}

func (q refreshRequest) ask() (gitstate.Ask, error) {
	for _, p := range q.Parts {
		switch p {
		case contracts.GitPartRepos, contracts.GitPartChangeSet, contracts.GitPartCounts:
		default:
			return gitstate.Ask{}, fmt.Errorf("unknown part %q (want repos, changeset or counts)", p)
		}
	}
	vs, ok := normalizeBaseline(q.VS)
	if !ok {
		return gitstate.Ask{}, fmt.Errorf("unknown baseline %q", q.VS)
	}
	if q.MaxAgeMS < 0 {
		return gitstate.Ask{}, errors.New("max_age_ms must not be negative")
	}
	return gitstate.Ask{Parts: q.Parts, Baseline: vs, MaxAge: time.Duration(q.MaxAgeMS) * time.Millisecond}, nil
}

// recount recounts the session's header counts and publishes them. With a
// live child it asks the child, whose recount is the coalesced one turn
// ends use: a recount beside a turn-end recount joins it instead of
// running a second git status over the same repos. The Router recounts
// itself when there is no child, or when the child can't (one started
// before it had the route, or shutting down). No wake lock, like status.
func (s *server) recount(ctx context.Context, id string) error {
	if addr, ok := s.sup.SessionAddr(id); ok {
		status, _, err := callChild(ctx, addr, http.MethodPost, "/worktree/refresh", nil)
		if err == nil && status >= 200 && status < 300 {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || status != http.StatusNotFound && status != http.StatusMethodNotAllowed && status != http.StatusServiceUnavailable {
			log.Printf("worktree refresh: session %s child: status %d, %v; recounting in the Router", id, status, err)
		}
	}
	return s.worktreeOps().Recount(ctx, id)
}

// inPlaceOwnerDetail replaces the not_isolated refusal's "your checkout"
// wording for a session working in another session's worktree.
const inPlaceOwnerDetail = "This session works in another session's worktree, on that session's branch, so it has nothing of its own to land. Commit is all it needs."

// withFolderKeepers adds shared_with and pipeline_running to a worktree
// status body, and for a session working in another session's worktree its
// owner_session (with the not_isolated refusal reworded to match). Added
// into the body as sent, so nothing the child said is lost in a round trip
// through the Router's types; a body it can't read goes out unchanged.
func (s *server) withFolderKeepers(ctx context.Context, id string, raw []byte) []byte {
	sess, err := s.data.Session(ctx, id)
	if err != nil {
		return raw
	}
	tenants, pipeline := s.folderKeepers(ctx, sess)
	owner := s.inPlaceOwner(ctx, sess)
	if len(tenants) == 0 && !pipeline && owner == nil {
		return raw
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		return raw
	}
	if len(tenants) > 0 {
		body["shared_with"], _ = json.Marshal(tenants)
	}
	if pipeline {
		body["pipeline_running"] = json.RawMessage("true")
	}
	if owner != nil {
		body["owner_session"], _ = json.Marshal(owner)
		var refusal contracts.LandRefusal
		if json.Unmarshal(body["land_blocked"], &refusal) == nil && refusal.Reason == contracts.LandNotIsolated {
			refusal.Detail = inPlaceOwnerDetail
			body["land_blocked"], _ = json.Marshal(refusal)
		}
	}
	out, err := json.Marshal(body)
	if err != nil {
		return raw
	}
	return out
}

// folderKeepers is what still works in sess's worktree folder besides sess
// itself: other sessions whose Dir or Cwd is inside it (a linked session
// joins its counterpart's folder at start, validateStagedLinks), and a
// pipeline run for sess, which merges its tasks there. Either one means the
// folder and branch must outlive sess's delete. A failed session listing
// counts as a tenant, so a Data Service blip never costs anyone a folder.
func (s *server) folderKeepers(ctx context.Context, sess contracts.Session) (tenants []contracts.WorktreeTenant, pipeline bool) {
	pipeline = s.sup.HasPipeline(sess.ID)
	if sess.WorktreeDir == "" {
		return nil, pipeline
	}
	all, err := s.data.Sessions(ctx, "")
	if err != nil {
		log.Printf("router: list sessions for %s's folder: %v", sess.ID, err)
		return []contracts.WorktreeTenant{{Name: "another session"}}, pipeline
	}
	for _, o := range all {
		if o.ID == sess.ID {
			continue
		}
		if within(sess.WorktreeDir, o.Dir) || within(sess.WorktreeDir, o.Cwd) {
			tenants = append(tenants, contracts.WorktreeTenant{ID: o.ID, Name: o.Name})
		}
	}
	return tenants, pipeline
}

// inPlaceOwner is the session whose worktree sess works in, for a session
// working in place (no worktree of its own): read off the branch its folder
// has checked out, so it holds whichever way the folder was chosen.
func (s *server) inPlaceOwner(ctx context.Context, sess contracts.Session) *contracts.WorktreeTenant {
	if sess.WorktreeBranch != "" || sess.Dir == "" || !filepath.IsAbs(sess.Dir) {
		return nil
	}
	branch, err := sessionwt.CurrentBranch(ctx, sess.Dir)
	if err != nil {
		return nil
	}
	return s.branchOwner(ctx, branch, sess.ID)
}

// within reports whether p is root or below it.
func within(root, p string) bool {
	if p == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// handleSessionCommit commits session files. An empty message is drafted
// by the Fast Model first when Config.AutoCommitMessages is on (the
// header's one-click path, which also leaves paths empty: every session
// file), else refused; drafted comes back true on the result.
func (s *server) handleSessionCommit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req contracts.CommitRequest
	if !decode(w, r, &req) {
		return
	}
	drafted := false
	if strings.TrimSpace(req.Message) == "" {
		cfg, err := s.data.Config(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		if !cfg.AutoCommitMessages {
			writeCommitRefusal(w, &sessionwt.CommitRefusal{Body: contracts.CommitError{
				Code: contracts.CommitMessageRequired, Error: "A commit message is required.", Selection: req.Paths,
			}})
			return
		}
		msg, _, err := s.draftCommitMessage(r.Context(), id, req.Repo, req.Paths)
		if err != nil {
			writeCommitRefusal(w, err)
			return
		}
		req.Message, drafted = msg, true
	}
	req.Drafted = drafted // the Router's word, never the client's
	s.worktreeRoute(w, r, func(addr string) {
		status, raw, err := callChild(r.Context(), addr, http.MethodPost, "/commit", req)
		if err != nil {
			writeErrMsg(w, http.StatusBadGateway, "commit: ", err)
			return
		}
		if status == http.StatusOK && drafted {
			var res contracts.CommitResult
			if json.Unmarshal(raw, &res) == nil {
				res.Drafted = true
				writeJSON(w, status, res)
				return
			}
		}
		writeRaw(w, status, raw)
	}, func() {
		res, err := s.worktreeOps().Commit(context.WithoutCancel(r.Context()), id, req)
		if err != nil {
			writeCommitRefusal(w, err)
			return
		}
		res.Drafted = drafted
		writeJSON(w, http.StatusOK, res)
	})
}

func (s *server) handleSessionUndoCommit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req contracts.UndoCommitRequest
	if !decode(w, r, &req) {
		return
	}
	s.worktreeRoute(w, r, func(addr string) {
		s.forwardToChild(w, r, addr, http.MethodPost, "/commit/undo", req)
	}, func() {
		res, err := s.worktreeOps().Undo(context.WithoutCancel(r.Context()), id, req.Repo, req.Hash)
		if err != nil {
			writeErrMsg(w, http.StatusInternalServerError, "undo commit: ", err)
			return
		}
		writeJSON(w, sessionwt.UndoStatus(res), res)
	})
}

// handleSessionLand answers 200 for landed, conflicted and refused alike —
// each is a card — and an error status only for something unexpected. It
// runs to the end even if the request goes away.
func (s *server) handleSessionLand(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req contracts.LandRequest
	if !decode(w, r, &req) {
		return
	}
	sess, err := s.data.Session(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	// A Land rewrites a worktree, which another session's agent may be
	// working in: only the Router sees across sessions (D12).
	if g := s.pushGates(r.Context(), sess); g.Busy {
		writeJSON(w, http.StatusOK, contracts.LandResult{Outcome: contracts.LandRefused, Reason: contracts.LandBusy,
			Detail: "An agent is working in this session's repos. Land when it finishes its turn."})
		return
	}
	s.worktreeRoute(w, r, func(addr string) {
		s.forwardToChild(w, r, addr, http.MethodPost, s.childPath(id, "/land"), req)
	}, func() {
		res, err := s.worktreeOps().Land(context.WithoutCancel(r.Context()), id, req, sessionwt.Gates{Pipeline: s.sup.HasPipeline(id)})
		if err != nil {
			writeErrMsg(w, http.StatusInternalServerError, "land: ", err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
}

// handleSessionCommitDraft has the Fast Model draft a commit message for
// the selected session files (all of them when none are given).
func (s *server) handleSessionCommitDraft(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req contracts.CommitDraftRequest
	if !decode(w, r, &req) {
		return
	}
	if _, err := s.data.Session(r.Context(), id); err != nil {
		writeError(w, err)
		return
	}
	msg, truncated, err := s.draftCommitMessage(r.Context(), id, req.Repo, req.Paths)
	if err != nil {
		writeCommitRefusal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, contracts.CommitDraft{Message: msg, Truncated: truncated})
}

const commitDraftSystem = `You write git commit messages. Reply with the message only: a subject line of at most 72 characters in the imperative mood ("Add", "Fix", not "Added"), then, only if the change needs explaining, a blank line and a short body wrapped at 72 columns saying why. No code fences, no quotes, no trailers, no preamble.`

// draftCommitMessage asks the Fast Model for a commit message describing
// the diff of the given session files, validated exactly as Commit would
// validate them. The diff is capped (sessionwt.DraftDiffLimit) and the
// prompt says when it was cut. Failures are *sessionwt.CommitRefusal:
// no_fast_model when none is configured, draft_failed when it answered
// unusably.
func (s *server) draftCommitMessage(ctx context.Context, id, repo string, paths []string) (msg string, truncated bool, err error) {
	folder, files, err := s.worktreeOps().SelectForDraft(ctx, id, repo, paths)
	if err != nil {
		return "", false, err
	}
	diff, truncated, err := sessionwt.DraftDiff(ctx, folder, files, sessionwt.DraftDiffLimit)
	if err != nil {
		return "", false, err
	}
	fm := s.jobs.FastModel()
	if fm == nil {
		return "", false, &sessionwt.CommitRefusal{Body: contracts.CommitError{
			Code: contracts.CommitNoFastModel, Error: "No Fast Model is configured to write commit messages.",
		}}
	}
	prompt := "Files: " + strings.Join(files, ", ") + "\n\n"
	if truncated {
		prompt += fmt.Sprintf("The diff below was cut at %d KB; describe the change from what is shown and the file list.\n\n", sessionwt.DraftDiffLimit>>10)
	}
	prompt += "Diff:\n" + diff
	text, _, err := fm.DoText(fastmodel.WithScope(ctx, fastmodel.Scope{SessionID: id}), fastmodel.Job{System: commitDraftSystem, Prompt: prompt, Kind: "commit_draft"})
	if errors.Is(err, fastmodel.ErrBackendUnconfigured) {
		return "", false, &sessionwt.CommitRefusal{Body: contracts.CommitError{
			Code: contracts.CommitNoFastModel, Error: "No Fast Model is configured to write commit messages.",
		}}
	}
	if msg = cleanCommitDraft(text); err != nil || msg == "" {
		detail := "the Fast Model returned an empty message"
		if err != nil {
			detail = err.Error()
		}
		return "", false, &sessionwt.CommitRefusal{Body: contracts.CommitError{
			Code: contracts.CommitDraftFailed, Error: "The Fast Model couldn't draft a message.", Detail: detail,
		}}
	}
	return msg, truncated, nil
}

// cleanCommitDraft strips what models wrap messages in anyway: code fences
// and surrounding quotes.
func cleanCommitDraft(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		text = strings.TrimPrefix(text, "```")
		if nl := strings.IndexByte(text, '\n'); nl >= 0 && !strings.Contains(text[:nl], " ") {
			text = text[nl+1:] // a language tag
		}
		text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	}
	return strings.Trim(strings.TrimSpace(text), "\"'`")
}

func writeCommitRefusal(w http.ResponseWriter, err error) {
	var refusal *sessionwt.CommitRefusal
	if errors.As(err, &refusal) {
		writeJSON(w, refusal.HTTPStatus(), refusal.Body)
		return
	}
	writeErrMsg(w, http.StatusInternalServerError, "commit: ", err)
}

// forwardToChild sends body (nil for none) to the child and writes its
// answer back unchanged.
func (s *server) forwardToChild(w http.ResponseWriter, r *http.Request, addr, method, path string, body any) {
	status, raw, err := callChild(r.Context(), addr, method, path, body)
	if err != nil {
		writeErrMsg(w, http.StatusBadGateway, "session child: ", err)
		return
	}
	writeRaw(w, status, raw)
}

// callChild makes one JSON request to a session child. Mutations are sent
// without the caller's cancellation: the child finishes a Commit or Land
// whatever happens to the request, and its events say how it went.
func callChild(ctx context.Context, addr, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(raw)
		ctx = context.WithoutCancel(ctx)
	}
	req, err := http.NewRequestWithContext(ctx, method, childsock.URL(addr, path), rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := childsock.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, err
}

func writeRaw(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
