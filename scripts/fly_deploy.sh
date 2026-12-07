#!/bin/sh
#
# Shell choice: this script is intentionally POSIX sh (NOT bash). It runs
# unchanged under dash, bash, ksh, and zsh's `sh` emulation, so a `sh
# scripts/fly_deploy.sh` invocation from a zsh terminal, the
# `dash`-based default in Alpine / Debian / Ubuntu, or the `/bin/sh`
# that GoLand's "Shell Script" run config picks when it cannot find
# the shebang's interpreter all behave identically. There are no
# bash-only entry points inside.
#
# Deploy the most-recently-pushed `registry.fly.io/ravine:dev` image to
# the `ravine` Fly app, then run a smoke test against the caddy-routed
# health endpoint. The image must already be in the Fly registry
# (run scripts/dev_image_push.sh first, or the matching GoLand config).
#
# `fly deploy --image …` resolves the reference on the Fly side and
# never reads the local docker daemon — a local-only tag like
# `riff:dev` would fail with `Could not find image
# "docker.io/library/riff:dev"`. The push step is therefore load-bearing
# and not silently absorbed here.
#
# The smoke test path is the *sub-path* the SPA is mounted under
# (`/memos/api/health` for the default Caddyfile.fly.community layout).
# It is caddy-routed, exactly like the `[http_service.checks].path`
# setting in fly.toml, so it proves the whole chain: Fly edge -> caddy ->
# prefix strip -> riff -> PocketBase. A root `/api/health` is routed too
# (see smoke test 5), but it exercises a different chain and would not
# catch a broken /memos/* strip.

set -eu

# --- Configuration (env-overridable) -----------------------------------------
: "${RIFF_FLY_APP:=ravine}"
: "${RIFF_FLY_REGISTRY:=registry.fly.io/ravine:dev}"
# `Caddyfile.fly.community` mounts riff under /memos/; the default.
# Override to `https://<app>.fly.dev/api/health` for the root-mounted
# `Caddyfile.fly` layout (see the Caddyfile row in AGENTS.md).
: "${RIFF_FLY_SMOKE_PATH:=/memos/api/health}"
: "${RIFF_FLY_SMOKE_HOST:=${RIFF_FLY_APP}.fly.dev}"
# The forum is mounted at /forum on riff's own listener, so this path is
# the same in EVERY caddy layout (it is a riff mount point, not a caddy
# layout choice). It is a knob only so a future re-mount stays testable.
: "${RIFF_FLY_FORUM_PATH:=/forum/}"
# The InkOS Studio workbench. Like the forum's path this is a riff mount
# point (pb/inkos's Prefix + /studio) rather than a caddy layout choice, so
# it is the same everywhere. It is the path that proves /ink is being
# PROXIED VERBATIM and not 308'd into /memos.
: "${RIFF_FLY_INK_PATH:=/ink/studio}"
# The BARE prefix, which every layout 308s to RIFF_FLY_INK_PATH. riff's
# inkos module serves /ink/health, /ink/api/... and /ink/studio and nothing
# at the bare prefix, so without the redirect the request falls through to
# riff's own Memos SPA catch-all, which answers index.html with a 200 for a
# URL that names a different module — the "something answered" shape that a
# status-only check cannot tell from "the right app answered".
: "${RIFF_FLY_INK_BARE:=/ink}"
: "${RIFF_FLY_SMOKE_TIMEOUT:=10}"

# --- Preconditions -----------------------------------------------------------
repo_root="$(git rev-parse --show-toplevel 2>/dev/null || true)"
if [ -z "${repo_root}" ]; then
  echo "Not inside a git working tree." >&2
  exit 1
fi
cd "${repo_root}"

# The official Fly installer drops `flyctl` at ~/.fly/bin/flyctl, which is
# NOT on the default PATH that GoLand / CI / cron / non-interactive shells
# inherit (it's only set in interactive shell rc files like ~/.zshrc).
# Pick it up from there so the script works regardless of how it's invoked.
if ! command -v fly >/dev/null 2>&1; then
  for _fly_bin in "$HOME/.fly/bin" "$HOME/bin" "/opt/homebrew/bin" "/usr/local/bin"; do
    if [ -x "$_fly_bin/fly" ]; then
      export PATH="$_fly_bin:$PATH"
      break
    fi
  done
