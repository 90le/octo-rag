package octo

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm/clause"
)

// HasExternalWait identifies an external wait on a reclaimed inbox item.
// It cannot resume through an internal wait_agent snapshot.
func (a *Adapter) HasExternalWait(msg *im.IncomingMessage) bool {
	return msg != nil && msg.Extra[teamEpochKey] != "" && msg.Extra[relayWindowKey] != ""
}

// ExternalWaitStopped exposes only the persisted explicit-stop terminal for
// channel recovery. The recovered turn must close as finished/no-reply rather
// than being misreported as an interrupted failure.
func (a *Adapter) ExternalWaitStopped(msg *im.IncomingMessage) bool {
	if !a.HasExternalWait(msg) {
		return false
	}
	w, ok := readRelayWindow(msg.Extra[relayWindowKey])
	return ok && w.Choice == "stop"
}

func (a *Adapter) validExternalWait(in relayInput, prior relayClaim, w relayWindow) bool {
	return w.Owner == in.WaitOwner && w.Plan == prior.Child &&
		strings.HasPrefix(prior.Child, "lead:") && a.productExecutor != nil &&
		(in.recoverMode || in.Discover != nil) && in.Collect == nil && in.Fixed == nil && len(in.Assignments) == 0
}

func (a *Adapter) canResumeExternal(in relayInput, prior relayClaim) bool {
	w, ok := readRelayWindow(in.Message.Extra[relayWindowKey])
	if !ok || !a.validExternalWait(in, prior, w) || w.Choice == "stop" {
		return false
	}
	// An explicit "先答" (answer) is a durable terminal choice. Recovery must
	// reach the gap/ready-result delivery path even after the observer window
	// and per-request waits have expired.
	if w.Choice == "answer" {
		return true
	}
	return !w.Closed && (w.PerRequest || time.Now().Before(w.HardBy))
}

type relayDropBuckets struct {
	sameGroup      atomic.Int32
	grantExpired   atomic.Int32
	cooldown       atomic.Int32
	cardInvalid    atomic.Int32
	originFailed   atomic.Int32
	policyDisabled atomic.Int32
}

func (b *relayDropBuckets) total() int32 {
	return b.sameGroup.Load() + b.grantExpired.Load() + b.cooldown.Load() +
		b.cardInvalid.Load() + b.originFailed.Load() + b.policyDisabled.Load()
}

func (b *relayDropBuckets) warn(ctx context.Context, stage, strategy string, candidates, delivered int) {
	if b.total() == 0 {
		return
	}
	logger.Warnf(ctx,
		"[Relay] %s skipped/dropped targets (strategy=%s candidates=%d delivered=%d same_group=%d grant_expired=%d cooldown=%d card_invalid=%d origin_failed=%d policy_disabled=%d)",
		stage, strategy, candidates, delivered,
		b.sameGroup.Load(), b.grantExpired.Load(), b.cooldown.Load(),
		b.cardInvalid.Load(), b.originFailed.Load(), b.policyDisabled.Load(),
	)
}

func discoveryCardName(summary string) string {
	trimmed := strings.TrimSpace(summary)
	if trimmed == "" {
		return ""
	}
	var card oi.RelayCandidateCard
	if json.Unmarshal([]byte(trimmed), &card) == nil {
		return strings.TrimSpace(card.Name)
	}
	if strings.HasPrefix(trimmed, "{") {
		return ""
	}
	return trimmed
}

var _ im.ProductRelay = (*Adapter)(nil)

