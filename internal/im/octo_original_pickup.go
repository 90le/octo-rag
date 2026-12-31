package im

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"github.com/Tencent/WeKnora/internal/types"
)

type pickupRecord struct {
	ID                                                          string
	TenantID                                                    uint64
	ChannelID, AccountID, SourceMessageID, FileKey, ClientMsgNo string
	Snapshot                                                    string
	ExpiresAt                                                   time.Time
}

func (pickupRecord) TableName() string { return "octo_original_pickups" }

type pickupUser struct {
	PickupID, UserID, NativeUID string
	Streamed                    int64
	TailFrom                    *int64
	ConfirmedAt                 *time.Time
}

func (pickupUser) TableName() string { return "octo_original_pickup_users" }

// Keep only native routing facts; the quote, attachments and original message
// contents must not become part of a downloadable record.
type pickupRoute struct{ UID, Chat, Group, Subarea, Kind string }

func pickupRouteOf(m *IncomingMessage) pickupRoute {
	subarea, _ := octoCanonicalSubarea(m)
	return pickupRoute{m.UserID, m.ChatID, m.Extra["octo_group_id"], subarea, m.Extra["octo_channel_type"]}
}

func (r pickupRoute) incoming() *IncomingMessage {
	m := &IncomingMessage{Platform: platformOcto, ChatType: ChatTypeGroup, UserID: r.UID, ChatID: r.Chat, Extra: map[string]string{"octo_group_id": r.Group, "octo_subarea_id": r.Subarea, "octo_channel_id": r.Chat, "octo_channel_type": r.Kind}}
	if r.Kind == "1" {
		m.ChatType = ChatTypeDirect
		m.Extra["octo_channel_id"] = r.UID
	}
	return m
}

type pickupSnapshot struct {
	Ref            types.KnowledgeOriginalRef
	Source, Target pickupRoute
	Origin         string
	TenantScoped   bool `json:"tenant_scoped,omitempty"`
}

func pickupOrigin() string {
	root := strings.TrimRight(strings.TrimSpace(os.Getenv("FRONTEND_BASE_URL")), "/")
	u, err := url.Parse(root)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(root, "\\# \r\n\t") || strings.Contains(u.Path, "..") {
		return ""
	}
	return root
}

// No request fields, names, e-mail addresses or model arguments are identity proof.
func pickupBindings(row pickupRecord) map[string]string {
	var list []struct {
		Tenant  uint64 `json:"tenant_id"`
		Channel string `json:"channel_id"`
		Account string `json:"account_id"`
		Native  string `json:"uid"`
		User    string `json:"user_id"`
	}
	// A nil map signals invalid configuration. Only a valid empty roster
	// (including an unset variable) permits tenant membership as the boundary.
	raw := strings.TrimSpace(os.Getenv("OCTO_ORIGINAL_PICKUP_IDENTITIES"))
	if raw != "" && (json.Unmarshal([]byte(raw), &list) != nil || list == nil) {
		return nil
	}
	ids := map[string]string{}
	seen := map[string]bool{}
	for _, pair := range list {
		if pair.Tenant == 0 || pair.Channel == "" || pair.Account == "" {
			return nil
		}
		if pair.Tenant != row.TenantID || pair.Channel != row.ChannelID || pair.Account != row.AccountID {
			continue
		}
		if pair.Native == "" || pair.User == "" || ids[pair.Native] != "" || seen[pair.User] || types.IsSyntheticUserID(pair.User) {
			return nil
		}
		ids[pair.Native] = pair.User
		seen[pair.User] = true
	}
	return ids
}

func activePickupUsers(db *gorm.DB, tenant uint64, users []string) bool {
	var n int64
	return len(users) > 0 && db.Model(&types.TenantMember{}).Joins("JOIN users ON users.id = tenant_members.user_id AND users.deleted_at IS NULL AND users.is_active = ?", true).
		Where("tenant_members.tenant_id=? AND tenant_members.status=? AND tenant_members.user_id IN ?", tenant, types.TenantMemberStatusActive, users).Count(&n).Error == nil && n == int64(len(users))
}

func pickupDB(ctx context.Context, db *gorm.DB) *gorm.DB {
	return db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard})
}

