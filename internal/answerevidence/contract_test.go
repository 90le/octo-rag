package answerevidence

import (
	"context"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func releaseFact(repository, tag string, checkedAt time.Time) ReleaseFact {
	return ReleaseFact{
		Repository: repository,
		TagName:    tag,
		URL:        "https://github.com/" + repository + "/releases/tag/" + url.PathEscape(tag),
		CheckedAt:  checkedAt,
	}
}

func TestClassifyKeepsSourceFactsSeparateFromReleaseQuestions(t *testing.T) {
	cases := []struct {
		query string
		want  Intent
	}{
		{"main.go 的 apiSecretsForRequest 在哪个文件、如何实现？", IntentSource},
		{"octo-android 最新版本更新了什么？", IntentRelease},
		{"Octo 安卓版本是多少？", IntentRelease},
		{"Octo 支持 Codex 接入 IM Bot 吗？", IntentNone},
		{"codex-channel-octo、cc-channel-octo 和 hermes-channel-octo 项目是干嘛的？", IntentIntegration},
		{"https://github.com/example/demo 最新版本是否支持新的 IM 接入？", IntentRelease},
		{"帮我解释一下知识库", IntentNone},
		{"这个类明天怎么安排？", IntentNone},
		{"这个方法先讨论一下", IntentNone},
		{"octo-android 最新版本的源码里这个函数如何实现？", IntentSource},
		{"知识发布流程是什么？", IntentNone},
		{"在 Node.js 环境如何安装 Octo CLI？请根据知识库回答并给出来源。", IntentNone},
		{"Vue.js 安装方式是什么？", IntentNone},
		{"请读取 src/index.js 文件中的源码实现。", IntentSource},
		{"请给出固定版本来源。", IntentNone},
		{"请结合 octo-android 和 octo-web 两个仓库的 README／源码给固定版本来源。", IntentSource},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			require.Equal(t, tc.want, Classify(tc.query))
		})
	}
}

func TestChannelRepositoryNameDoesNotTurnReleaseQuestionIntoIntegration(t *testing.T) {
	query := "请分别核对 Mininglamp-OSS/octo-android 与 Mininglamp-OSS/codex-channel-octo 的最新稳定 GitHub Release。只说明可核验版本；不要推断更新内容。"
	ctx := WithContract(context.Background(), query)
	require.True(t, Requires(ctx, IntentRelease))
	require.False(t, Requires(ctx, IntentIntegration), "a repository name is not a support or integration question")
	require.False(t, Requires(ctx, IntentSource))
	require.Equal(t, []string{"mininglamp-oss/codex-channel-octo", "mininglamp-oss/octo-android"}, RequiredReleaseRepositories(ctx))

	RecordReleaseFact(ctx, releaseFact("Mininglamp-OSS/octo-android", "v1.3.7", time.Date(2026, time.September, 28, 8, 30, 0, 0, time.UTC)))
	partial := FallbackReply(ctx)
	require.Contains(t, partial, "v1.3.7")
	require.Contains(t, partial, "codex-channel-octo")
	require.Contains(t, partial, "未核验")

	compound := WithContract(context.Background(), "codex-channel-octo 最新版本是否支持原生 IM 接入？")
	require.True(t, Requires(compound, IntentRelease))
	require.True(t, Requires(compound, IntentIntegration), "an actual support question still needs integration evidence")
}

func TestFixedRevisionCitationDoesNotBecomeLatestReleaseRequest(t *testing.T) {
	query := "在 Node.js 如何安装 Octo CLI？openclaw-channel-octo 如何接收 Octo 消息，基础 IM 接入是否依赖 CLI？请分别核对两个仓库的 README／源码后给出固定版本来源。"
	ctx := WithContract(context.Background(), query)
	require.True(t, Requires(ctx, IntentSource))
	require.True(t, Requires(ctx, IntentIntegration))
	require.False(t, Requires(ctx, IntentRelease), "a pinned source citation is not a request for the latest published release")
	require.NotContains(t, Prompt(ctx), "github_release_lookup")
}

func TestBoundedNamedRepositorySearchAndReadCanAnswerIntegration(t *testing.T) {
	query := "在 Node.js 如何安装 Octo CLI？openclaw-channel-octo 如何接收 Octo 消息，基础 IM 接入是否依赖 CLI？请分别核对两个仓库的 README／源码后给出固定版本来源。"
	ctx := WithContract(context.Background(), query)
	require.True(t, Requires(ctx, IntentSource))
	require.True(t, Requires(ctx, IntentIntegration))
	require.False(t, Requires(ctx, IntentRelease))
	require.Equal(t, []string{"openclaw-channel-octo"}, RequiredRepositories(ctx))

	// A large repository may hit its per-source search limit even after the
	// relevant README was found. Incompleteness cannot prove absence, but a
	// trusted read of that repository's actual file can support an answer.
	RecordSourceSearch(ctx, false, true, "Mininglamp-OSS/openclaw-channel-octo")
	require.False(t, SourceSearchComplete(ctx))
	require.False(t, IntegrationEvidenceObserved(ctx), "search alone never proves a source fact")
	RecordSourceRead(ctx, "Mininglamp-OSS/openclaw-channel-octo")
	require.True(t, IntegrationEvidenceObserved(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "基础 IM 接入使用插件 WebSocket，不依赖 CLI。"))
	require.False(t, NeedsSynthesisFallback(ctx))

	zeroHit := WithContract(context.Background(), query)
	RecordSourceSearch(zeroHit, false, false, "Mininglamp-OSS/openclaw-channel-octo")
	require.False(t, IntegrationEvidenceObserved(zeroHit))
	require.True(t, NeedsSynthesisFallback(zeroHit), "an incomplete search without a read still cannot support an answer")

	globalPage := WithContract(context.Background(), query)
	RecordSourceSearch(globalPage, false, true) // a filtered global page has no per-repository audit
	RecordSourceRead(globalPage, "Mininglamp-OSS/openclaw-channel-octo")
	require.False(t, IntegrationEvidenceObserved(globalPage), "a global page cannot stand in for a scoped repository search")
}

func TestScopedZeroHitDoesNotProveGlobalIntegrationAbsence(t *testing.T) {
	ctx := WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	RecordSourceSearch(ctx, true, false, "Mininglamp-OSS/one-repository")
	require.False(t, SourceSearchComplete(ctx), "one repository is not the whole authorized catalog")
	require.True(t, NeedsEvidenceRetry(ctx, "当前授权资料无法确认是否支持。"))
	RecordSourceSearch(ctx, true, false) // exhaustive authorized global search
	require.True(t, SourceSearchComplete(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "当前授权资料无法确认是否支持。"))
}

func TestNamedRepositorySearchAndReadMustHaveSameOwner(t *testing.T) {
	ctx := WithContract(context.Background(), "openclaw-channel-octo 如何接收消息？")
	RecordSourceSearch(ctx, false, true, "OtherOrg/openclaw-channel-octo")
	RecordSourceRead(ctx, "Mininglamp-OSS/openclaw-channel-octo")
	require.False(t, IntegrationEvidenceObserved(ctx), "matching repository leaves from different owners are not one source")
	require.Equal(t, []string{"openclaw-channel-octo"}, MissingRequiredRepositories(ctx), "retry must name the still-unverified project")
	RecordSourceSearch(ctx, false, true, "Mininglamp-OSS/openclaw-channel-octo")
	require.True(t, IntegrationEvidenceObserved(ctx))
	require.Empty(t, MissingRequiredRepositories(ctx))
}

func TestNamedChannelRepositoryPreservesExplicitOwner(t *testing.T) {
	ctx := WithContract(context.Background(), "OtherOrg/openclaw-channel-octo 如何接收消息？")
	require.Equal(t, []string{"otherorg/openclaw-channel-octo"}, RequiredRepositories(ctx))
	RecordSourceSearch(ctx, false, true, "Mininglamp-OSS/openclaw-channel-octo")
	RecordSourceRead(ctx, "Mininglamp-OSS/openclaw-channel-octo")
	require.False(t, IntegrationEvidenceObserved(ctx), "another owner's repo cannot satisfy the user's explicit owner")
	require.Equal(t, []string{"otherorg/openclaw-channel-octo"}, MissingRequiredRepositories(ctx))
	RecordSourceSearch(ctx, false, true, "OtherOrg/openclaw-channel-octo")
	RecordSourceRead(ctx, "OtherOrg/openclaw-channel-octo")
	require.True(t, IntegrationEvidenceObserved(ctx))
}

