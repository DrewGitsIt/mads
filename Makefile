# mads — root Makefile. Every gate here also runs in CI; keep them identical.

GOBIN := $(CURDIR)/bin
LINT  := $(GOBIN)/golangci-lint

# Every program is stamped with this checkout's version (pkg/buildinfo,
# scripts/version.sh): "-dirty" means uncommitted edits to tracked files.
ifeq ($(origin MADS_VERSION),undefined)
MADS_VERSION := $(shell sh scripts/version.sh)
endif
GO_LDFLAGS   := -X github.com/drewkidwell/mads/pkg/buildinfo.version=$(MADS_VERSION)

.PHONY: build test lint check tidy ui-deps app e2e-smoke ui-smoke ui-perf perf-tools-test release-gate check-migrations
.PHONY: release-dry-run app-linux
.PHONY: services ui mads data router session pipeline mesh update install-local

build: ui-deps
	go build ./...
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/mads ./cmd/mads
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/data ./services/data
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/router ./services/router
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/session ./services/session
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/pipeline ./services/pipeline
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/mesh ./services/mesh
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/update ./services/update
	npm --prefix ui run build

# Build all seven programs and the UI into dist/local, then install that as a
# new version under $MADS_HOME/versions/ and make it current (mads versions;
# docs/RELEASES-DESIGN.md R3). Nothing running is touched: restart with
# `scripts/app.sh --installed --restart`. Needs ui/node_modules (make ui-deps).
LOCAL_DIST := $(CURDIR)/dist/local
install-local:
	rm -rf $(LOCAL_DIST)
	mkdir -p $(LOCAL_DIST)/bin
	go build -ldflags "$(GO_LDFLAGS)" -o $(LOCAL_DIST)/bin/mads ./cmd/mads
	go build -ldflags "$(GO_LDFLAGS)" -o $(LOCAL_DIST)/bin/data ./services/data
	go build -ldflags "$(GO_LDFLAGS)" -o $(LOCAL_DIST)/bin/router ./services/router
	go build -ldflags "$(GO_LDFLAGS)" -o $(LOCAL_DIST)/bin/session ./services/session
	go build -ldflags "$(GO_LDFLAGS)" -o $(LOCAL_DIST)/bin/pipeline ./services/pipeline
	go build -ldflags "$(GO_LDFLAGS)" -o $(LOCAL_DIST)/bin/mesh ./services/mesh
	go build -ldflags "$(GO_LDFLAGS)" -o $(LOCAL_DIST)/bin/update ./services/update
	npm --prefix ui run build
	cp -R ui/dist $(LOCAL_DIST)/ui
	$(LOCAL_DIST)/bin/mads versions install $(LOCAL_DIST) --apply

test: ui-deps
	go test -race ./...
	npm --prefix ui run lint
	npm --prefix ui run test

lint: $(LINT)
	$(LINT) run ./...

check: lint test

tidy:
	go mod tidy

ui-deps:
	npm --prefix ui ci

# --- Targeted rebuilds ------------------------------------------------------
#
# `make build` is the all-or-nothing gate (and drags in `npm ci`). These
# targets rebuild one piece at a time against a *running* instance, which is
# the normal inner loop. They deliberately skip `ui-deps` — run `make ui-deps`
# once after a package-lock.json change, not on every rebuild.
#
# All of them are safe to run while mads is up: `go build` replaces the output
# file by unlink+write, so a live process keeps the binary it started with.
# What differs is how each one reaches a running instance.

# Every Go binary, no UI, no npm. The whole set is ~2s warm.
services: mads data router session pipeline mesh update

mads:
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/mads ./cmd/mads

# Picked up by the *next* pipeline run — the Router execs -pipeline-cmd fresh
# per spawn, so nothing needs restarting.
pipeline:
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/pipeline ./services/pipeline

# Picked up by the *next* session spawn (-session-cmd is exec'd fresh too).
# To move an already-running session onto the new binary without disturbing
# any other session:  mads api POST /sessions/<id>/bounce
# (or, with curl, keep the token out of its argv, which other users can read:
#  printf 'header = "Authorization: Bearer %s"\n' "$(cat ~/.mads/local.token)" | curl -K - -sX POST localhost:17373/sessions/<id>/bounce)
# Children listen on Unix sockets, not ports: `mads ps` lists them (id, pid,
# socket, state, uptime), `mads api --session <id> GET /status` pokes one.
session:
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/session ./services/session

