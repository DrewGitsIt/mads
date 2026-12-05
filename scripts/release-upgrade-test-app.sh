#!/usr/bin/env bash
# release-upgrade-test-app.sh: prove that the previous release's APP updates
# itself to a given release and relaunches, not only its services
# (docs/RELEASES-DESIGN.md, "As built (app upgrade test)"). Run by the release
# workflow's upgrade-test job on Linux, after scripts/release-upgrade-test.sh
# (which covers the services alone, headless, on Linux and macOS).
#
#   scripts/release-upgrade-test-app.sh --repo OWNER/REPO --tag vX.Y.Z[-pre] [--prev TAG]
#
# What it does, all in a temp dir (HOME, MADS_HOME and the app's user data) on
# ports outside 17373-17380, under a virtual display (Xvfb):
#   1. downloads the previous release's AppImage (checked against SHA256SUMS)
#      and starts it. That is the real app: it installs and starts its bundled
#      services, opens its window and writes run/shell-ready.json;
#   2. points its Update Service at the tag's manifest.json (PUT /config, the
#      developer flag on), checks, waits until the release is downloaded (the
#      services and the AppImage package: the automatic download does it);
#   3. does what the window's buttons do, over the Router's API with the install
#      token: POST /update/apply {"mode":"when_idle"}, then POST
#      /update/countdown {"action":"proceed"} when the countdown starts;
#   4. waits for `mads up` to switch the services, for the old app to quit, and
#      for the relaunched app to write run/shell-ready.json naming the new
#      version, then asserts: the services run the tag; the AppImage file is
#      byte-for-byte the release's (SHA256SUMS); <app>.previous is the old one;
#      update.switched is in the event log exactly once; no
#      app-update-failed.json and no watchdog restore in logs/relaunch.log.
#
# It skips (exit 0, says so) when there is nothing to test: no earlier release,
# an earlier release older than the first one with the one-click mechanism
# (v0.1.2: before it the app was never relaunched by an update), or no AppImage
# for this architecture.
#
# Needs: Linux, bash, curl, jq, gh (GH_TOKEN), sha256sum, an Xvfb on PATH (apt
# install xvfb) and either libfuse2 (libfuse2t64 on Ubuntu 24.04) or, when
# libfuse.so.2 is missing, APPIMAGE_EXTRACT_AND_RUN=1 is used (the app's
# relaunch keeps that variable).
#
# For tests against local files instead of a published release (see
# docs/RELEASES-DESIGN.md): --prev-dir DIR and --new-dir DIR each hold
# mads-app_<tag>_linux_<arch>.AppImage and SHA256SUMS; --manifest-url URL names
# the signed manifest; --test-keys PEM is exported as MADS_UPDATE_TEST_KEYS
# (only a build made with -tags updatetest reads it).
#
# Exit 0: upgraded (or skipped). Exit 1: the app upgrade failed. Exit 2: the
# test could not run.
set -u

repo="" tag="" prev="" prev_dir="" new_dir="" manifest_url="" test_keys=""
usage() { echo "usage: $0 --repo OWNER/REPO --tag TAG [--prev TAG] [--prev-dir DIR --new-dir DIR --manifest-url URL [--test-keys PEM]]" >&2; exit 2; }
while [ $# -gt 0 ]; do
  case "$1" in
    --repo) repo="$2"; shift 2 ;;
    --tag) tag="$2"; shift 2 ;;
    --prev) prev="$2"; shift 2 ;;
    --prev-dir) prev_dir="$2"; shift 2 ;;
    --new-dir) new_dir="$2"; shift 2 ;;
    --manifest-url) manifest_url="$2"; shift 2 ;;
    --test-keys) test_keys="$2"; shift 2 ;;
    *) usage ;;
  esac
done
[ -n "$tag" ] || usage
local_mode=""
if [ -n "$prev_dir" ] || [ -n "$new_dir" ]; then
  [ -n "$prev_dir" ] && [ -n "$new_dir" ] && [ -n "$manifest_url" ] && [ -n "$prev" ] || usage
  local_mode=1
