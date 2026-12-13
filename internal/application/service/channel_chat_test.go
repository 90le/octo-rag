package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type channelChatAccessRepo struct {
	interfaces.MessageRepository
	checks        int
	tenant        uint64
	user, session string
	err           error
}

func (r *channelChatAccessRepo) CheckChannelChatAccess(
	_ context.Context, tenant uint64, user, session string,
) error {
	r.checks++
	r.tenant, r.user, r.session = tenant, user, session
	return r.err
}

func TestChannelChatAccessUsesWebOwner(t *testing.T) {
	repo := &channelChatAccessRepo{}
	service := &messageService{messageRepo: repo}
	caller := types.WithCaller(context.Background(), types.Caller{TenantID: 7, UserID: "alice", Role: types.TenantRoleViewer})
	principal := types.Principal{Type: types.PrincipalWebUser, ID: "alice"}
	noExecutionTenant := types.WithPrincipal(caller, principal)
	caller = types.WithExecutionTenant(caller, 7)
	web := types.WithPrincipal(caller, principal)
	for _, ctx := range []context.Context{
		context.Background(),
		caller,
		noExecutionTenant,
		types.WithExecutionTenant(web, 8),
		types.WithPrincipal(caller, types.Principal{Type: types.PrincipalWebUser, ID: "bob"}),
		types.WithPrincipal(caller, types.Principal{Type: types.PrincipalIMUser, ID: "alice"}),
		types.WithTenantAPIKeyScope(web, types.TenantAPIKeyScope{KeyID: 1, FullAccess: true}),
	} {
		require.ErrorIs(t, service.CheckChannelChatAccess(ctx, "session"), gorm.ErrRecordNotFound)
	}
	require.ErrorIs(t, service.CheckChannelChatAccess(web, ""), gorm.ErrRecordNotFound)
	require.Zero(t, repo.checks)
	require.NoError(t, service.CheckChannelChatAccess(web, "session"))
	require.Equal(t, 1, repo.checks)
	require.Equal(t, uint64(7), repo.tenant)
	require.Equal(t, "alice", repo.user)
	require.Equal(t, "session", repo.session)

	repo.err = gorm.ErrRecordNotFound
	require.ErrorIs(t, service.CheckChannelChatAccess(web, "session"), gorm.ErrRecordNotFound)
	repo.err = context.Canceled
	require.ErrorIs(t, service.CheckChannelChatAccess(web, "session"), context.Canceled)
	require.Equal(t, 3, repo.checks)
	service.messageRepo = nil
	require.ErrorIs(t, service.CheckChannelChatAccess(web, "session"), gorm.ErrRecordNotFound)
}

func TestOctoChannelProjectionAndConsoleAccess(t *testing.T) {
	sessions, db := newTestSessionService(t)
	require.NoError(t, db.AutoMigrate(&types.Message{}))
	for _, sql := range []string{
		"CREATE TABLE im_channel_sessions (session_id text, tenant_id integer, im_channel_id text, platform text)",
		"CREATE TABLE im_channel_web_owners (tenant_id integer, im_channel_id text, web_user_id text, deleted_at datetime)",
		"CREATE TABLE im_channels (id text, tenant_id integer, platform text, deleted_at datetime)",
		"CREATE TABLE tenant_members (tenant_id integer, user_id text, status text, deleted_at datetime)",
		"CREATE TABLE users (id text, is_active boolean, deleted_at datetime)",
		"INSERT INTO users VALUES ('alice',1,NULL)",
		"INSERT INTO tenant_members VALUES (7,'alice','active',NULL)",
		"INSERT INTO im_channels VALUES ('channel',7,'octo',NULL)",
		"INSERT INTO im_channel_web_owners VALUES (7,'channel','alice',NULL)",
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	messages := &messageService{messageRepo: repository.NewMessageRepository(db)}
	viewer := types.WithPrincipal(testSessionScopeContext(7, "alice"), types.Principal{
		Type: types.PrincipalWebUser, ID: "alice",
	})
	viewer = context.WithValue(viewer, types.TenantRoleContextKey, types.TenantRoleViewer)
	admin := context.WithValue(viewer, types.TenantRoleContextKey, types.TenantRoleAdmin)

	for _, owner := range []string{"", "alice"} {
		sess := &types.Session{TenantID: 7, UserID: owner, Title: "channel", HostWorkspaceDir: "local-dir"}
		require.NoError(t, db.Create(sess).Error)
		require.NoError(t, db.Exec("INSERT INTO im_channel_sessions VALUES (?,7,'channel','octo')", sess.ID).Error)
		_, err := sessions.GetOwnedSession(viewer, sess.ID)
		require.NoError(t, err)
		require.NoError(t, messages.CheckChannelChatAccess(viewer, sess.ID))
		_, err = sessions.GetSession(viewer, sess.ID)
		require.ErrorIs(t, err, apperrors.ErrSessionNotFound)
		history, _, err := messages.ReadChannelChat(viewer, sess.ID, 20, nil, "")
		require.NoError(t, err)
		require.Equal(t, sess.ID, history.ID)
		require.Empty(t, history.HostWorkspaceDir)
		full, err := sessions.GetSession(admin, sess.ID)
		require.NoError(t, err)
		require.Equal(t, "octo", full.IMPlatform)
		require.NoError(t, db.Exec("UPDATE im_channel_web_owners SET deleted_at=CURRENT_TIMESTAMP").Error)
		require.ErrorIs(t, messages.CheckChannelChatAccess(viewer, sess.ID), gorm.ErrRecordNotFound)
		_, _, err = messages.ReadChannelChat(viewer, sess.ID, 20, nil, "")
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
		require.NoError(t, db.Exec("UPDATE im_channel_web_owners SET deleted_at=NULL").Error)
	}
}
