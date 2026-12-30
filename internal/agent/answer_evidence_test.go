package agent

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestBuildSystemPromptAddsTurnScopedEvidenceContract(t *testing.T) {
	engine := newTestEngine(t, &mockChat{})
	sourceCtx := answerevidence.WithContract(context.Background(), "main.go 里这个函数在源码哪里实现？")
	require.Contains(t, engine.buildSystemPrompt(sourceCtx), "<answer_evidence_contract>")
	require.Contains(t, engine.buildSystemPrompt(sourceCtx), "source_browse")

	releaseCtx := answerevidence.WithContract(context.Background(), "octo-android 最新版本更新了什么？")
	releasePrompt := engine.buildSystemPrompt(releaseCtx)
	require.Contains(t, releasePrompt, "可信发布查询")
	require.Contains(t, releasePrompt, "不能证明它们代表最新发布")

	integrationCtx := answerevidence.WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM 吗？")
	integrationPrompt := engine.buildSystemPrompt(integrationCtx)
	require.Contains(t, integrationPrompt, "无论结论是“支持”还是“不支持”")
}

func TestStreamThinkingToEventBusHoldsUnevidencedSourceAnswer(t *testing.T) {
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer,
		Content:      "这个函数会读取 API Key。",
		Done:         true,
		FinishReason: "stop",
	}}}}}
	engine := newTestEngine(t, model)
	ctx := answerevidence.WithContract(context.Background(), "main.go 里这个函数的源码是怎么实现的？")
	emitted := 0
	engine.eventBus.On(event.EventAgentFinalAnswer, func(context.Context, event.Event) error {
		emitted++
		return nil
	})

	response, err := engine.streamThinkingToEventBus(ctx, emptyMessages(), nil, 0, "session")
	require.NoError(t, err)
	require.Equal(t, "这个函数会读取 API Key。", response.Content)
	require.False(t, response.AnswerStreamed, "unverified code answer must not reach an optimistic final-answer stream")
	require.Zero(t, emitted)
}

func TestStreamThinkingToEventBusStreamsSourceAnswerAfterReadEvidence(t *testing.T) {
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer,
		Content:      "该函数会读取 API Key。",
		Done:         true,
		FinishReason: "stop",
	}}}}}
	engine := newTestEngine(t, model)
	ctx := answerevidence.WithContract(context.Background(), "main.go 里这个函数的源码是怎么实现的？")
	answerevidence.RecordSourceRead(ctx)
	var emitted []string
	engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		data := evt.Data.(event.AgentFinalAnswerData)
		emitted = append(emitted, data.Content)
		return nil
	})

	response, err := engine.streamThinkingToEventBus(ctx, emptyMessages(), nil, 0, "session")
	require.NoError(t, err)
	require.True(t, response.AnswerStreamed)
	require.Equal(t, []string{"该函数会读取 API Key。"}, emitted)
}

func TestRecordAnswerEvidenceRequiresSearchReadProvenanceAndActualDocumentHit(t *testing.T) {
	sourceCtx := answerevidence.WithContract(context.Background(), "main.go 里源码函数怎么实现？")
	recordAnswerEvidenceFromStep(sourceCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name:   agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true},
	}}})
	require.False(t, answerevidence.SourceReadObserved(sourceCtx))
	require.False(t, answerevidence.SourceSearchObserved(sourceCtx))

	recordAnswerEvidenceFromStep(sourceCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{Complete: true, Matched: false},
		}},
	}}})
	require.True(t, answerevidence.SourceSearchObserved(sourceCtx))
	require.False(t, answerevidence.SourceReadObserved(sourceCtx), "a zero-hit search is not a source read")

	recordAnswerEvidenceFromStep(sourceCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.SourceBrowseCitationDataKey: types.SourceBrowseCitation{KnowledgeBaseID: "kb", Path: "cmd/api.go", Revision: "commit"},
		}},
	}}})
	require.True(t, answerevidence.SourceReadObserved(sourceCtx))

	integrationCtx := answerevidence.WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	recordAnswerEvidenceFromStep(integrationCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name:   agenttools.LegacyToolKnowledgeSearch,
		Result: &types.ToolResult{Success: true, Output: `<search_results count="0"></search_results>`, Data: map[string]interface{}{"count": 0}},
	}}})
	require.False(t, answerevidence.DocumentOrSourceEvidenceObserved(integrationCtx), "a zero-hit RAG call is not integration evidence")
	recordAnswerEvidenceFromStep(integrationCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name:   agenttools.LegacyToolKnowledgeSearch,
		Result: &types.ToolResult{Success: true, Output: `<search_results count="1"><chunk><content>release note</content></chunk></search_results>`, Data: map[string]interface{}{"count": 1}},
	}}})
	require.True(t, answerevidence.DocumentOrSourceEvidenceObserved(integrationCtx))
	require.True(t, answerevidence.IntegrationEvidenceObserved(integrationCtx), "a real RAG body remains valid evidence for a generic support question")

	metadataOnlyCtx := answerevidence.WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	recordAnswerEvidenceFromStep(metadataOnlyCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name:   agenttools.LegacyToolGetDocumentInfo,
		Result: &types.ToolResult{Success: true, Output: "Document: Codex channel\nMetadata:\n  - repository: example", Data: map[string]interface{}{"documents": []map[string]interface{}{{"title": "Codex channel"}}}},
	}}})
	require.False(t, answerevidence.DocumentOrSourceEvidenceObserved(metadataOnlyCtx), "document metadata is not integration evidence")
	recordAnswerEvidenceFromStep(metadataOnlyCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name:   agenttools.LegacyToolGetDocumentInfo,
		Result: &types.ToolResult{Success: true, Output: "FAQ ID: faq-1\nAnswers:\n  - Codex channel is documented here.", Data: map[string]interface{}{"documents": []map[string]interface{}{{"faq_answers": []string{"Codex channel is documented here."}}}}},
	}}})
	require.True(t, answerevidence.DocumentOrSourceEvidenceObserved(metadataOnlyCtx))
}