func TestRuntimeNameDoesNotForceSourceOnlyFallback(t *testing.T) {
	query := "在 Node.js 环境如何安装 Octo CLI？请根据知识库回答并给出来源。"
	ctx := WithContract(context.Background(), query)
	require.Equal(t, IntentNone, IntentFromContext(ctx))
	require.False(t, Requires(ctx, IntentSource))
	require.False(t, ShouldHoldStreamingAnswer(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "npm install -g @mininglamp-oss/octo-cli"))
	require.Empty(t, FallbackReply(ctx))
}

func TestExplicitSourceRetainsReleaseWithoutNamedRepository(t *testing.T) {
	for _, query := range []string{
		"请核实最新版本的 main.go 里登录函数如何实现？",
		"用 source_browse 查最新版本的实现",
	} {
		t.Run(query, func(t *testing.T) {
			ctx := WithContract(t.Context(), query)
			require.Equal(t, needSource|needRelease, classifyNeeds(query))
			require.Empty(t, RequiredReleaseRepositories(ctx))
			RecordSourceRead(ctx, "example/app")
			require.True(t, NeedsEvidenceRetry(ctx, "最新版就是这样实现的。"))
			RecordReleaseEvidence(ctx, "example/app")
			require.True(t, NeedsSynthesisFallback(ctx), "the tag and snapshot have not been aligned")
			require.Contains(t, FallbackReply(ctx), "发布标签对应的提交")
		})
	}
}

func TestCompoundReleaseAndSourceRequireBothTrustedProofs(t *testing.T) {
	ctx := WithContract(context.Background(), "octo-android 最新版本的源码如何实现？")
	require.Equal(t, IntentSource, IntentFromContext(ctx), "the legacy primary route remains source")
	require.True(t, Requires(ctx, IntentSource))
	require.True(t, Requires(ctx, IntentRelease))
	require.False(t, Requires(ctx, IntentIntegration))
	require.Contains(t, Prompt(ctx), "source_browse")
	require.Contains(t, Prompt(ctx), "github_release_lookup")
	require.True(t, ShouldHoldStreamingAnswer(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "最新版通过该函数实现。"))
	for n := 0; n < 4; n++ {
		require.True(t, CanRetryEvidence(ctx), "compound catalog/reader pairs need a bounded retry budget")
	}
	require.False(t, CanRetryEvidence(ctx))

	RecordSourceRead(ctx, "ExampleOrg/octo-android")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版通过该函数实现。"), "source alone cannot prove which release is latest")
	require.False(t, AllowsMissingIssue(ctx))
	require.Contains(t, RetryNudge(ctx), "发布记录")
	RecordReleaseLookup(ctx)
	require.True(t, NeedsEvidenceRetry(ctx, "当前无法确认最新版，但源码如此实现。"), "a lookup without release provenance is not enough")
	require.Contains(t, FallbackReply(ctx), "发布记录")

	RecordReleaseEvidence(ctx, "ExampleOrg/octo-android")
	require.True(t, sameRepositoryEvidenceObserved(ctx), "full repository identities can be joined without confusing owners")
	require.True(t, ShouldHoldStreamingAnswer(ctx), "same repository does not prove the release tag matches the snapshot commit")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版通过该函数实现。"))
	require.False(t, CanRetryEvidence(ctx), "the existing tools cannot resolve a release tag to the read snapshot commit")
	require.True(t, NeedsSynthesisFallback(ctx))
	require.False(t, AllowsMissingIssue(ctx))
	require.Contains(t, FallbackReply(ctx), "发布标签对应的提交")
}

func TestMultipleNamedReleaseTargetsRequireEachRepository(t *testing.T) {
	ctx := WithContract(context.Background(), "Octo 安卓最新版本、Web 最新版本分别更新了什么？")
	require.Equal(t, []string{"octo-android", "octo-web"}, RequiredReleaseRepositories(ctx))
	RecordReleaseLookup(ctx, "Mininglamp-OSS/octo-android")
	RecordReleaseEvidence(ctx, "Mininglamp-OSS/octo-android")
	require.Equal(t, []string{"mininglamp-oss/octo-android"}, ObservedReleaseRepositories(ctx))
	require.Equal(t, []string{"mininglamp-oss/octo-android"}, ObservedReleaseLookupRepositories(ctx))
	require.Equal(t, []string{"octo-web"}, MissingReleaseRepositories(ctx))
	require.False(t, ReleaseEvidenceObserved(ctx), "one verified release cannot authorize claims about both products")
	require.True(t, ShouldHoldStreamingAnswer(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "安卓和 Web 的最新版本都是 v1。"))
	require.Contains(t, FallbackReply(ctx), "octo-web")

	RecordReleaseEvidence(ctx, "Mininglamp-OSS/octo-web")
	require.Empty(t, MissingReleaseRepositories(ctx))
	require.True(t, ReleaseEvidenceObserved(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "两个项目各自的发布记录已核验。"))
}

func TestPartialReleaseFallbackReportsOnlyTurnLocalVerifiedTags(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 28, 4, 5, 6, 0, time.UTC)
	ctx := WithContract(context.Background(), "Alpha/octo-android、Beta/octo-web 最新版本分别更新了什么？")
	require.True(t, RecordReleaseFact(ctx, releaseFact("Alpha/octo-android", "v2.3.4", checkedAt)))
	RecordReleaseLookup(ctx, "Alpha/octo-android")
	require.True(t, ShouldHoldStreamingAnswer(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "两个项目都发布了新功能。"))
	require.True(t, NeedsEvidenceRetry(ctx, "无法确认最新版本"), "a generic unknown must not discard verified per-repository facts")
	require.False(t, AllowsMissingIssue(ctx))
	reply := FallbackReply(ctx)
	require.Contains(t, reply, "alpha/octo-android")
	require.Contains(t, reply, "v2.3.4")
	require.Contains(t, reply, checkedAt.Format(time.RFC3339))
	require.Contains(t, reply, "[官方 Release](<https://github.com/alpha/octo-android/releases/tag/v2.3.4>)")
	require.Contains(t, reply, "beta/octo-web：本轮未取得")
	require.Contains(t, reply, "未核验更新内容")
	require.NotContains(t, reply, "beta/octo-web：没有发布")

	english := WithContract(context.Background(), "What are the latest releases for Alpha/octo-android and Beta/octo-web?")
	require.True(t, RecordReleaseFact(english, releaseFact("Alpha/octo-android", "v2.3.4", checkedAt)))
	reply = FallbackReply(english)
	require.Contains(t, reply, "as of 2026-09-28T04:05:06Z")
	require.Contains(t, reply, "beta/octo-web: no verifiable")
	require.Contains(t, reply, "Changes, publication dates and source implementation were not verified")
}

func TestMultiTargetReleaseCannotUseOneLookupForGenericUnknown(t *testing.T) {
	ctx := WithContract(context.Background(), "Octo 安卓最新版本、Web 最新版本分别是什么？")
	RecordReleaseLookup(ctx, "Alpha/octo-android")
	require.True(t, ReleaseLookupObserved(ctx))
	require.Equal(t, []string{"octo-android", "octo-web"}, MissingReleaseRepositories(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "无法确认最新版本"), "one lookup cannot discharge the other target")
	require.Contains(t, FallbackReply(ctx), "octo-android、octo-web")

	single := WithContract(context.Background(), "Octo 安卓最新版本是什么？")
	RecordReleaseLookup(single, "Alpha/octo-android")
	require.False(t, NeedsEvidenceRetry(single, "无法确认最新版本"), "single-target safe unknown keeps its existing behaviour")
}

func TestPartialReleaseRequiresUniqueOwnerlessResolution(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 28, 4, 5, 6, 0, time.UTC)
	ctx := WithContract(context.Background(), "Octo 安卓最新版本、Web 最新版本分别是什么？")
	require.True(t, RecordReleaseFact(ctx, releaseFact("Alpha/octo-android", "v1", checkedAt)))
	require.NotContains(t, FallbackReply(ctx), "v1", "a matching leaf alone cannot identify an ownerless target")
	RecordReleaseTargetResolution(ctx, "octo-android", "Alpha/octo-android")
	require.Contains(t, FallbackReply(ctx), "v1")
	RecordReleaseTargetResolution(ctx, "octo-android", "Beta/octo-android")
	require.NotContains(t, FallbackReply(ctx), "v1", "conflicting authorized owners remain ambiguous")
	require.Equal(t, []string{"octo-android", "octo-web"}, MissingReleaseRepositories(ctx))
}

