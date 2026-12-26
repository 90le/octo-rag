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

// ProductRelayInput is a capability for one authenticated text question.
// Recheck before every external operation. Reply is single-use, even on
// uncertain delivery. Discover never initiates an external question.
type ProductRelayInput struct {
	ExternalSlots int
	// Report only confirmed native question writes, never child creation or progress.
	QuestionConfirmed                                 func()
	MaxIterations                                     int
	RegisterFile                                      func(ExternalAgentFile) string
	Track                                             func(string, func(context.Context) error)
	Collect                                           func(string) error
	PriorTargets                                      []ProductAssignment
	Cite                                              func(string, string, string, func(context.Context) error, ...string) string
	Discover                                          func([]ProductCapability)
	Assignments                                       []ProductAssignment
	Review                                            func(context.Context, string) (string, error)
	TenantID                                          uint64
	ChannelID, AgentID, SessionID, AccountID, ScopeID string
	TurnRestrictions                                  types.TurnRestrictions
	AllowDM                                           bool
	TextOnlyMode                                      bool
	AttachmentsStripped                               bool
	Channel                                           *IMChannel
	Scope                                             *ExecutionScope
	Message                                           *IncomingMessage
	AgentPolicy                                       *types.CollaborationConfig
	Fixed                                             *FixedProductPlan
	UseFixedTeam                                      func(context.Context) bool
	expertPolicy                                      func() *types.CollaborationConfig
	Recheck                                           func(context.Context) error
	Model                                             func(context.Context) (chat.Chat, error)
	Progress                                          func()
	WaitOwner                                         string
	WaitProgress                                      func(ProductWaitProgress)
	Local                                             func(context.Context) (string, error)
	LocalGap                                          func(context.Context) bool
	Reply                                             func(context.Context, string) error
}

// JointPolicy never promotes an Agent or user opt-out to a required team.
// A product target's separate single-route grant is not a team grant.
func (in ProductRelayInput) JointPolicy() OctoTeamPolicy {
	p := octoAgentPolicy(in.Channel, in.AgentPolicy)
	if in.Message == nil || turnRestrictions(imQuestionText(in.Message), in.TurnRestrictions).noInternal {
		p.Mode = types.CollaborationModeOff
	}
	if p.Mode != types.CollaborationModeOff && in.expertPolicy != nil {
		p = octoAgentPolicy(in.Channel, in.AgentPolicy, in.expertPolicy())
	}
	return p
}

// ExternalPolicyLimits returns the effective clamped (ExternalMaxBatch,
// ExternalMaxTurnCalls) for this relay turn without scanning expert catalogs.
func (in ProductRelayInput) ExternalPolicyLimits() (maxBatch, maxTurnCalls int) {
	return ExternalPolicyLimits(in.Channel, in.AgentPolicy, in.MaxIterations)
}

// ProductRelay is optional. Decline before starting work to continue regular
// QA. Once claimed, a turn must not fall back to a second reply or Agent run.
type ProductRelay interface {
	RunProductRelay(context.Context, ProductRelayInput) (handled bool, err error)
}

type relayAuthCacheCarrierKey struct{}

// WithRelayAuthCacheContext carries an opaque, adapter-owned turn-scoped auth
// cache token across internal/im's principal-bound recheck context boundary.
// Security isolation is preserved because derived recheck contexts still take
// principal, tenant, session, and cancellation from the captured turn context.
func WithRelayAuthCacheContext(ctx context.Context, v any) context.Context {
	if ctx == nil || v == nil {
		return ctx
	}
	return context.WithValue(ctx, relayAuthCacheCarrierKey{}, v)
}

// RelayAuthCacheContext returns the opaque turn-scoped auth cache carrier
// attached by WithRelayAuthCacheContext, if any.
func RelayAuthCacheContext(ctx context.Context) any {
	if ctx == nil {
		return nil
	}
	return ctx.Value(relayAuthCacheCarrierKey{})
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
	if code, hint, ok := octoRelayUnavailableReason(req); ok {
		return code, hint
	}
	return tools.ReasonNoAuthorizedTargets, "当前未发现可用于本轮转询的外部产品助手。"
}

func (s *Service) handleProductRelay(ctx context.Context, req *qaRequest) bool {
	return s.productRelay(ctx, req, nil)
}

