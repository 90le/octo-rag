# 业问 · Octo RAG CLI

Command-line client for the 业问 · Octo RAG knowledge-base server. Authenticate, manage knowledge bases, documents, agents, and models, run hybrid search or streaming RAG chat, and expose curated read/chat tools over MCP.

For the authoritative agent wire contract (JSON/NDJSON envelopes, `retry_argv`, dry-run, stream recovery, full error code reference, and env vars), see [PROTOCOL.md](PROTOCOL.md). For contributor conventions, see [AGENTS.md](AGENTS.md).

## Install

Build from source with Go 1.26+ (outputs to `cli/bin/`):

```bash
git clone https://github.com/90le/octo-rag.git
cd octo-rag/cli
make build                      # POSIX; use `make install` for ~/.local/bin/octo-rag
go build -o bin/octo-rag.exe .  # Windows
```

### Existing profiles and automation

Run `make compat` in a clean build directory only when existing scripts need local `bin/octo` and `bin/weknora` aliases (do not install globally). All three binaries share `$XDG_CONFIG_HOME/weknora/config.yaml`, the OS keyring (or `0600` file store fallback under `$XDG_CONFIG_HOME/weknora/secrets/`), and `.weknora/project.yaml`.

Use `OCTO_RAG_*` (`HOST`, `TOKEN`, `API_KEY`, `PROFILE`, `KB_ID`, `FORMAT`, `BASE_URL`, `LOG_LEVEL`, `AGENT_HELP`). Legacy `WEKNORA_*` settings remain supported, but keep host, credential, profile, and KB in **one** namespace (`octo-rag`/`octo` prefer `OCTO_RAG_*`; `weknora` prefers `WEKNORA_*`). `OCTO_TOKEN` is never used. See [PROTOCOL.md](PROTOCOL.md#environment-variables).

## Authentication and profiles

`profile` manages named targets; `auth` operates on the active profile (override per call with `--profile <name>`):

```bash
octo-rag profile add prod --host https://kb.example.com --use
octo-rag auth login                                       # interactive password prompt
echo "sk-..." | octo-rag auth login --with-token          # pipe API key for CI/agents
octo-rag auth logout                                      # clears active profile credentials
```

For stateless CI/sandbox runs without profile persistence, export `OCTO_RAG_HOST` with `OCTO_RAG_API_KEY` or `OCTO_RAG_TOKEN`.

## Quickstart

```bash
octo-rag kb list
octo-rag link --kb my-knowledge-base                      # bind cwd so --kb auto-resolves
octo-rag doc upload notes.md && octo-rag doc wait doc_abc # wait: 0 ok, 1 failed, 124 timeout
octo-rag search chunks "what is reciprocal rank fusion?"
octo-rag chat "summarise the design doc" --format ndjson
octo-rag agent list && octo-rag session ask --agent ag_abc "what is our retention plan?"
octo-rag chunk list --doc doc_xyz
octo-rag message list --session sess_abc && octo-rag message search "retry policy"
octo-rag session tool-approval resolve pend_xxx -y        # after explicit human approval
octo-rag session resume sess_abc --message msg_xyz        # replay-from-0 + tail SSE stream
octo-rag kb status kb_abc && octo-rag kb check kb_abc     # fast (1 HTTP) vs deep (1+N HTTP)
octo-rag doctor                                           # 4-check reachability/auth/version/store
```

Common conventions:
- `--dry-run` previews any mutation offline (exit 0, suppresses exit-10).
- `octo-rag api -X POST /api/v1/... --input -` covers deep/unwrapped server endpoints.
- `octo-rag schema` / `octo-rag schema <cmd>` emits machine-readable command contracts.

## Agent & MCP quickstart

Register the curated 10-tool read/chat stdio MCP server (`kb_list`, `kb_view`, `doc_list`, `doc_view`, `doc_download`, `chunk_list`, `search_chunks`, `chat`, `agent_list`, `session_ask`):

```json
{"mcpServers": {"octo-rag": {"command": "octo-rag", "args": ["mcp", "serve"]}}}
```

Bundled [Agent Skills](https://agentskills.io/specification) ([`octo-shared`](skills/octo-shared/SKILL.md), [`octo-rag-search`](skills/octo-rag-search/SKILL.md)) are embedded in the binary:

```bash
octo-rag skills list --format json
octo-rag skills install --dry-run && octo-rag skills install
```

Read [PROTOCOL.md](PROTOCOL.md) before parsing `--format json` envelopes or handling exit 10.

## Employee retrieval (optional)

Trusted launchers can supply `OCTO_RAG_HOST` (HTTPS, or numeric loopback for local tests), a workspace `OCTO_RAG_API_KEY`, and a short-lived `OCTO_RAG_EXTERNAL_USER_TOKEN` (configured via [workspace mapping](../docs/product/configuration.md)). By default only `kb list` / `search chunks` (and MCP `kb_list` / `search_chunks`) are exposed; supply `OCTO_RAG_EMPLOYEE_TOOLS` (`expert_ask`, `team_delegate`, `task_get`, `artifact_download`) to expose `octo-rag employee ask|delegate|task|download`.

## Exit codes

Default `--format json` writes data envelopes (`{ok, data, meta?, profile?}`) to stdout and typed errors (`{ok:false, error:{type, exit_code, hint?, retry_argv?, risk?}}`) to stderr. Run `octo-rag exit-codes` for JSON or `octo-rag help exit-codes` for the full matrix.

| Code | Meaning | Agent action |
|---|---|---|
| `0` | success (incl. `--dry-run`) | continue |
| `1` | `local.*` / `operation.failed` / unclassified | read stderr, decide retry/abort |
| `2` | flag / argument validation error | re-check `octo-rag <cmd> --help` |
| `3` | `auth.*` (missing / expired / forbidden) | re-auth, then retry |
| `4` | `resource.not_found` | verify resource id |
| `5` | `input.*` (except `confirmation_required`) | adjust args, retry |
| `6` | `server.rate_limited` | back off, retry |
| `7` | `server.*` / `network.*` | transient — retry with backoff |
| `10` | `input.confirmation_required` (destructive write) | ask user; pass `-y` only after explicit approval |
| `124` | `operation.timeout` | raise `--timeout` or inspect job |
| `130` | cancelled by SIGINT / SIGTERM | stop, do not retry |

Never auto-add `-y` without explicit user approval — exit 10 protects destructive mutations. See [PROTOCOL.md](PROTOCOL.md#error-code-reference).

## Development & License

```bash
go test -count=1 ./... && go vet ./...
go test -tags acceptance_e2e ./acceptance/e2e/...  # requires WEKNORA_E2E_HOST + WEKNORA_E2E_TOKEN
```

CI (`.github/workflows/cli.yml`) verifies Linux & Windows builds, all three entry names, and bundled skills. Report security issues per [SECURITY.md](../SECURITY.md). Licensed under MIT ([LICENSE](../LICENSE)).