func TestPartialReleaseConflictingTagsAndUnsafeMarkdownStayUnverified(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 28, 4, 5, 6, 0, time.UTC)
	ctx := WithContract(context.Background(), "Alpha/octo-android、Beta/octo-web 最新版本是什么？")
	require.True(t, RecordReleaseFact(ctx, releaseFact("Alpha/octo-android", "v1", checkedAt)))
	require.False(t, RecordReleaseFact(ctx, releaseFact("Alpha/octo-android", "v2", checkedAt)))
	tag := "v3](https://evil.example)<script>"
	require.True(t, RecordReleaseFact(ctx, releaseFact("Beta/octo-web", tag, checkedAt)))
	reply := FallbackReply(ctx)
	require.Contains(t, reply, "beta/octo-web")
	require.Contains(t, reply, "alpha/octo-android：本轮未取得")
	require.NotContains(t, reply, "标签为「v1")
	require.NotContains(t, reply, "标签为「v2")
	require.Contains(t, reply, "\\]")
	require.Contains(t, reply, "&lt;script&gt;")
	require.NotContains(t, reply, "<script>")
	require.NotContains(t, reply, "[官方 Release](<https://evil.example")

	invalid := WithContract(context.Background(), "Alpha/octo-android、Beta/octo-web 最新版本是什么？")
	forged := releaseFact("Alpha/octo-android", "v9", checkedAt)
	forged.URL = "https://evil.example/phishing"
	require.False(t, RecordReleaseFact(invalid, forged))
	require.NotContains(t, FallbackReply(invalid), "v9")
}

func TestPartialReleaseNeverUnlocksLatestSourceImplementation(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 28, 4, 5, 6, 0, time.UTC)
	ctx := WithContract(context.Background(), "Alpha/octo-android、Beta/octo-web 最新版本的源码如何实现？")
	require.True(t, Requires(ctx, IntentSource))
	require.True(t, Requires(ctx, IntentRelease))
	require.True(t, RecordReleaseFact(ctx, releaseFact("Alpha/octo-android", "v2.3.4", checkedAt)))
	RecordSourceRead(ctx, "Alpha/octo-android")
	reply := FallbackReply(ctx)
	require.NotContains(t, reply, "v2.3.4")
	require.True(t, NeedsSynthesisFallback(ctx))
	require.False(t, AllowsMissingIssue(ctx))
}

func TestExplicitGitHubRepositoryURLKeepsOwnerForRootAndDeepLinks(t *testing.T) {
	ctx := WithContract(context.Background(), "https://github.com/ExampleOrg/any-repo 最新版本是多少？")
	require.Equal(t, []string{"exampleorg/any-repo"}, RequiredReleaseRepositories(ctx))
	bare := WithContract(context.Background(), "ExampleOrg/any-repo 最新版本是多少？")
	require.Empty(t, RequiredReleaseRepositories(bare), "a bare path may be a file path")
	path := WithContract(context.Background(), "https://github.com/ExampleOrg/any-repo/blob/main/file.go 最新版本是多少？")
	require.Equal(t, []string{"exampleorg/any-repo"}, RequiredReleaseRepositories(path))
	require.True(t, Requires(path, IntentRelease))
	require.False(t, Requires(path, IntentSource))

	octoPath := WithContract(context.Background(), "https://github.com/Alpha/octo-web/blob/main/README.md 这个 Web 仓库的最新版本是什么？")
	require.Equal(t, []string{"alpha/octo-web"}, RequiredReleaseRepositories(octoPath), "the Web alias must not erase the explicit owner")
	RecordReleaseEvidence(octoPath, "Beta/octo-web")
	require.Equal(t, []string{"alpha/octo-web"}, MissingReleaseRepositories(octoPath))
	require.False(t, ReleaseEvidenceObserved(octoPath))

	octoQuery := WithContract(context.Background(), "https://github.com/Alpha/octo-web?tab=readme 这个 Web 仓库的最新版本是什么？")
	require.Equal(t, []string{"alpha/octo-web"}, RequiredReleaseRepositories(octoQuery))
	octoFragment := WithContract(context.Background(), "https://github.com/Alpha/octo-web#readme 这个 Web 仓库的最新版本是什么？")
	require.Equal(t, []string{"alpha/octo-web"}, RequiredReleaseRepositories(octoFragment))
}

func TestExplicitReleaseOwnersCannotBorrowSameNamedRepository(t *testing.T) {
	ctx := WithContract(context.Background(), "Alpha/octo-web 和 Beta/octo-web 的最新版本分别是什么？")
	require.Equal(t, []string{"alpha/octo-web", "beta/octo-web"}, RequiredReleaseRepositories(ctx))
	RecordReleaseEvidence(ctx, "Alpha/octo-web", "OtherOrg/octo-web")
	require.Equal(t, []string{"beta/octo-web"}, MissingReleaseRepositories(ctx))
	require.False(t, ReleaseEvidenceObserved(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "两个仓库都是 v1。"))
	RecordReleaseEvidence(ctx, "Beta/octo-web")
	require.True(t, ReleaseEvidenceObserved(ctx))

	single := WithContract(context.Background(), "Beta/octo-web 最新版本是什么？")
	require.Equal(t, []string{"beta/octo-web"}, RequiredReleaseRepositories(single))
	RecordReleaseEvidence(single, "Alpha/octo-web")
	require.False(t, ReleaseEvidenceObserved(single), "an explicitly named owner is part of even a single release obligation")
}

func TestCompoundSourceAndReleaseRejectDifferentRepositories(t *testing.T) {
	ctx := WithContract(context.Background(), "octo-android 最新版本的源码如何实现？")
	RecordSourceRead(ctx, "OtherOrg/octo-android")
	RecordReleaseEvidence(ctx, "ExampleOrg/octo-android")
	require.False(t, sameRepositoryEvidenceObserved(ctx), "same leaf under a different owner is not the same repository")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版源码如此实现。"))
	require.False(t, CanRetryEvidence(ctx), "repeating unchanged source/release calls cannot repair an unsupported association")
	require.Contains(t, FallbackReply(ctx), "不同仓库")
}

func TestCompoundReleaseLookupWithoutStableProvenanceStopsPointlessRetries(t *testing.T) {
	ctx := WithContract(context.Background(), "octo-android 最新版本的源码如何实现？")
	RecordSourceRead(ctx, "ExampleOrg/octo-android")
	RecordReleaseLookup(ctx)
	require.True(t, NeedsEvidenceRetry(ctx, "该源码是最新版实现。"))
	require.False(t, CanRetryEvidence(ctx), "trusted latest endpoint already ran; do not spend four rounds repeating it")
	require.Contains(t, FallbackReply(ctx), "已查询官方最新发布来源")
	require.Contains(t, FallbackReply(ctx), "未取得可核验的稳定发布记录")
	require.NotContains(t, FallbackReply(ctx), "没有发布版本")

	unqueried := WithContract(context.Background(), "octo-android 最新版本的源码如何实现？")
	RecordSourceRead(unqueried, "ExampleOrg/octo-android")
	require.NotContains(t, FallbackReply(unqueried), "已查询官方最新发布来源")

	missingSource := WithContract(context.Background(), "octo-android 最新版本的源码如何实现？")
	RecordReleaseLookup(missingSource)
	require.True(t, CanRetryEvidence(missingSource))
	require.True(t, CanRetryEvidence(missingSource))
	require.False(t, CanRetryEvidence(missingSource), "only one search/read pair remains after a failed latest lookup")
}

func TestKnowledgePublicationWorkflowDoesNotRequireGitHubRelease(t *testing.T) {
	query := "知识发布流程是什么？"
	ctx := WithContract(context.Background(), query)
	require.Equal(t, IntentNone, IntentFromContext(ctx))
	require.False(t, Requires(ctx, IntentRelease))
	require.Empty(t, Prompt(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "知识草稿需要审核后发布。"))
	// A later GROUP.md or quoted message is model context, not this turn's
	// question. It cannot introduce a release requirement retroactively.
	again := WithContract(ctx, query+"\nGROUP.md：octo-web 最新版本请核对发布记录。")
	require.Same(t, ctx, again)
	require.False(t, Requires(again, IntentRelease))
}

