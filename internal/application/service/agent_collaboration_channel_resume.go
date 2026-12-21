package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type (
	channelCheckpointKey struct{}
	channelCheckpoint    struct {
		origin    string
		pin       func(context.Context, string) error
		saved     []byte
		recovered *collaboration.Binding
	}
)

// WithChannelCheckpoint opts in an authenticated receiver only. The callback
// pins a locator in the original inbox, not a reusable credential.
func WithChannelCheckpoint(ctx context.Context, origin string, pin func(context.Context, string) error) context.Context {
	if origin == "" || pin == nil {
		return ctx
	}
	return context.WithValue(ctx, channelCheckpointKey{}, &channelCheckpoint{origin: origin, pin: pin})
}

func channelCheckpointFrom(ctx context.Context) *channelCheckpoint {
	c, _ := ctx.Value(channelCheckpointKey{}).(*channelCheckpoint)
	return c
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
	g, err := collaboration.NewStore(db).Read(ctx, scope)
	if err != nil {
		return ctx, err
	}
	now := time.Now()
	if g.Scope != scope || g.ParentMessageID != scope.ID || g.OriginDigest == "" || g.LocalOwner == "" || g.Status != "active" ||
		g.ParentWait == nil || !now.Before(g.ParentWait.Until) || !now.Before(g.Deadline) || g.ParentLease.After(now) {
		return ctx, collaboration.ErrConflict
	}
	snap, err := agent.DecodeRunSnapshot(g.ParentWait.Snapshot)
	if err != nil || !snap.CollaborationWait || len(snap.ImageURLs) > 0 || len(snap.MCPToolRefs) > 0 {
		return ctx, collaboration.ErrScope
	}
	if !snap.BetweenRounds {
		pending := snap.PendingRound
		if pending.BlockedIndex < 0 || pending.BlockedIndex != len(pending.Step.ToolCalls) || pending.BlockedIndex+1 != len(pending.Calls) || pending.Calls[pending.BlockedIndex].Name != "wait_agent" {
			return ctx, collaboration.ErrScope
		}
	}
	var saved types.ResumableAgentRequest
	if json.Unmarshal(snap.Request, &saved) != nil || saved.AgentID != req.CustomAgent.ID || saved.AgentTenantID != scope.TenantID || saved.ActingVia != "" || saved.SharedAgentReadOnly ||
		saved.UserMessageID == "" || saved.UserMessageID != req.UserMessageID || saved.Query != req.Query || !slices.Equal(saved.KnowledgeBaseIDs, req.KnowledgeBaseIDs) {
		return ctx, collaboration.ErrScope
	}
	ref := *checkpoint
	ref.saved = g.ParentWait.Snapshot
	req.Resume = &types.AgentResume{Snapshot: slices.Clone(ref.saved)}
	return context.WithValue(ctx, channelCheckpointKey{}, &ref), nil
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
	base := cp.origin
	// Dynamic and anonymous turns both have an empty configured roster.
	// Never let a directory removal turn a restricted resume into an open one.
	if c.ExpertRoster != nil {
		base = "directory:" + base
	}
	origin, err := checkpointDigest(base, scope, cfg, workers)
	if err != nil {
		return nil, err
	}
	if len(cp.saved) == 0 {
		if err = cp.pin(ctx, scope.ID); err != nil {
			return nil, err
		}
		return s.Runtime.AcquireRecoverableParent(ctx, scope, origin)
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
	}
	return binding, err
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
	return err == nil && b.Runtime.IsLocal(g) && g.ParentOwner == b.ParentOwner && g.Status == "completed" && !g.Rebinding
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
