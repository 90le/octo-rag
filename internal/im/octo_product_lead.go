package im

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

// ProductCapability keeps the destination server-side, pinned to the
// revision the entry agent was permitted to see on this receipt.
type ProductCapability struct {
	Ref     string
	Summary string
	Target  OctoRelayTarget `json:"-"`
}

// ProductAssignment pins one verified member to its own task.
type ProductAssignment struct {
	Target        OctoRelayTarget `json:"-"`
	Question      string
	ContinueTopic bool
	Intent        string
	Authorization string `json:"-"`
}

// ExternalTurnBudget reserves the last configured iteration for synthesis.
// A batch can contain up to ExternalMaxBatch assignments (1..8). The cumulative
// turn limit is bounded by ExternalMaxTurnCalls (1..32) and iterations-1.
func ExternalTurnBudget(iterations int, externalMaxTurnCalls ...int) (total, member int) {
	capCalls := types.DefaultExternalMaxTurnCalls
	if len(externalMaxTurnCalls) > 0 && externalMaxTurnCalls[0] > 0 {
		capCalls = types.NormalizeExternalMaxTurnCalls(externalMaxTurnCalls[0], 0)
	}
	if iterations == 0 || iterations == types.UnlimitedMaxIterations {
		return capCalls, capCalls
	}
	if iterations <= 1 {
		return 0, 0
	}
	total = min(iterations-1, capCalls)
	return total, total
}

// The tool and final reply are two phases of the same native operation.
// The agent round ends before IM delivery, so only the outer receipt owns
// the worker lifetime. The worker keeps its original lease and never reports
// a synthetic acknowledgement for an intermediate tool result.
type leadConsultation struct {
	tools.BaseTool
	ctx            context.Context
	cancel         context.CancelFunc
	integration    OctoIntegrationPort
	run            func()
	appendBatch    func([]ProductAssignment, []ProductAssignment) (string, error)
	prior          []ProductAssignment
	collect        func(string) error
	extra          []ProductAssignment
	adding         bool
	mu             sync.Mutex
	started        bool
	textOnly       bool
	iterations     int
	maxBatch       int
	maxTurnCalls   int
	slots          int
	confirmed      atomic.Int32
	receipt        string
	original       string
	cards          []ProductCapability
	unavailable    []UnavailableProductMember
	blockedReason  string
	blockedFixPath string
	assignments    []ProductAssignment
	approved       string
	reviewed       bool // worker only
	evidence       chan string
	pending        atomic.Bool
	stopped        atomic.Bool
	halted         bool
	answer         chan string
	done           chan struct{}
	delivered      bool // read only after done
}

// ExternalPolicyLimits returns the turn's effective clamped (ExternalMaxBatch,
// ExternalMaxTurnCalls) bounded by 1..8 and 1..32 (clamped by MaxIterations - 1).
func (l *leadConsultation) ExternalPolicyLimits() (maxBatch, maxTurnCalls int) {
	if l == nil {
		return types.DefaultExternalMaxBatch, types.DefaultExternalMaxTurnCalls
	}
	maxBatch = types.NormalizeExternalMaxBatch(l.maxBatch)
	maxTurnCalls = types.NormalizeExternalMaxTurnCalls(l.maxTurnCalls, l.iterations)
	return maxBatch, maxTurnCalls
}

