package job

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/provider"
)

// fakeBackend is the fake FastModel transport: no real model is ever called.
// reply picks the answer per prompt; every prompt is recorded.
type fakeBackend struct {
	mu      sync.Mutex
	prompts []string
	reply   func(prompt string) string
	block   chan struct{} // when set, Complete waits on it
	started chan struct{}
}

func (f *fakeBackend) Complete(_ context.Context, _, prompt, _ string) (string, provider.Usage, error) {
	f.mu.Lock()
	f.prompts = append(f.prompts, prompt)
	f.mu.Unlock()
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.block != nil {
		<-f.block
	}
	return f.reply(prompt), provider.Usage{Model: "fake-fast"}, nil
}

func (f *fakeBackend) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

func goodReply(string) string {
	return `{"name":"Sign in from any device","answer":"mostly","evidence":"Main already asks one question per card."}`
}

type memStore struct {
	mu   sync.Mutex
	puts []contracts.FootprintBagCheck
}

func (m *memStore) PutFootprintCheck(_ context.Context, c contracts.FootprintBagCheck) (contracts.FootprintBagCheck, error) {
	if v := c.Validate(); v != nil {
		return c, v
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts = append(m.puts, c)
	return c, nil
}

func (m *memStore) all() []contracts.FootprintBagCheck {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]contracts.FootprintBagCheck(nil), m.puts...)
}

func newChecker(be *fakeBackend, st *memStore) *FootprintChecker {
	c := NewFootprintChecker(fastmodel.NewWithBackend(be, fastmodel.Config{Model: "fake-fast"}), st)
	c.evidence = func(context.Context, string, string, map[string]string) (footprint.Evidence, error) {
		return footprint.Evidence{
			Subjects: []string{"Add the synthesis view"}, DiffStat: " view.go | 10 +++++\n 1 file changed",
			Files: []footprint.FileEvidence{{Path: "view.go", Status: footprint.FileChanged, Hunk: "-old\n+new"}},
		}, nil
	}
	return c
}

const testSHA = "1111111111111111111111111111111111111111"

// stub builds a plan and snapshot of t2 bags (idle days ago, oldest first
// when days is largest) in one repo.
func stub(idle map[string]int, mutate func(*contracts.FootprintBag)) (contracts.FootprintPlan, contracts.Footprint) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	var plan contracts.FootprintPlan
	for key, days := range idle {
		b := contracts.FootprintBag{
			Key: key, Repo: "/repo", Members: []string{"/repo#" + key}, Tips: map[string]string{key: testSHA},
			UntouchedSince: now.Add(-time.Duration(days) * 24 * time.Hour), Tier: contracts.TierT2,
			Owner: contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionName: "Remote mads access research"},
		}
		if mutate != nil {
			mutate(&b)
		}
		plan.Bags = append(plan.Bags, b)
	}
	snap := contracts.Footprint{Repos: []contracts.FootprintRepo{{Path: "/repo", Name: "repo", Central: contracts.FootprintCentral{Ref: "main", SHA: testSHA}}}}
	return plan, snap
}

func promptsRoots(be *fakeBackend) []string {
	var out []string
	be.mu.Lock()
	defer be.mu.Unlock()
	for _, p := range be.prompts {
		i := strings.Index(p, "Root branch: ")
		rest := p[i+len("Root branch: "):]
		out = append(out, rest[:strings.Index(rest, " ")])
	}
	return out
}

