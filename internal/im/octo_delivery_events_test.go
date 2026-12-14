package im

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestOctoDeliveryEventsHistoricalRelayOnly(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "events.db")), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.Exec(`
CREATE TABLE im_channels(id TEXT PRIMARY KEY, tenant_id INTEGER, platform TEXT, deleted_at DATETIME);
CREATE TABLE octo_message_inbox(tenant_id INTEGER,channel_id TEXT,message_id TEXT,state TEXT,attempts INTEGER,error_code TEXT,created_at DATETIME,updated_at DATETIME);
CREATE TABLE octo_relay_threads(tenant_id INTEGER,id TEXT,channel_id TEXT,user_id TEXT,scope_id TEXT,session_id TEXT);
CREATE TABLE octo_relay_turns(tenant_id INTEGER,thread_id TEXT,original_id TEXT);
CREATE TABLE sessions(tenant_id INTEGER,id TEXT,deleted_at DATETIME);
CREATE TABLE im_channel_sessions(tenant_id INTEGER,platform TEXT,im_channel_id TEXT,user_id TEXT,session_id TEXT,deleted_at DATETIME);
CREATE TABLE users(id TEXT,is_active BOOLEAN,deleted_at DATETIME);
CREATE TABLE tenant_members(tenant_id INTEGER,user_id TEXT,status TEXT,role TEXT,deleted_at DATETIME);
INSERT INTO im_channels VALUES ('ch',1,'octo',NULL);
INSERT INTO users VALUES ('web',TRUE,NULL);
INSERT INTO tenant_members VALUES(1,'web','active','admin',NULL);
INSERT INTO sessions VALUES (1,'historical',NULL),(1,'latest',NULL),(1,'deleted',CURRENT_TIMESTAMP),(2,'foreign',NULL);
INSERT INTO im_channel_sessions VALUES
 (1,'octo','ch','native','historical',CURRENT_TIMESTAMP),(1,'octo','ch','native','latest',NULL),
 (1,'octo','ch','native','deleted',NULL),(2,'octo','ch','native','foreign',NULL);
INSERT INTO octo_relay_threads VALUES
 (1,'t1','ch','native','scope','historical'),(1,'t2','ch','native','scope','latest'),
 (1,'t3','ch','native','scope','deleted'),(1,'t4','ch','other','scope','latest'),
 (2,'t5','ch','native','scope','foreign'),(1,'t6','other','native','scope','historical');
INSERT INTO octo_relay_turns VALUES
 (1,'t1','linked'),(1,'t1','linked'),(1,'t1','ambiguous'),(1,'t2','ambiguous'),
 (1,'t3','deleted'),(1,'t4','wrong-user'),(2,'t5','foreign'),(1,'t6','wrong-channel');
`).Error)
	for _, id := range []string{"linked", "ordinary", "ambiguous", "deleted", "wrong-user", "foreign", "wrong-channel"} {
		require.NoError(t, db.Exec("INSERT INTO octo_message_inbox VALUES(1,'ch',?,'delivered',1,'',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)", id).Error)
	}
	s := &Service{db: db}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "web")
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin)
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "web"})
	check := func(ctx context.Context, linked bool) {
		t.Helper()
		rows, err := s.OctoDeliveryEvents(ctx, 1, "ch")
		require.NoError(t, err)
		require.Len(t, rows, 7)
		for _, row := range rows {
			if linked && row.MessageID == "linked" {
				require.Equal(t, "historical", row.SessionID)
			} else {
				raw, err := json.Marshal(row)
				require.NoError(t, err)
				require.NotContains(t, string(raw), "session_id")
			}
		}
	}
	check(ctx, true)
	check(types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{}), false)
	check(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "web", ActingVia: "automation"}), false)
	check(context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer), false)
	check(context.WithValue(ctx, types.TenantIDContextKey, uint64(2)), false)
	require.NoError(t, db.Exec("UPDATE tenant_members SET status='suspended'").Error)
	check(ctx, false)
	require.NoError(t, db.Exec("DROP TABLE octo_relay_turns").Error)
	check(ctx, false)
}
