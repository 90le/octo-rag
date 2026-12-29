// Package shared defines common models, errors, authorization principals,
// turn carriers, and persistence helpers shared across octobusiness domains.
package shared

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// Prompt and action guidance constants for tool definitions.
const (
	ManagementActions = "create_kb, rename, save_draft, publish, delete_document, bind, unbind, delete_kb"
	KBResolutionHint  = "Call octo_configuration to resolve the intended knowledge base name/ID; do not ask the user for backend IDs."
	IssueFactsHint    = "Use facts already supplied by the user; clarify genuinely missing facts before registering."
)

// Callbacks captures external hooks wired onto the root Service.
type Callbacks struct {
	KB                       interfaces.KnowledgeBaseService
	Knowledge                interfaces.KnowledgeService
	Management               ManagementExecutor
	ReportPrincipal          func(context.Context, ReportSchedule) (context.Context, error)
	ReportDelivery           func(context.Context, ReportSchedule, *Report, *ReportArtifact) error
	BotDeliveryTargets       func(context.Context, uint64, string) (*BotDeliveryTargetsResponse, error)
	BotVerifyFriend          func(context.Context, uint64, string, string) (*BotFriendVerifyResult, error)
	MultiTargetDelivery      func(context.Context, uint64, string, DeliveryTarget, string, *Report, *ReportArtifact) (string, error)
	ResolveOctoUserNames     func(context.Context, uint64, string, []string) map[string]string
	FindOctoUIDsByNickname   func(uint64, string) []string
	ManualReplyDelivery      func(context.Context, ManualReplyTarget, string, string) (string, error)
	ManualReplyRecipientName func(context.Context, ManualReplyTarget) (string, error)
}

// Base holds shared persistence, service interfaces, and callback accessors
// injected into each domain subpackage without introducing subpackage cycles.
type Base struct {
	DB                     *gorm.DB
	KB                     interfaces.KnowledgeBaseService
	Knowledge              interfaces.KnowledgeService
	CallbacksProvider      func() Callbacks
	ReportCron             *cron.Cron
	ReportModels           QualityModelResolver
	QualityDiscoveryCursor *atomic.Uint64
}

// NewBase constructs a new Base instance.
func NewBase(db *gorm.DB, kb interfaces.KnowledgeBaseService, knowledge interfaces.KnowledgeService, provider func() Callbacks) *Base {
	return &Base{
		DB:                     db,
		KB:                     kb,
		Knowledge:              knowledge,
		CallbacksProvider:      provider,
		QualityDiscoveryCursor: new(atomic.Uint64),
	}
}

// WithDB executes the WithDB operation on Base.
func (b *Base) WithDB(tx *gorm.DB) *Base {
	if b == nil {
		return &Base{DB: tx, QualityDiscoveryCursor: new(atomic.Uint64)}
	}
	cp := *b
	cp.DB = tx
	return &cp
}

// Callbacks executes the Callbacks operation on Base.
func (b *Base) Callbacks() Callbacks {
	if b == nil || b.CallbacksProvider == nil {
		return Callbacks{}
	}
	return b.CallbacksProvider()
}

// KBService executes the KBService operation on Base.
func (b *Base) KBService() interfaces.KnowledgeBaseService {
	if cb := b.Callbacks(); cb.KB != nil {
		return cb.KB
	}
	if b == nil {
		return nil
	}
	return b.KB
}

// KnowledgeService executes the KnowledgeService operation on Base.
func (b *Base) KnowledgeService() interfaces.KnowledgeService {
	if cb := b.Callbacks(); cb.Knowledge != nil {
		return cb.Knowledge
	}
	if b == nil {
		return nil
	}
	return b.Knowledge
}

// Contains implements the Contains operation.
func Contains(ids []string, id string) bool {
	for _, item := range ids {
		if item == id {
			return true
		}
	}
	return false
}

// Digest implements the Digest operation.
func Digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// ValidText implements the ValidText operation.
func ValidText(s string, maxLen int) bool {
	return strings.TrimSpace(s) != "" && len(s) <= maxLen && !strings.ContainsRune(s, 0)
}

// FmtTenant implements the FmtTenant operation.
func FmtTenant(tenant uint64) string { return strconv.FormatUint(tenant, 10) }