// PrepareOriginalPickup freezes the transfer under the existing file-delivery
// journal key. A new audience, source or revision cannot replace an old one.
func PrepareOriginalPickup(ctx context.Context, db *gorm.DB, channel, key, no string, in, dest *IncomingMessage, scope *ExecutionScope, ref types.KnowledgeOriginalRef) (string, error) {
	origin := pickupOrigin()
	if db == nil || origin == "" || in == nil || dest == nil || scope == nil || scope.AccountID == "" || !scope.AllowOriginalDelivery || scope.OpenOriginals != ref.PolicyRevision || !slices.Contains(scope.OriginalKnowledgeBaseIDs, ref.KnowledgeBaseID) || ref.TenantID == 0 || ref.Kind != "original" || ref.Size <= 0 || ref.Size > maxPickupBytes {
		return "", ErrScopeDenied
	}
	row := pickupRecord{ID: uuid.NewString(), TenantID: ref.TenantID, ChannelID: channel, AccountID: scope.AccountID, SourceMessageID: in.MessageID, FileKey: key, ClientMsgNo: no, ExpiresAt: time.Now().UTC().Add(time.Hour)}
	roster := scope.OriginalAudience
	if dest.ChatType == ChatTypeDirect {
		roster = []string{dest.UserID}
	}
	ids := pickupBindings(row)
	if ids == nil {
		return "", ErrScopeDenied
	}
	tenantScoped := len(ids) == 0
	raw, err := json.Marshal(pickupSnapshot{
		Ref: ref, Source: pickupRouteOf(in), Target: pickupRouteOf(dest), Origin: origin, TenantScoped: tenantScoped,
	})
	if err != nil {
		return "", ErrScopeDenied
	}
	row.Snapshot = string(raw)
	if tenantScoped {
		roster = nil // Progress is created only after a member passes the live checks.
	}
	users := make([]pickupUser, 0, len(roster))
	web := make([]string, 0, len(roster))
	for _, uid := range roster {
		if ids[uid] == "" {
			return "", ErrScopeDenied
		}
		users = append(users, pickupUser{PickupID: row.ID, UserID: ids[uid], NativeUID: uid})
		web = append(web, ids[uid])
	}
	err = pickupDB(ctx, db).Transaction(func(tx *gorm.DB) error {
		if !tenantScoped && !activePickupUsers(tx, row.TenantID, web) {
			return ErrScopeDenied
		}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 1 {
			if tenantScoped {
				return nil
			}
			return tx.CreateInBatches(users, 100).Error
		}
		var old pickupRecord
		if tx.Where("tenant_id=? AND channel_id=? AND source_message_id=? AND file_key=?", row.TenantID, channel, in.MessageID, key).Take(&old).Error != nil || old.ClientMsgNo != no || old.AccountID != row.AccountID || old.Snapshot != row.Snapshot || !old.ExpiresAt.After(time.Now()) {
			return ErrScopeDenied
		}
		row.ID = old.ID
		if tenantScoped {
			return nil
		}
		var existing []pickupUser
		if tx.Where("pickup_id=?", old.ID).Find(&existing).Error != nil || len(existing) != len(users) {
			return ErrScopeDenied
		}
		for _, u := range existing {
			if ids[u.NativeUID] != u.UserID || !slices.Contains(roster, u.NativeUID) {
				return ErrScopeDenied
			}
		}
		return nil
	})
	if err != nil {
		return "", ErrScopeDenied
	}
	return origin + "/platform/original-pickup/" + row.ID, nil
}

// OriginalPickup contains status for one verified user only.
type OriginalPickup struct {
	Name          string    `json:"name"`
	Size          int64     `json:"size"`
	SHA256        string    `json:"sha256"`
	ExpiresAt     time.Time `json:"expires_at"`
	DeliveryState string    `json:"delivery_state"`
	PickupState   string    `json:"pickup_state"`
	service       *Service
	row           pickupRecord
	user          pickupUser
	snap          pickupSnapshot
}

const maxPickupBytes int64 = 4 << 30

