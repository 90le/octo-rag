package im

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/brand"
	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/storageurl"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
)

// imCitationTagRe matches inline citation tags produced by the agent pipeline.
// These tags are rendered as interactive UI in the web frontend but are meaningless
// in IM platforms, so they must be stripped before sending.
var imCitationTagRe = regexp.MustCompile(`<(?:kb|web)\b[^>]*/?>`)

// stripIMCitationTags removes <kb .../> and <web .../> inline citation tags from s.
func stripIMCitationTags(s string) string {
	return imCitationTagRe.ReplaceAllString(s, "")
}

// imageXMLBlockRe matches <image ...>...</image> blocks produced by
// EnrichContentWithImageInfo in the RAG context pipeline. These blocks contain
// metadata for the LLM and must be stripped before sending to IM platforms.
var imageXMLBlockRe = regexp.MustCompile(`(?s)<image\b[^>]*>.*?</image>`)

// imageOriginalRe extracts the original markdown image syntax from <image_original> tags.
var imageOriginalRe = regexp.MustCompile(`<image_original>(.*?)</image_original>`)

// stripImageXMLTags collapses <image> blocks back to plain markdown.
// Extracts the original ![alt](url) from <image_original> when present,
// otherwise drops the block entirely.
func stripImageXMLTags(s string) string {
	return imageXMLBlockRe.ReplaceAllStringFunc(s, func(block string) string {
		if m := imageOriginalRe.FindStringSubmatch(block); len(m) > 1 {
			return m[1]
		}
		return ""
	})
}

// rewriteStorageURLs replaces all storage references in content with HTTP URLs
// so IM clients — which cannot attach WeKnora credentials to an image fetch —
// can render them. See internal/storageurl for the shared implementation.
func rewriteStorageURLs(ctx context.Context, content string, resolver *storageurl.FileServiceResolver) string {
	if resolver == nil {
		return content
	}
	return storageurl.Rewrite(ctx, content, resolver, "IM")
}

// ── Streaming holdback helpers ──
// During streaming, content is flushed in 300ms batches. A storage reference or
// an XML tag may be split across two batches. These helpers detect incomplete
// patterns at the end of a chunk so the caller can hold them back until the
// next flush completes them.

// incompleteXMLTagRe matches the opening of an <image…>, <kb…>, or <web…> tag
// that reaches the end of the string without a closing '>'.
var incompleteXMLTagRe = regexp.MustCompile(
	`<(?:image|image_original|image_caption|image_ocr|kb|web)[^>]*$`,
)

// findIncompleteXMLTag returns the byte offset of a potentially truncated XML
// tag at the tail of s, or -1 if none.
func findIncompleteXMLTag(s string) int {
	loc := incompleteXMLTagRe.FindStringIndex(s)
	if loc == nil {
		return -1
	}
	return loc[0]
}

// holdbackCutoff returns the earliest incomplete-pattern offset at the tail of
// chunk, or len(chunk) if the chunk is safe to flush entirely.
func holdbackCutoff(chunk string) int {
	cutoff := storageurl.HoldbackCutoff(chunk)
	if idx := findIncompleteXMLTag(chunk); idx >= 0 && idx < cutoff {
		cutoff = idx
	}
	return cutoff
}

// formatIMOutboundAnswer strips thinking/tool blocks and applies IM content cleanup.
func formatIMOutboundAnswer(ctx context.Context, raw string, resolver *storageurl.FileServiceResolver) string {
	return cleanIMContent(ctx, FormatIMDisplayContent(raw, StreamDisplayFinal), resolver)
}

func (s *Service) formatIMStreamFinal(
	ctx context.Context, parts IMStreamParts, refs []*types.SearchResult, resolver *storageurl.FileServiceResolver,
) string {
	answer := s.appendOctoSources(ctx, FormatIMFinalFromParts(parts), refs)
	return cleanIMContent(ctx, answer, resolver)
}

// formatIMOutboundAnswerOrFallback guarantees that cleanup cannot turn a
// non-empty model payload (for example, a think-only response) into an empty IM
// message. Callers may pass imErrorFallback or imCancelledFallback as raw when
// QA itself failed or was stopped.
func formatIMOutboundAnswerOrFallback(
	ctx context.Context,
	raw string,
	resolver *storageurl.FileServiceResolver,
) string {
	content := formatIMOutboundAnswer(ctx, raw, resolver)
	if strings.TrimSpace(content) == "" {
		content = imNoAnswerFallback
	}
	return appendSandboxUnavailableNotice(ctx, content)
}

// imOutboundContext keeps values from ctx but drops cancellation. /stop cancels
// the QA request; Feishu CardKit calls honor that deadline and would otherwise
// leave the thinking placeholder on screen.
func imOutboundContext(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

var errAgentExecutionFailed = errors.New("agent execution failed")

// Stable IM failure codes are safe to store in the inbox and logs.
const (
	FailureCodeScopeRevoked       = "scope_revoked"
	FailureCodeSandboxUnavailable = "sandbox_unavailable"
	// FailureCodeSandboxContainerLost identifies loss of an already bound IM container.
	FailureCodeSandboxContainerLost = "sandbox_container_lost"
	// FailureCodeWorkspaceLeaseLost identifies a lost IM workspace reservation.
	FailureCodeWorkspaceLeaseLost    = "workspace_lease_lost"
	FailureCodeLLMTimeout            = "llm_timeout"
	FailureCodeProviderError         = "provider_error"
	FailureCodeAttachmentLimit       = "attachment_limit"
	FailureCodeAttachmentUnavailable = "attachment_unavailable"
	FailureCodeWorkspaceQuota        = "workspace_quota"
	FailureCodeTaskCancelled         = "task_cancelled"
	FailureCodeNoProgress            = "no_progress"
	imScopeRevokedFallback           = "相关资料或会话权限已变更，未能继续发送本次结果。请确认权限后重新提问。"
	imTimeoutFallback                = "本次处理耗时较长已超时，请简化问题或拆分为多步后重试。"
)

// Match whole HTTP status fields, never digits embedded in a request ID.
func imProviderStatus(text string) bool {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	for i, field := range fields {
		switch field {
		case "429", "502", "503", "504":
			if i == 0 {
				return true
			}
			switch fields[i-1] {
			case "http", "status", "code", "upstream", "provider", "llm":
				return true
			}
		}
	}
	return false
}

// Match only definite limit errors emitted by attachment admission and the
// channel downloaders. A failed read can have the same prefix as a size error.
func imAttachmentLimitExceeded(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		text := strings.ToLower(err.Error())
		switch text {
		case "octo attachment exceeds limit", "attachment exceeds limit", "attachment too large",
			"im attachment limit exceeded",
			"too many inline images", "too many octo rich-text images", "too many attachments",
			"inline image exceeds the vision size limit":
			return true
		}
		size, ok := strings.CutPrefix(text, "attachment exceeds the ")
		if !ok {
			continue
		}
		for _, suffix := range []string{"-byte limit", " mib limit", " mb limit"} {
			if value, ok := strings.CutSuffix(size, suffix); ok {
				if n, parseErr := strconv.ParseInt(value, 10, 64); parseErr == nil && n > 0 {
					return true
				}
			}
		}
	}
	return false
}

func classifyIMAttachmentFailure(err error) (code, userReply string) {
	switch {
	case errors.Is(err, ErrScopeDenied), errors.Is(err, event.ErrCompletionEvidence):
		return FailureCodeScopeRevoked, imScopeRevokedFallback
	case errors.Is(err, context.Canceled):
		return FailureCodeTaskCancelled, imCancelledFallback
	case imAttachmentLimitExceeded(err):
		return FailureCodeAttachmentLimit, "附件大小或数量超出限制，请精简附件后重试。"
	default:
		return FailureCodeAttachmentUnavailable, "❌ 无法读取此附件，请重试或改用文字描述。"
	}
}

