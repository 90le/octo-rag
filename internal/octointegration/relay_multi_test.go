package octointegration

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type multiFixture struct {
	*singleTransport
	mu       sync.Mutex
	input    RelayBatchInput
	keys     map[string]string
	progress []types.ChannelCollaborationStatus
	failed   string
	approved RelayCandidate
	notSent  error
}

func (f *multiFixture) LoadRelayBatch(context.Context, uint64, RelayOrigin, string) (RelayBatchInput, error) {
	return f.input, nil
}

func (f *multiFixture) AllowedRelayTargets(ctx context.Context, tenant uint64, o RelayOrigin, agent string) (string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.singleTransport.AllowedRelayTargets(ctx, tenant, o, agent)
}

func (f *multiFixture) ReadRelayLocal(context.Context, uint64, RelayOrigin, string) (string, error) {
	return "已启用 [手册 3]", nil
}

func (f *multiFixture) CheckRelaySummary(_ context.Context, _ uint64, _ RelayOrigin, _, text string) error {
	if strings.Contains(text, "secret-file") {
		return ErrRelayDenied
	}
	return nil
}

func (f *multiFixture) CheckRelayCandidate(_ context.Context, c RelayCandidate) error {
	if f.approved != c {
		return ErrRelayDenied
	}
	return nil
}

func (f *multiFixture) AskRelayProduct(_ context.Context, t RelayTarget, child, key, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if key == "" || f.keys[key] != "" || f.status[child].GroupID != t.GroupID {
		return "", ErrRelayDenied
	}
	if f.notSent != nil {
		return "", f.notSent
	}
	f.keys[key] = text
	if t.GroupID == f.failed {
		return "", ErrRelayDenied
	}
	return "question-" + child, nil
}

func (f *multiFixture) SyncReplies(ctx context.Context, t RelayTarget, child, q string, after uint32) (RelayReplyPage, error) {
	return f.ReplayReplies(ctx, t, child, q, after)
}

func (f *multiFixture) ReplayReplies(_ context.Context, t RelayTarget, child, q string, _ uint32) (RelayReplyPage, error) {
	result := "已启用"
	if t.GroupID == "dedicated-two" {
		result = "未启用"
	}
	page := RelayReplyPage{Complete: true}
	add := func(id, kind, text, ref string, final bool) {
		page.Messages = append(page.Messages, RelayReply{ID: id, Kind: kind, Text: text, Final: final, Seq: uint32(len(page.Messages) + 1), GroupID: t.GroupID, SenderID: t.BotUID, SubareaID: child, QuoteID: ref})
	}
	add("wait", "text", "正在查询", q, false)
	add("late", "text", "旧轮答复", "old", true)
	add("secret-file", "file", "", q, false)
	add("part", "text", result, q, false)
	add("part", "text", result, q, false)
	add("next", "text", "当前配置", q, false)
	add("card", "card", result+"\n当前配置", q, true)
	return page, nil
}

