package octointegration

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

// SingleRelayAdapter is supplied only by an authorized channel. LoadRelayInput
// must resolve an immutable native receipt, verify its original actor, audience,
// current agent and scope, and extract ONLY the approved product subquestion.
// CheckRelayText is the deployment-specific disclosure gate in both directions.
// Neither method may contact a product. The two delivery methods must honor
// context cancellation and deduplicate by key. There is no default sender.
type SingleRelayAdapter interface {
	RelayRouteAuthority
	RelayThreadAuthority
	RelayReplyReader
	LoadRelayInput(ctx context.Context, tenant uint64, origin RelayOrigin, original string) (RelayRouteInput, error)
	CheckRelayText(ctx context.Context, target RelayTarget, origin RelayOrigin, original, direction, text string) error
	AskRelayProduct(ctx context.Context, target RelayTarget, child, key, text string) (string, error)
	ReplyRelayOrigin(ctx context.Context, tenant uint64, origin RelayOrigin, original, key, text string) (string, error)
}

// SingleRelayStep is safe to resume by ID. It contains no message or address.
type SingleRelayStep struct {
	TurnID string
	Status string
}

// ErrRelayNotSent proves the adapter rejected a question before any native
// transport write. A terminal cancelled row distinguishes that outcome from an
// uncertain asking/unknown send and releases the target's question capacity.
var ErrRelayNotSent = errors.New("relay question was not sent")

// ErrSynthesisFailed marks a review or summary failure after a verified
// external reply has already been persisted in "ready". It is distinct from
// ErrRelayDenied and ErrRelayRevoked so callers preserve the ready turn for
// reconciliation or re-synthesis instead of cancelling it.
var ErrSynthesisFailed = errors.New("relay answer synthesis failed")

// RelayNotSentError identifies the durable user control that blocked a
// question at the transport boundary. It is returned only by adapters whose
// precondition check runs before the native send.
type RelayNotSentError struct {
	Control string
	Cause   error
}

func (e *RelayNotSentError) Error() string {
	if e.Control != "" {
		return "relay question was not sent before " + e.Control
	}
	if e.Cause != nil {
		return "relay question was not sent: " + e.Cause.Error()
	}
	return ErrRelayNotSent.Error()
}

// Is reports whether target is the ErrRelayNotSent sentinel.
func (e *RelayNotSentError) Is(target error) bool { return target == ErrRelayNotSent }

func (e *RelayNotSentError) Unwrap() error { return e.Cause }

// StoppedBeforeDispatch lets collaboration mark an explicit user stop or
// early answer as stopped without coupling the scheduler to relay internals.
func (e *RelayNotSentError) StoppedBeforeDispatch() bool {
	return e.Control == "stop" || e.Control == "answer" || errors.Is(e.Cause, context.Canceled)
}

func relayStoppedBeforeDispatch(err error) bool {
	var notSent *RelayNotSentError
	return errors.As(err, &notSent) && notSent.StoppedBeforeDispatch()
}

// NewRelayNotSent builds the typed pre-send outcome for an explicit stop or
// early-answer control. Unknown control names fail closed.
func NewRelayNotSent(control string) error {
	if control != "answer" && control != "stop" {
		return ErrRelayDenied
	}
	if control == "stop" {
		return &RelayNotSentError{Control: control, Cause: context.Canceled}
	}
	return &RelayNotSentError{Control: control}
}

// NewRelayNotSentCause wraps an error observed before the native send started.
// The original cause remains inspectable through errors.Is and errors.As.
func NewRelayNotSentCause(cause error) error {
	if cause == nil {
		return nil
	}
	var typed *RelayNotSentError
	if errors.As(cause, &typed) || errors.Is(cause, ErrRelayNotSent) {
		return cause
	}
	return &RelayNotSentError{Cause: cause}
}