func TestFootprintCheckPicksTenOldestIdleFirst(t *testing.T) {
	idle := map[string]int{}
	for i := 1; i <= 15; i++ {
		idle[fmt.Sprintf("b%02d", i)] = i // b15 is idle longest
	}
	idle["unknown"] = 0
	plan, snap := stub(idle, nil)
	for i := range plan.Bags {
		if plan.Bags[i].Key == "unknown" {
			plan.Bags[i].UntouchedSince = time.Time{}
		}
	}
	be := &fakeBackend{reply: goodReply}
	st := &memStore{}
	res, err := newChecker(be, st).Run(context.Background(), plan, snap)
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidates != 16 || res.Checked != 10 || be.calls() != 10 || len(st.all()) != 10 {
		t.Fatalf("res %+v, %d calls, %d puts; want 16 candidates and exactly 10 checked", res, be.calls(), len(st.all()))
	}
	got := promptsRoots(be)
	for i, want := range []string{"b15", "b14", "b13", "b12", "b11", "b10", "b09", "b08", "b07", "b06"} {
		if got[i] != want {
			t.Fatalf("order = %v, want oldest-idle first (unknown idle last)", got)
		}
	}
}

func TestFootprintCheckSelection(t *testing.T) {
	plan, snap := stub(map[string]int{"named": 5, "unnamed": 4, "answered": 3, "needs": 2, "namedneeds": 1, "absent": 9, "t1": 8}, func(b *contracts.FootprintBag) {
		switch b.Key {
		case "named":
			b.Name = "Already named"
		case "answered":
			b.Tier, b.Name = contracts.TierCard, "Answered"
			b.Card = &contracts.FootprintCard{Kind: contracts.CardInMain, Answer: contracts.AnswerYes}
		case "needs":
			b.Tier = contracts.TierCard
			b.Card = &contracts.FootprintCard{Kind: contracts.CardInMain, NeedsCheck: true}
		case "namedneeds":
			b.Tier, b.Name = contracts.TierCard, "Named"
			b.Card = &contracts.FootprintCard{Kind: contracts.CardInMain, NeedsCheck: true}
		case "absent":
			b.Tier = contracts.TierAbsent
		case "t1":
			b.Tier = contracts.TierT1
		}
	})
	be := &fakeBackend{reply: goodReply}
	st := &memStore{}
	if _, err := newChecker(be, st).Run(context.Background(), plan, snap); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(promptsRoots(be), ","); got != "unnamed,needs,namedneeds" {
		t.Fatalf("asked about %s; want unnamed (name), needs (name+answer), namedneeds (answer only)", got)
	}
	by := map[string]contracts.FootprintBagCheck{}
	for _, c := range st.all() {
		by[c.BagKey] = c
	}
	if c := by["unnamed"]; c.Name == "" || c.Answer != "" {
		t.Errorf("name-only check stored an answer: %+v", c)
	}
	if c := by["needs"]; c.Name == "" || c.Answer != contracts.AnswerMostly || c.Evidence == "" {
		t.Errorf("full check: %+v", c)
	}
	if c := by["namedneeds"]; c.Name != "Named" || c.Answer == "" {
		t.Errorf("answer-only check must keep the existing name: %+v", c)
	}
	if c := by["needs"]; c.TipsHash != contracts.TipsHash(map[string]string{"needs": testSHA}) || c.CentralSHA != testSHA || c.Model != "fake-fast" {
		t.Errorf("cache key fields: %+v", c)
	}
}

func TestFootprintCheckRejectsInvalidOutput(t *testing.T) {
	needsAnswer := func(b *contracts.FootprintBag) {
		b.Tier = contracts.TierCard
		b.Card = &contracts.FootprintCard{Kind: contracts.CardInMain, NeedsCheck: true}
	}
	for name, reply := range map[string]string{
		"bad enum":         `{"name":"Sign in","answer":"maybe","evidence":"x"}`,
		"path in name":     `{"name":"Edit services/router/footprint.go","answer":"yes","evidence":"x"}`,
		"file name":        `{"name":"Rework footprint.go","answer":"yes","evidence":"x"}`,
		"identifier":       `{"name":"Fix build_plan flow","answer":"yes","evidence":"x"}`,
		"too many words":   `{"name":"one two three four five six seven eight nine","answer":"yes","evidence":"x"}`,
		"long evidence":    `{"name":"Sign in","answer":"yes","evidence":"` + strings.Repeat("a", 141) + `"}`,
		"path in evidence": `{"name":"Sign in","answer":"yes","evidence":"Main has pkg/footprint/plan.go already"}`,
		"no evidence":      `{"name":"Sign in","answer":"yes"}`,
		"not json":         `I think it is mostly there.`,
	} {
		t.Run(name, func(t *testing.T) {
			plan, snap := stub(map[string]int{"w": 3}, needsAnswer)
			be := &fakeBackend{reply: func(string) string { return reply }}
			st := &memStore{}
			res, err := newChecker(be, st).Run(context.Background(), plan, snap)
			if err != nil || len(st.all()) != 0 || res.Invalid != 1 || res.Checked != 0 {
				t.Fatalf("err %v res %+v puts %d: invalid output must not be cached", err, res, len(st.all()))
			}
		})
	}
}

