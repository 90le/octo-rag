package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// errTeamPlanNotReady marks a transient or non-completed collaboration group
// state (such as a child run still draining at turn end) that must not be
// misclassified as a permission revocation (ErrScopeDenied).
var errTeamPlanNotReady = errors.New("team plan not ready for delivery")

func goalDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type teamPlan struct {
	turn     *octoTeamTurn
	binding  *octoExecutionBinding
	message  string
	revision int64
}

func currentTeamPlan(ctx context.Context) (*teamPlan, error) {
	st := imTurnStateFromContext(ctx)
	if st == nil || st.octoTeamTurn == nil {
		return nil, nil
	}
	t := st.octoTeamTurn
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.guarded {
		// A channel without a runtime cannot mint a delivery capability.
		// Compatibility turns keep the channel's existing receipt path.
		return nil, nil
	}
	if t.binding == nil || t.assistantID == "" || (t.status.GroupID != "" && t.status.GroupID != t.assistantID) ||
		t.stopping || t.failed || ctx.Err() != nil {
		return nil, ErrScopeDenied
	}
	return &teamPlan{turn: t, binding: t.binding, message: t.assistantID, revision: t.status.PlanRevision}, nil
}

func (p *teamPlan) read(ctx context.Context) (*collaboration.Group, error) {
	if ctx == nil || ctx.Err() != nil {
		return nil, ErrScopeDenied
	}
	if p.turn != nil && p.turn.authorize != nil && p.turn.authorize(ctx) != nil {
		return nil, ErrScopeDenied
	}
	b := p.binding
	const maxSettleAttempts = 10
	for attempt := 0; ; attempt++ {
		g, err := appservice.ReadChannelGoals(ctx, b.service.db, b.sessionID, p.message)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, collaboration.ErrScope) {
				return nil, ErrScopeDenied
			}
			if p.turn != nil && p.turn.authorize != nil && p.turn.authorize(ctx) != nil {
				return nil, ErrScopeDenied
			}
			logger.Warnf(ctx, "[IM] team plan read failed stage=read_goals reason_code=%s", imLogReason(err))
			return nil, errTeamPlanNotReady
		}
		if g == nil {
			logger.Warnf(ctx, "[IM] team plan missing stage=read_goals")
			return nil, errTeamPlanNotReady
		}
		if g.Scope.ID != p.message || g.PlanRevision != p.revision {
			logger.Warnf(ctx, "[IM] team plan scope mismatch stage=read_goals plan_rev=%d group_rev=%d", p.revision, g.PlanRevision)
			return nil, ErrScopeDenied
		}
		switch g.Status {
		case "completed":
			if !g.HasLiveDrainingRun(time.Now()) {
				return g, nil
			}
		case "active":
		case "cancelling", "cancelled":
			logger.Warnf(ctx, "[IM] team plan cancelled stage=read_goals status=%s stop_reason=%s members=%d",
				g.Status, g.StopReason, len(g.Members))
			switch g.StopReason {
			case "access_changed", "user_stop", "admin_stop":
				return nil, ErrScopeDenied
			default:
				// An internal cancellation (e.g. "interrupted", "deadline",
				// "no_progress", "budget_exhausted") when live authorization
				// still holds (rechecked above) is NOT a permission revocation.
				// Never masquerade it as ErrScopeDenied ("相关资料或会话权限已变更").
				return nil, errTeamPlanNotReady
			}
		default:
			logger.Warnf(ctx, "[IM] team plan unexpected status stage=read_goals status=%s", g.Status)
			return nil, errTeamPlanNotReady
		}
		if attempt < maxSettleAttempts {
			select {
			case <-ctx.Done():
				return nil, ErrScopeDenied
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		logger.Warnf(ctx, "[IM] team plan not settled after wait stage=read_goals status=%s", g.Status)
		return nil, errTeamPlanNotReady
	}
}