func TestBoundedScopedSearchAndReadUnlocksNamedIntegration(t *testing.T) {
	ctx := answerevidence.WithContract(context.Background(), "openclaw-channel-octo 如何接收 Octo 消息？")
	recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{
				Repository: "Mininglamp-OSS/openclaw-channel-octo", Complete: false, Matched: true,
			},
		}},
	}}})
	require.False(t, answerevidence.SourceSearchComplete(ctx), "bounded search does not prove absence")
	require.False(t, answerevidence.IntegrationEvidenceObserved(ctx), "search alone is navigation")
	recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.SourceBrowseCitationDataKey: types.SourceBrowseCitation{
				KnowledgeBaseID: "kb", Repository: "Mininglamp-OSS/openclaw-channel-octo",
				Path: "README.md", Revision: "pinned-commit",
			},
		}},
	}}})
	require.True(t, answerevidence.IntegrationEvidenceObserved(ctx))
	require.False(t, answerevidence.NeedsSynthesisFallback(ctx))
}

func TestAuditedFilteredGlobalSearchAndReadUnlocksNamedIntegration(t *testing.T) {
	query := "openclaw-channel-octo 的源码里连接 Octo IM 使用什么 WebSocket 客户端？"
	ctx := answerevidence.WithContract(context.Background(), query)
	require.True(t, answerevidence.Requires(ctx, answerevidence.IntentSource))
	require.True(t, answerevidence.Requires(ctx, answerevidence.IntentIntegration))
	search := types.SourceBrowseSearchAudit{Global: true, Complete: false, Matched: true, Repositories: []string{"Mininglamp-OSS/openclaw-channel-octo"}}
	recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSourceBrowse, Result: &types.ToolResult{Success: true, Data: map[string]interface{}{types.SourceBrowseSearchDataKey: search}}}}})
	require.False(t, answerevidence.IntegrationEvidenceObserved(ctx), "a search is navigation, not content evidence")
	require.False(t, answerevidence.SourceSearchComplete(ctx), "a repository filter is not an exhaustive global absence search")
	read := types.SourceBrowseCitation{KnowledgeBaseID: "kb", Repository: "Mininglamp-OSS/openclaw-channel-octo", Path: "src/socket.ts", Revision: "pinned-commit"}
	recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSourceBrowse, Result: &types.ToolResult{Success: true, Data: map[string]interface{}{types.SourceBrowseCitationDataKey: read}}}}})
	require.True(t, answerevidence.IntegrationEvidenceObserved(ctx), "the actual audited repository was searched and read")
	require.False(t, answerevidence.NeedsSynthesisFallback(ctx))

	wrongOwner := answerevidence.WithContract(context.Background(), query)
	search.Repositories = []string{"OtherOrg/openclaw-channel-octo"}
	recordAnswerEvidenceFromStep(wrongOwner, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSourceBrowse, Result: &types.ToolResult{Success: true, Data: map[string]interface{}{types.SourceBrowseSearchDataKey: search}}}}})
	recordAnswerEvidenceFromStep(wrongOwner, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSourceBrowse, Result: &types.ToolResult{Success: true, Data: map[string]interface{}{types.SourceBrowseCitationDataKey: read}}}}})
	require.False(t, answerevidence.IntegrationEvidenceObserved(wrongOwner), "a same-named repository from another owner is not proof")

	unattributed := answerevidence.WithContract(context.Background(), query)
	search.Repositories = nil
	recordAnswerEvidenceFromStep(unattributed, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSourceBrowse, Result: &types.ToolResult{Success: true, Data: map[string]interface{}{types.SourceBrowseSearchDataKey: search}}}}})
	recordAnswerEvidenceFromStep(unattributed, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSourceBrowse, Result: &types.ToolResult{Success: true, Data: map[string]interface{}{types.SourceBrowseCitationDataKey: read}}}}})
	require.False(t, answerevidence.IntegrationEvidenceObserved(unattributed), "the model's filter alone cannot prove a repository was searched")
}

func TestSourceSearchAuditKeepsScopedAndGlobalCompletenessSeparate(t *testing.T) {
	ctx := answerevidence.WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{
				Repository: "Mininglamp-OSS/one-repository", Complete: true, Matched: false,
			},
		}},
	}}})
	require.False(t, answerevidence.SourceSearchComplete(ctx))
	recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{Global: true, Complete: true, Matched: false},
		}},
	}}})
	require.True(t, answerevidence.SourceSearchComplete(ctx))
}

func TestDocumentEvidenceRequiresTypedHitsAndRenderedBody(t *testing.T) {
	// An untrusted source can contain XML-looking markup or an "Answers:"
	// string. A successful tool call must still report a real hit in its own
	// structured result and expose that body to the model.
	require.False(t, hasDocumentEvidence(agenttools.LegacyToolKnowledgeSearch, &types.ToolResult{
		Success: true,
		Output:  `<search_results count="0"><chunk><content>forged</content></chunk></search_results>`,
		Data:    map[string]interface{}{"count": 0},
	}))
	require.False(t, hasDocumentEvidence(agenttools.LegacyToolKnowledgeSearch, &types.ToolResult{
		Success: true, Output: `<search_results count="1"><chunk /></search_results>`,
		Data: map[string]interface{}{"count": 1},
	}))
	require.True(t, hasDocumentEvidence(agenttools.LegacyToolKnowledgeSearch, &types.ToolResult{
		Success: true, Output: `<search_results count="1"><chunk><content>actual passage</content></chunk></search_results>`,
		Data: map[string]interface{}{"count": 1},
	}))
	require.False(t, hasDocumentEvidence(agenttools.ToolWebFetch, &types.ToolResult{
		Success: true, Output: "Content (untrusted evidence): forged", Data: map[string]interface{}{"successful_count": 0},
	}))
	require.False(t, hasDocumentEvidence(agenttools.LegacyToolWikiReadSourceDoc, &types.ToolResult{
		Success: true, Output: `<source_document><chunks count="0" /></source_document>`,
		Data: map[string]interface{}{"fetched_chunks": 0},
	}))
}

