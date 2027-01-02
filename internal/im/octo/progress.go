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

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/google/uuid"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	maxTrackedToolCalls      = 64
	maxDisplaySessionPending = 99
)

type progressToolCall struct {
	callID     string
	toolName   string
	status     string // "active" | "done" | "failed"
	durationMs int64
}

// Progress cards are independent of durable answer delivery. Only fixed labels
// and bounded telemetry counts leave the process; raw thoughts, tool arguments,
// retrieval snippets, and internal hostnames never do.
// Groups require an explicit native mention of this Bot.
type progressCard struct {
	adapter          *Adapter
	message          *im.IncomingMessage
	updates          chan struct{}
	finish           chan im.ProcessingResult
	done             chan struct{}
	once             sync.Once
	mu               sync.Mutex
	history          []string
	hideTools        bool
	started          time.Time
	team             *teamProgress
	stoppedTeam      bool
	output           im.OutputProgress
	product          im.ProductWaitProgress
	evidence         progressEvidence
	sessionPending   int
	step             int
	thinkingChars    int
	thinkingDuration time.Duration
	outputChars      int
	ttft             time.Duration
	toolCalls        []progressToolCall
	toolIndex        map[string]int
	toolTotalCount   int
	deliveredFiles   []string
	ticket           *admissionTicket
	visible          atomic.Bool
	displayMode      bool
	seq              int64
}

type cardTemplateRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

type progressProfile struct {
	Enabled     bool     `json:"enabled"`
	CardVersion string   `json:"card_version"`
	Profiles    []string `json:"profiles"`
	Elements    []string `json:"elements"`
	Actions     []string `json:"actions"`
	Limits      struct {
		MaxPayloadBytes int `json:"max_payload_bytes"`
	} `json:"limits"`
	Config struct {
		CardEnabled        bool             `json:"card_enabled"`
		DisplayEnabled     bool             `json:"display_enabled"`
		InteractionEnabled bool             `json:"interaction_enabled"`
		ReasoningEnabled   bool             `json:"reasoning_enabled"`
		ReasoningRef       *cardTemplateRef `json:"reasoning_template_ref"`
	} `json:"config"`
	Templating struct {
		Supported bool   `json:"supported"`
		Wire      string `json:"wire"`
		Templates []struct {
			ID      string `json:"id"`
			Version string `json:"version"`
			Views   []struct {
				Name        string   `json:"name"`
				States      []string `json:"states"`
				WireProfile string   `json:"wire_profile"`
				Actions     []string `json:"submit_actions"`
			} `json:"views"`
		} `json:"templates"`
	} `json:"templating"`
}

// resolveMode negotiates Compact AdaptiveCard 1.5 or flat Display AdaptiveCard 1.5
// strictly from advertised server capabilities. Unsupported profiles fail closed.
func (p progressProfile) resolveMode() CardRenderMode {
	if !p.Enabled || !p.Config.CardEnabled || !p.Config.DisplayEnabled {
		return ""
	}
	if p.CardVersion != format.CardVersion15 && p.CardVersion != "2.0" {
		return ""
	}
	if !slices.Contains(p.Profiles, format.CardProfileOctoV1) {
		return ""
	}
	if slices.Contains(p.Actions, "Action.ToggleVisibility") &&
		hasAllStrings(p.Elements, "TextBlock", "Container", "ColumnSet", "Image") {
		return CardModeCompact
	}
	return CardModeDisplay
}

func (p progressProfile) supported() bool {
	return p.resolveMode() != ""
}

func (p progressProfile) maxPayloadBytes() int {
	limit := p.Limits.MaxPayloadBytes
	if limit <= 0 || limit > format.DefaultProgressMaxPayloadBytes {
		return format.DefaultProgressMaxPayloadBytes
	}
	return limit
}

func (p progressProfile) fitsPayload(payload map[string]any) bool {
	raw, err := json.Marshal(payload)
	return err == nil && len(raw) <= p.maxPayloadBytes()
}

func hasAllStrings(list []string, required ...string) bool {
	for _, want := range required {
		if !slices.Contains(list, want) {
			return false
		}
	}
	return true
}

func hasStates(states []string, required ...string) bool {
	return hasAllStrings(states, required...)
}

var (
	_ im.ProcessingProgressNotifier = (*Adapter)(nil)
	_ im.SessionQueueProgress       = (*progressCard)(nil)
	_ im.ProgressDetailObserver     = (*progressCard)(nil)
)

// ReportSessionPending updates only the bounded count of follow-up turns
// waiting behind this turn in the same session's FIFO lane. Queued message
// text is never accepted or rendered.
func (p *progressCard) ReportSessionPending(count int) {
	if p == nil {
		return
	}
	if count < 0 {
		count = 0
	}
	if count > maxDisplaySessionPending {
		count = maxDisplaySessionPending
	}
	p.mu.Lock()
	if p.sessionPending == count {
		p.mu.Unlock()
		return
	}
	p.sessionPending = count
	p.notify()
	p.mu.Unlock()
}

// ReportStep records the current monotonic agent iteration count.
func (p *progressCard) ReportStep(step int) {
	if p == nil || step <= 0 {
		return
	}
	p.mu.Lock()
	if step > p.step {
		p.step = step
		p.notify()
	}
	p.mu.Unlock()
}

// ReportThoughtStats records only rune counts and elapsed duration of model
// thinking events. Raw thought text is never accepted or retained.
func (p *progressCard) ReportThoughtStats(chars int, duration time.Duration) {
	if p == nil {
		return
	}
	if chars < 0 {
		chars = 0
	}
	if duration < 0 {
		duration = 0
	}
	p.mu.Lock()
	changed := chars != p.thinkingChars
	p.thinkingChars = chars
	p.thinkingDuration = duration
	if changed {
		p.notify()
	}
	p.mu.Unlock()
}

// ReportToolStart records one started tool call using only its fixed public name.
func (p *progressCard) ReportToolStart(callID, toolName string) {
	if p == nil || !format.HasKnownProgressToolLabel(toolName) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hideTools || (p.team != nil && (!p.team.ShowTools || len(p.team.Tasks) > 0)) {
		return
	}
	if callID != "" && p.toolIndex != nil {
		if _, dup := p.toolIndex[callID]; dup {
			return
		}
	}
	if p.toolIndex == nil {
		p.toolIndex = make(map[string]int)
	}
	if len(p.toolCalls) >= maxTrackedToolCalls {
		p.toolCalls = append(p.toolCalls[:0], p.toolCalls[1:]...)
		clear(p.toolIndex)
		for i, c := range p.toolCalls {
			if c.callID != "" {
				p.toolIndex[c.callID] = i
			}
		}
	}
	idx := len(p.toolCalls)
	p.toolCalls = append(p.toolCalls, progressToolCall{
		callID:   callID,
		toolName: toolName,
		status:   "active",
	})
	if callID != "" {
		p.toolIndex[callID] = idx
	}
	p.toolTotalCount++
	p.notify()
}

