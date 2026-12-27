package quality

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// QualityScope executes the QualityScope operation on Service.
func (s *Service) QualityScope(ctx context.Context, scopeID string) (*shared.QualityScope, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console || !shared.ValidText(scopeID, 128) {
		return nil, shared.ErrDenied
	}
	store := octointegration.NewStore(s.DB)
	scope, err := store.Get(ctx, p.TenantID, scopeID)
	if err != nil {
		return nil, err
	}
	if scope.VerifiedAt == nil || scope.SyncStatus != "verified" || scope.NameSource != "octo" {
		return nil, shared.ErrDenied
	}
	bindings, err := store.Effective(ctx, p.TenantID, scopeID)
	if err != nil {
		return nil, err
	}
	out := &shared.QualityScope{Scope: scope, Libraries: []shared.QualityLibrary{}}
	for _, binding := range bindings {
		kb, err := s.CheckKB(ctx, p, binding.KnowledgeBaseID, false)
		if err != nil {
			return nil, err
		}
		out.Libraries = append(out.Libraries, shared.QualityLibrary{ID: kb.ID, Name: kb.Name})
	}
	var channel struct {
		ID, ModelID string
	}
	ids := shared.OctoChannelIDsByAccount(ctx, s.DB, p.TenantID, scope.AccountID)
	if len(ids) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	err = s.DB.WithContext(ctx).Table("im_channels AS c").
		Select("c.id, a.config->>'model_id' AS model_id").
		Joins("JOIN custom_agents a ON a.id = c.agent_id AND a.tenant_id = c.tenant_id AND a.deleted_at IS NULL").
		Where("c.tenant_id = ? AND c.platform = 'octo' AND c.deleted_at IS NULL", p.TenantID).
		Where("c.id IN ?", ids).Order("c.enabled DESC, c.id").Take(&channel).Error
	if err != nil {
		return nil, err
	}
	out.ChannelID, out.ModelID = channel.ID, channel.ModelID
	return out, nil
}

// QualityInboxRow represents QualityInboxRow data.
type QualityInboxRow struct {
	MessageID, Input, Authority, Reply, State string
	CreatedAt                                 time.Time
}

// Row executes the Row operation on QualityInboxRow.
func (entry QualityInboxRow) Row(scope *shared.QualityScope) (shared.QualityRow, bool) {
	var input struct {
		MessageType, UserID, UserName, Content, ChatType string
		Extra                                            map[string]string
	}
	var authority struct {
		AccountID, ScopeID                       string
		KnowledgeBaseIDs, ManageKnowledgeBaseIDs []string
	}
	if json.Unmarshal([]byte(entry.Input), &input) != nil ||
		json.Unmarshal([]byte(entry.Authority), &authority) != nil ||
		input.MessageType != "text" || input.ChatType != "group" || input.UserID == "" ||
		input.Extra["octo_group_id"] != scope.GroupID || input.Extra["octo_subarea_id"] != scope.SubareaID ||
		input.Extra["octo_card_event_key"] != "" || authority.ScopeID != scope.ID ||
		authority.AccountID != scope.AccountID || len(authority.KnowledgeBaseIDs) == 0 {
		return shared.QualityRow{}, false
	}
	for _, library := range append(authority.KnowledgeBaseIDs, authority.ManageKnowledgeBaseIDs...) {
		if !scope.Permits(library) {
			return shared.QualityRow{}, false
		}
	}
	question := input.Content
	if clean, ok := types.OctoAddressedQuestion(input.Extra); ok {
		question = clean
	}
	question = strings.TrimSpace(question)
	if _, _, command := shared.Confirmation(question); command || strings.HasPrefix(question, "/") || question == "" {
		return shared.QualityRow{}, false
	}
	evidence := shared.QualityTurn{}
	_ = json.Unmarshal([]byte(input.Extra[shared.QualityTurnKey]), &evidence)
	row := shared.QualityRow{
		ID: entry.MessageID, Question: shared.LimitQualityText(question, 4000), Answer: shared.LimitQualityText(entry.Reply, 8000),
		Outcome: QualityOutcome(entry, evidence), CreatedAt: entry.CreatedAt,
		UserID: input.UserID, Name: input.UserName,
		Libraries: authority.KnowledgeBaseIDs,
	}
	if entry.State != "delivered" {
		row.Answer = ""
	}
	for _, source := range evidence.Sources {
		if shared.Contains(row.Libraries, source.Library) && (source.WikiSlug != "" || source.ChunkID != "" || source.DocumentID != "") &&
			len(row.Sources) < 12 {
			row.Sources = append(row.Sources, source)
		}
	}
	return row, true
}