// ClassifyIMFailure returns only fixed labels and copy. Some provider and
// attachment errors arrive as strings across the event bus.
func ClassifyIMFailure(err error) (code, userReply string) {
	switch {
	case err == nil:
		return "", imNoAnswerFallback
	case errors.Is(err, ErrScopeDenied), errors.Is(err, event.ErrCompletionEvidence),
		errors.Is(err, appservice.ErrWorkspaceSourceProvenance):
		return FailureCodeScopeRevoked, imScopeRevokedFallback
	case errors.Is(err, types.ErrAgentNoProgress):
		return FailureCodeNoProgress, "连续尝试没有推进当前目标，已暂停。请补充资料或调整要求后继续。"
	case errors.Is(err, context.Canceled):
		return FailureCodeTaskCancelled, imCancelledFallback
	case errors.Is(err, context.DeadlineExceeded):
		return FailureCodeLLMTimeout, imTimeoutFallback
	case errors.Is(err, types.ErrIMWorkspaceLeaseLost):
		return FailureCodeWorkspaceLeaseLost, "当前任务的工作区租约已失效，未能保存本次更改，请重新发起任务。"
	case errors.Is(err, types.ErrIMWorkspaceContainerLost):
		return FailureCodeSandboxContainerLost, "隔离工作区在执行途中意外中止，未保存的更改可能已丢失，请重新发起任务。"
	}
	text := strings.ToLower(err.Error())
	has := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(text, word) {
				return true
			}
		}
		return false
	}
	workspace := has("workspace", "sandbox", "工作区", "沙箱")
	var quota *types.StorageQuotaExceededError
	switch {
	case has("attachment", "inline image", "rich-text images", "附件"):
		return classifyIMAttachmentFailure(err)
	case errors.Is(err, sandbox.ErrIMProjectCapacity), errors.As(err, &quota),
		has("no space left", "disk quota exceeded"), workspace && has("quota", "capacity", "size limit", "out of space", "insufficient space", "space limit", "空间不足", "容量"):
		return FailureCodeWorkspaceQuota, "当前工作区存储空间不足，请清理旧文件或稍后重试。"
	case errors.Is(err, appservice.ErrWorkspaceUnavailable), errors.Is(err, appservice.ErrWorkspaceConflict),
		errors.Is(err, appservice.ErrWorkspaceManifest),
		errors.Is(err, sandbox.ErrIMStopUnconfirmed),
		errors.Is(err, sandbox.ErrIMSandboxNotFound), errors.Is(err, sandbox.ErrIMDiskLimitUnavailable),
		errors.Is(err, sandbox.ErrIMOutputLimitUnavailable), errors.Is(err, sandbox.ErrIMProjectInvalid),
		errors.Is(err, sandbox.ErrIMProjectExists), errors.Is(err, types.ErrIMSandboxDenied),
		has("octo sandbox:", "im artifact ", "im staged artifact", "im sandbox "),
		workspace && has("unavailable", "not available", "不可用", "not ready"):
		return FailureCodeSandboxUnavailable, "隔离工作区暂时不可用，请稍后重试。"
	case has("context deadline exceeded", "llm timeout", "model timeout", "llm stream stalled"):
		return FailureCodeLLMTimeout, imTimeoutFallback
	case imProviderStatus(text), has("rate limit", "too many requests", "upstream provider", "provider error", "provider unavailable", "model unavailable", "bad gateway"):
		return FailureCodeProviderError, "模型服务暂时波动，请稍后重试。"
	default:
		return "", imErrorFallback
	}
}

type imFailureKey struct{}

// WithIMFailure starts a per-execution diagnostic shared by the outer
// lifecycle callback and the child contexts created under the session lock.
func WithIMFailure(ctx context.Context, err error) context.Context {
	ctx = context.WithValue(ctx, imFailureKey{}, new(atomic.Pointer[string]))
	if err != nil {
		recordIMFailure(ctx, err)
	}
	return ctx
}

// FailureCodeFromContext never exposes an error string supplied by a caller.
func FailureCodeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if state, _ := ctx.Value(imFailureKey{}).(*atomic.Pointer[string]); state != nil {
		if code := state.Load(); code != nil {
			return *code
		}
	}
	return ""
}

func imLogReason(err error) string {
	code, _ := ClassifyIMFailure(err)
	if code == "" {
		return "unknown"
	}
	return code
}

func recordIMFailure(ctx context.Context, err error) {
	code, _ := ClassifyIMFailure(err)
	revoked := (errors.Is(err, ErrScopeDenied) && !errors.Is(err, event.ErrCompletionEvidence)) ||
		errors.Is(err, appservice.ErrWorkspaceSourceProvenance)
	recordIMFailureCode(ctx, code, revoked)
}

func recordIMFailureCode(ctx context.Context, code string, revoked bool) {
	if code == "" {
		logger.Warnf(ctx, "[IM] QA failed reason_code=unknown")
		return
	}
	if state, _ := ctx.Value(imFailureKey{}).(*atomic.Pointer[string]); state != nil {
		if code == FailureCodeTaskCancelled && octoTaskExecutionStateFromContext(ctx).stopped() {
			// A confirmed stop also closes the normal reply gate. That denial
			// must not turn a cancellation into a permissions incident.
			state.Store(&code)
		} else if revoked {
			state.Store(&code)
		} else if !state.CompareAndSwap(nil, &code) {
			return
		}
	}
	logger.Warnf(ctx, "[IM] QA failed reason_code=%s", code)
}

func imQAFailureReply(err error) string {
	_, reply := ClassifyIMFailure(err)
	return reply
}

func isIMSandboxToolCall(toolName string, args map[string]interface{}) bool {
	if isIMSandboxWriteTool(toolName) || isIMSandboxOutputWriteArgs(toolName, args) {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(toolName))
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, "sandbox_") {
		return true
	}
	switch name {
	case agenttools.ToolListSandboxFiles,
		agenttools.LegacyToolReadSandboxFile,
		agenttools.ToolWriteSkillFile,
		agenttools.ToolEditSkillFile,
		agenttools.ToolWorkWait,
		agenttools.ToolWorkCancel,
		"write_script",
		"apply_patch",
		"local_browser",
		"shell":
		return true
	default:
		return false
	}
}

func markIMSandboxToolUsed(ctx context.Context, toolName string, args map[string]interface{}) {
	if !isIMSandboxToolCall(toolName, args) {
		return
	}
	if st := imTurnStateFromContext(ctx); st != nil && st.sandboxUsed != nil {
		st.sandboxUsed.Store(true)
	}
}

func imQAFailureReplyForContext(ctx context.Context, err error) string {
	answer := imQAFailureReply(err)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if ok && (grant.AllowShell || grant.AllowSkills || grant.AllowProject) &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		if st := imTurnStateFromContext(ctx); st != nil && st.sandboxUsed != nil && !st.sandboxUsed.Load() {
			return answer
		}
		return answer + "\n未完成的沙箱临时文件可能丢失；已交付的文件不受影响。"
	}
	return answer
}

// cleanIMContent applies all IM-specific content transformations:
//  1. Collapse <image> XML blocks back to plain markdown
//  2. Strip <kb/> and <web/> citation tags
//  3. Rewrite storage references to HTTP URLs using their owning storage instance
func cleanIMContent(ctx context.Context, content string, resolver *storageurl.FileServiceResolver) string {
	content = stripImageXMLTags(content)
	content = stripIMCitationTags(content)
	if resolver != nil {
		resolver.WithContext(ctx)
	}
	content = rewriteStorageURLs(ctx, content, resolver)
	return content
}

