package im

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

type DeliveryEvent struct {
	MessageID string    `json:"message_id"`
	SessionID string    `json:"session_id,omitempty"`
	State     string    `json:"state"`
	Attempts  int       `json:"attempts"`
	ErrorCode string    `json:"error_code"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Service) OctoDeliveryEvents(ctx context.Context, tenant uint64, channelID string) ([]DeliveryEvent, error) {
	channel, err := s.GetChannelByIDAndTenant(channelID, tenant)
	if err != nil || channel == nil || channel.Platform != "octo" {
		return nil, ErrScopeDenied
	}
	rows := []DeliveryEvent{}
	err = s.db.WithContext(ctx).Table("octo_message_inbox").Select("message_id,state,attempts,error_code,created_at,updated_at").Where("tenant_id = ? AND channel_id = ?", tenant, channelID).Order("created_at DESC").Limit(100).Scan(&rows).Error
	if err == nil && len(rows) > 0 {
		s.attachDeliverySessions(ctx, tenant, channelID, rows)
	}
	return rows, err
}

// Only the relay ledger binds a native request to a specific historical
// session. The current user/channel mapping may already point elsewhere.
// A retired mapping still proves IM origin for admin console reads, just as
// sessionRepository.GetIMPlatform does. Never infer an ordinary QA request's
// session from timestamps, message content or its random request UUID.
func (s *Service) attachDeliverySessions(ctx context.Context, tenant uint64, channelID string, rows []DeliveryEvent) {
	caller, err := webOwnerCaller(ctx)
	tid, _ := types.TenantIDFromContext(ctx)
	if err != nil || caller.TenantID != tenant || tid != tenant || types.ActingViaFromContext(ctx) != "" ||
		types.SessionOwnerIDFromContext(ctx) != caller.UserID || !caller.Role.HasPermission(types.TenantRoleAdmin) ||
		!types.TenantRoleFromContext(ctx).HasPermission(types.TenantRoleAdmin) {
		return
	}
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].MessageID
	}
	db := s.db.WithContext(ctx)
	// Reject ambiguous histories before filtering by visibility. Fan-out to
	// several experts for one source session is still a unique association.
	unique := db.Table("octo_relay_turns AS r").
		Select("r.original_id AS message_id, MIN(h.session_id) AS session_id, MIN(h.user_id) AS user_id").
		Joins("JOIN octo_relay_threads AS h ON h.tenant_id=r.tenant_id AND h.id=r.thread_id").
		Where("r.tenant_id=? AND h.channel_id=? AND r.original_id IN ?", tenant, channelID, ids).
		Group("r.original_id").
		Having("COUNT(DISTINCT h.session_id)=1 AND COUNT(DISTINCT h.user_id)=1 AND COUNT(DISTINCT h.scope_id)=1")
	var matches []struct{ MessageID, SessionID string }
	err = db.Table("(?) AS proof", unique).Distinct("proof.message_id", "proof.session_id").
		Joins("JOIN sessions AS s ON s.id=proof.session_id AND s.tenant_id=? AND s.deleted_at IS NULL", tenant).
		Joins("JOIN im_channel_sessions AS m ON m.tenant_id=s.tenant_id AND m.session_id=s.id AND m.platform='octo' AND m.im_channel_id=? AND m.user_id=proof.user_id", channelID).
		Joins("JOIN tenant_members AS tm ON tm.tenant_id=s.tenant_id AND tm.user_id=? AND tm.status='active' AND tm.role IN ('admin','owner') AND tm.deleted_at IS NULL", caller.UserID).
		Joins("JOIN users AS u ON u.id=tm.user_id AND u.is_active=? AND u.deleted_at IS NULL", true).
		Scan(&matches).Error
	if err != nil {
		// Optional enrichment. Older schemas still serve delivery metadata.
		return
	}
	links := make(map[string]string, len(matches))
	for _, m := range matches {
		links[m.MessageID] = m.SessionID
	}
	for i := range rows {
		rows[i].SessionID = links[rows[i].MessageID]
	}
}
