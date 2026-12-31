package octo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestGroupSyncRecoversOnlyFreshNativeMentionsWithoutDuplicatingRealtime(t *testing.T) {
	t.Parallel()
	a, realtime := durableAdapter(t)
	ctx := context.Background()
	cutoff := time.Now().Add(-20 * time.Second)
	fresh := cutoff.Add(2 * time.Second).Unix()
	channel := realtime.ChatID
	mention := `{"type":1,"content":"question","mention":{"uids":["bot"]}}`
	quoteOnly := `{"type":1,"content":"for coworker","mention":{"uids":["coworker"]},` +
		`"reply":{"from_uid":"bot","payload":{"type":1,"content":"previous answer"}}}`
	entry := func(id string, seq int, stamp int64, payload string) map[string]any {
		return map[string]any{
			"message_id": json.Number(id), "message_seq": seq, "timestamp": stamp,
			"channel_id": channel, "channel_type": 5, "from_uid": "ordinary-user",
			"payload": base64.StdEncoding.EncodeToString([]byte(payload)),
		}
	}
	deleted := entry("104", 4, fresh, mention)
	deleted["is_deleted"] = 1
	otherScope := entry("105", 5, fresh, mention)
	otherScope["channel_id"] = "other____123"
	realtime.Extra["octo_addressed"] = "true"
	dispatches := 0
	route := func(_ context.Context, _ *im.IncomingMessage) error {
		dispatches++
		return nil
	}
	require.NoError(t, a.accept(ctx, realtime, route))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/bot/messages/sync" {
			t.Errorf("unexpected Octo request: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Start uint32 `json:"start_message_seq"`
			Kind  byte   `json:"channel_type"`
			ID    string `json:"channel_id"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Kind != 5 || body.ID != channel {
			t.Errorf("invalid sync body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.Start != 0 && body.Start != 7 {
			t.Errorf("unexpected cursor %d", body.Start)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []map[string]any{
				entry("103", 3, fresh, mention),
				entry("101", 1, cutoff.Unix()-1, mention),
				entry("102", 2, fresh, quoteOnly),
				deleted,
				entry(realtime.Extra["octo_message_id"], 6, fresh, mention),
				otherScope,
			},
		})
	}))
	t.Cleanup(server.Close)
	a.api.base = server.URL
	scope := octointegration.Scope{
		GroupID: realtime.Extra["octo_group_id"], SubareaID: realtime.Extra["octo_subarea_id"],
	}
	cursor, err := a.syncGroupQuestions(ctx, scope, 0, cutoff, route)
	require.NoError(t, err)
	require.EqualValues(t, 6, cursor)
	require.Equal(t, 2, dispatches)
	var accepted im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(inboxRow(t, a, "octo:bot:103").Input), &accepted))
	require.Equal(t, "true", accepted.Extra["octo_group_sync_recovered"])
	require.Equal(t, "ordinary-user", accepted.UserID)
	var count int64
	require.NoError(t, a.db.Model(&Inbox{}).Count(&count).Error)
	require.EqualValues(t, 2, count)
	_, err = a.syncGroupQuestions(ctx, scope, cursor, cutoff, route)
	require.NoError(t, err)
	require.Equal(t, 2, dispatches)
}

func TestGroupSyncTenantPublicEligibility(t *testing.T) {
	t.Parallel()
	a, _ := durableAdapter(t)
	db := a.db
	require.NoError(t, db.AutoMigrate(&octointegration.Scope{}, &octointegration.Binding{}, &octointegration.KnowledgeManagementGrant{}))
	require.NoError(t, db.Exec("CREATE TABLE knowledge_bases(id TEXT,tenant_id INTEGER,deleted_at DATETIME,im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE, im_visibility_updated_at DATETIME NULL, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP)").Error)
	require.NoError(t, db.Exec("INSERT INTO knowledge_bases(id,tenant_id,deleted_at,im_visibility) VALUES ('foreign',2,NULL,'tenant_public'),('deleted',1,CURRENT_TIMESTAMP,'tenant_public'),('kb',1,NULL,'restricted')").Error)
	now := time.Now()
	for _, child := range []string{"", "123"} {
		scope := octointegration.Scope{ID: "room" + child, TenantID: 1, AccountID: "account", GroupID: "group", SubareaID: child, NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true}
		require.NoError(t, db.Create(&scope).Error)
	}
	check := func(n int) {
		t.Helper()
		scopes, err := a.groupQuestionSyncScopes(t.Context(), "account")
		require.NoError(t, err)
		require.Len(t, scopes, n)
	}
	check(0)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='kb'").Error)
	check(2)
	require.NoError(t, db.Exec("UPDATE octo_scopes SET member_questions_enabled=false WHERE id='room'").Error)
	check(1)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='kb'").Error)
	check(0)
}

func TestGroupSyncUsesLiveGrantTimes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		bound, initiallyEmpty bool
		want                  []string
	}{
		{"first poll after grant", false, false, []string{"octo:bot:103"}},
		{"newly eligible between polls", false, true, []string{"octo:bot:103"}},
		{"older binding predates startup", true, false, []string{"octo:bot:102", "octo:bot:103"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := durableAdapter(t)
			db := a.db
			require.NoError(t, db.AutoMigrate(&octointegration.Scope{}, &octointegration.Binding{}, &octointegration.KnowledgeManagementGrant{}))
			require.NoError(t, db.Exec("CREATE TABLE knowledge_bases(id TEXT,tenant_id INTEGER,deleted_at DATETIME,im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE, im_visibility_updated_at DATETIME NULL, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,updated_at DATETIME NOT NULL)").Error)
			started := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
			old := started.Add(-time.Hour)
			require.NoError(t, db.Exec(`INSERT INTO knowledge_bases(id,tenant_id,deleted_at,im_visibility,updated_at) VALUES
    ('foreign',2,NULL,'tenant_public',?),('gone',1,CURRENT_TIMESTAMP,'tenant_public',?),
    ('bound',1,NULL,'restricted',?),('public',1,NULL,'restricted',?)`, old, old, old, old).Error)
			scope := octointegration.Scope{ID: "room", TenantID: 1, AccountID: "account", GroupID: "group", NameSource: "octo", SyncStatus: "verified", VerifiedAt: &old, UpdatedAt: old, MemberQuestionsEnabled: true}
			require.NoError(t, db.Create(&scope).Error)
			if tc.bound {
				require.NoError(t, db.Create(&octointegration.Binding{TenantID: 1, ScopeID: "room", KnowledgeBaseID: "bound", CreatedAt: old}).Error)
			}
			var page atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				var rows []syncedGroupMessage
				for i, offset := range []int64{-1, 5, 11, 29, 31}[:page.Load()] {
					rows = append(rows, syncedGroupMessage{
						ID: json.RawMessage(strconv.Itoa(101 + i)), Sequence: uint32(i + 1),
						Channel: "group", Kind: 2, Sender: "user", Timestamp: uint32(started.Unix() + offset),
						Payload: json.RawMessage(`{"type":1,"content":"question","mention":{"uids":["bot"]}}`),
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"messages": rows})
			}))
			t.Cleanup(server.Close)
			a.api.base = server.URL
			var delivered []string
			var cursors map[string]uint32
			poll := func(n int32) {
				t.Helper()
				page.Store(n)
				scopes, err := a.groupQuestionSyncScopes(t.Context(), "account")
				require.NoError(t, err)
				cursors = a.pollGroupQuestionScopes(t.Context(), scopes, cursors, started, func(_ context.Context, m *im.IncomingMessage) error {
					delivered = append(delivered, m.MessageID)
					return nil
				})
			}
			if tc.initiallyEmpty {
				poll(2)
				require.Empty(t, cursors)
			}
			grant := func(offset time.Duration) {
				t.Helper()
				require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public',im_visibility_updated_at=? WHERE id='public'", started.Add(offset)).Error)
			}
			// The +11s message was missed before the first eligible poll.
			grant(10 * time.Second)
			// A later profile/description save must not hide the missed +11s question.
			require.NoError(t, db.Exec("UPDATE knowledge_bases SET updated_at=? WHERE id='public'", started.Add(15*time.Second)).Error)
			poll(3)
			require.Equal(t, tc.want, delivered)
			if tc.bound {
				return
			}
			require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='public'").Error)
			if tc.initiallyEmpty {
				poll(4)
				require.Empty(t, cursors)
			}
			// Also cover a revoke and regrant entirely between polls.
			grant(30 * time.Second)
			poll(5)
			require.Equal(t, []string{"octo:bot:103", "octo:bot:105"}, delivered)
		})
	}
}
