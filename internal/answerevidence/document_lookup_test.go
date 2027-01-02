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

func TestOrdinaryProductAnswersDoNotDependOnToolScope(t *testing.T) {
	for _, query := range []string{"产品 X 的最新版本是什么？", "SDK 的登录函数如何实现？"} {
		t.Run(query, func(t *testing.T) {
			parent := WithContract(t.Context(), query)
			for _, enabled := range []bool{false, true} {
				ctx := WithToolScope(parent, enabled, enabled)
				require.Equal(t, IntentNone, IntentFromContext(ctx))
				require.False(t, NeedsEvidenceRetry(ctx, "手册列出的版本号为 v2。"))
				require.False(t, CanRetryEvidence(ctx))
				require.False(t, NeedsSynthesisFallback(ctx))
				require.False(t, ShouldHoldStreamingAnswer(ctx))
				require.Empty(t, FallbackReply(ctx))
			}
			RecordDocumentEvidence(parent)
			require.True(t, DocumentOrSourceEvidenceObserved(parent))
			require.False(t, ReleaseEvidenceObserved(parent))
			require.False(t, SourceReadObserved(parent))
		})
	}
}

func TestRepositoryProofCannotBeReplacedByDocumentHit(t *testing.T) {
	for _, tc := range []struct {
		query  string
		intent Intent
	}{
		{"查看 octo-web 仓库代码中登录函数的实现", IntentSource},
		{"检查 https://github.com/example/demo 仓库源码中的登录逻辑", IntentSource},
		{"请核实 https://github.com/example/app 最新发布", IntentRelease},
		{"请核实 octo-web 项目的最新官方发布", IntentRelease},
		{"请核实 octo-android 项目最新的官方发布", IntentRelease},
		{"请检查 main.go 源码中错误码 5002 怎么处理", IntentSource},
		{"根据 API 文档并核对 main.go 源码中的错误码", IntentSource},
		{"请查 github_release_lookup 确认 SDK 最新版本", IntentRelease},
		{"根据文档核对 octo-android 最新版本", IntentRelease},
		{"请核对 octo-web 在 GitHub 上的最新版本号", IntentRelease},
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
		"怎么关闭源码查询？",
		"Octo 安卓版的使用手册在哪个文件？",
		"界面怎么关闭 source_browse？",
		"哪份报告提到了如何实现业务增长？",
	} {
		t.Run(query, func(t *testing.T) {
			require.Equal(t, IntentNone, Classify(query))
			require.True(t, DocumentLookup(WithContract(context.Background(), query)))
		})
	}
}

func TestRepositoryLocationKeepsSourceAccessWithoutForcingRead(t *testing.T) {
	for _, q := range []string{
		"请查仓库源码，登录函数在哪个文件？", "仓库里哪个文件定义了收集流程？",
		"Which file in the repository defines login?", "哪个文件里有源代码？",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentNone, IntentFromContext(ctx), q)
		require.False(t, DocumentLookup(ctx), q)
		require.False(t, ShouldHoldStreamingAnswer(ctx), q)
	}
}

func TestExplicitFileInspectionRequests(t *testing.T) {
	for _, query := range []string{
		"请解释 src/auth.go 的作用", "请检查 src/config.ts 第一个参数的用途",
		"查看 src/init.py", "分析 main.go", "auth.go 的登录逻辑是什么？",
		"Explain src/auth.go", "Check src/config.ts", "Analyze src/main.js",
	} {
		ctx := WithContract(t.Context(), query)
		require.Equal(t, IntentSource, IntentFromContext(ctx), query)
		require.True(t, NeedsEvidenceRetry(ctx, "已经核实。"), query)
		RecordSourceRead(ctx)
		require.False(t, NeedsEvidenceRetry(ctx, "已经核实。"), query)
	}
}

