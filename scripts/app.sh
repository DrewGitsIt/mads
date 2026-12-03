#!/usr/bin/env bash
# The local end-to-end entry point (until W7 packaging does this properly):
# ensures the Data Service, Router and Mesh Service are up, then launches the
# Electron app.
# Services it starts — and every session and pipeline child under them — are
# stopped again when the app exits; services that were
# already running are left alone — but only reused if they were launched from
# THIS checkout (their /health reports it), since the Router serves the UI
# from its own cwd's ui/dist: a Router left running by another checkout would
# show that checkout's UI and backend with no hint. MADS_REUSE_SERVICES=1
# reuses whatever is running anyway; --restart stops whatever is running and
# starts fresh services from this checkout. See usage() below.
set -euo pipefail

usage() {
  cat <<'USAGE'
Usage: scripts/app.sh [--installed] [--restart]

Start the Data Service, Router and Mesh Service (built from this checkout)
if they aren't running, then launch the Electron app. When the app exits
(quit, Ctrl-C), everything this script started stops with it: the Mesh
Service, the Router, every session and pipeline child it runs, then the Data
Service. The Mesh Service is how other devices reach this one; it listens
only on this device's mesh network (Settings -> Paired devices), nowhere
until one is set up.

First makes sure the install token exists ($MADS_HOME/local.token, default
~/.mads; see docs/LOCAL-FRONT-DOOR-DESIGN.md): the services and the app need it.

A service already answering on its port is reused only if its /health says it
was launched from this checkout (it is not rebuilt; restart it to pick up Go
changes). One from another checkout, or an older build that doesn't say, is
refused. The Mesh Service has no local port: it's found by the pid in
$MADS_HOME/run/mesh.lock, and reused only if it runs from this checkout.

Options:
  --installed Run the services from the install under $MADS_HOME/current
              (make install-local; mads versions) instead of building them
              from this checkout. They run from the resolved
              $MADS_HOME/versions/<name>/bin, so a later `mads versions
              switch` can't mix versions into them; the Router serves that
              install's ui/ and starts its session and pipeline children
              from the same directory. Nothing is built. A running Data
              Service or Router is reused only if its /health version is the
              current install's (and, for a dirty build, it runs from that
              directory); the Mesh Service only if it runs from the current
              install's directory. Otherwise it's refused, as above: use
              --installed --restart. Errors if nothing is installed.
  --restart   First stop whatever is running (any checkout, any build): the
              Mesh Service, the Router, every session and pipeline child,
              including ones a dead Router left behind, then the Data
              Service. Then build and start fresh ones from this checkout.
              Any agent turn in progress is cut off; sessions start again on
              their next message.
  -h, --help  Show this help.

Environment:
  MADS_REUSE_SERVICES=1  Reuse running services even if they come from
                         another checkout or an older build.
  MADS_DATA_ADDR         Data Service address (default localhost:17374).
  MADS_ROUTER_ADDR       Router address (default localhost:17373).
  MADS_APP_LOG_DIR       Where the service logs go (default /tmp).
  MADS_APP_NO_UI=1       Start the services but not the Electron app; wait
                         for Ctrl-C (or SIGTERM), then stop them as above.
USAGE
}

restart=0 installed=0
for arg in "$@"; do
  case "$arg" in
    --installed) installed=1 ;;
    --restart) restart=1 ;;
    -h | --help) usage; exit 0 ;;
    *)
      echo "app.sh: unknown argument: $arg" >&2
      usage >&2
      exit 2
      ;;
  esac
done

# Physical path (-P): services report os.Getwd(), and the comparison below
# must not trip over a symlinked checkout.
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$REPO_ROOT"

# Every binary is stamped with this checkout's version (pkg/buildinfo,
# scripts/version.sh), the same as `make build`.
GO_LDFLAGS="-X github.com/drewkidwell/mads/pkg/buildinfo.version=$(sh scripts/version.sh)"

DATA_ADDR="${MADS_DATA_ADDR:-localhost:17374}"
ROUTER_ADDR="${MADS_ROUTER_ADDR:-localhost:17373}"
UPDATE_ADDR="${MADS_UPDATE_ADDR:-localhost:17376}"
LOG_DIR="${MADS_APP_LOG_DIR:-/tmp}"

