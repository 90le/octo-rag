# Octo Go HTTP Client

[简体中文](README.md) · [Octo source](https://github.com/90le/octo-weknora)

Use this module to connect a Go program to 业问 Octo. Start with a read-only request to list the knowledge bases available to the caller.

## Run a local example

Use Go 1.24.2 or later. Clone `90le/octo-weknora`, then open an empty `octo-reader` directory next to the checkout. Octo retains the upstream import path for compatibility. The local `replace` points to your checkout and `v0.0.0` is a placeholder.

```sh
go mod init example.com/octo-reader
go mod edit -require=github.com/Tencent/WeKnora/client@v0.0.0 -replace=github.com/Tencent/WeKnora/client=../octo-weknora/client
```

Save this program as `main.go`. Set `OCTO_RAG_HOST` to the deployment root, for example `https://octo.example.com`. Include any proxy prefix and omit `/api/v1`. Supply `OCTO_RAG_API_KEY` through the environment, then run `go run .`. The example reads both variables explicitly.

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    "github.com/Tencent/WeKnora/client"
)

func main() {
    host, key := os.Getenv("OCTO_RAG_HOST"), os.Getenv("OCTO_RAG_API_KEY")
    if host == "" || key == "" {
        log.Fatal("Set OCTO_RAG_HOST and OCTO_RAG_API_KEY")
    }
    apiClient := client.NewClient(host, client.WithAPIKey(key))
    bases, err := apiClient.ListKnowledgeBases(context.Background())
    if err != nil {
        log.Fatal(err)
    }
    fmt.Printf("%d knowledge bases\n", len(bases))
}
```

## Main Features

The client includes the following main functional modules:

1. **Session Management**: Create, retrieve, update, and delete sessions
2. **Knowledge Base Management**: Create, retrieve, update, and delete knowledge bases
3. **Knowledge Management**: Add, retrieve, and delete knowledge content
4. **Workspace Management**: CRUD operations for workspaces
5. **Knowledge Q&A**: Stream answers and collect references
6. **Chunk Management**: Query, update, and delete knowledge chunks
7. **Message Management**: Retrieve and delete session messages
8. **Model Management**: Create, retrieve, update, and delete models
9. **Evaluation Function**: Start evaluation tasks and get evaluation results
10. **Sandbox skills**: Install a skill onto a sandbox config (zip upload, or ClawHub / SkillHub / GitHub source) and configure the environment variables it needs
11. **Long-term memory**: The caller's cross-session memories (settings, items, confirm/reject, topics, document affinity, export, consolidate)
12. **Auth**: Login, refresh tokens, and switch the active workspace (`SwitchTenant` records the last-active-tenant preference)

## Authentication and workspaces

Use `WithAPIKey` for `X-API-Key` or `WithBearerToken` for a login JWT. The deprecated `WithToken` maps to `WithAPIKey`. Omit `WithTenantID` for normal requests. Credentials identify the workspace.

Only callers authorized for cross-workspace access should set `WithTenantID`. It adds `X-Tenant-ID` on every request. A `TenantID` value in the request context overrides the default for that request. The server checks permissions in both cases.

Use the following snippets inside a function returning `error`. They assume an initialized `apiClient`, a context and the indicated resource IDs. Run write examples in an isolated test workspace.

### Example: Create Knowledge Base and Upload File

```go
// Create knowledge base
kb := &client.KnowledgeBase{
    Name:        "Test Knowledge Base",
    Description: "This is a test knowledge base",
    ChunkingConfig: client.ChunkingConfig{
        ChunkSize:    500,
        ChunkOverlap: 50,
        Separators:   []string{"\n\n", "\n", ". ", "? ", "! "},
    },
    ImageProcessingConfig: client.ImageProcessingConfig{
        ModelID: "image_model_id",
    },
    EmbeddingModelID: "embedding_model_id",
    SummaryModelID:   "summary_model_id",
}

kb, err := apiClient.CreateKnowledgeBase(context.Background(), kb)
if err != nil {
    return err
}

// Upload knowledge file with metadata
metadata := map[string]string{
    "source": "local",
    "type":   "document",
}
// The last 4 parameters are optional: whether to enable multimodal processing, a custom file name, the ingestion channel (empty defaults to "web"), and parse config overrides; pass nil, "", "", nil for the defaults
knowledge, err := apiClient.CreateKnowledgeFromFile(context.Background(), kb.ID, "path/to/file.pdf", metadata, nil, "", "", nil)
if err != nil {
    return err
}

// Download original files from one knowledge base as a ZIP (max 200 IDs, 512 MiB)
err = apiClient.DownloadKnowledgeFiles(context.Background(), kb.ID, []string{knowledge.ID}, "knowledge-files.zip")
if err != nil {
    return err
}
```

### Example: Create a session and stream answers

Create the conversation first. Select the knowledge base at query time. Use a context deadline to bound the stream. Append only `ResponseTypeAnswer` fragments to a buffer if you need the full answer.

```go
ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
defer cancel()

