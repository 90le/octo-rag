package collaboration

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/types"
)

// AcquireLocalParent creates a one-shot group whose channel authority lives in
// this process only. A replay must never adopt an expired grant, child session
// or a checkpoint originally belonging to a different channel message.
func (r *Runtime) AcquireLocalParent(ctx context.Context, s Scope) (*Binding, error) {
	return r.acquireLocal(ctx, s, "")
}

func (r *Runtime) acquireLocal(ctx context.Context, s Scope, origin string) (*Binding, error) {
	if r.instanceID == "" {
		return nil, ErrScope
	}
	owner := uuid.NewString()
	if err := r.Store.insert(ctx, s, nil, r.instanceID, owner, origin, time.Now().Add(r.Lease)); err != nil {
		return nil, err
	}
	return &Binding{Runtime: r, Scope: s, ParentOwner: owner}, nil
}

// IsLocal reports ownership by this specific channel runtime, not merely
// whether a persisted group was created for a channel.
func (r *Runtime) IsLocal(g *Group) bool {
	return g != nil && g.LocalOwner != "" && g.LocalOwner == r.instanceID
}

func (r *Runtime) canAccess(g *Group) bool {
	return g.LocalOwner == "" || r.IsLocal(g)
}

func localParentExpired(g *Group, now time.Time) bool {
	return g.LocalOwner != "" && (g.ParentOwner == "" || !now.Before(g.ParentLease))
}

// Configure freezes a Web turn's policy under its active parent lease before
// delegation. A resumed parent must continue with the original snapshot.
func (r *Runtime) Configure(ctx context.Context, s Scope, owner string, cfg *types.CollaborationConfig) error {
	cfg = cfg.Clone()
	if cfg == nil {
		cfg = &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
	}
	if cfg.TimeoutSeconds == 0 {
		cfg.TimeoutSeconds = 600
	}
	return r.configure(ctx, s, owner, cfg, "")
}

// ConfigureLocal binds the parent acquired by AcquireLocalParent to channel
// defaults. The channel capability itself stays outside the durable aggregate.
func (r *Runtime) ConfigureLocal(ctx context.Context, s Scope, owner string, cfg *types.CollaborationConfig) error {
	if r.instanceID == "" {
		return ErrScope
	}
	cfg = cfg.Clone()
	if cfg == nil {
		cfg = &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
	}
	if cfg.MaxConcurrency == 0 {
		cfg.MaxConcurrency = types.MaxCollaborationConcurrency
	}
	if cfg.TimeoutSeconds == 0 {
		cfg.TimeoutSeconds = 600
	}
	return r.configure(ctx, s, owner, cfg, r.instanceID)
}

func (r *Runtime) configure(ctx context.Context, s Scope, owner string, cfg *types.CollaborationConfig, local string) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	var size int
	if cfg != nil {
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		size = len(data)
	}
	return r.Store.Change(ctx, s, func(g *Group) error {
		if g.Status != "active" || g.deadlineReached(time.Now()) {
			return ErrClosed
		}
		if owner == "" || g.ParentOwner != owner || !time.Now().Before(g.ParentLease) {
			return ErrConflict
		}
		if g.LocalOwner != local {
			return ErrScope
		}
		if err := g.applyExecutionPolicy(cfg); err != nil {
			return err
		}
		if local == "" {
			limit := r.webLimit()
			g.tightenModelBudget(limit, entrySlots(limit, r.EntryReserve))
		}
		// Tighten against the original start, never against a heartbeat.
		// A pre-upgrade group keeps its earlier durable deadline.
		if cfg != nil && cfg.TimeoutSeconds > 0 {
			started := g.RootStartedAt
			if started.IsZero() {
				started = time.Now()
			}
			until := started.Add(time.Duration(cfg.TimeoutSeconds) * time.Second)
			if g.Deadline.IsZero() || until.Before(g.Deadline) {
				g.Deadline = until
			}
		}
		if g.Configured || currentTurnMemberCount(g) != 0 {
			if cfg != nil && cfg.Mode == types.CollaborationModeOff &&
				(g.Config == nil || g.Config.Mode != types.CollaborationModeOff) {
				return ErrClosed
			}
			g.Configured = true
			g.tightenLimits(cfg)
			return nil
		}
		if err := reserveInput(g, size); err != nil {
			return err
		}
		g.Configured, g.Config, g.LocalOwner = true, cfg, local
		// A new template cannot continue a previous child's differently scoped
		// session by naming it in followup_task.
		if local != "" || (cfg != nil && (cfg.Members != nil ||
			cfg.Mode == types.CollaborationModeRequired || cfg.Mode == types.CollaborationModeOff)) {
			g.Members = nil
		}
		return nil
	})
}

// Recovery may apply a lower administrative cap. Keep existing slots until
// they finish, and never restart a tool or reset the original time budget.
func (g *Group) tightenLimits(cfg *types.CollaborationConfig) {
	if cfg == nil {
		return
	}
	currentCfg := g.Config
	if currentCfg == nil {
		currentCfg = &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
	}
	limit := currentCfg.MaxConcurrency
	if limit == 0 {
		limit = 3
	}
	if cfg.MaxConcurrency > 0 && cfg.MaxConcurrency < limit {
		currentCfg.MaxConcurrency = cfg.MaxConcurrency
		g.Config = currentCfg
	}
	if cfg.TimeoutSeconds <= 0 || (currentCfg.TimeoutSeconds > 0 && cfg.TimeoutSeconds >= currentCfg.TimeoutSeconds) {
		return
	}
	currentCfg.TimeoutSeconds = cfg.TimeoutSeconds
	g.Config = currentCfg
	now := time.Now()
	for _, m := range g.Members {
		v := current(m)
		if active(v) && (v.State != "queued" || v.Attempt != 0) {
			v.startTimeout(g, now)
		}
	}
}

func (r *Runtime) admission(g *Group) error {
	if !r.canAccess(g) || g.Rebinding || (g.LocalOwner != "" && !g.Configured) {
		return ErrScope
	}
	if g.Status != "active" || g.deadlineReached(time.Now()) || localParentExpired(g, time.Now()) ||
		(g.Config != nil && g.Config.Mode == types.CollaborationModeOff) {
		return ErrClosed
	}
	return nil
}

func (r *Runtime) groupLimit(g *Group) int {
	limit := 3 // Legacy Web groups continue to run at most three children.
	if g.Config != nil && g.Config.MaxConcurrency > 0 {
		limit = g.Config.MaxConcurrency
	}
	return min(limit, r.Concurrency, types.MaxCollaborationConcurrency)
}

func (v *Run) expired(now time.Time) bool {
	return v.Deadline != nil && !now.Before(*v.Deadline)
}

func (v *Run) startTimeout(g *Group, now time.Time) {
	// Time spent awaiting a decision or paused after the first claim counts.
	// A continuation cannot reset the budget by asking for another approval.
	if v.StartedAt == nil {
		v.StartedAt = &now
	}
	if !g.Deadline.IsZero() && (v.Deadline == nil || g.Deadline.Before(*v.Deadline)) {
		deadline := g.Deadline
		v.Deadline = &deadline
	}
	if g.Config != nil && g.Config.TimeoutSeconds > 0 {
		deadline := v.StartedAt.Add(time.Duration(g.Config.TimeoutSeconds) * time.Second)
		if v.Deadline == nil || deadline.Before(*v.Deadline) {
			v.Deadline = &deadline
		}
	}
}