// ReportToolFinish updates the status and elapsed duration of a tracked tool call.
func (p *progressCard) ReportToolFinish(callID, toolName string, success bool, duration time.Duration) {
	if p == nil || callID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hideTools || (p.team != nil && (!p.team.ShowTools || len(p.team.Tasks) > 0)) {
		return
	}
	if p.toolIndex == nil {
		return
	}
	idx, ok := p.toolIndex[callID]
	if !ok || idx < 0 || idx >= len(p.toolCalls) {
		return
	}
	if toolName != "" && p.toolCalls[idx].toolName != toolName {
		return
	}
	status := "done"
	if !success {
		status = "failed"
	}
	durMs := duration.Milliseconds()
	if durMs < 0 {
		durMs = 0
	}
	p.toolCalls[idx].status = status
	p.toolCalls[idx].durationMs = durMs
	p.notify()
}

// ReportOutputStats records cumulative streamed answer rune count and TTFT.
// Raw answer text is never accepted or retained.
func (p *progressCard) ReportOutputStats(chars int, ttft time.Duration) {
	if p == nil {
		return
	}
	if chars < 0 {
		chars = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.team != nil && len(p.team.Tasks) > 0 &&
		!im.NewTeamProgressView(p.team.Tasks, im.OctoTeamPolicy{}).ChildrenEnded() {
		return
	}
	changed := chars != p.outputChars || (p.ttft == 0 && ttft > 0)
	p.outputChars = chars
	if p.ttft == 0 && ttft > 0 {
		p.ttft = ttft
	}
	if changed {
		p.notify()
	}
}

// ReportOutputRetract clears retracted preamble output statistics.
func (p *progressCard) ReportOutputRetract() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.outputChars != 0 {
		p.outputChars = 0
		p.notify()
	}
	p.mu.Unlock()
}

// ReportDeliveredFile records a sanitized delivered/saved filename (max 8).
func (p *progressCard) ReportDeliveredFile(name string) {
	if p == nil {
		return
	}
	safe := format.SafeProgressFilename(name)
	if safe == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.deliveredFiles) >= format.MaxProgressDeliverableNames || slices.Contains(p.deliveredFiles, safe) {
		return
	}
	p.deliveredFiles = append(p.deliveredFiles, safe)
	p.notify()
}

// StartProcessingProgress creates a capability-gated card for an admitted message.
func (a *Adapter) StartProcessingProgress(
	ctx context.Context,
	msg *im.IncomingMessage,
) im.ProcessingProgress {
	if a == nil || a.db == nil || msg == nil || ctx.Err() != nil || msg.PrivateOriginalReply() {
		return nil
	}
	if msg.ChatType != im.ChatTypeDirect && (msg.ChatType != im.ChatTypeGroup ||
		msg.Extra["octo_addressed"] != "true") {
		return nil
	}
	if _, _, ok := a.typingTarget(msg); !ok {
		return nil
	}
	p := &progressCard{
		adapter: a, message: msg, updates: make(chan struct{}, 1), started: time.Now(),
		finish: make(chan im.ProcessingResult, 1), done: make(chan struct{}),
	}
	if cfg, ok := im.TeamProgressConfigFromContext(ctx); ok {
		if !cfg.Enabled() {
			return nil
		}
		p.team = newTeamProgress(cfg, p.started)
	}
	go p.run(ctx)
	return p
}

func (p *progressCard) Report(stage string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if stage == "answer:retract" {
		if n := len(p.history); n > 0 && p.history[n-1] == "answer" {
			p.history = p.history[:n-1]
			p.outputChars = 0
			p.notify()
		}
		return
	}
	// Auto mode can answer without delegating. Keep the parent's safe stages
	// until delegation. A draft before children finish is not a summary.
	if stage != "answer" && (p.hideTools || (p.team != nil && (!p.team.ShowTools || len(p.team.Tasks) > 0))) {
		return
	}
	if p.team != nil && stage == "answer" && len(p.team.Tasks) > 0 &&
		!im.NewTeamProgressView(p.team.Tasks, im.OctoTeamPolicy{}).ChildrenEnded() {
		return
	}
	if !validPublicStage(stage) {
		return
	}
	p.history = compactProgressStage(p.history, stage)
	p.notify()
}

func (p *progressCard) notify() {
	select {
	case p.updates <- struct{}{}:
	default:
	}
}

// Keep one entry per invocation rather than displaying its start and finish as
// separate steps. A second invocation of the same tool is not proof of a retry.
func compactProgressStage(history []string, stage string) []string {
	if !validPublicStage(stage) {
		return history
	}
	if len(history) > 0 {
		last := history[len(history)-1]
		if last == stage {
			return history
		}
		base, outcome, _ := strings.Cut(stage, ":")
		previousBase, previousOutcome, _ := strings.Cut(last, ":")
		if base == previousBase && base != "earlier" {
			switch {
			case previousOutcome == "" && (outcome == "done" || outcome == "failed"):
				history[len(history)-1] = stage
				return history
			case previousOutcome == "failed" && outcome == "retry":
				history[len(history)-1] = base + ":retry"
				return history
			case previousOutcome == "retry" && (outcome == "done" || outcome == "failed"):
				if outcome == "done" {
					stage = base + ":retried"
				}
				history[len(history)-1] = stage
				return history
			}
		}
	}
	history = append(history, stage)
	if len(history) > 6 {
		history = append([]string{"earlier"}, history[len(history)-5:]...)
	}
	return history
}

func (p *progressCard) progressHistory() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.history...)
}

func (p *progressCard) Finish(result im.ProcessingResult) {
	p.once.Do(func() {
		p.mu.Lock()
		if p.team != nil {
			p.team.FinishedAt = time.Now()
			p.team.Outcome = result
		}
		p.mu.Unlock()
		p.finish <- result
	})
}

func (p *progressCard) authorized(ctx context.Context) bool {
	// Independent confirmation cards share the reply check only.
	return p.checkAuthorization(ctx, false)
}