// newIMFileServiceResolver builds a per-message storage backend resolver. The
// cache lives for one cleanIMContent / outbound message so a long answer does
// not re-create an SDK client for every reference.
func newIMFileServiceResolver(
	tenant *types.Tenant,
	defaultSvc interfaces.FileService,
	storageResolvers ...interfaces.StorageBackendResolver,
) *storageurl.FileServiceResolver {
	return storageurl.NewFileServiceResolver(tenant, defaultSvc, storageResolvers...)
}

// Every platform and output mode uses the same resource-aware resolver. Keep
// it scoped to the reply so shared KB images select their owner's backend and
// multiple images on the same instance reuse its client during streaming.
func (s *Service) newOutboundFileServiceResolver(
	tenant *types.Tenant,
	agent *types.CustomAgent,
	kbIDs []string,
) *storageurl.FileServiceResolver {
	return newIMFileServiceResolver(tenant, s.defaultFileSvc, s.storageResolver).
		WithResources(s.resourceCatalog, s.tenantService).
		WithAuthorization(func(ctx context.Context, reference string) error {
			return s.authorizeOutboundResource(ctx, tenant, agent, kbIDs, reference)
		})
}

func buildIMFileServiceForProvider(
	tenant *types.Tenant,
	provider string,
	defaultSvc interfaces.FileService,
) interfaces.FileService {
	return storageurl.BuildFileServiceForProvider(tenant, provider, defaultSvc)
}

// resolveIMFileServiceForPath is a test/helper entry point without caching.
func resolveIMFileServiceForPath(tenant *types.Tenant, filePath string, defaultSvc interfaces.FileService) interfaces.FileService {
	return newIMFileServiceResolver(tenant, defaultSvc).ResolveFileService(filePath)
}

// nonTextTypeLabel maps a message type to a Chinese label for LLM instructions.
var nonTextTypeLabel = map[string]string{
	"image": "图片",
	"file":  "文件",
	"video": "视频",
	"voice": "语音",
}

func sanitizeQuotedLabel(name string) string {
	return strings.NewReplacer("「", "", "」", "", "\r", " ", "\n", " ").Replace(strings.TrimSpace(name))
}

func formatQuotedAttachmentNote(quote *QuotedMessage) string {
	label := nonTextTypeLabel[quote.NonTextType]
	if label == "" {
		label = "该类型的"
	}
	if len(quote.Attachments) > 1 {
		names := make([]string, 0, len(quote.Attachments))
		for _, att := range quote.Attachments {
			if n := sanitizeQuotedLabel(att.FileName); n != "" {
				names = append(names, "「"+n+"」")
			}
		}
		listDesc := fmt.Sprintf("（共 %d 个）", len(quote.Attachments))
		if len(names) > 0 {
			listDesc = fmt.Sprintf("（共 %d 个，含 %s）", len(quote.Attachments), strings.Join(names, "、"))
		}
		switch {
		case quote.AttachmentReady && quote.AttachmentError != "":
			return "用户引用了一条" + label + "消息" + listDesc + "，已读取部分内容作为本轮附件，但存在读取失败项（" +
				quote.AttachmentError + "）。请仅结合已成功读取的附件回答，并如实告知用户未成功读取的部分，不要猜测未读取图片或文件的内容。"
		case quote.AttachmentReady:
			return "用户引用了一条" + label + "消息" + listDesc + "，其内容已作为本轮附件提供，请结合附件内容回答，不要说无法查看。"
		case quote.AttachmentError != "":
			return "用户引用了一条" + label + "消息" + listDesc + "，但读取失败（" + quote.AttachmentError +
				"）。请如实告知用户未能读取该" + label + "，建议用户重新发送或改用文字描述。不要猜测该消息的内容。"
		}
	}
	if name := sanitizeQuotedLabel(quote.FileName); quote.FileKey != "" && name != "" {
		switch {
		case quote.AttachmentReady && quote.AttachmentError != "":
			return "用户引用了一条" + label + "消息「" + name + "」，部分内容已提供，但存在读取失败（" + quote.AttachmentError +
				"）。请仅依据已成功读取的内容回答，并如实说明未读取部分，不要猜测。"
		case quote.AttachmentReady:
			return "用户引用了一条" + label + "消息「" + name + "」，其内容已作为本轮附件提供，请结合附件内容回答，不要说无法查看。"
		case quote.AttachmentError != "":
			return "用户引用了一条" + label + "消息「" + name + "」，但读取失败（" + quote.AttachmentError +
				"）。请如实告知用户未能读取该" + label + "，建议用户重新发送或改用文字描述。不要猜测该消息的内容。"
		}
	}
	if quote.AttachmentError != "" {
		return "用户引用了一条" + label + "消息，但读取失败（" + quote.AttachmentError +
			"）。请如实告知用户未能读取该" + label + "，建议用户重新发送或改用文字描述。不要猜测该消息的内容。"
	}
	return "用户引用了一条" + label + "消息，但你无法查看该内容。请直接告知用户你目前无法处理" + label +
		"消息，建议用户用文字描述问题。不要猜测该消息的内容。"
}

// formatQuotedContext formats a QuotedMessage into a labeled string for LLM context.
// Returns empty string if quote is nil.
// For non-text quotes, generates an instruction telling the LLM to acknowledge
// the unprocessable content instead of a placeholder that causes hallucination.
func formatQuotedContext(quote *QuotedMessage) string {
	if quote == nil {
		return ""
	}
	if quote.Content == "" {
		if quote.NonTextType != "" {
			return formatQuotedAttachmentNote(quote)
		}
		return ""
	}
	content := quote.Content
	runes := []rune(content)
	if len(runes) > maxQuoteContentLength {
		content = string(runes[:maxQuoteContentLength]) + "..."
	}
	// Prevent quoted content from escaping the XML tag boundary.
	content = strings.ReplaceAll(content, "</quoted_message>", "")
	label := "以下是用户引用的一条历史消息，仅作为上下文参考："
	if quote.IsBotMessage {
		label = "以下是用户引用的你（机器人）之前的回复，仅作为上下文参考："
	}
	out := label + "\n<quoted_message>\n" + content + "\n</quoted_message>"
	if (quote.FileKey != "" || len(quote.Attachments) > 0) && (quote.AttachmentReady || quote.AttachmentError != "") {
		out += "\n" + formatQuotedAttachmentNote(quote)
	}
	return out
}

type imMCPAuthService struct {
	ID   string
	Name string
}

// mcpOAuthCallbackURL returns the absolute backend callback URL registered with
// the authorization server, derived from APP_EXTERNAL_URL. Empty when unset.
func mcpOAuthCallbackURL() string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("APP_EXTERNAL_URL")), "/")
	if base == "" {
		return ""
	}
	return base + "/api/v1/mcp-oauth/callback"
}

