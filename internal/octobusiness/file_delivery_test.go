package octobusiness

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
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

func TestFileDeliverySaveOnlyFollowUp(t *testing.T) {
	tool := NewFileDeliveryTool()
	var schema struct {
		Properties map[string]struct{ Type string }
		Required   []string
	}
	require.NoError(t, json.Unmarshal(tool.Parameters(), &schema))
	require.Equal(t, "boolean", schema.Properties["save_only"].Type)
	require.NotContains(t, schema.Required, "save_only")
	for _, tc := range []struct {
		prompt string
		flag   bool
		saved  bool
	}{
		{"随便写", true, true},
		{"创建一个 Markdown 文件，先不要发送", false, true},
		{"不要保存文件", true, false},
		{"不要保存", true, false},
		{"不要生成", true, false},
		{"只在沙箱操作", true, false},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			p := testPrincipal()
			p.AllowFileDelivery, p.MessageText = true, tc.prompt
			calls := 0
			ctx := WithFileDeliverySink(principalContext(p), func(ctx context.Context, f *ReportArtifact) error {
				require.NoError(t, ValidateFileDeliveryAuthority(ctx))
				require.True(t, f.SaveOnly)
				calls++
				return nil
			}, allowMarkdownScope)
			args, err := json.Marshal(map[string]any{"name": "draft.md", "content": "hello", "save_only": tc.flag})
			require.NoError(t, err)
			result, err := tool.Execute(ctx, args)
			require.NoError(t, err)
			require.Equal(t, tc.saved, result.Success, result.Error)
			require.False(t, HasDeliveredFile(ctx))
			if tc.saved {
				require.Equal(t, 1, calls)
				require.JSONEq(t, `{"name":"draft.md","saved":true,"delivered":false}`, result.Output)
			} else {
				require.Zero(t, calls)
			}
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

func TestFileDeliveryRequiresPermissionAndTrustedSinkAndHonorsOptOut(t *testing.T) {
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

	p.MessageText = "不要发附件"
	ctx = WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
		t.Fatal("file sent despite an explicit prohibition")
		return nil
	}, allowMarkdownScope)
	result, err = tool.Execute(ctx, json.RawMessage(`{"name":"knowledge-summary.md","content":"hello"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "The user prohibited file delivery for this message.")
	p.MessageText = "随便写"
	result, err = tool.Execute(principalContext(p), json.RawMessage(`{"name":"summary.md","content":"hello"}`))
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

func TestTextDeliveryRejectsPersistenceOptOutWithoutSaveOnlyFlag(t *testing.T) {
	for _, prompt := range []string{"不要保存", "请勿保存", "请发送 Markdown 文件，不要保存"} {
		t.Run(prompt, func(t *testing.T) {
			p := testPrincipal()
			p.MessageText, p.AllowFileDelivery, p.AllowGeneratedFiles = prompt, true, true
			ctx := WithFileDeliverySink(principalContext(p), func(context.Context, *ReportArtifact) error {
				t.Fatal("persistence opt-out reached the file sink")
				return nil
			}, allowMarkdownScope)
			for _, tc := range []struct {
				tool types.Tool
				args string
			}{
				{NewFileDeliveryTool(), `{"name":"report.md","content":"text"}`},
				{NewLegacyMarkdownFileTool(), `{"content":"text"}`},
			} {
				result, err := tc.tool.Execute(ctx, json.RawMessage(tc.args))
				require.NoError(t, err)
				require.False(t, result.Success)
				require.Contains(t, result.Error, "The user prohibited saving files for this message.")
			}
			require.False(t, HasDeliveredFile(ctx))
		})
	}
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
		`{"name":"a..b.txt","content":"x"}`,
		`{"name":"notes.txt\n","content":"x"}`,
		`{"name":"\rnotes.txt","content":"x"}`,
		`{"name":"notes\u0000.txt","content":"x"}`,
		`{"name":"notes.txt","content":"` + "\xff" + `"}`,
		`{"name":"C:\\\\private.txt","content":"x"}`,
		`{"name":"fake.pdf","content":"not a pdf"}`,
		`{"name":"fake.xlsx","content":"plain text"}`,
		`{"name":"fake.zip","content":"plain text"}`,
	} {
		result, err := tool.Execute(ctx, json.RawMessage(raw))
		require.NoError(t, err)
		require.False(t, result.Success)
	}
	require.Equal(t, []string{"notes.md", "data.csv", "data.json"}, names)
}

func TestLegacyMarkdownGrantRequiresCurrentRequestAndKeepsFixedName(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		allow  bool
	}{
		{"请回答知识库问题", false},
		{"随便写", false},
		{"请发送 report.md", true},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			p := testPrincipal()
			p.AllowGeneratedFiles, p.AllowFileDelivery, p.MessageText = true, false, tc.prompt
			var sent []string
			ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
				sent = append(sent, file.Name)
				return nil
			}, allowMarkdownScope)
			result, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.md","content":"text"}`))
			require.NoError(t, err)
			require.Equal(t, tc.allow, result.Success, result.Error)
			if tc.allow {
				require.Equal(t, []string{"knowledge-summary.md"}, sent)
			} else {
				require.Empty(t, sent)
			}
		})
	}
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