# Every build here uses exactly go.mod's toolchain, downloading it if this
# machine's Go is another version: services built with different Go
# versions behaved differently over the mesh (HTTP/2 on pinned connections,
# before Go 1.27). GOTOOLCHAIN set by the caller wins.
if [ -z "${GOTOOLCHAIN:-}" ]; then
  GOTOOLCHAIN="$(sed -n 's/^toolchain //p' go.mod)"
  [ -n "$GOTOOLCHAIN" ] && export GOTOOLCHAIN
fi

# The local front door (docs/LOCAL-FRONT-DOOR-DESIGN.md D7): every Router and
# Data Service API call needs the install token in $MADS_HOME/local.token.
# Make sure it exists before anything starts (the services would create it
# too, but this also covers reusing services and Electron's first read), then
# read it for our own /health calls. `mads token ensure` refuses a token file
# other users can read.
MADS_HOME_DIR="${MADS_HOME:-$HOME/.mads}"

# --installed: run from the directory current points at, RESOLVED now, so the
# processes' executable paths are the real versions/<name>/bin (a process
# starts its own children from its executable's directory; resolving here
# keeps the whole tree on this version even if current is switched later).
# The cwd stays the checkout: it's what sessions fall back to and what
# /health reports, so everything the install needs is passed as an absolute path.
INSTALL_DIR=""
if [ "$installed" = 1 ]; then
  if [ ! -L "$MADS_HOME_DIR/current" ] || ! INSTALL_DIR="$(cd "$MADS_HOME_DIR/current" 2>/dev/null && pwd -P)"; then
    echo "app.sh: --installed needs an install at $MADS_HOME_DIR/current, and there is none." >&2
    echo "Run make install-local (or mads versions install DIR --switch) first." >&2
    exit 1
  fi
  for f in bin/mads bin/data bin/router bin/session bin/mesh bin/pipeline bin/update ui/index.html VERSION.json; do
    if [ ! -e "$INSTALL_DIR/$f" ]; then
      echo "app.sh: the install at $INSTALL_DIR is incomplete: $f is missing." >&2
      exit 1
    fi
  done
  MADS_BIN="$INSTALL_DIR/bin/mads"
else
  go build -ldflags "$GO_LDFLAGS" -o bin/mads ./cmd/mads
  MADS_BIN="./bin/mads"
fi
MADS_HOME="$MADS_HOME_DIR" "$MADS_BIN" token ensure >/dev/null
TOKEN=""
IFS= read -r TOKEN < "$MADS_HOME_DIR/local.token" || true

# curl with the token, which goes in on stdin (printf is a builtin), never in
# an argv another user could read with ps.
authed_curl() {
  printf 'header = "Authorization: Bearer %s"\n' "$TOKEN" | curl -K - "$@"
}

