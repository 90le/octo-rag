package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	modelruntime "github.com/Tencent/WeKnora/internal/models/runtime"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// agentSandboxBlocked carries a denial only. A Web turn on an IM transcript
// must not become an IM turn or inherit its grants. Durable attachments and
// authorized knowledge resources remain available through their own readers.
func agentSandboxBlocked(ctx context.Context) bool {
	switch types.PrincipalAuthSourceFromContext(ctx) {
	case types.AuthSourceEmbed, types.AuthSourceMCPEndpoint:
		return true
	}
	principal, _ := types.PrincipalFromContext(ctx)
	switch principal.Type {
	case types.PrincipalEmbedChannel, types.PrincipalEmbedSession, types.PrincipalEmbedVisitor, types.PrincipalEmbedUser, types.PrincipalMCPEndpoint:
		return true
	}
	s := serviceTurnStateFromContext(ctx)
	return s != nil && s.agentSandboxBlocked
}

func withAgentSandboxOrigin(
	ctx context.Context, pinner *SessionSandboxPinner, sessionID string, session *types.Session,
) context.Context {
	if agentSandboxBlocked(ctx) || types.HasIMKnowledgeScope(ctx) {
		return ctx
	}
	if (session != nil && !types.SessionAllowsWebSandbox(session)) || !canUseWebSandbox(ctx, pinner, sessionID) {
		return withAgentSandboxBlocked(ctx, true)
	}
	return ctx
}

// HoldWebAgentTurn is the HTTP entry. The handler acquires the lease before
// building the final QA request, so AgentQA itself skips the second hold.
func (s *sessionService) HoldWebAgentTurn(ctx context.Context, req *types.QARequest) (context.Context, func(), error) {
	ctx, id, err := s.prepareManagedTurn(ctx, req)
	if err != nil {
		return ctx, func() {}, err
	}
	return s.holdAgentSandboxTurn(ctx, req, req.Session.ID, id)
}

func (s *sessionService) holdAgentSandboxTurn(ctx context.Context, req *types.QARequest, sid, configID string) (context.Context, func(), error) {
	stopped, err := s.recycleForeignWebScope(ctx, req, sid, configID)
	if err != nil {
		return ctx, func() {}, err
	}
	turnCtx, release, err := s.holdSandboxTurn(ctx, sid, configID)
	if err == nil && req.CustomAgent != nil && types.HasDirectWebPrincipal(ctx) && !types.IsIMSandboxTurn(ctx) && types.SharedSandboxSessionIDFromContext(ctx) == "" && hasNamedSandboxConfig(configID) {
		pin := SandboxPin{ConfigID: configID, TenantID: req.CustomAgent.TenantID}
		if s.sandboxPinner != nil {
			stored, readErr := s.sandboxPinner.Read(turnCtx, sid)
			if readErr != nil {
				release()
				return ctx, func() {}, readErr
			}
			if !stored.IsZero() {
				pin = stored
			}
		}
		pin.TenantID = pin.TenantOr(webOwner(ctx))
		turn := webTurnIdentity{SessionID: sid, AgentID: req.CustomAgent.ID, Pin: pin}
		turnCtx = withWebWorkspaceTurn(turnCtx, turn)
		if stopped {
			h := &ownTurnHolder{service: s, turn: turn, release: release}
			turnCtx, release = h.attach(turnCtx)
		}
	}
	return turnCtx, release, err
}

// Only a stopped, isolated Web sandbox can require a second scope check
// after the send path has already acquired its own turn lease.
type ownTurnHolder struct {
	mu      sync.Mutex
	service *sessionService
	turn    webTurnIdentity
	release func()
}

// SSE detachment copies the turn's admission member IDs, but not private
// context keys. Use a unique process-local member, never a client request ID.
var ownWebTurns sync.Map

func (h *ownTurnHolder) attach(ctx context.Context) (context.Context, func()) {
	token := "web-turn:" + uuid.NewString()
	members, _ := ctx.Value(types.SandboxAdmissionExemptContextKey).([]string)
	ctx = context.WithValue(ctx, types.SandboxAdmissionExemptContextKey, append(slices.Clone(members), token))
	ownWebTurns.Store(token, h)
	return ctx, func() {
		ownWebTurns.Delete(token)
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.release != nil {
			h.release()
			h.release = nil
		}
	}
}

func ownWebTurn(ctx context.Context, sid string) *ownTurnHolder {
	turn, ok := webWorkspaceTurnFromContext(ctx)
	if !ok || turn.SessionID != sid || types.SharedSandboxSessionIDFromContext(ctx) != "" {
		return nil
	}
	members, _ := ctx.Value(types.SandboxAdmissionExemptContextKey).([]string)
	for i := len(members) - 1; i >= 0; i-- {
		if v, ok := ownWebTurns.Load(members[i]); ok {
			h := v.(*ownTurnHolder)
			if h.turn == turn {
				return h
			}
		}
	}
	return nil
}

func (h *ownTurnHolder) pauseDuring(ctx context.Context, fn func() error) (err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.release == nil {
		return sandbox.ErrSessionTurnActive
	}
	// Keep the local send gate held across the remote lease handoff.
	releaseGate, err := h.service.busyGate.HoldSend(h.turn.SessionID)
	if err != nil {
		return err
	}
	defer releaseGate()
	h.release()
	h.release = nil
	defer func() {
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, release, holdErr := h.service.holdSandboxTurn(call, h.turn.SessionID, h.turn.Pin.ConfigID)
		if holdErr == nil {
			h.release = release
		}
		err = errors.Join(err, holdErr)
	}()
	return fn()
}

// Return true only when a stopped tree needs marker verification at first
// execution. Looking up the binding must never wake it for text-only turns.
func (s *sessionService) recycleForeignWebScope(ctx context.Context, req *types.QARequest, sid, configID string) (bool, error) {
	agents, ok := s.agentService.(*agentService)
	if !ok || agents == nil || s.hostDesktop || s.sandboxPinner == nil || s.sandboxResolver == nil ||
		!hasNamedSandboxConfig(configID) || req.CustomAgent == nil || req.CustomAgent.ID == "" || req.CustomAgent.IsBuiltin ||
		req.Session.Kind == types.SessionKindAgentDelegated || sid != req.Session.ID || types.SharedSandboxSessionIDFromContext(ctx) != "" ||
		types.HasIMKnowledgeScope(ctx) || types.IsIMSandboxTurn(ctx) || agentSandboxBlocked(ctx) || !types.HasDirectWebPrincipal(ctx) ||
		!types.SessionAllowsWebSandbox(req.Session) {
		return false, nil
	}
	deps := agents.webWorkspaceDeps()
	if !deps.enabledForTenant(webOwnerContext(ctx), webOwner(ctx)) {
		return false, nil
	}
	ctx = types.WithSessionID(ctx, sid)
	pin, err := sandboxConfigForExistingSandbox(ctx, s.sandboxPinner, sid)
	if err != nil || pin.IsZero() || pin.ConfigID != configID {
		return false, err
	}
	pin.TenantID = pin.TenantOr(webOwner(ctx))
	mgr, err := resolveTenantSandboxForConfig(ctx, s.sandboxResolver, s.sandboxMgr, pin.TenantID, pin.ConfigID, s.sandboxPolicy)
	if err != nil {
		return false, err
	}
	ctx = withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: sid, AgentID: req.CustomAgent.ID, Pin: pin})
	w := deps.tools(ctx, sid, mgr)
	if w == nil || w.ws == nil {
		return false, nil
	}
	running, ok := mgr.(interface {
		RequireRunningSessionSandbox(context.Context, string) error
	})
	if !ok {
		return false, nil
	}
	binding, found, err := boundSandboxIDChecked(ctx, mgr, sid)
	if err != nil {
		return false, err
	}
	if _, bound := mgr.(webBinding); bound && !found {
		return false, nil
	}
	runningErr := running.RequireRunningSessionSandbox(ctx, sid)
	if errors.Is(runningErr, sandbox.ErrNoLiveSessionSandbox) {
		return false, nil
	}
	// Stopped wraps paused. A prior agent selection is not proof of who
	// owns the disk. Verify the marker on first execution, after wake-up.
	if errors.Is(runningErr, sandbox.ErrSandboxPaused) {
		return true, nil
	}
	if runningErr != nil {
		return false, runningErr
	}
	l := lockWebSession(sid)
	defer l.release(sid)
	if err := l.reconcileRemoteRecovery(ctx, w.activity, w.sessionRef()); err != nil {
		return false, err
	}
	stat, err := w.SessionFileStore.StatSessionFile(ctx, sid, w.layout.Root+"/"+webScopeFile)
	if sandbox.IsRemoteNotFound(err) || errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if stat == nil || stat.Type != sandbox.RemoteEntryFile {
		return false, nil
	}
	marker, err := w.readScope(ctx)
	if err != nil || marker == workspaceScopeDigest(w.ws.scope) {
		return false, err
	}
	if l.active != 0 || l.unsaved || l.tainted {
		return false, ErrWorkspaceConflict
	}
	if err := w.destroyIdle(ctx, binding, marker); err != nil {
		return false, errors.Join(ErrWorkspaceConflict, err)
	}
	l.binding, l.staleAliases = "", nil
	l.owned = false
	return false, nil
}