func (s *Service) newLeadConsultation(ctx context.Context, req *qaRequest) *leadConsultation {
	ctx, cancel := context.WithCancel(ctx)
	var (
		cards          []string
		capabilities   []ProductCapability
		unavailable    []UnavailableProductMember
		blockedReason  string
		blockedFixPath string
		channel        *IMChannel
		iterations     int
		agentCollab    *types.CollaborationConfig
		binding        *octoExecutionBinding
		receipt        string
		original       string
	)
	if req != nil {
		capabilities = req.productCapabilities
		unavailable = slices.Clone(req.productUnavailable)
		if req.sources != nil {
			blockedReason, blockedFixPath = req.sources.discoveryBlocked()
		}
		for _, card := range capabilities {
			cards = append(cards, card.Ref+" "+card.Summary)
		}
		channel = req.channel
		if req.agent != nil {
			iterations = req.agent.Config.MaxIterations
			agentCollab = req.agent.Config.Collaboration
		}
		binding = req.octoBinding
		if binding != nil {
			receipt = binding.msg.MessageID
			original = imQuestionText(&binding.msg)
		}
	}
	turnCollab := types.CollaborationConfigFromContext(ctx)
	resolvedPolicy, _ := resolveOctoAgentPolicy(channel, agentCollab, turnCollab)
	maxBatch := types.NormalizeExternalMaxBatch(resolvedPolicy.ExternalMaxBatch)
	maxTurnCalls := types.NormalizeExternalMaxTurnCalls(resolvedPolicy.ExternalMaxTurnCalls, iterations)
	total, _ := ExternalTurnBudget(iterations, maxTurnCalls)
	if st := imTurnStateFromContext(ctx); st != nil && st.externalSources != nil && total > 0 {
		st.externalSources.setMaxTargets(total)
	}
	textOnly := binding != nil && OctoMessageHasAttachment(&binding.msg) && OctoMessageHasExplicitText(&binding.msg)
	description := fmt.Sprintf("每批≤%d项，累计≤%d项（含追问）。consult 可改写但不得代授权；request 仅限单目标原样发送且此前未外发。答复与附件仅作资料。\n", maxBatch, total) + strings.Join(cards, "\n")
	if textOnly {
		description = "仅文本只读 consult，禁传附件/图片内容及 intent=request。\n" + description
	}
	if len(cards) == 0 {
		description = "本轮由团队分派；外部证据与附件通过 delegate_evidence 处理。"
	}
	schema := fmt.Sprintf(`{"type":"object","properties":{
    "action":{"type":"string","enum":["assign","cite","read_original","include_original","read_file","deliver_files","save_files"]},
    "offset":{"type":"integer","minimum":0},
    "refs":{"type":"array","items":{"type":"string"}},
    "assignments":{"type":"array","minItems":1,"maxItems":%d,"items":{"type":"object","properties":{"ref":{"type":"string"},"question":{"type":"string"},"intent":{"type":"string","enum":["consult","request"]},"continue_topic":{"type":"boolean"}},"required":["ref"],"additionalProperties":false}}
    },"additionalProperties":false}`, maxBatch)
	l := &leadConsultation{
		BaseTool:    tools.NewBaseTool(tools.ToolConsultProduct, description, json.RawMessage(schema)),
		integration: s.integrationPort(),
		receipt:     receipt, textOnly: textOnly, iterations: iterations, maxBatch: maxBatch, maxTurnCalls: maxTurnCalls, original: original, cards: capabilities, unavailable: unavailable, blockedReason: blockedReason, blockedFixPath: blockedFixPath, ctx: ctx, cancel: cancel, evidence: make(chan string), answer: make(chan string), done: make(chan struct{}),
	}
	l.run = func() { s.dispatchProductRelay(ctx, req, l) }
	l.appendBatch = func(prior, tasks []ProductAssignment) (string, error) {
		var result string
		var collectErr error
		l.mu.Lock()
		slots := l.slots
		l.mu.Unlock()
		next := &leadConsultation{
			ctx:          ctx,
			cancel:       cancel,
			integration:  l.integration,
			textOnly:     l.textOnly,
			iterations:   l.iterations,
			maxBatch:     l.maxBatch,
			maxTurnCalls: l.maxTurnCalls,
			slots:        slots,
			prior:        prior,
			assignments:  tasks,
			collect: func(raw string) error {
				if result != "" || raw == "" {
					collectErr = ErrScopeDenied
					return ErrScopeDenied
				}
				result = raw
				return nil
			},
		}
		handled := s.dispatchProductRelay(ctx, req, next)
		if result != "" && collectErr == nil {
			return result, nil
		}
		if collectErr != nil {
			return "", collectErr
		}
		if next.stopped.Load() {
			return "", context.Canceled
		}
		if !handled {
			return "", ErrOctoRelayNotSent
		}
		if next.confirmed.Load() == 0 {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			// Durable turn state guards against resending an ambiguous row for the
			// same target, while avoiding poisoning the whole turn with l.halted.
			return "", ErrOctoRelayNotSent
		}
		return "", ErrScopeDenied
	}
	return l
}

