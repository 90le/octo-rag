#!/usr/bin/env bash
# Verify that app checks cover unchanged callers and propagate failures.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
fixture="$(mktemp -d)"
trap 'rm -rf "$fixture"' EXIT
mkdir -p "$fixture/scripts/git-hooks" "$fixture/bin"
cp "$repo_root/scripts/git-hooks/common.sh" "$fixture/scripts/git-hooks/"
export HOOK_TEST_LOG="$fixture/go.log"
export LOG_FORMAT="legacy: %msg"
export WEKNORA_LOG_FORMAT="developer: %msg"
cat > "$fixture/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$HOOK_TEST_LOG"
case "$1" in
  list)
    [[ "${HOOK_TEST_FAIL:-}" != list ]] || exit 1
    printf '%s\n' example/internal/agent/tools example/internal/application/service example/docreader/proto
    ;;
  vet|test)
    if [[ "$1" == test && ( -n "${WEKNORA_LOG_FORMAT:-}" || "${WEKNORA_LOG_FORMAT+x}" != x ) ]]; then
      echo "App tests inherited the developer log template" >&2
      exit 1
    fi
    [[ "${HOOK_TEST_FAIL:-}" != "$1" ]] || exit 1
    ;;
  *) echo "Unexpected go invocation: $*" >&2; exit 1 ;;
esac
EOF
chmod +x "$fixture/bin/go"
export PATH="$fixture/bin:$PATH"
unset HOOK_SKIP_TEST HOOK_TEST_FAIL

run_checks() {
  bash -c 'source "$1"; run_app_vet_test' bash "$fixture/scripts/git-hooks/common.sh"
}

run_checks
cat > "$fixture/expected.log" <<'EOF'
list ./...
vet -tags sqlite_fts5 example/internal/agent/tools example/internal/application/service
test -tags sqlite_fts5 -count=1 example/internal/agent/tools example/internal/application/service
EOF
diff -u "$fixture/expected.log" "$HOOK_TEST_LOG"

# Keep the explicit local opt-out, but it must not skip vet.
: > "$HOOK_TEST_LOG"
HOOK_SKIP_TEST=1 run_checks
head -n 2 "$fixture/expected.log" > "$fixture/skip.log"
diff -u "$fixture/skip.log" "$HOOK_TEST_LOG"

for phase in list vet test; do
  : > "$HOOK_TEST_LOG"
  if HOOK_TEST_FAIL="$phase" run_checks > "$fixture/failure.log" 2>&1; then
    echo "App checks accepted a failing go $phase" >&2
    exit 1
  fi
  case "$phase" in
    list) head -n 1 "$fixture/expected.log" ;;
    vet) head -n 2 "$fixture/expected.log" ;;
    test) cat "$fixture/expected.log" ;;
  esac > "$fixture/failure-expected.log"
  diff -u "$fixture/failure-expected.log" "$HOOK_TEST_LOG"
done

# Octo's repository guards run before every commit: all scripts, in this
# order, and a failing one blocks the commit. Without a usable Python they are
# skipped with a message, because CI runs the same scripts.
mkdir -p "$fixture/scripts" "$fixture/empty-path"
export HOOK_TEST_PY_LOG="$fixture/python.log"
cat > "$fixture/bin/python3" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" != -c ]] || exit 0
printf '%s\n' "$*" >> "$HOOK_TEST_PY_LOG"
case "$*" in
  *"octo_brand.py --staged"|*"octo_brand.py --staged --write") [[ "${HOOK_TEST_FAIL:-}" != brand ]] ;;
  *check_docs.py) [[ "${HOOK_TEST_FAIL:-}" != docs ]] ;;
  *check_octo_identity.py) [[ "${HOOK_TEST_FAIL:-}" != identity ]] ;;
  *) echo "Unexpected python invocation: $*" >&2; exit 1 ;;
esac
EOF
chmod +x "$fixture/bin/python3"
cat > "$fixture/bin/git" <<'EOF'
#!/usr/bin/env bash
[[ "$*" == *"config --local --bool --get octo.normalizeBrand" ]] || exit 1
printf '%s\n' "${HOOK_TEST_NORMALIZE:-false}"
EOF
chmod +x "$fixture/bin/git"
# A PATH with nothing but a dirname built from bash builtins, to model a
# machine without Python. common.sh needs dirname to locate the repository.
BASH_BIN="$(command -v bash)"
{
  printf '#!%s\n' "$BASH_BIN"
  printf '%s\n' 'for arg; do case "$arg" in */*) echo "${arg%%/*}";; *) echo ".";; esac; done'
} > "$fixture/empty-path/dirname"
chmod +x "$fixture/empty-path/dirname"

