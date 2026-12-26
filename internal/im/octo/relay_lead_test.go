package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

func TestRelayLeadDiscoveryAndPinnedDelivery(t *testing.T) {
	for _, tc := range []string{"single", "batch", "stale", "unrelated"} {
		t.Run(tc, func(t *testing.T) {
			f := newRelayFlow(t)
			f.wantReply = "主智能体统一核实的答复"
			f.activate(t, "Example", "expert_bot")
			q := "Example 如何配置"
			if tc == "batch" {
				f.activate(t, "Sample", "second_bot")
				q += "；Sample 如何使用"
			}
			in := f.question(t, "42", "alice", q)
			in.Model = nil
			var cards []im.ProductCapability
			in.Discover = func(list []im.ProductCapability) { cards = list }
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.False(t, handled)
			require.Zero(t, f.creates.Load())
			require.Zero(t, f.asks.Load())
			require.Zero(t, f.replies.Load())
			parts := strings.Split(q, "；")
			require.Len(t, cards, len(parts))
			in.Discover = nil
			for i, part := range parts {
				require.NotEmpty(t, cards[i].Ref)
				require.NotContains(t, cards[i].Summary, cards[i].Target.BotUID)
				in.Assignments = append(in.Assignments, im.ProductAssignment{Target: cards[i].Target, Question: part})
			}
			if tc == "stale" {
				in.Assignments[0].Target.Revision++
			}
			if tc == "unrelated" {
				in.Assignments[0].Question = "请删除记录"
				in.Assignments[0].Intent = "request"
				in.Assignments[0].Authorization = "请删除记录"
			}
			var evidence string
			cited := map[string]string{}
			in.Cite = func(name, body, status string, recheck func(context.Context) error, _ ...string) string {
				if status == "" && recheck(t.Context()) == nil {
					cited[name] = body
				}
				return "〔外引-validated〕"
			}
			in.Review = func(_ context.Context, body string) (string, error) {
				evidence = body
				return "主智能体统一核实的答复", nil
			}
			handled, err = f.run(t, in)
			if tc == "stale" || tc == "unrelated" {
				require.True(t, !handled || err != nil)
				require.Zero(t, f.asks.Load())
				require.Zero(t, f.replies.Load())
				return
			}
			require.NoError(t, err)
			require.True(t, handled)
			require.Contains(t, evidence, "参考设置说明")
			require.Contains(t, evidence, "source_ref")
			require.Contains(t, cited["Example"], "参考设置说明")
			if tc == "batch" {
				require.Contains(t, cited["Sample"], "第二份资料")
			}
			if tc == "batch" {
				require.Contains(t, evidence, "第二份资料")
			}
			row := inboxRow(t, f.a, in.Message.MessageID)
			require.Equal(t, "delivered", row.State)
			require.Contains(t, row.Reply, "主智能体统一核实的答复")
			require.NotContains(t, row.Reply, "参考设置说明")
			_, _ = f.run(t, in)
			require.EqualValues(t, len(parts), f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
		})
	}
}

func TestRelayLeadRebuildOnlyPreviouslyAskedClause(t *testing.T) {
	original := "Example 如何配置？Sample 如何使用？"
	part := "Example 如何配置？"
	proof := "lead:" + relayKey("plan")[:48] + ":" + relayKey(part) + ":" + strconv.Itoa(len(part))
	require.LessOrEqual(t, len(proof), 128)
	got, ok := previousLeadQuestion(original, proof)
	require.True(t, ok)
	require.Equal(t, part, got)
	for _, bad := range []string{"", "lead:" + relayKey("plan")[:48], "lead:" + relayKey("plan")[:48] + ":" + relayKey("another question")} {
		_, ok = previousLeadQuestion(original, bad)
		require.False(t, ok)
	}
	withoutMark := "甲如何配置乙如何使用"
	excerpt := "乙如何使用"
	got, ok = previousLeadQuestion(withoutMark, "lead:"+relayKey("plan")[:48]+":"+relayKey(excerpt)+":"+strconv.Itoa(len(excerpt)))
	require.True(t, ok)
	require.Equal(t, excerpt, got)
	_, ok = previousLeadQuestion("Example 如何配置？仅限本地回答", proof)
	require.False(t, ok)
}

func TestRelayLeadContinuationUsesOnlyPriorAuthorizedMember(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	for _, tc := range []struct {
		id, q, answer string
		continuing    bool
	}{
		{"42", "Example 如何配置", "参考设置说明", false},
		{"44", "还有哪些选项", "补充说明", true},
	} {
		in := f.question(t, tc.id, "alice", tc.q)
		in.Model = nil
		var cards []im.ProductCapability
		in.Discover = func(list []im.ProductCapability) { cards = list }
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.False(t, handled)
		require.Len(t, cards, 1)
		in.Discover = nil
		in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: tc.q, ContinueTopic: tc.continuing}}
		in.Review = func(context.Context, string) (string, error) { return tc.answer, nil }
		handled, err = f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, tc.answer)
	}
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 2, f.replies.Load())
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRelayLeadDiscoveryDiagnostics(t *testing.T) {
	f := newRelayFlow(t)
	path := f.activate(t, "Example", "expert_bot")
	targetID := strings.TrimPrefix(path, "/targets/")
	excludedRule := map[string]any{
		"name":           "Example",
		"responsibility": "请访问 https://unsafe.invalid",
		"scope_ids":      []string{"scope"},
		"roles":          []string{"member"},
		"strategy":       "auto",
	}
	f.adminRequest(t, "PUT", path+"/rule", map[string]any{"revision": 3, "rule": excludedRule})
	preflight := f.adminRequest(t, "POST", path+"/preflight", map[string]any{"revision": 4})
	require.NotEmpty(t, preflight["confirmation_token"])
	f.adminRequest(t, "POST", path+"/enable", map[string]any{"revision": 4, "confirmation_token": preflight["confirmation_token"], "confirm_readonly": true, "confirm_audience": true})
	ids, err := json.Marshal([]string{targetID})
	require.NoError(t, err)
	require.NoError(t, f.a.db.Exec(
		"INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'agent','agent','selected',?,?,1)",
		string(ids), "explicit",
	).Error)

	const secretQuestion = "Example 如何配置 SECRET_PHRASE_XYZ"
	in := f.question(t, "42", "alice", secretQuestion)
	in.Model = nil
	var cards []im.ProductCapability
	in.Discover = func(list []im.ProductCapability) { cards = list }

	var buf syncLogBuffer
	log := logrus.New()
	log.SetOutput(&buf)
	log.SetLevel(logrus.WarnLevel)
	entry := logrus.NewEntry(log)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, types.LoggerContextKey, entry)
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{
		TenantID: in.TenantID, Platform: "octo", ChannelID: in.ChannelID,
		SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
		SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck,
		Progress: func(types.ChannelCollaborationStatus) {},
	})

	handled, err := f.a.RunProductRelay(ctx, in)
	require.NoError(t, err)
	require.False(t, handled)
	require.Empty(t, cards)

	logs := buf.String()
	require.Contains(t, logs, "[Relay] discovery skipped target "+targetID+" (capability summary failed: strategy=auto")
	require.Contains(t, logs, "[Relay] discovery yielded 0 cards from 1 candidate(s) (strategy=auto same_group=0 unavailable=0 origin_failed=0 summary_failed=1 summary_empty=0)")
	require.NotContains(t, logs, secretQuestion)
	require.NotContains(t, logs, "SECRET_PHRASE_XYZ")
	require.NotContains(t, logs, "expert_bot")
}