fi
if ! command -v fly >/dev/null 2>&1; then
  echo "fly (flyctl) not on PATH; install it from https://fly.io/docs/flyctl/install/." >&2
  exit 1
fi

# --- Deploy ------------------------------------------------------------------
echo ">> fly deploy -a ${RIFF_FLY_APP} --image ${RIFF_FLY_REGISTRY} -y"
fly deploy -a "${RIFF_FLY_APP}" --image "${RIFF_FLY_REGISTRY}" -y

# --- Smoke tests -------------------------------------------------------------
# Five checks, all must pass:
#   1. The caddy-routed riff health endpoint (SPA sub-path mount is alive).
#   2. The static site is reachable at the document root. `Caddyfile.fly.community`
#      (the default) serves the baked Jekyll _site/ at /, so a GET / must
#      return 200. A 308 to /memos/ means the @spa exclusion list is
#      missing the bare path and a future Caddyfile edit has regressed the
#      same bug as the "caddy redirects root visits" incident on 2026-10-14.
#
#   3. The forum module answers at /forum/ (a riff mount, so its prefix
#      must reach riff UNCHANGED). A 308 to /memos/forum means the
#      @spa exclusion list in Caddyfile.fly.community lost /forum, and
#      stripping the prefix would 404 every absolute /forum/assets/...
#      bundle URL the SPA shell ships.
#
#   4. PocketBase's OWN endpoints answer at the host ROOT: `/_/` (the
#      dashboard shell) and `/api/health` (the REST API). Both must be
#      200 WITH NO REDIRECT. A 308 to /memos/_/ or /memos/api/health
#      means the root proxy blocks (/`/_`, `/_/*`, `/api`, `/api/*`) are
#      missing or the @spa matcher is not excluding them — the URLs
#      PocketBase's own docs, its first-boot install link and every API
#      client use. A client that does not follow a redirect on POST never
#      reaches the API at all in that state.
#
#   5. riff's MCP endpoint answers at the host ROOT (`/mcp`), with a real
#      JSON-RPC `initialize` handshake. It is a POST, so the check is not
#      the GET probe the others use: an MCP client posts to exactly the URL
#      it was configured with, and a 308 into /memos/ — or a 200 carrying the
#      SPA's index.html — is a client that never connects.
#
# Checks 2 and 3 use -m timeout (not -fsS) because `-f` makes curl exit non-zero
# on 3xx and we explicitly want to inspect the 308 to assert which
# redirect target caddy chose. The case-statement below greps
# %{redirect_url} for /memos/ to distinguish the bug from a healthy
# 308 elsewhere (e.g. a future `redir` that canonicalises trailing
# slashes on the static site itself).

echo
echo ">> Smoke test 1/6: curl -fsS -m ${RIFF_FLY_SMOKE_TIMEOUT} https://${RIFF_FLY_SMOKE_HOST}${RIFF_FLY_SMOKE_PATH}"
curl -fsS -m "${RIFF_FLY_SMOKE_TIMEOUT}" "https://${RIFF_FLY_SMOKE_HOST}${RIFF_FLY_SMOKE_PATH}"
echo
echo "OK: ${RIFF_FLY_SMOKE_PATH} on ${RIFF_FLY_SMOKE_HOST} is healthy."

echo
echo ">> Smoke test 2/6: curl -sS -m ${RIFF_FLY_SMOKE_TIMEOUT} -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}\\n' https://${RIFF_FLY_SMOKE_HOST}/"
_root_probe=$(curl -sS -m "${RIFF_FLY_SMOKE_TIMEOUT}" -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}' "https://${RIFF_FLY_SMOKE_HOST}/" || true)
echo "${_root_probe}"
_root_code=$(echo "${_root_probe}" | sed -n 's/^http_code=\([0-9][0-9][0-9]\).*/\1/p')
_root_redirect=$(echo "${_root_probe}" | sed -n 's/^.*redirect_url=\(.*\)$/\1/p')
case "${_root_code}" in
  200)
    echo "OK: / on ${RIFF_FLY_SMOKE_HOST} serves the static site."
    ;;
  3[0-9][0-9])
    case "${_root_redirect}" in
      *"/memos"*|*"/memos/"*)
        echo "FAIL: / on ${RIFF_FLY_SMOKE_HOST} is being redirected to the SPA." >&2
        echo "      The Caddyfile.fly.community @spa matcher is missing the bare" >&2
        echo "      path '/' from its 'not path' exclusion list. Add it next to" >&2
        echo "      /index.html (see scripts/Caddyfile.fly.community line 144)." >&2
        exit 1
        ;;
      *)
        echo "FAIL: / on ${RIFF_FLY_SMOKE_HOST} returned ${_root_code} -> ${_root_redirect}" >&2
        echo "      (expected 200 with the static site body, or a static-site-canonicalising 308)." >&2
        exit 1
        ;;
    esac
    ;;
  *)
    echo "FAIL: / on ${RIFF_FLY_SMOKE_HOST} returned ${_root_code}" >&2
    echo "      (expected 200 with the static site body)." >&2
    exit 1
    ;;
