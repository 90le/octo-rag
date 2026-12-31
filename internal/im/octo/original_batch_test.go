package octo

import (
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOriginalBatchScopeAndIntent(t *testing.T) {
	t.Parallel()
	b := types.OriginalBatch{KnowledgeBaseID: "kb", Folder: "batch"}
	for _, question := range []string{
		"请把 batch 目录的所有原件按类别打包发到本群，但不要发送",
		"只保存不发送", "请发到内部群[bad/id]", "先不要发送", "请把 [other] batch 目录的所有原件发来",
	} {
		_, ok := parseBatchOrder(question, b, false)
		require.False(t, ok, question)
	}
	_, ok := parseBatchOrder("帮我发一下", types.OriginalBatch{}, false)
	require.False(t, ok)
	for _, question := range []string{"请把 batch 目录的所有原件按类别逐件发到本群", "把刚才那个目录里的文件发我看看", "发下这些资料"} {
		order, ok := parseBatchOrder(question, b, false)
		require.True(t, ok, question)
		require.True(t, order.partial)
		require.False(t, order.target.direct || order.resume)
	}
	for _, question := range []string{"补发 ZIP", "继续发压缩包", "重发打包文件"} {
		order, ok := parseBatchOrder(question, b, true)
		require.True(t, ok)
		require.True(t, order.resume)
		require.False(t, order.partial)
	}
	order, ok := parseBatchOrder("请把 batch 目录的所有原件按类别打包只私发给我", b, false)
	require.True(t, ok)
	require.True(t, order.target.direct)
	require.False(t, order.partial)
	order, ok = parseBatchOrder("请继续把 [kb] batch 目录的所有原件按类别逐件发到本子区，允许部分交付", b, false)
	require.True(t, ok)
	require.Equal(t, "kb", order.kb)
	require.True(t, order.partial && order.resume)
	require.Equal(t, "5", order.target.channelKind)
}

func TestOriginalBatchFrozenSourceAndNames(t *testing.T) {
	t.Parallel()
	var entries []types.OriginalBatchEntry
	for _, doc := range []struct{ id, hash, version string }{{"d1", "a", "v1"}, {"d2", "b", "v2"}, {"d3", "b", "v2"}} {
		entries = append(entries, types.OriginalBatchEntry{Folder: "batch/category", Handle: doc.id, Ref: types.KnowledgeOriginalRef{
			KnowledgeBaseID: "kb", KnowledgeID: doc.id, Name: "same.md", Size: 7, Kind: "original", Version: doc.version, ResourceID: doc.id, SHA256: doc.hash, SourceSHA256: doc.hash,
		}})
	}
	makeItems := func() []batchEntry {
		items, _, err := makeBatchEntries(types.OriginalBatch{KnowledgeBaseID: "kb", Folder: "batch", Entries: entries})
		require.NoError(t, err)
		return items
	}
	items := makeItems()
	require.Len(t, items, 3)
	require.NotEqual(t, items[0].Path, items[1].Path)
	require.Equal(t, items[1].Path, items[2].Path)
	require.NotEqual(t, items[1].Source, items[2].Source)
	require.Contains(t, items[0].Path, "v1")
	require.Contains(t, items[1].Path, "v2")
	slices.Reverse(entries)
	require.Equal(t, items, makeItems())
	original := batchManifest{Audience: "verified", Items: items, Partial: true}
	changed := slices.Clone(items)
	changed[0].Source = "other-revision"
	changed[1].Version = "v3"
	changed[2].Path = "new-name"
	changed = append(changed, batchEntry{KnowledgeID: "d4"})
	attempt := batchTransfer{list: batchManifest{Audience: "verified", Items: changed, Partial: true}}
	require.NoError(t, attempt.intersect(original))
	require.Equal(t, 2, attempt.list.Omitted)
	require.Equal(t, items[2:], attempt.list.Items)
	original.Partial = false
	attempt.list.Partial = false
	require.Error(t, attempt.intersect(original))
	attempt.list.Audience = "other"
	require.Error(t, attempt.intersect(original))
	_, err := attempt.archive(t.Context(), []batchEntry{{Size: maxGeneratedFileBytes + 1}})
	require.ErrorIs(t, err, io.ErrShortBuffer)
}

func TestOriginalBatchReceiptReplayAndHandoff(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	db := a.db
	ddl, err := os.ReadFile("../../../migrations/sqlite/000103_octo_original_batches.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	root := msg.MessageID
	active := func(id string) *batchTransfer {
		return &batchTransfer{
			row:  batchRow{TenantID: 1, ChannelID: "channel", SourceMessageID: id, RootMessageID: root, ActiveMessageID: id},
			list: batchManifest{KB: "kb", Folder: "batch", Audience: "room", Partial: true, Items: []batchEntry{{KnowledgeID: "a", SHA256: "hash"}}}, sent: map[string]bool{},
		}
	}
	ctx := t.Context()
	first := active(root)
	require.NoError(t, first.freeze(ctx, db))
	require.NoError(t, first.freeze(ctx, db))
	require.True(t, first.active(ctx, db))
	replace := active(root)
	replace.list.Items[0].SHA256 = "new"
	require.Error(t, replace.freeze(ctx, db))
	retry := active("next")
	require.Error(t, retry.freeze(ctx, db), "must not take over a running request")
	require.NoError(t, db.Create(&Inbox{TenantID: 1, ChannelID: "channel", MessageID: root, State: "delivered"}).Error)
	row := fileDeliveryEntry{TenantID: 1, ChannelID: "channel", SourceMessageID: root, FileKey: first.key("hash"), ClientMsgNo: "stable", ContentHash: "hash", State: "unknown"}
	require.NoError(t, db.Create(&row).Error)
	require.ErrorIs(t, retry.freeze(ctx, db), errBatchUncertain)
	require.True(t, first.active(ctx, db))
	require.NoError(t, db.Model(&row).Updates(map[string]any{"state": "sent", "platform_message_id": "251"}).Error)
	require.NoError(t, retry.freeze(ctx, db))
	require.True(t, retry.sent[row.FileKey])
	require.False(t, first.active(ctx, db))
	require.True(t, retry.active(ctx, db))
	require.Error(t, active("other").freeze(ctx, db))
}

func TestOriginalBatchDeviceAndLength(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"CON", "Nul.txt", "conin$", "com1", "LPT¹", "PrN.abc", "AUX"} {
		name, err := batchDisplayPath(s, "NUL.md", "v1", 1)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(name, "_"), name)
	}
	_, err := batchDisplayPath("目录", strings.Repeat("档", 82)+".md", "v1", 1)
	require.Error(t, err)
}