// FirstNonEmpty implements the FirstNonEmpty operation.
func FirstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// BoolStr implements the BoolStr operation.
func BoolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// LimitQualityText implements the LimitQualityText operation.
func LimitQualityText(value string, size int) string {
	runes := []rune(value)
	if len(runes) > size {
		return string(runes[:size]) + "…"
	}
	return value
}

// DecimalNativeID implements the DecimalNativeID operation.
func DecimalNativeID(raw json.RawMessage) string {
	value := strings.Trim(string(raw), "\"")
	nonDecimal := strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) >= 0
	if value == "" || len(value) > 32 || nonDecimal {
		return ""
	}
	return value
}

// QualityIssueKey implements the QualityIssueKey operation.
func QualityIssueKey(issue *Issue) string {
	return Digest(QualityAction, FmtTenant(issue.TenantID), issue.ChannelID, issue.ScopeID,
		issue.KnowledgeBaseID, issue.MessageID, issue.Kind)
}

// OperationState implements the OperationState operation.
func OperationState(err error) string {
	switch {
	case err == nil:
		return "updated"
	case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, ErrDenied):
		return "unavailable"
	case errors.Is(err, ErrConflict):
		return "changed"
	case errors.Is(err, ErrRemediationChanged), errors.Is(err, ErrRetestUnavailable):
		return "verification_required"
	case errors.Is(err, ErrInvalid):
		return "invalid"
	default:
		return "failed"
	}
}

// CheckKB executes the CheckKB operation on Base.
func (b *Base) CheckKB(ctx context.Context, p Principal, id string, write bool) (*types.KnowledgeBase, error) {
	if !ValidText(id, 128) || (!p.Console && !write && !Contains(p.KnowledgeBaseIDs, id)) ||
		(write && !p.Console && !Contains(p.ManageKnowledgeBaseIDs, id)) {
		return nil, ErrDenied
	}
	var kb types.KnowledgeBase
	if err := b.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, id).First(&kb).Error; err != nil {
		return nil, err
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, id); err != nil {
		return nil, ErrDenied
	}
	return &kb, nil
}

// Audit implements the Audit operation.
func Audit(tx *gorm.DB, p Principal, action types.AuditAction, id string, details any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return tx.Create(
		&types.AuditLog{
			TenantID:    p.TenantID,
			ActorUserID: p.UserID,
			ActorRole:   "octo",
			Action:      action,
			ScopeType:   "octo_business",
			ScopeID:     id,
			Details:     types.JSON(b),
			CreatedAt:   time.Now(),
		},
	).Error
}

// InsertIssue implements the InsertIssue operation.
func InsertIssue(tx *gorm.DB, p Principal, row *Issue) error {
	key := row.IdempotencyKey
	if key == "" {
		key = Digest("issue", FmtTenant(p.TenantID), p.AccountID, p.ChannelID, p.ScopeID,
			p.UserID, row.MessageID, row.Kind)
	}
	row.ID = uuid.NewString()
	row.IdempotencyKey = key
	conflict := clause.OnConflict{Columns: []clause.Column{{Name: "idempotency_key"}}, DoNothing: true}
	result := tx.Clauses(conflict).Create(row)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		*row = Issue{}
		return tx.Where("idempotency_key = ?", key).First(row).Error
	}
	return Audit(tx, p, "octo.issue.created", row.ID, map[string]string{"kind": row.Kind, "scope_id": row.ScopeID})
}