func pickupWebUser(ctx context.Context) (uint64, string, bool) {
	tenant, _ := types.TenantIDFromContext(ctx)
	user, ok := types.PrincipalFromContext(ctx)
	_, key := types.TenantAPIKeyScopeFromContext(ctx)
	_, dispatch := types.InternalDispatchFromContext(ctx)
	if tenant == 0 || dispatch || key || ctx.Err() != nil || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceWeb ||
		!ok || user.Type != types.PrincipalWebUser || user.ID == "" || types.IsSyntheticUserID(user.ID) {
		return 0, "", false
	}
	return tenant, user.ID, true
}

// OpenOriginalPickup requires a normal authenticated web session. The URL
// identifies a record only. A caller cannot supply a recipient UID.
func (s *Service) OpenOriginalPickup(ctx context.Context, id string) (*OriginalPickup, error) {
	tenant, userID, ok := pickupWebUser(ctx)
	if !ok || uuid.Validate(id) != nil || s == nil || s.db == nil {
		return nil, ErrScopeDenied
	}
	db := pickupDB(ctx, s.db)
	p := &OriginalPickup{service: s}
	if db.Where("tenant_id=? AND id=? AND expires_at>?", tenant, id, time.Now().UTC()).Take(&p.row).Error != nil || json.Unmarshal([]byte(p.row.Snapshot), &p.snap) != nil {
		return nil, ErrScopeDenied
	}
	ref := p.snap.Ref
	if ref.TenantID != tenant || ref.Kind != "original" || ref.Size <= 0 || ref.Size > maxPickupBytes || ref.SHA256 == "" || ref.SHA256 != ref.SourceSHA256 || ref.PolicyRevision == "" {
		return nil, ErrScopeDenied
	}
	var entry struct{ State, PlatformMessageID, ErrorCode string }
	if db.Table("octo_file_deliveries").Where("tenant_id=? AND channel_id=? AND source_message_id=? AND file_key=? AND client_msg_no=? AND content_hash=?", tenant, p.row.ChannelID, p.row.SourceMessageID, p.row.FileKey, p.row.ClientMsgNo, ref.SHA256).Take(&entry).Error != nil {
		return nil, ErrScopeDenied
	}
	switch entry.State {
	case "sent":
		if entry.PlatformMessageID == "" || entry.ErrorCode != "pickup" {
			return nil, ErrScopeDenied
		}
		p.DeliveryState = "sent"
	case "unknown":
		p.DeliveryState = "unknown"
	default:
		return nil, ErrScopeDenied
	}
	progress := db.Where("pickup_id=? AND user_id=?", id, userID)
	p.user = pickupUser{PickupID: id, UserID: userID}
	if !p.snap.TenantScoped && progress.Take(&p.user).Error != nil {
		return nil, ErrScopeDenied
	}
	if err := p.Check(ctx); err != nil {
		return nil, ErrScopeDenied
	}
	if p.snap.TenantScoped {
		// Both schemas require a unique, non-null (pickup_id, native_uid).
		// This storage key never identifies a native recipient or grants access.
		row := p.user
		row.NativeUID = "web:" + userID
		if db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error != nil ||
			progress.Where("native_uid=?", row.NativeUID).Omit("native_uid").Take(&p.user).Error != nil {
			return nil, ErrScopeDenied
		}
	}
	p.Name, p.Size, p.SHA256, p.ExpiresAt = ref.Name, ref.Size, ref.SHA256, p.row.ExpiresAt
	p.PickupState = "pending"
	switch {
	case p.user.ConfirmedAt != nil:
		p.PickupState = "confirmed"
	case p.user.Streamed == p.Size:
		p.PickupState = "streamed"
	case p.user.Streamed > 0 || p.user.TailFrom != nil:
		p.PickupState = "partial"
	}
	return p, nil
}

