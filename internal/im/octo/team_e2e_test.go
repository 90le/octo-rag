package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	app "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/stream"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/migrations"
	"github.com/golang-migrate/migrate/v4"
	sqlitemigrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Feed decoded native packets through the same handler StartChannel installs.
// Only the platform HTTP transport, model and directory/catalog data are local
// doubles. No test publishes a status, spawns a worker or sends a reply itself.
func TestOctoTeamE2E(t *testing.T) {
	const explicit = "用三个智能体分别调查市场、定价和渠道"
	for _, tc := range []teamScenario{
		{
			name: "auto_group", mode: "auto", cards: true, repeatDrafts: true,
			question: "客户反馈、产品数据、竞品研究、产品策略四路并行，汇总产品优化报告",
			members:  []string{"feedback", "product_data", "competitors", "strategy"},
			roster: &types.CollaborationConfig{
				Mode: types.CollaborationModeRequired,
				Members: []types.CollaborationMember{
					{Name: "feedback"},
					{Name: "product_data"},
					{Name: "competitors"},
					{Name: "strategy"},
				},
			},
		},
		{
			name: "explicit_subarea_without_card_support", mode: "auto", question: explicit, thread: true,
			members: []string{"analyst_1", "analyst_2", "analyst_3"},
			roster: &types.CollaborationConfig{
				Mode: types.CollaborationModeRequired,
				Members: []types.CollaborationMember{
					{Name: "analyst_1"},
					{Name: "analyst_2"},
					{Name: "analyst_3"},
				},
			},
		},
		{
			name: "required_group", mode: "required", question: "请介绍这份材料。",
			members: []string{"analyst_1", "analyst_2"},
		},
		{
			name: "stop_running_and_queued", mode: "required", question: explicit, cards: true, stop: true,
			members: []string{"analyst_1", "analyst_2", "analyst_3"},
			roster: &types.CollaborationConfig{
				Mode: types.CollaborationModeRequired,
				Members: []types.CollaborationMember{
					{Name: "analyst_1"},
					{Name: "analyst_2"},
					{Name: "analyst_3"},
				},
			},
		},
		{name: "simple_auto", mode: "auto", question: "你好"},
		{name: "single_document_auto", mode: "auto", question: "总结这篇文档的产品数据与客户反馈"},
		{name: "required_user_opt_out", mode: "required", question: "/local 请比较三份报告"},
		{name: "admin_disabled", mode: "off", question: explicit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot := newTeamBot(t, tc)
			// Never retain unaddressed text, or an @ from a non-member.
			bot.input("91", "user", tc.question, false)
			bot.input("92", "outsider", tc.question, true)
			var inputs int64
			require.NoError(t, bot.adapter.db.Model(&Inbox{}).Count(&inputs).Error)
			require.Zero(t, inputs)
			ask := func() { bot.input("101", "user", tc.question, true) }
			ask()
			require.NotEmpty(t, bot.inputState("101"), "authorized native @ must be admitted")
			ask() // replay while running
			if len(tc.members) > 0 {
				bot.await("two concurrent model calls", func() bool { return bot.model.running() == 2 })
				// Both workers are blocked at the model boundary. Check that the
				// remaining work is still queued in the durable scheduler.
				group := bot.group()
				require.NotNil(t, group.Config)
				require.Equal(t, 2, group.Config.MaxConcurrency)
				require.Equal(t, 60, group.Config.TimeoutSeconds)
				var states []string
				for _, member := range group.Members {
					require.Len(t, member.Runs, 1)
					states = append(states, member.Runs[0].State)
				}
				queued := slices.Repeat([]string{"queued"}, len(tc.members)-2)
				require.ElementsMatch(t, append([]string{"running", "running"}, queued...), states)
				bot.await("card capability check", bot.platform.profileSeen)
				if tc.cards {
					bot.await("native team card", func() bool { return bot.platform.taskID() != "" })
				}
			}

			if tc.stop {
				bot.stop()
				return
			}
			close(bot.model.releaseChildren)
			if tc.cards {
				bot.await("all children delivered to the parent before its last model call", bot.model.synthesizing)
				bot.await("parent awaiting first answer token", func() bool { return bot.platform.hasStage("reasoning", "子任务已结束") })
			}
			close(bot.model.releaseParent)
			bot.await("delivered reply", func() bool { return bot.inputState("101") == "delivered" })
			if tc.cards {
				bot.await("closed original card", bot.closed)
			}
			ask() // replay after delivery and repeat recovery
			bot.adapter.recoverInbox(bot.ctx, bot.handle)
			bot.adapter.recoverProgressCards(bot.ctx)
			bot.verify(tc.members, tc.cards)
			if tc.thread {
				bot.followUp()
			}
		})
	}
}

