package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/hitl"
	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AgentCollaboration owns durable work and binds SessionService after DI has
// resolved its dependency on AgentService. No request context or credentials
// survive in the work record; workers reauthorize the user and membership.
type AgentCollaboration struct {
	channelTurns  sync.Map // collaboration.Scope -> *channelCollaborationTurn
	artifactFiles func(context.Context, *collaboration.Binding, string) tools.ArtifactFileSource
	sandboxPinner *SessionSandboxPinner
	Runtime       *collaboration.Runtime
	db            *gorm.DB
	agents        interfaces.CustomAgentService
	messages      interfaces.MessageService
	users         interfaces.UserService
	members       interfaces.TenantMemberService
	tenants       interfaces.TenantService
	sessions      interfaces.SessionService
	broker        *hitl.Broker
	gate          approval.BuiltinApproval
	streams       interfaces.StreamManager
	ParentSteer   func(context.Context, *types.Session, *types.Message) types.SteerSink
	ParentEvents  func(context.Context, *types.Session, *types.Message, *event.EventBus) func(context.Context) error
	ChildEvents   func(context.Context, *types.Session, *types.Message, *event.EventBus) func(context.Context) error
}

// NewAgentCollaboration constructs the service and its durable execution runtime.
func NewAgentCollaboration(
	db *gorm.DB,
	agents interfaces.CustomAgentService,
	messages interfaces.MessageService,
	users interfaces.UserService,
	members interfaces.TenantMemberService,
	tenants interfaces.TenantService,
) *AgentCollaboration {
	s := &AgentCollaboration{
		db:       db,
		agents:   agents,
		messages: messages,
		users:    users,
		members:  members,
		tenants:  tenants,
	}
	s.Runtime = collaboration.New(collaboration.NewStore(db), s.run)
	s.Runtime.SchedulingUser = func(scope collaboration.Scope) string {
		if turn := s.channelTurn(scope); turn != nil && turn.principal.ID != "" {
			// The persisted channel scope intentionally includes the message ID.
			// Rotate by admitted actor instead, without storing the native ID.
			return fmt.Sprintf("im:%x", sha256.Sum256([]byte(turn.principal.ID)))
		}
		return ""
	}
	s.Runtime.WakeParent = s.resumeParent
	s.Runtime.Reconcile = s.reconcile
	s.Runtime.ParentInput = s.parentHasInput
	s.Runtime.Prune = s.prune
	return s
}

// Bind attaches the session executor used by child runs.
func (s *AgentCollaboration) Bind(sessions interfaces.SessionService) {
	s.sessions = sessions
	if owner, ok := sessions.(interface {
		SetDeletedSessionsHook(func(context.Context, uint64, string, []string))
	}); ok {
		owner.SetDeletedSessionsHook(s.forgetSessions)
	}
}

// forgetSessions stops collaborations of deleted conversations, soft-deletes
// their child conversations like the parent, and drops the internal records.
func (s *AgentCollaboration) forgetSessions(ctx context.Context, tenantID uint64, userID string, sessionIDs []string) {
	if len(sessionIDs) == 0 {
		return
	}
	if err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND scope = ? AND scope_id IN ?", tenantID, types.AgentGrantScopeSession, sessionIDs).
		Delete(&types.AgentGrant{}).Error; err != nil {
		logger.Warnf(ctx, "Delete grants of deleted sessions: %v", err)
	}
	var rows []collaboration.Record
	query := s.db.WithContext(ctx).Where("tenant_id = ? AND session_id IN ?", tenantID, sessionIDs)
	if userID != "" {
		query = query.Where("user_id = ?", userID)
	}
	if err := query.Find(&rows).Error; err != nil {
		logger.Warnf(ctx, "List collaborations of deleted sessions: %v", err)
		return
	}
	childIDs := map[string][]string{}
	groupIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		groupIDs = append(groupIDs, row.ID)
		scope := collaboration.Scope{TenantID: row.TenantID, UserID: row.UserID, SessionID: row.SessionID, ID: row.ID}
		if row.Status == "active" || row.Status == "cancelling" {
			if err := s.Runtime.Cancel(ctx, scope); err != nil && !errors.Is(err, collaboration.ErrHistoryLimit) {
				logger.Warnf(ctx, "Cancel collaboration %s of deleted session: %v", row.ID, err)
			}
		}
		var g collaboration.Group
		if err := json.Unmarshal([]byte(row.Data), &g); err != nil {
			continue
		}
		for _, m := range g.Members {
			childIDs[row.UserID] = append(childIDs[row.UserID], m.SessionID)
		}
	}
	for owner, ids := range childIDs {
		if err := s.db.WithContext(ctx).
			Where("tenant_id = ? AND user_id = ? AND kind = ? AND id IN ?",
				tenantID, owner, types.SessionKindAgentDelegated, ids).
			Delete(&types.Session{}).Error; err != nil {
			logger.Warnf(ctx, "Delete child conversations of deleted sessions: %v", err)
		}
	}
	// Active records stay until their workers observe cancellation; the
	// scheduler's prune removes them once terminal.
	if len(groupIDs) == 0 {
		return
	}
	if err := s.db.WithContext(ctx).
		Where("id IN ? AND status IN ?", groupIDs, []string{"completed", "cancelled"}).
		Delete(&collaboration.Record{}).Error; err != nil {
		logger.Warnf(ctx, "Delete collaborations of deleted sessions: %v", err)
	}
}

