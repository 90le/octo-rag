package service

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// ReadChannelGoals is for the trusted adapter of this exact turn. Raw groups
// must never be serialized to a client, tool output or a progress card.
func ReadChannelGoals(ctx context.Context, db *gorm.DB, sessionID, messageID string) (*collaboration.Group, error) {
	c := types.ChannelCollaborationFromContext(ctx)
	scope, err := channelCollaborationScopeForActivation(ctx, c, sessionID, messageID)
	if err != nil || db == nil || c.Reauthorize(ctx) != nil {
		return nil, collaboration.ErrScope
	}
	g, err := collaboration.NewStore(db).Read(ctx, scope)
	if err != nil {
		return nil, err
	}
	if g.Scope != scope || g.LocalOwner == "" || g.Rebinding || len(g.Members) > types.MaxCollaborationMembers {
		return nil, collaboration.ErrScope
	}
	return g, nil
}

// ClaimChannelDelivery commits intent before calling the native sender. If
// recording its response fails, the previous claim still prevents resending.
func ClaimChannelDelivery(ctx context.Context, db *gorm.DB, sessionID, messageID string, planRevision int64, receipt collaboration.GoalReceipt) (func(state string) error, error) {
	g, err := ReadChannelGoals(ctx, db, sessionID, messageID)
	if err != nil {
		return nil, err
	}
	store := collaboration.NewStore(db)
	if err := store.ClaimDelivery(ctx, g.Scope, planRevision, receipt); err != nil {
		return nil, err
	}
	return func(state string) error {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		result := receipt
		result.State = state
		return store.CommitDelivery(save, g.Scope, planRevision, result, false)
	}, nil
}

// ReconcileChannelDelivery receives an authenticated proof from the original
// file resend path. It cannot initiate a send or replace a file version.
func ReconcileChannelDelivery(ctx context.Context, db *gorm.DB, sessionID, messageID string, ref collaboration.GoalReceipt) error {
	g, err := ReadChannelGoals(ctx, db, sessionID, messageID)
	if err != nil {
		return err
	}
	return collaboration.NewStore(db).CommitDelivery(ctx, g.Scope, g.PlanRevision, ref, true)
}
