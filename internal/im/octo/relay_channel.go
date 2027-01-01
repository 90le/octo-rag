package octo

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

type relayInput struct {
	im.ProductRelayTurnBase
	UseFixedTeam      func(context.Context) bool
	Discover          func([]im.ProductCapability)
	ExternalSlots     int
	QuestionConfirmed func()
	RegisterFile      func(im.ExternalAgentFile) string
	Track             func(string, func(context.Context) error)
	Collect           func(string) error
	PriorTargets      []im.ProductAssignment
	Cite              func(string, string, string, func(context.Context) error, ...string) string
	Assignments       []im.ProductAssignment
	Review            func(context.Context, string) (string, error)
	Fixed             *im.FixedProductPlan
	Model             func(context.Context) (chat.Chat, error)
	Local             func(context.Context) (string, error)
	LocalGap          func(context.Context) bool
	Reply             func(context.Context, string) error
	recoverMode       bool
}

// relayChannel lives for one immutable source receipt. A target can use a
// different sending account from the one on which the employee asked.
type relayChannel struct {
	*relaySource
	in                 relayInput
	discover           bool
	store              *oi.Store
	claims             relayClaims
	settledSyncs       *settledSyncCache
	healthOwner        string
	healthSeen         *sync.Map
	recoverTurn        string
	candidates         map[string]oi.RelayTarget
	selected           []oi.RelayTarget
	products           []oi.RelayProductQuestion
	followup           string
	previousGeneration int64
	history            oi.RelayHistory
	previousQuestion   string
	rebuildReason      string
	continuityBlocked  bool
	localMiss          bool
	localGap           bool
	strategy           string
	planner            oi.RelayPlanner
	// recheckGuard runs uncached before authCache lookup so durable parent/owner
	// lease checks and caller cancellation are always evaluated live.
	recheckGuard func(context.Context) error
	// New tasks use a per-request confirmed wait. Zero wait preserves legacy
	// absolute deadlines; hard is only an explicit root/channel hard cutoff.
	wait       time.Duration
	hard       time.Time
	uiDeadline time.Time
}

var _ oi.MultiRelayAdapter = (*relayChannel)(nil)

// RelayConfirmationTime returns the timestamp persisted atomically with a
// trusted native receipt. Zero means the claim predates request-timing columns
// and must keep its legacy absolute deadline.
func (f *relayChannel) RelayConfirmationTime(ctx context.Context, t oi.RelayTarget, questionID string) (time.Time, bool, error) {
	at, err := f.claims.ConfirmationTime(ctx, t, questionID)
	return at, true, err
}

func (f *relayChannel) valid(tenant uint64, o oi.RelayOrigin, original string) bool {
	return tenant == f.in.TenantID && o == f.origin && original == f.original
}

