package octointegration

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type singleDelivery struct {
	origin              RelayOrigin
	original, key, text string
}

type singleTransport struct {
	*threadFixture
	*replyReaderFixture
	grant      *routeGrant
	inputs     map[string]RelayRouteInput
	questions  []string
	children   []string
	deliveries []singleDelivery
	reject     string
	lose       string
	notSent    error
}

func (f *singleTransport) AllowedRelayTargets(ctx context.Context, tenant uint64, o RelayOrigin, agent string) (string, []string, error) {
	return f.grant.AllowedRelayTargets(ctx, tenant, o, agent)
}

func (f *singleTransport) LoadRelayInput(_ context.Context, tenant uint64, o RelayOrigin, original string) (RelayRouteInput, error) {
	in, ok := f.inputs[original]
	if tenant != 1 || !ok || in.Origin != o {
		return RelayRouteInput{}, ErrRelayDenied
	}
	return in, nil
}

func (f *singleTransport) CheckRelayText(_ context.Context, _ RelayTarget, _ RelayOrigin, _, direction, _ string) error {
	if direction == f.reject {
		return ErrRelayDenied
	}
	return nil
}

func (f *singleTransport) AskRelayProduct(_ context.Context, t RelayTarget, child, key, text string) (string, error) {
	if t.BotUID != "expert" || key == "" || f.status[child].GroupID != t.GroupID {
		return "", ErrRelayDenied
	}
	if f.notSent != nil {
		return "", f.notSent
	}
	f.questions = append(f.questions, text)
	f.children = append(f.children, child)
	if f.lose == "ask" {
		return "", errors.New("simulated lost receipt")
	}
	question := "q" + strconv.Itoa(len(f.questions))
	f.syncPage = RelayReplyPage{Complete: true, Messages: []RelayReply{{Seq: 1, ID: "wait", GroupID: t.GroupID, SubareaID: child, SenderID: t.BotUID, QuoteID: question, Kind: "progress", Text: "等待"}}}
	return question, nil
}

func (f *singleTransport) ReplyRelayOrigin(_ context.Context, _ uint64, o RelayOrigin, original, key, text string) (string, error) {
	f.deliveries = append(f.deliveries, singleDelivery{o, original, key, text})
	if f.lose == "answer" {
		return "", nil
	}
	return "receipt", nil
}

func (f *singleTransport) finish(text string) {
	answer := f.syncPage.Messages[0]
	answer.Text = text
	answer.Seq = 2
	answer.Kind = "text"
	answer.ID = "final"
	answer.Final = true
	f.syncPage.Messages = append(f.syncPage.Messages, answer)
}

type reviewedTransport struct{ *singleTransport }

func (f reviewedTransport) ReviewRelayAnswer(_ context.Context, evidence []RelaySummarySource) (string, error) {
	if len(evidence) != 1 || evidence[0].Question == "" {
		return "", ErrRelayDenied
	}
	return "核对结果：" + evidence[0].DisplayName + "\n\n" + evidence[0].Text, nil
}

func singleFixture(t *testing.T) (*RelayStore, *singleTransport, RelayOrigin) {
	t.Helper()
	s, g, _, in := routeFixture(t, "auto")
	in.Question = "Ｄｅｍｏ  如何同步？\n @example person@example.org token=synthetic-value https://example.invalid/x"
	adapter := &singleTransport{
		threadFixture:      &threadFixture{byKey: map[string]string{}, status: map[string]RelayThreadStatus{}},
		replyReaderFixture: &replyReaderFixture{}, grant: g, inputs: map[string]RelayRouteInput{"original": in},
	}
	return NewStore(s.db).Relay(reviewedTransport{adapter}), adapter, in.Origin
}

