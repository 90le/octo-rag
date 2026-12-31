package octo

import (
	"encoding/json"
	"testing"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestNativeRelayAttachmentIdentity(t *testing.T) {
	t.Parallel()
	target := oi.RelayTarget{GroupID: "group", BotUID: "expert_bot"}
	var entry syncedGroupMessage
	require.NoError(t, json.Unmarshal([]byte(`{"message_id":501,"message_seq":2,"from_uid":"expert_bot","channel_type":5,"payload":{"type":8,"name":"report.pdf","url":"/test/private.pdf","size":19,"reply":{"message_id":500}}}`), &entry))
	m, err := decodeRelayMessage(entry)
	require.NoError(t, err)
	event := nativeRelayReply(target, testRelayChild, "500", m, false)
	require.Equal(t, "file", event.Kind)
	require.Equal(t, "report.pdf", event.FileName)
	require.EqualValues(t, 19, event.FileSize)
	require.NotEmpty(t, event.FileProof)
	require.True(t, settleBody([]oi.RelayReply{event}, 1))
	raw, err := json.Marshal(event)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private.pdf")
	m.fileURL += "?changed=1"
	require.NotEqual(t, event.FileProof, nativeRelayReply(target, testRelayChild, "500", m, false).FileProof)
	m.fileURL = "https://example.invalid/private.pdf"
	require.Empty(t, nativeRelayReply(target, testRelayChild, "500", m, false).FileProof)
	m.fileURL = "/test/private.pdf"
	m.SenderID = "other_bot"
	require.Empty(t, nativeRelayReply(target, testRelayChild, "500", m, false).FileProof)
}
