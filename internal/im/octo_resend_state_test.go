package im

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type retryProbe struct {
	*resendTestAdapter
	failure error
	failAt  int
}

func (a *retryProbe) SendGeneratedFile(ctx context.Context, in *IncomingMessage, name string, data []byte, mime string) error {
	if a.failure != nil && len(a.sent) == a.failAt {
		err := a.failure
		a.failure = nil
		return err
	}
	return a.resendTestAdapter.SendGeneratedFile(ctx, in, name, data, mime)
}

func TestOctoResendDurableUnknown(t *testing.T) {
	for _, single := range []bool{false, true} {
		t.Run(map[bool]string{true: "single", false: "batch"}[single], func(t *testing.T) {
			var f *resendFixture
			cmd, again, confirm, index := "/send all", "/send 2", "确认重发文件 2", 1
			if single {
				f = newResendFixture(t)
				f.save(t, false)
				cmd, again, confirm, index = "文件发我？", "重发文件", "确认重发文件", 0
			} else {
				f = newSelectionFixture(t, false)
			}
			a := &retryProbe{resendTestAdapter: f.transport, failure: context.DeadlineExceeded, failAt: index}
			f.service.channels["channel"].Adapter = a
			send := func(text string) string {
				req := f.admit(t, "owner", "group", text, "1")
				f.service.executeQARequest(req)
				return f.reply(t, req.msg)
			}
			require.Contains(t, send(cmd), "待核实")
			require.Contains(t, send(again), "确认重发")
			require.Contains(t, send("/send all"), "待核实")
			require.Len(t, a.sent, index)
			require.Contains(t, send(confirm), "已重新发送")
			require.Len(t, a.sent, index+1)
		})
	}
}

func TestOctoResendPartialBatch(t *testing.T) {
	f := newSelectionFixture(t, false)
	a := &retryProbe{resendTestAdapter: f.transport, failure: teamFileFailure{}, failAt: 1}
	f.service.channels["channel"].Adapter = a
	for range 2 {
		req := f.admit(t, "owner", "group", "/send all", "1")
		f.service.executeQARequest(req)
	}
	require.Equal(t, [][]byte{f.data, []byte("second")}, a.sent)
}

func TestOctoResendReservation(t *testing.T) {
	f := newSelectionFixture(t, false)
	a := f.admit(t, "owner", "group", "/send 1", "1")
	b := f.admit(t, "owner", "group", "/send 1", "1")
	item, err := a.octoBinding.findOutput(a.ctx, "octo:bot:1")
	require.NoError(t, err)
	stale := item
	require.NoError(t, a.octoBinding.changeResend(a.ctx, &item, 0, ""))
	require.Error(t, b.octoBinding.changeResend(b.ctx, &stale, 0, ""))
	require.Error(t, b.octoBinding.changeResend(b.ctx, &item, 0, ""))
	require.NoError(t, a.octoBinding.changeResend(a.ctx, &item, 0, "sent"))
	require.Error(t, a.octoBinding.changeResend(a.ctx, &item, 0, ""))
	require.Error(t, b.octoBinding.changeResend(b.ctx, &stale, 0, ""))
	require.Empty(t, f.transport.sent)
}

func TestOctoResendSavedAndExpiring(t *testing.T) {
	t.Setenv("OCTO_RAG_ARTIFACT_EXPIRY_NOTICE_DAYS", "2")
	t.Setenv("OCTO_RAG_ARTIFACT_RETENTION_DAYS", "30")
	files := types.MessageArtifacts{makeTestArtifact("sample.md", []byte("text"))}
	listing := originalArtifactList(files, time.Now().Add(48*time.Hour).Unix(), false, "saved")
	require.Contains(t, listing, "即将到期")
	require.Contains(t, listing, "已保存未发送")
	require.NotContains(t, originalArtifactList(files, time.Now().Add(72*time.Hour).Unix(), false), "即将到期")
}

func TestOctoResendUnknownOverridesStaleSavedState(t *testing.T) {
	p := outputPointer{Hashes: []string{"hash"}, States: []string{"saved"}, Uncertain: true}
	require.Equal(t, []string{"unknown"}, p.deliveryStates())
}
