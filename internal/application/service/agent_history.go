package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttoken "github.com/Tencent/WeKnora/internal/agent/token"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// agentHistoryPageSize is how many rows one backwards page reads. A turn is
// two rows plus one per steered message.
const agentHistoryPageSize = 200

// agentHistoryMaxRows bounds one load however the session is shaped. The token
// budget normally stops the read long before this; a run of turns that never
// completed contributes no tokens and would otherwise page the whole session.
const agentHistoryMaxRows = 5000

var agentHistoryThinkTagRegex = regexp.MustCompile(`(?s)<think>.*?</think>`)

// LoadAgentHistory rebuilds the multi-turn LLM context for an Agent-mode
// session directly from the persistent messages table. The result is a
// chronologically ordered list of chat.Message entries suitable for prepending
// to the current turn (without system prompt; the engine adds that itself).
//
// For each reusable turn it emits the user's messages and the canonical
// final answer. Closed turns carry no answer or tool output. Ordinary
// Agent sessions also replay intermediate answers and
// OpenAI-shaped tool calls/results. In a scoped IM knowledge session, previous
// tool calls/results are omitted: a new turn must retrieve from its currently
// authorized knowledge scope rather than inherit an old tool transcript.
//
// Turns lacking either user or assistant content are skipped. Turns are
// returned in chronological order.
//
// History is sized in tokens, not turns. When a turn carries a context
// checkpoint (a compaction summary persisted by an earlier run), history starts
// from it: the summary replaces that turn and everything before it. The newest
// turns after that are replayed while they fit tokenBudget. A turn left out
// is gone (neither replayed nor summarized), so the budget is the whole window
// (agent.HistoryTokenBudget), past the compaction threshold: overflow reaches
// the first round's compaction, which summarizes it into a new checkpoint.
// Compaction, not a turn count, keeps a long session in the window. Every
// replayed message is tagged with its turn's assistant message ID so this
// run's compaction can persist that checkpoint.
//
// Rows are read backwards a page at a time and stop at the checkpoint or once
// the budget is full, so a long session is never read whole. Turns are priced
// as the engine sends them, so retainRetrievalHistory must be the run's
// setting, and in the provider's tokens: estimates are scaled by the newest
// turn's measured ContextTokenScale, which is also returned so the engine's
// first compaction check uses the same scale. Budget and trigger must agree,
// or turns the loader drops can sit below a trigger that never fires.
//
// DB is treated as the single source of truth — there is no Redis/in-memory
// cache layer above this function. Callers are expected to invoke it once
// per turn before handing the messages to the agent engine.
func LoadAgentHistory(
	ctx context.Context,
	messageRepo interfaces.MessageRepository,
	sessionID string,
	tokenBudget int,
	retainRetrievalHistory bool,
) ([]chat.Message, float64, error) {
	if tokenBudget <= 0 {
		return []chat.Message{}, 0, nil
	}
	estimator, err := agenttoken.NewEstimator()
	if err != nil {
		return nil, 0, fmt.Errorf("load agent history: %w", err)
	}

	checkpoint := loadContextCheckpoint(ctx, messageRepo, sessionID)
	out := []chat.Message{}
	if checkpoint != nil {
		summary := historicalCheckpointSummary(checkpoint.ContextCheckpoint.Summary)
		if summary != "" {
			out = append(out, compaction.SummaryMessage(summary))
		}
	}

	var (
		// rows keeps only what grouping and ordering need; the full rows wait
		// in replay until their turn is replayed, then are released. A page of
		// stored rows can hold whole wiki pages that go out as one line each.
		rows         []*types.Message
		turns        []*agentHistoryTurn
		dropped      bool
		before       time.Time
		beforeID     string
		reachedStart bool
		scale        float64
		used         int
		replay       = newHistoryReplay(estimator, 0, retainRetrievalHistory)
	)
	replay.policy = historyPolicyFromContext(ctx)
	if tracker, ok := messageRepo.(scopedHistoryTracker); ok {
		replay.isScopedTurn = tracker.isScopedHistoryTurn
	}
	for len(rows) < agentHistoryMaxRows {
		page, err := messageRepo.ListMessagesBySessionBeforeCursorForLLM(
			ctx, sessionID, before, beforeID, agentHistoryPageSize,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("load agent history: %w", err)
		}
		if len(rows) == 0 {
			// Price everything in the provider's tokens, with the scale the
			// engine will start from, or loading and the first compaction
			// check disagree on where the window ends.
			scale = latestContextTokenScale(page)
			estimator.SetScale(scale)
			used = estimator.EstimateMessages(out)
			replay.budget = tokenBudget - used
		}
		for _, msg := range page {
			rows = append(rows, replay.track(msg))
		}
		reachedStart = len(page) < agentHistoryPageSize
		turns, dropped = replay.newestWithin(turnsAfterCheckpoint(completeHistoryTurns(rows, reachedStart), checkpoint))
		if reachedStart || dropped {
			break
		}
		oldest := page[len(page)-1]
		if checkpoint != nil && sortsAtOrBefore(oldest, checkpoint) {
			break
		}
		before, beforeID = oldest.CreatedAt, oldest.ID
	}

	for _, t := range turns {
		out = append(out, replay.messages(t)...)
		used += replay.tokens[t.assistant.ID]
	}
	checkpointID := ""
	if checkpoint != nil {
		checkpointID = checkpoint.ID
	}
	logger.Infof(ctx, "Agent history: %d turn(s), ~%d of %d tokens (scale %.2f), %d row(s) read, "+
		"checkpoint=%q, older turns dropped for the budget=%v",
		len(turns), used, tokenBudget, estimator.Scale(), len(rows), checkpointID, dropped)
	if checkpoint != nil && dropped {
		// Turns between the summary and the kept ones are missing. Normal
		// compaction keeps this from happening; it takes several turns in a
		// row whose compactions could not be persisted.
		logger.Warnf(ctx, "Agent history after checkpoint %s exceeds the budget; "+
			"older turns after it were dropped", checkpointID)
	}
	return out, scale, nil
}