// DiscoverCapabilities performs read-only capability discovery for an
// authenticated IM turn. Never initiates an external question or leaks
// unauthorized targets.
func (a *Adapter) DiscoverCapabilities(ctx context.Context, req im.ProductDiscoverRequest) (im.ProductDiscoveryResult, error) {
	var empty im.ProductDiscoveryResult
	if a.db == nil || a.api == nil || req.Message == nil || req.Channel == nil || req.Scope == nil ||
		req.Recheck == nil || req.TenantID != a.tenantID || req.ChannelID != a.channelID || req.AgentID != req.Channel.AgentID || req.AccountID != req.Scope.AccountID {
		return empty, nil
	}
	hasAttachment := im.OctoMessageHasAttachment(req.Message)
	hasExplicitText := im.OctoMessageHasExplicitText(req.Message)
	if hasAttachment && !hasExplicitText {
		return empty, nil
	}
	if req.Message.ChatType != im.ChatTypeGroup {
		access, _ := oi.NewStore(a.db).ResolveExternalAccess(ctx, oi.ExternalAccessRequest{
			TenantID:        req.TenantID,
			ChannelID:       req.ChannelID,
			AgentID:         req.AgentID,
			ScopeID:         req.ScopeID,
			DM:              true,
			AllowDM:         req.AllowDM,
			HasAttachment:   hasAttachment,
			HasExplicitText: hasExplicitText,
			SkipTargetScan:  true,
		})
		if !access.Enabled {
			var b relayDropBuckets
			b.policyDisabled.Add(1)
			b.warn(ctx, "dm_gate", access.Strategy, 0, 0)
			return empty, nil
		}
	}
	textOnly := (hasAttachment && hasExplicitText) || req.TextOnlyMode || req.AttachmentsStripped
	db := a.db.WithContext(ctx)
	var prior relayClaim
	receiptQuery := db.Model(&relayClaim{}).Where("tenant_id = ? AND kind = 'plan' AND request_key = ?", a.tenantID,
		relayKey(req.ChannelID, req.Message.MessageID)).Limit(1).Find(&prior)
	if err := receiptQuery.Error; err != nil {
		if relaySchemaAbsent(err) {
			return empty, nil
		}
		return empty, err
	}
	if receiptQuery.RowsAffected != 0 || req.Message.Extra[teamEpochKey] != "" {
		return empty, oi.ErrRelayDenied
	}
	if !req.AllowsProductInquiry() {
		return empty, nil
	}
	if req.UseFixedTeam != nil && req.UseFixedTeam(ctx) {
		return empty, nil
	}
	var enabled int64
	if err := db.Model(&oi.RelayTarget{}).Where("tenant_id = ? AND enabled = ?", a.tenantID, true).Count(&enabled).Error; err != nil || enabled == 0 {
		return empty, nil
	}
	var receipt Inbox
	if err := a.inboxQuery(ctx, req.Message.MessageID).Take(&receipt).Error; err != nil || receipt.State != "processing" {
		return empty, oi.ErrRelayDenied
	}
	if receipt.CreatedAt.IsZero() {
		return empty, nil
	}
	o := oi.RelayOrigin{ChannelID: a.channelID, ScopeID: req.ScopeID, SessionID: req.SessionID, UserID: req.Message.UserID, Generation: receipt.CreatedAt.UnixNano()}
	cache := newTurnAuthCache()
	ctx = withTurnAuthCache(ctx, cache, false)
	in := relayInput{ProductRelayTurnBase: req.ProductRelayTurnBase}
	f := &relayChannel{
		healthOwner:  uuid.NewString(),
		healthSeen:   &sync.Map{},
		settledSyncs: newSettledSyncCache(),
		relaySource:  &relaySource{source: a, channel: req.Channel, msg: req.Message, scope: req.Scope, origin: o, original: req.Message.MessageID, authCache: cache},
		in:           in,
		discover:     true,
		claims:       relayClaims{a.db},
		store:        oi.NewStore(a.db),
	}
	if !f.consultationEnabled(ctx) {
		return empty, nil
	}
	original, role, err := f.inspect(ctx)
	if err != nil {
		if errors.Is(err, oi.ErrRelayUnsafeText) {
			logger.Warnf(ctx, "[Relay] discovery blocked before target scan (stage=inspect reason=unsafe_text)")
			return im.ProductDiscoveryResult{
				BlockedReason:  agenttools.ReasonPolicyDisabled,
				BlockedFixPath: "检测到消息中包含敏感凭据或受限控制标记，外部转询已拦截；请移除密钥、Token 或控制标记后重试。",
			}, nil
		}
		logger.Warnf(ctx, "[Relay] discovery inspect failed (stage=inspect reason=inspect_denied)")
		return empty, nil
	}
	permit, strategy, err := f.store.ExpertRestrictions(ctx, a.tenantID, req.AgentID, o.ScopeID)
	if err != nil || strategy == "local_only" {
		return empty, nil
	}
	f.strategy = strategy
	if _, err := f.LoadRelayInput(ctx, a.tenantID, o, f.original); err != nil {
		return empty, nil
	}
	var blocked []string
	var discoveryBuckets relayDropBuckets
	f.candidates, blocked, err = f.store.ExpertBindingsWithBlocked(ctx, a.tenantID, o.ScopeID, role, permit, original)
	if len(blocked) > 0 && err == nil {
		discoveryBuckets.policyDisabled.Add(int32(len(blocked)))
		logger.Infof(ctx, "[Relay] isolated %d restricted target(s); continuing with %d authorized target(s)", len(blocked), len(f.candidates))
	}
	if err != nil || len(f.candidates) == 0 {
		if err == nil {
			discoveryBuckets.warn(ctx, "discovery", strategy, len(blocked), 0)
		}
		return empty, nil
	}
	// No model, local retrieval, plan, thread or external question in discovery.
	// Cards describe authorized responsibilities, never network destinations.
	var cardsMu sync.Mutex
	var cards []im.ProductCapability
	var unavailable []im.UnavailableProductMember
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(5)
	originGroup := req.Message.Extra["octo_group_id"]
	for _, target := range f.candidates {
		if target.GroupID == originGroup {
			discoveryBuckets.sameGroup.Add(1)
			continue
		}
		t := target
		eg.Go(func() error {
			if f.recheck(egCtx) != nil || f.candidates[t.ID] != t || f.verifyExpertAccess(egCtx, t) != nil {
				discoveryBuckets.policyDisabled.Add(1)
				return nil
			}
			if err := f.CheckRelayOrigin(egCtx, t, o); err != nil {
				if errors.Is(err, oi.ErrRelayRevoked) {
					discoveryBuckets.grantExpired.Add(1)
				} else {
					discoveryBuckets.originFailed.Add(1)
				}
				return nil
			}
			summary, e := f.store.RelayCapabilitySummary(egCtx, t, strategy, original)
			if e != nil || summary == "" {
				discoveryBuckets.cardInvalid.Add(1)
				return nil
			}
			cardName := discoveryCardName(summary)
			if cardName == "" {
				discoveryBuckets.cardInvalid.Add(1)
				return nil
			}
			cooling, retryAfterS, e := (relayHealth{f.claims, t, f.healthOwner, f.healthSeen}).remainingCooldown(egCtx, time.Now())
			if e != nil || cooling {
				discoveryBuckets.cooldown.Add(1)
				if e == nil && cooling {
					cardsMu.Lock()
					unavailable = append(unavailable, im.UnavailableProductMember{
						Name:        cardName,
						Status:      "cooldown",
						RetryAfterS: retryAfterS,
					})
					cardsMu.Unlock()
				}
				return nil
			}
			if textOnly && strings.HasPrefix(strings.TrimSpace(summary), "{") {
				var cardObj map[string]any
				if json.Unmarshal([]byte(summary), &cardObj) == nil {
					cardObj["text_only_mode"] = true
					cardObj["attachments_stripped"] = true
					if raw, marshalErr := json.Marshal(cardObj); marshalErr == nil {
						summary = string(raw)
					}
				}
			}
			cardsMu.Lock()
			cards = append(cards, im.ProductCapability{
				Summary: summary,
				Target:  toIMRelayTarget(t),
			})
			cardsMu.Unlock()
			return nil
		})
	}
	_ = eg.Wait()
	if len(cards) > 0 || len(unavailable) > 0 {
		if recheckErr := f.recheck(ctx); recheckErr != nil {
			discoveryBuckets.originFailed.Add(int32(len(cards) + len(unavailable)))
			cards = nil
			unavailable = nil
		} else {
			slices.SortFunc(cards, func(a, b im.ProductCapability) int {
				if cmp := strings.Compare(a.Summary, b.Summary); cmp != 0 {
					return cmp
				}
				return strings.Compare(a.Target.ID, b.Target.ID)
			})
			for i := range cards {
				cards[i].Ref = "ext_" + strconv.Itoa(i+1)
			}
			slices.SortFunc(unavailable, func(a, b im.UnavailableProductMember) int {
				if cmp := strings.Compare(a.Name, b.Name); cmp != 0 {
					return cmp
				}
				if a.RetryAfterS < b.RetryAfterS {
					return -1
				}
				if a.RetryAfterS > b.RetryAfterS {
					return 1
				}
				return 0
			})
		}
	}
	discoveryBuckets.warn(ctx, "discovery", strategy, len(f.candidates)+len(blocked), len(cards))
	return im.ProductDiscoveryResult{Capabilities: cards, Unavailable: unavailable}, nil
}