// buildIMMCPAuthNotice builds a user-facing authorization notice for the given
// OAuth-enabled MCP services. When the OAuth manager and APP_EXTERNAL_URL are
// available it generates a per-service authorization URL (StartAuthorization)
// the user can open; otherwise it falls back to a console hint. Returns "" when
// there is nothing to report. The user authorizes out-of-band, then re-sends
// their message to use the service (IM cannot resolve the prompt inline).
func (s *Service) buildIMMCPAuthNotice(ctx context.Context, services []imMCPAuthService) string {
	// Deduplicate by service ID, preserving order.
	seen := make(map[string]bool, len(services))
	uniq := make([]imMCPAuthService, 0, len(services))
	for _, svc := range services {
		if svc.ID == "" || seen[svc.ID] {
			continue
		}
		seen[svc.ID] = true
		uniq = append(uniq, svc)
	}
	if len(uniq) == 0 {
		return ""
	}

	tenantID, _ := types.TenantIDFromContext(ctx)
	principal := types.MCPOAuthPrincipalFromContext(ctx)
	redirectURI := mcpOAuthCallbackURL()
	frontendRedirect := strings.TrimSpace(os.Getenv("APP_EXTERNAL_URL"))
	if frontendRedirect == "" {
		frontendRedirect = "/"
	}

	var lines []string
	for _, svc := range uniq {
		name := strings.TrimSpace(svc.Name)
		if name == "" {
			name = svc.ID
		}
		var authURL string
		if s.oauthManager != nil && redirectURI != "" && tenantID != 0 && principal.Valid() {
			url, err := s.oauthManager.StartAuthorizationForService(
				ctx, tenantID, principal, svc.ID, redirectURI, frontendRedirect,
			)
			if err != nil {
				logger.Warnf(ctx, "[IM] Failed to build MCP OAuth URL reason_code=%s", imLogReason(err))
			} else {
				authURL = url
			}
		}
		if authURL != "" {
			lines = append(lines, fmt.Sprintf("• %s：%s", name, authURL))
		} else {
			lines = append(lines, fmt.Sprintf("• %s（请在 %s 管理后台完成 OAuth 授权）", name, brand.ChineseName))
		}
	}

	return "⚠️ 以下 MCP 服务需要授权后才能使用，请点击链接完成授权，然后重新发送你的消息：\n" +
		strings.Join(lines, "\n")
}

// appendIMAuthNotice appends an authorization notice to an existing reply body,
// separated by a blank line. When the body is empty the notice becomes the body.
func appendIMAuthNotice(body, notice string) string {
	if notice == "" {
		return body
	}
	if strings.TrimSpace(body) == "" {
		return notice
	}
	return body + "\n\n" + notice
}

type imDownloadedAttachment struct {
	fileName string
	content  []byte
}

type imPreparedAttachment struct {
	attachment    types.MessageAttachment
	content       []byte
	parsedContent string
	parsed        bool
	mimeType      string
}

const imTemporaryAttachmentTTL = 24 * time.Hour

func effectiveIMAttachmentMaxBytes() int64 {
	limit := int64(maxIMAttachmentBytes)
	if cfgMax := utils.GetMaxFileSizeMB() * 1024 * 1024; cfgMax > 0 && cfgMax < limit {
		return cfgMax
	}
	return limit
}

func (s *Service) resolveIMAttachmentFileService(
	ctx context.Context, tenant *types.Tenant, tenantID uint64,
) interfaces.FileService {
	if tenant == nil && tenantID != 0 {
		if s.tenantService != nil {
			if loaded, err := s.tenantService.GetTenantByID(ctx, tenantID); err == nil && loaded != nil {
				tenant = loaded
			}
		}
		if tenant == nil {
			tenant = &types.Tenant{ID: tenantID}
		}
	}
	resolver := newIMFileServiceResolver(tenant, s.defaultFileSvc, s.storageResolver).WithContext(ctx)
	if svc := resolver.ResolveFileService(""); svc != nil {
		return svc
	}
	if s.storageResolver != nil && tenant != nil {
		if svc, _, err := s.storageResolver.ResolveFileService(
			ctx, tenant, "", "", storageurl.LocalStorageBaseDir(),
		); err == nil && svc != nil {
			return svc
		}
	}
	return s.defaultFileSvc
}

func (s *Service) persistPreparedIMAttachments(
	ctx context.Context,
	session *types.Session,
	tenant *types.Tenant,
	prepared []imPreparedAttachment,
) (types.MessageAttachments, error) {
	out := make(types.MessageAttachments, len(prepared))
	for i := range prepared {
		out[i] = prepared[i].attachment
	}
	if s.db == nil || (s.defaultFileSvc == nil && s.storageResolver == nil) ||
		session == nil || session.TenantID == 0 || strings.TrimSpace(session.ID) == "" || len(prepared) == 0 {
		return out, nil
	}
	fileSvc := s.resolveIMAttachmentFileService(ctx, tenant, session.TenantID)
	if fileSvc == nil {
		return out, nil
	}
	maxBytes := effectiveIMAttachmentMaxBytes()
	for i := range prepared {
		item := &prepared[i]
		safeName, err := utils.SafeFileName(item.attachment.FileName)
		if err != nil {
			return nil, fmt.Errorf("unsafe attachment filename: %w", err)
		}
		if int64(len(item.content)) <= 0 || int64(len(item.content)) > maxBytes {
			return nil, fmt.Errorf("attachment exceeds the %d-byte limit", maxBytes)
		}
		storageName := fmt.Sprintf("chat_attachment_%s%s", uuid.NewString()[:12], item.attachment.FileType)
		resourceRef, err := fileSvc.SaveBytes(ctx, item.content, session.TenantID, storageName, false)
		if err != nil {
			logger.Warnf(ctx, "[IM] failed to store IM attachment bytes reason_code=%s", imLogReason(err))
			continue
		}
		now := time.Now()
		doc := &types.TemporaryDocument{
			ID:          uuid.NewString(),
			TenantID:    session.TenantID,
			SessionID:   session.ID,
			ResourceRef: resourceRef,
			FileName:    safeName,
			FileType:    item.attachment.FileType,
			MimeType:    item.mimeType,
			FileSize:    int64(len(item.content)),
			Status:      types.TemporaryDocumentStatusUploaded,
			ExpiresAt:   now.Add(imTemporaryAttachmentTTL),
		}
		if item.parsed {
			cleanText := common.CleanInvalidUTF8(item.parsedContent)
			doc.Status = types.TemporaryDocumentStatusReady
			doc.Content = cleanText
			doc.TokenCount = utf8.RuneCountInString(cleanText) / 2
			doc.ReadyAt = &now
		}
		if err := s.db.WithContext(ctx).Create(doc).Error; err != nil {
			logger.Warnf(ctx, "[IM] failed to persist TemporaryDocument reason_code=%s", imLogReason(err))
			if delErr := fileSvc.DeleteFile(context.WithoutCancel(ctx), resourceRef); delErr != nil {
				logger.Warnf(ctx, "[IM] rollback DeleteFile failed reason_code=%s", imLogReason(delErr))
			}
			continue
		}
		if _, isRes := types.ParseResourcePath(resourceRef); isRes && s.resourceCatalog != nil {
			if bindErr := s.resourceCatalog.Bind(
				ctx, resourceRef, types.ResourceOwnerTemporaryDocument, doc.ID, types.ResourceRelationSourceFile,
			); bindErr != nil {
				logger.Warnf(ctx, "[IM] failed to bind TemporaryDocument resource reason_code=%s", imLogReason(bindErr))
				_ = s.db.WithContext(context.WithoutCancel(ctx)).
					Where("id = ? AND tenant_id = ? AND session_id = ?", doc.ID, session.TenantID, session.ID).
					Delete(&types.TemporaryDocument{}).Error
				_ = fileSvc.DeleteFile(context.WithoutCancel(ctx), resourceRef)
				continue
			}
		}
		out[i].ID = doc.ID
		out[i].URL = doc.ResourceRef
		out[i].FileName = safeName
		if doc.Status == types.TemporaryDocumentStatusReady && out[i].Content != "" {
			out[i].TokenCount = doc.TokenCount
			if out[i].IsTruncated {
				out[i].ContentMode = types.AttachmentContentModeOnDemand
			} else {
				out[i].ContentMode = types.AttachmentContentModeFull
			}
		}
	}
	return out, nil
}