// collaborationRetention is how long a terminal record stays untouched before
// pruning considers it. Recent records still serve history and inheritance.
const collaborationRetention = time.Hour

// prune bounds durable collaboration storage. It removes terminal records of
// deleted conversations and terminal records that never delegated, and
// compacts the remaining old terminal records. Child conversations keep the
// complete transcripts.
func (s *AgentCollaboration) prune(ctx context.Context) error {
	terminal := []string{"completed", "cancelled"}
	cutoff := time.Now().Add(-collaborationRetention).UTC()
	// Deleted sessions include previously compacted groups. Bound each
	// DELETE so a large backlog cannot hold a write lock for the entire sweep.
	const batch = 100
	for {
		var ids []string
		err := s.db.WithContext(ctx).Model(&collaboration.Record{}).
			Where("status IN ? AND updated_at < ?", terminal, cutoff).
			Where("EXISTS (SELECT 1 FROM sessions WHERE sessions.id = agent_collaborations.session_id AND sessions.tenant_id = agent_collaborations.tenant_id AND sessions.deleted_at IS NOT NULL)").
			Order("updated_at, id").Limit(batch).Pluck("id", &ids).Error
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			break
		}
		if err = s.db.WithContext(ctx).Where("id IN ? AND status IN ? AND updated_at < ?", ids, terminal, cutoff).
			Delete(&collaboration.Record{}).Error; err != nil {
			return err
		}
		if len(ids) < batch {
			break
		}
	}
	// Compact each terminal version at most once. A failed record is retried
	// next sweep, without blocking the rows after it, including equal timestamps.
	var cursor collaboration.Record
	for {
		q := s.db.WithContext(ctx).Select("id", "tenant_id", "user_id", "session_id", "version", "updated_at").
			Where("status IN ? AND updated_at < ? AND compacted = ?", terminal, cutoff, false)
		if cursor.ID != "" {
			q = q.Where("(updated_at > ? OR (updated_at = ? AND id > ?))", cursor.UpdatedAt, cursor.UpdatedAt, cursor.ID)
		}
		var rows []collaboration.Record
		if err := q.Order("updated_at, id").Limit(batch).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.Runtime.PruneRecord(ctx, row); err != nil && ctx.Err() == nil {
				logger.Warnf(ctx, "Prune collaboration %s: %v", row.ID, err)
			}
		}
		if len(rows) < batch {
			return nil
		}
		cursor = rows[len(rows)-1]
	}
}

type delegatedConfig struct {
	ParentAgentID string                     `json:"parent_agent_id,omitempty"`
	ParentPin     SandboxPin                 `json:"parent_pin,omitempty"`
	SharedSandbox bool                       `json:"shared_sandbox,omitempty"`
	Agent         types.CustomAgent          `json:"agent"`
	Access        types.AssistantAccessLevel `json:"access"`
	// Durable execution identity follows children across scheduler instances
	// and approval resumes; it must not turn an automation into a human turn.
	ActingVia string        `json:"acting_via,omitempty"`
	Mode      types.RunMode `json:"mode,omitempty"`
	// AssistantParent records that the delegating run was the WeKnora
	// assistant, whose level stays under the workspace's assistant ceiling.
	AssistantParent bool                  `json:"assistant_parent,omitempty"`
	Inherited       *inheritedAgentConfig `json:"inherited,omitempty"`
	Limits          *delegatedLimits      `json:"limits,omitempty"`
}

func (d *delegatedConfig) delegatingParentAgentID() string {
	if d == nil {
		return ""
	}
	if d.ParentAgentID != "" {
		return d.ParentAgentID
	}
	if d.Limits != nil && d.Limits.ParentAgentID != "" {
		return d.Limits.ParentAgentID
	}
	if d.Inherited != nil {
		return d.Agent.ID
	}
	return ""
}

func (d *delegatedConfig) captureExecution(ctx context.Context) {
	if source, ok := childSourceFromContext(ctx); ok && source.Agent != nil && !types.IsIMSandboxTurn(ctx) {
		d.ParentAgentID = source.Agent.ID
		d.ParentPin = source.Pin
		if turn, ok := ctx.Value(webTurnKey{}).(webTurnIdentity); ok && turn.AgentID == d.ParentAgentID && d.ParentPin.IsZero() {
			d.ParentPin = turn.Pin
		}
		if d.ParentPin.IsZero() && source.SandboxConfigID != "" {
			d.ParentPin = SandboxPin{ConfigID: source.SandboxConfigID, TenantID: source.Agent.TenantID}
		}
	}
	d.SharedSandbox = !agentSandboxBlocked(ctx) && !delegationVeto(ctx, prohibitDelegatedSandbox)
	d.ActingVia = types.ActingViaFromContext(ctx)
	d.Mode = types.RunModeAttended
	if mode, ok := ctx.Value(types.RunModeContextKey).(types.RunMode); ok {
		d.Mode = mode.Normalize()
	}
	if d.ActingVia != "" {
		d.Mode = types.RunModeDeferred
	}
}

func (d *delegatedConfig) runMode() types.RunMode {
	if d.ActingVia != "" {
		return types.RunModeDeferred
	}
	if d.Mode == "" {
		return types.RunModeAttended // snapshots created before mode was stored
	}
	return d.Mode.Normalize()
}

