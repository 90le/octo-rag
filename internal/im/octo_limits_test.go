package im

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestReadOctoMaxAttachmentMB(t *testing.T) {
	mb, err := ReadOctoMaxAttachmentMB(nil)
	require.NoError(t, err)
	require.Equal(t, types.DefaultIMAttachmentMB, mb)

	mb, err = ReadOctoMaxAttachmentMB(map[string]interface{}{})
	require.NoError(t, err)
	require.Equal(t, 20, mb)

	for _, valid := range []interface{}{1, 20, 50, 100, float64(1), float64(75), int64(100)} {
		mb, err = ReadOctoMaxAttachmentMB(map[string]interface{}{"max_attachment_mb": valid})
		require.NoError(t, err, "value=%v", valid)
		require.GreaterOrEqual(t, mb, 1)
		require.LessOrEqual(t, mb, 100)
	}

	for _, invalid := range []interface{}{0, -1, 101, float64(0), float64(20.5), math.NaN(), math.Inf(1), "20", true} {
		_, err = ReadOctoMaxAttachmentMB(map[string]interface{}{"max_attachment_mb": invalid})
		require.Error(t, err, "value=%v", invalid)
	}
}

func TestOctoChannel_MaxAttachmentMB_ValidateSummarizeAndRuntimeEquality(t *testing.T) {
	makeChannel := func(extra map[string]any) IMChannel {
		creds := map[string]any{
			"account_id": "acc-1",
			"bot_uid":    "bot-1",
		}
		for k, v := range extra {
			creds[k] = v
		}
		raw, err := json.Marshal(creds)
		require.NoError(t, err)
		return IMChannel{
			Platform:    "octo",
			Mode:        "websocket",
			SessionMode: string(SessionModeUser),
			Credentials: Credentials(raw),
		}
	}

	ch := makeChannel(map[string]any{"max_attachment_mb": 50})
	require.NoError(t, ch.validateSessionMode())

	bad := makeChannel(map[string]any{"max_attachment_mb": 101})
	require.Error(t, bad.validateSessionMode())

	summaries := SummarizeIMChannelsForRole([]IMChannel{ch}, types.TenantRoleAdmin)
	require.Len(t, summaries, 1)
	require.Equal(t, 50, summaries[0].PublicConfig["max_attachment_mb"])

	defaultCh := makeChannel(nil)
	summariesDefault := SummarizeIMChannelsForRole([]IMChannel{defaultCh}, types.TenantRoleAdmin)
	require.Equal(t, 20, summariesDefault[0].PublicConfig["max_attachment_mb"])

	// Changing max_attachment_mb must not trigger a WebSocket transport reconnect.
	require.True(t, equalChannelRuntimeCredentials("octo", defaultCh.Credentials, ch.Credentials))
}

func TestExecutionScope_MaxAttachmentBytesAndDynamicBudget(t *testing.T) {
	s1 := &ExecutionScope{
		AccountID:        "acc-1",
		ScopeID:          "scope-1",
		KnowledgeBaseIDs: []string{"kb-1"},
		Revision:         "rev-1",
	}
	s2 := &ExecutionScope{
		AccountID:          "acc-1",
		ScopeID:            "scope-1",
		KnowledgeBaseIDs:   []string{"kb-1"},
		Revision:           "rev-1",
		MaxAttachmentBytes: 50 << 20,
	}
	require.Equal(t, int64(sandbox.IMMaxAttachmentBytes), s1.EffectiveMaxAttachmentBytes())
	require.Equal(t, int64(50)<<20, s2.EffectiveMaxAttachmentBytes())
	require.Equal(t, scopeFingerprint(s1), scopeFingerprint(s2))

	// With 50 MiB single limit, batch total scales to 100 MiB (2 * 50 MiB).
	ctx50 := types.WithIMAttachmentLimit(context.Background(), 50<<20)
	require.Equal(t, int64(100)<<20, effectiveIMAttachmentBatchBytes(ctx50))

	stage := &imProjectOutputStage{
		maxAttachBytes: effectiveIMAttachmentBytes(ctx50),
		maxBatchBytes:  effectiveIMAttachmentBatchBytes(ctx50),
	}
	big30 := make([]byte, 30<<20)
	require.NoError(t, stage.addWorkspace(false, nil, "report.pdf", "", big30))
	skipped := stage.budgetDelivery(nil, []appservice.StagedIMArtifact{
		{FileName: "extra.pdf", FileSize: 40 << 20, Data: make([]byte, 40<<20)},
	})
	require.Empty(t, skipped)
	require.Len(t, stage.sandbox, 2)

	// With 10 MiB single limit, batch total stays at min floor 40 MiB and rejects 12 MiB files.
	ctx10 := types.WithIMAttachmentLimit(context.Background(), 10<<20)
	require.Equal(t, int64(40)<<20, effectiveIMAttachmentBatchBytes(ctx10))
	notice := workspaceLimitNoticeWithLimit(12<<20, effectiveIMAttachmentBytes(ctx10), "sess-9")
	require.Contains(t, notice, "12.0 MiB")
	require.Contains(t, notice, "10 MiB")
	require.NotContains(t, notice, "20 MiB")
}
