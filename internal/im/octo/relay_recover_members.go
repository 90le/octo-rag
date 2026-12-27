package octo

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

var errMemberReconcile = errors.New("协作回执不完整或已失效，请核对原任务，未重新发问或补发")

func stepKey(plan relayClaim, index int) string {
	return relayKey("step", plan.RequestKey, plan.Child, strconv.Itoa(index))
}

// Bind the question, deadline and transport identity by digest. Never store
// a message body or address in a recovery record.
func (f *relayChannel) leadStep(plan relayClaim, end, original string, index int, a im.ProductAssignment) relayClaim {
	t := toOIRelayTarget(a.Target)
	var flags uint32
	if a.ContinueTopic {
		flags |= 1
	}
	if a.Intent == oi.RelayRequest {
		flags |= 4
	}
	if a.Intent == oi.RelayConsult {
		flags |= 2
	}
	return relayClaim{
		TenantID: t.TenantID, Kind: "lead_step", RequestKey: stepKey(plan, index), TargetID: t.ID, Revision: t.Revision, Seq: flags,
		Child:   relayKey(original, a.Question, a.Intent, a.Authorization, strconv.FormatBool(a.ContinueTopic)),
		Receipt: relayKey(end, t.ConnectionRevision, t.GroupID, t.BotUID, t.AccountID, f.in.AgentID, f.origin.UserID, f.origin.ScopeID, f.origin.SessionID),
	}
}

type observedMember struct {
	oi.RelayTurn
	SubareaID      string
	Generation     int64
	TargetID       string
	TargetRevision int64
}

func (f *relayChannel) readMemberTurns(ctx context.Context) (map[string]observedMember, error) {
	var rows []observedMember
	o := f.origin
	err := f.source.db.WithContext(ctx).Table("octo_relay_turns AS r").Select("r.*,h.subarea_id,h.generation,h.target_id,h.target_revision").
		Joins("JOIN octo_relay_threads AS h ON h.tenant_id=r.tenant_id AND h.id=r.thread_id").
		Where("r.tenant_id=? AND r.original_id=? AND h.channel_id=? AND h.scope_id=? AND h.session_id=? AND h.user_id=?", f.in.TenantID, f.original, o.ChannelID, o.ScopeID, o.SessionID, o.UserID).
		Limit(types.MaxExternalMaxTurnCalls + 1).Find(&rows).Error
	if err != nil || len(rows) < 1 || len(rows) > types.MaxExternalMaxTurnCalls {
		return nil, errMemberReconcile
	}
	turns := map[string]observedMember{}
	for _, r := range rows {
		if _, dup := turns[r.TargetID]; dup || r.AnswerRef == "" || r.ReceiptID != "" || r.CursorSeq == 0 || r.QuestionID == "" ||
			(r.WaitSeconds > 0 && r.ConfirmedAt <= 0 && r.State == "ready") ||
			(r.State != "ready" && r.Expired(time.Now())) || (r.State != "ready" && r.State != "cancelled") {
			return nil, errMemberReconcile
		}
		turns[r.TargetID] = r
	}
	return turns, nil
}