// Check revalidates Web membership and both native routes. A mapped pickup
// additionally requires the frozen identity and live recipient membership.
func (p *OriginalPickup) Check(ctx context.Context) error {
	if p == nil || p.service == nil || p.service.db == nil {
		return ErrScopeDenied
	}
	ref := p.snap.Ref
	db := pickupDB(ctx, p.service.db)
	tenant, userID, ok := pickupWebUser(ctx)
	if !ok || userID != p.user.UserID || tenant != ref.TenantID || tenant != p.row.TenantID {
		return ErrScopeDenied
	}
	if !p.row.ExpiresAt.After(time.Now()) || pickupOrigin() != p.snap.Origin || p.snap.Origin == "" || !activePickupUsers(db, tenant, []string{userID}) {
		return ErrScopeDenied
	}
	ids := pickupBindings(p.row)
	if ids == nil || (p.snap.TenantScoped && len(ids) != 0) || (!p.snap.TenantScoped && ids[p.user.NativeUID] != p.user.UserID) {
		return ErrScopeDenied
	}
	adapter, ch, active := p.service.GetChannelAdapter(p.row.ChannelID)
	auth, can := adapter.(ExecutionAuthorizer)
	if !active || !can || ch == nil || !ch.Enabled || ch.TenantID != tenant || ch.Platform != string(platformOcto) {
		return ErrScopeDenied
	}
	routes := []pickupRoute{p.snap.Source}
	if p.snap.Source != p.snap.Target {
		routes = append(routes, p.snap.Target)
	}
	for _, r := range routes {
		scope, err := auth.AuthorizeExecution(ctx, nil, r.incoming())
		if err != nil || scope == nil || scope.AccountID != p.row.AccountID || !scope.AllowOriginalDelivery || scope.OpenOriginals != ref.PolicyRevision || !slices.Contains(scope.OriginalKnowledgeBaseIDs, ref.KnowledgeBaseID) {
			return ErrScopeDenied
		}
		if !p.snap.TenantScoped && r == p.snap.Target {
			if (r.Kind == "1" && r.UID != p.user.NativeUID) || (r.Kind != "1" && !slices.Contains(scope.OriginalAudience, p.user.NativeUID)) {
				return ErrScopeDenied
			}
		}
	}
	sum, err := p.service.integrationPort().CheckOpenOriginal(ctx, tenant, ref.PolicyRevision, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID)
	if err != nil || sum != ref.SHA256 {
		return ErrScopeDenied
	}
	return nil
}

// The client can resume before a disconnected server writer exits. Persist a
// contiguous prefix and a suffix, in either order. A gap never grants confirmation.
func (p *OriginalPickup) record(ctx context.Context, start, end int64) error {
	if start < 0 || end <= start || end > p.Size {
		return ErrScopeDenied
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return pickupDB(write, p.service.db).Transaction(func(tx *gorm.DB) error {
		query := func() *gorm.DB {
			return tx.Model(&pickupUser{}).Where("pickup_id=? AND user_id=?", p.row.ID, p.user.UserID)
		}
		// Acquire the row's write lock on PostgreSQL and SQLite alike.
		locked := query().UpdateColumn("streamed", gorm.Expr("streamed"))
		if locked.Error != nil || locked.RowsAffected != 1 {
			return ErrScopeDenied
		}
		var u pickupUser
		if query().Take(&u).Error != nil {
			return ErrScopeDenied
		}
		prefix, tail := u.Streamed, p.Size
		if u.TailFrom != nil {
			tail = *u.TailFrom
		}
		if start <= prefix {
			prefix = max(prefix, end)
		}
		if end >= tail {
			tail = min(tail, start)
		}
		if prefix >= tail {
			prefix = p.Size
		}
		if prefix == u.Streamed && tail == p.Size {
			return nil
		}
		result := query().Updates(map[string]any{"streamed": prefix, "tail_from": tail})
		if result.Error != nil || result.RowsAffected != 1 {
			return ErrScopeDenied
		}
		return nil
	})
}

// ErrPickupPending means the transfer receipt has not caught up with the client.
var ErrPickupPending = errors.New("pickup receipt pending")

// Confirm records the recipient client's acknowledgement, not an HTTP start.
func (p *OriginalPickup) Confirm(ctx context.Context, hash string) error {
	if hash != p.SHA256 || p.Check(ctx) != nil {
		return ErrScopeDenied
	}
	if p.user.Streamed != p.Size {
		return ErrPickupPending
	}
	if p.user.ConfirmedAt != nil {
		return nil
	}
	result := pickupDB(ctx, p.service.db).Model(&pickupUser{}).Where("pickup_id=? AND user_id=? AND streamed=?", p.row.ID, p.user.UserID, p.Size).Update("confirmed_at", gorm.Expr("COALESCE(confirmed_at,?)", time.Now().UTC()))
	if result.Error != nil || result.RowsAffected != 1 {
		return ErrScopeDenied
	}
	return nil
}
