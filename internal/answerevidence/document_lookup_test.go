package answerevidence

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTechnicalDocumentVocabularyDoesNotRequireRepositoryTools(t *testing.T) {
	for _, query := range []string{
		"API 错误码 403 是什么意思？", "SDK 的登录函数和变量叫什么？", "示例代码怎么用？",
		"SDK 文档中 release() 方法的错误代码是什么意思？",
		"知识库里接口实现的具体实现细节和调用链是什么？", "Which SDK method returns this error code?",
		"产品手册中的最新版本是什么？", "知识库里产品当前版本的版本号是多少？",
		"在哪里查看版本号？", "API 文档的版本号字段怎么填？",
	} {
		t.Run(query, func(t *testing.T) {
			require.Equal(t, IntentNone, Classify(query))
			ctx := WithToolScope(WithContract(t.Context(), query), false, false)
			RecordDocumentEvidence(ctx)
			require.False(t, NeedsEvidenceRetry(ctx, "文档中的接口实现使用函数 F，最新版本号为 v2。"))
			require.False(t, NeedsSynthesisFallback(ctx))
			require.Empty(t, FallbackReply(ctx))
		})
	}
}

func TestDisabledLookupAllowsOnlyDocumentedProductAnswer(t *testing.T) {
	for _, tc := range []struct {
		query, answer string
		intent        Intent
	}{
		{"产品 X 的最新版本是什么？", "产品手册列出的版本号为 v2。", IntentRelease},
		{"SDK 的登录函数如何实现？", "SDK 手册说该函数使用令牌登录。", IntentSource},
	} {
		t.Run(tc.query, func(t *testing.T) {
			parent := WithContract(t.Context(), tc.query)
			ctx := WithToolScope(parent, tc.intent != IntentSource, tc.intent != IntentRelease)
			require.True(t, NeedsEvidenceRetry(ctx, tc.answer))
			require.NotEmpty(t, FallbackReply(ctx))
			require.False(t, CanRetryEvidence(ctx))
			RecordDocumentEvidence(ctx)
			require.False(t, NeedsEvidenceRetry(ctx, tc.answer))
			require.False(t, NeedsSynthesisFallback(ctx))
			require.False(t, ShouldHoldStreamingAnswer(ctx))
			require.Empty(t, FallbackReply(ctx))
			require.False(t, ReleaseEvidenceObserved(ctx))
			require.False(t, SourceReadObserved(ctx))

			enabled := WithToolScope(parent, true, true)
			require.True(t, NeedsEvidenceRetry(enabled, tc.answer))
			require.True(t, CanRetryEvidence(enabled))
			require.True(t, NeedsSynthesisFallback(enabled))
			require.True(t, ShouldHoldStreamingAnswer(enabled))
			require.NotEmpty(t, FallbackReply(enabled))
		})
	}
}

func TestRepositoryProofCannotBeReplacedByDocumentHit(t *testing.T) {
	for _, tc := range []struct {
		query  string
		intent Intent
	}{
		{"查看仓库代码中登录函数的实现", IntentSource},
		{"检查仓库中的登录逻辑", IntentSource},
		{"请核实 GitHub 最新发布", IntentRelease},
		{"请核实项目的最新官方发布", IntentRelease},
		{"请核实项目最新的官方发布", IntentRelease},
		{"请检查源码中错误码 5002 怎么处理", IntentSource},
		{"根据 API 文档并核对源码中的错误码", IntentSource},
		{"请查 GitHub Release 确认 SDK 最新版本", IntentRelease},
		{"根据文档核对 octo-android 最新版本", IntentRelease},
		{"请核对 GitHub 上的最新版本号", IntentRelease},
	} {
		t.Run(tc.query, func(t *testing.T) {
			for _, enabled := range []bool{false, true} {
				ctx := WithToolScope(WithContract(t.Context(), tc.query), enabled, enabled)
				require.True(t, Requires(ctx, tc.intent))
				require.True(t, NeedsEvidenceRetry(ctx, "未经验证"))
				require.Equal(t, enabled, CanRetryEvidence(ctx))
				RecordDocumentEvidence(ctx)
				require.True(t, ShouldHoldStreamingAnswer(ctx))
				require.True(t, NeedsEvidenceRetry(ctx, "未经验证"))
				require.True(t, NeedsSynthesisFallback(ctx))
				require.NotEmpty(t, FallbackReply(ctx))
				if !enabled {
					require.Contains(t, FallbackReply(ctx), "当前对话无法")
				}
			}
		})
	}
}