// level is the child's access level: the delegating run's, capped by the
// child agent's own ceiling and, under an assistant parent, by the
// workspace's current assistant ceiling.
func (d *delegatedConfig) level(tenant *types.Tenant) types.AssistantAccessLevel {
	level := types.CapAccessLevel(d.Access, d.Agent.Config.AccessLevel)
	if d.AssistantParent || (d.Inherited != nil && d.Inherited.OperationsAgentID != "") {
		var assistant *types.AssistantConfig
		if tenant != nil {
			assistant = tenant.AssistantConfig
		}
		level = types.CapAccessLevel(level, assistant.EffectiveAccessLevel(d.Access))
	}
	return level
}

func (s *AgentCollaboration) resolve(ctx context.Context, id string, level types.AssistantAccessLevel) (string, error) {
	return s.resolveDelegated(ctx, id, level, false)
}

func (s *AgentCollaboration) resolveDelegated(
	ctx context.Context, id string, level types.AssistantAccessLevel, assistantParent bool,
) (string, error) {
	a, err := s.delegatedAgent(ctx, id)
	if err != nil {
		return "", err
	}
	saved := delegatedConfig{Agent: *a, Access: level, AssistantParent: assistantParent}
	saved.Agent.Config.Collaboration = nil
	saved.captureExecution(ctx)
	data, err := json.Marshal(saved)
	return string(data), err
}

