# 业问 · Octo RAG CLI Wire Protocol

Authoritative agent-facing wire contract for `octo-rag` (module `github.com/Tencent/WeKnora/cli`).
See [AGENTS.md](AGENTS.md) for developer rules and [README.md](README.md) for install and quickstart.
Every error message and JSON field forms part of an agent's decision-making input.

## Stdout (success path)

All `--format json` (default) commands emit a symmetric envelope (`omitempty` fields appear only when populated):

```json
{"ok":true,"data":[{"id":"kb_abc","name":"prod"}],"meta":{"count":1},"profile":"prod"}
{"ok":true,"data":{"id":"kb_abc","name":"prod"},"profile":"prod"}
{"ok":true,"profile":"prod"}
```

- `data`: array for list/search, object for single resources, omitted on mutation-only success without payload.
- `meta`: carries list counters (`count`, `has_more`, `total_count` before client-side `--limit`) and batch `successes`/`failures`, omitted when empty. `meta.next_cursor` and `meta.request_id` are reserved and unpopulated.
- `status`: set on batch commands (`success`, `partial`, or `error`); branch on exit code first, then inspect per-item `data`.
- `profile`: resolved profile name; omitted when unconfigured.
- **Unknown keys**: no `_notice` key is emitted; envelope additions use `snake_case` and agents MUST ignore unrecognized keys.

## Stderr (error path)

Errors emit to stderr as an envelope (`--format json`) or prose `code: message\nhint: ...` (`--format text`):

```json
{
  "ok": false,
  "error": {
    "type": "auth.unauthenticated",
    "message": "fetch current user: HTTP error 401",
    "hint": "run `octo-rag auth login`",
    "retry_argv": ["octo-rag", "auth", "login"],
    "retry_after_seconds": 0,
    "exit_code": 10,
    "risk": {"level": "destructive", "action": "noun.verb"},
    "detail": {}
  }
}
```