func TestFootprintCheckInvalidRetriesWithFeedbackThenStopsHogging(t *testing.T) {
	plan, snap := stub(map[string]int{"stubborn": 30, "fine": 1}, nil)
	be := &fakeBackend{reply: func(p string) string {
		if strings.Contains(p, "Root branch: stubborn") {
			return `{"name":"Edit plan.go"}`
		}
		return goodReply(p)
	}}
	st := &memStore{}
	c := newChecker(be, st)
	if _, err := c.Run(context.Background(), plan, snap); err != nil {
		t.Fatal(err)
	}
	// 3 attempts for stubborn (the retries carry the validation message), 1 for fine.
	if be.calls() != 4 || !strings.Contains(be.prompts[1], "could not be used") {
		t.Fatalf("calls %d; want 3 attempts with feedback then 1", be.calls())
	}
	if len(st.all()) != 1 || st.all()[0].BagKey != "fine" {
		t.Fatalf("puts %+v", st.all())
	}
	// A second failing sweep, then the memo skips it: only a changed state asks again.
	_, _ = c.Run(context.Background(), plan, snap)
	stubborn := func() (n int) {
		for _, r := range promptsRoots(be) {
			if r == "stubborn" {
				n++
			}
		}
		return n
	}
	before := stubborn()
	_, _ = c.Run(context.Background(), plan, snap)
	if stubborn() != before {
		t.Errorf("stubborn bag asked again after %d failed sweeps", footprintCheckFailLimit)
	}
	plan.Bags[0].Tips = map[string]string{plan.Bags[0].Key: strings.Repeat("2", 40)}
	plan.Bags[1].Tips = map[string]string{plan.Bags[1].Key: strings.Repeat("2", 40)}
	_, _ = c.Run(context.Background(), plan, snap)
	if stubborn() == before {
		t.Error("changed tips must be asked again")
	}
}

func TestFootprintCheckNoFastModelConfigured(t *testing.T) {
	plan, snap := stub(map[string]int{"a": 1, "b": 2}, nil)
	st := &memStore{}
	dyn := fastmodel.NewDynamic(func(context.Context) (fastmodel.DynamicConfig, error) { return fastmodel.DynamicConfig{}, nil })
	for name, fm := range map[string]*fastmodel.Runner{"unconfigured": dyn, "nil": nil} {
		c := NewFootprintChecker(fm, st)
		c.evidence = func(context.Context, string, string, map[string]string) (footprint.Evidence, error) {
			return footprint.Evidence{}, nil
		}
		res, err := c.Run(context.Background(), plan, snap)
		if err != nil || !res.Skipped || res.Checked != 0 || len(st.all()) != 0 {
			t.Errorf("%s: res %+v err %v puts %d; want a silent skip", name, res, err, len(st.all()))
		}
	}
	var nilChecker *FootprintChecker
	if _, err := nilChecker.Run(context.Background(), plan, snap); err != nil {
		t.Error(err)
	}
}