func (s *Service) productRelay(ctx context.Context, req *qaRequest, lead *leadConsultation) bool {
	return s.runProductRelay(ctx, req, lead, nil)
}

func (s *Service) runProductRelay(ctx context.Context, req *qaRequest, lead *leadConsultation, recovered *string) bool {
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
	allowDM := false
	if b.msg.ChatType != ChatTypeGroup {
		decision, _ := octoRelayAccessDecision(req, false, true)
		if !decision.Enabled {
			logger.Warnf(ctx, "[Relay] external relay skipped before dispatch (stage=dm_gate same_group=0 grant_expired=0 cooldown=0 card_invalid=0 origin_failed=0 policy_disabled=1)")
			return false
		}
		allowDM = true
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
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	turn := &productRelayTurn{ctx: turnCtx, binding: b, req: req, cancel: cancel, policy: OctoTeamPolicyFor(live)}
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
	in := ProductRelayInput{
		MaxIterations:       req.agent.Config.MaxIterations,
		AllowDM:             allowDM,
		TextOnlyMode:        textOnly,
		AttachmentsStripped: textOnly,
		TenantID:            b.tenantID, ChannelID: b.channelID, AgentID: b.agentID, SessionID: b.sessionID,
		ScopeID: b.scopeID, AccountID: b.accountID, Channel: live, Scope: &scope, Message: &msg,
		AgentPolicy: req.agent.Config.Collaboration.Clone(),
		WaitOwner:   b.ownerDigest(), WaitProgress: turn.reportWait,
		Recheck: turn.recheck, Model: turn.model, Progress: func() { turn.report("relay") },
		Reply: turn.reply, Local: turn.local, LocalGap: turn.localGap,
	}
	if recovered != nil {
		verify, ok := ctx.Value(resumingTeamKey{}).(func(context.Context) error)
		if !ok || lead != nil || verify(ctx) != nil {
			return true
		}
		in.Reply = func(send context.Context, text string) error {
			if err := turn.reply(send, text); err != nil {
				return err
			}
			*recovered = text
			return nil
		}
	}
	if lead == nil {
		in.Discover = func(cards []ProductCapability) {
			if req.agent.IsAgentMode() && req.agent.Config.EntryEnabled() {
				req.productCapabilities = slices.Clone(cards)
			}
		}
	} else {
		turn.lead = lead
		if lead.textOnly {
			in.TextOnlyMode = true
			in.AttachmentsStripped = true
		}
		in.ExternalSlots = lead.slots
		in.QuestionConfirmed = func() { lead.confirmed.Add(1) }
		turn.progress, _ = ctx.Value(processingProgressContextKey{}).(ProcessingProgress)
		in.Cite = req.sources.register
		in.RegisterFile = req.sources.registerFile
		in.Track = req.sources.track
		in.Review = lead.review
		in.Assignments = lead.assignments
		if lead.collect != nil {
			// The first worker alone owns the employee reply. Rechecks for
			// additional evidence live until that parent turn is closed.
			in.Collect, in.PriorTargets = lead.collect, lead.prior
			in.Review = nil
			in.Reply = func(context.Context, string) error { return ErrScopeDenied }
			turn.ctx = ctx
		}
	}
	if in.AgentPolicy != nil {
		if in.AgentPolicy.Validate() != nil {
			in.AgentPolicy.Mode = types.CollaborationModeOff
		}
		in.AgentPolicy.Members = nil
	}
	if req.agent.IsAgentMode() {
		in.UseFixedTeam = func(check context.Context) bool {
			if octoAgentPolicy(live, in.AgentPolicy).Mode == types.CollaborationModeOff {
				return false
			}
			return s.useFixedTeam(check, b, live, in.AgentPolicy)
		}
		resolve := b.expertResolver(req, live, imQuestionText(&b.msg), scope.KnowledgeBaseIDs, nil)
		// Do not scan the catalog for ordinary QA or a single-product reply.
		in.expertPolicy = sync.OnceValue(func() *types.CollaborationConfig {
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
	handled, err := relay.RunProductRelay(dispatch, in)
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
	if carrier := RelayAuthCacheContext(caller); carrier != nil {
		check = WithRelayAuthCacheContext(check, carrier)
	}
	stop := context.AfterFunc(caller, cancel)
	defer stop()
	if verify, ok := t.ctx.Value(resumingTeamKey{}).(func(context.Context) error); ok && verify(check) != nil {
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
