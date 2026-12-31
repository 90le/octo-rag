package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/database/dialect"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var ErrKnowledgeNotFound = errors.New("knowledge not found")

// likeEscapeChar is the SQL ESCAPE character paired with escapeLikeKeyword.
const likeEscapeChar = `\`

// escapeLikeKeyword escapes SQL LIKE wildcards (%, _) in a keyword
// so they are treated as literal characters.
func escapeLikeKeyword(keyword string) string {
	keyword = strings.ReplaceAll(keyword, `\`, `\\`)
	keyword = strings.ReplaceAll(keyword, "%", `\%`)
	keyword = strings.ReplaceAll(keyword, "_", `\_`)
	return keyword
}

// omitFieldsOnUpdate defines fields to omit when updating knowledge.
//
// PendingSubtasksCount is deliberately omitted from every full-row Save:
// it is an orchestration counter owned exclusively by the atomic helpers
// SetFinalizing (seed), FinalizeSubtask (decrement+promote) and the
// explicit UpdateKnowledgeColumns resets (cancel/reparse). A generic
// UpdateKnowledge call persists the WHOLE in-memory struct, so any
// concurrent enrichment subtask that loaded the row, did slow work
// (e.g. an LLM call), then saved an unrelated field would otherwise
// write back the STALE counter it read at load time — clobbering the
// decrements other subtasks performed in the meantime. That made the
// counter jump back up and never reach zero (the "stuck
// pending_subtasks_count / never promoted to completed" bug). Omitting
// the column here means Save can never touch it.
var omitFieldsOnUpdate = []string{"DeletedAt", "PendingSubtasksCount", "ActiveParseGeneration"}

// knowledgeRepository implements knowledge base and knowledge repository interface
type knowledgeRepository struct {
	db *gorm.DB
}

// NewKnowledgeRepository creates a new knowledge repository
func NewKnowledgeRepository(db *gorm.DB) interfaces.KnowledgeRepository {
	return &knowledgeRepository{db: db}
}

func normalizeKnowledgeTimes(knowledge *types.Knowledge) {
	if knowledge == nil {
		return
	}
	knowledge.CreatedAt = normalizeTimeUTC(knowledge.CreatedAt)
	knowledge.UpdatedAt = normalizeTimeUTC(knowledge.UpdatedAt)
	knowledge.ProcessedAt = normalizeTimePtrUTC(knowledge.ProcessedAt)
}

// CreateKnowledge creates knowledge
func (r *knowledgeRepository) CreateKnowledge(ctx context.Context, knowledge *types.Knowledge) error {
	knowledge.ErrorMessage = common.CleanInvalidUTF8(knowledge.ErrorMessage)
	normalizeKnowledgeTimes(knowledge)
	err := r.db.WithContext(ctx).Create(knowledge).Error
	return err
}

// GetKnowledgeByID gets knowledge
func (r *knowledgeRepository) GetKnowledgeByID(
	ctx context.Context,
	tenantID uint64,
	id string,
) (*types.Knowledge, error) {
	var knowledge types.Knowledge
	if err := r.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&knowledge).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrKnowledgeNotFound
		}
		return nil, err
	}
	return &knowledge, nil
}

// GetKnowledgeByIDOnly returns knowledge by ID without tenant filter (for permission resolution).
func (r *knowledgeRepository) GetKnowledgeByIDOnly(ctx context.Context, id string) (*types.Knowledge, error) {
	var knowledge types.Knowledge
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&knowledge).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrKnowledgeNotFound
		}
		return nil, err
	}
	return &knowledge, nil
}

// ListKnowledgeByKnowledgeBaseID lists all knowledge in a knowledge base
func (r *knowledgeRepository) ListKnowledgeByKnowledgeBaseID(
	ctx context.Context, tenantID uint64, kbID string,
) ([]*types.Knowledge, error) {
	var knowledges []*types.Knowledge
	if err := r.db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID).
		Order("created_at DESC").Find(&knowledges).Error; err != nil {
		return nil, err
	}
	return knowledges, nil
}

// ListKnowledgeProfileRows selects only the columns the knowledge-base
// description aggregation needs. Documents still in "finalizing" are
// included on purpose: their title and file type already count, and the
// summary task that completes them re-triggers the aggregation with their
// profile attached.
func (r *knowledgeRepository) ListKnowledgeProfileRows(
	ctx context.Context, tenantID uint64, kbID string,
) ([]*types.KnowledgeProfileRow, error) {
	var rows []*types.KnowledgeProfileRow
	err := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Select("id", "title", "file_name", "file_type", "folder_path", "created_at", "profile").
		Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID).
		Where("parse_status IN ?", []string{types.ParseStatusCompleted, types.ParseStatusFinalizing}).
		Where("enable_status = ?", "enabled").
		Order("created_at ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// applyKnowledgeListFilter applies the optional filter dimensions of
// KnowledgeListFilter to a GORM query. Tenant / knowledge base scoping must be
// applied by the caller before invoking this helper.
func applyKnowledgeListFilter(query *gorm.DB, filter types.KnowledgeListFilter) *gorm.DB {
	if len(filter.TagIDs) > 0 {
		query = query.Where(
			"knowledges.id IN (SELECT knowledge_id FROM knowledge_tag_relations WHERE tag_id IN (?))",
			filter.TagIDs,
		)
	}
	if filter.Keyword != "" {
		// Case-insensitive (LOWER … LIKE LOWER) so keyword search matches
		// regardless of the stored casing — consistent with the sibling
		// LOWER() filters in this file and with the client-side `search kb`
		// / `search sessions` filters. Plain LIKE is case-sensitive in
		// Postgres, which surprised callers searching with lowercase.
		escaped := strings.ToLower(escapeLikeKeyword(filter.Keyword))
		query = query.Where(
			"(LOWER(file_name) LIKE ? ESCAPE ? OR LOWER(title) LIKE ? ESCAPE ?)",
			"%"+escaped+"%", likeEscapeChar, "%"+escaped+"%", likeEscapeChar,
		)
	}
	// FileType and Source share the same special-case routing onto `type` for
	// the "manual" / "url" values, so callers can pick either control.
	applyTypeOrFileType := func(q *gorm.DB, val string) *gorm.DB {
		switch val {
		case "":
			return q
		case "manual", "url":
			return q.Where("type = ?", val)
		default:
			return q.Where("file_type = ?", val)
		}
	}
	query = applyTypeOrFileType(query, filter.FileType)
	if filter.Source != "" {
		switch filter.Source {
		case "manual", "url":
			query = query.Where("type = ?", filter.Source)
		default:
			query = query.Where("channel = ?", filter.Source)
		}
	}
	if filter.ParseStatus != "" {
		query = query.Where("parse_status = ?", filter.ParseStatus)
	} else {
		// Hide rows that are mid-deletion so an async delete never lingers in the
		// document list as if it were a normal entry (issue #2192). The delete
		// pipeline marks the row `deleting` before tearing down its resources; a
		// row whose delete task exhausts its retries is flipped to `failed` by the
		// dead-letter callback and stays visible so the failure remains actionable.
		query = query.Where("parse_status <> ?", types.ParseStatusDeleting)
	}
	if !filter.UpdatedFrom.IsZero() {
		query = query.Where("updated_at >= ?", filter.UpdatedFrom.UTC())
	}
	if !filter.UpdatedTo.IsZero() {
		query = query.Where("updated_at <= ?", filter.UpdatedTo.UTC())
	}
	switch filter.FolderScope {
	case types.FolderScopeExact:
		query = query.Where("folder_path = ?", filter.FolderPath)
	case types.FolderScopeSubtree:
		// An empty path means "the whole knowledge base", so no predicate is
		// needed; otherwise match the folder itself plus everything below it.
		if filter.FolderPath != "" {
			query = query.Where(
				"(folder_path = ? OR folder_path LIKE ? ESCAPE ?)",
				filter.FolderPath,
				escapeLikeKeyword(filter.FolderPath)+"/%",
				likeEscapeChar,
			)
		}
	}
	return query
}

// knowledgeListOrderClause 只从固定白名单生成排序语句，避免将请求参数直接拼入 SQL。
func knowledgeListOrderClause(filter types.KnowledgeListFilter) string {
	// 零值保留仓储层和公开接口原有的创建时间倒序行为。
	column := "created_at"
	switch filter.SortBy {
	case types.KnowledgeListSortByUpdatedAt:
		column = "updated_at"
	case types.KnowledgeListSortByFileName:
		// 与前端展示名称保持一致：文件名为空时依次使用标题和来源。
		column = "LOWER(COALESCE(NULLIF(file_name, ''), NULLIF(title, ''), source))"
	}

	direction := "DESC"
	if filter.SortOrder == types.KnowledgeListSortAscending {
		direction = "ASC"
	}
	return fmt.Sprintf("%s %s", column, direction)
}

// ListPagedKnowledgeByKnowledgeBaseID lists all knowledge in a knowledge base with pagination
func (r *knowledgeRepository) ListPagedKnowledgeByKnowledgeBaseID(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	page *types.Pagination,
	filter types.KnowledgeListFilter,
) ([]*types.Knowledge, int64, error) {
	var knowledges []*types.Knowledge
	var total int64

	scope := func(q *gorm.DB) *gorm.DB {
		return applyKnowledgeListFilter(
			q.Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID),
			filter,
		)
	}

	if err := scope(r.db.WithContext(ctx).Model(&types.Knowledge{})).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	if err := scope(r.db.WithContext(ctx)).
		Order(knowledgeListOrderClause(filter)).
		// 相同排序值使用主键兜底，保证 OFFSET 分页顺序稳定。
		Order("id ASC").
		Offset(page.Offset()).
		Limit(page.Limit()).
		Find(&knowledges).Error; err != nil {
		return nil, 0, err
	}

	return knowledges, total, nil
}

// ListKnowledgeFolderCounts aggregates how many knowledge entries live directly
// in each folder of a knowledge base. Rows mid-deletion are excluded so the
// sidebar tree counts match the document list.
func (r *knowledgeRepository) ListKnowledgeFolderCounts(
	ctx context.Context,
	tenantID uint64,
	kbID string,
) ([]*types.KnowledgeFolderCount, error) {
	var counts []*types.KnowledgeFolderCount
	if err := r.db.WithContext(ctx).
		Model(&types.Knowledge{}).
		Select("folder_path AS folder_path, COUNT(*) AS count").
		Where("tenant_id = ? AND knowledge_base_id = ? AND parse_status <> ?",
			tenantID, kbID, types.ParseStatusDeleting).
		Group("folder_path").
		Find(&counts).Error; err != nil {
		return nil, err
	}
	return counts, nil
}

// UpdateKnowledgeFolderPath files the given knowledge entries under folderPath.
// Only the display/navigation column is touched: chunks, embeddings and the
// stored file are unaffected, which is why re-filing needs no re-processing.
// Returns the number of affected rows.
func (r *knowledgeRepository) UpdateKnowledgeFolderPath(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	ids []string,
	folderPath string,
) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result := r.db.WithContext(ctx).
		Model(&types.Knowledge{}).
		Where("tenant_id = ? AND knowledge_base_id = ? AND id IN (?)", tenantID, kbID, ids).
		Updates(map[string]interface{}{"folder_path": folderPath, "updated_at": time.Now().UTC()})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

// RenameKnowledgeFolderPath rewrites folder_path for a folder and every folder
// below it, which is how a folder rename or move is applied. Renaming onto an
// existing path merges the two folders. Returns the number of affected rows.
func (r *knowledgeRepository) RenameKnowledgeFolderPath(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	from string,
	to string,
) (int64, error) {
	if from == "" {
		return 0, errors.New("source folder path is required")
	}

	// The rewrite is done row by row rather than with SQL string functions so it
	// behaves identically on PostgreSQL and SQLite.
	var rows []*types.Knowledge
	if err := r.db.WithContext(ctx).
		Select("id", "folder_path").
		Where("tenant_id = ? AND knowledge_base_id = ? AND (folder_path = ? OR folder_path LIKE ? ESCAPE ?)",
			tenantID, kbID, from, escapeLikeKeyword(from)+"/%", likeEscapeChar).
		Find(&rows).Error; err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}

	// Group by destination so each distinct rewrite is a single UPDATE.
	byTarget := map[string][]string{}
	for _, row := range rows {
		suffix := strings.TrimPrefix(row.FolderPath, from)
		byTarget[types.NormalizeKnowledgeFolderPath(to+suffix)] = append(
			byTarget[types.NormalizeKnowledgeFolderPath(to+suffix)], row.ID)
	}

	var affected int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for target, targetIDs := range byTarget {
			result := tx.Model(&types.Knowledge{}).
				Where("tenant_id = ? AND knowledge_base_id = ? AND id IN (?)", tenantID, kbID, targetIDs).
				Updates(map[string]interface{}{"folder_path": target, "updated_at": time.Now().UTC()})
			if result.Error != nil {
				return result.Error
			}
			affected += result.RowsAffected
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}

// UpdateKnowledge updates knowledge
func (r *knowledgeRepository) UpdateKnowledge(ctx context.Context, knowledge *types.Knowledge) error {
	knowledge.ErrorMessage = common.CleanInvalidUTF8(knowledge.ErrorMessage)
	normalizeKnowledgeTimes(knowledge)
	omit := omitFieldsOnUpdate
	// Legacy/unit-test schemas created before custom_metadata should continue
	// to support unrelated updates when the caller did not provide the field.
	if knowledge.CustomMetadata == nil {
		omit = append(append([]string{}, omitFieldsOnUpdate...), "custom_metadata")
	}
	err := r.db.WithContext(ctx).Omit(omit...).Save(knowledge).Error
	return err
}

// UpdateKnowledgeBatch updates knowledge items in batch
func (r *knowledgeRepository) UpdateKnowledgeBatch(ctx context.Context, knowledgeList []*types.Knowledge) error {
	if len(knowledgeList) == 0 {
		return nil
	}
	for _, knowledge := range knowledgeList {
		if knowledge != nil {
			knowledge.ErrorMessage = common.CleanInvalidUTF8(knowledge.ErrorMessage)
			normalizeKnowledgeTimes(knowledge)
		}
	}
	return r.db.Debug().WithContext(ctx).Omit(omitFieldsOnUpdate...).Save(knowledgeList).Error
}

// DeleteKnowledge deletes knowledge
func (r *knowledgeRepository) DeleteKnowledge(ctx context.Context, tenantID uint64, id string) error {
	return r.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).Delete(&types.Knowledge{}).Error
}

// DeleteKnowledge deletes knowledge
func (r *knowledgeRepository) DeleteKnowledgeList(ctx context.Context, tenantID uint64, ids []string) error {
	return r.db.WithContext(ctx).Where("tenant_id = ? AND id in ?", tenantID, ids).Delete(&types.Knowledge{}).Error
}

// GetKnowledgeBatch gets knowledge in batch
func (r *knowledgeRepository) GetKnowledgeBatch(
	ctx context.Context, tenantID uint64, ids []string,
) ([]*types.Knowledge, error) {
	var knowledge []*types.Knowledge
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Find(&knowledge).Error; err != nil {
		return nil, err
	}
	return knowledge, nil
}

// GetKnowledgeBatchByIDOnly gets knowledge in batch without a tenant filter.
func (r *knowledgeRepository) GetKnowledgeBatchByIDOnly(
	ctx context.Context, ids []string,
) ([]*types.Knowledge, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var knowledge []*types.Knowledge
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&knowledge).Error; err != nil {
		return nil, err
	}
	return knowledge, nil
}

// CheckKnowledgeExists checks if knowledge already exists
func (r *knowledgeRepository) CheckKnowledgeExists(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	params *types.KnowledgeCheckParams,
) (bool, *types.Knowledge, error) {
	// Failed rows never block a retry, and neither do rows whose deletion is
	// in flight: a deleting row is on its way out, so an upload landing while
	// the async delete task is still queued/running ends with exactly one
	// live row whichever way the task concludes (success soft-deletes the old
	// row; exhaustion marks it failed). Letting deleting rows block the
	// duplicate check turned a task that never finishes into a permanent
	// "document already exists" that only manual SQL could clear (issue #3338).
	query := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where("tenant_id = ? AND knowledge_base_id = ? AND parse_status NOT IN ?",
			tenantID, kbID, []string{"failed", "deleting"})

	if params.ExcludeKnowledgeID != "" {
		query = query.Where("id <> ?", params.ExcludeKnowledgeID)
	}

	switch params.Type {
	case "file":
		if params.DataSourceID != "" && params.ExternalID != "" {
			query = query.Where("metadata->>'datasource_id' = ? AND metadata->>'external_id' = ?",
				params.DataSourceID, params.ExternalID)
		}
		// File content is only a duplicate within the same file type. This keeps
		// same-content documents with distinct formats (for example, .md and
		// .txt) available as separate knowledge items.
		if params.FileHash != "" {
			var knowledge types.Knowledge
			duplicateQuery := query.Where("type = ? AND file_hash = ?", "file", params.FileHash)
			if params.FileType != "" {
				duplicateQuery = duplicateQuery.Where("LOWER(file_type) = ?", strings.ToLower(params.FileType))
			}
			err := duplicateQuery.First(&knowledge).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return false, nil, nil
				}
				return false, nil, err
			}
			return true, &knowledge, nil
		}

		// If no hash or hash doesn't match, use filename, size, and file type.
		if params.FileName != "" && params.FileSize > 0 {
			var knowledge types.Knowledge
			duplicateQuery := query.Where(
				"type = ? AND file_name = ? AND file_size = ?",
				"file", params.FileName, params.FileSize,
			)
			if params.FileType != "" {
				duplicateQuery = duplicateQuery.Where("LOWER(file_type) = ?", strings.ToLower(params.FileType))
			}
			err := duplicateQuery.First(&knowledge).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return false, nil, nil
				}
				return false, nil, err
			}
			return true, &knowledge, nil
		}
	case "url":
		// If file hash exists, prioritize exact match using hash
		if params.FileHash != "" {
			var knowledge types.Knowledge
			err := query.Where("type = 'url' AND file_hash = ?", params.FileHash).First(&knowledge).Error
			if err == nil && knowledge.ID != "" {
				return true, &knowledge, nil
			}
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return false, nil, err
			}
		}

		if params.URL != "" {
			var knowledge types.Knowledge
			err := query.Where("type = 'url' AND source = ?", params.URL).First(&knowledge).Error
			if err == nil && knowledge.ID != "" {
				return true, &knowledge, nil
			}
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return false, nil, err
			}
		}
		return false, nil, nil
	}

	// No valid parameters, default to not existing
	return false, nil, nil
}

// AminusB returns the IDs of knowledge in A that have no counterpart in B,
// comparing by file_hash as a MULTISET rather than a plain set.
//
// A plain "file_hash NOT IN (SELECT file_hash FROM B)" only asks whether a
// hash exists in B at all, so once a KB accumulates several rows sharing the
// same file_hash (e.g. the same file ingested multiple times), the diff can
// never reconcile the *count* difference: two KBs with identical distinct-hash
// sets but different row counts produce an empty diff in both directions, and
// a clone target can never converge to the source. This also breaks on MySQL
// when B contains a NULL file_hash, because NOT IN then yields no rows at all.
//
// The multiset diff is computed in Go rather than SQL: we only pull
// (id, file_hash) for A plus per-hash counts for B, then keep A's surplus
// copies. This avoids window functions (unsupported on MySQL 5.7 / MariaDB)
// and the O(n^2) correlated-subquery ranking that would otherwise be needed
// there. Clone is a background job over at most a few thousand rows, so the
// two lightweight two-column reads are cheap.
//
// Rows with a NULL/empty file_hash carry no reliable identity (unparsed /
// passage knowledge), so they are always treated as present-only-in-A to
// avoid collapsing distinct rows into one.
func (r *knowledgeRepository) AminusB(
	ctx context.Context,
	Atenant uint64, A string,
	Btenant uint64, B string,
) ([]string, error) {
	type hashRow struct {
		ID       string
		FileHash string
	}
	// Order so the retained (matched) copies are the earliest ones and the
	// surplus we return is deterministic across runs.
	var aRows []hashRow
	if err := r.db.WithContext(ctx).
		Model(&types.Knowledge{}).
		Select("id, file_hash").
		Where("tenant_id = ? AND knowledge_base_id = ?", Atenant, A).
		Order("file_hash, created_at, id").
		Find(&aRows).Error; err != nil {
		return nil, err
	}

	type hashCount struct {
		FileHash string
		Cnt      int
	}
	var bCounts []hashCount
	if err := r.db.WithContext(ctx).
		Model(&types.Knowledge{}).
		Select("file_hash, COUNT(*) AS cnt").
		Where("tenant_id = ? AND knowledge_base_id = ?", Btenant, B).
		Group("file_hash").
		Find(&bCounts).Error; err != nil {
		return nil, err
	}

	// remaining[h] is how many copies of hash h in B are still unmatched.
	remaining := make(map[string]int, len(bCounts))
	for _, c := range bCounts {
		if c.FileHash != "" {
			remaining[c.FileHash] = c.Cnt
		}
	}

	knowledgeIDs := make([]string, 0)
	for _, row := range aRows {
		// NULL scans into "" here, so this also covers NULL hashes.
		if row.FileHash == "" {
			knowledgeIDs = append(knowledgeIDs, row.ID)
			continue
		}
		if remaining[row.FileHash] > 0 {
			remaining[row.FileHash]-- // matched by an existing copy in B
			continue
		}
		knowledgeIDs = append(knowledgeIDs, row.ID) // surplus copy in A
	}
	return knowledgeIDs, nil
}

func (r *knowledgeRepository) UpdateKnowledgeColumn(
	ctx context.Context,
	id string,
	column string,
	value interface{},
) error {
	if column == "error_message" {
		switch v := value.(type) {
		case string:
			value = common.CleanInvalidUTF8(v)
		case []byte:
			value = common.CleanInvalidUTF8(string(v))
		}
	}
	value = normalizeAnyTimeUTC(value)
	err := r.db.WithContext(ctx).Model(&types.Knowledge{}).Where("id = ?", id).Update(column, value).Error
	return err
}

// UpdateKnowledgeColumns writes multiple columns in a single UPDATE so callers
// that flip related fields together (parse_status + error_message after
// dead-letter, for example) cannot leave the row half-updated when the second
// write fails.
func (r *knowledgeRepository) UpdateKnowledgeColumns(
	ctx context.Context,
	id string,
	values map[string]interface{},
) error {
	if len(values) == 0 {
		return nil
	}
	if value, ok := values["error_message"]; ok {
		switch v := value.(type) {
		case string:
			values["error_message"] = common.CleanInvalidUTF8(v)
		case []byte:
			values["error_message"] = common.CleanInvalidUTF8(string(v))
		}
	}
	for k, v := range values {
		values[k] = normalizeAnyTimeUTC(v)
	}
	return r.db.WithContext(ctx).Model(&types.Knowledge{}).Where("id = ?", id).Updates(values).Error
}

// UpdateActiveDeletingKnowledgeColumns only touches rows that are still visible
// to normal queries and have not moved out of the transient deleting state.
func (r *knowledgeRepository) UpdateActiveDeletingKnowledgeColumns(
	ctx context.Context,
	tenantID uint64,
	kbID, id string,
	values map[string]interface{},
) (bool, error) {
	if tenantID == 0 || kbID == "" || len(values) == 0 {
		return false, nil
	}
	for k, v := range values {
		values[k] = normalizeAnyTimeUTC(v)
	}
	result := r.db.WithContext(ctx).
		Model(&types.Knowledge{}).
		Where("tenant_id = ? AND knowledge_base_id = ? AND id = ? AND parse_status = ?",
			tenantID,
			kbID,
			id,
			types.ParseStatusDeleting).
		Updates(values)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// FinalizeSubtask atomically decrements pending_subtasks_count and, when
// the counter reaches zero while parse_status is still 'finalizing',
// flips the row to 'completed' in the same statement so concurrent
// subtask completions can't race the promotion. Both this promotion and
// SetFinalizing clear error_message: a row that re-enters processing or
// finishes successfully must not keep displaying a failure from a
// previous attempt.
//
// A positive attempt fences the release against newer parse attempts; zero
// preserves legacy tasks that predate attempt tracking.
//
// Returns (newCount, promoted, error). promoted is true iff this caller
// was the one whose UPDATE flipped 'finalizing'→'completed'.
//
// The implementation is two statements (atomic decrement, then a guarded
// promote UPDATE) because GORM does not expose a portable RETURNING
// across PostgreSQL and SQLite. The promote UPDATE's WHERE clause
// (parse_status='finalizing' AND pending_subtasks_count=0) makes it
// safe to run from any number of concurrent callers — at most one wins.
// Both run in one transaction: a promote that failed after its decrement
// committed left the counter at zero with nobody left to promote the row.
func (r *knowledgeRepository) FinalizeSubtask(
	ctx context.Context, id string, attempt int,
) (int, bool, error) {
	var promoted bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Take the same write lock as SetFinalizing before reading the latest
		// attempt. A separate tracker check would race a newer counter seed.
		// The no-op UPDATE also acquires SQLite's writer lock before any read.
		if attempt > 0 {
			if err := tx.Model(&types.Knowledge{}).Where("id = ?", id).
				UpdateColumn("pending_subtasks_count", gorm.Expr("pending_subtasks_count")).Error; err != nil {
				return err
			}
			var latest int
			if err := tx.Model(&types.KnowledgeProcessingSpan{}).Where("knowledge_id = ?", id).
				Select("COALESCE(MAX(attempt), 0)").Scan(&latest).Error; err != nil {
				return err
			}
			if latest > attempt {
				return nil
			}
		}
		var err error
		promoted, err = finalizeSubtask(tx, id)
		return err
	})
	if err != nil {
		return 0, false, err
	}

	// 3) Best-effort re-read of the new count for diagnostics/return value
	//    only. This read may be replica-stale and is intentionally NOT used
	//    to decide whether to promote (see finalizeSubtask). A read failure here does
	//    not affect correctness, so we don't propagate it as an error.
	var snap struct {
		PendingSubtasksCount int `gorm:"column:pending_subtasks_count"`
	}
	if err := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Select("pending_subtasks_count").
		Where("id = ?", id).Take(&snap).Error; err != nil {
		return 0, promoted, nil
	}
	return snap.PendingSubtasksCount, promoted, nil
}

// finalizeSubtask releases one finalizing slot on db, which may be a
// transaction: decrement, then promote when the counter reaches zero.
func finalizeSubtask(db *gorm.DB, id string) (bool, error) {
	now := time.Now().UTC()
	// 1) Atomic decrement, clamped at zero. The `pending_subtasks_count > 0`
	//    guard is purely a safety net for accounting bugs — under normal
	//    operation each subtask handler decrements at most once per task,
	//    so the counter cannot go negative.
	res := db.Model(&types.Knowledge{}).
		Where("id = ? AND pending_subtasks_count > 0", id).
		Updates(map[string]interface{}{
			"pending_subtasks_count": gorm.Expr("pending_subtasks_count - 1"),
			"updated_at":             now,
		})
	if res.Error != nil {
		return false, res.Error
	}

	// 2) Guarded promote. EVERY caller unconditionally attempts this after
	//    decrementing — we must NOT gate it on a separate SELECT of the
	//    counter. That read can be served by a lagging read-replica (or a
	//    stale connection snapshot) and return a non-zero value even after
	//    the counter has truly reached zero on the primary; if every caller
	//    trusts that stale read, NONE of them runs the promote and the row
	//    is stranded in `finalizing` forever (the observed "stuck
	//    pending_subtasks_count" bug). The promote is a WRITE, so it executes
	//    on the primary and its `pending_subtasks_count = 0` WHERE clause is
	//    the single authoritative, atomic check on the live row: only the
	//    caller whose decrement actually brought the counter to zero matches,
	//    and cancel/delete cannot be clobbered by a late promote.
	promoteRes := db.Model(&types.Knowledge{}).
		Where("id = ? AND parse_status = ? AND pending_subtasks_count = 0",
			id, types.ParseStatusFinalizing).
		Updates(map[string]interface{}{
			"parse_status":  types.ParseStatusCompleted,
			"error_message": "",
			"processed_at":  now,
			"updated_at":    now,
		})
	if promoteRes.Error != nil {
		return false, promoteRes.Error
	}
	promoted := promoteRes.RowsAffected > 0
	return promoted, nil
}

// SetFinalizing atomically transitions a row from 'processing' to
// 'finalizing' and seeds pending_subtasks_count. Used by
// KnowledgePostProcess.Handle as the single durable handoff between
// the synchronous parse stage and the asynchronous enrichment fan-out.
//
// The transition is conditional on parse_status='processing' so a row
// that the user cancelled / deleted between ProcessDocument finishing
// and post-process starting will NOT get hijacked into finalizing.
// Returns whether the transition happened.
func (r *knowledgeRepository) SetFinalizing(
	ctx context.Context, id string, expectedSubtasks int,
) (bool, error) {
	if expectedSubtasks < 0 {
		expectedSubtasks = 0
	}
	now := time.Now().UTC()
	res := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where("id = ? AND parse_status = ?", id, types.ParseStatusProcessing).
		Updates(map[string]interface{}{
			"parse_status":           types.ParseStatusFinalizing,
			"pending_subtasks_count": expectedSubtasks,
			"error_message":          "",
			"updated_at":             now,
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// CompleteProcessingWithoutSubtasks is the zero-enrichment counterpart of
// SetFinalizing. Keep the state check and completion fields in one write so a
// concurrent cancel/delete or duplicate delivery cannot be overwritten.
func (r *knowledgeRepository) CompleteProcessingWithoutSubtasks(ctx context.Context, id string) (bool, error) {
	now := time.Now().UTC()
	res := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where("id = ? AND parse_status = ?", id, types.ParseStatusProcessing).
		Updates(map[string]interface{}{
			"parse_status":           types.ParseStatusCompleted,
			"summary_status":         types.SummaryStatusNone,
			"pending_subtasks_count": 0,
			"error_message":          "",
			"processed_at":           now,
			"updated_at":             now,
		})
	return res.RowsAffected > 0, res.Error
}

// CountKnowledgeByKnowledgeBaseID counts the number of knowledge items in a knowledge base
func (r *knowledgeRepository) CountKnowledgeByKnowledgeBaseID(
	ctx context.Context,
	tenantID uint64,
	kbID string,
) (int64, error) {
	var count int64
	// Mirror the document list's view (applyKnowledgeListFilter): rows
	// mid-deletion are hidden there, so counting them here is what produced
	// the "4 documents, 3 listed" ghost on the KB card (issues #3338/#3345).
	err := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where("tenant_id = ? AND knowledge_base_id = ? AND parse_status <> ?",
			tenantID, kbID, types.ParseStatusDeleting).
		Count(&count).Error
	return count, err
}

// CountAllKnowledgeByKnowledgeBaseID counts every non-soft-deleted row,
// including deleting entries whose external index cleanup may have failed.
func (r *knowledgeRepository) CountAllKnowledgeByKnowledgeBaseID(
	ctx context.Context, tenantID uint64, kbID string,
) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID).
		Count(&count).Error
	return count, err
}

// ListKnowledgeIDsForCleanup uses a stable cursor because previous pages may
// already have been deleted. Match CountAllKnowledgeByKnowledgeBaseID's scope.
func (r *knowledgeRepository) ListKnowledgeIDsForCleanup(
	ctx context.Context, tenantID uint64, kbID, afterID string, limit int,
) ([]string, error) {
	if limit <= 0 {
		return nil, errors.New("cleanup page size must be positive")
	}
	query := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID)
	if afterID != "" {
		query = query.Where("id > ?", afterID)
	}
	var ids []string
	err := query.Order("id ASC").Limit(limit).Pluck("id", &ids).Error
	return ids, err
}

// CountKnowledgeByStatus counts the number of knowledge items with the specified parse status
func (r *knowledgeRepository) CountKnowledgeByStatus(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	parseStatuses []string,
) (int64, error) {
	if len(parseStatuses) == 0 {
		return 0, nil
	}

	var count int64
	query := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID).
		Where("parse_status IN ?", parseStatuses)

	if err := query.Count(&count).Error; err != nil {
		return 0, err
	}

	return count, nil
}

// SearchKnowledge searches knowledge items by keyword across the tenant
// If keyword is empty, returns recent files
// Only returns documents from document-type knowledge bases (excludes FAQ)
// Returns (results, hasMore, error)
// FindByMetadataKey finds a knowledge item by a key-value pair in the metadata JSON column.
// Uses Postgres jsonb operator: metadata->>'key' = 'value'.
func (r *knowledgeRepository) FindByMetadataKey(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	key string,
	value string,
) (*types.Knowledge, error) {
	var knowledge types.Knowledge
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ? AND deleted_at IS NULL", tenantID, kbID).
		Where("metadata->>? = ?", key, value).
		First(&knowledge).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &knowledge, nil
}

// FindByMetadataKeyPrefix finds knowledge items whose metadata[key] starts with
// the given prefix. Used to sweep an external node's attachment sub-items on re-sync.
func (r *knowledgeRepository) FindByMetadataKeyPrefix(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	key string,
	prefix string,
) ([]*types.Knowledge, error) {
	escaped := escapeLikeKeyword(prefix)
	var items []*types.Knowledge
	// The JSON key is embedded as a SQL literal (metadata->>'external_id'), NOT a
	// bind parameter. PostgreSQL only uses the expression index
	// idx_knowledges_kb_metadata_external_id (built on the literal expression
	// (metadata->>'external_id')) when that exact expression appears in the query;
	// a bound metadata->>$1 is a structurally different expression the planner
	// cannot match, so it would silently fall back to a heap scan. key is an
	// internal, caller-supplied field name (always "external_id"); single-quotes
	// are doubled defensively so the literal is always well-formed.
	//
	// The prefix pattern stays a bind parameter: an unnamed prepared statement is
	// custom-planned with the actual value, so LIKE 'prefix%' still extracts the
	// prefix and drives the index. The explicit ESCAPE '\' keeps backslash-escaped
	// wildcards (e.g. \_) literal on both PostgreSQL and SQLite.
	keyExpr := "metadata->>'" + strings.ReplaceAll(key, "'", "''") + "'"
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ? AND deleted_at IS NULL", tenantID, kbID).
		Where(keyExpr+" LIKE ? ESCAPE ?", escaped+"%", `\`).
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// FindByDataSourceExternalID locates a synced knowledge item without allowing
// identical external IDs from two data sources to collide in one knowledge base.
func (r *knowledgeRepository) FindByDataSourceExternalID(
	ctx context.Context,
	tenantID uint64,
	kbID, dataSourceID, externalID string,
) (*types.Knowledge, error) {
	var knowledge types.Knowledge
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ? AND deleted_at IS NULL", tenantID, kbID).
		Where("metadata->>'datasource_id' = ? AND metadata->>'external_id' = ?", dataSourceID, externalID).
		First(&knowledge).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &knowledge, nil
}

// Internal state for soft-deleted rows only. A replacement retires its old
// row before cleanup, and "deleting" alone is only a claim, not a receipt.
const syncPurgeReady = "sync_purge_ready"

// ErrSourceCleanupUnconfirmed leaves the sync cursor pending for reconciliation.
var ErrSourceCleanupUnconfirmed = errors.New("source cleanup unconfirmed; reconcile retained records before retry")

// PurgeSyncTombstones retries only the final hard delete. Repeating the
// normal deletion cascade would release resources and charge storage twice.
// Include the owner predicates in the DELETE itself so a restored row cannot
// be removed by a stale discovery result.
func (r *knowledgeRepository) PurgeSyncTombstones(
	ctx context.Context, tenantID uint64, kbID, sourceID, externalID string, children bool, keep []string, confirmedIDs ...string,
) error {
	if tenantID == 0 || kbID == "" || sourceID == "" || externalID == "" {
		return errors.New("missing source deletion scope")
	}
	query := r.db.Unscoped().WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ? AND deleted_at IS NOT NULL", tenantID, kbID).
		Where("metadata->>'datasource_id' = ?", sourceID)
	if children {
		prefix := types.SubtreeChildPrefix(externalID)
		// SQLite LIKE folds ASCII case. Also check the exact prefix.
		query = query.Where("metadata->>'external_id' LIKE ? ESCAPE ?", escapeLikeKeyword(prefix)+"%", "\\").
			Where("substr(metadata->>'external_id', 1, length(?)) = ?", prefix, prefix)
		if len(keep) > 0 {
			query = query.Where("metadata->>'external_id' NOT IN ?", keep)
		}
	} else {
		query = query.Where("metadata->>'external_id' = ?", externalID)
	}
	if len(confirmedIDs) > 0 {
		// Only the IDs whose normal cascade just returned success can be
		// marked. Commit this receipt separately so a failed DELETE can retry.
		marked := query.Session(&gorm.Session{}).Model(&types.Knowledge{}).Where("id IN ?", confirmedIDs).
			Where("parse_status = ?", types.ParseStatusDeleting).UpdateColumn("parse_status", syncPurgeReady)
		if marked.Error != nil {
			return marked.Error
		}
		if marked.RowsAffected != int64(len(confirmedIDs)) {
			return ErrSourceCleanupUnconfirmed
		}
	}
	if err := query.Session(&gorm.Session{}).Where("parse_status = ?", syncPurgeReady).Delete(&types.Knowledge{}).Error; err != nil {
		return err
	}
	// A replacement or an interrupted receipt write is not evidence that
	// cleanup completed. Keep the original row and do not advance the cursor.
	var pending []string
	if err := query.Model(&types.Knowledge{}).Limit(1).Pluck("id", &pending).Error; err != nil {
		return err
	}
	if len(pending) > 0 {
		return ErrSourceCleanupUnconfirmed
	}
	return nil
}

// ListByDataSourceIDIncludingDeleted returns entries owned by the exact source
// ID in their persisted metadata, including soft-deleted rows. A source purge
// may need to retry its final hard-delete after the normal knowledge cleanup
// succeeded but a transient database write failed. The tenant and KB scopes
// are intentionally mandatory: cleanup must never treat a same-named or
// malformed metadata value in another knowledge base as eligible content.
func (r *knowledgeRepository) ListByDataSourceIDIncludingDeleted(
	ctx context.Context,
	tenantID uint64,
	kbID, dataSourceID string,
) ([]*types.Knowledge, error) {
	if tenantID == 0 || kbID == "" || dataSourceID == "" {
		return nil, errors.New("data source knowledge lookup requires tenant, knowledge base, and data source")
	}
	var items []*types.Knowledge
	err := r.db.Unscoped().WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID).
		Where("metadata->>'datasource_id' = ?", dataSourceID).
		Order("id ASC").
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// HardDeleteKnowledge physically removes a knowledge row. Call it AFTER
// DeleteKnowledge's soft-delete cascade so sync-internal deletions never
// become tombstones that block a later re-sync of the same external item.
func (r *knowledgeRepository) HardDeleteKnowledge(ctx context.Context, tenantID uint64, id string) error {
	return r.db.Unscoped().WithContext(ctx).
		Where("tenant_id = ? AND id = ?", tenantID, id).
		Delete(&types.Knowledge{}).Error
}

// HardDeleteKnowledgeList is the batch counterpart of HardDeleteKnowledge.
func (r *knowledgeRepository) HardDeleteKnowledgeList(ctx context.Context, tenantID uint64, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return r.db.Unscoped().WithContext(ctx).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Delete(&types.Knowledge{}).Error
}

func (r *knowledgeRepository) SearchKnowledge(
	ctx context.Context,
	tenantID uint64,
	keyword string,
	offset, limit int,
	fileTypes []string,
) ([]*types.Knowledge, bool, error) {
	// Use raw query to properly map knowledge_base_name
	type KnowledgeWithKBName struct {
		types.Knowledge
		KnowledgeBaseName string `gorm:"column:knowledge_base_name"`
	}

	var results []KnowledgeWithKBName
	query := r.db.WithContext(ctx).
		Table("knowledges").
		Select("knowledges.*, knowledge_bases.name as knowledge_base_name").
		Joins("JOIN knowledge_bases ON knowledge_bases.id = knowledges.knowledge_base_id").
		Where("knowledges.tenant_id = ?", tenantID).
		Where("knowledge_bases.type = ?", types.KnowledgeBaseTypeDocument).
		Where("knowledges.deleted_at IS NULL")

	// If keyword is provided, filter by file_name or title (case-insensitive).
	if keyword != "" {
		escaped := strings.ToLower(escapeLikeKeyword(keyword))
		query = query.Where(
			"(LOWER(knowledges.file_name) LIKE ? ESCAPE ? OR LOWER(knowledges.title) LIKE ? ESCAPE ?)",
			"%"+escaped+"%", likeEscapeChar, "%"+escaped+"%", likeEscapeChar,
		)
	}

	// If fileTypes is provided, filter by file extension or type
	if len(fileTypes) > 0 {
		seen := make(map[string]bool)
		var uniquePatterns []string
		includeURL := false
		for _, ft := range fileTypes {
			ft = strings.ToLower(strings.TrimPrefix(ft, "."))
			if ft == "url" || ft == "html" {
				includeURL = true
				continue
			}
			for _, alias := range utils.AgentFileTypeGroup(ft) {
				pattern := "%." + alias
				if !seen[pattern] {
					seen[pattern] = true
					uniquePatterns = append(uniquePatterns, pattern)
				}
			}
		}
		var orConditions []string
		var args []interface{}
		for _, p := range uniquePatterns {
			orConditions = append(orConditions, "LOWER(knowledges.file_name) LIKE ?")
			args = append(args, p)
		}
		if includeURL {
			orConditions = append(orConditions, "knowledges.type = ?")
			args = append(args, "url")
		}
		if len(orConditions) > 0 {
			query = query.Where("("+strings.Join(orConditions, " OR ")+")", args...)
		}
	}

	// Fetch limit+1 to check if there are more results
	err := query.Order("knowledges.created_at DESC").
		Offset(offset).
		Limit(limit + 1).
		Scan(&results).Error
	if err != nil {
		return nil, false, err
	}

	// Check if there are more results
	hasMore := len(results) > limit
	if hasMore {
		results = results[:limit]
	}

	// Convert to []*types.Knowledge
	knowledges := make([]*types.Knowledge, len(results))
	for i, r := range results {
		k := r.Knowledge
		k.KnowledgeBaseName = r.KnowledgeBaseName
		knowledges[i] = &k
	}
	return knowledges, hasMore, nil
}

// SearchKnowledgeInScopes searches knowledge items by keyword within the given (tenant_id, kb_id) scopes (e.g. own + shared KBs).
func (r *knowledgeRepository) SearchKnowledgeInScopes(
	ctx context.Context,
	scopes []types.KnowledgeSearchScope,
	keyword string,
	offset, limit int,
	fileTypes []string,
) ([]*types.Knowledge, bool, int64, error) {
	if len(scopes) == 0 {
		return nil, false, 0, nil
	}

	type KnowledgeWithKBName struct {
		types.Knowledge
		KnowledgeBaseName string `gorm:"column:knowledge_base_name"`
	}

	placeholders := make([]string, len(scopes))
	args := make([]interface{}, 0, len(scopes)*2)
	for i, s := range scopes {
		placeholders[i] = "(?,?)"
		args = append(args, s.TenantID, s.KBID)
	}
	scopeCondition := "(knowledges.tenant_id, knowledges.knowledge_base_id) IN (" + strings.Join(placeholders, ",") + ")"

	query := r.db.WithContext(ctx).
		Table("knowledges").
		Select("knowledges.*, knowledge_bases.name as knowledge_base_name").
		Joins("JOIN knowledge_bases ON knowledge_bases.id = knowledges.knowledge_base_id AND knowledge_bases.tenant_id = knowledges.tenant_id").
		Where(scopeCondition, args...).
		Where("knowledge_bases.type = ?", types.KnowledgeBaseTypeDocument).
		Where("knowledges.deleted_at IS NULL")

	if keyword != "" {
		escaped := strings.ToLower(escapeLikeKeyword(keyword))
		query = query.Where(
			"(LOWER(knowledges.file_name) LIKE ? ESCAPE ? OR LOWER(knowledges.title) LIKE ? ESCAPE ?)",
			"%"+escaped+"%", likeEscapeChar, "%"+escaped+"%", likeEscapeChar,
		)
	}

	if len(fileTypes) > 0 {
		seen := make(map[string]bool)
		var uniquePatterns []string
		includeURL := false
		for _, ft := range fileTypes {
			ft = strings.ToLower(strings.TrimPrefix(ft, "."))
			if ft == "url" || ft == "html" {
				includeURL = true
				continue
			}
			for _, alias := range utils.AgentFileTypeGroup(ft) {
				pattern := "%." + alias
				if !seen[pattern] {
					seen[pattern] = true
					uniquePatterns = append(uniquePatterns, pattern)
				}
			}
		}
		var orConditions []string
		var ftArgs []interface{}
		for _, p := range uniquePatterns {
			orConditions = append(orConditions, "LOWER(knowledges.file_name) LIKE ?")
			ftArgs = append(ftArgs, p)
		}
		if includeURL {
			orConditions = append(orConditions, "knowledges.type = ?")
			ftArgs = append(ftArgs, "url")
		}
		if len(orConditions) > 0 {
			query = query.Where("("+strings.Join(orConditions, " OR ")+")", ftArgs...)
		}
	}

	var total int64
	if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, false, 0, err
	}

	var results []KnowledgeWithKBName
	err := query.Order("knowledges.created_at DESC").
		Offset(offset).
		Limit(limit + 1).
		Scan(&results).Error
	if err != nil {
		return nil, false, 0, err
	}

	hasMore := len(results) > limit
	if hasMore {
		results = results[:limit]
	}

	knowledges := make([]*types.Knowledge, len(results))
	for i, r := range results {
		k := r.Knowledge
		k.KnowledgeBaseName = r.KnowledgeBaseName
		knowledges[i] = &k
	}
	return knowledges, hasMore, total, nil
}

// ListIDsByTagIDs returns all knowledge IDs that have any of the specified tag IDs (OR semantics)
func (r *knowledgeRepository) ListIDsByTagIDs(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	tagIDs []string,
) ([]string, error) {
	if len(tagIDs) == 0 {
		return nil, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Joins("JOIN knowledge_tag_relations ktr ON knowledges.id = ktr.knowledge_id").
		Where("knowledges.tenant_id = ? AND knowledges.knowledge_base_id = ? AND ktr.tag_id IN (?)",
			tenantID, kbID, tagIDs).
		Distinct("knowledges.id").
		Pluck("knowledges.id", &ids).Error
	return ids, err
}

// ErrKnowledgeGenerationConflict reports that the knowledge row's active
// generation, status, or source file changed before a generation-scoped write.
var ErrKnowledgeGenerationConflict = errors.New("knowledge parse generation conflict")

// ErrStagedEmbeddingsIncomplete reports that not all expected staged text
// embeddings were present in the local SQL index at commit time, so the publish
// transaction rolled back without switching away from the previous generation.
var ErrStagedEmbeddingsIncomplete = errors.New("staged knowledge embeddings incomplete")

// GenerationExpectations captures ownership before any slow index work can
// be published. All generation-scoped state transitions use the same guards.
func GenerationExpectations(k *types.Knowledge, attempt int) (interfaces.KnowledgeGenerationPublishParams, error) {
	p := interfaces.KnowledgeGenerationPublishParams{
		TenantID: k.TenantID, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID,
		ExpectedActiveGeneration: k.ActiveParseGeneration, ExpectedFilePath: k.FilePath, ExpectedAttempt: attempt, IsManual: k.IsManual(),
	}
	if p.IsManual {
		meta, err := k.ManualMetadata()
		if err != nil || meta == nil || meta.Status != types.ManualKnowledgeStatusPublish {
			return p, ErrKnowledgeGenerationConflict
		}
		p.ExpectedManualVersion = meta.Version
		p.ExpectedManualContent = meta.Content
	}
	return p, nil
}

func generationTarget(tx *gorm.DB, p interfaces.KnowledgeGenerationPublishParams) *gorm.DB {
	q := tx.Model(&types.Knowledge{}).Where("id = ? AND tenant_id = ? AND knowledge_base_id = ? AND active_parse_generation = ?", p.KnowledgeID, p.TenantID, p.KnowledgeBaseID, p.ExpectedActiveGeneration)
	if p.ExpectedFilePath != "" {
		q = q.Where("file_path = ?", p.ExpectedFilePath)
	}
	return q
}

func generationOwner(tx *gorm.DB, p interfaces.KnowledgeGenerationPublishParams) *gorm.DB {
	return generationTarget(tx, p).Where("parse_status NOT IN ?", []string{types.ParseStatusDeleting, types.ParseStatusCancelled, types.ManualKnowledgeStatusDraft})
}

func hasProcessingSpansTable(tx *gorm.DB) (bool, error) {
	switch {
	case dialect.IsPostgres(tx):
		var exists bool
		if err := tx.Raw("SELECT to_regclass('knowledge_processing_spans') IS NOT NULL").Scan(&exists).Error; err != nil {
			return false, err
		}
		return exists, nil
	case dialect.IsSQLite(tx):
		var n int
		if err := tx.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='knowledge_processing_spans'").Scan(&n).Error; err != nil {
			return false, err
		}
		return n > 0, nil
	default:
		return false, nil
	}
}

func checkGenerationAttempt(tx *gorm.DB, p interfaces.KnowledgeGenerationPublishParams) error {
	if p.ExpectedAttempt <= 0 {
		return nil
	}
	exists, err := hasProcessingSpansTable(tx)
	if err != nil || !exists {
		return err
	}
	var latest int
	if err := tx.Raw("SELECT COALESCE(MAX(attempt),0) FROM knowledge_processing_spans WHERE knowledge_id=?", p.KnowledgeID).Scan(&latest).Error; err != nil {
		return err
	}
	if latest > p.ExpectedAttempt {
		return ErrKnowledgeGenerationConflict
	}
	return nil
}

// Lock first, then read the spans and manual metadata on this connection.
// Only an explicit new pending attempt may restart a cancelled document.
func lockGeneration(tx *gorm.DB, p interfaces.KnowledgeGenerationPublishParams, restart bool) (*types.Knowledge, error) {
	q := generationOwner(tx, p)
	if restart {
		q = generationTarget(tx, p).Where("parse_status NOT IN ?", []string{types.ParseStatusDeleting, types.ManualKnowledgeStatusDraft})
	}
	if err := checkGenerationWrite(q.UpdateColumn("active_parse_generation", p.ExpectedActiveGeneration), 1); err != nil {
		return nil, err
	}
	if err := checkGenerationAttempt(tx, p); err != nil {
		return nil, err
	}
	var locked types.Knowledge
	if err := generationTarget(tx, p).Select("type", "metadata", "storage_size").Take(&locked).Error; err != nil {
		return nil, err
	}
	if p.IsManual || locked.IsManual() {
		meta, err := locked.ManualMetadata()
		if err != nil || meta == nil || !locked.IsManual() || meta.Status != types.ManualKnowledgeStatusPublish ||
			(p.ExpectedManualVersion > 0 && meta.Version != p.ExpectedManualVersion) ||
			(p.ExpectedManualContent != "" && meta.Content != p.ExpectedManualContent) {
			return nil, ErrKnowledgeGenerationConflict
		}
	}
	return &locked, nil
}

// BeginGenerationAttempt changes orchestration state without rewriting the
// published snapshot. Managed documents bind their review to updated_at.
func (r *knowledgeRepository) BeginGenerationAttempt(ctx context.Context, k *types.Knowledge, attempt int, overrides *types.KnowledgeProcessOverrides) error {
	p, err := GenerationExpectations(k, attempt)
	if err != nil {
		return err
	}
	fields := map[string]any{"parse_status": k.ParseStatus, "error_message": ""}
	if k.OctoLifecycle == nil {
		fields["updated_at"] = k.UpdatedAt
	}
	restart := k.ParseStatus == types.ParseStatusPending
	if restart {
		fields["pending_subtasks_count"] = 0
		// Preserve the initial-parse reset without a stale full-row Save. The
		// generation check below rejects it if the first publish just landed.
		if k.EnableStatus == "disabled" && k.ProcessedAt == nil && k.StorageSize <= 0 {
			fields["enable_status"] = k.EnableStatus
			fields["description"] = k.Description
			fields["embedding_model_id"] = k.EmbeddingModelID
		}
	} else if k.ParseStatus != types.ParseStatusProcessing {
		return ErrKnowledgeGenerationConflict
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := lockGeneration(tx, p, restart)
		if err != nil {
			return err
		}
		if restart && overrides != nil {
			if err := locked.SetProcessOverrides(overrides); err != nil {
				return err
			}
			fields["metadata"] = locked.Metadata
		}
		return checkGenerationWrite(generationTarget(tx, p).UpdateColumns(fields), 1)
	})
}

// ClaimGenerationAttempt atomically locks the knowledge row, verifies its
// generation, manual version/content, and optional max-attempt baseline, opens
// the next span attempt inside the same transaction when the spans table exists,
// and transitions parse_status (pending for restart/reparse, or processing for
// worker claim). Stale callers fail with ErrKnowledgeGenerationConflict before
// writing any span row, so they cannot supersede a newer edit or reparse.
func (r *knowledgeRepository) ClaimGenerationAttempt(
	ctx context.Context,
	k *types.Knowledge,
	langfuseTraceID string,
	overrides *types.KnowledgeProcessOverrides,
	expectedMaxAttempt int,
) (int, error) {
	p, err := GenerationExpectations(k, 0)
	if err != nil {
		return 0, err
	}
	fields := map[string]any{"parse_status": k.ParseStatus, "error_message": ""}
	if k.OctoLifecycle == nil {
		fields["updated_at"] = k.UpdatedAt
	}
	restart := k.ParseStatus == types.ParseStatusPending
	if restart {
		fields["pending_subtasks_count"] = 0
		if k.EnableStatus == "disabled" && k.ProcessedAt == nil && k.StorageSize <= 0 {
			fields["enable_status"] = k.EnableStatus
			fields["description"] = k.Description
			fields["embedding_model_id"] = k.EmbeddingModelID
		}
	} else if k.ParseStatus != types.ParseStatusProcessing {
		return 0, ErrKnowledgeGenerationConflict
	}
	var opened int
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := lockGeneration(tx, p, restart)
		if err != nil {
			return err
		}
		if restart && overrides != nil {
			if err := locked.SetProcessOverrides(overrides); err != nil {
				return err
			}
			fields["metadata"] = locked.Metadata
		}
		hasSpans, err := hasProcessingSpansTable(tx)
		if err != nil {
			return err
		}
		if hasSpans {
			var maxAttempt int
			if err := tx.Raw("SELECT COALESCE(MAX(attempt), 0) FROM knowledge_processing_spans WHERE knowledge_id = ?", k.ID).Scan(&maxAttempt).Error; err != nil {
				return err
			}
			if expectedMaxAttempt >= 0 && maxAttempt > expectedMaxAttempt {
				return ErrKnowledgeGenerationConflict
			}
			attempt := maxAttempt + 1
			now := time.Now().UTC()
			if attempt > 1 {
				if err := tx.Model(&types.KnowledgeProcessingSpan{}).
					Where("knowledge_id = ? AND attempt < ? AND status IN ?", k.ID, attempt, []string{types.SpanStatusPending, types.SpanStatusRunning}).
					Updates(map[string]any{
						"status":        types.SpanStatusCancelled,
						"error_code":    "ATTEMPT_SUPERSEDED",
						"error_message": "superseded by a newer parse attempt",
						"finished_at":   now,
						"updated_at":    now,
					}).Error; err != nil {
					return err
				}
			}
			meta := types.JSONMap{}
			if langfuseTraceID != "" {
				meta["langfuse_trace_id"] = langfuseTraceID
			}
			root := &types.KnowledgeProcessingSpan{
				KnowledgeID: k.ID,
				Attempt:     attempt,
				SpanID:      strings.ReplaceAll(uuid.NewString(), "-", ""),
				Name:        "knowledge_processing",
				Kind:        types.SpanKindRoot,
				Status:      types.SpanStatusRunning,
				Metadata:    meta,
				StartedAt:   &now,
			}
			if err := tx.Create(root).Error; err != nil {
				return err
			}
			opened = attempt
		}
		return checkGenerationWrite(generationTarget(tx, p).UpdateColumns(fields), 1)
	})
	if err != nil {
		return 0, err
	}
	return opened, nil
}

// RecordGenerationFailure never writes a stale document snapshot over a winner.
func (r *knowledgeRepository) RecordGenerationFailure(ctx context.Context, k *types.Knowledge, message string, attempt int) error {
	p, err := GenerationExpectations(k, attempt)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockGeneration(tx, p, false); err != nil {
			return err
		}
		return checkGenerationWrite(generationOwner(tx, p).
			Where("parse_status NOT IN ?", []string{types.ParseStatusCompleted, types.ParseStatusFinalizing}).
			UpdateColumns(map[string]any{"parse_status": types.ParseStatusFailed, "error_message": common.CleanInvalidUTF8(message)}), 1)
	})
}

func checkGenerationWrite(res *gorm.DB, expected int) error {
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != int64(expected) {
		return ErrKnowledgeGenerationConflict
	}
	return nil
}

// PublishKnowledgeGeneration starts with a conditional write, not a read:
// it serializes writers on PostgreSQL and avoids a SQLite lock upgrade.
func (r *knowledgeRepository) PublishKnowledgeGeneration(ctx context.Context, p interfaces.KnowledgeGenerationPublishParams) (interfaces.KnowledgeGenerationPublishResult, error) {
	var result interfaces.KnowledgeGenerationPublishResult
	if p.NextGeneration <= 0 || p.NextGeneration != p.ExpectedActiveGeneration+1 || p.NewStorageSize < 0 {
		return result, ErrKnowledgeGenerationConflict
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := lockGeneration(tx, p, false)
		if err != nil {
			return err
		}
		result.PreviousStorageSize = max(int64(0), locked.StorageSize)
		if err := switchGenerationChunks(tx, p, &result); err != nil {
			return err
		}
		if err := switchGenerationEmbeddings(tx, p, &result); err != nil {
			return err
		}
		fields := map[string]any{
			"active_parse_generation": p.NextGeneration, "parse_status": p.ParseStatus, "summary_status": p.SummaryStatus,
			"enable_status": p.EnableStatus, "storage_size": p.NewStorageSize, "processed_at": p.ProcessedAt, "updated_at": p.UpdatedAt,
		}
		if p.UpdateEmbeddingModelID {
			fields["embedding_model_id"] = p.EmbeddingModelID
		}
		if p.UpdateDescription {
			fields["description"] = p.Description
		}
		if p.SetContentUpdatedAt != nil {
			if err := locked.SetContentUpdatedAt(*p.SetContentUpdatedAt); err != nil {
				return err
			}
			fields["metadata"] = locked.Metadata
		}
		result.Metadata = locked.Metadata
		if p.ClearErrorMessage {
			fields["error_message"] = ""
		} else if p.ErrorMessage != "" {
			fields["error_message"] = common.CleanInvalidUTF8(p.ErrorMessage)
		}
		if err := checkGenerationWrite(generationOwner(tx, p).UpdateColumns(fields), 1); err != nil {
			return err
		}

		result.StorageDelta = p.NewStorageSize - result.PreviousStorageSize
		if delta := result.StorageDelta; delta != 0 {
			res := tx.Table("tenants").Where("id = ?", p.TenantID).UpdateColumn("storage_used",
				gorm.Expr("CASE WHEN storage_used + ? < 0 THEN 0 ELSE storage_used + ? END", delta, delta))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errors.New("knowledge generation tenant missing")
			}
		}
		var saved types.Knowledge
		if err := tx.Select("updated_at").Where("tenant_id = ? AND id = ?", p.TenantID, p.KnowledgeID).Take(&saved).Error; err != nil {
			return err
		}
		result.UpdatedAt = saved.UpdatedAt
		return nil
	})
	if err != nil {
		return interfaces.KnowledgeGenerationPublishResult{}, err
	}
	return result, nil
}

func switchGenerationChunks(tx *gorm.DB, p interfaces.KnowledgeGenerationPublishParams, result *interfaces.KnowledgeGenerationPublishResult) error {
	chunks := func() *gorm.DB {
		return tx.Model(&types.Chunk{}).Where("tenant_id = ? AND knowledge_id = ?", p.TenantID, p.KnowledgeID)
	}
	var live []string
	if err := chunks().Pluck("id", &live).Error; err != nil {
		return err
	}
	staged := make(map[string]bool, len(p.StagedChunkIDs))
	for _, id := range p.StagedChunkIDs {
		staged[id] = false
	}
	for _, id := range p.StagedTextChunkIDs {
		if _, ok := staged[id]; !ok {
			return ErrKnowledgeGenerationConflict
		}
		staged[id] = p.Indexed
	}
	var indexed, other []string
	for _, id := range live {
		switch text, ok := staged[id]; {
		case !ok:
			result.RetiredChunkIDs = append(result.RetiredChunkIDs, id)
		case text:
			indexed = append(indexed, id)
		default:
			other = append(other, id)
		}
	}
	if len(indexed)+len(other) != len(staged) {
		return ErrKnowledgeGenerationConflict
	}

	activate := func(ids []string, status types.ChunkStatus) error {
		for batch := range slices.Chunk(ids, 500) {
			res := chunks().Where("id IN ? AND parse_generation = ? AND is_enabled = ?", batch, p.NextGeneration, false).
				UpdateColumns(map[string]any{"parse_generation": p.NextGeneration, "is_enabled": true, "status": int(status), "updated_at": p.UpdatedAt})
			if err := checkGenerationWrite(res, len(batch)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := activate(indexed, types.ChunkStatusIndexed); err != nil {
		return err
	}
	if err := activate(other, types.ChunkStatusDefault); err != nil {
		return err
	}
	for batch := range slices.Chunk(result.RetiredChunkIDs, 500) {
		if err := chunks().Where("id IN ?", batch).UpdateColumns(map[string]any{
			"is_enabled": false, "deleted_at": p.UpdatedAt, "updated_at": p.UpdatedAt,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

func switchGenerationEmbeddings(tx *gorm.DB, p interfaces.KnowledgeGenerationPublishParams, result *interfaces.KnowledgeGenerationPublishResult) error {
	// Probe the catalog first. A missing-table error would poison the PostgreSQL transaction.
	var table string
	switch {
	case dialect.IsPostgres(tx):
		var exists bool
		if err := tx.Raw("SELECT to_regclass('embeddings') IS NOT NULL").Scan(&exists).Error; err != nil || !exists {
			if err == nil && p.ExpectLocalEmbeddings {
				return ErrStagedEmbeddingsIncomplete
			}
			return err
		}
		table = "embeddings"
	case dialect.IsSQLite(tx):
		var count int
		if err := tx.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'lite_embeddings'").Scan(&count).Error; err != nil || count == 0 {
			if err == nil && p.ExpectLocalEmbeddings {
				return ErrStagedEmbeddingsIncomplete
			}
			return err
		}
		table = "lite_embeddings"
	default:
		return nil
	}
	match := `EXISTS (SELECT 1 FROM chunks c WHERE c.id = ` + table + `.chunk_id AND c.tenant_id = ? AND c.knowledge_id = ?
 AND c.parse_generation = ? AND c.deleted_at IS NULL AND c.is_enabled = TRUE)`
	rows := func() *gorm.DB { return tx.Table(table).Where("knowledge_id = ?", p.KnowledgeID) }
	enabled := rows().Where(match, p.TenantID, p.KnowledgeID, p.NextGeneration).UpdateColumn("is_enabled", true)
	if enabled.Error != nil {
		return enabled.Error
	}
	if p.Indexed && len(p.StagedTextChunkIDs) > 0 && (p.ExpectLocalEmbeddings || enabled.RowsAffected > 0) {
		var present int64
		for batch := range slices.Chunk(p.StagedTextChunkIDs, 500) {
			var n int64
			if err := rows().Where("chunk_id IN ? AND is_enabled = ?", batch, true).
				Select("COUNT(DISTINCT chunk_id)").Scan(&n).Error; err != nil {
				return err
			}
			present += n
		}
		if present != int64(len(p.StagedTextChunkIDs)) {
			return ErrStagedEmbeddingsIncomplete
		}
	}
	if err := rows().Where("(is_enabled IS NULL OR is_enabled = ?)", true).Where("NOT "+match, p.TenantID, p.KnowledgeID, p.NextGeneration).UpdateColumn("is_enabled", false).Error; err != nil {
		return err
	}
	result.EmbeddingsSwitchedInTx = true
	result.EmbeddingsEnabledCount = enabled.RowsAffected
	return nil
}

// PromoteTableSummaryForGeneration atomically writes a spreadsheet table summary
// only when the document still belongs to expectedGeneration, is not aborted,
// and does not already have a summary description.
func (r *knowledgeRepository) PromoteTableSummaryForGeneration(
	ctx context.Context,
	tenantID uint64,
	knowledgeID string,
	expectedGeneration int64,
	summary string,
) (bool, error) {
	now := time.Now().UTC()
	res := r.db.WithContext(ctx).Model(&types.Knowledge{}).
		Where(
			"id = ? AND tenant_id = ? AND active_parse_generation = ? AND parse_status NOT IN ? AND TRIM(COALESCE(description, '')) = '' AND (summary_status IS NULL OR summary_status IN ?)",
			knowledgeID,
			tenantID,
			expectedGeneration,
			[]string{types.ParseStatusCancelled, types.ParseStatusDeleting},
			[]string{"", types.SummaryStatusNone, types.SummaryStatusPending, types.SummaryStatusFailed, types.SummaryStatusProcessing},
		).
		UpdateColumns(map[string]any{
			"description":    common.CleanInvalidUTF8(summary),
			"summary_status": types.SummaryStatusCompleted,
			"updated_at":     now,
		})
	return res.RowsAffected > 0, res.Error
}