func (p *progressCard) checkAuthorization(ctx context.Context, progress bool) bool {
	scope, err := p.adapter.AuthorizeExecution(ctx, nil, p.message)
	if err != nil || scope == nil || !p.refreshTeamPolicy(scope.TeamPolicy) {
		p.mu.Lock()
		if p.ticket != nil {
			p.ticket.revoke()
			p.ticket = nil
		}
		p.mu.Unlock()
		return false
	}
	hideTools := false
	if policy := scope.TeamPolicy; progress && policy != nil {
		if !policy.ProgressCard {
			p.mu.Lock()
			if p.ticket != nil {
				p.ticket.revoke()
				p.ticket = nil
			}
			p.mu.Unlock()
			return false
		}
		if !policy.ShowTools {
			hideTools = true
			p.mu.Lock()
			p.hideTools = true
			p.toolCalls = nil
			p.toolIndex = nil
			p.toolTotalCount = 0
			if len(p.history) > 0 && p.history[len(p.history)-1] == "answer" {
				p.history = []string{"answer"}
			} else {
				p.history = nil
			}
			p.mu.Unlock()
		}
	}
	var saved Inbox
	err = p.adapter.inboxQuery(ctx, p.message.MessageID).Select("authority", "state").First(&saved).Error
	ok := err == nil && saved.State != "ignored" && permitsReply(saved.Authority, scope)
	p.mu.Lock()
	if ok && progress {
		if p.ticket == nil || !p.ticket.validForProgressTick(time.Now(), p.message, p.adapter.channelID) {
			p.ticket = newProgressTickTicket(time.Now(), p.message, p.adapter.channelID, hideTools)
		} else {
			p.ticket.hideTools = hideTools
		}
	} else if !ok && p.ticket != nil {
		p.ticket.revoke()
		p.ticket = nil
	}
	p.mu.Unlock()
	return ok
}

// checkTransientAuthorization uses the 5s read-only AdmissionTicket
// (progress_tick_only) strictly for 800ms transient progress card edits.
// Terminal edits (completed/stopped/error) NEVER call this helper and ALWAYS
// run checkAuthorization live.
func (p *progressCard) checkTransientAuthorization(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	p.mu.Lock()
	ticket := p.ticket
	isTeam := p.team != nil
	p.mu.Unlock()
	if ticket.validForProgressTick(time.Now(), p.message, p.adapter.channelID) {
		if !isTeam {
			return true
		}
		// Team progress cards still re-read local display policy (ShowNames /
		// ShowTools) on transient ticks while reusing the ticket's 5s HTTP cache
		// to avoid redundant /members network probes.
		return p.checkAuthorization(withTurnAuthCache(ctx, ticket.httpCache, false), true)
	}
	return p.checkAuthorization(withForceFresh(ctx), true)
}

// Record only the card identity, fixed stages and public team projection.
// The original message and its authorization fingerprint remain unchanged.
func (p *progressCard) saveProgress(ctx context.Context, id string, closed bool, history ...[]string) error {
	return p.saveProgressFrame(ctx, id, closed, false, history...)
}

const (
	progressStateKey      = "octo_progress_state"
	progressTeamCardKey   = "octo_progress_team_card"
	progressRenderModeKey = "octo_progress_render_mode"
)

func effectiveProgressSeq(row Inbox, stored *im.IncomingMessage) int64 {
	seq := row.ProgressSeq
	if stored != nil && stored.Extra != nil {
		if legacy, err := strconv.ParseInt(stored.Extra["octo_progress_seq"], 10, 64); err == nil && legacy > seq {
			seq = legacy
		}
	}
	return seq
}

// advanceProgressSeq reserves a strictly monotonic card_seq using a lightweight
// column-scoped CAS (WHERE progress_seq = ?) without rewriting or byte-comparing
// the input TEXT blob on 800ms transient edits. This eliminates CAS collisions
// with concurrent BindTurnAssistant, preparePlannedReply, updatePersistedReplyPlan,
// and changeRelayWindow updates.
func (p *progressCard) advanceProgressSeq(ctx context.Context) error {
	for range 4 {
		var row struct {
			ProgressSeq int64
		}
		if err := p.adapter.inboxQuery(ctx, p.message.MessageID).
			Select("progress_seq").First(&row).Error; err != nil {
			return err
		}
		if row.ProgressSeq == 0 && p.seq > 0 {
			return errors.New("progress card changed or closed")
		}
		last := max(row.ProgressSeq, p.seq)
		if row.ProgressSeq == 0 {
			// Legacy pre-migration row: verify card is still open and read any
			// legacy octo_progress_seq before seeding progress_seq.
			var legacy Inbox
			if err := p.adapter.inboxQuery(ctx, p.message.MessageID).
				Select("input").First(&legacy).Error; err != nil {
				return err
			}
			var stored im.IncomingMessage
			if err := json.Unmarshal([]byte(legacy.Input), &stored); err != nil {
				return err
			}
			if stored.Extra["octo_progress_closed"] == "true" || stored.Extra[progressStateKey] == "stopped" {
				return errors.New("progress card changed or closed")
			}
			if l := effectiveProgressSeq(legacy, &stored); l > last {
				last = l
			}
		}
		next := max(time.Now().UnixMicro(), last+1)
		res := p.adapter.inboxQuery(ctx, p.message.MessageID).
			Session(&gorm.Session{Logger: gormlogger.Discard}).
			Where("progress_seq = ?", row.ProgressSeq).
			UpdateColumn("progress_seq", next)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			p.seq = next
			return nil
		}
	}
	return errors.New("progress sequence changed repeatedly")
}

func (p *progressCard) saveProgressFrame(ctx context.Context, id string, closed, stopped bool, history ...[]string) error {
	for range 4 {
		var row Inbox
		if err := p.adapter.inboxQuery(ctx, p.message.MessageID).Select("input", "state", "attempts", "progress_seq").First(&row).Error; err != nil {
			return err
		}
		var stored im.IncomingMessage
		if err := json.Unmarshal([]byte(row.Input), &stored); err != nil {
			return err
		}
		if stored.Extra == nil {
			stored.Extra = make(map[string]string)
		}
		if old := stored.Extra["octo_progress_message_id"]; (old != "" && old != id) ||
			stored.Extra["octo_progress_closed"] == "true" {
			return errors.New("progress card changed or closed")
		}
		stored.Extra["octo_progress_message_id"] = id
		if p.displayMode {
			stored.Extra[progressRenderModeKey] = string(CardModeDisplay)
		}
		if stopped {
			// Persist the same minimal control receipt before the edit, so
			// recovery cannot reconstruct the interrupted run from old fields.
			stored.Extra[progressStateKey] = "stopped"
			if p.team != nil || p.stoppedTeam || stored.Extra[teamClaimKey] != "" || stored.Extra[teamProgressKey] != "" {
				stored.Extra[progressTeamCardKey] = "1"
			}
			for _, key := range []string{"octo_progress_history", teamProgressKey, outputProgressKey, relayWaitProgressKey} {
				delete(stored.Extra, key)
			}
		} else {
			if stored.Extra[progressStateKey] == "stopped" {
				return errors.New("progress card already stopped")
			}
			p.mu.Lock()
			output := p.output
			product := p.product
			p.mu.Unlock()
			if validProductWait(product) {
				encoded, _ := json.Marshal(product)
				stored.Extra[relayWaitProgressKey] = string(encoded)
			}
			if output != (im.OutputProgress{}) {
				encoded, _ := json.Marshal(output)
				stored.Extra[outputProgressKey] = string(encoded)
			}
			if p.team != nil {
				p.mu.Lock()
				encoded, err := json.Marshal(p.team)
				p.mu.Unlock()
				if err != nil {
					return err
				}
				stored.Extra[teamProgressKey] = string(encoded)
			}
		}
		last := max(effectiveProgressSeq(row, &stored), p.seq)
		nextSeq := int64(0)
		if !closed {
			// Reserve a strictly monotonic sequence before posting and keep
			// progress_seq > 0 while the card is open so recoverProgressCards
			// locates unclosed cards via idx_octo_inbox_progress_seq.
			p.seq = max(time.Now().UnixMicro(), last+1)
			nextSeq = p.seq
			stored.Extra["octo_progress_seq"] = strconv.FormatInt(p.seq, 10)
		} else if last > 0 {
			// Preserve the final card_seq in input JSON for ReconcileTeamFiles
			// while resetting progress_seq to 0 so closed cards leave the open index.
			stored.Extra["octo_progress_seq"] = strconv.FormatInt(last, 10)
		}
		if !stopped && len(history) > 0 && len(history[0]) > 0 {
			encoded, _ := json.Marshal(history[0])
			stored.Extra["octo_progress_history"] = string(encoded)
		}
		if closed {
			stored.Extra["octo_progress_closed"] = "true"
		}
		raw, err := json.Marshal(&stored)
		if err != nil {
			return err
		}
		res := p.adapter.inboxQuery(ctx, p.message.MessageID).Session(&gorm.Session{Logger: gormlogger.Discard}).
			Where("state = ? AND attempts = ? AND input = ? AND progress_seq = ?", row.State, row.Attempts, row.Input, row.ProgressSeq).
			UpdateColumns(map[string]any{"input": string(raw), "progress_seq": nextSeq})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			return nil
		}
	}
	return errors.New("progress metadata changed repeatedly")
}