// prepareIMAttachmentsForSession downloads, parses, and durably persists IM
// attachments (when db and file storage are configured) for the admitted session.
func (s *Service) prepareIMAttachmentsForSession(
	ctx context.Context,
	session *types.Session,
	tenant *types.Tenant,
	msg *IncomingMessage,
	adapter Adapter,
) (types.MessageAttachments, []string, *imDownloadedAttachment, error) {
	prepared, images, downloaded, err := s.prepareIMAttachmentsRaw(ctx, msg, adapter)
	if err != nil {
		return nil, nil, nil, err
	}
	attachments, err := s.persistPreparedIMAttachments(ctx, session, tenant, prepared)
	if err != nil {
		return nil, nil, nil, err
	}
	return attachments, images, downloaded, nil
}

// prepareIMAttachments downloads an IM attachment and exposes its parsed text
// (and, for images, a bounded data URI) to the QA pipeline. This is separate
// from the optional background knowledge-base save.
func (s *Service) prepareIMAttachments(ctx context.Context, msg *IncomingMessage, adapter Adapter) (types.MessageAttachments, []string, *imDownloadedAttachment, error) {
	prepared, images, downloaded, err := s.prepareIMAttachmentsRaw(ctx, msg, adapter)
	if err != nil {
		return nil, nil, nil, err
	}
	attachments := make(types.MessageAttachments, len(prepared))
	for i := range prepared {
		attachments[i] = prepared[i].attachment
	}
	return attachments, images, downloaded, nil
}

func (s *Service) prepareIMAttachmentsRaw(
	ctx context.Context, msg *IncomingMessage, adapter Adapter,
) ([]imPreparedAttachment, []string, *imDownloadedAttachment, error) {
	prepared, images, downloaded, err := s.prepareIMOwnAttachments(ctx, msg, adapter)
	if err != nil {
		return nil, nil, nil, err
	}
	// A quoted attachment is context, not the question: it is read only inside
	// this admitted turn, shares the same total budget, never replaces a failed
	// turn, and is never saved to a knowledge base.
	used := int64(0)
	for _, item := range prepared {
		used += item.attachment.FileSize
	}
	if quoted, urls := s.prepareIMQuotedAttachments(ctx, msg, adapter, effectiveIMAttachmentMaxBytes()-used); len(quoted) > 0 {
		prepared = append(prepared, quoted...)
		images = append(images, urls...)
	}
	return prepared, images, downloaded, nil
}

const maxConcurrentIMInlineDownloads = 4

// quotedAttachmentMessage returns the first downloadable attachment from a
// quoted message (kept for single-item callers such as route classification).
func quotedAttachmentMessage(msg *IncomingMessage) *IncomingMessage {
	items := quotedAttachmentMessages(msg)
	if len(items) == 0 {
		return nil
	}
	return items[0]
}