// latestContextTokenScale is the scale the newest calibrated turn among rows
// measured (TokenUsage.ContextTokenScale), or 0 when none did. The first page
// holds the newest turns, so a session that calibrates at all has one there.
func latestContextTokenScale(rows []*types.Message) float64 {
	var newest *types.Message
	for _, msg := range rows {
		if msg.Role != "assistant" || msg.Usage == nil || msg.Usage.ContextTokenScale <= 0 {
			continue
		}
		if newest == nil || sortsAtOrBefore(newest, msg) {
			newest = msg
		}
	}
	if newest == nil {
		return 0
	}
	return newest.Usage.ContextTokenScale
}

// agentHistoryTurn is one stored turn. A turn is not always one user message.
// Mid-run steering persists every injected message under the running turn's
// request ID, so a turn can be user → tools → user → tools → answer. Keeping
// only the last user row would drop the original question from the next
// turn's context.
type agentHistoryTurn struct {
	users     []*types.Message
	assistant *types.Message
	createdAt time.Time
}

// completeHistoryTurns groups rows into completed turns, oldest first. Unless
// the read reached the session's first row, the turn owning the oldest row
// read may be missing its earlier rows — its original question above all — so
// it is left out. When that oldest row is itself a user message the turn is
// whole: steered messages are written after the turn's assistant row, so a
// user row older than it can only be the question, and a steered row with no
// assistant read after it leaves the turn incomplete anyway.
func completeHistoryTurns(rows []*types.Message, reachedStart bool) []*agentHistoryTurn {
	if len(rows) == 0 {
		return nil
	}
	partialRequest, dropPartial := "", false
	if !reachedStart {
		oldest := rows[0]
		for _, msg := range rows[1:] {
			if sortsAtOrBefore(msg, oldest) {
				oldest = msg
			}
		}
		if oldest.Role != "user" {
			partialRequest, dropPartial = oldest.RequestID, true
		}
	}

	turns := make(map[string]*agentHistoryTurn)
	for _, msg := range rows {
		if dropPartial && msg.RequestID == partialRequest {
			continue
		}
		t, ok := turns[msg.RequestID]
		if !ok {
			t = &agentHistoryTurn{}
			turns[msg.RequestID] = t
		}
		switch msg.Role {
		case "user":
			t.users = append(t.users, msg)
			if t.createdAt.IsZero() || msg.CreatedAt.Before(t.createdAt) {
				t.createdAt = msg.CreatedAt
			}
		case "assistant":
			t.assistant = msg
		}
	}

	complete := make([]*agentHistoryTurn, 0, len(turns))
	for _, t := range turns {
		if len(t.users) > 0 && t.assistant != nil && t.assistant.IsCompleted {
			sort.SliceStable(t.users, func(i, j int) bool {
				return t.users[i].CreatedAt.Before(t.users[j].CreatedAt)
			})
			complete = append(complete, t)
		}
	}
	sort.Slice(complete, func(i, j int) bool {
		return complete[i].createdAt.Before(complete[j].createdAt)
	})
	return complete
}