// SaveProposal executes the SaveProposal operation on Base.
func (b *Base) SaveProposal(
	ctx context.Context, p Principal, action, kbID string, input any, preview map[string]any,
) (*Proposal, error) {
	payload, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	result, err := json.Marshal(preview)
	if err != nil {
		return nil, err
	}
	key := Digest("proposal", FmtTenant(p.TenantID), p.AccountID, p.ChannelID, p.ScopeID, p.UserID, p.MessageID, string(payload))
	row := Proposal{
		ID: "OP-" + uuid.NewString(), TenantID: p.TenantID, AccountID: p.AccountID,
		ChannelID: p.ChannelID, ScopeID: p.ScopeID, UserID: p.UserID, Action: action, KnowledgeBaseID: kbID,
		Payload: types.JSON(payload), Result: types.JSON(result), Status: "pending", SourceMessageID: p.MessageID,
		IdempotencyKey: key, ExpiresAt: time.Now().Add(15 * time.Minute),
	}
	err = b.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "idempotency_key"}}, DoNothing: true}).Create(&row)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			row = Proposal{}
			return tx.Where("idempotency_key = ?", key).First(&row).Error
		}
		details := map[string]string{"action": action, "knowledge_base_id": kbID}
		return Audit(tx, p, "octo.knowledge.proposed", row.ID, details)
	})
	if err == nil && row.Status == "pending" {
		row.ConfirmationCommand = "确认 " + row.ID
		row.CancellationCommand = "取消 " + row.ID
	}
	return &row, err
}

// IssueQuery executes the IssueQuery operation on Base.
func (b *Base) IssueQuery(ctx context.Context, p Principal, f IssueFilter) *gorm.DB {
	q := b.DB.WithContext(ctx).Model(&Issue{}).Where("tenant_id = ?", p.TenantID)
	if !p.Console {
		if !p.IsDirect && len(p.ReadIssueScopeIDs) > 0 {
			q = q.Where(
				"account_id = ? AND scope_id IN ? AND is_direct = ?",
				p.AccountID,
				append(append([]string(nil), p.ReadIssueScopeIDs...), p.ScopeID),
				false,
			)
		} else {
			q = q.Where("account_id = ? AND channel_id = ? AND scope_id = ? AND is_direct = ?",
				p.AccountID, p.ChannelID, p.ScopeID, p.IsDirect)
		}
		if p.IsDirect {
			q = q.Where("reporter_uid = ?", p.UserID)
		}
		issueKBs := append([]string(nil), p.KnowledgeBaseIDs...)
		if !p.IsDirect && len(p.ReadIssueScopeIDs) > 0 {
			issueKBs = append(issueKBs, p.ReadIssueKnowledgeBaseIDs...)
		}
		q = q.Where("knowledge_base_id IN ?", issueKBs)
	}
	if f.ScopeID != "" {
		q = q.Where("scope_id = ?", f.ScopeID)
	}
	if f.ChannelID != "" {
		q = q.Where("channel_id = ?", f.ChannelID)
	}
	switch f.SourceType {
	case "dm":
		q = q.Where("is_direct = ?", true)
	case "group":
		q = q.Where("is_direct = ? AND subarea_id = ''", false)
	case "subarea":
		q = q.Where("is_direct = ? AND subarea_id <> ''", false)
	}
	if f.ExactChannelID != "" {
		q = q.Where("channel_id = ? AND knowledge_base_id IN ?", f.ExactChannelID, f.ExactLibraries)
	}
	if f.KnowledgeBaseID != "" {
		q = q.Where("knowledge_base_id = ?", f.KnowledgeBaseID)
	}
	if f.Kind != "" {
		q = q.Where("kind = ?", f.Kind)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.OwnerUID == "unassigned" {
		q = q.Where("owner_uid = ''")
	} else if f.OwnerUID != "" {
		q = q.Where("owner_uid = ?", f.OwnerUID)
	}
	switch f.Visibility {
	case "open":
		q = q.Where("archive_state = '' AND status IN ?", []string{"open", "inprogress"})
	case "done":
		q = q.Where("archive_state = '' AND status IN ?", []string{"resolved", "closed"})
	case "mine":
		q = q.Where("archive_state = '' AND status IN ?", []string{"open", "inprogress"}).
			Where("id IN (?)",
				b.DB.Model(&RemediationRecord{}).Select("issue_id").Where("tenant_id = ? AND coordinator = ?",
					p.TenantID, p.UserID))
	case "archive", "trash":
		state := f.Visibility
		if state == "archive" {
			state = "archived"
		}
		q = q.Where("archive_state = ?", state)
	case "all":
		q = q.Where("archive_state <> 'trash'")
	case "detail":
	default:
		q = q.Where("archive_state = ''")
	}
	if f.Keyword != "" {
		like := "%" + strings.ToLower(strings.TrimSpace(f.Keyword)) + "%"
		uids := b.FindUIDsByNickname(ctx, p.TenantID, f.Keyword)
		if len(uids) > 0 {
			q = q.Where(
				"LOWER(title) LIKE ? OR LOWER(description) LIKE ? OR LOWER(reporter_name) LIKE ? OR "+
					"LOWER(owner_name) LIKE ? OR LOWER(scope_name) LIKE ? "+
					"OR reporter_uid IN ? OR owner_uid IN ?",
				like, like, like, like, like, uids, uids,
			)
		} else {
			q = q.Where(
				"LOWER(title) LIKE ? OR LOWER(description) LIKE ? "+
					"OR LOWER(reporter_name) LIKE ? OR LOWER(owner_name) LIKE ? OR LOWER(scope_name) LIKE ?",
				like, like, like, like, like,
			)
		}
	}
	if b.DB.Name() == "sqlite" && (f.From != nil || f.To != nil) {
		if f.From != nil {
			q = q.Where("julianday(created_at) >= julianday(?)", *f.From)
		}
		if f.To != nil {
			q = q.Where("julianday(created_at) < julianday(?)", *f.To)
		}
		return q
	}
	if f.From != nil {
		q = q.Where("created_at >= ?", *f.From)
	}
	if f.To != nil {
		q = q.Where("created_at < ?", *f.To)
	}
	return q
}

// OctoChannelIDsByAccount lists the tenant's Octo channels whose credentials
// name accountID, enabled ones first.
func OctoChannelIDsByAccount(ctx context.Context, db *gorm.DB, tenant uint64, accountID string) []string {
	if accountID == "" {
		return nil
	}
	var rows []struct {
		ID          string
		Credentials string
	}
	err := db.WithContext(ctx).Table("im_channels").Select("id, credentials").
		Where("tenant_id = ? AND platform = 'octo' AND deleted_at IS NULL", tenant).
		Order("enabled DESC, id").Scan(&rows).Error
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if OctoChannelAccountID(row.Credentials) == accountID {
			ids = append(ids, row.ID)
		}
	}
	return ids
}