// AgentQA performs agent-based question answering with conversation history and streaming support
// customAgent is optional - if provided, uses custom agent configuration instead of tenant defaults
// summaryModelID is optional - if provided, overrides the model from customAgent config
func (s *sessionService) AgentQA(
	ctx context.Context,
	req *types.QARequest,
	eventBus *event.EventBus,
) error {
	sessionID := req.Session.ID
	sandboxSessionID := sessionID
	if parent := types.SharedSandboxSessionIDFromContext(ctx); parent != "" {
		sandboxSessionID = parent
	}
	// A scheduler-owned child is authorized by the binding and lease below,
	// never by applying the public entry switch to a preview.
	if req.Session.Kind != types.SessionKindAgentDelegated && req.CustomAgent != nil && !req.CustomAgent.Config.EntryEnabled() {
		return collaboration.ErrScope
	}
	if req.Session.Kind == types.SessionKindAgentDelegated {
		b := collaboration.FromContext(ctx)
		if b == nil || b.Child == nil || b.Child.Member.SessionID != sessionID {
			return errors.New("delegated conversations require a scheduler-owned execution")
		}
		if err := b.Runtime.CheckOwner(ctx, *b.Child); err != nil {
			return err
		}
	}
	// Propagate the session ID so stateful sandbox backends can
	// bind script execution to a per-session MicroVM instance.
	ctx = types.WithSessionID(ctx, sessionID)
	ctx = types.WithRunMode(ctx, req.Mode)

	// customAgent is required for AgentQA (handler has already done permission check for shared agent)
	if req.CustomAgent == nil {
		logger.Warnf(ctx, "Custom agent not provided for session: %s", sessionID)
		return errors.New("custom agent configuration is required for agent QA")
	}
	ctx = withAgentSandboxOrigin(ctx, s.sandboxPinner, sessionID, req.Session)

	ctx, turnConfigID, turnErr := s.prepareManagedTurn(ctx, req)
	if turnErr != nil {
		return turnErr
	}

	if answer, ok := productIdentityReply(ctx, req); ok {
		if !req.TurnLeaseHeld {
			if err := s.RejectSendIfRewinding(ctx, sandboxSessionID); err != nil {
				return err
			}
			turnCtx, release, err := s.holdAgentSandboxTurn(ctx, req, sandboxSessionID, turnConfigID)
			if err != nil {
				return err
			}
			defer release()
			ctx = turnCtx
		}
		return emitProductIdentityReply(ctx, req, eventBus, answer, true)
	}

	// Resolve retrieval tenant using shared helper
	agentTenantID := s.resolveRetrievalTenantID(ctx, req)
	logAgentQAStart(ctx, req, agentTenantID)

	var tenantInfo *types.Tenant
	if v := ctx.Value(types.TenantInfoContextKey); v != nil {
		tenantInfo, _ = v.(*types.Tenant)
	}
	// When agent belongs to another tenant (shared agent), use agent's tenant for KB/model scope; load tenantInfo if needed
	if tenantInfo == nil || tenantInfo.ID != agentTenantID {
		if s.tenantService != nil {
			if agentTenant, err := s.tenantService.GetTenantByID(ctx, agentTenantID); err == nil && agentTenant != nil {
				tenantInfo = agentTenant
				logger.Infof(ctx, "Using agent tenant info for retrieval scope, tenant ID: %d", agentTenantID)
			}
		}
	}
	if tenantInfo == nil {
		logger.Warnf(ctx, "Tenant info not available for agent tenant %d, proceeding with defaults", agentTenantID)
		tenantInfo = &types.Tenant{ID: agentTenantID}
	}

	// Ensure defaults are set
	req.CustomAgent.EnsureDefaults()

	// Build AgentConfig from custom agent and tenant info
	agentConfig, err := s.buildAgentConfig(ctx, req, tenantInfo, agentTenantID)
	if err != nil {
		return err
	}
	allowPromptGrants := false
	if delegated, err := delegatedConfigFromBinding(ctx); err != nil {
		return err
	} else if delegated != nil {
		agentConfig.AssistantAccess = delegated.level(tenantInfo)
		if agentConfig.AssistantAccess == types.AssistantAccessReadOnly {
			agentConfig.WritableKBIDs = nil
		}
		if err := s.applyDelegatedLimits(ctx, delegated, agentConfig); err != nil {
			return err
		}
		if delegated.Limits != nil && len(delegated.Limits.SkillRefs) != 0 {
			ctx, err = s.memberInstructions(ctx, delegated.Agent.TenantID, delegated.Agent.ID, delegated.Limits.SkillRefs)
			if err != nil {
				return err
			}
		}
		ctx = withChildSearchScope(ctx, agentConfig.SearchTargets)
		// Workers use their scheduler binding. Never activate a member's own team.
		agentConfig.Collaboration = nil
	} else {
		allowPromptGrants = !req.SharedAgentReadOnly
		deploymentLimit := 0
		if s.cfg != nil && s.cfg.Agent != nil {
			deploymentLimit = s.cfg.Agent.WebCollaborationModelLimit
		}
		agentConfig.Collaboration, err = resolveTurnCollaborationWithLimit(ctx, req, deploymentLimit)
		if err != nil {
			return err
		}
		// The IM bridge has already separated the sender's actual request
		// from quoted history, attachments and other supplied context.
		if !types.HasIMKnowledgeScope(ctx) {
			ctx = types.WithCollaborationQuery(ctx, req.Query)
		}
	}
	ctx = types.WithCollaborationConfig(ctx, agentConfig.Collaboration)
	ctx = types.WithAccessLevel(ctx, agentConfig.AssistantAccess)
	if _, scoped := types.GrantScopeFromContext(ctx); !scoped {
		// Grants given anywhere in a conversation, including by its delegated
		// children, belong to the root conversation.
		grantSessionID := req.GrantSessionID
		if grantSessionID == "" {
			grantSessionID = sessionID
		}
		ctx = types.WithGrantScope(ctx, types.GrantScope{Scope: types.AgentGrantScopeSession, ScopeID: grantSessionID})
	}
	if types.HasIMKnowledgeScope(ctx) {
		requests := types.IMSandboxRequestsFromContext(ctx)
		grant, hasGrant := types.IMSandboxGrantFromContext(ctx)
		if hasGrant && grant.ManagedRequired && grant.ManagedSelected {
			agentConfig.SandboxConfigID = grant.ConfigID
		}
		if (requests.Shell || requests.Skills) && !hasGrant {
			return errors.New("octo sandbox: Agent must select a named remote sandbox")
		}
		if hasGrant && grant.SkillsRequested && !grant.AllowSkills {
			return errors.New("octo sandbox: selected Agent has no enabled Skills")
		}
		ctx, err = withIMSandboxConfigBaseline(ctx, s.sandboxPinner)
		if err != nil {
			return fmt.Errorf("octo sandbox authorization: %w", err)
		}
		ctx, err = s.withIMSkillsCheck(ctx, agentConfig)
		if err != nil {
			return err
		}
		ctx, err = withIMSandboxPolicy(ctx)
		if err != nil {
			return fmt.Errorf("octo sandbox policy: %w", err)
		}
		if hasGrant && (grant.AllowShell || grant.AllowSkills) {
			if err := sandbox.RequireIMBoundedOutput(); err != nil {
				return err
			}
			if _, _, err := resolveSandboxForExecution(
				ctx,
				s.sandboxResolver,
				s.sandboxMgr,
				s.sandboxPinner,
				grant.TenantID,
				sessionID,
				agentConfig.SandboxConfigID,
				s.sandboxPolicy,
				withLiteDesktop(s.hostDesktop),
			); err != nil {
				return fmt.Errorf("octo sandbox: %w", err)
			}
		}
	}
	if _, err = scopedWebSearchEnabled(ctx, req.CustomAgent, req.CustomAgent.Config.WebSearchEnabled && req.WebSearchEnabled); err != nil {
		return err
	}
	agentConfig.WebSearchEnabled, err = scopedWebSearchEnabled(ctx, req.CustomAgent, agentConfig.WebSearchEnabled)
	if err != nil {
		return err
	}
	// businessContext creates one turn-local retrieval trace before AgentQA
	// resolves the custom agent. Store the effective citation preference on that
	// trace so IM can append trusted system-owned release links without bypassing
	// an explicit citations-disabled configuration.
	setTurnCitationRenderingEnabled(ctx, agentConfig.CitationsEnabled())

	// Set VLM model ID for tool result image analysis (runtime-only field)
	if req.CustomAgent != nil && req.CustomAgent.Config.VLMModelID != "" {
		agentConfig.VLMModelID = req.CustomAgent.Config.VLMModelID
	}
	// Resolve optional fast model ID for independent auxiliary calls (compaction,
	// lightweight workers): explicit agent override first, then workspace utility default.
	if req.CustomAgent != nil && strings.TrimSpace(req.CustomAgent.Config.FastModelID) != "" {
		agentConfig.FastModelID = strings.TrimSpace(req.CustomAgent.Config.FastModelID)
	} else if tenant, ok := ctx.Value(types.TenantInfoContextKey).(*types.Tenant); ok &&
		tenant != nil && tenant.DefaultSettings != nil &&
		strings.TrimSpace(tenant.DefaultSettings.UtilityModelID) != "" {
		agentConfig.FastModelID = strings.TrimSpace(tenant.DefaultSettings.UtilityModelID)
	}

	// Resolve model ID using shared helper (AgentQA requires a model, so error if not found)
	effectiveModelID, modelTenantID, err := s.resolveChatModelID(
		ctx, req, agentConfig.KnowledgeBases, agentConfig.KnowledgeIDs,
	)
	if err != nil {
		return err
	}
	if effectiveModelID == "" {
		logger.Warnf(ctx, "No summary model configured for custom agent %s", req.CustomAgent.ID)
		return errors.New("summary model (model_id) is not configured in custom agent settings")
	}
	// A deep-task override was authorized in the agent's execution tenant.
	// Only the KB-selected base model should inherit the KB owner's scope.
	modelCtx := types.WithExecutionTenant(ctx, modelTenantID)
	if turnID := s.resolveAgentTurnModelID(ctx, req, agentConfig, effectiveModelID); turnID != effectiveModelID {
		effectiveModelID = turnID
		modelCtx = ctx
	}
	summaryModel, modelInfo, err := s.agentChatModel(modelCtx, effectiveModelID)
	if err != nil {
		logger.Warnf(ctx, "Failed to get chat model: %v", err)
		return fmt.Errorf("failed to get chat model: %w", err)
	}

	// The model's own metadata decides two things the agent cannot guess: how
	// much history fits before compaction, and whether images can be passed
	// through. Resolve it once, before the engine is built — the engine sizes
	// its memory consolidator from MaxContextTokens at construction.
	var agentModelSupportsVision bool
	modelContextWindow := 0
	agentConfig.ModelTokenBound = teamTokenBound(modelInfo)
	agentConfig.ModelRate = teamModelRate(modelInfo)
	if modelInfo != nil {
		agentModelSupportsVision = modelInfo.Parameters.SupportsVision
		modelContextWindow = modelInfo.Parameters.ContextWindow
		agentConfig.ModelMaxOutputTokens = modelruntime.ModelMaxOutputTokens(modelInfo)
	}
	agentConfig.MaxContextTokens = resolvedAgentWindow(agentConfig.MaxContextTokens, modelContextWindow)
	analyzeAgentImages(ctx, req, agentModelSupportsVision)
	agentConfig.ChatModelSupportsVision = agentModelSupportsVision

	logger.Infof(ctx, "Agent context window: %d tokens (model %s declares %d)",
		agentConfig.MaxContextTokens, effectiveModelID, modelContextWindow)

	// Get rerank model from custom agent config only when knowledge_search can
	// actually run. A disabled KB scope makes all KB tools ineffective, so it
	// must not force users to configure an otherwise-unused rerank model.
	var rerankModel rerank.Reranker
	if agentRequiresRerankModel(req.CustomAgent) {
		// Rerank model is resolved purely from the agent config now.
		// We used to fall back to ConversationConfig.RerankModelID at
		// the tenant level, but that path encouraged "leave rerank
		// blank on the agent and inherit silently" which made debugging
		// retrieval quality a guessing game across tenant settings vs
		// agent settings. Forcing the agent to declare its own rerank
		// model puts the configuration where the user actually edits
		// the agent. If a Wiki-only agent doesn't need reranking,
		// agentRequiresRerankModel() below already lets it pass.
		rerankModelID := req.CustomAgent.Config.RerankModelID
		if rerankModelID == "" && types.UsesWorkspaceModelFallback(req.CustomAgent) {
			// Nobody can set a rerank model on an internal agent, so it takes
			// the workspace's; search_knowledge keeps retrieval order without one.
			models, listErr := s.modelService.ListModels(ctx)
			if listErr != nil {
				logger.Warnf(ctx, "Failed to list models for internal agent %s rerank fallback: %v",
					req.CustomAgent.ID, listErr)
			}
			rerankModelID = pickWorkspaceRerankModelID(models)
			if rerankModelID == "" {
				logger.Infof(ctx, "No rerank model in the workspace, internal agent %s searches without reranking",
					req.CustomAgent.ID)
			}
		} else if rerankModelID == "" {
			logger.Warnf(ctx, "No rerank model configured for custom agent %s, but knowledge_search tool is enabled", req.CustomAgent.ID)
			return errors.New("rerank model is not configured: please set rerank_model_id on the agent")
		}

		if rerankModelID != "" {
			rerankModel, err = s.modelService.GetRerankModel(ctx, rerankModelID)
			if err != nil {
				logger.Warnf(ctx, "Failed to get rerank model: %v", err)
				return fmt.Errorf("failed to get rerank model: %w", err)
			}
		}
	} else {
		logger.Infof(ctx, "knowledge_search is unavailable for the effective agent scope, skipping rerank model initialization")
	}

	// Load multi-turn history directly from DB (the single source of truth).
	// AgentSteps on each historical assistant message are expanded into proper
	// assistant_with_tool_calls + tool messages so the model can see what was
	// tried last turn — except final_answer, which is replayed as the trailing
	// canonical assistant message. History is sized by the window, not by a
	// turn count: compaction and its persisted checkpoints keep it in bounds.
	// Ordinary Agent sessions replay prior tool steps. Scoped IM knowledge
	// sessions retain the conversation but omit prior tool transcripts so each
	// new turn retrieves evidence from its current authorized source scope.
	history := &agentHistoryEvidence{
		MessageRepository: s.messageRepo, documents: s.knowledgeService,
		chunks: s.chunkService, targets: agentConfig.SearchTargets,
	}
	if validator, ok := s.agentService.(interface {
		ValidateResumeSourceExtensions(context.Context, *types.QARequest, types.SearchTargets, []types.ResumeSource) error
	}); ok {
		history.extensions = validator.ValidateResumeSourceExtensions
	}
	if req.Resume != nil {
		if err := history.validateResume(ctx, req.Resume.Snapshot); err != nil {
			return err
		}
	}
	var llmContext []chat.Message
	if agentConfig.MultiTurnEnabled {
		budget := agent.HistoryTokenBudget(agentConfig)
		llmContext, agentConfig.ContextTokenScale, err = LoadAgentHistory(
			ctx, history, sessionID, budget, agentConfig.RetainRetrievalHistory,
		)
		if err != nil {
			logger.Warnf(ctx, "Failed to load agent history from DB: %v, continuing without history", err)
			llmContext = []chat.Message{}
		}
		logger.Infof(ctx, "Loaded %d history messages from DB (budget=%d tokens, token scale=%.2f)",
			len(llmContext), budget, agentConfig.ContextTokenScale)
	} else {
		logger.Infof(ctx, "Multi-turn disabled for this agent, running without history")
		llmContext = []chat.Message{}
	}

	// Hold the sandbox across this turn so an install that finishes while we
	// are running cannot rebuild the VM between tool calls. Staging below is
	// the first resolve: if the previous turn left a stale mark, that is
	// where the new image is picked up. HTTP send already holds the lease it
	// took before persisting the turn, so only direct callers take one here.
	if !req.TurnLeaseHeld {
		if sandboxSessionID != sessionID && !types.IsIMSandboxTurn(ctx) {
			if err := s.RejectSendIfRewinding(ctx, sandboxSessionID); err != nil {
				return err
			}
		}
		turnCtx, releaseTurn, err := s.holdAgentSandboxTurn(ctx, req, sandboxSessionID, agentConfig.SandboxConfigID)
		if err != nil {
			return err
		}
		defer releaseTurn()
		ctx = turnCtx
	}

	// Reconcile all durable session attachments into the session's remote
	// sandbox before the model can request shell or skill execution. The
	// durable storage URL — not the ephemeral sandbox path — remains the
	// source of truth. Gated on the sandbox manager advertising a session
	// filesystem capability so provider-neutral remote wiring stays here.
	var stagedAttachments []stagedSessionAttachment
	var layout sandbox.WorkspaceLayout
	var setup *agentSetupSandbox
	if !agentSandboxBlocked(ctx) {
		stager, ok := s.agentService.(sessionAttachmentStager)
		if !ok {
			return errors.New("agent service does not support session attachment staging")
		}
		// Probe the backend this session's sandbox actually runs on. Gating on the
		// process-wide manager instead could inspect a different backend than the
		// named workspace config selected by this agent.
		// Staging never opts in to the privileged host skill installer.
		setup = stager.prepareAgentSandbox(ctx, sandboxSessionID, &types.AgentConfig{SandboxConfigID: agentConfig.SandboxConfigID})
		if setup.err != nil {
			return fmt.Errorf("resolve sandbox file store for session %s: %w", sessionID, setup.err)
		}
		inputStore := sessionSandboxFileStore(setup.manager)
		layout = setup.layout
		// Shared children use the already staged parent workspace. Never
		// copy a child's private attachment history into the parent's inputs.
		if sandboxSessionID == sessionID && inputStore != nil && strings.TrimSpace(layout.InputDir) != "" {
			sessionAttachments, loadErr := s.messageRepo.GetSessionAttachments(ctx, sessionID)
			if loadErr != nil {
				return fmt.Errorf("load session attachments for sandbox staging: %w", loadErr)
			}
			ctx = withSessionInputPrune(ctx)
			stageCtx := withAgentSetupSandbox(ctx, setup)
			stagedAttachments, err = stager.stageSessionAttachments(
				stageCtx, sessionID, agentConfig.SandboxConfigID, req.Session.TenantID, sessionAttachments, layout,
			)
			if err != nil {
				return fmt.Errorf("restore session attachments into sandbox: %w", err)
			}
			// Potentially long writes must not carry old authority into registration.
			setup = nil
			for _, staged := range stagedAttachments {
				if staged.AttachmentPath == "" {
					continue
				}
				if agentConfig.AttachmentSandboxCopies == nil {
					agentConfig.AttachmentSandboxCopies = make(map[string]string, len(stagedAttachments))
				}
				agentConfig.AttachmentSandboxCopies[staged.Path] = staged.AttachmentPath
			}
		}

		pin, err := sandboxConfigForExistingSandbox(ctx, s.sandboxPinner, sandboxSessionID)
		if err != nil {
			return fmt.Errorf("read sandbox scope for child tasks: %w", err)
		}
		ctx = withChildSource(ctx, childSource{
			Agent: req.CustomAgent, ModelID: effectiveModelID, SandboxConfigID: pin.ConfigID, Pin: pin,
		})
	}

	// Create agent engine with EventBus
	logger.Info(ctx, "Creating agent engine")
	engineCtx := s.skillEngineContext(ctx, req.CustomAgent, agentConfig, allowPromptGrants)
	if setup != nil {
		engineCtx = withAgentSetupSandbox(engineCtx, setup)
	}
	engine, err := s.agentService.CreateAgentEngine(
		engineCtx,
		agentConfig,
		summaryModel,
		rerankModel,
		eventBus,
		sessionID,
		req.AssistantMessageID,
	)
	if err != nil {
		logger.Errorf(ctx, "Failed to create agent engine: %v", err)
		return err
	}
	historySources := history.loadedHistorySources(llmContext)
	if setter, ok := engine.(interface {
		SetHistorySourceProof([]types.ResumeSource)
	}); ok {
		setter.SetHistorySourceProof(historySources)
	} else if len(historySources) > 0 {
		return errResumeKnowledgeUnavailable
	}
	if recorder, ok := engine.(interface {
		SetWikiEvidenceRecorder(func(context.Context, []types.WikiReadEvidence))
	}); ok {
		recorder.SetWikiEvidenceRecorder(recordTurnWikiEvidence)
	}
	if recorder, ok := engine.(interface {
		SetDocumentEvidenceRecorder(func(context.Context, []types.DocumentReadEvidence))
	}); ok {
		recorder.SetDocumentEvidenceRecorder(recordTurnDocumentEvidence)
	}

	// Recall long-term memory for this turn. Like the RAG path this is a
	// no-model read, and an agent may opt out of it entirely.
	memoryCtx := types.ApplyAgentMemoryPreference(ctx, agentConfig.MemoryEnabled)
	if s.memoryService != nil {
		recall := s.memoryService.Recall(memoryCtx, req.Query)
		if recall.Prompt != "" {
			engine.SetMemoryPrompt(recall.Prompt)
			used := types.UsedMemoriesFromItems(recall.Items)
			if err := eventBus.Emit(ctx, event.Event{
				Type:      event.EventMemoryRecalled,
				SessionID: sessionID,
				Data:      event.MemoryRecalledData{Memories: used},
			}); err != nil {
				logger.Warnf(ctx, "Failed to emit memory recalled event: %v", err)
			}
			logger.Infof(ctx, "Injected %d long-term memories into agent context", len(used))
		}
	}

	// Mid-run steering: when the caller supplied a sink, the engine will drain
	// user-appended messages at every round boundary and persist accepted ones
	// through it. Nil (IM/embed) keeps the old behaviour untouched.
	if req.SteerSink != nil {
		engine.SetSteerSink(req.SteerSink)
	}

	engine.SetRunMode(req.Mode)
	if req.RunNote != "" {
		if noted, ok := engine.(interface{ SetRunNote(string) }); ok {
			noted.SetRunNote(req.RunNote)
		}
	}
	collaborating := false
	if bound, ok := engine.(interface{ HasCollaboration() bool }); ok {
		collaborating = bound.HasCollaboration()
		if collaborating {
			ctx = withChildSearchScope(ctx, agentConfig.SearchTargets)
		}
	}
	promptSuspend := s.cfg != nil && s.cfg.Agent.PromptSuspend()
	// Only an admitted receiver may persist IM parent waits. An IM
	// checkpoint never opens the Web prompt/approval recovery path.
	channelWait := collaborating && channelCheckpointFrom(ctx) != nil && types.ChannelCollaborationFromContext(ctx) != nil
	if channelWait || (req.Suspendable && (promptSuspend || collaborating)) {
		if request, err := json.Marshal(resumableAgentRequest(ctx, req)); err != nil {
			logger.Warnf(ctx, "Run cannot be suspended, encoding its request failed: %v", err)
		} else {
			engine.EnableSuspension(request)
			// Scheduler-owned children always suspend on prompts: their approvals
			// are forwarded to the parent and resumed by the scheduler.
			if b := collaboration.FromContext(ctx); channelWait || (!promptSuspend && (b == nil || b.Child == nil)) {
				if restricted, ok := engine.(interface{ RestrictSuspensionToCollaboration() }); ok {
					restricted.RestrictSuspensionToCollaboration()
				}
			}
		}
	}

	// A compaction that ends on a stored turn is written back onto it, so the
	// next turn loads the summary instead of summarizing the same history
	// again. Without multi-turn there is no stored history to end on.
	if agentConfig.MultiTurnEnabled {
		engine.SetContextCheckpointSink(messageCheckpointSink{repo: s.messageRepo, sessionID: sessionID})
	}

	ctx, agentQuery, agentImageURLs := buildAgentModelInput(
		ctx, req, agentModelSupportsVision, agentImageDescriber(engine),
	)
	if len(agentImageURLs) > 0 {
		logger.Infof(ctx, "Agent model supports vision, passing %d image(s) directly", len(agentImageURLs))
	}
	if manifest := buildSandboxAttachmentsPrompt(stagedAttachments, layout); manifest != "" {
		agentQuery += manifest
		logger.Infof(ctx, "Appended %d staged sandbox attachment path(s) to agent query", len(stagedAttachments))
	}

	// Scope envelopes (runtime_context / must_use) are injected per LLM call inside
	// the agent engine only; we intentionally do not persist them on user messages
	// so multi-turn history stays clean and is not skewed by stale @mention scope.

	// Execute agent with streaming (asynchronously)
	// Events will be emitted to EventBus and handled by the Handler layer
	logger.Info(ctx, "Executing agent with streaming")
	if req.Resume != nil {
		_, err = engine.Resume(ctx, sessionID, req.AssistantMessageID, llmContext,
			req.Resume.Snapshot, req.Resume.Prompt)
	} else {
		_, err = engine.Execute(ctx, sessionID, req.AssistantMessageID, agentQuery, llmContext, agentImageURLs)
	}
	if err != nil {
		logger.Errorf(ctx, "Agent execution failed: error_type=%T", err)
	}
	// The engine publishes the terminal snapshot and error. Propagate the
	// cause so non-stream consumers can distinguish failure from an answer.
	return err
}