func (s *AgentCollaboration) delegatedAgent(ctx context.Context, id string) (*types.CustomAgent, error) {
	a, err := s.agents.GetAgentByID(ctx, id)
	if err != nil {
		return nil, err
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	if !collaborationMemberAllowed(tenant, id, a) {
		return nil, errors.New("only same-workspace reasoning agents without management privileges may be delegated")
	}
	return a, nil
}

// A retrieval or chat application has no team delegation grant. Recheck
// before attaching even a restored binding or rebuilding a worker identity.
// Internal schedulers may have no auth middleware and use a pinned owner.
func applicationDelegationDenied(ctx context.Context) bool {
	if _, scoped := types.TenantAPIKeyScopeFromContext(ctx); scoped {
		return true
	}
	switch types.PrincipalAuthSourceFromContext(ctx) {
	case "", types.AuthSourceInternal, types.AuthSourceWeb, types.AuthSourceIM:
		p, ok := ctx.Value(types.PrincipalContextKey).(types.Principal)
		return ok && (!p.Valid() || (p.Type != types.PrincipalWebUser && p.Type != types.PrincipalIMUser))
	default:
		return true
	}
}

func (s *AgentCollaboration) attach(
	ctx context.Context,
	engine *agent.AgentEngine,
	registry *tools.ToolRegistry,
	cfg *types.AgentConfig,
	sessionID, messageID string,
) error {
	if applicationDelegationDenied(ctx) {
		if collaboration.FromContext(ctx) != nil || types.ChannelCollaborationFromContext(ctx) != nil ||
			(cfg != nil && cfg.Collaboration != nil && cfg.Collaboration.Mode == types.CollaborationModeRequired) {
			return collaboration.ErrScope
		}
		return nil
	}
	if handled, err := s.attachChannel(ctx, engine, registry, cfg, sessionID, messageID); handled || err != nil {
		return err
	}
	b := collaboration.FromContext(ctx)
	if b == nil {
		if cfg.Collaboration != nil && cfg.Collaboration.Mode == types.CollaborationModeOff {
			return nil
		}
		// PrincipalFromContext has a legacy user-ID fallback. A storage ID
		// alone is not a delegation credential.
		_, explicit := ctx.Value(types.PrincipalContextKey).(types.Principal)
		if _, ok := tools.OperationIdentityFromContext(ctx); !explicit || !ok || cfg.SharedAgentReadOnly || cfg.SkillInstallMode() {
			if cfg.Collaboration != nil && cfg.Collaboration.Mode == types.CollaborationModeRequired {
				return errors.New("required collaboration is not available for this execution")
			}
			return nil
		}
		caller := types.CallerFromContext(ctx)
		uid, _ := types.UserIDFromContext(ctx)
		if tenantID, ok := types.TenantIDFromContext(ctx); !ok || tenantID != caller.TenantID || uid != caller.UserID ||
			types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceIM {
			return collaboration.ErrScope
		}
		scope := collaboration.Scope{
			TenantID:  caller.TenantID,
			UserID:    caller.UserID,
			SessionID: sessionID,
			ID:        messageID,
		}
		var err error
		b, err = s.Runtime.AcquireParent(ctx, scope)
		if err != nil {
			return err
		}
	}
	if s.artifactFiles != nil {
		if source := s.artifactFiles(ctx, b, sessionID); source != nil {
			if existing, err := registry.GetTool(tools.ToolReadFile); err == nil {
				if reader, ok := existing.(*tools.ReadFileTool); ok {
					reader.WithArtifacts(source)
				}
			} else {
				registry.RegisterTool(tools.NewReadFileTool(nil).WithArtifacts(source))
			}
		}
	}
	if err := s.attachWebTeam(ctx, b, cfg, registry); err != nil {
		b.End(false)
		return err
	}
	s.replayStatus(ctx, b)
	if b.Child == nil {
		registry.SetMCPCallGuard(
			func(ctx context.Context, serviceID, toolName string, args json.RawMessage) (*types.ToolResult, error) {
				return s.guardDelegatedMCPCall(ctx, b, serviceID, toolName, args)
			},
		)
		engine.SetContextGuard(func(ctx context.Context) error {
			if err := b.Runtime.CheckParent(ctx, b.Scope, b.ParentOwner); err != nil {
				return err
			}
			_, err := s.workerContext(ctx, b.Scope)
			return err
		})
		registry.SetExecutionGuard(func(ctx context.Context, _ types.Tool) error {
			return b.Runtime.CheckParent(ctx, b.Scope, b.ParentOwner)
		})
	}
	if b.Child != nil {
		var pinned delegatedConfig
		if err := json.Unmarshal([]byte(b.Child.Member.ConfigJSON), &pinned); err != nil {
			return err
		}
		if err := pinChildModel(ctx, &pinned); err != nil {
			return err
		}
		workerCtx, err := s.workerContext(ctx, b.Scope)
		if err != nil {
			return err
		}
		tenant, _ := workerCtx.Value(types.TenantInfoContextKey).(*types.Tenant)
		cfg.AssistantAccess = pinned.level(tenant)
		if pinned.Inherited != nil {
			registry.RestrictTools(append(append([]string(nil), pinned.Inherited.ToolNames...), "send_message"))
		} else if pinned.Limits != nil {
			registry.RestrictTools(append(pinned.Limits.ToolNames, "send_message"))
		}
		allowed := registry.ListTools()
		shared := types.SharedSandboxSessionIDFromContext(ctx) != ""
		if parent := types.SharedSandboxSessionIDFromContext(ctx); parent != "" {
			if parent != b.Scope.SessionID || !canUseWebSandbox(ctx, s.sandboxPinner, parent) {
				return collaboration.ErrScope
			}
			// A stale child pin must never select another backend for the parent ID.
			if setup := agentSetupSandboxFromContext(ctx); setup != nil && !setup.pin.IsZero() && s.sandboxPinner != nil {
				pin, err := s.sandboxPinner.Read(ctx, parent)
				if err != nil || pin.ConfigID != setup.pin.ConfigID || pin.TenantOr(b.Scope.TenantID) != setup.pin.TenantOr(b.Scope.TenantID) {
					return collaboration.ErrScope
				}
			}

		}
		registry.RestrictTools(slices.DeleteFunc(allowed, func(name string) bool {
			return name == "deliver_artifact" || name == "deliver_text_file" || (shared && name == tools.ToolShellExecAsync)
		}))

		if pinned.Limits != nil && len(pinned.Limits.SkillRefs) > 0 {
			if _, err := registry.GetTool(tools.ToolReadFile); err != nil && engine.GetSkillsManager() != nil {
				registry.RegisterTool(tools.NewReadFileTool(nil).WithSkills(engine.GetSkillsManager(), false))
			}
		}
		for name, risk := range assistantWriteToolRisk {
			if _, err := registry.GetTool(name); err == nil {
				access := operations.Access{Level: cfg.AssistantAccess}
				if err := registry.RequireConfirmation(name, risk, access, s.gate); err != nil {
					return err
				}
			}
		}
		engine.SetContextGuard(func(call context.Context) error {
			if err := b.Runtime.CheckOwner(call, *b.Child); err != nil {
				return err
			}
			fresh, err := s.workerContext(call, b.Scope)
			if err != nil {
				return err
			}
			if !types.CallerFromContext(fresh).Role.HasPermission(types.CallerFromContext(ctx).Role) {
				return collaboration.ErrScope
			}
			if pinned.Limits != nil {
				return s.recheckMember(fresh, &pinned)
			}
			return nil
		})
		// Workers may use arbitrary sandbox tools. Give mutations the same
		// approval path as the parent's instead of refusing them.
		for _, name := range registry.ListTools() {
			if _, wrapped := assistantWriteToolRisk[name]; wrapped || inheritedToolOwnsPolicy(name) {
				continue
			}
			if err := registry.RequireConfirmation(name, operations.RiskWrite,
				operations.Access{Level: cfg.AssistantAccess}, s.gate); err != nil {
				return err
			}
		}
		registry.SetExecutionGuard(func(ctx context.Context, tool types.Tool) error {
			// A pause while checking access invalidates that check. GuardTool
			// reauthorizes on resume and persists the retry fence before execution.
			return b.Runtime.GuardTool(ctx, *b.Child, func(ctx context.Context) error {
				currentCtx, err := s.workerContext(ctx, b.Scope)
				if err != nil {
					return err
				}
				if !types.CallerFromContext(currentCtx).Role.HasPermission(types.CallerFromContext(ctx).Role) {
					return errors.New("delegating user's role was reduced; start a newly authorized turn")
				}
				if pinned.Limits != nil {
					if err := s.recheckMember(currentCtx, &pinned); err != nil {
						return err
					}
				}
				currentTenant, _ := currentCtx.Value(types.TenantInfoContextKey).(*types.Tenant)
				if tool.Name() != "send_message" && !tools.CanRunConcurrently(tool.Name()) &&
					pinned.level(currentTenant) != cfg.AssistantAccess {
					return errors.New("delegated access changed; start a newly authorized turn")
				}
				return nil
			})
		})
	}
	// Child bindings may be reconstructed by a different scheduler instance.
	// Both sides resolve their budget from the same fenced group.
	b.ModelBudget = b.WebModelBudget()
	engine.SetCollaboration(b)
	return nil
}

func (s *AgentCollaboration) workerContext(ctx context.Context, scope collaboration.Scope) (context.Context, error) {
	if applicationDelegationDenied(ctx) || types.HasIMKnowledgeScope(ctx) ||
		types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceIM {
		return nil, collaboration.ErrScope
	}
	if p, ok := ctx.Value(types.PrincipalContextKey).(types.Principal); ok && p.Type != types.PrincipalWebUser {
		return nil, collaboration.ErrScope
	}
	user, err := s.users.GetUserByID(ctx, scope.UserID)
	if err != nil {
		return nil, err
	}
	if user == nil || !user.IsActive {
		return nil, errors.New("delegating user is inactive")
	}
	membership, err := s.members.GetMembership(ctx, scope.UserID, scope.TenantID)
	if err != nil {
		return nil, err
	}
	if membership == nil || membership.Status != types.TenantMemberStatusActive {
		return nil, errors.New("workspace membership is no longer active")
	}
	tenant, err := s.tenants.GetTenantByID(ctx, scope.TenantID)
	if err != nil {
		return nil, err
	}
	if tenant == nil {
		return nil, errors.New("delegating workspace is unavailable")
	}
	ctx = types.WithTenantScope(ctx, scope.TenantID, tenant, "")
	ctx = context.WithValue(ctx, types.UserIDContextKey, scope.UserID)
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, membership.Role)
	ctx = types.WithCaller(ctx, types.Caller{TenantID: scope.TenantID, UserID: scope.UserID, Role: membership.Role})
	principal := types.Principal{Type: types.PrincipalWebUser, ID: scope.UserID}
	if previous, ok := types.PrincipalFromContext(ctx); ok && previous.ID == scope.UserID {
		principal.ActingVia = previous.ActingVia
	}
	ctx = types.WithPrincipal(ctx, principal)
	// Scheduler recovery starts with a background context. Only restore Web
	// provenance after the live user and membership checks above.
	return types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb), nil
}

