package im

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/relayplanner"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// ConfigureProductRelayModels is called once when the Octo extension is registered.
func (s *Service) ConfigureProductRelayModels(models interfaces.ModelService) {
	s.relayModels = models
}

// UnavailableProductMember reports a sanitized, non-dispatchable state
// (such as stepped cooldown) for an already-authorized external member.
// Never include internal IDs, BotUIDs, GroupIDs, AccountIDs, or callable refs.
type UnavailableProductMember struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	RetryAfterS int64  `json:"retry_after_s"`
}

// ProductDiscoveryResult carries authorized capability cards alongside any
// already-authorized targets currently in cooldown, or a sanitized block reason
// when discovery itself is intercepted before target selection.
type ProductDiscoveryResult struct {
	Capabilities   []ProductCapability
	Unavailable    []UnavailableProductMember
	BlockedReason  string
	BlockedFixPath string
}

// ProductRelayTurnBase carries the common turn identity, policy, and lifecycle
// callbacks shared across all 4 ProductRelay operations.
type ProductRelayTurnBase struct {
	TenantID                                          uint64
	ChannelID, AgentID, SessionID, AccountID, ScopeID string
	TurnRestrictions                                  types.TurnRestrictions
	MaxIterations                                     int
	AllowDM                                           bool
	TextOnlyMode                                      bool
	AttachmentsStripped                               bool
	Channel                                           *IMChannel
	Scope                                             *ExecutionScope
	Message                                           *IncomingMessage
	AgentPolicy                                       *types.CollaborationConfig
	ExpertPolicy                                      func() *types.CollaborationConfig
	Recheck                                           func(context.Context) error
	Progress                                          func()
	WaitOwner                                         string
	WaitProgress                                      func(ProductWaitProgress)
}

// JointPolicy never promotes an Agent or user opt-out to a required team.
// A product target's separate single-route grant is not a team grant.
func (b ProductRelayTurnBase) JointPolicy() OctoTeamPolicy {
	p := octoAgentPolicy(b.Channel, b.AgentPolicy)
	if b.Message == nil || turnRestrictions(imQuestionText(b.Message), b.TurnRestrictions).noInternal {
		p.Mode = types.CollaborationModeOff
	}
	if p.Mode != types.CollaborationModeOff && b.ExpertPolicy != nil {
		p = octoAgentPolicy(b.Channel, b.AgentPolicy, b.ExpertPolicy())
	}
	return p
}

// ExternalPolicyLimits returns the effective clamped (ExternalMaxBatch,
// ExternalMaxTurnCalls) for this relay turn without scanning expert catalogs.
func (b ProductRelayTurnBase) ExternalPolicyLimits() (maxBatch, maxTurnCalls int) {
	return ExternalPolicyLimits(b.Channel, b.AgentPolicy, b.MaxIterations)
}

// ProductDiscoverRequest performs read-only capability discovery for an
// authenticated IM turn without initiating any external question.
type ProductDiscoverRequest struct {
	ProductRelayTurnBase
	UseFixedTeam func(context.Context) bool
}

// ProductDispatchRequest executes Lead-assigned or planner-routed external
// consultations for an authenticated IM turn.
type ProductDispatchRequest struct {
	ProductRelayTurnBase
	ExternalSlots     int
	QuestionConfirmed func()
	RegisterFile      func(ExternalAgentFile) string
	Track             func(string, func(context.Context) error)
	Collect           func(string) error
	PriorTargets      []ProductAssignment
	Cite              func(string, string, string, func(context.Context) error, ...string) string
	Assignments       []ProductAssignment
	Review            func(context.Context, string) (string, error)
	Model             func(context.Context) (chat.Chat, error)
	Local             func(context.Context) (string, error)
	LocalGap          func(context.Context) bool
	Reply             func(context.Context, string) error
}