// sortsAtOrBefore reports whether msg sorts at or before boundary in the
// (created_at, id) order the backwards read pages in.
func sortsAtOrBefore(msg, boundary *types.Message) bool {
	return msg.CreatedAt.Before(boundary.CreatedAt) ||
		(msg.CreatedAt.Equal(boundary.CreatedAt) && msg.ID <= boundary.ID)
}

type scopedHistoryTracker interface {
	isScopedHistoryTurn(messageID string) bool
}

// historyReplay builds and prices each turn's replayed messages once, however
// many pages the read takes.
type historyReplay struct {
	estimator              *agenttoken.Estimator
	budget                 int
	retainRetrievalHistory bool
	policy                 historyPolicy
	isScopedTurn           func(string) bool
	built                  map[string][]chat.Message
	tokens                 map[string]int
	// full holds stored rows by ID until their turn is replayed.
	full map[string]*types.Message
}

func newHistoryReplay(
	estimator *agenttoken.Estimator, budget int, retainRetrievalHistory bool,
) *historyReplay {
	return &historyReplay{
		estimator:              estimator,
		budget:                 budget,
		retainRetrievalHistory: retainRetrievalHistory,
		built:                  make(map[string][]chat.Message),
		tokens:                 make(map[string]int),
		full:                   make(map[string]*types.Message),
	}
}

// track holds a stored row until its turn is replayed and returns the slim
// copy grouping works on.
func (r *historyReplay) track(msg *types.Message) *types.Message {
	r.full[msg.ID] = msg
	return &types.Message{
		ID:          msg.ID,
		RequestID:   msg.RequestID,
		Role:        msg.Role,
		CreatedAt:   msg.CreatedAt,
		IsCompleted: msg.IsCompleted,
	}
}