// TestOctoTeamE2EReviseAffectedStep drives the real native decoder, inbox,
// collaboration controls and persisted plan. The owner asks to redo the second
// displayed task; only that member run and its dependents are invalidated.
func TestOctoTeamE2EReviseAffectedStep(t *testing.T) {
	b := newTeamBot(t, teamScenario{
		mode: "required", cards: true, members: []string{"analyst_1", "analyst_2", "analyst_3"},
		roster: &types.CollaborationConfig{
			Mode: types.CollaborationModeRequired,
			Members: []types.CollaborationMember{
				{Name: "analyst_1"},
				{Name: "analyst_2"},
				{Name: "analyst_3"},
			},
		},
	})
	b.input("101", "user", "用三个智能体分别调查市场、定价和渠道", true)
	b.await("running children and card", func() bool { return b.model.running() == 2 && b.adapter.ActiveProgressInput("555") == "octo:bot:101" })
	original := b.group()
	reply := func(id, sender, text string) string {
		payload, err := json.Marshal(map[string]any{
			"type": 1, "content": "@bot " + text,
			"mention": wire.Mention{UIDs: []string{"bot"}, Entities: []wire.Entity{{UID: "bot", Length: 4}}},
			"reply":   map[string]any{"message_id": "101", "from_uid": "user", "payload": map[string]any{"type": 1, "content": original.RootQuery}},
		})
		require.NoError(t, err)
		msg, err := b.adapter.Normalize(&wire.Message{ID: id, Sender: sender, Channel: b.channel, ChannelType: b.kind, Payload: payload})
		require.NoError(t, err)
		require.NotNil(t, msg)
		require.NoError(t, b.adapter.accept(b.ctx, msg, b.handle))
		b.await("reply "+id, func() bool { return b.inputState(id) == "delivered" })
		var row Inbox
		require.NoError(t, b.adapter.inboxQuery(b.ctx, "octo:bot:"+id).First(&row).Error)
		return row.Reply
	}
	denied := reply("102", "peer", "重做第2项")
	require.Contains(t, denied, "没有可操作的协作任务")
	require.EqualValues(t, 0, b.group().PlanRevision)

	accepted := reply("103", "user", "重做第2项")
	require.Contains(t, accepted, "重做第 2 项")
	g := b.group()
	require.EqualValues(t, 1, g.PlanRevision)
	require.True(t, g.AcceptsRun(original.Members[0].ID, original.Members[0].Runs[0].ID))
	require.False(t, g.AcceptsRun(original.Members[1].ID, original.Members[1].Runs[0].ID))
	require.True(t, g.AcceptsRun(original.Members[2].ID, original.Members[2].Runs[0].ID))
	var revised *collaboration.Member
	for _, m := range g.Members {
		if m.ID == original.Members[1].ID {
			revised = m
		}
	}
	require.NotNil(t, revised)
	require.True(t, revised.Runs[0].CancelRequested, "the revised run is fenced in the persisted aggregate")

	b.input("104", "user", "停止任务 "+b.platform.taskID(), true)
	b.await("closed original card", b.closed)
	b.await("stopped workers", func() bool { return b.model.running() == 0 })
	stopped := b.group()
	require.Empty(t, stopped.DeliveryReceipts())
}

// Approval is a separate native business operation. The parent can request
// a preview after synthesis, but neither it nor a child can confirm a change
// on the user's behalf. Exercise the real binding store in a disposable DB.
func TestOctoTeamE2EApproval(t *testing.T) {
	for _, tc := range []string{"confirm", "expired", "asset_changed", "grant_revoked"} {
		t.Run(tc, func(t *testing.T) {
			b := newTeamBot(t, teamScenario{
				mode: "required", cards: true, approval: true, members: []string{"analyst_1", "analyst_2"},
			})
			op := b.preview()
			a := b.adapter
			// A second manager cannot confirm another member's preview.
			b.click(fixtureCardAction(1, "peer"))
			b.checkOperation(op.ID, 1, false)

			click := fixtureCardAction(2, "user")
			page := []json.RawMessage{click, click}
			events := int64(2)
			switch tc {
			case "confirm":
				// Two distinct clicks and a retry can land out of order on
				// one page. Only one receipt, as well as one mutation.
				page = append([]json.RawMessage{fixtureCardAction(3, "user")}, page...)
				events++
			case "expired":
				// The event arrived on time, but a worker recovering the
				// durable event must re-check the deadline before executing.
				event, err := parseCardAction(click)
				require.NoError(t, err)
				require.NoError(t, a.recordCardEvent(b.ctx, event))
				require.NoError(t, a.db.Model(&op).Update("expires_at", time.Now().Add(-2*time.Minute)).Error)
			case "asset_changed":
				require.NoError(t, a.db.Table("knowledge_bases").Where("id = ?", "kb").
					Update("updated_at", time.Now().Add(time.Minute)).Error)
			case "grant_revoked":
				require.NoError(t, a.db.Where("scope_id = ? AND knowledge_base_id = ?", "scope", "kb").
					Delete(&octointegration.KnowledgeManagementGrant{}).Error)
			}
			b.click(page...)
			b.click(page...)
			a.recoverInbox(b.ctx, b.handle)
			b.checkOperation(op.ID, events, tc == "confirm")
			b.verifyApproval(op.ID, tc)
		})
	}
}

func (b *teamBot) preview() octobusiness.Proposal {
	t := b.t
	t.Helper()
	b.input("101", "user", "分别调查影响和风险，汇总后预览解绑本群知识库 kb，先不要执行。", true)
	b.await("concurrent analysis", func() bool { return b.model.running() == 2 })
	b.await("group progress card", func() bool { return b.platform.taskID() != "" })
	close(b.model.releaseChildren)
	close(b.model.releaseParent)
	b.await("delivered preview", func() bool { return b.inputState("101") == "delivered" })
	b.await("closed collaboration card", b.closed)
	var proposals []octobusiness.Proposal
	require.NoError(t, b.adapter.db.Find(&proposals).Error)
	require.Len(t, proposals, 1)
	op := proposals[0]
	require.Equal(t, "octo:bot:101", op.SourceMessageID)
	require.Equal(t, "user", op.UserID)
	require.Equal(t, "scope", op.ScopeID)
	require.Equal(t, "unbind", op.Action)
	require.Equal(t, "pending", op.Status)
	var input octobusiness.ManagementInput
	require.NoError(t, json.Unmarshal(op.Payload, &input))
	require.Equal(t, "kb", input.KnowledgeBaseID)
	require.NotEmpty(t, input.ExpectedRevision)
	require.True(t, b.platform.hasStage("completed", "请查看确认卡或最新回复"))
	b.await("native confirmation card binding", func() bool {
		var card confirmationCard
		return b.adapter.db.Where("proposal_id = ? AND state = ?", op.ID, "sent").First(&card).Error == nil &&
			card.MessageID == "987654"
	})
	b.checkOperation(op.ID, 0, false)
	return op
}

func (b *teamBot) click(events ...json.RawMessage) {
	b.platform.mu.Lock()
	b.platform.events = events
	b.platform.mu.Unlock()
	b.adapter.pollConfirmationEvents(b.ctx, b.handle)
}