# What this script started, stopped again on exit (and only that: services it
# reused belong to whoever started them).
started_data="" started_update="" started_router="" started_mesh=""
cleanup() {
  # A second Ctrl-C mustn't abandon the stop halfway.
  trap '' INT TERM
  [ -z "$started_mesh" ] || stop_pid "$started_mesh" "Mesh Service"
  if [ -n "$started_router" ]; then
    stop_pid "$started_router" "Router"
    # A --restart elsewhere may have replaced our Router with a new one; its
    # children aren't ours to stop.
    local other
    other="$(listener_pid "$ROUTER_ADDR")"
    if [ -n "$other" ] && [ "$other" != "$started_router" ]; then
      echo "app.sh: another Router (pid $other) runs on $ROUTER_ADDR now; leaving its sessions alone"
    else
      sweep_children
    fi
  fi
  [ -z "$started_update" ] || stop_pid "$started_update" "Update Service"
  [ -z "$started_data" ] || stop_pid "$started_data" "Data Service"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

up() { curl -sf -o /dev/null "$1" 2>/dev/null; }

# Wait for a service we just spawned, bounded. Three ways this used to hang or
# lie, all of which cost real debugging time:
#   - the child dies instantly (port already taken by something else) and the
#     old `until up ...; do sleep 0.2; done` spun forever, so we check liveness;
#   - a FOREIGN server owns the port, in which case the child is dead but the
#     probe is answered by the impostor — the liveness check fires first;
#   - it is merely slow, so we cap the wait instead of blocking forever.
# On failure, print the service's own log: that log is where the actual cause
# ("bind: address already in use") is written, and nobody thinks to look.
wait_up() { # <url> <pid> <name> <logfile>
  local url="$1" pid="$2" name="$3" logfile="$4" i
  for ((i = 0; i < 150; i++)); do          # 150 * 0.2s = 30s
    if up "$url"; then return 0; fi
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "app.sh: $name exited during startup — last lines of $logfile:" >&2
      tail -n 10 "$logfile" >&2 || true
      return 1
    fi
    sleep 0.2
  done
  echo "app.sh: $name did not answer $url within 30s — last lines of $logfile:" >&2
  tail -n 10 "$logfile" >&2 || true
  return 1
}

# One string field out of /health's flat JSON object. No jq dependency; the
# values are paths and timestamps, so a plain unescaped match is enough.
health_field() { # <json> <key>
  printf '%s' "$1" | sed -n 's/.*"'"$2"'":"\([^"]*\)".*/\1/p'
}

# The pid listening on addr's port, or empty — best effort (lsof may be absent).
listener_pid() { # <addr>
  command -v lsof >/dev/null 2>&1 || return 0
  lsof -nP -iTCP:"${1##*:}" -sTCP:LISTEN -t 2>/dev/null | head -n 1 || true
}

# A pid's cwd, for builds whose /health predates `root` — best effort.
pid_cwd() { # <pid>
  [ -n "$1" ] || return 0
  if [ -e "/proc/$1/cwd" ]; then
    readlink "/proc/$1/cwd" 2>/dev/null || true
  elif command -v lsof >/dev/null 2>&1; then
    lsof -a -p "$1" -d cwd -Fn 2>/dev/null | sed -n 's/^n//p' | head -n 1 || true
  fi
}

# A service already answers on addr: reuse it only if it was launched from
# this checkout, else stop with what's running and how to get out of it.
check_reuse() { # <addr> <display name> <extra stop note>
  local addr="$1" name="$2" note="$3" body root started pid where
  # root and started_at are only for the token's holder.
  body="$(authed_curl -sf "http://$addr/health" 2>/dev/null || true)"
  root="$(health_field "$body" root)"
  started="$(health_field "$body" started_at)"
  [ -n "$root" ] && [ -d "$root" ] && root="$(cd "$root" && pwd -P)"
  if [ "$root" = "$REPO_ROOT" ] || [ "${MADS_REUSE_SERVICES:-}" = 1 ]; then
    echo "app.sh: reusing the $name already running on $addr${root:+ from $root}${started:+ (started $started)} — not rebuilt, so restart it to pick up Go changes"
    return 0
  fi
  pid="$(listener_pid "$addr")"
  local why="This checkout is $REPO_ROOT, so you'd be looking at the other checkout's code."
  if [ -n "$root" ]; then
    where="a $name from $root is already running on $addr${started:+ (started $started)}"
  else
    where="a $name is already running on $addr, but it is an older build that doesn't report which checkout it is from"
    why="This checkout is $REPO_ROOT; that one may be serving another checkout's code, and is at least older than this one's."
    local cwd
    cwd="$(pid_cwd "$pid")"
    [ -n "$cwd" ] && where="$where (its working directory is $cwd)"
  fi
  {
    echo "app.sh: $where."
    echo "$why"
    echo "Run scripts/app.sh --restart to stop it and start this checkout's services${note}, or quit the app and stop that $name${pid:+ (pid $pid)} yourself, or set MADS_REUSE_SERVICES=1 to use it anyway."
  } >&2
  exit 1
}

# A pid's executable path, for --installed's reuse rule — best effort.
pid_exe() { # <pid>
  local exe
  [ -n "$1" ] || return 0
  if [ -e "/proc/$1/exe" ]; then
    exe="$(readlink "/proc/$1/exe" 2>/dev/null || true)"
  else
    exe="$(ps -o comm= -p "$1" 2>/dev/null || true)" # full path on macOS
  fi
  exe="${exe% (deleted)}"
  case "$exe" in /*) printf '%s\n' "$exe" ;; esac
}

# The current install's own version of one program, from its VERSION.json.
install_service_version() { # <program>
  sed -n 's/^ *"'"$1"'": *"\([^"]*\)".*/\1/p' "$INSTALL_DIR/VERSION.json" | head -n 1
}

# --installed: a service already answers on addr. Reuse it only if it is the
# install's own version of <program>. Two dirty builds of one commit carry
# the same version string, so a dirty one must also be running from the
# current install's directory; a clean version is the same build wherever it
# runs from (decision 7).
check_reuse_installed() { # <addr> <display name> <program> <extra stop note>
  local addr="$1" name="$2" prog="$3" note="$4" body ver want started pid exe ok=0
  body="$(authed_curl -sf "http://$addr/health" 2>/dev/null || true)"
  ver="$(health_field "$body" version)"
  started="$(health_field "$body" started_at)"
  want="$(install_service_version "$prog")"
  pid="$(listener_pid "$addr")"
  exe="$(pid_exe "$pid")"
  if [ -n "$ver" ] && [ "$ver" = "$want" ]; then
    if [ -n "$exe" ] && [ "${exe#"$INSTALL_DIR"/}" != "$exe" ]; then
      ok=1
    elif [ "${ver%-dirty}" = "$ver" ]; then
      ok=1
    fi
  fi
  if [ "$ok" = 1 ] || [ "${MADS_REUSE_SERVICES:-}" = 1 ]; then
    echo "app.sh: reusing the $name already running on $addr (version ${ver:-unknown}${started:+, started $started})"
    return 0
  fi
  {
    if [ -n "$ver" ]; then
      echo "app.sh: a $name of version $ver is already running on $addr${started:+ (started $started)}${exe:+ from $exe}."
    else
      echo "app.sh: a $name is already running on $addr, but it is an older build that doesn't report its version."
    fi
    echo "The current install ($INSTALL_DIR) has ${prog} ${want:-unknown}${ver:+, and a dirty build only matches when it runs from that directory}."
    echo "Run scripts/app.sh --installed --restart to stop it and start the current install's services${note}, or quit the app and stop that $name${pid:+ (pid $pid)} yourself, or set MADS_REUSE_SERVICES=1 to use it anyway."
  } >&2
  exit 1
}

# --installed: a Mesh Service is already running; reuse it only if it runs
# from the current install's directory.
check_mesh_reuse_installed() { # <pid>
  local pid="$1" exe
  exe="$(pid_exe "$pid")"
  if [ -n "$exe" ] && [ "${exe#"$INSTALL_DIR"/}" != "$exe" ]; then
    echo "app.sh: reusing the Mesh Service already running (pid $pid) from $exe"
    return 0
  fi
  if [ "${MADS_REUSE_SERVICES:-}" = 1 ]; then
    echo "app.sh: reusing the Mesh Service already running (pid $pid)${exe:+ from $exe}"
    return 0
  fi
  {
    echo "app.sh: a Mesh Service is already running (pid $pid)${exe:+ from $exe}."
    echo "The current install is $INSTALL_DIR, so other devices would reach another version's code."
    echo "Run scripts/app.sh --installed --restart to stop it and start the current install's, or stop pid $pid yourself, or set MADS_REUSE_SERVICES=1 to use it anyway."
  } >&2
  exit 1
}

# The Mesh Service: one per mads home, holding $MADS_HOME/run/mesh.lock
# with its pid (it has no local port to find it by, and may listen nowhere).
MESH_LOCK="$MADS_HOME_DIR/run/mesh.lock"

# The running Mesh Service's pid, or empty: the lock file's pid, if that
# process is alive and is a mesh binary (a stale file's pid may be reused).
mesh_pid() {
  local pid comm
  [ -f "$MESH_LOCK" ] || return 0
  IFS= read -r pid < "$MESH_LOCK" || true
  case "$pid" in '' | *[!0-9]*) return 0 ;; esac
  kill -0 "$pid" 2>/dev/null || return 0
  comm="$(ps -o comm= -p "$pid" 2>/dev/null || true)"
  case "$comm" in mesh | */mesh) echo "$pid" ;; esac
}