func TestFootprintCheckOneRunAtATime(t *testing.T) {
	plan, snap := stub(map[string]int{"a": 1}, nil)
	be := &fakeBackend{reply: goodReply, block: make(chan struct{}), started: make(chan struct{}, 4)}
	c := newChecker(be, &memStore{})
	done := make(chan FootprintCheckResult)
	go func() {
		r, _ := c.Run(context.Background(), plan, snap)
		done <- r
	}()
	<-be.started
	res, err := c.Run(context.Background(), plan, snap)
	if err != nil || !res.Skipped {
		t.Fatalf("second run: %+v %v; want skipped while one is in flight", res, err)
	}
	close(be.block)
	if r := <-done; r.Checked != 1 {
		t.Fatalf("first run: %+v", r)
	}
	if be.calls() != 1 {
		t.Fatalf("calls = %d", be.calls())
	}
}

func TestFootprintCheckPromptIsBoundedAndClean(t *testing.T) {
	t.Setenv("MADS_FAKE_SECRET", "hunter2-do-not-leak")
	hunk := strings.Repeat("+line of changed code that goes on and on\n", 400)
	var files []footprint.FileEvidence
	var subjects []string
	for i := 0; i < 300; i++ {
		files = append(files, footprint.FileEvidence{Path: fmt.Sprintf("dir/file%03d.go", i), Status: footprint.FileChanged, Hunk: hunk})
		subjects = append(subjects, strings.Repeat("subject ", 40))
	}
	ev := footprint.Evidence{Subjects: subjects, DiffStat: strings.Repeat("x", 50000), Files: files, MoreFiles: 99}
	plan, snap := stub(map[string]int{"w": 3}, func(b *contracts.FootprintBag) {
		b.Tier = contracts.TierCard
		b.Card = &contracts.FootprintCard{Kind: contracts.CardInMain, NeedsCheck: true}
		b.Owner.SessionName = "Name\nwith\tspaces " + strings.Repeat("n", 500)
	})
	task := selectFootprintChecks(plan, snap, 1)[0]
	p := buildFootprintCheckPrompt(task, ev)
	if len(p) > footprintPromptMax {
		t.Fatalf("prompt is %d bytes, cap %d", len(p), footprintPromptMax)
	}
	if strings.Contains(p, "hunter2") || strings.Contains(p, "/repo") && strings.Contains(p, task.bag.Repo+"\n") {
		t.Error("prompt leaks environment or repo path")
	}
	if strings.Contains(p, "\nwith") {
		t.Error("session name must be one line")
	}
}