func (b *teamBot) checkOperation(id string, events int64, executed bool) {
	t, db := b.t, b.adapter.db
	t.Helper()
	var count int64
	require.NoError(t, db.Model(&storedCardEvent{}).Where("state = ?", "processed").Count(&count).Error)
	require.Equal(t, events, count)
	var row octobusiness.Proposal
	require.NoError(t, db.First(&row, "id = ?", id).Error)
	status, changes := "pending", int64(0)
	if executed {
		status, changes = "completed", 1
	}
	require.Equal(t, status, row.Status)
	require.NoError(t, db.Model(&octointegration.Binding{}).Where("scope_id = ? AND knowledge_base_id = ?", "scope", "kb").Count(&count).Error)
	require.Equal(t, 1-changes, count)
	for _, action := range []string{"octo.binding.removed", "octo.knowledge.executed"} {
		require.NoError(t, db.Model(&types.AuditLog{}).Where("action = ?", action).Count(&count).Error)
		require.Equal(t, changes, count, action)
	}
}

func (b *teamBot) verifyApproval(id, scenario string) {
	t := b.t
	t.Helper()
	var progress, cards, answers, receipts int
	for _, f := range b.platform.snapshot() {
		require.Equal(t, b.channel, f.Channel)
		require.Equal(t, int(b.kind), f.Kind)
		switch {
		case len(f.Payload.Card) > 0:
			cards++
			require.Equal(t, "101", f.Payload.Reply.ID)
			for _, marker := range []string{"解绑知识库", "knowledge_confirm", "knowledge_cancel"} {
				require.Contains(t, string(f.Payload.Card), marker)
			}
			require.NotContains(t, string(f.Payload.Card), "expected_revision")
		case f.Payload.Type == 17:
			progress++
		case f.Payload.Type == 1 && f.Payload.Reply.ID == "101":
			answers++
			require.Contains(t, f.Payload.Content, teamAnswer(b.model.members))
			require.Contains(t, f.Payload.Content, "确认 "+id)
			require.Contains(t, f.Payload.Content, "取消 "+id)
		case f.Payload.Type == 1:
			receipts++
			require.Equal(t, []string{"user"}, f.Payload.Mention.UIDs)
			require.Empty(t, f.Payload.Reply.ID)
			switch scenario {
			case "confirm":
				require.Contains(t, f.Payload.Content, "知识变更已执行")
			case "asset_changed":
				require.Contains(t, f.Payload.Content, "操作仍待处理")
				require.Contains(t, f.Payload.Content, "重新预览")
				require.Contains(t, f.Payload.Content, "取消 "+id)
			default:
				require.Contains(t, f.Payload.Content, "操作未确认完成")
			}
		default:
			require.Equal(t, "555", f.ID)
		}
	}
	require.Equal(t, 1, progress)
	require.Equal(t, 1, cards)
	require.Equal(t, 1, answers)
	if scenario == "grant_revoked" {
		require.Zero(t, receipts)
	} else {
		require.Equal(t, 1, receipts)
		var delivered []Inbox
		require.NoError(t, b.adapter.db.Where("message_id <> ?", "octo:bot:101").Find(&delivered).Error)
		require.Len(t, delivered, 1)
		require.Equal(t, "delivered", delivered[0].State)
		var command im.IncomingMessage
		require.NoError(t, json.Unmarshal([]byte(delivered[0].Input), &command))
		require.Equal(t, "user", command.UserID)
		require.Equal(t, "确认 "+id, command.Content)
		require.Equal(t, "987654", command.Extra["octo_message_id"])
		// The receipt belongs to the same conversation, but inheriting
		// the parent's claim would silently drop the confirmation.
		for _, key := range []string{teamClaimKey, teamProgressKey, "octo_progress_message_id", "octo_progress_closed"} {
			require.NotContains(t, command.Extra, key)
		}
	}
	require.Equal(t, "completed", b.group().Status)
	b.model.mu.Lock()
	defer b.model.mu.Unlock()
	require.ElementsMatch(t, b.model.members, b.model.started)
	require.Equal(t, 1, b.model.finalAnswers)
}

type teamScenario struct {
	officeResolver                sandbox.TenantSandboxResolver
	officePolicy                  app.WorkspaceSandboxPolicy
	officeStorage                 interfaces.StorageBackendResolver
	batch                         bool
	pdf                           bool
	originals                     bool
	files                         interfaces.FileService
	index                         interfaces.KnowledgeBaseService
	documents                     interfaces.KnowledgeService
	chunks                        interfaces.ChunkService
	chatOverride                  chat.Chat
	leadProbe                     *nativeLeadProbe
	roster                        *types.CollaborationConfig
	name, mode, question          string
	members                       []string
	thread, cards, stop, approval bool
	repeatDrafts                  bool
	deferScheduling               bool
	restored                      *gorm.DB
}

type teamBot struct {
	finished sync.Map
	bridge   *im.Service
	sessions interfaces.SessionService
	t        *testing.T
	ctx      context.Context
	adapter  *Adapter
	handle   func(context.Context, *im.IncomingMessage) error
	channel  string
	kind     byte
	platform *teamPlatform
	model    *teamModel
}

func (b *teamBot) input(id, user, text string, mention bool) {
	b.t.Helper()
	p := map[string]any{"type": 1, "content": text}
	if mention {
		p["content"] = "@bot " + text
		p["mention"] = wire.Mention{UIDs: []string{"bot"}, Entities: []wire.Entity{{UID: "bot", Length: 4}}}
	}
	payload, err := json.Marshal(p)
	require.NoError(b.t, err)
	msg, err := b.adapter.Normalize(&wire.Message{
		ID: id, Sender: user, Channel: b.channel, ChannelType: b.kind, Payload: payload,
	})
	require.NoError(b.t, err)
	require.NotNil(b.t, msg)
	require.NoError(b.t, b.adapter.accept(b.ctx, msg, b.handle))
}

func (b *teamBot) inputState(id string) string {
	var row Inbox
	_ = b.adapter.inboxQuery(context.WithoutCancel(b.ctx), "octo:bot:"+id).First(&row).Error
	return row.State
}