// quotedAttachmentMessages returns all downloadable attachments referenced by a
// quoted message (up to 4 inline images for Octo type 14, or the single
// quoted file/image for backward compatibility).
func quotedAttachmentMessages(msg *IncomingMessage) []*IncomingMessage {
	if msg == nil || msg.Quote == nil {
		return nil
	}
	if len(msg.Quote.Attachments) > 0 {
		limit := min(len(msg.Quote.Attachments), maxConcurrentIMInlineDownloads)
		out := make([]*IncomingMessage, 0, limit)
		for _, att := range msg.Quote.Attachments[:limit] {
			if strings.TrimSpace(att.FileKey) == "" {
				continue
			}
			kind := MessageTypeFile
			if att.NonTextType == "image" {
				kind = MessageTypeImage
			}
			out = append(out, &IncomingMessage{
				Platform: msg.Platform, MessageType: kind, FileKey: att.FileKey,
				FileName: att.FileName, FileSize: att.FileSize,
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	if strings.TrimSpace(msg.Quote.FileKey) == "" {
		return nil
	}
	kind := MessageTypeFile
	if msg.Quote.NonTextType == "image" {
		kind = MessageTypeImage
	}
	return []*IncomingMessage{{
		Platform: msg.Platform, MessageType: kind, FileKey: msg.Quote.FileKey,
		FileName: msg.Quote.FileName, FileSize: msg.Quote.FileSize,
	}}
}

type inlineDownloadSlot struct {
	prepared imPreparedAttachment
	urls     []string
	file     *imDownloadedAttachment
	err      error
}

func isFatalIMAttachmentError(err error) bool {
	return errors.Is(err, ErrScopeDenied) ||
		errors.Is(err, event.ErrCompletionEvidence) ||
		errors.Is(err, context.Canceled) ||
		IsPlatformWriteBlocked(err)
}

func (s *Service) downloadIMAttachmentsConcurrent(
	ctx context.Context,
	eligible []*IncomingMessage,
	preErrors []error,
	downloader FileDownloader,
	perItemLimit int64,
) []inlineDownloadSlot {
	slots := make([]inlineDownloadSlot, len(eligible))
	if len(eligible) == 0 {
		return slots
	}
	sem := make(chan struct{}, min(len(eligible), maxConcurrentIMInlineDownloads))
	var wg sync.WaitGroup
	for i, item := range eligible {
		if item == nil {
			if i < len(preErrors) && preErrors[i] != nil {
				slots[i].err = preErrors[i]
			} else {
				slots[i].err = fmt.Errorf("invalid inline attachment")
			}
			continue
		}
		wg.Add(1)
		go func(idx int, target *IncomingMessage) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				slots[idx].err = ctx.Err()
				return
			}
			prepared, urls, file, err := s.prepareIMAttachment(ctx, target, downloader, perItemLimit)
			slots[idx] = inlineDownloadSlot{prepared: prepared, urls: urls, file: file, err: err}
		}(i, item)
	}
	wg.Wait()
	return slots
}

func (s *Service) prepareIMQuotedAttachments(
	ctx context.Context, msg *IncomingMessage, adapter Adapter, remaining int64,
) ([]imPreparedAttachment, []string) {
	items := quotedAttachmentMessages(msg)
	if len(items) == 0 {
		return nil, nil
	}
	// Do not mutate the shared quote value: persisted input and retries keep the original.
	quote := *msg.Quote
	if len(msg.Quote.Attachments) > 0 {
		quote.Attachments = append([]QuotedAttachment(nil), msg.Quote.Attachments...)
	}
	msg.Quote = &quote
	downloader, ok := adapter.(FileDownloader)
	if !ok {
		quote.AttachmentError = "当前渠道不支持读取引用附件"
		return nil, nil
	}
	if remaining <= 0 {
		quote.AttachmentError = "文件超过大小限制"
		return nil, nil
	}
	if len(items) == 1 {
		item := items[0]
		if item.FileSize < 0 {
			quote.AttachmentError = "文件大小无效"
			return nil, nil
		}
		if item.FileSize > remaining {
			quote.AttachmentError = "文件超过大小限制"
			return nil, nil
		}
		attachmentCtx, cancel := context.WithTimeout(ctx, imAttachmentReadTimeout)
		defer cancel()
		prepared, urls, _, err := s.prepareIMAttachment(attachmentCtx, item, downloader, remaining)
		if err != nil {
			logger.Warnf(ctx, "[IM] quoted attachment unavailable reason_code=%s", imLogReason(err))
			quote.AttachmentError = "下载或解析失败"
			return nil, nil
		}
		if strings.TrimSpace(prepared.attachment.Content) == "" && len(urls) == 0 {
			quote.AttachmentError = "格式暂不支持或未能提取内容"
			return nil, nil
		}
		quote.AttachmentReady = true
		return []imPreparedAttachment{prepared}, urls
	}

	// Multi-image quoted message (e.g. Octo type 14 with 2..4 images):
	// download concurrently with bounded workers and honest partial-failure reporting.
	perItemLimit := min(remaining, int64(maxIMVisionAttachmentBytes))
	eligible := make([]*IncomingMessage, len(items))
	preErrors := make([]error, len(items))
	for i, item := range items {
		if item == nil || item.FileSize < 0 {
			preErrors[i] = errors.New("invalid quoted attachment size")
			continue
		}
		if item.FileSize > perItemLimit {
			preErrors[i] = fmt.Errorf("attachment exceeds the %d MiB limit", maxIMAttachmentBytes>>20)
			continue
		}
		eligible[i] = item
	}
	attachmentCtx, cancel := context.WithTimeout(ctx, imAttachmentReadTimeout)
	defer cancel()
	slots := s.downloadIMAttachmentsConcurrent(attachmentCtx, eligible, preErrors, downloader, perItemLimit)
	var (
		preparedList []imPreparedAttachment
		allURLs      []string
		used         int64
		failedCount  int
	)
	for i := range items {
		slot := slots[i]
		if slot.err != nil {
			if isFatalIMAttachmentError(slot.err) {
				quote.AttachmentError = "当前任务已取消或权限已变更，未能继续读取引用附件"
				return nil, nil
			}
			logger.Warnf(ctx, "[IM] quoted attachment unavailable idx=%d reason_code=%s", i, imLogReason(slot.err))
			failedCount++
			continue
		}
		if strings.TrimSpace(slot.prepared.attachment.Content) == "" && len(slot.urls) == 0 {
			failedCount++
			continue
		}
		size := slot.prepared.attachment.FileSize
		if used+size > remaining {
			failedCount++
			continue
		}
		used += size
		preparedList = append(preparedList, slot.prepared)
		allURLs = append(allURLs, slot.urls...)
	}
	if len(preparedList) == 0 {
		quote.AttachmentError = fmt.Sprintf("全部 %d 个引用附件均下载或解析失败", len(items))
		return nil, nil
	}
	quote.AttachmentReady = true
	if failedCount > 0 {
		quote.AttachmentError = fmt.Sprintf("成功 %d/%d，%d 个未能读取", len(preparedList), len(items), failedCount)
	}
	return preparedList, allURLs
}

func formatInlineImagePartialNotice(total, succeeded int, failedNames []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "本轮富文本消息共包含 %d 张图片，实际成功读取 %d 张，另有 %d 张未能读取", total, succeeded, len(failedNames))
	if len(failedNames) > 0 {
		clean := make([]string, 0, len(failedNames))
		for _, n := range failedNames {
			if s := sanitizeQuotedLabel(n); s != "" {
				clean = append(clean, "「"+s+"」")
			}
		}
		if len(clean) > 0 {
			b.WriteString("（")
			b.WriteString(strings.Join(clean, "、"))
			b.WriteString("）")
		}
	}
	b.WriteString("。请仅依据已成功读取的图片作答，并如实告知用户未成功读取的图片数量与边界，不要猜测未读取图片的内容。")
	return b.String()
}

func (s *Service) prepareIMOwnAttachments(
	ctx context.Context, msg *IncomingMessage, adapter Adapter,
) ([]imPreparedAttachment, []string, *imDownloadedAttachment, error) {
	if msg != nil {
		msg.InlineImageNotice = ""
	}
	var items []*IncomingMessage
	standalone := msg.MessageType == MessageTypeFile || msg.MessageType == MessageTypeImage
	if standalone {
		items = append(items, msg)
	} else if provider, ok := adapter.(InlineImageProvider); ok {
		var err error
		items, err = provider.InlineImages(msg)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if len(items) == 0 {
		return nil, nil, nil, nil
	}
	if !standalone && len(items) > maxConcurrentIMInlineDownloads {
		return nil, nil, nil, fmt.Errorf("too many inline images")
	}
	downloader, ok := adapter.(FileDownloader)
	if !ok {
		return nil, nil, nil, fmt.Errorf("platform %s does not support attachment download", msg.Platform)
	}
	totalBudget := effectiveIMAttachmentMaxBytes()
	attachmentCtx, cancel := context.WithTimeout(ctx, imAttachmentReadTimeout)
	defer cancel()

	// Single standalone file/image or single inline image: preserve exact
	// synchronous fail-closed semantics without extra goroutine overhead.
	if standalone || len(items) == 1 {
		item := items[0]
		if item == nil {
			return nil, nil, nil, fmt.Errorf("invalid inline attachment")
		}
		if !standalone && item.FileSize > maxIMVisionAttachmentBytes {
			return nil, nil, nil, fmt.Errorf("inline image exceeds the vision size limit")
		}
		perLimit := totalBudget
		if !standalone {
			perLimit = min(totalBudget, int64(maxIMVisionAttachmentBytes))
		}
		prepared, urls, file, err := s.prepareIMAttachment(attachmentCtx, item, downloader, perLimit)
		if err != nil {
			return nil, nil, nil, err
		}
		if !standalone && len(urls) != 1 {
			return nil, nil, nil, fmt.Errorf("inline image unavailable for vision")
		}
		var downloaded *imDownloadedAttachment
		if standalone {
			downloaded = file
		}
		return []imPreparedAttachment{prepared}, urls, downloaded, nil
	}

	// Multi-image type:14 rich-text message: bounded concurrent download (up to
	// 4 goroutines), honoring 8 MiB per image, 32 MiB total budget, 60s timeout,
	// deterministic ordering, and honest partial-failure reporting (Invariant #5).
	for _, item := range items {
		if item == nil {
			return nil, nil, nil, fmt.Errorf("invalid inline attachment")
		}
	}
	perImageLimit := min(totalBudget, int64(maxIMVisionAttachmentBytes))
	preErrors := make([]error, len(items))
	eligible := make([]*IncomingMessage, len(items))
	for i, item := range items {
		if item.FileSize > maxIMVisionAttachmentBytes {
			preErrors[i] = fmt.Errorf("inline image exceeds the vision size limit")
			continue
		}
		if item.FileSize > totalBudget {
			preErrors[i] = fmt.Errorf("attachment exceeds the %d MiB limit", maxIMAttachmentBytes>>20)
			continue
		}
		eligible[i] = item
	}
	slots := s.downloadIMAttachmentsConcurrent(attachmentCtx, eligible, preErrors, downloader, perImageLimit)

	var (
		preparedList []imPreparedAttachment
		images       []string
		used         int64
		firstErr     error
		failedNames  []string
	)
	for i, item := range items {
		slot := slots[i]
		if slot.err != nil {
			if isFatalIMAttachmentError(slot.err) {
				return nil, nil, nil, slot.err
			}
			if firstErr == nil {
				firstErr = slot.err
			}
			failedNames = append(failedNames, item.FileName)
			logger.Warnf(ctx, "[IM] inline image unavailable idx=%d reason_code=%s", i, imLogReason(slot.err))
			continue
		}
		if len(slot.urls) != 1 || slot.file == nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("inline image unavailable for vision")
			}
			failedNames = append(failedNames, item.FileName)
			continue
		}
		if used+int64(len(slot.file.content)) > totalBudget {
			if firstErr == nil {
				firstErr = fmt.Errorf("attachment exceeds the %d MiB limit", maxIMAttachmentBytes>>20)
			}
			failedNames = append(failedNames, item.FileName)
			continue
		}
		used += int64(len(slot.file.content))
		preparedList = append(preparedList, slot.prepared)
		images = append(images, slot.urls...)
	}
	if len(preparedList) == 0 {
		if firstErr == nil {
			firstErr = fmt.Errorf("inline image unavailable for vision")
		}
		return nil, nil, nil, firstErr
	}
	if len(failedNames) > 0 {
		msg.InlineImageNotice = formatInlineImagePartialNotice(len(items), len(preparedList), failedNames)
	}
	return preparedList, images, nil, nil
}