// logAgentQAStart keeps the request correlated without copying the question,
// quoted message, attachments or serialized session into routine server logs.
func logAgentQAStart(ctx context.Context, req *types.QARequest, agentTenantID uint64) {
	requestID, _ := types.RequestIDFromContext(ctx)
	common.PipelineInfo(ctx, "AgentQA", "start", map[string]interface{}{
		"request_id":         requestID,
		"session_id":         req.Session.ID,
		"tenant_id":          agentTenantID,
		"query_len":          len(req.Query),
		"quoted_context_len": len(req.QuotedContext),
		"attachment_count":   len(req.Attachments),
	})
}

// resumableAgentRequest keeps the durable part of req needed to rebuild the
// run elsewhere. Session, attachments and images are reloaded from storage.
func resumableAgentRequest(ctx context.Context, req *types.QARequest) types.ResumableAgentRequest {
	r := types.ResumableAgentRequest{
		ActingVia:           types.ActingViaFromContext(ctx),
		Query:               req.Query,
		SummaryModelID:      req.SummaryModelID,
		ReasoningEffort:     req.ReasoningEffort,
		SharedAgentReadOnly: req.SharedAgentReadOnly,
		KnowledgeBaseIDs:    req.KnowledgeBaseIDs,
		KnowledgeIDs:        req.KnowledgeIDs,
		TagScopes:           req.TagScopes,
		MCPServiceIDs:       req.MCPServiceIDs,
		SkillNames:          req.SkillNames,
		WebSearchEnabled:    req.WebSearchEnabled,
		QuestionOrigin:      req.QuestionOrigin,
		PageContext:         req.PageContext,
		AssistantAccess:     req.AssistantAccess,
		Collaboration:       resumableCollaboration(ctx, req.Collaboration),
		UserMessageID:       req.UserMessageID,
		Language:            types.LanguageFromContextOrDefault(ctx),
	}
	if req.CustomAgent != nil {
		r.AgentID, r.AgentTenantID = req.CustomAgent.ID, req.CustomAgent.TenantID
	}
	return r
}

