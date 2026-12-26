package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type channelCheckpoint struct {
	origin        string
	legacyOrigins []string
	pin           func(context.Context, string) error
	saved         []byte
	recovered     *collaboration.Binding
	scope         *collaboration.Scope
}

// WithChannelCheckpoint opts in an authenticated receiver only. The callback
// pins a locator in the original inbox, not a reusable credential.
func WithChannelCheckpoint(ctx context.Context, origin string, pin func(context.Context, string) error) context.Context {
	if origin == "" || pin == nil {
		return ctx
	}
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.channelCheckpoint = &channelCheckpoint{origin: origin, pin: pin}
	})
}

// WithLegacyChannelCheckpointOrigins adds read-only lookup hints for a
// checkpoint created before ownership stopped depending on authorization.
// Each candidate still has to pass ResumeLocalParent's exact origin, lease,
// fresh reauthorization and snapshot checks before it can be adopted.
func WithLegacyChannelCheckpointOrigins(ctx context.Context, origins ...string) context.Context {
	current := channelCheckpointFrom(ctx)
	if current == nil {
		return ctx
	}
	next := *current
	next.legacyOrigins = slices.Clone(current.legacyOrigins)
	seen := map[string]bool{current.origin: true}
	for _, origin := range origins {
		if origin == "" || seen[origin] {
			continue
		}
		seen[origin] = true
		next.legacyOrigins = append(next.legacyOrigins, origin)
	}
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.channelCheckpoint = &next
	})
}

func channelCheckpointFrom(ctx context.Context) *channelCheckpoint {
	if s := serviceTurnStateFromContext(ctx); s != nil {
		return s.channelCheckpoint
	}
	return nil
}

func channelCollaborationScopeForActivation(
	ctx context.Context, c *types.ChannelCollaboration, sessionID, messageID string,
) (collaboration.Scope, error) {
	canonical, err := channelCollaborationScope(ctx, c, sessionID, messageID)
	if err != nil {
		return collaboration.Scope{}, err
	}
	if cp := channelCheckpointFrom(ctx); cp != nil && cp.scope != nil {
		matched := *cp.scope
		if matched.TenantID != canonical.TenantID || matched.SessionID != canonical.SessionID ||
			matched.ID != canonical.ID {
			return collaboration.Scope{}, collaboration.ErrScope
		}
		return matched, nil
	}
	return canonical, nil
}

// ChannelWaitResume reads only the wait of this exact IM user and transcript.
// The checkpoint is untrusted until attachChannel recomputes the origin and
// takes both the scheduler lease and freshly minted worker grants.
func ChannelWaitResume(ctx context.Context, db *gorm.DB, req *types.QARequest) (context.Context, error) {
	checkpoint := channelCheckpointFrom(ctx)
	capability := types.ChannelCollaborationFromContext(ctx)
	if db == nil || checkpoint == nil || req == nil || req.Session == nil || req.CustomAgent == nil || req.Resume != nil || capability == nil || capability.Reauthorize == nil || capability.Reauthorize(ctx) != nil {
		return ctx, collaboration.ErrScope
	}
	scope, err := channelCollaborationScope(ctx, capability, req.Session.ID, req.AssistantMessageID)
	if err != nil {
		return ctx, err
	}
	store := collaboration.NewStore(db)
	g, err := store.Read(ctx, scope)
	if err != nil {
		legacyScope, hasLegacy, legacyErr := channelCollaborationLegacyScope(
			ctx, capability, req.Session.ID, req.AssistantMessageID,
		)
		if !hasLegacy || legacyErr != nil {
			return ctx, err
		}
		var canonicalCount int64
		if countErr := db.WithContext(ctx).Model(&collaboration.Record{}).
			Where("id = ? AND tenant_id = ? AND user_id = ? AND session_id = ?",
				scope.ID, scope.TenantID, scope.UserID, scope.SessionID).
			Count(&canonicalCount).Error; countErr != nil || canonicalCount != 0 {
			return ctx, err
		}
		scope = legacyScope
		g, err = store.Read(ctx, scope)
		if err != nil {
			return ctx, err
		}
	}
	now := time.Now()
	if g.Scope != scope || g.ParentMessageID != scope.ID || g.OriginDigest == "" || g.LocalOwner == "" || g.Status != "active" ||
		g.ParentWait == nil || !now.Before(g.ParentWait.Until) || g.DeadlineReached(now) || g.ParentLease.After(now) {
		return ctx, collaboration.ErrConflict
	}
	snap, err := agent.DecodeRunSnapshot(g.ParentWait.Snapshot)
	if err != nil || !snap.CollaborationWait || len(snap.ImageURLs) > 0 || len(snap.MCPToolRefs) > 0 {
		return ctx, collaboration.ErrScope
	}
	if !snap.BetweenRounds && !snap.PendingRound.EndsWithMemberWait() {
		return ctx, collaboration.ErrScope
	}
	validationSnap := *snap
	legacyReplay := snap.CollaborationCursor == nil && g.ParentWait.After > 0
	var legacyEvents []collaboration.Event
	if legacyReplay {
		legacyEvents = g.DeliveredEventsThrough(g.ParentWait.After)
		validationSnap.CollaborationDeliveries = []agent.CollaborationDelivery{{
			BeforeStep: len(snap.CompletedSteps), Events: legacyEvents,
		}}
	}
	var saved types.ResumableAgentRequest
	if json.Unmarshal(snap.Request, &saved) != nil || saved.AgentID != req.CustomAgent.ID || saved.AgentTenantID != scope.TenantID || saved.ActingVia != "" || saved.SharedAgentReadOnly ||
		saved.UserMessageID == "" || saved.UserMessageID != req.UserMessageID || saved.Query != req.Query ||
		!channelResumeSourcesAllowed(ctx, req, saved, &validationSnap) ||
		!channelResumeManifestAllowed(ctx, capability, req, &validationSnap) {
		return ctx, collaboration.ErrScope
	}
	ref := *checkpoint
	ref.saved = g.ParentWait.Snapshot
	ref.scope = &scope
	req.Resume = &types.AgentResume{Snapshot: slices.Clone(ref.saved)}
	resumed := withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.channelCheckpoint = &ref
	})
	if legacyReplay {
		resumed = agent.WithValidatedLegacyCollaborationReplay(resumed, g.ParentWait.After, legacyEvents)
	}
	return resumed, nil
}

