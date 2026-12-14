package octo

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"gorm.io/gorm/clause"
)

// relayChannel lives for one immutable source receipt. A target can use a
// different sending account from the one on which the employee asked.
type relayChannel struct {
	*relaySource
	in                 im.ProductRelayInput
	store              *oi.Store
	claims             relayClaims
	candidates         map[string]oi.RelayTarget
	selected           []oi.RelayTarget
	products           []oi.RelayProductQuestion
	followup           string
	previousGeneration int64
	history            oi.RelayHistory
	previousQuestion   string
	localMiss          bool
}

var _ oi.MultiRelayAdapter = (*relayChannel)(nil)

func (f *relayChannel) valid(tenant uint64, o oi.RelayOrigin, original string) bool {
	return tenant == f.in.TenantID && o == f.origin && original == f.original
}

func (f *relayChannel) LoadRelayInput(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (oi.RelayRouteInput, error) {
	if !f.valid(tenant, o, original) || f.in.Recheck(ctx) != nil {
		return oi.RelayRouteInput{}, oi.ErrRelayDenied
	}
	in, err := f.load(ctx)
	in.FollowupTurnID = f.followup
	in.FollowupGeneration = f.previousGeneration
	in.LocalInsufficient = f.localMiss
	return in, err
}

func (f *relayChannel) AllowedRelayTargets(ctx context.Context, tenant uint64, o oi.RelayOrigin, agent string) (string, []string, error) {
	if !f.valid(tenant, o, f.original) || agent != f.in.AgentID || f.in.Recheck(ctx) != nil {
		return "", nil, oi.ErrRelayDenied
	}
	role, err := f.role(ctx)
	if err != nil {
		return "", nil, err
	}
	return role, slices.Sorted(maps.Keys(f.candidates)), nil
}

// Compare the live roster with the audience approved in the Web console, not
// with any in-band claims from the worker or the text of the source message.
func (f *relayChannel) native(ctx context.Context, t oi.RelayTarget) (*RelayNative, error) {
	if !t.Enabled || f.candidates[t.ID] != t || t.TenantID != f.in.TenantID || t.GroupID == f.msg.Extra["octo_group_id"] {
		return nil, oi.ErrRelayDenied
	}
	token, uid, err := f.store.RelaySender(ctx, t)
	if err != nil {
		return nil, err
	}
	a, err := NewAdapter(token, uid)
	if err != nil {
		return nil, oi.ErrRelayDenied
	}
	a.api.base = f.source.api.base
	a.api.http = f.source.api.http
	check := func(ctx context.Context, target oi.RelayTarget) error {
		if target != t || f.in.Recheck(ctx) != nil {
			return oi.ErrRelayDenied
		}
		role, err := f.role(ctx)
		if err != nil {
			return err
		}
		allowed, err := f.store.RelayBindings(ctx, t.TenantID, f.origin.ScopeID, role)
		if err != nil || allowed[t.ID] != t {
			return oi.ErrRelayDenied
		}
		roster, err := a.PreflightRelay(ctx, uid, t.GroupID, t.BotUID)
		if err != nil {
			return oi.ErrRelayDenied
		}
		return f.store.CheckRelayGrant(ctx, t, roster.AudienceDigest)
	}
	return &RelayNative{Adapter: a, Claims: f.claims, Check: check, dedicated: true}, nil
}

func (f *relayChannel) CheckRelayOrigin(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin) error {
	if o != f.origin {
		return oi.ErrRelayDenied
	}
	n, err := f.native(ctx, t)
	if err != nil {
		return err
	}
	return n.verify(ctx, t)
}

func (f *relayChannel) CheckRelay(ctx context.Context, t oi.RelayTarget, o *oi.RelayOrigin, child string) error {
	if o == nil || *o != f.origin || child == "" {
		return oi.ErrRelayDenied
	}
	n, err := f.native(ctx, t)
	if err != nil {
		return err
	}
	return n.verifyChild(ctx, t, child)
}

func (f *relayChannel) ResolveRelayThread(ctx context.Context, t oi.RelayTarget, key, current string) (oi.RelayThreadStatus, error) {
	n, err := f.native(ctx, t)
	if err != nil {
		return oi.RelayThreadStatus{}, err
	}
	return n.ResolveRelayThread(ctx, t, key, current)
}

func (f *relayChannel) AskRelayProduct(ctx context.Context, t oi.RelayTarget, child, key, text string) (string, error) {
	n, err := f.native(ctx, t)
	if err != nil {
		return "", err
	}
	if f.previousQuestion != "" {
		if t.ID != f.history.TargetID || t.Revision != f.history.Revision || child == f.history.SubareaID {
			return "", oi.ErrRelayDenied
		}
		text = "上个问题：" + f.previousQuestion + "\n本次追问：" + text
		if !relayDisclosureSafe(text, true) {
			return "", oi.ErrRelayDenied
		}
	}
	return n.AskRelayProduct(ctx, t, child, key, text)
}

func (f *relayChannel) SyncReplies(ctx context.Context, t oi.RelayTarget, child, q string, after uint32) (oi.RelayReplyPage, error) {
	n, err := f.native(ctx, t)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	return n.SyncReplies(ctx, t, child, q, after)
}

func (f *relayChannel) ReplayReplies(ctx context.Context, t oi.RelayTarget, child, q string, through uint32) (oi.RelayReplyPage, error) {
	n, err := f.native(ctx, t)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	page, err := n.ReplayReplies(ctx, t, child, q, through)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	for _, m := range page.Messages {
		if m.VerifiedQuestionID != q || m.Kind == "progress" {
			continue
		}
		// This product answered without a native quote. Pin this fact before
		// delivery so a late message can never enter a follow-up after restart.
		mark := relayClaim{TenantID: t.TenantID, Kind: "unquoted", RequestKey: relayKey(t.ID, child, q), TargetID: t.ID, Revision: t.Revision, Child: child, Receipt: q}
		if err := f.source.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&mark).Error; err != nil {
			return oi.RelayReplyPage{}, err
		}
		break
	}
	return page, nil
}