# --restart: SIGTERM the running Mesh Service and wait for it to go.
stop_mesh() {
  local pid root i
  pid="$(mesh_pid)"
  [ -n "$pid" ] || return 0
  root="$(pid_cwd "$pid")"
  if ! kill -TERM "$pid" 2>/dev/null; then
    echo "app.sh: could not signal the Mesh Service (pid $pid); stop it yourself and run app.sh again." >&2
    exit 1
  fi
  for ((i = 0; i < 50; i++)); do # 50 * 0.2s = 10s
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "app.sh: stopped Mesh Service pid $pid${root:+ from $root}"
      return 0
    fi
    sleep 0.2
  done
  echo "app.sh: the Mesh Service (pid $pid) is still running 10s after SIGTERM; stop it yourself and run app.sh again." >&2
  exit 1
}

# A Mesh Service is already running: reuse it only if it runs from this
# checkout (its working directory), as for the others.
check_mesh_reuse() { # <pid>
  local pid="$1" cwd
  cwd="$(pid_cwd "$pid")"
  [ -n "$cwd" ] && [ -d "$cwd" ] && cwd="$(cd "$cwd" && pwd -P)"
  if [ "$cwd" = "$REPO_ROOT" ] || [ "${MADS_REUSE_SERVICES:-}" = 1 ]; then
    echo "app.sh: reusing the Mesh Service already running (pid $pid)${cwd:+ from $cwd} — not rebuilt, so restart it to pick up Go changes"
    return 0
  fi
  {
    echo "app.sh: a Mesh Service is already running (pid $pid)${cwd:+ from $cwd}."
    echo "This checkout is $REPO_ROOT, so other devices would reach the other checkout's code."
    echo "Run scripts/app.sh --restart to stop it and start this checkout's, or stop pid $pid yourself, or set MADS_REUSE_SERVICES=1 to use it anyway."
  } >&2
  exit 1
}

