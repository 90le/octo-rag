package octobusiness

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func allowMarkdownScope(context.Context) error { return nil }

func TestFileDeliverySaveOnly(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		save   bool
	}{
		{"创建三个测试文件，先不要发我", true},
		{"先创建几个文件先不要发给我", true},
		{"生成文件，只保存", true},
		{"请暂存一份名为 draft.txt 的纯文本，内容只写 note。不要发送文件，只确认暂存结果。", true},
		{"只暂存文件", true},
		{"不要暂存文件，也不要发送", false},
		{"创建文件，不暂存，也不发送", false},
		{"不要生成", false},
		{"文件不要生成，也不要发送", false},
		{"创建文件，不要生成", false},
		{"创建文件，只在沙箱操作", false},
		{"只在沙箱操作", false},
		{"创建文件，不要保存，先不要发我", false},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			require.True(t, ExplicitlyProhibitsFileDelivery(tc.prompt))
			require.Equal(t, tc.save, WantsFileSaveOnly(tc.prompt))
			require.False(t, WantsFileDelivery(tc.prompt))
			p := testPrincipal()
			p.AllowFileDelivery, p.MessageText = true, tc.prompt
			calls := 0
			sink := func(ctx context.Context, file *ReportArtifact) error {
				calls++
				require.NoError(t, ValidateFileDeliveryAuthority(ctx))
				require.Equal(t, "draft.txt", file.Name)
				return nil
			}
			ctx := WithFileDeliverySink(principalContext(p), sink, allowMarkdownScope)
			args := json.RawMessage(`{"name":"draft.txt","content":"draft"}`)
			tool := NewFileDeliveryTool()
			result, err := tool.Execute(ctx, args)
			require.NoError(t, err)
			require.Equal(t, tc.save, result.Success, result.Error)
			require.False(t, HasDeliveredFile(ctx))
			files, err := DeliveredTextFiles(ctx)
			require.NoError(t, err)
			require.Empty(t, files)
			if !tc.save {
				require.Zero(t, calls)
				return
			}
			require.JSONEq(t, `{"name":"draft.txt","saved":true,"delivered":false}`, result.Output)
			noSink := principalContext(p)
			p.AllowFileDelivery = false
			for _, denied := range []context.Context{noSink, WithFileDeliverySink(principalContext(p), sink, allowMarkdownScope)} {
				result, err = tool.Execute(denied, args)
				require.NoError(t, err)
				require.False(t, result.Success)
			}
			require.Equal(t, 1, calls)
		})
	}
}

func TestDeliveredTextSnapshotRequiresConfirmedLiveAuthority(t *testing.T) {
	p := testPrincipal()
	p.IsDirect, p.AllowFileDelivery = true, true
	p.MessageText = "请发送文件"
	fresh := p
	p.Validate = func(context.Context) (Principal, error) { return fresh, nil }
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		file.Name = "platform-wrapper.zip"
		return nil
	}, allowMarkdownScope)
	result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"original"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	files, err := DeliveredTextFiles(ctx)
	require.NoError(t, err)
	require.Equal(t, "report.txt", files[0].Name)
	require.Equal(t, "original", files[0].Content)
	files[0].Content = "changed"
	again, err := DeliveredTextFiles(ctx)
	require.NoError(t, err)
	require.Equal(t, "original", again[0].Content)
	otherTurn := p
	otherTurn.MessageID = "another-message"
	_, err = DeliveredTextFiles(WithPrincipal(ctx, otherTurn))
	require.Error(t, err)
	fresh.AllowFileDelivery = false
	_, err = DeliveredTextFiles(ctx)
	require.Error(t, err)
	ClearDeliveredTextFiles(ctx)
	fresh.AllowFileDelivery = true
	_, err = DeliveredTextFiles(ctx)
	require.Error(t, err)
}

