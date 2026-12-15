package answerevidence

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDocumentLookupDoesNotRequireSourceEvidence(t *testing.T) {
	for _, query := range []string{
		"提到竞品对比的是哪个文件？文件叫什么名字",
		"提到旧版指标（不是新版）的是哪个文件，文件叫什么名字？",
		"上面的回复来自哪个文件？",
		"这段回复来自哪一份文件？",
		"请给出资料出处和页码",
		"表格里那个字段来自哪份报告？",
		"文件中哪一页提到了最新版本支持导出？",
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
	require.Equal(t, IntentRelease, Classify("最新版更新了什么？标明文件名"))
	require.Equal(t, IntentIntegration, Classify("产品是否支持导出，列出文件名"))
	require.Equal(t, IntentIntegration, Classify("支持导出吗？列出文件名"))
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