// messages replays one turn as the engine will send it (agent.HistoryAsSent),
// tagged with its assistant message ID, and releases the stored rows it was
// built from. Replaying what is sent, not what is stored, keeps pricing and
// loading on the same footing: a wiki page stored in full but sent as one line
// costs one line and is held in memory as one line.
func (r *historyReplay) messages(t *agentHistoryTurn) []chat.Message {
	id := t.assistant.ID
	if msgs, ok := r.built[id]; ok {
		return msgs
	}
	users := make([]*types.Message, len(t.users))
	for i, u := range t.users {
		users[i] = r.stored(u)
	}
	assistant := r.stored(t.assistant)
	policy := r.policy
	// The backwards walk prices the newest turn first. An explicit retry
	// refers to that turn, not to every failure in the session.
	if policy.retry && len(r.built) > 0 {
		policy.retry = false
	}
	msgs := policy.turnMessages(users, assistant)
	// A verified historical answer may still contain protected knowledge
	// after its intermediate steps have been stripped. Keep it scoped to
	// this authorized replay instead of persisting a source-less summary.
	proofScoped := assistant.ExecutionContext.ResultSourceProof != nil &&
		len(assistant.ExecutionContext.ResultSourceProof.Sources) > 0
	scoped := len(assistant.KnowledgeReferences) > 0 || agent.HasKnowledgeHistory(assistant.AgentSteps) ||
		proofScoped || (r.isScopedTurn != nil && r.isScopedTurn(id))
	for i := range msgs {
		msgs[i].NoCheckpoint = scoped
		msgs[i].TurnID = id
	}
	sent := agent.HistoryAsSent(msgs, r.retainRetrievalHistory)
	tokens := 0
	for i := range sent {
		tokens += r.estimator.EstimateMessage(&sent[i])
	}
	r.built[id] = sent
	r.tokens[id] = tokens
	for _, u := range t.users {
		delete(r.full, u.ID)
	}
	delete(r.full, t.assistant.ID)
	return sent
}

// stored returns the full row behind msg, or msg itself when it is not a
// tracked slim copy (callers that group full rows directly).
func (r *historyReplay) stored(msg *types.Message) *types.Message {
	if full, ok := r.full[msg.ID]; ok {
		return full
	}
	return msg
}

// newestWithin keeps the newest turns that fit the budget and reports whether
// an older one had to be left out. It stops at the first turn that does not
// fit, so what is kept stays contiguous. The newest visible turn is kept regardless:
// it is what the next message most likely refers to, and compaction can split
// a turn too large to fit on its own.
func (r *historyReplay) newestWithin(turns []*agentHistoryTurn) ([]*agentHistoryTurn, bool) {
	used := 0
	for i := len(turns) - 1; i >= 0; i-- {
		r.messages(turns[i])
		cost := r.tokens[turns[i].assistant.ID]
		if cost > 0 && used > 0 && used+cost > r.budget {
			return turns[i+1:], true
		}
		used += cost
	}
	return turns, false
}

// loadContextCheckpoint returns the session's newest usable checkpoint, or nil.
// A failed lookup degrades to history without one: the turn still runs, it
// just pays for compaction again.
func loadContextCheckpoint(
	ctx context.Context, messageRepo interfaces.MessageRepository, sessionID string,
) *types.Message {
	msg, err := messageRepo.GetLatestContextCheckpoint(ctx, sessionID)
	if err != nil {
		logger.Warnf(ctx, "Failed to load the context checkpoint of session %s, "+
			"loading history without it: %v", sessionID, err)
		return nil
	}
	if msg == nil || msg.ContextCheckpoint == nil || strings.TrimSpace(msg.ContextCheckpoint.Summary) == "" {
		return nil
	}
	// Legacy upload prompts can span several paragraphs with no reliable end
	// marker for captions. Rebuild from the original rows and their manifests.
	summary := msg.ContextCheckpoint.Summary
	if strings.Contains(summary, "<attachments") || strings.Contains(summary, "[用户上传图片内容]") {
		return nil
	}
	return msg
}

// turnsAfterCheckpoint drops the turns a checkpoint already covers: its own
// turn and every turn before it. A nil checkpoint covers nothing.
//
// When the checkpoint's own turn was not read whole (the budget filled first,
// or the read ended on it), a turn is kept when its assistant row sorts after
// the checkpoint's in the (created_at, id) order the read pages in. Comparing
// assistant row with assistant row keeps a turn whose question shares the
// checkpoint's timestamp; a turn's first user time against the checkpoint's
// assistant time dropped it.
func turnsAfterCheckpoint(turns []*agentHistoryTurn, checkpoint *types.Message) []*agentHistoryTurn {
	if checkpoint == nil {
		return turns
	}
	for i, t := range turns {
		if t.assistant.ID == checkpoint.ID {
			return turns[i+1:]
		}
	}
	after := make([]*agentHistoryTurn, 0, len(turns))
	for _, t := range turns {
		if !sortsAtOrBefore(t.assistant, checkpoint) {
			after = append(after, t)
		}
	}
	return after
}

