#!/usr/bin/env bash
# rebuild-lite-ui.sh — rebuild the vendored Gowa-Lite frontend.
#
# Builds the Lite UI from the pinned Lite commit and copies its dist/
# output into src/internal/lite/ui/dist/ (vendored for go:embed, spec D5).
# It also copies the Lite license text ($LITE_DIR/LICENSE) into
# src/internal/lite/ui/LICENSE-GOWA-LITE (PR15): the vendored UI is
# Proprietary (evaluation only — see NOTICE.md), so the vendored copy
# of the license must never go stale. --check fails when the vendored
# copy differs from the source; a missing source license fails the
# script (it never invents license text).
#
# Safety (coordinator ruling): the script REFUSES to run when the Lite
# checkout has modified tracked files — staged or unstaged
# (git diff --quiet or git diff --cached --quiet fails) — or its HEAD
# is not the pinned commit, unless --force is passed. A forced run is
# recorded in src/internal/lite/ui/REBUILD-OVERRIDES.md. Untracked files
# alone do NOT block the build.
#
# Usage:
#   scripts/rebuild-lite-ui.sh [--check] [--force] [--lite-dir PATH]
#
#   --check     Build, then diff the fresh build against the vendored
#               dist/ and fail (exit 1) if they differ. Used by lite-ci.
#   --force     Override the pinned-commit / clean-tree guards; the
#               override is recorded in REBUILD-OVERRIDES.md.
#   --lite-dir  Path to the Gowa-Lite checkout (default: $LITE_DIR or
#               ~/workspace/Gowa-Lite).
#
# Environment:
#   LITE_DIR    Same as --lite-dir.
set -euo pipefail

PINNED_COMMIT="2cabd0c137255cb4396a2cda057246bbc442e855"
PINNED_SHORT="2cabd0c"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TARGET_DIR="$REPO_ROOT/src/internal/lite/ui/dist"
LICENSE_DST="$REPO_ROOT/src/internal/lite/ui/LICENSE-GOWA-LITE"
OVERRIDES_FILE="$REPO_ROOT/src/internal/lite/ui/REBUILD-OVERRIDES.md"

LITE_DIR="${LITE_DIR:-$HOME/workspace/Gowa-Lite}"
CHECK=0
FORCE=0

while [ $# -gt 0 ]; do
  case "$1" in
    --check) CHECK=1; shift ;;
    --force) FORCE=1; shift ;;
    --lite-dir) LITE_DIR="$2"; shift 2 ;;
    --lite-dir=*) LITE_DIR="${1#--lite-dir=}"; shift ;;
    -h|--help)
      sed -n '2,25p' "$0"
      exit 0
      ;;
    *)
      echo "rebuild-lite-ui.sh: unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

[ -d "$LITE_DIR/.git" ] || { echo "rebuild-lite-ui.sh: not a git checkout: $LITE_DIR" >&2; exit 1; }

HEAD="$(git -C "$LITE_DIR" rev-parse HEAD)"
DIRTY_REASON=""
if [ "$HEAD" != "$PINNED_COMMIT" ]; then
  DIRTY_REASON="HEAD is $HEAD, expected pinned commit $PINNED_COMMIT ($PINNED_SHORT)"
fi
if ! git -C "$LITE_DIR" diff --quiet || ! git -C "$LITE_DIR" diff --cached --quiet; then
  DIRTY_FILES="$( { git -C "$LITE_DIR" diff --name-only; git -C "$LITE_DIR" diff --cached --name-only; } | sort -u | tr '\n' ' ')"
  DIRTY_REASON="${DIRTY_REASON:+$DIRTY_REASON; }tracked tree is dirty (staged and/or unstaged changes): $DIRTY_FILES"
fi

