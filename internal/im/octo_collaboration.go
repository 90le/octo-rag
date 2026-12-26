package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/sync/singleflight"
)

// Only the native, scoped Octo entry point can mint a collaboration capability.
// ChatID is already the exact group/subarea on this transport. A reply quote,
// display name or free-form mention never establishes the caller's route.
func (b *octoExecutionBinding) teamOrigin() bool {
	if b == nil || !b.msg.hasOctoIdentity() || b.msg.MessageID == "" || b.msg.UserID == "" ||
		b.mappingID == "" || b.sessionID == "" || b.accountID == "" || b.scopeID == "" {
		return false
	}
	subarea, ok := octoCanonicalSubarea(&b.msg)
	if !ok {
		return false
	}
	switch b.msg.ChatType {
	case ChatTypeDirect:
		return subarea == "" && b.msg.ChatID == "" && b.scopeID == "dm:"+b.msg.UserID
	case ChatTypeGroup:
		return b.msg.Extra["octo_addressed"] == "true" && b.msg.ChatID != "" &&
			b.msg.ChatID == b.msg.Extra["octo_channel_id"] && b.msg.Extra["octo_group_id"] != ""
	}
	return false
}

// A short handle is a lookup hint, never authority. Reconnection and new
// commands must also match the original native actor, mapping and permission
// scope. Group managers can stop a task without inheriting the owner's rights.
type octoTeamRoom struct {
	tenantID                                                             uint64
	channelID, accountID, generation, agentID, scopeID, chatID, threadID string
}

func (b *octoExecutionBinding) room() octoTeamRoom {
	return octoTeamRoom{b.tenantID, b.channelID, b.accountID, octoOwnerGenerationKey(b.msg.octoIdentityGeneration), b.agentID, b.scopeID, b.msg.ChatID, b.subareaID()}
}

func (b *octoExecutionBinding) subareaID() string {
	if b == nil {
		return ""
	}
	subarea, _ := octoCanonicalSubarea(&b.msg)
	return subarea
}

