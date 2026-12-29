package delivery

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type testSessionOriginalReader struct{}

func (testSessionOriginalReader) CanShowCandidates() bool          { return true }
func (testSessionOriginalReader) Revalidate(context.Context) error { return nil }
func (testSessionOriginalReader) Read(context.Context, *types.Knowledge, int, io.Writer) (types.KnowledgeOriginalRef, error) {
	return types.KnowledgeOriginalRef{}, shared.ErrDenied
}

func testSessionArtifactSink(ctx context.Context, t *testing.T) context.Context {
	t.Helper()
	return WithFileDeliverySink(
		ctx,
		func(context.Context, *shared.ReportArtifact) error { return shared.ErrDenied },
		func(context.Context) error { return nil },
	)
}

func TestSessionArtifactToolsGatedRegistration(t *testing.T) {
	noop := func(context.Context, string) (shared.SessionArtifactResult, error) {
		return shared.SessionArtifactResult{}, nil
	}

	t.Run("missing_original_turn", func(t *testing.T) {
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
		_, err := RunSessionArtifactTools(ctx)
		require.ErrorIs(t, err, shared.ErrDenied)
	})

	t.Run("missing_or_mismatched_sink", func(t *testing.T) {
		noSinkCtx := shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true})
		noSinkCtx = WithSessionArtifactsTurn(noSinkCtx, noop, true)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(noSinkCtx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(noSinkCtx))

		turnCtx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		turnCtx = WithSessionArtifactsTurn(turnCtx, noop, true)
		require.NoError(t, ValidateSessionArtifactsAccess(turnCtx))

		// Re-binding a different sink must fail closed.
		swappedCtx := testSessionArtifactSink(turnCtx, t)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(swappedCtx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(swappedCtx))

		// Closing the bound sink must fail closed.
		ClearDeliveredTextFiles(turnCtx)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(turnCtx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(turnCtx))
	})

	t.Run("missing_principal", func(t *testing.T) {
		ctx := testSessionArtifactSink(t.Context(), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
	})

	t.Run("can_list_false_without_knowledge_hides_both_tools", func(t *testing.T) {
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, false)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))

		// Even a manually attached turn with canList=false must not expose tools.
		carrier, ok := shared.TurnCarrierFromContext(ctx)
		require.True(t, ok)
		sink := carrier.FileDeliverySink.(*fileDeliverySink)
		manual := shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) {
			c.OriginalTurn = &originalTurn{sink: sink, access: noop, canList: false}
		})
		require.ErrorIs(t, ValidateSessionArtifactsAccess(manual), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(manual))
	})

	t.Run("can_list_true_without_principal_file_delivery_hides_both_tools", func(t *testing.T) {
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		require.Len(t, SessionArtifactTools(ctx), 2)

		// If principal capability is dropped after turn attachment, tools stay hidden.
		downgraded := shared.WithPrincipal(ctx, shared.Principal{AllowFileDelivery: false})
		require.ErrorIs(t, ValidateSessionArtifactsAccess(downgraded), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(downgraded))
	})

	t.Run("can_list_true_exposes_list_and_deliver", func(t *testing.T) {
		calls := 0
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, selection string) (shared.SessionArtifactResult, error) {
			calls++
			if selection == "" {
				return shared.SessionArtifactResult{Selection: "sel-1", Files: []shared.SessionArtifact{{Number: 1, Name: "a.txt", State: "saved"}}}, nil
			}
			require.Equal(t, "sel-1", selection)
			return shared.SessionArtifactResult{Accepted: true, Message: "sent"}, nil
		}, true)
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 2)
		require.Equal(t, "list_session_artifacts", tools[0].Name())
		require.Equal(t, "deliver_artifact", tools[1].Name())

		res, err := RunSessionArtifactTools(ctx)
		require.NoError(t, err)
		require.True(t, res.Accepted)
		require.Equal(t, 2, calls)
	})

	t.Run("knowledge_original_only_exposes_only_deliver_artifact", func(t *testing.T) {
		calls := 0
		ctx := shared.WithPrincipal(t.Context(), shared.Principal{AllowOriginalDelivery: true, AllowFileDelivery: false})
		ctx = types.WithIMOriginals(ctx, "policy")
		ctx = types.WithKnowledgeOriginals(ctx, testSessionOriginalReader{})
		ctx = testSessionArtifactSink(ctx, t)
		ctx = WithSessionArtifacts(ctx, func(_ context.Context, selection string) (shared.SessionArtifactResult, error) {
			calls++
			require.Equal(t, "original://doc-1", selection)
			return shared.SessionArtifactResult{Accepted: true, Message: "delivered"}, nil
		})
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 1)
		require.Equal(t, "deliver_artifact", tools[0].Name())

		// Empty selection (list) is still denied on original-only turns.
		_, err := accessSessionArtifacts(ctx, "")
		require.ErrorIs(t, err, shared.ErrDenied)
		require.Zero(t, calls)

		out, err := tools[0].Execute(ctx, json.RawMessage(`{"selection":"original://doc-1"}`))
		require.NoError(t, err)
		require.True(t, out.Success)
		require.Equal(t, 1, calls)
	})

	t.Run("allow_file_delivery_with_can_list_false_and_knowledge_exposes_only_deliver_artifact", func(t *testing.T) {
		ctx := shared.WithPrincipal(t.Context(), shared.Principal{AllowOriginalDelivery: true, AllowFileDelivery: true})
		ctx = types.WithIMOriginals(ctx, "policy")
		ctx = types.WithKnowledgeOriginals(ctx, testSessionOriginalReader{})
		ctx = testSessionArtifactSink(ctx, t)
		ctx = WithSessionArtifactsTurn(ctx, noop, false)
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 1)
		require.Equal(t, "deliver_artifact", tools[0].Name())

		// Non-original selection is denied when canList is false.
		_, err := accessSessionArtifacts(ctx, "sel-1")
		require.ErrorIs(t, err, shared.ErrDenied)
	})

	t.Run("cancelled_context_fails_closed", func(t *testing.T) {
		base, cancel := context.WithCancel(t.Context())
		ctx := testSessionArtifactSink(shared.WithPrincipal(base, shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		cancel()
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
	})
}

func TestTurnCarrierCopyOnWriteIsolation(t *testing.T) {
	noop := func(context.Context, string) (shared.SessionArtifactResult, error) {
		return shared.SessionArtifactResult{}, nil
	}
	basePrincipal := shared.Principal{
		TenantID:          1,
		ChannelID:         "ch-1",
		UserID:            "user-1",
		AllowFileDelivery: true,
		Console:           true,
	}
	parent := shared.WithPrincipal(t.Context(), basePrincipal)
	parent = shared.WithRetrievalTrace(parent)
	parent = testSessionArtifactSink(parent, t)
	parent = WithSessionArtifactsTurn(parent, noop, true)
	parent = shared.WithReportAuthority(parent, basePrincipal)

	childPrincipal := basePrincipal
	childPrincipal.UserID = "user-2"
	child := shared.WithPrincipal(parent, childPrincipal)
	child = shared.WithRetrievalTrace(child)
	child = shared.WithReportAuthority(child, childPrincipal)
	child = testSessionArtifactSink(child, t)

	gotParent, ok := shared.PrincipalFromContext(parent)
	require.True(t, ok)
	require.Equal(t, "user-1", gotParent.UserID)

	gotChild, ok := shared.PrincipalFromContext(child)
	require.True(t, ok)
	require.Equal(t, "user-2", gotChild.UserID)

	// Parent trace remains independent from child trace.
	parentTrace, ok := shared.RetrievalTraceFromContext(parent)
	require.True(t, ok)
	childTrace, ok := shared.RetrievalTraceFromContext(child)
	require.True(t, ok)
	require.NotSame(t, parentTrace, childTrace)

	// Parent report authority and session artifacts remain valid even after child overrides.
	require.NoError(t, shared.ValidateReportAuthority(parent))
	require.NoError(t, ValidateSessionArtifactsAccess(parent))
	// Child replaced the sink without re-attaching originalTurn, so it fails closed.
	require.ErrorIs(t, ValidateSessionArtifactsAccess(child), shared.ErrDenied)
}

func TestWorkspaceDeliveryWithoutEarlierArtifacts(t *testing.T) {
	p := shared.Principal{MessageText: "发给我 notes.md", TenantID: 1, UserID: "user", ChannelID: "channel", AllowFileDelivery: true}
	p.Validate = func(context.Context) (shared.Principal, error) { return p, nil }
	g := types.IMSandboxGrant{TenantID: 1, SessionID: "session", ConfigID: "config", AllowFileDelivery: true, AllowProject: true, Revalidate: func(context.Context) error { return nil }, TurnBarrier: types.NewIMSandboxTurnBarrier()}
	require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
	ctx := testSessionArtifactSink(types.WithIMSandboxGrant(shared.WithPrincipal(t.Context(), p), g), t)
	calls := 0
	ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, token string) (shared.SessionArtifactResult, error) {
		calls++
		require.JSONEq(t, "{\"workspace_path\":\"notes.md\"}", token)
		return shared.SessionArtifactResult{Accepted: true}, nil
	}, false)
	tools := SessionArtifactTools(ctx)
	require.Len(t, tools, 1)
	require.Equal(t, "deliver_artifact", tools[0].Name())
	out, err := tools[0].Execute(ctx, json.RawMessage("{\"workspace_path\":\"notes.md\"}"))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	p.AllowFileDelivery = false
	out, err = tools[0].Execute(ctx, json.RawMessage("{\"workspace_path\":\"notes.md\"}"))
	require.NoError(t, err)
	require.False(t, out.Success)
	require.Equal(t, 1, calls)
}