// DispatchAssignments executes Lead-assigned or planner-routed external
// consultations for an authenticated IM turn.
func (a *Adapter) DispatchAssignments(ctx context.Context, req im.ProductDispatchRequest) (bool, error) {
	in := relayInput{
		ProductRelayTurnBase: req.ProductRelayTurnBase,
		ExternalSlots:        req.ExternalSlots,
		QuestionConfirmed:    req.QuestionConfirmed,
		RegisterFile:         req.RegisterFile,
		Track:                req.Track,
		Collect:              req.Collect,
		PriorTargets:         req.PriorTargets,
		Cite:                 req.Cite,
		Assignments:          req.Assignments,
		Review:               req.Review,
		Model:                req.Model,
		Local:                req.Local,
		LocalGap:             req.LocalGap,
		Reply:                req.Reply,
	}
	return a.runRelayDispatch(ctx, in)
}

// DispatchFixedSeat binds approved external seats for a fixed team.
func (a *Adapter) DispatchFixedSeat(ctx context.Context, req im.ProductFixedSeatRequest) (bool, error) {
	if req.Fixed == nil || len(req.Assignments) == 0 {
		return true, oi.ErrRelayDenied
	}
	in := relayInput{
		ProductRelayTurnBase: req.ProductRelayTurnBase,
		Fixed:                req.Fixed,
		Assignments:          req.Assignments,
		RegisterFile:         req.RegisterFile,
		Track:                req.Track,
		Cite:                 req.Cite,
		Local:                req.Local,
		LocalGap:             req.LocalGap,
		Reply:                func(context.Context, string) error { return im.ErrScopeDenied },
	}
	return a.runRelayDispatch(ctx, in)
}

// RecoverPendingTurn resumes or reconciles a previously claimed external
// relay turn without starting a new question.
func (a *Adapter) RecoverPendingTurn(ctx context.Context, req im.ProductRecoverRequest) (bool, string, error) {
	var deliveredText string
	in := relayInput{
		ProductRelayTurnBase: req.ProductRelayTurnBase,
		Model:                req.Model,
		Local:                req.Local,
		LocalGap:             req.LocalGap,
		recoverMode:          true,
	}
	if req.Reply != nil {
		in.Reply = func(send context.Context, text string) error {
			if err := req.Reply(send, text); err != nil {
				return err
			}
			deliveredText = text
			return nil
		}
	}
	handled, err := a.runRelayDispatch(ctx, in)
	return handled, deliveredText, err
}

