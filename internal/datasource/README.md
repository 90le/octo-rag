# 业问 Octo · Data source synchronization

A data source binds one external selection to a knowledge base in a workspace. Octo uses the shared scheduler, ingestion service and connector interface. Its GitHub and server-folder extensions also support read-only text snapshots.

For the operator's view, see [data sources and source access](../../docs/product/datasources.md). For a new implementation, follow the [connector guide](CONNECTOR_IMPLEMENTATION_GUIDE.md).

## Where to make a change

| Concern | Source of truth |
| --- | --- |
| Connector contracts, registry and display metadata | [connector.go](connector.go) |
| Configuration, resources, fetched items, sync logs and cursors | [types/datasource.go](../types/datasource.go) |
| Shared connector registration | [`initConnectorRegistry`](../container/container.go) |
| Octo registration, folder grants and GitHub plan recovery | [datasource_extensions.go](../container/datasource_extensions.go) |
| Scheduling, notifications between instances and stale jobs | [scheduler.go](scheduler.go), [stale_sync_runner.go](stale_sync_runner.go) |
| Dispatch, ingestion and access checks | [datasource_service.go](../application/service/datasource_service.go), [datasource_sync_guard.go](../application/service/datasource_sync_guard.go) |
| Persisted state | [repository interfaces](../types/interfaces/datasource.go), [datasource_repo.go](../application/repository/datasource_repo.go) |
| Workspace editor and API bindings | [DataSourceEditorDialog.vue](../../frontend/src/views/knowledge/settings/DataSourceEditorDialog.vue), [index.ts](../../frontend/src/api/datasource/index.ts) |

### Registered connectors

The base registry includes `feishu`, `lark`, `feishu_drive`, `lark_drive`, `notion`, `confluence`, `yuque`, `dingtalk`, `ima`, `rss`, `gitlab`, `seafile` and `nextcloud`. Octo adds `github` and `local_folder` through the registry decorator. The server-folder connector requires the local grant registry. Registration errors must reach the consumers of that registry.

`GET /api/v1/datasource/types` lists metadata ordered by priority. The metadata catalog includes entries without a registered connector. Check `ConnectorRegistry.Get`, the editor's availability flag and the required configuration before treating a connector as usable. Keep third-party names such as Feishu and Lark intact.

## What happens during a sync

1. An administrator triggers a sync, or [the scheduler](scheduler.go) queues one from a saved schedule. An empty schedule permits manual runs only. The cron parser includes seconds, so `0 0 */6 * * *` means every six hours at minute and second zero. A running job check and deterministic task IDs reduce overlap across instances.
2. [`ProcessSync`](../application/service/datasource_service.go) loads the saved source, configuration and tenant scope. It validates the active run and access before dispatch. Loss of access must stop further work.
3. The service selects the first applicable path below. Inspect the resulting sync log and individual failures before assuming that ingestion completed.
4. A later run starts from the last confirmed state. Keep cancellation, incomplete scans, deletion settings and partially ingested files distinct when reconciling changes.

| Path, in dispatch order | What it does |
| --- | --- |
| Read-only source snapshot | Uses [snapshot policy](snapshot/policy.go) and [storage](snapshot/store.go) to publish a bounded text view. A failed replacement must leave the last published version available to authorized readers. Snapshot files never enter RAG or become a command workspace |
| GitHub document sync | Uses the [GitHub document plan](../application/service/datasource_github_documents.go) to process files in bounded batches with per-file acknowledgement |
| Streaming connector | Interleaves fetch and ingestion with complete checkpoints. `FullStreamingConnector` can retain the previous baseline for deletion reconciliation on a full run |
| Batch connector | Uses `FetchIncremental` or `FetchAll`. On a full sync, `FullSyncWithCursor` can reconcile deleted items against the previous cursor |

### State, retries and removal

