---
name: test-quality-audit
description: Audit this repo's tests and CI with measuring tools (mutation testing, dead code, coverage, slow and order-dependent tests), cross-reference the results with tools/testquality, and propose evidence-backed fixes. Use for a CI/test-quality review of mads; the first pass audits and proposes only.
---

# Auditing mads's tests and CI

You are reviewing how well this repo's tests protect the product, and how
CI spends its time. Every claim you make must come from a tool's output, with
a pointer to the raw record. Your opinion of a test is not evidence.

Everything below was learned by running these tools on parts of this repo in
December 2026 (pkg/update, pkg/upctl, services/update/internal/api,
ui/electron/links.ts, the update view model, one component, and whole-repo
dead code, coverage and shuffle runs). Where something wasn't tried, it says
so; numbers outside those areas are yours to find. If you find this manual wrong,
say where in your feedback section; that is part of the job.

## Rules (hard; read before anything else)

1. **This pass audits and proposes.** Write findings and proposed diffs. Change
   nothing on main; open nothing. Drew approves changes.
2. **The quality baseline may not go backwards.** Any proposed change must
   show, before and after, for the packages it touches: mutation efficacy or
   score, coverage, and test count (unless the change is a justified
   deletion, below). Main's CI and the release upgrade test must stay green.
3. **Never propose**: skipping a test; weakening an assertion; adding retries;
   raising a timeout without naming the root cause; removing a CI job or
   making one non-blocking; changing product code in a test-quality change.
4. **Deleting a test is allowed only with evidence** that it protects
   nothing, meeting one of:
   - **No unique kills:** in a Stryker report run with `disableBail: true`,
     every mutant it kills is also killed by another test
     (`stryker-tests.tsv` from tools/testquality). For Go, which has no
     per-test attribution: remove it in a scratch copy and show the package's
     gremlins efficacy and coverage don't change.
   - It only exercises dead code or test-only scaffolding deleted in the
     same proposal.
   - It duplicates another test (same covered lines, same killed mutants).

   Zero unique kills makes a test a *candidate*, not a verdict: a short,
   readable test of the basic case ("splits plain words") can be worth
   keeping as documentation. Say which you recommend and why. Never delete a
   test because it is flaky or slow: fix the cause, or speed it up.
5. **Deleting product code** (dead code) is a separate proposal from test
   changes, with: callers searched across all build tags (`perf`,
   `updatetest`, `mesh_loopback`, `release_gate`) and in `ui/`, the doc
   comment checked for intent ("parked", "legacy", "redesign"), and a note that
   the release build and the macOS CI job must pass. `deadcode` cannot see
   reflection, build tags or Electron entry points.
6. **A new or rewritten test must prove itself:** it fails with the mutant
   it targets applied by hand (scratch copy) and passes on the real code.
   This rules out tests that pin incidental strings, and equivalent mutants.
7. **Isolation.** Work in a git worktree off `prod/main`. Never touch
   `~/.mads`, `~/.config/mads-ui`, or ports 17373-17380, and never stop or
   restart a running mads, Electron or AppImage process. A live mads may be
   running on this machine. **Your shell exports `MADS_HOME` pointing at
   that live install**: anything that honours it reaches real data. Run every
   test command (Go and vitest) through `config/isolated.sh` (below), which
   unsets it. After every mutation run, `git status` must be clean (an
   interrupted run can leave a mutated file).
8. **Scratch is yours alone.** Make a fresh directory per run (`mktemp -d`,
   below), never a fixed path: other agents run these tools on this machine
   at the same time. In the first round of fixes, two agents shared
   `/tmp/tqa`; one overwrote the other's run script, and a script with an
   empty variable ran `rm -rf` on the shared Stryker directory. Quote and
   check every variable in an `rm -rf`.
9. **Install tools outside the repo** (`/tmp/...`), pinned. The only
   repo-local addition allowed is `npm i --no-save` inside your worktree's
   `ui/`. Don't touch `go.mod`, `package.json` or a lockfile.

## Tools (versions and commands that worked here)

Set up once:

```sh
W=$(mktemp -d /tmp/tqa.XXXXXX)  # your OWN scratch dir: tool installs, outputs
mkdir -p $W/out
export TQA_HOME=$W/home         # isolated.sh's scratch HOME
GOBIN=$W/bin go install github.com/go-gremlins/gremlins/cmd/gremlins@v0.7.0
GOBIN=$W/bin go install golang.org/x/tools/cmd/deadcode@v0.53.0
GOBIN=$W/bin go install gotest.tools/gotestsum@v1.13.0
cd $W && npm i @stryker-mutator/core@10.1.1 @stryker-mutator/vitest-runner@10.1.1 \
  typescript@5.9.3 knip@6.52.0
```

`typescript@5.9.3` must be pinned: npm otherwise picks 7.x, which crashes
Stryker (`ts.parseConfigFileTextToJson is not a function`). `gremlins@v0.7.0`
needs Go 1.27 or newer and downloads a newer 1.27 patch to build itself;
that's harmless (it only builds the tool).

Use `-tags=X`, not `-tags X` inside `${t:+...}`: zsh, the shell here, doesn't
word-split.

### Isolation: config/isolated.sh

```sh
cd <worktree>                                   # repo root
<skill>/config/isolated.sh go test -count=1 -timeout 6m ./pkg/update
```

It runs the command in a fresh network namespace (its own ports), as your own
uid with every capability dropped, with `HOME`/`XDG_*` in scratch,
`MADS_HOME` unset, and Go's caches and toolchain pinned. With it the whole Go
suite runs in about 2 minutes, so repo-wide runs are fine. Two traps it
avoids, both seen in the first audit:

- `unshare -rn` (the obvious recipe) makes you root in the namespace. Then
  `pkg/githook TestHookV2StaysSilentWithoutAReadableToken` (root can read a
  mode-000 file) and `pkg/meshnet/tailscale TestMacEndpointOwnership`
  (unmapped uids) fail for reasons that aren't bugs.
- Moving `HOME` moves Go's caches, and nothing downloads inside the
  namespace, so builds fail. The script pins them.

Give every Go run a `-timeout` (6m is enough; `cmd/mads` takes about 2 min):
the default 10 minutes per package turns one hung test into a long wait.

### Go: mutation testing (gremlins)

```sh
gremlins unleash ./pkg/update -o $W/out/g-pkg_update.json \
  -S l --output-diff-statuses l > $W/out/g-pkg_update.txt
```

One run gives both: the JSON holds every status, the text the LIVED mutants'
diffs.

- **One package directory per run**, from the repo root. Time: `pkg/upctl`
  3 s, `pkg/update` 61 s, `services/update/internal/api` 6 m 47 s,
  `services/mesh/internal/server` 101 s. Run big packages in the background
  with a 15-minute cap. Packages whose own test run takes 30 s or more
  (`services/router/internal/api`, the data store, the session runner, the
  pipeline engine) need `--diff` or excluded files to fit a round.
- **It recurses into sub-directories**: `./pkg/meshnet` also mutated
  `mdns/`, `tailscale/` and the test fake `tailscale/tailscaletest/`. Point
  it at leaf packages, or exclude sub-directories (`-E`).
- **File names are relative to the directory you gave** (`app.go`,
  `mdns/mdns.go`), never repo paths, so two packages' `app.go` look alike.
  Always record which directory a result came from (the normaliser needs
  it).
- **It runs only that package's own tests.** A survivor on something other
  packages consume (a header, a stamp, a contract) may be caught elsewhere.
  Check by hand: apply the mutant in a scratch copy, find consumers with
  `git grep`, run their packages. In the first audit, the `X-Mads-Actor`
  stamp in `pkg/localauth/door.go` survived everywhere.
- **The default timeouts worked**; the timeout trap reported elsewhere didn't
  happen. A `TIMED OUT` mutant was a real hang: count it as killed.
- `--diff <rev>` re-runs the **whole package** if it had no changes in the
  range. Check `git diff --stat <rev> -- <pkg>` first.