func (a *Adapter) runRelayDispatch(ctx context.Context, in relayInput) (handled bool, resultErr error) {
	if a.db == nil || a.api == nil || in.Message == nil || in.Channel == nil || in.Scope == nil ||
		in.Recheck == nil || (in.Reply == nil && in.Collect == nil) || in.TenantID != a.tenantID || in.ChannelID != a.channelID || in.AgentID != in.Channel.AgentID || in.AccountID != in.Scope.AccountID {
		return false, nil
	}
	hasAttachment := im.OctoMessageHasAttachment(in.Message)
	hasExplicitText := im.OctoMessageHasExplicitText(in.Message)
	if hasAttachment && !hasExplicitText {
		return false, nil
	}
	if in.Message.ChatType != im.ChatTypeGroup {
		access, _ := oi.NewStore(a.db).ResolveExternalAccess(ctx, oi.ExternalAccessRequest{
			TenantID:        in.TenantID,
			ChannelID:       in.ChannelID,
			AgentID:         in.AgentID,
			ScopeID:         in.ScopeID,
			DM:              true,
			AllowDM:         in.AllowDM,
			HasAttachment:   hasAttachment,
			HasExplicitText: hasExplicitText,
			SkipTargetScan:  true,
		})
		if !access.Enabled {
			var b relayDropBuckets
			b.policyDisabled.Add(1)
			b.warn(ctx, "dm_gate", access.Strategy, 0, 0)
			return false, nil
		}
	}
	textOnly := (hasAttachment && hasExplicitText) || in.TextOnlyMode || in.AttachmentsStripped
	if textOnly {
		for _, choice := range in.Assignments {
			if choice.Intent == oi.RelayRequest {
				return true, oi.ErrRelayDenied
			}
		}
	}
	db := a.db.WithContext(ctx)
	// A restart can race with a pause or a role change. Once claimed, the
	// original receipt must never turn into an unrelated Agent execution.
	var prior relayClaim
	receiptQuery := db.Model(&relayClaim{}).Where("tenant_id = ? AND kind = 'plan' AND request_key = ?", a.tenantID,
		relayKey(in.ChannelID, in.Message.MessageID)).Limit(1).Find(&prior)
	claimed := receiptQuery.RowsAffected
	if err := receiptQuery.Error; err != nil {
		if relaySchemaAbsent(err) {
			return false, nil
		}
		return true, err
	}
	if in.recoverMode && claimed == 0 {
		return true, oi.ErrRelayDenied
	}
	if in.Message.Extra[teamEpochKey] != "" {
		window, valid := readRelayWindow(in.Message.Extra[relayWindowKey])
		if !valid {
			return true, oi.ErrRelayDenied
		}
		if window.Choice == "stop" {
			if !a.validExternalWait(in, prior, window) {
				return true, oi.ErrRelayDenied
			}
			done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			a.finishNoReply(done, in.Message)
			return true, nil
		}
		if !a.canResumeExternal(in, prior) {
			return true, oi.ErrRelayDenied
		}
	}
	// Only the same live fixed parent may add a new seat. Its original
	// receipt stays fenced against every other parent and legacy replay.
	if claimed != 0 && strings.HasPrefix(prior.Child, "fixed:") {
		if in.Fixed == nil || in.recoverMode || prior.Child != fixedParentKey(in.Fixed) {
			return true, oi.ErrRelayDenied
		}
		claimed = 0
	}
	recoverLead := claimed != 0 && strings.HasPrefix(prior.Child, "lead:")
	maxBatch, maxTurnCalls := in.ExternalPolicyLimits()
	total, _ := im.ExternalTurnBudget(in.MaxIterations, maxTurnCalls)
	if in.Fixed == nil && (len(in.Assignments) > maxBatch || len(in.Assignments) > total) {
		return true, oi.ErrRelayDenied
	}
	additional := in.Collect != nil
	if additional {
		if !recoverLead || in.Fixed != nil || in.recoverMode ||
			len(in.Assignments) < 1 || len(in.Assignments) > maxBatch ||
			len(in.PriorTargets) < 1 || len(in.PriorTargets)+len(in.Assignments) > total {
			return true, oi.ErrRelayDenied
		}
		if len(in.Assignments) > 1 {
			for _, choice := range in.Assignments {
				if choice.ContinueTopic || choice.Intent == oi.RelayRequest {
					return true, oi.ErrRelayDenied
				}
			}
		}
		recoverLead = false
	} else if len(in.PriorTargets) > 0 {
		return true, oi.ErrRelayDenied
	}
	if claimed != 0 {
		// A Lead's interrupted receipt is not a legacy relay. Never invoke a
		// fresh decision model or emit a second reply on this replay.
		if recoverLead && (!in.recoverMode || in.Fixed != nil || len(in.Assignments) != 0) {
			return true, oi.ErrRelayDenied
		}
		defer func() {
			if !handled {
				handled, resultErr = true, oi.ErrRelayDenied
			}
		}()
	}
	// Check the whole turn before resolving a quoted follow-up.
	// Previously claimed questions must still fail closed on replay.
	if !in.AllowsProductInquiry() {
		return false, nil
	}
	if !additional && len(in.Assignments) > 0 && (claimed != 0 || in.recoverMode || (in.Fixed == nil && in.Review == nil)) {
		return true, oi.ErrRelayDenied
	}
	if in.Fixed != nil && (claimed != 0 || len(in.Assignments) == 0) {
		return true, oi.ErrRelayDenied
	}
	if in.Fixed == nil && claimed == 0 && in.UseFixedTeam != nil && in.UseFixedTeam(ctx) {
		// The admitted team owns this receipt. Do not answer or send a
		// product question before the coordinator has selected a seat.
		return false, nil
	}
	var enabled int64
	if err := db.Model(&oi.RelayTarget{}).Where("tenant_id = ? AND enabled = ?", a.tenantID, true).Count(&enabled).Error; err != nil || enabled == 0 {
		return false, nil
	}
	var receipt Inbox
	if err := a.inboxQuery(ctx, in.Message.MessageID).Take(&receipt).Error; err != nil || receipt.State != "processing" {
		return true, oi.ErrRelayDenied
	}
	if receipt.CreatedAt.IsZero() {
		return false, nil
	}
	o := oi.RelayOrigin{ChannelID: a.channelID, ScopeID: in.ScopeID, SessionID: in.SessionID, UserID: in.Message.UserID, Generation: receipt.CreatedAt.UnixNano()}
	cache := newTurnAuthCache()
	ctx = withTurnAuthCache(ctx, cache, false)
	f := &relayChannel{healthOwner: uuid.NewString(), healthSeen: &sync.Map{}, settledSyncs: newSettledSyncCache(), relaySource: &relaySource{source: a, channel: in.Channel, msg: in.Message, scope: in.Scope, origin: o, original: in.Message.MessageID, authCache: cache}, in: in, claims: relayClaims{a.db}, store: oi.NewStore(a.db)}
	if !f.consultationEnabled(ctx) {
		return false, nil
	}
	// Pin one bounded decision cache to the receipt. Missing models fail
	// closed inside the planner and cannot reactivate legacy rule dispatch.
	if !recoverLead && len(in.Assignments) == 0 {
		f.planner = oi.NewRelayPlanner(in.Model)
	}
	original, role, err := f.inspect(ctx)
	if err != nil {
		if errors.Is(err, oi.ErrRelayUnsafeText) {
			logger.Warnf(ctx, "[Relay] dispatch blocked before target scan (stage=inspect reason=unsafe_text)")
		}
		return false, nil
	}
	permit, strategy, err := f.store.ExpertRestrictions(ctx, a.tenantID, in.AgentID, o.ScopeID)
	if err != nil || strategy == "local_only" {
		return false, nil
	}
	f.strategy = strategy
	input, err := f.LoadRelayInput(ctx, a.tenantID, o, f.original)
	if err != nil {
		return false, nil
	}
	f.candidates, _, err = f.store.ExpertBindingsWithBlocked(ctx, a.tenantID, o.ScopeID, role, permit, original)
	if err == nil && in.Fixed != nil {
		imTargets := toIMRelayTargetMap(f.candidates)
		in.Fixed.Filter(imTargets)
		for id := range f.candidates {
			if _, ok := imTargets[id]; !ok {
				delete(f.candidates, id)
			}
		}
	}
	if err != nil || len(f.candidates) == 0 {
		return false, nil
	}
	if recoverLead {
		var snapshot relayClaim
		if db.Where("tenant_id=? AND kind='lead_members' AND request_key=?", a.tenantID, prior.RequestKey).Limit(1).Find(&snapshot).Error != nil {
			return true, oi.ErrRelayDenied
		}
		if snapshot.Seq > 1 {
			return true, f.recoverMembers(ctx, prior, snapshot, original)
		}
		target, ok := f.candidates[prior.TargetID]
		if !ok || target.Revision != prior.Revision || f.recheck(ctx) != nil {
			return true, oi.ErrRelayDenied
		}
		turns, e := f.store.ExistingRelayTurns(ctx, a.tenantID, o, f.original)
		if e != nil || len(turns) != 1 || turns[0].QuestionID == "" || turns[0].ReceiptID != "" ||
			(turns[0].State != "ready" && turns[0].State != "waiting") {
			return true, oi.ErrRelayDenied
		}
		if turns[0].State != "ready" && turns[0].Expired(time.Now()) {
			// A durable explicit answer survives both the observer window and
			// the request timer. Recovery must deliver only verified ready
			// evidence or the single gap, never re-ask or fail the receipt.
			control, _, present, controlErr := f.persistedRelayControl(ctx)
			if controlErr != nil || !present || control.Choice != "answer" {
				return true, oi.ErrRelayDenied
			}
		}
		question, valid := previousLeadQuestion(original, prior.Child)
		if !valid {
			question, valid = f.readDelegatedQuestion(ctx, target, turns[0], original, prior.Child)
			if !valid {
				return true, oi.ErrRelayDenied
			}
		}
		f.recoverTurn = turns[0].ID
		if turns[0].WaitSeconds == 0 {
			// A turn persisted before confirmed-send timing keeps its original
			// absolute deadline and never starts a new per-request clock.
			f.wait = 0
			if turns[0].Deadline > 0 {
				f.hard = time.Unix(turns[0].Deadline, 0).UTC()
			}
		} else {
			f.wait = time.Duration(turns[0].WaitSeconds) * time.Second
			if turns[0].Deadline > 0 {
				f.hard = time.Unix(turns[0].Deadline, 0).UTC()
			}
		}
		in.Assignments = []im.ProductAssignment{{Target: toIMRelayTarget(target), Question: question}}
		if strings.HasPrefix(snapshot.Child, "request:") {
			if approved, ok := oi.AuthorizeLeadRelay(original, question, oi.RelayRequest, original); !ok || approved != question {
				return true, oi.ErrRelayDenied
			}
			in.Assignments[0].Intent, in.Assignments[0].Authorization = oi.RelayRequest, original
		}
		f.in.Assignments = in.Assignments
		input, err = f.LoadRelayInput(ctx, a.tenantID, o, f.original)
		if err != nil {
			return true, oi.ErrRelayDenied
		}
	}
	for _, choice := range in.Assignments {
		if f.candidates[choice.Target.ID] != toOIRelayTarget(choice.Target) {
			var b relayDropBuckets
			b.policyDisabled.Add(1)
			b.warn(ctx, "dispatch", strategy, len(in.Assignments), 0)
			return true, oi.ErrRelayDenied
		}
	}
	if strategy == "local_first" {
		local, e := f.ReadRelayLocal(types.WithRequireCompleteRetrieval(ctx), a.tenantID, o, f.original)
		if e != nil || (local != "" && !f.allowLocalGap(ctx)) {
			return false, nil
		}
		f.localMiss = true
		input.LocalInsufficient = true
	}
	if additional {
		return true, f.collectAdditional(ctx, prior)
	}
	newTopic := len(in.Assignments) == 0 && (strings.Contains(original, "新话题") || strings.Contains(original, "重新开始"))
	if len(in.Assignments) == 1 && in.Assignments[0].Intent == oi.RelayRequest {
		newTopic = true
	}
	// A newly delegated task cannot be blocked by legacy follow-up phrasing.
	// Context is opt-in and cannot change the authorized recipient.
	continuing := len(in.Assignments) == 1 && in.Assignments[0].ContinueTopic
	legacyContinuation := len(in.Assignments) == 0 && oi.IsRelayContinuation(input.Question)
	if !newTopic && (in.Message.Quote != nil || continuing || legacyContinuation) {
		selected := ""
		if len(in.Assignments) == 1 {
			selected = in.Assignments[0].Target.ID
		}
		if err := f.continueTopic(ctx, receipt.CreatedAt, selected); err != nil {
			return false, nil
		}
		o = f.origin
		input.Origin, input.FollowupTurnID, input.FollowupGeneration = o, f.followup, f.previousGeneration
	}
	if len(in.Assignments) == 0 && textOnly && oi.RelayQuestionIntent(input.Question) == oi.RelayRequest {
		return false, nil
	}
	s := f.store.Relay(f)
	d, err := s.Route(ctx, a.tenantID, input)
	if err == nil && d.Reason == "cooldown" && claimed == 0 && f.recheck(ctx) == nil {
		if in.Fixed != nil {
			return true, oi.ErrRelayDenied
		}
		return true, in.Reply(ctx, "指定的产品助手暂时无法连接，请稍后再试。")
	}
	if err != nil || d.Action == "local" {
		return false, nil
	}
	if d.Action == "clarify" && d.Reason != "compare" && d.Reason != "mixed_question" {
		if claimed != 0 || f.recheck(ctx) != nil {
			return true, oi.ErrRelayDenied
		}
		return true, in.Reply(ctx, "请补充产品名称或业务场景，方便确认要核实的问题。")
	}
	// An external-only relay must not satisfy a mandatory internal review.
	// Let the main agent schedule that work; an existing claim cannot start
	// a second answer. Clarifications above need no internal assignment.
	if in.Fixed == nil && len(in.Assignments) == 0 && ((in.AgentPolicy != nil && in.AgentPolicy.Mode == types.CollaborationModeRequired) ||
		im.OctoTeamPolicyFor(in.Channel).Mode == types.CollaborationModeRequired) {
		return false, nil
	}
	if len(in.Assignments) == 0 && len(oi.ExpertComparison(input.Question)) == 2 && d.Action != "clarify" {
		// No partial forwarding when only one of two names was authorized.
		return false, nil
	}
	if d.Action == "local_first" {
		local, e := f.ReadRelayLocal(types.WithRequireCompleteRetrieval(ctx), a.tenantID, o, f.original)
		if e != nil || (local != "" && !f.allowLocalGap(ctx)) {
			return false, nil
		}
		f.localMiss = true
		input.LocalInsufficient = true
		d, err = s.Route(ctx, a.tenantID, input)
		if err != nil || d.Action != "product" {
			return false, nil
		}
	}
	// A freshly resolved, single-product question can resume the latest
	// uninterrupted session. Never infer a destination from the prior turn.
	if f.followup == "" && (d.Action == "product" || d.Action == "product_first") && !newTopic && (len(in.Assignments) == 1 || !strings.ContainsAny(input.Question, ";；\n")) {
		if err := f.continueTopic(ctx, receipt.CreatedAt, d.TargetID); err == nil {
			o = f.origin
			input.Origin, input.FollowupTurnID, input.FollowupGeneration = o, f.followup, f.previousGeneration
			next, e := s.Route(ctx, a.tenantID, input)
			if e != nil || next.TargetID != d.TargetID || next.Revision != d.Revision || next.Action != d.Action {
				return true, oi.ErrRelayDenied
			}
		} else {
			// Clear continuityBlocked on automatic continuation fallback failure
			// so the turn can cleanly start a fresh thread instead of poisoning
			// f.native.
			logger.Warnf(ctx, "[Relay] auto-continuation skipped for target %s; starting fresh thread", d.TargetID)
			f.continuityBlocked = false
		}
	}
	policy := im.OctoTeamPolicyFor(in.Channel)
	if d.Action == "clarify" && in.AgentPolicy != nil && in.AgentPolicy.Mode == types.CollaborationModeOff {
		// Only after a verified, independent external grant. Compare the
		// requested products concurrently without resolving any internal team.
		if policy.MaxConcurrency < maxBatch {
			policy.MaxConcurrency = min(maxBatch, types.MaxCollaborationConcurrency)
		}
		if in.AgentPolicy.TimeoutSeconds > 0 {
			if policy.TimeoutSeconds == 0 || in.AgentPolicy.TimeoutSeconds < policy.TimeoutSeconds {
				policy.TimeoutSeconds = in.AgentPolicy.TimeoutSeconds
			}
		}
	} else if d.Action == "joint" || d.Action == "clarify" {
		policy = in.JointPolicy()
		if policy.Mode == types.CollaborationModeOff {
			return false, nil
		}
	}
	// Separate clauses may include unrelated local material. They must all
	// resolve independently before any one product receives a question.
	if len(in.Assignments) == 0 && d.Action != "clarify" && d.Reason != "model_choice" && len(strings.FieldsFunc(input.Question, func(r rune) bool {
		return r == ';' || r == '；' || r == '\n'
	})) > 1 {
		if claimed != 0 {
			return true, oi.ErrRelayDenied
		}
		return true, in.Reply(ctx, "请每次只询问一个产品，或为每个产品分别写出完整问题。")
	}
	budget := policy.TimeoutSeconds
	if in.AgentPolicy != nil && in.AgentPolicy.TimeoutSeconds > 0 {
		if budget == 0 || in.AgentPolicy.TimeoutSeconds < budget {
			budget = in.AgentPolicy.TimeoutSeconds
		}
	}
	// This is the per-request external wait, never a root or batch deadline.
	// It starts only when each individual third-party send is confirmed.
	if budget <= 0 {
		budget = legacyRelayWaitSeconds
	}
	budget = min(budget, types.MaxCollaborationTimeoutSeconds)
	waitDuration := time.Duration(budget) * time.Second
	// A recovered turn keeps the timing policy persisted when it was admitted.
	// Legacy turns have WaitSeconds=0 and retain their absolute deadline.
	if f.recoverTurn != "" {
		if f.wait > 0 {
			waitDuration = f.wait
		} else {
			waitDuration = 0
		}
	}
	outer, hasOuter := ctx.Deadline()
	if hasOuter && !time.Now().Before(outer) {
		return true, context.DeadlineExceeded
	}
	// The card window is an observer projection. It never becomes the root or
	// member deadline and never cancels work when its soft cutoff is reached.
	uiLimit := time.Now().UTC().Add(legacyRelayWaitSeconds * time.Second)
	if waitDuration > 0 {
		uiLimit = time.Now().UTC().Add(waitDuration)
	} else if !f.hard.IsZero() {
		uiLimit = f.hard.UTC()
	}
	if hasOuter && outer.Before(uiLimit) {
		uiLimit = outer.UTC()
	}
	window, windowErr := relayWindowLimits(time.Now().UTC(), uiLimit)
	if windowErr != nil {
		return true, context.DeadlineExceeded
	}
	hard := f.hard
	if hard.IsZero() {
		if hasOuter {
			hard = outer
		}
	} else if hasOuter && outer.Before(hard) {
		hard = outer
	}
	f.wait, f.hard, f.uiDeadline = waitDuration, hard, window.HardBy
	switch d.Action {
	case "joint", "clarify":
		f.products, err = s.ProductParts(ctx, a.tenantID, input, d)
		if err != nil {
			if claimed != 0 {
				return true, oi.ErrRelayDenied
			}
			return true, in.Reply(ctx, "请按产品分别说明要核实的问题，每个产品单独写一句。")
		}
		for _, part := range f.products {
			selected, e := s.RoutePart(ctx, a.tenantID, input, part)
			if e != nil || !f.selectTarget(selected) {
				return true, oi.ErrRelayDenied
			}
		}
		if in.ExternalSlots > 0 {
			policy.MaxConcurrency = min(policy.MaxConcurrency, in.ExternalSlots)
		}
		ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{
			Mode: policy.Mode, MaxConcurrency: policy.MaxConcurrency, TimeoutSeconds: policy.TimeoutSeconds,
			ExternalMaxBatch: maxBatch, ExternalMaxTurnCalls: total,
		})
	case "product", "product_first":
		if !f.selectTarget(d) {
			return true, oi.ErrRelayDenied
		}
	default:
		return false, nil
	}
	if len(in.Assignments) > 0 {
		if len(f.selected) != len(in.Assignments) {
			return true, oi.ErrRelayDenied
		}
		for i, choice := range in.Assignments {
			if toOIRelayTarget(choice.Target) != f.selected[i] {
				return true, oi.ErrRelayDenied
			}
		}
	}
	if claimed == 0 {
		for _, target := range f.selected {
			health := relayHealth{f.claims, target, f.healthOwner, f.healthSeen}
			ok, e := health.available(ctx, time.Now(), false)
			if e != nil {
				var b relayDropBuckets
				b.cooldown.Add(1)
				b.warn(ctx, "dispatch", strategy, len(f.selected), 0)
				return true, e
			}
			if !ok {
				var b relayDropBuckets
				b.cooldown.Add(1)
				b.warn(ctx, "dispatch", strategy, len(f.selected), 0)
				if f.recheck(ctx) != nil || f.verifyExpertAccess(ctx, target) != nil {
					var pb relayDropBuckets
					pb.policyDisabled.Add(1)
					pb.warn(ctx, "dispatch", strategy, len(f.selected), 0)
					return true, oi.ErrRelayDenied
				}
				if in.Fixed != nil {
					return true, oi.ErrRelayDenied
				}
				return true, in.Reply(ctx, "指定的产品助手暂时无法连接，请稍后再试。")
			}
		}
	}
	if in.Fixed != nil {
		return true, f.bindFixedProducts(ctx, window.HardBy)
	}
	durable, err := f.pinPlan(ctx, hard, window.CollectBy)
	if err != nil {
		return true, err
	}
	if in.Progress != nil {
		in.Progress()
	}
	if len(f.products) > 0 {
		var batchWait oi.RelayBatchWait
		if len(in.Assignments) > 0 && in.Review != nil {
			initial, e := f.openRelayWindow(ctx, f.uiDeadline)
			if e != nil {
				return true, e
			}
			batchWait = f.batchWait(initial)
			s = f.store.Relay(waitingBatchChannel{f})
		}
		status, e := s.RunRelayBatchWithWaitPolicy(ctx, o, f.original, hard, waitDuration, batchWait)
		var notSent *oi.RelayNotSentError
		if errors.As(e, &notSent) && notSent.Control == "stop" {
			status, e = "cancelled", nil
		}
		if e == nil && status != "delivered" && status != "cancelled" {
			e = oi.ErrRelayDenied
		}
		return true, e
	}
	if durable {
		err = a.productExecutor.runSingle(ctx, f, hard)
		var notSent *oi.RelayNotSentError
		if errors.As(err, &notSent) && notSent.Control == "stop" {
			return true, nil
		}
		return true, err
	}
	err = f.single(ctx, s, hard, waitDuration)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		// Never overwrite a reply with an uncertain outcome. Use the same
		// single-use path and the original, still-authorized audience.
		if f.CheckRelayOrigin(ctx, f.selected[0], o) == nil {
			send, _ := relayReceiptContext(ctx)
			return true, in.Reply(send, "未能在时限内核实产品助手的完整答复，请稍后再试。")
		}
	}
	return true, err
}

