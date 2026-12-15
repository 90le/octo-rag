package repository

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// A bulk delete may include older versions. Refuse the entire operation when
// any of them is being sent or its persisted metadata cannot be understood.
func protectStagedArtifacts(tx *gorm.DB, mapping string, rows []types.MessageArtifactRecord) error {
	var current struct{ Metadata types.JSON }
	if err := tx.Table("im_channel_sessions").Select("*").Where("id = ?", mapping).Take(&current).Error; err != nil {
		return err
	}
	if len(current.Metadata) == 0 {
		return nil
	}
	var metadata struct {
		Outputs string `json:"octo_output_pointers_v1"`
	}
	if json.Unmarshal(current.Metadata, &metadata) != nil {
		return gorm.ErrRecordNotFound
	}
	if metadata.Outputs == "" {
		return nil
	}
	var pointers []struct {
		Message string
		Staged  bool
		Resends []struct {
			State string
			Until int64
		}
	}
	if json.Unmarshal([]byte(metadata.Outputs), &pointers) != nil {
		return gorm.ErrRecordNotFound
	}
	for _, pointer := range pointers {
		active := pointer.Staged
		for _, r := range pointer.Resends {
			if r.State == "pending" && r.Until > time.Now().Unix() {
				active = true
				break
			}
		}
		if active {
			for _, row := range rows {
				if row.MessageID == pointer.Message {
					return gorm.ErrRecordNotFound
				}
			}
		}
	}
	return nil
}

// Project only the state of this position of the exact saved version. Never
// return IM metadata, hashes, sender IDs or file URLs to the browser.
func artifactReceiptSQL(db *gorm.DB) (join, state, deadline string) {
	if db.Name() == "postgres" {
		return `LEFT JOIN LATERAL jsonb_array_elements(COALESCE(NULLIF(ics.metadata->>'octo_output_pointers_v1',''),'[]')::jsonb) AS p(entry)
            ON ics.platform='octo' AND p.entry->>'Message'=ma.message_id
            AND p.entry->'Hashes'->>ma.position=ma.content_hash AND ma.content_hash<>''`,
			`CASE WHEN p.entry->>'Staged'='true' THEN 'staged' ELSE p.entry->'States'->>ma.position END`,
			`COALESCE((p.entry->>'Expires')::bigint,0)`
	}
	return `LEFT JOIN json_each(CASE WHEN json_valid(ics.metadata) THEN json_extract(ics.metadata,'$.octo_output_pointers_v1') END) p
        ON ics.platform='octo' AND json_extract(p.value,'$.Message')=ma.message_id
        AND json_extract(p.value,'$.Hashes[' || ma.position || ']')=ma.content_hash AND ma.content_hash<>''`,
		`CASE WHEN json_extract(p.value,'$.Staged') THEN 'staged' ELSE json_extract(p.value,'$.States[' || ma.position || ']') END`,
		`COALESCE(json_extract(p.value,'$.Expires'),0)`
}