session, err := apiClient.CreateSession(ctx, &client.CreateSessionRequest{
    Title: "Octo Q&A",
})
if err != nil {
    return err
}
err = apiClient.KnowledgeQAStream(ctx, session.ID, &client.KnowledgeQARequest{
    Query:            "What is machine learning?",
    KnowledgeBaseIDs: []string{knowledgeBaseID},
}, func(event *client.StreamResponse) error {
    switch event.ResponseType {
    case client.ResponseTypeAnswer:
        fmt.Print(event.Content)
    case client.ResponseTypeError:
        return fmt.Errorf("Octo: %s", event.Content)
    }
    return nil
})
if err != nil {
    return err
}
```

### Example: Managing Models

```go
// Create model
modelRequest := &client.CreateModelRequest{
    Name:        "Test Model",
    Type:        client.ModelTypeKnowledgeQA,
    Source:      client.ModelSourceLocal,
    Description: "This is a test model",
    Parameters: client.ModelParameters{
        "temperature": 0.7,
        "top_p":       0.9,
    },
    IsDefault: false,
}
model, err := apiClient.CreateModel(context.Background(), modelRequest)
if err != nil {
    return err
}

// List all models
models, err := apiClient.ListModels(context.Background())
if err != nil {
    return err
}
```

### Example: Managing Knowledge Chunks

Set `UpdateChunkRequest.ExpectedRevision` to a pointer to the target chunk's `ContentRevision`
to prevent overwriting a newer edit. On HTTP 409, reread and reconcile before retrying.
A nil pointer omits the check; a pointer to zero checks the initial revision.

```go
chunks, _, err := apiClient.ListKnowledgeChunks(ctx, knowledgeID, 1, 10)
if err != nil {
    return err
}
for _, chunk := range chunks {
    if chunk.ID != chunkID {
        continue
    }
    _, err = apiClient.UpdateChunk(ctx, knowledgeID, chunkID, &client.UpdateChunkRequest{
        ExpectedRevision: &chunk.ContentRevision,
        Content:          newContent,
        IsEnabled:        chunk.IsEnabled,
    })
    if err != nil {
        return err
    }
    break
}
```

### Example: Getting Session Messages

```go
// Get recent messages
messages, err := apiClient.GetRecentMessages(context.Background(), sessionID, 10)
if err != nil {
    return err
}

// Get messages before a specific time
beforeTime := time.Now().Add(-24 * time.Hour)
olderMessages, err := apiClient.GetMessagesBefore(context.Background(), sessionID, beforeTime, 10)
if err != nil {
    return err
}
```

### Example: Install a sandbox skill from a registry

`source` must be explicit: `@owner/slug` for ClawHub, a full `https://clawhub.ai/skills-sh/owner/repo/slug` (or `skills-sh:owner/repo/slug`) for federated skills.sh listings, or a full GitHub / SkillHub URL. Bare `owner/slug` is rejected.

```go
skillID, err := apiClient.InstallSandboxSkillFromSource(
    context.Background(), sandboxConfigID, "@owner/slug")
if err != nil {
    return err
}
_ = skillID // follow /sandbox-configs/{id}/skills/{skillID}/install-events
```

### Example: Stop a stuck install

After a process restart the row may sit at `installing` with nothing running, which hides retry and uninstall. Stop rewrites the row immediately (and cancels the in-process goroutine if one is still alive). Then retry or uninstall as usual.

```go
skill, err := apiClient.StopSandboxSkill(context.Background(), sandboxConfigID, skillID)
if err != nil {
    return err
}
_ = skill
```

### Example: Retry a failed install

Installs usually fail for reasons the bundle cannot fix — an unreachable
sandbox, a package index that timed out. The server still holds the archive,
so the retry needs nothing from you.

```go
skillID, err := apiClient.ReinstallSandboxSkill(context.Background(), sandboxConfigID, skillID)
if err != nil {
    return err
}
```

### Example: Browse files of an installed skill

```go
files, err := apiClient.ListSandboxSkillFiles(context.Background(), sandboxConfigID, skillID)
if err != nil {
    return err
}
content, err := apiClient.GetSandboxSkillFile(context.Background(), sandboxConfigID, skillID, "SKILL.md")
if err != nil {
    return err
}
_ = files
_ = content
```

### Example: Configure a skill's environment variables

A skill declares the environment variables it needs when it is installed. Values live in two layers: a workspace value an admin sets for everybody, and a per-identity value that overrides it for the caller alone. No endpoint reads a stored value back; they only report whether one is set.

Read `workspaceSecret` and `personalSecret` from a secret store. An API key and a web login have distinct identities. A personal value entered through the web UI does not apply to runs driven by an API key. Prefer workspace values for integrations.

```go
// Workspace-wide, applies to everybody; requires Admin or above
skill, err := apiClient.SetSandboxSkillEnvValues(
    context.Background(), sandboxConfigID, skillID,
    map[string]string{"TAVILY_API_KEY": workspaceSecret})
if err != nil {
    return err
}

// Applies to the calling identity alone
err = apiClient.SetMySkillEnvVar(
    context.Background(), skillID, "TAVILY_API_KEY", personalSecret)
if err != nil {
    return err
}

// See what is still unset. Clearing a value is a delete, not a write of ""
groups, err := apiClient.ListMyEnvVars(context.Background())
if err != nil {
    return err
}
_ = skill
_ = groups
```

## Complete Example

See [ExampleUsage](example.go) for a longer example. It includes model creation, edits and deletion. Review the placeholders and cleanup steps before running it in a disposable workspace.