// ProductFixedSeatRequest binds approved external seats for a fixed team.
type ProductFixedSeatRequest struct {
	ProductRelayTurnBase
	Fixed        *FixedProductPlan
	Assignments  []ProductAssignment
	RegisterFile func(ExternalAgentFile) string
	Track        func(string, func(context.Context) error)
	Cite         func(string, string, string, func(context.Context) error, ...string) string
	Local        func(context.Context) (string, error)
	LocalGap     func(context.Context) bool
}

// ProductRecoverRequest resumes or reconciles a previously claimed external
// relay turn without starting a new question.
type ProductRecoverRequest struct {
	ProductRelayTurnBase
	Model    func(context.Context) (chat.Chat, error)
	Local    func(context.Context) (string, error)
	LocalGap func(context.Context) bool
	Reply    func(context.Context, string) error
}

// ProductRelay is optional. Decline before starting work to continue regular
// QA. Once claimed, a turn must not fall back to a second reply or Agent run.
type ProductRelay interface {
	DiscoverCapabilities(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error)
	DispatchAssignments(context.Context, ProductDispatchRequest) (handled bool, err error)
	DispatchFixedSeat(context.Context, ProductFixedSeatRequest) (handled bool, err error)
	RecoverPendingTurn(context.Context, ProductRecoverRequest) (handled bool, deliveredText string, err error)
}

// RelayAuthCacheCarrier marks a strongly-typed, adapter-owned turn-scoped
// auth cache token carried across internal/im's principal-bound recheck context
// boundary.
type RelayAuthCacheCarrier interface {
	IsRelayAuthCache()
}

// AuthWriteBoundaryCarrier is an optional extension of RelayAuthCacheCarrier
// enabling turn-wide auth caches to enforce fresh live verification at every
// write boundary while coalescing back-to-back checks within the same boundary.
type AuthWriteBoundaryCarrier interface {
	RelayAuthCacheCarrier
	WithWriteBoundary() RelayAuthCacheCarrier
	WithFreshAuth() RelayAuthCacheCarrier
	WithoutFreshAuth() RelayAuthCacheCarrier
}

// TurnAuthCacheProvider is optionally implemented by adapters that support a
// turn-scoped auth cache for ordinary QA and delivery turns.
type TurnAuthCacheProvider interface {
	NewTurnAuthCache(msg *IncomingMessage) RelayAuthCacheCarrier
}

func withFreshAuthContext(ctx context.Context) context.Context {
	carrier, ok := RelayAuthCacheFromContext(ctx)
	if !ok {
		return ctx
	}
	bc, ok := carrier.(AuthWriteBoundaryCarrier)
	if !ok {
		return ctx
	}
	return WithRelayAuthCache(ctx, bc.WithFreshAuth())
}

func withAuthWriteBoundary(ctx context.Context) context.Context {
	carrier, ok := RelayAuthCacheFromContext(ctx)
	if !ok {
		return ctx
	}
	bc, ok := carrier.(AuthWriteBoundaryCarrier)
	if !ok {
		return ctx
	}
	return WithRelayAuthCache(ctx, bc.WithWriteBoundary())
}

// WithRelayAuthCache attaches a typed, turn-scoped auth cache carrier to ctx.
// Security isolation is preserved because derived recheck contexts still take
// principal, tenant, session, and cancellation from the captured turn context.
func WithRelayAuthCache(ctx context.Context, cache RelayAuthCacheCarrier) context.Context {
	if ctx == nil || cache == nil {
		return ctx
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.relayAuthCache = cache
	})
}

// RelayAuthCacheFromContext returns the typed turn-scoped auth cache carrier
// attached by WithRelayAuthCache, if any.
func RelayAuthCacheFromContext(ctx context.Context) (RelayAuthCacheCarrier, bool) {
	st := imTurnStateFromContext(ctx)
	if st == nil || st.relayAuthCache == nil {
		return nil, false
	}
	return st.relayAuthCache, true
}

// OctoMessageHasAttachment reports whether an Octo message carries or quotes
// an attachment or non-text payload.
func OctoMessageHasAttachment(msg *IncomingMessage) bool {
	if msg == nil {
		return false
	}
	return msg.MessageType != MessageTypeText || msg.FileKey != "" || msg.FileName != "" || msg.FileSize != 0 ||
		(msg.Quote != nil && msg.Quote.FileKey != "") || msg.Extra["raw_msgtype"] != ""
}

