package im

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// octoExecutionBinding freezes a single admitted turn. A binding identifies
// the original caller; it does not by itself authorize a later operation.
type octoExecutionBinding struct {
	service                                  *Service
	adapter                                  Adapter
	principal                                types.Principal
	msg                                      IncomingMessage
	tenantID                                 uint64
	channelID, agentID, mappingID, sessionID string
	accountID, scopeID, scopeDigest          string
	originalKBs                              []string
	stableIdentity, legacyScopeDigest        string
	agentDigest                              [sha256.Size]byte
	admittedScope                            *ExecutionScope
	admittedAgentCfg                         *types.CustomAgentConfig
	octoBot                                  string
	octoLeaseOwner                           string
	octoLeaseToken                           int64
}

// octoActorOrigin is the native identity used by live revalidation. Keep the
// binding's keyed literals compatible with task recovery and workspace callers.
type octoActorOrigin struct {
	principal                                   types.Principal
	tenantID                                    uint64
	channelID, agentID, mappingID, sessionID    string
	accountID, scopeID, stableIdentity, octoBot string
}

func (b *octoExecutionBinding) actorOrigin() octoActorOrigin {
	return octoActorOrigin{
		principal: b.principal, tenantID: b.tenantID, channelID: b.channelID, agentID: b.agentID,
		mappingID: b.mappingID, sessionID: b.sessionID, accountID: b.accountID, scopeID: b.scopeID,
		stableIdentity: b.stableIdentity, octoBot: b.octoBot,
	}
}

func (o *octoActorOrigin) verifyContext(ctx context.Context) error {
	if o == nil || ctx == nil {
		return ErrScopeDenied
	}
	if p, ok := types.PrincipalFromContext(ctx); !ok || p != o.principal {
		return ErrScopeDenied
	}
	if tid, ok := types.TenantIDFromContext(ctx); !ok || tid != o.tenantID {
		return ErrScopeDenied
	}
	if sid, ok := types.SessionIDFromContext(ctx); !ok || sid != o.sessionID {
		return ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
		return scopeLookupError(ctx, err)
	}
	return nil
}

// Transport callbacks may reuse their input after HandleMessage returns.
// Queued work and the later reauthorization checks each need a private copy.
func cloneOctoIncoming(msg *IncomingMessage) IncomingMessage {
	out := *msg
	out.Extra = maps.Clone(msg.Extra)
	out.octoIdentity = slices.Clone(msg.octoIdentity)
	if msg.Quote != nil {
		quote := *msg.Quote
		out.Quote = &quote
	}
	return out
}

func (s *Service) bindOctoExecution(ctx context.Context, adapter Adapter, channel *IMChannel,
	msg *IncomingMessage, mapping *ChannelSession, session *types.Session, agent *types.CustomAgent,
	scope *ExecutionScope,
) *octoExecutionBinding {
	if s == nil || s.db == nil || s.agentService == nil || channel == nil || msg == nil ||
		mapping == nil || session == nil || agent == nil || scope == nil ||
		!agent.Config.EntryEnabled() || !channel.isOcto() || msg.Platform != platformOcto || agent.ID == "" || agent.ID != channel.AgentID ||
		agent.TenantID == 0 || agent.TenantID != channel.TenantID ||
		mapping.SessionID != session.ID || session.TenantID != channel.TenantID {
		return nil
	}
	if msg.hasOctoIdentity() &&
		(!octoOwnerGenerationMatches(msg.octoIdentityGeneration, channel.OwnerIdentityGeneration) ||
			!equalChannelRuntimeCredentials("octo", msg.octoIdentity, channel.Credentials)) {
		return nil
	}
	raw, err := json.Marshal(agent.Config)
	if err != nil {
		return nil
	}
	// Reuse the legacy digest input to detach slices, pointers and nested
	// selections from the saved agent. Never compare against mutable inputs.
	var admittedAgentCfg types.CustomAgentConfig
	if json.Unmarshal(raw, &admittedAgentCfg) != nil {
		return nil
	}
	admittedScope, err := scope.ValidateAndClone()
	if err != nil {
		return nil
	}
	owner, err := validOctoOwnerIdentity(msg.octoIdentity)
	if err != nil {
		return nil
	}
	identityMsg := msg
	if identityMsg.executionScope == nil {
		msgCopy := *identityMsg
		msgCopy.executionScope = scope
		identityMsg = &msgCopy
	}
	stableIdentity, err := octoStableMappingIdentity(identityMsg, channel.TenantID, agent.ID, channel.ID, owner)
	if err != nil {
		return nil
	}
	if recorded := octoMetadataStableIdentity(mapping.Metadata); recorded != "" && recorded != stableIdentity {
		return nil
	}
	b := &octoExecutionBinding{
		service: s, adapter: adapter, msg: cloneOctoIncoming(msg), tenantID: channel.TenantID, channelID: channel.ID,
		agentID: agent.ID, sessionID: session.ID, mappingID: mapping.ID, accountID: scope.AccountID,
		originalKBs: slices.Clone(scope.OriginalKnowledgeBaseIDs),
		scopeID:     scope.ScopeID, scopeDigest: scopeFingerprint(scope), stableIdentity: stableIdentity,
		agentDigest:   sha256.Sum256(raw),
		admittedScope: admittedScope, admittedAgentCfg: &admittedAgentCfg,
		principal: types.Principal{
			Type: types.PrincipalIMUser,
			ID:   fmt.Sprintf("%d:%s:%s:%s", channel.TenantID, channel.ID, msg.Platform, msg.UserID),
		},
	}
	b.legacyScopeDigest = octoMetadataCheckpointScope(mapping.Metadata)
	if !validDigest(b.legacyScopeDigest) {
		b.legacyScopeDigest = octoMetadataExecutionScope(mapping.Metadata)
	}
	if !validDigest(b.legacyScopeDigest) {
		b.legacyScopeDigest = b.scopeDigest
	}
	p, ok := types.PrincipalFromContext(ctx)
	if !ok || p != b.principal {
		return nil
	}
	b.octoBot = b.octoBotID()
	return b
}