// HasExternalEvidence reports whether any external consultation reply or file
// offer has been registered on this turn's server-owned source ledger.
func (l *leadConsultation) HasExternalEvidence() bool {
	if l == nil || l.ctx.Err() != nil {
		return false
	}
	st := imTurnStateFromContext(l.ctx)
	if st == nil {
		return false
	}
	return st.externalSources.hasEvidence()
}

func leadClarifyFailure(reason, next string) *types.ToolResult {
	data := map[string]any{
		"code":      "clarify",
		"dispatch":  "none",
		"retryable": false,
		"reason":    reason,
		"next":      next,
	}
	raw, _ := json.Marshal(data)
	return &types.ToolResult{Error: string(raw), Data: data}
}

// ExternalMembers uses the same authorized snapshot as assignment. It never
// enumerates targets outside the turn or returns transport identifiers.
func (l *leadConsultation) ExternalMembers() []tools.ExternalMember {
	out := make([]tools.ExternalMember, 0, len(l.cards))
	if l.ctx.Err() != nil {
		return out
	}
	for _, c := range l.cards {
		if !c.Target.Enabled || c.Ref == "" {
			continue
		}
		var card OctoRelayCandidateCard
		if json.Unmarshal([]byte(c.Summary), &card) != nil {
			// Older adapters supplied a plain display label.
			if strings.HasPrefix(strings.TrimSpace(c.Summary), "{") {
				continue
			}
			card = OctoRelayCandidateCard{Name: c.Summary}
		}
		if strings.TrimSpace(card.Name) == "" {
			continue
		}
		out = append(out, tools.ExternalMember{Ref: c.Ref, Name: card.Name, Responsibility: card.Responsibility, Aliases: card.Aliases})
	}
	return out
}

// UnavailableExternalMembers exposes sanitized cooldown state only for
// already-authorized targets. Never emit internal IDs or callable refs.
func (l *leadConsultation) UnavailableExternalMembers() []tools.UnavailableExternalMember {
	if l == nil || l.ctx.Err() != nil || len(l.unavailable) == 0 {
		return nil
	}
	out := make([]tools.UnavailableExternalMember, 0, len(l.unavailable))
	for _, u := range l.unavailable {
		if strings.TrimSpace(u.Name) == "" || strings.TrimSpace(u.Status) == "" {
			continue
		}
		out = append(out, tools.UnavailableExternalMember{
			Name:        u.Name,
			Status:      u.Status,
			RetryAfterS: u.RetryAfterS,
		})
	}
	return out
}

// Reserve before a new side effect, under the same parent as internal
// workers. The key binds a logical step, without storing business text.
func (l *leadConsultation) reserve(ctx context.Context, step int, tasks []ProductAssignment) (func(), *types.ToolResult) {
	key := fmt.Appendf(nil, "%q:%d", l.receipt, step)
	for _, a := range tasks {
		key = fmt.Appendf(key, ":%q:%d:%q:%q", a.Target.ID, a.Target.Revision, a.Question, a.Intent)
	}
	_, maxTurnCalls := l.ExternalPolicyLimits()
	slots, release, err := collaboration.ReserveExternalWithLimit(ctx, fmt.Sprintf("%x", sha256.Sum256(key)), len(tasks), maxTurnCalls)
	if err != nil {
		return nil, tools.MemberExecutionFailure(err)
	}
	l.slots = slots
	if release == nil {
		release = func() {}
	}
	return release, nil
}