func TestTextFileDeliveryUsesConversationSelection(t *testing.T) {
	for _, chat := range []string{"dm", "group"} {
		for _, tc := range []struct{ prompt, name string }{
			{"随便写", "summary.md"},
			{"生成 report.md、表格等文件发给我", "summary.txt"},
			{"把上述内容创建为 md 文件", "summary.md"},
			{"把 app.go 的说明创建为 md 文件", "app-guide.md"},
			{"把app.go中的示例写成 md 文件", "examples.md"},
			{"根据 source.txt 创建为 md 文件", "guide.md"},
			{"请发送 report.md", "report.md"},
		} {
			t.Run(chat+"/"+tc.prompt, func(t *testing.T) {
				p := testPrincipal()
				p.IsDirect, p.MessageText = chat == "dm", tc.prompt
				p.AllowGeneratedFiles, p.AllowFileDelivery = true, true
				var sent []string
				ctx := WithFileDeliverySink(principalContext(p), func(ctx context.Context, f *ReportArtifact) error {
					require.NoError(t, ValidateFileDeliveryAuthority(ctx))
					sent = append(sent, f.Name)
					return nil
				}, allowMarkdownScope)
				args, err := json.Marshal(map[string]string{"name": tc.name, "content": "# Summary"})
				require.NoError(t, err)
				result, err := NewFileDeliveryTool().Execute(ctx, args)
				require.NoError(t, err)
				require.True(t, result.Success, result.Error)
				require.Equal(t, []string{tc.name}, sent)
				require.True(t, HasDeliveredFile(ctx))
			})
		}
	}
}

func TestGroupTextDeliveryNeedsAConcreteUserSelection(t *testing.T) {
	for _, name := range []string{"分析报告.md", "总结报告.md"} {
		prompt := "请发送 " + name + "，再生成一份 Markdown 文件"
		require.True(t, types.HasNamedDeliveryTarget(prompt))
		checkGroupTarget(t, prompt, "other.md", name, false)
	}
	checkGroupTarget(t, "请发送 report.txt", "private.txt", "report.txt", false)
	checkGroupTarget(t, "请发送 Markdown 文件", "report.txt", "report.md", false)
	checkGroupTarget(t, "参考 app.go 创建为 md 文件", "app.go", "app-guide.md", false)
	checkGroupTarget(t, "根据 source.txt 创建为 md 文件", "other.txt", "guide.md", false)
	checkGroupTarget(t, "把 app.go 的说明创建为 report.md", "private.md", "report.md", false)
}

func TestGeneralGroupCallCannotUseLegacyFallbackToChangeTheSelectedName(t *testing.T) {
	checkGroupTarget(t, "请发送 report.md", "private.md", "report.md", true)
}

