package im

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/Tencent/WeKnora/internal/types"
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
	if o == nil || ctx == nil || ctx.Err() != nil {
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
		agentDigest: sha256.Sum256(raw),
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

func (b *octoExecutionBinding) liveChannel(ctx context.Context) (*IMChannel, error) {
	if b == nil || b.service == nil || b.service.db == nil {
		return nil, ErrScopeDenied
	}
	origin := b.actorOrigin()
	if err := origin.verifyContext(ctx); err != nil {
		return nil, err
	}
	var fresh IMChannel
	if err := b.service.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ? AND platform = ? AND enabled = ? AND agent_id = ? AND mode = ? "+
			"AND session_mode = ?", origin.channelID, origin.tenantID, "octo", true, origin.agentID, "websocket", "user").
		First(&fresh).Error; err != nil {
		return nil, ErrScopeDenied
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
		})
		current, err = authorizeExecution(checkCtx, b.adapter, fresh, &b.msg)
		return err
	})
	// An admitted operation stays pinned to its exact authorization snapshot.
	// Open-library changes are picked up by the next turn or a recovery
	// binding rebuilt from current scope; they never widen an in-flight call.
	if err != nil || current == nil || scopeFingerprint(current) != b.scopeDigest {
		return nil, ErrScopeDenied
	}
	db := b.service.db.WithContext(ctx)
	var mapping ChannelSession
	if err := db.Where("id = ? AND im_channel_id = ? AND tenant_id = ? AND platform = ? AND user_id = ? AND chat_id = ? "+
		"AND agent_id = ? AND session_id = ? AND status = ?",
		b.mappingID, b.channelID, b.tenantID, "octo", b.msg.UserID, b.msg.ChatID, b.agentID, b.sessionID, "active").
		First(&mapping).Error; err != nil || !sessionScopeMatches(&mapping, current) {
		return nil, ErrScopeDenied
	}
	var session types.Session
	if err := db.Where("id = ? AND tenant_id = ?", b.sessionID, b.tenantID).First(&session).Error; err != nil {
		return nil, ErrScopeDenied
	}
	agent, err := b.service.agentService.GetAgentByID(ctx, b.agentID)
	if err != nil || agent == nil || !agent.Config.EntryEnabled() || agent.ID != b.agentID || agent.TenantID != b.tenantID {
		return nil, ErrScopeDenied
	}
	data, err := json.Marshal(agent.Config)
	if err != nil || sha256.Sum256(data) != b.agentDigest || ctx.Err() != nil {
		return nil, ErrScopeDenied
	}
	return fresh, nil
}