func TestExplicitSourceLineNumbers(t *testing.T) {
	for _, q := range []string{
		"main.go 第 42 行是什么意思？", "app.py 第10行做什么？", "What does main.go line 42 do?",
		"main.ts 第 3 行是什么意思？", "schema.sql line:42", "src/index.js line:9",
	} {
		require.Equal(t, IntentSource, Classify(q), q)
	}
	for _, q := range []string{"帮我写一个 parse.py 解析 CSV", "把包含 config.go 示例的文档翻译成英文", "将 main.go 放进第 42 页"} {
		require.Equal(t, IntentNone, Classify(q), q)
	}
}

func TestGitHubBlobSourceAndReleaseObligations(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  evidenceNeeds
	}{
		{"请读取 https://github.com/example/app/blob/main/config.go#L20 并解释这一行", needSource},
		{"https://github.com/example/app/blob/main/config.go?plain=1#L10-L20", needSource},
		{"Explain https://github.com/example/app/blob/main/src/file.ts", needSource},
		{"https://github.com/example/app/blob/main/config.go#L20 最新版本是多少？", needSource | needRelease},
		{"请核实 https://github.com/ExampleOrg/any-repo/blob/main/file.go 最新版本是多少？", needRelease},
		{"https://github.com/example/app/blob/main/implementation.go 最新版本是多少？", needRelease},
		{"https://github.com/example/app/blob/main/README.md#L20", needIntegration},
		{"https://github.com/example/app/blob/main/file.go#label", needIntegration},
		{"https://github.com/example/app/blob/main/README.md?path=src/file.go#L20", needIntegration},
	} {
		require.Equal(t, tc.want, classifyNeeds(tc.query), tc.query)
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

func TestPureMentionLookupClearsRepositoryClaims(t *testing.T) {
	for _, query := range []string{
		"哪份文档提到了 octo-web 最新版本号？",
		"哪份文档提到了 Octo 安卓的最新版本号？",
		"哪份文档提到了 Octo 安卓以及 Web 最新版本号？",
		"提到 octo-web 最新版本的是哪个文件？",
		"Which file mentions the latest version of octo-web?",
		"Which file mentions offline support in the latest version of octo-web?",
		"Which file mentions the latest version of opencode-channel-octo?",
		"哪份文档提及了 example-channel-octo？文件叫什么名字？",
		"哪份文档提到 octo-web 最新版？另外哪篇报告提及 Octo 安卓的最新版本号？",
	} {
		t.Run(query, func(t *testing.T) {
			ctx := WithContract(t.Context(), query)
			require.Equal(t, IntentNone, Classify(query))
			require.Equal(t, IntentNone, IntentFromContext(ctx))
			require.True(t, DocumentLookup(ctx))
			require.False(t, stateFrom(ctx).hasRepoTarget)
			require.Nil(t, stateFrom(ctx).requiredReleases)
			require.Nil(t, stateFrom(ctx).requiredRepos)
			require.False(t, ShouldPreflight(ctx))
			require.False(t, ShouldHoldStreamingAnswer(ctx))
			require.False(t, NeedsEvidenceRetry(ctx, "出自使用手册。"))
		})
	}
}

func TestMentionLookupCannotWaiveSeparateReleaseQuestion(t *testing.T) {
	for _, sep := range []string{"。", "？", "?", "!", "！", "；", ";", "，", ",", "\n", "另外", "以及", "同时", "并确认", " and "} {
		q := "哪份文档提到了 octo-web 最新版本号" + sep + "octo-web 最新版本是什么？"
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentRelease, IntentFromContext(ctx), q)
		require.False(t, DocumentLookup(ctx), q)
		require.True(t, NeedsEvidenceRetry(ctx, "最新版是 v1。"), q)
	}
}