func (f *relayChannel) LoadRelayInput(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (oi.RelayRouteInput, error) {
	if !f.valid(tenant, o, original) {
		return oi.RelayRouteInput{}, oi.ErrRelayDenied
	}
	if f.in.Recheck == nil || f.recheck(ctx) != nil {
		return oi.RelayRouteInput{}, f.relayWaitError(ctx, oi.ErrRelayDenied)
	}
	in, err := f.load(ctx)
	if err != nil {
		return oi.RelayRouteInput{}, f.relayWaitError(ctx, err)
	}
	in.FollowupTurnID = f.followup
	in.FollowupGeneration = f.previousGeneration
	in.LocalInsufficient = f.localMiss
	if len(f.in.Assignments) > 0 {
		maxBatch, maxTurnCalls := f.in.ExternalPolicyLimits()
		if cfg := types.CollaborationConfigFromContext(ctx); cfg != nil {
			if cfg.ExternalMaxBatch > 0 && cfg.ExternalMaxBatch < maxBatch {
				maxBatch = cfg.ExternalMaxBatch
			}
			if cfg.ExternalMaxTurnCalls > 0 && cfg.ExternalMaxTurnCalls < maxTurnCalls {
				maxTurnCalls = cfg.ExternalMaxTurnCalls
			}
		}
		in.ExternalMaxBatch = maxBatch
		in.ExternalMaxTurnCalls = maxTurnCalls
		var targets []oi.RelayTarget
		var questions, intents, authorizations []string
		for _, part := range f.in.Assignments {
			targets = append(targets, toOIRelayTarget(part.Target))
			questions = append(questions, part.Question)
			intents = append(intents, part.Intent)
			authorizations = append(authorizations, part.Authorization)
		}
		if err != nil || in.BindLeadTasks(targets, questions, intents, authorizations) != nil {
			return oi.RelayRouteInput{}, oi.ErrRelayDenied
		}
	} else {
		in.Planner = f.planner
	}
	return in, err
}

// consultationEnabled shares the unified ResolveExternalAccess policy SSOT:
// channel collaboration off blocks external relay, whereas internal agent
// CollaborationConfig.Mode == "off" does not unless explicitly disabled in
// octo_expert_policies. ExpertRestrictions intersects with the scope and role.
func (f *relayChannel) consultationEnabled(ctx context.Context) bool {
	return im.OctoTeamPolicyFor(f.in.Channel).Mode != types.CollaborationModeOff && f.in.AgentPolicy.Validate() == nil &&
		f.store.ExternalChoiceAllowed(ctx, f.in.TenantID, f.in.AgentID, f.in.AgentPolicy)
}

// Only the approved revisions can use the broader "verified gap" meaning.
// Never let a different eligible target inherit an opt-in from a peer.
func (f *relayChannel) allowLocalGap(ctx context.Context) bool {
	if f.in.LocalGap == nil || f.recheck(ctx) != nil {
		return false
	}
	for _, target := range f.candidates {
		if f.store.ConsultExpired(ctx, target) && f.CheckRelayOrigin(ctx, target, f.origin) == nil {
			f.localGap = f.in.LocalGap(ctx)
			return f.localGap
		}
	}
	return false
}

func (f *relayChannel) AllowedRelayTargets(ctx context.Context, tenant uint64, o oi.RelayOrigin, agent string) (string, []string, error) {
	if !f.valid(tenant, o, f.original) || agent != f.in.AgentID || f.recheck(ctx) != nil || !f.consultationEnabled(ctx) {
		return "", nil, oi.ErrRelayDenied
	}
	role, err := f.role(ctx)
	if err != nil {
		return "", nil, err
	}
	allowed, strategy, err := f.store.ExpertRestrictions(ctx, tenant, agent, o.ScopeID)
	if err != nil || strategy != f.strategy {
		return "", nil, oi.ErrRelayDenied
	}
	ids := slices.Sorted(maps.Keys(f.candidates))
	return role, slices.DeleteFunc(ids, func(id string) bool { return !allowed(id) }), nil
}

// RelayStrategy is pinned to this receipt and verified again before each send.
func (f *relayChannel) RelayStrategy() string { return f.strategy }

func (f *relayChannel) verifyExpertAccess(ctx context.Context, t oi.RelayTarget) error {
	permit, strategy, err := f.store.ExpertRestrictions(ctx, t.TenantID, f.in.AgentID, f.origin.ScopeID)
	if err != nil || strategy != f.strategy || !permit(t.ID) || !f.consultationEnabled(ctx) ||
		(f.localGap && !f.store.ConsultExpired(ctx, t)) {
		return oi.ErrRelayDenied
	}
	for _, part := range f.selected {
		if !permit(part.ID) {
			return oi.ErrRelayDenied
		}
	}
	return nil
}

func (f *relayChannel) recheck(ctx context.Context) error {
	if f.in.Recheck == nil {
		return oi.ErrRelayDenied
	}
	if f.recheckGuard != nil {
		if err := f.recheckGuard(ctx); err != nil {
			return err
		}
	}
	cache := f.authCache
	_, fresh, boundaryID := turnAuthCacheFromContextWithBoundary(ctx)
	if cache != nil && !fresh {
		cache.mu.RLock()
		hit := cache.hasRecheck && !cache.expired(cache.recheckAt) &&
			(boundaryID == 0 || cache.recheckBoundaryID == boundaryID)
		if hit {
			err := cache.recheckErr
			cache.mu.RUnlock()
			return err
		}
		cache.mu.RUnlock()
		sfKey := "recheck"
		if boundaryID != 0 {
			sfKey = "recheck-b:" + strconv.FormatUint(boundaryID, 10)
		}
		_, err, _ := cache.sf.Do(sfKey, func() (any, error) {
			callCtx := im.WithRelayAuthCache(ctx, turnAuthCacheCtx{cache: cache, boundaryID: boundaryID})
			e := f.in.Recheck(callCtx)
			if ctx.Err() == nil {
				cache.mu.Lock()
				cache.hasRecheck = true
				cache.recheckAt = cache.clock()
				cache.recheckBoundaryID = boundaryID
				cache.recheckErr = e
				cache.mu.Unlock()
			}
			return nil, e
		})
		return err
	}
	callCtx := ctx
	if cache != nil {
		callCtx = withTurnAuthCache(ctx, cache, true)
	}
	err := f.in.Recheck(callCtx)
	if cache != nil {
		if err == nil {
			cache.mu.Lock()
			cache.hasRecheck = true
			cache.recheckAt = cache.clock()
			cache.recheckBoundaryID = boundaryID
			cache.recheckErr = nil
			cache.mu.Unlock()
		} else if fresh {
			cache.invalidate()
		}
	}
	return err
}

// ReconcileAskingClaim implements oi.RelayClaimReconciler by performing a
// read-only check on octo_relay_claims for a confirmed question receipt.
func (f *relayChannel) ReconcileAskingClaim(ctx context.Context, t oi.RelayTarget, child, key string) (string, uint32, bool, error) {
	qid, seq, confirmed, err := f.claims.LookupConfirmedQuestion(ctx, t, child, key)
	if err == nil && confirmed {
		logger.Infof(ctx, "[Relay] reconciled asking turn for target %s from claims ledger", t.ID)
	}
	return qid, seq, confirmed, err
}

// Compare the live roster with the audience approved in the Web console, not
// with any in-band claims from the worker or the text of the source message.
func (f *relayChannel) native(ctx context.Context, t oi.RelayTarget) (*RelayNative, error) {
	if f.continuityBlocked || !t.Enabled || f.candidates[t.ID] != t || t.TenantID != f.in.TenantID || t.GroupID == f.msg.Extra["octo_group_id"] {
		logger.Warnf(ctx, "[Relay] native denied for target %s (continuityBlocked=%v enabled=%v)", t.ID, f.continuityBlocked, t.Enabled)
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
	a.api.readBackoffs = f.source.api.readBackoffs
	a.testTimings = f.source.testTimings
	check := func(ctx context.Context, target oi.RelayTarget) error {
		fresh := isForceFresh(ctx)
		freshTarget := fresh || isFreshTargetOnly(ctx)
		recheckCtx := ctx
		if isFreshTargetOnly(ctx) {
			recheckCtx = withoutForceFresh(ctx)
		}
		if target != t || f.recheck(recheckCtx) != nil {
			return oi.ErrRelayDenied
		}
		// Reuse the origin member payload just verified by f.recheck above.
		role, err := f.role(withoutForceFresh(ctx))
		if err != nil {
			return err
		}
		allowed, err := f.store.RelayBindings(ctx, t.TenantID, f.origin.ScopeID, role)
		if err != nil || allowed[t.ID] != t {
			return oi.ErrRelayDenied
		}
		if f.verifyExpertAccess(ctx, t) != nil {
			return oi.ErrRelayDenied
		}
		if !f.discover {
			health := relayHealth{f.claims, t, f.healthOwner, f.healthSeen}
			if ok, e := health.available(ctx, time.Now(), true); e != nil || !ok {
				return oi.ErrRelayDenied
			}
		}
		releaseOnError := func(e error) error {
			if f.discover {
				return e
			}
			health := relayHealth{f.claims, t, f.healthOwner, f.healthSeen}
			if recErr := health.record(ctx, time.Now(), e); recErr != nil {
				return recErr
			}
			return e
		}
		preflightKey := a.api.cacheIdentity() + "\x00" + t.ID + "\x00" + t.GroupID + "\x00" + t.BotUID
		discoveryKey := preflightKey + "\x00" + strconv.FormatInt(t.Revision, 10) + "\x00" +
			t.ConnectionRevision + "\x00" + strconv.FormatUint(oi.RelayTargetsMutationEpoch(), 10)
		var roster RelayPreflight
		var cachedPreflight bool
		if f.discover && !freshTarget && f.source != nil {
			if cached, ok := f.source.relayDiscovery.get(discoveryKey); ok {
				roster = cached
				cachedPreflight = true
				err = nil
			}
		}
		if !cachedPreflight && f.authCache != nil && !freshTarget {
			roster, cachedPreflight, err = f.authCache.getPreflight(preflightKey)
		}
		if !cachedPreflight {
			pCtx := ctx
			if f.authCache != nil {
				pCtx = withTurnAuthCache(ctx, f.authCache, freshTarget)
			}
			if f.discover && !freshTarget && f.source != nil {
				roster, _, err = f.source.relayDiscovery.sf.Do(discoveryKey, func() (RelayPreflight, error) {
					if cached, ok := f.source.relayDiscovery.get(discoveryKey); ok {
						return cached, nil
					}
					r, reqErr := a.PreflightRelay(pCtx, uid, t.GroupID, t.BotUID)
					if reqErr == nil && ctx.Err() == nil {
						f.source.relayDiscovery.set(discoveryKey, r)
					}
					return r, reqErr
				})
			} else {
				roster, err = a.PreflightRelay(pCtx, uid, t.GroupID, t.BotUID)
				if err != nil && freshTarget && f.source != nil {
					f.source.relayDiscovery.delete(discoveryKey)
				}
			}
			if f.authCache != nil {
				if err != nil && freshTarget {
					f.authCache.evictPreflightAndGrants(preflightKey)
				} else if ctx.Err() == nil {
					f.authCache.setPreflight(preflightKey, roster, err)
				}
			}
		}
		if err != nil {
			if f.discover {
				return err
			}
			_ = releaseOnError(err)
			logger.Warnf(ctx, "[Relay] preflight failed for target %s", t.ID)
			return oi.ErrRelayDenied
		}
		grantKey := preflightKey + "\x00" + roster.AudienceDigest
		var cachedGrant bool
		if f.authCache != nil && !freshTarget {
			cachedGrant, err = f.authCache.getGrant(grantKey)
		}
		if !cachedGrant {
			err = f.store.CheckRelayGrant(ctx, t, roster.AudienceDigest)
			if f.authCache != nil {
				if err != nil && freshTarget {
					f.authCache.evictGrant(grantKey)
				} else if ctx.Err() == nil {
					f.authCache.setGrant(grantKey, err)
				}
			}
		}
		if err != nil {
			_ = releaseOnError(err)
			if !f.discover {
				logger.Warnf(ctx, "[Relay] grant check denied for target %s", t.ID)
			}
			return err
		}
		if !cachedPreflight {
			if err := f.verifyExpertAccess(ctx, t); err != nil {
				_ = releaseOnError(err)
				return err
			}
		}
		return nil
	}
	n := &RelayNative{
		Adapter: a, Claims: f.claims, Check: check,
		QuestionCheck: func(ctx context.Context, _ oi.RelayTarget) error {
			return f.checkRelayAskControl(ctx)
		},
		dedicated: true, questionConfirmed: f.in.QuestionConfirmed,
		settled: f.settledSyncs,
	}
	if f.history.TargetID == t.ID && f.history.Revision == t.Revision && f.history.Generation == f.origin.Generation {
		n.previousChild, n.previousEnd = f.history.SubareaID, f.history.CursorSeq
	}
	return n, nil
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
	return f.noteRelayFailure(ctx, t, n.verifyChild(ctx, t, child))
}

func (f *relayChannel) ResolveRelayThread(ctx context.Context, t oi.RelayTarget, key, current string) (oi.RelayThreadStatus, error) {
	// Pre-claim checks reuse the turn cache; RelayNative forces one fresh
	// verification immediately before CreateRelayThread.
	ctx = withTurnAuthCache(ctx, f.authCache, false)
	n, err := f.native(ctx, t)
	if err != nil {
		return oi.RelayThreadStatus{}, err
	}
	if f.rebuildReason != "" {
		if current != "" || f.previousQuestion == "" || n.verify(ctx, t) != nil {
			return oi.RelayThreadStatus{}, oi.ErrRelayDenied
		}
		if err := f.pinRebuild(ctx, t, key); err != nil {
			return oi.RelayThreadStatus{}, err
		}
	}
	result, err := n.ResolveRelayThread(ctx, t, key, current)
	return result, f.noteRelayFailure(ctx, t, err)
}

// Check the final question size and disclosure policy before allocating a child.
func (f *relayChannel) CheckRelayText(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin, original, direction, text string) error {
	if err := f.checkRelayText(ctx, t, o, original, direction, text, true, f.in.Assignments...); err != nil || direction != "question" {
		return err
	}
	_, err := f.prepareExpertQuestion(ctx, t, text)
	return err
}

func (f *relayChannel) prepareExpertQuestion(ctx context.Context, t oi.RelayTarget, text string) (string, error) {
	expert, err := f.store.ExternalExpert(ctx, t)
	if err != nil {
		return "", err
	}
	in, e := f.load(ctx)
	if e != nil {
		return "", e
	}
	native, ok := assignedRelayQuestion(in.Question, text, t, f.in.Assignments)
	if !ok {
		return "", oi.ErrRelayDenied
	}
	text = native
	if f.previousQuestion != "" {
		if t.ID != f.history.TargetID || t.Revision != f.history.Revision || oi.RelayQuestionIntent(f.previousQuestion) != oi.RelayConsult || oi.RelayQuestionIntent(text) != oi.RelayConsult {
			return "", oi.ErrRelayDenied
		}
		if f.previousQuestion != text {
			text = f.previousQuestion + "\n" + text
		}
	}
	return expert.PrepareQuestion(text)
}

func (f *relayChannel) AskRelayProduct(ctx context.Context, t oi.RelayTarget, child, key, text string) (string, error) {
	// Pre-send validation reuses the turn cache; RelayNative forces one fresh
	// verification immediately before sendRelayQuestionFrom.
	readCtx := withTurnAuthCache(ctx, f.authCache, false)
	if err := f.checkRelayAskControl(readCtx); err != nil {
		return "", f.relayPreSendError(readCtx, err)
	}
	if err := f.CheckRelayText(readCtx, t, f.origin, f.original, "question", text); err != nil {
		return "", f.relayPreSendError(readCtx, err)
	}
	n, err := f.native(readCtx, t)
	if err != nil {
		return "", f.relayPreSendError(readCtx, err)
	}
	if f.previousQuestion != "" && child == f.history.SubareaID {
		return "", f.relayPreSendError(readCtx, oi.ErrRelayDenied)
	}
	prompt, err := f.prepareExpertQuestion(readCtx, t, text)
	if err != nil {
		return "", f.relayPreSendError(readCtx, err)
	}
	// A replay of a previously confirmed receipt is not a new success.
	n.onQuestionConfirmed = func() error {
		return (relayHealth{f.claims, t, f.healthOwner, f.healthSeen}).record(readCtx, time.Now(), nil)
	}
	id, err := n.AskRelayProduct(readCtx, t, child, key, prompt)
	if err != nil && errors.Is(err, oi.ErrRelayNotSent) {
		if stopErr := f.terminalRelayStop(readCtx); stopErr != nil {
			return "", stopErr
		}
	}
	return id, f.noteRelayFailure(readCtx, t, err)
}

func (f *relayChannel) SyncReplies(ctx context.Context, t oi.RelayTarget, child, q string, after uint32) (oi.RelayReplyPage, error) {
	ctx = withTurnAuthCache(ctx, f.authCache, false)
	n, err := f.native(ctx, t)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	result, err := n.SyncReplies(ctx, t, child, q, after)
	return result, f.noteRelayFailure(ctx, t, err)
}

func (f *relayChannel) ReplayReplies(ctx context.Context, t oi.RelayTarget, child, q string, through uint32) (oi.RelayReplyPage, error) {
	ctx = withTurnAuthCache(ctx, f.authCache, false)
	n, err := f.native(ctx, t)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	result, err := n.ReplayReplies(ctx, t, child, q, through)
	return result, f.noteRelayFailure(ctx, t, err)
}

// LoadRelayBatch loads only the fixed assignment for this parent.
func (f *relayChannel) LoadRelayBatch(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (oi.RelayBatchInput, error) {
	if !f.valid(tenant, o, original) || f.recheck(ctx) != nil {
		return oi.RelayBatchInput{}, oi.ErrRelayDenied
	}
	return oi.RelayBatchInput{Parent: oi.RelayBatchParent(tenant, o, original), Products: slices.Clone(f.products)}, nil
}

func (f *relayChannel) ReadRelayLocal(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (string, error) {
	if !f.valid(tenant, o, original) || f.in.Local == nil || f.recheck(ctx) != nil {
		return "", oi.ErrRelayDenied
	}
	return f.in.Local(ctx)
}

func (f *relayChannel) CheckRelaySummary(ctx context.Context, tenant uint64, o oi.RelayOrigin, original, text string) error {
	if !f.valid(tenant, o, original) || !oi.ValidRelayAnswerText(text) || f.recheck(ctx) != nil {
		return oi.ErrRelayDenied
	}
	return nil
}

func (f *relayChannel) ReplyRelayOrigin(ctx context.Context, tenant uint64, o oi.RelayOrigin, original, key, text string) (string, error) {
	readCtx := withTurnAuthCache(ctx, f.authCache, false)
	if key == "" || len(f.selected) == 0 || f.CheckRelaySummary(readCtx, tenant, o, original, text) != nil {
		return "", oi.ErrRelayDenied
	}
	if err := f.checkRelayDeliveryControl(readCtx); err != nil {
		return "", err
	}
	// Perform one fresh origin verification and one fresh target membership
	// check per unique (account, group) in this atomic delivery step.
	refreshedGroups := make(map[string]bool, len(f.selected))
	for i, target := range f.selected {
		groupKey := target.AccountID + "\x00" + target.GroupID
		var checkCtx context.Context
		switch {
		case i == 0:
			checkCtx = withTurnAuthCache(ctx, f.authCache, true)
			refreshedGroups[groupKey] = true
		case !refreshedGroups[groupKey]:
			checkCtx = withFreshTargetOnly(ctx, f.authCache)
			refreshedGroups[groupKey] = true
		default:
			checkCtx = readCtx
		}
		if err := f.CheckRelayOrigin(checkCtx, target, o); err != nil {
			return "", err
		}
	}
	// A single key spans every plan for the original message. An unknown
	// platform result must not be retried as a normal inbox reply.
	target := f.selected[0]
	prior, _, fresh, err := f.claims.Claim(readCtx, target, "answer", key, "")
	if err != nil || !fresh {
		return prior, err
	}
	if err := f.verifyExpertAccess(readCtx, target); err != nil {
		return "", err
	}
	if err := f.checkRelayDeliveryControl(readCtx); err != nil {
		return "", err
	}
	send, id := relayReceiptContext(readCtx)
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

func toIMRelayTarget(t oi.RelayTarget) im.OctoRelayTarget {
	return im.OctoRelayTarget{
		TenantID:           t.TenantID,
		ID:                 t.ID,
		AccountID:          t.AccountID,
		GroupID:            t.GroupID,
		BotUID:             t.BotUID,
		ConnectionRevision: t.ConnectionRevision,
		Enabled:            t.Enabled,
		Revision:           t.Revision,
	}
}

func toOIRelayTarget(t im.OctoRelayTarget) oi.RelayTarget {
	return oi.RelayTarget{
		TenantID:           t.TenantID,
		ID:                 t.ID,
		AccountID:          t.AccountID,
		GroupID:            t.GroupID,
		BotUID:             t.BotUID,
		ConnectionRevision: t.ConnectionRevision,
		Enabled:            t.Enabled,
		Revision:           t.Revision,
	}
}

func toIMRelayTargetMap(in map[string]oi.RelayTarget) map[string]im.OctoRelayTarget {
	out := make(map[string]im.OctoRelayTarget, len(in))
	for k, v := range in {
		out[k] = toIMRelayTarget(v)
	}
	return out
}