- `type`: typed error code from the [Error code reference](#error-code-reference).
- `hint`: human-readable guidance; `retry_argv`: suggested next argv as a JSON string array. Agents may execute `retry_argv` on non-destructive errors; on exit 10 (`input.confirmation_required`) it is informational only until the user explicitly approves.
- `retry_after_seconds`: mirrors HTTP `Retry-After`. `retryable`: optional boolean when known.
- `risk`: tags high-risk writes (`level`: `"write"` or `"destructive"`, `action`: `"noun.verb"`).
- `detail`: structured context (e.g. `available[]` on `input.unknown_subcommand`).
- Success output goes to stdout and error output to stderr so `octo-rag ... --format json | jq` never mixes error objects into data.

## Streaming output (NDJSON)

`--format ndjson` emits one bare JSON event per line with no envelope wrapper. The CLI injects one `init` event at the head (`type`); subsequent events pass through verbatim from the SDK using `response_type`:

```
{"type":"init","session_id":"...","kb_id":"...","profile":"...","agent_id":"..."}
{"id":"...","response_type":"thinking","content":"...","done":false}
{"id":"...","response_type":"answer","content":"Hello","done":false}
{"id":"...","response_type":"complete","done":true}
```

- `--format json` (default) buffers a bounded projection into `{ok:true, data:{events:[...]}}` (answer events by default; `--reference` adds citations; `--verbose` adds reasoning, tool, and lifecycle events). Use `--format text` for prose.
- **Boundary**: the CLI 1.0 contract covers envelope shape, the injected `init` event, bare NDJSON lines, and passthrough discipline; SDK event names/fields evolve independently on the server.
- No payload `schema_version` field is embedded; agents track binary semver (`octo-rag --version`), `CHANGELOG.md` `### BREAKING`, and skill `tested_against`.

## Stream recovery

`octo-rag session resume <session-id> --message <msg-id>` resumes an assistant stream:

- **Replay-from-0**: the server replays all stored events from the start of the message, then tails new events. Agents MUST capture `message_id` from the `init` event and deduplicate by `message_id` or event hash.
- **Buffer TTL**: `STREAM_MANAGER_TYPE=redis` retains streams for 1 hour; `STREAM_MANAGER_TYPE=memory` (default) retains for process lifetime. Expired/lost streams return `local.sse_stream_aborted` (exit 1).

## Dry-run contract

`--dry-run` is supported on mutation commands (listed in `cli/cmd/dryrun_coverage_test.go`) and `octo-rag api` with `-X POST|PUT|PATCH|DELETE` (`GET` returns FlagError exit 2; `chat` and `session ask` are excluded).

- Emits exit 0 with `{"ok":true,"meta":{"dry_run":true,"plan":{"action":"...","args":{...}}}}` (`api` adds `method`, `path`, `body`; note `plan.body` echoes `--input` verbatim).
- Strictly offline: no SDK/network calls, no `ResolveKB`, no file/keyring writes, and suppresses exit-10 (`-y` is a no-op).

## Risk metadata

Destructive `risk.action` (`noun.verb`, defined at `SetRisk`/`SetWriteRisk` call sites) surfaces across three independent channels:
1. Error envelope `error.risk` on exit-10 responses.
2. `Risk: <action> (destructive)` prepended to `--help` (intentionally omitted on generic `octo-rag api`).
3. MCP `Tool.Annotations` (`destructiveHint`, `readOnlyHint`, `idempotentHint`, `openWorldHint`) on `octo-rag mcp serve`.

## Exit codes

| Code | Meaning | Agent action |
|---|---|---|
| `0` | success (including `--dry-run`) | proceed |
| `1` | `local.*` / `operation.failed` / unclassified | inspect stderr, decide retry/abort |
| `2` | flag or argument validation error | re-check `octo-rag <cmd> --help` |
| `3` | `auth.*` (missing / expired / forbidden) | re-authenticate, then retry |
| `4` | `resource.not_found` | verify resource ID |
| `5` | `input.*` (except `confirmation_required`) | adjust arguments, retry |
| `6` | `server.rate_limited` | back off per `retry_after_seconds`, retry |
| `7` | `server.*` / `network.*` | transient; retry with backoff |
| `10` | `input.confirmation_required` (destructive write) | ask user; retry with `-y` only after explicit approval |
| `124` | `operation.timeout` | raise `--timeout` or inspect job |
| `130` | cancelled by SIGINT/SIGTERM (`main` promotes `operation.cancelled`) | stop, do not retry |

### Exit-10 anti-patterns

`octo-rag api DELETE` and destructive mutations without `-y` trigger exit 10 (`input.confirmation_required`). Agents MUST NOT:
1. Auto-add `-y`/`--yes` and retry (or assume prior exit-10 approval carries over).
2. Execute `retry_argv` directly — surface it for human review only.
3. Wrap exit 10 in a retry-with-backoff loop.
4. Fall back to a different verb or switch to `--format json` expecting to bypass the prompt.

## Error code reference

<!-- ERROR_REFERENCE_START -->
<!-- DO NOT EDIT manually below this marker. Add new codes to
     internal/cmdutil/errors.go + register in AllCodes() + add a row here.
     The CI scan in errors_doc_test.go enforces parity. -->

| Code | Exit | Retryable | Default hint |
|---|---|---|---|
| `auth.unauthenticated` | 3 | no (run `auth login`) | run `octo-rag auth login` |
| `auth.token_expired` | 3 | yes (after refresh) | your session expired; run `octo-rag auth login` to re-authenticate |
| `auth.bad_credential` | 3 | no (re-login) | run `octo-rag auth login` |
| `auth.forbidden` | 3 | no | active profile lacks permission for this resource |
| `auth.cross_tenant_blocked` | 3 | no | verify tenant context with `octo-rag auth status` |
| `auth.tenant_mismatch` | 3 | no | verify tenant context with `octo-rag auth status` |
| `input.invalid_argument` | 5 | no | see `octo-rag <command> --help` for valid usage |
| `input.missing_flag` | 5 | no | see `octo-rag <command> --help` for valid usage |
| `input.confirmation_required` | 10 | **NO automatic retry** | high-risk write - re-run with `-y/--yes` after the user explicitly approves |
| `input.unknown_subcommand` | 5 | no | invocation reached a command path with no matching subcommand. Detail includes `available` list; retry with `<path> --help`. |
| `resource.not_found` | 4 | no | verify the resource ID and try again |
| `resource.already_exists` | 1 | no | use a different name or fetch the existing resource |
| `resource.locked` | 1 | maybe (transient lock) | (no canonical hint; check resource state) |
| `server.error` | 7 | yes (with backoff for 5xx) | (no canonical hint) |
| `server.timeout` | 7 | yes (with backoff) | request timed out; retry, or run `octo-rag doctor` to check connectivity |
| `server.rate_limited` | 6 | yes (back off, then retry) | rate-limited; retry after a few seconds |
| `server.session_create_failed` | 1 | yes (with backoff) | could not create a chat session; pass `--session` to reuse an existing session |
| `server.incompatible_version` | 7 | no (upgrade required) | run `octo-rag doctor` to see version skew details |
| `network.error` | 7 | yes (with backoff) | check base URL reachability with `octo-rag doctor` |
| `operation.timeout` | 124 | yes (raise `--timeout`) | wait timed out; raise `--timeout` or check the underlying job |
| `operation.failed` | 1 | no (target reached terminal failure) | one or more targets reached a terminal failure (e.g. doc parse_status=failed) |
| `operation.cancelled` | 1 (main overrides to 130) | no | command interrupted by SIGINT / SIGTERM. The typed code maps to exit 1, but `main` raises the exit to 130 when the root context was signal-cancelled so the user-visible exit follows Unix signal convention. |
| `local.config_corrupt` | 1 | no (manual fix) | remove `~/.config/weknora/config.yaml` and re-run `octo-rag auth login` |
| `local.profile_not_found` | 1 | no | (no canonical hint; check `octo-rag profile list`) |
| `local.file_io` | 1 | no | check file permissions under `$XDG_CONFIG_HOME/weknora/` |
| `local.kb_id_required` | 1 | no | run `octo-rag link` to bind this directory to a knowledge base, or pass `--kb` |
| `local.kb_not_found` | 1 | no | list available with `octo-rag kb list` |
| `local.keychain_denied` | 1 | no (system-level) | verify keyring access; falls back to file storage |
| `local.project_link_corrupt` | 1 | no | remove `.weknora/project.yaml` and run `octo-rag link` again |
| `local.sse_stream_aborted` | 1 | yes (rerun chat / session ask) | the streaming answer was cut off mid-flight; retry, or pass `--format json` to buffer the full response |
| `local.unimplemented` | 1 | no | (planned in a future release) |
| `local.upload_file_not_found` | 1 | no | verify the path is correct and readable |
| `local.user_aborted` | 1 | no (user said no) | no action taken; pass `-y/--yes` to skip the confirmation prompt |
| `internal.error` | 1 | no | catch-all for an untyped error that reached the top (a bug or unmapped dependency error); a recurring one is a classification gap worth reporting |

<!-- ERROR_REFERENCE_END -->

Decision shortcuts: `network.*` -> exponential backoff; `auth.token_expired` -> `octo-rag auth refresh` then retry once; `server.rate_limited` -> wait `retry_after_seconds`; `operation.timeout` -> raise `--timeout`; `input.confirmation_required` -> never auto-pass `-y`; `*.invalid_argument` / `*.missing_flag` -> surface to user.

## Environment variables

| Variable | Purpose |
|---|---|
| `OCTO_RAG_HOST` | Stateless host URL (defaults to active profile's host) |
| `OCTO_RAG_TOKEN` | Stateless bearer JWT (takes precedence over `OCTO_RAG_API_KEY`) |
| `OCTO_RAG_API_KEY` | Stateless API key (keep out of logs) |
| `OCTO_RAG_BASE_URL` | Overrides base URL probe in `doctor` only |
| `OCTO_RAG_PROFILE` | Active profile override (overridden by `--profile`) |
| `OCTO_RAG_FORMAT` | Default `--format` (`text \| json \| ndjson`; overridden by `--format`) |
| `OCTO_RAG_KB_ID` | Default KB ID for `--kb` commands (overridden by `--kb`) |
| `OCTO_RAG_LOG_LEVEL` | SDK debug log level (`error \| warn \| info \| debug`; overridden by `--log-level`) |
| `OCTO_RAG_AGENT_HELP` | Set to `1` to emit JSON agent-help on `--help` |

Equivalent `WEKNORA_*` suffixes remain supported; the invoked binary selects its preferred namespace and fails fast on split namespaces (see [README.md](README.md#existing-profiles-and-automation)). `OCTO_TOKEN` is never used. `--version` and root `--help` always emit prose; use `octo-rag version --format json` or `OCTO_RAG_AGENT_HELP=1 octo-rag <cmd> --help` for JSON.
