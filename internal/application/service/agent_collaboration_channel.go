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
	"github.com/Tencent/WeKnora/internal/sandbox"

	"github.com/Tencent/WeKnora/internal/types"
)

const (
	channelCollaborationPrefix = "imc:"
	channelCancellationTimeout = time.Second
)

// A durable worker record is not a channel credential. Only the process which
// admitted this particular message can look up these immutable worker grants.
type channelCollaborationTurn struct {
	parentSandboxGrant *types.IMSandboxGrant
	parentSandboxCtx   context.Context
	checkWorkerInputs  func(context.Context, channelWorkerGrant) error
	parentDone         context.Context
	capability         *types.ChannelCollaboration
	principal          types.Principal
	tenantInfo         *types.Tenant
	language           string
	workers            map[string]channelWorkerGrant
	lightweightWorker  *channelWorkerGrant
	recovered          bool
	experts            *channelExpertWorkers
	parent             *collaboration.Binding
	live               context.Context
	cancel             context.CancelFunc
	released           chan struct{}
	revision           atomic.Int64
}

func isChannelCollaborationScope(scope collaboration.Scope) bool {
	return strings.HasPrefix(scope.UserID, channelCollaborationPrefix)
}

// Correlate the native viewer and the whole conversation, including private
// chats where ChatID can be empty. Do not store native sender IDs in user_id.
func channelCollaborationScope(
	ctx context.Context, c *types.ChannelCollaboration, sessionID, messageID string,
) (collaboration.Scope, error) {
	subarea := ""
	if c != nil {
		subarea = c.SubareaID
		if subarea == "" {
			subarea = c.ThreadID
		}
	}
	return channelCollaborationScopeForThread(ctx, c, sessionID, messageID, subarea)
}

func channelCollaborationLegacyScope(
	ctx context.Context, c *types.ChannelCollaboration, sessionID, messageID string,
) (collaboration.Scope, bool, error) {
	if c == nil {
		return collaboration.Scope{}, false, collaboration.ErrScope
	}
	// Before subarea canonicalization, an Octo extra-only message and an
	// equivalent rebuilt ThreadID-only message hashed differently: both old
	// forms passed ThreadID="" into the scope identity. New writes always use
	// the canonical SubareaID scope, so this empty raw candidate is read-only.
	if c.Platform == "octo" {
		if c.SubareaID == "" {
			return collaboration.Scope{}, false, nil
		}
		scope, err := channelCollaborationScopeForThread(ctx, c, sessionID, messageID, "")
		return scope, err == nil, err
	}
	canonicalSubarea := c.SubareaID
	if canonicalSubarea == "" {
		canonicalSubarea = c.ThreadID
	}
	if canonicalSubarea == c.ThreadID {
		return collaboration.Scope{}, false, nil
	}
	scope, err := channelCollaborationScopeForThread(ctx, c, sessionID, messageID, c.ThreadID)
	return scope, err == nil, err
}