// OctoChannelAccountID reads account_id out of a stored credentials document.
func OctoChannelAccountID(credentials string) string {
	var creds map[string]any
	if json.Unmarshal([]byte(credentials), &creds) != nil {
		return ""
	}
	accountID, _ := creds["account_id"].(string)
	if accountID == "" {
		return ""
	}
	plain, ok := utils.DecryptStoredSecretLenient(accountID)
	if !ok {
		return ""
	}
	return plain
}

// ResolveOctoNicknames executes the ResolveOctoNicknames operation on Base.
func (b *Base) ResolveOctoNicknames(
	ctx context.Context,
	tenant uint64,
	channelID string,
	uids []string,
) map[string]string {
	cb := b.Callbacks()
	if cb.ResolveOctoUserNames == nil || len(uids) == 0 {
		return nil
	}
	return cb.ResolveOctoUserNames(ctx, tenant, channelID, uids)
}

// FindUIDsByNickname executes the FindUIDsByNickname operation on Base.
func (b *Base) FindUIDsByNickname(ctx context.Context, tenant uint64, keyword string) []string {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	if kw == "" {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	add := func(uid string) {
		uid = strings.TrimSpace(uid)
		if uid != "" && !seen[uid] {
			seen[uid] = true
			out = append(out, uid)
		}
	}
	cb := b.Callbacks()
	if cb.FindOctoUIDsByNickname != nil {
		for _, uid := range cb.FindOctoUIDsByNickname(tenant, kw) {
			add(uid)
		}
	}
	if b.DB != nil {
		var contacts []Contact
		quiet := b.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
		if quiet.Where("tenant_id = ? AND (LOWER(name) LIKE ? OR LOWER(topic) LIKE ?)", tenant, "%"+kw+"%", "%"+kw+"%").
			Limit(50).
			Find(&contacts).
			Error == nil {
			for _, c := range contacts {
				add(c.UID)
			}
		}
	}
	return out
}

// ResolveConsoleUserNames executes the ResolveConsoleUserNames operation on Base.
func (b *Base) ResolveConsoleUserNames(ctx context.Context, userIDs []string) map[string]string {
	out := map[string]string{}
	if b.DB == nil || len(userIDs) == 0 {
		return out
	}
	uniq := make([]string, 0, len(userIDs))
	seen := map[string]bool{}
	for _, id := range userIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return out
	}
	var rows []struct {
		ID       string
		Username string
		Email    string
	}
	quiet := b.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	if err := quiet.Table("users").Select("id, username, email").Where("id IN ?", uniq).Find(&rows).Error; err != nil {
		return out
	}
	for _, r := range rows {
		name := strings.TrimSpace(r.Username)
		if name == "" {
			name = strings.TrimSpace(r.Email)
		}
		if name != "" {
			out[r.ID] = name
		}
	}
	return out
}