func TestDocumentLookupDoesNotRequireSourceEvidence(t *testing.T) {
	for _, query := range []string{
		"提到竞品对比的是哪个文件？文件叫什么名字",
		"提到旧版指标（不是新版）的是哪个文件，文件叫什么名字？",
		"上面的回复来自哪个文件？",
		"这段回复来自哪一份文件？",
		"请给出资料出处和页码",
		"表格里那个字段来自哪份报告？",
		"错误码 5002 怎么处理",
		"文档里的函数叫什么",
		"最新合同版本在哪个文件",
		"合同的最新版本在哪个文件",
		"提到最新官方发布的是哪个文件",
		"文件中哪一页提到了最新版本支持导出？",
		"哪份文件提到了最新版本号？",
		"哪个文档提到了接口实现、错误码和 SDK 函数？",
		"提到最新版支持导出的是哪个文件？文件叫什么名字？",
		"提到最新版支持导出的是哪个文件，能给出页码吗？",
		"哪个文档提到了接入流程？",
		"这个表格文件里，标注字段的行号是多少？",
		"Node.js 的安装命令来自哪份文档？",
		"Which file mentions support for the new format?",
		"代码查询工具可以在界面关闭吗？",
		"怎么关闭代码查询？",
		"哪份报告提到了如何实现业务增长？",
	} {
		t.Run(query, func(t *testing.T) {
			require.Equal(t, IntentNone, Classify(query))
			require.True(t, DocumentLookup(WithContract(context.Background(), query)))
		})
	}
}

func TestDocumentLookupPreservesOriginalTermAndExclusions(t *testing.T) {
	for _, query := range []string{
		"提到旧版 QXR（不是 QXR²）的是哪个文件？",
		"Which file mentions QXR rather than QRX?",
	} {
		ctx := WithContract(context.Background(), query)
		require.True(t, DocumentLookup(ctx))
		prompt := Prompt(ctx)
		require.Contains(t, prompt, "Answer only the current request")
		require.Contains(t, prompt, "original spelling first")
		require.Contains(t, prompt, "respect explicit exclusions")
		require.Contains(t, prompt, "Keep near matches separate")
		require.Contains(t, prompt, "verified page or section")
		require.NotContains(t, prompt, "source_browse")
	}
}

func TestDocumentLookupKeepsDistinctProofObligations(t *testing.T) {
	require.Equal(t, IntentRelease, Classify("哪个文档提到了这个产品？另外最新版本是什么？"))
	require.Equal(t, IntentRelease, Classify("合同的最新版本在哪个文件？另外请核实项目的最新官方发布"))
	require.Equal(t, IntentRelease, Classify("合同管理系统最新版本是什么？"))
	require.Equal(t, IntentRelease, Classify("最新版更新了什么？标明文件名"))
	require.Equal(t, IntentNone, Classify("产品是否支持导出，列出文件名"))
	require.Equal(t, IntentNone, Classify("支持导出吗？列出文件名"))
	for _, query := range []string{
		"如何实现的？请标出文件名和行号",
		"仓库的哪个文件定义了收集流程？",
		"src/config.ts 文件中第 3 行是什么意思？",
		"main.ts 文件中第 3 行是什么意思？",
		"Which file defines line 4 in src/main.js?",
		"config.go 文件里的变量来自哪里？",
		"代码查询工具的源码实现在哪个文件？",
		"用代码查询工具找出所需文件名。",
		"代码查询开关是如何实现的？",
		"Which file contains the implementation of this function?",
	} {
		t.Run(query, func(t *testing.T) {
			require.Equal(t, IntentSource, Classify(query))
			require.False(t, DocumentLookup(WithContract(context.Background(), query)))
		})
	}
	for _, query := range []string{
		"最新版本是否支持离线使用？在哪个文件？",
		"最新版本的源码在哪个文件，是否支持离线使用？",
		"上面的回复来自哪个文件？最新版支持导出吗？",
		"上面的回复来自哪个文件，最新版支持导出吗？",
	} {
		require.False(t, DocumentLookup(WithContract(context.Background(), query)))
		needs := classifyNeeds(query)
		require.True(t, needs.has(IntentIntegration))
		require.True(t, needs.has(IntentRelease))
	}
}