// OctoMessageHasExplicitText reports whether an Octo message carries an
// explicit, non-synthetic human question suitable for text-only consultation.
func OctoMessageHasExplicitText(msg *IncomingMessage) bool {
	if msg == nil || msg.Extra["octo_card_event_key"] != "" || msg.Extra["raw_msgtype"] != "" {
		return false
	}
	if addressedQ, addressed := types.OctoAddressedQuestion(msg.Extra); addressed && strings.TrimSpace(addressedQ) == "" {
		return false
	}
	q := strings.TrimSpace(imQuestionText(msg))
	if q == "" || strings.TrimSpace(strings.ReplaceAll(q, "[图片]", "")) == "" {
		return false
	}
	if (msg.MessageType != MessageTypeText || msg.FileKey != "" || msg.FileName != "" || msg.FileSize != 0) && q == fileOnlyQAContent(msg.FileName) {
		return false
	}
	if msg.Quote != nil && msg.Quote.FileKey != "" && q == quotedFileOnlyQAContent(msg.Quote.FileName) {
		return false
	}
	if msg.ChatType == ChatTypeDirect && OctoMessageHasAttachment(msg) {
		if q == msg.FileName || q == msg.FileKey || (msg.Quote != nil &&
			(q == msg.Quote.FileName || q == msg.Quote.FileKey || q == strings.TrimSpace(msg.Quote.Content))) {
			return false
		}
		// A URL alone (including a list of attachment links) is not a caption.
		for _, part := range strings.Fields(strings.ToLower(strings.ReplaceAll(q, "[图片]", ""))) {
			if !strings.HasPrefix(part, "https://") && !strings.HasPrefix(part, "http://") && !strings.HasPrefix(part, "www.") {
				return true
			}
		}
		return false
	}
	return true
}

// productConsultationUnavailableReason returns a sanitized allowlisted reason
// code explaining why req.productCapabilities is empty for this turn.
func productConsultationUnavailableReason(req *qaRequest) (code, hint string) {
	if req == nil || req.adapter == nil || req.octoBinding == nil {
		return tools.ReasonNotIMChannel, "当前会话不是支持外部产品转询的 IM 渠道。"
	}
	if _, ok := req.adapter.(ProductRelay); !ok || !req.octoBinding.teamOrigin() {
		return tools.ReasonNotIMChannel, "当前会话不是支持外部产品转询的 IM 渠道。"
	}
	if req.teamFollowup != nil {
		return tools.ReasonTeamFollowupUnsupported, "团队追问轮次暂不支持发起新的外部产品转询。"
	}
	if req.sources != nil {
		if reason, fix := req.sources.discoveryBlocked(); reason != "" || fix != "" {
			if tools.IsAllowedConsultationReason(reason) {
				return reason, fix
			}
			if fix == "" {
				fix = "提问未通过外部转询前置安全校验，已拦截外部派发；请调整提问内容后重试。"
			}
			return tools.ReasonPreflightUnavailable, fix
		}
	}
	if code, hint, ok := octoRelayUnavailableReason(req); ok {
		return code, hint
	}
	return tools.ReasonNoAuthorizedTargets, "当前未发现可用于本轮转询的外部产品助手。"
}

