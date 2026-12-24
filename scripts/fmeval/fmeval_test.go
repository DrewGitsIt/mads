//go:build fm_eval

// Package fmeval drives real Mads Fast Model jobs through a fastmodel.Runner
// over each provider's hermetic provider.Completer, the way the Router's
// Dynamic backend does (fastmodel.NewDynamic + DynamicConfig{Provider}), and
// records how each one behaves: outcome, attempts, tool-use stops, latency,
// tokens and output.
//
// Run (real provider CLIs, real tokens):
//
//	go test -tags fm_eval -run TestFMEval -timeout 90m -v ./scripts/fmeval/
//
// FMEVAL_INPUTS (default /tmp/fmeval/inputs) holds the commit/land diffs,
// FMEVAL_OUT (default /tmp/fmeval) gets raw.jsonl, FMEVAL_PROVIDERS limits
// the providers (comma list), FMEVAL_HERMES_MODEL picks hermes's model.
//
// The job system prompts are read from the services' own source at run time
// (go/parser), so they are the real text, not copies. The output types,
// Validate methods, BuildSynthesisPrompt and cleanCommitDraft are internal
// to services/router and can't be imported; they are mirrored below
// verbatim.
package fmeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/sessionwt"
	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/agycli"
	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/codexcli"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/hermescli"
	"github.com/drewkidwell/mads/providers/provider"
)

const jobTimeout = 120 * time.Second

// ---- real system prompts, read from source ----

func constString(t *testing.T, file, name string) string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, s := range gd.Specs {
			vs := s.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if n.Name == name {
					v, err := evalString(vs.Values[i])
					if err != nil {
						t.Fatalf("%s in %s: %v", name, file, err)
					}
					return v
				}
			}
		}
	}
	t.Fatalf("const %s not found in %s", name, file)
	return ""
}

func evalString(e ast.Expr) (string, error) {
	switch x := e.(type) {
	case *ast.BasicLit:
		return strconv.Unquote(x.Value)
	case *ast.ParenExpr:
		return evalString(x.X)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", fmt.Errorf("unsupported op %v", x.Op)
		}
		a, err := evalString(x.X)
		if err != nil {
			return "", err
		}
		b, err := evalString(x.Y)
		return a + b, err
	}
	return "", fmt.Errorf("unsupported expr %T", e)
}

// ---- mirrored from services/router/internal/job (synthesis_prompt.go, title.go) ----

type SynthesisDraft struct {
	CreateTasks []DraftCreateTask `json:"create_tasks,omitempty"`
	AddNotes    []DraftAddNote    `json:"add_notes,omitempty"`
	UpdateTasks []DraftUpdateTask `json:"update_tasks,omitempty"`
}

type DraftCreateTask struct {
	Title              string `json:"title"`
	Description        string `json:"description,omitempty"`
	AcceptanceCriteria string `json:"acceptance_criteria,omitempty"`
	Scope              string `json:"scope,omitempty"`
}

type DraftAddNote struct {
	Type    contracts.NoteType `json:"type"`
	Content string             `json:"content"`
}

type DraftUpdateTask struct {
	Title              string `json:"title,omitempty"`
	Description        string `json:"description,omitempty"`
	AcceptanceCriteria string `json:"acceptance_criteria,omitempty"`
	Scope              string `json:"scope,omitempty"`
}

func (d *SynthesisDraft) Validate() error {
	var probs []string
	for i, t := range d.CreateTasks {
		if t.Title == "" {
			probs = append(probs, fmt.Sprintf("create_tasks[%d].title is required", i))
		}
	}
	for i, n := range d.AddNotes {
		if n.Content == "" {
			probs = append(probs, fmt.Sprintf("add_notes[%d].content is required", i))
		}
		if !validSynthesisNoteType(n.Type) {
			probs = append(probs, fmt.Sprintf("add_notes[%d].type %q is not a known note type", i, n.Type))
		}
	}
	if len(probs) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(probs, "; "))
}

func validSynthesisNoteType(t contracts.NoteType) bool {
	switch t {
	case contracts.NoteBlocker, contracts.NoteDecision, contracts.NoteContext,
		contracts.NoteRisk, contracts.NoteFollowUp, contracts.NoteObservation:
		return true
	default:
		return false
	}
}

