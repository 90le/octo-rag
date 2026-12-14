package session

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ReadChannelChat returns a channel-bound user's read-only conversation.
func (h *Handler) ReadChannelChat(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "20"))
	if err != nil || limit < 1 || limit > 100 {
		c.Status(http.StatusBadRequest)
		return
	}
	var before *time.Time
	if value := c.Query("before_time"); value != "" {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		before = &parsed
	}
	beforeID := c.Query("before_id")
	if beforeID != "" && (before == nil || len(beforeID) > 36) {
		c.Status(http.StatusBadRequest)
		return
	}
	reader, ok := h.messageService.(interface {
		ReadChannelChat(context.Context, string, int, *time.Time, string) (*types.Session, []*types.Message, error)
	})
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	session, messages, err := reader.ReadChannelChat(c.Request.Context(), paramSessionID(c), limit, before, beforeID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.Status(http.StatusNotFound)
		return
	}
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	for _, msg := range messages {
		stripChannelChatThoughts(msg)
	}
	h.filterChannelChatReferences(c.Request.Context(), messages)
	if messages == nil {
		messages = []*types.Message{}
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"session": session, "messages": messages}})
}

func stripChannelChatThoughts(msg *types.Message) {
	if msg.Role == "assistant" {
		msg.Content = agenttools.StripThinkBlocks(msg.Content)
	}
	visible := make(map[string]bool)
	for _, ref := range types.ScanResourceReferences(msg.Content) {
		visible[ref] = true
	}
	for i := range msg.Artifacts {
		if !visible[msg.Artifacts[i].URL] {
			msg.Artifacts[i].URL = ""
		}
	}
}

func (h *Handler) filterChannelChatReferences(ctx context.Context, messages []*types.Message) {
	lookup, ok := h.messageService.(interface {
		ChannelChatKnowledge(context.Context, string) (*types.Knowledge, error)
	})
	chunks, canRead := h.knowledgebaseService.(interface {
		ChannelChatChunks(context.Context, uint64, []string) ([]*types.Chunk, error)
	})
	byTenant := make(map[uint64][]string)
	caller := types.CallerFromContext(ctx)
	allowed := make(map[string]*types.Knowledge)
	checked := make(map[string]bool)
	for _, message := range messages {
		if ok && canRead && message.Role == "assistant" && caller.UserID != "" {
			for _, ref := range message.KnowledgeReferences {
				if ref == nil || ref.KnowledgeID == "" || ref.ID == "" {
					continue
				}
				if !checked[ref.KnowledgeID] {
					checked[ref.KnowledgeID] = true
					knowledge, err := lookup.ChannelChatKnowledge(ctx, ref.KnowledgeID)
					if err == nil && types.IsCurrentReferenceDocument(knowledge) && knowledge.ID == ref.KnowledgeID &&
						knowledge.KnowledgeBaseID != "" {
						kb, err := h.knowledgebaseService.GetKnowledgeBaseByIDOnly(ctx, knowledge.KnowledgeBaseID)
						if err == nil && kb != nil && kb.ID == knowledge.KnowledgeBaseID &&
							kb.TenantID == knowledge.TenantID {
							_, err = access.ResolveKB(
								ctx, access.KBRequest{Caller: caller}, kb, types.OrgRoleViewer,
								h.kbShareService, h.agentShareService,
							)
							if err == nil {
								allowed[ref.KnowledgeID] = knowledge
							}
						}
					}
				}
				knowledge := allowed[ref.KnowledgeID]
				if knowledge == nil || (ref.KnowledgeBaseID != "" && ref.KnowledgeBaseID != knowledge.KnowledgeBaseID) {
					continue
				}
				byTenant[knowledge.TenantID] = append(byTenant[knowledge.TenantID], ref.ID)
			}
		}
	}
	live := make(map[string]*types.Chunk)
	for owner, ids := range byTenant {
		rows, err := chunks.ChannelChatChunks(ctx, owner, ids)
		if err != nil {
			continue
		}
		for _, c := range rows {
			if c != nil && c.TenantID == owner {
				live[c.ID] = c
			}
		}
	}
	for _, message := range messages {
		var safe types.References
		if message.Role == "assistant" {
			for _, ref := range message.KnowledgeReferences {
				if ref == nil {
					continue
				}
				k, c := allowed[ref.KnowledgeID], live[ref.ID]
				if !types.MatchesReferenceChunk(k, c, ref) {
					continue
				}
				// Keep the original citation number, never the stored snippet or metadata.
				safe = append(safe, &types.SearchResult{
					ID: c.ID, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID,
					KnowledgeTitle: k.Title, KnowledgeFilename: k.FileName,
					Content: c.Content, ChunkIndex: c.ChunkIndex, Seq: ref.Seq,
					StartAt: c.StartAt, EndAt: c.EndAt, Score: ref.Score, ChunkType: string(c.ChunkType),
				})
			}
		}
		message.KnowledgeReferences = safe
	}
}