// messageCheckpointSink persists the engine's compaction checkpoints onto the
// session's assistant messages, where LoadAgentHistory reads them back.
type messageCheckpointSink struct {
	repo      interfaces.MessageRepository
	sessionID string
}

func (s messageCheckpointSink) SaveContextCheckpoint(
	ctx context.Context, turnMessageID string, checkpoint *types.ContextCheckpoint,
) error {
	return s.repo.UpdateMessageContextCheckpoint(ctx, s.sessionID, turnMessageID, checkpoint)
}

// Only persisted checkpoints belong to previous turns. In-flight compaction
// still needs the pending steps of the active run.
func historicalCheckpointSummary(summary string) string {
	paragraphs := strings.Split(summary, "\n\n")
	kept := paragraphs[:0]
	for _, paragraph := range paragraphs {
		if !types.HasHistoricalPreviewCommand(paragraph) && !types.IsIMFallbackAnswer(paragraph) {
			kept = append(kept, paragraph)
		}
	}
	summary = strings.TrimSpace(strings.Join(kept, "\n\n"))
	if summary == "" {
		return ""
	}
	return "Past conversation only. Pending steps here are historical. Resume only on explicit follow-up.\n\n" + summary
}

const historicalClosedTurn = "[Historical turn closed without a reusable answer. Do not resume it unless the current user explicitly asks to retry or follow up.]"

type historyPolicy struct {
	scopedIM     bool
	locale       string
	unknownQuery bool
	retry        bool
}

var historicalFollowUp = regexp.MustCompile(
	`(?i)^(?:请|帮我)?(?:重试|重新回答|再试一次|再试试|继续上次|继续刚才)|上一个问题|刚才的问题|` +
		`^(?:please )?(?:retry|try again|follow up)\b|\bprevious question\b`)

func historyPolicyFromContext(ctx context.Context) historyPolicy {
	// This is the user's request before quoted text and uploads are appended.
	// Some callers have no current query. Keep the question paired with a
	// closure marker in that case so an explicit retry can still refer to it.
	query := strings.TrimSpace(types.CollaborationQueryFromContext(ctx))
	return historyPolicy{
		scopedIM:     types.HasIMKnowledgeScope(ctx),
		locale:       types.LanguageFromContextOrDefault(ctx),
		unknownQuery: query == "",
		retry:        historicalFollowUp.MatchString(query),
	}
}

func buildHistoricalTurnMessages(ctx context.Context, users []*types.Message, assistant *types.Message) []chat.Message {
	return historyPolicyFromContext(ctx).turnMessages(users, assistant)
}

func (p historyPolicy) turnMessages(users []*types.Message, assistant *types.Message) []chat.Message {
	if len(users) == 0 || assistant == nil {
		return nil
	}
	for _, user := range users {
		if types.HasHistoricalPreviewCommand(user.Content) {
			return nil
		}
	}
	final := finalAnswerHistoryMessage(assistant)
	if assistant.IsFallback || final == nil || types.IsIMFallbackAnswer(final.Content) ||
		types.HasHistoricalPreviewCommand(final.Content) {
		if !p.retry && !p.unknownQuery {
			return nil
		}
		first := *users[0]
		if !p.retry {
			// No active request to refer to an upload. Keep only a short
			// question, never a pasted multi-line body or attachment manifest.
			first.Content, _, _ = strings.Cut(first.Content, "\n")
			if strings.TrimSpace(first.Content) == "" || len(first.Content) > 512 {
				return nil
			}
			first.Attachments = nil
		}
		question := p.openingUserMessage(&first)
		return []chat.Message{question, {Role: "assistant", Content: historicalClosedTurn}}
	}
	out := []chat.Message{p.openingUserMessage(users[0])}
	if !p.scopedIM {
		return append(out, buildTurnBodyMessages(assistant, users[1:])...)
	}
	// Scoped IM must retrieve from the current scope, never replay prior tools.
	for _, user := range users[1:] {
		out = append(out, buildUserHistoryMessage(user))
	}
	return append(out, *final)
}