// ResolveConsoleUserName executes the ResolveConsoleUserName operation on Base.
func (b *Base) ResolveConsoleUserName(ctx context.Context, userID, fallback string) string {
	if userID == "" {
		return fallback
	}
	if names := b.ResolveConsoleUserNames(ctx, []string{userID}); names[userID] != "" {
		return names[userID]
	}
	if fallback != "" {
		return fallback
	}
	return userID
}

// ExpireIssueRetests implements the ExpireIssueRetests operation.
func ExpireIssueRetests(query *gorm.DB, now time.Time) error {
	return query.Where("state = 'running' AND created_at < ?", now.Add(-IssueRetestLease)).
		Updates(map[string]any{"state": "interrupted", "finished_at": now, "error_code": "interrupted"}).Error
}

// AddReportRetests executes the AddReportRetests operation on Base.
func (b *Base) AddReportRetests(
	ctx context.Context, issueIDs *gorm.DB, tenant uint64, from, to time.Time, metrics map[string]int64,
) error {
	for _, key := range []string{"completed", "failed", "verified", "unresolved", "insufficient"} {
		metrics["retest_"+key] = 0
	}
	base := b.DB.WithContext(ctx).Model(&RetestRecord{}).Where("tenant_id = ? AND issue_id IN (?)", tenant, issueIDs)
	var executions, reviews []struct {
		Key   string
		Count int64
	}
	if err := base.Session(&gorm.Session{}).Where("finished_at >= ? AND finished_at < ?", from, to).
		Select("state AS key, count(*) AS count").Group("state").Scan(&executions).Error; err != nil {
		return err
	}
	if err := base.Session(&gorm.Session{}).Where("reviewed_at >= ? AND reviewed_at < ?", from, to).
		Select("review_state AS key, count(*) AS count").Group("review_state").Scan(&reviews).Error; err != nil {
		return err
	}
	for _, run := range executions {
		if run.Key == "interrupted" {
			run.Key = "failed"
		}
		metrics["retest_"+run.Key] += run.Count
	}
	for _, review := range reviews {
		metrics["retest_"+review.Key] = review.Count
	}
	tested := base.Session(&gorm.Session{}).
		Where("plan_revision > 0 AND state = 'completed' AND finished_at >= ? AND finished_at < ?", from, to)
	var issuesTested, issuesNeedingWork int64
	if err := tested.Distinct("issue_id").Count(&issuesTested).Error; err != nil {
		return err
	}
	reviewed := base.Session(&gorm.Session{}).
		Where("plan_revision > 0 AND review_state IN ? AND reviewed_at >= ? AND reviewed_at < ?",
			[]string{"unresolved", "insufficient"}, from, to)
	if err := reviewed.Distinct("issue_id").Count(&issuesNeedingWork).Error; err != nil {
		return err
	}
	metrics["repair_tested_issues"], metrics["repair_needing_work"] = issuesTested, issuesNeedingWork
	return nil
}

var (
	knowledgeSchemaOnce  sync.Once
	knowledgePropSchemas map[string]json.RawMessage
)

