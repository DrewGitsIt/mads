#!/bin/sh
# isolated.sh CMD... runs CMD with no way to reach the live install:
# - a fresh network namespace (its own loopback; ports 17373-17380 there are
#   not the host's), entered as your own uid (not root: tests that check
#   file modes or process owners give wrong answers as root) with every
#   capability dropped;
# - HOME and XDG_* in a scratch dir, MADS_HOME and MADS_DATA_DIR unset (an
#   agent's shell here exports MADS_HOME=<the live install>);
# - Go's caches pinned to the real ones (moving HOME would move them, and
#   nothing can be downloaded inside the namespace), the toolchain pinned to
#   go.mod's. Run it from the repo root.
# From the first audit (docs: the skill's SKILL.md, "Isolation").
set -eu
SCRATCH="${TQA_HOME:?set TQA_HOME to your own scratch dir, e.g. $W/home (SKILL.md: Scratch is yours alone)}"
mkdir -p "$SCRATCH"
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOPATH="$(go env GOPATH)"
export GOPROXY=off GOTOOLCHAIN="$(sed -n 's/^toolchain //p' go.mod)"
export HOME="$SCRATCH" XDG_CONFIG_HOME="$SCRATCH/.config" XDG_DATA_HOME="$SCRATCH/.local/share" \
  XDG_CACHE_HOME="$SCRATCH/.cache" XDG_STATE_HOME="$SCRATCH/.local/state"
unset MADS_HOME MADS_DATA_DIR
exec unshare --map-current-user --keep-caps -n sh -c \
  'ip link set lo up && exec setpriv --ambient-caps=-all --inh-caps=-all --bounding-set=-all -- "$@"' sh "$@"
