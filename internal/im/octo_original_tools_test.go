package im

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func listNativeOriginals(ctx context.Context, t *testing.T) ([]types.Tool, octobusiness.SessionArtifactResult) {
	t.Helper()
	tools := octobusiness.SessionArtifactTools(ctx)
	require.Len(t, tools, 2)
	require.Equal(t, "list_session_artifacts", tools[0].Name())
	require.Equal(t, "deliver_artifact", tools[1].Name())
	result, err := tools[0].Execute(ctx, json.RawMessage("{}"))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	var projection octobusiness.SessionArtifactResult
	require.NoError(t, json.Unmarshal([]byte(result.Output), &projection))
	require.NotContains(t, result.Output, "octo:")
	require.NotContains(t, result.Output, "sandbox:")
	require.NotContains(t, result.Output, "正文-")
	return tools, projection
}

func originalSelectionArgs(t *testing.T, token string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"selection": token})
	require.NoError(t, err)
	return raw
}

func TestOctoSessionArtifactToolsSelectedOriginal(t *testing.T) {
	f := newResendFixture(t)
	f.save(t, false) // An older completed batch does not hide the pending originals.
	item := f.saveDrafts(t, 2, 1, "")
	req := f.admit(t, "owner", "group", "请把刚才那三份中的第二份发来", "")
	ctx := f.service.businessContext(req.ctx, req, req.scope)
	tools, listed := listNativeOriginals(ctx, t)
	require.NotEmpty(t, listed.Selection)
	require.Equal(t, item.Expires, listed.ExpiresAt)
	require.LessOrEqual(t, listed.SelectionUntil, item.Expires)
	require.Len(t, listed.Files, 3)
	require.Equal(t, "draft1.txt", listed.Files[1].Name)
	require.Equal(t, "saved", listed.Files[1].State)
	require.Zero(t, f.files.reads)
	require.Empty(t, f.transport.sent)
	for _, input := range []string{`{"selection":"guess"}`, `{"path":"draft0.txt"}`, `{"recipient":"other"}`, `{"body":"new"}`, `{"selection":""}`, `null`} {
		for _, tool := range tools {
			result, err := tool.Execute(ctx, json.RawMessage(input))
			require.NoError(t, err)
			require.False(t, result.Success)
		}
	}
	require.Zero(t, f.files.reads)
	args := originalSelectionArgs(t, listed.Selection)
	result, err := tools[1].Execute(ctx, args)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	var receipt octobusiness.SessionArtifactResult
	require.NoError(t, json.Unmarshal([]byte(result.Output), &receipt))
	require.Len(t, receipt.Files, 3)
	require.Empty(t, receipt.Selection)
	require.True(t, receipt.Accepted)
	require.Equal(t, "saved", receipt.Files[0].State)
	require.Equal(t, "sent", receipt.Files[1].State)
	require.Equal(t, "saved", receipt.Files[2].State)
	replay, err := tools[1].Execute(ctx, args)
	require.NoError(t, err)
	require.False(t, replay.Success)
	require.Equal(t, [][]byte{f.files.files["draft1.txt"]}, f.transport.sent)
	require.Equal(t, []string{req.msg.MessageID + "/draft1.txt"}, f.transport.target)
}

func TestOctoSessionArtifactToolsNoSendIntent(t *testing.T) {
	f := newResendFixture(t)
	f.saveDrafts(t, 1, 0, "")
	for _, text := range []string{"查看文件", "只看清单，先不要发我", "文件没收到", "不要把上一轮的文件发给我", "修改后把文件发给我", "怎样重发文件？", "请把上次0个文件发给我", "把之前一一份文件发给我", "把之前三份文件发我"} {
		req := f.admit(t, "owner", "group", text, "")
		ctx := f.service.businessContext(req.ctx, req, req.scope)
		tools, listed := listNativeOriginals(ctx, t)
		require.Empty(t, listed.Selection, text)
		result, err := tools[1].Execute(ctx, originalSelectionArgs(t, "forged"))
		require.NoError(t, err)
		require.False(t, result.Success)
	}
	require.Empty(t, f.transport.sent)
	require.Zero(t, f.files.reads)
}