// buildAgentConfig creates a runtime AgentConfig from the QARequest's custom agent configuration,
// tenant info, and resolved knowledge bases / search targets.
func (s *sessionService) buildAgentConfig(
	ctx context.Context,
	req *types.QARequest,
	tenantInfo *types.Tenant,
	agentTenantID uint64,
) (*types.AgentConfig, error) {
	if inherited, err := inheritedConfigFromBinding(ctx); err != nil {
		return nil, err
	} else if inherited != nil {
		return s.restoreInheritedConfig(ctx, inherited, tenantInfo)
	}
	customAgent := req.CustomAgent
	agentConfig := &types.AgentConfig{
		MaxIterations:                 customAgent.Config.MaxIterations,
		Temperature:                   customAgent.Config.Temperature,
		WebSearchEnabled:              customAgent.Config.WebSearchEnabled && req.WebSearchEnabled,
		WebSearchMaxResults:           customAgent.Config.WebSearchMaxResults,
		WebSearchProviderID:           customAgent.Config.WebSearchProviderID,
		MultiTurnEnabled:              customAgent.Config.MultiTurnEnabled,
		MemoryEnabled:                 customAgent.Config.MemoryEnabled,
		MCPSelectionMode:              types.NormalizeMCPSelectionMode(customAgent.Config.MCPSelectionMode),
		MCPServices:                   customAgent.Config.MCPServices,
		MCPAuthWaitTimeout:            customAgent.Config.MCPAuthWaitTimeout,
		AttachmentParseWaitTimeoutSec: customAgent.Config.AttachmentParseWaitTimeoutSec,
		Thinking:                      customAgent.Config.Thinking,
		ReasoningEffort:               customAgent.Config.ReasoningEffort,
		CitationEnabled:               customAgent.Config.CitationEnabled,
		RetrieveKBOnlyWhenMentioned:   customAgent.Config.RetrieveKBOnlyWhenMentioned,
		LLMCallTimeout:                customAgent.Config.LLMCallTimeout,
		MaxCompletionTokens:           customAgent.Config.MaxCompletionTokens,
		RetainRetrievalHistory:        customAgent.Config.RetainRetrievalHistory,
		SharedAgentReadOnly:           req.SharedAgentReadOnly,
		AssistantAccess:               types.CapAccessLevel(req.AssistantAccess, customAgent.Config.AccessLevel),
		// Ordinary turns opt into parallel read-only tools. Inherited runs
		// return above with their own flag; writes remain ordered barriers.
		ParallelToolCalls: true,
	}
	applyRequestReasoningEffort(req.ReasoningEffort, &agentConfig.Thinking, &agentConfig.ReasoningEffort)
	// Falls back to global configuration if no specific timeout is set for the agent.
	if agentConfig.LLMCallTimeout == 0 && s.cfg.Agent != nil && s.cfg.Agent.LLMCallTimeout > 0 {
		agentConfig.LLMCallTimeout = s.cfg.Agent.LLMCallTimeout
	}

	// Check provenance before looking up installed skills. Skills, pinned
	// names may otherwise appear even without a sandbox.
	blocked := agentSandboxBlocked(ctx) || (!types.HasIMKnowledgeScope(ctx) && !types.SessionAllowsWebSandbox(req.Session))
	if blocked {
	} else {
		s.configureSkillsFromAgent(ctx, agentConfig, customAgent)
	}

	// Then add the skills installed into the sandbox config this run boots.
	//
	// The workspace is the one on the context rather than the agent's owner,
	// because that is where resolveSandboxForExecution reads it; skillsForRun
	// picks the config the same way the sandbox resolution does.
	sandboxTenantID, _ := types.TenantIDFromContext(ctx)
	var (
		skillConfigID string
		tenantSkills  []*types.TenantSkillEntity
	)
	// IM knowledge scope must not enumerate host skills or a previously pinned image.
	if !blocked && !types.HasIMKnowledgeScope(ctx) {
		if s.hostDesktop {
			skillConfigID, tenantSkills = hostSkillsForRun(ctx, s.tenantSkillRepo, s.hostSkillTree, sandboxTenantID)
		} else {
			if customAgent.Config.ManagedSandbox != nil {
				selected, err := s.managedSandboxForAgent(ctx, req, agentTenantID)
				if err != nil {
					return nil, err
				}
				agentConfig.SandboxConfigID = selected
			}
			skillConfigID, tenantSkills = skillsForRun(
				ctx, s.sandboxPinner, s.sandboxConfigRepo, s.tenantSkillRepo,
				sandboxTenantID, req.Session.ID, agentConfig.SandboxConfigID,
			)
		}
	}
	agentConfig.TenantSkills = tenantSkills
	if len(tenantSkills) > 0 {
		// The config named here is the one the skills came from, which is the
		// pinned one whenever it differs from the agent's - the only case the
		// line is worth reading.
		logger.Infof(ctx, "Sandbox config %s offers %d installed skill(s) to this run",
			skillConfigID, len(tenantSkills))
	}

	// Resolve knowledge bases using shared helper
	kbIDs, knowledgeIDs, err := s.resolveKnowledgeBases(ctx, req)
	if err != nil {
		return nil, err
	}
	agentConfig.KnowledgeBases = kbIDs
	agentConfig.KnowledgeIDs = knowledgeIDs

	// An unset list selects the default tools; an empty one means none.
	agentConfig.AllowedTools = tools.EffectiveAllowedTools(customAgent.Config.AllowedTools)
	// Apply per-turn @Skill / @MCP scope. Each helper narrows the agent's
	// whitelist to the mentioned items and records the pinned set used for the
	// <must_use> hint, keeping all scope logic in one place per resource type.
	isSharedAgent := req.SharedAgentReadOnly
	applyPerRequestSkillScope(ctx, agentConfig, customAgent.Config.SkillsSelectionMode, req.SkillNames)
	applyPerRequestMCPScope(ctx, agentConfig, customAgent.Config.MCPServices, isSharedAgent, req.MCPServiceIDs)

	// Evaluate the shared capability SSOT so buildAgentConfig and preview agree
	// on channel restrictions, MCP, web search, sandbox/skills, and built-in grants.
	hasKnowledge := len(agentConfig.KnowledgeBases) > 0 || len(agentConfig.KnowledgeIDs) > 0 || len(req.TagScopes) > 0
	caps := s.resolveTurnCapabilities(ctx, req, blocked, hasKnowledge)
	agentConfig.WebSearchEnabled = caps.WebSearchEnabled
	if !caps.MCPEnabled {
		agentConfig.MCPSelectionMode = "none"
		agentConfig.MCPServices = nil
		agentConfig.PinnedMCPServiceIDs = nil
	}
	if !types.HasIMKnowledgeScope(ctx) {
		if !caps.SandboxEnabled {
			agentConfig.SandboxConfigID = ""
		}
		if !caps.SkillsEnabled {
			agentConfig.SkillsEnabled = false
			agentConfig.AllowedSkills = nil
			agentConfig.PinnedSkillNames = nil
		}
	}

	// An endpoint grants retrieval and answering only. Apply the intersection
	// after expanding defaults and normalizing legacy tool names.
	if caps.ReadOnlyRetrievalOnly {
		allowed := make([]string, 0, len(agentConfig.AllowedTools))
		for _, name := range agentConfig.AllowedTools {
			switch name {
			case tools.ToolSearchKnowledge, tools.ToolListDocuments, tools.ToolReadDocument,
				tools.ToolQueryKnowledgeGraph, tools.ToolWikiSearch, tools.ToolWikiReadPage:
				allowed = append(allowed, name)
			}
		}
		agentConfig.AllowedTools = allowed
	}

	// Use custom agent's system prompt if specified
	if systemPrompt, _ := s.cfg.ResolveCustomAgentPrompts(customAgent); systemPrompt != "" {
		agentConfig.UseCustomSystemPrompt = true
		agentConfig.SystemPrompt = systemPrompt
	}

	logger.Infof(ctx, "Custom agent config applied: MaxIterations=%d, Temperature=%.2f, AllowedTools=%v, WebSearchEnabled=%v",
		agentConfig.MaxIterations, agentConfig.Temperature, agentConfig.AllowedTools, agentConfig.WebSearchEnabled)

	// Set web search max results from tenant config if not set (default: 5)
	if agentConfig.WebSearchMaxResults == 0 {
		agentConfig.WebSearchMaxResults = 5
		if tenantInfo.WebSearchConfig != nil && tenantInfo.WebSearchConfig.MaxResults > 0 {
			agentConfig.WebSearchMaxResults = tenantInfo.WebSearchConfig.MaxResults
		}
	}

	// Resolve web search provider ID: agent-level > tenant default (is_default=true)
	if agentConfig.WebSearchProviderID == "" {
		if defaultProvider, err := s.webSearchProviderRepo.GetDefault(ctx, tenantInfo.ID); err == nil && defaultProvider != nil {
			agentConfig.WebSearchProviderID = defaultProvider.ID
		}
	}

	logger.Infof(ctx, "Merged agent config from tenant %d and session %s", tenantInfo.ID, req.Session.ID)

	// Log knowledge bases if present
	if len(agentConfig.KnowledgeBases) > 0 || len(req.TagScopes) > 0 {
		if len(agentConfig.KnowledgeBases) > 0 {
			logger.Infof(ctx, "Agent configured with %d knowledge base(s): %v",
				len(agentConfig.KnowledgeBases), agentConfig.KnowledgeBases)
		} else {
			logger.Infof(ctx, "Agent configured with %d tag-scoped search target(s)", len(req.TagScopes))
		}
	} else {
		logger.Infof(ctx, "No knowledge bases specified for agent, running in pure agent mode")
	}

	// Build search targets using agent's tenant (handler has validated access for shared agent)
	searchTargets, err := s.buildSearchTargets(ctx, agentTenantID, agentConfig.KnowledgeBases, agentConfig.KnowledgeIDs, req.TagScopes)
	if err != nil {
		return nil, fmt.Errorf("build search targets: %w", err)
	}
	agentConfig.SearchTargets = searchTargets
	if !req.SharedAgentReadOnly {
		roleEnforced := s.cfg != nil && s.cfg.Tenant.IsRBACEnforced()
		agentConfig.WritableKBIDs = kbWritableIDs(ctx, s.kbShareService, searchTargets, roleEnforced)
		if caps.OperationCatalogEnabled {
			agentConfig.OperationsAgentID = req.CustomAgent.ID
			agentConfig.AssistantAccess = tenantInfo.AssistantConfig.EffectiveAccessLevel(req.AssistantAccess)
			if cfg := tenantInfo.AssistantConfig; cfg != nil {
				agentConfig.AssistantName = strings.TrimSpace(cfg.DisplayName)
			}
		}
		if agentConfig.AssistantAccess == types.AssistantAccessReadOnly {
			// Wiki tools write outside the catalog; read-only covers them too.
			agentConfig.WritableKBIDs = nil
		}
	}
	agentConfig.QuestionOrigin = questionOriginInTargets(ctx, req.QuestionOrigin, searchTargets)
	agentConfig.PageContext = pageContextInTargets(ctx, req.PageContext, searchTargets)
	agentConfig.ProductDocs = caps.ProductDocsEnabled
	// Document tags are stored in knowledge_tag_relations, so document-KB tag
	// scopes are resolved to concrete knowledge IDs before retrieval. Preserve
	// those resolved IDs as this turn's pinned documents as well: otherwise the
	// Agent tools are correctly constrained behind the scenes, but the model only
	// sees a bound KB and does not know which documents the user explicitly chose.
	if len(req.TagScopes) > 0 {
		agentConfig.KnowledgeIDs = mergeResolvedTagKnowledgeIDs(
			agentConfig.KnowledgeIDs,
			searchTargets,
			req.TagScopes,
		)
	}
	logger.Infof(ctx, "Agent search targets built: %d targets", len(searchTargets))

	// MaxContextTokens is deliberately left unset here. The caller fills it
	// from the resolved model's declared window, which is not known yet.

	return agentConfig, nil
}

