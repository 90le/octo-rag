#!/usr/bin/env bash
# Install Octo git hooks (core.hooksPath -> scripts/git-hooks).
#
# Usage (from repo root):
#   ./scripts/install-git-hooks.sh
#
# Bypass hooks for one command:
#   SKIP_HOOKS=1 git commit ...
#   SKIP_HOOKS=1 git push ...
#
# Skip slow go test on pre-push:
#   HOOK_SKIP_TEST=1 git push ...

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
HOOKS_DIR="$ROOT/scripts/git-hooks"

if [[ ! -d "$HOOKS_DIR" ]]; then
  echo "hooks directory not found: $HOOKS_DIR" >&2
  exit 1
fi

chmod +x "$HOOKS_DIR"/common.sh "$HOOKS_DIR"/pre-commit "$HOOKS_DIR"/pre-push "$HOOKS_DIR"/post-merge

git -C "$ROOT" config core.hooksPath scripts/git-hooks

echo "Installed git hooks -> scripts/git-hooks"
echo "  pre-commit: whitespace, docs and identity guards, gofmt (auto-fix), golangci-lint (if installed)"
echo "  pre-push:   whitespace + PR gofmt, golangci-lint (if installed), app vet/test/build;"
echo "              cli/ and frontend/ checks when those directories change (like CI)"
echo ""
echo "Optional post-merge cleanup of newly merged topics: git config --local octo.cleanupMerged true"
echo "Optional: SKIP_HOOKS=1 or HOOK_SKIP_TEST=1 — see script header."