ROUTER_STOP_NOTE="stopping the Router also ends the agent sessions and pipeline runs it is running: a turn in progress is cut off, and sessions start again on their next message"

# Stop one service process and wait for it to EXIT, not just for its port to
# free: a Router closes its listener first and stops its children after, so a
# free port says nothing about what is still running. SIGTERM, then SIGKILL
# only after budget seconds, said out loud — a full stop must leave nothing.
stop_pid() { # <pid> <display name> [budget seconds, default 30]
  local pid="$1" name="$2" budget="${3:-30}" i
  kill -0 "$pid" 2>/dev/null || return 0
  kill -TERM "$pid" 2>/dev/null || true
  echo "app.sh: stopping $name (pid $pid)…"
  for ((i = 0; i < budget * 5; i++)); do
    kill -0 "$pid" 2>/dev/null || return 0
    sleep 0.2
  done
  echo "app.sh: the $name (pid $pid) is still running ${budget}s after SIGTERM; killing it" >&2
  kill -KILL "$pid" 2>/dev/null || true
}

# Stop every session and pipeline child still running — whatever the Router
# didn't stop, and any a Router that died left behind. `mads ps` finds them by
# their sockets under $MADS_HOME/run and asks each one for its pid. Each child
# leads its own process group (the Router spawns them so), and the group is
# what's signaled, so their agent CLIs and MCP servers go too.
sweep_children() {
  local pids=() pid pgid i alive
  while read -r pid; do
    [[ "$pid" =~ ^[0-9]+$ ]] && pids+=("$pid")
  done < <(MADS_HOME="$MADS_HOME_DIR" "$MADS_BIN" ps -router "http://$ROUTER_ADDR" 2>/dev/null | awk 'NR > 1 { print $3 }')
  [ "${#pids[@]}" -gt 0 ] || return 0
  echo "app.sh: ${#pids[@]} session/pipeline child(ren) still running after the Router stopped: ${pids[*]}" >&2
  signal_children() { # <signal>
    for pid in "${pids[@]}"; do
      pgid="$(ps -o pgid= -p "$pid" 2>/dev/null | tr -d ' ')"
      if [ "$pgid" = "$pid" ]; then
        kill "-$1" -- "-$pid" 2>/dev/null || true
      else
        kill "-$1" "$pid" 2>/dev/null || true
      fi
    done
  }
  signal_children TERM
  for ((i = 0; i < 75; i++)); do # 75 * 0.2s = 15s: a pipeline takes up to 10s
    alive=0
    for pid in "${pids[@]}"; do
      kill -0 "$pid" 2>/dev/null && alive=1
    done
    [ "$alive" = 1 ] || return 0
    sleep 0.2
  done
  echo "app.sh: killing the children still running 15s after SIGTERM" >&2
  signal_children KILL
}