// Re-open the persisted fixture through an independent SQLite connection.
// Only the platform double retains its remote history and receipts.
func restartSingle(t *testing.T, s *RelayStore, adapter *singleTransport) *RelayStore {
	t.Helper()
	var dbFile struct{ File string }
	require.NoError(t, s.db.Raw("PRAGMA database_list").Scan(&dbFile).Error)
	require.NotEmpty(t, dbFile.File)
	db, err := gorm.Open(sqlite.Open(dbFile.File+"?_foreign_keys=on"), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	return NewStore(db).Relay(reviewedTransport{adapter})
}

func TestSingleRelayRoundTripAndFollowup(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	deadline := time.Now().Add(time.Minute)
	first, err := s.StartSingleRelay(ctx, 1, o, "original", deadline)
	require.NoError(t, err)
	require.Equal(t, "waiting", first.Status)
	require.Len(t, f.questions, 1)
	require.Contains(t, f.questions[0], "Demo 如何同步")
	for _, raw := range []string{"example", "synthetic-value", "@", "https://", "\n"} {
		require.NotContains(t, f.questions[0], raw)
	}
	wait, err := s.ResumeSingleRelay(ctx, 1, o, first.TurnID)
	require.NoError(t, err)
	require.Equal(t, "waiting", wait.Status)
	require.Empty(t, f.deliveries)
	s = restartSingle(t, s, f)
	_, err = s.StartSingleRelay(ctx, 1, o, "original", deadline)
	require.ErrorIs(t, err, ErrRelayInFlight)
	f.finish("设置页选择同步。")
	complete, err := s.ResumeSingleRelay(ctx, 1, o, first.TurnID)
	require.NoError(t, err)
	require.Equal(t, "delivered", complete.Status)
	require.Len(t, f.deliveries, 1)
	sent := f.deliveries[0]
	require.Equal(t, o, sent.origin)
	require.Equal(t, "original", sent.original)
	require.NotEmpty(t, sent.key)
	require.Contains(t, sent.text, "产品助手 · Example")
	require.Contains(t, sent.text, "设置页选择同步")
	require.Contains(t, sent.text, "核对结果")
	require.NotContains(t, sent.text, "dedicated")
	next := f.inputs["original"]
	next.Question = "之后怎么办"
	next.FollowupTurnID = first.TurnID
	f.inputs["second"] = next
	follow, err := s.StartSingleRelay(ctx, 1, o, "second", deadline)
	require.NoError(t, err)
	require.Equal(t, []string{f.children[0], f.children[0]}, f.children)
	f.finish("保存后完成")
	_, err = s.ResumeSingleRelay(ctx, 1, o, follow.TurnID)
	require.NoError(t, err)
	require.Len(t, f.deliveries, 2)
	require.Equal(t, "second", f.deliveries[1].original)
	require.NotEqual(t, sent.key, f.deliveries[1].key)
	_, err = s.ResumeSingleRelay(ctx, 1, o, first.TurnID)
	require.NoError(t, err)
	require.Len(t, f.questions, 2)
	require.Len(t, f.deliveries, 2)
}

func TestSingleRelayNoUnreviewedAnswer(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"no_reviewer", "设置页选择同步。"},
		{"invalid", "设置页选择同步。\x00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, o := singleFixture(t)
			step, err := s.StartSingleRelay(t.Context(), 1, o, "original", time.Now().Add(time.Minute))
			require.NoError(t, err)
			f.finish(tc.text)
			if tc.name == "no_reviewer" {
				s = NewStore(s.db).Relay(f)
			}
			_, err = s.ResumeSingleRelay(t.Context(), 1, o, step.TurnID)
			require.ErrorIs(t, err, ErrRelayDenied)
			require.Empty(t, f.deliveries)
			require.Len(t, f.questions, 1)
		})
	}
}

