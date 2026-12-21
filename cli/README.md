# 业问 · Octo RAG CLI

This command-line client for the 业问 · Octo RAG knowledge-base server lets you
authenticate, manage knowledge bases and documents, run hybrid search, and
ask streaming RAG questions from your terminal or from an AI agent.

```bash
$ octo-rag --help
Manage 业问 · Octo RAG knowledge bases and documents from the command line.
Run hybrid search, chat with grounded answers, or expose a curated set
of read and chat tools to AI agents over MCP.

Available Commands:
  agent       Manage custom agents (CRUD + status/check)
  api         Make a raw API request to the Octo server
  auth        Manage authentication credentials and profiles
  chat        Ask a streaming RAG question against a knowledge base
  chunk       Manage document chunks (RAG retrieval debug)
  completion  Generate the autocompletion script for the specified shell
  config      Inspect the CLI's resolved configuration
  doc         Manage documents in a knowledge base
  doctor      Run 4 self-checks: base URL, auth, server version, credential storage
  exit-codes  Exit code matrix and the agent action for each
  help        Help about any command
  kb          Manage knowledge bases
  link        Bind the current directory to a knowledge base
  mcp         Run octo-rag as a Model Context Protocol server
  message     Inspect and manage messages inside chat sessions
  model       Manage models (list / view / create / update / delete)
  profile     Manage CLI profiles (named connection targets)
  schema      Machine-readable contract for a command (or the whole surface)
  search      Search across chunks, knowledge bases, documents, or sessions
  session     Manage chat sessions
  skills      List and install the bundled Agent Skills
  unlink      Remove the directory's knowledge-base binding
  version     Show CLI build metadata
```