func TestOctoSessionArtifactToolsRecheck(t *testing.T) {
	for _, scenario := range []string{"stopped", "revoked", "changed", "deleted", "closed", "different-turn", "different-tenant", "new-selection", "revoked-on-read", "quote-changed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newResendFixture(t)
			f.save(t, false)
			req := f.admit(t, "owner", "group", "把上次的文件发给我", "1")
			ctx := f.service.businessContext(req.ctx, req, req.scope)
			tools, listed := listNativeOriginals(ctx, t)
			require.NotEmpty(t, listed.Selection)
			switch scenario {
			case "stopped":
				req.cancel()
			case "revoked":
				f.adapter.revoked.Store(true)
			case "changed":
				f.files.files["report.pdf"] = []byte{0, 1, 2, 3, 254}
			case "deleted":
				now := time.Now()
				f.messages.saved.Artifacts[0].DeletedAt = &now
			case "closed":
				octobusiness.ClearDeliveredTextFiles(ctx)
			case "different-turn":
				next := f.admit(t, "owner", "group", "把上次的文件发给我", "1")
				ctx = f.service.businessContext(next.ctx, next, next.scope)
			case "different-tenant":
				p, _ := octobusiness.PrincipalFromContext(ctx)
				p.TenantID++
				ctx = octobusiness.WithPrincipal(ctx, p)
			case "new-selection":
				_, newer := listNativeOriginals(ctx, t)
				require.NotEqual(t, listed.Selection, newer.Selection)
			case "revoked-on-read":
				f.files.onRead = func() { f.adapter.revoked.Store(true) }
			case "quote-changed":
				req.msg.Quote = nil
			}
			result, err := tools[1].Execute(ctx, originalSelectionArgs(t, listed.Selection))
			require.NoError(t, err)
			require.False(t, result.Success)
			require.Empty(t, f.transport.sent)
		})
	}
}

func TestOctoSessionArtifactToolsFailClosed(t *testing.T) {
	for _, scenario := range []string{"other-owner", "other-room", "bad-quote", "disabled", "no-batches", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			f := newResendFixture(t)
			switch scenario {
			case "disabled":
				f.transport.allow = false
			case "no-batches":
				// No prior output batch saved in this session.
			default:
				f.save(t, scenario == "unknown")
			}
			user, room, quote := "owner", "group", "1"
			switch scenario {
			case "other-owner":
				user = "other"
			case "other-room":
				room = "subarea"
			case "bad-quote":
				quote = "99"
			case "no-batches":
				quote = ""
			}
			req := f.admit(t, user, room, "把上次的文件发给我", quote)
			ctx := f.service.businessContext(req.ctx, req, req.scope)
			tools := octobusiness.SessionArtifactTools(ctx)
			switch scenario {
			case "unknown":
				_, listed := listNativeOriginals(ctx, t)
				require.Empty(t, listed.Selection)
				require.Equal(t, "unknown", listed.Files[0].State)
			default:
				require.Empty(t, tools)
			}
			require.Empty(t, f.transport.sent)
			require.Zero(t, f.files.reads)
		})
	}
}

type originalOnlyTestAdapter struct {
	*resendTestAdapter
}

func (a *originalOnlyTestAdapter) AuthorizeExecution(ctx context.Context, ch *IMChannel, m *IncomingMessage) (*ExecutionScope, error) {
	scope, err := a.resendTestAdapter.AuthorizeExecution(ctx, ch, m)
	if err == nil {
		scope.AllowOriginalDelivery = true
		scope.OpenOriginals = "policy"
		scope.OriginalKnowledgeBaseIDs = []string{"kb"}
	}
	return scope, err
}

func TestOctoSessionArtifactToolsOriginalOnlyWithoutBatches(t *testing.T) {
	f := newResendFixture(t)
	adapter := &originalOnlyTestAdapter{resendTestAdapter: f.transport}
	f.service.channels["channel"].Adapter = adapter
	msg := f.input(t, "owner", "group", "把方案原件发我")
	base, err := f.adapter.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	live, err := adapter.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	require.NoError(t, f.service.db.Exec("UPDATE im_channel_sessions SET metadata=? WHERE id=? AND metadata=?",
		[]byte(sessionScopeMetadata(live)), "m-s-owner-group", []byte(sessionScopeMetadata(base))).Error)
	f.send(t, msg)
	require.Len(t, f.service.qaQueue.queue, 1)
	req := f.service.qaQueue.dequeue()
	t.Cleanup(req.cancel)
	ctx := types.WithIMOriginals(req.ctx, req.scope.OpenOriginals)
	ctx = types.WithKnowledgeOriginals(ctx, turnKnowledgeReader{binding: req.octoBinding})
	ctx = f.service.businessContext(ctx, req, req.scope)
	tools := octobusiness.SessionArtifactTools(ctx)
	require.Len(t, tools, 1)
	require.Equal(t, "deliver_artifact", tools[0].Name())
}

