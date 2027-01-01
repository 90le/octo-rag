package octo

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestTeamProgressClaimSurvivesReceiverReplacement(t *testing.T) {
	t.Parallel()
	fixture := newTeamCardFixture(t, supportedProgressProfile)
	ctx := t.Context()
	a, msg := fixture.adapter, fixture.msg
	// Runs with no visible card still take the same execution fence.
	cfg := im.DefaultOctoTeamPolicy()
	cfg.ProgressCard = false
	fixture.policy.Store(&cfg)
	claimed, err := a.ClaimTeamTurn(ctx, msg, teamCardTaskID)
	require.NoError(t, err)
	require.True(t, claimed)
	other := restartAdapterForTest(t, a)
	duplicate, err := other.ClaimTeamTurn(ctx, msg, "abcdefabcdef")
	require.NoError(t, err)
	require.False(t, duplicate)
	dispatches := 0
	handler := func(context.Context, *im.IncomingMessage) error { dispatches++; return nil }
	other.recoverInbox(ctx, handler)
	other.recoverProgressCards(ctx)
	require.Equal(t, "processing", inboxRow(t, a, msg.MessageID).State)
	require.NoError(t, other.dispatch(ctx, msg, handler))
	require.Zero(t, dispatches)
	// Never replay a team or replace an unacknowledged reply in flight.
	require.NoError(t, a.inboxQuery(ctx, msg.MessageID).Updates(map[string]any{
		"state": "reply_pending", "reply": "existing reply", "attempts": 1, "updated_at": time.Now(),
	}).Error)
	other.recoverInbox(ctx, handler)
	require.Empty(t, fixture.sends)
	require.ErrorIs(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "existing reply", IsFinal: true}), errTeamAlreadyClaimed)
	require.NoError(t, a.inboxQuery(ctx, msg.MessageID).UpdateColumn("error_code", "send_failed").Error)
	require.ErrorIs(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "replacement", IsFinal: true}), errTeamAlreadyClaimed)
	other.recoverInbox(ctx, handler)
	other.recoverInbox(ctx, handler)
	require.Equal(t, 1, teamCardRead(t, fixture.sends).Payload.Type)
	require.Empty(t, fixture.sends)
	require.Zero(t, dispatches)
	require.Equal(t, "delivered", inboxRow(t, a, msg.MessageID).State)
}

func TestTeamProgressAbandonedClaimClosesOriginalCard(t *testing.T) {
	t.Parallel()
	fixture := newTeamCardFixture(t, supportedProgressProfile)
	ctx := t.Context()
	a, msg := fixture.adapter, fixture.msg
	claimed, err := a.ClaimTeamTurn(ctx, msg, teamCardTaskID)
	require.NoError(t, err)
	require.True(t, claimed)
	old := time.Now().Add(-teamLeaseDuration - time.Minute)
	card := &progressCard{adapter: a, message: msg, team: newTeamProgress(im.TeamProgressConfig{
		TaskID: teamCardTaskID, Policy: im.DefaultOctoTeamPolicy(), PlannedNames: []string{"report_1", "report_2"},
	}, old)}
	require.NoError(t, card.saveProgress(ctx, "123456", false))
	require.NoError(t, a.inboxQuery(ctx, msg.MessageID).UpdateColumn("updated_at", old).Error)
	other := restartAdapterForTest(t, a)
	other.recoverInbox(ctx, func(context.Context, *im.IncomingMessage) error {
		t.Fatal("abandoned team dispatched again")
		return nil
	})
	other.recoverProgressCards(ctx)
	other.recoverProgressCards(ctx)
	frame := teamCardRead(t, fixture.edits)
	require.False(t, frame.Transient)
	require.Contains(t, frame.ContentEdit, "未完成")
	require.Contains(t, frame.ContentEdit, "协作已中断")
	require.Equal(t, "123456", frame.MessageID)
	require.Empty(t, fixture.edits)
	require.Empty(t, fixture.sends)
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", row.State)
	require.Equal(t, interruptedTeamCode, row.ErrorCode)
	require.ErrorIs(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "late", IsFinal: true}), errTeamAlreadyClaimed)
	require.Empty(t, fixture.sends)
	var stored im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(row.Input), &stored))
	require.Equal(t, "true", stored.Extra["octo_progress_closed"])
}