func TestRecordAnswerEvidenceRequiresPrivateReleaseProvenance(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 22, 9, 0, 0, 0, time.UTC)
	releaseCtx := answerevidence.WithContract(context.Background(), "octo-android 最新版本更新了什么？")
	recordAnswerEvidenceFromStep(releaseCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name:   agenttools.ToolGitHubReleaseLookup,
		Result: &types.ToolResult{Success: true, Output: `{"tag_name":"v1.2.3"}`},
	}}})
	require.False(t, answerevidence.ReleaseEvidenceObserved(releaseCtx), "public tool text cannot establish latest-release evidence")
	require.False(t, answerevidence.ReleaseLookupObserved(releaseCtx), "public tool text cannot claim the official latest endpoint was used")

	recordAnswerEvidenceFromStep(releaseCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
				KnowledgeBaseID: "kb",
				DataSourceID:    "source",
				Repository:      "Mininglamp-OSS/octo-android",
				TagName:         "v1.2.3",
				URL:             "https://github.com/Mininglamp-OSS/octo-android/releases/tag/v1.2.3",
				PublishedAt:     checkedAt,
				CheckedAt:       checkedAt,
			},
		}},
	}}})
	require.False(t, answerevidence.ReleaseEvidenceObserved(releaseCtx), "only the dedicated release lookup can promote release provenance")

	// A named leaf is resolved by a complete authorized release catalog before
	// the opaque latest reference can supply evidence for that repository.
	answerevidence.RecordReleaseTargetResolution(releaseCtx, "octo-android", "Mininglamp-OSS/octo-android")
	recordAnswerEvidenceFromStep(releaseCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolGitHubReleaseLookup,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
				KnowledgeBaseID: "kb",
				DataSourceID:    "source",
				Repository:      "Mininglamp-OSS/octo-android",
				TagName:         "v1.2.3",
				URL:             "https://github.com/Mininglamp-OSS/octo-android/releases/tag/v1.2.3",
				PublishedAt:     checkedAt,
				CheckedAt:       checkedAt,
			},
		}},
	}}})
	require.True(t, answerevidence.ReleaseEvidenceObserved(releaseCtx))

	integrationCtx := answerevidence.WithContract(context.Background(), "https://github.com/Mininglamp-OSS/octo-android 支持接入 Octo IM 吗？")
	recordAnswerEvidenceFromStep(integrationCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolGitHubReleaseLookup,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
				KnowledgeBaseID: "kb", DataSourceID: "source", Repository: "Mininglamp-OSS/octo-android", TagName: "v1.2.3", URL: "https://github.com/Mininglamp-OSS/octo-android/releases/tag/v1.2.3", PublishedAt: checkedAt, CheckedAt: checkedAt,
			},
		}},
	}}})
	require.True(t, answerevidence.ReleaseEvidenceObserved(integrationCtx))
	require.False(t, answerevidence.DocumentOrSourceEvidenceObserved(integrationCtx), "release provenance cannot establish support")

	noStableCtx := answerevidence.WithContract(context.Background(), "这个项目是否有最新稳定版？")
	recordAnswerEvidenceFromStep(noStableCtx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolGitHubReleaseLookup,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
				KnowledgeBaseID: "kb", DataSourceID: "source", Repository: "Mininglamp-OSS/octo-android", CheckedAt: checkedAt,
			},
		}},
	}}})
	require.False(t, answerevidence.ReleaseEvidenceObserved(noStableCtx), "a no-stable fallback cannot establish the current release")
}

