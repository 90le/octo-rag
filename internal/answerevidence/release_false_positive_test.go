package answerevidence

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBusinessVersionsDoNotRequireReleaseEvidence(t *testing.T) {
	for _, query := range []string{
		"请润色 v0.1 草稿", "更新到 v0.2", "把文档改成 v0.2 版本",
		"魔方2.0中都哪些平台有IP属地这个标签？", "版本升级后如何调整业务流程？",
		"以 v0.1 为当前版本，说明 v0.2 的更新内容", "比较 2.0 与旧版的标签覆盖范围",
	} {
		t.Run(query, func(t *testing.T) {
			ctx := WithContract(t.Context(), query)
			require.Equal(t, IntentNone, Classify(query))
			require.False(t, Requires(ctx, IntentRelease))
			require.False(t, ShouldHoldStreamingAnswer(ctx))
			require.False(t, NeedsEvidenceRetry(ctx, "v0.2 已补充标签说明。"))
			require.False(t, NeedsSynthesisFallback(ctx))
		})
	}
}

func TestExplicitRepositoryReleaseStillRequiresEvidence(t *testing.T) {
	const query = "https://github.com/org/repo 最新 release 版本是什么"
	ctx := WithContract(t.Context(), query)
	require.Equal(t, IntentRelease, Classify(query))
	require.True(t, Requires(ctx, IntentRelease))
	require.True(t, NeedsEvidenceRetry(ctx, "最新版本是 v0.2。"))
	require.True(t, NeedsSynthesisFallback(ctx))
}