# --restart: stop whatever LISTENS on addr's port — by port, never by process
# name — and wait for that process to exit.
stop_listener() { # <addr> <display name>
  local addr="$1" name="$2" pid body root started
  if ! command -v lsof >/dev/null 2>&1; then
    if up "http://$addr/health"; then
      echo "app.sh: --restart needs lsof to find the $name listening on $addr; stop it yourself and run app.sh again." >&2
      exit 1
    fi
    return 0
  fi
  pid="$(listener_pid "$addr")"
  if [ -z "$pid" ]; then
    if up "http://$addr/health"; then
      echo "app.sh: something answers on $addr but lsof shows no listening pid for it (another user's process?); stop it yourself and run app.sh again." >&2
      exit 1
    fi
    return 0
  fi
  body="$(authed_curl -sf "http://$addr/health" 2>/dev/null || true)"
  root="$(health_field "$body" root)"
  started="$(health_field "$body" started_at)"
  [ -n "$root" ] || root="$(pid_cwd "$pid")"
  stop_pid "$pid" "$name"
  echo "app.sh: stopped $name pid $pid${root:+ from $root}${started:+ (started $started)}"
}

if [ "$restart" = 1 ]; then
  # Mesh Service, then Router, so neither runs against a missing service;
  # the children next, while the Data Service is still up for their own
  # shutdown.
  stop_mesh
  stop_listener "$ROUTER_ADDR" "Router"
  sweep_children
  stop_listener "$UPDATE_ADDR" "Update Service"
  stop_listener "$DATA_ADDR" "Data Service"
fi

# Check all four before starting any, so a refusal leaves nothing behind.
data_running=0 update_running=0 router_running=0 mesh_running=0
if up "http://$DATA_ADDR/health"; then
  data_running=1
  if [ "$installed" = 1 ]; then
    check_reuse_installed "$DATA_ADDR" "Data Service" data ""
  else
    check_reuse "$DATA_ADDR" "Data Service" ""
  fi
fi
if up "http://$UPDATE_ADDR/health"; then
  update_running=1
  if [ "$installed" = 1 ]; then
    check_reuse_installed "$UPDATE_ADDR" "Update Service" update ""
  else
    check_reuse "$UPDATE_ADDR" "Update Service" ""
  fi
fi
if up "http://$ROUTER_ADDR/health"; then
  router_running=1
  if [ "$installed" = 1 ]; then
    check_reuse_installed "$ROUTER_ADDR" "Router" router " ($ROUTER_STOP_NOTE)"
  else
    check_reuse "$ROUTER_ADDR" "Router" " ($ROUTER_STOP_NOTE)"
  fi
fi
running_mesh="$(mesh_pid)"
if [ -n "$running_mesh" ]; then
  mesh_running=1
  if [ "$installed" = 1 ]; then
    check_mesh_reuse_installed "$running_mesh"
  else
    check_mesh_reuse "$running_mesh"
  fi
fi

# The Update Service is not critical (it asks Data and the Router only when a
# request arrives): start it first so its boot overlaps Data's, and wait for it
# last. If it won't come up, the rest carries on and /update/* answers 502.
if [ "$update_running" = 0 ]; then
  update_cmd=./bin/update
  if [ "$installed" = 1 ]; then update_cmd="$INSTALL_DIR/bin/update"; else go build -ldflags "$GO_LDFLAGS" -o bin/update ./services/update; fi
  set -m
  "$update_cmd" -addr "$UPDATE_ADDR" -data-url "http://$DATA_ADDR" -router-url "http://$ROUTER_ADDR" >> "$LOG_DIR/mads-update.log" 2>&1 &
  started_update=$!
  set +m
fi

if [ "$data_running" = 0 ]; then
  data_cmd=./bin/data
  if [ "$installed" = 1 ]; then data_cmd="$INSTALL_DIR/bin/data"; else go build -ldflags "$GO_LDFLAGS" -o bin/data ./services/data; fi
  # Its own process group (set -m): a Ctrl-C reaches this script and the
  # app, never the services directly, so cleanup decides the stop order.
  set -m
  "$data_cmd" -addr "$DATA_ADDR" >> "$LOG_DIR/mads-data.log" 2>&1 &
  started_data=$!
  set +m
  wait_up "http://$DATA_ADDR/health" "$started_data" "data service" "$LOG_DIR/mads-data.log"
  echo "app.sh: started data service ($DATA_ADDR)"
fi

