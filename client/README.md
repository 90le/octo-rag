# 业问 Octo Go HTTP 客户端

[English](README_EN.md) · [项目源码](https://github.com/90le/octo-weknora)

用 Go 接入业问 Octo 时，先列出当前身份可见的知识库。这个请求只读，可以验证服务地址和认证配置。

## 在本地运行示例

准备 Go 1.24.2 或更高版本，克隆 `90le/octo-weknora`，在仓库旁新建空目录 `octo-reader`，进入该目录运行下列命令。Octo 沿用上游的 Go 模块路径。这里的 `replace` 将依赖指向本地源码，`v0.0.0` 仅作占位。

```sh
go mod init example.com/octo-reader
go mod edit -require=github.com/Tencent/WeKnora/client@v0.0.0 -replace=github.com/Tencent/WeKnora/client=../octo-weknora/client
```

将下列程序保存为 `main.go`。设置 `OCTO_RAG_HOST` 为服务根地址，例如 `https://octo.example.com`。保留反向代理的路径前缀，省略 `/api/v1`。通过环境变量注入 `OCTO_RAG_API_KEY`，执行 `go run .`。这两个变量由示例代码显式读取。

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

## 主要功能

该客户端包含以下主要功能模块：

1. **会话管理**：创建、获取、更新和删除会话
2. **知识库管理**：创建、获取、更新和删除知识库
3. **知识管理**：添加、获取和删除知识内容
4. **空间管理**：空间的CRUD操作
5. **知识问答**：流式接收回答与引用
6. **Agent问答**：支持基于Agent的智能问答，包含思考过程、工具调用和反思
7. **分块管理**：查询、更新和删除知识分块
8. **消息管理**：获取和删除会话消息
9. **模型管理**：创建、获取、更新和删除模型
10. **沙箱技能**：向沙箱配置安装技能（zip 上传，或从 ClawHub / SkillHub / GitHub 等来源），并配置技能所需的环境变量
11. **长期记忆**：当前用户的跨会话记忆（设置开关、条目增删改、确认/否决、主题、文档亲和度、导出、立刻整理）
12. **认证**：登录、刷新令牌、切换激活空间（`SwitchTenant` 会写入最近活跃租户偏好）

## 认证与空间

API Key 使用 `WithAPIKey`，登录后的 JWT 使用 `WithBearerToken`。旧方法 `WithToken` 是 `WithAPIKey` 的兼容别名。常规请求直接使用凭据所属空间，无需设置 `WithTenantID`。

仅有跨空间访问权限的调用方可用 `WithTenantID` 设置默认目标空间。客户端会为每个请求添加 `X-Tenant-ID`。在请求上下文中设置 `TenantID` 可以覆盖本次请求的目标空间，两种方式均受服务端权限检查。

下列片段用于返回 `error` 的函数，假设已有 `apiClient`、请求上下文和对应资源 ID。涉及写入的示例请在独立测试空间运行。

### 示例：创建知识库并上传文件

```go
// 创建知识库
kb := &client.KnowledgeBase{
    Name:        "测试知识库",
    Description: "这是一个测试知识库",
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

// 上传知识文件并添加元数据
metadata := map[string]string{
    "source": "local",
    "type":   "document",
}
// 后 4 个参数均为可选：是否启用多模态、自定义文件名、导入渠道（空为 "web"）、解析配置覆盖；传 nil、""、""、nil 即使用默认值
knowledge, err := apiClient.CreateKnowledgeFromFile(context.Background(), kb.ID, "path/to/file.pdf", metadata, nil, "", "", nil)
if err != nil {
    return err
}

// 将同一知识库中的原始文件打包下载为 ZIP（最多 200 个 ID，合计 512 MiB）
err = apiClient.DownloadKnowledgeFiles(context.Background(), kb.ID, []string{knowledge.ID}, "knowledge-files.zip")
if err != nil {
    return err
}
```

### 示例：创建会话并进行流式问答

先创建会话，在提问时指定知识库。通过上下文设置流式请求的截止时间。如果需要完整回答，按顺序拼接 `ResponseTypeAnswer` 事件的内容。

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
    Query:            "什么是机器学习？",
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

### 示例：Agent智能问答

Agent问答提供更强大的智能对话能力，支持工具调用、思考过程展示和自我反思。

```go
// 创建Agent会话
agentSession := apiClient.NewAgentSession(session.ID)

// 进行Agent问答，带完整事件处理
err := agentSession.Ask(context.Background(), "搜索机器学习相关知识并总结要点",
    func(resp *client.AgentStreamResponse) error {
        switch resp.ResponseType {
        case client.AgentResponseTypeThinking:
            // Agent正在思考
            if resp.Done {
                fmt.Printf("💭 思考: %s\n", resp.Content)
            }

        case client.AgentResponseTypeToolCall:
            // Agent调用工具
            if resp.Data != nil {
                toolName := resp.Data["tool_name"]
                fmt.Printf("🔧 调用工具: %v\n", toolName)
            }

        case client.AgentResponseTypeToolResult:
            // 工具执行结果
            fmt.Printf("✓ 工具结果: %s\n", resp.Content)

        case client.AgentResponseTypeReferences:
            // 知识引用
            if resp.KnowledgeReferences != nil {
                fmt.Printf("📚 找到 %d 条相关知识\n", len(resp.KnowledgeReferences))
                for _, ref := range resp.KnowledgeReferences {
                    fmt.Printf("  - [%.3f] %s\n", ref.Score, ref.KnowledgeTitle)
                }
            }

        case client.AgentResponseTypeAnswer:
            // 最终答案（流式输出）
            fmt.Print(resp.Content)
            if resp.Done {
                fmt.Println() // 结束后换行
            }

        case client.AgentResponseTypeReflection:
            // Agent的自我反思
            if resp.Done {
                fmt.Printf("🤔 反思: %s\n", resp.Content)
            }

        case client.AgentResponseTypeError:
            // 错误信息
            fmt.Printf("❌ 错误: %s\n", resp.Content)
        }
        return nil
    })

if err != nil {
    return err
}

// 简化版：只关心最终答案
var finalAnswer string
err = agentSession.Ask(context.Background(), "什么是深度学习?",
    func(resp *client.AgentStreamResponse) error {
        if resp.ResponseType == client.AgentResponseTypeAnswer {
            finalAnswer += resp.Content
        }
        return nil
    })
```

### Agent事件类型说明

| 事件类型 | 说明 | 何时触发 |
|---------|------|---------|
| `AgentResponseTypeThinking` | Agent思考过程 | Agent分析问题和制定计划时 |
| `AgentResponseTypeToolCall` | 工具调用 | Agent决定使用某个工具时 |
| `AgentResponseTypeToolResult` | 工具执行结果 | 工具执行完成后 |
| `AgentResponseTypeReferences` | 知识引用 | 检索到相关知识时 |
| `AgentResponseTypeAnswer` | 最终答案 | Agent生成回答时（流式） |
| `AgentResponseTypeArtifactsPending` | 生成文件上传中 | 回答结束后、文件写入对象存储完成前 |
| `AgentResponseTypeReflection` | 自我反思 | Agent评估自己的回答时 |
| `AgentResponseTypeError` | 错误 | 发生错误时 |

### Agent问答的高级用法

更多高级用法示例，见上文「示例：Agent智能问答」一节与 `agent.go`（`NewAgentSession` / `Ask` / `AskWithRequest`），包括：
- 基础Agent问答
- 工具调用跟踪
- 知识引用捕获
- 完整事件跟踪
- 自定义错误处理
- 流取消控制
- 多会话管理

### 示例：管理模型

```go
// 创建模型
modelRequest := &client.CreateModelRequest{
    Name:        "测试模型",
    Type:        client.ModelTypeKnowledgeQA,
    Source:      client.ModelSourceLocal,
    Description: "这是一个测试模型",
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

// 列出所有模型
models, err := apiClient.ListModels(context.Background())
if err != nil {
    return err
}
```

### 示例：管理知识分块

更新时可将目标分块的 `ContentRevision` 地址传入 `UpdateChunkRequest.ExpectedRevision`，防止覆盖其他用户的新编辑。
收到 HTTP 409 后，应重新读取并合并编辑内容再重试。此字段为 `nil` 时省略检查，指向 `0` 时检查初始修订号。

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

### 示例：重新解析知识

```go
// 重新解析知识（删除现有内容并重新解析）
// 适用场景：
// 1. 原始解析失败，需要重试
// 2. 更新了解析配置（如分块策略、多模态设置等），需要重新解析
// 3. 知识内容已更新，需要刷新解析结果

knowledge, err := apiClient.ReparseKnowledge(context.Background(), knowledgeID)
if err != nil {
    return err
}

// 知识将进入 "pending" 状态，异步重新解析
fmt.Printf("Knowledge ID: %s\n", knowledge.ID)
fmt.Printf("Parse Status: %s\n", knowledge.ParseStatus)      // "pending"
fmt.Printf("Enable Status: %s\n", knowledge.EnableStatus)    // "disabled"

// 可以轮询检查解析状态
for {
    time.Sleep(5 * time.Second)
    knowledge, err := apiClient.GetKnowledge(context.Background(), knowledgeID)
    if err != nil {
        return err
    }

    if knowledge.ParseStatus == "completed" {
        fmt.Println("Knowledge re-parsing completed!")
        break
    } else if knowledge.ParseStatus == "failed" {
        fmt.Printf("Knowledge re-parsing failed: %s\n", knowledge.ErrorMessage)
        break
    }
}
```

### 示例：取消解析

```go
// 取消正在进行的解析任务（资源紧张 / 上传错误文件时使用）
// - 已经 completed / failed 的知识不能取消
// - 已写入的分块/索引会保留，可后续调用 ReparseKnowledge 重新解析

knowledge, err := apiClient.CancelKnowledgeParse(context.Background(), knowledgeID)
if err != nil {
    return err
}
fmt.Printf("Parse Status: %s\n", knowledge.ParseStatus) // "cancelled"
```

### 示例：查看文档解析追踪（Span 树）

```go
// 获取文档解析流水线的 Span 树（root → stage → subspan）
// - attempt 传 0 表示获取最新一次解析尝试
// - 始终返回 5 个标准阶段：docreader / chunking / embedding / multimodal / postprocess
trace, err := apiClient.GetKnowledgeProcessingSpans(context.Background(), knowledgeID, 0)
if err != nil {
    return err
}
fmt.Printf("ParseStatus=%s CurrentStage=%s\n", trace.ParseStatus, trace.CurrentStage)
for _, stage := range trace.Trace.Children {
    fmt.Printf("- %s: %s (%dms)\n", stage.Name, stage.Status, stage.DurationMs)
}
```

### 示例：获取会话消息

```go
// 获取最近消息
messages, err := apiClient.GetRecentMessages(context.Background(), sessionID, 10)
if err != nil {
    return err
}

// 获取指定时间之前的消息
beforeTime := time.Now().Add(-24 * time.Hour)
olderMessages, err := apiClient.GetMessagesBefore(context.Background(), sessionID, beforeTime, 10)
if err != nil {
    return err
}
```

### 示例：从托管平台安装沙箱技能

`source` 必须写明确：ClawHub 用 `@owner/slug`，ClawHub 上的 skills.sh 条目用完整 `https://clawhub.ai/skills-sh/owner/repo/slug` 或 `skills-sh:owner/repo/slug`，GitHub / SkillHub 粘贴完整 URL。不要传裸的 `owner/slug`。

```go
skillID, err := apiClient.InstallSandboxSkillFromSource(
    context.Background(), sandboxConfigID, "@owner/slug")
if err != nil {
    return err
}
_ = skillID // 用 skillID 订阅 /sandbox-configs/{id}/skills/{skillID}/install-events
```

### 示例：停止卡住的安装

服务重启后安装行可能一直停在 `installing`，界面无法重试或卸载。停止会立刻改写该行（进程内若还有 goroutine 也会取消），之后可以再调重试或卸载。

```go
skill, err := apiClient.StopSandboxSkill(context.Background(), sandboxConfigID, skillID)
if err != nil {
    return err
}
_ = skill
```

### 示例：重试失败的安装

安装失败的原因常与安装包无关（沙箱不可达、依赖源超时）。服务端保留着原始安装包，重试无需再传一次。

```go
skillID, err := apiClient.ReinstallSandboxSkill(context.Background(), sandboxConfigID, skillID)
if err != nil {
    return err
}
```

### 示例：查看已安装技能的文件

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

### 示例：配置技能的环境变量

技能安装时会声明它需要哪些环境变量。值分两层：空间级由管理员设置、对所有人生效；个人级只对**当前调用身份**生效，并覆盖空间级。任何接口都不会回读已保存的值，只报告是否已设置。

`workspaceSecret` 和 `personalSecret` 分别从受保护的配置中读取。用 API Key 调用与网页登录是两种不同身份，在网页里填的个人级值不会作用于 API Key 发起的执行。集成场景请优先用空间级值。

```go
// 空间级：对该空间所有人生效，需要 Admin 及以上权限
skill, err := apiClient.SetSandboxSkillEnvValues(
    context.Background(), sandboxConfigID, skillID,
    map[string]string{"TAVILY_API_KEY": workspaceSecret})
if err != nil {
    return err
}

// 个人级：只对当前调用身份生效
err = apiClient.SetMySkillEnvVar(
    context.Background(), skillID, "TAVILY_API_KEY", personalSecret)
if err != nil {
    return err
}

// 查看哪些变量还没填。清空一个值用 Delete，而不是写入空字符串
groups, err := apiClient.ListMyEnvVars(context.Background())
if err != nil {
    return err
}
_ = skill
_ = groups
```

## 完整示例

[ExampleUsage](example.go) 演示了从创建知识库到问答的流程，含模型创建、编辑和删除操作。请先核对占位参数和清理步骤，仅在独立测试空间使用。