func TestCompoundReleaseAndIntegrationRequireIndependentProofs(t *testing.T) {
	ctx := WithContract(context.Background(), "https://github.com/example/demo 最新版本是否支持新的 IM 接入？")
	require.Equal(t, IntentRelease, IntentFromContext(ctx))
	require.True(t, Requires(ctx, IntentRelease))
	require.True(t, Requires(ctx, IntentIntegration))
	RecordReleaseEvidence(ctx, "example/demo")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版本支持该接入。"), "a release tag is not proof of support")
	RecordDocumentEvidence(ctx)
	require.False(t, NeedsEvidenceRetry(ctx, "最新版本支持该接入。"))
}

func TestWithContractPreservesExistingTurnState(t *testing.T) {
	ctx := WithContract(context.Background(), "octo-android 最新版本更新了什么？")
	RecordReleaseLookup(ctx)

	// A later generic transport wrapper must not replace an ingress-created
	// release contract with IntentNone or discard its recorded lookup state.
	again := WithContract(ctx, "你好")
	require.Equal(t, IntentRelease, IntentFromContext(again))
	require.True(t, ReleaseLookupObserved(again))
	RecordReleaseEvidence(again, "ExampleOrg/octo-android")
	require.True(t, ReleaseEvidenceObserved(ctx), "both contexts must address the same turn state")
}

func TestWithContractLocksOrdinaryQuestionBeforeModelOnlyContext(t *testing.T) {
	original := "Octo 和 Loop 的关系是什么？"
	// GROUP.md and quoted messages help the model interpret the conversation,
	// but their release/source vocabulary is not part of the user's question.
	for _, tc := range []struct {
		name       string
		modelQuery string
		misIntent  Intent
	}{
		{"release rules", original + "\n\nGROUP.md：版本、发布问题请核对证据。\n引用：octo-web 最新版是多少？", IntentRelease},
		{"old group rule", original + "\n\nGROUP.md：联系人仅作指引；octo-android 版本发布问题请核对资料，不主动通知或催办。", IntentRelease},
		{"source rules", original + "\n\nGROUP.md：源码问题请读取 main.go 文件和行号。", IntentSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithContract(context.Background(), original)
			require.NotNil(t, stateFrom(ctx), "IntentNone must be recorded as a classified turn")
			require.Zero(t, stateFrom(ctx).needs)
			require.Equal(t, IntentNone, IntentFromContext(ctx))
			require.Equal(t, tc.misIntent, Classify(tc.modelQuery), "regression requires a genuinely misleading model query")
			again := WithContract(ctx, tc.modelQuery)
			require.Same(t, ctx, again, "a later engine wrapper must retain the ordinary turn marker")
			require.Equal(t, IntentNone, IntentFromContext(again))
			require.Empty(t, Prompt(again))
			require.False(t, ShouldHoldStreamingAnswer(again))
			require.False(t, NeedsEvidenceRetry(again, "Loop 是 Octo 平台的项目协作模块。"))
			require.False(t, NeedsSynthesisFallback(again))
			require.False(t, CanRetryEvidence(again), "ordinary questions must not acquire an evidence nudge budget")
			require.Empty(t, FallbackReply(again))
		})
	}
}

func TestSourceContractRequiresReadAndProducesLocalizedFallback(t *testing.T) {
	ctx := WithContract(context.Background(), "main.go 里这个函数的源码怎么实现？")
	require.Equal(t, IntentSource, IntentFromContext(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "它会读取配置并发送请求。"))
	require.True(t, NeedsSynthesisFallback(ctx))
	require.False(t, AllowsMissingIssue(ctx))
	require.Contains(t, Prompt(ctx), "source_browse")
	require.Contains(t, FallbackReply(ctx), "可核验的源码")

	RecordSourceRead(ctx)
	require.True(t, SourceReadObserved(ctx))
	require.True(t, VerifiedEvidenceObserved(ctx))
	require.False(t, ShouldHoldStreamingAnswer(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "它会读取配置并发送请求。"))
	require.False(t, NeedsSynthesisFallback(ctx))
	require.True(t, AllowsMissingIssue(ctx))
}

func TestReleaseContractRequiresReleaseProvenance(t *testing.T) {
	ctx := WithContract(context.Background(), "octo-android 最新版本更新了什么？")
	require.Equal(t, IntentRelease, IntentFromContext(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx), "latest release content must not stream optimistically")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版本是 1.2.3，更新了登录。"))
	require.True(t, NeedsEvidenceRetry(ctx, "v1.2.3"), "a bare tag is still a release conclusion")
	require.True(t, NeedsEvidenceRetry(ctx, "目前没有发布版本。"), "a negative release conclusion also needs provenance")
	require.True(t, NeedsEvidenceRetry(ctx, "当前材料无法确认最新版本。"), "an explicit unknown cannot bypass the official latest-release lookup")
	require.True(t, NeedsEvidenceRetry(ctx, "当前材料无法确认最新版本，但最新版本是 1.2.3。"), "an uncertainty prefix cannot excuse a Chinese release conclusion")
	require.True(t, NeedsEvidenceRetry(ctx, "I cannot confirm the latest version, but the current version is 1.2.3."), "an uncertainty prefix cannot excuse an English release conclusion")
	require.True(t, NeedsSynthesisFallback(ctx))
	require.False(t, AllowsMissingIssue(ctx))
	require.Contains(t, Prompt(ctx), "可信发布查询")
	require.Contains(t, FallbackReply(ctx), "可核验的发布记录")

	RecordDocumentEvidence(ctx)
	require.True(t, VerifiedEvidenceObserved(ctx))
	require.False(t, ReleaseEvidenceObserved(ctx), "a document hit cannot establish the latest release")
	require.True(t, ShouldHoldStreamingAnswer(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "最新版本是 1.2.3。"))

	RecordReleaseLookup(ctx)
	require.True(t, ReleaseLookupObserved(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "当前材料无法确认最新版本。"), "an explicit unknown is safe only after the official latest endpoint ran")

	RecordReleaseEvidence(ctx, "ExampleOrg/octo-android")
	require.True(t, ReleaseEvidenceObserved(ctx))
	require.False(t, ShouldHoldStreamingAnswer(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "最新版本是 1.2.3。"))
	require.False(t, NeedsSynthesisFallback(ctx))
	require.True(t, AllowsMissingIssue(ctx))
}

func TestIntegrationContractAllowsActualDocumentEvidenceButNotSearchOnly(t *testing.T) {
	ctx := WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	require.Equal(t, IntentIntegration, IntentFromContext(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx), "integration content must not stream optimistically")
	require.True(t, NeedsEvidenceRetry(ctx, "Claude 支持原生接入。"))
	require.True(t, NeedsEvidenceRetry(ctx, "Claude 不支持原生接入。"))
	require.True(t, NeedsEvidenceRetry(ctx, "可以。"), "a terse affirmative is still an integration conclusion")
	require.True(t, NeedsEvidenceRetry(ctx, "不可以。"), "a terse negative is still an integration conclusion")
	require.True(t, NeedsEvidenceRetry(ctx, "当前授权资料无法确认是否支持。"), "an explicit unknown cannot bypass source search")
	require.True(t, NeedsEvidenceRetry(ctx, "当前授权资料无法确认是否支持，但 Claude 支持原生接入。"), "an uncertainty prefix cannot excuse a Chinese integration conclusion")
	require.True(t, NeedsEvidenceRetry(ctx, "I cannot confirm support, but Claude supports native Octo IM integration."), "an uncertainty prefix cannot excuse an English integration conclusion")
	require.True(t, NeedsSynthesisFallback(ctx))
	require.False(t, AllowsMissingIssue(ctx))
	require.Contains(t, Prompt(ctx), "无论结论是“支持”还是“不支持”")
	require.Contains(t, FallbackReply(ctx), "源码")

	RecordReleaseEvidence(ctx, "other/plugin")
	require.False(t, ReleaseEvidenceObserved(ctx), "a different repository cannot satisfy this repository's lookup")
	RecordReleaseEvidence(ctx, "example/plugin")
	require.True(t, ReleaseEvidenceObserved(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx), "a release tag cannot establish an integration")
	require.True(t, NeedsEvidenceRetry(ctx, "Claude 支持原生接入。"))

	RecordDocumentEvidence(ctx)
	require.True(t, DocumentOrSourceEvidenceObserved(ctx))
	require.True(t, IntegrationEvidenceObserved(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx), "the two release owners still require attribution review")
	require.False(t, NeedsEvidenceRetry(ctx, "Claude 支持原生接入。"))
	require.False(t, NeedsEvidenceRetry(ctx, "Claude 不支持原生接入。"))
	require.False(t, NeedsSynthesisFallback(ctx))
	require.True(t, AllowsMissingIssue(ctx))

	zeroHitCtx := WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	RecordSourceSearch(zeroHitCtx, true, false)
	require.False(t, IntegrationEvidenceObserved(zeroHitCtx))
	require.False(t, NeedsEvidenceRetry(zeroHitCtx, "当前授权资料无法确认是否支持。"), "only a complete zero-hit source search may support an explicit unknown")
	require.True(t, ShouldHoldStreamingAnswer(zeroHitCtx))
	require.True(t, NeedsSynthesisFallback(zeroHitCtx))
	require.False(t, AllowsMissingIssue(zeroHitCtx), "search-only must not create a knowledge gap")

	incompleteCtx := WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	RecordSourceSearch(incompleteCtx, false, false)
	require.True(t, NeedsEvidenceRetry(incompleteCtx, "当前授权资料无法确认是否支持。"), "a capped or timed-out search is not exhaustive")
}