// validPublicStage restricts legacy Report(stage) strings to fixed public keys.
var validStageBases = map[string]bool{
	"earlier":        true,
	"knowledge":      true,
	"documents":      true,
	"source":         true,
	"configuration":  true,
	"preview":        true,
	"confirmation":   true,
	"contacts":       true,
	"issues":         true,
	"report":         true,
	"sandbox":        true,
	"attachment":     true,
	"shell":          true,
	"shell_async":    true,
	"workspace_edit": true,
	"save":           true,
	"relay":          true,
	"steer":          true,
	"answer":         true,
}

func validPublicStage(stage string) bool {
	base, outcome, hasOutcome := strings.Cut(stage, ":")
	if !validStageBases[base] {
		return false
	}
	if !hasOutcome {
		return true
	}
	switch outcome {
	case "done", "failed", "retry", "retried":
		return base != "earlier"
	default:
		return false
	}
}

func timelineFromHistory(history []string) (entries []format.ProgressTimelineEntry, totalCalls int, activeTool string) {
	var compact []string
	for _, stage := range history {
		compact = compactProgressStage(compact, stage)
	}
	hasEarlier := false
	for _, stage := range compact {
		if stage == "earlier" {
			hasEarlier = true
			continue
		}
		base, outcome, _ := strings.Cut(stage, ":")
		if base == "answer" {
			continue
		}
		// Internal pre-flight sandbox mount succeeds before the LLM decides
		// whether to invoke any tool; omit completed "sandbox:done"/"retried"
		// from user-facing tool counts/timelines while still surfacing active
		// slow mounts ("sandbox") and mount failures ("sandbox:failed").
		if base == "sandbox" && (outcome == "done" || outcome == "retried") {
			continue
		}
		entry := format.ProgressTimelineEntry{
			ToolName: base,
			Label:    format.ProgressToolLabel(base),
			Status:   "active",
		}
		switch outcome {
		case "done":
			entry.Status = "done"
		case "retried":
			entry.Status = "done"
			entry.Retried = true
		case "failed":
			entry.Status = "failed"
		case "retry":
			entry.Status = "active"
			activeTool = entry.Label
		default:
			entry.Status = "active"
			activeTool = entry.Label
		}
		entries = append(entries, entry)
	}
	totalCalls = len(entries)
	if hasEarlier {
		totalCalls++
	}
	return entries, totalCalls, activeTool
}

func (p *progressCard) pendingProposals(ctx context.Context, state string) (waiting, textCmd bool) {
	if state != "completed" || p.adapter == nil || p.adapter.business == nil {
		return false, false
	}
	var proposals []struct{ Payload []byte }
	err := p.adapter.db.WithContext(ctx).Table("octo_knowledge_proposals").Select("payload").
		Where("tenant_id = ? AND channel_id = ? AND source_message_id = ? AND user_id = ? "+
			"AND status = ? AND expires_at > ?",
			p.adapter.tenantID, p.adapter.channelID, p.message.MessageID, p.message.UserID, "pending", time.Now()).
		Find(&proposals).Error
	if err != nil || len(proposals) == 0 {
		return false, false
	}
	allWorkspace := true
	for _, proposal := range proposals {
		var input struct {
			WorkspacePath string `json:"workspace_path"`
		}
		if json.Unmarshal(proposal.Payload, &input) != nil || input.WorkspacePath == "" {
			allWorkspace = false
			break
		}
	}
	return true, allWorkspace
}

