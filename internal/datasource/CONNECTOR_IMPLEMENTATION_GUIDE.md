# 业问 Octo · Implementing a data source connector

Start with [the sync architecture](README.md) and [the current Go contracts](connector.go). A connector translates a provider's resources and changes into Octo's data model. The application owns workspace access, persistence, ingestion, scheduling and publication. Keep provider-specific code in the connector so future upstream changes to the shared service can be reviewed independently.

## 1. Choose an existing pattern

| Requirement | Working implementation |
| --- | --- |
| Batch import with incremental versions | [Yuque](connector/yuque/connector.go) |
| Validate an account before the user selects a resource, or reconcile a full batch against its old cursor | [DingTalk](connector/dingtalk/connector.go) |
| Hierarchical picker, independent file versions and resumable full scans | [Nextcloud connector](connector/nextcloud/connector.go), [sync loop](connector/nextcloud/sync.go), [cursor](connector/nextcloud/cursor.go) |
| Per-item outcomes and approved local directories | [Server folder stream](connector/localfolder/document_stream.go), [grant registry](connector/localfolder/registry.go) |
| Reuse unchanged text from a previously published snapshot | [GitHub snapshot](connector/github/snapshot.go) |
| Process-wide request pacing for a provider | [Feishu request limits](connector/feishu/core/request_limits.go) |

Check whether an existing provider can support the new behavior with a setting. For example, Feishu and Lark reuse client code while keeping distinct provider IDs. Use the data source connector for file and document sync. IM adapters have a different responsibility.

## 2. Define the provider and its configuration

Create a package under `internal/datasource/connector/`. Use `connector.go` for the public implementation, `client.go` for provider calls and separate files for cursor logic and tests when needed. A registry shares its connector instance across sources. Keep account credentials and mutable scan state out of the shared instance.

Use a stable type ID. For shared connectors, add its constant to [the data source types](../types/datasource.go). Check existing IDs before introducing a new one. Keep the Go module import prefix `github.com/Tencent/WeKnora` when writing code in this fork.

| `DataSourceConfig` field | Use |
| --- | --- |
| `Type` | Stable connector ID, consistent with `Connector.Type()`, the registry and editor |
| `Credentials` | Provider-specific authentication fields. Use the existing credential flow. Do not copy them into settings, URLs, errors, logs or cursor state |
| `ResourceIDs` | Stable IDs selected from discovery. Validate the permitted scope again before fetching |
| `Settings` | Provider options such as filters or export mode. Preserve the meaning of missing fields when reading an older saved configuration |
| `SyncSource` | Server-supplied runtime context for the current workspace, knowledge base and source. Never accept it from request JSON or persist it in settings |

Use [`ValidateConnectorBaseURL` and `NewConnectorHTTPClient`](httpclient.go) for configurable HTTP endpoints. Validate the effective provider URL, including any default. The shared client applies the repository's network policy on redirects and connection establishment. Keep provider credentials restricted to their intended origin. Bound response sizes, set timeouts, propagate `ctx` and stop on cancellation. Test repeated pagination tokens, remote rate limits and malformed responses with a fake server.

## 3. Implement the required methods

Use [`Connector`](connector.go) as the authoritative signature list. Keep a compile-time assertion in the connector package. A streaming connector can also assert its optional capabilities as in [Nextcloud](connector/nextcloud/connector.go).

```go
var (
    _ datasource.Connector                     = (*Connector)(nil)
    _ datasource.FullStreamingConnector        = (*Connector)(nil)
    _ datasource.ItemFailureIsolatingConnector = (*Connector)(nil)
)
```

Only declare capabilities the implementation actually supports.

| Required method | Contract |
| --- | --- |
| `Type` | Return the stable nonempty provider ID |
| `Validate` | Check connection, authentication and saved selection requirements. Implement the optional `ValidateCredentials` method for discovery before a selection exists |
| `ListResources` | An empty `parentID` requests roots. A hierarchical provider returns direct children for a nonempty parent. A flat provider can return an empty slice for non-root calls |
| `ResolveResourceAncestors` | Return deduplicated ancestor IDs needed to reveal saved selections. Flat or already complete pickers can return an empty slice |
| `FetchAll` | Fetch the selected resources for a full batch import |
| `FetchIncremental` | Return changed items and the next cursor. Handle a missing cursor and retain a safe retry point on partial failure |

For each selectable [`Resource`](../types/datasource.go), set `ExternalID`, `Name` and `Type`. Use `ParentID` and `HasChildren` for lazy loading. Check that nested selections survive reopening the editor and that removed resources can be deselected.

## 4. Translate content and track progress

**Identity and content.** Give every `FetchedItem` a stable `ExternalID` independent of its display title. Use `SourceResourceID` to retain its selection context. Supply a useful title, MIME type, URL and provider timestamps where available. Sanitize generated filenames with [`SanitizeFileName`](filename.go). Supply `Content` for buffered data or a trusted `ContentStream` for consumption during `Emit`. Never persist an open stream in a cursor.

**Full sync and incremental sync.** Choose a cursor that can represent the provider's actual guarantees. A linear offset or commit needs a contiguous confirmed prefix. A per-file map can retain individual failures for a later run. Do not advance a cursor just because a remote download succeeded. Review [the service's acknowledgement logic](../application/service/datasource_service.go) and [ingestion regression tests](../application/service/datasource_ingest_ack_test.go).