const (
	maxTotalTokens      = 5800
	maxRecentTokens     = 3000
	maxCompressedTokens = 1000
	maxTaskListTokens   = 1000
	fullFidelityTurns   = 6
)

func truncateToTokens(s string, maxTokens int) string {
	maxChars := maxTokens * 4
	if len(s) <= maxChars {
		return s
	}
	return s[:maxChars] + "\n[truncated]"
}

func BuildSynthesisPrompt(turns []string, tasks []contracts.Task, activeTaskID string) string {
	recent := turns
	var older []string
	if len(recent) > fullFidelityTurns {
		older = recent[:len(recent)-fullFidelityTurns]
		recent = recent[len(recent)-fullFidelityTurns:]
	}
	recentText := truncateToTokens(strings.Join(recent, ""), maxRecentTokens)
	taskListText := truncateToTokens(renderTaskList(tasks, activeTaskID), maxTaskListTokens)
	var sb strings.Builder
	if len(older) > 0 {
		olderText := truncateToTokens(strings.Join(older, ""), maxCompressedTokens)
		sb.WriteString("Earlier in this session (condensed):\n")
		sb.WriteString(olderText)
		sb.WriteString("\n\n")
	}
	sb.WriteString("Most recent activity:\n")
	sb.WriteString(recentText)
	sb.WriteString("\n\nCurrent task list:\n")
	sb.WriteString(taskListText)
	return truncateToTokens(sb.String(), maxTotalTokens)
}

func renderTaskList(tasks []contracts.Task, activeTaskID string) string {
	if len(tasks) == 0 {
		return "(no tasks yet)"
	}
	var sb strings.Builder
	for _, t := range tasks {
		marker := ""
		if t.ID == activeTaskID {
			marker = " (active)"
		}
		fmt.Fprintf(&sb, "- [%s] %s: %s%s\n", t.ID, t.Status, t.Title, marker)
	}
	return sb.String()
}

type sessionTitleDraft struct {
	Title string `json:"title"`
}

func (d *sessionTitleDraft) Validate() error {
	if strings.TrimSpace(d.Title) == "" {
		return errors.New("title is required")
	}
	return nil
}

func cleanGeneratedTitle(s string) string {
	line := strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
	line = strings.TrimRight(line, ".!?,;: \t")
	if runes := []rune(line); len(runes) > 50 {
		line = strings.TrimSpace(string(runes[:50]))
	}
	return line
}

// mirrored from services/router/internal/api/worktree.go
func cleanCommitDraft(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		text = strings.TrimPrefix(text, "```")
		if nl := strings.IndexByte(text, '\n'); nl >= 0 && !strings.Contains(text[:nl], " ") {
			text = text[nl+1:]
		}
		text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	}
	return strings.Trim(strings.TrimSpace(text), "\"'`")
}

// ---- inputs ----

type evalJob struct {
	kind   string // commit_draft, land_draft, synthesis, title
	input  string
	system string
	prompt string
	text   bool // DoText
}

func readInput(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("input %s: %v", name, err)
	}
	return string(b)
}

func capDiff(diff string) (string, bool) {
	if len(diff) > sessionwt.DraftDiffLimit {
		return diff[:sessionwt.DraftDiffLimit], true
	}
	return diff, false
}