func (s *Service) handleProductRelay(ctx context.Context, req *qaRequest) bool {
	if req != nil && req.msg != nil && req.msg.Extra["octo_team_epoch"] == "" {
		if checker, ok := req.adapter.(interface {
			HasEnabledRelayTargetsForAdapter(context.Context, Adapter) bool
		}); ok {
			if !checker.HasEnabledRelayTargetsForAdapter(ctx, req.adapter) {
				return false
			}
		}
	}
	return s.withProductRelayTurn(ctx, req, nil, func(relay ProductRelay, dispatch, _ context.Context, _ *productRelayTurn, base ProductRelayTurnBase) (bool, error) {
		discoverReq := ProductDiscoverRequest{ProductRelayTurnBase: base}
		if req.agent.IsAgentMode() {
			discoverReq.UseFixedTeam = func(check context.Context) bool {
				if octoAgentPolicy(base.Channel, base.AgentPolicy).Mode == types.CollaborationModeOff {
					return false
				}
				return s.useFixedTeam(check, req.octoBinding, base.Channel, base.AgentPolicy)
			}
		}
		res, err := relay.DiscoverCapabilities(dispatch, discoverReq)
		if err != nil {
			return false, err
		}
		if req.agent.IsAgentMode() && req.agent.Config.EntryEnabled() {
			req.productCapabilities = slices.Clone(res.Capabilities)
			req.productUnavailable = slices.Clone(res.Unavailable)
			if req.sources != nil && (strings.TrimSpace(res.BlockedReason) != "" || strings.TrimSpace(res.BlockedFixPath) != "") {
				req.sources.setDiscoveryBlocked(res.BlockedReason, res.BlockedFixPath)
			}
		}
		return false, nil
	})
}

func (s *Service) dispatchProductRelay(ctx context.Context, req *qaRequest, lead *leadConsultation) bool {
	if lead == nil {
		return false
	}
	return s.withProductRelayTurn(ctx, req, lead, func(relay ProductRelay, dispatch, _ context.Context, turn *productRelayTurn, base ProductRelayTurnBase) (bool, error) {
		dispatchReq := ProductDispatchRequest{
			ProductRelayTurnBase: base,
			ExternalSlots:        lead.slots,
			QuestionConfirmed:    func() { lead.confirmed.Add(1) },
			Cite:                 req.sources.register,
			RegisterFile:         req.sources.registerFile,
			Track:                req.sources.track,
			Review:               lead.review,
			Assignments:          lead.assignments,
			Reply:                turn.reply,
			Local:                turn.local,
			LocalGap:             turn.localGap,
			Model:                turn.model,
		}
		if lead.collect != nil {
			// The first worker alone owns the employee reply. Rechecks for
			// additional evidence live until that parent turn is closed.
			dispatchReq.Collect, dispatchReq.PriorTargets = lead.collect, lead.prior
			dispatchReq.Review = nil
			dispatchReq.Reply = func(context.Context, string) error { return ErrScopeDenied }
		}
		return relay.DispatchAssignments(dispatch, dispatchReq)
	})
}

func (s *Service) recoverProductRelay(ctx context.Context, req *qaRequest) (string, bool) {
	st := imTurnStateFromContext(ctx)
	if st == nil || st.resumingTeam == nil || st.resumingTeam(ctx) != nil {
		return "", true
	}
	var recovered string
	handled := s.withProductRelayTurn(ctx, req, nil, func(relay ProductRelay, dispatch, _ context.Context, turn *productRelayTurn, base ProductRelayTurnBase) (bool, error) {
		recoverReq := ProductRecoverRequest{
			ProductRelayTurnBase: base,
			Reply:                turn.reply,
			Model:                turn.model,
			Local:                turn.local,
			LocalGap:             turn.localGap,
		}
		okHandled, text, err := relay.RecoverPendingTurn(dispatch, recoverReq)
		if err == nil && text != "" {
			recovered = text
		}
		return okHandled, err
	})
	return recovered, handled
}

