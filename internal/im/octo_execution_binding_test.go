package im

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type disabledBindingTenant struct{ fileIngestionTenantService }

func (*disabledBindingTenant) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id, Status: "disabled"}, nil
}

func TestOctoExecutionBindingRecheck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed bool
		change  func(*resendFixture, *types.CustomAgentConfig)
	}{
		{"additional library", true, func(f *resendFixture, _ *types.CustomAgentConfig) {
			f.adapter.setKnowledgeBaseIDs([]string{"kb", "extra"})
		}},
		{"generation settings", true, func(_ *resendFixture, c *types.CustomAgentConfig) {
			c.SystemPrompt, c.Temperature, c.MaxIterations, c.ModelID = "updated", 0.3, 25, "next"
		}},
		{"additional tool", true, func(_ *resendFixture, c *types.CustomAgentConfig) {
			c.AllowedTools = append(c.AllowedTools, tools.ToolReadDocument)
		}},
		{"removed library", false, func(f *resendFixture, _ *types.CustomAgentConfig) {
			f.adapter.setKnowledgeBaseIDs([]string{"other"})
		}},
		{"membership", false, func(f *resendFixture, _ *types.CustomAgentConfig) { f.adapter.revoked.Store(true) }},
		{"disabled tenant", false, func(f *resendFixture, _ *types.CustomAgentConfig) { f.service.tenantService = &disabledBindingTenant{} }},
		{"file delivery", false, func(f *resendFixture, _ *types.CustomAgentConfig) { f.transport.allow = false }},
		{"disabled entry", false, func(_ *resendFixture, c *types.CustomAgentConfig) { c.AllowAsEntry = new(bool) }},
		{"mode", false, func(_ *resendFixture, c *types.CustomAgentConfig) { c.AgentMode = types.AgentModeQuickAnswer }},
		{"tool replaced in place", false, func(_ *resendFixture, c *types.CustomAgentConfig) { c.AllowedTools[0] = tools.ToolReadDocument }},
		{"sandbox", false, func(_ *resendFixture, c *types.CustomAgentConfig) { c.SandboxConfigID = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResendFixture(t)
			cfg := &f.service.agentService.(*stubIMAgentService).agent.Config
			cfg.AllowedTools = []string{tools.ToolSearchKnowledge}
			req := f.admit(t, "owner", "group", "query", "")
			b := req.octoBinding
			_, err := b.recheck(req.ctx)
			require.NoError(t, err)
			tc.change(f, cfg)
			_, err = b.recheck(req.ctx)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrScopeDenied)
			}
			require.Equal(t, []string{"kb"}, b.admittedScope.KnowledgeBaseIDs)
			require.Equal(t, []string{tools.ToolSearchKnowledge}, b.admittedAgentCfg.AllowedTools)
		})
	}
}