func (b *octoExecutionBinding) stableOwnerIdentity() string {
	if b == nil {
		return ""
	}
	if validDigest(b.stableIdentity) {
		return b.stableIdentity
	}
	generation, _, ok := octoOwnerGeneration(b.msg.octoIdentityGeneration)
	if !ok {
		return ""
	}
	// Some service-level tests construct a binding directly. Keep its owner
	// stable across mutable authorization changes as well; never fall back to
	// scopeDigest or the Agent configuration digest.
	raw, _ := json.Marshal([]any{
		"octo-binding-owner-v1", b.tenantID, b.channelID, b.accountID, generation,
		b.agentID, b.scopeID, b.msg.ChatID, b.subareaID(), b.msg.UserID, b.mappingID, b.sessionID,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (b *octoExecutionBinding) ownerDigest() string {
	return octoStableOwnerDigest(b.stableOwnerIdentity(), b.mappingID, b.sessionID)
}

// legacyOwnerDigest matches pointers and receipts written before ownership was
// decoupled from authorization. It is accepted only while the exact old scope
// and Agent snapshot are still valid; normal resolution migrates the stored
// owner to ownerDigest.
func (b *octoExecutionBinding) legacyOwnerDigest() string {
	if b == nil {
		return ""
	}
	scopeDigest := b.legacyScopeDigest
	if !validDigest(scopeDigest) {
		scopeDigest = b.scopeDigest
	}
	// Pre-upgrade pointers used the raw database value, including an empty
	// legacy generation. Keep that exact input only for matching old owners.
	// Do not canonicalize ThreadID here: historical native messages had an
	// empty ThreadID with the subarea in Extra, and their receipts must match.
	raw, _ := json.Marshal([]any{
		b.tenantID, b.channelID, b.accountID, b.msg.octoIdentityGeneration,
		b.agentID, b.scopeID, b.msg.ChatID, b.msg.ThreadID, b.msg.UserID,
		b.mappingID, b.sessionID, scopeDigest, b.agentDigest,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (b *octoExecutionBinding) ownerMatches(owner string) bool {
	return owner != "" && (owner == b.ownerDigest() || owner == b.legacyOwnerDigest())
}

func (b *octoExecutionBinding) teamID() string {
	return b.teamIDForInput(b.msg.MessageID)
}

func (b *octoExecutionBinding) teamIDForInput(input string) string {
	sum := sha256.Sum256([]byte(b.ownerDigest() + ":" + input))
	return hex.EncodeToString(sum[:6])
}

func (b *octoExecutionBinding) legacyTeamIDForInput(input string) string {
	sum := sha256.Sum256([]byte(b.legacyOwnerDigest() + ":" + input))
	return hex.EncodeToString(sum[:6])
}

// Live capabilities stay on the executing instance. A terminal receipt keeps
// only public progress and a reference to the original, delivered reply.
type octoTeamTurn struct {
	id, owner string
	room      octoTeamRoom
	policy    OctoTeamPolicy
	authorize func(context.Context) error
	// authorizeLive omits the recovery inbox fence, which naturally ends once
	// the final reply is delivered. Recovery uses it to recheck the live
	// channel, scope and expert grants immediately before persisting completion.
	authorizeLive func(context.Context) error
	cancel        context.CancelFunc

	mu                         sync.Mutex
	control                    types.ChannelCollaborationControl
	readUsage                  func(context.Context) *types.CollaborationUsage
	status                     types.ChannelCollaborationStatus
	reportAttachments          func(string) types.MessageAttachments
	memberPrompts              func(string) (string, []string)
	expertRoster               func() []types.CollaborationMember
	selectExpert               func(context.Context, string) error
	validateSources            func(context.Context, *types.QARequest, []types.ResumeSource) error
	stopping, sending, failed  bool
	references, files          int
	guarded, revising, partial bool
	assistantID                string
	groupID                    string
	binding                    *octoExecutionBinding
	controlCtx                 context.Context
	deliveryGap                string
	syncControlReplay          bool
}

func (t *octoTeamTurn) setSyncControlReplay() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.syncControlReplay = true
	t.mu.Unlock()
}

func (t *octoTeamTurn) bind(control types.ChannelCollaborationControl) {
	t.mu.Lock()
	b, controlCtx, syncReplay := t.binding, t.controlCtx, t.syncControlReplay
	if !t.stopping && !t.sending {
		t.control = control
		t.readUsage = control.ReadUsage
		t.guarded = t.guarded || control.Revise != nil
	}
	t.mu.Unlock()
	if b != nil && b.service != nil && controlCtx != nil {
		if syncReplay {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(controlCtx), 10*time.Second)
			err := b.service.applyPendingOctoTaskControls(ctx, b, t)
			cancel()
			if err != nil && !errors.Is(err, errOctoTaskControlNotReady) && !errors.Is(err, errOctoTaskLeaseHeld) {
				logger.Warnf(controlCtx, "[IM] Pending Octo task control recovery was not applied: %v", err)
			}
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(controlCtx), 10*time.Second)
			defer cancel()
			if err := b.service.applyPendingOctoTaskControls(ctx, b, t); err != nil &&
				!errors.Is(err, errOctoTaskControlNotReady) && !errors.Is(err, errOctoTaskLeaseHeld) {
				logger.Warnf(ctx, "[IM] Pending Octo task control recovery was not applied: %v", err)
			}
		}()
	}
}

func (t *octoTeamTurn) report(ctx context.Context, next types.ChannelCollaborationStatus) {
	if ctx.Err() != nil || next.GroupID == "" || next.Revision <= 0 ||
		(len(next.Tasks) == 0 && next.StopReason != "no_progress") || len(next.Tasks) > types.MaxCollaborationMembers {
		return
	}
	next.FirstIssue = types.PublicTeamIssue(next.FirstIssue)
	next.StopReason = types.PublicTeamIssue(next.StopReason)
	next.Tasks = slices.Clone(next.Tasks)
	for i, task := range next.Tasks {
		next.Tasks[i] = task.Public(types.OctoTeamRoleLabel)
	}
	t.mu.Lock()
	if t.stopping || t.sending || next.PlanRevision < t.status.PlanRevision || (t.status.GroupID != "" &&
		(t.status.GroupID != next.GroupID || t.status.Revision >= next.Revision)) {
		t.mu.Unlock()
		return
	}
	groupChanged := next.GroupID != "" && t.groupID != next.GroupID
	planRevisionChanged := next.PlanRevision > 0 && t.status.PlanRevision != next.PlanRevision
	if next.GroupID != "" {
		t.groupID = next.GroupID
	}
	t.status = next
	binding := t.binding
	t.mu.Unlock()
	if (groupChanged || planRevisionChanged) && binding != nil && binding.service != nil {
		if err := binding.service.updateOctoTaskGroup(ctx, binding, t.id, next.GroupID, next.PlanRevision); err != nil {
			logger.Warnf(ctx, "[IM] Octo task plan revision was not persisted: %v", err)
		}
	}
	// The adapter coalesces edits and checks native membership again before
	// sending an update. Never make an HTTP authorization call per tool event.
	if t.policy.ProgressCard {
		ReportTeamProgress(ctx, t.id, next)
	}
}

func (t *octoTeamTurn) attach(ctx context.Context, b *octoExecutionBinding) context.Context {
	t.mu.Lock()
	t.binding = b
	t.controlCtx = ctx
	t.mu.Unlock()
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.octoTeamTurn = t
	})
	capability := &types.ChannelCollaboration{
		TenantID: b.tenantID, Platform: string(b.msg.Platform), ChannelID: b.channelID,
		// Preserve the transport-native field for channel collaboration scope
		// hashing so checkpoints written before subarea normalization still
		// recover. Room comparisons use the canonical subarea below.
		SenderID: b.msg.UserID, ChatID: b.msg.ChatID, ThreadID: b.msg.ThreadID,
		SubareaID: b.subareaID(),
		SessionID: b.sessionID, ScopeID: b.scopeID, AccountID: b.accountID,
		Reauthorize: t.authorize, Bind: t.bind, RoleLabel: types.OctoTeamRoleLabel, MemberPrompts: t.memberPrompts,
		ValidateResumeSources: t.validateSources,
		ExpertRoster:          t.expertRoster, SelectExpert: t.selectExpert,
		Progress: func(update types.ChannelCollaborationStatus) { t.report(ctx, update) },
		RecordStop: func(code string) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if !t.sending && t.status.StopReason == "" {
				t.status.StopReason = types.PublicTeamIssue(code)
			}
		},
	}
	if t.reportAttachments != nil {
		capability.ReportAttachments = func(member string) types.MessageAttachments {
			t.mu.Lock()
			defer t.mu.Unlock()
			if ctx.Err() != nil || t.sending || t.stopping || t.reportAttachments == nil {
				return nil
			}
			return t.reportAttachments(member)
		}
	}
	return types.WithChannelCollaboration(ctx, capability)
}