func TestEvidenceRetryIsBounded(t *testing.T) {
	ctx := WithContract(context.Background(), "main.go 里这个函数怎么实现？")
	require.True(t, CanRetryEvidence(ctx))
	require.False(t, CanRetryEvidence(ctx))
}

func TestNamedChannelProjectsNeedIndividualSourceReads(t *testing.T) {
	ctx := WithContract(context.Background(), "codex-channel-octo、cc-channel-octo 和 hermes-channel-octo 项目是干嘛的？")
	require.Equal(t, []string{"cc-channel-octo", "codex-channel-octo", "hermes-channel-octo"}, RequiredRepositories(ctx))
	RecordSourceSearch(ctx, true, true, "Mininglamp-OSS/codex-channel-octo")
	RecordSourceRead(ctx, "Mininglamp-OSS/codex-channel-octo")
	RecordSourceSearch(ctx, false, true, "Mininglamp-OSS/cc-channel-octo")
	RecordSourceRead(ctx, "Mininglamp-OSS/cc-channel-octo")
	require.False(t, IntegrationEvidenceObserved(ctx))
	require.Equal(t, []string{"hermes-channel-octo"}, MissingRequiredRepositories(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "当前授权资料无法确认是否支持。"), "a single unread named project cannot be hidden behind an uncertainty answer")

	RecordSourceSearch(ctx, false, true, "Mininglamp-OSS/hermes-channel-octo")
	RecordSourceRead(ctx, "Mininglamp-OSS/hermes-channel-octo")
	require.True(t, IntegrationEvidenceObserved(ctx))
	require.Empty(t, MissingRequiredRepositories(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx), "even complete multi-repository evidence needs final attribution review before streaming")
}

func TestStreamingHoldsExplicitAndObservedMultiRepositoryTurns(t *testing.T) {
	explicit := WithContract(context.Background(), "codex-channel-octo 与 cc-channel-octo 如何接入？")
	require.Len(t, RequiredRepositories(explicit), 2)
	require.True(t, ShouldHoldStreamingAnswer(explicit), "explicitly named repositories must hold before the first read")
	for _, repository := range []string{"Mininglamp-OSS/codex-channel-octo", "Mininglamp-OSS/cc-channel-octo"} {
		RecordSourceSearch(explicit, true, true, repository)
		RecordSourceRead(explicit, repository)
	}
	require.True(t, IntegrationEvidenceObserved(explicit))
	require.False(t, NeedsEvidenceRetry(explicit, "两个项目各自接入 Octo。"), "evidence is present; only the stream waits for final attribution")
	require.True(t, ShouldHoldStreamingAnswer(explicit))

	ordinary := WithContract(context.Background(), "比较这两套方案的差异。")
	require.Equal(t, IntentNone, IntentFromContext(ordinary), "ordinary turns must keep their existing intent boundary")
	require.False(t, ShouldHoldStreamingAnswer(ordinary))
	RecordSourceToolUse(ordinary)
	require.True(t, ShouldHoldStreamingAnswer(ordinary))
	RecordDocumentEvidence(ordinary)
	require.False(t, ShouldHoldStreamingAnswer(ordinary))
	RecordSourceRead(ordinary, "Mininglamp-OSS/codex-channel-octo")
	require.False(t, ShouldHoldStreamingAnswer(ordinary), "one observed repository is not a cross-repository answer")
	RecordSourceRead(ordinary, "github.com/Mininglamp-OSS/codex-channel-octo")
	require.False(t, ShouldHoldStreamingAnswer(ordinary), "one GitHub repository written two ways must count once")
	RecordSourceRead(ordinary, "codex-channel-octo")
	require.False(t, ShouldHoldStreamingAnswer(ordinary), "an ownerless label is not a canonical repository")
	RecordSourceRead(ordinary, "Mininglamp-OSS/cc-channel-octo")
	require.True(t, ShouldHoldStreamingAnswer(ordinary), "actual reads of two canonical repositories hold any turn")
	require.Empty(t, Prompt(ordinary))
	require.False(t, NeedsEvidenceRetry(ordinary, "比较结果。"))
}

func TestStreamingSingleRepositoryRAGAndReleaseKeepExistingBehavior(t *testing.T) {
	source := WithContract(context.Background(), "cc-channel-octo 的源码如何实现？")
	RecordSourceSearch(source, true, true, "Mininglamp-OSS/cc-channel-octo")
	RecordSourceRead(source, "Mininglamp-OSS/cc-channel-octo")
	require.False(t, ShouldHoldStreamingAnswer(source))

	rag := WithContract(context.Background(), "根据知识库解释产品流程。")
	require.False(t, ShouldHoldStreamingAnswer(rag))
	RecordDocumentEvidence(rag)
	require.False(t, ShouldHoldStreamingAnswer(rag))

	release := WithContract(context.Background(), "octo-android 最新版本是什么？")
	require.True(t, ShouldHoldStreamingAnswer(release))
	RecordReleaseEvidence(release, "Mininglamp-OSS/octo-android")
	require.False(t, ShouldHoldStreamingAnswer(release))
}

func TestPostPreflightSourceBrowseBudgetOnlyConstrainsCompletedNamedChannelEvidence(t *testing.T) {
	ordinary := WithContract(context.Background(), "main.go 里这个函数怎么实现？")
	require.True(t, ConsumePostPreflightSourceBrowseBudget(ordinary), "ordinary source questions keep unrestricted reads")
	ordinaryActive, _ := PostPreflightSourceBrowseBudget(ordinary)
	require.False(t, ordinaryActive)

	ctx := WithContract(context.Background(), "codex-channel-octo 和 cc-channel-octo 项目是干嘛的？")
	RecordSourceSearch(ctx, true, true, "Mininglamp-OSS/codex-channel-octo")
	RecordSourceRead(ctx, "Mininglamp-OSS/codex-channel-octo")
	RecordSourceSearch(ctx, true, true, "Mininglamp-OSS/cc-channel-octo")
	RecordSourceRead(ctx, "Mininglamp-OSS/cc-channel-octo")
	require.True(t, IntegrationEvidenceObserved(ctx))

	ActivatePostPreflightSourceBrowseBudget(ctx, 2)
	active, remaining := PostPreflightSourceBrowseBudget(ctx)
	require.True(t, active)
	require.Equal(t, 2, remaining)
	require.True(t, ConsumePostPreflightSourceBrowseBudget(ctx))
	require.True(t, ConsumePostPreflightSourceBrowseBudget(ctx))
	require.False(t, ConsumePostPreflightSourceBrowseBudget(ctx))
	_, remaining = PostPreflightSourceBrowseBudget(ctx)
	require.Zero(t, remaining)

	// The activation point is idempotent: a later transport must not silently
	// replenish a budget that the same model turn has already exhausted.
	ActivatePostPreflightSourceBrowseBudget(ctx, 9)
	_, remaining = PostPreflightSourceBrowseBudget(ctx)
	require.Zero(t, remaining)
}