func TestSingleRelayMarkdownAnswer(t *testing.T) {
	const body = "## 说明：\n\n1. 查询  \n   - 查看结果\n\n| 项目 | 状态 |\n| --- | --- |\n| 甲 | 正常 |\n\n```go\n\treturn nil\n```"
	s, f, o := singleFixture(t)
	step, err := s.StartSingleRelay(t.Context(), 1, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	f.finish(strings.ReplaceAll(body, "\n", "\r\n"))
	done, err := s.ResumeSingleRelay(t.Context(), 1, o, step.TurnID)
	require.NoError(t, err)
	require.Equal(t, "delivered", done.Status)
	require.Len(t, f.deliveries, 1)
	require.Equal(t, "核对结果：产品助手 · Example\n\n"+strings.ReplaceAll(body, "\n", "\r\n"), f.deliveries[0].text)
	material, err := relayMaterial("    首行缩进\n" + body)
	require.NoError(t, err)
	require.Equal(t, "    首行缩进\n"+body, material)
}

func TestRelayAnswerTextGuards(t *testing.T) {
	for _, raw := range []string{"", "  ", "\x00", "\xff", strings.Repeat("A", (256<<10)+1)} {
		_, err := relayMaterial(raw)
		require.ErrorIs(t, err, ErrRelayDenied)
	}
	for _, raw := range []string{"\r\n【标题】\r\n\t请联系 team@example.invalid 或 @维护人。  \r\n", "文档：<https://example.invalid/help?q=1>", "编号：123456789012345", "正文" + strings.Repeat("\n", 2300) + "结束", "使用限制：不能访问公开账号以外的资料。"} {
		got, err := relayMaterial(raw)
		require.NoError(t, err)
		require.Equal(t, raw, got)
	}
}

func TestSingleRelayBeforeAnySend(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	deadline := time.Now().Add(time.Minute)
	in := f.inputs["original"]
	in.LocalOnly = true
	f.inputs["private"] = in
	result, err := s.StartSingleRelay(ctx, 1, o, "private", deadline)
	require.NoError(t, err)
	require.Equal(t, "local", result.Status)
	require.Zero(t, f.grant.calls)
	for _, question := range []string{"password=secret", "Demo \u200bhidden", "Demo " + strings.Repeat("字", 2000), "-----BEGIN PRIVATE KEY-----"} {
		in.LocalOnly = false
		in.Question = question
		f.inputs["bad"] = in
		_, err = s.StartSingleRelay(ctx, 1, o, "bad", deadline)
		require.ErrorIs(t, err, ErrRelayDenied)
	}
	f.reject = "question"
	_, err = s.StartSingleRelay(ctx, 1, o, "original", deadline)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, f.byKey)
	require.Empty(t, f.questions)
	require.Empty(t, f.deliveries)
}

func TestSingleRelayPreSendControlCancelsWithoutUnknownOrCapacity(t *testing.T) {
	for _, choice := range []string{"answer", "stop"} {
		t.Run(choice, func(t *testing.T) {
			s, f, o := singleFixture(t)
			ctx := t.Context()
			f.notSent = NewRelayNotSent(choice)
			targetID := f.grant.ids[0]
			for i := int64(0); i < relayQuestionLimit; i++ {
				original := "not-sent-" + strconv.FormatInt(i, 10)
				f.inputs[original] = f.inputs["original"]
				step, err := s.StartSingleRelayWithWait(ctx, 1, o, original, time.Time{}, time.Minute)
				require.ErrorIs(t, err, ErrRelayNotSent)
				var notSent *RelayNotSentError
				require.ErrorAs(t, err, &notSent)
				require.Equal(t, choice, notSent.Control)
				require.Equal(t, "cancelled", step.Status)
				row, err := s.Turn(ctx, 1, o, step.TurnID)
				require.NoError(t, err)
				require.Equal(t, "cancelled", row.State)
				require.Empty(t, row.QuestionID)
				require.Zero(t, row.ConfirmedAt)
				resumed, err := s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
				require.NoError(t, err)
				require.Equal(t, "cancelled", resumed.Status)
			}
			require.Empty(t, f.questions, "pre-send control must not invoke native transport")
			ops, err := s.operations(ctx, 1, targetID)
			require.NoError(t, err)
			require.Zero(t, ops.Active, "cancelled pre-send turns release capacity")
			require.Zero(t, ops.Unknown)
			require.EqualValues(t, relayQuestionLimit, ops.Cancelled)
			var audits int64
			require.NoError(t, s.db.Model(&types.AuditLog{}).
				Where("scope_type=? AND action=?", "octo_relay", "octo.relay.cancelled").Count(&audits).Error)
			require.EqualValues(t, relayQuestionLimit, audits)

			f.notSent = nil
			f.inputs["after-release"] = f.inputs["original"]
			next, err := s.StartSingleRelayWithWait(ctx, 1, o, "after-release", time.Time{}, time.Minute)
			require.NoError(t, err)
			require.Equal(t, "waiting", next.Status)
			require.Len(t, f.questions, 1)
		})
	}
}

