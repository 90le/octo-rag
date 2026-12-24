package collaboration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/google/uuid"
)

func validOrigin(scope Scope, origin string) bool {
	if !strings.HasPrefix(scope.UserID, "imc:") || len(origin) != sha256.Size*2 || strings.ToLower(origin) != origin {
		return false
	}
	_, err := hex.DecodeString(origin)
	return err == nil
}

// AcquireRecoverableParent is for receivers that can reconstruct the original
// channel principal. The digest binds that admission to a native inbox entry.
// Receivers with only an in-memory grant must still use AcquireLocalParent.
func (r *Runtime) AcquireRecoverableParent(ctx context.Context, s Scope, origin string) (*Binding, error) {
	if !validOrigin(s, origin) {
		return nil, ErrScope
	}
	return r.acquireLocal(ctx, s, origin)
}

func (g *Group) recoverableWait(now time.Time) bool {
	return g.Status == "active" && g.LocalOwner != "" && validOrigin(g.Scope, g.OriginDigest) &&
		g.Configured && g.ParentWait != nil && len(g.ParentWait.Snapshot) > 0 &&
		!g.DeadlineReached(now) && now.Before(g.ParentWait.Until)
}

// ResumeLocalParent replaces the abandoned parent once. Before clearing
// Rebinding, the new receiver must replace all process-local grants under
// b.Context(ctx). No persisted channel ticket authorizes a tool call.
func (r *Runtime) ResumeLocalParent(ctx context.Context, s Scope, origin string, authorize func(context.Context) error) (*Binding, error) {
	if r.instanceID == "" || authorize == nil || !validOrigin(s, origin) {
		return nil, ErrScope
	}
	before, err := r.Store.Read(ctx, s)
	if err != nil {
		return nil, err
	}
	if before.Scope != s || before.OriginDigest != origin || before.LocalOwner == "" {
		return nil, ErrScope
	}
	if !before.recoverableWait(time.Now()) || !localParentExpired(before, time.Now()) {
		return nil, ErrConflict
	}
	if authorize(ctx) != nil || ctx.Err() != nil {
		return nil, ErrScope
	}
	owner := uuid.NewString()
	err = r.Store.Change(ctx, s, func(g *Group) error {
		now := time.Now()
		if g.Revision != before.Revision || g.Scope != s || g.OriginDigest != origin ||
			g.ParentOwner != before.ParentOwner || !g.recoverableWait(now) || !localParentExpired(g, now) {
			return ErrConflict
		}
		// Never steal a live child lease. Once expired, a running call has
		// unknown effects. Only a confirmed wait can resume with Lookup.
		for _, m := range g.Members {
			for _, rv := range m.Runs {
				if rv == nil {
					continue
				}
				if (rv.State == "running" || rv.DrainingOwner != "" || rv.State == "waiting" && rv.Owner != "") && now.Before(rv.Lease) {
					return ErrConflict
				}
				if rv.DrainingOwner != "" && !now.Before(rv.Lease) {
					rv.DrainingOwner = ""
				}
			}
			v := current(m)
			if v == nil {
				continue
			}
			if v.State == "running" {
				v.State, v.Owner = "needs_attention", ""
				v.PendingRemote = nil
				v.Result = Result{Error: "executor lease expired; execution was not replayed"}
				v.RetrySafe = false
				publish(g, m, v)
			}
			if v.State == "waiting" && v.Remote != nil {
				v.Lease, v.Owner = time.Time{}, ""
			}
		}
		g.ParentOwner, g.LocalOwner, g.ParentLease = owner, r.instanceID, now.Add(r.Lease)
		g.Rebinding = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &Binding{
		Runtime: r, Scope: s, ParentOwner: owner, Recovered: true,
		Seen: before.ParentWait.After, WaitUntil: before.ParentWait.Until,
	}, nil
}