func (s *AgentCollaboration) ownedWebSession(ctx context.Context, scope collaboration.Scope, id string) (*types.Session, error) {
	session, err := s.sessions.GetSession(ctx, id)
	if err != nil {
		return nil, err
	}
	// GetSession permits some read-only admin views. Never use one to run a
	// delegated task or to append to an unrelated channel's transcript.
	if session == nil || session.ID != id || session.TenantID != scope.TenantID ||
		session.UserID != scope.UserID || session.IMPlatform != "" ||
		!types.SessionAllowsWebSandbox(session) || !canUseWebSandbox(ctx, s.sandboxPinner, id) {
		return nil, collaboration.ErrScope
	}
	return session, nil
}

// Context-window calibration alone is not a reported token count.
func delegatedUsage(usage *types.TokenUsage) *collaboration.Usage {
	if usage == nil || (usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0) {
		return nil
	}
	return &collaboration.Usage{
		PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens, TotalTokens: usage.TotalTokens,
	}
}

func (s *AgentCollaboration) run(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
	if applicationDelegationDenied(ctx) {
		return collaboration.Result{}, collaboration.ErrScope
	}
	if result, handled, err := s.runChannel(ctx, w); handled || err != nil {
		return result, err
	}
	result := collaboration.Result{}
	ctx, err := s.workerContext(ctx, w.Scope)
	if err != nil {
		return result, err
	}
	if s.sessions == nil {
		return result, errors.New("session executor unavailable")
	}
	if _, err = s.ownedWebSession(ctx, w.Scope, w.Scope.SessionID); err != nil {
		return result, fmt.Errorf("parent conversation unavailable: %w", err)
	}
	var saved delegatedConfig
	if err = json.Unmarshal([]byte(w.Member.ConfigJSON), &saved); err != nil {
		return result, err
	}
	ctx = types.WithPrincipal(ctx, types.Principal{
		Type: types.PrincipalWebUser, ID: w.Scope.UserID, ActingVia: saved.ActingVia,
	})
	ctx = types.WithRunMode(ctx, saved.runMode())
	if saved.Limits != nil && saved.Limits.ModelID != "" {
		if err := s.authorizeMemberModel(ctx, saved.Limits.ModelID); err != nil {
			return result, err
		}
	}
	if err = s.checkDelegatingAgent(ctx, &saved); err != nil {
		return result, err
	}
	// Both modes pin configuration, but reauthorize the source before each turn.
	if saved.Inherited == nil {
		current, err := s.delegatedAgent(ctx, w.Member.AgentID)
		if err != nil {
			return result, err
		}
		if err = saved.reauthorizeTemplate(current); err != nil {
			return result, err
		}
	} else {
		current, getErr := s.agents.GetAgentByID(ctx, saved.Agent.ID)
		if getErr != nil {
			return result, getErr
		}
		if current == nil || !current.Config.EntryEnabled() || !current.Config.TeamLeadEnabled() || current.ID != saved.Agent.ID || current.TenantID != w.Scope.TenantID ||
			!current.IsAgentMode() {
			return result, errors.New("inherited agent is no longer available in this workspace")
		}
		saved.Access = types.CapAccessLevel(saved.Access, current.Config.AccessLevel)
	}
	tenant, _ := ctx.Value(types.TenantInfoContextKey).(*types.Tenant)
	saved.Access = saved.level(tenant)
	// Store the attenuated permission in this worker's private binding too.
	configJSON, err := json.Marshal(saved)
	if err != nil {
		return result, err
	}
	w.Member.ConfigJSON = string(configJSON)
	b := &collaboration.Binding{Runtime: s.Runtime, Scope: w.Scope, Child: &w}
	ctx = collaboration.WithBinding(ctx, b)
	if err = s.Runtime.CheckOwner(ctx, w); err != nil {
		return result, err
	}
	session := &types.Session{
		ID:        w.Member.SessionID,
		TenantID:  w.Scope.TenantID,
		UserID:    w.Scope.UserID,
		Kind:      types.SessionKindAgentDelegated,
		Title:     w.Member.Name,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err = s.db.WithContext(ctx).Session(&gorm.Session{
		SkipHooks: true,
	}).Clauses(clause.OnConflict{
		DoNothing: true,
	}).Create(session).Error; err != nil {
		return result, err
	}
	session, err = s.ownedWebSession(ctx, w.Scope, session.ID)
	if err != nil {
		return result, err
	}
	// ownedWebSession has checked owner, tenant, native provenance and
	// canUseWebSandbox for both conversations. Keep the transcript on the child.
	// Snapshots issued before shared workspaces must resume on their original target.
	ctx = types.WithSharedSandboxSessionID(ctx, "")
	if saved.SharedSandbox && !agentSandboxBlocked(ctx) && !delegationVeto(ctx, prohibitDelegatedSandbox) {
		ctx = types.WithSharedSandboxSessionID(ctx, w.Scope.SessionID)
	}
	var userMsg, answer *types.Message
	var resume *types.AgentResume
	if w.Run.PromptID != "" {
		if s.broker == nil {
			return result, errors.New("prompt broker unavailable")
		}
		prompt, getErr := s.broker.Store().Get(ctx, w.Run.PromptID)
		if getErr != nil {
			return result, getErr
		}
		if prompt == nil || prompt.Status != types.AgentPromptAnswered ||
			prompt.AssistantMessageID != w.Run.MessageID ||
			prompt.SessionID != session.ID ||
			prompt.TenantID != w.Scope.TenantID ||
			prompt.UserID != delegatedPromptUser(w.Scope.UserID) {
			return result, errors.New("child approval is no longer resumable")
		}
		stopLease := s.broker.KeepLease(ctx, prompt.ID, prompt.OwnerInstance)
		defer stopLease()
		snapshot, getErr := s.broker.Suspensions().Get(ctx, prompt.AssistantMessageID)
		if getErr != nil {
			return result, getErr
		}
		if snapshot == nil || snapshot.PromptID != prompt.ID {
			return result, errors.New("child approval snapshot missing")
		}
		resume = &types.AgentResume{Snapshot: []byte(snapshot.Snapshot), Prompt: prompt}
		answer, err = s.messages.GetMessage(ctx, session.ID, w.Run.MessageID)
		if err != nil {
			return result, err
		}
		userMsg = &types.Message{ID: w.Run.UserMessageID}
		answer.RunState = ""
	} else {
		userMsg,
			err = s.messages.CreateMessage(ctx,
			&types.Message{
				SessionID:   session.ID,
				RequestID:   w.Run.ID,
				Role:        "user",
				Content:     w.Run.Query,
				IsCompleted: true,
				CreatedAt:   time.Now(),
				Channel:     types.ChannelWeb,
			})
		if err != nil {
			return result, err
		}
		answer,
			err = s.messages.CreateMessage(ctx,
			&types.Message{
				SessionID: session.ID,
				RequestID: w.Run.ID,
				Role:      "assistant",
				CreatedAt: time.Now(),
				Channel:   types.ChannelWeb,
			})
		if err != nil {
			return result, err
		}
		if err = s.Runtime.SetRunMessages(ctx, w, userMsg.ID, answer.ID); err != nil {
			return result, err
		}
	}
	ctx = hitl.WithDelegation(ctx, hitl.Delegation{
		Register: func(ctx context.Context, p *types.AgentPrompt) error {
			if p.TenantID != w.Scope.TenantID || p.UserID != delegatedPromptUser(w.Scope.UserID) ||
				p.SessionID != session.ID ||
				p.AssistantMessageID != answer.ID {
				return collaboration.ErrScope
			}
			return s.Runtime.AwaitPrompt(ctx, w, collaborationPromptState(p))
		},
		Check: func(ctx context.Context) error { return s.Runtime.CheckOwner(ctx, w) },
	})
	result.MessageID = answer.ID
	result.ModelID = saved.modelID()
	ctx = event.WithCompletionEvidence(ctx)
	bus := event.NewEventBus()
	var finishStream func(context.Context) error
	if s.ChildEvents != nil && s.streams != nil {
		if err = s.streams.SetLiveRun(ctx, session.ID, answer.ID, answer.RequestID); err != nil {
			return result, err
		}
		defer func() {
			if err := s.streams.ClearLiveRun(context.WithoutCancel(ctx), session.ID, answer.ID); err != nil {
				logger.Warnf(ctx, "Failed to clear collaboration live stream: %v", err)
			}
		}()
		if resume != nil {
			if err = s.streams.ResetEvents(ctx, session.ID, answer.ID); err != nil {
				return result, err
			}
		}
		answer.Content = ""
		finishStream = s.ChildEvents(ctx, session, answer, bus)
		queryData := map[string]interface{}{
			"session_id": session.ID, "assistant_message_id": answer.ID, "user_message_id": userMsg.ID,
		}
		if resume != nil && resume.Prompt != nil {
			queryData["resume_pending_id"] = resume.Prompt.ID
			queryData["resume_tool_call_id"] = resume.Prompt.ToolCallID
		}
		if err = s.streams.AppendEvent(ctx, session.ID, answer.ID, interfaces.StreamEvent{
			ID: "query-" + answer.ID, Type: types.ResponseTypeAgentQuery, Done: true, Timestamp: time.Now(),
			Data: queryData,
		}); err != nil {
			return result, err
		}
	}
	var mu sync.Mutex
	var runErr error
	var suspended bool
	var completed bool
	var sourceProof *types.ResultSourceProof
	bus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentCompleteData)
		if !ok {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		event.BindCompletionEvidence(ctx, data)
		completed = true
		// The completion event describes the actual provider binding, including
		// any deep-task selection or provider fallback in an agent template.
		if data.ModelID != "" {
			result.ModelID = data.ModelID
		}
		if proof, ok := data.SourceProof.(*types.ResultSourceProof); ok {
			cloned := *proof
			cloned.Sources = append([]types.ResumeSource(nil), proof.Sources...)
			sourceProof = &cloned
		}
		// The normal stream handler owns message assembly when enabled, including
		// references and artifacts. Do not append the final answer twice.
		if finishStream == nil {
			answer.Content = data.FinalAnswer
			answer.AgentDurationMs = data.TotalDurationMs
			answer.ExecutionContext.ResultSourceProof = nil
			if proof, ok := data.SourceProof.(*types.ResultSourceProof); ok {
				answer.ExecutionContext.ResultSourceProof = collaboration.CloneResultSourceProof(proof)
			}
			if steps, ok := data.AgentSteps.([]types.AgentStep); ok {
				answer.AgentSteps = tools.SanitizeAgentStepsForStorage(steps)
			}
			if usage, ok := data.Usage.(*types.TokenUsage); ok {
				answer.Usage = usage
			}
			for _, ref := range data.KnowledgeRefs {
				if sr, ok := ref.(*types.SearchResult); ok {
					answer.KnowledgeReferences = append(answer.KnowledgeReferences, sr)
				}
			}
		}
		if suspension, ok := data.Suspended.(*types.PromptSuspension); ok && suspension != nil {
			suspended = true
			answer.RunState = types.MessageRunStateAwaitingInput
		}
		return nil
	})
	bus.On(event.EventError, func(_ context.Context, evt event.Event) error {
		if data, ok := evt.Data.(event.ErrorData); ok {
			mu.Lock()
			runErr = errors.New(data.Error)
			mu.Unlock()
		}
		return nil
	})
	s.forwardPrompts(ctx, b, bus)
	s.trackProgress(b, bus)
	// Recover inside the transcript boundary so panic follows the same durable
	// completion path as a returned error. The scheduler must never replay it.
	err = func() (runErr error) {
		defer func() {
			if p := recover(); p != nil {
				result.Uncertain = true
				runErr = fmt.Errorf("agent executor panicked: %v", p)
			}
		}()
		return s.sessions.AgentQA(
			ctx,
			&types.QARequest{
				Resume:             resume,
				Mode:               saved.runMode(),
				GrantSessionID:     w.Scope.SessionID,
				Suspendable:        true,
				Session:            session,
				Query:              w.Run.Query,
				AssistantMessageID: answer.ID,
				UserMessageID:      userMsg.ID,
				CustomAgent:        &saved.Agent,
				SummaryModelID:     saved.modelID(),
				WebSearchEnabled:   saved.Agent.Config.WebSearchEnabled,
				AssistantAccess:    saved.Access,
			},
			bus,
		)
	}()

	if err == nil && saved.Limits != nil {
		err = s.recheckMember(ctx, &saved)
		if err != nil {
			return collaboration.Result{}, err
		}
	}
	mu.Lock()
	if err == nil {
		err = runErr
	}
	if err == nil {
		err = ctx.Err()
	}
	missingCompletion := !completed
	mu.Unlock()
	// Startup failures can return before the engine emits its completion event.
	// Close the viewer's stream through the same handler, after persistence below.
	if finishStream != nil && missingCompletion {
		if err != nil {
			_ = bus.Emit(context.WithoutCancel(ctx), event.Event{
				Type: event.EventError,
				Data: event.ErrorData{Error: err.Error(), Stage: "child_agent"},
			})
		}
		_ = bus.Emit(context.WithoutCancel(ctx), event.Event{
			Type: event.EventAgentComplete,
			Data: event.AgentCompleteData{MessageID: answer.ID},
		})
	}
	mu.Lock()
	defer mu.Unlock()
	result.ConsumedSequence = b.Seen
	result.Suspended = suspended
	result.Usage = delegatedUsage(answer.Usage)
	answer.IsCompleted = !suspended
	answer.UpdatedAt = time.Now()
	if err != nil && strings.TrimSpace(answer.Content) == "" {
		answer.Content = summarizePartialChildOutcome(answer, err)
	}
	// Persist the complete transcript before the scheduler publishes completion.
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	stored, readErr := s.Runtime.Store.Read(persistCtx, w.Scope)
	if readErr != nil {
		return result, readErr
	}
	owned := false
	for _, m := range stored.Members {
		if m.ID == w.Member.ID {
			v := m.Runs[len(m.Runs)-1]
			owned = v.ID == w.Run.ID && v.Owner == w.Run.Owner
		}
	}
	if !owned {
		return result, collaboration.ErrConflict
	}
	if event.CheckCompletionEvidence(persistCtx) != nil {
		answer.WithholdDerivedOutput()
		err = event.ErrCompletionEvidence
		result.Suspended = false
	}
	if saveErr := s.messages.UpdateMessage(persistCtx, answer); saveErr != nil {
		return result, saveErr
	}
	if finishStream != nil {
		if streamErr := finishStream(persistCtx); streamErr != nil {
			if errors.Is(streamErr, event.ErrCompletionEvidence) {
				answer.WithholdDerivedOutput()
				_ = s.messages.UpdateMessage(persistCtx, answer)
			}
			return result, streamErr
		}
	}
	if event.CheckCompletionEvidence(persistCtx) != nil {
		answer.WithholdDerivedOutput()
		_ = s.messages.UpdateMessage(persistCtx, answer)
		return result, event.ErrCompletionEvidence
	}
	if resume != nil && !suspended {
		_ = s.broker.Suspensions().Delete(persistCtx, answer.ID, resume.Prompt.ID)
	}
	result.Answer = answer.Content
	result.SourceProof = sourceProof
	result.Artifacts = answer.Artifacts.Live()
	if n := len(answer.AgentSteps); n > 0 {
		result.Truncated = answer.AgentSteps[n-1].Truncated
	}
	var evidence strings.Builder
	for _, step := range answer.AgentSteps {
		for _, call := range step.ToolCalls {
			if evidence.Len() > 6000 {
				break
			}
			success := call.Result != nil && call.Result.Success
			fmt.Fprintf(&evidence, "tool %s: success=%t\n", call.Name, success)
		}
	}
	for i, ref := range answer.KnowledgeReferences {
		if i >= 10 {
			break
		}
		if ref != nil {
			fmt.Fprintf(
				&evidence,
				"reference: %s (document %s, chunk %d)\n",
				ref.KnowledgeTitle,
				ref.KnowledgeID,
				ref.ChunkIndex,
			)
		}
	}
	result.Evidence = evidence.String()
	return result, err
}