func buildJobs(t *testing.T, repo, inputs string) []evalJob {
	commitSys := constString(t, filepath.Join(repo, "services/router/internal/api/worktree.go"), "commitDraftSystem")
	landSys := constString(t, filepath.Join(repo, "services/router/internal/api/land.go"), "landDraftSystem")
	synthSys := constString(t, filepath.Join(repo, "services/router/internal/job/synthesis_prompt.go"), "synthesisSystemPrompt")
	titleSys := constString(t, filepath.Join(repo, "services/router/internal/job/title.go"), "sessionTitleSystem")

	var jobs []evalJob
	for _, sha := range []string{"f4599d89", "07b5d7cb", "ddf84a8b"} {
		files := strings.TrimSpace(readInput(t, inputs, "commit_"+sha+".files"))
		diff, truncated := capDiff(readInput(t, inputs, "commit_"+sha+".diff"))
		// worktree.go draftCommitMessage's prompt shape.
		prompt := "Files: " + files + "\n\n"
		if truncated {
			prompt += fmt.Sprintf("The diff below was cut at %d KB; describe the change from what is shown and the file list.\n\n", sessionwt.DraftDiffLimit>>10)
		}
		prompt += "Diff:\n" + diff
		jobs = append(jobs, evalJob{kind: "commit_draft", input: sha, system: commitSys, prompt: prompt, text: true})
	}
	for _, id := range []string{"b2fe8daa", "7ae4b2e8", "5f915040"} {
		subjects := strings.Split(strings.TrimSpace(readInput(t, inputs, "land_"+id+".subjects")), "\n")
		diff, truncated := capDiff(readInput(t, inputs, "land_"+id+".diff"))
		// land.go handleSessionLandDraft's prompt shape.
		prompt := "Commits on the branch, oldest first:\n- " + strings.Join(subjects, "\n- ") + "\n\n"
		if truncated {
			prompt += fmt.Sprintf("The diff below was cut at %d KB; describe the change from what is shown and the commits.\n\n", sessionwt.DraftDiffLimit>>10)
		}
		prompt += "Diff against the base:\n" + diff
		jobs = append(jobs, evalJob{kind: "land_draft", input: id, system: landSys, prompt: prompt, text: true})
	}
	for _, s := range synthesisInputs() {
		jobs = append(jobs, evalJob{kind: "synthesis", input: s.id, system: synthSys, prompt: BuildSynthesisPrompt(s.turns, s.tasks, s.active)})
	}
	for _, ti := range titleInputs() {
		jobs = append(jobs, evalJob{kind: "title", input: ti.id, system: titleSys, prompt: ti.delta})
	}
	return jobs
}

type synthInput struct {
	id     string
	turns  []string
	tasks  []contracts.Task
	active string
}

