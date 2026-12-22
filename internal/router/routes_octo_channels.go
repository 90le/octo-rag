package router

import (
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/handler/session"
)

// NewOctoChannelRoutes adds policy previews and event history to the native
// channel API. Owner bindings require a web account, even for full-access keys.
func NewOctoChannelRoutes(h *handler.IMHandler) (WorkspaceRoutes, error) {
	if h == nil {
		return nil, errors.New("octo channel routes require the IM handler")
	}
	return func(v1 *gin.RouterGroup, g *rbacGuards) {
		channels := g.apiKeyGroup(v1.Group("/im-channels"), apiKeyManageChannels(apiKeyFullAccess()))
		channels.POST("/octo-private-preview", g.Admin(), h.PreviewOctoPrivatePolicy)
		channels.GET("/:id/events", g.Admin(), h.IMChannelEvents)
		channels.GET("/:id/runtime-events", g.Viewer(), h.IMChannelRuntimeEvents)

		v1.POST("/im-channels/:id/octo-permissions", g.Admin(), h.PreviewOctoPermissions)
		v1.GET("/im-channels/:id/web-owner", g.Viewer(), h.GetWebOwner)
		pickups := v1.Group("/octo/original-pickups/:id", g.Viewer())
		pickups.GET("", h.DownloadOriginalPickup)
		pickups.GET("/status", h.OriginalPickupStatus)
		pickups.POST("/confirm", h.ConfirmOriginalPickup)
		v1.PUT("/im-channels/:id/web-owner", g.Admin(), h.BindWebOwner)
		v1.DELETE("/im-channels/:id/web-owner", g.Admin(), h.UnbindWebOwner)
	}, nil
}

// NewOctoSessionRoutes uses the native session and artifact policies. The
// handlers still verify the caller's access to each session and delivery.
func NewOctoSessionRoutes(h *session.Handler) (WorkspaceRoutes, error) {
	if h == nil {
		return nil, errors.New("octo session routes require the session handler")
	}
	return func(v1 *gin.RouterGroup, g *rbacGuards) {
		chat := apiKeyChat(apiKeyFullAccess())
		sessions := g.apiKeyGroup(v1.Group("/sessions", g.Viewer()), chat)
		sessions.POST("/:session_id/octo-reply", h.SendOctoManualReply)
		sessions.POST("/:session_id/messages/:message_id/relay-octo", h.RelayMessageToOcto)

		v1.PUT("/artifacts/favorite", g.Viewer(), h.SetArtifactFavorite)
		artifacts := g.apiKeyGroup(v1.Group("/artifacts", g.Viewer()), chat)
		artifacts.GET("/usage", h.GetArtifactUsage)
		artifacts.GET("/channels/:id/chat", h.ReadChannelChat)
		artifacts.GET("/channels/:id/messages/:message_id/:index/download", h.DownloadChannelArtifact)
		artifacts.GET("/channels/:id/messages/:message_id/:index/conversation", h.ReadChannelConversation)
		artifacts.DELETE("/channels/:id/messages/:message_id/:index", h.DeleteChannelArtifact)
	}, nil
}
