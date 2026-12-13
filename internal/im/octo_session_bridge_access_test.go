package im

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type sessionAccessAdapter struct {
	Adapter
	octoSessionBridgeAdapter
}

// A historical grant is insufficient to select a delivery adapter. A channel
// disabled after opening its Web session must still block text and file sends.
func TestOctoSessionBridgeRejectsDisabledChannel(t *testing.T) {
	channel := &IMChannel{ID: "channel", TenantID: 7, Platform: "octo", Enabled: true}
	adapter := &sessionAccessAdapter{}
	db := newLifecycleTestDB(t)
	for _, statement := range []string{
		`INSERT INTO im_channels (id,tenant_id,agent_id,platform,enabled) VALUES ('channel',7,'agent','octo',1)`,
		`CREATE TABLE im_channel_sessions (tenant_id integer,session_id text,im_channel_id text,platform text,
			user_id text,chat_id text,thread_id text,updated_at datetime,deleted_at datetime)`,
		`INSERT INTO im_channel_sessions VALUES (7,'session','channel','octo','member','group','',NULL,NULL)`,
		`CREATE TABLE octo_scopes (tenant_id integer,group_id text,subarea_id text,display_name text)`,
		`CREATE TABLE messages (session_id text,request_id text,created_at datetime)`,
	} {
		require.NoError(t, db.Exec(statement).Error)
	}
	service := &Service{db: db, channels: map[string]*channelState{
		channel.ID: {Channel: channel, Adapter: adapter},
	}}
	bridge := service.OctoSessionBridge()
	enabled, _, err := bridge.lookupAdapter(7, channel.ID)
	require.NoError(t, err)
	require.Same(t, adapter, enabled)
	_, _, err = bridge.lookupAdapter(8, channel.ID)
	require.Error(t, err)
	require.NoError(t, db.Exec("UPDATE im_channels SET enabled=0 WHERE id=?", channel.ID).Error)
	channel.Enabled = false
	disabled, _, err := bridge.lookupAdapter(7, channel.ID)
	require.Error(t, err)
	require.Nil(t, disabled)
	ctx := context.Background()
	_, origin, err := bridge.SendToSessionOrigin(ctx, 7, "session", "reply", false)
	require.ErrorContains(t, err, "disabled")
	require.NotNil(t, origin)
	require.Equal(t, channel.ID, origin.ChannelID)
	_, _, origin, err = bridge.SendFileToSessionOrigin(ctx, 7, "session", "file.txt", []byte("text"), "text/plain", false)
	require.ErrorContains(t, err, "disabled")
	require.NotNil(t, origin)
	require.Equal(t, channel.ID, origin.ChannelID)
}