// buildTurnBodyMessages replays one turn's assistant work with any mid-run
// user messages put back where they happened. Steered messages arrive between
// tool rounds, so replaying them all up-front (or dropping them) would tell
// the model a different story than the one it lived through: it would look
// like the user asked for everything before any tool ran.
//
// Steps carry a timestamp; a user row belongs before the first step that
// starts after it. Anything left over lands just before the final answer.
func buildTurnBodyMessages(assistant *types.Message, midRunUsers []*types.Message) []chat.Message {
	if len(midRunUsers) == 0 {
		return buildAssistantHistoryMessages(assistant)
	}

	out := make([]chat.Message, 0, len(assistant.AgentSteps)*2+len(midRunUsers)+1)
	usersByID := make(map[string]*types.Message, len(midRunUsers))
	for _, user := range midRunUsers {
		usersByID[user.ID] = user
	}
	hasBoundaries := false
	for _, step := range assistant.AgentSteps {
		hasBoundaries = hasBoundaries || len(step.UserMessagesBefore) > 0
	}
	appendUser := func(user *types.Message) {
		msg := buildUserHistoryMessage(user)
		msg.Content = types.SteerMessageContent(msg.Content)
		out = append(out, msg)
		delete(usersByID, user.ID)
	}
	next := 0
	for _, step := range assistant.AgentSteps {
		for _, id := range step.UserMessagesBefore {
			if user := usersByID[id]; user != nil {
				appendUser(user)
			}
		}
		for !hasBoundaries && next < len(midRunUsers) &&
			!step.Timestamp.IsZero() &&
			midRunUsers[next].CreatedAt.Before(step.Timestamp) {
			appendUser(midRunUsers[next])
			next++
		}
		out = append(out, backgroundInjectionMessages(step)...)
		out = append(out, buildAgentStepMessages(step)...)
	}
	for _, user := range midRunUsers {
		if usersByID[user.ID] != nil {
			appendUser(user)
		}
	}

	if final := finalAnswerHistoryMessage(assistant); final != nil {
		out = append(out, *final)
	}
	return out
}

// openingUserMessage replays the message that started a turn. One sent as only
// an image or file has no stored text; replayed empty, the sanitizer would drop
// it and merge the answers on either side.
func (p historyPolicy) openingUserMessage(m *types.Message) chat.Message {
	if strings.TrimSpace(m.Content) == "" && (len(m.Images) > 0 || len(m.Attachments) > 0) {
		asked := *m
		asked.Content = types.UploadOnlyQuestion(p.locale)
		return buildUserHistoryMessage(&asked)
	}
	return buildUserHistoryMessage(m)
}

// Keep stable read_file references for follow-ups, without copying old
// prompts, image captions or inline bodies into every subsequent request.
// Legacy inline-only uploads have a name but no readable attachment path.
func buildUserHistoryMessage(m *types.Message) chat.Message {
	if len(m.Attachments) == 0 {
		return chat.Message{Role: "user", Content: m.Content}
	}
	var content strings.Builder
	content.WriteString(m.Content)
	content.WriteString("\n\n<attachments>\n")
	for _, att := range m.Attachments {
		fmt.Fprintf(&content, "<attachment name=%q", html.EscapeString(att.FileName))
		if path := types.AttachmentPath(att.ID); path != "" {
			fmt.Fprintf(&content, " path=%q", path)
		}
		content.WriteString(" />\n")
	}
	content.WriteString("</attachments>")
	return chat.Message{Role: "user", Content: content.String()}
}