esac

echo
echo ">> Smoke test 3/6: curl -sS -m ${RIFF_FLY_SMOKE_TIMEOUT} -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}\n' https://${RIFF_FLY_SMOKE_HOST}${RIFF_FLY_FORUM_PATH}"
_forum_probe=$(curl -sS -m "${RIFF_FLY_SMOKE_TIMEOUT}" -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}' "https://${RIFF_FLY_SMOKE_HOST}${RIFF_FLY_FORUM_PATH}" || true)
echo "${_forum_probe}"
_forum_code=$(echo "${_forum_probe}" | sed -n 's/^http_code=\([0-9][0-9][0-9]\).*/\1/p')
_forum_redirect=$(echo "${_forum_probe}" | sed -n 's/^.*redirect_url=\(.*\)$/\1/p')
case "${_forum_code}" in
  200)
    echo "OK: ${RIFF_FLY_FORUM_PATH} on ${RIFF_FLY_SMOKE_HOST} serves the forum shell."
    ;;
  3[0-9][0-9])
    case "${_forum_redirect}" in
      *"/memos"*)
        echo "FAIL: ${RIFF_FLY_FORUM_PATH} on ${RIFF_FLY_SMOKE_HOST} is being redirected into the SPA." >&2
        echo "      The Caddyfile.fly.community @spa matcher is missing /forum and" >&2
        echo "      /forum/* from its 'not path' exclusion list, so the forum sibling" >&2
        echo "      is 308'd to the wrong app. Add them next to /wiki and /wiki/*." >&2
        exit 1
        ;;
      *)
        echo "FAIL: ${RIFF_FLY_FORUM_PATH} on ${RIFF_FLY_SMOKE_HOST} returned ${_forum_code} -> ${_forum_redirect}" >&2
        echo "      (expected 200; the forum is a verbatim-proxied sibling of /memos/)." >&2
        exit 1
        ;;
    esac
    ;;
  *)
    echo "FAIL: ${RIFF_FLY_FORUM_PATH} on ${RIFF_FLY_SMOKE_HOST} returned ${_forum_code}" >&2
    echo "      (expected 200). Check the caddy /forum matcher and that riff's" >&2
    echo "      forum module is registered (RIFF_FORUM_BASE_PATH defaults to /forum)." >&2
    exit 1
    ;;
esac
echo
echo ">> Smoke test 4/6: a bare ${RIFF_FLY_INK_BARE} must 308 to ${RIFF_FLY_INK_PATH}, and ${RIFF_FLY_INK_PATH} must serve the InkOS Studio shell"

