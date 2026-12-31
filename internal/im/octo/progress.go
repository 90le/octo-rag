package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/google/uuid"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// Progress cards are independent of durable answer delivery. Only fixed labels
// leave the process; raw thoughts, tool arguments and retrieval results do not.
// Groups require an explicit native mention of this Bot.
type progressCard struct {
	adapter        *Adapter
	message        *im.IncomingMessage
	updates        chan struct{}
	finish         chan im.ProcessingResult
	done           chan struct{}
	once           sync.Once
	mu             sync.Mutex
	history        []string
	hideTools      bool
	started        time.Time
	team           *teamProgress
	stoppedTeam    bool
	output         im.OutputProgress
	product        im.ProductWaitProgress
	evidence       progressEvidence
	sessionPending int
	ticket         *admissionTicket
	visible        atomic.Bool
	displayMode    bool
	seq            int64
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

var (
	_ im.ProcessingProgressNotifier = (*Adapter)(nil)
	_ im.SessionQueueProgress       = (*progressCard)(nil)
)

const maxDisplaySessionPending = 99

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
	if _, _, ok := publicStep(stage); !ok {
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
	if _, _, ok := publicStep(stage); !ok {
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
			// recovery cannot reconstruct the interrupted run from old fields,
			// while retaining the team-card capability flag for interactive templates.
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

// The labels below describe observed actions, never model text or inferred
// results. A successful lookup need not have returned any matching records.
type publicProgressStep struct {
	task, action, done, hint string
}

var progressSteps = map[string]publicProgressStep{
	"earlier":        {"", "较早步骤", "已省略", "仅保留最近的处理记录"},
	"knowledge":      {"检索资料", "检索知识库", "已检索当前可用的知识库", "仅查询当前会话可访问的资料"},
	"documents":      {"核对原文", "核对文档原文", "已完成文档查询", "核对原文与问题的关联"},
	"source":         {"查阅资料", "查阅授权资料", "已完成资料查询", "仅查询当前允许访问的来源"},
	"configuration":  {"区域配置", "核对当前区域配置", "已完成配置查询", "核对本会话可用的配置"},
	"preview":        {"知识变更", "准备知识变更预览", "已完成预览请求", "预览不代表变更已生效"},
	"confirmation":   {"知识变更", "处理知识变更确认", "确认请求已返回", "变更结果以最新回执为准"},
	"contacts":       {"资料负责人", "查找资料负责人", "已完成负责人查询", "仅查询授权范围内的负责人"},
	"issues":         {"知识反馈", "处理知识反馈", "已完成反馈请求", "反馈状态以答复为准"},
	"report":         {"知识报告", "生成知识报告", "报告生成请求已返回", "报告与附件的投递状态分别核实"},
	"sandbox":        {"准备工作区", "准备独立工作区", "工作区已就绪", "为本次任务准备隔离环境"},
	"attachment":     {"读取附件", "读取本轮附件", "附件读取步骤已结束", "仅处理本轮可用附件"},
	"shell":          {"处理数据", "在工作区执行任务", "执行请求已返回", "执行结束后还需核实输出"},
	"shell_async":    {"后台任务", "提交后台任务", "后台任务已提交", "提交成功不代表后台任务已完成"},
	"workspace_edit": {"编辑工作区文件", "编辑工作区文件", "已完成工作区文件编辑", "仅在独立工作区中编辑文件，尚未外发"},
	"save":           {"文件交付", "保存文件原件", "保存请求已返回", "文件保存与发送分别核实"},
	"relay":          {"产品转询", "等待产品助手答复", "转询请求已返回", "仅采用与本轮提问相关的正式答复"},
	"steer":          {"调整方向", "融合补充说明", "已融合补充说明", "已按最新补充重新整理答复"},
	"answer":         {"整理答复", "整理答复", "答复已整理", "最终答复将在本会话中显示"},
}

func publicStep(stage string) (publicProgressStep, string, bool) {
	base, outcome, hasOutcome := strings.Cut(stage, ":")
	step, ok := progressSteps[base]
	if !hasOutcome {
		return step, "", ok
	}
	switch outcome {
	case "done", "failed", "retry", "retried":
		return step, outcome, ok && base != "earlier"
	}
	return publicProgressStep{}, "", false
}

func progressData(id, state string, history []string, waiting bool, elapsed time.Duration) map[string]any {
	task, title, detail, tone := "处理进度", "已收到问题", "正在准备回答", "Accent"
	active := state == "reasoning" || state == "answering"
	var compact []string
	for _, stage := range history {
		compact = compactProgressStage(compact, stage)
	}
	phases := make([]any, 0, 6)
	lastResult, failure := "", ""
	for i, stage := range compact {
		step, outcome, _ := publicStep(stage)
		if stage == "earlier" {
			phases = append(phases, map[string]any{"thought": "较早步骤已省略", "actions": []any{
				progressAction(step.action, step.hint, "Accent"),
			}})
			continue
		}
		if stage != "answer" || task == "处理进度" {
			task = step.task
		}
		if stage == "answer" && state == "completed" {
			outcome = "done"
		}
		label, stepTone := step.action+" · 已开始", "Accent"
		switch outcome {
		case "done", "retried":
			label, stepTone = step.action+" · 已结束", "Good"
			if outcome == "retried" {
				label += "（重试后）"
			}
			title, detail, tone = step.done, step.hint, "Accent"
			if stage != "answer" {
				lastResult = step.done
			}
		case "failed":
			label, stepTone = step.action+" · 未成功", "Attention"
			failure = step.action + "未成功"
			title, detail, tone = failure, "等待后续处理结果", "Warning"
			step.hint = "此步骤没有确认成功"
		case "retry":
			label = step.action + " · 重试"
			title, detail, tone = "正在重试"+step.action, "无需重复提交问题", "Warning"
		default:
			if active && i == len(compact)-1 {
				label = step.action + " · 进行中"
			}
			title, detail, tone = "正在"+step.action, step.hint, "Accent"
			if lastResult != "" {
				detail = lastResult
			}
		}
		phases = append(phases, map[string]any{"thought": label, "actions": []any{
			progressAction(step.action, step.hint, stepTone),
		}})
	}
	if len(phases) == 0 {
		phases = []any{map[string]any{"thought": "已收到问题", "actions": []any{
			progressAction("接收问题", "已进入本会话的处理流程", "Good"),
		}}}
	}
	switch state {
	case "answering":
		title = "正在整理答复"
	case "completed":
		title, detail, tone = "答复已发送", "请查看本会话中的回复", "Good"
		if lastResult != "" {
			detail = lastResult
		}
		if failure != "" {
			title, detail, tone = "已回复，部分步骤未成功", failure, "Warning"
		}
		if waiting {
			title, detail, tone = "等待发起人确认", "请查看确认卡，操作状态以最新回复为准", "Warning"
		}
	case "stopped":
		title, detail, tone = "任务已停止", "已提交的操作请核对原回执", "Warning"
	case "error":
		title, detail, tone = "未能完成任务", "请先核对会话中的回复和附件", "Attention"
		if failure != "" {
			detail = failure
		}
	}
	timer := formatProgressElapsed(elapsed)
	summary := detail
	if elapsed >= time.Second {
		summary += " · " + timer
	}
	data := map[string]any{
		"reasoningId": id, "state": state, "title": task, "statusLabel": title,
		"timerText":  timer,
		"statusTone": tone, "traceExpanded": false, "traceCollapsed": true,
		"collapsedSummary": summary, "phases": phases,
	}
	if active {
		data["progressText"] = detail
	}
	if state == "error" {
		data["errorTitle"], data["errorMessage"] = "处理未完成", "请查看最终回复或稍后重试。"
	}
	return data
}

// Use the same policy for ordinary and team completion frames. A workspace
// draft has no interactive card, even when the channel supports cards.
func (p *progressCard) completionFrame(ctx context.Context, id, state string, history []string) map[string]any {
	if state == "stopped" {
		// Live and recovered stops carry no steps, member names or output counts.
		return progressData(id, "stopped", nil, false, 0)
	}
	var proposals []struct{ Payload []byte }
	if state == "completed" && p.adapter.business != nil {
		err := p.adapter.db.WithContext(ctx).Table("octo_knowledge_proposals").Select("payload").
			Where("tenant_id = ? AND channel_id = ? AND source_message_id = ? AND user_id = ? "+
				"AND status = ? AND expires_at > ?",
				p.adapter.tenantID, p.adapter.channelID, p.message.MessageID, p.message.UserID, "pending", time.Now()).
			Find(&proposals).Error
		if err != nil {
			proposals = nil
		}
	}
	data := p.frame(id, state, history, len(proposals) > 0)
	for _, proposal := range proposals {
		var input struct {
			WorkspacePath string `json:"workspace_path"`
		}
		if json.Unmarshal(proposal.Payload, &input) != nil || input.WorkspacePath == "" {
			return data
		}
	}
	if len(proposals) > 0 {
		summary, _ := data["collapsedSummary"].(string)
		data["collapsedSummary"] = strings.Replace(summary, "请查看确认卡", "请按回复中的确认命令操作", 1)
	}
	return data
}

// A normal group answer needs no visible placeholder. Replies completing under
// 1.2s stay zero-card-cost while longer turns show responsive progress. Team
// cards also expose the live stop action, so keep their immediate check.
const groupProgressDelay = 1200 * time.Millisecond

func formatProgressElapsed(elapsed time.Duration) string {
	secs := max(0, int(elapsed.Seconds()))
	if secs < 60 {
		return fmt.Sprintf("用时 %d 秒", secs)
	}
	if secs < 3600 {
		mins, rem := secs/60, secs%60
		if rem == 0 {
			return fmt.Sprintf("用时 %d 分", mins)
		}
		return fmt.Sprintf("用时 %d 分 %d 秒", mins, rem)
	}
	hours, remMins := secs/3600, (secs%3600)/60
	if remMins == 0 {
		return fmt.Sprintf("用时 %d 小时", hours)
	}
	return fmt.Sprintf("用时 %d 小时 %d 分", hours, remMins)
}

func (p *progressCard) run(ctx context.Context) {
	defer close(p.done)
	if p.team == nil && p.message.ChatType == im.ChatTypeGroup {
		if wait := p.adapter.groupProgressWait(); wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-p.finish:
				return
			case <-ctx.Done():
				return
			case <-timer.C:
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
	supported, stop := profile.supportsProgress(p.team != nil)
	if err != nil || !supported || !p.checkAuthorization(callCtx, true) {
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
	waf := p.adapter.wafFallback()
	if waf.Mode() == CardModeTyping {
		p.adapter.warnCardDiagnostic(callCtx, "progress_waf_typing_fallback")
		cancel()
		return
	}
	var lastFrame string
	if !wire.DecimalID(messageID) {
		data := p.frame(id, "reasoning", p.progressHistory(), false)
		replyEnvelope := map[string]any(nil)
		if kind != 1 {
			// Use the native card reply envelope, but never duplicate the original
			// text, attachment links or nested quotations into progress traffic.
			original := source.Extra["octo_message_id"]
			if source.Extra["octo_card_event_key"] != "" || !wire.DecimalID(original) || original != p.message.Extra["octo_message_id"] {
				cancel()
				return
			}
			replyEnvelope = map[string]any{"message_id": original, "from_uid": source.UserID, "from_name": source.UserName}
		}
		buildDisplayPayload := func(d map[string]any) map[string]any {
			dp := progressDisplayCardPayload(d)
			if replyEnvelope != nil {
				dp["reply"] = replyEnvelope
			}
			return dp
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
		if mode == CardModeCompact {
			payload := map[string]any{
				"type": 17, "template_ref": ref, "state": data["state"], "data": data,
			}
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
			lastFrame = progressFrameKey(data)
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
				p.adapter.warnCardDiagnostic(callCtx, "progress_waf_fallback_display")
				mode = CardModeDisplay
			} else if !wire.DecimalID(messageID) {
				cancel()
				return
			} else {
				waf.RecordSuccess(CardModeCompact)
			}
		}
		if mode == CardModeDisplay {
			displayPayload := buildDisplayPayload(data)
			if !profile.fitsPayload(displayPayload) {
				cancel()
				return
			}
			if lastFrame == "" {
				if !p.reserveProgressCard(callCtx) {
					cancel()
					return
				}
				lastFrame = progressFrameKey(data)
			}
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
		p.displayMode = source.Extra[progressRenderModeKey] == string(CardModeDisplay)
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
	if stop && p.team != nil && !p.displayMode {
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
		data := p.completionFrame(outCtx, id, state, history)
		if pendingDelivery && state == "error" {
			data["statusLabel"], data["errorTitle"] = "投递待确认", "投递待确认"
			data["errorMessage"] = "正在核对原答复的送达状态，请勿重复提交任务。"
		} else if state == "error" && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			data["statusLabel"], data["errorTitle"] = "本次处理超时", "处理超时"
			data["errorMessage"] = "未确认本轮结果，请先核对会话里的答复和附件。"
		}
		frame := progressFrameKey(data)
		if transient && frame == lastFrame {
			if reminded || !markProgressQuiet(data, time.Since(lastChange)) {
				return true
			}
		}
		var body map[string]any
		editMode := CardModeCompact
		if p.displayMode {
			editMode = CardModeDisplay
			displayPayload := progressDisplayCardPayload(data)
			if !profile.fitsPayload(displayPayload) {
				return false
			}
			if transient {
				if p.advanceProgressSeq(outCtx) != nil {
					return false
				}
			} else if p.saveProgressFrame(outCtx, messageID, false, stopReceipt, history) != nil {
				return false
			}
			encoded, err := json.Marshal(displayPayload)
			if err != nil {
				return false
			}
			body = map[string]any{
				"message_id": messageID, "channel_id": target, "channel_type": kind,
				"content_edit": string(encoded), "card_seq": p.seq,
			}
		} else {
			if !profile.fits(data) {
				return false
			}
			if transient {
				if p.advanceProgressSeq(outCtx) != nil {
					return false
				}
			} else if p.saveProgressFrame(outCtx, messageID, false, stopReceipt, history) != nil {
				return false
			}
			body = map[string]any{
				"message_id": messageID, "channel_id": target, "channel_type": kind,
				"template_ref": ref, "state": data["state"], "data": data,
				"card_seq": p.seq,
			}
		}
		if transient {
			body["transient"] = true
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
		if frame != lastFrame {
			lastFrame, lastChange, reminded = frame, time.Now(), false
		} else {
			reminded = true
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
				if len(history) > 0 && history[len(history)-1] == "answer" {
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

const progressQuietDelay = 45 * time.Second

// Unchanged progress is not evidence of an active worker, a timeout, or a
// failed job. Only annotate ordinary activity, never overwrite warnings.
func markProgressQuiet(data map[string]any, quiet time.Duration) bool {
	if quiet < progressQuietDelay || data["statusTone"] != "Accent" {
		return false
	}
	label, _ := data["statusLabel"].(string)
	if len([]rune(label)) > 25 {
		return false
	}
	data["statusLabel"], data["statusTone"] = "上次更新 · "+label, "Warning"
	for _, key := range []string{"progressText", "collapsedSummary"} {
		detail, _ := data[key].(string)
		text := []rune("暂无新进度 · " + detail)
		if len(text) > 160 {
			text = append(text[:159], '…')
		}
		data[key] = string(text)
	}
	return true
}

// Elapsed time alone is not a reason to push another edit. A SHA-256 digest
// over canonical semantic fields keeps hour-scale frame deduplication O(1) in
// memory and immune to timer-only drift.
func progressFrameKey(data map[string]any) string {
	key, _ := json.Marshal([]any{
		data["state"], data["title"], data["statusLabel"], data["statusTone"],
		data["progressText"], data["phases"], data["errorTitle"], data["errorMessage"],
	})
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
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
	if ok, _ := profile.supportsProgress(p.team != nil || p.stoppedTeam); !ok || !p.checkAuthorization(callCtx, true) {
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
	data := p.completionFrame(callCtx, id, state, history)
	var editBody map[string]any
	if p.displayMode {
		displayPayload := progressDisplayCardPayload(data)
		if !profile.fitsPayload(displayPayload) || p.saveProgressFrame(callCtx, cardID, false, stopped, history) != nil {
			return
		}
		encoded, err := json.Marshal(displayPayload)
		if err != nil {
			return
		}
		editBody = map[string]any{
			"message_id": cardID, "channel_id": target, "channel_type": kind,
			"content_edit": string(encoded), "card_seq": p.seq,
		}
	} else {
		if !profile.fits(data) || p.saveProgressFrame(callCtx, cardID, false, stopped, history) != nil {
			return
		}
		editBody = map[string]any{
			"message_id": cardID, "channel_id": target, "channel_type": kind,
			"template_ref": *profile.Config.ReasoningRef, "state": state,
			"data": data, "card_seq": p.seq,
		}
	}
	if stopped {
		if im.CheckIMStopReceipt(callCtx) != nil {
			return
		}
	} else if err := im.CheckPlatformWrite(callCtx); err != nil {
		return
	}
	err := p.adapter.api.post(callCtx, "/v1/bot/message/edit", editBody, nil)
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
	if supported, _ := profile.supportsProgress(true); !ok || !supported || !p.checkAuthorization(call, true) {
		return
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(inputID+":progress")).String()
	data := p.frame(id, "completed", nil, false)
	var contentEdit string
	if p.displayMode {
		displayPayload := progressDisplayCardPayload(data)
		if !profile.fitsPayload(displayPayload) {
			return
		}
		encoded, err := json.Marshal(displayPayload)
		if err != nil {
			return
		}
		contentEdit = string(encoded)
	} else if !profile.fits(data) {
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
	var editBody map[string]any
	if p.displayMode {
		editBody = map[string]any{
			"message_id": cardID, "channel_id": target, "channel_type": kind,
			"content_edit": contentEdit, "card_seq": seq,
		}
	} else {
		editBody = map[string]any{
			"message_id": cardID, "channel_id": target, "channel_type": kind,
			"template_ref": *profile.Config.ReasoningRef, "state": "completed", "data": data, "card_seq": seq,
		}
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