func (p *teamPlan) hasGroupRow(ctx context.Context) (bool, error) {
	if p == nil || p.binding == nil || p.binding.service == nil || p.binding.service.db == nil {
		return false, ErrScopeDenied
	}
	var count int64
	if err := p.binding.service.db.WithContext(ctx).Table("agent_collaborations").
		Where("id = ? AND tenant_id = ? AND session_id = ?", p.message, p.binding.tenantID, p.binding.sessionID).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// allowStaging permits mid-turn artifact staging (stageWorkspace and
// DeliverKnowledgeOriginal) under multi-agent collaboration (auto mode) when
// either no collaboration group has been created yet (g == nil) or the group
// is still active/running/completed with !stopping && !failed && plan.revision == 0
// && FilesAllowed(). Final completion verification still runs in finishIMProjectTurn.
func (p *teamPlan) allowStaging(ctx context.Context) (bool, error) {
	if p == nil || p.turn == nil || p.binding == nil || ctx == nil || ctx.Err() != nil {
		return false, ErrScopeDenied
	}
	p.turn.mu.Lock()
	stopping := p.turn.stopping
	failed := p.turn.failed
	planRev := p.turn.status.PlanRevision
	auth := p.turn.authorize
	p.turn.mu.Unlock()
	if stopping || failed || p.revision != 0 || planRev != 0 {
		return false, nil
	}
	if auth != nil && auth(ctx) != nil {
		return false, ErrScopeDenied
	}
	b := p.binding
	g, err := appservice.ReadChannelGoals(ctx, b.service.db, b.sessionID, p.message)
	if err != nil {
		exists, dbErr := p.hasGroupRow(ctx)
		if dbErr == nil && !exists {
			return true, nil
		}
		return false, ErrScopeDenied
	}
	if g == nil {
		return true, nil
	}
	if g.Scope.ID != p.message || g.PlanRevision != p.revision || g.HasLiveDrainingRun(time.Now()) {
		return false, ErrScopeDenied
	}
	switch g.Status {
	case "", "active", "running", "completed":
	default:
		return false, nil
	}
	return g.FilesAllowed(), nil
}

func (p *teamPlan) markPartial() {
	if p == nil {
		return
	}
	p.turn.mu.Lock()
	p.turn.partial = true
	p.turn.mu.Unlock()
}

func (p *teamPlan) claim(ctx context.Context, receipt collaboration.GoalReceipt) (func(string) error, error) {
	if p == nil {
		return func(string) error { return nil }, nil
	}
	now, err := currentTeamPlan(ctx)
	if err != nil || now == nil || *now != *p {
		return nil, ErrScopeDenied
	}
	b := p.binding
	finish, err := appservice.ClaimChannelDelivery(ctx, b.service.db, b.sessionID, p.message, p.revision, receipt)
	if err != nil || finish == nil {
		return nil, ErrScopeDenied
	}
	// Do not hold the turn mutex over a store call or network I/O. If a
	// stop won during the claim, close the unsent position explicitly.
	if latest, e := currentTeamPlan(ctx); e != nil || latest == nil || *latest != *p || p.turn.authorize(ctx) != nil {
		_ = finish("failed")
		return nil, ErrScopeDenied
	}
	return finish, nil
}

// A bundle is one network operation but has one acknowledged position per
// original. Reserve every position before sending any byte. Never retry an
// ambiguous receipt as a fresh upload.
func (p *teamPlan) sendFiles(ctx context.Context, items []collaboration.GoalReceipt, send func() error) error {
	if p == nil {
		return send()
	}
	if len(items) == 0 {
		return ErrScopeDenied
	}
	var claims []func(string) error
	for _, item := range items {
		finish, err := p.claim(ctx, item)
		if err != nil {
			for _, closeClaim := range claims {
				_ = closeClaim("failed")
			}
			p.markPartial()
			return err
		}
		claims = append(claims, finish)
	}
	err := send()
	state := outputDeliveryState(err)
	for _, finish := range claims {
		if finish(state) != nil {
			err = errors.New("attachment receipt unconfirmed")
		}
	}
	if err != nil {
		p.markPartial()
	}
	return err
}

func originalReceipts(start int, files types.MessageArtifacts) []collaboration.GoalReceipt {
	items := make([]collaboration.GoalReceipt, len(files))
	for i, file := range files {
		items[i] = collaboration.GoalReceipt{Ordinal: start + i, Digest: file.ContentHash}
	}
	return items
}

// Merge durable member outcomes with the confirmed attachment receipts before
// committing the final text. The progress card and history share this status.
func (p *teamPlan) review(ctx context.Context, reply *ReplyMessage) error {
	g, err := p.read(ctx)
	if err != nil {
		return err
	}
	review := g.ReviewGoals(nil)
	checked := p.turn.checkedAnswerAt(ctx, p.binding, reply.Content, g)
	detailed := checked != reply.Content
	reply.Content = checked
	if !review.Complete || detailed {
		p.markPartial()
	}
	p.turn.mu.Lock()
	partial := p.turn.partial
	p.turn.mu.Unlock()
	if partial && !detailed {
		done := 0
		for _, item := range review.Items {
			if item.State == "succeeded" {
				done++
			}
		}
		reply.Content += fmt.Sprintf("\n\n部分完成。已完成 %d/%d 项分工，未完成的任务或附件请查看进度和回执。", done, len(review.Items))
	}
	if st := imTurnStateFromContext(ctx); st != nil {
		if card, ok := st.processingProgress.(interface{ ReportGoalReview(bool) }); ok {
			card.ReportGoalReview(partial)
		}
	}
	return nil
}

func bodyReceipt(text string) collaboration.GoalReceipt {
	return collaboration.GoalReceipt{Ordinal: -1, Digest: goalDigest([]byte(text))}
}

// Text produced inside the running tool loop is saved immediately. Its sink
// cannot claim platform delivery until the exact parent plan has completed.
type teamFileDeferred struct{}

func (teamFileDeferred) Error() string           { return "team attachment saved pending completion" }
func (teamFileDeferred) DeliveryOutcome() string { return "deferred" }

func (s *Service) flushGoalText(ctx context.Context, p *teamPlan, stage *textOutputStage, allowed bool) string {
	if p == nil || stage == nil {
		return ""
	}
	stage.mu.Lock()
	files, versions := slices.Clone(stage.files), slices.Clone(stage.pendingVersions)
	stage.pendingVersions = nil
	stage.mu.Unlock()
	if len(versions) == 0 {
		return ""
	}
	if len(files) != len(versions) {
		p.markPartial()
		return "\n\n未能核对文本附件版本，未发送。"
	}
	b := p.binding
	port := s.businessPort()
	call, authErr := port.WithCurrentFileDeliveryAuthority(ctx, true)
	sender, ok := b.adapter.(generatedFileSender)
	report := outputReceipts(ctx, len(files))
	var notes []string
	for i, file := range files {
		state := "saved"
		if allowed && versions[i] == p.revision {
			state = "failed"
			if authErr == nil && ok && port.ValidateFileDeliveryAuthority(call) == nil {
				if data, err := s.readIMArtifact(call, file); err == nil {
					sentErr := p.sendFiles(call, originalReceipts(i, files[i:i+1]), func() error {
						return sender.SendGeneratedFile(call, &b.msg, file.FileName, data, mime.TypeByExtension(path.Ext(file.FileName)))
					})
					state = outputDeliveryState(sentErr)
					if state == "sent" {
						recordTeamFile(ctx)
					}
				}
			}
		}
		if state != "sent" && state != "saved" {
			p.markPartial()
		}
		if state != "saved" {
			report(i, state)
		}
		if b.noteTeamReceipt(ctx, p.message, files, i, state) != nil {
			p.markPartial()
			notes = append(notes, "文本附件回执待核实，已停止后续发送。")
			break
		}
		notes = append(notes, fmt.Sprintf("%d. %s（%s）", i+1, safeIMOutputName(file.FileName), teamReceiptLabel(state)))
	}
	return "\n\n" + strings.Join(notes, "\n")
}

// Resolve only a failed position recorded in the original, closed turn.
// A later question supplies its own freshly verified actor and room. Neither
// an origin hash nor an attachment name is a capability.
func (b *octoExecutionBinding) recoverGoalReceipt(ctx context.Context, p *outputPointer, index int) (context.Context, collaboration.GoalReceipt, error) {
	var match collaboration.GoalReceipt
	if !p.GoalDelivery {
		return ctx, match, nil
	}
	if !b.ownerMatches(p.Owner) || p.Staged || index < 0 || index >= len(p.Hashes) || len(p.States) != len(p.Hashes) {
		return ctx, match, ErrScopeDenied
	}
	turn := &octoTeamTurn{authorize: func(check context.Context) error {
		_, err := b.recheck(check)
		return err
	}}
	ctx = turn.attach(ctx, b)
	g, err := appservice.ReadChannelGoals(ctx, b.service.db, b.sessionID, p.Message)
	if err != nil || g.Status != "completed" || g.PlanRevision != p.GoalVersion {
		return ctx, match, ErrScopeDenied
	}
	if p.States[index] == "saved" {
		// New explicit retrieval of a saved file does not rewrite the
		// original instruction to hold it.
		return ctx, match, nil
	}
	found := false
	for _, r := range g.DeliveryReceipts() {
		if r.Ordinal < 0 || r.Digest != p.Hashes[index] {
			continue
		}
		if r.RunID != "" {
			if len(p.Origins) != len(p.Hashes) || p.Origins[index] != goalDigest([]byte(fmt.Sprintf("%s/%s/%d/%s", p.Message, r.RunID, r.Ordinal, r.Digest))) {
				continue
			}
		} else if len(p.Origins) != 0 || r.Ordinal != index {
			continue
		}
		if found {
			return ctx, match, ErrScopeDenied
		}
		match, found = r, true
	}
	if !found {
		return ctx, match, ErrScopeDenied
	}
	return ctx, match, nil
}

func (b *octoExecutionBinding) reconcileGoalReceipt(ctx context.Context, p *outputPointer, r collaboration.GoalReceipt) {
	if r.State != "failed" {
		return
	}
	r.State = "sent"
	if appservice.ReconcileChannelDelivery(ctx, b.service.db, b.sessionID, p.Message, r) != nil {
		return
	}
	g, err := appservice.ReadChannelGoals(ctx, b.service.db, b.sessionID, p.Message)
	if err != nil || g.PlanRevision != p.GoalVersion {
		return
	}
	complete := g.ReviewGoals(nil).Complete
	var mapping ChannelSession
	if b.outputMapping(b.service.db.WithContext(ctx)).First(&mapping).Error != nil {
		return
	}
	taskID := b.teamIDForInput(p.Input)
	if receipt, ok := b.recentTeam(&mapping, taskID); ok && receipt.InputID == p.Input && receipt.Result == ProcessingCompleted && !receipt.Pending && receipt.Partial && complete {
		channel, err := b.recheck(ctx)
		if err != nil {
			return
		}
		receipt.Partial = false
		b.rememberTeam(ctx, receipt, OctoTeamPolicyFor(channel))
	}
	if updater, ok := b.adapter.(interface {
		ReconcileTeamFiles(context.Context, *IncomingMessage, string, string, int, bool)
	}); ok {
		sent := 0
		for _, state := range p.deliveryStates() {
			if state == "sent" {
				sent++
			}
		}
		updater.ReconcileTeamFiles(ctx, &b.msg, p.Input, taskID, sent, complete)
	}
}