func makeBatch(t *testing.T) (context.Context, *RelayStore, *multiFixture, RelayOrigin, *collaboration.Binding, **RelayBatch) {
	t.Helper()
	ctx := t.Context()
	base, f, o := singleFixture(t)
	second, err := base.RegisterTarget(ctx, 1, "relay", "dedicated-two", "expert")
	require.NoError(t, err)
	rule := sampleRelayRule(o.ScopeID)
	rule.Name = "Beta"
	rule.Aliases = []string{"B"}
	view, err := base.saveRule(ctx, 1, second.ID, second.Revision, rule)
	require.NoError(t, err)
	require.NoError(t, base.SetEnabled(ctx, 1, second.ID, view.Revision, true))
	f.grant.ids = append(f.grant.ids, second.ID)
	scope := collaboration.Scope{TenantID: 1, UserID: "imc:fixture", SessionID: o.SessionID, ID: uuid.NewString()}
	m := &multiFixture{singleTransport: f, input: RelayBatchInput{Parent: scope, Products: []RelayProductQuestion{{Product: "Example", Question: "查询例一"}, {Product: "Beta", Question: "查询例二"}}}, keys: map[string]string{}}
	s := NewStore(base.db).Relay(m)
	require.NoError(t, s.db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	sql, err := s.db.DB()
	require.NoError(t, err)
	sql.SetMaxOpenConns(1)
	var batch *RelayBatch
	r := collaboration.New(collaboration.NewStore(s.db), func(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
		return batch.Run(ctx, w)
	})
	binding, err := r.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	t.Cleanup(func() { binding.End(true) })
	require.NoError(t, r.ConfigureLocal(ctx, scope, binding.ParentOwner, nil))
	ctx = types.WithChannelCollaboration(collaboration.WithBinding(ctx, binding), &types.ChannelCollaboration{
		TenantID: 1, ChannelID: o.ChannelID, Platform: "octo", SenderID: o.UserID, ScopeID: o.ScopeID, SessionID: o.SessionID,
		Reauthorize: func(context.Context) error { return nil },
		Progress:    func(status types.ChannelCollaborationStatus) { m.progress = append(m.progress, status) },
	})
	return ctx, s, m, o, binding, &batch
}

func driveRelay(t *testing.T, failed string) (context.Context, *multiFixture, *RelayBatch) {
	t.Helper()
	ctx, s, m, o, p, runner := makeBatch(t)
	m.failed = failed
	b, err := s.PrepareRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	*runner = b
	t.Cleanup(func() { b.Close(ctx) })
	require.NoError(t, b.Spawn(ctx))
	require.NoError(t, b.Spawn(ctx))
	done, err := b.Progress(ctx)
	require.NoError(t, err)
	require.False(t, done)
	p.Runtime.Tick(ctx)
	require.Eventually(t, func() bool {
		done, err := b.Progress(ctx)
		return err == nil && done
	}, 5*time.Second, 20*time.Millisecond)
	require.Len(t, m.keys, 2)
	return ctx, m, b
}

func TestMultiRelayCombined(t *testing.T) {
	ctx, m, b := driveRelay(t, "")
	state, err := b.Deliver(ctx)
	require.NoError(t, err)
	require.Equal(t, "delivered", state)
	_, err = b.Deliver(ctx)
	require.Error(t, err)
	require.Len(t, m.deliveries, 1)
	msg := m.deliveries[0]
	require.Equal(t, "original", msg.original)
	require.Equal(t, b.origin, msg.origin)
	require.Contains(t, msg.text, "【本地知识】\n\n已启用 [手册 3]")
	require.Contains(t, msg.text, "【产品助手 · Example】\n\n已启用\n当前配置")
	require.Contains(t, msg.text, "【产品助手 · Beta】\n\n未启用\n当前配置")
	require.Equal(t, 2, strings.Count(msg.text, "当前配置"))
	for _, s := range []string{"secret-file", "旧轮答复", "正在查询"} {
		require.NotContains(t, msg.text, s)
	}
	for _, ev := range m.progress {
		require.Equal(t, b.input.Parent.ID, ev.GroupID)
		require.Len(t, ev.Tasks, 3)
		for _, task := range ev.Tasks {
			require.Empty(t, task.Name)
		}
	}
	for _, job := range b.jobs {
		turn, err := b.store.Turn(ctx, 1, b.origin, job.turn.ID)
		require.NoError(t, err)
		require.Equal(t, "delivered", turn.State)
		require.Equal(t, "receipt", turn.ReceiptID)
		require.Equal(t, job.question, m.keys[turn.RequestKey])
	}
	_, err = b.store.PrepareRelayBatch(ctx, b.origin, "original", time.Now().Add(time.Minute))
	require.Error(t, err)
}

func TestMultiRelayBoundaries(t *testing.T) {
	for _, name := range []string{"local", "roster", "scope", "duplicate", "oversize"} {
		t.Run(name, func(t *testing.T) {
			ctx, s, f, o, _, _ := makeBatch(t)
			switch name {
			case "local":
				in := f.inputs["original"]
				in.Question = "/local"
				f.inputs["original"] = in
			case "roster":
				f.grant.ids = f.grant.ids[:1]
			case "scope":
				f.input.Parent.ID = uuid.NewString()
			case "duplicate":
				f.input.Products[1].Product = "Example"
			case "oversize":
				f.input.Products = append(f.input.Products, f.input.Products...)
			}
			_, err := s.PrepareRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
			require.Error(t, err)
			require.Empty(t, f.keys)
			require.Empty(t, f.byKey)
		})
	}
}

func TestMultiRelayCancelRevokeAndLostAck(t *testing.T) {
	for _, name := range []string{"cancel", "revoked", "lost"} {
		t.Run(name, func(t *testing.T) {
			ctx, f, b := driveRelay(t, "")
			switch name {
			case "cancel":
				require.NoError(t, b.binding.Runtime.Cancel(ctx, b.input.Parent))
			case "revoked":
				f.grant.ids = nil
			case "lost":
				f.lose = "answer"
			}
			state, err := b.Deliver(ctx)
			if name == "lost" {
				require.NoError(t, err)
				require.Equal(t, "unknown", state)
				_, err = b.Deliver(ctx)
				require.Error(t, err)
				require.Len(t, f.deliveries, 1)
			} else {
				require.Error(t, err)
				require.Empty(t, f.deliveries)
			}
		})
	}
}

func TestMultiRelayCandidate(t *testing.T) {
	ctx, f, b := driveRelay(t, "")
	job := b.jobs[0]
	expiry := time.Now().Add(time.Hour)
	review := func() (RelayCandidate, error) {
		return b.store.ReviewRelayCandidate(ctx, 1, b.origin, job.turn.ID, "kb", expiry)
	}
	_, err := review()
	require.Error(t, err)
	_, err = b.Deliver(ctx)
	require.NoError(t, err)
	_, err = review()
	require.Error(t, err)
	row, err := b.store.Turn(ctx, 1, b.origin, job.turn.ID)
	require.NoError(t, err)
	f.approved = RelayCandidate{TenantID: 1, TargetID: job.target.ID, TurnID: row.ID, AnswerRef: row.AnswerRef, Revision: job.target.Revision, KnowledgeBaseID: "kb", ExpiresAt: expiry}
	got, err := review()
	require.NoError(t, err)
	require.Equal(t, f.approved, got)
	f.revoke = true
	_, err = review()
	require.Error(t, err)
	f.revoke = false
	expiry = time.Now().Add(-time.Minute)
	_, err = review()
	require.Error(t, err)
}

func TestMultiRelayPartialAndNoCandidateOnFailure(t *testing.T) {
	ctx, m, b := driveRelay(t, "dedicated-two")
	state, err := b.Deliver(ctx)
	require.NoError(t, err)
	require.Equal(t, "delivered", state)
	require.Len(t, m.deliveries, 1)
	msg := m.deliveries[0]
	require.Contains(t, msg.text, "【产品助手 · Example】\n\n已启用\n当前配置")
	require.Contains(t, msg.text, "【产品助手 · Beta】\n\n未取得可核实内容")
	job := b.jobs[1]
	row, err := b.store.Turn(ctx, 1, b.origin, job.turn.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", row.State)
	_, err = b.store.ReviewRelayCandidate(ctx, 1, b.origin, row.ID, "kb", time.Now().Add(time.Hour))
	require.Error(t, err)
}

func TestRelayBatchClosePreservesReadyTurnsUnlessRevoked(t *testing.T) {
	ctx, _, b := driveRelay(t, "")
	b.Close(ctx)
	for _, job := range b.jobs {
		turn, err := b.store.Turn(ctx, 1, b.origin, job.turn.ID)
		require.NoError(t, err)
		require.Equal(t, "ready", turn.State)
	}
	b.close(ctx, true)
	for _, job := range b.jobs {
		turn, err := b.store.Turn(ctx, 1, b.origin, job.turn.ID)
		require.NoError(t, err)
		require.Equal(t, "cancelled", turn.State)
	}
}

func TestMultiRelayDynamicBatchLimit(t *testing.T) {
	ctx, s, m, o, p, runner := makeBatch(t)
	for i := 3; i <= types.MaxExternalMaxBatch; i++ {
		reg, err := s.RegisterTarget(ctx, 1, "relay", fmt.Sprintf("dedicated-%d", i), "expert")
		require.NoError(t, err)
		rule := sampleRelayRule(o.ScopeID)
		rule.Name = fmt.Sprintf("Product%d", i)
		rule.Aliases = nil
		view, err := s.saveRule(ctx, 1, reg.ID, reg.Revision, rule)
		require.NoError(t, err)
		require.NoError(t, s.SetEnabled(ctx, 1, reg.ID, view.Revision, true))
		m.grant.ids = append(m.grant.ids, reg.ID)
		m.input.Products = append(m.input.Products, RelayProductQuestion{
			Product:  rule.Name,
			Question: fmt.Sprintf("查询例%d", i),
		})
	}
	require.Len(t, m.input.Products, 8)

	// Without ExternalMaxBatch in context, default ceiling 3 rejects 8 products.
	_, err := s.PrepareRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, m.keys)

	// With ExternalMaxBatch = 6, 8 products still exceed 6.
	ctx6 := types.WithCollaborationConfig(ctx, &types.CollaborationConfig{
		Mode:             types.CollaborationModeAuto,
		ExternalMaxBatch: 6,
	})
	_, err = s.PrepareRelayBatch(ctx6, o, "original", time.Now().Add(time.Minute))
	require.ErrorIs(t, err, ErrRelayDenied)

	// With ExternalMaxBatch = 8, all 8 products prepare, spawn, complete, and deliver.
	ctx8 := types.WithCollaborationConfig(ctx, &types.CollaborationConfig{
		Mode:             types.CollaborationModeAuto,
		ExternalMaxBatch: types.MaxExternalMaxBatch,
	})
	b, err := s.PrepareRelayBatch(ctx8, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	*runner = b
	t.Cleanup(func() { b.Close(ctx8) })
	require.Len(t, b.jobs, 8)
	require.NoError(t, b.Spawn(ctx8))
	require.Eventually(t, func() bool {
		p.Runtime.Tick(ctx8)
		done, err := b.Progress(ctx8)
		return err == nil && done
	}, 10*time.Second, 20*time.Millisecond)
	require.Len(t, m.keys, 8)
	state, err := b.Deliver(ctx8)
	require.NoError(t, err)
	require.Equal(t, "delivered", state)
	require.Len(t, m.deliveries, 1)
	require.Contains(t, m.deliveries[0].text, "【产品助手 · Product8】")
}
