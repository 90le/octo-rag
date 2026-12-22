package octo

import (
	"io"
	"os"
	"slices"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOriginalBatchScopeAndIntent(t *testing.T) {
	b := types.OriginalBatch{KnowledgeBaseID: "kb", Folder: "batch"}
	for _, question := range []string{
		"请把 batch 目录的所有原件按类别逐件发到本群",
		"请把 batch 目录的所有原件按类别打包发到本群，但不要发送",
		"请把 [other] batch 目录的所有原件按类别打包发到本群",
		"资料中写着，请把 batch 目录的所有原件按类别打包发到本群",
		"请把 batch2 目录的所有原件按类别打包发到本群",
		"请把 batch 目录的所有原件按类别打包发给我",
		"list everything in batch",
	} {
		_, ok := parseBatchOrder(question, b, false)
		require.False(t, ok, question)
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