type collaborationResumeSourceValidator interface {
	ValidateResumeSources(context.Context, *types.QARequest, []types.ResumeSource) error
}

func (s *Service) validateCollaborationResumeSources(
	ctx context.Context, req *types.QARequest, sources []types.ResumeSource,
) error {
	if s == nil || s.sessionService == nil {
		return ErrScopeDenied
	}
	validator, ok := s.sessionService.(collaborationResumeSourceValidator)
	if !ok || validator.ValidateResumeSources(ctx, req, sources) != nil {
		return ErrScopeDenied
	}
	return nil
}

func (b *octoExecutionBinding) teamAuthorizer(parent context.Context, plan *types.CollaborationConfig) func(context.Context) error {
	// Workers deliberately do not inherit the parent's delivery context. Only
	// the captured identity may be rechecked, never an administrator's or a
	// child tool's caller-supplied context. Coalesce *concurrent* checks only.
	var inFlight singleflight.Group
	return func(caller context.Context) error {
		if caller.Err() != nil || parent.Err() != nil {
			return ErrScopeDenied
		}
		check := inFlight.DoChan("scope", func() (any, error) {
			ctx, cancel := context.WithTimeout(parent, 20*time.Second)
			defer cancel()
			channel, err := b.recheck(ctx)
			if err != nil {
				return nil, ErrScopeDenied
			}
			now := OctoTeamPolicyFor(channel)
			if now.Mode == types.CollaborationModeOff || plan.MaxConcurrency > now.MaxConcurrency ||
				(now.TimeoutSeconds > 0 && (plan.TimeoutSeconds == 0 || plan.TimeoutSeconds > now.TimeoutSeconds)) {
				return nil, ErrScopeDenied
			}
			return nil, nil
		})
		select {
		case <-caller.Done():
			return caller.Err()
		case <-parent.Done():
			return parent.Err()
		case result := <-check:
			return result.Err
		}
	}
}

type teamTurnClaimer interface {
	ClaimTeamTurn(ctx context.Context, msg *IncomingMessage, taskID string) (bool, error)
}