func (p *progressCard) buildCardInput(
	mode CardRenderMode,
	id, state string,
	history []string,
	waiting, approvalTextCmd, pendingDelivery, timedOut, quiet bool,
) format.ProgressCardInput {
	if state == "stopped" {
		// Live and recovered stops carry no steps, member names, or output counts.
		return format.ProgressCardInput{
			Mode:        mode,
			ReasoningID: id,
			State:       "stopped",
		}
	}

	elapsed := time.Duration(0)
	if !p.started.IsZero() {
		elapsed = time.Since(p.started)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.team != nil && !p.team.StartedAt.IsZero() {
		if !p.team.FinishedAt.IsZero() {
			elapsed = p.team.FinishedAt.Sub(p.team.StartedAt)
		} else {
			elapsed = time.Since(p.team.StartedAt)
		}
	}

	input := format.ProgressCardInput{
		Mode:            mode,
		ReasoningID:     id,
		State:           state,
		Elapsed:         elapsed,
		DetailLevel:     format.ProgressDetailDetailed,
		Expansion:       format.ProgressExpansionCollapsed,
		Step:            p.step,
		ThinkingSeconds: max(0, int(p.thinkingDuration.Seconds())),
		ThinkingChars:   p.thinkingChars,
		OutputChars:     p.outputChars,
		TTFTMs:          p.ttft.Milliseconds(),
		PendingQueue:    p.sessionPending,
		VisibleSources:  p.evidence.sources,
		TeamReferences:  -1,
		TeamAttachments: -1,
		WaitingApproval: waiting,
		ApprovalTextCmd: approvalTextCmd,
		PendingDelivery: pendingDelivery,
		TimedOut:        timedOut,
		Quiet:           quiet,
	}

	// Populate tool timeline when tool display is allowed.
	allowParentTools := !p.hideTools && (p.team == nil || (p.team.ShowTools && len(p.team.Tasks) == 0))
	if allowParentTools {
		if len(p.toolCalls) > 0 {
			timeline := make([]format.ProgressTimelineEntry, 0, len(p.toolCalls))
			for _, c := range p.toolCalls {
				label := format.ProgressToolLabel(c.toolName)
				timeline = append(timeline, format.ProgressTimelineEntry{
					ToolName:   c.toolName,
					Label:      label,
					Status:     c.status,
					DurationMs: c.durationMs,
				})
				if c.status == "active" {
					input.ActiveToolLabel = label
				}
			}
			input.Timeline = timeline
			input.ToolCallCount = max(p.toolTotalCount, len(timeline))
		} else if len(history) > 0 {
			timeline, calls, activeLabel := timelineFromHistory(history)
			input.Timeline = timeline
			input.ToolCallCount = calls
			input.ActiveToolLabel = activeLabel
		}
	}

	// Populate unified multi-agent collaboration section when in team mode.
	if p.team != nil {
		group := p.message != nil && p.message.ChatType == im.ChatTypeGroup
		p.team.applyToCardInput(&input, state, waiting, group)
	}

	// Apply external product relay wait state (without overriding approval or child wait).
	applyProductWaitToInput(&input, p.product, waiting)

	// Apply factual file delivery section and status priorities.
	applyOutputToInput(&input, p.output, p.deliveredFiles, waiting)

	// Pending delivery / timeout errors take precedence on error state.
	if state == "error" {
		if pendingDelivery {
			input.StatusOverride = "投递待确认"
			input.ToneOverride = "Warning"
			input.Notice = "正在核对原答复的送达状态，请勿重复提交任务。"
		} else if timedOut {
			input.StatusOverride = "本次处理超时"
			input.ToneOverride = "Attention"
			input.Notice = "未确认本轮结果，请先核对会话中的回复和附件。"
		}
	}

	return input
}

func (p *progressCard) renderCard(
	mode CardRenderMode,
	id, state string,
	history []string,
	waiting, approvalTextCmd, pendingDelivery, timedOut, quiet bool,
	maxBytes, extraOverhead int,
) (format.ProgressCardResult, bool) {
	input := p.buildCardInput(mode, id, state, history, waiting, approvalTextCmd, pendingDelivery, timedOut, quiet)
	return format.RenderProgressCardWithBudget(input, maxBytes, extraOverhead)
}

func clonePayloadMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src)+3)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func buildProgressEditBody(
	messageID, target string,
	kind int,
	payload map[string]any,
	seq int64,
	transient bool,
) (map[string]any, error) {
	editPayload := clonePayloadMap(payload)
	editPayload["card_seq"] = seq
	if transient {
		editPayload["transient"] = true
	}
	encoded, err := json.Marshal(editPayload)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"message_id":   messageID,
		"channel_id":   target,
		"channel_type": kind,
		"content_edit": string(encoded),
		"card_seq":     seq,
	}
	if transient {
		body["transient"] = true
	}
	return body, nil
}

// A normal group answer needs no visible placeholder. Replies completing under
// 1.2s stay zero-card-cost while longer turns show responsive progress.
const groupProgressDelay = 1200 * time.Millisecond

func formatProgressElapsed(elapsed time.Duration) string {
	return "已用时 " + format.DurationZh(elapsed)
}