func (f *relayChannel) LoadRelayBatch(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (oi.RelayBatchInput, error) {
	if !f.valid(tenant, o, original) || f.in.Recheck(ctx) != nil {
		return oi.RelayBatchInput{}, oi.ErrRelayDenied
	}
	return oi.RelayBatchInput{Parent: oi.RelayBatchParent(tenant, o, original), Products: slices.Clone(f.products)}, nil
}

func (f *relayChannel) ReadRelayLocal(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (string, error) {
	if !f.valid(tenant, o, original) || f.in.Local == nil || f.in.Recheck(ctx) != nil {
		return "", oi.ErrRelayDenied
	}
	return f.in.Local(ctx)
}

func (f *relayChannel) CheckRelaySummary(ctx context.Context, tenant uint64, o oi.RelayOrigin, original, text string) error {
	if !f.valid(tenant, o, original) || !relayDisclosureSafe(text, false) || f.in.Recheck(ctx) != nil {
		return oi.ErrRelayDenied
	}
	return nil
}

func (f *relayChannel) ReplyRelayOrigin(ctx context.Context, tenant uint64, o oi.RelayOrigin, original, key, text string) (string, error) {
	if key == "" || len(f.selected) == 0 || f.CheckRelaySummary(ctx, tenant, o, original, text) != nil {
		return "", oi.ErrRelayDenied
	}
	for _, target := range f.selected {
		if err := f.CheckRelayOrigin(ctx, target, o); err != nil {
			return "", err
		}
	}
	// A single key spans every plan for the original message. An unknown
	// platform result must not be retried as a normal inbox reply.
	target := f.selected[0]
	prior, _, fresh, err := f.claims.Claim(ctx, target, "answer", key, "")
	if err != nil || !fresh {
		return prior, err
	}
	send, id := relayReceiptContext(ctx)
	if err = f.in.Reply(send, text); err != nil || *id == "" {
		return "", ErrRelayWriteUnknown
	}
	keep, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if err = f.claims.Confirm(keep, target, "answer", key, "", *id, 0); err != nil {
		return "", ErrRelayWriteUnknown
	}
	return *id, nil
}