func TestWorkspaceDeliveryIntentAndSchema(t *testing.T) {
	for _, tc := range []struct {
		text, file   string
		direct, want bool
	}{
		{"请确认 notes.md 是否已发送？", "notes.md", false, false},
		{"我昨天发送了 notes.md，请总结内容", "notes.md", false, false},
		{"昨天发送过 notes.md，帮我看看", "notes.md", true, false},
		{"已导出 notes.md", "notes.md", true, false},
		{"notes.md 有没有发送？", "notes.md", false, false},
		{"notes.md 发送了吗？", "notes.md", true, false},
		{"查一下 notes.md 是否发给我了", "notes.md", true, false},
		{"确认 notes.md 发给我了没", "notes.md", false, false},
		{"请发 notes.md", "notes.md", false, true},
		{"麻烦发 notes.md", "notes.md", false, true},
		{"我昨天发送了 a.md，请发 notes.md", "a.md", false, false},
		{"我昨天发送了 a.md，请发 notes.md", "notes.md", false, true},
		{"把 notes.md 的上一版，发给我", "notes.md", false, false},
		{"把 notes.md 的上一版发给我", "notes.md", false, false},
		{"发送 report.pdf", "notes.md", false, false},
		{"发送 report.pdf", "notes.md", true, false},
		{"发我 PDF 文件", "notes.md", false, false},
		{"查看一下 notes.md 内容", "notes.md", false, false},
		{"我发给你的 notes.md 里写了什么？", "notes.md", false, false},
		{"请总结昨天发送的 notes.md", "notes.md", false, false},
		{"查看上次导出的 report.pdf", "report.pdf", false, false},
		{"看看群里已投递过的 notes.md", "notes.md", true, false},
		{"请总结 a.md，发送 b.md", "a.md", false, false},
		{"请总结 a.md，发送 b.md", "b.md", false, true},
		{"请总结 a.md，然后把 b.md 发我", "a.md", true, false},
		{"请总结 a.md然后发送 b.md", "a.md", false, false},
		{"请读 a.md 再把 b.md 发给我", "b.md", false, true},
		{"请总结 a.md 并发送 b.md", "a.md", false, false},
		{"请总结 a.md 和 b.md，发我", "a.md", false, false},
		{"请总结 a.md和b.md，发我", "b.md", false, false},
		{"请总结 a.md 然后 b.md 发我", "a.md", false, false},
		{"请总结 a.md 然后 b.md 发我", "b.md", false, true},
		{"请总结 a.md，发送b.md", "b.md", false, true},
		{"请总结 a.md，发送 b.md 和 c.md", "a.md", false, false},
		{"请总结 a.md，发送 b.md 和 c.md", "c.md", false, true},
		{"请总结 a.md 和 a.md，发我", "a.md", false, true},
		{"对比 one/a.md 与 two/a.md，发我", "one/a.md", false, false},
		{"请总结 a.md 后发送 b.md", "a.md", false, false},
		{"查看 a.md，并发送 b.md 的最新版", "b.md", true, true},
		{"对比 a.md 和 b.md，然后把文件发我", "b.md", true, false},
		{"请总结 a.md，然后把它发我", "a.md", false, true},
		{"请总结 a.md，然后把文件发给我", "a.md", false, true},
		{"请总结 a.md，发我", "other.md", false, false},
		{"请总结 a.md，发我", "a.md", false, true},
		{"发送 旧版.md", "旧版.md", false, true},
		{"发送 a.md 的上一版和 b.md 的最新版", "a.md", false, false},
		{"发送 a.md 的上一版和 b.md 的最新版", "b.md", false, true},
		{"我刚才发给你的 notes.md 有什么内容？", "notes.md", true, false},
		{"之前发给你的 notes.md 是什么内容", "notes.md", false, false},
		{"我上次发给你 notes.md，请总结", "notes.md", false, false},
		{"notes.md 怎么发？", "notes.md", false, false},
		{"notes.md 怎么发送？", "notes.md", false, false},
		{"可以发送 notes.md 吗", "notes.md", false, false},
		{"能不能发给我 notes.md？", "notes.md", false, false},
		{"如何导出 notes.md？", "notes.md", true, false},
		{"上次发给我的 notes.md 里写了什么", "notes.md", true, false},
		{"我发给你的 notes.md，请再发给我", "notes.md", false, true},
		{"把 notes.md 发我", "notes.md", false, true},
		{"导出 report.pdf", "report.pdf", false, true},
		{"读取 notes.md", "notes.md", true, false},
		{"给我看看 notes.md", "notes.md", false, false},
		{"读取 send.md", "send.md", true, false},
		{"总结一下", "notes.md", false, false},
		{"先保存 notes.md，不要发我", "notes.md", false, false},
		{"发给我 notes.md", "notes.md", false, true},
		{"发给我 dir/notes.md", "/workspace/project/dir/notes.md", false, true},
		{"给我md", "notes.md", false, true},
		{"发给我", "notes.md", false, true},
		{"导出成文件", "notes.md", false, true},
		{"把上一个版本发我", "notes.md", false, false},
		{"请保存 notes.md", "notes.md", false, false},
		{"保存 notes.md", "notes.md", true, false},
		{"把修改保存到 notes.md", "notes.md", false, false},
		{"总结 notes.md 的内容给我", "notes.md", false, false},
		{"把 notes.md 的内容告诉我", "notes.md", true, false},
		{"查看 notes.md", "notes.md", false, false},
		{"生成 notes.md", "notes.md", false, false},
		{"生成并发送 report.pdf", "report.pdf", false, true},
		{"给我 pdf 文件", "report.pdf", false, true},
		{"给我 notes.md 的摘要", "notes.md", true, false},
		{"请把 notes.md 作为附件", "notes.md", false, true},
		{"把 notes.md 发过来", "notes.md", false, true},
		{"send notes.md", "notes.md", false, true},
		{"保存 send.md", "send.md", false, false},
		{"请保存 发送记录.md", "发送记录.md", false, false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			p := shared.Principal{TenantID: 1, UserID: "user", ChannelID: "channel", MessageText: tc.text, IsDirect: tc.direct, AllowFileDelivery: true}
			p.Validate = func(context.Context) (shared.Principal, error) { return p, nil }
			g := types.IMSandboxGrant{TenantID: 1, SessionID: "session", ConfigID: "config", AllowFileDelivery: true, AllowProject: true, Revalidate: func(context.Context) error { return nil }, TurnBarrier: types.NewIMSandboxTurnBarrier()}
			require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
			ctx := testSessionArtifactSink(types.WithIMSandboxGrant(shared.WithPrincipal(t.Context(), p), g), t)
			calls := 0
			ctx = WithSessionArtifactsTurn(ctx, func(context.Context, string) (shared.SessionArtifactResult, error) {
				calls++
				return shared.SessionArtifactResult{Accepted: true}, nil
			}, false)
			tool := SessionArtifactTools(ctx)[0]
			var schema map[string]any
			require.NoError(t, json.Unmarshal(tool.Parameters(), &schema))
			for _, key := range []string{"oneOf", "anyOf", "not", "required"} {
				require.NotContains(t, schema, key)
			}
			for _, raw := range []string{`{}`, `{"selection":"token","workspace_path":"notes.md"}`, `{"workspace_revision":"v1"}`, `{"selection":"token","workspace_revision":"v1"}`} {
				out, err := tool.Execute(ctx, json.RawMessage(raw))
				require.NoError(t, err)
				require.False(t, out.Success)
			}
			require.Zero(t, calls)
			args, err := json.Marshal(map[string]string{"workspace_path": tc.file})
			require.NoError(t, err)
			out, err := tool.Execute(ctx, args)
			require.NoError(t, err)
			require.Equal(t, tc.want, out.Success, out.Error)
			require.Equal(t, tc.want, calls == 1)
			if tc.text == "把上一个版本发我" || tc.text == "把 notes.md 的上一版，发给我" {
				require.Contains(t, out.Error, "include_versions=true")
				require.Contains(t, out.Error, "workspace_revision")
				out, err = tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"revision-1"}`))
				require.NoError(t, err)
				require.True(t, out.Success, out.Error)
				require.Equal(t, 1, calls)
			}
			if tc.text == "发送 report.pdf" {
				require.Contains(t, out.Error, "filename and format")
			}
		})
	}
}

func TestWorkspaceSendHistoricalIntent(t *testing.T) {
	for _, phrase := range []string{"上一个版本", "上一版", "上个版本", "旧版本", "旧版", "历史版本", "之前保存的版本", "原先的版本", "第一版", "初版", "previous version", "earlier version", "older version"} {
		p := shared.Principal{MessageText: "请把 " + phrase + " 发我"}
		_, err := checkWorkspaceSend(p, "notes.md", "")
		require.ErrorContains(t, err, "workspace_revision", phrase)
		version, err := checkWorkspaceSend(p, "notes.md", "v1")
		require.NoError(t, err, phrase)
		require.True(t, version.earlier, phrase)
	}
	for _, text := range []string{"发一份", "请投递", "传给我", "发出来", "导给我", "发成文件", "deliver it", "attach it", "给我 pdf 文件"} {
		_, err := checkWorkspaceSend(shared.Principal{MessageText: text}, "report.pdf", "")
		require.NoError(t, err, text)
	}
}

func TestWorkspaceDeliveryScopesEarlierFlagToSelectedFile(t *testing.T) {
	for _, tc := range []struct {
		text, file string
		earlier    bool
	}{
		{"把 notes.md 的上一版，发给我", "notes.md", true},
		{"请看 notes.md 的上一版，再把它发我", "notes.md", true},
		{"把 notes.md 的最新版，发给我", "notes.md", false},
		{"发送 最新版.md", "最新版.md", false},
		{"把 notes.md 的当前版本发给我", "notes.md", false},
		{"发送 旧版.md", "旧版.md", false},
		{"发送 旧版.md 的上一版", "旧版.md", true},
		{"发送 旧版", "旧版.md", false},
		{"发送 旧版.md 的最新版和 b.md 的旧版", "旧版.md", false},
		{"发送 a.md的上一版和b.md的最新版", "b.md", false},
		{"发送 a.md的上一版和b.md的最新版", "a.md", true},
		{"发送 a.md 的上一版：b.md 的最新版", "b.md", false},
		{"发送 a.md 的上一版和 b.md 的最新版", "a.md", true},
		{"发送 a.md 的上一版和 b.md 的最新版", "b.md", false},
		{"发送 a.md 的最新版以及 b.md 的旧版", "b.md", true},
		{"发送 a.md 的最新版与 b.md 的旧版", "a.md", false},
		{"发送 a.md 的上一版、b.md 的最新版", "b.md", false},
		{"发送 a.md 的上一版，b.md 的最新版", "b.md", false},
		{"send previous version of a.md and latest version of b.md", "b.md", false},
		{"请总结 a.md 的上一版，然后发送 b.md", "/workspace/project/b.md", false},
		{"发送 a.md 的上一版，并发送 b.md", "b.md", false},
		{"把上一版发我", "a.md", true},
	} {
		t.Run(tc.text+"/"+tc.file, func(t *testing.T) {
			p := shared.Principal{TenantID: 1, UserID: "user", ChannelID: "channel", MessageText: tc.text, AllowFileDelivery: true}
			p.Validate = func(context.Context) (shared.Principal, error) { return p, nil }
			g := types.IMSandboxGrant{TenantID: 1, SessionID: "session", ConfigID: "config", AllowFileDelivery: true, AllowProject: true, Revalidate: func(context.Context) error { return nil }, TurnBarrier: types.NewIMSandboxTurnBarrier()}
			require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
			ctx := testSessionArtifactSink(types.WithIMSandboxGrant(shared.WithPrincipal(t.Context(), p), g), t)
			var got map[string]string
			ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, raw string) (shared.SessionArtifactResult, error) {
				require.NoError(t, json.Unmarshal([]byte(raw), &got))
				return shared.SessionArtifactResult{Accepted: true}, nil
			}, false)
			fields := map[string]string{"workspace_path": tc.file}
			if tc.earlier {
				fields["workspace_revision"] = "v1"
			}
			args, err := json.Marshal(fields)
			require.NoError(t, err)
			result, err := SessionArtifactTools(ctx)[0].Execute(ctx, args)
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.Equal(t, tc.earlier, got["require_earlier"] == "true")
			if tc.earlier || tc.file == "最新版.md" {
				require.Empty(t, got["require_latest"])
			}
		})
	}
}

func TestWorkspaceLatestIntent(t *testing.T) {
	for _, tc := range []struct {
		text, file string
		want       bool
	}{
		{"把 notes.md 的最新版，发给我", "notes.md", true},
		{"把 notes.md 的最新一版发给我", "notes.md", true},
		{"把 notes.md 的当前版本发给我", "notes.md", true},
		{"发送 a.md 的上一版和 b.md 的最新版", "a.md", false},
		{"发送 a.md 的上一版和 b.md 的最新版", "b.md", true},
		{"发送 最新版.md", "最新版.md", false},
		{"请看 a.md 的现行版本，再把它发我", "a.md", true},
		{"send the latest version of a.md", "a.md", true},
		{"send the current version of a.md", "a.md", true},
	} {
		v, err := checkWorkspaceSend(shared.Principal{MessageText: tc.text}, tc.file, "v1")
		require.NoError(t, err, tc.text)
		require.Equal(t, tc.want, v.latest, tc.text)
	}
}