- **Triage of LIVED** (about half were real in pure logic):
  - likely real: `CONDITIONALS_BOUNDARY`/`ARITHMETIC_BASE` on version
    comparison, size caps, parsing (e.g. `pkg/update/stage.go:347`, the
    1 GiB unpack cap, has no test);
  - noise: negating `err != nil` after Close/Chmod/Write (needs fault
    injection);
  - equivalent: `> 0` on a value whose zero is the default;
  - equivalent: `ARITHMETIC_BASE` on a `make(map, a±b)` size hint (a
    negative hint is treated as 0; it can't panic);
  - real and common: "same record" equality helpers (decide "nothing
    changed, don't publish"), where a mutant makes different things equal.
    One table test of pairs that differ in one field each kills them all.

### Go: dead code (deadcode)

```sh
GOTOOLCHAIN=local deadcode -test -json ./... > $W/out/deadcode.json
```

- `GOTOOLCHAIN=local` is needed: otherwise the repo's go1.27 toolchain loads
  and deadcode fails with "generic method requires go1.27 or later".
- **Always `-test`.** Without it: 164 findings, 156 of them test-only
  helpers. With it: 8 unreachable functions.
- It also reports a Go package inside `ui/node_modules` (flatted). Ignore
  anything under `node_modules` (the normaliser drops it).
- Repeat with `-tags perf` (one more finding there). The other tags changed
  nothing.

### Go: coverage and timing

```sh
go test -count=1 -coverprofile=$W/out/cov-pkg_update.out ./pkg/update
gotestsum --jsonfile $W/out/gts.json --format pkgname -- -count=1 ./pkg/... ./services/update/...
gotestsum tool slowest --jsonfile $W/out/gts.json --num 15
go test -count=3 -shuffle=on ./pkg/upctl ./pkg/update     # order dependence
```

- **The whole Go suite with per-package coverage and timings is one cheap
  run** through `config/isolated.sh` (about 2 minutes, 4235 tests):
  `isolated.sh $W/bin/gotestsum --jsonfile $W/out/gts.json -- -count=1 -timeout 6m -coverprofile=$W/out/cov-all.out ./...`.
  A repo-wide `-coverpkg=./...` run (coverage from every package's tests)
  takes about 3 minutes and writes a 300 MB profile; delete it afterwards.
- Coverage that comes mostly from other packages' tests: `pkg/dataclient`
  is 51% on its own, 95% overall. Look at this when judging the test
  pyramid. Only 6 test files use `-short`, so `-short` is not a unit-only
  switch.
- Slowest test in the trial: `TestAutoDownloadStagesTheAppWhenTheShellAppearsLater`,
  10.2 s, about 40% of its package.
- **A shuffled repo-wide run is also a cheap load test.** It found a timing
  flake that hangs a package for its whole timeout, which is not order
  dependence. Before calling a failure order-dependent, re-run the same seed
  (`-shuffle=<seed>`) on that package alone.
- **Compare CI's `test` job (Linux, `-race`) with `macos` (no race)**: it's
  the cheapest CI-time signal. Per-package times are in the job log
  (`gh api repos/<repo>/actions/jobs/<id>/logs`); in the first audit
  `pkg/update` ran 11.5x slower under race and `services/update/internal/api`
  5.9x, against about 3x elsewhere.
- `cmd/mads`'s up-tests run built binaries, so per-package coverage misses
  them (`cmd/mads/up.go` reads 13.9%). Don't report that as a gap.

### UI: mutation testing (StrykerJS)

Stryker can't use `ui/vitest.config.ts`: it crashes in the sandbox (`EISDIR`
on `electron`). Give it a narrow vitest config per target, listing **every
test file that imports the target** (`config/importers.py`; not only the
namesake test: `conversationItems.ts` is imported by 9 test files), with a
bare `electron` aliased to the package (in the template). Each target gets
its own directory, so runs don't overwrite each other.

```sh
cd <worktree>/ui
T=electron/links.ts N=links D=$W/stryker/$N; mkdir -p $D
TESTS=$(python3 -I <skill>/config/importers.py $T | sed 's/.*/"&"/' | paste -sd, -)
sed "s#__TESTS__#$TESTS#" <skill>/config/vitest.target.config.mjs > $D/vitest.config.mjs
sed -e "s#__WORK__#$W#g" -e "s#__TARGET__#$T#" -e "s#__NAME__#$N#g" \
  <skill>/config/stryker.template.json > $D/stryker.json
$W/node_modules/.bin/stryker run $D/stryker.json
```

- **`disableBail: true` is required** (it's in the template). With bail on,
  each mutant records only its first killer, so "unique kills" are
  meaningless and a test that merely ran later looks useless.
  tools/testquality warns when a report is bail-limited.
- **Unique kills are relative to the mutated files.** A test with zero unique
  kills against `model.ts` may exist for a component that renders it. In the
  first audit, 123 of 200 tests had zero unique kills in single-target runs,
  and none were deletion candidates on that evidence. Rule 4 needs a run whose
  mutate set covers what the test is meant to protect.
- Time: `updateView.ts` plus `links.ts` took 1.5 min; one component 20 s.
  Leave out the TypeScript checker: it turns many mutants into compile errors
  and is 6x slower (8m51s), worth it only with `incremental: true`.
- **Noise among survivors (about a third):** string literals in lookup tables
  (`links.ts:97-100`, 26 mutants); tone and text strings; optional chaining
  on values that are never undefined. Don't write tests that pin these.
- **Real in the trial:** `splitCommand` trailing backslash and escapes in
  double quotes (`links.ts:143,148`), bare `~` (`links.ts:75`),
  `updateView.ts:94` and `:101`.
- **Scope:** logic modules first (state/view models, parsers, `electron/*`
  helpers). Component files score low on catch blocks no test reaches. Fine,
  but lower value.

### UI: dead code (knip)

```sh
cd <worktree>/ui && $W/node_modules/.bin/knip --no-progress -c <skill>/config/knip.json --reporter json > $W/out/knip.json
```

- Without the config: 9 false-positive "unused files" (Electron main/preload,
  shell host, perf). With it: files, dependencies and binaries are clean, so
  **any new entry there is probably real**.
- About 196 "unused exports" remain. Every one sampled was an `export` keyword
  on something still used in its own file. That's low priority, not a
  test-quality finding. Don't spend the budget on them.
- **Don't use `--production`:** it reported 10 real dependencies as unused.

### UI: coverage and order dependence

```sh
cd <worktree>/ui && npm i --no-save --no-audit --no-fund @vitest/coverage-v8@3.2.7
npx vitest run --coverage --coverage.reporter=json-summary --coverage.reportsDirectory=$W/out/ui-cov
npx vitest run --sequence.shuffle --sequence.seed=1 > $W/out/ui-shuffle-1.txt 2>&1
npx vitest run --reporter=json --outputFile=$W/out/vitest-timings.json   # per-test durations
```

- `@vitest/coverage-v8` must match vitest (3.2.7); the latest is 5.x and
  won't do. The text table truncates names, so use `json-summary`.
- Unit coverage is about 86% of lines. Files at 0% were entry points and
  demos. On the UI side the pyramid isn't inverted: report only real code at
  0% and files under 60% with at least 40 lines.
- **Shuffle found real order dependence** (as of `7ae4b2e8`):
  `src/files/DiffViewer/DiffViewer.test.tsx` and
  `src/files/useChangeSet.test.ts` fail with seeds 1 and 2 and pass in file
  order; `src/App.test.tsx` (Shell dock state) and
  `src/conversation/ConversationTab.worktree.test.tsx` (composer draft) leak
  too. Counts change as tests change; reproduce on the file alone with the
  same seed. In DiffViewer, one 5 s timeout is followed
  by a cascade of `Should not already be working`: **the first failure is
  the finding, the rest is fallout.** `useChangeSet` leaks module-level store
  state between tests. Fix the leak; don't reorder the tests.
- Playwright: `npm run test:e2e -- <specs> --repeat-each 2` (always through
  `npm run test:e2e`, which loads the config; build first). The three specs
  tried were clean. The suite is single-worker by design (shared backend);
  don't propose parallelism without per-worker backends.

## Cross-referencing: tools/testquality

Don't join tool outputs by hand. Save each output, then:

```sh
go run ./tools/testquality --out $W/report \
  --gremlins ./pkg/update=$W/out/g-pkg_update.json \
  --gremlins-text ./pkg/update=$W/out/g-pkg_update.txt \
  --deadcode $W/out/deadcode.json \
  --gocover $W/out/cov-pkg_update.out --gotestsum $W/out/gts.json \
  --stryker $W/stryker/links/report.json --knip $W/out/knip.json \
  --vitest-coverage $W/out/ui-cov/coverage-summary.json \
  --vitest-shuffle $W/out/ui-shuffle-1.txt \
  --vitest-json $W/out/vitest-timings.json   # .gz is fine
```

(or list the same in a `--manifest` file, one `<flag> <value>` per line;
`raw` pointers are then relative to the manifest's directory, or to
`--raw-base`, so they survive copying the outputs into docs/).
It writes:

- `findings.jsonl`: one finding per line, repo-relative path, enclosing
  function, and `raw`, a pointer to the record in the tool's output. Quote
  `raw` with every claim.
- `files.tsv`: per-file rollup, most signal first. **Start triage here.**
  `unused_export`/`unused_type` have their own column and are not scored;
  `ui/e2e/**` is left out of coverage findings and Go test-helper packages
  (dir name ending `test`) are marked `helper` and sorted last. Change with
  `--cov-exclude`, `--helper-suffix`. `--helper-no-tests` also marks packages
  with no `_test.go` of their own; it's off by default because it hides real
  untested packages (commands, tools).
- Stryker findings have no enclosing function, so each UI file is one
  "(file level)" row in 1a.
- `crossref.md`: the joins:
  - a surviving mutant on an uncovered line means a test is missing;
  - on a covered line, the test doesn't check the right thing;
  - 1a is one row per function (mutants inside unreachable functions are
    only in section 2); individual mutants are listed only for functions
    that also have lived mutants on covered lines;
  - inside an unreachable function: delete the code, don't add a test;
  - tests with zero unique kills;
  - the slowest tests: Go (gotestsum) and UI (vitest json, with per-file totals).
- `stryker-tests.tsv`: kills, unique kills and mutants touched per test.

Known limits: TS findings have no enclosing symbol; Go `switch` case lines
have no coverage blocks, so mutants there come out as "cannot tell"; the
shuffle parser reports every cascading failure (use the first per file).

## Order of work and budget

1. Setup, then **cheap whole-repo signals first**: `deadcode` (each build
   tag), knip, the whole Go suite with coverage and timings, UI coverage,
   one shuffled vitest run, one shuffled Go run, CI job and step timings
   (`gh api`, read-only). These take minutes in total.
2. Run tools/testquality and read `files.tsv` and `crossref.md`. Pick
   mutation targets: logic-heavy packages and files with the most signal.
3. **Mutation testing on chosen targets only**, one package or file per
   run. Budget about 30 minutes of mutation runtime per round; record what
   you ran.
4. Re-run tools/testquality with the mutation results, then triage each
   finding: real gap / equivalent / noise / dead code. Write the reason.
5. Write the report (below). Stop there.

## The report

Write to `docs/ci-review/<date>/` in your worktree (not committed unless
Drew asks): the raw outputs, the tools/testquality outputs, and
`REPORT.md` with:

1. **What was run:** each command, version, scope and time.
2. **Findings, ranked by impact:** real test gaps (with the surviving mutant
   and a proposed test that kills it), order-dependent tests (root cause),
   dead code (with the rule-5 evidence), deletion candidates (with the
   rule-4 criterion and the before/after numbers), CI time (the slowest jobs
   and tests and why).
   For each: evidence (`raw` pointers), verdict, proposed change, and the
   baseline numbers it must hold.
3. **What you didn't do and why.**
4. **Feedback on this manual and the tools:** where it was wrong, what was
   missing, which tool misled you, what tools/testquality got wrong or
   couldn't join. This section is how the next pass gets better. Be specific.