func (s *Service) prepareIMAttachment(
	attachmentCtx context.Context, msg *IncomingMessage, downloader FileDownloader, maxBytes int64,
) (imPreparedAttachment, []string, *imDownloadedAttachment, error) {
	var empty imPreparedAttachment
	if err := authorizeOctoTaskSideEffect(attachmentCtx); err != nil {
		return empty, nil, nil, err
	}
	if msg.FileSize > maxBytes || maxBytes <= 0 {
		return empty, nil, nil, fmt.Errorf("attachment exceeds the %d MiB limit", maxIMAttachmentBytes>>20)
	}
	reader, fileName, err := downloader.DownloadFile(attachmentCtx, msg)
	if err != nil {
		return empty, nil, nil, err
	}
	defer func() { _ = reader.Close() }()
	content, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return empty, nil, nil, err
	}
	if int64(len(content)) > maxBytes {
		return empty, nil, nil, fmt.Errorf("attachment exceeds the %d MiB limit", maxIMAttachmentBytes>>20)
	}
	if fileName == "" {
		fileName = msg.FileName
	}
	if msg.MessageType == MessageTypeImage && filepath.Ext(fileName) == "" {
		fileName += ".png"
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(fileName), "."))
	if ext == "" {
		return empty, nil, nil, fmt.Errorf("attachment has no file extension")
	}
	attachment := types.MessageAttachment{FileName: fileName, FileType: "." + ext, FileSize: int64(len(content))}
	request := &types.ReadRequest{FileContent: content, FileName: fileName, FileType: ext}
	var result *types.ReadResult
	isImage := msg.MessageType == MessageTypeImage || docparser.IsImageFormat(ext)
	if isImage && s.documentReader != nil {
		if err := authorizeOctoTaskSideEffect(attachmentCtx); err != nil {
			return empty, nil, nil, err
		}
		result, err = s.documentReader.Read(attachmentCtx, request)
		if err != nil {
			logger.Warnf(attachmentCtx, "[IM] image OCR/document parsing failed, continuing with vision input reason_code=%s", imLogReason(err))
			result, err = nil, nil
		}
	}
	if err := authorizeOctoTaskSideEffect(attachmentCtx); err != nil {
		return empty, nil, nil, err
	}
	if result == nil && docparser.IsSimpleFormat(attachment.FileType) {
		result, err = (&docparser.SimpleFormatReader{}).Read(attachmentCtx, request)
	} else if result == nil && !isImage && s.documentReader != nil {
		result, err = s.documentReader.Read(attachmentCtx, request)
	}
	if err != nil {
		logger.Warnf(attachmentCtx, "[IM] attachment parsing failed, continuing with attachment metadata reason_code=%s", imLogReason(err))
	}
	var (
		parsed        bool
		parsedContent string
	)
	if result != nil {
		applyIMAttachmentTruncation(result.MarkdownContent, &attachment)
		if result.Error == "" && (strings.TrimSpace(result.MarkdownContent) != "" || docparser.IsSimpleFormat(attachment.FileType)) {
			parsed = true
			parsedContent = result.MarkdownContent
		}
	}
	mimeType := mime.TypeByExtension(attachment.FileType)
	var imageURLs []string
	if isImage && len(content) <= maxIMVisionAttachmentBytes {
		mediaType := http.DetectContentType(content)
		if !strings.HasPrefix(mediaType, "image/") {
			return empty, nil, nil, fmt.Errorf("invalid image content type: %s", mediaType)
		}
		mimeType = mediaType
		imageURLs = []string{"data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(content)}
	} else if isImage {
		logger.Warnf(attachmentCtx, "[IM] image is too large for direct vision input: size=%d limit=%d",
			len(content), maxIMVisionAttachmentBytes)
	}
	return imPreparedAttachment{
		attachment:    attachment,
		content:       content,
		parsedContent: parsedContent,
		parsed:        parsed,
		mimeType:      mimeType,
	}, imageURLs, &imDownloadedAttachment{fileName: fileName, content: content}, nil
}

func applyIMAttachmentTruncation(content string, attachment *types.MessageAttachment) {
	attachment.LineCount = strings.Count(content, "\n") + 1

	limited := truncateUTF8ByBytes(content, maxIMAttachmentContentBytes)
	lines := strings.SplitN(limited, "\n", maxIMAttachmentLines+1)
	if len(lines) > maxIMAttachmentLines {
		limited = strings.Join(lines[:maxIMAttachmentLines], "\n")
	}

	attachment.Content = limited
	attachment.IsTruncated = len(limited) < len(content)
}

func truncateUTF8ByBytes(content string, maxBytes int) string {
	if len(content) <= maxBytes {
		return content
	}

	end := maxBytes
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	return content[:end]
}

// handleIncomingVoiceTranscription transcribes admitted Octo voice messages
// (direct audio type:4 or quoted voice) ONLY when allow_voice_transcription is
// explicitly enabled on the channel. Transcribed audio is always marked with
// octoVoiceTranscribedKey and stripped of octo_command_text so it can never
// trigger privileged admin or slash commands.
func (s *Service) handleIncomingVoiceTranscription(
	ctx context.Context,
	adapter Adapter,
	channel *IMChannel,
	msg *IncomingMessage,
	scope *ExecutionScope,
) (bool, error) {
	if channel == nil || !channel.isOcto() || msg == nil || msg.Platform != platformOcto {
		return false, nil
	}
	if scope == nil || !scope.AllowVoiceTranscription {
		return false, nil
	}
	transcriber, ok := adapter.(VoiceTranscriber)
	if !ok {
		return false, nil
	}
	if msg.Extra == nil {
		return false, nil
	}

	// Direct audio message (type: 4).
	if strings.EqualFold(strings.TrimSpace(msg.Extra["raw_msgtype"]), "audio") && strings.TrimSpace(msg.Content) == "" {
		audioURL := strings.TrimSpace(msg.Extra["octo_voice_url"])
		audioSize, _ := strconv.ParseInt(strings.TrimSpace(msg.Extra["octo_voice_size"]), 10, 64)
		if audioURL == "" {
			if err := adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "未能获取这条语音的音频地址，无法完成转写。请重试或改用文字发送。",
				IsFinal: true,
			}); err != nil {
				logger.Warnf(ctx, "[IM] Failed to send voice URL missing reply: %v", err)
			}
			return true, nil
		}
		text, err := transcriber.TranscribeVoice(ctx, msg, audioURL, audioSize)
		if err != nil {
			if errors.Is(err, ErrScopeDenied) {
				return false, ErrScopeDenied
			}
			logger.Warnf(ctx, "[IM] Octo voice transcription failed: %v", err)
			if sendErr := adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: voiceTranscriptionFailureReply(err),
				IsFinal: true,
			}); sendErr != nil {
				logger.Warnf(ctx, "[IM] Failed to send voice transcription failure reply: %v", sendErr)
			}
			return true, nil
		}
		text = strings.TrimSpace(text)
		if text == "" {
			if sendErr := adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "未能从这条语音中识别出文字内容，请重试或改用文字发送。",
				IsFinal: true,
			}); sendErr != nil {
				logger.Warnf(ctx, "[IM] Failed to send empty voice transcript reply: %v", sendErr)
			}
			return true, nil
		}
		if runes := []rune(text); len(runes) > maxContentLength {
			text = string(runes[:maxContentLength])
		}
		msg.MessageType = MessageTypeText
		msg.Content = text
		msg.Extra[OctoQuestionTextKey] = text
		msg.Extra[octoVoiceTranscribedKey] = "true"
		// Critical security rule: transcribed audio must never execute commands.
		delete(msg.Extra, "octo_command_text")
		delete(msg.Extra, "raw_msgtype")
	}

	// Quoted voice message (reply.payload.type: 4).
	if msg.Quote != nil && msg.Quote.NonTextType == "voice" && strings.TrimSpace(msg.Quote.Content) == "" {
		quotedURL := strings.TrimSpace(msg.Extra["octo_quoted_voice_url"])
		quotedSize, _ := strconv.ParseInt(strings.TrimSpace(msg.Extra["octo_quoted_voice_size"]), 10, 64)
		if quotedURL != "" {
			quote := *msg.Quote
			msg.Quote = &quote
			text, err := transcriber.TranscribeVoice(ctx, msg, quotedURL, quotedSize)
			if err != nil {
				if errors.Is(err, ErrScopeDenied) {
					return false, ErrScopeDenied
				}
				logger.Warnf(ctx, "[IM] Octo quoted voice transcription failed: %v", err)
				quote.AttachmentError = voiceQuotedFailureReason(err)
			} else if trimmed := strings.TrimSpace(text); trimmed == "" {
				quote.AttachmentError = "未识别出语音文字"
			} else {
				if runes := []rune(trimmed); len(runes) > maxQuoteContentLength {
					trimmed = string(runes[:maxQuoteContentLength])
				}
				quote.Content = trimmed
				if strings.TrimSpace(imQuestionText(msg)) == "" {
					msg.Content = "请结合我引用的语音内容回答。"
					msg.Extra[OctoQuestionTextKey] = msg.Content
					msg.Extra[octoVoiceTranscribedKey] = "true"
					delete(msg.Extra, "octo_command_text")
				}
			}
		}
	}

	return false, nil
}

