package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"

	"github.com/Tencent/WeKnora/internal/types"
)

const (
	channelCollaborationPrefix = "imc:"
	channelCancellationTimeout = time.Second
)

// A durable worker record is not a channel credential. Only the process which
// admitted this particular message can look up these immutable worker grants.
type channelCollaborationTurn struct {
	capability *types.ChannelCollaboration
	principal  types.Principal
	language   string
	workers    map[string]channelWorkerGrant
	parent     *collaboration.Binding
	live       context.Context
	cancel     context.CancelFunc
	released   chan struct{}
	revision   atomic.Int64
}

func isChannelCollaborationScope(scope collaboration.Scope) bool {
	return strings.HasPrefix(scope.UserID, channelCollaborationPrefix)
}

// Correlate the native viewer and the whole conversation, including private
// chats where ChatID can be empty. Do not store native sender IDs in user_id.
func channelCollaborationScope(
	ctx context.Context, c *types.ChannelCollaboration, sessionID, messageID string,
) (collaboration.Scope, error) {
	p, ok := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	user, _ := types.UserIDFromContext(ctx)
	if c == nil || c.Reauthorize == nil || c.TenantID == 0 || c.TenantID != tenant ||
		c.ChannelID == "" || c.Platform == "" || c.SenderID == "" || sessionID == "" || messageID == "" ||
		c.SessionID != sessionID || !ok || p.Type != types.PrincipalIMUser || p.ActingVia != "" ||
		p.ID != fmt.Sprintf("%d:%s:%s:%s", tenant, c.ChannelID, c.Platform, c.SenderID) ||
		types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM ||
		user != fmt.Sprintf("system-%d", tenant) || types.TenantRoleFromContext(ctx) != types.TenantRoleViewer ||
		!types.HasIMKnowledgeScope(ctx) {
		return collaboration.Scope{}, collaboration.ErrScope
	}
	identity, err := json.Marshal([]string{
		p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.ThreadID, c.ScopeID, sessionID, messageID,
	})
	if err != nil {
		return collaboration.Scope{}, collaboration.ErrScope
	}
	digest := sha256.Sum256(identity)
	return collaboration.Scope{
		TenantID: tenant, UserID: channelCollaborationPrefix + hex.EncodeToString(digest[:16]),
		SessionID: sessionID, ID: messageID,
	}, nil
}

func (s *AgentCollaboration) channelTurn(scope collaboration.Scope) *channelCollaborationTurn {
	value, ok := s.channelTurns.Load(scope)
	if !ok {
		return nil
	}
	t := value.(*channelCollaborationTurn)
	if t.live.Err() != nil {
		return nil
	}
	return t
}

// Closing the originating turn or losing native authorization also revokes
// queued children. An individual child timing out does not revoke its peers.
func (s *AgentCollaboration) releaseChannel(t *channelCollaborationTurn, interrupt bool) error {
	if !s.channelTurns.CompareAndDelete(t.parent.Scope, t) {
		return nil
	}
	// Stop local work immediately, including while storage is unavailable.
	// Only the caller which removed the capability may signal completion.
	defer close(t.released)
	t.cancel()
	if !interrupt {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), channelCancellationTimeout)
	defer cancel()
	return s.Runtime.Cancel(t.parent.Context(ctx), t.parent.Scope)
}

// A fast model can return context.Canceled before the group's cancellation
// CAS commits. Fence only the result hand-off, never model cancellation or a
// database transaction. A stuck driver cannot hold the scheduler indefinitely.
func (t *channelCollaborationTurn) awaitChannelRelease() {
	if t.live.Err() == nil {
		return
	}
	select {
	case <-t.released:
	case <-time.After(channelCancellationTimeout):
	}
}