# Needs a restart to take effect, and that restart is the disruptive one: the
# Router's SIGTERM handler terminates every session and pipeline child it
# supervises. SIGTERM only — a SIGKILL'd Router leaves its children alive as
# orphans (they run in their own process groups) while the next boot's orphan
# sweep marks their sessions inactive. Relaunch from the repo root: -ui-dist
# defaults to a cwd-relative ui/dist.
#   kill "$$(cat ~/.mads/router.pid)"
#   ./bin/router -addr localhost:17373 -session-cmd ./bin/session -update-addr localhost:17376
router:
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/router ./services/router

# A new process, never a restart of anything else: the Mesh Service only
# forwards to the Router over loopback (docs/MESH-MODE-DESIGN.md). Restart
# it alone to pick up a rebuild.
mesh:
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/mesh ./services/mesh

# The Update Service: the self-update flow behind the Router's /update/*.
update:
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/update ./services/update

# Needs a restart, but a survivable one: state lives in ~/.mads/mads.db and
# the Router's watchers re-subscribe with backoff. In-flight SSE streams break
# and resume from their last sequence number.
data:
	go build -ldflags "$(GO_LDFLAGS)" -o $(GOBIN)/data ./services/data

# No restart at all. The Router serves ui/dist off disk (it is not embedded in
# the binary) and re-checks it per request, so this plus a window reload
# (Ctrl+R / Cmd+R / View -> Reload) is the entire loop. Note that vite empties
# ui/dist before writing it: reloading *during* the build briefly shows the
# "UI not built" placeholder.
ui:
	npm --prefix ui run build