The wire contract for AI agents is documented [below](#wire-contract).
For contributing to the CLI source, see [AGENTS.md](AGENTS.md).

---

## Install

### From source

Build from this repository with Go 1.26+. The Makefile uses a POSIX shell.

```bash
git clone https://github.com/90le/octo-rag.git
cd octo-rag/cli
make build
./bin/octo-rag --help
```

The build writes only to `cli/bin/`. Run the binary directly, or use
`make install` on POSIX to install only `octo-rag` into `~/.local/bin`
(override with `BINDIR=...`). Installation refuses an existing file or
symlink. Keep the Octo messaging client in place.

On Windows use `go build -o bin/octo-rag.exe .` and run
`.\bin\octo-rag.exe --help`. Check `Get-Command octo-rag -All` before
adding an executable to PATH.

### Existing profiles and automation

Only when required for existing scripts, run `make compat` in a clean build
directory. This additionally creates local `bin/octo` and `bin/weknora`.
Do not install these aliases globally. Set the MCP client command to your
chosen binary. Help, completions, retry arguments and skills follow it.
Skill IDs remain `octo-shared` and `octo-rag-search` for both Octo entries.
The `weknora` alias retains `weknora-shared` and `weknora-rag-search`.

All three names reuse `$XDG_CONFIG_HOME/weknora/config.yaml` (default
`~/.config/weknora/config.yaml`), the existing keyring and
`.weknora/project.yaml`. No data migration is needed. A link for another
profile or a conflicting stateless host is rejected. Select the matching
profile or pass `--kb` explicitly for the intended server.

Use `OCTO_RAG_*` for new scripts. The CLI also accepts the corresponding
`WEKNORA_*` settings. Keep the host, credential, profile, KB and doctor
base URL in **one** namespace. If both are set, `octo-rag` and `octo`
prefer `OCTO_RAG_*`, and `weknora` prefers `WEKNORA_*`. A preferred
connection must then include a host and credential. Split connections
fail before a request is sent. The messaging client’s `OCTO_TOKEN` is never used. See [environment variables](AGENTS.md#environment-variables).

---

## 5-minute quickstart

```bash
# 1. Register your Octo server as a profile and make it active
octo-rag profile add prod --host https://kb.example.com --use

# 2. Authenticate the active profile (interactive password prompt)
octo-rag auth login

# 2b. Or pipe an API key from stdin (for CI / AI agents)
echo "sk-..." | octo-rag auth login --with-token

# 3. List knowledge bases
octo-rag kb list

# 4. Bind this directory to a knowledge base — subsequent commands auto-resolve --kb
octo-rag link --kb my-knowledge-base

# 5. Upload a document, then block until parsing finishes
octo-rag doc upload notes.md
octo-rag doc wait doc_abc                          # exit 0 completed, 1 failed, 124 --timeout, 130 ^C
octo-rag doc reparse doc_abc                       # re-trigger parsing if it failed, then wait again

# 6. Search
octo-rag search chunks "what is reciprocal rank fusion?"

# 7. Ask the LLM (stream events to the terminal)
octo-rag chat "summarise the design doc" --format ndjson

# 8. Manage custom agents and run them (see `octo-rag agent --help` / `octo-rag session --help`)
octo-rag model list                               # discover a model id for --model
octo-rag agent list
octo-rag session ask --agent ag_abc "what's our q4 retention plan?"

# 9. Inspect a document's chunks for RAG retrieval debug
octo-rag chunk list --doc doc_xyz

# 10. Inspect messages in a session / search across sessions
octo-rag message list --session sess_abc
octo-rag message search "retry policy"                      # cross-session Q&A retrieval

# 11. Resolve a pending tool approval (agent run blocked on approval event)
octo-rag session tool-approval resolve pend_xxx -y          # approve (after user go-ahead)
octo-rag session resume sess_abc --message msg_xyz # resume the blocked stream

# 12. Health & verification verbs
octo-rag kb status kb_abc       # fast snapshot: reachable / counts / processing flag (1 HTTP)
octo-rag kb check kb_abc        # deep verify: also aggregates failed_count via doc list (1+N HTTP)
octo-rag agent status ag_abc    # fast: reachable / model_id
octo-rag agent check ag_abc     # deep: probes every KB in the agent's scope
```

---

### Agent quick start

For AI agents (any MCP-capable host) integrating Octo:

1. Install: build from source (see [Install](#install))
2. Authenticate. In a sandbox / CI, the **stateless** path needs no `auth login`
   and writes nothing to disk — just set two env vars:
   ```bash
   export OCTO_RAG_API_KEY="sk-…"   # or OCTO_RAG_TOKEN for a bearer JWT
   export OCTO_RAG_HOST="https://kb.example.com"
   octo-rag kb list                 # already authenticated
   ```
   Or, for a persisted local profile:
   ```bash
   octo-rag profile add prod --host <server-url> --use
   octo-rag auth login
   ```
3. Register MCP in the host's MCP config:
   ```json
   {"mcpServers": {"octo-rag": {"command": "octo-rag", "args": ["mcp", "serve"]}}}
   ```
4. Read the [wire contract](AGENTS.md#wire-contract-for-ai-agents) before
   parsing `--format json` output.
5. Read the [exit-10 anti-patterns](AGENTS.md#exit-10-anti-patterns) before
   any destructive call.

The stdio `session_ask` tool returns `session_id` and, when the server supplies
it, `assistant_message_id`. Stream errors carry these IDs in `detail`.
A JWT session can pause for approval, clarification or OAuth. The MCP server
cannot respond to prompts and returns a non-retryable `operation.failed` with
`detail.interaction_required=true` and the event type. It does not approve,
cancel or repeat the action. Open the original conversation in Octo to
review the request. A closed stream does not prove that a task was cancelled.

**Bundled Agent Skills.** This CLI ships [Agent Skills](https://agentskills.io/specification)
under [`skills/`](skills/) that teach an agent to drive Octo without trial and error:

- [`octo-shared`](skills/octo-shared/SKILL.md) — **read first**: auth/profile
  sequence, `--kb` resolution, the JSON-envelope + exit-code contract, the exit-10
  protocol, `--dry-run`, and CLI-vs-MCP selection.
- [`octo-rag-search`](skills/octo-rag-search/SKILL.md) — when to use `chat`
  vs `session ask` vs `search chunks`, plus retrieval gotchas.

Install them with the CLI (the skills are embedded in the binary, no checkout
needed):

```bash
octo-rag skills list --format json
octo-rag skills install --dry-run              # preview local paths
octo-rag skills install                        # writes to ~/.claude/skills
octo-rag skills install --dir ./agent-skills   # choose a separate directory
```

The installer skips existing files by default. Review any previous versions
before choosing `--force`. Install one set per agent. Each skill's frontmatter records the CLI version it was
`tested_against`; a CI parity test (`internal/skillparity`) fails if a skill
ever references a command, flag, or MCP tool the CLI no longer has.

---

### Employee retrieval (optional)

Use a trusted launcher to supply an explicit `OCTO_RAG_HOST` HTTPS origin,
a restricted workspace `OCTO_RAG_API_KEY` and a short-lived signed
`OCTO_RAG_EXTERNAL_USER_TOKEN` for **one** employee. Configure the
[workspace mapping](../docs/product/configuration.md) first. Keep secrets out
of arguments, profiles, examples and model prompts. Use a separate process per
employee and restart with fresh credentials after expiration. Never give an
assistant the signing secret.

Use `octo-rag kb list` and `octo-rag search chunks "question" --kb <id>` (up to
200 results). The stdio MCP server exposes only `kb_list` and `search_chunks`
by default in this mode. These calls return evidence for the caller. Original
document downloads, chat, document filters, profile and bearer overrides, raw
API commands, redirects and mixed credential namespaces are unavailable.
HTTP is accepted only for numeric loopback addresses during local tests.

#### Employee expert and team tasks

The trusted launcher can expose individual operations by supplying a comma-separated
`OCTO_RAG_EMPLOYEE_TOOLS` list in the same credential namespace. Unknown names
or wildcards disable all extra operations. Configure the minimum set, for
example `task_get,artifact_download` for an employee reviewing an existing task.
The list controls client discovery only. Each request still requires the server's
matching `expert_grants` entry, employee identity, approved revision and permission.

| Launcher name and stdio MCP tool | CLI invocation | Effect |
|---|---|---|
| `expert_ask` | `octo-rag employee ask <id> "<question>" --revision 2 --idempotency-key req_1` | Submit a task to an approved expert |
| `team_delegate` | `octo-rag employee delegate <id> "<question>" --revision 2 --idempotency-key req_2` | Submit a task to an approved team |
| `task_get` | `octo-rag employee task <task-id>` | Read status, answer and available artifact IDs |
| `artifact_download` | `octo-rag employee download <task-id> <artifact-id> -O report.md` | Save Markdown to a new file in the current directory |

Use the actual approved ID and revision. Submissions consume the server's
budget and may create records. Use a new key per logical request. If the
response is lost, retain the original key and exact payload. Do not switch
identity or silently resubmit on denial, revision conflicts or quota errors.
Use `task_get` for a running task. The MCP download returns a `markdown` field
without writing files. Both clients accept only UTF-8 Markdown up to 1 MiB.
The CLI ignores remote filenames and never overwrites existing files.

## Multi-profile

`profile.*` manages profile *records* (positional `<name>`); `auth.*` operates
on the *active* profile (override per-invocation with the global `--profile`
flag). Create a profile first, then authenticate it:

```bash
octo-rag profile add prod    --host https://prod.example.com --use     # add + switch
octo-rag auth login                                                    # authenticate active (prod)

octo-rag profile add staging --host https://staging.example.com        # add (stays inactive)
echo "sk-..." | octo-rag --profile staging auth login --with-token     # authenticate staging

octo-rag auth list
octo-rag profile use prod                                              # switch back
```

Credentials are persisted to your OS keyring (Keychain on macOS, libsecret on
Linux, Wincred on Windows) when available, otherwise to a 0600-mode file
under `$XDG_CONFIG_HOME/weknora/secrets/`. The active profile lives in
`~/.config/weknora/config.yaml`.

The file store reads old access and refresh files until the next login or
refresh, then atomically replaces both tokens in one private file. Profile
references stay valid. Older binaries that only understand separate token
files require a new login after a downgrade. The OS keyring stores the new
refresh token first. If the access-token write fails, restore keyring access
and run `octo-rag auth refresh` for the same profile. If the new refresh
token could not be saved and the old one has expired, log in again.
During an interactive login, a failed access-token write restores the
previous refresh token or clears the unusable credentials. Log in again
before using the replacement account. Logout and profile removal keep
the profile references when cleanup fails so you can retry safely.

Stored credentials are bound to their original backend and slot. If the
keyring becomes unavailable or a different backend is selected, restore
the original storage before using the profile. Interactive login saves a
`login_pending` flag before replacing credentials. If the final profile
write fails, the CLI blocks use, export and refresh of those credentials.
Restore write access, then run `octo-rag auth login` again or use
`octo-rag auth logout` to clear the incomplete login.

To remove a profile's stored credentials:

```bash
octo-rag auth logout                       # active profile
octo-rag --profile staging auth logout     # specific profile
octo-rag auth logout --all
```

---

## Wire contract

Designed to be AI-agent-first. Stable across minor releases; breaking
changes announced in the changelog and the corresponding
`octo-rag --version` bump. This section is the human overview; the complete,
authoritative contract (envelope field stability, error taxonomy, streaming,
confirmation and dry-run protocols) lives in **[AGENTS.md](AGENTS.md)**.

### Streams

- **stdout** is the data channel: bare JSON with `--format json`, or
  human-formatted output. Never carries error text.
- **stderr** is logs, progress, warnings, and errors. A non-empty
  stderr does **not** mean failure — read the exit code.

### JSON output

Every command supports `--format json`, wrapping the resource in the
symmetric envelope `{ok, data, meta?}` — `data` is an array for `list` /
`search`, a single object for `view` and write outcomes. `--jq` runs
against the whole envelope, so reach into list items with `.data[]`:

```bash
octo-rag kb list --format json                              # {"ok":true,"data":[{"id":"kb_x",…}],"meta":{"count":1,…}}
octo-rag kb view kb_x --format json                         # {"ok":true,"data":{"id":"kb_x","name":"Eng",…}}
octo-rag kb list --format json --jq '.data[] | {id, name}'  # project listed fields out of each item
octo-rag kb list --format json --jq '.data[].id'            # ids only
octo-rag kb list --format json --jq '.meta.count'           # number returned
```

`--format ndjson` is also accepted for streaming list commands; each
element is emitted as its own JSON line. `--format json` is the default
regardless of TTY — running `octo-rag kb list | jq` works without an
explicit flag. Use `--format text` for human-readable output.

### Errors

On failure, stdout stays empty and the typed error goes to stderr in
this format:

```
<code.namespace>: <message>[: <wrapped cause>]
hint: <actionable next-step>
```

Example:

```
auth.unauthenticated: fetch current user: HTTP error 401: ...
hint: run `octo-rag auth login`
```

Under `--format json` the same failure is the typed error envelope on stderr
(`{ok:false, error:{type, exit_code, hint?, retry_argv?, …}}`) — see
[AGENTS.md §1.4](AGENTS.md) for the field-by-field contract and the full code
taxonomy.

### Exit codes

| Code | Meaning | Agent action |
|---|---|---|
| `0`   | success                                                | continue |
| `1`   | typed `local.*` / `operation.failed` / unclassified    | read stderr, decide retry/abort |
| `2`   | flag / argument validation error                       | re-check `octo-rag <cmd> --help` |
| `3`   | `auth.*` (token missing / expired / forbidden)         | re-auth, then retry |
| `4`   | `resource.not_found`                                   | verify the resource id |
| `5`   | `input.*` (other than `confirmation_required`)         | adjust args, retry |
| `6`   | `server.rate_limited`                                  | back off, retry |
| `7`   | `server.*` / `network.*`                               | transient — retry with backoff |
| `10`  | **`input.confirmation_required`** (high-risk write)    | ask the human, retry with `-y` only after explicit approval |
| `124` | `operation.timeout` (e.g. `doc wait --timeout` reached) | raise `--timeout` or check the underlying job |
| `130` | cancelled by signal — typed `operation.cancelled` errors exit 1; `main.go` promotes the process exit to 130 when the root context was signal-cancelled (SIGINT / SIGTERM) | stop, do not retry |

Run `octo-rag exit-codes` for the machine-readable matrix (JSON); `octo-rag help exit-codes` for the human-readable table.

**Exit 10** is the wire-level signal for "destructive write needs
explicit confirmation". Pass `-y/--yes` on `kb delete` /
`doc delete` (including `--all --kb=<id>`) / `session delete` /
`profile remove` (on the current profile) / `agent delete` /
`chunk delete` when running headless.
**Never auto-add `-y` without the user's explicit go-ahead** — exit 10
is the guard against unintended writes.

### Other AI-agent ergonomics

- For chat / session ask in AI-agent contexts, pass `--format json` for a
  bounded answer-event envelope. Add `--reference` for indexed citations,
  `--verbose` for reasoning/tools/lifecycle events, or `--format ndjson` for
  the unmodified raw stream.
- `--format json` composes with the global `--profile <name>` for
  single-shot profile overrides without disk writes.
- `octo-rag mcp serve` exposes a curated read-only tool surface over
  stdio MCP for any MCP-compatible client.
- `octo-rag schema` enumerates every command with its `used_for`, and
  `octo-rag schema <cmd path>` (e.g. `octo-rag schema doc update`) prints that
  command's full contract — `used_for`, `required_flags`, `examples`,
  `output`, `warnings`, `risk`, and local `flags` — as the standard envelope,
  so an agent can discover the surface without scraping `--help` prose.

---

## Advanced operations not exposed as flags

Octo CLI exposes top use cases as polished commands; deep
configuration goes through the raw HTTP passthrough. CLI flag coverage
targets common workflows, not 1:1 API parity. Examples of deep
operations that intentionally go through `octo-rag api`:

- **Tuning a KB's nested config** — chunking strategy, summary model,
  multimodal extraction defaults, FAQ thresholds, VLM model. Use
  `octo-rag api PUT /api/v1/knowledge-bases/<id> --input -` with a JSON
  body matching the server's `UpdateKnowledgeBaseRequest`. (Note: the
  storage provider is set once at create time via
  `kb create --storage-provider <name>` and is not updatable.)
- **Per-request `chat` parameters** — multi-KB scope, summary model
  override, image attachments, web search toggle. Use `octo-rag api POST
  /api/v1/knowledge-chat/<session-id> --input -`.
- **Per-request `session ask --agent` overrides** — same shape via
  `octo-rag api POST /api/v1/agent-chat/<session-id> --input -`.
- **Operations without a CLI verb** — register / change-password /
  OIDC flows, organization / sharing endpoints, tenant management.

`octo-rag api --help` documents the raw passthrough. Run
`octo-rag doctor` first to verify auth and base URL.

---

## Dry-run preview

Add `--dry-run` to any mutation command to preview the would-be action without executing it. Useful for verifying flag/arg parsing before committing to a destructive operation, or for agent-side action planning.

```bash
# Preview a kb create without actually creating
octo-rag kb create --name "test-kb" --description "for review" --dry-run

# Output (single line; pretty-printed here for readability):
# {
#   "ok": true,
#   "meta": {
#     "dry_run": true,
#     "plan": {
#       "action": "kb.create",
#       "args": {"name": "test-kb", "description": "for review"}
#     }
#   }
# }
# Exit code: 0
```

dry-run is **offline**: no network calls, no file IO, no credential touches. Works without an active profile.

For destructive commands, dry-run does NOT trigger the exit-10 confirmation flow:

```bash
octo-rag kb delete kb_xxxx --dry-run   # exit 0, no prompt
octo-rag kb delete kb_xxxx             # exit 10, prompts for -y
```

For the `api` command, dry-run requires explicit write method (POST/PUT/PATCH/DELETE); GET returns FlagError:

```bash
echo '{"name":"foo"}' | octo-rag api -X POST /api/v1/knowledge-bases --input - --dry-run   # OK
octo-rag api /api/v1/knowledge-bases --dry-run                                              # exit 2: requires explicit -X
```

---

## Resuming streams

The `octo-rag session resume` command resumes an SSE event stream for an existing assistant message. Useful for network-blip recovery or polling long-running agent invocations:

```bash
# Original streaming call captures session_id + message_id from init event:
octo-rag session ask "..." --agent ag_xxxx --format ndjson | tee /tmp/stream.ndjson
# {"type":"init","session_id":"sess_abc","message_id":"msg_xyz"}
# ... events flow ...
# [network blip]

# Resume the same stream:
octo-rag session resume sess_abc --message msg_xyz
# Server REPLAYS all stored events from the start, then tails new ones.
# Agent must dedupe (by message_id or event hash) to avoid double-processing.
```

### Tool-approval unlock chain

An agent run may pause the stream on a tool-approval event until a human approves or rejects the pending tool call. The unlock sequence:

```bash
# 1. Stream pauses with a tool-approval event carrying a pending_id.
# 2. Surface the pending tool call to the user; get explicit go-ahead.
octo-rag session tool-approval resolve pend_xxx -y                      # approve
# octo-rag session tool-approval resolve pend_xxx --reject --reason "..." -y  # reject
# 3. Resume the stream — server replays + tails from where the run was blocked.
octo-rag session resume sess_abc --message msg_xyz
```

Pass `--modified-args '{"key":"value"}'` to replace tool arguments on approve (must be a non-empty JSON object). Never auto-pass `-y` — the approval is the exit-10 human-in-the-loop gate.

Server-side buffer TTL: 1 hour for redis mode; process lifetime for memory mode (default). After TTL, expect `local.sse_stream_aborted` typed error.

See `cli/AGENTS.md` "Stream recovery" section for the full agent contract.

---

## Health check

Run `octo-rag doctor` for a 4-status diagnostic (OK / warn / fail /
skip) covering base URL reachability, authentication, server-CLI
version skew, and credential storage backend. Add `--format json` for
machine-readable output, `--offline` to skip network checks.

For per-resource verification, the `status` / `check` verb pair gives
a fast vs deep choice:

| Verb | Cost | Use |
|---|---|---|
| `octo-rag kb status <kb-id>`     | 1 HTTP    | live counts / processing flag |
| `octo-rag kb check <kb-id>`      | 1+N HTTP  | adds `failed_count` via doc-list page-walk |
| `octo-rag agent status <agent-id>` | 1 HTTP  | reachable / model_id |
| `octo-rag agent check <agent-id>`  | 1+N HTTP | also probes every KB in the agent's scope |

`octo-rag doc wait <doc-id> [<doc-id>...]` blocks until each document
reaches a terminal `parse_status` (completed or failed). Exit codes:
0 (all completed), 1 (any failed), 124 (`--timeout` reached), 130
(Ctrl-C / SIGTERM). Multi-target is polled concurrently (max 5 in
flight; pipe through `xargs -P` for more).

---

## Development

```bash
# Run unit + contract tests
go test ./...

# Run only on an authorized test server (WEKNORA_E2E_HOST + WEKNORA_E2E_TOKEN)
go test -tags acceptance_e2e ./acceptance/e2e/...

# Static analysis
go vet ./...
```

CI (`.github/workflows/cli.yml`) builds and tests the CLI with Go 1.26 on Linux and Windows. Linux also checks all three executable names and bundled skills.

---

## Contributing / Reporting issues

- **Bugs and feature requests**: this fork (`90le/octo-rag`) does not
  track issues on GitHub; contact the repository maintainers directly.
- **Security disclosures**: see the repository-level
  [SECURITY.md](../SECURITY.md). Do not file public issues for
  security findings.
- **Pull requests**: the developer guide for editing the CLI lives in
  [AGENTS.md](AGENTS.md) (build / test / command-surface design SOP /
  CRUD flag conventions). Run `go test ./... -race -count=1` and `go vet ./...`
  before submitting.

---

## License

MIT — see the repository [LICENSE](../LICENSE).