func (s *AgentCollaboration) authorizeChannel(ctx context.Context, t *channelCollaborationTurn) error {
	if t == nil || t.live.Err() != nil {
		return collaboration.ErrScope
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := t.capability.Reauthorize(ctx); err != nil {
		if ctx.Err() == nil {
			_ = s.releaseChannel(t, true)
		}
		return collaboration.ErrScope
	}
	if t.live.Err() != nil {
		return collaboration.ErrScope
	}
	return ctx.Err()
}

func (s *AgentCollaboration) attachChannel(
	ctx context.Context, engine *agent.AgentEngine, registry *tools.ToolRegistry,
	cfg *types.AgentConfig, sessionID, messageID string,
) (bool, error) {
	b := collaboration.FromContext(ctx)
	if b != nil && isChannelCollaborationScope(b.Scope) {
		return true, s.attachChannelWorker(ctx, b, engine, registry, cfg, sessionID)
	}
	c := types.ChannelCollaborationFromContext(ctx)
	p, _ := types.PrincipalFromContext(ctx)
	if c == nil {
		// An IM platform without an adapter remains a single-agent platform.
		channel := p.Type == types.PrincipalIMUser || types.HasIMKnowledgeScope(ctx)
		if channel && b != nil {
			return true, collaboration.ErrScope
		}
		return channel, nil
	}
	if b != nil || cfg == nil || cfg.SkillInstallMode() {
		return true, collaboration.ErrScope
	}
	if cfg.Collaboration != nil && cfg.Collaboration.Mode == types.CollaborationModeOff {
		return true, nil
	}
	scope, err := channelCollaborationScope(ctx, c, sessionID, messageID)
	if err != nil {
		return true, collaboration.ErrScope
	}
	workers, err := channelWorkerGrants(ctx, cfg, registry.ListTools())
	if err != nil {
		return true, err
	}
	// One admission covers the atomic initial batch. Subsequent assignments
	// are reauthorized by the execution guard on the parent tool call.
	if c.Reauthorize(ctx) != nil {
		return true, collaboration.ErrScope
	}
	if err := s.bindChannelInstructions(ctx, c, workers); err != nil {
		return true, err
	}
	b, err = s.acquireChannelParent(ctx, scope, c, cfg.Collaboration, workers)
	if err != nil {
		return true, err
	}
	live, cancel := context.WithCancel(context.Background())
	t := &channelCollaborationTurn{
		capability: c, principal: p, language: types.LanguageFromContextOrDefault(ctx),
		workers: workers, parent: b, live: live, cancel: cancel, released: make(chan struct{}),
	}
	if _, loaded := s.channelTurns.LoadOrStore(scope, t); loaded {
		cancel()
		b.End(false)
		return true, collaboration.ErrConflict
	}
	stop := context.AfterFunc(ctx, func() { _ = s.releaseChannel(t, true) })
	b.OnEnd = func() {
		stop()
		_ = s.releaseChannel(t, false)
	}
	if b.Recovered {
		if err = s.rebindChannelWorkers(ctx, t); err != nil {
			b.End(false)
			return true, err
		}
	}
	if fixed := collaboration.FixedTeamFromContext(ctx); fixed != nil {
		if c.Bind != nil {
			c.Bind(s.channelControl(scope))
		}
		if err := s.coordinateChannelTeam(ctx, t, fixed, cfg); err != nil {
			b.End(false)
			return true, err
		}
		// Only the entry may finish and deliver. Its registry receives no
		// generic spawning tools that could bypass a fixed seat or dependency.
		engine.SetCollaboration(b)
		registry.SetExecutionGuard(func(ctx context.Context, _ types.Tool) error {
			if err := b.Runtime.CheckParent(ctx, b.Scope, b.ParentOwner); err != nil {
				return err
			}
			return s.authorizeChannel(ctx, t)
		})
		return true, nil
	}
	resolve := func(ctx context.Context, name, id string) (string, error) {
		grant, ok := t.worker(name, id)
		if !ok || ctx.Err() != nil || t.live.Err() != nil {
			return "", collaboration.ErrScope
		}
		return grant.ticket, nil
	}
	err = configureCollaboration(ctx, b, cfg, types.CollaborationQueryFromContext(ctx), true,
		func(ctx context.Context, m types.CollaborationMember) (string, error) {
			return resolve(ctx, m.Name, m.AgentID)
		})
	if err != nil {
		b.End(false)
		return true, err
	}
	engine.SetCollaboration(b)
	for _, tool := range tools.NewTeamCollaborationTools(b, resolve, cfg.Collaboration.Members...) {
		registry.RegisterTool(tool)
	}
	registry.SetExecutionGuard(func(ctx context.Context, _ types.Tool) error {
		if err := b.Runtime.CheckParent(ctx, b.Scope, b.ParentOwner); err != nil {
			return err
		}
		return s.authorizeChannel(ctx, t)
	})
	if c.Bind != nil {
		c.Bind(s.channelControl(scope))
	}
	return true, nil
}

func (s *AgentCollaboration) attachChannelWorker(
	ctx context.Context, b *collaboration.Binding, engine *agent.AgentEngine, registry *tools.ToolRegistry,
	cfg *types.AgentConfig, sessionID string,
) error {
	t := s.channelTurn(b.Scope)
	p, _ := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	user, _ := types.UserIDFromContext(ctx)
	if t == nil || b.Child == nil || b.Child.Scope != b.Scope || b.Child.Member.SessionID != sessionID ||
		b.Runtime != s.Runtime || p != t.principal || b.Scope.TenantID != tenant ||
		user != fmt.Sprintf("system-%d", tenant) || types.TenantRoleFromContext(ctx) != types.TenantRoleViewer ||
		types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM || !types.HasIMKnowledgeScope(ctx) {
		return collaboration.ErrScope
	}
	grant, ok := t.worker(b.Child.Member.Name, b.Child.Member.AgentID)
	if !ok || b.Child.Member.ConfigJSON != grant.snapshot {
		return collaboration.ErrScope
	}
	saved, err := inheritedConfigFromBinding(ctx)
	if err != nil || saved == nil || pinChildModel(ctx, saved) != nil ||
		cfg == nil || !cfg.SharedAgentReadOnly || cfg.AssistantAccess != types.AssistantAccessReadOnly ||
		!slices.Equal(cfg.KnowledgeBases, saved.Inherited.Config.KnowledgeBases) ||
		!reflect.DeepEqual(cfg.SearchTargets, saved.Inherited.SearchTargets) {
		return collaboration.ErrScope
	}
	if err := b.Runtime.CheckOwner(ctx, *b.Child); err != nil {
		return err
	}
	if t.parent != nil {
		b.ModelBudget = t.parent.ModelBudget
	}
	engine.SetCollaboration(b)
	registry.RestrictTools(grant.tools)
	var reader types.Tool
	if len(grant.prompts) > 0 {
		if engine.GetSkillsManager() == nil {
			return errDelegatedSkill
		}
		reader = tools.NewReadFileTool(nil).WithSkills(engine.GetSkillsManager(), false)
		registry.RegisterTool(reader)
	}
	// This is the runtime's internal child-to-parent mailbox only. Restrict
	// first so even a same-named channel delivery tool cannot be inherited.
	var mailbox types.Tool
	for _, tool := range tools.NewTeamCollaborationTools(b, nil) {
		if tool.Name() == "send_message" {
			mailbox = tool
			registry.RegisterTool(tool)
		}
	}
	registry.SetExecutionGuard(func(ctx context.Context, tool types.Tool) error {
		if tool != mailbox && tool != reader && !slices.Contains(grant.tools, tool.Name()) {
			return collaboration.ErrScope
		}
		return b.Runtime.GuardTool(ctx, *b.Child, func(ctx context.Context) error {
			if err := s.authorizeChannel(ctx, t); err != nil {
				return err
			}
			return s.checkChannelInstructions(ctx, grant)
		})
	})
	return nil
}
