package octo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/google/uuid"
)

// Progress cards are independent of durable answer delivery. Only fixed labels
// leave the process; raw thoughts, tool arguments and retrieval results do not.
// Groups require an explicit native mention of this Bot.
type progressCard struct {
	adapter *Adapter
	message *im.IncomingMessage
	updates chan struct{}
	finish  chan im.ProcessingResult
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	history []string
	started time.Time
	team    *teamProgress
	output  im.OutputProgress
	visible atomic.Bool
	seq     int64
}

type cardTemplateRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

type progressProfile struct {
	Enabled bool `json:"enabled"`
	Limits  struct {
		MaxPayloadBytes int `json:"max_payload_bytes"`
	} `json:"limits"`
	Config struct {
		CardEnabled        bool             `json:"card_enabled"`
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

func (p progressProfile) supported() bool {
	ok, _ := p.supportsProgress(false)
	return ok
}

// A progress display must be able to handle every action the platform may
// render. A team card can bind native stop, but never a blind business retry.
func (p progressProfile) supportsProgress(team bool) (supported, stop bool) {
	ref := p.Config.ReasoningRef
	if !p.Enabled || !p.Config.CardEnabled || !p.Config.ReasoningEnabled || ref == nil ||
		ref.ID != "ai.reasoning-process" || ref.Version != "0.4.1" ||
		!p.Templating.Supported || p.Templating.Wire != "template-ref/v1" {
		return false, false
	}
	matches := 0
	for _, template := range p.Templating.Templates {
		if template.ID != ref.ID || template.Version != ref.Version {
			continue
		}
		matches++
		active, result, failure := false, false, false
		for _, view := range template.Views {
			if len(view.Actions) != 0 {
				if !team || !p.Config.InteractionEnabled || view.Name != "active" ||
					len(view.Actions) != 1 || view.Actions[0] != "reasoning_stop" {
					return false, false
				}
				stop = true
			}
			switch view.Name {
			case "active":
				if active {
					return false, false
				}
				active = view.WireProfile == "octo/v2" && hasStates(view.States, "reasoning", "answering")
			case "result":
				if result {
					return false, false
				}
				result = view.WireProfile == "octo/v1" && hasStates(view.States, "completed", "stopped")
			case "error":
				if failure {
					return false, false
				}
				failure = view.WireProfile == "octo/v2" && hasStates(view.States, "error")
			default:
				return false, false
			}
		}
		if len(template.Views) != 3 || !active || !result || !failure {
			return false, false
		}
	}
	return matches == 1, stop
}

func (p progressProfile) fits(data map[string]any) bool {
	return p.fitsPayload(map[string]any{
		"type": 17, "template_ref": p.Config.ReasoningRef, "state": data["state"], "data": data,
	})
}

func (p progressProfile) fitsPayload(payload map[string]any) bool {
	limit := p.Limits.MaxPayloadBytes
	if limit == 0 || limit > 16<<10 {
		limit = 16 << 10
	}
	raw, err := json.Marshal(payload)
	return err == nil && len(raw) <= limit
}

func hasStates(states []string, required ...string) bool {
	for _, want := range required {
		found := false
		for _, state := range states {
			found = found || state == want
		}
		if !found {
			return false
		}
	}
	return true
}

var _ im.ProcessingProgressNotifier = (*Adapter)(nil)

// StartProcessingProgress creates a capability-gated card for an admitted message.
func (a *Adapter) StartProcessingProgress(
	ctx context.Context,
	msg *im.IncomingMessage,
) im.ProcessingProgress {
	if a == nil || a.db == nil || msg == nil || ctx.Err() != nil {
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
	if p.team != nil {
		// Team cards use one coalesced child snapshot. Parent tool events must
		// not reveal hidden tool activity or cause redundant edits.
		return
	}
	if _, _, ok := progressStageText(stage); !ok {
		return
	}
	p.mu.Lock()
	p.history = compactProgressStage(p.history, stage)
	p.mu.Unlock()
	p.notify()
}

func (p *progressCard) notify() {
	select {
	case p.updates <- struct{}{}:
	default:
	}
}

// Keep one entry per invocation rather than displaying its start and finish as
// separate steps. A retry of the same failed step is retained as one entry.
func compactProgressStage(history []string, stage string) []string {
	if _, _, ok := progressStageText(stage); !ok {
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
			case previousOutcome == "failed" && outcome == "":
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
	scope, err := p.adapter.AuthorizeExecution(ctx, nil, p.message)
	if err != nil || scope == nil || !p.refreshTeamPolicy(scope.TeamPolicy) {
		return false
	}
	var saved Inbox
	err = p.adapter.inboxQuery(ctx, p.message.MessageID).Select("authority", "state").First(&saved).Error
	return err == nil && saved.State != "ignored" && permitsReply(saved.Authority, scope)
}

// Record only the card identity, fixed stages and public team projection.
// The original message and its authorization fingerprint remain unchanged.
func (p *progressCard) saveProgress(ctx context.Context, id string, closed bool, history ...[]string) error {
	for range 4 {
		var row Inbox
		if err := p.adapter.inboxQuery(ctx, p.message.MessageID).Select("input", "state", "attempts").First(&row).Error; err != nil {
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
		p.mu.Lock()
		output := p.output
		p.mu.Unlock()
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
		if len(history) > 0 && !closed {
			// Reserve the sequence before posting. A restart, delayed frame
			// or backwards clock must not supersede the terminal edit.
			last, _ := strconv.ParseInt(stored.Extra["octo_progress_seq"], 10, 64)
			p.seq = max(time.Now().UnixMicro(), last+1)
			stored.Extra["octo_progress_seq"] = strconv.FormatInt(p.seq, 10)
		}
		if len(history) > 0 && len(history[0]) > 0 {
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
		if ok, err := p.adapter.updateInboxSnapshot(ctx, p.message.MessageID, row, map[string]any{"input": string(raw)}); err != nil || ok {
			return err
		}
	}
	return errors.New("progress metadata changed repeatedly")
}

// progressStageText returns only fixed, public descriptions. A result describes
// one completed tool invocation, never the quality or quantity of its output.
func progressStageText(stage string) (string, string, bool) {
	if stage == "earlier" {
		return "较早的处理步骤已省略", "Accent", true
	}
	labels := map[string]string{
		"knowledge": "检索已授权的知识库", "documents": "查阅已授权的文档",
		"source": "查阅已授权的资料", "configuration": "核对当前区域配置",
		"preview": "准备知识变更预览", "confirmation": "处理知识变更确认",
		"contacts": "查找资料负责人", "issues": "处理知识反馈", "report": "生成知识报告",
		"answer": "整理答复",
	}
	base, outcome, _ := strings.Cut(stage, ":")
	label, ok := labels[base]
	if !ok {
		return "", "", false
	}
	switch outcome {
	case "":
		return "正在" + label, "Accent", true
	case "done":
		return label + "步骤已返回", "Good", true
	case "failed":
		return label + "步骤未成功", "Attention", true
	case "retry":
		return "正在重试" + label, "Accent", true
	case "retried":
		return label + "步骤已返回（重试后）", "Good", true
	default:
		return "", "", false
	}
}

func progressData(id, state string, history []string, waiting bool, elapsed time.Duration) map[string]any {
	title, detail, tone := "处理中", "已收到请求，正在处理", "Accent"
	var compact []string
	for _, stage := range history {
		compact = compactProgressStage(compact, stage)
	}
	phases := make([]any, 0, 6)
	for _, stage := range compact {
		text, stepTone, ok := progressStageText(stage)
		if !ok {
			continue
		}
		detail = text
		hint := "处理仍在进行"
		switch {
		case stage == "earlier":
			hint = "仅显示最近的处理步骤"
		case strings.HasSuffix(stage, ":retried"):
			hint = "已自动重试，结果以最终答复为准"
		case strings.HasSuffix(stage, ":done"):
			hint = "调用已返回，结果以最终答复为准"
		case strings.HasSuffix(stage, ":failed"):
			hint = "本步骤未成功，详情以最终答复为准"
		case strings.HasSuffix(stage, ":retry"):
			hint = "正在自动重试"
		}
		if stage == "answer" && state == "completed" {
			text, stepTone, hint = "答复已整理", "Good", "最终答复已发送"
		}
		phases = append(phases, map[string]any{"thought": text, "actions": []any{
			map[string]any{"tool": "说明", "detail": hint, "statusGlyph": "●", "statusTone": stepTone},
		}})
	}
	if len(phases) == 0 {
		phases = []any{map[string]any{"thought": "已收到请求", "actions": []any{
			map[string]any{"tool": "说明", "detail": "正在准备处理", "statusGlyph": "●", "statusTone": "Accent"},
		}}}
	}
	switch state {
	case "answering":
		title = "正在回答"
	case "completed":
		title, detail, tone = "答复已发送", "本次答复已发送", "Good"
		if waiting {
			title, detail = "预览已生成", "操作状态以确认卡或最新回复为准"
		}
		if elapsed >= time.Second {
			detail += fmt.Sprintf(" · 用时 %d 秒", int(elapsed.Seconds()))
		}
	case "stopped":
		title, detail, tone = "已停止", "本次处理已停止", "Attention"
	case "error":
		title, detail, tone = "未完成", "处理未能正常完成", "Attention"
	}
	active := state == "reasoning" || state == "answering"
	data := map[string]any{
		"reasoningId": id, "state": state, "title": "处理进度", "statusLabel": title,
		"timerText":  fmt.Sprintf("用时 %d 秒", max(0, int(elapsed.Seconds()))),
		"statusTone": tone, "traceExpanded": active, "traceCollapsed": !active,
		"collapsedSummary": detail, "phases": phases,
	}
	if active {
		data["progressText"] = detail
	}
	if state == "error" {
		data["errorTitle"], data["errorMessage"] = "处理未完成", "请查看最终回复或稍后重试。"
	}
	return data
}

func (p *progressCard) hasPendingPreview(ctx context.Context) bool {
	if p.adapter.business == nil {
		return false
	}
	var count int64
	err := p.adapter.db.WithContext(ctx).Table("octo_knowledge_proposals").
		Where("tenant_id = ? AND channel_id = ? AND source_message_id = ? AND user_id = ? "+
			"AND status = ? AND expires_at > ?",
			p.adapter.tenantID, p.adapter.channelID, p.message.MessageID, p.message.UserID, "pending", time.Now()).
		Count(&count).Error
	return err == nil && count > 0
}

// A normal group answer needs no visible placeholder. Team cards also expose
// the live stop action, so keep their existing immediate capability check.
const groupProgressDelay = 3 * time.Second

func (p *progressCard) run(ctx context.Context) {
	defer close(p.done)
	if p.team == nil && p.message.ChatType == im.ChatTypeGroup {
		timer := time.NewTimer(groupProgressDelay)
		defer timer.Stop()
		select {
		case <-p.finish:
			return
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	var profile progressProfile
	err := p.adapter.api.request(callCtx, http.MethodGet, "/v1/bot/card/profile", nil, &profile)
	supported, stop := profile.supportsProgress(p.team != nil)
	if err != nil || !supported || !p.authorized(callCtx) {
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
		source.MessageID != p.message.MessageID || !p.adapter.sameTeamConversation(&source, p.message) ||
		(stop && (p.team == nil || source.Extra[teamClaimKey] != p.team.TaskID)) {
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
	ref := *profile.Config.ReasoningRef
	messageID := source.Extra["octo_progress_message_id"]
	if source.Extra["octo_progress_closed"] == "true" {
		cancel()
		return
	}
	var lastFrame string
	if !wire.DecimalID(messageID) {
		data := p.frame(id, "reasoning", p.progressHistory(), false)
		payload := map[string]any{
			"type": 17, "template_ref": ref, "state": data["state"], "data": data,
		}
		if kind != 1 {
			// Use the native card reply envelope, but never duplicate the original
			// text, attachment links or nested quotations into progress traffic.
			original := source.Extra["octo_message_id"]
			if source.Extra["octo_card_event_key"] != "" || !wire.DecimalID(original) || original != p.message.Extra["octo_message_id"] {
				cancel()
				return
			}
			payload["reply"] = map[string]any{"message_id": original, "from_uid": source.UserID, "from_name": source.UserName}
		}
		if !profile.fitsPayload(payload) {
			cancel()
			return
		}
		lastFrame = progressFrameKey(data)
		var sent struct {
			ID json.RawMessage `json:"message_id"`
		}
		err = p.adapter.api.post(callCtx, "/v1/bot/sendMessage", map[string]any{
			"channel_id": target, "channel_type": kind, "client_msg_no": id,
			"payload": payload,
		}, &sent)
		messageID = wire.ReadID(sent.ID)
		if err != nil || !wire.DecimalID(messageID) {
			cancel()
			return
		}
		saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		saveErr := p.saveProgress(saveCtx, messageID, false)
		saveCancel()
		if saveErr != nil {
			cancel()
			return
		}
	} else if p.team != nil {
		previous := readTeamProgress(source.Extra[teamProgressKey])
		if previous == nil || previous.TaskID != p.team.TaskID {
			cancel()
			return
		}
	}
	cancel()
	owner := &progressOwner{sourceID: source.MessageID}
	if stop && p.team != nil {
		owner.stopTaskID = p.team.TaskID
	}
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
	edit := func(state string, transient bool) bool {
		outCtx, outCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer outCancel()
		if !p.authorized(outCtx) {
			return false
		}
		history := p.progressHistory()
		if !transient {
			var row Inbox
			if p.adapter.inboxQuery(outCtx, p.message.MessageID).Select("state").First(&row).Error != nil {
				return false
			}
			pendingDelivery = row.State == "reply_pending"
			if state == "completed" && row.State != "delivered" {
				state = "error"
			}
		}
		waiting := state == "completed" && p.hasPendingPreview(outCtx)
		data := p.frame(id, state, history, waiting)
		if pendingDelivery && state == "error" {
			data["statusLabel"], data["errorTitle"] = "投递待确认", "投递待确认"
			data["errorMessage"] = "正在核对原答复的送达状态，请勿重复提交任务。"
		}
		frame := progressFrameKey(data)
		if transient && frame == lastFrame {
			return true
		}
		if !profile.fits(data) || p.saveProgress(outCtx, messageID, false, history) != nil {
			return false
		}
		body := map[string]any{
			"message_id": messageID, "channel_id": target, "channel_type": kind,
			"template_ref": ref, "state": data["state"], "data": data,
			"card_seq": p.seq,
		}
		if transient {
			body["transient"] = true
		}
		if p.adapter.api.post(outCtx, "/v1/bot/message/edit", body, nil) != nil {
			return false
		}
		lastFrame = frame
		if !transient && !pendingDelivery {
			var row Inbox
			// A failed final send can still be retried. Keep its card eligible
			// for recovery so a later delivery can replace the error state.
			if p.adapter.inboxQuery(outCtx, p.message.MessageID).Select("state").First(&row).Error == nil &&
				row.State != "reply_pending" {
				_ = p.saveProgress(outCtx, messageID, true, history)
			}
		}
		return true
	}
	dirty := false
	retries := 0
	ticker := time.NewTicker(800 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-p.updates:
			dirty = true
			retries = 0
		case <-ticker.C:
			if dirty {
				state := "reasoning"
				history := p.progressHistory()
				if len(history) > 0 && history[len(history)-1] == "answer" {
					state = "answering"
				}
				dirty = !edit(state, true) && retries < 2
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

// Elapsed time alone is not a reason to push another edit.
func progressFrameKey(data map[string]any) string {
	key, _ := json.Marshal([]any{data["state"], data["statusLabel"], data["progressText"], data["phases"]})
	return string(key)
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
	var rows []Inbox
	err := a.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND state IN ? AND updated_at > ? "+
			"AND input LIKE ? AND input NOT LIKE ?",
			a.tenantID, a.channelID, []string{"delivered", "failed", "finished"},
			time.Now().Add(-24*time.Hour), "%octo_progress_message_id%", `%"octo_progress_closed":"true"%`).
		Order("updated_at DESC").Limit(100).Find(&rows).Error
	if err != nil {
		return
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
	p := &progressCard{adapter: a, message: &msg, output: readOutput(msg.Extra[outputProgressKey])}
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
	if p.adapter.api.request(callCtx, http.MethodGet, "/v1/bot/card/profile", nil, &profile) != nil {
		return
	}
	if ok, _ := profile.supportsProgress(p.team != nil); !ok || !p.authorized(callCtx) {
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
	case "finished":
		state = "stopped"
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(p.message.MessageID+":progress")).String()
	cardID := p.message.Extra["octo_progress_message_id"]
	var history []string
	_ = json.Unmarshal([]byte(p.message.Extra["octo_progress_history"]), &history)
	if len(history) > 6 {
		history = history[len(history)-6:]
	}
	data := p.frame(id, state, history, state == "completed" && p.hasPendingPreview(callCtx))
	if !profile.fits(data) || p.saveProgress(callCtx, cardID, false, history) != nil {
		return
	}
	err := p.adapter.api.post(callCtx, "/v1/bot/message/edit", map[string]any{
		"message_id": cardID, "channel_id": target, "channel_type": kind,
		"template_ref": *profile.Config.ReasoningRef, "state": state,
		"data": data, "card_seq": p.seq,
	}, nil)
	if err == nil {
		_ = p.saveProgress(callCtx, cardID, true, history)
	}
}