func TestDeliveredTextSnapshotExcludesFailedAndRevokedSends(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		p := testPrincipal()
		p.IsDirect, p.AllowFileDelivery = true, true
		p.MessageText = "请发送文件"
		fresh := p
		p.Validate = func(context.Context) (Principal, error) { return fresh, nil }
		ctx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
			if revoke {
				fresh.AllowFileDelivery = false
				return nil
			}
			return errors.New("send failed")
		}, allowMarkdownScope)
		result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"secret"}`))
		require.NoError(t, err)
		require.False(t, result.Success)
		require.False(t, HasDeliveredFile(ctx))
		files, err := DeliveredTextFiles(ctx)
		require.NoError(t, err)
		require.Empty(t, files)
	}
}

func TestFileDeliveryRequiresRequestPermissionAndTrustedSink(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "把知识生成 md 文件精简给我"
	var calls int
	ctx := WithFileDeliverySink(principalContext(p), func(ctx context.Context, file *ReportArtifact) error {
		calls++
		require.NoError(t, ValidateFileDeliveryAuthority(ctx))
		require.Equal(t, "knowledge-summary.md", file.Name)
		require.True(
			t,
			strings.HasPrefix(file.ContentType, "text/markdown") || strings.HasPrefix(file.ContentType, "text/plain"),
		)
		require.Equal(t, "# Synthetic\n", file.Content)
		return nil
	}, allowMarkdownScope)
	tool := NewFileDeliveryTool()
	result, err := tool.Execute(ctx, json.RawMessage(`{"name":"knowledge-summary.md","content":"# Synthetic\n"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Contains(t, result.Output, `"delivered":true`)
	again, err := tool.Execute(ctx, json.RawMessage(`{"name":"knowledge-summary.md","content":"# Synthetic\n"}`))
	require.NoError(t, err)
	require.False(t, again.Success)
	require.Equal(t, 1, calls, "one user message may produce only one file attempt")

	p.MessageText = "请回答知识库问题"
	ctx = WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
		t.Fatal("file sent without an explicit request")
		return nil
	}, allowMarkdownScope)
	result, err = tool.Execute(ctx, json.RawMessage(`{"name":"knowledge-summary.md","content":"hello"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	p.AllowGeneratedFiles = false
	p.MessageText = "请发送文件"
	ctx = WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
		t.Fatal("file sent without permission")
		return nil
	}, allowMarkdownScope)
	result, err = tool.Execute(ctx, json.RawMessage(`{"name":"knowledge-summary.md","content":"hello"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
}

func TestFileDeliveryRejectsRedirectOversizeAndChangedAuthority(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "请发 Markdown 文件"
	fresh := p
	p.Validate = func(context.Context) (Principal, error) { return fresh, nil }
	var sends int
	ctx := WithFileDeliverySink(principalContext(p), func(ctx context.Context, _ *ReportArtifact) error {
		sends++
		fresh.AllowGeneratedFiles = false
		return ValidateFileDeliveryAuthority(ctx)
	}, allowMarkdownScope)
	tool := NewFileDeliveryTool()
	for _, raw := range []string{
		`{"name":"knowledge-summary.md","content":"hello","recipient":"another"}`,
		`{"name":"knowledge-summary.md","content":""}`, `{"name":"knowledge-summary.md","content":"x"}{}`,
	} {
		result, err := tool.Execute(ctx, json.RawMessage(raw))
		require.NoError(t, err)
		require.False(t, result.Success)
	}
	large, err := json.Marshal(
		map[string]string{"name": "knowledge-summary.md", "content": strings.Repeat("x", (1<<20)+1)},
	)
	require.NoError(t, err)
	result, err := tool.Execute(ctx, large)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Zero(t, sends)
	result, err = tool.Execute(ctx, json.RawMessage(`{"name":"knowledge-summary.md","content":"hello"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, ErrDenied.Error(), result.Error)
	require.Equal(t, 1, sends)
}

func TestFileDeliveryDoesNotRetryAmbiguousOrConcurrentDelivery(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "导出文件"
	var calls atomic.Int32
	ctx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
		calls.Add(1)
		return errors.New("delivery outcome unknown")
	}, allowMarkdownScope)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := NewFileDeliveryTool().Execute(ctx, json.
				RawMessage(`{"name":"knowledge-summary.md","content":"hello"}`))
			if err != nil || result.Success {
				t.Error("ambiguous delivery was claimed successful")
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, calls.Load())
}

func TestFileDeliveryRejectsExplicitNegativeRequests(t *testing.T) {
	for _, text := range []string{
		"不要发送文件", "不要把文件发出来", "不用发附件", "do not send a file", "don't export markdown", "这个文件内容是什么？",
		"生成文件，不要发送", "生成文件，先不要发", "只在沙箱生成文件，不要发到群里", "生成文件，不要分享", "生成文件，不要给任何人", "create a file, do not send it",
	} {
		if explicitlyRequestsFile(text) {
			t.Fatalf("negative request permitted file delivery: %q", text)
		}
	}
	for _, text := range []string{
		"把知识生成 md 文件精简给我", "请导出 Markdown 文件", "please export a file",
		"生成一份 PDF 给我", "请把内容做成 .zip 发送", "制作图片并发给我",
		"请分别发送 report.txt 和 data.csv",
		"请生成一份原生可编辑的 PowerPoint (.pptx) 演示文稿，不要死板灰白表格，不要直接贴模糊旧图，禁止编造精确数字，不要用传统模板，导出最终 .pptx 文件",
	} {
		if !explicitlyRequestsFile(text) {
			t.Fatalf("explicit file request denied: %q", text)
		}
	}
}

func TestExplicitDoNotSendStopsTheLegacyTool(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "生成 Markdown 文件，不要发送"
	ctx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
		t.Fatal("a negative request reached the sender")
		return nil
	}, allowMarkdownScope)
	result, err := NewLegacyMarkdownFileTool().Execute(ctx, json.RawMessage(`{"content":"draft"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
}

func TestSaveOnlyPreservesMarkdownGrantLimits(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "生成 Markdown 文件，先不要发我"
	calls := 0
	ctx := WithFileDeliverySink(principalContext(p), func(ctx context.Context, file *ReportArtifact) error {
		calls++
		require.NoError(t, ValidateFileDeliveryAuthority(ctx))
		require.Equal(t, "knowledge-summary.md", file.Name)
		return nil
	}, allowMarkdownScope)
	for i, input := range []string{
		`{"name":"other.txt","content":"text"}`,
		`{"name":"draft.md","content":"draft"}`,
		`{"name":"another.md","content":"another"}`,
	} {
		result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(input))
		require.NoError(t, err)
		require.Equal(t, i == 1, result.Success)
	}
	require.Equal(t, 1, calls)
	require.False(t, HasDeliveredFile(ctx))
}

func TestFileDeliveryRechecksCompleteScope(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "请发文件"
	allowed := true
	ctx := WithFileDeliverySink(principalContext(p), func(ctx context.Context, _ *ReportArtifact) error {
		allowed = false // Simulate a management or web permission change during upload.
		return ValidateFileDeliveryAuthority(ctx)
	}, func(context.Context) error {
		if !allowed {
			return ErrDenied
		}
		return nil
	})
	result, err := NewFileDeliveryTool().Execute(ctx, json.
		RawMessage(`{"name":"knowledge-summary.md","content":"data"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, ErrDenied.Error(), result.Error)
}

func TestFileDeliverySupportsTextFormatsAndRejectsPathsAndBinaryLabels(t *testing.T) {
	p := testPrincipal()
	p.AllowFileDelivery = true
	p.IsDirect = true
	p.MessageText = "请发送文件"
	var names []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		names = append(names, file.Name)
		return nil
	}, allowMarkdownScope)
	tool := NewFileDeliveryTool()
	for _, raw := range []string{
		`{"name":"notes.md","content":"# notes"}`,
		`{"name":"data.csv","content":"a,b\\n1,2"}`,
		`{"name":"data.json","content":"{}"}`,
	} {
		result, err := tool.Execute(ctx, json.RawMessage(raw))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
	}
	for _, raw := range []string{
		`{"name":"../private.txt","content":"x"}`,
		`{"name":"C:\\\\private.txt","content":"x"}`,
		`{"name":"fake.pdf","content":"not a pdf"}`,
	} {
		result, err := tool.Execute(ctx, json.RawMessage(raw))
		require.NoError(t, err)
		require.False(t, result.Success)
	}
	require.Equal(t, []string{"notes.md", "data.csv", "data.json"}, names)
}

func TestLegacyMarkdownGrantDoesNotEnableOtherFormats(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "请发文件"
	var names []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		names = append(names, file.Name)
		return nil
	}, allowMarkdownScope)
	tool := NewFileDeliveryTool()
	denied, err := tool.Execute(ctx, json.RawMessage(`{"name":"data.csv","content":"a,b"}`))
	require.NoError(t, err)
	require.False(t, denied.Success)
	allowed, err := tool.Execute(ctx, json.RawMessage(`{"name":"notes.md","content":"# notes"}`))
	require.NoError(t, err)
	require.True(t, allowed.Success)
	require.Equal(t, []string{"knowledge-summary.md"}, names)
}

func TestFileDeliveryLegacyOnlyKeepsOneFixedMarkdownAttempt(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "请发送 Markdown 文件"
	var sent []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		sent = append(sent, file.Name)
		return nil
	}, allowMarkdownScope)
	first, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"first.md","content":"one"}`))
	require.NoError(t, err)
	require.True(t, first.Success, first.Error)
	second, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"second.md","content":"two"}`))
	require.NoError(t, err)
	require.False(t, second.Success)
	require.Equal(t, []string{"knowledge-summary.md"}, sent)
}

func TestLegacyAliasStillUsesItsOwnGrantWhenGeneralIsEnabled(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles, p.AllowFileDelivery = true, true
	p.MessageText = "请发送 Markdown 文件"
	fresh := p
	p.Validate = func(context.Context) (Principal, error) { return fresh, nil }
	var calls int
	ctx := WithFileDeliverySink(principalContext(p), func(ctx context.Context, file *ReportArtifact) error {
		calls++
		require.Equal(t, "knowledge-summary.md", file.Name)
		fresh.AllowGeneratedFiles = false
		return ValidateFileDeliveryAuthority(ctx)
	}, allowMarkdownScope)
	result, err := NewLegacyMarkdownFileTool().Execute(ctx, json.RawMessage(`{"content":"hello"}`))
	require.NoError(t, err)
	require.False(t, result.Success, "revoking the legacy grant must stop its own call")
	require.Equal(t, 1, calls)
}

func TestGroupTextDeliveryNeedsAConcreteUserSelection(t *testing.T) {
	p := testPrincipal()
	p.AllowFileDelivery = true
	p.MessageText = "请发送 report.txt"
	var sent []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		sent = append(sent, file.Name)
		return nil
	}, allowMarkdownScope)
	other, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"private.txt","content":"secret"}`))
	require.NoError(t, err)
	require.False(t, other.Success)
	allowed, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"report"}`))
	require.NoError(t, err)
	require.True(t, allowed.Success, allowed.Error)
	require.Equal(t, []string{"report.txt"}, sent)
}

func TestGeneralGroupCallCannotUseLegacyFallbackToChangeTheSelectedName(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles, p.AllowFileDelivery = true, true
	p.MessageText = "请发送 report.md"
	var sent []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		sent = append(sent, file.Name)
		return nil
	}, allowMarkdownScope)
	wrong, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"private.md","content":"private"}`))
	require.NoError(t, err)
	require.False(t, wrong.Success)
	correct, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.md","content":"report"}`))
	require.NoError(t, err)
	require.True(t, correct.Success, correct.Error)
	require.Equal(t, []string{"report.md"}, sent)
}