func TestDocumentLookupKeepsDistinctProofObligations(t *testing.T) {
	require.Equal(t, IntentRelease, Classify("哪个文档提到了这个产品？另外 octo-web 最新版本是什么？"))
	require.Equal(t, IntentRelease, Classify("合同的最新版本在哪份文档？另外请核实 octo-web 项目的最新官方发布"))
	require.Equal(t, IntentRelease, Classify("https://github.com/example/contracts 合同管理系统最新版本是什么？"))
	require.Equal(t, IntentRelease, Classify("octo-web 最新版更新了什么？标明文件名"))
	require.Equal(t, IntentRelease, Classify("octo-web，最新版更新了什么？标明文件名"))
	require.Equal(t, IntentNone, Classify("产品是否支持导出，列出文件名"))
	require.Equal(t, IntentNone, Classify("支持导出吗？列出文件名"))
	for _, query := range []string{
		"main.go 如何实现的？请标出文件名和行号",
		"octo-web 仓库的哪个文件定义了收集流程？",
		"octo-web 的配置变量在哪个文件？",
		"Which file in octo-web defines the settings?",
		"Which file in octo-web contains this line?",
		"src/config.ts 文件中第 3 行是什么意思？",
		"main.ts 文件中第 3 行是什么意思？",
		"Which file defines line 4 in src/main.js?",
		"config.go 文件里的变量来自哪里？",
		"octo-web 代码查询工具的源码实现在哪个文件？",
		"用 source_browse 代码查询工具找出所需文件名。",
		"settings.go 里代码查询开关是如何实现的？",
		"In octo-web which file contains the implementation of this function?",
	} {
		t.Run(query, func(t *testing.T) {
			require.Equal(t, IntentSource, Classify(query))
			require.False(t, DocumentLookup(WithContract(context.Background(), query)))
		})
	}
	for _, query := range []string{
		"octo-web 最新版本是否支持离线使用？在哪个文件？",
		"上面的回复来自哪个文件？octo-web 最新版支持导出吗？",
		"上面的回复来自哪个文件，octo-web 最新版支持导出吗？",
		"Which file was cited? Does the latest version of octo-web support export?",
		"Does the latest version of octo-web support offline use? Which file was cited?",
	} {
		t.Run(query, func(t *testing.T) {
			ctx := WithContract(t.Context(), query)
			require.False(t, DocumentLookup(ctx))
			needs := classifyNeeds(query)
			require.True(t, needs.has(IntentIntegration))
			require.True(t, needs.has(IntentRelease))
			require.False(t, needs.has(IntentSource))
			RecordReleaseEvidence(ctx, "example/octo-web")
			require.True(t, NeedsEvidenceRetry(ctx, "支持。"))
			RecordDocumentEvidence(ctx)
			require.False(t, NeedsEvidenceRetry(ctx, "支持。"))
			require.False(t, NeedsSynthesisFallback(ctx))
			require.False(t, ShouldHoldStreamingAnswer(ctx))
		})
	}
	const sourceQuery = "octo-web 最新版本的源码在哪个文件，是否支持离线使用？"
	require.Equal(t, needSource|needRelease|needIntegration, classifyNeeds(sourceQuery))
	require.False(t, DocumentLookup(WithContract(t.Context(), sourceQuery)))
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
		"octo-web 的最新版本是什么？",
		"octo-web 的当前版本是什么？",
		"octo-web 的当前版本是多少？",
		"What is the current version of octo-web?",
		"https://github.com/example/contracts 合同管理系统最新版本是什么？",
		"octo-android 当前版本是什么？",
		"https://github.com/example/app 最新版本更新内容是什么？",
		"https://github.com/example/app/blob/main/implementation.go 最新版本是多少？",
		"octo-web 官方发布的更新内容是什么？",
		"请查 octo-web 官方发布记录和版本发布日志",
		"编辑 report.md，另外 octo-web 的最新发布是什么？",
		"编辑 report.md，另外 octo-web 的更新日志是什么？",
		"编辑 report.md，另外 octo-web 的发行说明是什么？",
		"编辑 report.md，另外 octo-web 的 release notes 是什么？",
	} {
		t.Run("release/"+releaseQuery, func(t *testing.T) {
			require.Equal(t, IntentRelease, Classify(releaseQuery))
		})
	}
}

