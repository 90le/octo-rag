package im

import (
	"context"
	"io"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

const privateOriginalKey = "octo_private_original"

// PrivateOriginalNotice discloses neither the requested file nor delivery status to the group.
const PrivateOriginalNotice = "此请求仅限私聊，请到私聊查看或继续。"

// ProtectPrivateOriginal freezes the reply audience before durable queueing.
// It only narrows output. It cannot request delivery, select a tool or grant access.
func (m *IncomingMessage) ProtectPrivateOriginal(scope *ExecutionScope) {
	if m == nil || m.Extra == nil {
		return
	}
	delete(m.Extra, privateOriginalKey)
	if m.privateOriginal(scope) {
		m.Extra[privateOriginalKey] = "1"
	}
}

// PrivateOriginalReply applies to every group frame, including retries.
func (m *IncomingMessage) PrivateOriginalReply() bool {
	return m != nil && m.ChatType == ChatTypeGroup && (m.Extra[privateOriginalKey] == "1" || m.privateOriginal(m.executionScope))
}

func (m *IncomingMessage) privateOriginal(scope *ExecutionScope) bool {
	if m.ChatType != ChatTypeGroup || scope == nil || scope.OpenOriginals == "" {
		return false
	}
	text := strings.ToLower(strings.Join(strings.Fields(imNativeQuestion(m)), ""))
	if strings.HasPrefix(text, "/") {
		return false
	}
	for _, s := range []string{"仅私聊", "只私聊", "只在私聊", "仅在私聊", "僅私聊", "只发给我", "私发给我", "私信给我", "只发我", "单独发给我", "私發給我", "tomeprivately", "sendprivately", "仅发给我", "不要发到群", "不要在群里发", "发给@", "發給@"} {
		if strings.Contains(text, s) {
			return true
		}
	}
	for _, s := range []string{
		"原件", "原文件", "原檔", "附件", "original", "文件", "文档", "ppt", "word", "excel", "pdf", "演示稿", "表格", "幻灯片",
		".doc", ".docx", ".xls", ".xlsx", ".csv", ".ppt", ".pptx", ".pdf",
		".wps", ".et", ".dps", ".zip", ".rar", ".7z", ".txt", ".md",
		".png", ".jpg", ".jpeg", ".webp", ".json", ".tsv", ".yaml", ".yml",
	} {
		if strings.Contains(text, s) && (strings.Contains(text, "私发") || strings.Contains(text, "私信") || strings.Contains(text, "私聊") || strings.Contains(text, "私發") || strings.Contains(text, "privately") || strings.Contains(text, "仅本人")) {
			return true
		}
	}
	return false
}

// Only the verified DM may display original metadata until the service
// has a separate explicit audience grant. Message text cannot widen it.
func (r turnKnowledgeReader) CanShowCandidates() bool {
	return r.binding != nil && r.binding.msg.ChatType == ChatTypeDirect
}

type turnKnowledgeReader struct{ binding *octoExecutionBinding }

func (r turnKnowledgeReader) Revalidate(ctx context.Context) error {
	if r.binding == nil {
		return ErrScopeDenied
	}
	_, err := r.binding.recheck(ctx)
	return err
}

func (r turnKnowledgeReader) Read(ctx context.Context, k *types.Knowledge, index int, stage io.Writer) (types.KnowledgeOriginalRef, error) {
	if r.binding == nil || k == nil || r.binding.tenantID != k.TenantID {
		return types.KnowledgeOriginalRef{}, ErrScopeDenied
	}
	svc := r.binding.service
	return octointegration.NewStore(svc.db).ReadOriginal(ctx, svc.knowledgeService, k, index, stage)
}

type knowledgeOriginalSender interface {
	DeliverKnowledgeOriginal(context.Context, *IncomingMessage, string) (octobusiness.SessionArtifactResult, error)
}

type (
	privateOriginalTurn    struct{}
	knowledgeDeliveryKey   struct{}
	knowledgeDeliveryState struct {
		mu       sync.Mutex
		terminal bool
		message  string
	}
)

func (s *knowledgeDeliveryState) record(result octobusiness.SessionArtifactResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminal {
		return
	}
	if err != nil || result.Message == "" {
		s.message = "未能核实原件或收件范围，未确认发送。"
		return
	}
	s.terminal = result.Accepted || result.Uncertain
	s.message = result.Message
}

func (s *knowledgeDeliveryState) status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.message
}