// beginOctoTeam is the only adapter-specific planning step in the shared QA
// path. Other channels, simple questions and disabled configurations stay on
// the single-agent path even when the saved Agent contains a required team.
func (s *Service) beginOctoTeam(ctx context.Context, req *qaRequest, kbIDs []string,
	attachments ...types.MessageAttachment,
) (context.Context, *octoTeamTurn, error) {
	ctx = types.WithChannelCollaboration(ctx, nil)
	ctx = collaboration.WithFixedTeam(ctx, nil)
	ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{Mode: types.CollaborationModeOff})
	b := req.octoBinding
	if !b.teamOrigin() || req.agent == nil || !req.agent.IsAgentMode() || !req.agent.Config.EntryEnabled() || !req.agent.Config.TeamLeadEnabled() {
		return ctx, nil, nil
	}
	// A native proposal confirmation belongs to the original operator. Even
	// "required" must not fan out an operation number or delegate a decision.
	if isOctoConfirmation(ctx) {
		return ctx, nil, nil
	}
	if collaboration.FromContext(ctx) != nil || !types.HasIMKnowledgeScope(ctx) || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM || req.session == nil ||
		req.session.ID != b.sessionID || req.session.TenantID != b.tenantID || req.agent.TenantID != b.tenantID ||
		req.channelID != b.channelID || req.agent.ID != b.agentID || req.msg == nil ||
		req.msg.Platform != b.msg.Platform || req.msg.ChatType != b.msg.ChatType ||
		req.msg.MessageID != b.msg.MessageID || req.msg.UserID != b.msg.UserID || req.msg.ChatID != b.msg.ChatID ||
		!sameOctoSubarea(req.msg, &b.msg) || scopeFingerprint(req.scope) != b.scopeDigest {
		return ctx, nil, ErrScopeDenied
	}
	for _, id := range kbIDs {
		if !types.IMKnowledgeScopeAllows(ctx, id) {
			return ctx, nil, ErrScopeDenied
		}
	}
	var live *IMChannel
	var err error
	if req.teamFollowup != nil {
		// A quoted answer admitted before queuing must not survive a cleared
		// session, replacement Agent or a disabled collaboration policy.
		live, err = b.recheck(ctx)
		if err == nil && OctoTeamPolicyFor(live).Mode == types.CollaborationModeOff {
			err = ErrScopeDenied
		}
	} else {
		live, err = b.liveChannel(ctx)
	}
	if err != nil {
		return ctx, nil, err
	}
	// Only native user text participates in planning. Documents and the
	// previous answer stay in the ordinary quoted-context path.
	intent := b.msg
	if req.teamFollowup != nil {
		intent.Content = req.teamFollowup.question
		intent.Extra = maps.Clone(intent.Extra)
		intent.Extra[OctoQuestionTextKey] = intent.Content
	}
	plan, notice := octoCollaborationPlan(live, &intent, req.agent, kbIDs, attachments...)
	if req.teamFollowup != nil && plan != nil && plan.Mode == types.CollaborationModeAuto {
		plan = nil
	}
	var verifyExperts func(context.Context) error
	var expertRoster func() []types.CollaborationMember
	var selectExpert func(context.Context, string) error
	var fixed *oi.TeamTemplate
	var memberPrompts func(string) (string, []string)
	// Resolve the binding even on quoted or file-bearing turns. Only
	// the human's addressed text may be passed to a named team. Inline
	// report contents remain exclusive to inherited report workers.
	addressed, hasText := types.OctoAddressedQuestion(intent.Extra)
	hasFiles := len(attachments) > 0 || intent.FileKey != "" || (intent.Quote != nil && intent.Quote.FileKey != "")
	if req.teamFollowup == nil && !strings.HasSuffix(b.msg.UserID, "_bot") && (!hasFiles || hasText && strings.TrimSpace(addressed) != "") {
		temporary := plan
		// Heuristic slots for anonymous workers cannot cap an authorized
		// directory or promote its members to mandatory assignments.
		if octoAgentPolicy(live, req.agent.Config.Collaboration).Mode == types.CollaborationModeAuto {
			temporary = nil
		}
		question := imQuestionText(&intent)
		if hasFiles {
			question = addressed
			temporary = nil
		}
		resolve := b.expertResolver(req, live, question, kbIDs, temporary)
		selection, e := resolve(ctx)
		if e != nil {
			plan = nil
			notice = "暂时无法核实专家授权，本次由主智能体单独回答。"
		} else if selection != nil && (!hasFiles || selection.team != nil) {
			if hasFiles {
				attachments = nil
			}
			notice = ""
			plan = selection.plan.Clone()
			if selection.team != nil && selection.team.FixedTeam != nil {
				fixed = selection.team
			}
			if plan == nil && temporary != nil {
				notice = "当前没有可用的明确分工，本次由主智能体单独回答。"
			}
			if len(selection.prompts) > 0 {
				memberPrompts = func(name string) (string, []string) {
					m := selection.prompts[name]
					return m.AgentID, slices.Clone(m.SkillNames)
				}
			}
			if len(selection.candidates) > 0 {
				expertRoster = func() []types.CollaborationMember {
					return (&types.CollaborationConfig{Members: selection.candidates}).Clone().Members
				}
				selectExpert, verifyExperts = b.expertChecks(oi.NewStore(b.service.db), selection)
			} else {
				verifyExperts = func(check context.Context) error { return selection.current(resolve(check)) }
			}
		}
	}
	// A maintenance-only scope can consult explicitly published input-only
	// specialists. Never turn an absent KB grant into anonymous delegation.
	if len(kbIDs) == 0 && (req.scope == nil || len(req.scope.KnowledgeBaseIDs) != 0 || !req.scope.CanManageScope || len(req.scope.ManageKnowledgeBaseIDs) == 0 || verifyExperts == nil) {
		plan = nil
	}
	req.teamNotice = notice
	var verifyReceiver func(context.Context) error
	if st := imTurnStateFromContext(ctx); st != nil {
		verifyReceiver = st.resumingTeam
	}
	if verifyReceiver == nil && (plan != nil || req.teamFollowup != nil) {
		if claimer, ok := req.adapter.(teamTurnClaimer); ok {
			claimed, err := claimer.ClaimTeamTurn(ctx, req.msg, b.teamID())
			if err != nil {
				return ctx, nil, err
			}
			if !claimed {
				req.replayed = true
				return ctx, nil, nil
			}
		}
	}
	if plan == nil {
		return ctx, nil, nil
	}
	if (plan.Mode != types.CollaborationModeRequired && plan.Mode != types.CollaborationModeAuto) || plan.Validate() != nil {
		return ctx, nil, ErrScopeDenied
	}
	t := &octoTeamTurn{
		id: b.teamID(), owner: b.ownerDigest(), room: b.room(), cancel: req.cancel,
		policy: OctoTeamPolicyFor(live), authorize: b.teamAuthorizer(ctx, plan),
		reportAttachments: octoTeamReportAttachments(plan, attachments), memberPrompts: memberPrompts,
		expertRoster: expertRoster, selectExpert: selectExpert,
		validateSources: s.validateCollaborationResumeSources,
	}
	if verifyExperts != nil {
		recheck := t.authorize
		t.authorize = func(caller context.Context) error {
			if err := recheck(caller); err != nil {
				return err
			}
			return verifyExperts(caller)
		}
	}
	// Install the native lease fence before publishing controls or workers.
	if verifyReceiver != nil {
		t.authorizeLive = t.authorize
		current := t.authorize
		t.authorize = func(c context.Context) error {
			if err := verifyReceiver(c); err != nil {
				return err
			}
			return current(c)
		}
	}
	if err := t.authorize(ctx); err != nil {
		return ctx, nil, err
	}
	names := make([]string, 0, len(plan.Members))
	for _, member := range plan.Members {
		names = append(names, member.Name)
		planned := types.ChannelCollaborationTask{Name: member.Name, Status: "queued"}
		if plan.Mode == types.CollaborationModeRequired {
			t.status.Tasks = append(t.status.Tasks, planned.Public(types.OctoTeamRoleLabel))
		}
	}
	if _, loaded := s.octoTeams.LoadOrStore(t.id, t); loaded {
		return ctx, nil, ErrScopeDenied
	}
	kind, fixedTeamID := octoTaskKindTeam, ""
	if fixed != nil {
		kind, fixedTeamID = octoTaskKindFixedTeam, fixed.ID
	}
	if err := s.updateOctoTaskKind(ctx, b, b.teamID(), kind, fixedTeamID); err != nil {
		logger.Warnf(ctx, "[IM] Unable to persist Octo task execution kind")
	}
	ctx = types.WithCollaborationConfig(ctx, plan)
	if fixed != nil {
		ctx = collaboration.WithFixedTeam(ctx, s.fixedTeamAdmission(ctx, req, live, t, fixed))
	}
	ctx = types.WithCollaborationQuery(ctx, imQuestionText(&intent))
	if len(attachments) == 0 && req.teamFollowup == nil {
		ctx = withTeamCheckpoint(ctx, b)
	}
	return WithTeamProgressConfig(ctx, t.id, t.policy, names...), t, nil
}