// buildAssistantHistoryMessages reconstructs the assistant side of one
// historical turn. It walks AgentSteps to expand intermediate tool calls into
// proper OpenAI-shaped assistant + tool messages, then emits the canonical
// final answer as a trailing assistant message.
//
// AgentSteps from KnowledgeQA-mode turns are empty, in which case the result
// is just the single final-answer assistant message — exactly mirroring how
// the KnowledgeQA pipeline replays history today.
func buildAssistantHistoryMessages(m *types.Message) []chat.Message {
	msgs := make([]chat.Message, 0, len(m.AgentSteps)*2+1)
	for _, step := range m.AgentSteps {
		msgs = append(msgs, backgroundInjectionMessages(step)...)
		msgs = append(msgs, buildAgentStepMessages(step)...)
	}
	if final := finalAnswerHistoryMessage(m); final != nil {
		msgs = append(msgs, *final)
	}
	return msgs
}

// backgroundInjectionMessages replays the background-work messages delivered
// before a step, where the model saw them.
func backgroundInjectionMessages(step types.AgentStep) []chat.Message {
	out := make([]chat.Message, 0, len(step.BackgroundInjections))
	for _, injection := range step.BackgroundInjections {
		if strings.TrimSpace(injection.Content) == "" {
			continue
		}
		out = append(out, chat.Message{Role: "user", Content: injection.Content})
	}
	return out
}

// buildAgentStepMessages expands one persisted step into the OpenAI-shaped
// assistant + tool pair. Steps whose only calls were terminal or synthetic
// produce nothing, so callers can treat an empty result as "not a real round".
func buildAgentStepMessages(step types.AgentStep) []chat.Message {
	nonTerminalCalls := filterNonTerminalToolCalls(step.ToolCalls)
	if len(nonTerminalCalls) == 0 {
		if step.IntermediateAnswer && strings.TrimSpace(step.Thought) != "" {
			return []chat.Message{{
				Role: "assistant", Content: step.Thought, ReasoningContent: step.ReasoningContent,
				ReasoningSignature: step.ReasoningSignature, ReasoningMetadata: step.ReasoningMetadata,
			}}
		}
		return nil
	}
	assistantMsg := chat.Message{
		Role:               "assistant",
		Content:            step.Thought,
		ReasoningContent:   step.ReasoningContent,
		ReasoningSignature: step.ReasoningSignature,
		ReasoningMetadata:  step.ReasoningMetadata,
		ToolCalls:          make([]chat.ToolCall, 0, len(nonTerminalCalls)),
	}
	for _, tc := range nonTerminalCalls {
		argsJSON, _ := json.Marshal(tc.Args)
		assistantMsg.ToolCalls = append(assistantMsg.ToolCalls, chat.ToolCall{
			ID:               tc.ID,
			Type:             "function",
			ProviderMetadata: tc.ProviderMetadata,
			Function: chat.FunctionCall{
				Name:      tc.Name,
				Arguments: string(argsJSON),
			},
		})
	}

	msgs := make([]chat.Message, 0, len(nonTerminalCalls)+1)
	msgs = append(msgs, assistantMsg)
	for _, tc := range nonTerminalCalls {
		msgs = append(msgs, chat.Message{
			Role:       "tool",
			Content:    toolCallOutput(tc),
			ToolCallID: tc.ID,
			Name:       tc.Name,
		})
	}
	return msgs
}