func TestDocumentAndEditingClausesDoNotTriggerReleaseOverride(t *testing.T) {
	for _, tc := range []struct {
		name           string
		query          string
		documentLookup bool
	}{
		{
			name:           "GQ-01 competitor comparison file lookup",
			query:          "提到某竞品对比的是哪个文件？文件叫什么名字？",
			documentLookup: true,
		},
		{
			name:  "GQ-02 revision with current version and full text",
			query: "请把 B 的 v0.2 版本作为当前版本，复核后继续编辑输出 v0.3 全文",
		},
		{
			name:           "GQ-03 old product line doc lookup",
			query:          "提到旧版某产品线（非 2.0 新版）的是哪份文档？",
			documentLookup: true,
		},
		{
			name:  "GQ-06 single named external assistant business question",
			query: "帮我问问某监测产品助手：短视频平台的竞价广告和合约广告都可以监测吗？",
		},
		{
			name:  "GQ-22 workspace shared markdown collaboration revision",
			query: "创建 2 个子智能体交替修订同一个 /workspace/collab/shared.md 文件，把 B 的 v0.2 版本作为当前版本，复核后继续编辑输出 v0.3 全文",
		},
		{
			name:  "GQ-23 external agent config troubleshooting",
			query: "配置外部智能体时出现某个未收录提示或区域开关置灰，是什么原因？",
		},
		{
			name:  "bare current version without release question",
			query: "请沿用当前版本并继续补充第三章正文",
		},
		{
			name:  "pure revision output update text",
			query: "输出更新内容",
		},
		{
			name:  "editing markdown and output update text",
			query: "编辑 report.md，输出更新内容",
		},
		{
			name:  "draft template editing update summary",
			query: "请基于旧版方案模板修订草稿并输出更新内容",
		},
		{
			name:  "docx and xlsx revision with current version",
			query: "以当前版本为基础编辑报告.docx 并同步更新附表.xlsx",
		},
		{
			name:  "contract draft revision",
			query: "将这份合同草稿作为当前版本继续修改",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, IntentNone, Classify(tc.query))
			ctx := WithToolScope(WithContract(t.Context(), tc.query), false, false)
			require.Equal(t, tc.documentLookup, DocumentLookup(ctx))
			require.False(t, NeedsEvidenceRetry(ctx, "已完成处理，以下是完整结果。"))
			require.False(t, NeedsSynthesisFallback(ctx))
			require.Empty(t, FallbackReply(ctx))
		})
	}

	for _, releaseQuery := range []string{
		"产品 X 的最新版本是什么？",
		"产品 X 的当前版本是什么？",
		"产品 X 的当前版本是多少？",
		"What is the current version of Product X?",
		"合同管理系统最新版本是什么？",
		"octo-android 当前版本是什么？",
		"GitHub 最新版本更新内容是什么？",
		"官方发布的更新内容是什么？",
		"请查官方发布记录和版本发布日志",
		"编辑 report.md，另外产品 X 的最新发布是什么？",
		"编辑 report.md，另外产品 X 的更新日志是什么？",
		"编辑 report.md，另外产品 X 的发行说明是什么？",
		"编辑 report.md，另外产品 X 的 release notes 是什么？",
	} {
		t.Run("release/"+releaseQuery, func(t *testing.T) {
			require.Equal(t, IntentRelease, Classify(releaseQuery))
		})
	}
}