func (f *relayChannel) readMemberStep(ctx context.Context, plan, snapshot relayClaim, original string, turns map[string]observedMember, tasks []im.ProductAssignment, cursors map[string]uint32) (im.ProductAssignment, oi.RelaySummarySource, error) {
	var task im.ProductAssignment
	var source oi.RelaySummarySource
	var step relayClaim
	db := f.source.db.WithContext(ctx)
	if db.Where("tenant_id=? AND kind='lead_step' AND request_key=?", plan.TenantID, stepKey(plan, len(tasks))).Take(&step).Error != nil {
		return task, source, errMemberReconcile
	}
	t, ok := f.candidates[step.TargetID]
	row := turns[step.TargetID]
	if !ok || t.Revision != step.Revision || row.TargetRevision != t.Revision || row.SubareaID == "" || len(tasks) == 0 && (plan.TargetID != t.ID || plan.Revision != t.Revision || row.State != "ready") {
		return task, source, errMemberReconcile
	}
	n, e := f.native(ctx, t)
	if e != nil {
		return task, source, e
	}
	child := row.SubareaID
	// A follow-up is indexed by the complete ordered member digest. Its native
	// question key and response are also pinned per step.
	task.Target = toIMRelayTarget(t)
	task.ContinueTopic = step.Seq&1 != 0
	if step.Seq&4 != 0 {
		task.Intent = oi.RelayRequest
		task.Authorization = original
	}
	if step.Seq&2 != 0 {
		task.Intent = oi.RelayConsult
	}
	id, cursor := row.QuestionID, row.CursorSeq
	previous := cursors[t.ID]
	var proof relayClaim
	if previous != 0 {
		if !task.ContinueTopic || db.Where("tenant_id=? AND kind='lead_return' AND request_key=?", t.TenantID, step.RequestKey).Take(&proof).Error != nil || proof.TargetID != t.ID || proof.Revision != t.Revision || proof.Seq <= previous {
			return task, source, errMemberReconcile
		}
		id, cursor = proof.Receipt, proof.Seq
	}
	seq, e := n.startSeq(ctx, t, child, id)
	if e != nil || seq == 0 || seq >= cursor || previous != 0 && seq != previous+1 {
		return task, source, errMemberReconcile
	}
	page, e := n.Adapter.ReadRelayPage(ctx, t.GroupID, child, seq-1)
	if e != nil || len(page) == 0 {
		return task, source, errMemberReconcile
	}
	q := page[0]
	if q.ID != id || q.Seq != seq || q.Type != 1 || q.SenderID != n.Adapter.uid || q.QuoteID != "" || q.ambiguousRecipient || !q.explicitMention || q.MentionUID != t.BotUID {
		return task, source, errMemberReconcile
	}
	task.Question, ok = strings.CutPrefix(q.Text, "@"+t.BotUID+" ")
	if !ok || step != f.leadStep(plan, snapshot.Receipt, original, len(tasks), task) {
		return task, source, errMemberReconcile
	}
	if approved, ok := oi.AuthorizeLeadRelay(original, task.Question, task.Intent, task.Authorization); !ok || approved != task.Question {
		return task, source, errMemberReconcile
	}
	if previous != 0 {
		var pinned relayClaim
		proof.Kind = "lead_follow"
		proof.RequestKey = f.memberDigest(plan, append(tasks[:len(tasks):len(tasks)], task))
		if db.Where("tenant_id=? AND kind=? AND request_key=?", proof.TenantID, proof.Kind, proof.RequestKey).Take(&pinned).Error != nil || proof != pinned {
			return task, source, errMemberReconcile
		}
	}
	n.previousChild, n.previousEnd = child, seq-1
	replay, e := n.ReplayReplies(ctx, t, child, id, cursor)
	if e != nil || previous == 0 && !oi.MatchesRelayMemberEvidence(t, row.RelayTurn, child, replay) || previous != 0 && proof.Child != followDigest(replay) {
		return task, source, errMemberReconcile
	}
	result, e := oi.VerifyRelaySupplement(t, child, id, replay, replay)
	if e != nil || result.Status != "ready" || result.CursorSeq != cursor || len(result.Files) > 0 || result.Text == "" {
		return task, source, errMemberReconcile
	}
	name, e := f.store.RelaySourceName(ctx, t)
	if e != nil {
		return task, source, e
	}
	if !im.OctoTeamPolicyFor(f.channel).ShowNames {
		name = "外部智能体"
	}
	cursors[t.ID] = cursor
	return task, oi.RelaySummarySource{External: true, Intent: task.Intent, DisplayName: name, Question: task.Question, Text: result.Text}, nil
}