func (b *teamBot) closed() bool {
	var row Inbox
	var msg im.IncomingMessage
	if b.adapter.inboxQuery(b.ctx, "octo:bot:101").First(&row).Error != nil ||
		json.Unmarshal([]byte(row.Input), &msg) != nil {
		return false
	}
	_, live := b.adapter.progressOwners.Load("555")
	return !live && msg.Extra["octo_progress_message_id"] == "555" && msg.Extra["octo_progress_closed"] == "true"
}

func (b *teamBot) await(label string, ready func() bool) {
	b.t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-b.ctx.Done():
			frames, _ := json.Marshal(b.platform.snapshot())
			b.t.Fatalf("waiting for %s: inbox=%s, frames=%s", label, b.inputState("101"), frames)
		case <-ticker.C:
		}
	}
}

func (b *teamBot) group() collaboration.Group {
	b.t.Helper()
	var rows []collaboration.Record
	require.NoError(b.t, b.adapter.db.Find(&rows).Error)
	require.Len(b.t, rows, 1)
	row := rows[0]
	group, err := collaboration.NewStore(b.adapter.db).Read(b.t.Context(), collaboration.Scope{
		ID: row.ID, TenantID: row.TenantID, UserID: row.UserID, SessionID: row.SessionID,
	})
	require.NoError(b.t, err)
	return *group
}

func (b *teamBot) stop() {
	t := b.t
	id := b.platform.taskID()
	b.input("102", "peer", "停止任务 "+id, true)
	b.await("denied peer reply", func() bool { return b.inputState("102") == "delivered" })
	require.Equal(t, 2, b.model.running())
	b.input("103", "user", "查看详情 "+id, true)
	b.await("authorized owner detail", func() bool { return b.inputState("103") == "delivered" })
	b.input("104", "user", "停止任务 "+id, true)
	b.input("104", "user", "停止任务 "+id, true)
	b.await("cancelled child model calls", func() bool { return b.model.running() == 0 })
	b.await("stopped original card", b.closed)
	require.True(t, b.platform.hasStage("stopped", ""))
	var replies []string
	for _, frame := range b.platform.snapshot() {
		if frame.Payload.Type == 1 {
			replies = append(replies, frame.Payload.Reply.ID)
			switch frame.Payload.Reply.ID {
			case "101":
				t.Fatalf("stopped task must not send a fallback reply: %s", frame.Payload.Content)
			case "102":
				require.NotContains(t, frame.Payload.Content, id)
			case "103":
				require.Contains(t, frame.Payload.Content, id)
			}
		}
	}
	require.ElementsMatch(t, []string{"102", "103"}, replies)
	b.model.mu.Lock()
	defer b.model.mu.Unlock()
	require.Len(t, b.model.started, 2, "queued assignment ran after stop")
	require.Equal(t, 2, b.model.cancelled)
}

const followUpQuestion = "下一步应当核对什么？"

// The unsupported-card fallback carries a handle. A member of the main
// group who is absent from this subarea cannot use that handle.
func (b *teamBot) followUp() {
	t := b.t
	frames := b.platform.snapshot()
	require.Len(t, frames, 1)
	match := regexp.MustCompile(`继续追问 ([0-9a-f]{12}) 问题`).FindStringSubmatch(frames[0].Payload.Content)
	require.Len(t, match, 2)
	command := "继续追问 " + match[1] + " " + followUpQuestion
	b.input("106", "peer", command, true)
	require.Empty(t, b.inputState("106"))
	b.input("107", "user", command, true)
	b.input("107", "user", command, true)
	b.await("same-subarea follow-up", func() bool { return b.inputState("107") == "delivered" })
	frames = b.platform.snapshot()
	require.Len(t, frames, 2)
	require.Equal(t, "107", frames[1].Payload.Reply.ID)
	require.Equal(t, b.channel, frames[1].Channel)
	require.Contains(t, frames[1].Payload.Content, "@user 核对来源。")
}

func (b *teamBot) verify(members []string, cards bool) {
	t := b.t
	var sends, answers, edits, finalEdits int
	for _, frame := range b.platform.snapshot() {
		require.Equal(t, b.channel, frame.Channel)
		require.Equal(t, int(b.kind), frame.Kind)
		switch frame.Payload.Type {
		case 17:
			sends++
			require.Contains(t, string(frame.Payload.Data), "多智能体协作")
		case 1:
			answers++
			require.Equal(t, "101", frame.Payload.Reply.ID)
			require.Equal(t, "user", frame.Payload.Reply.Sender)
			require.Equal(t, []string{"user"}, frame.Payload.Mention.UIDs)
			answer, hint, _ := strings.Cut(frame.Payload.Content, "\n\n")
			require.Equal(t, "@user "+teamAnswer(members), answer)
			if !cards && len(members) > 0 {
				require.Regexp(t, `继续追问 [0-9a-f]{12} 问题`, hint)
			}
		default:
			edits++
			require.Equal(t, "555", frame.ID)
			if !frame.Transient {
				finalEdits++
				require.Equal(t, "completed", frame.State)
				require.Contains(t, string(frame.Data), fmt.Sprintf("已完成 %d/%d", len(members), len(members)))
				require.Contains(t, string(frame.Data), "引用 0 条")
			}
		}
		public := string(frame.Data) + string(frame.Payload.Data) + frame.Payload.Content
		for _, hidden := range []string{
			"PRIVATE_TRACE", "EARLY_DRAFT", "prompt_tokens", "estimated_cost", "WORKER_RESULT_",
		} {
			require.NotContains(t, public, hidden)
		}
	}
	require.Equal(t, 1, answers)
	if cards {
		require.Equal(t, 1, sends)
		require.Equal(t, 1, finalEdits)
	} else {
		require.Zero(t, sends+edits)
	}
	if len(members) == 0 {
		var count int64
		require.NoError(t, b.adapter.db.Model(&collaboration.Record{}).Count(&count).Error)
		require.LessOrEqual(t, count, int64(1))
		if count == 1 {
			require.Empty(t, b.group().Members)
		}
	} else {
		require.Equal(t, "completed", b.group().Status)
	}
	b.model.mu.Lock()
	defer b.model.mu.Unlock()
	require.ElementsMatch(t, members, b.model.started)
	require.Equal(t, min(2, len(members)), b.model.peak)
	require.Equal(t, 1, b.model.finalAnswers)
	if b.model.nextChild != nil {
		require.Equal(t, len(members), b.model.drafts, "exercise the repeated-draft guard across distinct deliveries")
	}
}