func TestSameNameVersionsNeedRequestAndDoNotRepeatUnknown(t *testing.T) {
	p := testPrincipal()
	p.IsDirect, p.AllowFileDelivery = true, true
	p.MessageText = "请发送 report.txt 的两个版本"
	var sent []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		sent = append(sent, file.Content)
		return nil
	}, allowMarkdownScope)
	tool := NewFileDeliveryTool()
	for _, content := range []string{"version one", "version two"} {
		args, err := json.Marshal(map[string]string{"name": "report.txt", "content": content})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
	}
	duplicate, err := tool.Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"version one"}`))
	require.NoError(t, err)
	require.False(t, duplicate.Success)
	require.Equal(t, []string{"version one", "version two"}, sent)

	var attempts int
	unknownCtx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
		attempts++
		return errors.New("outcome unknown")
	}, allowMarkdownScope)
	_, _ = tool.Execute(unknownCtx, json.RawMessage(`{"name":"report.txt","content":"version one"}`))
	_, _ = tool.Execute(unknownCtx, json.RawMessage(`{"name":"report.txt","content":"version two"}`))
	require.Equal(t, 1, attempts, "an unknown outcome must not trigger another version automatically")
}

func TestMentionsArtifactNameRejectsSubstringMatches(t *testing.T) {
	for _, tc := range []struct {
		text, name string
		want       bool
	}{
		{"请发送 report.pdf 和 data.csv", "report.pdf", true},
		{"请发送报告.pdf给我", "报告.pdf", true},
		{"请发送 a/report.pdf 和 b/report.pdf", "a/report.pdf", true},
		{"请发送 private-report.pdf", "report.pdf", false},
		{"请发送私密报告.pdf", "报告.pdf", false},
		{"请发送 report.pdf.bak", "report.pdf", false},
		{"请发送 REPORT.pdf", "report.pdf", false},
	} {
		t.Run(
			tc.text+"/"+tc.name,
			func(t *testing.T) { require.Equal(t, tc.want, MentionsArtifactName(tc.text, tc.name)) },
		)
	}
}

func TestLegacyMarkdownCallUsesUnifiedDelivery(t *testing.T) {
	p := testPrincipal()
	p.AllowGeneratedFiles = true
	p.MessageText = "请发 Markdown 文件"
	var file *ReportArtifact
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, sent *ReportArtifact) error {
		file = sent
		return nil
	}, allowMarkdownScope)
	result, err := NewLegacyMarkdownFileTool().Execute(ctx, json.RawMessage(`{"content":"# legacy"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, "knowledge-summary.md", file.Name)
	require.Equal(t, "# legacy", file.Content)
}

