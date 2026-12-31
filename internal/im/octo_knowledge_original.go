package im

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"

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
	for _, s := range []string{"仅私聊", "只私聊", "只在私聊", "仅在私聊", "僅私聊", "只发给我", "私发给我", "私信给我", "只发我", "单独发给我", "私發給我", "tomeprivately", "sendprivately", "仅发给我", "不要发到群", "不要在群里发", "发给@", "发送给@", "發給@"} {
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

// CanShowCandidates reports whether original-file metadata may be displayed
// in the current conversation. DMs are always allowed; authorized group/subarea
// chats are allowed in live mode unless the user requested a private-only reply.
func (r turnKnowledgeReader) CanShowCandidates() bool {
	if r.binding == nil {
		return false
	}
	if r.binding.msg.ChatType == ChatTypeDirect {
		return true
	}
	if r.binding.msg.ChatType == ChatTypeGroup {
		openOriginals := ""
		if r.binding.admittedScope != nil {
			openOriginals = r.binding.admittedScope.OpenOriginals
		} else if r.binding.msg.executionScope != nil {
			openOriginals = r.binding.msg.executionScope.OpenOriginals
		}
		if types.IsIMOriginalsLiveMode(openOriginals) &&
			!r.binding.msg.PrivateOriginalReply() &&
			!r.binding.msg.privateOriginal(r.binding.admittedScope) {
			return true
		}
	}
	return false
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
	if r.binding == nil || r.binding.service == nil || k == nil || r.binding.tenantID != k.TenantID || !slices.Contains(r.binding.originalKBs, k.KnowledgeBaseID) {
		return types.KnowledgeOriginalRef{}, ErrScopeDenied
	}
	return r.binding.service.integrationPort().ReadOriginal(ctx, k, index, stage)
}

type knowledgeOriginalSender interface {
	DeliverKnowledgeOriginal(context.Context, *IncomingMessage, string) (OctoSessionArtifactResult, error)
}

type knowledgeDeliveryState struct {
	mu       sync.Mutex
	terminal bool
	message  string
}

func (s *knowledgeDeliveryState) record(result OctoSessionArtifactResult, err error) {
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