// RoundTrip never dials a socket. Capture exactly the bodies the API client
// would transmit, including IDs from the initial server receipt.
type teamPlatform struct {
	mu             sync.Mutex
	cards, checked bool
	frames         []teamFrame
	approval       bool
	events         []json.RawMessage
}

type teamFrame struct {
	Channel   string          `json:"channel_id"`
	Kind      int             `json:"channel_type"`
	ID        string          `json:"message_id"`
	State     string          `json:"state"`
	Transient bool            `json:"transient"`
	Data      json.RawMessage `json:"data"`
	Payload   struct {
		Type    int             `json:"type"`
		Content string          `json:"content"`
		Data    json.RawMessage `json:"data"`
		Card    json.RawMessage `json:"card"`
		Mention wire.Mention    `json:"mention"`
		Reply   struct {
			ID     string `json:"message_id"`
			Sender string `json:"from_uid"`
		} `json:"reply"`
	} `json:"payload"`
}

func (p *teamPlatform) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer func() { _ = r.Body.Close() }()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	response := `{}`
	switch r.URL.Path {
	case "/v1/bot/groups/group/members":
		response = `[{"uid":"user","name":"user","robot":0,"role":0},{"uid":"peer","robot":0,"role":0}]`
		if p.approval {
			response = `[{"uid":"user","name":"user","robot":0,"role":1},{"uid":"peer","robot":0,"role":2}]`
		}
	case "/v1/bot/groups/group/threads/123/members":
		response = `[{"uid":"user"}]`
	case "/v1/bot/groups/group/md", "/v1/bot/groups/group/threads/123/md":
		response = `{"content":"","version":1}`
	case "/v1/bot/readReceipt", "/v1/bot/typing":
	case "/v1/bot/card/profile":
		p.checked = true
		if p.cards {
			response = supportedProgressProfile
		}
		if p.approval {
			response = strings.NewReplacer(
				`"enabled":true`, `"enabled":true,"profiles":["octo/v2"],"elements":["TextBlock"],"limits":{"max_payload_bytes":524288}`,
				`"card_enabled":true`, `"card_enabled":true,"interaction_enabled":true`,
			).Replace(response)
		}
	case "/v1/bot/events":
		page, err := json.Marshal(map[string]any{"results": p.events})
		if err != nil {
			return nil, err
		}
		response = string(page)
	case "/v1/bot/sendMessage", "/v1/bot/message/edit":
		var frame teamFrame
		if err := json.NewDecoder(r.Body).Decode(&frame); err != nil {
			return nil, err
		}
		if r.URL.Path == "/v1/bot/sendMessage" {
			response = fmt.Sprintf(`{"message_id":"%d"}`, 600+len(p.frames))
			if len(frame.Payload.Card) > 0 {
				response = `{"message_id":"987654"}`
			} else if frame.Payload.Type == 17 {
				response = `{"message_id":"555"}`
			}
		}
		p.frames = append(p.frames, frame)
	default:
		return nil, fmt.Errorf("unexpected simulated request %s", r.URL.Path)
	}
	w := httptest.NewRecorder()
	_, _ = w.WriteString(response)
	return w.Result(), nil
}

func (p *teamPlatform) profileSeen() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.checked
}

func (p *teamPlatform) snapshot() []teamFrame {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.frames)
}

var teamTaskNumber = regexp.MustCompile(`查看详情 ([0-9a-f]{12})`)

func (p *teamPlatform) taskID() string {
	for _, f := range p.snapshot() {
		if match := teamTaskNumber.FindSubmatch(f.Payload.Data); match != nil {
			return string(match[1])
		}
	}
	return ""
}

func (p *teamPlatform) hasStage(state, label string) bool {
	for _, f := range p.snapshot() {
		if f.ID == "555" && f.State == state && strings.Contains(string(f.Data), label) {
			return true
		}
	}
	return false
}

// Hold child calls until the test observes a full batch. The parent's first
// draft is deliberately wrong. Only genuine child mailbox deliveries in its
// model input allow it to produce the final text.
type teamModel struct {
	chatOverride chat.Chat
	interfaces.ModelService
	t                                     *testing.T
	members                               []string
	releaseChildren, releaseParent        chan struct{}
	nextChild                             chan struct{}
	approval, previewRequested            bool
	drafts                                int
	mu                                    sync.Mutex
	started                               []string
	active, peak, cancelled, finalAnswers int
}

func (m *teamModel) running() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *teamModel) synthesizing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.finalAnswers > 0
}

func (m *teamModel) GetChatModel(context.Context, string) (chat.Chat, error) {
	if m.chatOverride != nil {
		return m.chatOverride, nil
	}
	return m, nil
}

func (m *teamModel) GetModelByID(context.Context, string) (*types.Model, error) {
	return &types.Model{
		ID: m.GetModelID(), TenantID: 1, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive,
	}, nil
}
func (*teamModel) GetModelID() string   { return "local-model" }
func (*teamModel) GetModelName() string { return "local-model" }
func (*teamModel) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	// Automatic session titles use a separate non-streaming model call.
	return &types.ChatResponse{Content: "本区调研"}, nil
}

func teamAnswer(members []string) string {
	if len(members) == 0 {
		return "单独答复"
	}
	return fmt.Sprintf("已汇总 %d 项研究结果。", len(members))
}