// An older schema has no relay transport. Other storage errors must not
// bypass the persisted plan guard on an already accepted request.
func relaySchemaAbsent(err error) bool {
	var postgres interface{ SQLState() string }
	return errors.As(err, &postgres) && postgres.SQLState() == "42P01" ||
		strings.HasPrefix(err.Error(), "no such table: octo_relay_")
}

func (f *relayChannel) selectTarget(d oi.RelayDecision) bool {
	t, ok := f.candidates[d.TargetID]
	if !ok || t.Revision != d.Revision || !t.Enabled {
		return false
	}
	f.selected = append(f.selected, t)
	return true
}

// Reserve the whole selection before the first native write. A replay cannot
// silently switch from one product to another or fan out after a rule edit.
func (f *relayChannel) pinPlan(ctx context.Context, deadlines ...time.Time) (bool, error) {
	parts := []string{f.origin.UserID, f.origin.ScopeID, f.origin.SessionID, strconv.FormatInt(f.origin.Generation, 10), strconv.Itoa(len(f.products))}
	if f.followup != "" {
		parts = append(parts, f.followup, f.previousQuestion)
	}
	for _, t := range f.selected {
		parts = append(parts, t.ID, strconv.FormatInt(t.Revision, 10))
	}
	first := f.selected[0]
	row := relayClaim{TenantID: first.TenantID, Kind: "plan", RequestKey: relayKey(f.origin.ChannelID, f.original), TargetID: first.ID, Revision: first.Revision, Child: relayKey(parts...)}
	// An old in-flight request keeps its existing delivery owner. An older
	// process seeing a new plan cannot fall back to the legacy sender.
	legacy := row
	durable := f.source.productExecutor != nil && len(f.products) == 0
	if f.in.Fixed != nil {
		row.Child = fixedParentKey(f.in.Fixed)
		if row.Child == "" {
			return false, oi.ErrRelayDenied
		}
	} else if len(f.in.Assignments) > 0 {
		for _, part := range f.in.Assignments {
			row.Child = relayKey("lead", part.Question, row.Child)
		}
		row.Child = "lead:" + row.Child[:48]
		if len(f.in.Assignments) == 1 {
			// Rebuild may later need to prove the exact disclosed subquestion.
			q := strings.TrimSpace(f.in.Assignments[0].Question)
			row.Child += ":" + relayKey(q) + ":" + strconv.Itoa(len(q))
		}
	} else if durable {
		row.Child = relayKey("member", row.Child)
	}
	db := f.source.db.WithContext(ctx)
	if f.recoverTurn != "" {
		var current relayClaim
		if db.Where("tenant_id = ? AND kind = ? AND request_key = ?", row.TenantID, row.Kind, row.RequestKey).Take(&current).Error != nil || current != row {
			return false, oi.ErrRelayDenied
		}
		return durable, nil
	}
	if f.in.Fixed == nil && len(f.in.Assignments) > 0 && len(deadlines) > 0 {
		return durable, f.pinLeadMembers(ctx, row, deadlines[0], deadlines[1:]...)
	}
	result := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil || result.RowsAffected == 1 {
		return durable, result.Error
	}
	var stored relayClaim
	if db.Where("tenant_id = ? AND kind = ? AND request_key = ?", row.TenantID, row.Kind, row.RequestKey).Take(&stored).Error != nil {
		return false, oi.ErrRelayDenied
	}
	if f.in.Fixed != nil && stored.Child == row.Child {
		return false, nil
	}
	if f.in.Fixed != nil || len(f.in.Assignments) > 0 {
		return false, oi.ErrRelayDenied
	}
	if stored == legacy {
		return false, nil
	}
	if stored != row {
		return false, oi.ErrRelayDenied
	}
	return durable, nil
}

