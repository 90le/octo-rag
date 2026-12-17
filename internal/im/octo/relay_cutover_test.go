package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the real inbox, grant, turn and file ledgers. The only recipient
// is relayFlow's in-process platform fixture. No runtime deployment is needed.
func TestRelayCutoverDrainRestartAndReverse(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { checkDrainRestartAndReverse(t, false) })
	t.Run("lead", func(t *testing.T) { checkDrainRestartAndReverse(t, true) })
}

func checkDrainRestartAndReverse(t *testing.T, lead bool) {
	f := newRelayFlow(t)
	ctx := t.Context()
	db := f.a.db
	path := f.activate(t, "Example", "expert_bot")
	id := strings.TrimPrefix(path, "/targets/")
	target, err := oi.NewStore(db).Relay(nil).Target(ctx, 1, id)
	require.NoError(t, err)
	require.EqualValues(t, 3, target.Revision)
	rule := oi.RelayRule{Name: "Example", Responsibility: "配置与使用", ScopeIDs: []string{"scope"}, Roles: []string{"member"}, Strategy: "auto", Purpose: "consult", AudiencePolicy: "strict"}
	view := f.adminRequest(t, "PUT", path+"/rule", gin.H{"revision": 3, "rule": rule})
	require.Equal(t, true, view["pending"])
	require.EqualValues(t, 3, view["active_revision"])
	preview := func(rev int) gin.H { return f.adminRequest(t, "POST", path+"/preflight", gin.H{"revision": rev}) }
	activate := func(rev int) {
		t.Helper()
		token := preview(rev)
		require.NotEmpty(t, token["confirmation_token"])
		f.adminRequest(t, "POST", path+"/enable", gin.H{"revision": rev, "confirmation_token": token["confirmation_token"], "purpose": rule.Purpose, "audience_policy": "strict"})
	}
	// A preview has no transport ownership and the already admitted
	// question is still bound to the previous revision.
	require.NotEmpty(t, preview(4)["confirmation_token"])
	require.Zero(t, f.asks.Load())
	in := f.question(t, "42", "alice", "Example 如何配置")
	replay := in
	if lead {
		in = selectCutoverLead(t, f, in)
	}
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	before := inboxRow(t, f.a, in.Message.MessageID)
	require.Equal(t, "delivered", before.State)
	var turn oi.RelayTurn
	require.NoError(t, db.Where("original_id=?", in.Message.MessageID).Take(&turn).Error)
	require.Equal(t, "delivered", turn.State)
	require.NotEmpty(t, turn.ReceiptID)

	require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
	files := fileTurn{tenant: 1, channel: in.ChannelID, source: in.Message.MessageID}
	journal := f.a.fileDeliveryStore()
	require.NoError(t, journal.start(ctx, files, "original-worker"))
	dir := t.TempDir()
	var entries []fileDeliveryEntry
	for i, name := range []string{"detail.txt", "summary.txt"} {
		content := []byte("original " + name)
		digest := sha256.Sum256(content)
		hash := hex.EncodeToString(digest[:])
		filename := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(filename, content, 0o600))
		record := types.MessageArtifactRecord{ID: name, SessionID: in.SessionID, MessageID: in.Message.MessageID, Position: i, FileName: name, FileSize: int64(len(content)), ContentHash: hash, SourcePath: filename}
		require.NoError(t, db.Create(&record).Error)
		entry := fileDeliveryEntry{FileKey: hash, FileName: name, ContentHash: hash, ClientMsgNo: "client-" + name}
		entries = append(entries, entry)
		sent, err := journal.reserve(ctx, files, "original-worker", entry)
		require.NoError(t, err)
		require.False(t, sent)
		require.NoError(t, journal.markUploading(ctx, files, "original-worker", entry.FileKey))
		require.NoError(t, journal.markSending(ctx, files, "original-worker", entry.FileKey))
		if i == 0 {
			require.NoError(t, journal.finish(ctx, files, "original-worker", entry.FileKey, "sent", "901", ""))
		}
	}
	// No second owner may retry a send that has not yet been acknowledged.
	require.Equal(t, "pending_delivery", preview(4)["blocked_reason"])
	require.ErrorIs(t, journal.start(ctx, files, "replacement-worker"), errFileDeliveryUncertain)
	require.NoError(t, journal.finish(ctx, files, "original-worker", entries[1].FileKey, "sent", "902", ""))
	activate(4)

	var database struct{ File string }
	require.NoError(t, db.Raw("PRAGMA database_list").Scan(&database).Error)
	require.NotEmpty(t, database.File)
	reopened := openNativeClaims(t, database.File)
	// A late write from the old worker is fenced by the target lock.
	_, _, fresh, err := reopened.Claim(ctx, target, "answer", "new-key", "")
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.False(t, fresh)
	current, err := oi.NewStore(reopened.db).Relay(nil).Target(ctx, 1, id)
	require.NoError(t, err)
	require.EqualValues(t, 5, current.Revision)
	require.True(t, current.Enabled)
	// Return to a legacy-compatible policy via a new reviewed revision,
	// without reviving its old token or the old delivery owner.
	rule.Purpose = ""
	rule.AudiencePolicy = ""
	f.adminRequest(t, "PUT", path+"/rule", gin.H{"revision": 5, "rule": rule})
	activate(6)
	back, err := oi.NewStore(reopened.db).Relay(nil).Target(ctx, 1, id)
	require.NoError(t, err)
	require.EqualValues(t, 7, back.Revision)
	require.True(t, back.Enabled)
	handled, err = f.run(t, replay)
	require.True(t, handled)
	require.Error(t, err)
	after := inboxRow(t, f.a, in.Message.MessageID)
	require.Equal(t, before.Input, after.Input)
	require.Equal(t, before.Reply, after.Reply)
	require.Equal(t, before.State, after.State)
	var stored oi.RelayTurn
	require.NoError(t, reopened.db.Where("tenant_id=1 AND id=?", turn.ID).Take(&stored).Error)
	require.Equal(t, turn, stored)
	var artifacts []types.MessageArtifactRecord
	require.NoError(t, reopened.db.Where("session_id=? AND message_id=?", in.SessionID, in.Message.MessageID).Order("position").Find(&artifacts).Error)
	require.Len(t, artifacts, len(entries))
	restarted := &dbFileDeliveryJournal{db: reopened.db}
	for i, item := range artifacts {
		raw, err := os.ReadFile(item.SourcePath)
		require.NoError(t, err)
		sum := sha256.Sum256(raw)
		require.Equal(t, entries[i].ContentHash, hex.EncodeToString(sum[:]))
		require.Equal(t, entries[i].ContentHash, item.ContentHash)
		sent, err := restarted.reserve(ctx, files, "original-worker", entries[i])
		require.NoError(t, err)
		require.True(t, sent)
		var proof fileDeliveryEntry
		require.NoError(t, files.query(reopened.db).Where("file_key=?", entries[i].FileKey).Take(&proof).Error)
		require.Equal(t, []string{"901", "902"}[i], proof.PlatformMessageID)
	}
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 1, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