func (m *teamModel) ChatStream(
	ctx context.Context, messages []chat.Message, opts *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	var text strings.Builder
	for _, msg := range messages {
		text.WriteString(msg.Content)
	}
	var received []string
	for _, name := range m.members {
		if strings.Contains(text.String(), "WORKER_RESULT_"+name) {
			received = append(received, name)
		}
	}
	answer := "EARLY_DRAFT"
	if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
		if _, ok := types.IMSandboxGrantFromContext(ctx); ok || types.ChannelCollaborationFromContext(ctx) != nil ||
			!types.IMKnowledgeScopeAllows(ctx, "kb") || types.IMKnowledgeScopeAllows(ctx, "other") ||
			types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM {
			m.t.Error("unsafe child context")
		}
		for _, tool := range opts.Tools {
			switch tool.Function.Name {
			case "spawn_agent", "shell_exec", octobusiness.ToolKnowledgeConfirm, octobusiness.ToolKnowledgePreview, "send_file", "web_search":
				m.t.Errorf("unauthorized worker tool %s", tool.Function.Name)
			}
		}
		name := b.Child.Member.Name
		m.mu.Lock()
		m.started = append(m.started, name)
		m.active++
		m.peak = max(m.peak, m.active)
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			m.active--
			if ctx.Err() != nil {
				m.cancelled++
			}
			m.mu.Unlock()
		}()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-m.releaseChildren:
		}
		if m.nextChild != nil {
			select {
			case <-m.nextChild:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		answer = "WORKER_RESULT_" + name
	} else if strings.Contains(text.String(), followUpQuestion) {
		if !strings.Contains(text.String(), teamAnswer(m.members)) {
			m.t.Error("follow-up did not receive the delivered answer")
		}
		answer = "核对来源。"
	} else if len(received) == len(m.members) {
		answer = teamAnswer(m.members)
		if m.approval {
			m.mu.Lock()
			first := !m.previewRequested
			m.previewRequested = true
			m.mu.Unlock()
			if first {
				for _, tool := range opts.Tools {
					if tool.Function.Name == octobusiness.ToolKnowledgePreview {
						return previewBindingChange(), nil
					}
				}
				m.t.Error("parent lacks the configured native preview tool")
			}
			// Only echo the server-generated commands returned by the tool.
			var id string
			for _, msg := range messages {
				if msg.Role == "tool" && strings.Contains(msg.Content, "confirmation_command") {
					id = teamOperationNumber.FindString(msg.Content)
				}
			}
			if id == "" {
				m.t.Error("no operation ID returned to the parent by the preview tool")
			}
			answer += " 仅预览解绑，尚未执行。确认 " + id + " 或取消 " + id
		}
		m.mu.Lock()
		m.finalAnswers++
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-m.releaseParent:
		}
	} else if m.nextChild != nil {
		// Each identical draft releases exactly one child. Only a new
		// mailbox result should reset the repeated-response guard.
		m.mu.Lock()
		m.drafts++
		m.mu.Unlock()
		select {
		case m.nextChild <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	ch := make(chan types.StreamResponse, 2)
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeThinking, Content: "PRIVATE_TRACE"}
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: answer, Done: true, FinishReason: "stop"}
	close(ch)
	return ch, nil
}

var teamOperationNumber = regexp.MustCompile(`OP-[0-9a-f-]{36}`)

func previewBindingChange() <-chan types.StreamResponse {
	ch := make(chan types.StreamResponse, 1)
	ch <- types.StreamResponse{
		ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls",
		ToolCalls: []types.LLMToolCall{{
			ID: "preview", Type: "function",
			Function: types.FunctionCall{
				Name: octobusiness.ToolKnowledgePreview, Arguments: `{"action":"unbind","knowledge_base_id":"kb"}`,
			},
		}},
	}
	close(ch)
	return ch
}

type teamAgents struct {
	officeSkill bool
	pdf         bool
	originals   bool
	roster      *types.CollaborationConfig
	interfaces.CustomAgentService
	approval, search bool
}

func (a teamAgents) GetAgentByID(context.Context, string) (*types.CustomAgent, error) {
	allowed := []string{"thinking"}
	if a.originals {
		allowed = append(allowed, "list_documents")
	}
	rerankID := ""
	if a.search {
		rerankID = "local-model"
		allowed = append(allowed, "search_knowledge")
	}
	if a.approval {
		allowed = append(allowed, "octo_knowledge_operations")
	}
	if a.pdf {
		allowed = append(allowed, "read_document")
	}
	agent := &types.CustomAgent{
		ID: "agent", TenantID: 1, Name: "Octo",
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, ModelID: "local-model", Collaboration: a.roster.Clone(),
			RerankModelID: rerankID, AllowedTools: allowed, KBSelectionMode: "selected", KnowledgeBases: []string{"other"},
		},
	}
	if a.officeSkill {
		agent.Config.SandboxConfigID = "office"
		agent.Config.SkillsSelectionMode = "selected"
		agent.Config.SelectedSkills = []string{"u04"}
	}
	if a.pdf {
		agent.Config.IMManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"office"}}
		agent.Config.SandboxConfigID = "office"
	}
	return agent, nil
}

type teamTenants struct{ interfaces.TenantService }

func (teamTenants) GetTenantByID(context.Context, uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: 1}, nil
}

type teamKBs struct {
	interfaces.KnowledgeBaseService
	repo interfaces.KnowledgeBaseRepository
}

func (k teamKBs) GetKnowledgeBasesByIDsOnly(ctx context.Context, ids []string) ([]*types.KnowledgeBase, error) {
	return k.repo.GetKnowledgeBaseByIDs(ctx, ids)
}

func (k teamKBs) GetKnowledgeBaseByID(ctx context.Context, id string) (*types.KnowledgeBase, error) {
	return k.repo.GetKnowledgeBaseByID(ctx, id)
}

func (k teamKBs) GetKnowledgeBaseByIDOnly(ctx context.Context, id string) (*types.KnowledgeBase, error) {
	return k.repo.GetKnowledgeBaseByID(ctx, id)
}