else
  [ -n "$repo" ] || usage
fi

log() { printf '[app-upgrade-test] %s\n' "$*"; }
die() { printf '[app-upgrade-test] ERROR: %s\n' "$1" >&2; FAILED=1; exit "${2:-1}"; }
FAILED=0
T0=$SECONDS
lap() { printf '%ss' "$((SECONDS - T0))"; }

# The first release whose app an update relaunches (R4b one-click mechanism).
# Override for a test of the skip.
MIN_PREV="${MADS_APP_UPGRADE_MIN_PREV:-v0.1.2}"

# semver_core TAG: "0.1.2" from v0.1.2 and v0.1.2-rc.3 (the core only).
semver_core() { local v="${1#v}"; echo "${v%%[-+]*}"; }
# at_least A B: the core of A is >= the core of B, numerically.
at_least() {
  local a b i x y
  IFS=. read -r -a a <<< "$(semver_core "$1")"
  IFS=. read -r -a b <<< "$(semver_core "$2")"
  for i in 0 1 2; do
    x="${a[$i]:-0}"; y="${b[$i]:-0}"
    [ "$x" -gt "$y" ] 2>/dev/null && return 0
    [ "$x" -lt "$y" ] 2>/dev/null && return 1
  done
  return 0
}

for t in curl jq sha256sum; do command -v "$t" >/dev/null 2>&1 || die "needs $t" 2; done
[ -n "$local_mode" ] || command -v gh >/dev/null 2>&1 || die "needs gh" 2
[ "$(uname -s)" = Linux ] || die "the app upgrade test runs on Linux only" 2
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) die "unsupported arch $(uname -m)" 2 ;; esac

# ---- the previous release --------------------------------------------------------
if [ -z "$prev" ]; then
  prev="$(gh release list -R "$repo" --limit 50 --json tagName,isDraft,publishedAt \
    --jq "map(select(.isDraft | not) | select(.tagName != \"$tag\")) | sort_by(.publishedAt) | reverse | .[0].tagName // \"\"")" \
    || die "could not list releases of $repo" 2
fi
if [ -z "$prev" ]; then
  log "no earlier release of $repo; nothing to upgrade from. Skipping the app test."
  exit 0
fi
if ! at_least "$prev" "$MIN_PREV"; then
  log "SKIP: $prev predates $MIN_PREV, the first release whose update relaunches the app, so its app can't be driven through a one-click update. Skipping the app test (the services-only test covers $prev)."
  exit 0
fi
log "app upgrade $prev -> $tag on linux/$arch"

work="$(mktemp -d "${TMPDIR:-/tmp}/mads-appupgrade.XXXXXX")" || die "mktemp" 2
export GH_CONFIG_DIR="${GH_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/gh}"
export HOME="$work/home"
export MADS_HOME="$work/mads"
export MADS_USER_DATA_DIR="$work/userdata"
mkdir -p "$HOME" "$MADS_HOME" "$MADS_USER_DATA_DIR" "$work/dl" "$work/app"
logdir="$work/logs"; mkdir -p "$logdir"
export MADS_APP_LOG_DIR="$logdir"
# Not an inherited shell's identity: the app under test sets its own.
unset WAYLAND_DISPLAY XDG_SESSION_TYPE
unset MADS_APP_KINDMADS_APP_VERSION MADS_SHELL_API MADS_APP_PATH MADS_APP_INSTALLER APPIMAGE APPDIR ARGV0 OWD MADS_APP_NO_SERVICES
[ -z "$test_keys" ] || export MADS_UPDATE_TEST_KEYS="$test_keys"

used=""
free_port() {
  local p i
  for i in $(seq 1 200); do
    p=$((20000 + RANDOM % 20000))
    case " $used " in *" $p "*) continue ;; esac
    if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then used="$used $p"; echo "$p"; return 0; fi
  done
  return 1
}
data_port="$(free_port)"; router_port="$(free_port)"; update_port="$(free_port)"
export MADS_DATA_ADDR="127.0.0.1:$data_port" MADS_ROUTER_ADDR="127.0.0.1:$router_port" MADS_UPDATE_ADDR="127.0.0.1:$update_port"
log "work dir $work; data $data_port router $router_port update $update_port"

