package octo

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/stretchr/testify/require"
)

func TestOriginalArtifactInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, target := range []struct {
		channel string
		kind    byte
	}{
		{"user", 1}, {"group", 2}, {"group____7", 5},
	} {
		t.Run(target.channel, func(t *testing.T) {
			a, _ := durableAdapter(t)
			live := &im.ExecutionScope{
				AccountID: "account", ScopeID: "room", Revision: "r",
				KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
			}
			if target.kind == 1 {
				live.ScopeID = "dm:user"
			}
			a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
				return live, nil
			}
			normalize := func(id, payload string) *im.IncomingMessage {
				msg, err := a.Normalize(&wire.Message{
					ID: id, Sender: "user", Channel: target.channel, ChannelType: target.kind,
					Payload: json.RawMessage(payload),
				})
				require.NoError(t, err)
				require.NotNil(t, msg)
				return msg
			}
			source := normalize("11", `{"type":1,"content":"请发报告","mention":{"uids":["bot"]}}`)
			input, err := json.Marshal(source)
			require.NoError(t, err)
			row := &Inbox{
				ChannelID: a.channelID, TenantID: a.tenantID, MessageID: source.MessageID,
				Input: string(input), State: "failed", Authority: encodeAuthority(live),
			}
			require.NoError(t, a.db.Create(row).Error)
			question := normalize("12", `{"type":1,"content":"重发","mention":{"uids":["bot"]},"reply":{"message_id":"11","from_uid":"user"}}`)
			file := normalize("13", `{"type":1,"content":"重发","mention":{"uids":["bot"]},"reply":{"message_id":"22","from_uid":"bot"}}`)
			check := func(msg *im.IncomingMessage, id string, allowed bool) {
				t.Helper()
				got, err := a.OriginalArtifactInput(ctx, msg, id)
				if allowed {
					require.NoError(t, err)
					require.Equal(t, "octo:bot:11", got)
					return
				}
				require.ErrorIs(t, err, im.ErrScopeDenied)
				require.Empty(t, got)
			}
			check(question, "11", true)
			check(question, "22", false)
			file.Quote.Content = "octo:bot:11"
			check(file, "22", false) // no receipt, including ordinary bot answers
			entry := &fileDeliveryEntry{
				TenantID: a.tenantID, ChannelID: a.channelID, SourceMessageID: source.MessageID,
				FileKey: "file", State: "unknown", PlatformMessageID: "22",
			}
			require.NoError(t, a.db.Create(entry).Error)
			check(file, "22", false)
			require.NoError(t, a.db.Model(entry).Update("state", "sent").Error)
			check(file, "22", true)
			other := *file
			other.UserID = "another"
			check(&other, "22", false)
			other = *file
			other.ThreadID = "another"
			check(&other, "22", false)
			a.tenantID++
			check(question, "11", false)
			check(file, "22", false)
			a.tenantID--
			a.channelID = "another"
			check(question, "11", false)
			check(file, "22", false)
			a.channelID = row.ChannelID
			live.AllowFileDelivery = false
			check(question, "11", false)
			live.AllowFileDelivery = true
			live.KnowledgeBaseIDs = []string{"different"}
			check(file, "22", false)
			live.KnowledgeBaseIDs = []string{"kb"}
			if target.kind == 5 {
				file.ChatID = "group____8"
				file.Extra["octo_channel_id"] = file.ChatID
				file.Extra["octo_subarea_id"] = "8"
				check(file, "22", false)
			}
			if target.kind == 2 {
				file.ChatID = "another"
				file.Extra["octo_channel_id"] = file.ChatID
				file.Extra["octo_group_id"] = file.ChatID
				check(file, "22", false)
			}
			entry.FileKey = "other"
			require.NoError(t, a.db.Create(entry).Error)
			check(file, "22", false)
			require.NoError(t, a.db.Model(row).Update("input", "{}").Error)
			check(question, "11", false)
		})
	}
}