func (s *sessionService) resolveTurnCapabilities(
	ctx context.Context,
	req *types.QARequest,
	blocked bool,
	hasKnowledge bool,
) types.EffectiveCapabilities {
	channel, unscopedIM := resolveRuntimeCapabilityChannel(ctx, req.Session)
	grant, hasGrant := types.IMSandboxGrantFromContext(ctx)
	customAgent := req.CustomAgent
	activePromptSkill := false
	if !blocked && customAgent != nil {
		mode := customAgent.Config.SkillsSelectionMode
		activePromptSkill = mode == "all" || (mode == "selected" && len(customAgent.Config.SelectedSkills) > 0)
	}
	imWebAuthorized := imPublicWebAuthorized(ctx)
	in := types.EffectiveCapabilityInput{
		Agent:                 customAgent,
		Channel:               channel,
		SharedAgentReadOnly:   req.SharedAgentReadOnly,
		UnscopedIM:            unscopedIM,
		IMAllowSandboxShell:   hasGrant && grant.AllowShell,
		IMAllowSandboxSkills:  hasGrant && grant.AllowSkills,
		IMAllowProject:        hasGrant && grant.AllowProject,
		IMAllowWebSearch:      imWebAuthorized,
		ActivePromptSkill:     activePromptSkill,
		HasRuntimeTurnState:   true,
		RequestWebSearch:      req.WebSearchEnabled,
		IMPublicWebAuthorized: imWebAuthorized,
		IsMCPEndpoint:         isMCPEndpointRequest(ctx),
		SandboxBlocked:        blocked,
		HostDesktop:           s.hostDesktop || s.hostSandbox != nil,
		HasKnowledgeScope:     hasKnowledge,
		HasOriginalCatalog:    types.OriginalCatalog(ctx) != nil,
	}
	return types.ResolveEffectiveCapabilities(in)
}