func (f *relayChannel) single(ctx context.Context, s *oi.RelayStore, hardDeadline time.Time, wait time.Duration) error {
	tenant, o := f.in.TenantID, f.origin
	existing, err := f.store.ExistingRelayTurns(ctx, tenant, o, f.original)
	if err != nil {
		return err
	}
	if f.recoverTurn != "" && (len(existing) != 1 || existing[0].ID != f.recoverTurn) {
		return oi.ErrRelayDenied
	}
	var step oi.SingleRelayStep
	switch len(existing) {
	case 0:
		if wait > 0 {
			step, err = s.StartSingleRelayWithWait(ctx, tenant, o, f.original, hardDeadline, wait)
		} else {
			step, err = s.StartSingleRelay(ctx, tenant, o, f.original, hardDeadline)
		}
	case 1:
		step, err = s.ResumeSingleRelay(ctx, tenant, o, existing[0].ID)
	default:
		return oi.ErrRelayDenied
	}
	delay := time.Second
	for err == nil {
		switch step.Status {
		case "delivered":
			return nil
		case "unknown":
			return ErrRelayWriteUnknown
		case "cancelled":
			return f.finishRelayNotSent(ctx)
		case "waiting", "unverified", "queued":
		case "timeout":
			return context.DeadlineExceeded
		default:
			return oi.ErrRelayDenied
		}
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(delay):
			delay = min(5*time.Second, delay*2)
			step, err = s.ResumeSingleRelay(ctx, tenant, o, step.TurnID)
		}
	}
	if errors.Is(err, oi.ErrRelayNotSent) {
		return f.finishRelayNotSent(ctx)
	}
	if step.TurnID != "" && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		stop, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		_ = s.Advance(stop, tenant, o, step.TurnID, "cancelled", "", 0)
	}
	return err
}