# The SHORT spelling first. Every layout redirects it to the workbench, and
# the thing this pins is WHICH app answers: without the redirect the request
# reaches riff and its Memos SPA catch-all answers index.html with a 200 —
# a green status for a URL that belongs to another module.
_ink_bare_probe=$(curl -sS -m "${RIFF_FLY_SMOKE_TIMEOUT}" -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}' "https://${RIFF_FLY_SMOKE_HOST}${RIFF_FLY_INK_BARE}" || true)
echo "${_ink_bare_probe}"
_ink_bare_code=$(echo "${_ink_bare_probe}" | sed -n 's/^http_code=\([0-9][0-9][0-9]\).*/\1/p')
_ink_bare_redirect=$(echo "${_ink_bare_probe}" | sed -n 's/^.*redirect_url=\(.*\)$/\1/p')
case "${_ink_bare_code}" in
  308)
    case "${_ink_bare_redirect}" in
      *"${RIFF_FLY_INK_PATH}")
        echo "OK: ${RIFF_FLY_INK_BARE} on ${RIFF_FLY_SMOKE_HOST} 308s to the workbench."
        ;;
      *)
        echo "FAIL: ${RIFF_FLY_INK_BARE} on ${RIFF_FLY_SMOKE_HOST} 308s to ${_ink_bare_redirect}, not ${RIFF_FLY_INK_PATH}." >&2
        exit 1
        ;;
    esac
    ;;
  200)
    echo "FAIL: ${RIFF_FLY_INK_BARE} on ${RIFF_FLY_SMOKE_HOST} answered 200 instead of redirecting." >&2
    echo "      No layout serves the bare prefix, so a 200 here is riff's Memos SPA" >&2
    echo "      catch-all answering index.html for a URL that names the InkOS module." >&2
    echo "      Add the @inkRoot redirect to the caddy config in use (all three carry it)." >&2
    exit 1
    ;;
  *)
    echo "FAIL: ${RIFF_FLY_INK_BARE} on ${RIFF_FLY_SMOKE_HOST} returned ${_ink_bare_code} -> ${_ink_bare_redirect}" >&2
    echo "      (expected 308 to ${RIFF_FLY_INK_PATH})." >&2
    exit 1
    ;;
esac

_ink_probe=$(curl -sS -m "${RIFF_FLY_SMOKE_TIMEOUT}" -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}' "https://${RIFF_FLY_SMOKE_HOST}${RIFF_FLY_INK_PATH}" || true)
echo "${_ink_probe}"
_ink_code=$(echo "${_ink_probe}" | sed -n 's/^http_code=\([0-9][0-9][0-9]\).*/\1/p')
_ink_redirect=$(echo "${_ink_probe}" | sed -n 's/^.*redirect_url=\(.*\)$/\1/p')
case "${_ink_code}" in
  200)
    echo "OK: ${RIFF_FLY_INK_PATH} on ${RIFF_FLY_SMOKE_HOST} serves the InkOS Studio shell."
    ;;
  3[0-9][0-9])
    case "${_ink_redirect}" in
      *"/memos"*)
        echo "FAIL: ${RIFF_FLY_INK_PATH} on ${RIFF_FLY_SMOKE_HOST} is being redirected into the SPA." >&2
        echo "      The Caddyfile.fly.community @spa matcher is missing /ink and" >&2
        echo "      /ink/* from its 'not path' exclusion list, so the InkOS sibling" >&2
        echo "      is 308'd to the wrong app. Add them next to /wiki and /forum." >&2
        exit 1
        ;;
      *)
        echo "FAIL: ${RIFF_FLY_INK_PATH} on ${RIFF_FLY_SMOKE_HOST} returned ${_ink_code} -> ${_ink_redirect}" >&2
        echo "      (expected 200; the InkOS module is a verbatim-proxied sibling of" >&2
        echo "      /memos/ and /ink/studio is a leaf of it, so nothing should redirect here.)" >&2
        exit 1
        ;;
    esac
    ;;
  *)
    echo "FAIL: ${RIFF_FLY_INK_PATH} on ${RIFF_FLY_SMOKE_HOST} returned ${_ink_code}" >&2
    echo "      (expected 200). Check the caddy /ink matcher and that riff's inkos" >&2
    echo "      module is registered (RIFF_INKOS_BASE_PATH / pb/inkos's Prefix" >&2
    echo "      defaults to /ink) and that the Studio assets are embedded" >&2
    echo "      (sh scripts/build_inkos_studio.sh)." >&2
    exit 1
    ;;
esac



echo
echo ">> Smoke test 5/6: curl -sS -m ${RIFF_FLY_SMOKE_TIMEOUT} -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}\\n' https://${RIFF_FLY_SMOKE_HOST}/_/ and /api/health"