// finalAnswerHistoryMessage is the canonical answer of a turn, or nil when the
// turn produced no text (stopped, or answered purely through tools). The
// generated-file markers belong to that turn, so they are relabeled before
// being replayed into a later turn's history. It also carries the closing
// round's reasoning artifacts — see finalAnswerReasoningStep.
func finalAnswerHistoryMessage(m *types.Message) *chat.Message {
	finalContent := agentHistoryThinkTagRegex.ReplaceAllString(m.Content, "")
	// Version clarification was written for that message's turn, not this one.
	finalContent = strings.NewReplacer(
		"\n\n本轮生成的文件: ![", "\n\n该历史消息生成的文件: ![",
		"\n\nFile generated this turn: ![", "\n\nFile generated in that historical turn: ![",
	).Replace(finalContent)
	finalContent = strings.TrimSpace(finalContent)
	if finalContent == "" {
		return nil
	}
	final := &chat.Message{Role: "assistant", Content: finalContent}
	// The artifacts ride in their own fields, so stripping <think> blocks out
	// of the visible answer above and replaying the round's reasoning here are
	// not in conflict: nothing thinking-shaped is added back to Content.
	if step := finalAnswerReasoningStep(m.AgentSteps); step != nil {
		final.ReasoningContent = step.ReasoningContent
		final.ReasoningSignature = step.ReasoningSignature
		final.ReasoningMetadata = step.ReasoningMetadata
	}
	return final
}

// finalAnswerReasoningStep returns the step whose reasoning artifacts belong on
// the turn's final assistant message, or nil when none do.
//
// A turn normally ends with a plain answer and no tool calls. The engine
// records that closing round like any other, artifacts included, but
// buildAgentStepMessages emits nothing for a step without tool calls — so
// everything the next turn has to hand back (the OpenAI Responses encrypted
// reasoning items, a DeepSeek/MiMo reasoning_content, an Anthropic thinking
// signature) stopped at the turn boundary, exactly as the tool rounds' did
// before they were replayed.
//
// Only the last step is eligible: an earlier round's artifacts belong to the
// assistant message that round already produced, with its tool results in
// between. Whether that message exists is asked of buildAgentStepMessages
// itself rather than restated here, so a shape it learns to replay later is one
// this function stops duplicating without being touched.
func finalAnswerReasoningStep(steps types.AgentSteps) *types.AgentStep {
	if len(steps) == 0 {
		return nil
	}
	last := &steps[len(steps)-1]
	if last.ReasoningContent == "" && last.ReasoningSignature == "" && len(last.ReasoningMetadata) == 0 {
		return nil
	}
	if len(buildAgentStepMessages(*last)) > 0 {
		return nil
	}
	return last
}

// legacyFinalAnswerToolName is the name of the now-removed final_answer tool.
// It is retained here only to filter such calls out of OLD persisted agent
// histories: pre-existing conversations recorded a final_answer tool call as
// the terminal step, and the canonical answer text is replayed via the
// trailing assistant message instead. Re-injecting it would duplicate the
// answer or confuse the model into thinking the previous turn is mid-flight.
const legacyFinalAnswerToolName = "final_answer"

// filterNonTerminalToolCalls drops legacy final_answer entries from historical
// tool calls (see legacyFinalAnswerToolName), plus the pipeline stages a
// fast-answer turn records for its own timeline (see
// types.PipelineToolCallIDPrefix): the model never issued those, so replaying
// them would attribute calls to it that it cannot answer for.
func filterNonTerminalToolCalls(calls []types.ToolCall) []types.ToolCall {
	out := make([]types.ToolCall, 0, len(calls))
	for _, tc := range calls {
		if tc.Name == legacyFinalAnswerToolName || types.IsPipelineToolCallID(tc.ID) {
			continue
		}
		out = append(out, tc)
	}
	return out
}

// toolCallOutput returns the textual content to use for a historical tool
// message. Failures still go through CompactToolOutputForHistory so stdout
// from a crashed skill script is not dropped in favor of a one-line exit code.
func toolCallOutput(tc types.ToolCall) string {
	if tc.Result == nil {
		return ""
	}
	if tc.ExecutionName() == agenttools.ToolReadFile {
		path, _ := tc.ExecutionArgs()["path"].(string)
		if strings.HasPrefix(strings.TrimSpace(path), types.AttachmentPathScheme) {
			return "[Historical attachment output omitted. Read again only if needed for the current request.]"
		}
	}
	return agenttools.CompactToolOutputForHistory(tc.Name, tc.Result)
}