// A saved request must still be authorized by the live channel and by every
// source object it could replay. Open-library membership is dynamic: adding or
// removing unrelated KBs must not invalidate a wait, while a revoked KB,
// changed explicit document/tag scope, or a restricted-scope change must.
func channelResumeSourcesAllowed(
	ctx context.Context, req *types.QARequest, saved types.ResumableAgentRequest, snap *agent.RunSnapshot,
) bool {
	if !sameChannelStringSet(saved.KnowledgeIDs, req.KnowledgeIDs) ||
		!sameChannelTagScopes(saved.TagScopes, req.TagScopes) {
		return false
	}
	sources, err := snap.ResumeSources()
	if err != nil {
		return false
	}
	explicitDocuments := make(map[string]bool, len(req.KnowledgeIDs))
	for _, id := range req.KnowledgeIDs {
		if id != "" {
			explicitDocuments[id] = true
		}
	}
	explicitScope := len(req.KnowledgeIDs) > 0
	sourceAllowed := func(source types.ResumeSource) bool {
		return (!explicitScope || explicitDocuments[source.KnowledgeID]) &&
			types.IMKnowledgeScopeAllows(ctx, source.KnowledgeBaseID)
	}
	current := make(map[string]bool, len(req.KnowledgeBaseIDs))
	for _, id := range req.KnowledgeBaseIDs {
		if id != "" {
			current[id] = true
		}
	}
	if revision, open := types.IMOriginalsFromContext(ctx); !open || revision == "" {
		// A fixed/restricted selection is itself the authorized source scope.
		// Any membership change is a real scope change and fails closed.
		if !sameChannelStringSet(saved.KnowledgeBaseIDs, req.KnowledgeBaseIDs) {
			return false
		}
		for _, source := range sources {
			if !current[source.KnowledgeBaseID] || !sourceAllowed(source) {
				return false
			}
		}
		return true
	}
	savedSet := make(map[string]bool, len(saved.KnowledgeBaseIDs))
	for _, id := range saved.KnowledgeBaseIDs {
		if id != "" {
			savedSet[id] = true
		}
	}
	if len(savedSet) == 0 || len(current) == 0 {
		return len(savedSet) == 0 && len(current) == 0 && len(sources) == 0 &&
			len(snap.KnowledgeRefs) == 0 && len(req.TagScopes) == 0
	}
	overlap := false
	for id := range savedSet {
		if current[id] {
			overlap = true
			break
		}
	}
	if !overlap {
		return false
	}
	for _, source := range sources {
		if !savedSet[source.KnowledgeBaseID] || !current[source.KnowledgeBaseID] ||
			!sourceAllowed(source) {
			return false
		}
	}
	for _, ref := range snap.KnowledgeRefs {
		if ref == nil || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" ||
			!savedSet[ref.KnowledgeBaseID] || !current[ref.KnowledgeBaseID] ||
			!types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) {
			return false
		}
	}
	for _, tag := range req.TagScopes {
		if tag.KnowledgeBaseID == "" || !savedSet[tag.KnowledgeBaseID] || !current[tag.KnowledgeBaseID] ||
			!types.IMKnowledgeScopeAllows(ctx, tag.KnowledgeBaseID) {
			return false
		}
	}
	return true
}

// channelResumeManifestAllowed requires a live validator for every snapshot
// that can replay knowledge-bearing history. A missing callback or any
// unverifiable step must never be treated as an empty source set.
func channelResumeManifestAllowed(
	ctx context.Context, capability *types.ChannelCollaboration, req *types.QARequest, snap *agent.RunSnapshot,
) bool {
	sources, err := snap.ResumeSources()
	if err != nil {
		return false
	}
	if len(sources) == 0 && !agent.HasKnowledgeSourceHistory(snap.DisplaySteps()) && len(snap.KnowledgeRefs) == 0 {
		return true
	}
	if capability == nil || capability.ValidateResumeSources == nil {
		return false
	}
	return capability.ValidateResumeSources(ctx, req, sources) == nil
}