run_repo_checks() {
  "$BASH_BIN" -c 'source "$1"; run_repo_checks' bash "$fixture/scripts/git-hooks/common.sh"
}

: > "$HOOK_TEST_PY_LOG"
run_repo_checks
printf '%s\n' "$fixture/scripts/octo_brand.py --staged" "$fixture/scripts/check_docs.py" "$fixture/scripts/check_octo_identity.py" > "$fixture/guards-expected.log"
diff -u "$fixture/guards-expected.log" "$HOOK_TEST_PY_LOG"

: > "$HOOK_TEST_PY_LOG"
HOOK_TEST_NORMALIZE=true run_repo_checks
printf '%s\n' "$fixture/scripts/octo_brand.py --staged --write" "$fixture/scripts/check_docs.py" "$fixture/scripts/check_octo_identity.py" > "$fixture/guards-expected.log"
diff -u "$fixture/guards-expected.log" "$HOOK_TEST_PY_LOG"
rm "$fixture/bin/git"

for guard in brand docs identity; do
  : > "$HOOK_TEST_PY_LOG"
  if HOOK_TEST_FAIL="$guard" run_repo_checks > "$fixture/failure.log" 2>&1; then
    echo "pre-commit accepted a failing $guard guard" >&2
    exit 1
  fi
done

# A failing docs guard stops before the identity guard runs.
: > "$HOOK_TEST_PY_LOG"
HOOK_TEST_FAIL=docs run_repo_checks > "$fixture/failure.log" 2>&1 || true
printf '%s\n' "$fixture/scripts/octo_brand.py --staged" "$fixture/scripts/check_docs.py" > "$fixture/guards-expected.log"
diff -u "$fixture/guards-expected.log" "$HOOK_TEST_PY_LOG"

: > "$HOOK_TEST_PY_LOG"
PATH="$fixture/empty-path" run_repo_checks > "$fixture/skip.log" 2>&1
grep -q 'skip brand, docs and identity checks' "$fixture/skip.log"
test ! -s "$HOOK_TEST_PY_LOG"

mkdir -p "$fixture/client"
cat > "$fixture/client/sample.go" <<'EOF'
package client

type Sample struct {
	ID string
}
EOF
: > "$HOOK_TEST_LOG"
bash -c 'source "$1"; run_client_checks' bash "$fixture/scripts/git-hooks/common.sh" > /dev/null
cat > "$fixture/client-expected.log" <<'EOF'
vet ./...
test -race -count=1 ./...
EOF
diff -u "$fixture/client-expected.log" "$HOOK_TEST_LOG"

printf 'package client\ntype Bad struct{   ID string }\n' > "$fixture/client/bad.go"
: > "$HOOK_TEST_LOG"
if bash -c 'source "$1"; run_client_checks' bash "$fixture/scripts/git-hooks/common.sh" > "$fixture/client-fail.log" 2>&1; then
  echo "run_client_checks accepted unformatted client Go code" >&2
  exit 1
fi

# A partial Go selection must stay partial after the entire pre-commit hook.
# The worktree may contain unrelated text or unformatted code from the editor.
(
  unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE GIT_COMMON_DIR GIT_PREFIX
  export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
  cp "$repo_root/scripts/git-hooks/pre-commit" "$fixture/scripts/git-hooks/"
  cd "$fixture"
  git init -q --template= .
  git config core.autocrlf false
  partial="cli/个 人.go"
  mkdir -p cli
  printf 'package cli\n\nconst Saved = "Octo"\n' > "$partial"
  git add -- "$partial"
  before="$(git rev-parse ":$partial")"
  printf 'const Draft = "WeKnora"\n' >> "$partial"
  cp "$partial" draft.txt
  bash scripts/git-hooks/pre-commit > /dev/null
  [[ "$(git rev-parse ":$partial")" == "$before" ]]
  cmp "$partial" draft.txt

  printf 'package cli\nconst Saved="Octo"\n' > "$partial"
  git add -- "$partial"
  before="$(git rev-parse ":$partial")"
  printf 'const Draft = "WeKnora"\n' >> "$partial"
  cp "$partial" draft.txt
  if bash scripts/git-hooks/pre-commit > "$fixture/partial.log" 2>&1; then
    echo "pre-commit accepted unformatted staged content" >&2
    exit 1
  fi
  [[ "$(git rev-parse ":$partial")" == "$before" ]]
  cmp "$partial" draft.txt

  git add -- "$partial"
  bash scripts/git-hooks/pre-commit > /dev/null
  [[ -z "$(gofmt -l "$partial")" ]]
  git diff --quiet -- "$partial"
)

echo 'Git hook coverage checks passed'