func TestOriginalBatchRevokedCanonicalAndCompetingRetries(t *testing.T) {
	t.Parallel()
	for _, sent := range []bool{false, true} {
		label := "pending"
		if sent {
			label = "already-sent"
		}
		t.Run(label, func(t *testing.T) {
			a, msg := durableAdapter(t)
			ddl, err := os.ReadFile("../../../migrations/sqlite/000103_octo_original_batches.up.sql")
			require.NoError(t, err)
			require.NoError(t, a.db.Exec(string(ddl)).Error)
			root := msg.MessageID
			original := batchEntry{KnowledgeID: "one", SHA256: "equal", Category: "revoked", Folder: "batch/revoked", Name: "secret.md", Version: "secret", Path: "revoked/001-secret-secret.md"}
			other := batchEntry{KnowledgeID: "two", SHA256: "equal", Category: "safe", Folder: "batch/safe", Name: "public.md", Version: "v2", Path: original.Path}
			makeTransfer := func(id string, entries ...batchEntry) *batchTransfer {
				return &batchTransfer{row: batchRow{TenantID: 1, ChannelID: "channel", SourceMessageID: id, RootMessageID: root, ActiveMessageID: id}, list: batchManifest{Partial: true, Audience: "room", KB: "kb", Folder: "batch", Items: entries}, sent: map[string]bool{}}
			}
			first := makeTransfer(root, original, other)
			ctx := t.Context()
			require.NoError(t, first.freeze(ctx, a.db))
			require.NoError(t, a.db.Create(&Inbox{TenantID: 1, ChannelID: "channel", MessageID: root, State: "delivered"}).Error)
			key := first.key("equal")
			if sent {
				require.NoError(t, a.db.Create(&fileDeliveryEntry{TenantID: 1, ChannelID: "channel", SourceMessageID: root, FileKey: key, ClientMsgNo: "receipt", PlatformMessageID: "123", ContentHash: "equal", State: "sent"}).Error)
			}
			ready := make(chan struct{})
			attempts := []*batchTransfer{makeTransfer("next1", other), makeTransfer("next2", other)}
			outcomes := make(chan *batchTransfer, len(attempts))
			for _, next := range attempts {
				go func() {
					<-ready
					if next.freeze(ctx, a.db) != nil {
						outcomes <- nil
						return
					}
					outcomes <- next
				}()
			}
			close(ready)
			var winners []*batchTransfer
			for range attempts {
				if candidate := <-outcomes; candidate != nil {
					winners = append(winners, candidate)
				}
			}
			require.Len(t, winners, 1)
			winner := winners[0]
			require.True(t, winner.active(ctx, a.db))
			require.Equal(t, sent, winner.sent[key])
			require.Equal(t, 1, winner.list.Omitted)
			require.NotContains(t, winner.row.Manifest, "revoked")
			require.NotContains(t, winner.row.Manifest, "secret")
			require.Len(t, winner.physical(), 1)
			require.Equal(t, "safe/001-v2-public.md", winner.physical()[0].Path)
			var count int64
			require.NoError(t, a.db.Model(&batchRow{}).Count(&count).Error)
			require.EqualValues(t, 2, count)
		})
	}
}