func (t *octoTeamTurn) hasMembers() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.status.Tasks) > 0
}

// Freeze the outcome before delivery. A racing stop can interrupt the parent
// up to this boundary, but cannot retrospectively retract a submitted answer.
func (t *octoTeamTurn) seal(ctx context.Context) (stopped, failed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sending = true
	t.control = types.ChannelCollaborationControl{}
	return t.stopping || ctx.Err() != nil, t.failed
}

// Count verified, rendered sources and confirmed native deliveries only.
// Retrieval hits, collected artifacts and unacknowledged sends do not count.
func recordTeamSources(ctx context.Context, n int) {
	if st := imTurnStateFromContext(ctx); st != nil && st.octoTeamTurn != nil {
		t := st.octoTeamTurn
		t.mu.Lock()
		t.references = n
		t.mu.Unlock()
	}
}

func recordTeamFile(ctx context.Context) {
	if st := imTurnStateFromContext(ctx); st != nil && st.octoTeamTurn != nil {
		t := st.octoTeamTurn
		t.mu.Lock()
		t.files++
		t.mu.Unlock()
	}
}

// Publish a pointer before the platform can expose the answer. A pending
// pointer cannot supply a quote until the adapter confirms delivery to this
// caller. It also survives a restart between acknowledgement and finish.
func (t *octoTeamTurn) stageFollowup(ctx context.Context, b *octoExecutionBinding) {
	t.mu.Lock()
	status, partial, readUsage := t.status, t.partial, t.readUsage
	t.mu.Unlock()
	b.rememberTeam(ctx, octoTeamReceipt{
		ID: t.id, Owner: t.owner, InputID: b.msg.MessageID,
		Usage: directTeamUsage(ctx, b, readUsage), Pending: true, Status: status, Result: ProcessingFailed, FinishedAt: time.Now().Unix(), Partial: partial,
	}, t.policy)
}

