package octo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/database"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/golang-migrate/migrate/v4"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/google/uuid"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func openMigratedOctoSQLite(t *testing.T, targetVersion uint) (*sql.DB, *migrate.Migrate, string) {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)
	migrationsDir := filepath.ToSlash(filepath.Join(repoRoot, "migrations", "sqlite"))
	dbPath := filepath.Join(t.TempDir(), "octo-hot-columns.db")
	sqlDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	driver, err := sqlite3migrate.WithInstance(sqlDB, &sqlite3migrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://"+migrationsDir, "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	if targetVersion > 0 {
		require.NoError(t, m.Migrate(targetVersion))
	} else {
		require.NoError(t, m.Up())
	}
	return sqlDB, m, dbPath
}

func explainSQLiteQueryPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err, query)
	defer func() { _ = rows.Close() }()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan.WriteString(detail)
		plan.WriteByte('\n')
	}
	require.NoError(t, rows.Err())
	return plan.String()
}

func TestInboxHotColumnsMigrationAndLegacyFallback(t *testing.T) {
	t.Parallel()
	sqlDB, m, dbPath := openMigratedOctoSQLite(t, 112)

	scope := &im.ExecutionScope{
		AccountID: "acct", ScopeID: "dm:user", Revision: "r1", KnowledgeBaseIDs: []string{"kb1"},
	}
	authority := encodeAuthority(scope)
	oldTime := time.Now().Add(-teamLeaseDuration - time.Minute).UTC()
	recentTime := time.Now().Add(-time.Minute).UTC()

	makeMsg := func(id string, extra map[string]string) string {
		m := im.IncomingMessage{
			Platform: Platform, UserID: "user", UserName: "User", MessageID: id,
			ChatType: im.ChatTypeDirect, ChatID: "user", MessageType: im.MessageTypeText, Content: "hello",
			Extra: map[string]string{"octo_channel_type": "1", "octo_channel_id": "user", "octo_message_id": "100"},
		}
		for k, v := range extra {
			m.Extra[k] = v
		}
		raw, err := json.Marshal(m)
		require.NoError(t, err)
		return string(raw)
	}

	// Insert pre-migration rows at schema version 112 (keys exist ONLY in input JSON).
	legacyTeamInput := makeMsg("octo:bot:legacy-team", map[string]string{
		teamClaimKey:         teamCardTaskID,
		fileDeliveryGuardKey: "1",
	})
	legacyAckReply := "legacy acknowledged reply"
	legacyAckInput := makeMsg("octo:bot:legacy-ack", map[string]string{
		nativeAckKey: replyAckDigest(legacyAckReply),
	})
	legacyProgressInput := makeMsg("octo:bot:legacy-progress", map[string]string{
		"octo_progress_message_id": "998877",
		"octo_progress_seq":        "500",
	})
	uncertainPlanRaw, err := json.Marshal(persistedReplyPlan{
		Mode: "chunks", Segments: []string{"seg1", "seg2"}, Ack: 0, UnknownAt: 0,
	})
	require.NoError(t, err)
	legacyUncertainInput := makeMsg("octo:bot:legacy-uncertain", map[string]string{
		replyPlanKey: string(uncertainPlanRaw),
	})

	insertLegacy := `INSERT INTO octo_message_inbox
		(channel_id, message_id, tenant_id, authority, input, reply, state, attempts, error_code, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	for _, r := range [][]any{
		{"ch1", "octo:bot:legacy-team", 1, authority, legacyTeamInput, "", "processing", 0, "", oldTime, oldTime},
		{"ch1", "octo:bot:legacy-ack", 1, authority, legacyAckInput, legacyAckReply, "reply_pending", 3, "", oldTime, oldTime},
		{"ch1", "octo:bot:legacy-progress", 1, authority, legacyProgressInput, "done", "delivered", 1, "", recentTime, recentTime},
		{"ch1", "octo:bot:legacy-uncertain", 1, authority, legacyUncertainInput, "seg1\n\nseg2", "reply_pending", 1, "delivery_uncertain", recentTime, recentTime},
	} {
		_, err = sqlDB.Exec(insertLegacy, r...)
		require.NoError(t, err)
	}

	// Upgrade 112 -> 113 and verify defaults + indexes.
	require.NoError(t, m.Steps(1))
	ver, dirty, err := m.Version()
	require.NoError(t, err)
	require.Equal(t, uint(113), ver)
	require.False(t, dirty)

	for _, id := range []string{"octo:bot:legacy-team", "octo:bot:legacy-ack", "octo:bot:legacy-progress", "octo:bot:legacy-uncertain"} {
		var seq int64
		var ack, claim, planState string
		require.NoError(t, sqlDB.QueryRow(
			`SELECT progress_seq, ack_digest, team_claim_id, reply_plan_state FROM octo_message_inbox WHERE channel_id='ch1' AND message_id=?`,
			id,
		).Scan(&seq, &ack, &claim, &planState))
		require.Zero(t, seq)
		require.Empty(t, ack)
		require.Empty(t, claim)
		require.Empty(t, planState)
	}

	gormDB, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: gormlogger.Discard})
	require.NoError(t, err)
	gormSQL, err := gormDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = gormSQL.Close() })

	var sends, edits atomic.Int32
	var lastEditSeq atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			sends.Add(1)
			_, _ = w.Write([]byte(`{"message_id":"111"}`))
		case "/v1/bot/message/edit":
			edits.Add(1)
			var body struct {
				CardSeq int64 `json:"card_seq"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastEditSeq.Store(body.CardSeq)
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.db, a.channelID, a.tenantID = gormDB, "ch1", 1
	a.api.base = srv.URL
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}

	ctx := t.Context()

	// 1. Legacy exhausted check must NOT mark a legacy nativeAckKey row as exhausted.
	a.markExhaustedReplies(ctx)
	require.Equal(t, "reply_pending", inboxRow(t, a, "octo:bot:legacy-ack").State)

	// 2. Safety sweep must expire legacy team claim AND reconcile legacy acked reply without sending again.
	a.runDeliverySafetySweep(ctx)
	teamRow := inboxRow(t, a, "octo:bot:legacy-team")
	require.Equal(t, "failed", teamRow.State)
	require.Equal(t, interruptedTeamCode, teamRow.ErrorCode)
	ackRow := inboxRow(t, a, "octo:bot:legacy-ack")
	require.Equal(t, "delivered", ackRow.State)
	require.Zero(t, sends.Load(), "acknowledged legacy reply must never be re-sent")

	// 3. Progress card recovery must find and close the legacy progress card (progress_seq=0)
	// using a sequence strictly greater than legacy octo_progress_seq=500.
	a.recoverProgressCards(ctx)
	require.Equal(t, int32(1), edits.Load())
	require.Greater(t, lastEditSeq.Load(), int64(500))
	progRow := inboxRow(t, a, "octo:bot:legacy-progress")
	require.Zero(t, progRow.ProgressSeq, "closed card resets progress_seq to 0")
	var savedProg im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(progRow.Input), &savedProg))
	require.Equal(t, "true", savedProg.Extra["octo_progress_closed"])

	// Subsequent sweep drains legacyProgressDrained and performs zero duplicate edits.
	a.recoverProgressCards(ctx)
	require.True(t, a.legacyProgressDrained.Load())
	require.Equal(t, int32(1), edits.Load())

	// 4. Legacy uncertain reply plan (reply_plan_state="") still fails closed.
	uncertainRow := inboxRow(t, a, "octo:bot:legacy-uncertain")
	var uncertainMsg im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(uncertainRow.Input), &uncertainMsg))
	_, _, err = a.buildSegmentPlan(ctx, &uncertainMsg, uncertainRow, scope, uncertainRow.Reply, 0, false, false, nil, false)
	require.ErrorIs(t, err, errReplyDeliveryUncertain)
	_, err = a.preparePlannedReply(ctx, &uncertainMsg, uncertainRow, uncertainRow.Reply, "", 0, "")
	require.ErrorIs(t, err, errTeamAlreadyClaimed)

	// 5. Verify clean down -> up migration preserves rows.
	require.NoError(t, gormSQL.Close())
	require.NoError(t, m.Steps(-1))
	ver, dirty, err = m.Version()
	require.NoError(t, err)
	require.Equal(t, uint(112), ver)
	require.False(t, dirty)
	var rowCount int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM octo_message_inbox WHERE channel_id='ch1'`).Scan(&rowCount))
	require.Equal(t, 4, rowCount)

	require.NoError(t, m.Steps(1))
	ver, dirty, err = m.Version()
	require.NoError(t, err)
	require.Equal(t, uint(113), ver)
	require.False(t, dirty)
}

func TestInboxHotColumnsNewRowWritesAndInvariants(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	ctx := t.Context()
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	msg.Extra["octo_channel_id"] = "user"
	msg.Extra["octo_message_id"] = "200"
	scope := &im.ExecutionScope{
		AccountID: "acct", ScopeID: "dm:user", Revision: "r1", KnowledgeBaseIDs: []string{"kb1"},
	}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}

	// Seed a guarded processing row.
	msg.Extra[fileDeliveryGuardKey] = "1"
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error)

	// 1. ClaimTeamTurn populates team_claim_id hot column.
	claimed, err := a.ClaimTeamTurn(ctx, msg, teamCardTaskID)
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, teamCardTaskID, inboxRow(t, a, msg.MessageID).TeamClaimID)

	// 2. saveProgress sets progress_seq > 0; closing resets progress_seq = 0.
	card := &progressCard{adapter: a, message: msg}
	require.NoError(t, card.saveProgress(ctx, "777888", false))
	openSeq := inboxRow(t, a, msg.MessageID).ProgressSeq
	require.Greater(t, openSeq, int64(0))
	require.NoError(t, card.advanceProgressSeq(ctx))
	require.Greater(t, inboxRow(t, a, msg.MessageID).ProgressSeq, openSeq)
	require.NoError(t, card.saveProgress(ctx, "777888", true))
	require.Zero(t, inboxRow(t, a, msg.MessageID).ProgressSeq)
	// Subsequent transient advance fails closed once closed.
	require.Error(t, card.advanceProgressSeq(ctx))

	// 3. preparePlannedReply / updatePersistedReplyPlan / markSegmentUnknown populate reply_plan_state.
	plan := persistedReplyPlan{Mode: "chunks", Segments: []string{"s1", "s2"}, Ack: 0, UnknownAt: -1}
	planBytes, err := json.Marshal(plan)
	require.NoError(t, err)
	saved := inboxRow(t, a, msg.MessageID)
	ok, err := a.preparePlannedReply(ctx, msg, saved, "s1\n\ns2", "", 0, string(planBytes))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, replyPlanStateChunks, inboxRow(t, a, msg.MessageID).ReplyPlanState)

	// markPlatformAcknowledged populates ack_digest hot column.
	require.NoError(t, a.markPlatformAcknowledged(ctx, msg.MessageID, "s1\n\ns2"))
	expectedDigest := replyAckDigest("s1\n\ns2")
	require.Equal(t, expectedDigest, inboxRow(t, a, msg.MessageID).AckDigest)

	// Tampered ack_digest vs nativeAckKey must fail closed!
	require.NoError(t, a.inboxQuery(ctx, msg.MessageID).UpdateColumn("ack_digest", "tampered-digest").Error)
	row := inboxRow(t, a, msg.MessageID)
	var src im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(row.Input), &src))
	_, valid := inboxAckDigest(row, &src)
	require.False(t, valid)
	require.ErrorIs(t, a.markPlatformAcknowledged(ctx, msg.MessageID, "s1\n\ns2"), im.ErrScopeDenied)

	// markSegmentUnknown sets reply_plan_state = "uncertain" and blocks retry fail-closed.
	require.NoError(t, a.inboxQuery(ctx, msg.MessageID).UpdateColumn("ack_digest", "").Error)
	sp := &segmentPlan{source: *msg, attempt: row.Attempts, authority: row.Authority, persisted: plan}
	a.markSegmentUnknown(ctx, sp, 1)
	failedRow := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", failedRow.State)
	require.Equal(t, replyPlanStateUncertain, failedRow.ReplyPlanState)
	_, _, err = a.buildSegmentPlan(ctx, msg, failedRow, scope, failedRow.Reply, 0, false, false, nil, false)
	require.ErrorIs(t, err, errReplyDeliveryUncertain)
	_, err = a.preparePlannedReply(ctx, msg, failedRow, failedRow.Reply, "", 0, "")
	require.ErrorIs(t, err, errTeamAlreadyClaimed)

	// 4. New open progress card is still found by recoverProgressCards AFTER legacyProgressDrained=true.
	a.legacyProgressDrained.Store(true)
	msg2 := *msg
	msg2.MessageID = "octo:bot:new-open-card"
	msg2.Extra = map[string]string{
		"octo_channel_type": "1", "octo_channel_id": "user", "octo_message_id": "201",
	}
	raw2, err := json.Marshal(&msg2)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg2.MessageID,
		Input: string(raw2), Authority: encodeAuthority(scope), State: "processing",
	}).Error)
	card2 := &progressCard{adapter: a, message: &msg2}
	require.NoError(t, card2.saveProgress(ctx, "445566", false))
	require.Greater(t, inboxRow(t, a, msg2.MessageID).ProgressSeq, int64(0))
	require.NoError(t, a.inboxQuery(ctx, msg2.MessageID).Updates(map[string]any{
		"state": "delivered", "updated_at": time.Now(),
	}).Error)

	var recoveredEdits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/message/edit":
			recoveredEdits.Add(1)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	a.api.base = srv.URL
	a.recoverProgressCards(ctx)
	require.Equal(t, int32(1), recoveredEdits.Load())
	require.Zero(t, inboxRow(t, a, msg2.MessageID).ProgressSeq)
}

func TestInboxProgressSeqZeroCASContention(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	ctx := t.Context()
	// Configure SQLite busy_timeout so concurrent goroutines on the shared
	// in-memory/file DB test pure logical CAS contention rather than lock errors.
	sqlDB, err := a.db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)

	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	msg.Extra["octo_channel_id"] = "user"
	msg.Extra["octo_message_id"] = "300"
	scope := &im.ExecutionScope{
		AccountID: "acct", ScopeID: "dm:user", Revision: "r1", KnowledgeBaseIDs: []string{"kb1"},
	}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error)

	card := &progressCard{adapter: a, message: msg}
	require.NoError(t, card.saveProgress(ctx, "909090", false))

	// Phase A: Concurrent progressCard.advanceProgressSeq alongside BindTurnAssistant & changeRelayWindow.
	const iterations = 25
	var wg sync.WaitGroup
	errCh := make(chan error, 4)

	wg.Add(1)
	go func() {
		defer wg.Done()
		var prev int64
		for i := range iterations {
			if err := card.advanceProgressSeq(ctx); err != nil {
				errCh <- fmt.Errorf("advanceProgressSeq phase A iter %d: %w", i, err)
				return
			}
			if card.seq <= prev {
				errCh <- fmt.Errorf("non-monotonic progress_seq: prev=%d cur=%d", prev, card.seq)
				return
			}
			prev = card.seq
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		assistantID := uuid.NewString()
		if err := a.BindTurnAssistant(ctx, msg, "session-zero-cas", assistantID); err != nil {
			errCh <- fmt.Errorf("bind turn assistant: %w", err)
			return
		}
		for i := range iterations {
			started := time.Now().UTC()
			collectBy := started.Add(time.Duration(i+10) * time.Second)
			hardBy := collectBy.Add(time.Minute)
			if _, err := a.changeRelayWindow(ctx, msg, "owner-1", "plan-1", func(w *relayWindow) error {
				w.Started = started
				w.CollectBy = collectBy
				w.HardBy = hardBy
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("changeRelayWindow iter %d: %w", i, err)
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	// Verify BindTurnAssistant persisted cleanly into input alongside advanced progress_seq.
	rowAfterA := inboxRow(t, a, msg.MessageID)
	require.Greater(t, rowAfterA.ProgressSeq, int64(0))
	var storedA im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(rowAfterA.Input), &storedA))
	require.Equal(t, "session-zero-cas", storedA.Extra[turnSessionKey])
	require.NotEmpty(t, storedA.Extra[turnAssistantKey])

	// Phase B: Concurrent progressCard.advanceProgressSeq alongside preparePlannedReply & updatePersistedReplyPlan.
	segs := make([]string, iterations+1)
	for i := range segs {
		segs[i] = fmt.Sprintf("segment-%d", i)
	}
	initPlan := persistedReplyPlan{Mode: "chunks", Segments: segs, Ack: 0, UnknownAt: -1}
	initPlanRaw, err := json.Marshal(initPlan)
	require.NoError(t, err)
	ok, err := a.preparePlannedReply(ctx, msg, rowAfterA, "full-answer", "", 0, string(initPlanRaw))
	require.NoError(t, err)
	require.True(t, ok)

	rowPending := inboxRow(t, a, msg.MessageID)
	sp := &segmentPlan{
		source:    *msg,
		attempt:   rowPending.Attempts,
		authority: rowPending.Authority,
		persisted: initPlan,
		planJSON:  string(initPlanRaw),
	}

	errChB := make(chan error, 4)
	wg.Add(1)
	go func() {
		defer wg.Done()
		prev := card.seq
		for i := range iterations {
			if err := card.advanceProgressSeq(ctx); err != nil {
				errChB <- fmt.Errorf("advanceProgressSeq phase B iter %d: %w", i, err)
				return
			}
			if card.seq <= prev {
				errChB <- fmt.Errorf("non-monotonic progress_seq phase B: prev=%d cur=%d", prev, card.seq)
				return
			}
			prev = card.seq
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= iterations; i++ {
			next := sp.persisted
			next.Ack = i
			if err := a.updatePersistedReplyPlan(ctx, sp, next); err != nil {
				errChB <- fmt.Errorf("updatePersistedReplyPlan iter %d: %w", i, err)
				return
			}
		}
	}()

	wg.Wait()
	close(errChB)
	for err := range errChB {
		require.NoError(t, err)
	}

	finalRow := inboxRow(t, a, msg.MessageID)
	require.Equal(t, replyPlanStateChunks, finalRow.ReplyPlanState)
	require.Equal(t, card.seq, finalRow.ProgressSeq)
	var storedB im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(finalRow.Input), &storedB))
	var finalPlan persistedReplyPlan
	require.NoError(t, json.Unmarshal([]byte(storedB.Extra[replyPlanKey]), &finalPlan))
	require.Equal(t, iterations, finalPlan.Ack)
}

func TestInboxHotColumnsExplainQueryPlanRatchet(t *testing.T) {
	t.Parallel()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)
	dbPath := filepath.Join(t.TempDir(), "plan-ratchet.db")
	require.NoError(t, database.RunMigrationsWithOptions("sqlite3://unused", database.MigrationOptions{
		SQLiteDBPath:  dbPath,
		MigrationsDir: filepath.Join(repoRoot, "migrations", "sqlite"),
	}))
	db, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	cases := []struct {
		name      string
		query     string
		args      []any
		wantIndex string
	}{
		{
			name: "expireTeamClaims_primary",
			query: `SELECT * FROM octo_message_inbox
				WHERE tenant_id = ? AND channel_id = ? AND state = ? AND team_claim_id > '' AND updated_at < ?
				LIMIT 100`,
			args:      []any{1, "ch", "processing", "2026-01-01 00:00:00"},
			wantIndex: "idx_octo_inbox_team_claim",
		},
		{
			name: "expireTeamClaims_legacy_fallback",
			query: `SELECT * FROM octo_message_inbox
				WHERE tenant_id = ? AND channel_id = ? AND state = ? AND team_claim_id = '' AND updated_at < ?
				LIMIT 100`,
			args:      []any{1, "ch", "processing", "2026-01-01 00:00:00"},
			wantIndex: "USING INDEX",
		},
		{
			name: "markExhaustedReplies",
			query: `SELECT message_id, input FROM octo_message_inbox
				WHERE tenant_id = ? AND channel_id = ? AND state = ? AND ack_digest = '' AND attempts >= ?
				LIMIT 100`,
			args:      []any{1, "ch", "reply_pending", 3},
			wantIndex: "idx_octo_inbox_ack_digest",
		},
		{
			name: "retryDeliveries_acked",
			query: `SELECT * FROM octo_message_inbox
				WHERE tenant_id = ? AND channel_id = ? AND state = ? AND ack_digest > '' AND updated_at < ?
				LIMIT 20`,
			args:      []any{1, "ch", "reply_pending", "2026-01-01 00:00:00"},
			wantIndex: "idx_octo_inbox_ack_digest",
		},
		{
			name: "retryDeliveries_unacked",
			query: `SELECT * FROM octo_message_inbox
				WHERE tenant_id = ? AND channel_id = ? AND state = ? AND ack_digest = '' AND updated_at < ?
				LIMIT 20`,
			args:      []any{1, "ch", "reply_pending", "2026-01-01 00:00:00"},
			wantIndex: "USING INDEX",
		},
		{
			name: "recoverProgressCards",
			query: `SELECT * FROM octo_message_inbox
				WHERE tenant_id = ? AND channel_id = ? AND state IN ('delivered','failed','finished')
				AND progress_seq > 0 AND updated_at > ?
				ORDER BY updated_at DESC LIMIT 100`,
			args:      []any{1, "ch", "2026-01-01 00:00:00"},
			wantIndex: "idx_octo_inbox_progress_seq",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainSQLiteQueryPlan(t, db, tc.query, tc.args...)
			require.NotContains(t, plan, "SCAN octo_message_inbox", "%s must not full-scan:\n%s", tc.name, plan)
			require.Contains(t, plan, tc.wantIndex, "%s expected index %s, got:\n%s", tc.name, tc.wantIndex, plan)
		})
	}
}