- `DataSource` tracks the connector type, selections, settings, scheduling, conflict strategy and last sync state. Its status is `active`, `paused`, `error` or `deleted`. `SyncLog` records an individual attempt as `running`, `success`, `partial`, `failed` or `canceled`.
- `SyncCursor` holds a timestamp, connector-specific state and a schema hash. A checkpoint must be a complete restart point. Keep failed items eligible for retry. A linear cursor cannot skip over an unconfirmed item.
- A streaming connector that tracks items independently can opt into `ItemFailureIsolatingConnector`. It can continue after `ErrItemIngestFailed` while retaining the old version for that item. Report unchanged items through `RecordUnchangedItem`. Stop on fatal errors, cancellation, exhausted storage quota or ten consecutive isolated ingestion failures.
- `sync_deletions` controls reconciliation of source-side removals. `DELETE /api/v1/datasource/:id` detaches a source. Removing generated content has a separate preview and confirmation. Losing permission to a folder blocks subsequent reads but does not automatically retract already indexed documents.

## HTTP routes

The collection is `/api/v1/datasource`. Shorter paths are relative to that endpoint. Workspace roles are minimums. API-key capabilities, ownership and knowledge-base access checks still apply. See [shared routes](../router/routes_infra.go), [Octo extensions](../router/routes_octo_datasources.go) and [the credential handler](../handler/datasource_credentials.go).

| Role | Method and path | Purpose |
| --- | --- | --- |
| Viewer | `GET /types`, `GET /api/v1/datasource?kb_id=…`, `GET /:id` | Metadata, sources for a knowledge base and saved details |
| Viewer | `GET /:id/logs`, `GET /logs/:log_id` | List runs and inspect a specific outcome |
| Admin | `POST /validate-credentials`, `POST /:id/validate` | Check an unsaved configuration or a saved connection |
| Admin | `POST /api/v1/datasource`, `PUT /:id`, `PATCH /:id/sync-settings` | Create, update non-secret settings or change sync settings |
| Admin | `PUT /:id/credentials`, `DELETE /:id/credentials/credentials` | Replace or clear the entire connector credential map |
| Admin | `GET /:id/resources?parent_id=…`, `POST /:id/resource-ancestors` | Load immediate children or reveal saved selections from `resource_ids` |
| Admin | `POST /:id/sync`, `POST /:id/pause`, `POST /:id/resume` | Queue a run, pause a source or resume it |
| Admin | `DELETE /:id`, `POST /:id/delete-preview`, `POST /:id/delete` | Detach, preview a removal or confirm the selected removal mode |
| Admin | `POST /:id/restart-recovery/preview`, `POST /:id/restart-recovery`, `GET /restart-recovery/:run_id` | Preview, start and inspect supported interrupted-run recovery |
| Viewer | `GET /:id/local-files` | Inspect the tracked state of individual files |
| Admin | `GET /:id/local-deletion-review`, `POST /:id/local-deletion-review/confirm` | Review and confirm pending file removals |
| Admin | `GET /local-roots`, `GET /local-roots/:root_id/directories` | List authorized roots and browse their directories |
| Admin | `POST /github/discover`, `POST /github/batch/scope-preview`, `POST /github/batch` | Discover repositories, preview selection and create a batch |
| Admin | `POST /github/schedule-migration/preview`, `POST /github/schedule-migration/apply` | Preview and apply schedule changes for GitHub sources |

For server folders, [platform administrators](../router/routes_local_source_roots.go) register spaces and grant roots. Workspace administrators choose from the authorized roots. The API takes a root identifier, never a host path.

Knowledge-base operations have their own access checks. Use `POST /api/v1/knowledge-bases/:id/github-document-scope-preview` with write access as the owner or an administrator. Viewers with read access can list snapshots at `GET /api/v1/knowledge-bases/:id/sources` and use `GET` on `/:source_id/tree`, `/:source_id/read` or `/:source_id/search` under that endpoint.

## Verification