func checkGroupTarget(t *testing.T, prompt, rejected, selected string, legacy bool) {
	t.Helper()
	p := testPrincipal()
	p.IsDirect, p.MessageText = false, prompt
	p.AllowGeneratedFiles, p.AllowFileDelivery = legacy, true
	var sent []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, f *ReportArtifact) error {
		sent = append(sent, f.Name)
		return nil
	}, allowMarkdownScope)
	for _, name := range []string{rejected, selected} {
		args, err := json.Marshal(map[string]string{"name": name, "content": "report"})
		require.NoError(t, err)
		result, err := NewFileDeliveryTool().Execute(ctx, args)
		require.NoError(t, err)
		require.Equal(t, name == selected, result.Success, prompt)
	}
	require.Equal(t, []string{selected}, sent)
}

func TestFileCreationHints(t *testing.T) {
	const request = "请每位专家分别发送一份关于如何生成文件的 Markdown 文件"
	require.True(t, types.ExplicitlyRequestsFile(request))
	require.True(t, WantsExplicitFileSend(request))
	for _, verb := range []string{"创建为", "创建成", "存成", "存为", "写成"} {
		prompt := "把上述内容" + verb + " md 文件"
		require.True(t, explicitlyRequestsFile(prompt), prompt)
		require.False(t, WantsExplicitFileSend(prompt), prompt)
		require.False(t, WantsExplicitFileSend(prompt+"，不要发送"), prompt)
	}
	for _, prompt := range []string{"请每位专家解释如何创建文件", "怎么创建文件", "怎样创建文件", "如何生成文件", "怎么生成文件", "给我解释如何 生成一份报告"} {
		require.False(t, explicitlyRequestsFile(prompt), prompt)
		require.False(t, WantsExplicitFileSend(prompt), prompt)
	}
}