// summarizePartialChildOutcome ensures a failed or step-capped child run
// surfaces a structured summary of completed steps/references rather than an
// empty string, while preserving bare startup errors when no steps or
// references were recorded.
func summarizePartialChildOutcome(answer *types.Message, cause error) string {
	if cause != nil && (answer == nil || (len(answer.AgentSteps) == 0 && len(answer.KnowledgeReferences) == 0)) {
		return cause.Error()
	}
	var b strings.Builder
	if cause != nil {
		fmt.Fprintf(&b, "子任务未完成（%s）。", cause.Error())
	} else {
		b.WriteString("子任务未完成。")
	}
	if answer == nil {
		return b.String()
	}
	toolCalls := 0
	var lastThought string
	for _, step := range answer.AgentSteps {
		toolCalls += len(step.ToolCalls)
		if t := strings.TrimSpace(step.Thought); t != "" {
			lastThought = t
		}
	}
	if len(answer.AgentSteps) > 0 {
		fmt.Fprintf(&b, "\n已执行 %d 轮（%d 次工具调用）。", len(answer.AgentSteps), toolCalls)
	}
	if lastThought != "" {
		runes := []rune(lastThought)
		if len(runes) > 400 {
			lastThought = string(runes[:400]) + "..."
		}
		fmt.Fprintf(&b, "\n阶段性记录：%s", lastThought)
	}
	if len(answer.KnowledgeReferences) > 0 {
		var titles []string
		seen := make(map[string]bool)
		for _, ref := range answer.KnowledgeReferences {
			if ref == nil || ref.KnowledgeTitle == "" || seen[ref.KnowledgeTitle] {
				continue
			}
			seen[ref.KnowledgeTitle] = true
			titles = append(titles, ref.KnowledgeTitle)
			if len(titles) >= 5 {
				break
			}
		}
		if len(titles) > 0 {
			fmt.Fprintf(&b, "\n涉及资料：%s", strings.Join(titles, "、"))
		}
	}
	return b.String()
}