func TestGroupNaturalTextFileRequest(t *testing.T) {
	p := testPrincipal()
	p.AllowFileDelivery = true
	p.MessageText = "请生成一份文件并发给我"
	var sent []string
	ctx := WithFileDeliverySink(
		principalContext(p),
		func(_ context.Context, f *ReportArtifact) error { sent = append(sent, f.Name); return nil },
		allowMarkdownScope,
	)
	result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"result"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.True(t, HasDeliveredFile(ctx))
	// Multi-file group text delivery is now supported up to 5 distinct files.
	second, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"other.txt","content":"other"}`))
	require.NoError(t, err)
	require.True(t, second.Success, second.Error)
	// Same filename without multi-version request is still blocked.
	dup, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"v2"}`))
	require.NoError(t, err)
	require.False(t, dup.Success)
	require.Equal(t, []string{"report.txt", "other.txt"}, sent)
}

func TestMatchesRequestedArtifactTypeSupportsHTMLAndMultiFormat(t *testing.T) {
	prompt := "@秒针业问 介绍本群子区，并生成html和pptx介绍给我"
	require.True(t, WantsFileDelivery(prompt))
	require.True(t, WantsExplicitFileSend(prompt))
	require.True(t, MatchesRequestedArtifactType(prompt, "bot对话测试专区-群与子区说明.html"))
	require.True(t, MatchesRequestedArtifactType(prompt, "bot对话测试专区-群与子区说明.pptx"))
	require.False(t, MatchesRequestedArtifactType("请生成 PDF 文件并发送给我", "private.csv"))
	require.True(t, MatchesRequestedArtifactType("帮我做一个网页介绍", "intro.html"))
	require.True(t, MatchesRequestedArtifactType("导出 drawio 流程图", "flow.drawio"))
}