func sameChannelStringSet(left, right []string) bool {
	return slices.Equal(sortedChannelStrings(left), sortedChannelStrings(right))
}

func sortedChannelStrings(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

func sameChannelTagScopes(left, right []types.TagScope) bool {
	return sameChannelStringSet(channelTagScopeKeys(left), channelTagScopeKeys(right))
}

func channelTagScopeKeys(scopes []types.TagScope) []string {
	keys := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		tags := sortedChannelStrings(scope.TagIDs)
		keys = append(keys, scope.KnowledgeBaseID+"\x00"+strings.Join(tags, "\x00"))
	}
	slices.Sort(keys)
	return keys
}

// Include the current approved skill versions and actual worker tool surface.
// Random tickets and rendered prompts must never become durable authorities.
func checkpointDigest(base string, scope collaboration.Scope, cfg *types.CollaborationConfig, workers map[string]channelWorkerGrant) (string, error) {
	grants := make(map[string][]any, len(workers))
	for name, grant := range workers {
		tools := slices.Clone(grant.tools)
		slices.Sort(tools)
		grants[name] = []any{grant.agentID, grant.specialist, grant.prompts, tools}
	}
	raw, err := json.Marshal([]any{base, scope, cfg, grants})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (s *AgentCollaboration) acquireChannelParent(ctx context.Context, scope collaboration.Scope, c *types.ChannelCollaboration, cfg *types.CollaborationConfig, workers map[string]channelWorkerGrant) (*collaboration.Binding, error) {
	cp := channelCheckpointFrom(ctx)
	if cp == nil {
		return s.Runtime.AcquireLocalParent(ctx, scope)
	}
	if len(cp.saved) == 0 {
		base := cp.origin
		if c.ExpertRoster != nil {
			base = "directory:" + base
		}
		origin, err := checkpointDigest(base, scope, cfg, workers)
		if err != nil {
			return nil, err
		}
		if err = cp.pin(ctx, scope.ID); err != nil {
			return nil, err
		}
		return s.Runtime.AcquireRecoverableParent(ctx, scope, origin)
	}
	// Dynamic and anonymous turns both have an empty configured roster. Never
	// let a directory removal turn a restricted resume into an open one.
	bases := append([]string{cp.origin}, cp.legacyOrigins...)
	var lastErr error
	for _, base := range bases {
		if c.ExpertRoster != nil {
			base = "directory:" + base
		}
		origin, err := checkpointDigest(base, scope, cfg, workers)
		if err != nil {
			lastErr = err
			continue
		}
		binding, err := s.Runtime.ResumeLocalParent(ctx, scope, origin, func(check context.Context) error {
			if err := c.Reauthorize(check); err != nil {
				return err
			}
			g, err := s.Runtime.Store.Read(check, scope)
			if err != nil || g.ParentWait == nil || !bytes.Equal(g.ParentWait.Snapshot, cp.saved) || !compatibleRoster(g.Config, cfg) {
				return collaboration.ErrScope
			}
			return nil
		})
		if err == nil {
			cp.recovered = binding
			return binding, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = collaboration.ErrScope
	}
	return nil, lastErr
}

// ChannelWaitCompleted ties the final transcript and native reply to this
// takeover. Neither a shortcut answer nor an interrupted parent may deliver.
func ChannelWaitCompleted(ctx context.Context) bool {
	cp := channelCheckpointFrom(ctx)
	if cp == nil || cp.recovered == nil {
		return false
	}
	b := cp.recovered
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	return err == nil && b.Runtime.IsLocal(g) && g.ParentOwner == b.ParentOwner && g.Status == "completed" &&
		!g.Rebinding && !g.HasLiveDrainingRun(time.Now())
}

func (s *AgentCollaboration) rebindChannelWorkers(ctx context.Context, t *channelCollaborationTurn) error {
	if err := t.capability.Reauthorize(ctx); err != nil {
		return err
	}
	b := t.parent
	return s.Runtime.Store.Change(b.Context(ctx), b.Scope, func(g *collaboration.Group) error {
		if !g.Rebinding || !s.Runtime.IsLocal(g) || g.Status != "active" || g.ParentWait == nil || !time.Now().Before(g.ParentWait.Until) {
			return collaboration.ErrConflict
		}
		for _, member := range g.Members {
			if member == nil || member.SessionID == "" || member.SessionID == b.Scope.SessionID {
				return collaboration.ErrScope
			}
			grant, ok := t.worker(member.Name, member.AgentID)
			if !ok || grant.ticket == "" || grant.ticket == member.ConfigJSON {
				return collaboration.ErrScope
			}
			member.ConfigJSON = grant.ticket
		}
		g.Rebinding = false
		return nil
	})
}