func TestIntegrationCanUseTwoBoundedEvidenceNudges(t *testing.T) {
	ctx := WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	require.True(t, CanRetryEvidence(ctx))
	require.True(t, CanRetryEvidence(ctx), "search and read are separate tool rounds")
	require.False(t, CanRetryEvidence(ctx))
}

func TestClaimsUnsupportedAvoidsUncertainLanguage(t *testing.T) {
	for _, answer := range []string{
		"该渠道不支持这个功能。",
		"There is no integration for this channel.",
		"This is not supported.",
	} {
		require.True(t, ClaimsUnsupported(answer), answer)
	}
	for _, answer := range []string{
		"当前资料无法确认是否支持。",
		"The current evidence cannot confirm support.",
	} {
		require.False(t, ClaimsUnsupported(answer), answer)
	}
}

func TestBusinessQuestionsLeaveEvidenceDecisionsToLead(t *testing.T) {
	for _, q := range []string{
		"投放前怎么核实支持的城市与终端？媒体和监测曝光数不一致怎么排查？",
		"投放城市、终端覆盖范围怎么确认",
		"能接入哪些平台？分别说明使用限制。",
		"请核对支付渠道的兼容范围和系统集成方式",
		"旧版还能对接吗？",
		"What placements are supported in each city?",
		"Which devices are compatible? Can we integrate our reporting workflow?",
		"Can the integration support importing CSV?",
		"How can I reach customer support?",
	} {
		t.Run(q, func(t *testing.T) {
			ctx := WithContract(t.Context(), q)
			for _, ctx := range []context.Context{ctx, WithToolScope(ctx, false, false)} {
				require.Equal(t, IntentNone, IntentFromContext(ctx))
				require.Empty(t, Prompt(ctx))
				require.False(t, ShouldHoldStreamingAnswer(ctx))
				require.False(t, CanRetryEvidence(ctx))
				require.False(t, NeedsEvidenceRetry(ctx, "外部智能体说明可用范围，具体权限需另行确认。"))
				require.False(t, NeedsSynthesisFallback(ctx))
				require.Same(t, ctx, WithContract(ctx, "quoted: inspect source code"))
			}
		})
	}
}

func TestSubagentScopePreservesNonRepoAnswersAndEnforcesExplicitRepoTargets(t *testing.T) {
	t.Run("subagent without repo target or tools keeps non-repo output", func(t *testing.T) {
		for _, query := range []string{
			"产品 X 的最新版本是什么？",
			"请说明登录函数如何实现？",
		} {
			ctx := WithSubagentScope(WithToolScope(WithContract(t.Context(), query), false, false))
			require.Equal(t, IntentNone, IntentFromContext(ctx))
			require.Empty(t, Prompt(ctx))
			require.Zero(t, unavailableProof(ctx))
			require.False(t, CanRetryEvidence(ctx))
			require.False(t, NeedsEvidenceRetry(ctx, "已根据工作区草稿整理完成完整正文。"))
			require.False(t, NeedsSynthesisFallback(ctx))
			require.False(t, ShouldHoldStreamingAnswer(ctx))
			require.Empty(t, FallbackReply(ctx))
		}
	})

	t.Run("subagent without tools still enforces explicit repo and official release targets", func(t *testing.T) {
		for _, tc := range []struct {
			query string
			want  string
		}{
			{"请核实 https://github.com/example/demo 最新发布", "当前对话无法查询官方发布记录"},
			{"octo-android 最新版本是什么？", "当前对话无法查询官方发布记录"},
			{"codex-channel-octo 如何接入？", "当前对话无法查阅源码"},
		} {
			ctx := WithSubagentScope(WithToolScope(WithContract(t.Context(), tc.query), false, false))
			require.NotZero(t, unavailableProof(ctx))
			require.True(t, NeedsEvidenceRetry(ctx, "未经核验的结论"))
			require.True(t, NeedsSynthesisFallback(ctx))
			require.Contains(t, FallbackReply(ctx), tc.want)
		}
	})

	t.Run("non-subagent turn without tools still blocks unverified product release claims", func(t *testing.T) {
		ctx := WithToolScope(WithContract(t.Context(), "https://github.com/example/product-x 的最新版本是什么？"), false, false)
		require.NotZero(t, unavailableProof(ctx))
		require.True(t, NeedsEvidenceRetry(ctx, "产品 X 最新版是 v9.0。"))
		require.True(t, NeedsSynthesisFallback(ctx))
		require.Contains(t, FallbackReply(ctx), "当前对话无法查询官方发布记录")
	})
}

func TestGitHubURLTailDoesNotNameAnotherRepository(t *testing.T) {
	for _, query := range []string{
		"https://github.com/Alpha/Widget/tree/octo-fix 最新版本是什么？",
		"https://github.com/Alpha/Widget/blob/main/octo-web/README.md最新版本是什么？",
		"https://github.com/Alpha/Widget?ref=octo-android#octo-web，最新版本是什么？",
	} {
		ctx := WithContract(t.Context(), query)
		require.Equal(t, []string{"alpha/widget"}, RequiredReleaseRepositories(ctx), query)
		RecordReleaseEvidence(ctx, "alpha/widget")
		require.True(t, ReleaseEvidenceObserved(ctx), query)
	}

	for _, separator := range []string{"，", "、", "和", ") ", ",", " "} {
		query := "https://github.com/Alpha/Widget/tree/octo-fix" + separator + "Beta/octo-web 最新版本是什么？"
		ctx := WithContract(t.Context(), query)
		require.Equal(t, []string{"alpha/widget", "beta/octo-web"}, RequiredReleaseRepositories(ctx), query)
	}

	ctx := WithContract(t.Context(), "https://github.com/Alpha/a-channel-octo/tree/b-channel-octo 如何接入？")
	require.Equal(t, []string{"alpha/a-channel-octo"}, RequiredRepositories(ctx))
}

func TestPlatformAliasesOnlyBindReleaseQuestions(t *testing.T) {
	for _, query := range []string{
		"Octo 安卓版的登录方法是什么？", "Octo 网页版怎么配置？", "Octo Web 的源码怎么实现？",
	} {
		ctx := WithContract(t.Context(), query)
		require.Equal(t, IntentNone, IntentFromContext(ctx), query)
		require.False(t, stateFrom(ctx).hasRepoTarget, query)
		require.Nil(t, stateFrom(ctx).requiredReleases, query)
		require.False(t, ShouldHoldStreamingAnswer(ctx), query)
	}
	for _, query := range []string{
		"octo-android 的使用方法是什么？", "octo-android 的登录逻辑是什么？",
		"octo-android 的环境变量有哪些？", "octo-android 可以实现什么？", "Which login method does octo-android use?",
	} {
		ctx := WithContract(t.Context(), query)
		require.Equal(t, IntentNone, IntentFromContext(ctx), query)
		require.True(t, stateFrom(ctx).hasRepoTarget, query)
	}
	compound := WithContract(t.Context(), "Octo 安卓最新版本的源码如何实现？")
	require.True(t, Requires(compound, IntentSource))
	require.True(t, Requires(compound, IntentRelease))
	require.True(t, stateFrom(compound).hasRepoTarget)
	require.Equal(t, []string{"octo-android"}, RequiredReleaseRepositories(compound))

	mixed := WithContract(t.Context(), "Octo 安卓和 Org/octo-web 最新版本分别是什么？")
	require.Equal(t, []string{"octo-android", "org/octo-web"}, RequiredReleaseRepositories(mixed))
}

func TestReleaseSupportAlwaysRequiresIndependentEvidence(t *testing.T) {
	for _, query := range []string{
		"请用 github_release_lookup 核实最新版本是否支持离线使用",
		"Octo 安卓最新版本是否支持离线使用？",
		"octo-android 最新版本是否支持离线使用？",
	} {
		ctx := WithContract(t.Context(), query)
		require.True(t, Requires(ctx, IntentRelease), query)
		require.True(t, Requires(ctx, IntentIntegration), query)
		RecordReleaseEvidence(ctx, "example/octo-android")
		require.True(t, ReleaseEvidenceObserved(ctx), query)
		require.True(t, NeedsEvidenceRetry(ctx, "支持。"), query)
		RecordDocumentEvidence(ctx)
		require.False(t, NeedsEvidenceRetry(ctx, "支持。"), query)
	}
}