func TestOrdinaryProseNeverHoldsOrReplacesAnswers(t *testing.T) {
	for _, q := range []string{
		"请编辑当前版本的 release notes",
		"把包含 config.go 示例的当前版本文档翻译成英文",
		"请编辑当前版本的 release notes 并输出全文",
		"把包含 config.go 示例的文档翻译成英文",
		"帮我润色提到 handler.go 的草稿",
		"请改写更新日志和 changelog 的标题",
		"请两个子智能体交替修订版本发布计划，合并为当前版本",
		"release 和源码分别是什么意思？",
		"帮我写一个 parse.py 解析 CSV",
		"产品 X 的最新版本是什么？",
		"SDK 的登录函数如何实现？",
	} {
		t.Run(q, func(t *testing.T) {
			ctx := WithToolScope(WithContract(t.Context(), q), false, false)
			require.Equal(t, IntentNone, IntentFromContext(ctx))
			require.False(t, ShouldHoldStreamingAnswer(ctx))
			require.False(t, NeedsSynthesisFallback(ctx))
			require.False(t, NeedsEvidenceRetry(ctx, "已完成"))
			require.False(t, CanRetryEvidence(ctx))
			require.True(t, AllowsMissingIssue(ctx))
			require.Empty(t, FallbackReply(ctx))
		})
	}
}