func (p *progressCard) run(ctx context.Context) {
	defer close(p.done)
	p.mu.Lock()
	hasPlannedTeam := p.team != nil && len(p.team.Tasks) > 0
	p.mu.Unlock()
	if !hasPlannedTeam && p.message.ChatType == im.ChatTypeGroup {
		if wait := p.adapter.groupProgressWait(); wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
		waitGroupDelay:
			for {
				select {
				case <-p.finish:
					return
				case <-ctx.Done():
					return
				case <-p.updates:
					p.mu.Lock()
					delegated := p.team != nil && len(p.team.Tasks) > 0
					p.mu.Unlock()
					if delegated {
						break waitGroupDelay
					}
				case <-timer.C:
					break waitGroupDelay
				}
			}
		} else {
			select {
			case <-p.finish:
				return
			case <-ctx.Done():
				return
			default:
			}
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	var profile progressProfile
	err := p.adapter.fetchCardProfile(callCtx, &profile)
	profileMode := profile.resolveMode()
	if err != nil || profileMode == "" || !p.checkAuthorization(callCtx, true) {
		cancel()
		return
	}
	var pending Inbox
	err = p.adapter.inboxQuery(callCtx, p.message.MessageID).
		Where("state = ?", "processing").
		Select("input").First(&pending).
		Error
	var source im.IncomingMessage
	if err != nil || json.Unmarshal([]byte(pending.Input), &source) != nil ||
		source.MessageID != p.message.MessageID || !p.adapter.sameTeamConversation(&source, p.message) {
		cancel()
		return
	}
	select {
	case <-p.finish:
		cancel()
		return
	default:
	}
	target, kind, ok := p.adapter.typingTarget(p.message)
	if !ok {
		cancel()
		return
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(p.message.MessageID+":progress")).String()
	messageID := source.Extra["octo_progress_message_id"]
	if source.Extra["octo_progress_closed"] == "true" {
		cancel()
		return
	}
	waf := p.adapter.wafFallback()
	if waf.Mode() == CardModeTyping {
		p.adapter.warnCardDiagnostic(callCtx, "progress_waf_typing_fallback")
		cancel()
		return
	}
	maxBytes := profile.maxPayloadBytes()
	var lastFrame string
	if !wire.DecimalID(messageID) {
		replyEnvelope := map[string]any(nil)
		replyOverhead := 0
		if kind != 1 {
			// Use the native card reply envelope, but never duplicate the original
			// text, attachment links or nested quotations into progress traffic.
			original := source.Extra["octo_message_id"]
			if source.Extra["octo_card_event_key"] != "" || !wire.DecimalID(original) || original != p.message.Extra["octo_message_id"] {
				cancel()
				return
			}
			replyEnvelope = map[string]any{"message_id": original, "from_uid": source.UserID, "from_name": source.UserName}
			if rawReply, rErr := json.Marshal(replyEnvelope); rErr == nil {
				replyOverhead = len(rawReply) + 16
			}
		}
		sendCard := func(cardPayload map[string]any, clientID string) (string, error) {
			if err := im.CheckPlatformWrite(callCtx); err != nil {
				return "", err
			}
			var sent struct {
				ID json.RawMessage `json:"message_id"`
			}
			err := p.adapter.api.post(callCtx, "/v1/bot/sendMessage", map[string]any{
				"channel_id": target, "channel_type": kind, "client_msg_no": clientID,
				"payload": cardPayload,
			}, &sent)
			p.adapter.invalidateCardProfileCacheOnStatus(err)
			return wire.ReadID(sent.ID), err
		}

		mode := waf.Mode()
		if profileMode == CardModeDisplay && mode == CardModeCompact {
			mode = CardModeDisplay
		}
		history := p.progressHistory()
		reserved := false

		if mode == CardModeCompact {
			rendered, fits := p.renderCard(CardModeCompact, id, "reasoning", history, false, false, false, false, false, maxBytes, replyOverhead)
			if !fits {
				cancel()
				return
			}
			payload := clonePayloadMap(rendered.Payload)
			if replyEnvelope != nil {
				payload["reply"] = replyEnvelope
			}
			if !profile.fitsPayload(payload) {
				cancel()
				return
			}
			if !p.reserveProgressCard(callCtx) {
				cancel()
				return
			}
			reserved = true
			lastFrame = rendered.Fingerprint
			messageID, err = sendCard(payload, id)
			if err != nil {
				if isOfficialBusiness403(err) {
					p.adapter.warnCardDiagnostic(callCtx, "progress_official_403")
					cancel()
					return
				}
				next, degraded := waf.RecordFailure(CardModeCompact, err)
				if !degraded || next != CardModeDisplay {
					cancel()
					return
				}
				if isCompactCardValidation400(err) {
					p.adapter.warnCardDiagnostic(callCtx, "progress_compact_400_fallback_display")
				} else {
					p.adapter.warnCardDiagnostic(callCtx, "progress_waf_fallback_display")
				}
				mode = CardModeDisplay
			} else if !wire.DecimalID(messageID) {
				cancel()
				return
			} else {
				waf.RecordSuccess(CardModeCompact)
			}
		}
		if mode == CardModeDisplay {
			rendered, fits := p.renderCard(CardModeDisplay, id, "reasoning", history, false, false, false, false, false, maxBytes, replyOverhead)
			if !fits {
				cancel()
				return
			}
			displayPayload := clonePayloadMap(rendered.Payload)
			if replyEnvelope != nil {
				displayPayload["reply"] = replyEnvelope
			}
			if !profile.fitsPayload(displayPayload) {
				cancel()
				return
			}
			if !reserved {
				if !p.reserveProgressCard(callCtx) {
					cancel()
					return
				}
			}
			lastFrame = rendered.Fingerprint
			displayID := uuid.NewSHA1(uuid.NameSpaceOID, []byte(p.message.MessageID+":progress:display")).String()
			messageID, err = sendCard(displayPayload, displayID)
			if err != nil {
				if isOfficialBusiness403(err) {
					p.adapter.warnCardDiagnostic(callCtx, "progress_display_official_403")
					cancel()
					return
				}
				if next, degraded := waf.RecordFailure(CardModeDisplay, err); degraded && next == CardModeTyping {
					p.adapter.warnCardDiagnostic(callCtx, "progress_waf_fallback_typing")
				}
				cancel()
				return
			}
			if !wire.DecimalID(messageID) {
				cancel()
				return
			}
			p.displayMode = true
			waf.RecordSuccess(CardModeDisplay)
		}
		saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		saveErr := p.saveProgress(saveCtx, messageID, false)
		saveCancel()
		if saveErr != nil {
			cancel()
			return
		}
	} else {
		p.displayMode = source.Extra[progressRenderModeKey] == string(CardModeDisplay) || profileMode == CardModeDisplay
		if p.team != nil {
			previous := readTeamProgress(source.Extra[teamProgressKey])
			if previous == nil || previous.TaskID != p.team.TaskID {
				cancel()
				return
			}
		}
	}
	cancel()
	owner := &progressOwner{sourceID: source.MessageID}
	if _, loaded := p.adapter.progressOwners.LoadOrStore(messageID, owner); loaded {
		return
	}
	pendingDelivery := false
	defer func() {
		p.adapter.progressOwners.CompareAndDelete(messageID, owner)
		if pendingDelivery {
			// A delivery retry may have completed during the final edit.
			// The transport worker skips a live card, so check once more here.
			recheck, release := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer release()
			p.adapter.recoverDeliveredCard(recheck, source.MessageID)
		}
	}()
	p.visible.Store(p.team != nil)
	lastChange := time.Now()
	reminded := false
	edit := func(state string, transient bool) bool {
		outCtx, outCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer outCancel()
		if transient {
			if !p.checkTransientAuthorization(outCtx) {
				return false
			}
		} else if !p.checkAuthorization(withForceFresh(outCtx), true) {
			return false
		}
		history := p.progressHistory()
		if !transient {
			var row Inbox
			if p.adapter.inboxQuery(outCtx, p.message.MessageID).Select("state", "error_code").First(&row).Error != nil {
				return false
			}
			pendingDelivery = row.State == "reply_pending" || row.ErrorCode == "relay_delivery_unknown"
			if state == "completed" && row.State != "delivered" {
				state = "error"
			}
		}
		stopReceipt := !transient && state == "stopped"
		waiting, approvalTextCmd := p.pendingProposals(outCtx, state)
		timedOut := !pendingDelivery && state == "error" && errors.Is(ctx.Err(), context.DeadlineExceeded)

		editMode := CardModeCompact
		if p.displayMode || profileMode == CardModeDisplay {
			editMode = CardModeDisplay
		}
		const editOverhead = 64
		rendered, fits := p.renderCard(editMode, id, state, history, waiting, approvalTextCmd, pendingDelivery, timedOut, false, maxBytes, editOverhead)
		if !fits {
			return false
		}
		frame := rendered.Fingerprint
		isQuietEmit := false
		if transient && frame == lastFrame {
			if reminded || time.Since(lastChange) < progressQuietDelay || rendered.StatusTone != "Accent" {
				return true
			}
			quietRendered, quietFits := p.renderCard(editMode, id, state, history, waiting, approvalTextCmd, pendingDelivery, timedOut, true, maxBytes, editOverhead)
			if !quietFits {
				return true
			}
			rendered = quietRendered
			isQuietEmit = true
		}
		if transient {
			if p.advanceProgressSeq(outCtx) != nil {
				return false
			}
		} else if p.saveProgressFrame(outCtx, messageID, false, stopReceipt, history) != nil {
			return false
		}
		body, err := buildProgressEditBody(messageID, target, kind, rendered.Payload, p.seq, transient)
		if err != nil {
			return false
		}
		if stopReceipt {
			if im.CheckIMStopReceipt(outCtx) != nil {
				return false
			}
		} else {
			checkCtx := outCtx
			if !transient {
				switch state {
				case "completed", "error":
					checkCtx = im.WithOctoTaskProgressTerminalWrite(checkCtx)
				}
			}
			if err := im.CheckPlatformWrite(checkCtx); err != nil {
				return false
			}
		}
		if err := p.adapter.api.post(outCtx, "/v1/bot/message/edit", body, nil); err != nil {
			p.adapter.invalidateCardProfileCacheOnStatus(err)
			if isOfficialBusiness403(err) {
				p.adapter.warnCardDiagnostic(outCtx, "progress_edit_official_403")
			} else if _, degraded := waf.RecordFailure(editMode, err); degraded {
				p.adapter.warnCardDiagnostic(outCtx, "progress_edit_waf_degraded")
			}
			return false
		}
		if isQuietEmit {
			reminded = true
		} else if frame != lastFrame {
			lastFrame, lastChange, reminded = frame, time.Now(), false
		}
		if !transient && !pendingDelivery {
			var row Inbox
			// A failed final send can still be retried. Keep its card eligible
			// for recovery so a later delivery can replace the error state.
			if p.adapter.inboxQuery(outCtx, p.message.MessageID).Select("state").First(&row).Error == nil &&
				row.State != "reply_pending" {
				_ = p.saveProgressFrame(outCtx, messageID, true, stopReceipt, history)
			}
		}
		return true
	}

	dirty := false
	retries := 0
	ticker := time.NewTicker(p.adapter.progressCoalesceInterval())
	defer ticker.Stop()
	for {
		select {
		case <-p.updates:
			dirty = true
			retries = 0
		case <-ticker.C:
			// Wake once per unchanged stage, even if the best-effort edit fails.
			quiet := !reminded && time.Since(lastChange) >= progressQuietDelay
			if dirty || quiet {
				state := "reasoning"
				history := p.progressHistory()
				if (len(history) > 0 && history[len(history)-1] == "answer") || p.hasActiveOutput() {
					state = "answering"
				}
				dirty = !edit(state, true) && retries < 2
				if quiet && !dirty && time.Since(lastChange) >= progressQuietDelay {
					reminded = true
				}
				retries++
			}
		case result := <-p.finish:
			edit(progressResultState(result), false)
			return
		case <-ctx.Done():
			// Finish is queued before the request's deferred cancellation. Both
			// channels can be ready at once; prefer the actual delivery result.
			edit(p.resultAfterCancellation(), false)
			return
		}
	}
}

func (p *progressCard) hasActiveOutput() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outputChars > 0
}