type teamDocuments struct{ interfaces.KnowledgeService }

func (teamDocuments) ListPagedKnowledgeByKnowledgeBaseID(
	context.Context, string, *types.Pagination, types.KnowledgeListFilter,
) (*types.PageResult, error) {
	return &types.PageResult{}, nil
}

func newTeamBot(t *testing.T, tc teamScenario) *teamBot {
	t.Helper()
	db := tc.restored
	if db == nil {
		db = newTeamDB(t)
	}
	team := im.DefaultOctoTeamPolicy()
	team.Mode, team.MaxConcurrency, team.TimeoutSeconds = tc.mode, 2, 60
	settings := map[string]any{"account_id": "account", "bot_uid": "bot", "collaboration": team}
	if tc.pdf {
		settings["im_sandbox_candidate_ids"] = []string{"office"}
	}
	if tc.officeResolver != nil {
		settings["allow_sandbox_shell"] = false
		settings["allow_sandbox_skills"] = true
	}
	if tc.files != nil && !tc.originals {
		settings["allow_file_delivery"] = true
	}
	raw, err := json.Marshal(settings)
	require.NoError(t, err)
	channel := &im.IMChannel{
		ID: "channel", TenantID: 1, AgentID: "agent", Platform: "octo", Enabled: true,
		Mode: "websocket", SessionMode: "user", Credentials: im.Credentials(raw),
	}
	if tc.restored == nil {
		require.NoError(t, db.Create(channel).Error)
		require.NoError(t, db.Create(&octointegration.Connection{
			TenantID: 1, AccountID: "account", Token: "snapshot",
			VerifiedIdentity: types.JSON(`{"bot_uid":"bot"}`),
		}).Error)
	}
	require.NoError(t, db.First(channel).Error)
	now := time.Now()
	scope := octointegration.Scope{
		ID: "scope", TenantID: 1, AccountID: "account", GroupID: "group", DisplayName: "group",
		NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true,
	}
	b := &teamBot{t: t, platform: &teamPlatform{cards: tc.cards}, channel: "group", kind: 2}
	if tc.thread {
		scope.SubareaID = "123"
		b.channel, b.kind = "group____123", 5
	}
	if tc.restored == nil {
		require.NoError(t, db.Create(&scope).Error)
		require.NoError(t, db.Create(&octointegration.Binding{TenantID: 1, ScopeID: "scope", KnowledgeBaseID: "kb"}).Error)
	}
	b.adapter, err = NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	b.adapter.channelID, b.adapter.db, b.adapter.tenantID = channel.ID, db, channel.TenantID
	b.adapter.api.base = "https://octo.invalid"
	b.adapter.api.http.Transport = b.platform
	b.adapter.policy = runtimePolicy(db, b.adapter, channel.ID, channel.TenantID, "account", "snapshot")

	cfg := &config.Config{
		IM: &config.IMConfig{Workers: 2}, Agent: &config.AgentConfig{}, Tenant: &config.TenantConfig{},
		Conversation:    &config.ConversationConfig{GenerateSessionTitlePrompt: "为这条消息生成标题。"},
		PromptTemplates: &config.PromptTemplatesConfig{},
	}
	b.model = &teamModel{
		t: t, members: tc.members, chatOverride: tc.chatOverride, releaseChildren: make(chan struct{}), releaseParent: make(chan struct{}),
	}
	if tc.repeatDrafts {
		b.model.nextChild = make(chan struct{}, 1)
	}
	agents, tenants := teamAgents{officeSkill: tc.officeResolver != nil, pdf: tc.pdf, approval: tc.approval, search: tc.index != nil, roster: tc.roster, originals: tc.originals}, teamTenants{}
	var docs interfaces.KnowledgeService = teamDocuments{KnowledgeService: tc.documents}
	if tc.originals {
		docs = tc.documents
	}
	kbs := teamKBs{KnowledgeBaseService: tc.index, repo: repository.NewKnowledgeBaseRepository(db)}
	if tc.approval {
		require.NoError(t, db.Exec(`INSERT INTO tenants(id,name,business) VALUES (1,'sandbox','research')`).Error)
		require.NoError(t, db.Create(&octointegration.KnowledgeManagementGrant{
			TenantID: 1, ScopeID: "scope", KnowledgeBaseID: "kb",
		}).Error)
		b.model.approval, b.platform.approval = true, true
		b.adapter.business = app.NewOctoBusiness(db, kbs, docs)
	}
	sessionRepo := repository.NewSessionRepository(db)
	messageRepo := repository.NewMessageRepository(db)
	messages := app.NewMessageService(messageRepo, sessionRepo, tenants, kbs, docs, b.model, nil, nil)
	teams := app.NewAgentCollaboration(db, agents, messages, nil, nil, tenants)
	var pinner *app.SessionSandboxPinner
	var sandboxConfigs repository.TenantSandboxConfigRepository
	var skillRepo repository.TenantSkillRepository
	if tc.officeResolver != nil {
		pinner = app.NewSessionSandboxPinner(db)
		sandboxConfigs = repository.NewTenantSandboxConfigRepository(db)
		skillRepo = repository.NewTenantSkillRepository(db)
	}
	agentService := app.NewAgentService(
		cfg, b.model, kbs, docs, nil, tc.chunks, nil, nil, event.NewEventBus(), db,
		nil, nil, nil, tenants, messages, nil, tc.officeStorage, nil, nil, tc.officeResolver, pinner, tc.officePolicy, app.HostSandboxManager{},
		nil, nil, nil, nil, nil, nil, agents, teams,
	)
	// Use the same product decorator as the production container. The
	// undecorated core has no Octo preview or confirmation tools.
	extensions, err := app.NewOctoAgentToolExtensions(db, kbs, docs, datasource.NewConnectorRegistry())
	require.NoError(t, err)
	agentService, err = app.WithAgentToolExtensions(agentService, extensions)
	require.NoError(t, err)
	sessions := app.NewSessionService(
		cfg, sessionRepo, messageRepo, kbs, docs, tc.chunks, b.model, tenants, nil, agentService,
		nil, repository.NewWebSearchProviderRepository(db), nil, nil, nil, tc.officeResolver, pinner, tc.officePolicy, app.HostSandboxManager{},
		nil, sandboxConfigs, skillRepo, app.NewSessionBusyGate(), nil,
	)
	streams := stream.NewMemoryStreamManager()
	teams.Bind(sessions)
	teams.BindRecovery(nil, nil, streams)
	service := im.NewService(db, sessions, messages, tenants, agents, docs, kbs, streams,
		tc.files, nil, nil, nil, cfg, nil, nil, nil)
	service.ConfigureOctoPorts(
		newTestOctoBusinessPort(db, b.adapter.business),
		newTestOctoIntegrationPort(db, docs),
	)
	if b.adapter.business != nil {
		service.ConfigureOctoReports()
	}
	b.bridge, b.sessions = service, sessions
	service.RegisterAdapterFactory("octo", func(
		_ context.Context, _ *im.IMChannel, handler func(context.Context, *im.IncomingMessage) error,
	) (im.Adapter, context.CancelFunc, error) {
		b.handle = b.adapter.confirmationHandler(handler)
		if tc.leadProbe != nil {
			return &nativeLeadAdapter{&historyTurnAdapter{Adapter: b.adapter, done: &b.finished}, tc.leadProbe}, nil, nil
		}
		if tc.chatOverride != nil {
			return &historyTurnAdapter{Adapter: b.adapter, done: &b.finished}, nil, nil
		}
		return b.adapter, nil, nil
	})
	timeout := 15 * time.Second
	if tc.pdf || tc.batch || tc.officeResolver != nil {
		timeout = 4 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	b.ctx = ctx
	teams.Runtime.Poll = 50 * time.Millisecond
	if !tc.deferScheduling {
		teams.Runtime.Start(ctx)
	}
	t.Cleanup(func() {
		cancel()
		service.Stop()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		require.NoError(t, teams.Runtime.Stop(shutdown))
	})
	require.NoError(t, service.StartChannel(channel))
	return b
}

// Use the shipped SQLite schema including the native session-owner triggers.
func newTeamDB(t *testing.T) *gorm.DB {
	t.Helper()
	file := filepath.Join(t.TempDir(), "team.db")
	db, err := gorm.Open(sqlite.Open(file+"?_busy_timeout=5000&_journal_mode=WAL&_txlock=immediate"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, sqlDB.Close())
		require.Eventually(t, func() bool { return sqlDB.Stats().OpenConnections == 0 }, 5*time.Second, 10*time.Millisecond)
	})
	driver, err := sqlitemigrate.WithInstance(sqlDB, &sqlitemigrate.Config{})
	require.NoError(t, err)
	source, err := iofs.New(migrations.SQLiteFS, "sqlite")
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", source, "sqlite3", driver)
	require.NoError(t, err)
	require.NoError(t, m.Up())
	for _, id := range []string{"kb", "other"} {
		require.NoError(t, db.Exec(`INSERT INTO knowledge_bases(id,tenant_id,name,embedding_model_id,summary_model_id)
			VALUES (?,1,?,'','local-model')`, id, id).Error)
	}
	return db
}