// listArtifactCenter extends the existing library's tenant, principal, channel
// and search predicates. The anchor itself must be a live row of this session.
func (r *messageRepository) listArtifactCenter(
	ctx context.Context, q *types.ArtifactLibraryQuery, exact *types.ArtifactCoordinate, where []string, args []any,
) ([]*types.ArtifactLibraryItem, int64, error) {
	items := make([]*types.ArtifactLibraryItem, 0)
	if q.WebOwnerID == "" || q.WebOwnerID != q.UserID || q.TenantID == 0 {
		return items, 0, nil
	}
	db := r.db.WithContext(ctx)
	filter := q.Center
	where = append(where, "(ics.id IS NULL OR "+unambiguousChannelSession+")")
	if exact != nil {
		where = append(where, "ma.session_id=? AND ma.message_id=? AND ma.position=?")
		args = append(args, exact.SessionID, exact.MessageID, exact.Index)
	}
	if a := filter.Anchor; a != nil {
		where = append(where, `ma.session_id=? AND EXISTS (
            SELECT 1 FROM message_artifacts anchor
            JOIN messages am ON am.id=anchor.message_id AND am.session_id=anchor.session_id AND am.deleted_at IS NULL
            WHERE anchor.session_id=ma.session_id AND anchor.message_id=? AND anchor.position=? AND anchor.deleted_at IS NULL
            AND (anchor.id=ma.id OR (anchor.source_path<>'' AND anchor.source_path=ma.source_path)))`)
		args = append(args, a.SessionID, a.MessageID, a.Index)
	}
	if filter.Task != "" {
		where = append(where, "(LOWER(s.title) LIKE LOWER(?) ESCAPE ? OR m.request_id=?)")
		args = append(args, "%"+escapeLikeKeyword(filter.Task)+"%", likeEscapeChar, filter.Task)
	}
	if filter.AgentID != "" {
		where = append(where, "COALESCE(NULLIF(m.agent_id,''),ics.agent_id,'')=?")
		args = append(args, filter.AgentID)
	}
	if !filter.From.IsZero() {
		where = append(where, "ma.created_at>=?")
		args = append(args, filter.From)
	}
	if !filter.To.IsZero() {
		where = append(where, "ma.created_at<=?")
		args = append(args, filter.To)
	}
	if filter.Favorite {
		where = append(where, "fav.user_id IS NOT NULL")
	}
	join, state, deadline := artifactReceiptSQL(db)
	args = append([]any{q.WebOwnerID}, args...)
	query := `WITH visible AS (
        SELECT ma.session_id,ma.message_id,ma.position,ma.url,ma.file_name,ma.file_type,ma.file_size,ma.source_path,
            ma.created_at,ma.id,ma.content_hash AS version_hash,m.created_at AS message_time,s.title AS session_title,
            ics.id IS NOT NULL AS im_channel_artifact, CASE WHEN ics.id IS NULL THEN 'web' ELSE 'channel' END AS source,
            COALESCE(ics.im_channel_id,'') AS channel_id,COALESCE(ics.platform,'') AS channel_platform,
            COALESCE(NULLIF(m.agent_id,''),ics.agent_id,'') AS agent_id,m.request_id,
            fav.user_id IS NOT NULL AS favorite, CASE WHEN ma.source_path='' THEN ma.id ELSE ma.source_path END AS version_key,
            ` + state + ` AS initial_state,` + deadline + ` AS resend_deadline
        FROM message_artifacts ma
        JOIN messages m ON m.id=ma.message_id AND m.session_id=ma.session_id AND m.deleted_at IS NULL
        JOIN sessions s ON s.id=ma.session_id
        LEFT JOIN im_channel_sessions ics ON ics.session_id=s.id
        LEFT JOIN octo_artifact_favorites fav ON fav.tenant_id=s.tenant_id AND fav.user_id=?
            AND fav.session_id=ma.session_id AND fav.message_id=ma.message_id
            AND fav.position=ma.position AND fav.content_hash=ma.content_hash
        ` + join + `
        WHERE ` + strings.Join(where, " AND ") + `
    ), versions AS (
        SELECT visible.*, CASE WHEN source='web' THEN 'saved'
            WHEN initial_state IN ('saved','staged','sent','failed') THEN initial_state ELSE 'unknown' END AS delivery_state,
            ROW_NUMBER() OVER (PARTITION BY session_id,version_key,url ORDER BY favorite DESC,created_at DESC,message_time DESC,position DESC,id DESC) AS occurrence
        FROM visible
    ), ranked AS (
        SELECT versions.*,COUNT(*) OVER (PARTITION BY session_id,version_key) AS version_count,
            ROW_NUMBER() OVER (PARTITION BY session_id,version_key ORDER BY created_at DESC,message_time DESC,position DESC,id DESC) AS version_rank
        FROM versions WHERE occurrence=1`
	if filter.DeliveryState != "" {
		query += " AND delivery_state=?"
		args = append(args, filter.DeliveryState)
	}
	query += ") "
	predicate := " FROM ranked"
	if filter.Anchor == nil && !filter.Favorite {
		predicate += " WHERE version_rank=1"
	}
	var total int64
	if err := db.Raw(query+"SELECT COUNT(*)"+predicate, args...).Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return items, 0, nil
	}
	size, page := max(1, min(q.PageSize, 100)), max(1, q.Page)
	if err := db.Raw(query+"SELECT *"+predicate+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...).Scan(&items).Error; err != nil {
		return nil, 0, err
	}
	var cutoff struct{ StartsAt time.Time }
	if err := db.Table("octo_artifact_retention").Where("id=1").Take(&cutoff).Error; err != nil {
		return nil, 0, err
	}
	days := types.ArtifactRetentionDays()
	now := time.Now().UTC()
	noticeHorizon := now.AddDate(0, 0, types.ArtifactExpiryNoticeDays())
	for _, item := range items {
		if item.ResendDeadline > 0 {
			deadline := time.Unix(item.ResendDeadline, 0).UTC()
			item.ExpiresAt = &deadline
		}
		if !cutoff.StartsAt.IsZero() && item.CreatedAt.After(cutoff.StartsAt) && item.Favorite != nil && !*item.Favorite && item.DeliveryState != "staged" {
			until := item.CreatedAt.UTC().AddDate(0, 0, days)
			item.RetainUntil = &until
			item.ExpiringSoon = until.After(now) && !until.After(noticeHorizon)
		}
	}
	return items, total, nil
}

// SetArtifactFavorite rechecks access even on removal and never makes a
// bookmark a grant. Revoked entries cannot be enumerated through this API.
func (r *messageRepository) SetArtifactFavorite(ctx context.Context, tenant uint64, user string, addr types.ArtifactCoordinate, favorite bool) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q := &types.ArtifactLibraryQuery{TenantID: tenant, UserID: user, WebOwnerID: user, Center: &types.ArtifactCenterFilter{}, PageSize: 1}
		rows, total, err := (&messageRepository{db: tx}).listArtifacts(ctx, q, &addr)
		if err != nil {
			return err
		}
		if total != 1 || len(rows) != 1 {
			return gorm.ErrRecordNotFound
		}
		f := types.ArtifactFavorite{TenantID: tenant, UserID: user, SessionID: addr.SessionID, MessageID: addr.MessageID, Position: addr.Index, ContentHash: rows[0].VersionHash}
		if favorite {
			return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&f).Error
		}
		return tx.Where("tenant_id=? AND user_id=? AND session_id=? AND message_id=? AND position=? AND content_hash=?",
			tenant, user, addr.SessionID, addr.MessageID, addr.Index, f.ContentHash).Delete(&types.ArtifactFavorite{}).Error
	})
}