func (s *Service) withProductRelayTurn(
	ctx context.Context,
	req *qaRequest,
	lead *leadConsultation,
	fn func(relay ProductRelay, dispatch, turnCtx context.Context, turn *productRelayTurn, base ProductRelayTurnBase) (bool, error),
) bool {
	relay, ok := req.adapter.(ProductRelay)
	b := req.octoBinding
	if !ok || !b.teamOrigin() || b.msg.Extra["octo_card_event_key"] != "" || req.teamFollowup != nil ||
		strings.HasSuffix(b.msg.UserID, "_bot") ||
		req.scope == nil || len(req.scope.KnowledgeBaseIDs) == 0 || req.agent == nil {
		return false
	}
	hasAttachment := OctoMessageHasAttachment(&b.msg)
	hasExplicitText := OctoMessageHasExplicitText(&b.msg)
	if hasAttachment && !hasExplicitText {
		logger.Warnf(ctx, "[Relay] external relay skipped before dispatch (stage=attachment_gate same_group=0 grant_expired=0 cooldown=0 card_invalid=0 origin_failed=0 policy_disabled=1)")
		return false
	}
	if isOctoConfirmation(ctx) || octoSaveOnly(ctx, imQuestionText(&b.msg)) {
		return false
	}
	if ctx.Err() != nil || collaboration.FromContext(ctx) != nil || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM ||
		req.session == nil || req.session.ID != b.sessionID || req.session.TenantID != b.tenantID ||
		req.agent.ID != b.agentID || req.agent.TenantID != b.tenantID || req.channelID != b.channelID ||
		scopeFingerprint(req.scope) != b.scopeDigest || !types.HasIMKnowledgeScope(ctx) {
		return true
	}
	for _, kb := range req.scope.KnowledgeBaseIDs {
		if !types.IMKnowledgeScopeAllows(ctx, kb) {
			return true
		}
	}

	live, err := b.liveChannel(ctx)
	if err != nil {
		return true
	}
	policy := OctoTeamPolicyFor(live)
	allowDM := policy.AllowsDMExternalRelay()
	if b.msg.ChatType != ChatTypeGroup {
		decision, err := octoRelayAccessDecision(req, allowDM, true)
		if !allowDM || err != nil || !decision.Enabled {
			logger.Warnf(ctx, "[Relay] external relay skipped before dispatch (stage=dm_gate same_group=0 grant_expired=0 cooldown=0 card_invalid=0 origin_failed=0 policy_disabled=1)")
			return false
		}
	}
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	turn := &productRelayTurn{ctx: turnCtx, binding: b, req: req, cancel: cancel, policy: policy}
	scope := *req.scope
	scope.KnowledgeBaseIDs = slices.Clone(scope.KnowledgeBaseIDs)
	scope.ManageKnowledgeBaseIDs = slices.Clone(scope.ManageKnowledgeBaseIDs)
	scope.ReadIssueKnowledgeBaseIDs = slices.Clone(scope.ReadIssueKnowledgeBaseIDs)
	scope.ReadIssueScopeIDs = slices.Clone(scope.ReadIssueScopeIDs)
	if scope.TeamPolicy != nil {
		policy := *scope.TeamPolicy
		scope.TeamPolicy = &policy
	}
	textOnly := hasAttachment && hasExplicitText
	msg := cloneOctoIncoming(&b.msg)
	msg.executionScope = &scope
	if textOnly {
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra["octo_relay_text_only"] = "true"
		msg.Extra["octo_relay_attachments_stripped"] = "true"
	}
	base := ProductRelayTurnBase{
		MaxIterations:       req.agent.Config.MaxIterations,
		AllowDM:             allowDM,
		TextOnlyMode:        textOnly,
		AttachmentsStripped: textOnly,
		TenantID:            b.tenantID, ChannelID: b.channelID, AgentID: b.agentID, SessionID: b.sessionID,
		ScopeID: b.scopeID, AccountID: b.accountID, Channel: live, Scope: &scope, Message: &msg,
		AgentPolicy: req.agent.Config.Collaboration.Clone(),
		WaitOwner:   b.ownerDigest(), WaitProgress: turn.reportWait,
		Recheck: turn.recheck, Progress: func() { turn.report("relay") },
	}
	if lead != nil {
		turn.lead = lead
		if lead.textOnly {
			base.TextOnlyMode = true
			base.AttachmentsStripped = true
		}
		if st := imTurnStateFromContext(ctx); st != nil {
			turn.progress, _ = st.processingProgress.(ProcessingProgress)
		}
		if lead.collect != nil {
			turn.ctx = ctx
		}
	}
	if base.AgentPolicy != nil {
		if base.AgentPolicy.Validate() != nil {
			base.AgentPolicy.Mode = types.CollaborationModeOff
		}
		base.AgentPolicy.Members = nil
	}
	if req.agent.IsAgentMode() {
		resolve := b.expertResolver(req, live, imQuestionText(&b.msg), scope.KnowledgeBaseIDs, nil)
		// Do not scan the catalog for ordinary QA or a single-product reply.
		base.ExpertPolicy = sync.OnceValue(func() *types.CollaborationConfig {
			selection, e := resolve(turnCtx)
			if e != nil {
				return &types.CollaborationConfig{Mode: types.CollaborationModeOff}
			}
			if selection == nil {
				return nil
			}
			turn.mu.Lock()
			defer turn.mu.Unlock()
			turn.localKBs = selection.localScope()
			turn.verifyExperts = func(check context.Context) error { return selection.current(resolve(check)) }
			if selection.team != nil {
				return selection.team.Config.Clone()
			}
			return nil
		})
	}
	dispatch := types.WithChannelCollaboration(turnCtx, &types.ChannelCollaboration{
		TenantID: b.tenantID, Platform: string(b.msg.Platform), ChannelID: b.channelID,
		SenderID: b.msg.UserID, ChatID: b.msg.ChatID, ThreadID: b.msg.ThreadID,
		SubareaID: b.subareaID(),
		SessionID: b.sessionID, ScopeID: b.scopeID, AccountID: b.accountID,
		Reauthorize: turn.recheck, Progress: turn.batchProgress,
	})
	result := ProcessingFailed
	defer func() { turn.finish(result) }()
	handled, err := fn(relay, dispatch, turnCtx, turn, base)
	turn.mu.Lock()
	defer turn.mu.Unlock()
	if err == nil && turn.delivered {
		result = ProcessingCompleted
	} else if turnCtx.Err() != nil || turn.stopped {
		result = ProcessingStopped
	}
	if lead != nil {
		lead.delivered = turn.delivered && err == nil
		if turn.stopped {
			// Finish the native control receipt before cancelling the parent.
			lead.stopped.Store(true)
			if req.cancel != nil {
				req.cancel()
			}
		}
	}
	return handled || err != nil || turn.started || turn.claimed || turnCtx.Err() != nil
}