// Each turn is one turn_ended delta in synth/transcript.go's renderDelta
// shape: "user: "/"assistant: "/"tool: name path" lines.
func synthesisInputs() []synthInput {
	return []synthInput{
		{
			id: "s1_agy_ledger",
			turns: []string{
				"user: agy completions leave conversations behind when the call times out. Look at providers/acprpc/complete.go and providers/acprpc/ledger.go and fix it so a timed-out completion still gets cleaned.\n" +
					"tool: Read providers/acprpc/complete.go\n" +
					"tool: Read providers/acprpc/ledger.go\n" +
					"tool: Grep providers/acprpc\n" +
					"assistant: The cleanup in Engine.Complete only runs when `initialized` is true, and the ledger entry gets its id in onNew. On a timeout during session/new the entry has a cwd but no id, so the sweep falls back to listing sessions in the scratch cwd — but agy's `conversations list` doesn't print the cwd, so the sweep can never match it. That's the leak.\n",
				"user: ok. don't add a new agy subcommand, we only run `agy acp`, `agy login` and `agy conversations clean`. what are the options?\n" +
					"assistant: Two options: (A) record the id as soon as session/new returns even if the prompt never runs (already done) and, for the no-id case, accept the leak and log it; (B) parse agy's session/new partial response. (B) relies on undocumented wire behaviour. I'd go with A and add a test with the fake agent that hangs in session/new.\n",
				"user: go with A. also make sure `go test ./providers/acprpc/...` passes and run the agycli smoke.\n" +
					"tool: Edit providers/acprpc/complete.go\n" +
					"tool: Edit providers/acprpc/complete_test.go\n" +
					"tool: Bash go test ./providers/acprpc/... -run TestComplete -count=1\n" +
					"assistant: acprpc tests pass (TestCompleteTimeoutLedgersCwd is new). The agycli smoke needs a signed-in agy; `go test -tags smoke ./providers/agycli/ -run TestSmokeComplete` failed with `agy acp complete: no reply within 30s` twice in a row on this machine, so I couldn't verify the real path. The 30 s DefaultCompleteTimeout may be too tight for agy's cold start.\n",
			},
			tasks: []contracts.Task{
				{ID: "tsk_9f2a", Status: contracts.StatusInProgress, Title: "Clean up agy completion conversations after a timeout"},
				{ID: "tsk_77c1", Status: contracts.StatusDone, Title: "Ledger completions so a crash can't leak sessions"},
			},
			active: "tsk_9f2a",
		},
		{
			id: "s2_settings_footprint",
			turns: []string{
				"user: in Settings the Fast Model card should say what a provider's completion leaves behind. the router already has CompleteFootprint on each provider — surface it. see ui/src/features/settings/state/useFastModelStatus.ts and ui/src/router/fastModel.ts\n" +
					"tool: Read ui/src/router/fastModel.ts\n" +
					"tool: Read ui/src/features/settings/state/useFastModelStatus.ts\n" +
					"tool: Grep CompleteFootprint\n" +
					"tool: Read providers/provider/provider.go\n" +
					"assistant: The footprint isn't on the wire yet: GET /fastmodel/status returns provider, model and mode only. I'll add a `footprint` object (leaves_session, cleanup, unasked_tools, note) to contracts, fill it in the router from provider.CompleteFootprint when the provider implements it, and render one plain sentence under the provider picker.\n",
				"user: sounds right. keep the sentence short, no jargon like 'ACP'.\n" +
					"tool: Edit pkg/contracts/fastmodel.go\n" +
					"tool: Edit services/router/internal/api/fastmodel.go\n" +
					"tool: Edit ui/src/router/fastModel.ts\n" +
					"tool: Edit ui/src/features/settings/SettingsSurface.tsx\n" +
					"tool: Bash cd ui && npx vitest run src/features/settings\n" +
					"assistant: Done: hermes now shows \"Runs reads, searches and commands without asking; each one stops the call. Makes one extra model call per completion to title its session.\" claude-code shows nothing. vitest passes. I haven't updated pkg/contracts/testdata/event_types.json — the contract test didn't complain, but the TS types in ui/src/router are hand-written so they could drift from the Go struct.\n",
			},
		},
		{
			id: "s3_lint_red",
			turns: []string{
				"user: make lint is red on main again. fix it\n" +
					"tool: Bash make lint\n" +
					"assistant: golangci-lint reports 3 findings: errcheck in services/router/internal/api/land.go:65 (DoText usage ignored is fine, but `writeJSON` error unchecked elsewhere), unused param `ctx` in pkg/sessionwt/ops.go LandDraftInput's helper, and gofmt in pkg/contracts/event.go.\n",
				"tool: Edit pkg/contracts/event.go\n" +
					"tool: Edit pkg/sessionwt/ops.go\n" +
					"tool: Bash make lint\n" +
					"assistant: gofmt and unparam are fixed. The errcheck one is in writeJSON's callers across services/router/internal/api — 41 call sites. I'd rather add `//nolint:errcheck` at writeJSON's definition than touch all 41.\n",
				"user: no nolint. make writeJSON log its own error and return nothing.\n" +
					"tool: Edit services/router/internal/api/json.go\n" +
					"tool: Bash go build ./... && make lint && go test ./services/router/...\n" +
					"assistant: writeJSON now logs encode errors and returns nothing; lint is clean and router tests pass. CI's golangci-lint version (v2.6) is newer than the local one (v2.4) — the gofmt finding only showed up in CI, so local `make lint` can stay green while CI is red.\n",
			},
			tasks: []contracts.Task{
				{ID: "tsk_a01b", Status: contracts.StatusInProgress, Title: "Get make lint green on main"},
				{ID: "tsk_a01c", Status: contracts.StatusReady, Title: "Notifications: badge counts per device"},
			},
			active: "tsk_a01b",
		},
	}
}

type titleInput struct{ id, delta string }