// KnowledgeToolPropertySchemas is the single source of truth for Octo knowledge
// operation parameter schemas shared by the focused tools.
func KnowledgeToolPropertySchemas() map[string]json.RawMessage {
	knowledgeSchemaOnce.Do(func() {
		rawProps := map[string]any{
			"knowledge_base_id": map[string]any{
				"type":        "string",
				"description": "From octo_configuration. May be omitted for create issue only when there is one readable KB, and for rename/save_draft only when there is one manageable KB. Otherwise resolve the intended KB. For create_kb it is an optional readable template; omitting it uses the server default without granting template management.",
			},
			"issue_id": map[string]any{
				"type":        "string",
				"description": "Required for get/update. Resolve it with octo_issues action=list.",
			},
			"proposal_id": map[string]any{
				"type":        "string",
				"description": "Required for confirm/cancel. Use the OP-ID returned by preview; confirm requires the same user to actually send the confirmation.",
			},
			"kind": map[string]any{
				"type":        "string",
				"enum":        []string{"missing", "bug", "suggestion"},
				"description": "Required for create. missing needs verified appropriate evidence with no answer; source-code gaps need a source read, and release/integration gaps need document or source evidence. An outage is not a knowledge gap.",
			},
			"title": map[string]any{
				"type":        "string",
				"description": "Required for create; concise issue title. For knowledge changes use name instead.",
			},
			"description": map[string]any{
				"type":        "string",
				"description": "Required for create; verified facts from the conversation. It does not select a management action or replace action/name/content.",
			},
			"expected":         map[string]any{"type": "string"},
			"steps":            map[string]any{"type": "string"},
			"retrieval_status": map[string]any{"type": "string", "enum": []string{"no_answer", "answered", "error", "not_searched"}},
			"status": map[string]any{
				"type":        "string",
				"enum":        []string{"open", "inprogress", "resolved", "closed"},
				"description": "Required for update; optional filter for list/report.",
			},
			"note":      map[string]any{"type": "string"},
			"keyword":   map[string]any{"type": "string"},
			"from":      map[string]any{"type": "string", "description": "Inclusive RFC3339 timestamp."},
			"to":        map[string]any{"type": "string", "description": "Exclusive RFC3339 timestamp."},
			"page":      map[string]any{"type": "integer", "minimum": 1},
			"page_size": map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"rename", "save_draft", "publish", "delete_document", "create_kb", "bind", "unbind", "delete_kb"},
				"description": "Required. create_kb needs name; rename needs knowledge_base_id+name; save_draft needs knowledge_base_id+name+content (knowledge_id optional for a revision); publish needs knowledge_base_id+knowledge_id+name+content; delete_document needs knowledge_base_id+knowledge_id; bind/unbind/delete_kb need knowledge_base_id. Changes are previewed before confirmation.",
			},
			"knowledge_id": map[string]any{
				"type":        "string",
				"description": "Required for publish/delete_document; optional for save_draft revision. Resolve with document lookup tools.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Knowledge base/document name. Required for create_kb, rename, inline save_draft and publish.",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Exact document body, required for inline save_draft and publish. Retrieve existing content before proposing publication; do not invent missing facts.",
			},
		}
		knowledgePropSchemas = make(map[string]json.RawMessage, len(rawProps))
		for k, v := range rawProps {
			encoded, err := json.Marshal(v)
			if err != nil {
				panic(err)
			}
			knowledgePropSchemas[k] = encoded
		}
	})
	return maps.Clone(knowledgePropSchemas)
}

// ToolResult implements the ToolResult operation.
func ToolResult(result any, err error) (*types.ToolResult, error) {
	if err != nil {
		result := &types.ToolResult{Success: false, Error: err.Error()}
		var invalid *ToolArgumentError
		if errors.As(err, &invalid) {
			result.Data = map[string]any{"error_code": "invalid_arguments", "retryable": true}
		}
		return result, nil
	}
	b, e := json.Marshal(result)
	if e != nil {
		return nil, e
	}
	data := map[string]any{"result": result}
	if obj, ok := result.(map[string]any); ok {
		if file, exists := obj["report_file"]; exists {
			data["report_file"] = file
		}
	}
	return &types.ToolResult{Success: true, Output: string(b), Data: data}, nil
}

// DecodeTypedArgs implements the DecodeTypedArgs operation.
func DecodeTypedArgs(args json.RawMessage, dst any) error {
	if err := json.Unmarshal(args, dst); err != nil {
		return ArgumentError("Use one JSON object with the declared parameter types and fields. Correct the tool arguments instead of reporting a permission denial.")
	}
	return nil
}