// StopOwned closes work for a broker-owned prompt. Do not assume a user stop.
func (s *AgentCollaboration) StopOwned(
	ctx context.Context,
	tenantID uint64,
	userID, sessionID, messageID string,
) error {
	return s.stopOwned(ctx, tenantID, userID, sessionID, messageID, s.Runtime.CancelMessage)
}

func (s *AgentCollaboration) stopOwned(ctx context.Context, tenantID uint64, userID, sessionID, messageID string,
	stop func(context.Context, collaboration.Scope, string) error,
) error {
	var rows []collaboration.Record
	if err := s.db.WithContext(ctx).Select("id").Where("tenant_id = ? AND user_id = ? AND session_id = ? AND status IN ?",
		tenantID,
		userID,
		sessionID,
		[]string{
			"active",
			"cancelling",
		}).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		scope := collaboration.Scope{TenantID: tenantID, UserID: userID, SessionID: sessionID, ID: row.ID}
		if err := stop(ctx, scope, messageID); err != nil {
			return err
		}
	}
	return nil
}

// Stop cancels the scoped collaboration for a session.
func (s *AgentCollaboration) Stop(ctx context.Context, sessionID, messageID string) error {
	caller := types.CallerFromContext(ctx)
	return s.stopOwned(ctx, caller.TenantID, caller.UserID, sessionID, messageID, s.Runtime.CancelUserMessage)
}