func titleInputs() []titleInput {
	return []titleInput{
		{"t1_codex_timeout", "user: codex Fast Model calls time out after 60s on big diffs. look at providers/codexcli/complete.go completeTimeout and tell me if we should raise it\n" +
			"tool: Read providers/codexcli/complete.go\n" +
			"assistant: completeTimeout is 60 s for the whole call; measured turns were 1.9–3.8 s, so a 60 s cut means something else is wrong — likely the app-server waiting on an approval nobody answered. I'd look at the approval handler before raising the timeout.\n"},
		{"t2_dock_badge", "user: the dock badge shows 3 but nothing in the rail needs me. ui/src/platform/dockBadge.ts?\n" +
			"tool: Grep dockBadge ui/src\n" +
			"tool: Read ui/src/platform/dockBadge.ts\n" +
			"assistant: The badge counts sessions in Waiting on every device shown, including paired devices you've hidden. The rail filters hidden devices but the badge doesn't.\n"},
		{"t3_release", "user: cut v0.2.1: run scripts/release-gate.sh then scripts/build-release.sh\n" +
			"tool: Bash scripts/release-gate.sh\n" +
			"assistant: The release gate failed: check-migrations found migration 0042 edited after release. Stopping before build-release.sh.\n"},
	}
}

// ---- recording wrapper over a provider's Completer ----

type attemptRec struct {
	LatencyMS int64          `json:"latency_ms"`
	Text      string         `json:"text,omitempty"`
	Err       string         `json:"err,omitempty"`
	ToolUse   string         `json:"tool_use,omitempty"`
	Refused   *bool          `json:"refused,omitempty"`
	Usage     provider.Usage `json:"usage"`
}

type recorder struct {
	provider.Provider
	c provider.Completer

	mu       sync.Mutex
	attempts []attemptRec
}

func (r *recorder) Complete(ctx context.Context, req provider.CompleteRequest) (provider.CompleteResult, error) {
	start := time.Now()
	res, err := r.c.Complete(ctx, req)
	a := attemptRec{LatencyMS: time.Since(start).Milliseconds(), Text: res.Text, Usage: res.Usage}
	if err != nil {
		a.Err = err.Error()
		var tu *provider.CompleteToolUseError
		if errors.As(err, &tu) {
			a.ToolUse = tu.Tool
			ref := tu.Refused
			a.Refused = &ref
		}
	}
	r.mu.Lock()
	r.attempts = append(r.attempts, a)
	r.mu.Unlock()
	return res, err
}

func (r *recorder) take() []attemptRec {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.attempts
	r.attempts = nil
	return a
}

// ---- results ----

type result struct {
	Provider     string                  `json:"provider"`
	Model        string                  `json:"model"`
	Job          string                  `json:"job"`
	Input        string                  `json:"input"`
	PromptChars  int                     `json:"prompt_chars"`
	Outcome      fastmodel.Outcome       `json:"outcome"`
	Attempts     int                     `json:"attempts"`
	ToolUses     []fastmodel.ToolUseStop `json:"tool_uses"`
	LatencyMS    int64                   `json:"latency_ms"`
	InputTokens  int                     `json:"input_tokens"`
	OutputTokens int                     `json:"output_tokens"`
	CacheRead    int                     `json:"cache_read_tokens,omitempty"`
	CacheCreate  int                     `json:"cache_create_tokens,omitempty"`
	Output       string                  `json:"output,omitempty"` // cleaned, full
	Error        string                  `json:"error,omitempty"`
	PerAttempt   []attemptRec            `json:"per_attempt"`
}

type provSpec struct {
	name  string
	p     provider.Provider
	model string
}