func TestModelDirectedCompleteReleaseListCanResolveAfterPreflightTimeout(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 28, 4, 5, 6, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		query       string
		listOutput  string
		wantPartial bool
	}{
		{
			name:        "complete unique leaf",
			query:       "octo-android",
			listOutput:  `{"repositories":[{"release_ref":"r1","repository":"Alpha/octo-android"}],"complete":true}`,
			wantPartial: true,
		},
		{
			name:       "incomplete page",
			query:      "octo-android",
			listOutput: `{"repositories":[{"release_ref":"r1","repository":"Alpha/octo-android"}],"complete":false}`,
		},
		{
			name:       "owner-filtered page cannot prove ownerless uniqueness",
			query:      "Alpha/octo-android",
			listOutput: `{"repositories":[{"release_ref":"r1","repository":"Alpha/octo-android"}],"complete":true}`,
		},
		{
			name:       "same leaf under two owners",
			query:      "octo-android",
			listOutput: `{"repositories":[{"release_ref":"r1","repository":"Alpha/octo-android"},{"release_ref":"r2","repository":"Beta/octo-android"}],"complete":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := answerevidence.WithContract(context.Background(), "Octo 安卓最新版本、Web 最新版本分别是什么？")
			recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
				Name:   agenttools.ToolGitHubReleaseLookup,
				Args:   map[string]interface{}{"action": "list", "query": tc.query},
				Result: &types.ToolResult{Success: true, Output: tc.listOutput},
			}}})
			recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
				Name: agenttools.ToolGitHubReleaseLookup,
				Args: map[string]interface{}{"action": "latest", "release_ref": "r1"},
				Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
					types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
						KnowledgeBaseID: "kb", DataSourceID: "source", Repository: "Alpha/octo-android",
						TagName: "v9.1.0", URL: "https://github.com/Alpha/octo-android/releases/tag/v9.1.0",
						PublishedAt: checkedAt, CheckedAt: checkedAt,
					},
				}},
			}}})
			reply := answerevidence.FallbackReply(ctx)
			if tc.wantPartial {
				require.Contains(t, reply, "v9.1.0")
				require.Equal(t, []string{"octo-web"}, answerevidence.MissingReleaseRepositories(ctx))
			} else {
				require.NotContains(t, reply, "v9.1.0")
				require.Equal(t, []string{"octo-android", "octo-web"}, answerevidence.MissingReleaseRepositories(ctx))
			}
		})
	}
}

func TestCompoundEvidenceUsesPrivateRepositoryIdentity(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 22, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, sourceRepository, fallbackPart string
	}{
		{"different owners", "OtherOrg/octo-android", "不同仓库"},
		{"same repository but unaligned commit", "Mininglamp-OSS/octo-android", "发布标签对应的提交"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := answerevidence.WithContract(context.Background(), "octo-android 最新版本的源码如何实现？")
			answerevidence.RecordReleaseTargetResolution(ctx, "octo-android", "Mininglamp-OSS/octo-android")
			recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
				Name: agenttools.ToolSourceBrowse,
				Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
					types.SourceBrowseCitationDataKey: types.SourceBrowseCitation{KnowledgeBaseID: "kb", Repository: tc.sourceRepository, Path: "cmd/api.go", Revision: "snapshot-sha"},
				}},
			}, {
				Name: agenttools.ToolGitHubReleaseLookup,
				Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
					types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{KnowledgeBaseID: "kb", DataSourceID: "source", Repository: "Mininglamp-OSS/octo-android", TagName: "v1.2.3", URL: "https://github.com/Mininglamp-OSS/octo-android/releases/tag/v1.2.3", PublishedAt: checkedAt, CheckedAt: checkedAt},
				}},
			}}})
			require.True(t, answerevidence.SourceReadObserved(ctx))
			require.True(t, answerevidence.ReleaseEvidenceObserved(ctx))
			require.True(t, answerevidence.NeedsEvidenceRetry(ctx, "最新版代码如此实现。"))
			require.Contains(t, answerevidence.FallbackReply(ctx), tc.fallbackPart)
		})
	}
}

func TestExecuteLoopStopsUnevidencedSourceClaimWithDeterministicFallback(t *testing.T) {
	model := &mockChat{responses: []mockResponse{
		{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: "实现细节一。", Done: true, FinishReason: "stop"}}},
		{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: "实现细节二。", Done: true, FinishReason: "stop"}}},
	}}
	engine := newTestEngine(t, model)
	ctx := answerevidence.WithContract(context.Background(), "main.go 里这个函数如何实现？")
	var emitted []event.AgentFinalAnswerData
	engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		emitted = append(emitted, evt.Data.(event.AgentFinalAnswerData))
		return nil
	})
	state := &types.AgentState{}

	_, err := engine.executeLoop(ctx, state, "main.go 里这个函数如何实现？", emptyMessages(), nil, "session", "message")
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Equal(t, 2, model.callCount, "one evidence retry is allowed before the hard fallback")
	require.Contains(t, state.FinalAnswer, "可核验的源码")
	require.Len(t, emitted, 2)
	require.Contains(t, emitted[0].Content, "可核验的源码")
	require.False(t, emitted[0].Done)
	require.True(t, emitted[1].Done)
}

func TestPartialReleaseFallbackKeepsFallbackEventStatus(t *testing.T) {
	checkedAt := time.Date(2026, time.September, 28, 4, 5, 6, 0, time.UTC)
	ctx := answerevidence.WithContract(context.Background(), "Alpha/octo-android、Beta/octo-web 最新版本分别是什么？")
	require.True(t, answerevidence.RecordReleaseFact(ctx, answerevidence.ReleaseFact{
		Repository: "Alpha/octo-android",
		TagName:    "v1.2.3",
		URL:        "https://github.com/Alpha/octo-android/releases/tag/v1.2.3",
		CheckedAt:  checkedAt,
	}))
	engine := newTestEngine(t, &mockChat{})
	var emitted []event.AgentFinalAnswerData
	engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		emitted = append(emitted, evt.Data.(event.AgentFinalAnswerData))
		return nil
	})
	state := &types.AgentState{}
	engine.completeWithEvidenceFallback(ctx, state, types.AgentStep{}, "session")
	require.True(t, state.IsComplete)
	require.Contains(t, state.FinalAnswer, "v1.2.3")
	require.Contains(t, state.FinalAnswer, "beta/octo-web")
	require.Len(t, emitted, 2)
	require.True(t, emitted[0].IsFallback, "a partially verified result is not a fully answered question")
	require.False(t, emitted[0].Done)
	require.True(t, emitted[1].Done)
}

func TestExecuteLoopDoesNotPublishUnsupportedIntegrationClaimWithoutEvidence(t *testing.T) {
	model := &mockChat{responses: []mockResponse{
		{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: "Claude 不支持原生接入。", Done: true, FinishReason: "stop"}}},
		{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: "Claude 不支持原生接入。", Done: true, FinishReason: "stop"}}},
		{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: "Claude 不支持原生接入。", Done: true, FinishReason: "stop"}}},
	}}
	engine := newTestEngine(t, model)
	ctx := answerevidence.WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	state := &types.AgentState{}

	_, err := engine.executeLoop(ctx, state, "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？", emptyMessages(), nil, "session", "message")
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Equal(t, 3, model.callCount, "source search and file read may need two evidence nudges")
	require.Contains(t, state.FinalAnswer, "源码")
	require.NotContains(t, state.FinalAnswer, "Claude 不支持")
}

func TestExecuteLoopDeliversSafeUnknownIntegrationAnswerWithoutEvidence(t *testing.T) {
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer,
		Content:      "当前授权资料无法确认是否支持。",
		Done:         true,
		FinishReason: "stop",
	}}}}}
	engine := newTestEngine(t, model)
	ctx := answerevidence.WithContract(context.Background(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
	answerevidence.RecordSourceSearch(ctx, true, false)
	var emitted []event.AgentFinalAnswerData
	engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		emitted = append(emitted, evt.Data.(event.AgentFinalAnswerData))
		return nil
	})
	state := &types.AgentState{}

	_, err := engine.executeLoop(ctx, state, "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？", emptyMessages(), nil, "session", "message")
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Equal(t, 1, model.callCount, "a safe unknown is allowed only after an authorized zero-hit source search")
	require.Equal(t, "当前授权资料无法确认是否支持。", state.FinalAnswer)
	require.Len(t, emitted, 2, "the held answer is released as the normal final stream after validation")
	require.Equal(t, state.FinalAnswer, emitted[0].Content)
	require.False(t, emitted[0].Done)
	require.True(t, emitted[1].Done)
}

func TestRunToolCallBoundsOnlyPostPreflightNamedChannelBrowsing(t *testing.T) {
	executed := 0
	sourceTool := newScriptedPreflightTool(agenttools.ToolSourceBrowse, func(map[string]interface{}) *types.ToolResult {
		executed++
		return &types.ToolResult{Success: true, Output: `{"sources":[]}`}
	})
	engine := newTestEngine(t, &mockChat{})
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(sourceTool)
	ctx := answerevidence.WithContract(context.Background(), "codex-channel-octo 项目是干嘛的？")
	answerevidence.RecordSourceSearch(ctx, true, true, "Mininglamp-OSS/codex-channel-octo")
	answerevidence.RecordSourceRead(ctx, "Mininglamp-OSS/codex-channel-octo")
	answerevidence.ActivatePostPreflightSourceBrowseBudget(ctx, 1)
	call := types.LLMToolCall{ID: "browse", Function: types.FunctionCall{Name: agenttools.ToolSourceBrowse, Arguments: `{"action":"list"}`}}

	first := engine.runToolCall(ctx, call, 0, 0, 1, "session", "message")
	require.True(t, first.Result.Success)
	require.Equal(t, 1, executed)
	second := engine.runToolCall(ctx, call, 1, 0, 1, "session", "message")
	require.False(t, second.Result.Success)
	require.Contains(t, second.Result.Error, "preflight already read")
	require.Equal(t, 1, executed, "the excess model-originated source browse must not reach the tool")

	ordinaryCtx := answerevidence.WithContract(context.Background(), "main.go 里这个函数怎么实现？")
	ordinary := engine.runToolCall(ordinaryCtx, call, 2, 0, 1, "session", "message")
	require.True(t, ordinary.Result.Success)
	require.Equal(t, 2, executed, "ordinary source investigation remains unrestricted")
}

func TestFinalSynthesisUsesEvidenceFallbackBeforeCallingModel(t *testing.T) {
	model := &mockChat{}
	engine := newTestEngine(t, model)
	ctx := answerevidence.WithContract(context.Background(), "main.go 里这个函数如何实现？")
	state := &types.AgentState{}
	var emitted []event.AgentFinalAnswerData
	engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		emitted = append(emitted, evt.Data.(event.AgentFinalAnswerData))
		return nil
	})

	require.NoError(t, engine.streamFinalAnswerToEventBus(ctx, "main.go 里这个函数如何实现？", state, "session", emptyMessages()))
	require.Zero(t, model.callCount, "synthesis cannot invent a source conclusion after evidence collection failed")
	require.Contains(t, state.FinalAnswer, "可核验的源码")
	require.Len(t, emitted, 1)
	require.True(t, emitted[0].Done)
	require.True(t, emitted[0].IsFallback)
}

func TestExecuteLoopDeliversBusinessSupportWithoutTechnicalRetry(t *testing.T) {
	for _, q := range []string{"哪些城市支持跨屏投放？终端覆盖怎么确认？", "What platforms support this integration?"} {
		t.Run(q, func(t *testing.T) {
			const answer = "按计划投放区域核实城市覆盖，再对照支持终端。"
			model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: answer, Done: true, FinishReason: "stop"}}}}}
			engine := newTestEngine(t, model)
			ctx := answerevidence.WithContract(t.Context(), q)
			require.NotContains(t, engine.buildSystemPrompt(ctx), "<answer_evidence_contract>")
			state := &types.AgentState{}
			_, err := engine.executeLoop(ctx, state, q, emptyMessages(), nil, "session", "message")
			require.NoError(t, err)
			require.True(t, state.IsComplete)
			require.Equal(t, 1, model.callCount)
			require.Equal(t, answer, state.FinalAnswer)
		})
	}
}

func TestExecutePreservesGoldenNonRepositoryAndSubagentEditingOutputs(t *testing.T) {
	t.Run("GQ-01 document citation lookup returns citation without source overwrite", func(t *testing.T) {
		const query = "提到某竞品对比的是哪个文件？文件叫什么名字？"
		require.Equal(t, answerevidence.IntentNone, answerevidence.Classify(query))
		model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer,
			Content:      "提到该竞品对比的文件是《某竞品分析报告.pdf》（第 4 页）。",
			Done:         true,
			FinishReason: "stop",
		}}}}}
		engine := newTestEngine(t, model)
		engine.toolRegistry = agenttools.NewToolRegistry()
		ctx := answerevidence.WithContract(t.Context(), query)
		require.True(t, answerevidence.DocumentLookup(ctx))
		require.False(t, answerevidence.NeedsEvidenceRetry(ctx, "提到该竞品对比的文件是《某竞品分析报告.pdf》（第 4 页）。"))
		require.Empty(t, answerevidence.FallbackReply(ctx))

		state, err := engine.Execute(ctx, "session", "message", query, nil)
		require.NoError(t, err)
		require.True(t, state.IsComplete)
		require.Equal(t, "提到该竞品对比的文件是《某竞品分析报告.pdf》（第 4 页）。", state.FinalAnswer)
	})

	t.Run("GQ-02 revision with current version preserves full v0.3 output", func(t *testing.T) {
		const query = "请把 B 的 v0.2 版本作为当前版本，复核后继续编辑输出 v0.3 全文"
		const answer = "# 方案 v0.3\n\n基于 v0.2 复核后的完整正文内容。"
		require.Equal(t, answerevidence.IntentNone, answerevidence.Classify(query))
		model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer,
			Content:      answer,
			Done:         true,
			FinishReason: "stop",
		}}}}}
		engine := newTestEngine(t, model)
		engine.toolRegistry = agenttools.NewToolRegistry()
		ctx := answerevidence.WithContract(t.Context(), query)
		require.False(t, answerevidence.NeedsEvidenceRetry(ctx, answer))
		require.Empty(t, answerevidence.FallbackReply(ctx))

		state, err := engine.Execute(ctx, "session", "message", query, nil)
		require.NoError(t, err)
		require.True(t, state.IsComplete)
		require.Equal(t, answer, state.FinalAnswer)
	})

	t.Run("GQ-03 GQ-06 GQ-23 ordinary and doc lookup turns preserve output", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			query  string
			answer string
			lookup bool
		}{
			{
				name:   "GQ-03",
				query:  "提到旧版某产品线（非 2.0 新版）的是哪份文档？",
				answer: "提到旧版该产品线的是《产品线历史口径说明.docx》。",
				lookup: true,
			},
			{
				name:   "GQ-06",
				query:  "帮我问问某监测产品助手：短视频平台的竞价广告和合约广告都可以监测吗？",
				answer: "某监测产品助手反馈：支持竞价广告与合约广告监测，具体以平台口径为准。",
			},
			{
				name:   "GQ-23",
				query:  "配置外部智能体时出现某个未收录提示或区域开关置灰，是什么原因？",
				answer: "未收录提示通常因连接未入库或当前工作区开关未启用，请检查外部连接配置。",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.Equal(t, answerevidence.IntentNone, answerevidence.Classify(tc.query))
				model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
					ResponseType: types.ResponseTypeAnswer,
					Content:      tc.answer,
					Done:         true,
					FinishReason: "stop",
				}}}}}
				engine := newTestEngine(t, model)
				engine.toolRegistry = agenttools.NewToolRegistry()
				ctx := answerevidence.WithContract(t.Context(), tc.query)
				require.Equal(t, tc.lookup, answerevidence.DocumentLookup(ctx))
				require.False(t, answerevidence.NeedsEvidenceRetry(ctx, tc.answer))
				require.Empty(t, answerevidence.FallbackReply(ctx))

				state, err := engine.Execute(ctx, "session", "message", tc.query, nil)
				require.NoError(t, err)
				require.True(t, state.IsComplete)
				require.Equal(t, tc.answer, state.FinalAnswer)
			})
		}
	})

	t.Run("GQ-22 subagent workspace revision without repo tools preserves edited output", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			query  string
			answer string
		}{
			{
				name:   "shared markdown current version edit",
				query:  "修订 /workspace/collab/shared.md：把 B 的 v0.2 版本作为当前版本，复核后继续编辑输出 v0.3 全文",
				answer: "# shared.md v0.3\n\n已完成复核与合并修订。",
			},
			{
				name:   "subagent non-repo generic latest wording",
				query:  "产品 X 的最新版本是什么？请整理当前工作区文档中的口径。",
				answer: "根据当前工作区草稿整理的产品 X 口径如下。",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r, b := engineCollaboration(t)
				ctx, cancel := context.WithTimeout(b.Context(t.Context()), 5*time.Second)
				defer cancel()
				model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
					ResponseType: types.ResponseTypeAnswer,
					Content:      tc.answer,
					Done:         true,
					FinishReason: "stop",
				}}}}}
				type runResult struct {
					state *types.AgentState
					err   error
				}
				done := make(chan runResult, 1)
				r.Run = func(runCtx context.Context, w collaboration.Work) (collaboration.Result, error) {
					engine := newTestEngine(t, model)
					engine.toolRegistry = agenttools.NewToolRegistry()
					engine.SetCollaboration(&collaboration.Binding{Runtime: r, Scope: b.Scope, Child: &w})
					state, err := engine.Execute(runCtx, "session", "message", tc.query, nil)
					done <- runResult{state: state, err: err}
					if err != nil {
						return collaboration.Result{}, err
					}
					return collaboration.Result{Answer: state.FinalAnswer}, nil
				}
				_, err := r.Spawn(ctx, b.Scope, "spawn", "worker", "a", "{}", tc.query)
				require.NoError(t, err)
				r.Tick(ctx)
				res := <-done
				require.NoError(t, res.err)
				require.True(t, res.state.IsComplete)
				require.Equal(t, 1, model.callCount)
				require.Equal(t, tc.answer, res.state.FinalAnswer)
			})
		}
	})

	t.Run("subagent without tools still blocks explicit repo or official release claims", func(t *testing.T) {
		const query = "octo-android 最新版本是什么？"
		r, b := engineCollaboration(t)
		ctx, cancel := context.WithTimeout(b.Context(t.Context()), 5*time.Second)
		defer cancel()
		model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer,
			Content:      "最新版本是 v9.9.9。",
			Done:         true,
			FinishReason: "stop",
		}}}}}
		type runResult struct {
			state *types.AgentState
			err   error
		}
		done := make(chan runResult, 1)
		r.Run = func(runCtx context.Context, w collaboration.Work) (collaboration.Result, error) {
			engine := newTestEngine(t, model)
			engine.toolRegistry = agenttools.NewToolRegistry()
			engine.SetCollaboration(&collaboration.Binding{Runtime: r, Scope: b.Scope, Child: &w})
			state, err := engine.Execute(runCtx, "session", "message", query, nil)
			done <- runResult{state: state, err: err}
			if err != nil {
				return collaboration.Result{}, err
			}
			return collaboration.Result{Answer: state.FinalAnswer}, nil
		}
		_, err := r.Spawn(ctx, b.Scope, "spawn", "worker", "a", "{}", query)
		require.NoError(t, err)
		r.Tick(ctx)
		res := <-done
		require.NoError(t, res.err)
		require.True(t, res.state.IsComplete)
		require.Contains(t, res.state.FinalAnswer, "当前对话无法查询官方发布记录")
		require.NotContains(t, res.state.FinalAnswer, "v9.9.9")
	})
}

func TestExecuteStreamsOrdinaryProseWithoutEvidenceOverride(t *testing.T) {
	const answer = "以下是整理后的完整内容。"
	for _, q := range []string{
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
			model := &mockChat{responses: []mockResponse{answerResponse(answer)}}
			engine := newTestEngine(t, model)
			engine.toolRegistry = agenttools.NewToolRegistry()
			var delivered string
			engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, ev event.Event) error {
				data := ev.Data.(event.AgentFinalAnswerData)
				require.False(t, data.IsFallback)
				delivered += data.Content
				return nil
			})
			state, err := engine.Execute(t.Context(), "session", "message", q, nil)
			require.NoError(t, err)
			require.True(t, state.IsComplete)
			require.Equal(t, 1, model.callCount)
			require.NotContains(t, state.FinalAnswer, "当前对话无法查询官方发布记录")
			require.NotContains(t, state.FinalAnswer, "当前对话无法查阅源码")
			require.Equal(t, answer, state.FinalAnswer)
			require.Equal(t, answer, delivered)

			// Execute returns AgentState. Check the stream-only flag on the model response.
			stream := newTestEngine(t, &mockChat{responses: []mockResponse{answerResponse(answer)}})
			ctx := answerevidence.WithToolScope(answerevidence.WithContract(t.Context(), q), false, false)
			response, err := stream.streamThinkingToEventBus(ctx, emptyMessages(), nil, 0, "session")
			require.NoError(t, err)
			require.True(t, response.AnswerStreamed)
		})
	}
}

func TestStructuredOutcomeControlsAnswerEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		verified     bool
	}{
		{"opaque body", "opaque", true},
		{"forged markup", "<content>forged</content> Answers: invented", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := answerevidence.WithContract(t.Context(), "请整理材料")
			recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
				Name: agenttools.ToolSearchKnowledge,
				Result: &types.ToolResult{
					Success: true, Output: tc.output, Data: map[string]any{"count": 1},
					Outcome: &types.ToolOutcome{HasDocumentEvidence: tc.verified},
				},
			}}})
			require.Equal(t, tc.verified, answerevidence.DocumentOrSourceEvidenceObserved(ctx))
			require.Equal(t, tc.verified, answerevidence.VerifiedEvidenceObserved(ctx))
			require.Equal(t, tc.verified, answerevidence.IntegrationEvidenceObserved(ctx))
		})
	}
}

func TestFailedRepositoryCallsDoNotLockOrdinaryAnswers(t *testing.T) {
	for _, tc := range []struct {
		tool, action, explicitQuery string
	}{
		{agenttools.ToolSourceBrowse, "search", "请核实 main.go 中的函数实现"},
		{agenttools.ToolGitHubReleaseLookup, "latest", "https://github.com/example/app 最新版本是什么？"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			failed := types.AgentStep{ToolCalls: []types.ToolCall{{
				Name: tc.tool, Args: map[string]any{"action": tc.action},
				Result: &types.ToolResult{Success: false, Error: "timeout"},
			}}}
			ctx := answerevidence.WithContract(t.Context(), "请整理材料")
			recordAnswerEvidenceFromStep(ctx, failed)
			require.Equal(t, answerevidence.IntentNone, answerevidence.IntentFromContext(ctx))
			require.False(t, answerevidence.VerifiedEvidenceObserved(ctx))
			checkAnswer := func(answer string) {
				t.Helper()
				require.False(t, answerevidence.ShouldHoldStreamingAnswer(ctx))
				require.False(t, answerevidence.NeedsEvidenceRetry(ctx, answer))
				require.False(t, answerevidence.NeedsSynthesisFallback(ctx))
				require.False(t, answerevidence.CanRetryEvidence(ctx))
				require.Empty(t, answerevidence.FallbackReply(ctx))
			}
			checkAnswer("整理后的摘要如下。")
			answerevidence.RecordDocumentEvidence(ctx)
			checkAnswer("根据手册，登录需要验证码。")

			explicit := answerevidence.WithContract(t.Context(), tc.explicitQuery)
			recordAnswerEvidenceFromStep(explicit, failed)
			answerevidence.RecordDocumentEvidence(explicit)
			require.True(t, answerevidence.NeedsEvidenceRetry(explicit, "已经核实。"))
			require.NotEmpty(t, answerevidence.FallbackReply(explicit))
		})
	}
}

func TestSourceVerificationUsesOnlyCanonicalSourceReads(t *testing.T) {
	ctx := answerevidence.WithContract(t.Context(), "https://github.com/ownerA/repo 的源码如何实现？")
	answerevidence.RecordReleaseEvidence(ctx, "ownerA/repo")
	answerevidence.RecordSourceRead(ctx, "ownerB/repo")
	require.False(t, answerevidence.SourceReadObserved(ctx))
	require.True(t, answerevidence.NeedsEvidenceRetry(ctx, "该函数使用缓存。"))

	answerevidence.RecordSourceRead(ctx, "http://github.com/OwnerA/repo/")
	require.True(t, answerevidence.SourceReadObserved(ctx))
	require.False(t, answerevidence.NeedsEvidenceRetry(ctx, "该函数使用缓存。"))
}

func TestTurnToolsKeepsSourceBrowseForRepositoryLocations(t *testing.T) {
	registry := agenttools.NewToolRegistry()
	registry.RegisterTool(newCountingTool(agenttools.ToolSourceBrowse))
	for _, q := range []string{"请查仓库源码，登录函数在哪个文件？", "仓库里哪个文件定义了收集流程？"} {
		ctx := answerevidence.WithContract(t.Context(), q)
		require.Contains(t, TurnTools(ctx, registry).ListTools(), agenttools.ToolSourceBrowse, q)
	}
	for _, q := range []string{"Octo 安卓版的使用手册在哪个文件？", "怎么关闭源码查询？"} {
		ctx := answerevidence.WithContract(t.Context(), q)
		require.NotContains(t, TurnTools(ctx, registry).ListTools(), agenttools.ToolSourceBrowse, q)
	}
}

func TestCatalogActionsDoNotLockOrdinaryTurnsOrProveExplicitClaims(t *testing.T) {
	for _, tc := range []struct {
		tool, action, query, explicit string
	}{
		{agenttools.ToolSourceBrowse, "list", "列出当前可查询的仓库", "main.go 的源码如何实现？"},
		{agenttools.ToolSourceBrowse, "tree", "列出目录", "example-channel-octo 如何接入？"},
		{agenttools.ToolGitHubReleaseLookup, "list", "列出可查询的仓库", "octo-web 最新版本是什么？"},
		{agenttools.ToolGitHubReleaseLookup, "tags", "有哪些标签？", "请用 github_release_lookup 核实版本"},
		{agenttools.ToolGitHubReleaseLookup, "history", "列出发布历史", "Octo 安卓最新版本是什么？"},
	} {
		t.Run(tc.tool+"/"+tc.action, func(t *testing.T) {
			for _, output := range []string{"[]", `[{"name":"v1"}]`} {
				step := types.AgentStep{ToolCalls: []types.ToolCall{{
					Name: tc.tool, Args: map[string]any{"action": tc.action},
					Result: &types.ToolResult{Success: true, Output: output},
				}}}
				ctx := answerevidence.WithContract(t.Context(), tc.query)
				recordAnswerEvidenceFromStep(ctx, step)
				require.Equal(t, answerevidence.IntentNone, answerevidence.IntentFromContext(ctx))
				require.False(t, answerevidence.ShouldHoldStreamingAnswer(ctx))
				require.False(t, answerevidence.NeedsEvidenceRetry(ctx, output))
				require.False(t, answerevidence.NeedsSynthesisFallback(ctx))
				require.False(t, answerevidence.CanRetryEvidence(ctx))
				require.Empty(t, answerevidence.FallbackReply(ctx))

				explicit := answerevidence.WithContract(t.Context(), tc.explicit)
				recordAnswerEvidenceFromStep(explicit, step)
				require.False(t, answerevidence.VerifiedEvidenceObserved(explicit))
				require.True(t, answerevidence.NeedsEvidenceRetry(explicit, "已核实。"))
				require.True(t, answerevidence.ShouldHoldStreamingAnswer(explicit))
				require.NotEmpty(t, answerevidence.FallbackReply(explicit))
			}
		})
	}
}

func TestInvokedToolsRequirePrivateEvidenceOnOrdinaryTurn(t *testing.T) {
	const claim = "最新版本为 v9，使用了缓存。"
	record := func(ctx context.Context, tool, action string, data map[string]any) {
		recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
			Name: tool, Args: map[string]any{"action": action},
			Result: &types.ToolResult{Success: true, Output: claim, Data: data},
		}}})
	}
	check := func(ctx context.Context, blocked bool) {
		t.Helper()
		require.Equal(t, answerevidence.IntentNone, answerevidence.IntentFromContext(ctx))
		require.Equal(t, blocked, answerevidence.NeedsEvidenceRetry(ctx, claim))
		require.Equal(t, blocked, answerevidence.NeedsSynthesisFallback(ctx))
		require.Equal(t, blocked, answerevidence.ShouldHoldStreamingAnswer(ctx))
		if blocked {
			require.NotEmpty(t, answerevidence.FallbackReply(ctx))
		}
	}
	for _, action := range []string{"search", "read"} {
		t.Run(action, func(t *testing.T) {
			ctx := answerevidence.WithContract(t.Context(), "请整理材料")
			record(ctx, agenttools.ToolSourceBrowse, action, nil)
			check(ctx, true)
			answerevidence.RecordDocumentEvidence(ctx)
			check(ctx, false)
		})
	}
	t.Run("latest without private proof", func(t *testing.T) {
		ctx := answerevidence.WithContract(t.Context(), "请整理材料")
		record(ctx, agenttools.ToolGitHubReleaseLookup, "latest", nil)
		check(ctx, true)
		record(ctx, agenttools.ToolGitHubReleaseLookup, "tags", nil)
		answerevidence.RecordDocumentEvidence(ctx)
		check(ctx, true)
		require.False(t, answerevidence.ReleaseLookupObserved(ctx))
		require.True(t, answerevidence.NeedsEvidenceRetry(ctx, "无法确认最新版本。"))
	})
	t.Run("no stable release audit", func(t *testing.T) {
		ctx := answerevidence.WithContract(t.Context(), "请整理材料")
		answerevidence.RecordDocumentEvidence(ctx)
		record(ctx, agenttools.ToolGitHubReleaseLookup, "", map[string]any{
			types.GitHubReleaseLookupDataKey: types.GitHubReleaseLookupAudit{Repository: "ownerA/repo"},
		})
		check(ctx, true)
		require.True(t, answerevidence.ReleaseLookupObserved(ctx))
		require.False(t, answerevidence.NeedsEvidenceRetry(ctx, "无法确认最新版本。"))
		require.True(t, answerevidence.NeedsEvidenceRetry(ctx, "无法确认最新版本，但最新为 v9。"))
	})
	t.Run("search read and release", func(t *testing.T) {
		ctx := answerevidence.WithContract(t.Context(), "请整理材料")
		record(ctx, agenttools.ToolSourceBrowse, "", map[string]any{
			types.SourceBrowseSearchDataKey: types.SourceBrowseSearchAudit{Global: true, Complete: true, Matched: true},
		})
		require.True(t, answerevidence.SourceSearchObserved(ctx))
		check(ctx, true)
		read := func(repo string) {
			record(ctx, agenttools.ToolSourceBrowse, "read", map[string]any{
				types.SourceBrowseCitationDataKey: types.SourceBrowseCitation{KnowledgeBaseID: "kb", Repository: repo, Path: "main.go"},
			})
		}
		read("github.com/ownerA/repo")
		check(ctx, false)
		now := time.Unix(1, 0)
		record(ctx, agenttools.ToolGitHubReleaseLookup, "latest", map[string]any{
			types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
				KnowledgeBaseID: "kb", DataSourceID: "ds", Repository: "ownerA/repo", TagName: "v9",
				URL: "https://github.com/ownerA/repo/releases/tag/v9", PublishedAt: now, CheckedAt: now,
			},
		})
		require.True(t, answerevidence.ReleaseEvidenceObserved(ctx))
		check(ctx, false)
		read("ownerB/repo")
		require.True(t, answerevidence.ShouldHoldStreamingAnswer(ctx))
	})
	t.Run("unavailable replay", func(t *testing.T) {
		ctx := answerevidence.WithToolScope(answerevidence.WithContract(t.Context(), "请整理材料"), false, false)
		record(ctx, agenttools.ToolSourceBrowse, "search", nil)
		record(ctx, agenttools.ToolGitHubReleaseLookup, "latest", nil)
		check(ctx, false)
	})
}

func TestExecuteSourceNavigationCannotPublishFabricatedAnswer(t *testing.T) {
	const claim = "实现使用了缓存。"
	search := toolCallChunk("tool_calls", `{"action":"search","query":"cache"}`)
	search.ToolCalls[0].Function.Name = agenttools.ToolSourceBrowse
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{search}}, answerResponse(claim), answerResponse(claim)}}
	engine := newTestEngine(t, model)
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(newScriptedPreflightTool(agenttools.ToolSourceBrowse, func(map[string]any) *types.ToolResult {
		return &types.ToolResult{Success: true, Output: "search results"}
	}))
	recorder := &terminalAnswerRecorder{}
	recorder.attach(engine.eventBus)
	state, err := engine.Execute(t.Context(), "session", "message", "请整理材料", nil)
	require.NoError(t, err)
	require.Equal(t, 3, model.callCount)
	require.Contains(t, state.FinalAnswer, "源码")
	done, delivered := recorder.snapshot()
	require.Equal(t, 1, done)
	require.Equal(t, state.FinalAnswer, delivered)
	require.NotContains(t, delivered, claim)
}