func TestExplicitReleaseAliasKeepsOwner(t *testing.T) {
	for _, alias := range []string{"acme_desktop", "Acme_Desktop"} {
		rules := RepositoryRules{
			Product:        "acme",
			ReleaseAliases: map[string][]string{alias: {"desktop"}},
		}
		ctx := rules.WithContract(t.Context(), "Org/acme_desktop 最新版本是多少？")
		require.Equal(t, []string{"org/acme_desktop"}, RequiredReleaseRepositories(ctx))
		RecordReleaseEvidence(ctx, "wrong/acme_desktop")
		require.False(t, ReleaseEvidenceObserved(ctx))
		RecordReleaseEvidence(ctx, "org/acme_desktop")
		require.True(t, ReleaseEvidenceObserved(ctx))
	}
}

func TestRepositoryRulesAreTurnLocalAndKeepExplicitOwners(t *testing.T) {
	ctx := context.Background()
	generic := RepositoryRules{}
	const query = "https://github.com/Octopus/WebKit/blob/main/README.md 最新版本是什么？"
	for _, rules := range []RepositoryRules{generic, DefaultRepositoryRules()} {
		turn := rules.WithContract(ctx, query)
		require.Equal(t, []string{"octopus/webkit"}, RequiredReleaseRepositories(turn))
		RecordReleaseEvidence(turn, "other/webkit")
		require.Equal(t, []string{"octopus/webkit"}, MissingReleaseRepositories(turn))
		RecordReleaseEvidence(turn, "octopus/webkit")
		require.Empty(t, MissingReleaseRepositories(turn))
	}
	custom := RepositoryRules{
		Product: "acme", IntegrationSuffix: "-bridge",
		ReleaseAliases: map[string][]string{"acme-desktop": {"desktop"}},
	}
	require.Equal(t, []string{"acme-desktop"}, RequiredReleaseRepositories(custom.WithContract(ctx, "Acme Desktop 最新版本是多少？")))
	require.Equal(t, []string{"org/mail-bridge"}, RequiredRepositories(custom.WithContract(ctx, "Org/mail-bridge 如何接入？")))
	require.Equal(t, IntentIntegration, custom.Classify("Org/mail-bridge 如何接入？"))
	require.Equal(t, IntentNone, Classify("Org/mail-bridge 如何接入？"))
	require.Equal(t, IntentNone, generic.Classify("codex-channel-octo 项目是干嘛的？"))
	require.Equal(t, IntentIntegration, Classify("codex-channel-octo 项目是干嘛的？"))
}

func TestToolInvokedReadMustMatchExplicitOwner(t *testing.T) {
	ctx := WithContract(t.Context(), "请核实 ownerA/octo-web 的登录逻辑")
	require.Equal(t, IntentNone, IntentFromContext(ctx))
	require.Equal(t, []string{"ownera/octo-web"}, RequiredReleaseRepositories(ctx))
	RecordSourceToolUse(ctx)
	RecordSourceRead(ctx, "ownerB/octo-web")
	assertBlocked := func() {
		t.Helper()
		require.False(t, SourceReadObserved(ctx))
		require.True(t, NeedsEvidenceRetry(ctx, "登录会校验验证码。"))
		require.True(t, NeedsSynthesisFallback(ctx))
		require.False(t, AllowsMissingIssue(ctx))
		require.NotEmpty(t, FallbackReply(ctx))
	}
	assertBlocked()
	RecordDocumentEvidence(ctx)
	assertBlocked()
	RecordSourceRead(ctx, "ownerA/octo-web")
	require.True(t, SourceReadObserved(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "登录会校验验证码。"))
	require.False(t, NeedsSynthesisFallback(ctx))
	require.True(t, AllowsMissingIssue(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx), "both owners still require attribution review")
}

func TestToolInvokedGatesOnOrdinaryTurns(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		source, release, latest, lookup, document bool
		missing                                   evidenceNeeds
		retries                                   int
	}{
		{name: "search only", source: true, missing: needSource, retries: 1},
		{name: "search then docs", source: true, document: true},
		{name: "catalog only", release: true, missing: needRelease, retries: 2},
		{name: "catalog then docs", release: true, document: true},
		{name: "latest without audit", release: true, latest: true, document: true, missing: needRelease, retries: 2},
		{name: "no stable release", release: true, latest: true, lookup: true, document: true, missing: needRelease, retries: 1},
		{name: "both missing", source: true, release: true, missing: needSource | needRelease, retries: 2},
		{name: "both with docs", source: true, release: true, document: true},
		{name: "unknown cannot excuse missing read", source: true, release: true, latest: true, lookup: true, missing: needSource | needRelease, retries: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithContract(t.Context(), "请整理资料")
			if tc.source {
				RecordSourceToolUse(ctx)
				RecordSourceSearch(ctx, true, true)
			}
			if tc.release {
				RecordReleaseToolUse(ctx, tc.latest)
				RecordReleaseToolUse(ctx, false)
			}
			if tc.lookup {
				RecordReleaseLookup(ctx, "owner/repo")
			}
			if tc.document {
				RecordDocumentEvidence(ctx)
			}
			require.Equal(t, IntentNone, IntentFromContext(ctx))
			require.False(t, ShouldPreflight(ctx))
			require.Equal(t, tc.missing, toolInvokedMissing(ctx))
			blocked := tc.missing != 0
			require.Equal(t, blocked, ShouldHoldStreamingAnswer(ctx))
			require.Equal(t, blocked, NeedsSynthesisFallback(ctx))
			require.Equal(t, !blocked, AllowsMissingIssue(ctx))
			require.False(t, NeedsEvidenceRetry(ctx, " "))
			require.Equal(t, blocked, NeedsEvidenceRetry(ctx, "v9.9，函数使用缓存。"))
			require.Equal(t, blocked && (!tc.lookup || tc.missing != needRelease), NeedsEvidenceRetry(ctx, "无法确认最新版本。"))
			if blocked {
				require.NotEmpty(t, FallbackReply(ctx))
				if tc.missing.has(IntentSource) {
					require.Contains(t, RetryNudge(ctx), "source_browse")
					require.Contains(t, FallbackReply(ctx), "源码")
				}
				if tc.missing.has(IntentRelease) {
					require.Contains(t, RetryNudge(ctx), "github_release_lookup")
					require.Contains(t, FallbackReply(ctx), "发布")
				}
			} else {
				require.Empty(t, FallbackReply(ctx))
			}
			for range tc.retries {
				require.True(t, CanRetryEvidence(ctx))
			}
			require.False(t, CanRetryEvidence(ctx))
		})
	}
}

func TestToolUseInChildAndConcurrentRepositoryReads(t *testing.T) {
	ctx := WithSubagentScope(WithContract(t.Context(), "Summarize the findings"))
	RecordSourceToolUse(ctx)
	RecordReleaseToolUse(ctx, true)
	require.True(t, NeedsEvidenceRetry(ctx, "v9"))
	require.Contains(t, FallbackReply(ctx), "source")
	require.Contains(t, RetryNudge(ctx), "github_release_lookup")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			RecordSourceToolUse(ctx)
			RecordSourceRead(ctx, "github.com/OwnerA/repo")
			RecordReleaseToolUse(ctx, false)
			RecordReleaseFact(ctx, releaseFact("ownera/repo", "v1", time.Unix(1, 0)))
			ShouldHoldStreamingAnswer(ctx)
		})
	}
	wg.Wait()
	require.False(t, ShouldHoldStreamingAnswer(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "v1"))
	require.Empty(t, FallbackReply(ctx))
	require.True(t, RecordReleaseFact(ctx, releaseFact("OwnerB/repo", "v2", time.Unix(2, 0))))
	require.True(t, ShouldHoldStreamingAnswer(ctx))
	require.False(t, NeedsSynthesisFallback(ctx))
	require.True(t, AllowsMissingIssue(ctx))
}

func TestExplicitToolAndRepositoryHints(t *testing.T) {
	rules := RepositoryRules{RepositoryHints: []string{"demo-sdk"}}
	for _, tc := range []struct {
		query string
		want  Intent
	}{
		{"source_browse", IntentSource},
		{"github_release_lookup", IntentRelease},
		{"请核对 demo-sdk 最新发布", IntentRelease},
		{"demo-sdk 支持上传吗？", IntentIntegration},
		{"demo-sdk 的源代码实现", IntentSource},
		{"https://github.com/example/app/blob/main/file.go 最新版本的源码如何实现？", IntentSource},
	} {
		ctx := rules.WithContract(t.Context(), tc.query)
		require.Equal(t, tc.want, IntentFromContext(ctx), tc.query)
		require.True(t, NeedsEvidenceRetry(ctx, "v1"), tc.query)
		require.NotEmpty(t, FallbackReply(ctx), tc.query)
	}
}