const progressQuietDelay = 45 * time.Second

// Elapsed time alone is not a reason to push another edit. A SHA-256 digest
// over canonical semantic fields keeps hour-scale frame deduplication O(1) in
// memory and immune to timer-only drift.
func progressFrameKey(data map[string]any) string {
	return format.ProgressFrameFingerprint(data)
}

func progressResultState(result im.ProcessingResult) string {
	if result == im.ProcessingCompleted || result == im.ProcessingStopped {
		return string(result)
	}
	return "error"
}

func (p *progressCard) resultAfterCancellation() string {
	select {
	case result := <-p.finish:
		return progressResultState(result)
	default:
		return "error"
	}
}

// A restart can occur after the final answer is recorded but before the
// auxiliary card is finalized. Recover only cards created by this adapter;
// never re-run QA or alter the durable answer.
func (a *Adapter) recoverProgressCards(ctx context.Context) {
	if a.db == nil {
		return
	}
	a.expireTeamClaims(ctx)
	since := time.Now().Add(-24 * time.Hour)
	states := []string{"delivered", "failed", "finished"}
	var rows []Inbox
	// Primary indexed scan via idx_octo_inbox_progress_seq: open progress cards
	// always keep progress_seq > 0 until closed.
	err := a.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND state IN ? AND progress_seq > 0 AND updated_at > ?",
			a.tenantID, a.channelID, states, since).
		Order("updated_at DESC").Limit(100).Find(&rows).Error
	if err != nil {
		return
	}
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		seen[row.MessageID] = struct{}{}
	}
	// One-time startup drain for legacy pre-migration rows whose progress_seq
	// column is 0 while octo_progress_message_id exists in input JSON. Once
	// drained, steady-state sweeps never scan progress_seq = 0 rows.
	if !a.legacyProgressDrained.Load() && len(rows) < 100 {
		var legacy []Inbox
		lErr := a.db.WithContext(ctx).
			Where("tenant_id = ? AND channel_id = ? AND state IN ? AND progress_seq = 0 AND updated_at > ? "+
				"AND input LIKE ? AND input NOT LIKE ?",
				a.tenantID, a.channelID, states, since,
				"%octo_progress_message_id%", `%"octo_progress_closed":"true"%`).
			Order("updated_at DESC").Limit(100 - len(rows)).Find(&legacy).Error
		if lErr == nil {
			if len(legacy) == 0 {
				a.legacyProgressDrained.Store(true)
			} else {
				for _, row := range legacy {
					if _, dup := seen[row.MessageID]; !dup {
						seen[row.MessageID] = struct{}{}
						rows = append(rows, row)
					}
				}
			}
		}
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		a.recoverProgressRow(ctx, row)
	}
}

func (a *Adapter) recoverDeliveredCard(ctx context.Context, sourceID string) {
	var row Inbox
	if a.inboxQuery(ctx, sourceID).First(&row).Error == nil && (row.State == "delivered" || row.State == "failed") {
		a.recoverProgressRow(ctx, row)
	}
}

func (a *Adapter) recoverProgressRow(ctx context.Context, row Inbox) {
	var msg im.IncomingMessage
	if json.Unmarshal([]byte(row.Input), &msg) != nil || msg.MessageID != row.MessageID ||
		msg.Extra["octo_progress_closed"] == "true" || !wire.DecimalID(msg.Extra["octo_progress_message_id"]) {
		return
	}
	cardID := msg.Extra["octo_progress_message_id"]
	owner := &progressOwner{sourceID: row.MessageID}
	if _, live := a.progressOwners.LoadOrStore(cardID, owner); live {
		return
	}
	defer a.progressOwners.CompareAndDelete(cardID, owner)
	p := &progressCard{
		adapter:     a,
		message:     &msg,
		displayMode: msg.Extra[progressRenderModeKey] == string(CardModeDisplay),
	}
	if msg.Extra[progressStateKey] == "stopped" {
		p.stoppedTeam = msg.Extra[progressTeamCardKey] == "1" || msg.Extra[teamClaimKey] != "" || msg.Extra[teamProgressKey] != ""
		p.finishRecovered(ctx, "stopped")
		return
	}
	p.output = readOutput(msg.Extra[outputProgressKey])
	p.product = readProductWait(msg.Extra[relayWaitProgressKey])
	if row.ErrorCode == "relay_delivery_unknown" && validProductWait(p.product) {
		p.product.Phase = "unknown"
	}
	if raw := msg.Extra[teamProgressKey]; raw != "" {
		p.team = readTeamProgress(raw)
		if p.team == nil {
			return
		}
		p.team.interrupted = row.ErrorCode == interruptedTeamCode
		if p.team.FinishedAt.IsZero() {
			p.team.FinishedAt = row.UpdatedAt
		}
	}
	p.finishRecovered(ctx, row.State)
}

