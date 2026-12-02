#!/bin/sh
# version.sh prints this checkout's mads version, the value every build
# stamps into pkg/buildinfo (docs/RELEASES-DESIGN.md, R1 and decision 7):
#
#   v0.4.0                       a tagged release
#   v0.4.0-3-g561a23b            3 commits past it
#   v0.4.0-3-g561a23b-dirty      ...with uncommitted edits to tracked files
#   v0.0.0-1834-g561a23b         no release tag yet (commit count, then sha)
#
# "-dirty" means edits to tracked files only: untracked files (drafts,
# mockups) don't count, matching `git describe --dirty`. Prints nothing
# outside a git checkout, and the build reads as unstamped.
#
#   go build -ldflags "-X github.com/drewkidwell/mads/pkg/buildinfo.version=$(sh scripts/version.sh)" ...
set -eu

cd "$(dirname "$0")/.."
git rev-parse --git-dir >/dev/null 2>&1 || exit 0

if v="$(git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null)"; then
    printf '%s\n' "$v"
    exit 0
fi

dirty=""
git diff --quiet HEAD -- 2>/dev/null || dirty="-dirty"
printf 'v0.0.0-%s-g%s%s\n' "$(git rev-list --count HEAD)" "$(git rev-parse --short HEAD)" "$dirty"