if [ "$router_running" = 0 ]; then
  router_args=(-session-cmd ./bin/session -update-addr "$UPDATE_ADDR")
  router_cmd=./bin/router
  if [ "$installed" = 1 ]; then
    router_cmd="$INSTALL_DIR/bin/router"
    router_args=(-session-cmd "$INSTALL_DIR/bin/session" -ui-dist "$INSTALL_DIR/ui" -update-addr "$UPDATE_ADDR")
  else
    go build -ldflags "$GO_LDFLAGS" -o bin/router ./services/router
    go build -ldflags "$GO_LDFLAGS" -o bin/session ./services/session
  fi
  set -m
  "$router_cmd" -addr "$ROUTER_ADDR" -data-url "http://$DATA_ADDR" "${router_args[@]}" >> "$LOG_DIR/mads-router.log" 2>&1 &
  started_router=$!
  set +m
  wait_up "http://$ROUTER_ADDR/health" "$started_router" "router" "$LOG_DIR/mads-router.log"
  echo "app.sh: started router ($ROUTER_ADDR)"
fi

if [ "$mesh_running" = 0 ]; then
  mesh_cmd=./bin/mesh
  if [ "$installed" = 1 ]; then mesh_cmd="$INSTALL_DIR/bin/mesh"; else go build -ldflags "$GO_LDFLAGS" -o bin/mesh ./services/mesh; fi
  set -m
  "$mesh_cmd" -router-url "http://$ROUTER_ADDR" -data-url "http://$DATA_ADDR" >> "$LOG_DIR/mads-mesh.log" 2>&1 &
  started_mesh=$!
  set +m
  # No local port to wait on: it's up once it holds the lock (it then
  # follows the Data Service and Router by itself).
  mesh_up=0
  for ((i = 0; i < 50; i++)); do # 50 * 0.2s = 10s
    if ! kill -0 "$started_mesh" 2>/dev/null; then
      echo "app.sh: Mesh Service exited during startup — last lines of $LOG_DIR/mads-mesh.log:" >&2
      tail -n 10 "$LOG_DIR/mads-mesh.log" >&2 || true
      exit 1
    fi
    if [ "$(mesh_pid)" = "$started_mesh" ]; then mesh_up=1; break; fi
    sleep 0.2
  done
  if [ "$mesh_up" = 0 ]; then
    echo "app.sh: Mesh Service didn't take $MESH_LOCK within 10s — last lines of $LOG_DIR/mads-mesh.log:" >&2
    tail -n 10 "$LOG_DIR/mads-mesh.log" >&2 || true
    exit 1
  fi
  echo "app.sh: started Mesh Service"
fi

if [ -n "$started_update" ]; then
  if wait_up "http://$UPDATE_ADDR/health" "$started_update" "update service" "$LOG_DIR/mads-update.log"; then
    echo "app.sh: started update service ($UPDATE_ADDR)"
  else
    echo "app.sh: continuing without the Update Service; /update/* answers 502 until it is started" >&2
  fi
fi

if [ "${MADS_APP_NO_UI:-}" = 1 ]; then
  echo "app.sh: services up; no app (MADS_APP_NO_UI=1). Ctrl-C to stop them."
  while :; do sleep 1; done
fi

# Electron has no postinstall and `npm ci` (via `make build`) wipes its
# lazily-downloaded binary, so it can be missing again since the last launch.
# Install it here rather than trusting install day; it's a cheap stat when
# nothing is wrong. Same call decides
# whether this host can sandbox the renderer at all.
# shellcheck source=scripts/ensure-electron.sh
. "$REPO_ROOT/scripts/ensure-electron.sh"
mads_ensure_electron
if mads_electron_needs_no_sandbox; then
  echo "app.sh: no usable renderer sandbox on this host — ELECTRON_DISABLE_SANDBOX=1" >&2
  export ELECTRON_DISABLE_SANDBOX=1
fi
# On macOS, launch the copy of Electron.app branded as mads (Dock label,
# menu bar, icon); a failure there is cosmetic, so fall back to the stock one.
app_bin="$(mads_app_bin)"
if ! mads_brand_app; then
  echo "app.sh: launching the stock Electron.app instead" >&2
  app_bin="$(mads_electron_bin)"
fi

# The Electron window loads the Router's own address; keep it on ROUTER_ADDR
# so MADS_ROUTER_ADDR moves the whole app, not just the backend. Exported
# before the build so it reaches both `vite build` and Electron.
export VITE_ROUTER_URL="${VITE_ROUTER_URL:-http://$ROUTER_ADDR}"

# What `npm --prefix ui start` does (build, then `electron .` from ui/), but
# with the binary chosen above rather than the one in electron's path.txt.
npm --prefix ui run build
(cd ui && "$app_bin" .)