func mergeResolvedTagKnowledgeIDs(
	existing []string,
	searchTargets types.SearchTargets,
	tagScopes []types.TagScope,
) []string {
	tagKBs := make(map[string]bool, len(tagScopes))
	for _, scope := range tagScopes {
		if scope.KnowledgeBaseID != "" && len(scope.TagIDs) > 0 {
			tagKBs[scope.KnowledgeBaseID] = true
		}
	}
	if len(tagKBs) == 0 {
		return uniqueNonEmptyStrings(existing)
	}

	merged := append([]string(nil), existing...)
	for _, target := range searchTargets {
		if target == nil || !tagKBs[target.KnowledgeBaseID] || target.Type != types.SearchTargetTypeKnowledge {
			continue
		}
		merged = append(merged, target.KnowledgeIDs...)
	}
	return uniqueNonEmptyStrings(merged)
}

// applyPerRequestSkillScope records the @Skill mentions for this turn as the
// pinned set that drives the <must_use> hint. It deliberately does NOT narrow
// the allow-gate: an agent whose prompt requires a skill the user did not
// @mention must still be able to read and execute it. Mentioning a skill only
// prioritizes it, it never revokes access to the agent's configured set.
//
// It is a no-op when no skills were mentioned or skills are disabled.
func applyPerRequestSkillScope(
	ctx context.Context,
	agentConfig *types.AgentConfig,
	skillsMode string,
	requested []string,
) {
	if len(requested) == 0 {
		return
	}
	if skillsMode == "none" || skillsMode == "" {
		logger.Warnf(ctx, "Ignoring @skill mention: agent skills selection is disabled (mode=%s)", skillsMode)
		return
	}
	if !agentConfig.SkillsEnabled {
		return
	}
	// PinnedSkillNames carries only mentioned skills that are currently
	// allowed, so the <must_use> hint never directs the model at a skill it
	// cannot load. An empty AllowedSkills means all skills are allowed,
	// matching Manager.isSkillAllowed, so every mention is pinned in that case.
	agentConfig.PinnedSkillNames = pinPreservingRequestOrder(requested, agentConfig.AllowedSkills)
	logger.Infof(ctx, "Applied per-request @skill scope: requested=%v effective=%v pinned=%v",
		requested, agentConfig.AllowedSkills, agentConfig.PinnedSkillNames)
}