// Recovery may only replay a settled selection. An interrupted "answer"
// must not be recomputed from every ready row because some arrived late.
// A still-open selection belongs to the live owner and needs reconciliation.
func (f *relayChannel) recoveredSelection(ctx context.Context, plan relayClaim, snapshot relayClaim) (string, error) {
	var row Inbox
	var in im.IncomingMessage
	if f.source.inboxQuery(ctx, f.original).Select("input", "state").Take(&row).Error != nil || row.State != "processing" || json.Unmarshal([]byte(row.Input), &in) != nil || in.MessageID != f.original || !f.source.sameTeamConversation(&in, f.msg) {
		return "", errMemberReconcile
	}
	raw := in.Extra[relayWindowKey]
	batch := strings.Count(plan.Child, ":") == 1
	if raw == "" {
		// Legacy records and non-durable single-member adapters did not
		// install a batch window. A new batch must have its snapshot.
		if batch && strings.Contains(snapshot.Receipt, ":") {
			return "", errMemberReconcile
		}
		return "", nil
	}
	w, ok := readRelayWindow(raw)
	owner := f.in.WaitOwner
	if owner == "" {
		owner = "unbound:" + relayKey(f.origin.SessionID, f.original)
	}
	if !ok || w.Owner != owner || w.Plan != plan.Child || (!w.PerRequest && !time.Now().Before(w.HardBy)) ||
		!w.Closed || w.Choice == "stop" || w.Choice == "answer" {
		return "", errMemberReconcile
	}
	if batch {
		// Sequence zero in the mask denotes optional local material. Without
		// all initially selected external results we cannot replay a full batch.
		maxBatch, _ := f.in.ExternalPolicyLimits()
		if w.BatchSize < 1 || w.BatchSize > maxBatch || w.Ready>>1 != (uint32(1)<<w.BatchSize)-1 {
			return "", errMemberReconcile
		}
	}
	return raw, nil
}