func TestRelayCutoverUnknownSendRetainsOwnership(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { checkUnknownSendRetainsOwnership(t, false) })
	t.Run("lead", func(t *testing.T) { checkUnknownSendRetainsOwnership(t, true) })
}

func checkUnknownSendRetainsOwnership(t *testing.T, lead bool) {
	f := newRelayFlow(t)
	path := f.activate(t, "Example", "expert_bot")
	in := f.question(t, "42", "alice", "Example 如何配置")
	replay := in
	if lead {
		in = selectCutoverLead(t, f, in)
	}
	f.loseReceipt.Store(true)
	handled, err := f.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, ErrRelayWriteUnknown)
	f.adminRequest(t, "POST", path+"/pause", gin.H{"revision": 3})
	preview := f.adminRequest(t, "POST", path+"/preflight", gin.H{"revision": 4})
	require.Equal(t, "pending_delivery", preview["blocked_reason"])
	require.NotContains(t, preview, "confirmation_token")
	f.loseReceipt.Store(false)
	handled, err = f.run(t, replay)
	require.True(t, handled)
	require.Error(t, err)
	require.EqualValues(t, 1, f.asks.Load())
	require.Zero(t, f.replies.Load())
}

func TestRelayCutoverIndependentExternalComparison(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	policy := &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	require.NoError(t, f.a.db.Model(&types.CustomAgent{}).Where("tenant_id=1 AND id='agent'").UpdateColumn("config", types.CustomAgentConfig{Collaboration: policy}).Error)
	rev := int64(1)
	require.NoError(t, f.a.db.Create(&oi.ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: "agent", Mode: "inherit", TargetIDs: "[]", Strategy: "auto", Revision: rev, ExternalRevision: &rev}).Error)
	in := f.question(t, "42", "alice", "Example 如何配置；Sample 如何使用")
	in.AgentPolicy = policy
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

func selectCutoverLead(t *testing.T, f *relayFlow, in im.ProductRelayInput) im.ProductRelayInput {
	t.Helper()
	var cards []im.ProductCapability
	in.Discover = func(v []im.ProductCapability) { cards = v }
	owned, e := f.run(t, in)
	require.NoError(t, e)
	require.False(t, owned)
	require.Len(t, cards, 1)
	require.Zero(t, f.asks.Load())
	in.Discover = nil
	in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 如何配置"}}
	in.Assess = func(context.Context, string, string) (string, error) { return "accepted", nil }
	in.Review = func(_ context.Context, body string) (string, error) {
		require.Contains(t, body, "参考设置说明")
		return "参考设置说明", nil
	}
	return in
}