// RequireToolText implements the RequireToolText operation.
func RequireToolText(field, value string, maxLen int, guidance string) error {
	if !ValidText(value, maxLen) {
		return ArgumentError(field + " is required, must not be blank, and must fit the field length limit. " + guidance)
	}
	return nil
}

// ValidateIDField implements the ValidateIDField operation.
func ValidateIDField(name, value string) error {
	if value != "" && (!ValidText(value, 128) || strings.TrimSpace(value) != value) {
		return ArgumentError(name + " must be a nonblank ID from configuration or lookup results, not a display name or an arbitrary value.")
	}
	return nil
}

// ValidateIssueFilterArgs implements the ValidateIssueFilterArgs operation.
func ValidateIssueFilterArgs(kind, status, keyword string, page, pageSize int, fromStr, toStr string) (*time.Time, *time.Time, error) {
	if kind != "" && kind != "missing" && kind != "bug" && kind != "suggestion" {
		return nil, nil, ArgumentError("kind must be missing, bug or suggestion, or omitted when no filter is needed.")
	}
	if page < 0 || page > 100000 || pageSize < 0 || pageSize > 200 {
		return nil, nil, ArgumentError("page must be within 1..100000 and page_size within 1..200, or omit them for defaults.")
	}
	if len(keyword) > 500 {
		return nil, nil, ArgumentError("keyword must be no longer than 500 bytes.")
	}
	if status != "" && status != "open" && status != "inprogress" && status != "resolved" && status != "closed" {
		return nil, nil, ArgumentError("status must be open, inprogress, resolved or closed.")
	}
	return ParseRFC3339Range(fromStr, toStr)
}

// ParseRFC3339Range implements the ParseRFC3339Range operation.
func ParseRFC3339Range(fromStr, toStr string) (*time.Time, *time.Time, error) {
	var fromTime, toTime *time.Time
	if fromStr != "" {
		v, err := time.Parse(time.RFC3339, fromStr)
		if err != nil {
			return nil, nil, ArgumentError("from must be an inclusive RFC3339 timestamp with timezone.")
		}
		fromTime = &v
	}
	if toStr != "" {
		v, err := time.Parse(time.RFC3339, toStr)
		if err != nil {
			return nil, nil, ArgumentError("to must be an exclusive RFC3339 timestamp with timezone.")
		}
		toTime = &v
	}
	if fromTime != nil && toTime != nil && !toTime.After(*fromTime) {
		return nil, nil, ArgumentError("to must be later than from; the start is inclusive and end exclusive.")
	}
	return fromTime, toTime, nil
}

// DefaultKnowledgeTarget implements the DefaultKnowledgeTarget operation.
func DefaultKnowledgeTarget(toolName, action, explicit string, principal Principal) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if toolName == ToolIssues && action == "create" && len(principal.KnowledgeBaseIDs) == 1 {
		return principal.KnowledgeBaseIDs[0]
	}
	if toolName == ToolKnowledgePreview && (action == "rename" || action == "save_draft") && len(principal.ManageKnowledgeBaseIDs) == 1 {
		return principal.ManageKnowledgeBaseIDs[0]
	}
	return explicit
}

// EnrichProposalResult implements the EnrichProposalResult operation.
func EnrichProposalResult(result *types.ToolResult, isPreview bool) error {
	if result == nil || !result.Success {
		return nil
	}
	var row map[string]any
	if json.Unmarshal([]byte(result.Output), &row) != nil {
		return nil
	}
	id, ok := row["id"].(string)
	if !ok || !strings.HasPrefix(id, "OP-") {
		return nil
	}
	row["proposal_id"] = id
	if isPreview {
		if expiry, ok := row["expires_at"].(string); ok {
			if at, parseErr := time.Parse(time.RFC3339Nano, expiry); parseErr == nil {
				local := at.In(time.FixedZone("北京时间", 8*60*60))
				row["expires_at"] = local.Format(time.RFC3339Nano)
				row["expires_at_display"] = local.Format("2006-01-02 15:04:05") + "（北京时间）"
			}
		}
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		return err
	}
	result.Output = string(encoded)
	if result.Data == nil {
		result.Data = map[string]any{}
	}
	result.Data["result"] = row
	return nil
}
