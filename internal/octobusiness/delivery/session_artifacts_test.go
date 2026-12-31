package delivery

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/sandbox"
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

func TestWorkspaceDeliveryContract(t *testing.T) {
	for _, tc := range []struct {
		label, text, file, revision string
		direct, legacy              bool
		refusal                     string
	}{
		{"no persistence", "只在沙箱保存 notes.md", "notes.md", "", true, false, "prohibited saving"},
		{"no send", "不要发送 notes.md", "notes.md", "", false, false, "prohibited file delivery"},
		{"save only", "保存 notes.md，先不要发我", "notes.md", "", true, false, "saving files without sending"},
		{"group wrong name", "发送 report.pdf", "notes.md", "", false, false, "filename and format"},
		{"report with charts", "帮我写一份带图表和表格的数据分析报告发给我", "report.docx", "", false, false, ""},
		{"interactive diagram", "帮我画一个系统架构流程图发我", "diagram.html", "", false, false, ""},
		{"code bundle", "写一个脚本代码发我", "source.zip", "", false, false, ""},
		{"open report", "帮我生成报告、表格等文件发给我", "report.docx", "", false, false, ""},
		{"open table", "帮我生成报告、表格等文件发给我", "summary.xlsx", "", false, false, ""},
		{"open named example", "帮我生成 report.docx、表格等文件发给我", "summary.xlsx", "", false, false, ""},
		{"open save only", "保存 report.docx、表格等文件，先不要发我", "summary.xlsx", "", true, false, "saving files without sending"},
		{"offline deck", "帮我创建一份12页介绍PPT", "/workspace/deck.html", "", false, false, ""},
		{"explicit pptx", "请生成 pptx 格式的演示文稿", "/workspace/deck.html", "", false, false, "filename and format"},
		{"topic deng keeps explicit pptx", "把架构、安全、案例等内容生成 pptx 演示文稿发给我", "/workspace/deck.html", "", false, false, "filename and format"},
		{"topic deng keeps explicit pdf", "根据 Q1、Q2 等数据生成 PDF 发给我", "/workspace/notes.md", "", false, false, "filename and format"},
		{"level deng keeps explicit excel", "把风险等级表导出成 Excel 发我", "/workspace/notes.md", "", false, false, "filename and format"},
		{"wait deng keeps named pdf", "等一下把 report.pdf 发我", "/workspace/other.txt", "", false, false, "filename and format"},
		{"fetch substring keeps named pdf", "fetch report.pdf and send it", "/workspace/other.txt", "", false, false, "filename and format"},
		{"group wrong format", "发我 PDF 文件", "notes.md", "", false, false, "filename and format"},
		{"group basename", "发送 notes.md", "dir/notes.md", "", false, false, ""},
		{"group relative", "发送 dir/notes.md", "/workspace/project/dir/notes.md", "", false, false, ""},
		{"group root", "发送 /workspace/notes.md", "notes.md", "", false, false, ""},
		{"unified root", "发送 /workspace/notes.md", "/workspace/notes.md", "", false, false, ""},
		{"unified project", "发送 /workspace/notes.md", "/workspace/project/notes.md", "", false, false, ""},
		{"legacy scratch", "发送 /workspace/notes.md", "/workspace/project/notes.md", "", false, true, "filename and format"},
		{"legacy scratch relative", "发送 /workspace/notes.md", "notes.md", "", false, true, "filename and format"},
		{"legacy extensionless", "发送 /workspace/notes", "/workspace/project/notes", "", false, true, "filename and format"},
		{"legacy both", "发送 /workspace/notes.md 和 /workspace/project/notes.md", "/workspace/project/notes.md", "", false, true, ""},
		{"legacy project", "发送 /workspace/project/notes.md", "/workspace/project/notes.md", "", false, true, ""},
		{"legacy basename", "发送 notes.md", "/workspace/project/notes.md", "", false, true, ""},
		{"group alias", "发送 /workspace/project/notes.md", "/workspace/notes.md", "", false, false, ""},
		{"group version", "发送 notes.md的第二版", "notes.md", "rev-2", false, false, ""},
		{"direct followup", "按刚才确认的版本处理", "notes.md", "rev-1", true, false, ""},
		{"direct mismatched summary", "按 report.pdf 写好摘要给我", "summary.md", "", true, false, "filename and format"},
		{"direct wrong name", "只发送 report.pdf", "notes.md", "", true, false, "filename and format"},
		{"direct named", "只发送 report.pdf", "report.pdf", "", true, false, ""},
		{"direct wrong format", "发我 PDF 文件", "notes.md", "", true, false, "filename and format"},
		{"direct extensionless mismatch", "发送 /workspace/README", "notes.md", "", true, false, "filename and format"},
		{"direct extensionless", "发送 /workspace/README", "README", "", true, false, ""},
		{"group extensionless mismatch", "发送 /workspace/README", "notes.md", "", false, false, "filename and format"},
		{"group extensionless", "发送 /workspace/README", "/workspace/README", "", false, false, ""},
		{"direct relative", "发送 docs/README", "docs/README", "", true, false, ""},
		{"group relative path", "发送 docs/README", "docs/README", "", false, false, ""},
		{"direct relative mismatch", "发送 docs/README", "other.txt", "", true, false, "filename and format"},
		{"group relative mismatch", "发送 docs/README", "other.txt", "", false, false, "filename and format"},
		{"direct pronoun", "把它发给我", "notes.md", "", true, false, ""},
		{"group pronoun", "把它发给我", "notes.md", "", false, false, ""},
		{"group followup", "就那份", "notes.md", "", false, false, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			p := shared.Principal{TenantID: 1, UserID: "user", ChannelID: "channel", IsDirect: tc.direct, MessageText: tc.text, AllowFileDelivery: true}
			p.Validate = func(context.Context) (shared.Principal, error) { return p, nil }
			g := types.IMSandboxGrant{TenantID: 1, SessionID: "session", ConfigID: "config", AllowFileDelivery: true, AllowProject: true, Revalidate: func(context.Context) error { return nil }, TurnBarrier: types.NewIMSandboxTurnBarrier()}
			require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
			ctx := testSessionArtifactSink(types.WithIMSandboxGrant(shared.WithPrincipal(t.Context(), p), g), t)
			if tc.legacy {
				ctx = sandbox.WithLegacyIMProject(ctx, g.TurnBarrier)
			}
			var got map[string]string
			ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, raw string) (shared.SessionArtifactResult, error) {
				require.NoError(t, json.Unmarshal([]byte(raw), &got))
				return shared.SessionArtifactResult{Accepted: true}, nil
			}, false)
			tool := SessionArtifactTools(ctx)[0]
			fields := map[string]string{"workspace_path": tc.file}
			if tc.revision != "" {
				fields["workspace_revision"] = tc.revision
			}
			args, err := json.Marshal(fields)
			require.NoError(t, err)
			out, err := tool.Execute(ctx, args)
			require.NoError(t, err)
			if tc.refusal != "" {
				require.False(t, out.Success)
				require.Contains(t, out.Error, tc.refusal)
				require.Nil(t, got)
				return
			}
			require.True(t, out.Success, out.Error)
			require.Equal(t, fields, got, "the resolver receives only the explicit selection")
		})
	}
}