// A composed task cannot be recovered by slicing the employee's original.
// Read the authenticated outgoing message without another write. The sender,
// recipient, sequence and byte digest must all agree with the frozen plan.
// pinPlan subsequently checks the whole plan including the original scope.
func (f *relayChannel) readDelegatedQuestion(ctx context.Context, t oi.RelayTarget, turn oi.RelayTurn, original, proof string) (string, bool) {
	if turn.TenantID != t.TenantID || turn.OriginalID != f.original || len(strings.Split(proof, ":")) != 4 {
		return "", false
	}
	var thread struct{ SubareaID string }
	if f.source.db.WithContext(ctx).Table("octo_relay_threads").Select("subarea_id").
		Where("tenant_id=? AND id=? AND target_id=? AND target_revision=? AND group_id=?", t.TenantID, turn.ThreadID, t.ID, t.Revision, t.GroupID).
		Take(&thread).Error != nil || thread.SubareaID == "" {
		return "", false
	}
	n, err := f.native(ctx, t)
	if err != nil {
		return "", false
	}
	seq, err := n.startSeq(ctx, t, thread.SubareaID, turn.QuestionID)
	if err != nil || seq == 0 {
		return "", false
	}
	page, err := n.Adapter.ReadRelayPage(ctx, t.GroupID, thread.SubareaID, seq-1)
	if err != nil || len(page) == 0 {
		return "", false
	}
	m := page[0]
	if m.Seq != seq || m.ID != turn.QuestionID || m.SenderID != n.Adapter.uid || m.Type != 1 || !m.explicitMention || m.ambiguousRecipient || m.MentionUID != t.BotUID || m.QuoteID != "" {
		return "", false
	}
	text, ok := strings.CutPrefix(m.Text, "@"+t.BotUID+" ")
	if !ok {
		return "", false
	}
	// Older connections can add a fixed business context before the task.
	// Recover only the bytes whose digest matches, then reproduce the exact wire body.
	fields := strings.Split(proof, ":")
	length, err := strconv.Atoi(fields[3])
	if err != nil || length <= 0 || length > len(text) {
		return "", false
	}
	candidate := text[len(text)-length:]
	if relayKey(candidate) != fields[2] {
		return "", false
	}
	q, ok := oi.LeadRelayQuestion(original, candidate)
	if !ok || q != candidate {
		return "", false
	}
	expert, err := f.store.ExternalExpert(ctx, t)
	if err != nil {
		return "", false
	}
	prepared, err := expert.PrepareQuestion(q)
	if err != nil || prepared != text {
		return "", false
	}
	return q, true
}