func (f *relayChannel) recoverMembers(ctx context.Context, plan, snapshot relayClaim, original string) error {
	var (
		hard          time.Time
		total, member int
		err           error
	)
	if strings.HasPrefix(snapshot.Receipt, "v2/") {
		f.wait, hard, total, member, err = pinnedRequestBudget(snapshot.Receipt)
	} else {
		var end int64
		f.wait = 0
		end, total, member, err = pinnedExternalBudget(snapshot.Receipt)
		if err == nil {
			hard = time.Unix(0, end)
		}
	}
	f.hard = hard
	if err != nil || int(snapshot.Seq) > total {
		return errMemberReconcile
	}
	// Explicit terminal window controls survive restart even after every
	// observer/request deadline has passed. Stop wins before any synthesis.
	control, state, present, controlErr := f.persistedRelayControl(ctx)
	if controlErr != nil {
		return errMemberReconcile
	}
	if present {
		if control.Choice == "stop" {
			done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			f.source.finishNoReply(done, f.msg)
			return nil
		}
		if control.Choice == "answer" && state == "processing" {
			return f.deliverRecoveredAnswerGap(ctx, plan, snapshot, original, control)
		}
	}
	if f.in.Model == nil || (!hard.IsZero() && !time.Now().Before(hard)) || f.recheck(ctx) != nil {
		return errMemberReconcile
	}
	var stop context.CancelFunc
	if hard.IsZero() {
		ctx, stop = context.WithCancel(ctx)
	} else {
		ctx, stop = context.WithDeadline(ctx, hard)
	}
	defer stop()
	o := f.origin
	key := relayKey("answer", strconv.FormatUint(plan.TenantID, 10), o.ChannelID, o.ScopeID, o.UserID, f.original)
	db := f.source.db.WithContext(ctx)
	var claims int64
	if db.Model(&relayClaim{}).Where("tenant_id=? AND kind='answer' AND request_key=?", plan.TenantID, relayKey(key)).Count(&claims).Error != nil || claims != 0 {
		return errMemberReconcile
	}
	selection, err := f.recoveredSelection(ctx, plan, snapshot)
	if err != nil {
		return err
	}
	turns, err := f.readMemberTurns(ctx)
	if err != nil {
		return err
	}
	cursors := map[string]uint32{}
	counts := map[string]int{}
	var tasks []im.ProductAssignment
	var sources []oi.RelaySummarySource
	var receipts []string
	consultation := map[string]int{}
	for i := uint32(0); i < snapshot.Seq; i++ {
		task, source, e := f.readMemberStep(ctx, plan, snapshot, original, turns, tasks, cursors)
		if e != nil {
			return errMemberReconcile
		}
		counts[task.Target.ID]++
		if counts[task.Target.ID] > member {
			return errMemberReconcile
		}
		tasks = append(tasks, task)
		if counts[task.Target.ID] == 1 {
			f.selected = append(f.selected, toOIRelayTarget(task.Target))
		}
		if task.Intent == oi.RelayRequest {
			receipts = append(receipts, source.DisplayName+"："+oi.RelayReceiptText(source))
			continue
		}
		if j, ok := consultation[task.Target.ID]; ok {
			sources[j].Question += "\n" + source.Question
			sources[j].Text += "\n" + source.Text
		} else {
			consultation[task.Target.ID] = len(sources)
			sources = append(sources, source)
		}
	}
	if snapshot.Child != f.snapshotDigest(plan, tasks) || len(cursors) != len(turns) || ctx.Err() != nil {
		return errMemberReconcile
	}
	var answer string
	if len(sources) > 0 {
		model, e := f.in.Model(ctx)
		if e != nil || model == nil {
			return errMemberReconcile
		}
		var partial bool
		answer, partial, e = oi.SynthesizeRelayAnswer(ctx, model, original, sources)
		if e != nil || partial || !oi.ValidRelayAnswerText(answer) {
			return errMemberReconcile
		}
	}
	if len(receipts) > 0 {
		answer = strings.TrimSpace(answer + "\n\n" + strings.Join(receipts, "\n\n"))
		if !oi.ValidRelayAnswerText(answer) {
			return errMemberReconcile
		}
	}
	// Recheck the same immutable evidence after the model call.
	again, e := f.readMemberTurns(ctx)
	if e != nil || len(again) != len(turns) {
		return errMemberReconcile
	}
	for id, row := range again {
		if turns[id] != row {
			return errMemberReconcile
		}
	}
	checked := map[string]uint32{}
	for i := range tasks {
		if _, _, e = f.readMemberStep(ctx, plan, snapshot, original, again, tasks[:i], checked); e != nil {
			return errMemberReconcile
		}
	}
	live, readErr := f.source.relayPlan(ctx, f.original)
	if readErr != nil || live != plan || f.recheck(ctx) != nil || ctx.Err() != nil {
		return errMemberReconcile
	}
	if current, e := f.recoveredSelection(ctx, plan, snapshot); e != nil || current != selection {
		return errMemberReconcile
	}
	lock := db.Model(&relayClaim{}).Where("tenant_id=? AND kind='lead_members' AND request_key=? AND seq=? AND child=? AND receipt=?", plan.TenantID, plan.RequestKey, snapshot.Seq, snapshot.Child, snapshot.Receipt).Update("child", "sealed:"+snapshot.Child)
	if lock.Error != nil || lock.RowsAffected != 1 {
		return errMemberReconcile
	}
	store := f.store.Relay(f)
	for _, row := range again {
		if row.State == "ready" {
			parent := o
			parent.Generation = row.Generation
			if store.Advance(ctx, plan.TenantID, parent, row.ID, "delivering", "", 0) != nil {
				return errMemberReconcile
			}
		}
	}
	ack, e := f.ReplyRelayOrigin(ctx, plan.TenantID, o, f.original, key, answer)
	if e != nil || ack == "" {
		return errMemberReconcile
	}
	for _, row := range again {
		if row.State == "ready" {
			parent := o
			parent.Generation = row.Generation
			if store.Advance(ctx, plan.TenantID, parent, row.ID, "delivered", ack, 0) != nil {
				return errMemberReconcile
			}
		}
	}
	return nil
}

