#!/bin/sh
# Build the vendored InkOS Studio SPA into pb/inkos/studio/ui/dist.
#
# # Why this is a script and not a `go generate` line
#
# Studio is a React + Vite application in ANOTHER repository. Three things have to
# happen on every build and none of them belongs in a Go comment:
#
#   1. The upstream workspace has to be installed and CORE has to be built first.
#      Studio's client value-imports four modules through core's SUBPATH exports
#      (`@actalk/inkos-core/interactive-film/evaluator` and friends), and those
#      exports point at `packages/core/dist/`. A fresh checkout has no `dist`, so a
#      build that skips this step fails with "Rollup failed to resolve import" —
#      which reads as a missing dependency rather than an unbuilt workspace.
#
#   2. Every absolute path in the output has to be re-pointed at the module's mount
#      prefix. Vite emits `/assets/...` and the application hardcodes `/api/v1/...`,
#      and BOTH of those collide with the host: `/assets` belongs to the Memos SPA
#      and `/api` belongs to PocketBase itself. Left alone, Studio's `/api/v1/books`
#      would shadow the framework's own routes and `http.ServeMux` would panic on the
#      overlapping patterns.
#
#   3. The AGPL text has to travel with the bytes. See the licence note below.
#
# # The prefix rewrite is a byte rewrite, and that is deliberate
#
# The bundle contains 27 occurrences of `/api/v1`, all of them ROUTE ROOTS (the
# `BASE` constant, the SSE URL and the invalidation-path table). None is a substring
# of an unrelated token, so rewriting the literal is exact rather than approximate.
# The script refuses to proceed if it finds an occurrence it does not recognise as a
# route root, because a future upstream change that introduces a false positive
# (say `/api/v1` inside a longer word) would otherwise be silently corrupted.
#
# # The licence
#
# Studio is AGPL-3.0-only, and riff is MIT. The combined binary is therefore
# distributed under AGPL terms, which is an operator decision recorded in
# DECISIONS.md. This script copies upstream's LICENSE next to the built assets so
# the terms travel with the bytes instead of living only in a commit message.
set -eu

UPSTREAM="${RIFF_INKOS_DIR:-$HOME/github.com/inkos}"
OUT_DIR="$(cd "$(dirname "$0")/.." && pwd)/pb/inkos/studio/ui/dist"
PREFIX="${RIFF_INKOS_STUDIO_PREFIX:-/ink/studio}"

# The API prefix the SPA is rewritten to. It is deliberately NOT under `/api`:
# `/api/*` is PocketBase's own namespace, and a module that registered routes there
# would fight the framework for every path.
API_PREFIX="${RIFF_INKOS_STUDIO_API_PREFIX:-/ink/api/v1}"

if [ ! -d "$UPSTREAM/packages/studio" ]; then
    echo "build_inkos_studio: no Studio checkout at $UPSTREAM" >&2
    echo "  set RIFF_INKOS_DIR to the inkos repository root" >&2
    exit 1
fi

# pnpm must run under the Node in ~/.local/bin: the v20 on PATH dies with
# "No such built-in module: node:sqlite".
PATH="$HOME/.local/bin:$PATH"
export PATH

echo "build_inkos_studio: installing the upstream workspace"
( cd "$UPSTREAM" && pnpm install --no-frozen-lockfile --ignore-scripts >/dev/null )

# Core must be BUILT before Studio: its subpath exports resolve to dist/.
if [ ! -f "$UPSTREAM/packages/core/dist/index.js" ]; then
    echo "build_inkos_studio: building @actalk/inkos-core (its subpath exports need dist/)"
    ( cd "$UPSTREAM" && pnpm --filter @actalk/inkos-core build >/dev/null )
fi

echo "build_inkos_studio: building the Studio client"
( cd "$UPSTREAM/packages/studio" && pnpm build:client >/dev/null )

SRC="$UPSTREAM/packages/studio/dist"
if [ ! -f "$SRC/index.html" ]; then
    echo "build_inkos_studio: the build produced no index.html" >&2
    exit 1
fi

# Guard the rewrite: every `/api/v1` in the output must be a route root, which is to
# say it must be followed by a path separator, a quote, a backtick or the end of a
# template expression. Anything else means upstream put the literal somewhere this
# script does not understand, and a blind rewrite would corrupt it.
echo "build_inkos_studio: checking the /api/v1 occurrences are route roots"
UNEXPECTED="$(grep -ohE '.{0,4}/api/v1.{0,2}' "$SRC"/assets/*.js 2>/dev/null |
    grep -vE '/api/v1(["`/]|$)' | head -5 || true)"
if [ -n "$UNEXPECTED" ]; then
    echo "build_inkos_studio: found /api/v1 occurrences that are not route roots:" >&2
    echo "$UNEXPECTED" >&2
    echo "  refusing to rewrite blindly" >&2
    exit 1
fi

echo "build_inkos_studio: staging into $OUT_DIR"
rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"
cp -R "$SRC"/. "$OUT_DIR"/

# The two rewrites. Both are exact string substitutions on built output:
#   /api/v1  -> the module's API prefix (the SPA's request base)
#   /assets  -> the module's asset prefix (Vite's root-absolute asset URLs)
# index.html gets the asset rewrite; the bundles get both, because a chunk may
# reference an asset path as well as an API path.
for file in "$OUT_DIR"/index.html "$OUT_DIR"/assets/*.js "$OUT_DIR"/assets/*.css; do
    [ -f "$file" ] || continue
    sed -i \
        -e "s#/api/v1#${API_PREFIX}#g" \
        -e "s#\"/assets/#\"${PREFIX}/assets/#g" \
        -e "s#'/assets/#'${PREFIX}/assets/#g" \
        -e "s#\`/assets/#\`${PREFIX}/assets/#g" \
        "$file"
done

# The licence travels with the bytes.
if [ -f "$UPSTREAM/LICENSE" ]; then
    cp "$UPSTREAM/LICENSE" "$OUT_DIR/LICENSE-AGPL-3.0.txt"
else
    echo "build_inkos_studio: WARNING upstream has no LICENSE; AGPL text not copied" >&2
fi

# A note naming what these bytes are, so an operator who finds them in a binary is
# not left guessing which project they came from.
cat > "$OUT_DIR/VENDORED.txt" <<EOF
InkOS Studio (packages/studio), built from $UPSTREAM.

  License: AGPL-3.0-only (see LICENSE-AGPL-3.0.txt)
  Upstream: https://github.com/Narcooo/inkos

This directory is BUILD OUTPUT. It is produced by scripts/build_inkos_studio.sh and
is not hand-edited: the paths inside it were rewritten to this instance's mount
prefix ($PREFIX) and API prefix ($API_PREFIX).
EOF

echo "build_inkos_studio: done"