// applyPerRequestMCPScope pins authorized @MCP mentions for the <must_use> hint,
// preserving access to the rest of the agent's configured services. Disabled
// modes also discard stale IDs from earlier configuration snapshots.
func applyPerRequestMCPScope(
	ctx context.Context,
	agentConfig *types.AgentConfig,
	agentPresetMCPs []string,
	isSharedAgent bool,
	requested []string,
) {
	agentConfig.MCPSelectionMode = types.NormalizeMCPSelectionMode(agentConfig.MCPSelectionMode)
	agentConfig.PinnedMCPServiceIDs = nil
	if agentConfig.MCPSelectionMode == "none" {
		agentConfig.MCPServices = nil
		return
	}
	if len(requested) == 0 {
		return
	}
	mentioned := dedupPreservingOrder(requested)
	effective, _ := resolvePerRequestMCPScope(
		mentioned, agentPresetMCPs, agentConfig.MCPSelectionMode, isSharedAgent,
	)
	if len(effective) == 0 {
		logger.Warnf(ctx, "Ignoring @MCP scope outside agent preset: requested=%v agent=%v shared=%v",
			requested, agentPresetMCPs, isSharedAgent)
		return
	}
	agentConfig.PinnedMCPServiceIDs = effective
	logger.Infof(ctx, "Applied per-request @MCP priority: requested=%v mode=%s pinned=%v",
		requested, agentConfig.MCPSelectionMode, effective)
}

