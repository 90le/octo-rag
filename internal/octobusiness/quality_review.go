package octobusiness

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type qualityScope struct {
	*octointegration.Scope
	ChannelID string
	ModelID   string
	Libraries []qualityLibrary
}

type qualityLibrary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (q *qualityScope) permits(id string) bool {
	for _, library := range q.Libraries {
		if library.ID == id {
			return true
		}
	}
	return false
}

func (s *Service) qualityScope(ctx context.Context, scopeID string) (*qualityScope, error) {
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console || !validText(scopeID, 128) {
		return nil, ErrDenied
	}
	store := octointegration.NewStore(s.db)
	scope, err := store.Get(ctx, p.TenantID, scopeID)
	if err != nil {
		return nil, err
	}
	if scope.VerifiedAt == nil || scope.SyncStatus != "verified" || scope.NameSource != "octo" {
		return nil, ErrDenied
	}
	bindings, err := store.Effective(ctx, p.TenantID, scopeID)
	if err != nil {
		return nil, err
	}
	out := &qualityScope{Scope: scope, Libraries: []qualityLibrary{}}
	for _, binding := range bindings {
		kb, err := s.checkKB(ctx, p, binding.KnowledgeBaseID, false)
		if err != nil {
			return nil, err
		}
		out.Libraries = append(out.Libraries, qualityLibrary{ID: kb.ID, Name: kb.Name})
	}
	var channel struct {
		ID, ModelID string
	}
	ids := octoChannelIDsByAccount(ctx, s.db, p.TenantID, scope.AccountID)
	if len(ids) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	err = s.db.WithContext(ctx).Table("im_channels AS c").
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

type qualityRow struct {
	ID                 string             `json:"id"`
	Question           string             `json:"question"`
	Answer             string             `json:"answer"`
	Outcome            string             `json:"outcome"`
	CreatedAt          time.Time          `json:"created_at"`
	Repeats            int                `json:"unanswered_repeats"`
	GroupKey           string             `json:"group_key"`
	Sources            []QualitySource    `json:"sources,omitempty"`
	UnavailableSources int                `json:"unavailable_sources"`
	Review             *qualityReviewView `json:"review,omitempty"`
	SourceType         string             `json:"source_type,omitempty"`
	ScopeID            string             `json:"scope_id,omitempty"`
	ScopeName          string             `json:"scope_name,omitempty"`
	ChannelID          string             `json:"channel_id,omitempty"`
	BotName            string             `json:"bot_name,omitempty"`
	AskerName          string             `json:"asker_name,omitempty"`
	Interrupted        bool               `json:"interrupted,omitempty"`
	AgentTrace         []string           `json:"agent_trace,omitempty"`
	userID             string
	name               string
	libraries          []string
}

type qualityPage struct {
	Rows       []qualityRow      `json:"rows"`
	Libraries  []qualityLibrary  `json:"libraries"`
	SampleSize int               `json:"sample_size"`
	Truncated  bool              `json:"truncated"`
	Since      time.Time         `json:"since"`
	Until      time.Time         `json:"until"`
	Total      int               `json:"total"`
	Stats      qualityStatistics `json:"stats"`
}

type qualityInbox struct {
	MessageID, Input, Authority, Reply, State string
	CreatedAt                                 time.Time
}

func (entry qualityInbox) row(scope *qualityScope) (qualityRow, bool) {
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
		return qualityRow{}, false
	}
	for _, library := range append(authority.KnowledgeBaseIDs, authority.ManageKnowledgeBaseIDs...) {
		if !scope.permits(library) {
			return qualityRow{}, false
		}
	}
	question := input.Content
	if clean, ok := types.OctoAddressedQuestion(input.Extra); ok {
		question = clean
	}
	question = strings.TrimSpace(question)
	if _, _, command := Confirmation(question); command || strings.HasPrefix(question, "/") || question == "" {
		return qualityRow{}, false
	}
	evidence := QualityTurn{}
	_ = json.Unmarshal([]byte(input.Extra[QualityTurnKey]), &evidence)
	row := qualityRow{
		ID: entry.MessageID, Question: limitQualityText(question, 4000), Answer: limitQualityText(entry.Reply, 8000),
		Outcome: qualityOutcome(entry, evidence), CreatedAt: entry.CreatedAt,
		userID: input.UserID, name: input.UserName,
		libraries: authority.KnowledgeBaseIDs,
	}
	if entry.State != "delivered" {
		row.Answer = ""
	}
	for _, source := range evidence.Sources {
		if contains(row.libraries, source.Library) && (source.WikiSlug != "" || source.ChunkID != "" || source.DocumentID != "") &&
			len(row.Sources) < 12 {
			row.Sources = append(row.Sources, source)
		}
	}
	return row, true
}