func TestWorkspaceDeliverySchemaAndGuidance(t *testing.T) {
	p := shared.Principal{TenantID: 1, UserID: "user", ChannelID: "channel", MessageText: "发送 notes.md", AllowFileDelivery: true}
	p.Validate = func(context.Context) (shared.Principal, error) { return p, nil }
	g := types.IMSandboxGrant{TenantID: 1, SessionID: "session", ConfigID: "config", AllowFileDelivery: true, AllowProject: true, Revalidate: func(context.Context) error { return nil }, TurnBarrier: types.NewIMSandboxTurnBarrier()}
	require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
	ctx := testSessionArtifactSink(types.WithIMSandboxGrant(shared.WithPrincipal(t.Context(), p), g), t)
	var forwarded []string
	ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, token string) (shared.SessionArtifactResult, error) {
		forwarded = append(forwarded, token)
		return shared.SessionArtifactResult{Accepted: true}, nil
	}, false)
	tool := SessionArtifactTools(ctx)[0]
	var schema map[string]any
	require.NoError(t, json.Unmarshal(tool.Parameters(), &schema))
	for _, key := range []string{"oneOf", "anyOf", "not", "required"} {
		require.NotContains(t, schema, key)
	}
	require.Equal(t, false, schema["additionalProperties"])
	for _, key := range []string{"workspace_path", "workspace_revision", "selection"} {
		require.Contains(t, schema["properties"], key)
	}
	for _, hint := range []string{"status", "quoted", "summarize", "save-only", "summary", "include_versions=true", "workspace_revision", "latest"} {
		require.Contains(t, tool.Description(), hint)
	}
	require.Contains(t, tool.Description(), "exact persistent /workspace/ file")
	require.Contains(t, tool.Description(), "Use a relative path or /workspace/<filename>.")
	require.NotContains(t, tool.Description(), "/workspace/project")
	legacy := SessionArtifactTools(sandbox.WithLegacyIMProject(ctx, g.TurnBarrier))[0]
	require.Equal(t, "deliver_artifact", legacy.Name())
	require.Contains(t, legacy.Description(), "exact persistent /workspace/project/ file")
	require.Contains(t, legacy.Description(), "Use /workspace/project/<filename>.")
	require.NotContains(t, legacy.Description(), "/workspace/<filename>")
	require.NotContains(t, legacy.Description(), "relative path")
	const invalidCorrection = `{"workspace_path":"notes.md","workspace_revision":""}`
	for _, raw := range []string{`{}`, `{"workspace_revision":"v1"}`, `{"selection":"token","workspace_revision":"v1"}`} {
		out, err := tool.Execute(ctx, json.RawMessage(raw))
		require.NoError(t, err)
		require.False(t, out.Success)
	}
	require.Empty(t, forwarded)
	for _, raw := range []string{invalidCorrection, `{"selection":"token","workspace_path":"notes.md"}`, `{"workspace_path":"notes.md","unknown":"yes"}`} {
		forwarded = nil
		out, err := tool.Execute(ctx, json.RawMessage(raw))
		require.NoError(t, err)
		require.False(t, out.Success)
		require.Len(t, forwarded, 1)
		require.JSONEq(t, invalidCorrection, forwarded[0])
	}
	for _, value := range []string{"123", "true", "null", "{}", "[]", `" bad "`} {
		forwarded = nil
		out, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":`+value+`}`))
		require.NoError(t, err)
		require.False(t, out.Success)
		require.Len(t, forwarded, 1)
		require.JSONEq(t, invalidCorrection, forwarded[0])
	}
}

func TestWorkspaceRelativePathTokens(t *testing.T) {
	require.True(t, hasRelativeWorkspacePath("发送（src/Makefile）"))
	require.False(t, hasRelativeWorkspacePath("3/5 日 今天3/5日 https://example.test/docs/README http://test/path"))
}