type productRelayTurn struct {
	lead                                *leadConsultation
	ctx                                 context.Context
	cancel                              context.CancelFunc
	binding                             *octoExecutionBinding
	req                                 *qaRequest
	policy                              OctoTeamPolicy
	mu                                  sync.Mutex
	started, claimed, delivered, closed bool
	stopped                             bool
	progress                            ProcessingProgress
	stopProgress                        context.CancelFunc
	localRefs                           []*types.SearchResult
	gapRefs                             []*types.SearchResult
	recheckGap                          func(context.Context) bool
	localKBs                            []string
	verifyExperts                       func(context.Context) error
}

func (t *productRelayTurn) recheck(caller context.Context) error {
	if caller.Err() != nil || t.ctx.Err() != nil {
		return ErrScopeDenied
	}
	// A concurrent worker may not carry the native principal. Only the
	// original captured session is allowed to authorize this capability.
	check, cancel := context.WithTimeout(t.ctx, 20*time.Second)
	defer cancel()
	if carrier, ok := RelayAuthCacheFromContext(caller); ok {
		check = WithRelayAuthCache(check, carrier)
	}
	stop := context.AfterFunc(caller, cancel)
	defer stop()
	if st := imTurnStateFromContext(t.ctx); st != nil && st.resumingTeam != nil && st.resumingTeam(check) != nil {
		return ErrScopeDenied
	}
	if live, err := t.binding.recheck(check); err != nil || caller.Err() != nil || !equalOctoTeamPolicy(OctoTeamPolicyFor(live), t.policy) {
		return ErrScopeDenied
	}
	t.mu.Lock()
	verify := t.verifyExperts
	recheckGap := t.recheckGap
	t.mu.Unlock()
	if (verify != nil && verify(check) != nil) || (recheckGap != nil && !recheckGap(check)) {
		return ErrScopeDenied
	}
	return nil
}