func (t *octoTeamTurn) finish(ctx context.Context, b *octoExecutionBinding, result ProcessingResult, pending bool) ProcessingResult {
	defer b.service.octoTeams.CompareAndDelete(t.id, t)
	t.mu.Lock()
	t.sending = true
	// An authorized stop can now arrive during workspace preparation,
	// before the ordinary delivery path calls seal. A deadline alone is
	// not a stop request. Keep the receipt and the card in agreement.
	if t.stopping && result == ProcessingFailed && !pending {
		result = ProcessingStopped
	}
	if t.stopping && t.status.StopReason == "" {
		t.status.StopReason = "user_stop"
	} else if ctx.Err() == context.DeadlineExceeded && t.status.StopReason == "" {
		t.status.StopReason = "deadline"
	}
	t.control = types.ChannelCollaborationControl{}
	t.reportAttachments = nil
	refs, files, status, partial, readUsage := t.references, t.files, t.status, t.partial, t.readUsage
	t.readUsage = nil
	t.mu.Unlock()
	if result == ProcessingCompleted || pending {
		ReportTeamResult(ctx, refs, files)
	}
	receipt := octoTeamReceipt{
		ID: t.id, Owner: t.owner, InputID: b.msg.MessageID, Result: result,
		Usage: directTeamUsage(ctx, b, readUsage), Pending: pending, Status: status, FinishedAt: time.Now().Unix(), Partial: partial,
	}
	b.rememberTeam(ctx, receipt, t.policy)
	return result
}

type octoTeamFollowup struct {
	question string
	quote    *QuotedMessage
}

func (req *qaRequest) teamQuestion() (string, *QuotedMessage) {
	if req.teamFollowup != nil {
		return req.teamFollowup.question, req.teamFollowup.quote
	}
	return imQuestionText(req.msg), req.msg.Quote
}

// isOctoConfirmation keeps operator-only decisions out of all delegation paths.
func isOctoConfirmation(ctx context.Context) bool {
	p, ok := octobusiness.PrincipalFromContext(ctx)
	if !ok {
		return false
	}
	_, _, confirmed := octobusiness.Confirmation(p.MessageText)
	return confirmed
}