Run focused tests from the repository root. The [registry tests](../container/datasource_extensions_test.go) distinguish base connectors from Octo additions. The [ingestion tests](../application/service/datasource_ingest_ack_test.go) exercise cursor safety on failure.

```bash
go test ./internal/datasource -count=1
go test ./internal/container -run 'TestConnectorRegistry|TestOctoConnectorsExtendBaseRegistry|TestDataSourceExtensionsRequireValidGrants' -count=1
go test ./internal/application/service -run 'TestProcessSyncIngest|TestStreamIngest' -count=1
```

Use a CGO-capable environment for the server packages. Local fixtures do not verify a live external account.

## Feishu request pacing and rate-limit retries

The [Feishu request gates](connector/feishu/core/request_limits.go) cover export creation, export status polling, export downloads, and Wiki node
listing. Each has a separate request budget. Clients using the same API host and
App ID share these budgets within one backend process, including concurrent data
sources and task retries. Document tokens, export tickets, and query parameters
do not create additional budgets.

| Environment variable | Default | Behavior |
| --- | --- | --- |
| `FEISHU_API_REQUESTS_PER_MINUTE` | `80` | Positive integer. Requests to each paced API are evenly spaced (750 ms by default), without accumulating burst capacity. |
| `FEISHU_RATE_LIMIT_RETRY_WAIT` | `10s` | Positive Go duration used when the response supplies no valid reset/retry hint. |
| `FEISHU_RATE_LIMIT_MAX_WAIT` | `5m` | Positive Go duration capping each cooldown, including response-header hints and the fallback. |
| `FEISHU_EXPORT_MAX_POLLS` | `30` | Positive integer bounding status polls of the same export task. API retries do not consume additional polls. |
| `FEISHU_EXPORT_POLL_INTERVAL` | `2s` | Positive Go duration between status polls while the export is still processing. |

Invalid values use the defaults. Other Feishu APIs retain their existing request
frequency, with reactive cooldowns scoped to the HTTP method and normalized API
path template. Document tokens, table IDs, sheet ranges, and query parameters do
not split a known API's cooldown. Media downloads, file downloads, docx blocks,
raw content, bitable fields/record searches, sheet values, folder metadata, Wiki
space listing, and Wiki node lookup use independent cooldowns. Unknown endpoints
use their service/version/resource prefix. Check the application's actual API
quotas before increasing the configured budget.

JSON requests retry HTTP 429 and HTTP 400/200 responses containing Feishu error
code `99991400`. Downloads retry HTTP 429 and HTTP 400 with that error code.
The wait is the longer valid value from `x-ogw-ratelimit-reset` and `Retry-After`.
`Retry-After` also accepts an HTTP date. All hints are clamped to the configured
maximum so an unreasonable gateway header cannot indefinitely block later syncs.
Without a valid hint, a rate-limit response imposes a 10-second cooldown by
default. The three retries add a nominal 30 seconds of cooldown. Shared pacing
or further rate-limit responses from other clients can extend the total wait.
Only callers of the same API share that cooldown. Requests retain the existing
limit of three retries. Even when retries are exhausted, subsequent documents and other
clients sharing that API wait for the cooldown. Waiting honors task cancellation.
Ordinary permission/validation errors still fail immediately, and download error
bodies retain their existing size bounds.

Export polling uses a bounded number of polls rather than a 60-second wall-clock
deadline. Shared pacing and cooldown waits therefore do not cause false export
timeouts or create replacement tasks within the operation. With the defaults,
an export that remains processing is checked up to 30 times, with 2 seconds
between polls. The caller's context bounds total elapsed time, including waits
and retries. Exhausting the poll budget retains the `feishu_timeout` failure
classification. Tokens are checked again after gate waits. Requests needing a
token refresh rejoin the gate afterwards, so both JSON requests and downloads
remain paced and honor any cooldown imposed during the refresh.

These budgets are process-local. Multiple backend instances or other applications
using the same Feishu credentials may still hit the upstream quota. Configure
their combined traffic accordingly.