// QualityOutcome implements the QualityOutcome operation.
func QualityOutcome(entry QualityInboxRow, evidence shared.QualityTurn) string {
	if entry.State != "delivered" || evidence.Status == "failed" {
		return "failed"
	}
	if evidence.Status == "retrieval_warning" {
		return "retrieval_warning"
	}
	lead, _, _ := strings.Cut(strings.TrimSpace(entry.Reply), "\n\n")
	lead = strings.ToLower(shared.LimitQualityText(lead, 350))
	for _, phrase := range []string{
		"没有答案", "未找到相关", "没有找到相关", "资料中没有", "没有可检索", "缺少依据", "无法核实",
		"未说明", "未提供", "没有写明", "没有明确", "无法确认", "没有提到", "未提及", "我无法给出",
		"not enough information", "could not find",
	} {
		if strings.Contains(lead, phrase) {
			return "suspected_gap"
		}
	}
	return "answered"
}

// QualityQuestionKey implements the QualityQuestionKey operation.
func QualityQuestionKey(question string) string {
	question = strings.TrimRight(strings.TrimSpace(question), "?？。!！")
	return strings.ToLower(strings.Join(strings.Fields(question), " "))
}

// QualityInbox executes the QualityInbox operation on Service.
func (s *Service) QualityInbox(ctx context.Context, scope *shared.QualityScope) *gorm.DB {
	return s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).
		Table("octo_message_inbox").Where("tenant_id = ? AND channel_id = ?", scope.TenantID, scope.ChannelID).
		Where("state IN ?", []string{"delivered", "failed"})
}

// MarkUnavailableQualitySources executes the MarkUnavailableQualitySources operation on Service.
func (s *Service) MarkUnavailableQualitySources(ctx context.Context, tenant uint64, rows []shared.QualityRow) error {
	seen := map[shared.QualitySource]bool{}
	sourceKey := func(src shared.QualitySource) shared.QualitySource {
		return shared.QualitySource{
			Library: src.Library, WikiSlug: src.WikiSlug, ChunkID: src.ChunkID, DocumentID: src.DocumentID,
		}
	}
	var wikiKeys [][]string
	var chunkIDs []string
	var documentIDs []string
	for _, row := range rows {
		for _, src := range row.Sources {
			key := sourceKey(src)
			if seen[key] {
				continue
			}
			seen[key] = true
			if src.WikiSlug != "" {
				wikiKeys = append(wikiKeys, []string{src.Library, src.WikiSlug})
			} else if src.DocumentID != "" {
				documentIDs = append(documentIDs, src.DocumentID)
			} else {
				chunkIDs = append(chunkIDs, src.ChunkID)
			}
		}
	}
	available := map[shared.QualitySource]bool{}
	if len(wikiKeys) > 0 {
		var pages []struct{ KnowledgeBaseID, Slug string }
		err := s.DB.WithContext(ctx).Model(&types.WikiPage{}).Select("knowledge_base_id, slug").
			Where("tenant_id = ? AND status = ?", tenant, types.WikiPageStatusPublished).
			Where("(knowledge_base_id, slug) IN ?", wikiKeys).Find(&pages).Error
		if err != nil {
			return err
		}
		for _, page := range pages {
			available[sourceKey(shared.QualitySource{Library: page.KnowledgeBaseID, WikiSlug: page.Slug})] = true
		}
	}
	if len(documentIDs) > 0 {
		var docs []types.Knowledge
		err := s.DB.WithContext(ctx).Where("tenant_id = ? AND id IN ?", tenant, documentIDs).Find(&docs).Error
		if err != nil {
			return err
		}
		for i := range docs {
			doc := &docs[i]
			if doc.DeletedAt.Valid || doc.EnableStatus != "enabled" || doc.ParseStatus != types.ParseStatusCompleted ||
				!types.IsCurrentReferenceDocument(doc) || !types.KnowledgeLifecycleAllows(doc, time.Now()) {
				continue
			}
			available[sourceKey(shared.QualitySource{Library: doc.KnowledgeBaseID, DocumentID: doc.ID})] = true
		}
	}
	if len(chunkIDs) > 0 {
		var chunks []struct {
			types.Knowledge
			CurrentChunkID string
		}
		err := s.ReadableQualityChunks(ctx, tenant).Select("k.*, c.id AS current_chunk_id").
			Where("c.id IN ?", chunkIDs).Find(&chunks).Error
		if err != nil {
			return err
		}
		for _, chunk := range chunks {
			if types.KnowledgeLifecycleAllows(&chunk.Knowledge, time.Now()) {
				available[sourceKey(shared.QualitySource{Library: chunk.KnowledgeBaseID, ChunkID: chunk.CurrentChunkID})] = true
			}
		}
	}
	for i := range rows {
		for _, source := range rows[i].Sources {
			if !available[sourceKey(source)] {
				rows[i].UnavailableSources++
			}
		}
	}
	return nil
}