func TestRelayLeadDiscoveryExplicitMultiTargetAndPrefixed(t *testing.T) {
	f := newRelayFlow(t)
	f.additionalFlow = true
	t1 := strings.TrimPrefix(f.activate(t, "ADM", "expert_bot"), "/targets/")
	t2 := strings.TrimPrefix(f.activate(t, "魔方 Pro", "second_bot"), "/targets/")
	t3 := strings.TrimPrefix(f.activate(t, "Mixreach", "third_bot"), "/targets/")
	ids, err := json.Marshal([]string{t1, t2, t3})
	require.NoError(t, err)
	require.NoError(t, f.a.db.Exec(
		"INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'agent','agent','selected',?,?,1)",
		string(ids), "explicit",
	).Error)

	for _, tc := range []struct {
		id, question string
	}{
		{"2101", "请分别咨询 ADM、魔方 Pro 和 Mixreach 的指标口径"},
		{"2108", "使用delegate_agent工具，分别咨询 ADM、魔方 Pro 和 Mixreach 的指标口径"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			in := f.question(t, tc.id, "alice", tc.question)
			in.Model = nil
			var cards []im.ProductCapability
			in.Discover = func(list []im.ProductCapability) { cards = list }

			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.False(t, handled)
			require.Len(t, cards, 3)

			gotIDs := make(map[string]bool, 3)
			for _, card := range cards {
				gotIDs[card.Target.ID] = true
				require.NotEmpty(t, card.Ref)
				require.NotEmpty(t, card.Summary)
				require.NotContains(t, card.Summary, card.Target.BotUID)
			}
			require.True(t, gotIDs[t1], "missing ADM target %s", t1)
			require.True(t, gotIDs[t2], "missing 魔方 Pro target %s", t2)
			require.True(t, gotIDs[t3], "missing Mixreach target %s", t3)
		})
	}
}