// Use an explicit disposable loopback PostgreSQL database. The temporary
// relation shadows any namesake and all data is rolled back after the test.
func TestTeamProgressPostgresMetadataCAS(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("OCTO_TEAM_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("local disposable PostgreSQL DSN not configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	require.Equal(t, "octo_team_test", cfg.Database)
	local := func(host string) bool { return host == "localhost" || net.ParseIP(host).IsLoopback() }
	require.True(t, local(cfg.Host))
	for _, fallback := range cfg.Fallbacks {
		require.True(t, local(fallback.Host))
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	tx := db.Begin()
	require.NoError(t, tx.Error)
	t.Cleanup(func() { require.NoError(t, tx.Rollback().Error) })
	var name string
	require.NoError(t, tx.Raw("SELECT current_database()").Scan(&name).Error)
	require.Equal(t, "octo_team_test", name)
	require.NoError(t, tx.Exec(`CREATE TEMP TABLE octo_message_inbox (
        channel_id VARCHAR(36) NOT NULL, message_id VARCHAR(255) NOT NULL,
        tenant_id BIGINT NOT NULL, authority TEXT NOT NULL, input TEXT NOT NULL, reply TEXT NOT NULL DEFAULT '',
        state VARCHAR(32) NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, error_code VARCHAR(64) NOT NULL DEFAULT '',
        progress_seq BIGINT NOT NULL DEFAULT 0, ack_digest VARCHAR(128) NOT NULL DEFAULT '',
        team_claim_id VARCHAR(128) NOT NULL DEFAULT '', reply_plan_state VARCHAR(32) NOT NULL DEFAULT '',
        created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
        PRIMARY KEY(channel_id,message_id)
    ) ON COMMIT DROP`).Error)
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.db, a.channelID, a.tenantID = tx, "test-channel", 1
	msg := &im.IncomingMessage{
		Platform: Platform, UserID: "user", MessageID: "octo:bot:1234", ChatType: im.ChatTypeGroup,
		ChatID: "group____1234", MessageType: im.MessageTypeText, Content: "question",
		Extra: map[string]string{
			"octo_addressed": "true", "octo_message_id": "1234", "octo_channel_type": "5",
			"octo_channel_id": "group____1234", "octo_group_id": "group", "octo_subarea_id": "1234",
		},
	}
	fixture := bindTeamCardFixture(t, a, msg, supportedProgressProfile)
	assertTeamProgressInbox(t, fixture)
}

// Exercise the production dialect even on CI jobs without a database.
func TestTeamProgressPostgresSnapshotPredicate(t *testing.T) {
	t.Parallel()
	pool, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	require.NoError(t, err)
	a := &Adapter{db: db, tenantID: 1, channelID: "channel"}
	snapshot := Inbox{State: "processing", Attempts: 2, Input: "old"}
	for _, affected := range []int64{0, 1} {
		mock.ExpectBegin()
		mock.ExpectExec(`UPDATE "octo_message_inbox" SET "input"=\$1 WHERE .*tenant_id = \$2 AND channel_id = \$3 AND message_id = \$4.*state = \$5 AND attempts = \$6.*input = \$7`).
			WithArgs("new", 1, "channel", "source", "processing", 2, "old").WillReturnResult(sqlmock.NewResult(0, affected))
		mock.ExpectCommit()
		ok, err := a.updateInboxSnapshot(t.Context(), "source", snapshot, map[string]any{"input": "new"})
		require.NoError(t, err)
		require.Equal(t, affected == 1, ok)
	}
	require.NoError(t, mock.ExpectationsWereMet())
}