// scopeLookupError distinguishes real authorization revocations from transient
// upstream/network/timeout errors so transient failures are never disguised as
// ErrScopeDenied ("相关资料或会话权限已变更").
func scopeLookupError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, ErrOctoMembershipUnavailable) {
		logger.Warnf(ctx, "[IM] scope check unavailable sub_reason=remote_membership_unavailable: %v", err)
		return err
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, ErrScopeDenied) {
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) {
			logger.Warnf(ctx, "[IM] scope lookup transient failure sub_reason=remote_membership_unavailable: %v", err)
			return err
		}
	}
	logger.Warnf(ctx, "[IM] scope denied sub_reason=real_scope_revoked: %v", err)
	return ErrScopeDenied
}

func (b *octoExecutionBinding) liveChannel(ctx context.Context) (*IMChannel, error) {
	if b == nil || b.service == nil || b.service.db == nil {
		return nil, ErrScopeDenied
	}
	origin := b.actorOrigin()
	if err := origin.verifyContext(ctx); err != nil {
		return nil, err
	}
	// A channel can remain enabled when its tenant is disabled. Never
	// substitute the tenant snapshot attached to the incoming request.
	if tenants := b.service.tenantService; tenants != nil {
		tenant, err := tenants.GetTenantByID(ctx, origin.tenantID)
		if err != nil {
			return nil, scopeLookupError(ctx, err)
		}
		if tenant == nil || tenant.ID != origin.tenantID ||
			(tenant.Status != "" && !strings.EqualFold(tenant.Status, "active")) {
			return nil, ErrScopeDenied
		}
	} else if b.admittedScope != nil {
		return nil, ErrScopeDenied
	}
	var fresh IMChannel
	if err := b.service.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ? AND platform = ? AND enabled = ? AND agent_id = ? AND mode = ? "+
			"AND session_mode = ?", origin.channelID, origin.tenantID, "octo", true, origin.agentID, "websocket", "user").
		First(&fresh).Error; err != nil {
		return nil, scopeLookupError(ctx, err)
	}
	if b.msg.hasOctoIdentity() && (!octoOwnerGenerationMatches(b.msg.octoIdentityGeneration, fresh.OwnerIdentityGeneration) ||
		!equalChannelRuntimeCredentials("octo", b.msg.octoIdentity, fresh.Credentials)) {
		return nil, ErrScopeDenied
	}
	return &fresh, nil
}

// The binding copies the incoming message at admission. Re-derive its native
// identity before using durable ownership so a mutated thread or routing field
// cannot inherit the original owner's files or receipts.
func (b *octoExecutionBinding) identityBindingMatches() bool {
	if b == nil || b.msg.Platform != platformOcto || !validDigest(b.stableIdentity) {
		return false
	}
	owner, err := validOctoOwnerIdentity(b.msg.octoIdentity)
	if err != nil {
		return false
	}
	msg := b.msg
	msg.executionScope = &ExecutionScope{AccountID: b.accountID, ScopeID: b.scopeID}
	current, err := octoStableMappingIdentity(&msg, b.tenantID, b.agentID, b.channelID, owner)
	return err == nil && current == b.stableIdentity
}

