package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestChannelWaitResumeOnlyReplaysFinalReadOnlyWait(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args  string
		trailing, allowed bool
	}{
		{"legacy", "wait_agent", `{"timeout_ms":1000}`, false, true},
		{"unified", "delegate_agent", `{"action":"wait"}`, false, true},
		{"bounded", "delegate_agent", `{"timeout_ms":1700,"action":"wait"}`, false, true},
		{"expired bound", "delegate_agent", `{"action":"wait","timeout_ms":999}`, false, false},
		{"duplicate action", "delegate_agent", `{"action":"assign","action":"wait"}`, false, false},
		{"duplicate timeout", "delegate_agent", `{"action":"wait","timeout_ms":1000,"timeout_ms":2000}`, false, false},
		{"send", "delegate_agent", `{"action":"send_message","target":"internal:review","message":"go"}`, false, false},
		{"extra field", "delegate_agent", `{"action":"wait","assignments":[]}`, false, false},
		{"pending write", "delegate_agent", `{"action":"wait"}`, true, false},
		{"other tool", "spawn_agent", `{}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChannelTestTurn(t)
			ctx := WithChannelCheckpoint(f.ctx, "receipt", func(context.Context, string) error { return nil })
			r := f.service.Runtime
			b, err := r.AcquireRecoverableParent(ctx, f.scope, strings.Repeat("a", 64))
			require.NoError(t, err)
			require.NoError(t, r.ConfigureLocal(ctx, f.scope, b.ParentOwner, nil))
			req := &types.QARequest{
				Session:            &types.Session{ID: f.scope.SessionID, TenantID: f.scope.TenantID},
				AssistantMessageID: f.scope.ID, UserMessageID: "user-message", Query: "compare two reports",
				CustomAgent:      &types.CustomAgent{ID: "a", TenantID: f.scope.TenantID},
				KnowledgeBaseIDs: []string{"kb"},
			}
			request, err := json.Marshal(types.ResumableAgentRequest{
				AgentID: req.CustomAgent.ID, AgentTenantID: f.scope.TenantID, Query: req.Query,
				UserMessageID: req.UserMessageID, KnowledgeBaseIDs: req.KnowledgeBaseIDs,
			})
			require.NoError(t, err)
			pending := agent.PendingRound{
				BlockedIndex: 1, Step: types.AgentStep{ToolCalls: []types.ToolCall{{ID: "first", Name: "read_file"}}},
				Calls: []agent.PendingCall{{ID: "first", Name: "read_file", Arguments: `{}`}, {ID: "pending", Name: tc.tool, Arguments: tc.args}},
			}
			if tc.trailing {
				pending.Calls = append(pending.Calls, agent.PendingCall{ID: "later", Name: "spawn_agent", Arguments: `{}`})
			}
			raw, err := json.Marshal(agent.RunSnapshot{
				Version: agent.RunSnapshotVersion, CollaborationWait: true, Query: req.Query, Request: request, PendingRound: pending,
			})
			require.NoError(t, err)
			require.NoError(t, b.SaveWait(ctx, raw, time.Now().Add(time.Minute)))
			_, err = ChannelWaitResume(ctx, f.service.db, req)
			require.ErrorIs(t, err, collaboration.ErrConflict, "the original owner's live lease wins")
			require.NoError(t, r.Store.Change(ctx, f.scope, func(g *collaboration.Group) error {
				g.ParentLease = time.Now().Add(-time.Second)
				return nil
			}))
			resumed, err := ChannelWaitResume(ctx, f.service.db, req)
			if !tc.allowed {
				require.ErrorIs(t, err, collaboration.ErrScope)
				require.Nil(t, req.Resume)
				require.Empty(t, channelCheckpointFrom(resumed).saved)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, req.Resume)
			require.Equal(t, raw, req.Resume.Snapshot)
			require.Equal(t, raw, channelCheckpointFrom(resumed).saved)
		})
	}
}

func TestChannelWaitResumeRechecksSourcesAcrossOpenLibraryChanges(t *testing.T) {
	for _, tc := range []struct {
		name      string
		open      bool
		savedKB   []string
		currentKB []string
		savedIDs  []string
		currentID []string
		savedTags []types.TagScope
		curTags   []types.TagScope
		refs      []*types.SearchResult
		wantErr   bool
	}{
		{
			name: "open add unrelated", open: true,
			savedKB: []string{"kb"}, currentKB: []string{"kb", "added"},
			refs: []*types.SearchResult{{ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb"}},
		},
		{
			name: "open remove unrelated", open: true,
			savedKB: []string{"kb", "removed"}, currentKB: []string{"kb"},
			refs: []*types.SearchResult{{ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb"}},
		},
		{
			name: "open revoked saved source", open: true,
			savedKB: []string{"kb", "other"}, currentKB: []string{"other"},
			refs:    []*types.SearchResult{{ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb"}},
			wantErr: true,
		},
		{
			name: "open complete scope replacement", open: true,
			savedKB: []string{"kb"}, currentKB: []string{"other"},
			wantErr: true,
		},
		{
			name: "restricted unchanged", savedKB: []string{"kb"}, currentKB: []string{"kb"},
		},
		{
			name: "restricted add", savedKB: []string{"kb"}, currentKB: []string{"kb", "other"},
			wantErr: true,
		},
		{
			name: "restricted remove", savedKB: []string{"kb", "other"}, currentKB: []string{"kb"},
			wantErr: true,
		},
		{
			name: "open explicit document changed", open: true,
			savedKB: []string{"kb"}, currentKB: []string{"kb", "other"},
			savedIDs: []string{"doc-1"}, currentID: []string{"doc-2"},
			wantErr: true,
		},
		{
			name: "open tag scope revoked", open: true,
			savedKB: []string{"kb"}, currentKB: []string{"kb", "other"},
			savedTags: []types.TagScope{{KnowledgeBaseID: "kb", TagIDs: []string{"tag-a"}}},
			curTags:   []types.TagScope{{KnowledgeBaseID: "other", TagIDs: []string{"tag-b"}}},
			wantErr:   true,
		},
		{
			name: "open explicit document preserved", open: true,
			savedKB: []string{"kb"}, currentKB: []string{"kb", "added"},
			savedIDs: []string{"doc-1"}, currentID: []string{"doc-1"},
			refs: []*types.SearchResult{{ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb"}},
		},
		{
			name: "open tag scope preserved after unrelated removal", open: true,
			savedKB: []string{"kb", "removed"}, currentKB: []string{"kb"},
			savedTags: []types.TagScope{{KnowledgeBaseID: "kb", TagIDs: []string{"tag-a"}}},
			curTags:   []types.TagScope{{KnowledgeBaseID: "kb", TagIDs: []string{"tag-a"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, resumed, err := runChannelResumeCase(t, tc.open, tc.savedKB, tc.currentKB,
				tc.savedIDs, tc.currentID, tc.savedTags, tc.curTags, tc.refs)
			if tc.wantErr {
				require.ErrorIs(t, err, collaboration.ErrScope)
				require.Nil(t, req.Resume)
				require.Empty(t, channelCheckpointFrom(resumed).saved)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, req.Resume)
			require.NotEmpty(t, channelCheckpointFrom(resumed).saved)
		})
	}
}

func TestChannelWaitResumeCompletedSourceManifestFailsClosed(t *testing.T) {
	t.Run("revoked completed source with nil final refs", func(t *testing.T) {
		called := false
		req, resumed, err := runChannelWaitManifestCase(t, true, []string{"kb-a", "kb-b"}, []string{"kb-b"}, "kb-a", true,
			func(context.Context, *types.QARequest, []types.ResumeSource) error {
				called = true
				return nil
			})
		require.ErrorIs(t, err, collaboration.ErrScope)
		require.Nil(t, req.Resume)
		require.Empty(t, channelCheckpointFrom(resumed).saved)
		require.False(t, called, "the per-source KB check rejects before replay validation")
	})

	t.Run("legacy snapshot without source manifest", func(t *testing.T) {
		req, _, err := runChannelWaitManifestCase(t, true, []string{"kb-a"}, []string{"kb-a"}, "kb-a", false, nil)
		require.ErrorIs(t, err, collaboration.ErrScope)
		require.Nil(t, req.Resume)
	})

	t.Run("validator rejects changed source", func(t *testing.T) {
		req, _, err := runChannelWaitManifestCase(t, true, []string{"kb-a"}, []string{"kb-a"}, "kb-a", true,
			func(context.Context, *types.QARequest, []types.ResumeSource) error {
				return errors.New("revision changed")
			})
		require.ErrorIs(t, err, collaboration.ErrScope)
		require.Nil(t, req.Resume)
	})

	t.Run("unchanged source is validated before resume", func(t *testing.T) {
		called := false
		req, resumed, err := runChannelWaitManifestCase(t, true, []string{"kb-a"}, []string{"kb-a", "unrelated"}, "kb-a", true,
			func(_ context.Context, _ *types.QARequest, sources []types.ResumeSource) error {
				called = true
				require.Len(t, sources, 1)
				require.Equal(t, "kb-a", sources[0].KnowledgeBaseID)
				require.Equal(t, "doc-a", sources[0].KnowledgeID)
				return nil
			})
		require.NoError(t, err)
		require.True(t, called)
		require.NotNil(t, req.Resume)
		require.NotEmpty(t, channelCheckpointFrom(resumed).saved)
	})

	t.Run("restricted source scope change", func(t *testing.T) {
		req, _, err := runChannelWaitManifestCase(t, false, []string{"kb-a", "kb-b"}, []string{"kb-b"}, "kb-a", true, nil)
		require.ErrorIs(t, err, collaboration.ErrScope)
		require.Nil(t, req.Resume)
	})

	t.Run("restricted unchanged source passes", func(t *testing.T) {
		req, _, err := runChannelWaitManifestCase(t, false, []string{"kb-a"}, []string{"kb-a"}, "kb-a", true,
			func(_ context.Context, _ *types.QARequest, sources []types.ResumeSource) error {
				require.Len(t, sources, 1)
				return nil
			})
		require.NoError(t, err)
		require.NotNil(t, req.Resume)
	})
}

func TestChannelLegacyOriginCheckpointResumesWithCurrentAuthorization(t *testing.T) {
	f := newChannelTestTurn(t)
	// A fresh process rebuilds AgentConfig from the saved Agent, so recovery
	// must hash the pre-default collaboration policy, not the copy normalized
	// and mutated by the first attachment.
	restartConfig := f.cfg.Collaboration.Clone()
	legacyCtx := WithChannelCheckpoint(f.ctx, "legacy-origin-hint", func(context.Context, string) error { return nil })
	first := f.attachWithContext(legacyCtx, t)
	snapshot := []byte(`{"version":1,"legacy_origin":true}`)
	require.NoError(t, f.service.Runtime.Store.Change(legacyCtx, f.scope, func(g *collaboration.Group) error {
		if g.RootQuery == "" {
			g.RootQuery = "compare two reports"
		}
		return nil
	}))
	require.NoError(t, first.parent.SaveWait(legacyCtx, snapshot, time.Now().Add(time.Minute)))
	require.NoError(t, f.service.releaseChannel(first, false, nil))
	require.NoError(t, f.service.Runtime.Store.Change(legacyCtx, f.scope, func(g *collaboration.Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		return nil
	}))

	recoverCtx := WithChannelCheckpoint(f.ctx, "current-origin-hint", func(context.Context, string) error { return nil })
	recoverCtx = WithLegacyChannelCheckpointOrigins(recoverCtx, "legacy-origin-hint")
	channelCheckpointFrom(recoverCtx).saved = snapshot
	f.cfg.Collaboration = restartConfig
	recovered := f.attachWithContext(recoverCtx, t)
	require.True(t, recovered.recovered)
	group, err := f.service.Runtime.Store.Read(recoverCtx, f.scope)
	require.NoError(t, err)
	require.Equal(t, snapshot, group.ParentWait.Snapshot)
	require.False(t, group.Rebinding)
}

func runChannelResumeCase(
	t *testing.T, open bool, savedKB, currentKB, savedIDs, currentIDs []string,
	savedTags, currentTags []types.TagScope, refs []*types.SearchResult,
) (*types.QARequest, context.Context, error) {
	t.Helper()
	f := newChannelTestTurn(t)
	ctx := WithChannelCheckpoint(f.ctx, "receipt", func(context.Context, string) error { return nil })
	if open {
		ctx = types.WithIMOriginals(ctx, "open-release-1")
	}
	r := f.service.Runtime
	b, err := r.AcquireRecoverableParent(ctx, f.scope, strings.Repeat("a", 64))
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, f.scope, b.ParentOwner, nil))
	req := &types.QARequest{
		Session:            &types.Session{ID: f.scope.SessionID, TenantID: f.scope.TenantID},
		AssistantMessageID: f.scope.ID, UserMessageID: "user-message", Query: "compare two reports",
		CustomAgent:      &types.CustomAgent{ID: "a", TenantID: f.scope.TenantID},
		KnowledgeBaseIDs: currentKB,
		KnowledgeIDs:     currentIDs,
		TagScopes:        currentTags,
	}
	request, err := json.Marshal(types.ResumableAgentRequest{
		AgentID: req.CustomAgent.ID, AgentTenantID: f.scope.TenantID, Query: req.Query,
		UserMessageID: req.UserMessageID, KnowledgeBaseIDs: savedKB,
		KnowledgeIDs: savedIDs, TagScopes: savedTags,
	})
	require.NoError(t, err)
	pending := agent.PendingRound{
		BlockedIndex: 1,
		Step:         types.AgentStep{ToolCalls: []types.ToolCall{{ID: "first", Name: "read_file"}}},
		Calls: []agent.PendingCall{
			{ID: "first", Name: "read_file", Arguments: `{}`},
			{ID: "pending", Name: "delegate_agent", Arguments: `{"action":"wait"}`},
		},
	}
	snapshot := agent.RunSnapshot{
		Version: agent.RunSnapshotVersion, CollaborationWait: true, Query: req.Query,
		Request: request, PendingRound: pending,
	}
	if len(refs) > 0 {
		sources := make([]types.ResumeSource, 0, len(refs))
		for _, ref := range refs {
			sum := sha256.Sum256([]byte(ref.Content))
			sources = append(sources, types.ResumeSource{
				KnowledgeBaseID: ref.KnowledgeBaseID, KnowledgeID: ref.KnowledgeID, ChunkID: ref.ID,
				ContentRevision: ref.ContentRevision, Digest: fmt.Sprintf("%x", sum),
			})
		}
		snapshot.SourceManifestVersion = agent.RunSourceManifestVersion
		snapshot.CompletedSteps = []types.AgentStep{{ToolCalls: []types.ToolCall{{
			ID: "search-1", Name: agenttools.ToolSearchKnowledge,
			Result: &types.ToolResult{Success: true, Output: "kb-a token from completed search"},
		}}}}
		snapshot.SourceManifest = []types.StepSourceEvidence{{
			Step: 0, Call: 0, ToolCallID: "search-1", ToolName: agenttools.ToolSearchKnowledge,
			Complete: true, Sources: sources,
		}}
		f.capability.ValidateResumeSources = func(check context.Context, _ *types.QARequest, sources []types.ResumeSource) error {
			for _, source := range sources {
				if !types.IMKnowledgeScopeAllows(check, source.KnowledgeBaseID) {
					return collaboration.ErrScope
				}
			}
			return nil
		}
		ctx = types.WithChannelCollaboration(ctx, f.capability)
	}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.NoError(t, b.SaveWait(ctx, raw, time.Now().Add(time.Minute)))
	require.NoError(t, r.Store.Change(ctx, f.scope, func(g *collaboration.Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		return nil
	}))
	ctx = types.WithIMKnowledgeScope(ctx, currentKB)
	resumed, err := ChannelWaitResume(ctx, f.service.db, req)
	return req, resumed, err
}

func runChannelWaitManifestCase(
	t *testing.T, open bool, savedKB, currentKB []string, searchKB string, includeManifest bool,
	validate func(context.Context, *types.QARequest, []types.ResumeSource) error,
) (*types.QARequest, context.Context, error) {
	t.Helper()
	f := newChannelTestTurn(t)
	f.capability.ValidateResumeSources = validate
	ctx := WithChannelCheckpoint(f.ctx, "receipt", func(context.Context, string) error { return nil })
	ctx = types.WithChannelCollaboration(ctx, f.capability)
	if open {
		ctx = types.WithIMOriginals(ctx, "open-release-1")
	}
	r := f.service.Runtime
	b, err := r.AcquireRecoverableParent(ctx, f.scope, strings.Repeat("a", 64))
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, f.scope, b.ParentOwner, nil))
	req := &types.QARequest{
		Session:            &types.Session{ID: f.scope.SessionID, TenantID: f.scope.TenantID},
		AssistantMessageID: f.scope.ID, UserMessageID: "user-message", Query: "compare two reports",
		CustomAgent:      &types.CustomAgent{ID: "a", TenantID: f.scope.TenantID},
		KnowledgeBaseIDs: currentKB,
	}
	request, err := json.Marshal(types.ResumableAgentRequest{
		AgentID: req.CustomAgent.ID, AgentTenantID: f.scope.TenantID, Query: req.Query,
		UserMessageID: req.UserMessageID, KnowledgeBaseIDs: savedKB,
	})
	require.NoError(t, err)
	pending := agent.PendingRound{
		BlockedIndex: 1,
		Step:         types.AgentStep{ToolCalls: []types.ToolCall{{ID: "first", Name: "read_file"}}},
		Calls: []agent.PendingCall{
			{ID: "first", Name: "read_file", Arguments: `{}`},
			{ID: "pending", Name: "delegate_agent", Arguments: `{"action":"wait"}`},
		},
	}
	snapshot := agent.RunSnapshot{
		Version: agent.RunSnapshotVersion, CollaborationWait: true, Query: req.Query,
		Request: request, PendingRound: pending,
	}
	if searchKB != "" {
		output := searchKB + " token from completed search"
		snapshot.CompletedSteps = []types.AgentStep{{ToolCalls: []types.ToolCall{{
			ID: "search-1", Name: agenttools.ToolSearchKnowledge,
			Result: &types.ToolResult{Success: true, Output: output},
		}}}}
		if includeManifest {
			sum := sha256.Sum256([]byte(output))
			snapshot.SourceManifestVersion = agent.RunSourceManifestVersion
			snapshot.SourceManifest = []types.StepSourceEvidence{{
				Step: 0, Call: 0, ToolCallID: "search-1", ToolName: agenttools.ToolSearchKnowledge,
				Complete: true,
				Sources: []types.ResumeSource{{
					KnowledgeBaseID: searchKB, KnowledgeID: "doc-a", ChunkID: "chunk-a",
					ContentRevision: 1, Digest: fmt.Sprintf("%x", sum),
				}},
			}}
		}
	}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.NoError(t, b.SaveWait(ctx, raw, time.Now().Add(time.Minute)))
	require.NoError(t, r.Store.Change(ctx, f.scope, func(g *collaboration.Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		return nil
	}))
	ctx = types.WithIMKnowledgeScope(ctx, currentKB)
	resumed, err := ChannelWaitResume(ctx, f.service.db, req)
	return req, resumed, err
}