# PocketBase's own surface, at the ROOT of the host. Both paths are
# served VERBATIM by the caddy blocks for /_ , /_/* , /api and /api/* ,
# so a redirect here means those blocks are missing or the @spa matcher
# is not excluding them.
for _pb_path in /_/ /api/health; do
  _pb_probe=$(curl -sS -m "${RIFF_FLY_SMOKE_TIMEOUT}" -o /dev/null -w 'http_code=%{http_code} redirect_url=%{redirect_url}' "https://${RIFF_FLY_SMOKE_HOST}${_pb_path}" || true)
  echo "${_pb_path} -> ${_pb_probe}"
  _pb_code=$(echo "${_pb_probe}" | sed -n 's/^http_code=\([0-9][0-9][0-9]\).*/\1/p')
  _pb_redirect=$(echo "${_pb_probe}" | sed -n 's/^.*redirect_url=\(.*\)$/\1/p')
  case "${_pb_code}" in
    200)
      ;;
    3[0-9][0-9])
      echo "FAIL: ${_pb_path} on ${RIFF_FLY_SMOKE_HOST} is being redirected -> ${_pb_redirect}" >&2
      echo "      PocketBase's own endpoints must answer at the ROOT of the host," >&2
      echo "      verbatim. Add the /_ , /_/* , /api and /api/* handle blocks to" >&2
      echo "      scripts/Caddyfile.fly.community AND those four paths to the @spa" >&2
      echo "      matcher's 'not path' exclusion list, or the SPA redirect wins." >&2
      exit 1
      ;;
    *)
      echo "FAIL: ${_pb_path} on ${RIFF_FLY_SMOKE_HOST} returned ${_pb_code}" >&2
      echo "      (expected 200: the PocketBase dashboard / REST API at the root)." >&2
      exit 1
      ;;
  esac
done
echo "OK: /_/ and /api/health on ${RIFF_FLY_SMOKE_HOST} reach riff at the root."

echo
echo ">> Smoke test 6/6: an MCP initialize handshake against https://${RIFF_FLY_SMOKE_HOST}/mcp"

# A real JSON-RPC initialize. The endpoint answers application/json (or an
# event stream) for a POST, so a 200 carrying the SPA's index.html is the
# failure this catches: a client would parse markup as JSON-RPC and report
# a protocol error that says nothing about the routing.
_mcp_body='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"riff-smoke","version":"0"}}}'
_mcp_probe=$(curl -sS -m "${RIFF_FLY_SMOKE_TIMEOUT}" -o /dev/null \
  -w 'http_code=%{http_code} content_type=%{content_type} redirect_url=%{redirect_url}' \
  -X POST "https://${RIFF_FLY_SMOKE_HOST}/mcp" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -d "${_mcp_body}" || true)
echo "${_mcp_probe}"
_mcp_code=$(echo "${_mcp_probe}" | sed -n 's/^http_code=\([0-9][0-9][0-9]\).*/\1/p')
_mcp_type=$(echo "${_mcp_probe}" | sed -n 's/^.*content_type=\([^ ]*\).*/\1/p')
_mcp_redirect=$(echo "${_mcp_probe}" | sed -n 's/^.*redirect_url=\(.*\)$/\1/p')
case "${_mcp_code}" in
  200)
    case "${_mcp_type}" in
      application/json*|text/event-stream*)
        echo "OK: /mcp on ${RIFF_FLY_SMOKE_HOST} answers the MCP handshake."
        ;;
      *)
        echo "FAIL: /mcp on ${RIFF_FLY_SMOKE_HOST} answered 200 as ${_mcp_type}, not JSON-RPC." >&2
        echo "      That is the SPA's index.html: caddy is not proxying /mcp to riff," >&2
        echo "      so the path falls through to the file_server (or to the SPA)." >&2
        echo "      Add the /mcp and /mcp/* handle blocks to scripts/Caddyfile.fly.community" >&2
        echo "      AND those two paths to the @spa matcher's 'not path' exclusion list." >&2
        exit 1
        ;;
    esac
    ;;
  3[0-9][0-9])
    echo "FAIL: /mcp on ${RIFF_FLY_SMOKE_HOST} is being redirected -> ${_mcp_redirect}" >&2
    echo "      The MCP endpoint must answer at the ROOT of the host, verbatim." >&2
    echo "      Check the /mcp and /mcp/* handle blocks and the @spa exclusion list." >&2
    exit 1
    ;;
  *)
    echo "FAIL: /mcp on ${RIFF_FLY_SMOKE_HOST} returned ${_mcp_code}" >&2
    echo "      (expected 200 with a JSON-RPC reply from the MCP service.)" >&2
    exit 1
    ;;
esac