func TestSameNameUpdatesShareAttemptBudgetAndDoNotRepeatUnknown(t *testing.T) {
	p := testPrincipal()
	p.IsDirect, p.AllowFileDelivery = true, true
	p.MessageText = "随便写"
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
	for _, content := range []string{"three", "four", "five", "six"} {
		args, err := json.Marshal(map[string]string{"name": "report.txt", "content": content})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		require.Equal(t, content != "six", result.Success, result.Error)
	}
	require.Equal(t, []string{"version one", "version two", "three", "four", "five"}, sent)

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
	update, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"v2"}`))
	require.NoError(t, err)
	require.True(t, update.Success, update.Error)
	require.Equal(t, []string{"report.txt", "other.txt", "report.txt"}, sent)
}

func TestMatchesRequestedArtifactTypeDeliverables(t *testing.T) {
	for _, tc := range []struct {
		prompt     string
		extensions []string
	}{
		{"帮我写一份带图表和表格的数据分析报告发给我", []string{"docx", "pdf", "md", "html", "htm", "pptx", "png"}},
		{"生成一份含表格的汇报材料", []string{"docx", "pdf", "md", "html", "htm", "pptx"}},
		{"帮我画一个系统架构流程图发我", []string{"svg", "png", "html", "htm", "drawio", "pdf", "md", "mmd"}},
		{"画个思维导图", []string{"jpeg", "jpg", "webp", "gif", "html", "mmd"}},
		{"帮我写一个前端项目代码打包发给我", []string{"zip", "ts", "tsx", "vue", "py"}},
		{"写一个脚本代码发我", []string{"zip", "ts", "tsx", "vue", "py", "jsx", "rs", "rb", "php", "toml", "md", "txt", "tar", "gz", "tgz"}},
	} {
		for _, ext := range tc.extensions {
			require.True(t, MatchesRequestedArtifactType(tc.prompt, "result."+ext), "%s: %s", tc.prompt, ext)
		}
	}
	for _, prompt := range []string{"PNG 流程图", "jpg 图表", "图片", "Excel 图表报告", "xlsx 表格报告", "电子表格汇报", "数据表分析报告", "CSV 表格报告", "PDF 图表报告"} {
		require.False(t, MatchesRequestedArtifactType(prompt, "result.html"), prompt)
	}
	for _, prompt := range []string{
		"把架构、安全、案例等内容生成 pptx 演示文稿发给我",
		"根据 Q1、Q2 等数据生成 PDF 发给我",
		"把风险等级表导出成 Excel 发我",
		"等一下把 report.pdf 发我",
		"fetch report.pdf and send it",
		"把产品说明、参数等内容写成 report.md 发我",
	} {
		require.False(t, types.IsOpenEndedMultiFileRequest(prompt), prompt)
	}
	for _, prompt := range []string{
		"包括不限于等15种文件类型",
		"帮我生成报告、表格等文件发给我",
		"generate report, charts, etc.",
	} {
		require.True(t, types.IsOpenEndedMultiFileRequest(prompt), prompt)
	}
}

func TestMatchesRequestedArtifactTypePresentation(t *testing.T) {
	for _, prompt := range []string{
		"帮我创建一份详细的公司介绍PPT，12页。", "做一份演示文稿", "make a 12-slide deck", "make a presentation",
	} {
		for _, name := range []string{"company-intro.html", "deck.htm", "intro.ppt", "intro.pptx", "intro.pdf"} {
			require.True(t, MatchesRequestedArtifactType(prompt, name), "%s: %s", prompt, name)
		}
		for _, name := range []string{"notes.txt", "data.csv", "data.json"} {
			require.False(t, MatchesRequestedArtifactType(prompt, name), "%s: %s", prompt, name)
		}
	}
	for prompt, want := range map[string]string{
		"请生成 pptx 文件": ".pptx", "生成 .pptx": ".pptx", "请生成 pptx 格式的演示文稿": ".pptx",
		"生成 PDF 文件": ".pdf", "make a PDF slide deck": ".pdf",
	} {
		for _, ext := range []string{".ppt", ".pptx", ".pdf", ".html", ".htm", ".csv"} {
			require.Equal(t, ext == want, MatchesRequestedArtifactType(prompt, "intro"+ext), "%s: %s", prompt, ext)
		}
	}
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
		"请把cmd参数发给我",
		"请把context内容发给我",
	} {
		require.False(t, WantsFileDelivery(prompt), prompt)
		require.False(t, WantsExplicitFileSend(prompt), prompt)
		require.False(t, ExplicitlyProhibitsFileDelivery(prompt), prompt)
	}

	for _, prompt := range []string{"不要发送文件", "不要发任何附件", "不要写成文件", "只在沙箱生成文件，不要发到群里", "先不要发我"} {
		t.Run("reject_"+prompt, func(t *testing.T) {
			require.True(t, ExplicitlyProhibitsFileDelivery(prompt))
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

func TestExplicitSendTargetWithDocSuffixAndSaveOnlyCreationVerbs(t *testing.T) {
	// "请只发送 report.md 文档，并解释生成过程" must keep report.md as explicit target.
	p := testPrincipal()
	p.AllowFileDelivery = true
	p.IsDirect = false
	p.MessageText = "请只发送 report.md 文档，并解释生成过程"
	var sent []string
	ctx := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		sent = append(sent, file.Name)
		return nil
	}, allowMarkdownScope)
	wrong, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"other.md","content":"nope"}`))
	require.NoError(t, err)
	require.False(t, wrong.Success)
	okRes, err := NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.md","content":"yes"}`))
	require.NoError(t, err)
	require.True(t, okRes.Success, okRes.Error)
	require.Equal(t, []string{"report.md"}, sent)

	// "存为 md 文件，先不要发我" must be recognized as save-only (not hard-blocked).
	require.True(t, WantsFileSaveOnly("存为 md 文件，先不要发我"))
	require.False(t, WantsFileSaveOnly("不要写成文件，先不要发我"))
	p.MessageText = "存为 md 文件，先不要发我"
	staged := 0
	ctx2 := WithFileDeliverySink(principalContext(p), func(_ context.Context, file *ReportArtifact) error {
		staged++
		require.True(t, file.SaveOnly)
		return nil
	}, allowMarkdownScope)
	res2, err := NewFileDeliveryTool().Execute(ctx2, json.RawMessage(`{"name":"draft.md","content":"draft","save_only":true}`))
	require.NoError(t, err)
	require.True(t, res2.Success, res2.Error)
	require.JSONEq(t, `{"name":"draft.md","saved":true,"delivered":false}`, res2.Output)
	require.Equal(t, 1, staged)
}