// deliverRecoveredAnswerGap handles an explicit "先答" that was persisted
// before a restart. It never starts another product question or a second
// runtime. Verified replies committed before the choice are retained; missing
// branches are reported in one bounded answer under the normal single-delivery
// key.
func (f *relayChannel) deliverRecoveredAnswerGap(ctx context.Context, plan, snapshot relayClaim, original string, control relayWindow) error {
	if control.BatchSize < 0 || control.BatchSize > types.MaxExternalMaxBatch || control.BatchSize > int(snapshot.Seq) {
		return errMemberReconcile
	}
	var frozenAllowed uint32
	if control.BatchSize > 0 {
		frozenAllowed = ((uint32(1) << control.BatchSize) - 1) << 1
	}
	if control.Ready&^(uint32(1)|frozenAllowed) != 0 {
		return errMemberReconcile
	}
	o := f.origin
	db := f.source.db.WithContext(ctx)
	var rows []observedMember
	err := db.Table("octo_relay_turns AS r").Select("r.*,h.subarea_id,h.generation,h.target_id,h.target_revision").
		Joins("JOIN octo_relay_threads AS h ON h.tenant_id=r.tenant_id AND h.id=r.thread_id").
		Where("r.tenant_id=? AND r.original_id=? AND h.channel_id=? AND h.scope_id=? AND h.session_id=? AND h.user_id=?",
			plan.TenantID, f.original, o.ChannelID, o.ScopeID, o.SessionID, o.UserID).
		Limit(types.MaxExternalMaxTurnCalls + 1).Find(&rows).Error
	if err != nil || len(rows) > types.MaxExternalMaxTurnCalls {
		return errMemberReconcile
	}
	ready := map[string]observedMember{}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.TargetID == "" || seen[row.TargetID] {
			return errMemberReconcile
		}
		seen[row.TargetID] = true
		if row.State == "ready" {
			if row.AnswerRef == "" || row.ReceiptID != "" || row.CursorSeq == 0 || row.QuestionID == "" ||
				(row.WaitSeconds > 0 && row.ConfirmedAt <= 0) {
				return errMemberReconcile
			}
			ready[row.TargetID] = row
		}
	}
	cursors := map[string]uint32{}
	var tasks []im.ProductAssignment
	var sources []oi.RelaySummarySource
	var missing []string
	var selected []oi.RelayTarget
	var usedReady []observedMember
	used := map[string]bool{}
	frozenTargets := map[string]bool{}
	missingAny := false
	addMissing := func(name string) {
		missingAny = true
		if !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	for i := uint32(0); i < snapshot.Seq; i++ {
		var step relayClaim
		if err := db.Where("tenant_id=? AND kind='lead_step' AND request_key=?", plan.TenantID, stepKey(plan, int(i))).Take(&step).Error; err != nil {
			return errMemberReconcile
		}
		t, ok := f.candidates[step.TargetID]
		name := "产品助手"
		if ok {
			if resolved, e := f.store.RelaySourceName(ctx, t); e == nil && resolved != "" {
				name = resolved
			}
			if !im.OctoTeamPolicyFor(f.channel).ShowNames {
				name = "外部智能体"
			}
		}
		row, found := observedMember{}, false
		if ok && t.Revision == step.Revision {
			if !slices.ContainsFunc(selected, func(existing oi.RelayTarget) bool { return existing.ID == t.ID }) {
				selected = append(selected, t)
			}
			row, found = ready[t.ID]
		}
		frozen := int(i) < control.BatchSize && control.Ready&(uint32(1)<<(i+1)) != 0
		if int(i) < control.BatchSize {
			if frozenTargets[step.TargetID] {
				return errMemberReconcile
			}
			frozenTargets[step.TargetID] = true
		}
		// A follow-up is pinned by the digest of every preceding assignment.
		// Without all of them, its native reply cannot be proved to belong to
		// this exact step. Independent later steps remain recoverable.
		usable := frozen && found && ok && t.Revision == step.Revision && (step.Seq&1 == 0 || !missingAny && cursors[t.ID] > 0)
		if !usable {
			addMissing(name)
			// Preserve the pinned index so later independent steps still
			// validate against their own lead_step claim.
			tasks = append(tasks, im.ProductAssignment{})
			continue
		}
		one := map[string]observedMember{t.ID: row}
		task, source, e := f.readMemberStep(ctx, plan, snapshot, original, one, tasks, cursors)
		if e != nil {
			return errMemberReconcile
		}
		tasks = append(tasks, task)
		sources = append(sources, source)
		if !used[row.ID] {
			used[row.ID] = true
			usedReady = append(usedReady, row)
		}
	}
	var lines []string
	for _, source := range sources {
		text := strings.TrimSpace(source.Text)
		if text == "" {
			addMissing(source.DisplayName)
			continue
		}
		line := "【产品助手 · " + source.DisplayName + "】\n\n" + text
		lines = append(lines, line)
	}
	var answer string
	if len(sources) > 0 {
		var synthErr error
		var model chat.Chat
		if f.in.Model != nil {
			model, _ = f.in.Model(ctx)
		}
		allSources := append([]oi.RelaySummarySource{}, sources...)
		allSources = append(allSources, func() []oi.RelaySummarySource {
			var gaps []oi.RelaySummarySource
			for _, name := range missing {
				gaps = append(gaps, oi.RelaySummarySource{DisplayName: name})
			}
			return gaps
		}()...)
		answer, _, synthErr = oi.SynthesizeRelayAnswer(ctx, model, original, allSources)
		if synthErr != nil || strings.TrimSpace(answer) == "" {
			answer = ""
		}
		if (model == nil || synthErr != nil || strings.TrimSpace(answer) == "") && len(lines) > 0 {
			prefix := strings.Join(lines, "\n\n")
			if utf8.RuneCountInString(prefix) > 1600 {
				prefix = string([]rune(prefix)[:1590]) + "…（已截断）"
			}
			answer = strings.TrimSpace(prefix + "\n\n" + answer)
		}
	} else {
		answer = "未能在收答时限内取得可核实的产品答复，无法确认本题结论。"
		if len(missing) > 0 {
			answer += "\n\n未取得可核实答复：" + strings.Join(missing, "、") + "。"
		}
	}
	if len(missing) > 0 && !strings.Contains(answer, "未取得可核实答复") {
		answer += "\n\n未取得可核实答复：" + strings.Join(missing, "、") + "。"
	}
	answer = strings.TrimSpace(answer)
	if utf8.RuneCountInString(answer) > 2000 {
		answer = string([]rune(answer)[:1990]) + "…（已截断）"
	}
	if !oi.ValidRelayAnswerText(answer) || f.CheckRelaySummary(ctx, plan.TenantID, o, f.original, answer) != nil {
		return errMemberReconcile
	}
	f.selected = selected
	key := relayKey("answer", strconv.FormatUint(plan.TenantID, 10), o.ChannelID, o.ScopeID, o.UserID, f.original)
	store := f.store.Relay(f)
	for _, row := range usedReady {
		parent := o
		parent.Generation = row.Generation
		if store.Advance(ctx, plan.TenantID, parent, row.ID, "delivering", "", 0) != nil {
			return errMemberReconcile
		}
	}
	ack, err := f.ReplyRelayOrigin(ctx, plan.TenantID, o, f.original, key, answer)
	if err != nil || ack == "" {
		return errMemberReconcile
	}
	for _, row := range usedReady {
		parent := o
		parent.Generation = row.Generation
		if store.Advance(ctx, plan.TenantID, parent, row.ID, "delivered", ack, 0) != nil {
			return errMemberReconcile
		}
	}
	return nil
}