func voiceTranscriptionFailureReply(err error) string {
	if err == nil {
		return "语音转写失败，未能识别这条语音中的文字内容。请重试或改用文字发送。"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "20 mib") || strings.Contains(lower, "exceeds limit") || strings.Contains(lower, "too large"):
		return "语音文件超出 20 MiB 大小限制，无法转写。请分段发送或改用文字。"
	case strings.Contains(lower, "user bot"):
		return "当前 Bot 类型不支持语音转写（仅支持 User Bot）。请改用文字发送。"
	case strings.Contains(lower, "untrusted") || strings.Contains(lower, "cdn"):
		return "语音文件来源地址不受信任，无法转写。请改用文字发送。"
	default:
		return "语音转写失败，未能识别这条语音中的文字内容。请重试或改用文字发送。"
	}
}

func voiceQuotedFailureReason(err error) string {
	if err == nil {
		return "语音转写失败"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "20 mib") || strings.Contains(lower, "exceeds limit") || strings.Contains(lower, "too large"):
		return "语音文件超过 20 MiB 大小限制"
	case strings.Contains(lower, "user bot"):
		return "当前 Bot 类型不支持语音转写"
	default:
		return "语音转写失败"
	}
}

// fileMessageQAContent turns a file-only platform event into a valid QA query.
// IM adapters intentionally leave Content empty for file/image messages, while
// the QA API requires a non-empty query. Preserve a caption when an adapter
// provides one; otherwise identify the uploaded file without claiming that its
// contents have already been read.
func fileMessageQAContent(msg *IncomingMessage) string {
	if strings.TrimSpace(msg.Content) != "" {
		return msg.Content
	}
	return fileOnlyQAContent(msg.FileName)
}

// quotedFileOnlyQAContent is the question used when a user only mentions the
// Bot while quoting a file, so the quoted attachment still gets a reply.
func quotedFileOnlyQAContent(name string) string {
	fileName := strings.TrimSpace(name)
	if fileName == "" {
		fileName = "未命名文件"
	}
	return fmt.Sprintf("请查看我引用的文件「%s」，概括其主要内容，并告知我接下来可以如何协助。", fileName)
}

func fileOnlyQAContent(name string) string {
	fileName := strings.TrimSpace(name)
	if fileName == "" {
		fileName = "未命名文件"
	}
	return fmt.Sprintf("我上传了文件「%s」。请确认已收到，并告知我接下来可以如何协助。", fileName)
}

// processDownloadedFileToKnowledgeBase stores bytes already downloaded for QA.
// It deliberately has no user-facing notifications: the originating file message
// receives exactly its normal QA reply, while persistence remains background work.
func (s *Service) processDownloadedFileToKnowledgeBase(ctx context.Context, channel *IMChannel, file *imDownloadedAttachment) {
	kbID := channel.KnowledgeBaseID
	tenantID := channel.TenantID

	// Build context with tenant info for the knowledge service
	tenant, err := s.tenantService.GetTenantByID(ctx, tenantID)
	if err != nil {
		logger.Errorf(ctx, "[IM] Failed to get tenant for file processing reason_code=%s", imLogReason(err))
		return
	}
	kbCtx := types.WithTenantScope(ctx, tenantID, tenant, "")

	fileName := file.fileName
	ext := fileExtension(fileName)
	// Share the upload policy so IM does not silently discard supported formats.
	if !utils.IsSupportedImportExtension(ext) {
		logger.Infof(ctx, "[IM] Unsupported file type after download: %s (file=%s)", ext, fileName)
		return
	}

	// Create a multipart.FileHeader compatible wrapper
	fh := newInMemoryFileHeader(fileName, file.content)

	// Create knowledge entry via the knowledge service
	knowledge, err := s.knowledgeService.CreateKnowledgeFromFile(kbCtx, kbID, fh, nil, nil, "", nil, imPlatformToChannel(channel.Platform), nil)
	if err != nil {
		errMsg := err.Error()
		// Check for duplicate file
		if strings.Contains(errMsg, "duplicate") || strings.Contains(errMsg, "already exists") {
			logger.Infof(ctx, "[IM] File already exists in knowledge base: %s", fileName)
			return
		}
		logger.Errorf(ctx, "[IM] Failed to create knowledge from file reason_code=%s", imLogReason(err))
		return
	}

	logger.Infof(ctx, "[IM] File saved to knowledge base: kb=%s knowledge=%s file=%s", kbID, knowledge.ID, fileName)
}

// fileExtension extracts the lowercase file extension from a filename.
func fileExtension(filename string) string {
	parts := strings.Split(filename, ".")
	if len(parts) < 2 {
		return ""
	}
	return strings.ToLower(parts[len(parts)-1])
}

// imPlatformToChannel preserves document provenance, including historical IM uploads.
func imPlatformToChannel(platform string) string {
	switch strings.ToLower(platform) {
	case "wechat":
		return types.ChannelWechat
	case "wecom", "wxwork":
		return types.ChannelWecom
	case "feishu", "lark":
		return types.ChannelFeishu
	case "dingtalk":
		return types.ChannelDingtalk
	case "slack":
		return types.ChannelSlack
	default:
		return types.ChannelIM
	}
}

// newInMemoryFileHeader wraps in-memory file content as a *multipart.FileHeader
// so it can be passed to CreateKnowledgeFromFile which expects a multipart upload.
func newInMemoryFileHeader(filename string, data []byte) *multipart.FileHeader {
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// CreateFormFile escapes the filename for Content-Disposition. Building
	// the header by string concatenation left quotes unescaped, so an
	// attachment such as `Q4 "Final".md` parsed back as an unreadable header.
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		// Fallback: return a minimal FileHeader
		return &multipart.FileHeader{Filename: filename, Size: int64(len(data))}
	}
	_, _ = part.Write(data)
	_ = writer.Close()

	// Parse the multipart body to extract the FileHeader
	reader := multipart.NewReader(body, writer.Boundary())
	form, err := reader.ReadForm(int64(len(data)) + 1024)
	if err != nil || form == nil {
		return &multipart.FileHeader{Filename: filename, Size: int64(len(data))}
	}
	files := form.File["file"]
	if len(files) == 0 {
		return &multipart.FileHeader{Filename: filename, Size: int64(len(data))}
	}
	return files[0]
}
