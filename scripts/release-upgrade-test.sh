#!/usr/bin/env bash
# release-upgrade-test.sh: prove that the previous published release updates
# itself to a given release through its own Update Service
# (docs/RELEASES-DESIGN.md, "December 4 additions"). Run by the release
# workflow's upgrade-test job on Linux and macOS, after the release is
# published as a prerelease and before it is promoted to latest.
#
#   scripts/release-upgrade-test.sh --repo OWNER/REPO --tag vX.Y.Z[-pre] [--prev TAG]
#
# What it does, all in a temp dir (HOME and MADS_HOME), on ports outside
# 17373-17380, with no Electron:
#   1. installs the previous release's services tarball for this os/arch the
#      way the app does: extract, then `mads versions install DIR --switch`;
#   2. starts it with `mads up` (no MADS_APP_* in the environment means no
#      shell: switchGate lets a services-only switch through, decision 22);
#   3. turns the developer feature flag on and points the update manifest URL
#      at the tag's manifest.json (PUT /config on the Router);
#   4. POST /update/check, /update/stage, waits until staged, POST
#      /update/apply {"mode":"when_idle"} and waits for `mads up` to switch;
#   5. asserts the version, the services' health, and the current/previous
#      pointers.
# It only uses API that the previous release already had. On any failure it
# prints the update status, up.json, update-events.json and the service logs.
#
# Needs: bash, curl, jq, tar, gh (GH_TOKEN) to list and download releases.
# Exit 0: upgraded. Exit 1: the upgrade failed. Exit 2: the test could not run.
set -u

repo="" tag="" prev=""
while [ $# -gt 0 ]; do
  case "$1" in
    --repo) repo="$2"; shift 2 ;;
    --tag) tag="$2"; shift 2 ;;
    --prev) prev="$2"; shift 2 ;;
    *) echo "usage: $0 --repo OWNER/REPO --tag TAG [--prev TAG]" >&2; exit 2 ;;
  esac
done
[ -n "$repo" ] && [ -n "$tag" ] || { echo "usage: $0 --repo OWNER/REPO --tag TAG [--prev TAG]" >&2; exit 2; }

log() { printf '[upgrade-test] %s\n' "$*"; }
die() { printf '[upgrade-test] ERROR: %s\n' "$1" >&2; FAILED=1; exit "${2:-1}"; }
FAILED=0

for t in curl jq tar gh; do command -v "$t" >/dev/null 2>&1 || die "needs $t" 2; done

case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) die "unsupported os $(uname -s)" 2 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) die "unsupported arch $(uname -m)" 2 ;; esac

sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi; }

# ---- the previous release ----------------------------------------------------
if [ -z "$prev" ]; then
  # Newest published (not draft) release other than this tag, prereleases
  # included: v0.1.0 follows v0.1.0-rc.16.
  prev="$(gh release list -R "$repo" --limit 50 --json tagName,isDraft,publishedAt \
    --jq "map(select(.isDraft | not) | select(.tagName != \"$tag\")) | sort_by(.publishedAt) | reverse | .[0].tagName // \"\"")" \
    || die "could not list releases of $repo" 2
fi
if [ -z "$prev" ]; then
  log "no earlier release of $repo; nothing to upgrade from. Skipping."
  exit 0
fi
log "upgrade $prev -> $tag on $os/$arch"

work="$(mktemp -d "${TMPDIR:-/tmp}/mads-upgrade.XXXXXX")" || die "mktemp" 2
# gh keeps its login under the real HOME; keep it findable.
export GH_CONFIG_DIR="${GH_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/gh}"
export HOME="$work/home"
export MADS_HOME="$work/mads"
mkdir -p "$HOME" "$MADS_HOME" "$work/dl" "$work/x"
logdir="$work/logs"
mkdir -p "$logdir"
export MADS_APP_LOG_DIR="$logdir"
# No shell: a services-only install, as a headless host has.
unset MADS_APP_KIND MADS_APP_VERSION MADS_SHELL_API MADS_APP_PATH MADS_APP_INSTALLER APPIMAGE APPDIR

# Three free ports, never the defaults (17373-17376, mesh 17380).
free_port() {
  local p i
  for i in $(seq 1 200); do
    p=$((20000 + RANDOM % 20000))
    case " $used " in *" $p "*) continue ;; esac
    if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then used="$used $p"; echo "$p"; return 0; fi
  done
  return 1
}
used=""
data_port="$(free_port)"; router_port="$(free_port)"; update_port="$(free_port)"
export MADS_DATA_ADDR="127.0.0.1:$data_port" MADS_ROUTER_ADDR="127.0.0.1:$router_port" MADS_UPDATE_ADDR="127.0.0.1:$update_port"
log "work dir $work; data $data_port router $router_port update $update_port"