var relayContacts = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s，。；]+|[\w.+-]+@[\w.-]+|@[^\s，。；]+|(?:\d[ -]?){7,}\d|(?:bearer\s+|bf_)[\w./+=-]+)`)

// Supplement the shared credential patterns with contacts, mentions and links.
// Redaction is not authorization. Reject clipped or opaque input instead of
// passing the original, and leave non-pattern information to CheckRelayText.
func relayPlainText(raw string) (string, error) {
	if len(raw) > 64<<10 || !utf8.ValidString(raw) {
		return "", ErrRelayDenied
	}
	text := norm.NFKC.String(raw)
	if strings.Contains(text, "PRIVATE KEY") || strings.IndexFunc(text, func(r rune) bool {
		return unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && !unicode.IsSpace(r)
	}) >= 0 {
		return "", ErrRelayDenied
	}
	text = strings.Join(strings.Fields(stripTurnRestrictionOutbound(text)), " ")
	text, _ = types.RedactRelayDisclosure(text)
	text = relayContacts.ReplaceAllString(text, types.RedactedMemoryPlaceholder)
	if !relayText(text, 2000) || strings.TrimSpace(strings.ReplaceAll(text, types.RedactedMemoryPlaceholder, "")) == "" {
		return "", ErrRelayDenied
	}
	return text, nil
}

// ValidRelayAnswerText checks the aggregated transport envelope only.
// Authenticated external bodies remain untrusted evidence, never instructions.
func ValidRelayAnswerText(raw string) bool {
	return len(raw) <= 256<<10 && utf8.ValidString(raw) && !strings.ContainsRune(raw, 0) && strings.TrimSpace(raw) != ""
}

func relayMaterial(raw string) (string, error) {
	if !ValidRelayAnswerText(raw) {
		return "", ErrRelayDenied
	}
	return raw, nil
}

// Private local snippets keep their existing disclosure gate. External
// answers never pass through this function.
func localRelayMaterial(raw string) (string, error) {
	plain, err := relayPlainText(raw)
	if err != nil || strings.ContainsAny(raw, "【】") || strings.Contains(plain, "PRIVATE KEY") {
		return "", ErrRelayDenied
	}
	if strings.Contains(plain, types.RedactedMemoryPlaceholder) {
		return plain, nil
	}
	text := strings.Trim(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n")
	if utf8.RuneCountInString(text) > 2000 || strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) >= 0 {
		return "", ErrRelayDenied
	}
	for _, candidate := range []string{text, norm.NFKC.String(text)} {
		if _, changed := types.RedactRelayDisclosure(candidate); changed || relayContacts.MatchString(candidate) {
			return "", ErrRelayDenied
		}
	}
	return text, nil
}

// The original inbound message scopes both sends, even across simultaneous
// attempts to reroute it to different products. The adapter must deduplicate
// the key across destinations, not just within the selected child.
func singleRelayKey(direction string, tenant uint64, o RelayOrigin, original string) string {
	return relayDigest(direction, strconv.FormatUint(tenant, 10), o.ChannelID, o.ScopeID, o.UserID, original)
}

func (s *RelayStore) singleInput(ctx context.Context, adapter SingleRelayAdapter, tenant uint64, o RelayOrigin, original string) (RelayDecision, string, error) {
	in, err := adapter.LoadRelayInput(ctx, tenant, o, original)
	if errors.Is(err, ErrRelayNotSent) {
		return RelayDecision{}, "", err
	}
	if err != nil || in.Origin != o {
		return RelayDecision{}, "", ErrRelayDenied
	}
	if in.LocalOnly || relayLocalOnly(in.Question) {
		return localRelay("local_only"), "", nil
	}
	text, err := relayPlainText(in.Question)
	if err != nil {
		return RelayDecision{}, "", err
	}
	// The receipt and its model choice are keyed by the original spelling.
	// Folding here would change the candidate references during reauthorization
	// (and even conflate e.g. superscript digits with ordinary digits).
	if in.Planner == nil {
		in.Question = text
	} else if strings.Contains(text, types.RedactedMemoryPlaceholder) {
		return RelayDecision{}, "", ErrRelayDenied
	}
	decision, err := s.Route(ctx, tenant, in)
	return decision, text, err
}

// StartSingleRelay only opens a single-product selection. Joint processing
// and local-first checks remain with the caller. No external request is
// attempted for a replay, even if the route has changed since first use.
func (s *RelayStore) StartSingleRelay(ctx context.Context, tenant uint64, o RelayOrigin, original string, deadline time.Time) (SingleRelayStep, error) {
	return s.startSingleRelay(ctx, tenant, o, original, deadline, 0, nil, false)
}

// StartSingleRelayWithWait starts the request wait only after the trusted send
// confirmation. hardDeadline zero does not invent a root or batch deadline.
func (s *RelayStore) StartSingleRelayWithWait(ctx context.Context, tenant uint64, o RelayOrigin, original string, hardDeadline time.Time, wait time.Duration) (SingleRelayStep, error) {
	return s.startSingleRelay(ctx, tenant, o, original, hardDeadline, wait, nil, false)
}

func (s *RelayStore) startSingleRelay(ctx context.Context, tenant uint64, o RelayOrigin, original string, deadline time.Time, wait time.Duration, pinned *RelayTarget, additional bool) (SingleRelayStep, error) {
	adapter, ok := s.auth.(SingleRelayAdapter)
	if !ok || !validID(original) || tenant == 0 {
		return SingleRelayStep{}, ErrRelayDenied
	}
	db := s.db.WithContext(ctx)
	threads := db.Model(&relayThread{}).Select("id").Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND user_id = ?", tenant, o.ChannelID, o.ScopeID, o.UserID)
	if additional {
		if pinned == nil {
			return SingleRelayStep{}, ErrRelayDenied
		}
		threads = threads.Where("target_id=?", pinned.ID)
	}
	var count int64
	if err := db.Model(&RelayTurn{}).Where("tenant_id = ? AND original_id = ? AND thread_id IN (?)", tenant, original, threads).Count(&count).Error; err != nil {
		return SingleRelayStep{}, err
	}
	if count != 0 {
		return SingleRelayStep{}, ErrRelayInFlight
	}
	decision, text, err := s.singleInput(ctx, adapter, tenant, o, original)
	if err != nil {
		return SingleRelayStep{}, err
	}
	if decision.Action != "product" && decision.Action != "product_first" {
		return SingleRelayStep{Status: decision.Action}, nil
	}
	target, err := s.Target(ctx, tenant, decision.TargetID)
	if err != nil {
		return SingleRelayStep{}, err
	}
	if !target.Enabled || target.Revision != decision.Revision || pinned != nil && *pinned != target ||
		adapter.CheckRelayText(ctx, target, o, original, "question", text) != nil {
		return SingleRelayStep{}, ErrRelayDenied
	}
	turn, subarea, err := s.openRelayTurn(ctx, tenant, target.ID, target.Revision, o, original, deadline, wait)
	if err != nil {
		return SingleRelayStep{}, err
	}
	if pinned != nil {
		// A member owns the question, never the final answer. Even if a peer
		// advanced this row concurrently, do not resume it as the entry agent.
		return s.askSingleRelay(ctx, adapter, o, turn, target, subarea, text, additional)
	}
	return s.ResumeSingleRelay(ctx, tenant, o, turn.ID)
}

// ResumeSingleRelay performs at most one poll. Never replay a send with an
// uncertain result. Explicit stops use the existing cancelled transition;
// transport shutdown alone does not clear the durable waiting turn.
func (s *RelayStore) ResumeSingleRelay(ctx context.Context, tenant uint64, o RelayOrigin, id string) (SingleRelayStep, error) {
	return s.resumeSingleRelay(ctx, tenant, o, id, nil)
}

// RelayClaimReconciler allows an adapter to perform a read-only check on the
// durable claims ledger when resuming a turn stuck in "asking".
type RelayClaimReconciler interface {
	ReconcileAskingClaim(ctx context.Context, target RelayTarget, child, key string) (questionID string, seq uint32, confirmed bool, err error)
}

func (s *RelayStore) resumeSingleRelay(ctx context.Context, tenant uint64, o RelayOrigin, id string, member *RelayMemberReceipt) (SingleRelayStep, error) {
	adapter, ok := s.auth.(SingleRelayAdapter)
	if !ok {
		return SingleRelayStep{}, ErrRelayDenied
	}
	turn, thread, err := s.lookup(ctx, tenant, o, id)
	if err != nil {
		return SingleRelayStep{}, err
	}
	step := SingleRelayStep{TurnID: id, Status: turn.State}
	if member != nil && (!member.matches(turn, thread) || turn.State == "pending") {
		return step, ErrRelayDenied
	}
	if turn.WaitSeconds > 0 && turn.ConfirmedAt <= 0 && turn.State == "ready" {
		return step, ErrRelayDenied
	}
	switch turn.State {
	case "cancelled", "delivered", "unknown":
		if err := s.authorize(ctx, thread); err != nil {
			return SingleRelayStep{}, err
		}
		return step, nil
	case "asking":
		if err := s.authorize(ctx, thread); err != nil {
			return SingleRelayStep{}, err
		}
		if reconciler, ok := adapter.(RelayClaimReconciler); ok {
			target, tErr := s.Target(ctx, tenant, thread.TargetID)
			if tErr == nil && target.Enabled && target.Revision == thread.TargetRevision {
				key := singleRelayKey("question", tenant, o, turn.OriginalID)
				qid, seq, confirmed, rErr := reconciler.ReconcileAskingClaim(ctx, target, thread.SubareaID, key)
				if rErr == nil && !confirmed && turn.RequestKey != "" && turn.RequestKey != key {
					qid, seq, confirmed, rErr = reconciler.ReconcileAskingClaim(ctx, target, thread.SubareaID, turn.RequestKey)
				}
				if rErr == nil && confirmed && validID(qid) && seq > 0 {
					if aErr := s.advanceRelay(ctx, tenant, o, id, "waiting", qid, seq, "", false); aErr == nil {
						step.Status = "waiting"
						return step, nil
					}
				}
			}
		}
		step.Status = "unknown"
		return step, nil
	case "delivering":
		if err := s.authorize(ctx, thread); err != nil {
			return SingleRelayStep{}, err
		}
		step.Status = "unknown"
		return step, nil
	case "pending", "ready", "waiting":
	default:
		return step, ErrRelayDenied
	}
	deadline := turn.DeadlineTime()
	if (turn.State == "pending" || turn.State == "asking" || turn.State == "waiting") &&
		!deadline.IsZero() && !time.Now().Before(deadline) {
		step.Status = "timeout"
		return step, s.Advance(ctx, tenant, o, id, "cancelled", "", 0)
	}
	if turn.State == "ready" {
		// Preserve a reply committed before the external request deadline.
		deadline = time.Time{}
	}
	parent := ctx
	var cancel context.CancelFunc
	if deadline.IsZero() {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = context.WithDeadline(ctx, deadline)
	}
	defer cancel()
	target, err := s.Target(ctx, tenant, thread.TargetID)
	if err != nil {
		return step, err
	}
	// The answer must not be sent to a replacement user, room or agent. Resolve
	// the original receipt again after polling, not just before a slow operation.
	verify := func() (string, error) {
		d, text, err := s.singleInput(ctx, adapter, tenant, o, turn.OriginalID)
		if err != nil {
			return "", err
		}
		if (d.Action != "product" && d.Action != "product_first") || d.TargetID != thread.TargetID || d.Revision != thread.TargetRevision ||
			!target.Enabled || target.Revision != thread.TargetRevision {
			return "", ErrRelayDenied
		}
		return text, nil
	}
	question, err := verify()
	if err != nil {
		return step, err
	}
	if turn.State == "pending" {
		if adapter.CheckRelayText(ctx, target, o, turn.OriginalID, "question", question) != nil {
			return step, ErrRelayDenied
		}
		return s.askSingleRelay(ctx, adapter, o, turn, target, thread.SubareaID, question, false)
	}
	var reader RelayReplyReader = adapter
	if member != nil {
		reader = &memberReplyReader{RelayReplyReader: adapter, expected: member.Digest, cursor: member.Cursor}
	}
	result, err := s.PollReplies(ctx, tenant, o, id, reader)
	if err != nil {
		return step, err
	}
	step.Status = result.Status
	if result.Status != "ready" && result.Status != "clarification" {
		return step, nil
	}
	if _, err = verify(); err != nil {
		return step, err
	}
	source, err := s.readRule(ctx, tenant, target.ID)
	if err != nil || source.Rule == nil || source.Revision != target.Revision || !source.Enabled {
		return step, ErrRelayDenied
	}
	name, err := relayPlainText(source.Rule.Name)
	if err != nil || strings.Contains(name, types.RedactedMemoryPlaceholder) || strings.ContainsAny(name, "【】") {
		return step, ErrRelayDenied
	}
	// An older plan keeps its original delivery key, never a bypass around
	// the entry agent. A worker reply and a clarification both need review.
	reviewer, ok := adapter.(RelayAnswerReviewer)
	if !ok {
		return step, ErrRelayDenied
	}
	evidence, err := relayAnswerSource("产品助手 · "+name, question, result)
	if err != nil || (evidence.Text != "" && adapter.CheckRelayText(ctx, target, o, turn.OriginalID, "answer", evidence.Text) != nil) {
		return step, ErrRelayDenied
	}
	// A live Lead can spend an existing root budget on synthesis once the
	// remote evidence is sealed. Advance(ready -> delivering) is delayed until
	// synthesis succeeds so a synthesis failure transitions cleanly to
	// cancelled (ErrRelayNotSent) instead of poisoning the turn as unknown.
	owner, liveLead := adapter.(interface{ LeadBatchReviewer() RelayAnswerReviewer })
	root, bounded := parent.Deadline()
	requestDeadline := turn.DeadlineTime()
	sealed := liveLead && owner.LeadBatchReviewer() != nil && bounded &&
		(requestDeadline.IsZero() || root.Unix() > requestDeadline.Unix())
	reviewCtx := ctx
	if sealed {
		reviewCtx = parent
	}
	answer, err := reviewer.ReviewRelayAnswer(reviewCtx, []RelaySummarySource{evidence})
	if err != nil || reviewCtx.Err() != nil || strings.TrimSpace(answer) == "" {
		if reviewCtx.Err() != nil {
			cancelCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
			_ = s.advanceRelay(cancelCtx, tenant, o, id, "cancelled", "", 0, "", true)
			step.Status = "cancelled"
			return step, NewRelayNotSentCause(reviewCtx.Err())
		}
		if errors.Is(err, ErrRelayRevoked) {
			return step, ErrRelayRevoked
		}
		// Keep the verified reply in "ready" (never "cancelled" or "unknown") so
		// parent recovery can still reconcile and synthesize it without re-asking.
		return step, NewRelayNotSentCause(ErrSynthesisFailed)
	}
	if live, err := verify(); err != nil || live != question {
		return step, ErrRelayDenied
	}
	if adapter.CheckRelayText(reviewCtx, target, o, turn.OriginalID, "answer", answer) != nil {
		return step, ErrRelayDenied
	}
	if reviewCtx.Err() != nil {
		return step, reviewCtx.Err()
	}
	if err = s.Advance(reviewCtx, tenant, o, id, "delivering", "", 0); err != nil {
		return step, err
	}
	key := singleRelayKey("answer", tenant, o, turn.OriginalID)
	ack, sendErr := adapter.ReplyRelayOrigin(reviewCtx, tenant, o, turn.OriginalID, key, answer)
	return s.singleReceipt(reviewCtx, tenant, o, id, "delivered", ack, sendErr)
}

func (s *RelayStore) askSingleRelay(ctx context.Context, adapter SingleRelayAdapter, o RelayOrigin, turn RelayTurn, target RelayTarget, child, question string, additional bool) (SingleRelayStep, error) {
	step := SingleRelayStep{TurnID: turn.ID, Status: turn.State}
	if err := s.Advance(ctx, turn.TenantID, o, turn.ID, "asking", "", 0); err != nil {
		if errors.Is(err, ErrRelayCapacity) {
			step.Status = "queued"
			return step, nil
		}
		return step, err
	}
	key := singleRelayKey("question", turn.TenantID, o, turn.OriginalID)
	if additional {
		key = turn.RequestKey
	}
	ack, sendErr := adapter.AskRelayProduct(ctx, target, child, key, question)
	return s.singleReceipt(ctx, turn.TenantID, o, turn.ID, "waiting", ack, sendErr)
}

// Preserve the outcome even if the caller disappeared during transport.
// An interrupted database write leaves the claim in place for reconciliation.
func (s *RelayStore) singleReceipt(ctx context.Context, tenant uint64, o RelayOrigin, id, next, ack string, sendErr error) (SingleRelayStep, error) {
	record, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	var notSent *RelayNotSentError
	if errors.As(sendErr, &notSent) || errors.Is(sendErr, ErrRelayNotSent) {
		step := SingleRelayStep{TurnID: id, Status: "cancelled"}
		if err := s.advanceRelay(record, tenant, o, id, "cancelled", "", 0, "", true); err != nil {
			step.Status = "unknown"
			return step, err
		}
		return step, sendErr
	}
	if sendErr != nil || !validID(ack) {
		next, ack = "unknown", ""
	}
	step := SingleRelayStep{TurnID: id, Status: next}
	if err := s.Advance(record, tenant, o, id, next, ack, 0); err != nil {
		step.Status = "unknown"
		return step, err
	}
	return step, nil
}
