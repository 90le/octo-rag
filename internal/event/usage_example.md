# 业问 Octo 的事件订阅与监控示例

接入前先确认发布事件的总线、事件类型与载荷。只有订阅了同一条总线的处理器才能收到消息。[分发方式与错误处理](SUMMARY.md)说明了同步、异步和等待全部处理器完成的区别。

## 找到实际发布点

- [会话问答](../handler/session/qa.go)为当前请求创建 `event.NewEventBus()`。在会话初始化阶段注册订阅，确保处理器在第一个目标事件发出前就绪。直接订阅全局总线不会收到该请求独立总线上的消息。
- [Agent 引擎](../agent/engine.go)在需要展示阶段进度时发布 `EventAgentProgress`，载荷为 `AgentProgressData`。[工具执行](../agent/act.go)通过 `EventAgentToolResult` 发布 `AgentToolResultData`。[会话流处理器](../handler/session/agent_stream_handler.go)分别订阅这两种事件。
- 进度事件中的 `Content` 是完整快照。处理重放时按事件 ID 更新同一条进度。展示环节继续使用各渠道的权限和过滤逻辑，不把原始工具结果、隐藏推理或完整事件载荷直接转发给用户。

## 注册耗时统计并测试

下面的示例可作为 `internal/event` 目录下的外部包测试。它用独立总线模拟工具执行结果，只统计成功次数与耗时。`observeTool` 是示例自定义的订阅函数。生产接入时，把已有总线和线程安全的统计回调传给它，避免在每次工具调用时重复注册。

```go
package event_test

import (
    "context"
    "fmt"
    "sync/atomic"
    "testing"

    "github.com/Tencent/WeKnora/internal/event"
)

func observeTool(bus *event.EventBus, record func(bool, int64)) {
    handler := func(ctx context.Context, e event.Event) error {
        if err := ctx.Err(); err != nil {
            return err
        }
        result, ok := e.Data.(event.AgentToolResultData)
        if !ok {
            return fmt.Errorf("unexpected tool result type %T", e.Data)
        }
        record(result.Success, result.Duration)
        return nil
    }
    bus.On(event.EventAgentToolResult,
        event.ApplyMiddleware(handler, event.WithRecovery()))
}

func TestObserveTool(t *testing.T) {
    ctx := context.Background()
    for _, bus := range []*event.EventBus{event.NewEventBus(), event.NewAsyncEventBus()} {
        var successes, elapsedMS atomic.Int64
        observeTool(bus, func(ok bool, duration int64) {
            if ok {
                successes.Add(1)
            }
            elapsedMS.Add(duration)
        })

        result := event.NewEvent(event.EventAgentToolResult, event.AgentToolResultData{
            Success: true, Duration: 35,
        }).WithSessionID("example-session").WithRequestID("example-request")
        if err := bus.EmitAndWait(ctx, result); err != nil {
            t.Fatal(err)
        }
        if successes.Load() != 1 || elapsedMS.Load() != 35 {
            t.Fatalf("successes=%d elapsed_ms=%d", successes.Load(), elapsedMS.Load())
        }

        invalid := event.NewEvent(event.EventAgentToolResult, nil)
        if err := bus.EmitAndWait(ctx, invalid); err == nil {
            t.Fatal("expected invalid payload to be rejected")
        }
    }
}
```

这里使用 `EmitAndWait`，让两种总线都在断言前完成处理，并将载荷类型错误返回给测试。异步总线的 `Emit` 不等待回调，测试中不要通过固定时长的休眠来推断完成状态。多个处理器可并发读取同一份载荷，嵌套数据也应视为只读。

## 将同一模式用于问答阶段

[查询流水线示例](example_test.go)演示了请求接收、改写、检索开始和重排开始这四个发布点。[事件定义](event.go)和[载荷结构](event_data.go)可用于扩展自己的处理阶段。表中列出了可选的发布点，实际覆盖范围要在目标业务路径上逐项核对。

| 发布阶段 | 事件 | 建议用于统计的字段 |
| --- | --- | --- |
| 请求接收与改写 | `EventQueryReceived`、`EventQueryRewrite`、`EventQueryRewritten` | 按事件类型计数，避免记录 `QueryData` 中的原文 |
| 检索 | `EventRetrievalStart`、`EventRetrievalComplete` | `RetrievalData.RetrievalType`、`ResultCount`、`Duration` |
| 重排 | `EventRerankStart`、`EventRerankComplete` | `RerankData.InputCount`、`OutputCount`、`Duration` |
| 生成 | `EventChatStart`、`EventChatComplete` | `ChatData.IsStream`、`TokenCount`、`Duration` |
| 失败 | `EventError` | 使用 `ErrorData` 的发布方可提供固定的阶段与错误码，避免直接输出原始错误 |

在业务操作开始前记录时间，结束后把 `time.Since(start).Milliseconds()` 填入完成事件的 `Duration`。`WithTiming` 单独统计订阅函数的执行耗时。若接入 Prometheus，可让统计回调更新已注册的计数器和耗时直方图，按固定阶段、成功与否等有限维度分组。日志只记录必要的事件类型、状态和耗时，会话 ID、用户问题、工具参数以及完整响应不应成为指标标签。

监控失败是否影响主流程由发布方决定。同步 `Emit` 在首个错误时停止后续分发。若监控允许降级，在统计回调内处理写入失败，避免阻塞正常问答。异步处理仍需限制工作量并自行记录失败，不能用它替代业务授权、操作确认或持久化。

## 运行已有测试

在仓库根目录执行以下命令，覆盖同步、异步与等待分发。如已加入上面的 `TestObserveTool`，可单独以 `-run '^TestObserveTool$'` 运行。执行竞态检测需启用 CGO 并使用支持 `-race` 的环境。

```bash
go test ./internal/event -run 'TestEventBus_MultipleHandlers|TestEventBus_Async|TestEventBus_EmitAndWait' -count=1
go test -race ./internal/event -run 'TestAsyncEmitIsolates|TestEmitAndWaitIsolates' -count=1
```