uppid=""
diagnostics() {
  echo "::group::diagnostics"
  echo "--- GET /update/status"
  [ -f "$MADS_HOME/local.token" ] && curl -s -m 10 -H "Authorization: Bearer $(cat "$MADS_HOME/local.token")" "http://$MADS_ROUTER_ADDR/update/status" | jq . 2>/dev/null
  for f in run/up.json update-events.json run/update-events.json; do
    [ -f "$MADS_HOME/$f" ] && { echo "--- $f"; cat "$MADS_HOME/$f"; echo; }
  done
  echo "--- versions"; ls -la "$MADS_HOME/versions" "$MADS_HOME/current" "$MADS_HOME/previous" 2>&1 | head -40
  for f in "$logdir"/*; do [ -f "$f" ] && { echo "--- $f (last 80 lines)"; tail -n 80 "$f"; }; done
  [ -f "$work/up.log" ] && { echo "--- mads up output"; tail -n 120 "$work/up.log"; }
  echo "::endgroup::"
}
cleanup() {
  rc=$?
  if [ "$rc" -ne 0 ] || [ "$FAILED" -ne 0 ]; then diagnostics; fi
  if [ -n "$uppid" ] && kill -0 "$uppid" 2>/dev/null; then
    kill -TERM "$uppid" 2>/dev/null
    for _ in $(seq 1 40); do kill -0 "$uppid" 2>/dev/null || break; sleep 1; done
    kill -KILL "$uppid" 2>/dev/null
  fi
  rm -rf "$work"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# ---- install the previous release ---------------------------------------------
asset_prev="mads-services_${prev}_${os}_${arch}.tar.gz"
gh release download "$prev" -R "$repo" -D "$work/dl" -p "$asset_prev" -p SHA256SUMS || die "could not download $asset_prev of $prev" 2
want="$(awk -v f="$asset_prev" '$2==f {print $1}' "$work/dl/SHA256SUMS")"
[ -n "$want" ] && [ "$(sha256 "$work/dl/$asset_prev")" = "$want" ] || die "$asset_prev does not match SHA256SUMS" 2
tar -xzf "$work/dl/$asset_prev" -C "$work/x" || die "could not extract $asset_prev" 2
"$work/x/bin/mads" versions install "$work/x" --switch || die "versions install of $prev failed" 2
mads="$MADS_HOME/current/bin/mads"
[ -x "$mads" ] || die "no $mads after install" 2
prev_name="$(basename "$(readlink "$MADS_HOME/current")")"
log "installed $prev as versions/$prev_name"

# ---- start it -----------------------------------------------------------------
: > "$work/up.log"
"$mads" up < /dev/null > "$work/up.out" 2> "$work/up.log" &
uppid=$!
for _ in $(seq 1 60); do
  grep -q '^mads up: ready' "$work/up.out" 2>/dev/null && break
  kill -0 "$uppid" 2>/dev/null || die "mads up exited early"
  sleep 1
done
grep -q '^mads up: ready' "$work/up.out" || die "mads up did not become ready in 60s"
log "$(cat "$work/up.out")"

tok="$(cat "$MADS_HOME/local.token")"
R="http://$MADS_ROUTER_ADDR"
api() { # method path [json body]
  local m="$1" p="$2" b="${3:-}"
  if [ -n "$b" ]; then
    curl -sS -m 60 -X "$m" -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' -d "$b" "$R$p"
  else
    curl -sS -m 60 -X "$m" -H "Authorization: Bearer $tok" "$R$p"
  fi
}

st="$(api GET /update/status)" || die "no /update/status"
log "running before: $(echo "$st" | jq -r .current_version)"
[ "$(echo "$st" | jq -r .current_version)" = "$prev" ] || die "expected the old services to report $prev"

# ---- point it at this tag's manifest ------------------------------------------
url="https://github.com/$repo/releases/download/$tag/manifest.json"
cfg="$(api GET /config)" || die "GET /config"
newcfg="$(echo "$cfg" | jq --arg u "$url" '.feature_flags.developer = true | .update_feed_url = $u')" || die "config edit"
out="$(api PUT /config "$newcfg")" || die "PUT /config"
[ "$(echo "$out" | jq -r '.update_feed_url // ""')" = "$url" ] || die "PUT /config did not take: $out"
log "developer flag on; manifest $url"

# ---- check, stage, apply --------------------------------------------------------
chk="$(api POST /update/check)" || die "POST /update/check"
echo "$chk" | jq -c .
[ "$(echo "$chk" | jq -r '.update_available // .check.update_available')" = true ] || die "the check found no update to $tag"
[ "$(echo "$chk" | jq -r '.latest_version // .check.latest_version')" = "$tag" ] || die "the check's latest is not $tag"

api POST /update/stage '{}' | jq -c . || die "POST /update/stage"
staged=""
for _ in $(seq 1 180); do
  st="$(api GET /update/status)"
  phase="$(echo "$st" | jq -r '.stage.phase')"
  case "$phase" in
    staged) staged=1; break ;;
    failed) die "staging failed: $(echo "$st" | jq -c .stage)" ;;
  esac
  sleep 2
done
[ -n "$staged" ] || die "not staged after 6 minutes: $(echo "$st" | jq -c .stage)"
log "staged $tag"

api POST /update/apply '{"mode":"when_idle"}' | jq -c '{pending_request, supervisor}' || die "POST /update/apply"

done_=""
for _ in $(seq 1 180); do
  upj="$(cat "$MADS_HOME/run/up.json" 2>/dev/null || echo '{}')"
  case "$(echo "$upj" | jq -r '.switch.phase // ""')" in
    done) done_=1; break ;;
    rolled_back|failed) die "mads up reported $(echo "$upj" | jq -c .switch)" ;;
  esac
  kill -0 "$uppid" 2>/dev/null || die "mads up exited during the switch"
  sleep 2
done
[ -n "$done_" ] || die "mads up did not finish switching in 6 minutes"
log "switch done: $(echo "$upj" | jq -c .switch)"

# ---- assert -------------------------------------------------------------------------
ok=""
for _ in $(seq 1 60); do
  st="$(api GET /update/status 2>/dev/null)" && [ "$(echo "$st" | jq -r .current_version 2>/dev/null)" = "$tag" ] && { ok=1; break; }
  sleep 1
done
[ -n "$ok" ] || die "/update/status current_version is not $tag"
for a in "$data_port" "$router_port" "$update_port"; do
  curl -sS -m 10 -f -H "Authorization: Bearer $tok" "http://127.0.0.1:$a/health" > /dev/null || die "service on port $a is not healthy"
done
log "services healthy, current_version $tag"

cur="$(basename "$(readlink "$MADS_HOME/current")")"
pre="$(basename "$(readlink "$MADS_HOME/previous")")"
log "current -> $cur, previous -> $pre"
[ "$pre" = "$prev_name" ] || die "previous is $pre, expected $prev_name"
[ "$cur" != "$prev_name" ] || die "current did not move"
[ "$("$MADS_HOME/current/bin/mads" version 2>/dev/null | grep -c "$tag")" -ge 1 ] || log "note: 'mads version' does not name $tag (not fatal)"
[ "$(jq -r .version "$MADS_HOME/versions/$cur/VERSION.json")" = "$tag" ] || die "versions/$cur/VERSION.json is not $tag"

log "PASS: $prev upgraded to $tag on $os/$arch"
exit 0