func TestOctoSessionArtifactToolsPartialRetry(t *testing.T) {
	f := newResendFixture(t)
	item := f.saveDrafts(t, 2, 1, "")
	a := &retryProbe{resendTestAdapter: f.transport, failure: teamFileFailure{}, failAt: 1}
	f.service.channels["channel"].Adapter = a
	f.service.executeQARequest(f.admit(t, "owner", "group", "现在发我吧", ""))
	require.Len(t, a.sent, 1)
	retry := f.admit(t, "owner", "group", "只重发失败件", "")
	f.service.executeQARequest(retry)
	require.Len(t, a.sent, 2)
	require.Contains(t, f.reply(t, retry.msg), "仍为暂存")
	remaining := f.admit(t, "owner", "group", "把未收的都发", "")
	partial, err := remaining.octoBinding.findOutput(remaining.ctx, item.Input)
	require.NoError(t, err)
	require.Equal(t, []string{"sent", "sent", "saved"}, partial.deliveryStates())
	f.service.executeQARequest(remaining)
	require.Len(t, a.sent, 3)
	for i, file := range f.messages.saved.Artifacts {
		require.Equal(t, f.files.files[file.URL], a.sent[i])
	}
}

func TestOctoSessionArtifactToolsSameName(t *testing.T) {
	f := newSelectionFixture(t, false)
	req := f.admit(t, "owner", "group", "把上次的两份文件都发给我", "1")
	ctx := f.service.businessContext(req.ctx, req, req.scope)
	_, listed := listNativeOriginals(ctx, t)
	require.Len(t, listed.Files, 2)
	require.Empty(t, listed.Selection)
	require.Empty(t, f.transport.sent)
	require.Zero(t, f.files.reads)
}

type selectedOriginalPort struct{ OctoIntegrationPort }

func (p selectedOriginalPort) CheckOpenOriginal(context.Context, uint64, string, string, string, string) (string, error) {
	return "approved", nil
}

func TestOctoOriginalBindingExcludesTenantPublic(t *testing.T) {
	for _, chat := range []string{"", "group"} {
		t.Run("chat-"+chat, func(t *testing.T) {
			f := newResendFixture(t)
			f.adapter.setKnowledgeBaseIDs([]string{"kb", "public"})
			adapter := &originalOnlyTestAdapter{resendTestAdapter: f.transport}
			f.service.channels["channel"].Adapter = adapter
			f.service.octoIntegration = selectedOriginalPort{f.service.integrationPort()}
			msg := f.input(t, "owner", chat, "query")
			live, err := adapter.AuthorizeExecution(t.Context(), nil, msg)
			require.NoError(t, err)
			require.NoError(t, f.service.db.Exec("UPDATE im_channel_sessions SET metadata=?", []byte(sessionScopeMetadata(live))).Error)
			f.send(t, msg)
			require.Len(t, f.service.qaQueue.queue, 1)
			req := f.service.qaQueue.dequeue()
			t.Cleanup(req.cancel)
			require.Equal(t, []string{"kb", "public"}, req.scope.KnowledgeBaseIDs)
			require.Equal(t, []string{"kb"}, req.scope.OriginalKnowledgeBaseIDs)
			digest, err := req.octoBinding.checkOpenOriginal(req.ctx, "kb", "doc", "resource")
			require.NoError(t, err)
			require.Equal(t, "approved", digest)
			_, err = req.octoBinding.checkOpenOriginal(req.ctx, "public", "doc", "resource")
			require.ErrorIs(t, err, ErrScopeDenied)
			require.False(t, types.IMOriginalScopeAllows(req.ctx, "public"))
			live.OriginalKnowledgeBaseIDs = []string{"public"}
			require.NotEqual(t, scopeFingerprint(req.scope), scopeFingerprint(live))
		})
	}
}
