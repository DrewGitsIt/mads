#!/bin/sh
# build-release.sh builds a release's unsigned files (docs/RELEASES-DESIGN.md,
# R2a): per platform a services tarball, plus manifest.json and SHA256SUMS.
# scripts/sign-release.sh signs the manifest afterwards.
#
#   sh scripts/build-release.sh [-o OUTDIR] [--skip-gate] [--notes FILE]
#
# OUTDIR (default dist/release) ends up holding:
#   mads-services_<v>_<os>_<arch>.tar.gz   bin/{mads,data,router,session,pipeline,mesh,update}, ui/, VERSION.json
#   manifest.json  SHA256SUMS
#
# Refuses a dirty version always (active work never ships, decision 7), and
# anything but an exact tag unless MADS_RELEASE_ALLOW_UNTAGGED=1 (dry runs).
# Needs ui/node_modules (npm --prefix ui ci).
set -eu

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"

PLATFORMS="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"
# Same seven programs as pkg/installdir.Programs; the gate's RELEASE_PKGS
# list is the source (scripts/releasegate checks it).
PKGS="$(sed -n 's/^RELEASE_PKGS="\(.*\)"$/\1/p' scripts/release-gate.sh)"

log() { printf 'build-release: %s\n' "$*" >&2; }
die() { log "$*"; exit 1; }

OUT="$ROOT/dist/release"
SKIP_GATE=0
NOTES=""
while [ $# -gt 0 ]; do
    case "$1" in
        -o) [ $# -ge 2 ] || die "-o needs a directory"; OUT="$2"; shift 2 ;;
        --skip-gate) SKIP_GATE=1; shift ;;
        --notes) [ $# -ge 2 ] || die "--notes needs a file"; NOTES="$2"; shift 2 ;;
        *) die "usage: build-release.sh [-o OUTDIR] [--skip-gate] [--notes FILE]" ;;
    esac
done
[ -n "$PKGS" ] || die "no RELEASE_PKGS in scripts/release-gate.sh"

VERSION="$(sh scripts/version.sh)"
[ -n "$VERSION" ] || die "no version (not a git checkout?)"
case "$VERSION" in
    *-dirty) die "version $VERSION has uncommitted changes to tracked files; commit or stash them" ;;
esac
# An exact tag describes as itself; anything past a tag has -<n>-g<sha>.
if ! printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$' \
    || printf '%s\n' "$VERSION" | grep -Eq -- '-[0-9]+-g[0-9a-f]+$'; then
    [ "${MADS_RELEASE_ALLOW_UNTAGGED:-}" = 1 ] || die "version $VERSION is not a release tag (tag the commit, or set MADS_RELEASE_ALLOW_UNTAGGED=1 for a dry run)"
    log "WARNING: $VERSION is not a release tag; dry run"
fi
log "version $VERSION"

# The gate rebuilds dist/, so it runs before OUT is touched.
if [ "$SKIP_GATE" = 1 ]; then
    log "skipping the release gate"
else
    sh scripts/release-gate.sh
fi

mkdir -p "$OUT"
OUT="$(CDPATH= cd -- "$OUT" && pwd)"
rm -f "$OUT"/mads-services_*.tar.gz "$OUT"/manifest.json "$OUT"/manifest.json.sig "$OUT"/SHA256SUMS

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT INT TERM

log "building the UI"
# vite build only: `npm run build` also type-checks and compiles the Electron shell.
(cd ui && npm exec -- vite build)
[ -f ui/dist/index.html ] || die "ui/dist/index.html missing after the UI build"

go build -o "$WORK/release" ./tools/release
# No -trimpath: it makes Go leave -ldflags out of the binary's build info,
# and installdir reads each program's version from there (a stamp it can't
# find reads as "unstamped"). versionjson -expect below catches that.
# -s -w drops the symbol table and DWARF: about half the download, while
# panics still print full stack traces and the build info (with the stamp)
# stays readable.
LDFLAGS="-s -w -X github.com/drewkidwell/mads/pkg/buildinfo.version=$VERSION"
# Same bytes every time for the same commit: tar entries carry the commit time.
MTIME="$(git log -1 --format=%ct)"

for platform in $PLATFORMS; do
    os="${platform%/*}"
    arch="${platform#*/}"
    stage="$WORK/stage-$os-$arch"
    mkdir -p "$stage/bin"
    log "building $os/$arch"
    for pkg in $PKGS; do
        name="$(basename "$pkg")"
        CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -ldflags "$LDFLAGS" -o "$stage/bin/$name" "./$pkg" \
            || die "build $pkg for $os/$arch failed"
    done
    cp -R ui/dist "$stage/ui"
    "$WORK/release" versionjson -expect "$VERSION" -o "$stage/VERSION.json" "$stage/bin"
    "$WORK/release" pack -mtime "$MTIME" -o "$OUT/mads-services_${VERSION}_${os}_${arch}.tar.gz" "$stage"
    rm -rf "$stage"
done

# The mesh wire version is a constant in the mesh server; the manifest
# carries it so an updater can warn before a peer mismatch (decision 5).
MESH_API="$(sed -n 's/^const MeshAPI = \([0-9][0-9]*\)$/\1/p' services/mesh/internal/server/server.go)"
[ -n "$MESH_API" ] || die "can't read MeshAPI from services/mesh/internal/server/server.go"

set -- -dir "$OUT" -version "$VERSION" -mesh-api "$MESH_API"
[ -z "$NOTES" ] || set -- "$@" -notes-file "$NOTES"
"$WORK/release" manifest "$@"
log "wrote $OUT"
ls -l "$OUT" >&2