func TestFMEval(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	inputs := envOr("FMEVAL_INPUTS", "/tmp/fmeval/inputs")
	out := envOr("FMEVAL_OUT", "/tmp/fmeval")
	state := filepath.Join(out, "state") // completion ledgers: never $MADS_HOME
	jobs := buildJobs(t, repo, inputs)

	hermesModel := envOr("FMEVAL_HERMES_MODEL", "")
	all := []provSpec{
		{"claude-code", claudecode.New(claudecode.Config{}), ""}, // DefaultCompleteModel (haiku)
		{"codex", codexcli.New(codexcli.Config{}), ""},           // DefaultCompleteModel
		{"antigravity", agycli.New(agycli.Config{StateDir: filepath.Join(state, "antigravity")}), "gemini-4-hydrogen-low"},
		{"hermes", hermescli.New(hermescli.Config{StateDir: filepath.Join(state, "hermes")}), hermesModel},
	}
	want := map[string]bool{}
	for _, n := range strings.Split(os.Getenv("FMEVAL_PROVIDERS"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			want[n] = true
		}
	}

	f, err := os.OpenFile(filepath.Join(out, "raw.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var fmu sync.Mutex
	write := func(r result) {
		b, _ := json.Marshal(r)
		fmu.Lock()
		defer fmu.Unlock()
		_, _ = f.Write(append(b, '\n'))
	}

	t.Run("providers", func(t *testing.T) {
		for _, ps := range all {
			if len(want) > 0 && !want[ps.name] {
				continue
			}
			ps := ps
			t.Run(ps.name, func(t *testing.T) {
				t.Parallel()
				c, ok := ps.p.(provider.Completer)
				if !ok {
					t.Fatalf("%s has no Completer", ps.name)
				}
				rec := &recorder{Provider: ps.p, c: c}
				// The Router's shape: NewDynamic over a resolve returning
				// provider mode with the configured Fast Model.
				runner := fastmodel.NewDynamic(func(context.Context) (fastmodel.DynamicConfig, error) {
					return fastmodel.DynamicConfig{Provider: rec, Model: ps.model}, nil
				})
				var last fastmodel.CallRecord
				runner.SetObserver(func(_ context.Context, cr fastmodel.CallRecord) { last = cr })
				for _, j := range jobs {
					ctx, cancel := context.WithTimeout(context.Background(), jobTimeout)
					var output string
					var err error
					switch {
					case j.text:
						var text string
						text, _, err = runner.DoText(ctx, fastmodel.Job{System: j.system, Prompt: j.prompt, Kind: j.kind})
						output = cleanCommitDraft(text)
					case j.kind == "synthesis":
						var d SynthesisDraft
						_, err = runner.Do(ctx, fastmodel.Job{System: j.system, Prompt: j.prompt, Kind: j.kind}, &d)
						if err == nil {
							b, _ := json.Marshal(d)
							output = string(b)
						}
					default:
						var d sessionTitleDraft
						_, err = runner.Do(ctx, fastmodel.Job{System: j.system, Prompt: j.prompt, Kind: j.kind}, &d)
						if err == nil {
							output = cleanGeneratedTitle(d.Title)
						}
					}
					cancel()
					atts := rec.take()
					r := result{
						Provider: ps.name, Model: last.Model, Job: j.kind, Input: j.input, PromptChars: len(j.prompt),
						Outcome: last.Outcome, Attempts: last.Attempts, ToolUses: last.ToolUses,
						LatencyMS: last.Latency.Milliseconds(), InputTokens: last.InputTokens, OutputTokens: last.OutputTokens,
						Output: output, PerAttempt: atts,
					}
					for _, a := range atts {
						r.CacheRead += a.Usage.CacheReadInputTokens
						r.CacheCreate += a.Usage.CacheCreationInputTokens
					}
					if err != nil {
						r.Error = err.Error()
					}
					// DoText returns a tool-free empty reply as OK; the
					// handlers treat an empty cleaned message as a failure.
					if r.Outcome == fastmodel.OutcomeOK && strings.TrimSpace(output) == "" {
						r.Outcome = fastmodel.OutcomeUnusableOutput
						r.Error = "empty output after cleaning"
					}
					write(r)
					t.Logf("%s %s %s: %s attempts=%d tools=%v %dms in=%d out=%d err=%s",
						ps.name, j.kind, j.input, r.Outcome, r.Attempts, r.ToolUses, r.LatencyMS, r.InputTokens, r.OutputTokens, trunc(r.Error, 200))
				}
			})
		}
	})
	acprpc.WaitCompleteCleanups()
}

// TestFMEvalModels lists each ACP provider's discoverable models.
func TestFMEvalModels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h := hermescli.New(hermescli.Config{StateDir: "/tmp/fmeval/state/hermes"})
	ms, err := h.Models(ctx)
	t.Logf("hermes models err=%v", err)
	for _, m := range ms {
		t.Logf("hermes %s %q default=%v", m.ID, m.Name, m.Default)
	}
	acprpc.WaitCompleteCleanups()
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