// Exercise the actual native decoder, inbox, collaboration controls and
// persisted plan. The children are held at the model boundary until stop.
func TestOctoTeamE2EGoalRevision(t *testing.T) {
	for _, q := range []struct{ label, sender, source string }{
		{"original", "user", "101"}, {"progress card", "bot", "555"},
	} {
		t.Run(q.label, func(t *testing.T) {
			b := newTeamBot(t, teamScenario{mode: "required", cards: true, members: []string{"analyst_1", "analyst_2", "analyst_3"}})
			b.input("101", "user", "用三个智能体分别调查市场、定价和渠道", true)
			b.await("running children and card", func() bool { return b.model.running() == 2 && b.adapter.ActiveProgressInput("555") == "octo:bot:101" })
			original := b.group()
			revise := func(id, sender, text string) {
				payload, err := json.Marshal(map[string]any{
					"type": 1, "content": "@bot " + text,
					"mention": wire.Mention{UIDs: []string{"bot"}, Entities: []wire.Entity{{UID: "bot", Length: 4}}},
					"reply":   map[string]any{"message_id": q.source, "from_uid": q.sender, "payload": map[string]any{"type": 1, "content": "去掉第一项"}},
				})
				require.NoError(t, err)
				msg, err := b.adapter.Normalize(&wire.Message{ID: id, Sender: sender, Channel: b.channel, ChannelType: b.kind, Payload: payload})
				require.NoError(t, err)
				require.NotNil(t, msg)
				require.NoError(t, b.adapter.accept(b.ctx, msg, b.handle))
			}
			revise("102", "peer", "只要第一项，不发文件")
			revise("103", "user", "只要第九项")
			b.await("refusal and clarification", func() bool { return b.inputState("102") == "delivered" && b.inputState("103") == "delivered" })
			require.EqualValues(t, 0, b.group().PlanRevision)
			revise("104", "user", "只要第一项，不发文件")
			revise("104", "user", "只要第一项，不发文件")
			b.await("revision reply", func() bool { return b.inputState("104") == "delivered" })
			g := b.group()
			require.EqualValues(t, 1, g.PlanRevision)
			require.False(t, g.FilesAllowed())
			require.True(t, g.AcceptsRun(original.Members[0].ID, original.Members[0].Runs[0].ID))
			for _, m := range original.Members[1:] {
				require.False(t, g.AcceptsRun(m.ID, m.Runs[0].ID))
			}
			require.NotContains(t, g.CurrentGoal(), "去掉第一项")
			b.input("105", "user", "停止任务 "+b.platform.taskID(), true)
			b.await("closed original card", b.closed)
			b.await("stopped workers", func() bool { return b.model.running() == 0 })
			stopped := b.group()
			require.Empty(t, stopped.DeliveryReceipts())
		})
	}
}