func TestExplicitURLRejectsAnotherOwnersSource(t *testing.T) {
	for _, q := range []string{
		"https://github.com/ownerA/repo 的源码如何实现？",
		"https://github.com/ownerA/repo 是否支持接入？",
		"ownerA/octo-web 的源码如何实现？",
	} {
		ctx := WithContract(t.Context(), q)
		targets := RequiredReleaseRepositories(ctx)
		require.Len(t, targets, 1)
		target := targets[0]
		RecordSourceRead(ctx, "ownerb/"+repositoryLeaf(target))
		require.True(t, NeedsEvidenceRetry(ctx, "已经实现。"), q)
		require.NotEmpty(t, FallbackReply(ctx))
		require.True(t, NeedsSynthesisFallback(ctx))
		RecordSourceRead(ctx, "github.com/"+target)
		require.False(t, NeedsEvidenceRetry(ctx, "已经实现。"), q)
		require.True(t, ShouldHoldStreamingAnswer(ctx))
	}
}

func TestSubagentWithoutToolsStillEnforcesExplicitToolAndFileContracts(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"请用 github_release_lookup 核实最新版本", "当前对话无法查询官方发布记录"},
		{"请阅读 src/auth.go", "当前对话无法查阅源码"},
	} {
		ctx := WithSubagentScope(WithToolScope(WithContract(t.Context(), tc.query), false, false))
		require.NotZero(t, unavailableProof(ctx), tc.query)
		require.True(t, NeedsEvidenceRetry(ctx, "未经核验的结论"), tc.query)
		require.True(t, NeedsSynthesisFallback(ctx), tc.query)
		require.Contains(t, FallbackReply(ctx), tc.want, tc.query)
	}
}

func TestReleaseAndIntegrationRejectsAnotherOwnersSource(t *testing.T) {
	ctx := WithContract(t.Context(), "https://github.com/acme/app/blob/main/config.go 最新版本是否支持导出？")
	require.True(t, Requires(ctx, IntentRelease))
	require.True(t, Requires(ctx, IntentIntegration))
	require.False(t, Requires(ctx, IntentSource))

	RecordReleaseEvidence(ctx, "acme/app")
	RecordSourceRead(ctx, "wrong/app")
	require.False(t, IntegrationEvidenceObserved(ctx), "wrong owner's source cannot satisfy release+integration")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版支持导出。"))
	require.True(t, NeedsSynthesisFallback(ctx))

	RecordSourceRead(ctx, "acme/app")
	require.True(t, IntegrationEvidenceObserved(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "最新版支持导出。"))
	require.False(t, NeedsSynthesisFallback(ctx))
}

func TestClassifiedReleaseTurnStillEnforcesToolInvokedSourceSearch(t *testing.T) {
	// Explicit github_release_lookup + source inspection classifies as compound source+release.
	compound := WithContract(t.Context(), "请用 github_release_lookup 核实最新版本，并查看源码说明该版本如何实现登录")
	require.True(t, Requires(compound, IntentRelease))
	require.True(t, Requires(compound, IntentSource))
	RecordReleaseEvidence(compound, "acme/repo-a")
	RecordSourceRead(compound, "acme/repo-b")
	require.True(t, NeedsEvidenceRetry(compound, "repo-a 最新版本通过 repo-b 登录。"))
	require.True(t, NeedsSynthesisFallback(compound))
	require.Contains(t, FallbackReply(compound), "不同仓库")

	// A release-only turn that later invokes source_browse search must still require a read.
	ctx := WithContract(t.Context(), "请用 github_release_lookup 核实最新版本")
	require.Equal(t, IntentRelease, IntentFromContext(ctx))
	RecordReleaseEvidence(ctx, "acme/app")
	RecordSourceToolUse(ctx)
	RecordSourceSearch(ctx, true, true, "acme/app")

	require.True(t, ShouldHoldStreamingAnswer(ctx), "search-only source_browse on a release turn must still hold streaming")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版本为 v1.0，通过令牌登录。"))
	require.True(t, NeedsSynthesisFallback(ctx))
	require.Contains(t, FallbackReply(ctx), "源码")

	RecordSourceRead(ctx, "acme/app")
	require.False(t, ShouldHoldStreamingAnswer(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "最新版本为 v1.0，通过令牌登录。"))
	require.False(t, NeedsSynthesisFallback(ctx))
}

func TestToolInvokedLatestReleaseStillRequiresIntegrationEvidenceForSupportQuestion(t *testing.T) {
	ctx := WithContract(t.Context(), "最新版本是否支持新的 IM 接入？")
	require.Equal(t, IntentNone, IntentFromContext(ctx))
	RecordReleaseToolUse(ctx, true)
	RecordReleaseLookup(ctx, "acme/app")
	RecordReleaseEvidence(ctx, "acme/app")
	require.True(t, ShouldHoldStreamingAnswer(ctx), "a release tag alone cannot prove support")
	require.True(t, NeedsEvidenceRetry(ctx, "最新版本支持新的 IM 接入。"))
	require.True(t, NeedsSynthesisFallback(ctx))
	require.NotEmpty(t, FallbackReply(ctx))

	RecordDocumentEvidence(ctx)
	require.False(t, ShouldHoldStreamingAnswer(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "最新版本支持新的 IM 接入。"))
	require.False(t, NeedsSynthesisFallback(ctx))
}

func TestIntegrationZeroHitSafeUnknownWorksWithSourceToolUseMarker(t *testing.T) {
	ctx := WithContract(t.Context(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	require.Equal(t, IntentIntegration, IntentFromContext(ctx))
	RecordSourceToolUse(ctx)
	RecordSourceSearch(ctx, true, false)
	require.False(t, NeedsEvidenceRetry(ctx, "当前授权资料无法确认是否支持。"))
	require.True(t, NeedsEvidenceRetry(ctx, "支持原生接入。"))
}

func TestOrdinaryTurnMultiRepoReleaseLookupRequiresProofForEachQueriedRepo(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 28, 4, 5, 6, 0, time.UTC)
	ctx := WithContract(t.Context(), "请整理两款产品的版本情况")
	require.Equal(t, IntentNone, IntentFromContext(ctx))

	RecordReleaseToolUse(ctx, true)
	RecordReleaseLookup(ctx, "acme/repo-a")
	require.True(t, RecordReleaseFact(ctx, releaseFact("acme/repo-a", "v1.0.0", checkedAt)))
	require.True(t, ReleaseEvidenceObserved(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "repo-a 为 v1.0.0。"))

	// Querying a second repository without a verifiable stable release must not
	// reuse repo-a's release provenance to unlock claims about repo-b.
	RecordReleaseLookup(ctx, "acme/repo-b")
	require.False(t, ReleaseEvidenceObserved(ctx))
	require.True(t, ShouldHoldStreamingAnswer(ctx))
	require.True(t, NeedsEvidenceRetry(ctx, "repo-a 为 v1.0.0，repo-b 为 v2.0.0。"))
	require.True(t, NeedsSynthesisFallback(ctx))
	require.NotEmpty(t, FallbackReply(ctx))

	require.True(t, RecordReleaseFact(ctx, releaseFact("acme/repo-b", "v2.0.0", checkedAt)))
	require.True(t, ReleaseEvidenceObserved(ctx))
	require.False(t, NeedsEvidenceRetry(ctx, "repo-a 为 v1.0.0，repo-b 为 v2.0.0。"))
	require.False(t, NeedsSynthesisFallback(ctx))

	// Same check when an ordinary turn also mentions a named repo alongside another tool.
	mixed := WithContract(t.Context(), "请整理 ownerA/octo-web 和工具 B 的情况")
	RecordReleaseToolUse(mixed, true)
	RecordReleaseLookup(mixed, "ownera/octo-web")
	require.True(t, RecordReleaseFact(mixed, releaseFact("ownerA/octo-web", "v1.0.0", checkedAt)))
	require.True(t, ReleaseEvidenceObserved(mixed))
	RecordReleaseLookup(mixed, "other/tool-b")
	require.False(t, ReleaseEvidenceObserved(mixed))
	require.True(t, NeedsEvidenceRetry(mixed, "octo-web 为 v1.0.0，工具 B 为 v2.0.0。"))
}