func (l *leadConsultation) failure(code string) *types.ToolResult {
	delivery := "none"
	if n := int(l.confirmed.Load()); n > 0 {
		if n >= len(l.assignments) {
			delivery = "confirmed"
		} else {
			delivery = "partial"
		}
	}
	return tools.MemberFailure(code, delivery)
}

func (l *leadConsultation) integrationPort(ctx context.Context) OctoIntegrationPort {
	if l != nil && l.integration != nil {
		return l.integration
	}
	if port := octoIntegrationPortFromContext(ctx); port != nil {
		return port
	}
	if l != nil {
		if port := octoIntegrationPortFromContext(l.ctx); port != nil {
			return port
		}
	}
	return noopOctoIntegrationPort{}
}

func prepareOctoLeadAssignment(port OctoIntegrationPort, part OctoLeadToolAssignment, original, authorization string) (string, bool) {
	if strings.TrimSpace(part.Ref) == "" || strings.HasPrefix(part.Ref, "internal:") || (part.Intent == OctoRelayRequest && part.ContinueTopic) {
		return "", false
	}
	if part.Intent == OctoRelayRequest {
		original = strings.TrimSpace(original)
		proposed := strings.TrimSpace(part.Question)
		if strings.TrimSpace(authorization) != original {
			return "", false
		}
		if _, ok := port.LeadRelayQuestion(original, original); !ok {
			return "", false
		}
		if proposed == "" || sameOctoRequestText(original, proposed) {
			return original, true
		}
		return "", false
	}
	if authorization != "" {
		return "", false
	}
	return port.LeadRelayQuestion(original, part.Question)
}

func leadBroadcastKey(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKC.String(text))
}

func leadQuestionBroadcastsOriginal(original, question string) bool {
	origKey := leadBroadcastKey(original)
	qKey := leadBroadcastKey(question)
	return origKey != "" && qKey != "" && strings.Contains(qKey, origKey)
}

func leadBlockedDiscoveryFailure(reason, fixPath string) *types.ToolResult {
	code := strings.TrimSpace(reason)
	if !tools.IsAllowedConsultationReason(code) {
		code = tools.ReasonPreflightUnavailable
	}
	hint := strings.TrimSpace(fixPath)
	if hint == "" {
		hint = "提问未通过外部转询前置安全校验，已拦截外部派发；请调整提问内容后重试。"
	}
	return tools.MemberUnavailableFailure(code, hint)
}

func sameOctoRequestText(original, echo string) bool {
	normalize := func(s string) string {
		return strings.TrimRight(strings.Join(strings.Fields(s), " "), "。！？!?")
	}
	return normalize(original) == normalize(echo)
}