$(LINT):
	GOBIN=$(GOBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest

# Local end-to-end entry point: backend up (if not already) + Electron app.
app:
	./scripts/app.sh

# Full-topology smoke: real data/router/session/mads binaries, a scripted
# fake-provider pipeline run, retro + cost metrics, zero orphan processes.
# Kept out of `check`/CI's fast `test` job (real OS processes, not sub-second)
# — see scripts/e2esmoke's package doc.
e2e-smoke:
	go test -tags e2e_smoke -count=1 -v ./scripts/e2esmoke/...

# Playwright journey suite: real data/router/session binaries on ephemeral
# ports, real UI build, chromium only. Separate from `make check`/CI's fast
# test job and from `make e2e-smoke` (Go-only, no browser) — see
# ui/README.md's "Test layers" section. Browsers are
# cached at ~/.cache/ms-playwright on every OS: that is Playwright's Linux
# default, and PLAYWRIGHT_BROWSERS_PATH pins macOS there too instead of its
# ~/Library/Caches/ms-playwright default (an explicit PLAYWRIGHT_BROWSERS_PATH
# in the environment wins). Key CI's cache on that path plus the pinned
# Playwright version in ui/package-lock.json.
# VITE_ROUTER_URL="" bakes a relative (same-origin) router base into ui/dist
# instead of the localhost:17373 default (client.ts's ROUTER_BASE) — the
# Router serves this build itself on an ephemeral port, never 17373.
# `flock` around the install: the shared ~/.cache/ms-playwright browser
# cache is safe to reuse concurrently once populated (Playwright checks a
# marker file and no-ops), but a concurrent *cold* install from two
# worktrees races two extractions into the same target directory with no
# lock of its own — see playwright-core's downloadBrowserWithProgressBar.
# Serializing just this step (not the whole test run) avoids that without
# giving up the warm-cache fast path on every other run. macOS ships no
# flock(1), so there the install runs unlocked: the only exposure is two
# worktrees cold-installing at once, which a warm cache already rules out.
# PLAYWRIGHT_ARGS passes extra flags to Playwright (CI shards the suite with
# PLAYWRIGHT_ARGS=--shard=1/4); empty by default, so a bare run is unchanged.
ui-smoke: export PLAYWRIGHT_BROWSERS_PATH ?= $(HOME)/.cache/ms-playwright
ui-smoke: ui-deps
	VITE_ROUTER_URL="" npm --prefix ui run build
	mkdir -p "$$PLAYWRIGHT_BROWSERS_PATH"
	if command -v flock >/dev/null 2>&1; then \
		flock "$$PLAYWRIGHT_BROWSERS_PATH/.install.lock" npx --prefix ui playwright install chromium; \
	else \
		npx --prefix ui playwright install chromium; \
	fi
	npm --prefix ui run test:e2e -- $(PLAYWRIGHT_ARGS)

# Perf harness (tools/perf/README.md): local only, never in CI.
#   make ui-perf BASE=<ref> CAND=<ref|worktree dir> PROFILE=S|M|L|XL N=5 BROWSER=chromium|electron
# CAND is optional (baseline only). Builds each side into temp dirs (refs via
# a temp `git worktree add`), seeds one workload, runs the scenarios ABBA on
# hermetic stacks behind the delay proxy, and writes tools/perf/results/<stamp>/.
# Every scenario runs with the proxy's delays on and off (MODES=on,off).
# Also: SCENARIOS=1,3b|bus|git|all (default all; bus = 1-8 without the git fixture, git = 9a-9h)  CHECKS=a,b|none  REALISM=1 (a read-only backup of ~/.mads/mads.db)
#       PERF_DELAYS=<regex>=<ms>,...  PERF_HOLD_OUTPUT=0.
#       GITFX=auto|1|0 GITFX_SRC=~/repo/mads (real-git fixture for 9x and checks f-i; cloned from, never run in).
# No ui-deps prerequisite: run.sh installs deps only where they are missing.
ui-perf:
	BASE="$(BASE)" CAND="$(CAND)" PROFILE="$(PROFILE)" N="$(N)" BROWSER="$(BROWSER)" SCENARIOS="$(SCENARIOS)" MODES="$(MODES)" CHECKS="$(CHECKS)" REALISM="$(REALISM)" GITFX="$(GITFX)" GITFX_SRC="$(GITFX_SRC)" CHAT_SRC="$(CHAT_SRC)" CHAT_TURNS="$(CHAT_TURNS)" \
		sh tools/perf/run.sh

# The perf tools' Go code (perfseed, the git shim, providers/fake/perf.go)
# is behind the `perf` build tag, so no plain build, test, vet, lint or
# release ever compiles it. Its own vet, lint and tests run here, with the
# tag (lint only if bin/golangci-lint exists: `make $(LINT)` installs it).
PERF_PKGS := ./services/data/cmd/perfseed/... ./tools/perf/... ./providers/fake/...
perf-tools-test:
	go vet -tags perf $(PERF_PKGS)
	if [ -x "$(LINT)" ]; then $(LINT) run --build-tags perf $(PERF_PKGS); else echo "perf-tools-test: no $(LINT); lint skipped (vet only)"; fi
	go test -tags perf -count=1 $(PERF_PKGS)

# Release gate: cross-platform build matrix + install/update smokes against
# the native candidate. Kept out of `check`/CI's fast `test` job (multi-
# minute cross-compile) — see scripts/release-gate.sh.
release-gate:
	sh scripts/release-gate.sh
	go test -tags release_gate -count=1 -v ./scripts/releasegate/...

# Everything a release does short of publishing, with a throwaway key: build
# the tarballs and manifest, sign, verify, then show that one flipped byte in
# the manifest fails verification. Needs ui/node_modules (make ui-deps) and a
# clean tree. The gate is skipped (it is its own target and CI job).
release-dry-run:
	@set -eu; \
	d="$$(mktemp -d)"; trap 'rm -rf "$$d"' EXIT; \
	openssl genpkey -algorithm ed25519 -out "$$d/key.pem" 2>/dev/null; \
	openssl pkey -in "$$d/key.pem" -pubout -out "$$d/pub.pem"; \
	MADS_RELEASE_ALLOW_UNTAGGED=1 sh scripts/build-release.sh --skip-gate -o "$$d/out"; \
	MADS_RELEASE_SIGNING_KEY_FILE="$$d/key.pem" MADS_RELEASE_PUBLIC_KEYS="$$d/pub.pem" sh scripts/sign-release.sh "$$d/out"; \
	cp "$$d/out/manifest.json" "$$d/tampered.json"; \
	printf 'X' | dd of="$$d/tampered.json" bs=1 seek=10 conv=notrunc 2>/dev/null; \
	if go run ./tools/release verify -keys "$$d/pub.pem" "$$d/tampered.json" "$$d/out/manifest.json.sig"; then \
		echo "release-dry-run: a tampered manifest VERIFIED" >&2; exit 1; \
	else echo "release-dry-run: tampered manifest correctly rejected"; fi

# The Linux AppImage and deb for this machine's arch (R2b), around a services
# tarball built here. Packages land in dist/app-out. Needs ui/node_modules
# (make ui-deps), a clean tree (the version is stamped from git) and a C++
# toolchain for node-pty. The gate is skipped, as in release-dry-run.
app-linux:
	@set -eu; \
	d="$$(mktemp -d)"; trap 'rm -rf "$$d"' EXIT; \
	MADS_RELEASE_ALLOW_UNTAGGED=1 sh scripts/build-release.sh --skip-gate -o "$$d"; \
	arch="$$(go env GOARCH)"; \
	sh scripts/build-app.sh -s "$$(ls "$$d"/mads-services_*_linux_"$$arch".tar.gz)"

# Data-store migrations must number above latest main's and never share a
# version — see scripts/check-migrations.sh.
check-migrations:
	sh scripts/check-migrations.sh