func TestOctoExecutionBindingMapping(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "query", "")
	b := req.octoBinding
	db := f.service.db
	check := func(allowed bool) {
		t.Helper()
		_, err := b.recheck(req.ctx)
		if allowed {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, ErrScopeDenied)
		}
	}
	legacy := *b
	legacy.admittedScope, legacy.admittedAgentCfg = nil, nil
	_, err := legacy.recheck(req.ctx)
	require.NoError(t, err)
	cfg := &f.service.agentService.(*stubIMAgentService).agent.Config
	cfg.Temperature++
	_, err = legacy.recheck(req.ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	cfg.Temperature--
	f.adapter.setKnowledgeBaseIDs([]string{"kb", "extra"})
	_, err = legacy.recheck(req.ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	check(true)
	live, err := authorizeExecution(req.ctx, b.adapter, req.channel, &b.msg)
	require.NoError(t, err)
	stamp := func(scope *ExecutionScope) {
		require.NoError(t, db.Exec("UPDATE im_channel_sessions SET metadata=? WHERE id=?", []byte(sessionScopeMetadata(scope)), b.mappingID).Error)
	}
	stamp(live)
	check(true)
	other := *live
	other.Revision = "unrelated"
	stamp(&other)
	check(false)
	stamp(live)
	require.NoError(t, db.Exec("UPDATE im_channel_sessions SET status='inactive' WHERE id=?", b.mappingID).Error)
	check(false)
	require.NoError(t, db.Exec("UPDATE im_channel_sessions SET status='active', deleted_at=CURRENT_TIMESTAMP WHERE id=?", b.mappingID).Error)
	check(false)
}

func TestOctoExecutionBindingProbeDeadline(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "query", "")
	b := req.octoBinding
	ctx, cancel := context.WithTimeout(req.ctx, -time.Second)
	defer cancel()
	_, err := b.liveChannel(ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = b.recheck(ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	var target string
	var failure error
	require.NoError(t, f.service.db.Callback().Query().Before("gorm:query").Register("test:probe_error", func(tx *gorm.DB) {
		if tx.Statement.Table == target {
			_ = tx.AddError(failure)
		}
	}))
	for _, table := range []string{"im_channels", "im_channel_sessions", "sessions"} {
		target = table
		failure = fmt.Errorf("lookup: %w", context.DeadlineExceeded)
		_, err = b.recheck(req.ctx)
		require.ErrorIs(t, err, ErrScopeDenied)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		failure = gorm.ErrRecordNotFound
		_, err = b.recheck(req.ctx)
		require.ErrorIs(t, err, ErrScopeDenied)
		require.NotErrorIs(t, err, context.DeadlineExceeded)
	}
}

func TestOctoQueuedTurnKeepsAdmittedLibraries(t *testing.T) {
	f := newBridgeFixture(t)
	f.send(t, f.input(t, "owner", "group", "query"))
	require.Len(t, f.service.qaQueue.queue, 1)
	req := f.service.qaQueue.dequeue()
	defer req.cancel()
	f.adapter.setKnowledgeBaseIDs([]string{"kb", "added"})
	seen := make(chan []string, 1)
	f.sessions.run = func(_ context.Context, in *types.QARequest, _ *event.EventBus) error {
		seen <- in.KnowledgeBaseIDs
		return context.Canceled
	}
	f.service.executeQARequest(req)
	select {
	case ids := <-seen:
		require.Equal(t, []string{"kb"}, ids)
	default:
		t.Fatal("scope expansion cancelled the queued turn")
	}
}

func TestAgentSecurityCovers(t *testing.T) {
	scope := &ExecutionScope{AllowSandboxSkills: true, AllowPublicWeb: true}
	base := types.CustomAgentConfig{
		AccessLevel: types.AssistantAccessConfirm, WebSearchEnabled: true,
		SkillsSelectionMode: "selected", SelectedSkills: []string{"one"},
		IMManagedSandbox: &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"first"}},
		ManagedSandbox:   &types.ManagedSandboxSelection{Profile: "data", CandidateIDs: []string{"second"}},
	}
	require.False(t, agentSecurityCovers(&base, nil, scope))
	for _, tc := range []struct {
		name    string
		allowed bool
		change  func(*types.CustomAgentConfig)
	}{
		{"selected expanded", true, func(c *types.CustomAgentConfig) { c.SelectedSkills = []string{"extra", "one"} }},
		{"selected to all", true, func(c *types.CustomAgentConfig) { c.SkillsSelectionMode = "all" }},
		{"selected replaced", false, func(c *types.CustomAgentConfig) { c.SelectedSkills = []string{"extra"} }},
		{"skills disabled", false, func(c *types.CustomAgentConfig) { c.SkillsSelectionMode = "none" }},
		{"web", false, func(c *types.CustomAgentConfig) { c.WebSearchEnabled = false }},
		{"defaults removed", false, func(c *types.CustomAgentConfig) { c.AllowedTools = []string{} }},
		{"read only", false, func(c *types.CustomAgentConfig) { c.AccessLevel = types.AssistantAccessReadOnly }},
		{"write", true, func(c *types.CustomAgentConfig) { c.AccessLevel = types.AssistantAccessAutoWrite }},
		{"managed disabled", false, func(c *types.CustomAgentConfig) { c.ManagedSandbox = nil }},
		{"candidate removed", false, func(c *types.CustomAgentConfig) {
			c.IMManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"extra"}}
		}},
		{"candidate added", true, func(c *types.CustomAgentConfig) {
			c.IMManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"first", "extra"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := base
			tc.change(&current)
			require.Equal(t, tc.allowed, agentSecurityCovers(&base, &current, scope))
		})
	}
	all := base
	all.SkillsSelectionMode = "all"
	require.False(t, agentSecurityCovers(&all, &base, scope))
	none := base
	none.SkillsSelectionMode = "none"
	none.AllowedTools = []string{}
	require.True(t, agentSecurityCovers(&none, &base, scope))
}