func TestGate2ConfirmationEdgeCases(t *testing.T) {
	// 1. Follow-up clause omitting repo name keeps release verification.
	followUp := WithContract(t.Context(), "哪份文档提到了 octo-web？另外请核实它的最新版本是什么？")
	require.Equal(t, IntentRelease, IntentFromContext(followUp))
	require.False(t, DocumentLookup(followUp))
	require.Equal(t, []string{"octo-web"}, RequiredReleaseRepositories(followUp))
	require.True(t, NeedsEvidenceRetry(followUp, "最新版本是 v9.9.9。"))

	// 2. Separate release clause does not drop GitHub blob source-read obligation.
	blobAndRelease := WithContract(t.Context(), "请阅读 https://github.com/example/app/blob/main/config.go 并解释第 20 行，另外核实最新版本号")
	require.True(t, Requires(blobAndRelease, IntentSource))
	require.True(t, Requires(blobAndRelease, IntentRelease))
	require.Equal(t, []string{"example/app"}, RequiredReleaseRepositories(blobAndRelease))

	// 3. Direct source-file path with "阅读" requires source evidence.
	readPath := WithContract(t.Context(), "请阅读 src/auth.go")
	require.Equal(t, IntentSource, IntentFromContext(readPath))
	require.True(t, NeedsEvidenceRetry(readPath, "该文件实现了鉴权。"))

	// 4. Pure repo-name mention without release claim and "产品分类" stay DocumentLookup.
	for _, q := range []string{
		"哪份文档提到了 octo-web？",
		"哪个文件提到了 octo-web 的产品分类？",
	} {
		ctx := WithToolScope(WithContract(t.Context(), q), false, false)
		require.Equal(t, IntentNone, IntentFromContext(ctx), q)
		require.True(t, DocumentLookup(ctx), q)
		require.False(t, NeedsEvidenceRetry(ctx, "出自《产品手册.pdf》。"), q)
		require.Empty(t, FallbackReply(ctx), q)
	}

	// 5. Same-clause GitHub blob line explanation + release verification requires both.
	sameClauseBlob := WithContract(t.Context(), "请解释 https://github.com/acme/app/blob/main/config.go 第 20 行并核实最新版本号")
	require.True(t, Requires(sameClauseBlob, IntentSource))
	require.True(t, Requires(sameClauseBlob, IntentRelease))
	require.Equal(t, []string{"acme/app"}, RequiredReleaseRepositories(sameClauseBlob))

	// 6. Single-clause verify-release + mention query keeps IntentRelease.
	verifyAndMention := WithContract(t.Context(), "请核实 octo-web 最新版本是多少并告诉我哪个文件提到了它")
	require.Equal(t, IntentRelease, IntentFromContext(verifyAndMention))
	require.False(t, DocumentLookup(verifyAndMention))
	require.True(t, NeedsEvidenceRetry(verifyAndMention, "最新版本是 v1.0.0。"))

	// 7. Unnamed repo/code location queries keep source_browse available (not DocumentLookup).
	for _, q := range []string{
		"Which file in the repo defines login?",
		"apiSecretsForRequest 在哪个文件、如何实现？",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentNone, IntentFromContext(ctx), q)
		require.False(t, DocumentLookup(ctx), q)
	}

	// 8. Explicit source-file path review and behavior explanation require source evidence.
	for _, q := range []string{
		"Review src/main.go",
		"What does src/main.go do?",
		"请审查 src/main.go",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentSource, IntentFromContext(ctx), q)
		require.True(t, NeedsEvidenceRetry(ctx, "该文件用于初始化服务。"), q)
	}

	// 9. English mention + independent follow-up release question keeps IntentRelease.
	enFollowUp := WithContract(t.Context(), "Which document mentions octo-web and when was its latest release?")
	require.Equal(t, IntentRelease, IntentFromContext(enFollowUp))
	require.False(t, DocumentLookup(enFollowUp))
	require.True(t, NeedsEvidenceRetry(enFollowUp, "v2.0.0 was released yesterday."))

	// 10. Explicit source_browse implementation check is not treated as UI setting toggle.
	explicitToolImpl := WithContract(t.Context(), "请用 source_browse 检查设置开关是如何实现的？")
	require.Equal(t, IntentSource, IntentFromContext(explicitToolImpl))
	require.False(t, DocumentLookup(explicitToolImpl))

	// 11. GitHub blob analysis and logic questions require source evidence.
	for _, q := range []string{
		"Analyze https://github.com/acme/app/blob/main/config.go",
		"https://github.com/acme/app/blob/main/config.go 的登录逻辑是什么？",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentSource, IntentFromContext(ctx), q)
		require.True(t, NeedsEvidenceRetry(ctx, "使用令牌校验。"), q)
	}

	// 12. "functionality" / translating function docs on a named repo must not trigger IntentSource.
	for _, q := range []string{
		"What functionality does octo-web provide?",
		"请把 octo-web 的函数说明翻译成英文",
	} {
		ctx := WithToolScope(WithContract(t.Context(), q), false, false)
		require.Equal(t, IntentNone, IntentFromContext(ctx), q)
		require.Empty(t, FallbackReply(ctx), q)
	}
	funcRelease := WithContract(t.Context(), "What functionality does the latest version of octo-web support?")
	require.True(t, Requires(funcRelease, IntentRelease))
	require.True(t, Requires(funcRelease, IntentIntegration))
	require.False(t, Requires(funcRelease, IntentSource))

	// 13. Unnamed mixed citation + official release check keeps release tools enabled (not DocumentLookup).
	for _, q := range []string{
		"上面的回复来自哪个文件？另外请核实项目最新官方发布",
		"上面的答复来自哪个文件？另外请核实它的最新版本是什么？",
	} {
		mixedRelease := WithContract(t.Context(), q)
		require.Equal(t, IntentNone, IntentFromContext(mixedRelease), q)
		require.False(t, DocumentLookup(mixedRelease), q)
	}

	// 14. Comma-separated GitHub blob line explanation requires IntentSource.
	commaBlob := WithContract(t.Context(), "https://github.com/acme/app/blob/main/config.go，解释第 20 行")
	require.Equal(t, IntentSource, IntentFromContext(commaBlob))
	require.True(t, NeedsEvidenceRetry(commaBlob, "第 20 行初始化端口。"))

	// 15. Named channel role follow-up after document mention keeps IntentIntegration.
	channelRole := WithContract(t.Context(), "哪份文档提到了 opencode-channel-octo？它是做什么的？")
	require.Equal(t, IntentIntegration, IntentFromContext(channelRole))
	require.False(t, DocumentLookup(channelRole))
	require.Equal(t, []string{"opencode-channel-octo"}, RequiredRepositories(channelRole))

	// 16. Colon line reference on source file path requires IntentSource.
	colonLine := WithContract(t.Context(), "src/main.go:42 是什么意思？")
	require.Equal(t, IntentSource, IntentFromContext(colonLine))
	require.True(t, NeedsEvidenceRetry(colonLine, "第 42 行校验权限。"))

	// 17. Direct requests for source-file contents require IntentSource.
	for _, q := range []string{
		"请显示 src/auth.go 的内容",
		"请读一下 src/auth.go 的内容",
		"Show me the contents of src/auth.go",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentSource, IntentFromContext(ctx), q)
		require.True(t, NeedsEvidenceRetry(ctx, "文件内容是 package auth"), q)
	}

	// 18. Explicit repo function line/definition queries require IntentSource.
	for _, q := range []string{
		"请核实 https://github.com/acme/app 的 Login 函数在第几行",
		"在 https://github.com/acme/app 中查找 Login 函数的定义",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentSource, IntentFromContext(ctx), q)
		RecordDocumentEvidence(ctx)
		require.True(t, NeedsEvidenceRetry(ctx, "Login 在第 10 行定义。"), q)
	}

	// 19. Conjunction-joined document mention + repo role follow-up keeps IntentIntegration.
	for _, q := range []string{
		"Which document mentions opencode-channel-octo and what does it do?",
		"哪份文档提到了 opencode-channel-octo 以及它的职责是什么？",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentIntegration, IntentFromContext(ctx), q)
		require.False(t, DocumentLookup(ctx), q)
		require.Equal(t, []string{"opencode-channel-octo"}, RequiredRepositories(ctx), q)
	}

	// 20. Source path containing product name is not mistaken for a GitHub owner/repo target.
	productFile := WithContract(t.Context(), "请阅读 api/octo-business.ts")
	require.Equal(t, IntentSource, IntentFromContext(productFile))
	require.Empty(t, RequiredReleaseRepositories(productFile))
	RecordSourceRead(productFile, "Mininglamp-OSS/octo-rag")
	require.True(t, SourceReadObserved(productFile))
	require.False(t, NeedsEvidenceRetry(productFile, "该文件处理业务接口。"))

	// 21. Separate clause generic view on GitHub blob + release check requires both.
	viewBlobAndRelease := WithContract(t.Context(), "请查看 https://github.com/acme/app/blob/main/config.go，另外核实最新版本号")
	require.True(t, Requires(viewBlobAndRelease, IntentSource))
	require.True(t, Requires(viewBlobAndRelease, IntentRelease))

	// 22. Unnamed mention + independent English release follow-up keeps release tools available.
	unnamedFollowUp := WithContract(t.Context(), "Which document mentions Product X and when was its latest release?")
	require.Equal(t, IntentNone, IntentFromContext(unnamedFollowUp))
	require.False(t, DocumentLookup(unnamedFollowUp))

	// 23. Path/filename substrings ("examples/", "README.md") do not skew edit vs inspect intent.
	examplesPath := WithContract(t.Context(), "请打开 examples/main.go")
	require.Equal(t, IntentSource, IntentFromContext(examplesPath))
	readmeTranslate := WithToolScope(WithContract(t.Context(), "请将 README.md 中包含 config.go 示例的段落翻译成英文"), false, false)
	require.Equal(t, IntentNone, IntentFromContext(readmeTranslate))
	require.False(t, NeedsEvidenceRetry(readmeTranslate, "Translated paragraph."))
	require.Empty(t, FallbackReply(readmeTranslate))

	// 24. Explicit repo + line number requires IntentSource (cannot be satisfied by doc alone).
	repoLine := WithContract(t.Context(), "请核实 https://github.com/acme/app 的 Login 函数在第 20 行吗？")
	require.Equal(t, IntentSource, IntentFromContext(repoLine))
	RecordDocumentEvidence(repoLine)
	require.True(t, NeedsEvidenceRetry(repoLine, "在第 20 行。"))

	// 25. Translating symbol definitions on a named repo must not trigger IntentSource.
	for _, q := range []string{
		"请把 octo-web 的函数定义翻译成英文",
		"请把 octo-web 的接口定义翻译成英文",
	} {
		ctx := WithToolScope(WithContract(t.Context(), q), false, false)
		require.Equal(t, IntentNone, IntentFromContext(ctx), q)
		require.Empty(t, FallbackReply(ctx), q)
	}

	// 26. English implementation-location questions keep source_browse enabled (not DocumentLookup).
	for _, q := range []string{
		"Which file is login implemented in?",
		"Which file contains the implementation of Login?",
	} {
		ctx := WithContract(t.Context(), q)
		require.Equal(t, IntentNone, IntentFromContext(ctx), q)
		require.False(t, DocumentLookup(ctx), q)
	}
}