// Model resolution must use the admitted tenant and entry agent, even when the
// runtime worker passes a detached context. No candidate means no model lookup.
func (t *productRelayTurn) model(caller context.Context) (chat.Chat, error) {
	if t.recheck(caller) != nil {
		return nil, ErrScopeDenied
	}
	ctx, cancel := context.WithTimeout(t.ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(caller, cancel)
	defer stop()
	model, err := relayplanner.AgentModel(ctx, t.binding.service.relayModels, t.req.agent)
	if err != nil || model == nil || ctx.Err() != nil || t.recheck(caller) != nil {
		return nil, ErrScopeDenied
	}
	return model, nil
}

func (t *productRelayTurn) batchProgress(status types.ChannelCollaborationStatus) {
	// Keep product names, child messages, identifiers and tool arguments off
	// the public progress card. Only use the channel's existing fixed stages.
	for _, task := range status.Tasks {
		switch task.Status {
		case "succeeded", "failed", "timed_out", "cancelled", "interrupted":
		default:
			t.report("relay")
			return
		}
	}
	if len(status.Tasks) > 0 {
		t.report("answer")
	}
}

func (t *productRelayTurn) report(stage string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.claimed || t.ctx.Err() != nil {
		return
	}
	if t.lead == nil && !t.started {
		t.started = true
		b := t.binding
		if b.service.streamManager != nil {
			id := "relay-" + b.teamID()
			b.service.storeInflightMapping(t.ctx, t.req.userKey, b.sessionID, id)
			go b.service.watchStreamManagerStop(t.ctx, b.sessionID, id, t.cancel)
		}
		if notifier, ok := t.req.adapter.(ProcessingProgressNotifier); ok && t.policy.ProgressCard {
			cardCtx, stop := context.WithCancel(context.WithoutCancel(t.ctx))
			t.stopProgress = stop
			msg := cloneOctoIncoming(&b.msg)
			t.progress = notifier.StartProcessingProgress(cardCtx, &msg)
		}
	}
	if t.progress != nil {
		t.progress.Report(stage)
	}
}

func (t *productRelayTurn) finish(result ProcessingResult) {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	if !t.started {
		return
	}
	if t.stopProgress != nil {
		defer t.stopProgress()
	}
	if t.progress != nil {
		t.progress.Finish(result)
	}
	b := t.binding
	if b.service.streamManager != nil {
		b.service.clearInflightMapping(t.ctx, t.req.userKey, b.sessionID, "relay-"+b.teamID())
	}
}

func (t *productRelayTurn) reply(ctx context.Context, text string) error {
	t.mu.Lock()
	if t.closed || t.claimed {
		t.mu.Unlock()
		return ErrScopeDenied
	}
	t.claimed = true
	refs := t.localRefs
	t.mu.Unlock()
	if strings.TrimSpace(text) == "" || strings.TrimSpace(text) == "NO_REPLY" ||
		t.recheck(ctx) != nil || event.CheckCompletionEvidence(ctx) != nil {
		return ErrScopeDenied
	}
	if t.lead != nil && t.lead.reviewed && (t.lead.approved == "" || text != t.lead.approved) {
		return ErrScopeDenied
	}
	if t.lead != nil && !t.lead.reviewed {
		// An availability notice or clarification has no evidence-review stage.
		var err error
		if text, err = t.lead.review(ctx, text); err != nil || t.recheck(ctx) != nil {
			return ErrScopeDenied
		}
	}
	for _, ref := range refs {
		if _, ok := t.currentSource(ctx, ref); !ok {
			return ErrScopeDenied
		}
	}
	if t.ctx.Err() != nil || ctx.Err() != nil {
		return ErrScopeDenied
	}
	if t.req.sources.authorize(ctx) != nil {
		return ErrScopeDenied
	}
	msg := cloneOctoIncoming(&t.binding.msg)
	if err := sendIMFinalReply(ctx, t.req.adapter, &msg, &ReplyMessage{Content: text, IsFinal: true}); err != nil {
		return err
	}
	t.mu.Lock()
	t.delivered = true
	t.mu.Unlock()
	return nil
}

func (t *productRelayTurn) currentSource(ctx context.Context, ref *types.SearchResult) (string, bool) {
	k := t.currentDocument(ctx, ref)
	if k == nil {
		return "", false
	}
	return markdownSourceTitle(safeOctoSourceTitle(k.Title)), true
}

func (t *productRelayTurn) currentDocument(ctx context.Context, ref *types.SearchResult) *types.Knowledge {
	b := t.binding
	if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || !slices.Contains(t.req.scope.KnowledgeBaseIDs, ref.KnowledgeBaseID) ||
		!types.IMKnowledgeScopeAllows(t.ctx, ref.KnowledgeBaseID) {
		return nil
	}
	k, err := b.service.knowledgeService.GetKnowledgeByID(ctx, ref.KnowledgeID)
	if err != nil || !types.IsCurrentReferenceDocument(k) || k.TenantID != b.tenantID {
		return nil
	}
	var chunk types.Chunk
	if err := b.service.db.WithContext(ctx).Where("id = ? AND tenant_id = ? AND knowledge_id = ? AND knowledge_base_id = ?", ref.ID, b.tenantID, ref.KnowledgeID, ref.KnowledgeBaseID).Take(&chunk).Error; err != nil || !types.MatchesReferenceChunk(k, &chunk, ref) {
		return nil
	}
	return k
}

// Retrieval never invokes the Agent, stores an intermediate answer, or sends
// snippets to a product. Retain only published sources for final revalidation.
func (t *productRelayTurn) local(caller context.Context) (string, error) {
	b := t.binding
	if t.recheck(caller) != nil || !slices.Contains(t.req.agent.Config.AllowedTools, tools.ToolSearchKnowledge) || b.service.knowledgeService == nil {
		return "", ErrScopeDenied
	}
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	stop := context.AfterFunc(caller, cancel)
	defer stop()
	t.mu.Lock()
	kbs := t.req.scope.KnowledgeBaseIDs
	if t.localKBs != nil {
		kbs = t.localKBs
	}
	t.mu.Unlock()
	if len(kbs) == 0 {
		return "", ErrScopeDenied
	}
	// An empty result can authorize a separate external question. Do not
	// conflate an incomplete or revoked local search with a verified miss.
	if types.RequiresCompleteRetrieval(caller) {
		ctx = types.WithRequireCompleteRetrieval(ctx)
	}
	hits, err := b.service.sessionService.SearchKnowledge(ctx, slices.Clone(kbs), nil, nil, imQuestionText(&b.msg), nil)
	if err != nil || hits == nil || t.recheck(caller) != nil {
		return "", ErrScopeDenied
	}
	var lines []string
	var refs []*types.SearchResult
	for _, ref := range hits.Results[:min(len(hits.Results), searchMaxResults)] {
		if ref == nil || !slices.Contains(kbs, ref.KnowledgeBaseID) {
			continue
		}
		title, ok := t.currentSource(ctx, ref)
		if !ok {
			continue
		}
		text, _ := types.RedactSensitive(strings.Join(strings.Fields(ref.Content), " "))
		if text == "" {
			continue
		}
		if runes := []rune(text); len(runes) > searchContentMaxLen {
			text = string(runes[:searchContentMaxLen]) + "…"
		}
		lines = append(lines, "《"+title+"》"+text)
		refs = append(refs, ref)
	}
	if len(hits.Results) > 0 && len(lines) == 0 {
		return "", ErrScopeDenied
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.claimed || ctx.Err() != nil {
		return "", ErrScopeDenied
	}
	t.localRefs = append(t.localRefs, refs...)
	t.gapRefs = nil
	if types.RequiresCompleteRetrieval(caller) && len(refs) == len(hits.Results) {
		t.gapRefs = refs
	}
	return strings.Join(lines, "\n"), nil
}
