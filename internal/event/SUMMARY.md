# 业问 Octo 进程内事件总线

[EventBus](event.go)把应用里的查询、检索、生成和工具事件交给已注册的处理器。事件仅在当前进程中分发。需要持久化与幂等的 IM 消息仍走[收件账本](../im/octo/inbox.go)，业务授权和操作确认由相应服务处理。

## 选择分发方式

| 调用 | 执行顺序 | 调用者看到的结果 |
| --- | --- | --- |
| `NewEventBus().Emit` | 按注册顺序逐个执行 | 首个错误会中断后续处理并返回。需要把 panic 转成错误时，显式使用 `WithRecovery` |
| `NewAsyncEventBus().Emit` | 每个处理器独立运行，不等待完成 | 不回传处理器的错误。异步分发会捕获并记录 panic。需要追踪失败时由处理器自行记录 |
| 两种总线的 `EmitAndWait` | 并发执行并等待全部处理器结束 | 捕获 panic 并转为错误。返回收集到的首个非空错误，顺序不固定 |

三种方式都只匹配完全相同的事件类型。没有订阅者时返回 `nil`。需要按顺序执行且希望上一步失败后停止时，使用同步 `Emit`。处理器应自行检查 `ctx` 的取消和截止时间。

## 在模块内订阅

以下片段用于本仓库的 Go 包，导入路径沿用原模块名。处理器只读取查询所需的统计信息，避免把原始问题、工具参数、凭据和隐藏推理写入日志。

```go
package example

import (
    "context"
    "fmt"

    "github.com/Tencent/WeKnora/internal/event"
)

func observe(ctx context.Context, sessionID, requestID string) error {
    bus := event.NewEventBus()
    handler := func(ctx context.Context, e event.Event) error {
        if err := ctx.Err(); err != nil {
            return err
        }
        data, ok := e.Data.(event.RetrievalData)
        if !ok {
            return fmt.Errorf("unexpected retrieval payload %T", e.Data)
        }
        fmt.Printf("retrieval_ms=%d\n", data.Duration)
        return nil
    }
    bus.On(event.EventRetrievalComplete,
        event.ApplyMiddleware(handler, event.WithTiming(), event.WithRecovery()))

    e := event.NewEvent(event.EventRetrievalComplete, event.RetrievalData{Duration: 12}).
        WithSessionID(sessionID).
        WithRequestID(requestID)
    return bus.Emit(ctx, e)
}
```

在实际模块中将订阅者和发布者接到同一个实例。依赖 `types.EventBusInterface` 的模块可使用 [`bus.AsEventBusInterface()`](adapter.go) 适配 `On` 和 `Emit`。使用[全局函数](global.go)时，首次读取默认创建同步总线。`SetGlobalEventBus` 直接替换实例，避免在工作线程运行期间调用。

## 订阅与数据边界

- `On` 可为同一事件类型添加多个处理器。`Off(eventType)` 会移除该类型的所有处理器，`Clear()` 清空全部订阅。共用总线时不要用它们清理单个请求。`HasHandlers` 和 `GetHandlerCount` 可检查当前订阅。
- [`NewEvent`](event_data.go)创建事件和元数据映射。`WithSessionID`、`WithRequestID` 和 `WithMetadata` 返回事件值，保留链式调用结果。没有指定 `ID` 时，分发函数在接收到的事件副本上生成 UUID。需要跨次关联的调用方应在发送前设置稳定的 ID。
- 异步 `Emit` 和 `EmitAndWait` 会为各处理器浅拷贝 `Metadata`，其中嵌套对象和 `Data` 仍可能共享。把共享载荷视为只读。同步 `Emit` 顺序传递事件值，已有的元数据映射仍可共享。
- [`WithTiming`](middleware.go)记录处理器执行耗时并写入 `duration_ms`。业务事件载荷中的 `Duration` 由发布方提供，两者含义不同。`ApplyMiddleware` 按参数顺序从外向内组合。`WithLogging` 会记录会话、请求标识及错误，启用前核对日志范围。

## 新增事件与验证

1. 在 [event.go](event.go) 中检查已有事件类型，再到 [event_data.go](event_data.go) 核对载荷。现有事件覆盖查询、检索、重排、合并、聊天、Agent 进度和工具、审批、用户输入、MCP OAuth、记忆召回及上下文压缩等场景。
2. 沿调用路径核对实际发布点、适配器和消费者。新增常量不会自动产生事件或开放前端展示。对外展示的进度与最终答案需遵守各渠道的权限和脱敏规则。
3. 参考[订阅与监控示例](usage_example.md)、[用法测试](example_test.go)和[并发元数据测试](async_event_isolation_test.go)，覆盖处理器出错、取消、并发写入隔离和空订阅。性能对比请在相同环境与负载下重新运行基准。

```bash
go test ./internal/event -count=1
go test -race ./internal/event -run 'TestAsyncEmit|TestEmitAndWait' -count=1
go test ./internal/event -run '^$' -bench '^BenchmarkEventBus_Emit$' -benchmem
```

竞态检测请在支持 `-race`、已配置 CGO 的环境执行。