func TestSingleRelayPreSendContextProofCancelsInsteadOfUnknown(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			s, f, o := singleFixture(t)
			f.notSent = NewRelayNotSentCause(cause)
			step, err := s.StartSingleRelayWithWait(t.Context(), 1, o, "original", time.Time{}, time.Minute)
			require.ErrorIs(t, err, ErrRelayNotSent)
			require.ErrorIs(t, err, cause)
			var notSent *RelayNotSentError
			require.ErrorAs(t, err, &notSent)
			require.Equal(t, "cancelled", step.Status)
			row, lookupErr := s.Turn(t.Context(), 1, o, step.TurnID)
			require.NoError(t, lookupErr)
			require.Equal(t, "cancelled", row.State)
			require.Empty(t, row.QuestionID)
			ops, opsErr := s.operations(t.Context(), 1, f.grant.ids[0])
			require.NoError(t, opsErr)
			require.Zero(t, ops.Active)
			require.Zero(t, ops.Unknown)
			require.EqualValues(t, 1, ops.Cancelled)
			require.Empty(t, f.questions)
			var audits int64
			require.NoError(t, s.db.Model(&types.AuditLog{}).
				Where("scope_type=? AND action=?", "octo_relay", "octo.relay.cancelled").Count(&audits).Error)
			require.EqualValues(t, 1, audits)
		})
	}
}

func TestAskingCannotBeCancelledWithoutNotSentProof(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	target, err := s.Target(ctx, 1, f.grant.ids[0])
	require.NoError(t, err)
	turn, _, err := s.OpenRelayTurnWithWait(ctx, 1, target.ID, target.Revision, o, "proof-required", time.Time{}, time.Minute)
	require.NoError(t, err)
	require.NoError(t, s.Advance(ctx, 1, o, turn.ID, "asking", "", 0))
	require.ErrorIs(t, s.Advance(ctx, 1, o, turn.ID, "cancelled", "", 0), ErrRelayDenied)
	row, err := s.Turn(ctx, 1, o, turn.ID)
	require.NoError(t, err)
	require.Equal(t, "asking", row.State)
}

func TestSingleRelayStopsBeforeDelivery(t *testing.T) {
	for _, mode := range []string{"cancel", "source_removed", "revoke", "answer_denied", "wrong_user", "cross_tenant"} {
		t.Run(mode, func(t *testing.T) {
			s, f, o := singleFixture(t)
			ctx := t.Context()
			step, err := s.StartSingleRelay(ctx, 1, o, "original", time.Now().Add(time.Minute))
			require.NoError(t, err)
			f.finish("result")
			tenant := uint64(1)
			switch mode {
			case "cancel":
				require.NoError(t, s.Advance(ctx, 1, o, step.TurnID, "cancelled", "", 0))
			case "source_removed":
				f.onReplay = func() { delete(f.inputs, "original") }
			case "revoke":
				f.onReplay = func() { f.grant.ids = nil }
			case "answer_denied":
				f.reject = "answer"
			case "wrong_user":
				o.UserID = "another"
			case "cross_tenant":
				tenant = 2
			}
			for range 2 {
				step2, err := s.ResumeSingleRelay(ctx, tenant, o, step.TurnID)
				if mode == "cancel" {
					require.NoError(t, err)
					require.Equal(t, "cancelled", step2.Status)
				} else {
					require.Error(t, err)
				}
				require.Empty(t, f.deliveries)
			}
		})
	}
}

func TestSingleRelayAmbiguousSendNeverRetried(t *testing.T) {
	for _, mode := range []string{"ask", "answer"} {
		t.Run(mode, func(t *testing.T) {
			s, f, o := singleFixture(t)
			f.lose = mode
			ctx := t.Context()
			step, err := s.StartSingleRelay(ctx, 1, o, "original", time.Now().Add(time.Minute))
			require.NoError(t, err)
			if mode == "answer" {
				f.finish("answer")
				step, err = s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
				require.NoError(t, err)
			}
			require.Equal(t, "unknown", step.Status)
			s = restartSingle(t, s, f)
			recovered, err := s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
			require.NoError(t, err)
			require.Equal(t, "unknown", recovered.Status)
			require.Len(t, f.questions, 1)
			if mode == "answer" {
				require.Len(t, f.deliveries, 1)
			} else {
				require.Empty(t, f.deliveries)
			}
		})
	}
}