func TestWorkspaceAndScriptAuthoringNeverTriggerIntentSource(t *testing.T) {
	prompts := []string{
		// Exact production regression: build.py in bullet 1 + "正文" in bullet 3 must NEVER classify as IntentSource.
		"请结合当前知识库里关于「产品介绍」的资料，在沙箱中制作一份 8 页的高质量 HTML 演示文稿并交付成品：\n" +
			"1. 在 /workspace/slides/ 下拆分模块化文件（例如 styles.css、charts.js、data.json、slides-1-4.html、slides-5-8.html、build.py），多个独立文件请同轮并行写入；\n" +
			"2. 编写脚本拼装出最终可离线直接打开的完整单文件 /workspace/output/presentation.html（内嵌图表与样式，支持左右键翻页），运行校验脚本确认无报错且页面结构完整；\n" +
			"3. 将最终生成的 /workspace/output/presentation.html 直接交付给我，并在正文给出 8 页大纲摘要。",
		"在沙箱中编写 /workspace/analyze.py 处理这份表格并生成报表，最后在正文展示分析结论",
		"帮我写一个 report.sql 统计近 30 天数据，并把结果内容汇总到表格里",
		"生成一份包含 gen_deck.py 的工作区脚本制作 PPT 演示文稿，最后看看整体效果并在正文总结",
		"1. 参考 config.py 命名规范创建新目录\n2. 并在正文给出说明摘要",
	}
	for _, q := range prompts {
		ctx := WithToolScope(WithContract(t.Context(), q), false, false)
		require.Equal(t, IntentNone, Classify(q), q)
		require.Equal(t, IntentNone, IntentFromContext(ctx), q)
		require.False(t, Requires(ctx, IntentSource), q)
		require.False(t, NeedsEvidenceRetry(ctx, "已完成 8 页 HTML 演示文稿并给出大纲摘要。"), q)
		require.Empty(t, FallbackReply(ctx), q)
	}
	// Genuine source-inspection questions must still trigger IntentSource.
	for _, q := range []string{
		"请检查 main.go 源码中错误码 5002 怎么处理",
		"请查看 src/auth.go 中的登录逻辑",
		"请解释 main.go:42 的错误处理逻辑",
		"在沙箱复现前请先核实仓库源码中 internal/auth/login.go 的实现",
	} {
		require.Equal(t, IntentSource, Classify(q), q)
	}
}