func (b *octoExecutionBinding) checkOpenOriginal(ctx context.Context, kbID, docID, resID string) (string, error) {
	revision, ok := types.IMOriginalsFromContext(ctx)
	if !ok || revision == "" || !slices.Contains(b.originalKBs, kbID) || !types.IMOriginalScopeAllows(ctx, kbID) {
		return "", ErrScopeDenied
	}
	if _, err := b.recheck(ctx); err != nil {
		return "", err
	}
	return b.service.integrationPort().CheckOpenOriginal(ctx, b.tenantID, revision, kbID, docID, resID)
}

// IsLiveOctoRecheck recognizes only the exact row just selected by recheck.
// Callers cannot supply an admission snapshot as a substitute for a fresh row.
func IsLiveOctoRecheck(ctx context.Context, channel *IMChannel) bool {
	st := imTurnStateFromContext(ctx)
	return channel != nil && st != nil && st.liveOctoChannel == channel && ctx.Err() == nil
}

// AdmittedOctoScope returns the immutable turn-admission scope carried during
// a mid-turn local recheck so adapter policies can verify local DB grants
// without repeating remote membership HTTP calls.
func AdmittedOctoScope(ctx context.Context) *ExecutionScope {
	st := imTurnStateFromContext(ctx)
	if st == nil {
		return nil
	}
	return st.admittedOctoScope
}

// agentSecurityCovers compares the grants used at admission, excluding model,
// prompt and generation settings. Both tool sets use the original channel gates.
func agentSecurityCovers(admitted, current *types.CustomAgentConfig, scope *ExecutionScope) bool {
	if admitted == nil || current == nil || !current.EntryEnabled() || current.AgentMode != admitted.AgentMode ||
		(admitted.TeamLeadEnabled() && !current.TeamLeadEnabled()) {
		return false
	}
	if !collaborationPolicyCovers(admitted.Collaboration, current.Collaboration, admitted.TeamLeadEnabled()) {
		return false
	}
	// An unset agent ceiling defaults to auto_write, as in the run policy.
	level := types.CapAccessLevel("", admitted.AccessLevel)
	if types.CapAccessLevel(level, current.AccessLevel) != level ||
		(current.AccessLevel != "" && !current.AccessLevel.Valid()) {
		return false
	}
	if scope != nil && (scope.HasSandboxCapability() || scope.AllowFileDelivery) {
		if target := strings.TrimSpace(admitted.SandboxConfigID); target != "" && strings.TrimSpace(current.SandboxConfigID) != target {
			return false
		}
		if !managedSelectionCovers(admitted.IMManagedSandbox, current.IMManagedSandbox) ||
			!managedSelectionCovers(admitted.ManagedSandbox, current.ManagedSandbox) {
			return false
		}
	}
	if scope != nil && scope.AllowSandboxSkills {
		switch admitted.SkillsSelectionMode {
		case "all":
			if current.SkillsSelectionMode != "all" {
				return false
			}
		case "selected":
			if current.SkillsSelectionMode != "all" && (current.SkillsSelectionMode != "selected" ||
				!idSliceSubset(admitted.SelectedSkills, current.SelectedSkills)) {
				return false
			}
		}
	}
	if scope != nil && scope.AllowPublicWeb && admitted.WebSearchEnabled && !current.WebSearchEnabled {
		return false
	}
	return idSliceSubset(scopedReadTools(admitted, scope), scopedReadTools(current, scope))
}

func managedSelectionCovers(admitted, current *types.ManagedSandboxSelection) bool {
	if admitted == nil {
		// Switching to managed selection may exclude the fixed target.
		return current == nil
	}
	return current.Valid() && current.Profile == admitted.Profile &&
		idSliceSubset(admitted.CandidateIDs, current.CandidateIDs)
}