func qualityOutcome(entry qualityInbox, evidence QualityTurn) string {
	if entry.State != "delivered" || evidence.Status == "failed" {
		return "failed"
	}
	if evidence.Status == "retrieval_warning" {
		return "retrieval_warning"
	}
	lead, _, _ := strings.Cut(strings.TrimSpace(entry.Reply), "\n\n")
	lead = strings.ToLower(limitQualityText(lead, 350))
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

func limitQualityText(value string, size int) string {
	runes := []rune(value)
	if len(runes) > size {
		return string(runes[:size]) + "…"
	}
	return value
}

func qualityQuestionKey(question string) string {
	question = strings.TrimRight(strings.TrimSpace(question), "?？。!！")
	return strings.ToLower(strings.Join(strings.Fields(question), " "))
}

func (s *Service) qualityInbox(ctx context.Context, scope *qualityScope) *gorm.DB {
	return s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).
		Table("octo_message_inbox").Where("tenant_id = ? AND channel_id = ?", scope.TenantID, scope.ChannelID).
		Where("state IN ?", []string{"delivered", "failed"})
}

func (s *Service) listQuality(ctx context.Context, scopeID string) (*qualityPage, error) {
	return s.queryQuality(ctx, scopeID, qualityFilter{})
}

func (s *Service) markUnavailableQualitySources(ctx context.Context, tenant uint64, rows []qualityRow) error {
	seen := map[QualitySource]bool{}
	sourceKey := func(src QualitySource) QualitySource {
		return QualitySource{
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
	available := map[QualitySource]bool{}
	if len(wikiKeys) > 0 {
		var pages []struct{ KnowledgeBaseID, Slug string }
		err := s.db.WithContext(ctx).Model(&types.WikiPage{}).Select("knowledge_base_id, slug").
			Where("tenant_id = ? AND status = ?", tenant, types.WikiPageStatusPublished).
			Where("(knowledge_base_id, slug) IN ?", wikiKeys).Find(&pages).Error
		if err != nil {
			return err
		}
		for _, page := range pages {
			available[sourceKey(QualitySource{Library: page.KnowledgeBaseID, WikiSlug: page.Slug})] = true
		}
	}
	if len(documentIDs) > 0 {
		var docs []types.Knowledge
		err := s.db.WithContext(ctx).Where("tenant_id = ? AND id IN ?", tenant, documentIDs).Find(&docs).Error
		if err != nil {
			return err
		}
		for i := range docs {
			doc := &docs[i]
			if doc.DeletedAt.Valid || doc.EnableStatus != "enabled" || doc.ParseStatus != types.ParseStatusCompleted ||
				!types.IsCurrentReferenceDocument(doc) || !types.KnowledgeLifecycleAllows(doc, time.Now()) {
				continue
			}
			available[sourceKey(QualitySource{Library: doc.KnowledgeBaseID, DocumentID: doc.ID})] = true
		}
	}
	if len(chunkIDs) > 0 {
		var chunks []struct {
			types.Knowledge
			CurrentChunkID string
		}
		err := s.readableQualityChunks(ctx, tenant).Select("k.*, c.id AS current_chunk_id").
			Where("c.id IN ?", chunkIDs).Find(&chunks).Error
		if err != nil {
			return err
		}
		for _, chunk := range chunks {
			if types.KnowledgeLifecycleAllows(&chunk.Knowledge, time.Now()) {
				available[sourceKey(QualitySource{Library: chunk.KnowledgeBaseID, ChunkID: chunk.CurrentChunkID})] = true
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