func channelCollaborationScopeForThread(
	ctx context.Context, c *types.ChannelCollaboration, sessionID, messageID, threadID string,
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
		p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, threadID, c.ScopeID, sessionID, messageID,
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
func (s *AgentCollaboration) releaseChannel(t *channelCollaborationTurn, interrupt bool, cause error) error {
	if !s.channelTurns.CompareAndDelete(t.parent.Scope, t) {
		return nil
	}
	// Stop local work immediately, including while storage is unavailable.
	// Only the caller which removed the capability may signal completion.
	defer close(t.released)
	if interrupt && t.capability != nil && t.capability.RecordStop != nil {
		t.capability.RecordStop(collaboration.ChannelStopReason(cause))
	}
	t.cancel()
	if !interrupt {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), channelCancellationTimeout)
	defer cancel()
	return s.Runtime.CancelChannel(t.parent.Context(ctx), t.parent.Scope, cause)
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
			_ = s.releaseChannel(t, true, collaboration.ErrScope)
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
	scope, err := channelCollaborationScopeForActivation(ctx, c, sessionID, messageID)
	if err != nil {
		return true, collaboration.ErrScope
	}
	fixed := collaboration.FixedTeamFromContext(ctx)
	optional := fixed != nil && cfg.Collaboration != nil && cfg.Collaboration.Mode == types.CollaborationModeAuto && !fixed.RequireInternal
	registered := registry.ListTools()
	parentGrant, parentCtx := admittedWorkerSandbox(ctx, c, scope)
	// All worker snapshots, including optional and dynamic seats, derive
	// from this one admission decision.
	ctx = context.WithValue(ctx, workerSandboxKey{}, parentGrant)
	workerCfg := *cfg
	if workerCfg.MaxIterations == 0 {
		workerCfg.MaxIterations = agent.DefaultAgentMaxIterations
	}
	workers, err := channelWorkerGrants(ctx, &workerCfg, registered)
	if err != nil {
		return true, err
	}
	if optional {
		if _, hasDynamic := workers[""]; !hasDynamic {
			source, _ := childSourceFromContext(ctx)
			anon, grantErr := channelMemberGrant(ctx, &workerCfg, source, registered, types.CollaborationMember{})
			if grantErr != nil {
				return true, grantErr
			}
			workers[""] = anon
		}
	}
	var lightweightWorker *channelWorkerGrant
	if _, hasDynamic := workers[""]; hasDynamic {
		if source, ok := childSourceFromContext(ctx); ok {
			utilityID := s.resolveLightweightUtilityModel(ctx, scope.TenantID, source.ModelID)
			if lw, lwErr := channelMemberGrantWithUtility(ctx, &workerCfg, source, registered, types.CollaborationMember{Lightweight: true}, utilityID); lwErr == nil {
				lightweightWorker = &lw
			}
		}
	}
	experts, roster, err := newChannelExpertWorkers(ctx, c, cfg, workers[""])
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
	b.RequireSelection = experts != nil && cfg.Collaboration.Mode == types.CollaborationModeRequired
	if fixed != nil {
		if b.Recovered {
			// Reapply the published specialist's tools and limits before any
			// worker can observe the newly issued local tickets.
			for _, seat := range fixed.Team.Seats {
				if seat.Kind == "octo_product" {
					delete(workers, seat.Name)
					continue
				}
				narrowed, _, _, grantErr := s.fixedWorkerGrant(ctx, fixed.Team, seat, workers[seat.Name], cfg.MaxIterations)
				if grantErr != nil {
					b.End(false)
					return true, grantErr
				}
				workers[seat.Name] = narrowed
			}
		}
		// Install before publishing the turn to workers. The initial entry
		// call counts even if consult_team is only invoked in a later round.
		b.ModelBudget = s.fixedTurnModelBudget(b, cfg.MaxIterations)
		if optional {
			b.ModelBudget.DeferTeamRetries()
		}
	} else {
		b.ModelBudget = b.ChannelModelBudget()
	}
	live, cancel := context.WithCancel(context.Background())
	if revision, open := types.IMOriginalsFromContext(ctx); open {
		// Members receive the selected text scope only. Never inherit the
		// parent's authority to read raw originals through a fresh background context.
		live = types.WithIMOriginals(live, "")
		live = withEvidenceRelease(live, revision)
	}
	// Freeze only the opaque request-scoped authority fences into the turn's
	// cancellation root. Worker scheduling rebuilds the remaining context, so
	// the scheduler's own context cannot be the source of task authority.
	live = tools.CarryExecutionGuards(live, ctx)
	tenantInfo, _ := ctx.Value(types.TenantInfoContextKey).(*types.Tenant)
	if tenantInfo == nil && s.tenants != nil && scope.TenantID != 0 {
		if loaded, loadErr := s.tenants.GetTenantByID(ctx, scope.TenantID); loadErr == nil {
			tenantInfo = loaded
		}
	}
	t := &channelCollaborationTurn{
		capability: c, principal: p, tenantInfo: tenantInfo, language: types.LanguageFromContextOrDefault(ctx),
		parentSandboxGrant: parentGrant, parentSandboxCtx: parentCtx,
		checkWorkerInputs: workerInputCheck(ctx, cfg.SearchTargets.GetAllKnowledgeBaseIDs(), parentGrant),
		workers:           workers, lightweightWorker: lightweightWorker, experts: experts, parent: b, recovered: b.Recovered, live: live, cancel: cancel, released: make(chan struct{}),
	}
	if parentGrant != nil {
		// Retain cancellation only, never the parent request values.
		done, stop := context.WithCancel(live)
		stopParent := context.AfterFunc(ctx, stop)
		stopBarrier := context.AfterFunc(parentGrant.TurnBarrier.WorkerStop(), stop)
		t.parentDone = done
		t.cancel = func() { stopParent(); stopBarrier(); cancel() }
	}
	if _, loaded := s.channelTurns.LoadOrStore(scope, t); loaded {
		t.cancel()
		b.End(false)
		return true, collaboration.ErrConflict
	}
	b.OnEnd = func() {
		_ = s.releaseChannel(t, false, nil)
	}
	if b.Recovered {
		if experts != nil {
			roster, err = experts.restore(ctx, b)
			if err != nil {
				b.End(false)
				return true, err
			}
		}
		if err = s.rebindChannelWorkers(ctx, t); err != nil {
			b.End(false)
			return true, err
		}
	}
	engine.SetContextGuard(func(call context.Context) error {
		if err := b.Runtime.CheckParent(call, b.Scope, b.ParentOwner); err != nil {
			return err
		}
		return s.authorizeChannel(call, t)
	})
	if fixed != nil {
		if _, exists := registry.GetTool("consult_team"); exists == nil {
			b.End(false)
			return true, collaboration.ErrScope
		}
		if c.Bind != nil {
			c.Bind(s.channelControl(scope))
		}

		run := func(call context.Context) error {
			if err := call.Err(); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := b.Runtime.CheckParent(call, b.Scope, b.ParentOwner); err != nil {
				return err
			}
			if err := s.authorizeChannel(call, t); err != nil {
				return err
			}
			return s.coordinateChannelTeam(call, t, fixed, cfg)
		}
		if optional {
			// The entry may answer without invoking the team. Reserve its local
			// lease now but defer the coordinator, all modeling and all work.
			if err := b.Runtime.ConfigureLocal(ctx, b.Scope, b.ParentOwner, cfg.Collaboration); err != nil {
				b.End(false)
				return true, err
			}
			registry.RegisterTool(newConsultTeam(fixed, sessionID, messageID, run))
			// Also expose dynamic internal subagent spawning alongside the
			// optional fixed team so dynamic subagent requests do not falsely
			// hijack into the bound team template, without re-calling ConfigureLocal.
			resolveDynamic := func(ctx context.Context, name, id string) (string, error) {
				if id != "" || ctx.Err() != nil || t.live.Err() != nil {
					return "", collaboration.ErrScope
				}
				if _, preset := t.workers[name]; preset && name != "" {
					return "", collaboration.ErrScope
				}
				if slices.ContainsFunc(fixed.Team.Seats, func(seat collaboration.TeamSeat) bool {
					return seat.Name == name
				}) {
					return "", collaboration.ErrScope
				}
				if tools.IsLightweightWorkerRequest(ctx) && t.lightweightWorker != nil {
					return t.lightweightWorker.ticket, nil
				}
				grant, ok := t.workers[""]
				if !ok {
					return "", collaboration.ErrScope
				}
				return grant.ticket, nil
			}
			for _, tool := range tools.NewTeamCollaborationTools(b, resolveDynamic) {
				registry.RegisterTool(tool)
			}
		} else if err := run(ctx); err != nil {
			b.End(false)
			return true, err
		}
		group, err := b.Runtime.ReadParent(ctx, b.Scope, b.ParentOwner)
		if err != nil {
			b.End(false)
			return true, err
		}
		b.Deadline = group.Deadline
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
		if experts != nil && !t.recovered {
			if err := experts.selectMember(ctx, name, id); err != nil {
				return "", err
			}
		}
		if tools.IsLightweightWorkerRequest(ctx) && id == "" && t.lightweightWorker != nil && experts == nil {
			if _, preset := t.workers[name]; !preset || name == "" {
				if ctx.Err() != nil || t.live.Err() != nil {
					return "", collaboration.ErrScope
				}
				return t.lightweightWorker.ticket, nil
			}
		}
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
	if experts == nil {
		roster = cfg.Collaboration.Members
	}
	for _, tool := range tools.NewTeamCollaborationTools(b, resolve, roster...) {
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
	grant, ok := t.workerForConfig(b.Child.Member.Name, b.Child.Member.AgentID, b.Child.Member.ConfigJSON)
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
	if t.parent == nil {
		return collaboration.ErrScope
	}
	b.ModelBudget, err = t.parent.ModelBudget.BindChannelMember(b)
	if err != nil {
		return err
	}
	engine.SetCollaboration(b)
	engine.SetContextGuard(func(call context.Context) error {
		if err := b.Runtime.CheckOwner(call, *b.Child); err != nil {
			return err
		}
		if err := s.authorizeChannel(call, t); err != nil {
			return err
		}
		return s.checkChannelInstructions(call, grant)
	})
	registry.RestrictTools(grant.tools)
	if t.parentSandboxGrant != nil {
		if err := s.bindChannelSandbox(ctx, t, grant, registry, cfg); err != nil {
			return err
		}
	}
	var reader types.Tool
	if len(grant.prompts) > 0 {
		if engine.GetSkillsManager() == nil {
			return errDelegatedSkill
		}
		if existing, err := registry.GetTool(tools.ToolReadFile); err == nil {
			if wrapped, ok := existing.(*delegatedSandboxTool); ok {
				existing = wrapped.Tool
			}
			if files, ok := existing.(*tools.ReadFileTool); ok {
				files.WithSkills(engine.GetSkillsManager(), false)
				reader = files
			}
		}
		if reader == nil {
			reader = tools.NewReadFileTool(nil).WithSkills(engine.GetSkillsManager(), false)
			registry.RegisterTool(reader)
		}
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

// consultTeam exposes a bound roster as one optional capability. Only the
// coordinator may select specific seats, destinations or member inputs.
type consultTeam struct {
	tools.BaseTool
	admission        *collaboration.FixedTeamAdmission
	optional         bool
	session, message string
	used             atomic.Bool
	run              func(context.Context) error
}

func newConsultTeam(fixed *collaboration.FixedTeamAdmission, session, message string, run func(context.Context) error) *consultTeam {
	var roles []string
	if fixed != nil {
		roles = make([]string, 0, len(fixed.Team.Seats))
		for _, seat := range fixed.Team.Seats {
			if role := strings.TrimSpace(seat.Role); role != "" {
				roles = append(roles, role)
			}
		}
	}
	description := "需要团队分工、独立核验或综合多个专业领域时调用一次。可直接回答简单问题。团队按当前员工原题自主协作，结果以团队交回的消息为准。可用职责（仅作描述）：" + strings.Join(roles, "；")
	return &consultTeam{
		BaseTool:  tools.NewBaseTool("consult_team", description, json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)),
		admission: fixed,
		optional:  fixed != nil && !fixed.RequireInternal,
		session:   session,
		message:   message,
		run:       run,
	}
}

func (t *consultTeam) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	meta, ok := tools.ToolExecFromContext(ctx)
	var params map[string]json.RawMessage
	if !ok || meta == nil || meta.SessionID != t.session || meta.AssistantMessageID != t.message ||
		collaboration.FixedTeamFromContext(ctx) != t.admission || ctx.Err() != nil || json.Unmarshal(args, &params) != nil ||
		params == nil || len(params) != 0 || !t.used.CompareAndSwap(false, true) {
		return nil, collaboration.ErrScope
	}
	if err := t.run(ctx); err != nil {
		if t.optional && ctx.Err() == nil {
			return &types.ToolResult{
				Success: false,
				Error:   err.Error(),
				Data: map[string]any{
					"code":     "team_unavailable",
					"dispatch": "none",
				},
			}, nil
		}
		return nil, err
	}
	// ReturnFixedTeam already posted the verified handoff on the parent queue.
	return &types.ToolResult{Success: true, Output: "团队已交回本轮结果，请核对团队消息中的证据和缺口后统一答复。"}, nil
}

func (s *AgentCollaboration) fixedTurnModelBudget(b *collaboration.Binding, maxIterations int) *collaboration.ModelBudget {
	if maxIterations <= 0 {
		// No explicit root iteration ceiling: meter the fixed team without a
		// hidden per-engine cap or final-slot reservation.
		return b.FixedModelBudgetWithReserve(0, 0)
	}
	limit := (collaboration.FixedTeamTaskLimit + 2) * maxIterations
	return b.FixedModelBudgetWithReserve(limit, s.Runtime.EntryReserve)
}

type workerSandboxKey struct{}

// No channel sender, credential, approval callback or original-file catalog
// enters the worker. The parent remains responsible for finish and delivery.
func admittedWorkerSandbox(ctx context.Context, c *types.ChannelCollaboration, scope collaboration.Scope) (*types.IMSandboxGrant, context.Context) {
	g, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || c == nil || c.Reauthorize == nil || !types.HasIMKnowledgeScope(ctx) ||
		g.TenantID != scope.TenantID || g.SessionID != scope.SessionID || g.TurnBarrier == nil ||
		g.TurnBarrier.WorkerStop().Err() != nil || (g.ManagedRequired && !g.ManagedSelected) ||
		(!g.AllowShell && !g.AllowSkills && !g.AllowProject) || agentSandboxBlocked(ctx) ||
		delegationVeto(ctx, prohibitDelegatedSandbox) || (g.AllowSkills && delegationVeto(ctx, prohibitDelegatedSkills)) ||
		ctx.Err() != nil || g.Revalidate(ctx) != nil {
		return nil, nil
	}
	revalidate, reauthorize := g.Revalidate, c.Reauthorize
	g.AllowFileDelivery = false
	g.Revalidate = func(call context.Context) error {
		if ctx.Err() != nil || call.Err() != nil || g.TurnBarrier.WorkerStop().Err() != nil || revalidate(call) != nil || reauthorize(call) != nil ||
			types.CheckOriginalInputs(ctx) != nil {
			return types.ErrIMSandboxDenied
		}
		return nil
	}
	return &g, carryWorkerSandbox(context.Background(), ctx)
}

func carryWorkerSandbox(dst, src context.Context) context.Context {
	dst = sandbox.CarryIMBindingContext(dst, src)
	if baseline, ok := imSandboxConfigBaselineFromContext(src); ok {
		dst = withIMSandboxConfigBaselineValue(dst, baseline)
	}
	if digest, ok := imSkillFingerprintFromContext(src); ok {
		dst = withIMSkillFingerprint(dst, digest)
	}
	if admitted, ok := imAdmittedSkillsFromContext(src); ok {
		dst = withIMAdmittedSkills(dst, admitted)
	}
	if verify, ok := imSkillRevalidatorFromContext(src); ok {
		dst = withIMSkillRevalidator(dst, verify)
	}
	if IsIMSandboxFreshTurn(src) {
		dst = withIMSandboxFreshTurn(dst, true)
	}
	return CarryIMProjectTurnContext(dst, src)
}

// CarryIMProjectTurnContext preserves a live working copy, never a durable
// project handle or permission to open, commit or deliver a revision.
func CarryIMProjectTurnContext(dst, src context.Context) context.Context {
	if state := serviceTurnStateFromContext(src); state != nil && state.imProjectSourceCheck != nil {
		check := state.imProjectSourceCheck
		if _, admitted := types.IMSandboxGrantFromContext(src); admitted {
			// Manifest access is parent-only. Its verifier runs against that
			// original identity, never by authorizing a child to open the store.
			check = func(call context.Context) error {
				verify, cancel := context.WithCancel(src)
				stop := context.AfterFunc(call, cancel)
				defer stop()
				defer cancel()
				return state.imProjectSourceCheck(verify)
			}
		}
		dst = WithIMProjectSourceCheck(dst, check)
	}
	if barrier, ok := src.Value(activeIMProjectKey{}).(*types.IMSandboxTurnBarrier); ok && barrier != nil {
		if identity, ok := types.IMWorkspaceIdentityFromContext(src); ok && identity.Project {
			identity.Delivery = false
			dst = types.WithIMWorkspaceIdentity(dst, identity)
			dst = context.WithValue(dst, activeIMProjectKey{}, barrier)
			if d := sessionFiles(src); d != nil && d.owner.grant.TurnBarrier == barrier {
				dst = context.WithValue(dst, sessionWorkspaceKey{}, d)
				dst = d.carryOriginalProof(dst, src)
			}
		}
	}
	return dst
}

// Only the sandbox adapter receives the parent session ID. Tool guards,
// transcript, scheduler, mailbox and result persistence keep the child ID.
type delegatedSandboxTool struct {
	types.Tool
	turn *channelCollaborationTurn
}

func (t *channelCollaborationTurn) sandboxCall(ctx context.Context) (context.Context, error) {
	grant := t.parentSandboxGrant
	tenant, _ := types.TenantIDFromContext(ctx)
	if grant == nil || grant.AllowFileDelivery || !types.HasIMKnowledgeScope(ctx) || tenant != grant.TenantID ||
		grant.SessionID != types.SharedSandboxSessionIDFromContext(ctx) ||
		t.live.Err() != nil || ctx.Err() != nil {
		return nil, types.ErrIMSandboxDenied
	}
	ctx = tools.SandboxFileContext(ctx)
	ctx = types.WithIMSandboxGrant(ctx, *grant)
	// workerContext already carried the project checks and baseline.
	// Restore only the binding policy masked on the model context.
	ctx = sandbox.CarryIMBindingContext(ctx, t.parentSandboxCtx)
	if t.checkWorkerInputs != nil {
		b := collaboration.FromContext(ctx)
		if b == nil || b.Child == nil || b.Scope != t.parent.Scope {
			return nil, types.ErrIMSandboxDenied
		}
		member, ok := t.worker(b.Child.Member.Name, b.Child.Member.AgentID)
		if !ok || !slices.ContainsFunc(member.tools, delegatedSandboxName) || t.checkWorkerInputs(ctx, member) != nil {
			return nil, types.ErrIMSandboxDenied
		}
	}
	if grant.TurnBarrier.WorkerStop().Err() != nil || grant.Revalidate(ctx) != nil {
		return nil, types.ErrIMSandboxDenied
	}
	return ctx, nil
}

func (tool *delegatedSandboxTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	turn := tool.turn
	if turn == nil || !delegatedSandboxName(tool.Name()) {
		return nil, types.ErrIMSandboxDenied
	}
	call, err := turn.sandboxCall(ctx)
	if err != nil {
		return nil, err
	}

	// Keep only the authenticated worker identity and the parent's fences.
	// A timed-out member may abandon a result, never tear down the shared VM.
	root := turn.live
	if turn.parentDone != nil {
		root = turn.parentDone
	}
	ioCtx, cancel := context.WithCancel(root)
	grant := turn.parentSandboxGrant
	stop := context.AfterFunc(grant.TurnBarrier.WorkerStop(), cancel)
	ioCtx = types.WithSharedSandboxCaller(ioCtx, ctx)
	ioCtx = types.WithPrincipal(ioCtx, turn.principal)
	ioCtx = types.WithPrincipalAuthSource(ioCtx, types.AuthSourceIM)
	ioCtx = types.WithTenantScope(ioCtx, grant.TenantID, turn.tenantInfo, turn.language)
	ioCtx = context.WithValue(ioCtx, types.UserIDContextKey, fmt.Sprintf("system-%d", grant.TenantID))
	ioCtx = context.WithValue(ioCtx, types.TenantRoleContextKey, types.TenantRoleViewer)
	ioCtx = types.WithSessionID(ioCtx, grant.SessionID)
	ioCtx = types.WithSharedSandboxSessionID(ioCtx, grant.SessionID)
	ioCtx = types.WithIMSandboxGrant(ioCtx, *grant)
	ioCtx = carryWorkerSandbox(ioCtx, turn.parentSandboxCtx)
	ioCtx = tools.CarryExecutionGuards(ioCtx, call)
	ioCtx = tools.WithOutputBudget(ioCtx, tools.OutputBudget(ctx))
	type outcome struct {
		result *types.ToolResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		defer stop()
		defer cancel()
		defer func() {
			if recover() != nil {
				done <- outcome{err: types.ErrIMSandboxDenied}
			}
		}()
		if types.CheckSharedSandboxCaller(ioCtx) != nil || grant.Revalidate(ioCtx) != nil {
			done <- outcome{err: types.ErrIMSandboxDenied}
			return
		}
		result, err := tool.Tool.Execute(ioCtx, args)
		if err == nil && (ioCtx.Err() != nil || grant.Revalidate(ioCtx) != nil) {
			err = types.ErrIMSandboxDenied
		}
		if result != nil {
			result.OutputFiles = nil
		}
		done <- outcome{result, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case out := <-done:
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if out.err != nil {
			return nil, out.err
		}
		return out.result, nil
	}
}

func delegatedSandboxName(name string) bool {
	switch name {
	case tools.ToolReadFile, tools.ToolListSandboxFiles, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile:
		return true
	}
	return false
}

func (s *AgentCollaboration) bindChannelSandbox(ctx context.Context, t *channelCollaborationTurn, grant channelWorkerGrant, registry *tools.ToolRegistry, cfg *types.AgentConfig) error {
	if !slices.ContainsFunc(grant.tools, delegatedSandboxName) {
		return nil
	}
	call, err := t.sandboxCall(ctx)
	if err != nil {
		return err
	}
	session, ok := s.sessions.(*sessionService)
	if !ok {
		return types.ErrIMSandboxDenied
	}
	agents, ok := session.agentService.(*agentService)
	if !ok {
		return types.ErrIMSandboxDenied
	}
	if err := sandbox.RequireIMBoundedOutput(); err != nil {
		return err
	}
	if _, err := withIMSandboxPolicy(call); err != nil || types.IMSandboxPolicyFromContext(call) == "" {
		return types.ErrIMSandboxDenied
	}
	config := *cfg
	config.SandboxConfigID = t.parentSandboxGrant.ConfigID
	sid := t.parentSandboxGrant.SessionID
	setup := agents.prepareAgentSandbox(call, sid, &config)
	if setup.err != nil {
		return setup.err
	}
	if _, ok := setup.manager.(*imGuardedSandbox); !ok {
		return types.ErrIMSandboxDenied
	}
	registerChannelSandbox(call, agents, setup, t, grant, registry, &config)
	return nil
}

func registerChannelSandbox(call context.Context, agents *agentService, setup *agentSetupSandbox, t *channelCollaborationTurn,
	grant channelWorkerGrant, registry *tools.ToolRegistry, config *types.AgentConfig,
) {
	sid := setup.session
	call = withAgentSetupSandbox(call, setup)
	files := tools.NewToolRegistry()

	agents.registerSandboxFileTools(call, files, sid, config, tools.HostApprovals{})
	files.RestrictTools(grant.tools)
	files.BindSession(sid)
	// Discard any unrelated same-name resource or attachment readers.
	registry.RestrictTools(slices.DeleteFunc(registry.ListTools(), delegatedSandboxName))
	for _, name := range files.ListTools() {
		tool, _ := files.GetTool(name)
		registry.RegisterTool(&delegatedSandboxTool{Tool: tool, turn: t})
	}
}

// Keep the native catalog on the Lead. This check also covers later staging
// and fixed seats whose published template further narrowed the initial grant.
func workerInputCheck(parent context.Context, ids []string, grant *types.IMSandboxGrant) func(context.Context, channelWorkerGrant) error {
	_, originals := types.IMOriginalsFromContext(parent)
	return func(worker context.Context, member channelWorkerGrant) error {
		allowed := func(id string) bool {
			return slices.Contains(member.sandboxKBs, id) && types.IMKnowledgeScopeAllows(worker, id)
		}
		if hasWorkerProject(parent, grant) || originals || types.OriginalCatalog(parent) != nil {
			for _, id := range ids {
				if !allowed(id) {
					return types.ErrIMSandboxDenied
				}
			}
		}
		inputs, err := types.RegisteredOriginalInputs(parent)
		if err != nil {
			return types.ErrIMSandboxDenied
		}
		for _, input := range inputs {
			if !allowed(input.KnowledgeBaseID) {
				return types.ErrIMSandboxDenied
			}
		}
		return nil
	}
}

func (tool *delegatedSandboxTool) BindSession(id string) {
	if b, ok := tool.Tool.(interface{ BindSession(string) }); ok {
		b.BindSession(id)
	}
}
