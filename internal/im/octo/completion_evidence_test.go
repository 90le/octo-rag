package octo

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func TestOctoCompletionEvidenceRetryRequiresLiveProof(t *testing.T) {
	a, m := durableAdapter(t)
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	row := Inbox{TenantID: a.tenantID, ChannelID: a.channelID, MessageID: m.MessageID, Input: string(raw), State: "processing"}
	require.NoError(t, a.db.Create(&row).Error)
	ctx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil }})
	send, err := a.preparePendingReply(ctx, m, row, "secret", "")
	require.NoError(t, err)
	require.True(t, send)
	var pending Inbox
	require.NoError(t, a.inboxQuery(ctx, m.MessageID).First(&pending).Error)
	require.Contains(t, pending.Input, completionProofKey)
	send, err = a.preparePendingReply(t.Context(), m, pending, "secret", "")
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.False(t, send)
	var final Inbox
	require.NoError(t, a.inboxQuery(ctx, m.MessageID).First(&final).Error)
	require.Equal(t, "failed", final.State)
	require.Empty(t, final.Reply)
}