if [ -n "$DIRTY_REASON" ]; then
  if [ "$FORCE" -eq 0 ]; then
    echo "rebuild-lite-ui.sh: REFUSING to build: $DIRTY_REASON" >&2
    echo "rebuild-lite-ui.sh: re-run with --force to override (the override is recorded)." >&2
    exit 1
  fi
  mkdir -p "$(dirname "$OVERRIDES_FILE")"
  {
    echo ""
    echo "## $(date -u +%Y-%m-%dT%H:%M:%SZ) — FORCED rebuild"
    echo ""
    echo "- Lite dir: $LITE_DIR"
    echo "- HEAD: $HEAD"
    echo "- Reason: $DIRTY_REASON"
    echo "- Built by: ${USER:-unknown} on $(hostname)"
  } >> "$OVERRIDES_FILE"
  echo "rebuild-lite-ui.sh: WARNING: forced rebuild recorded in $OVERRIDES_FILE" >&2
  echo "rebuild-lite-ui.sh: reason: $DIRTY_REASON" >&2
fi

echo "rebuild-lite-ui.sh: building Lite UI from $LITE_DIR (HEAD ${HEAD:0:7})..."
if [ ! -d "$LITE_DIR/node_modules" ]; then
  echo "rebuild-lite-ui.sh: node_modules missing — installing dependencies..."
  if [ -f "$LITE_DIR/package-lock.json" ]; then
    (cd "$LITE_DIR" && npm ci)
  else
    (cd "$LITE_DIR" && npm install)
  fi
fi
(cd "$LITE_DIR" && npm run build)

[ -f "$LITE_DIR/dist/index.html" ] || { echo "rebuild-lite-ui.sh: build produced no dist/index.html" >&2; exit 1; }

# PR15: the vendored UI license. The source must exist — a missing
# LICENSE in the Lite checkout fails the rebuild instead of the
# script inventing license text.
LICENSE_SRC="$LITE_DIR/LICENSE"
[ -f "$LICENSE_SRC" ] || { echo "rebuild-lite-ui.sh: no LICENSE in Lite checkout at $LICENSE_SRC — refusing to rebuild (license text must come from the Lite checkout, never invented)" >&2; exit 1; }

if [ "$CHECK" -eq 1 ]; then
  if [ ! -d "$TARGET_DIR" ]; then
    echo "rebuild-lite-ui.sh: --check FAILED: vendored dist/ is missing at $TARGET_DIR" >&2
    exit 1
  fi
  if diff -r "$LITE_DIR/dist" "$TARGET_DIR" > /tmp/rebuild-lite-ui-check.diff; then
    echo "rebuild-lite-ui.sh: --check OK: vendored dist/ matches a fresh build of Lite@$PINNED_SHORT."
  else
    echo "rebuild-lite-ui.sh: --check FAILED: vendored dist/ differs from a fresh build of Lite@$PINNED_SHORT:" >&2
    cat /tmp/rebuild-lite-ui-check.diff >&2
    echo "rebuild-lite-ui.sh: run scripts/rebuild-lite-ui.sh to re-vendor." >&2
    exit 1
  fi
  if ! cmp -s "$LICENSE_SRC" "$LICENSE_DST"; then
    echo "rebuild-lite-ui.sh: --check FAILED: vendored LICENSE-GOWA-LITE differs from $LICENSE_SRC (Lite@$PINNED_SHORT):" >&2
    diff "$LICENSE_SRC" "$LICENSE_DST" >&2 || true
    echo "rebuild-lite-ui.sh: run scripts/rebuild-lite-ui.sh to re-vendor." >&2
    exit 1
  fi
  echo "rebuild-lite-ui.sh: --check OK: vendored LICENSE-GOWA-LITE matches Lite@$PINNED_SHORT."
  exit 0
fi

mkdir -p "$(dirname "$TARGET_DIR")"
if command -v rsync >/dev/null 2>&1; then
  rsync -a --delete "$LITE_DIR/dist/" "$TARGET_DIR/"
else
  rm -rf "$TARGET_DIR"
  cp -r "$LITE_DIR/dist" "$TARGET_DIR"
fi
echo "rebuild-lite-ui.sh: vendored dist/ updated at $TARGET_DIR (Lite@$PINNED_SHORT)."
cp "$LICENSE_SRC" "$LICENSE_DST"
echo "rebuild-lite-ui.sh: vendored LICENSE-GOWA-LITE updated from $LICENSE_SRC (Lite@$PINNED_SHORT)."