func (p *progressCard) finishRecovered(ctx context.Context, deliveryState string) {
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var profile progressProfile
	if p.adapter.fetchCardProfile(callCtx, &profile) != nil {
		return
	}
	profileMode := profile.resolveMode()
	if profileMode == "" || !p.checkAuthorization(callCtx, true) {
		return
	}
	target, kind, ok := p.adapter.typingTarget(p.message)
	if !ok {
		return
	}
	state := "error"
	switch deliveryState {
	case "delivered":
		state = "completed"
		// A delivered cancellation or error receipt is not a successful
		// report. A saved reply pending retry already has result counters.
		if p.team != nil {
			switch p.team.Outcome {
			case im.ProcessingStopped:
				state = "stopped"
			case im.ProcessingFailed:
				if !p.team.HasResult {
					state = "error"
				}
			}
		}
	case "finished", "stopped":
		state = "stopped"
	case "failed":
		if p.team != nil && p.team.Outcome == im.ProcessingStopped {
			state = "stopped"
		}
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(p.message.MessageID+":progress")).String()
	cardID := p.message.Extra["octo_progress_message_id"]
	var history []string
	stopped := state == "stopped"
	if !stopped && !p.hideTools {
		_ = json.Unmarshal([]byte(p.message.Extra["octo_progress_history"]), &history)
	}
	if len(history) > 6 {
		history = history[len(history)-6:]
	}
	waiting, approvalTextCmd := p.pendingProposals(callCtx, state)
	editMode := CardModeCompact
	if p.displayMode || profileMode == CardModeDisplay {
		editMode = CardModeDisplay
	}
	rendered, fits := p.renderCard(editMode, id, state, history, waiting, approvalTextCmd, false, false, false, profile.maxPayloadBytes(), 64)
	if !fits || p.saveProgressFrame(callCtx, cardID, false, stopped, history) != nil {
		return
	}
	editBody, err := buildProgressEditBody(cardID, target, kind, rendered.Payload, p.seq, false)
	if err != nil {
		return
	}
	if stopped {
		if im.CheckIMStopReceipt(callCtx) != nil {
			return
		}
	} else if err := im.CheckPlatformWrite(callCtx); err != nil {
		return
	}
	err = p.adapter.api.post(callCtx, "/v1/bot/message/edit", editBody, nil)
	p.adapter.invalidateCardProfileCacheOnStatus(err)
	if err == nil {
		_ = p.saveProgressFrame(callCtx, cardID, true, stopped, history)
	}
}

// ReconcileTeamFiles edits only the original closed card after an
// authenticated, explicit resend of a previously failed attachment.
// Neither a closed task nor its delivery/stop controls are reopened.
func (a *Adapter) ReconcileTeamFiles(ctx context.Context, caller *im.IncomingMessage, inputID, taskID string, sent int, complete bool) {
	if !im.ValidTeamProgressID(taskID) || sent <= 0 {
		return
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := a.DeliveredTeamReply(call, inputID, caller); err != nil {
		return
	}
	var row Inbox
	var src im.IncomingMessage
	if a.inboxQuery(call, inputID).Where("state = ?", "delivered").First(&row).Error != nil ||
		json.Unmarshal([]byte(row.Input), &src) != nil || src.MessageID != inputID || !a.sameTeamConversation(&src, caller) ||
		src.Extra[teamClaimKey] != taskID || src.Extra["octo_progress_closed"] != "true" {
		return
	}
	cardID := src.Extra["octo_progress_message_id"]
	team := readTeamProgress(src.Extra[teamProgressKey])
	output := readOutput(src.Extra[outputProgressKey])
	if !wire.DecimalID(cardID) || team == nil || team.TaskID != taskID || !team.Partial ||
		team.FinishedAt.IsZero() || team.Outcome != im.ProcessingCompleted ||
		sent <= output.Sent || sent-output.Sent > output.Failed || sent > output.Saved {
		return
	}
	owner := &progressOwner{sourceID: inputID}
	if _, busy := a.progressOwners.LoadOrStore(cardID, owner); busy {
		return
	}
	defer a.progressOwners.CompareAndDelete(cardID, owner)
	output.Failed -= sent - output.Sent
	output.Sent = sent
	team.Attachments = sent
	team.Partial = !complete || output.Sent != output.Saved || output.SaveFailed
	displayMode := src.Extra[progressRenderModeKey] == string(CardModeDisplay)
	p := &progressCard{adapter: a, message: &src, team: team, output: output, displayMode: displayMode}
	var profile progressProfile
	if a.fetchCardProfile(call, &profile) != nil {
		return
	}
	target, kind, ok := a.typingTarget(&src)
	profileMode := profile.resolveMode()
	if !ok || profileMode == "" || !p.checkAuthorization(call, true) {
		return
	}
	editMode := CardModeCompact
	if p.displayMode || profileMode == CardModeDisplay {
		editMode = CardModeDisplay
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(inputID+":progress")).String()
	rendered, fits := p.renderCard(editMode, id, "completed", nil, false, false, false, false, false, profile.maxPayloadBytes(), 64)
	if !fits {
		return
	}
	// Reserve an edit sequence under the inbox CAS. The immutable original
	// reply, routing data and the closed flag are not changed.
	last := effectiveProgressSeq(row, &src)
	seq := max(time.Now().UnixMicro(), last+1)
	src.Extra["octo_progress_seq"] = strconv.FormatInt(seq, 10)
	raw, err := json.Marshal(&src)
	if err != nil {
		return
	}
	if reserved, e := a.updateInboxSnapshot(call, inputID, row, map[string]any{"input": string(raw)}); e != nil || !reserved {
		return
	}
	if err := im.CheckPlatformWrite(call); err != nil {
		return
	}
	editBody, err := buildProgressEditBody(cardID, target, kind, rendered.Payload, seq, false)
	if err != nil {
		return
	}
	if err := a.api.post(call, "/v1/bot/message/edit", editBody, nil); err != nil {
		a.invalidateCardProfileCacheOnStatus(err)
		return
	}
	row.Input = string(raw)
	card, _ := json.Marshal(team)
	progress, _ := json.Marshal(output)
	src.Extra[teamProgressKey] = string(card)
	src.Extra[outputProgressKey] = string(progress)
	if final, e := json.Marshal(&src); e == nil {
		_, _ = a.updateInboxSnapshot(call, inputID, row, map[string]any{"input": string(final)})
	}
}