func collaborationPolicyCovers(admitted, current *types.CollaborationConfig, teamLead bool) bool {
	if admitted == nil {
		// Explicitly disabling collaboration on an active team lead narrows access.
		return current == nil || !teamLead || current.Mode != types.CollaborationModeOff
	}
	if current == nil {
		return admitted.Mode == "" || admitted.Mode == types.CollaborationModeOff
	}
	if admitted.Mode != "" && admitted.Mode != types.CollaborationModeOff {
		if current.Mode == types.CollaborationModeOff {
			return false
		}
		if admitted.Mode == types.CollaborationModeRequired && current.Mode != types.CollaborationModeRequired {
			return false
		}
	}
	if !intCeilingCovers(admitted.MaxConcurrency, current.MaxConcurrency) ||
		!intCeilingCovers(admitted.TimeoutSeconds, current.TimeoutSeconds) ||
		!intCeilingCovers(admitted.ExternalMaxBatch, current.ExternalMaxBatch) ||
		!intCeilingCovers(admitted.ExternalMaxTurnCalls, current.ExternalMaxTurnCalls) ||
		!intCeilingCovers(admitted.ModelCallLimit, current.ModelCallLimit) ||
		!int64CeilingCovers(admitted.TokenLimit, current.TokenLimit) {
		return false
	}
	if len(admitted.Members) > 0 {
		currentMembers := make(map[string]int, len(current.Members))
		for _, m := range current.Members {
			raw, err := json.Marshal(m)
			if err != nil {
				return false
			}
			currentMembers[string(raw)]++
		}
		for _, m := range admitted.Members {
			raw, err := json.Marshal(m)
			if err != nil || currentMembers[string(raw)] == 0 {
				return false
			}
			currentMembers[string(raw)]--
		}
	}
	return true
}

func intCeilingCovers(admitted, current int) bool {
	if admitted <= 0 {
		return current <= 0
	}
	return current <= 0 || current >= admitted
}

func int64CeilingCovers(admitted, current int64) bool {
	if admitted <= 0 {
		return current <= 0
	}
	return current <= 0 || current >= admitted
}

// recheck reads the durable channel, current native membership, the exact
// channel mapping, the session and saved Agent at the operation boundary.
// No previous success is reused as an authorization decision.
func (b *octoExecutionBinding) recheck(ctx context.Context) (*IMChannel, error) {
	if !b.identityBindingMatches() {
		return nil, ErrScopeDenied
	}
	var fresh *IMChannel
	var current *ExecutionScope
	err := retryOctoMembership(ctx, func(attempt context.Context) error {
		var err error
		fresh, err = b.liveChannel(attempt)
		if err != nil {
			return err
		}
		checkCtx := withIMTurnState(attempt, func(s *imTurnState) {
			s.liveOctoChannel = fresh
			s.admittedOctoScope = b.admittedScope
		})
		current, err = authorizeExecution(checkCtx, b.adapter, fresh, &b.msg)
		return err
	})
	if err != nil {
		return nil, scopeLookupError(ctx, err)
	}
	if !current.coversAdmission(b.admittedScope, b.scopeDigest) {
		logger.Warnf(ctx, "[IM] scope coverage narrowed sub_reason=real_scope_revoked channel=%s scope=%s", b.channelID, b.scopeID)
		return nil, ErrScopeDenied
	}
	db := b.service.db.WithContext(ctx)
	var mapping ChannelSession
	if err := db.Where("id = ? AND im_channel_id = ? AND tenant_id = ? AND platform = ? AND user_id = ? AND chat_id = ? "+
		"AND agent_id = ? AND session_id = ? AND status = ?",
		b.mappingID, b.channelID, b.tenantID, "octo", b.msg.UserID, b.msg.ChatID, b.agentID, b.sessionID, "active").
		First(&mapping).Error; err != nil {
		return nil, scopeLookupError(ctx, err)
	}
	// The same active mapping may still carry the admission stamp or have
	// been refreshed by a later intake. Neither stamp grants extra rights.
	if (b.scopeDigest == "" || octoMetadataExecutionScope(mapping.Metadata) != b.scopeDigest) &&
		!sessionScopeMatches(&mapping, current) {
		return nil, ErrScopeDenied
	}
	var session types.Session
	if err := db.Where("id = ? AND tenant_id = ?", b.sessionID, b.tenantID).First(&session).Error; err != nil {
		return nil, scopeLookupError(ctx, err)
	}
	agent, err := b.service.agentService.GetAgentByID(ctx, b.agentID)
	if err != nil {
		return nil, scopeLookupError(ctx, err)
	}
	if agent == nil || !agent.Config.EntryEnabled() || agent.ID != b.agentID || agent.TenantID != b.tenantID {
		return nil, ErrScopeDenied
	}
	if b.admittedAgentCfg != nil {
		if !agentSecurityCovers(b.admittedAgentCfg, &agent.Config, b.admittedScope) {
			return nil, ErrScopeDenied
		}
	} else {
		data, err := json.Marshal(agent.Config)
		if err != nil || sha256.Sum256(data) != b.agentDigest {
			return nil, ErrScopeDenied
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, scopeLookupError(ctx, err)
	}
	return fresh, nil
}