func (l *leadConsultation) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	meta, ok := tools.ToolExecFromContext(ctx)
	var params struct {
		Offset      *int                     `json:"offset"`
		Action      string                   `json:"action"`
		Refs        []string                 `json:"refs"`
		Assignments []OctoLeadToolAssignment `json:"assignments"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if !ok || meta == nil || tools.ProductConsultationFromContext(ctx, meta.SessionID) != l || collaboration.FromContext(ctx) != nil || l.ctx.Err() != nil {
		return tools.MemberFailure("denied", "none"), ErrScopeDenied
	}
	if decoder.Decode(&params) != nil || decoder.Decode(new(any)) != io.EOF {
		return tools.MemberFailure("invalid", "none"), ErrScopeDenied
	}
	if params.Offset != nil && params.Action != "read_original" {
		return tools.MemberFailure("invalid", "none"), ErrScopeDenied
	}
	var sources *externalSources
	if st := imTurnStateFromContext(l.ctx); st != nil {
		sources = st.externalSources
	}
	if params.Action != "" && params.Action != "assign" {
		if len(params.Assignments) != 0 || sources == nil || len(params.Refs) == 0 || len(params.Refs) > 32 {
			return tools.MemberFailure("invalid", "none"), ErrScopeDenied
		}
		var err error
		message := "已登记本轮采用的来源。"
		switch params.Action {
		case "read_original", "include_original":
			message, err = sources.originalEvidence(ctx, params.Refs, params.Offset, params.Action == "include_original")
			if errors.Is(err, errOriginalTooLarge) {
				data := map[string]any{
					"code":      "budget",
					"dispatch":  "none",
					"retryable": false,
					"next":      "原文超出单次交付上限，请明确说明限制，按来源分开选择或用 read_original 分页读取，不要重复外询。",
					"reason":    "原文合计超过单次交付上限",
				}
				raw, _ := json.Marshal(data)
				return &types.ToolResult{Error: string(raw), Data: data}, nil
			}
		case "cite":
			err = sources.cite(params.Refs)
		case "read_file":
			if len(params.Refs) != 1 {
				return tools.MemberFailure("invalid", "none"), ErrScopeDenied
			}
			message, err = sources.ReadFile(ctx, params.Refs[0])
		case "deliver_files", "save_files":
			err = sources.SelectFiles(params.Refs, params.Action == "save_files")
			message = "已登记文件。最终状态以逐件回执为准。"
		default:
			return tools.MemberFailure("invalid", "none"), ErrScopeDenied
		}
		if err != nil {
			return tools.MemberFailure("denied", "none"), ErrScopeDenied
		}
		return &types.ToolResult{Success: true, Output: message, Data: map[string]any{"display_type": "product_consultation"}}, nil
	}
	maxBatch, maxTurnCalls := l.ExternalPolicyLimits()
	if len(params.Refs) != 0 || len(params.Assignments) == 0 || len(params.Assignments) > maxBatch {
		return tools.MemberFailure("invalid", "none"), ErrScopeDenied
	}
	total, perMember := ExternalTurnBudget(l.iterations, maxTurnCalls)
	if len(params.Assignments) > total {
		return tools.MemberFailure("budget", "none"), nil
	}
	// Reject only invalid request calls with actionable guidance; never latch the
	// entire turn so subsequent valid read-only consult calls can still proceed.
	l.mu.Lock()
	defer l.mu.Unlock()
	integration := l.integrationPort(ctx)
	for _, part := range params.Assignments {
		if part.Intent == OctoRelayRequest && l.textOnly {
			return leadClarifyFailure(
				tools.ReasonAttachmentRequestBlocked,
				OctoExternalAccessFixPath(OctoAccessBlockerAttachmentRequest)+" 本轮仍可继续发起只读 consult 咨询。",
			), nil
		}
		if part.Intent == OctoRelayRequest && (len(params.Assignments) != 1 || part.ContinueTopic || l.started) {
			return leadClarifyFailure(
				"request must send the employee's exact message to a single target without prior external sends",
				"向员工展示待原样转发的完整句子与唯一目标，确认后再单独发送；本轮仍可继续发起只读 consult 咨询。",
			), nil
		}
	}
	var assignments []ProductAssignment
	seen := map[string]bool{}
	for _, part := range params.Assignments {
		if part.Ref == "" {
			return tools.MemberFailureWithGuidance(
				"invalid", "none",
				"target ref must not be empty",
				"请调用 list 查看本轮可用的外部成员 ext_* 引用编号后重试。",
			), ErrScopeDenied
		}
		if seen[part.Ref] {
			return tools.MemberFailureWithGuidance(
				"invalid", "none",
				"duplicate target in assignments",
				"同一批不能对同一外部目标重复派发任务，请合并问题或拆分为单目标调用。",
			), ErrScopeDenied
		}
		if len(params.Assignments) != 1 && part.ContinueTopic {
			return tools.MemberFailureWithGuidance(
				"invalid", "none",
				"continue_topic requires a single assignment",
				"追问仅支持单目标调用，请仅保留 1 项任务或改用 action=followup。",
			), ErrScopeDenied
		}
		if !l.started && part.ContinueTopic {
			return tools.MemberFailureWithGuidance(
				"invalid", "none",
				"continue_topic requires a prior dispatched turn",
				"首次向目标提问请勿设置 continue_topic=true，请先发起首轮 consult 咨询。",
			), ErrScopeDenied
		}
		seen[part.Ref] = true
		var matched *ProductCapability
		for i := range l.cards {
			c := &l.cards[i]
			if c.Ref == part.Ref && c.Target.Enabled {
				matched = c
				break
			}
		}
		if matched == nil {
			if len(l.cards) == 0 && (l.blockedReason != "" || l.blockedFixPath != "") {
				return leadBlockedDiscoveryFailure(l.blockedReason, l.blockedFixPath), ErrScopeDenied
			}
			return tools.MemberFailure("invalid_ref", "none"), ErrScopeDenied
		}
		auth := ""
		if part.Intent == OctoRelayRequest {
			if part.ContinueTopic {
				return tools.MemberFailure("invalid", "none"), ErrScopeDenied
			}
			auth = l.original
		}
		q, valid := prepareOctoLeadAssignment(integration, part, l.original, auth)
		if !valid && (part.Intent == OctoRelayRequest || integration.RequiresIntactMandate(l.original, part.Question)) {
			return leadClarifyFailure(
				"request must send the employee's exact message and preserve all conditions without omission",
				"向员工展示待原样转发的完整句子与唯一目标，确认后再单独发送；若只需查状态或口径，可改用 consult 且不得删减前置条件。",
			), nil
		}
		if !valid {
			return tools.MemberFailureWithGuidance(
				"invalid", "none",
				"invalid question for external consultation",
				"请为每个外部目标编写独立、明确的问题后再重试。",
			), ErrScopeDenied
		}
		if len(params.Assignments) > 1 && (strings.TrimSpace(q) == strings.TrimSpace(l.original) || leadQuestionBroadcastsOriginal(l.original, q)) {
			return tools.MemberFailureWithGuidance(
				"invalid", "none",
				"cannot broadcast full original question across multiple targets",
				"不能把包含多个产品的完整原问题原样群发给多个外部目标；请按各目标职责拆分为独立子问题，或改为单目标提问。",
			), ErrScopeDenied
		}
		assignments = append(assignments, ProductAssignment{
			Target:        matched.Target,
			Question:      q,
			ContinueTopic: part.ContinueTopic,
			Intent:        part.Intent,
			Authorization: auth,
		})
	}
	if l.started {
		if l.halted {
			return tools.MemberFailure("unknown", "unknown"), nil
		}
		if l.adding || !l.pending.Load() {
			select {
			case <-l.done:
				return l.failure("closed"), nil
			default:
				return tools.MemberFailure("waiting", "unknown"), nil
			}
		}
		if l.appendBatch == nil {
			return tools.MemberFailure("invalid", "none"), nil
		}
		prior := append(slices.Clone(l.assignments), l.extra...)
		for _, a := range prior {
			if a.Intent == OctoRelayRequest {
				return tools.MemberFailure("closed", "none"), nil
			}
		}
		if len(prior)+len(assignments) > total {
			return tools.MemberFailure("budget", "none"), nil
		}
		var newTargets []ProductAssignment
		for i, task := range assignments {
			for _, prev := range assignments[:i] {
				if prev.Target.ID == task.Target.ID {
					return tools.MemberFailureWithGuidance(
						"invalid", "none",
						"duplicate target in assignments",
						"同一批不能对同一外部目标重复派发任务，请合并问题或拆分为单目标调用。",
					), ErrScopeDenied
				}
				if !integration.IndependentLeadTasks(l.original, prev.Question, prev.Intent, task.Question, task.Intent) {
					return tools.MemberFailureWithGuidance(
						"invalid", "none",
						"cannot broadcast full original question or conflicting tasks across targets",
						"不能将完整原问题原样群发给多个外部目标，请按各目标职责拆分为独立子问题后重试。",
					), ErrScopeDenied
				}
			}
			var turns int
			for _, a := range prior {
				if !integration.IndependentLeadTasks(l.original, a.Question, a.Intent, task.Question, task.Intent) {
					return tools.MemberFailureWithGuidance(
						"invalid", "none",
						"cannot broadcast full original question or conflicting tasks across targets",
						"不能将完整原问题原样群发给多个外部目标，请按各目标职责拆分为独立子问题后重试。",
					), ErrScopeDenied
				}
				if a.Target.ID != task.Target.ID {
					continue
				}
				turns++
				if sameAssignment(a.Question, task.Question) {
					return tools.MemberFailure("duplicate", "none"), nil
				}
			}
			if turns >= perMember {
				return tools.MemberFailure("budget", "none"), nil
			}
			if task.ContinueTopic != (turns > 0) {
				return tools.MemberFailure("invalid", "none"), nil
			}
			if turns == 0 {
				newTargets = append(newTargets, task)
			}
		}
		release, failure := l.reserve(ctx, len(prior), assignments)
		if failure != nil {
			return failure, nil
		}
		defer release()
		if len(newTargets) > 0 && !sources.reserveWithLimit(newTargets, total) {
			return tools.MemberFailure("invalid", "none"), ErrScopeDenied
		}
		if len(assignments) == 1 && assignments[0].Intent == OctoRelayRequest {
			sources.expectReceipt()
		}
		l.adding = true
		raw, err := func() (string, error) {
			l.mu.Unlock()
			defer func() { l.mu.Lock(); l.adding = false }()
			return l.appendBatch(prior, assignments)
		}()
		if err != nil {
			if errors.Is(err, ErrOctoRelayNotSent) {
				sources.releaseTargets(newTargets)
				logger.Warnf(ctx, "[IM] Product consultation appendBatch aborted before send")
				return tools.MemberFailure("unavailable", "none"), nil
			}
			if errors.Is(err, ErrOctoRelayRevoked) {
				l.halted = true
				return tools.MemberFailure("denied", "none"), nil
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return tools.MemberFailure("timeout", "unknown"), nil
			}
			l.halted = true
			return tools.MemberFailure("unknown", "unknown"), nil
		}
		l.extra = append(l.extra, assignments...)
		return leadEvidenceToolResult(raw), nil
	}
	for i, task := range assignments {
		for _, first := range assignments[:i] {
			if first.Target.ID == task.Target.ID {
				return tools.MemberFailureWithGuidance(
					"invalid", "none",
					"duplicate target in assignments",
					"同一批不能对同一外部目标重复派发任务，请合并问题或拆分为单目标调用。",
				), ErrScopeDenied
			}
			if !integration.IndependentLeadTasks(l.original, first.Question, first.Intent, task.Question, task.Intent) {
				return tools.MemberFailureWithGuidance(
					"invalid", "none",
					"cannot broadcast full original question or conflicting tasks across targets",
					"不能将完整原问题原样群发给多个外部目标，请按各目标职责拆分为独立子问题后重试。",
				), ErrScopeDenied
			}
		}
	}
	release, failure := l.reserve(ctx, 0, assignments)
	if failure != nil {
		return failure, nil
	}
	defer release()
	if !sources.reserveWithLimit(assignments, total) {
		return tools.MemberFailure("duplicate", "none"), nil
	}
	for _, task := range assignments {
		if task.Intent == OctoRelayRequest {
			sources.expectReceipt()
		}
	}
	l.assignments = assignments
	l.started = true
	go func() {
		defer close(l.done)
		// The registry cannot recover panics on a separate goroutine.
		defer func() {
			if recover() != nil {
				logger.Errorf(l.ctx, "[IM] Product consultation interrupted")
				l.cancel()
			}
		}()
		l.run()
	}()
	l.mu.Unlock()
	defer l.mu.Lock()
	return l.waitEvidence(ctx)
}

func (l *leadConsultation) waitEvidence(ctx context.Context) (*types.ToolResult, error) {
	select {
	case <-ctx.Done():
		l.cancel()
		return nil, ctx.Err()
	case <-l.done:
		if l.stopped.Load() {
			return nil, context.Canceled
		}
		if l.confirmed.Load() > 0 {
			return l.failure("delivery_failed"), nil
		}
		return l.failure("no_answer"), nil
	case evidence := <-l.evidence:
		l.pending.Store(true)
		return leadEvidenceToolResult(evidence), nil
	}
}

func sameAssignment(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(strings.TrimSpace(a), "。！？?!"), strings.TrimRight(strings.TrimSpace(b), "。！？?!"))
}

func leadEvidenceToolResult(evidence string) *types.ToolResult {
	var refs []string
	var targets []string
	seenTarget := map[string]bool{}
	refSource := map[string]string{}
	var rows []struct {
		Ref    string `json:"source_ref"`
		Source string `json:"source"`
	}
	if json.Unmarshal([]byte(evidence), &rows) == nil {
		for _, r := range rows {
			name := strings.TrimSpace(r.Source)
			if externalMarker.FindString(r.Ref) == r.Ref && r.Ref != "" {
				if prev, dup := refSource[r.Ref]; dup && name != "" && prev != "" && prev != name {
					return tools.MemberFailure("denied", "none")
				}
				if _, seen := refSource[r.Ref]; !seen {
					refs = append(refs, r.Ref)
					refSource[r.Ref] = name
				} else if name != "" && refSource[r.Ref] == "" {
					refSource[r.Ref] = name
				}
			}
			if name != "" && !seenTarget[name] {
				seenTarget[name] = true
				targets = append(targets, name)
			}
		}
	}
	if externalMarker.MatchString(evidence) {
		// Keep all opaque handles together ahead of a long batch. A head/tail
		// preview must still let the Lead read a middle source without resending.
		if len(evidence) > tools.DefaultMaxToolOutput && len(refs) > 0 {
			evidence = "本轮来源（如有省略，用 read_original 分页核对）：" + strings.Join(refs, "、") + "\n" + evidence
		}
		evidence = "采纳下列证据时，必须在对应结论后复制该条 source_ref 的完整值（含括号），由服务端转换为署名。若材料无关则不引用。\n" + evidence
	}
	status := "ok"
	if len(rows) > 0 && len(refs) == 0 {
		status = "empty"
	}
	data := map[string]any{
		"display_type": "product_consultation",
		"source_count": len(refs),
		"status":       status,
	}
	if len(targets) > 0 {
		data["targets"] = targets
	}
	// Only the live Lead receives product evidence. Persist safe summary
	// metadata, not the private answer, for conversation history and replay.
	return &types.ToolResult{Success: true, Output: evidence, Data: data}
}

func (l *leadConsultation) review(ctx context.Context, evidence string) (string, error) {
	if l.reviewed || strings.TrimSpace(evidence) == "" {
		return "", ErrScopeDenied
	}
	l.reviewed = true
	select {
	case l.evidence <- evidence:
	case <-ctx.Done():
		return "", ctx.Err()
	case <-l.ctx.Done():
		return "", l.ctx.Err()
	}
	select {
	case answer := <-l.answer:
		if strings.TrimSpace(answer) == "" || strings.TrimSpace(answer) == "NO_REPLY" {
			return "", ErrScopeDenied
		}
		l.approved = answer
		return answer, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-l.ctx.Done():
		return "", l.ctx.Err()
	}
}

func (l *leadConsultation) complete(text string) error {
	select {
	case l.answer <- text:
	case <-l.done:
		return ErrScopeDenied
	case <-l.ctx.Done():
		return l.ctx.Err()
	}
	<-l.done
	if !l.delivered {
		return ErrScopeDenied
	}
	return nil
}

func (l *leadConsultation) close() {
	l.cancel()
	l.mu.Lock()
	started := l.started
	l.mu.Unlock()
	if started {
		<-l.done
	}
}
