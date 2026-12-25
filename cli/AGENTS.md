# AGENTS.md

This is the 业问 · Octo RAG CLI (`octo-rag`, Go module `github.com/Tencent/WeKnora/cli`).
- **Wire contract** (JSON/NDJSON envelopes, error reference, `retry_argv`, exit codes, dry-run, stream recovery, env vars): see [PROTOCOL.md](PROTOCOL.md).
- **User & install guide**: see [README.md](README.md) and [CHANGELOG.md](CHANGELOG.md).

## Command Identity

- Use `octo-rag` in all new examples, help text (`Short` <= 70 chars), and skill docs. Build only `octo-rag` with `make build`; `make compat` creates local `octo` and `weknora` aliases.
- Keep one Cobra tree and one embedded skill source (`skills/`). `internal/identity` renders trusted templates per entry point; never rewrite user input, server data, tool names, persisted profiles, XDG paths, or project links.
- Read CLI settings with `identity.Env` and report the source via `identity.Key`. Keep connection settings in one namespace (`OCTO_RAG_*` or `WEKNORA_*`) and never fall back to `OCTO_TOKEN`.
- Verify all three binary names (`octo-rag`, `octo`, `weknora`) for help, schema, skills, and exit-10 `retry_argv` before merging changes.

## Exit-10 Confirmation Gate

- Destructive or mutating commands (deletes, `kb/agent/doc/model update`, `kb config set`, `session tool-approval resolve`, `profile remove` on active, `auth logout`, `api DELETE`) MUST call `cmdutil.ConfirmDestructive` before mutating state.
- In non-TTY or `--format json` mode without `-y/--yes`, `ConfirmDestructive` returns `input.confirmation_required` (exit 10) with `retry_argv` and `risk`. Never auto-bypass exit 10 or add `-y` without explicit user approval (see [PROTOCOL.md](PROTOCOL.md#exit-10-anti-patterns)).
- Wire `risk.action` (`noun.verb`) consistently across `SetRisk`/`SetWriteRisk`, `--help` (`Risk:` line, excluding `api`), and MCP annotations.

## MCP 10 Read-Only Tools Rule

- `internal/mcp/tools.go` (`octo-rag mcp serve`) MUST expose only the curated 10 read/chat tools (`kb_list`, `kb_view`, `doc_list`, `doc_view`, `doc_download`, `chunk_list`, `search_chunks`, `chat`, `agent_list`, `session_ask`).
- Do NOT expose destructive or resource-mutating verbs over MCP until server-side per-token scope enforcement ships. Expanding `registerTools` is a deliberate API change.

## Architecture & Development Conventions

- **Options + Narrow Service**: Each `cmd/<noun>/<verb>.go` defines its own `Options`, narrow `Service` interface (satisfied implicitly by `*sdk.Client`), `NewCmd<Verb>(f *cmdutil.Factory)`, and `run<Verb>(ctx, opts, fopts, svc, ...)` test seam. Lazy-init `f.Client()`, `f.Secrets()`, and `f.Prompter()` inside `RunE`, never in constructors.
- **Hard-required flags**: Validate inputs via `cobra.ExactArgs`/`MinimumNArgs`, `MarkFlagRequired`, `MarkFlagsMutuallyExclusive`, or RunE `input.invalid_argument` (interactive prompts are reserved for `auth login`).
- **Output & Errors**: Use `cmdutil.AddFormatFlag` + `fopts.Emit` (never call `format.WriteJSON*` directly). Wrap SDK errors with `cmdutil.WrapHTTP`; register every `ErrorCode` in `AllCodes()` and keep the [PROTOCOL.md](PROTOCOL.md#error-code-reference) table in sync (`errors_doc_test.go` enforces parity).
- **Status/check & wait**: Expose cheap `status` (1 HTTP) vs deep `check` (1+N HTTP) pairs; `wait` commands poll concurrently (capped at 5), use jittered backoff, and order exits `failed (1) > timeout (124) > ok (0)`.
- **Tests & Style**: Use `testify` (`require`/`assert`), `iostreams.SetForTest`, and `testutil.ConfirmPrompter` (no per-package prompt doubles). Keep `acceptance/contract/wire_test.go` goldens updated (`-args -update`). No em-dashes in Go source; godoc explains *why*.

## Verification

```bash
go test -count=1 ./... && go vet ./...
bash scripts/check-skill-wire-vocab.sh && bash scripts/check-secret-tokens.sh
```