type deferredTeamFile struct{}

func (deferredTeamFile) Error() string           { return "pending" }
func (deferredTeamFile) DeliveryOutcome() string { return "deferred" }

func TestFileDeliveryDeferredIsNotConfirmed(t *testing.T) {
	p := testPrincipal()
	p.AllowFileDelivery, p.IsDirect, p.MessageText = true, true, "请发送文件"
	ctx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error { return deferredTeamFile{} }, allowMarkdownScope)
	result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"draft"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.JSONEq(t, `{"saved":true,"delivered":false,"name":"report.txt","pending_team_delivery":true}`, result.Output)
	require.False(t, HasDeliveredFile(ctx))
	files, err := DeliveredTextFiles(ctx)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestFileDeliverySaveOnlyDeferredStaysPendingProjectCommit(t *testing.T) {
	p := testPrincipal()
	p.AllowFileDelivery, p.IsDirect, p.MessageText = true, true, "保存文件，不要发送"
	ctx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
		return deferredTeamFile{}
	}, allowMarkdownScope)
	result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"draft"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.JSONEq(t, `{"saved":false,"delivered":false,"pending_project_commit":true,"name":"report.txt"}`, result.Output)
	require.False(t, HasDeliveredFile(ctx))
}

func TestGoldenGQ08ConciseFileDeliveryAndDeliverableRequests(t *testing.T) {
	for _, tc := range []struct {
		name     string
		prompt   string
		fileName string
		content  string
		wantText bool
	}{
		{name: "concise_md_no_space", prompt: "给我md", fileName: "summary.md", content: "# Summary\n", wantText: true},
		{name: "concise_md_with_space", prompt: "给我 md", fileName: "summary.md", content: "# Summary\n", wantText: true},
		{name: "concise_txt_with_space", prompt: "给我 txt", fileName: "notes.txt", content: "notes", wantText: true},
		{name: "concise_xlsx_binary", prompt: "给我xlsx", fileName: "report.xlsx", content: "a,b\n1,2", wantText: false},
		{name: "deliverable_result_send_me", prompt: "把结果发给我", fileName: "result.md", content: "# Result\n", wantText: true},
		{name: "deliverable_summary_send_me_short", prompt: "把整理结果发我", fileName: "summary.md", content: "# Summary\n", wantText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.False(t, ExplicitlyProhibitsFileDelivery(tc.prompt))
			require.True(t, WantsFileDelivery(tc.prompt))
			require.True(t, WantsExplicitFileSend(tc.prompt))
			require.True(t, MatchesRequestedArtifactType(tc.prompt, tc.fileName))

			p := testPrincipal()
			p.AllowFileDelivery = true
			p.IsDirect = false
			p.MessageText = tc.prompt
			var sent []string
			ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
				sent = append(sent, file.Name)
				return nil
			}, allowMarkdownScope)
			args, err := json.Marshal(map[string]string{"name": tc.fileName, "content": tc.content})
			require.NoError(t, err)
			result, err := NewFileDeliveryTool().Execute(ctx, args)
			require.NoError(t, err)
			require.NotContains(t, result.Error, "The user must explicitly request a file or attachment.")
			if tc.wantText {
				require.True(t, result.Success, result.Error)
				require.True(t, HasDeliveredFile(ctx))
				require.Equal(t, []string{tc.fileName}, sent)
			} else {
				require.False(t, result.Success)
				require.Contains(t, result.Error, "generate binary files in the sandbox")
				require.Empty(t, sent)
			}
		})
	}

	require.False(t, MatchesRequestedArtifactType("给我md", "summary.txt"))
	require.False(t, MatchesRequestedArtifactType("给我 txt", "summary.md"))
	require.True(t, MatchesRequestedArtifactType("给我纯文本", "summary.md"))
	require.True(t, MatchesRequestedArtifactType("请把cmd参数发给我", "summary.txt"))
	require.True(t, MatchesRequestedArtifactType("请把context内容发给我", "summary.md"))

	for _, prompt := range []string{
		"把报错信息发给我",
		"把这个问题的原因发我",
		"给我介绍一下产品",
		"这个文件内容是什么？",
		"请回答知识库问题",
		"不要发送文件",
		"只在沙箱生成文件，不要发到群里",
		"先不要发我",
		"请把cmd参数发给我",
		"请把context内容发给我",
	} {
		t.Run("reject_"+prompt, func(t *testing.T) {
			require.False(t, WantsFileDelivery(prompt))
			require.False(t, WantsExplicitFileSend(prompt))

			p := testPrincipal()
			p.AllowFileDelivery = true
			p.IsDirect = false
			p.MessageText = prompt
			calls := 0
			ctx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
				calls++
				return nil
			}, allowMarkdownScope)
			result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"summary.md","content":"blocked"}`))
			require.NoError(t, err)
			require.False(t, result.Success)
			require.Zero(t, calls)
		})
	}
}