func TestSingleRelayRejectsUntrustedLabelAndStaleReceipt(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	target, err := s.Target(ctx, 1, f.grant.ids[0])
	require.NoError(t, err)
	rule := sampleRelayRule(o.ScopeID)
	rule.Name = "@everyone"
	view, err := s.saveRule(ctx, 1, target.ID, target.Revision, rule)
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(ctx, 1, target.ID, view.Revision, true))
	step, err := s.StartSingleRelay(ctx, 1, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	f.finish("result")
	_, err = s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, f.deliveries)
	require.NoError(t, s.Advance(ctx, 1, o, step.TurnID, "cancelled", "", 0))
	f.denied = o.UserID
	_, err = s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
	require.ErrorIs(t, err, ErrRelayDenied)
}

type singleLeadProbe struct {
	reviewedTransport
	review func(context.Context)
}

func (m *singleLeadProbe) LeadBatchReviewer() RelayAnswerReviewer { return m }
func (m *singleLeadProbe) ReviewRelayAnswer(ctx context.Context, sources []RelaySummarySource) (string, error) {
	m.review(ctx)
	return m.reviewedTransport.ReviewRelayAnswer(ctx, sources)
}

func TestRelaySingleLeadDeliveryOwnsFinalBudget(t *testing.T) {
	for _, mode := range []string{"delivered", "stop", "revoked", "restart"} {
		t.Run(mode, func(t *testing.T) {
			s, f, o := singleFixture(t)
			root := time.Now().Add(30 * time.Minute)
			ctx, cancel := context.WithDeadline(t.Context(), root)
			defer cancel()
			cutoff := time.Now().Add(15 * time.Second)
			first, err := s.StartSingleRelay(ctx, 1, o, "original", cutoff)
			require.NoError(t, err)
			f.finish("设置页选择同步。")
			if mode == "restart" {
				s = restartSingle(t, s, f)
			} else {
				s.auth = &singleLeadProbe{reviewedTransport{f}, func(c context.Context) {
					end, ok := c.Deadline()
					require.True(t, ok && end.Equal(root))
					row, err := s.Turn(c, 1, o, first.TurnID)
					require.NoError(t, err)
					require.Equal(t, "ready", row.State)
					require.Equal(t, cutoff.Unix(), row.Deadline)
					switch mode {
					case "stop":
						cancel()
					case "revoked":
						delete(f.inputs, "original")
					}
				}}
			}
			step, e := s.ResumeSingleRelay(ctx, 1, o, first.TurnID)
			if mode == "stop" || mode == "revoked" {
				require.Error(t, e)
				require.Empty(t, f.deliveries)
				row, e := s.Turn(t.Context(), 1, o, first.TurnID)
				require.NoError(t, e)
				require.NotEqual(t, "unknown", row.State, "synthesis failure must not poison turn as unknown")
			} else {
				require.NoError(t, e)
				require.Equal(t, "delivered", step.Status)
				require.Len(t, f.deliveries, 1)
			}
			_, _ = s.ResumeSingleRelay(t.Context(), 1, o, first.TurnID)
			require.Len(t, f.questions, 1)
			require.LessOrEqual(t, len(f.deliveries), 1)
		})
	}
}

type failingLeadReviewer struct {
	*singleTransport
	err   error
	reply string
}

func (r *failingLeadReviewer) ReviewRelayAnswer(context.Context, []RelaySummarySource) (string, error) {
	return r.reply, r.err
}

func TestRelaySingleSynthesisFailurePreservesReadyTurn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		reply       string
		wantRevoked bool
	}{
		{"review_returns_denied", ErrRelayDenied, "", false},
		{"review_returns_empty", nil, "", false},
		{"review_returns_revoked", ErrRelayRevoked, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, o := singleFixture(t)
			ctx := t.Context()
			first, err := s.StartSingleRelay(ctx, 1, o, "original", time.Now().Add(time.Minute))
			require.NoError(t, err)
			f.finish("已核实的外部答复")
			s.auth = &failingLeadReviewer{singleTransport: f, err: tc.err, reply: tc.reply}
			_, err = s.ResumeSingleRelay(ctx, 1, o, first.TurnID)
			require.Error(t, err)
			if tc.wantRevoked {
				require.ErrorIs(t, err, ErrRelayRevoked)
			} else {
				require.ErrorIs(t, err, ErrSynthesisFailed)
				require.NotErrorIs(t, err, ErrRelayDenied)
			}
			row, err := s.Turn(ctx, 1, o, first.TurnID)
			require.NoError(t, err)
			require.Equal(t, "ready", row.State, "synthesis failure must preserve ready turn")
			require.Empty(t, f.deliveries)
		})
	}
}