// End to end over real git: scan, plan with the cache, check, replan.
func TestFootprintCheckEndToEndInvalidation(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "work")
	g := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(file, body, msg string) {
		if err := os.WriteFile(filepath.Join(repo, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		g("add", "-A")
		g("commit", "-q", "-m", msg)
	}
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	g("init", "-q", "-b", "main")
	commit("README.md", "one\ntwo\nthree\n", "init")
	g("checkout", "-q", "-b", "diverged")
	commit("README.md", "ONE\ntwo\nthree\n", "Shout the first line")
	g("checkout", "-q", "main")
	commit("README.md", "uno\ntwo\nthree\n", "Translate the first line")

	st := &memStore{}
	be := &fakeBackend{reply: goodReply}
	c := NewFootprintChecker(fastmodel.NewWithBackend(be, fastmodel.Config{}), st)
	sc := footprint.NewScanner()
	cycle := func() (contracts.FootprintPlan, FootprintCheckResult) {
		t.Helper()
		in := footprint.Inputs{Repos: []string{repo}, Checks: st.all()}
		snap := sc.Scan(context.Background(), in)
		plan := footprint.BuildPlan(context.Background(), snap, in)
		res, err := c.Run(context.Background(), plan, snap)
		if err != nil {
			t.Fatal(err)
		}
		in.Checks = st.all()
		return footprint.BuildPlan(context.Background(), snap, in), res
	}
	find := func(p contracts.FootprintPlan) contracts.FootprintBag {
		for _, b := range p.Bags {
			if b.Key == "diverged" {
				return b
			}
		}
		t.Fatal("no diverged bag")
		return contracts.FootprintBag{}
	}

	plan, res := cycle()
	b := find(plan)
	if res.Checked != 1 || b.Name != "Sign in from any device" || b.Card == nil || b.Card.NeedsCheck || b.Card.Answer != contracts.AnswerMostly || b.Card.Primary != contracts.PrimaryCleanUp {
		t.Fatalf("after first sweep: res %+v bag %+v card %+v", res, b, b.Card)
	}
	if p := be.prompts[0]; !strings.Contains(p, "Shout the first line") || !strings.Contains(p, "README.md: changed since") || !strings.Contains(p, "+ONE") {
		t.Fatalf("prompt lacks real evidence:\n%s", p)
	}
	t.Logf("example prompt:\n%s", clipUTF8(be.prompts[0], 1800))

	if _, res := cycle(); res.Candidates != 0 || be.calls() != 1 {
		t.Fatalf("cache hit must skip the model: %+v, %d calls", res, be.calls())
	}

	commit("NOTES.md", "central moved\n", "Unrelated main commit")
	plan, res = cycle()
	if res.Checked != 1 || be.calls() != 2 {
		t.Fatalf("central change must re-ask the answer: %+v, %d calls", res, be.calls())
	}
	if p := be.prompts[1]; !strings.Contains(p, "Already named: Sign in from any device") || !strings.Contains(p, "Give answer and evidence (the name is set") {
		t.Fatalf("central change must send an answer-only request that keeps the name:\n%s", p)
	}
	if b := find(plan); b.Name != "Sign in from any device" || b.Card.NeedsCheck {
		t.Fatalf("after the central move: %+v %+v", b, b.Card)
	}

	g("checkout", "-q", "diverged")
	commit("README.md", "ONE!\ntwo\nthree\n", "Shout louder")
	g("checkout", "-q", "main")
	if _, res := cycle(); res.Checked != 1 || be.calls() != 3 {
		t.Fatalf("tip change must invalidate: %+v, %d calls", res, be.calls())
	}
	if p := be.prompts[2]; !strings.Contains(p, "Give name, answer and evidence.") || strings.Contains(p, "Already named") {
		t.Fatalf("a tip change must re-ask both name and answer:\n%s", p)
	}
}

// A central move never re-asks names: t2 bags and named non-in_main cards
// cost zero requests, however often main moves.
func TestFootprintCheckCentralMoveReusesNames(t *testing.T) {
	repo := t.TempDir()
	gitIn := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitIn("init", "-q", "-b", "main")
	gitIn("commit", "-q", "--allow-empty", "-m", "init")
	// A harness-named pointer is traced by its name, so it is t2 (a plain
	// bookmark nobody made never is).
	gitIn("branch", "worktree-agent-landed")
	repo, _ = filepath.EvalSymlinks(repo)
	st := &memStore{}
	be := &fakeBackend{reply: goodReply}
	c := NewFootprintChecker(fastmodel.NewWithBackend(be, fastmodel.Config{}), st)
	sc := footprint.NewScanner()
	cycle := func() contracts.FootprintBag {
		t.Helper()
		in := footprint.Inputs{Repos: []string{repo}, Checks: st.all(), MinAge: -1}
		snap := sc.Scan(context.Background(), in)
		plan := footprint.BuildPlan(context.Background(), snap, in)
		if _, err := c.Run(context.Background(), plan, snap); err != nil {
			t.Fatal(err)
		}
		in.Checks = st.all()
		for _, b := range footprint.BuildPlan(context.Background(), snap, in).Bags {
			if b.Key == "worktree-agent-landed" {
				return b
			}
		}
		t.Fatal("no worktree-agent-landed bag")
		return contracts.FootprintBag{}
	}
	if b := cycle(); b.Tier != contracts.TierT2 || b.Name == "" || be.calls() != 1 {
		t.Fatalf("first sweep: %+v, %d calls", b, be.calls())
	}
	for i := 0; i < 3; i++ {
		gitIn("commit", "-q", "--allow-empty", "-m", fmt.Sprintf("main moves %d", i))
		if b := cycle(); b.Name != "Sign in from any device" || be.calls() != 1 {
			t.Fatalf("main moved: name %q, %d calls; want the name reused with zero requests", b.Name, be.calls())
		}
	}
}