| Optional capability | When to implement it |
| --- | --- |
| `FullSyncWithCursor.FetchAllFromCursor` | A full batch needs the prior cursor to identify source removals |
| `StreamingConnector.FetchStream` | Process large sources incrementally. Call `h.Emit` for changes, `h.Checkpoint` at safe boundaries and return a final cursor |
| `FullStreamingConnector.FetchFullStream` | Re-fetch the full selection while keeping its old deletion baseline |
| `ItemFailureIsolatingConnector.IsolatesItemIngestFailures` | Each item has independent version state. Only a matching `errors.Is(err, datasource.ErrItemIngestFailed)` may be isolated. Keep it retryable, continue the scan and propagate all other errors |
| `OutcomeStreamHandler` | The service can expose acceptance, current versions, deletion settings and local file state. Check for this optional handler before using it |
| `SnapshotConnector` and `IncrementalSnapshotConnector` | Build an immutable read-only text snapshot with the service's builder. A missing trusted previous snapshot requires a fresh build |

A checkpoint is a complete restart state, including any information needed to reconcile removals. A handler serializes it synchronously. On the unchanged fast path, call `datasource.RecordUnchangedItem(h)` for each in-scope item confirmed current. If a recorded ingestion failure must prevent acknowledgement, use `FetchedItem.RetryOnFailure` and cover the case in a test. Preserve cancellation, quota and authorization failures as fatal errors.

**Deletion safety.** Emit `IsDeleted` only for confirmed removals in the selected scope. Never infer removal from an interrupted listing, a denied request or a failed download. Respect the user's `sync_deletions` setting and test the behavior when it is disabled.

For a parent with attachment children, build child IDs with `types.SubtreeChildID`. If `ReplacesSubtree` is set, list the parent first and populate `SubtreeKeep` with every child still present, including children whose downloads failed. An empty keep list requests removal of every previous child. Skip reconciliation if the listing was incomplete.

**Read-only sources.** The [snapshot policy](snapshot/policy.go) checks `settings.mode`. Document ingestion uses `documents`, while `source` supports browsing without indexing or execution. Only offer a mode once the connector, service checks, permissions and editor all support it. Let the service activate a completed snapshot. Failed builds must leave the previous snapshot readable to authorized users.

## 5. Register the implementation and editor

1. For a shared upstream provider, follow [`initConnectorRegistry`](../container/container.go). Keep Octo-specific providers in [`registerOctoConnectors`](../container/datasource_extensions.go), which decorates the base registry before the scheduler starts. Register a provider once. `Register` rejects a nil connector or an empty ID but assigning a duplicate ID can replace an existing entry. Return initialization errors to the container.
2. Add the provider's name, description, authentication type, priority and supported capabilities to [`ConnectorMetadataRegistry`](connector.go). The catalog and the runtime registry are separate. Validate both, including the case where a connector is absent.
3. Update [the API bindings](../../frontend/src/api/datasource/index.ts), [editor](../../frontend/src/views/knowledge/settings/DataSourceEditorDialog.vue), [icons](../../frontend/src/views/knowledge/settings/datasourceIcons.ts) and localized strings. Mark sensitive fields explicitly. Show the actual provider name in connection instructions and use 业问 Octo for the host product.
4. Keep [workspace permissions](../router/routes_infra.go) and the [credential subresource](../handler/datasource_credentials.go) intact. A regular source update ignores incoming credentials. A credential update replaces the whole nonempty map. The editor must use the configured-state metadata rather than expecting the stored values to be returned.
5. Reuse the existing [service interfaces](../types/interfaces/datasource.go), queue and sync logs. For product-specific routes, follow the [Octo router extension](../router/routes_octo_datasources.go). Update the [product guide](../../docs/product/datasources.md) and [technical reference](../../website-docs/03-features/10-datasource.md) for new user-visible behavior.

## 6. Verify before enabling

Start with fake provider responses and an isolated workspace. The commands below exercise existing reference implementations. Add equivalent cases for the new provider and run its package tests. Use a CGO-capable environment for packages that depend on the server.

```bash
go test ./internal/datasource/connector/nextcloud -run 'TestPartialScan|TestFullSyncCheckpoint|TestItemIngestFailure|TestMissingRoot' -count=1
go test ./internal/container -run 'TestConnectorRegistry|TestOctoConnectors|TestDataSourceExtensions' -count=1
go test ./internal/application/service -run 'TestProcessSyncIngest|TestStreamIngest' -count=1
```

- [ ] Test initial discovery, nested selection, credential replacement and clearing, revoked access, and isolation between workspaces.
- [ ] Verify an initial import, an unchanged rerun, a changed item, a rename, a failed file followed by retry, and cancellation after a persisted checkpoint.
- [ ] Test full and incremental scans with deletion both enabled and disabled. Confirm an incomplete scan retains prior documents.
- [ ] Check sync log status and counts, retained versions, the resulting documents or published snapshot, and that no secret values reach responses or logs.
- [ ] Exercise the editor with a saved selection and the provider unavailable. Record which tests ran, which used fixtures and whether a separate live-provider check was authorized and completed.