// resolvePerRequestMCPScope selects authorized mentions for per-turn priority.
// It does not modify the registration scope. Shared agents may only pin services
// in the agent preset, and selectionMode "none" rejects all mentions.
func resolvePerRequestMCPScope(
	mentioned, agentMCPs []string,
	selectionMode string,
	isSharedAgent bool,
) (effective []string, mode string) {
	selectionMode = types.NormalizeMCPSelectionMode(selectionMode)
	if selectionMode == "none" || len(mentioned) == 0 {
		return nil, selectionMode
	}
	if isSharedAgent {
		mentioned = intersectPreservingRequestOrder(mentioned, agentMCPs)
		if len(mentioned) == 0 {
			return nil, selectionMode
		}
	}
	effective = mentioned
	if selectionMode == "selected" {
		effective = intersectPreservingRequestOrder(mentioned, agentMCPs)
	}
	if len(effective) == 0 {
		return nil, selectionMode
	}
	return effective, "selected"
}

func intersectPreservingRequestOrder(requested []string, allowed []string) []string {
	allowedSet := make(map[string]bool, len(allowed))
	for _, value := range allowed {
		if value != "" {
			allowedSet[value] = true
		}
	}
	result := make([]string, 0, len(requested))
	seen := make(map[string]bool, len(requested))
	for _, value := range requested {
		if value == "" || seen[value] || !allowedSet[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

// pinPreservingRequestOrder returns the requested skills that are allowed,
// preserving request order. Unlike intersectPreservingRequestOrder, an empty
// allowed list is treated as "all skills allowed" (matching
// Manager.isSkillAllowed), so every requested skill is pinned.
func pinPreservingRequestOrder(requested []string, allowed []string) []string {
	allowedAll := len(allowed) == 0
	allowedSet := make(map[string]bool, len(allowed))
	for _, value := range allowed {
		if value != "" {
			allowedSet[value] = true
		}
	}
	result := make([]string, 0, len(requested))
	seen := make(map[string]bool, len(requested))
	for _, value := range requested {
		if value == "" || seen[value] {
			continue
		}
		if !allowedAll && !allowedSet[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

func dedupPreservingOrder(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

// configureSkillsFromAgent turns the agent's skill picker into runtime flags.
// The skills themselves come from the sandbox image (TenantSkills), not from
// a host skill directory — that copy is not what shell_exec would find
// inside the sandbox.
func (s *sessionService) configureSkillsFromAgent(
	ctx context.Context,
	agentConfig *types.AgentConfig,
	customAgent *types.CustomAgent,
) {
	if customAgent == nil {
		return
	}
	agentConfig.SandboxConfigID = customAgent.Config.SandboxConfigID
	switch customAgent.Config.SkillsSelectionMode {
	case "all":
		agentConfig.SkillsEnabled = true
		agentConfig.AllowedSkills = nil
		logger.Infof(ctx, "SkillsSelectionMode=all: using installed sandbox skills")
	case "selected":
		if len(customAgent.Config.SelectedSkills) > 0 {
			agentConfig.SkillsEnabled = true
			agentConfig.AllowedSkills = customAgent.Config.SelectedSkills
			logger.Infof(ctx, "SkillsSelectionMode=selected: enabled %d selected skills: %v",
				len(customAgent.Config.SelectedSkills), customAgent.Config.SelectedSkills)
		} else {
			agentConfig.SkillsEnabled = false
			logger.Infof(ctx, "SkillsSelectionMode=selected but no skills selected: skills disabled")
		}
	case "none", "":
		agentConfig.SkillsEnabled = false
		logger.Infof(ctx, "SkillsSelectionMode=%s: skills disabled", customAgent.Config.SkillsSelectionMode)
	default:
		agentConfig.SkillsEnabled = false
		logger.Warnf(ctx, "Unknown SkillsSelectionMode=%s: skills disabled", customAgent.Config.SkillsSelectionMode)
	}
}

// questionOriginInTargets keeps a suggested question's origin only when this
// turn's search targets reach it, so the hint never points the model at
// anything the tools cannot read. The base must be searched this turn (a whole
// base, or a document/tag scope inside it); the document is kept only when a
// target for that base covers it.
func questionOriginInTargets(
	ctx context.Context, origin *types.QuestionOrigin, targets types.SearchTargets,
) *types.QuestionOrigin {
	if origin == nil {
		return nil
	}
	kbID := strings.TrimSpace(origin.KnowledgeBaseID)
	if kbID == "" {
		return nil
	}
	if !targets.ContainsKB(kbID) {
		logger.Infof(ctx, "Ignoring question origin: knowledge base %s is outside this turn's search targets",
			secutils.SanitizeForLog(kbID))
		return nil
	}
	kept := &types.QuestionOrigin{KnowledgeBaseID: kbID}
	if docID := strings.TrimSpace(origin.KnowledgeID); docID != "" && targetsCoverDocument(targets, kbID, docID) {
		kept.KnowledgeID = docID
	}
	return kept
}

// pageContextInTargets keeps the page the user has open only when this turn's
// search targets reach its knowledge base, and its document only when a
// target covers it. The Wiki slug and issue IDs are kept as given (trimmed,
// deduplicated and bounded); the agent service checks they exist in that base
// before showing them to the model. Resources outside knowledge bases (agent,
// model, MCP service, chat message) and a known page identifier are kept as
// given; the agent service verifies them.
func pageContextInTargets(
	ctx context.Context, page *types.PageContext, targets types.SearchTargets,
) *types.PageContext {
	if page == nil {
		return nil
	}
	kept := &types.PageContext{
		AgentID:      strings.TrimSpace(page.AgentID),
		ModelID:      strings.TrimSpace(page.ModelID),
		MCPServiceID: strings.TrimSpace(page.MCPServiceID),
		Title:        types.NormalizePageView(page.Title),
		View:         types.NormalizePageView(page.View),
		Selection:    page.Selection.Normalize(),
	}
	if p := strings.TrimSpace(page.Page); types.IsPageContextPage(p) {
		kept.Page = p
		if section := strings.TrimSpace(page.Section); types.IsPageContextSection(section) {
			kept.Section = section
		}
	}
	if sessionID, messageID := strings.TrimSpace(page.SessionID), strings.TrimSpace(page.MessageID); sessionID != "" {
		kept.SessionID = sessionID
		kept.MessageID = messageID
	}
	kbID := strings.TrimSpace(page.KnowledgeBaseID)
	if kbID == "" || !targets.ContainsKB(kbID) {
		if kbID != "" {
			logger.Infof(ctx, "Ignoring page context: knowledge base %s is outside this turn's search targets",
				secutils.SanitizeForLog(kbID))
		}
		if kept.Page == "" && kept.AgentID == "" && kept.ModelID == "" &&
			kept.MCPServiceID == "" && kept.SessionID == "" && kept.Title == "" && kept.View == "" &&
			kept.Selection == nil {
			return nil
		}
		return kept
	}
	kept.KnowledgeBaseID = kbID
	kept.WikiSlug = strings.TrimSpace(page.WikiSlug)
	if docID := strings.TrimSpace(page.KnowledgeID); docID != "" && targetsCoverDocument(targets, kbID, docID) {
		kept.KnowledgeID = docID
	}
	seen := make(map[string]struct{}, len(page.WikiIssueIDs))
	for _, id := range page.WikiIssueIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		if len(kept.WikiIssueIDs) == types.MaxPageContextIssues {
			break
		}
		seen[id] = struct{}{}
		kept.WikiIssueIDs = append(kept.WikiIssueIDs, id)
	}
	return kept
}

// targetsCoverDocument reports whether a target for kbID can read docID: an
// unfiltered whole-base target, or a document scope that lists it. A
// tag-filtered base cannot be checked per document here, so it does not count.
func targetsCoverDocument(targets types.SearchTargets, kbID, docID string) bool {
	for _, t := range targets {
		if t == nil || t.KnowledgeBaseID != kbID {
			continue
		}
		switch t.Type {
		case types.SearchTargetTypeKnowledgeBase:
			if len(t.TagIDs) == 0 {
				return true
			}
		case types.SearchTargetTypeKnowledge:
			if slices.Contains(t.KnowledgeIDs, docID) {
				return true
			}
		}
	}
	return false
}