# ---- cleanup: only processes that belong to this run ------------------------------
# Chromium rewrites its environment, so MADS_HOME in /proc/PID/environ finds the
# services but not the app. The app's processes are found by the unique
# --user-data-dir the app passes to its children, and by the pid it wrote to
# run/shell-ready.json.
mine() {
  local d p
  for d in /proc/[0-9]*; do
    p="${d#/proc/}"
    [ "$p" = "$$" ] && continue
    {
      tr '\0' '\n' < "$d/environ" | grep -qx "MADS_HOME=$MADS_HOME" \
        || tr '\0' '\n' < "$d/cmdline" | grep -qxF -e "--user-data-dir=$MADS_USER_DATA_DIR"
    } 2>/dev/null && echo "$p"
  done
  { jq -r '.pid // empty' "$MADS_HOME/run/shell-ready.json" 2>/dev/null | while read -r p; do kill -0 "$p" 2>/dev/null && echo "$p"; done; } 2>/dev/null
}
xvfbpid=""
diagnostics() {
  echo "::group::diagnostics"
  echo "--- GET /update/status"
  [ -f "$MADS_HOME/local.token" ] && curl -s -m 10 -H "Authorization: Bearer $(cat "$MADS_HOME/local.token")" "http://$MADS_ROUTER_ADDR/update/status" | jq . 2>/dev/null
  for f in run/up.json run/shell-ready.json run/app-update-failed.json run/update-events.json logs/relaunch.log; do
    [ -f "$MADS_HOME/$f" ] && { echo "--- $f"; cat "$MADS_HOME/$f"; echo; }
  done
  echo "--- app files"; ls -la "$work/app" 2>&1
  echo "--- versions"; ls -la "$MADS_HOME/versions" "$MADS_HOME/current" 2>&1 | head -30
  for f in "$logdir"/*; do [ -f "$f" ] && { echo "--- $f (last 60 lines)"; tail -n 60 "$f"; }; done
  for f in "$work"/app-*.log; do [ -f "$f" ] && { echo "--- $f (last 80 lines)"; tail -n 80 "$f"; }; done
  echo "::endgroup::"
}
cleanup() {
  rc=$?
  if [ "$rc" -ne 0 ] || [ "$FAILED" -ne 0 ]; then diagnostics; fi
  local pids
  pids="$(mine | tr '\n' ' ')"
  if [ -n "$pids" ]; then
    # shellcheck disable=SC2086
    kill -TERM $pids 2>/dev/null
    for _ in $(seq 1 20); do [ -z "$(mine)" ] && break; sleep 1; done
    pids="$(mine | tr '\n' ' ')"
    # shellcheck disable=SC2086
    [ -z "$pids" ] || kill -KILL $pids 2>/dev/null
  fi
  [ -z "$xvfbpid" ] || kill "$xvfbpid" 2>/dev/null
  rm -rf "$work"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

sha256() { sha256sum "$1" | cut -d' ' -f1; }
sum_of() { awk -v f="$2" '$2==f {print $1}' "$1"; } # SUMS-file name

# ---- the two AppImages' hashes, and the old one on disk ------------------------------
asset_prev="mads-app_${prev}_linux_${arch}.AppImage"
asset_new="mads-app_${tag}_linux_${arch}.AppImage"
if [ -n "$local_mode" ]; then
  sums_prev="$prev_dir/SHA256SUMS"; sums_new="$new_dir/SHA256SUMS"
  [ -f "$prev_dir/$asset_prev" ] || die "$prev_dir/$asset_prev missing" 2
  cp "$prev_dir/$asset_prev" "$work/dl/$asset_prev"
  [ -f "$sums_prev" ] || { echo "$(sha256 "$work/dl/$asset_prev")  $asset_prev" > "$work/dl/SHA256SUMS.prev"; sums_prev="$work/dl/SHA256SUMS.prev"; }
  [ -f "$sums_new" ] || { echo "$(sha256 "$new_dir/$asset_new")  $asset_new" > "$work/dl/SHA256SUMS.new"; sums_new="$work/dl/SHA256SUMS.new"; }
else
  mkdir -p "$work/dl/prev" "$work/dl/new"
  gh release download "$prev" -R "$repo" -D "$work/dl/prev" -p SHA256SUMS || die "could not download SHA256SUMS of $prev" 2
  gh release download "$tag" -R "$repo" -D "$work/dl/new" -p SHA256SUMS || die "could not download SHA256SUMS of $tag" 2
  sums_prev="$work/dl/prev/SHA256SUMS"; sums_new="$work/dl/new/SHA256SUMS"
  if [ -z "$(sum_of "$sums_prev" "$asset_prev")" ]; then
    log "SKIP: $prev has no $asset_prev. Skipping the app test."
    exit 0
  fi
  gh release download "$prev" -R "$repo" -D "$work/dl" -p "$asset_prev" || die "could not download $asset_prev" 2
fi
want_prev="$(sum_of "$sums_prev" "$asset_prev")"
want_new="$(sum_of "$sums_new" "$asset_new")"
[ -n "$want_prev" ] && [ -n "$want_new" ] || die "SHA256SUMS lack $asset_prev or $asset_new" 2
[ "$(sha256 "$work/dl/$asset_prev")" = "$want_prev" ] || die "$asset_prev does not match SHA256SUMS" 2
app="$work/app/mads.AppImage"
mv "$work/dl/$asset_prev" "$app"
chmod 755 "$app"
log "have $asset_prev ($(du -h "$app" | cut -f1)); the new one must end up as sha256 ${want_new:0:12}; $(lap)"

# ---- display and FUSE ---------------------------------------------------------------
command -v Xvfb >/dev/null 2>&1 || die "Xvfb not found (apt install xvfb)" 2
: > "$work/xvfb.fd"
exec 9> "$work/xvfb.fd"
Xvfb -screen 0 1280x800x24 -nolisten tcp -displayfd 9 > "$work/xvfb.log" 2>&1 &
xvfbpid=$!
for _ in $(seq 1 50); do [ -s "$work/xvfb.fd" ] && break; kill -0 "$xvfbpid" 2>/dev/null || die "Xvfb exited: $(tail -n 5 "$work/xvfb.log")" 2; sleep 0.2; done
[ -s "$work/xvfb.fd" ] || die "Xvfb gave no display number" 2
export DISPLAY=":$(head -n 1 "$work/xvfb.fd" | tr -d '[:space:]')"
log "Xvfb on $DISPLAY"
if ! ldconfig -p 2>/dev/null | grep -q 'libfuse\.so\.2'; then
  log "libfuse.so.2 not found: running the AppImage with APPIMAGE_EXTRACT_AND_RUN=1"
  export APPIMAGE_EXTRACT_AND_RUN=1
fi

# ---- start the previous app ---------------------------------------------------------
# --no-sandbox: Ubuntu 24.04 runners restrict unprivileged user namespaces
# (AppArmor), which Chromium's sandbox needs. --ozone-platform=x11 keeps a
# developer's Wayland session out of it. The relaunch carries both flags.
"$app" --no-sandbox --ozone-platform=x11 < /dev/null > "$work/app-1.log" 2>&1 &
apppid=$!
tok="" R="http://$MADS_ROUTER_ADDR"
for _ in $(seq 1 120); do
  [ -f "$MADS_HOME/local.token" ] && [ -f "$MADS_HOME/run/up.json" ] && break
  kill -0 "$apppid" 2>/dev/null || die "the previous app exited early"
  sleep 1
done
[ -f "$MADS_HOME/run/up.json" ] || die "the previous app's services did not start in 2 minutes"
tok="$(cat "$MADS_HOME/local.token")"
api() { # method path [json body]
  local m="$1" p="$2" b="${3:-}"
  if [ -n "$b" ]; then
    curl -sS -m 60 -X "$m" -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' -d "$b" "$R$p"
  else
    curl -sS -m 60 -X "$m" -H "Authorization: Bearer $tok" "$R$p"
  fi
}
ready_ver() { jq -r '.version // ""' "$MADS_HOME/run/shell-ready.json" 2>/dev/null; }
for _ in $(seq 1 120); do
  [ "$(ready_ver)" = "${prev#v}" ] || [ "$(ready_ver)" = "$prev" ] && break
  kill -0 "$apppid" 2>/dev/null || die "the previous app exited before its window loaded"
  sleep 1
done
[ -n "$(ready_ver)" ] || die "the previous app wrote no run/shell-ready.json (window never loaded the app)"
log "previous app up: shell-ready $(jq -c . "$MADS_HOME/run/shell-ready.json"); $(lap)"
old_ready_pid="$(jq -r .pid "$MADS_HOME/run/shell-ready.json")"

st="$(api GET /update/status)" || die "no /update/status"
[ "$(echo "$st" | jq -r .current_version)" = "$prev" ] || die "expected the old services to report $prev, got $(echo "$st" | jq -r .current_version)"
[ "$(echo "$st" | jq -r '.app.kind // ""')" = appimage ] || log "note: status.app = $(echo "$st" | jq -c '.app // null')"

# ---- point it at this tag's manifest ------------------------------------------------
url="${manifest_url:-https://github.com/$repo/releases/download/$tag/manifest.json}"
cfg="$(api GET /config)" || die "GET /config"
newcfg="$(echo "$cfg" | jq --arg u "$url" '.feature_flags.developer = true | .update_feed_url = $u')" || die "config edit"
out="$(api PUT /config "$newcfg")" || die "PUT /config"
[ "$(echo "$out" | jq -r '.update_feed_url // ""')" = "$url" ] || die "PUT /config did not take: $out"
log "developer flag on; manifest $url"

chk="$(api POST /update/check)" || die "POST /update/check"
echo "$chk" | jq -c .
[ "$(echo "$chk" | jq -r '.update_available // .check.update_available')" = true ] || die "the check found no update to $tag"
[ "$(echo "$chk" | jq -r '.latest_version // .check.latest_version')" = "$tag" ] || die "the check's latest is not $tag"

# The automatic download stages the services and this app's package. A stage
# call is harmless when it is already running (it joins it).
api POST /update/stage '{}' > /dev/null
staged=""
for _ in $(seq 1 240); do
  st="$(api GET /update/status)"
  case "$(echo "$st" | jq -r '.stage.phase')" in
    staged) staged=1; break ;;
    failed) die "staging failed: $(echo "$st" | jq -c .stage)" ;;
  esac
  sleep 2
done
[ -n "$staged" ] || die "not staged after 8 minutes: $(echo "$st" | jq -c .stage)"
log "staged $tag; $(lap)"

# ---- the click -----------------------------------------------------------------------
tgo=$SECONDS
api POST /update/apply '{"mode":"when_idle"}' | jq -c '{pending_request, supervisor}' || die "POST /update/apply"

# The window's countdown panel answers proceed at 0; do what it does, once,
# when the countdown starts. No answer would also be fine (mads up goes ahead
# at the deadline), so a miss here is not an error.
answered=""
for _ in $(seq 1 120); do
  ph="$(jq -r '.switch.phase // ""' "$MADS_HOME/run/up.json" 2>/dev/null)"
  if [ "$ph" = countdown ] && [ -z "$answered" ]; then
    api POST /update/countdown '{"action":"proceed"}' | jq -c . ; answered=1
  fi
  case "$ph" in done) break ;; rolled_back|failed) die "mads up reported $(jq -c .switch "$MADS_HOME/run/up.json")" ;; esac
  # The old app quits at done and clears up.json: gone with phase done seen, or no file.
  [ -f "$MADS_HOME/run/up.json" ] || break
  sleep 0.5
done
log "services switched $((SECONDS - tgo))s after the click (countdown answered: ${answered:-no})"

# ---- the old app quits, the new one comes up ---------------------------------------
# Quit and relaunch are both visible in shell-ready.json: a new file (newer than
# the click) naming the tag, written by another pid.
newready=""
for _ in $(seq 1 180); do
  v="$(ready_ver)"
  p="$(jq -r '.pid // 0' "$MADS_HOME/run/shell-ready.json" 2>/dev/null)"
  if { [ "$v" = "${tag#v}" ] || [ "$v" = "$tag" ]; } && [ "$p" != "$old_ready_pid" ]; then newready=1; break; fi
  [ -f "$MADS_HOME/run/app-update-failed.json" ] && die "the watchdog gave up on the new app: $(cat "$MADS_HOME/run/app-update-failed.json")"
  sleep 1
done
[ -n "$newready" ] || die "the relaunched app did not write run/shell-ready.json for $tag within 3 minutes (shell-ready now: $(cat "$MADS_HOME/run/shell-ready.json" 2>/dev/null))"
log "relaunched app ready $((SECONDS - tgo))s after the click: $(jq -c . "$MADS_HOME/run/shell-ready.json")"
kill -0 "$apppid" 2>/dev/null && die "the previous app (pid $apppid) is still running"
newpid="$(jq -r .pid "$MADS_HOME/run/shell-ready.json")"
kill -0 "$newpid" 2>/dev/null || die "the relaunched app (pid $newpid) is not running"

# ---- assert -----------------------------------------------------------------------------
fail=0
bad() { log "FAIL: $*"; fail=1; }
ok=""
for _ in $(seq 1 60); do
  st="$(api GET /update/status 2>/dev/null)" && [ "$(echo "$st" | jq -r .current_version 2>/dev/null)" = "$tag" ] && { ok=1; break; }
  sleep 1
done
[ -n "$ok" ] || bad "/update/status current_version is not $tag"
for a in "$data_port" "$router_port" "$update_port"; do
  curl -sS -m 10 -f -H "Authorization: Bearer $tok" "http://127.0.0.1:$a/health" > /dev/null || bad "service on port $a is not healthy"
done
[ "$(jq -r .version "$MADS_HOME/current/VERSION.json" 2>/dev/null)" = "$tag" ] || bad "current/VERSION.json is not $tag"

[ "$(sha256 "$app")" = "$want_new" ] || bad "the AppImage on disk is not $tag's (sha256 $(sha256 "$app"), want $want_new)"
[ -f "$app.previous" ] && [ "$(sha256 "$app.previous")" = "$want_prev" ] || bad "$app.previous is not $prev's AppImage"
[ -x "$app" ] || bad "the new AppImage is not executable"
[ ! -f "$MADS_HOME/run/app-update-failed.json" ] || bad "run/app-update-failed.json exists"
if [ -f "$MADS_HOME/logs/relaunch.log" ]; then
  grep -qiE "restor|did not come up|exited before" "$MADS_HOME/logs/relaunch.log" && bad "the watchdog acted: $(cat "$MADS_HOME/logs/relaunch.log")"
fi

# update.switched exactly once (it is written by the new mads up's flush).
ev="$(api GET '/events?since=0&types=update.switched' 2>/dev/null)"
n="$(echo "$ev" | jq 'length' 2>/dev/null || echo "?")"
[ "$n" = 1 ] || bad "update.switched appears $n times in the event log, want 1: $(echo "$ev" | head -c 600)"

[ "$fail" = 0 ] || die "the app upgrade did not check out"
log "PASS: the app $prev upgraded to $tag and relaunched on linux/$arch in $((SECONDS - tgo))s after the click ($(lap) total)"
exit 0
