package im

import (
	"context"
	"io"
	"time"

	"github.com/gin-gonic/gin"
)

// Platform identifies an IM platform.
type Platform string

const (
	PlatformWeCom  Platform = "wecom"
	PlatformFeishu Platform = "feishu"
	// PlatformLark is Feishu's international edition (open.larksuite.com).
	// It shares the Feishu adapter; only the API host and tenant differ.
	PlatformLark Platform = "lark"

	// PlatformSlack and the following legacy IDs identify stored messages and channel records only.
	PlatformSlack      Platform = "slack"
	PlatformTelegram   Platform = "telegram"
	PlatformDingtalk   Platform = "dingtalk"
	PlatformMattermost Platform = "mattermost"
	PlatformWeChat     Platform = "wechat"
	PlatformQQBot      Platform = "qqbot"
	PlatformYunzhijia  Platform = "yunzhijia"
)

// SessionMode determines how IM sessions are resolved.
type SessionMode string

const (
	// SessionModeUser resolves sessions by (platform, user_id, chat_id, tenant_id).
	SessionModeUser SessionMode = "user"
	// SessionModeThread resolves sessions by (platform, thread_id, chat_id, tenant_id).
	SessionModeThread SessionMode = "thread"
)

// MessageType identifies the kind of IM message.
type MessageType string

const (
	MessageTypeText  MessageType = "text"
	MessageTypeFile  MessageType = "file"
	MessageTypeImage MessageType = "image"
)

// IncomingMessage is the unified message parsed from an IM callback.
type IncomingMessage struct {
	// Set only by the native service after ExecutionAuthorizer succeeds.
	executionScope *ExecutionScope
	// Identity of the adapter that accepted this Octo message.
	octoIdentity           []byte
	octoIdentityGeneration string
	// Set on the private intake copy after native slash-command validation.
	octoOutputCommand string
	// Set on the private intake copy when resolveOctoIdentitySession lazily
	// rotated an idle-expired Octo session mapping.
	octoSessionIdleRotatedTTL time.Duration
	// Platform identifies which IM platform the message comes from.
	Platform Platform
	// MessageType is "text" (default) or "file".
	MessageType MessageType
	// UserID is the IM-platform user identifier.
	UserID string
	// UserName is the display name of the user (optional).
	UserName string
	// ChatID is the group/channel ID (empty for direct messages).
	ChatID string
	// ChatType distinguishes direct message from group chat.
	ChatType ChatType
	// Content is the text content of the message (empty for file messages).
	Content string
	// MessageID is the IM-platform message identifier (for dedup).
	MessageID string
	// FileKey is the platform file identifier (for file messages).
	FileKey string
	// FileName is the original file name (for file messages).
	FileName string
	// FileSize is the file size in bytes (for file messages, optional).
	FileSize int64
	// ThreadID is the platform-specific thread identifier.
	// - Feishu/Lark: root_id, or message_id if top-level
	// Empty for platforms without thread support (WeCom).
	// In thread mode, top-level messages use their own ID as ThreadID,
	// effectively creating a new session per top-level message.
	ThreadID string
	// Quote is the quoted/replied message, if any.
	// Populated by adapters on platforms that support quote-reply.
	Quote *QuotedMessage
	// Extra holds platform-specific fields (e.g., WeCom stream ID).
	Extra map[string]string
	// InlineImageNotice is a runtime-only, non-persisted notice emitted when a
	// multi-image rich-text message partially fails download so the LLM reports
	// the missing images honestly (Invariant #5).
	InlineImageNotice string `json:"-"`
}

// QuotedAttachment identifies one downloadable attachment inside a quoted
// message (for example, up to 4 inline images in an Octo type 14 rich-text
// message).
type QuotedAttachment struct {
	NonTextType string
	FileKey     string
	FileName    string
	FileSize    int64
}

// QuotedMessage holds the content and metadata of a quoted/replied message.
// Populated by platform adapters that support quote-reply (e.g. WeCom long-connection).
type QuotedMessage struct {
	// MessageID is the platform message ID of the quoted message.
	MessageID string
	// Content is the text content. Empty for non-text message types.
	Content string
	// SenderID is the platform user ID of the quoted message's author.
	SenderID string
	// IsBotMessage indicates whether the quoted message was from the bot.
	IsBotMessage bool
	// NonTextType records the original message type when the quoted message
	// has no extractable text (e.g. "image", "file", "video").
	// Empty when Content is populated. Used to generate LLM instructions
	// instead of content placeholders that cause hallucination.
	NonTextType string
	// FileKey, FileName and FileSize identify a quoted file or image so the
	// service can fetch it through the adapter's FileDownloader for the
	// current, already-admitted turn. They are empty when the platform does
	// not expose the quoted attachment.
	FileKey  string
	FileName string
	FileSize int64
	// Attachments holds all attachments on a multi-attachment quoted message
	// (e.g. up to 4 inline images in an Octo type 14 message). FileKey,
	// FileName and FileSize remain populated with the first item for
	// single-attachment compatibility.
	Attachments []QuotedAttachment
	// AttachmentReady and AttachmentError are runtime results of fetching the
	// quoted attachment. They are set by the service and never by adapters.
	AttachmentReady bool
	AttachmentError string
}

// ChatType represents the IM chat type.
type ChatType string

const (
	ChatTypeDirect ChatType = "direct"
	ChatTypeGroup  ChatType = "group"
)

// ReplyMessage is what WeKnora sends back to the IM platform.
type ReplyMessage struct {
	// Content is the text content (Markdown).
	Content string
	// IsStreaming indicates whether this is a streaming chunk.
	IsStreaming bool
	// IsFinal marks the last chunk of a streaming reply.
	IsFinal bool
	// Extra holds platform-specific fields.
	Extra map[string]string
}

// Adapter is the interface every IM platform must implement.
type Adapter interface {
	// Platform returns the platform identifier.
	Platform() Platform

	// VerifyCallback verifies the signature/token of an incoming callback request.
	// Returns nil if verification passes.
	VerifyCallback(c *gin.Context) error

	// ParseCallback parses the raw IM callback request into a unified IncomingMessage.
	// Returns nil message for non-message events (e.g., URL verification).
	ParseCallback(c *gin.Context) (*IncomingMessage, error)

	// SendReply sends a reply back to the IM platform.
	SendReply(ctx context.Context, incoming *IncomingMessage, reply *ReplyMessage) error

	// HandleURLVerification handles the initial URL verification challenge from the IM platform.
	// Returns true if this request is a verification request and has been handled.
	HandleURLVerification(c *gin.Context) bool
}

// StreamSender is an optional interface that adapters can implement to support streaming replies.
// In stream output mode the IM service pushes answer chunks in real time. In
// full output mode it may use the same replaceable message only as a progress
// placeholder, then replace it once with the completed answer.
type StreamSender interface {
	// StartStream initializes a streaming reply session (e.g., creates a streaming card).
	// Returns a platform-specific stream ID for subsequent chunk/end calls.
	StartStream(ctx context.Context, incoming *IncomingMessage) (string, error)

	// UpdateStreamContent replaces the user-visible stream text with fullContent so far.
	// Platforms with replace semantics (WeCom) show this as the entire message.
	UpdateStreamContent(ctx context.Context, incoming *IncomingMessage, streamID string, fullContent string) error

	// FinalizeStream performs the final replace with answer-only content (thinking/tools stripped).
	FinalizeStream(ctx context.Context, incoming *IncomingMessage, streamID string, finalContent string) error

	// EndStream finalizes a streaming reply.
	EndStream(ctx context.Context, incoming *IncomingMessage, streamID string) error
}

// StreamAborter is an optional interface that StreamSender implementations can
// implement to drop local in-memory stream buffers when a denied/aborted turn
// must not emit any terminal platform frame via EndStream.
type StreamAborter interface {
	AbortStream(streamID string)
}

// FullOutputProgressSender is an optional capability for adapters whose stream
// starts with a visible placeholder that can safely be replaced once with the
// completed answer. Full output never calls UpdateStreamContent.
type FullOutputProgressSender interface {
	StreamSender
	SupportsFullOutputProgress() bool
}

// ProcessingNotifier is an optional, non-message progress hint for platforms
// that can show a native typing state. StartProcessing is called only after a
// queued request begins authorized QA work. Its returned stop function must be
// safe to call when the request finishes or is cancelled. A notification error
// must never change the answer or cause a retry of the user's message.
type ProcessingNotifier interface {
	StartProcessing(ctx context.Context, incoming *IncomingMessage) (stop func())
}

// ProcessingProgress is an optional, non-authoritative status display.
// Stages are fixed labels; model output, parameters and retrieved data must not
// be passed to it. Final answers still use the adapter's normal delivery path.
type ProcessingProgress interface {
	Report(stage string)
	Finish(result ProcessingResult)
}

// ProcessingResult records the user-visible outcome of an auxiliary progress card.
type ProcessingResult string

// Processing outcomes do not determine the delivery state of the final answer.
const (
	ProcessingCompleted ProcessingResult = "completed"
	ProcessingStopped   ProcessingResult = "stopped"
	ProcessingFailed    ProcessingResult = "error"
)

// ProcessingProgressNotifier optionally creates a separate status display.
type ProcessingProgressNotifier interface {
	StartProcessingProgress(ctx context.Context, incoming *IncomingMessage) ProcessingProgress
}

// SessionQueueProgress is an optional extension on ProcessingProgress that
// exposes only a bounded count of follow-up turns waiting in the same
// session's FIFO lane. Queued message text must never be passed here.
type SessionQueueProgress interface {
	ReportSessionPending(count int)
}

// ProgressDetailObserver is an optional read-only telemetry extension on
// ProcessingProgress. Implementations receive only fixed tool names, durations,
// statuses, and rune counts — never raw thought text, tool arguments, tool
// outputs, retrieved snippets, or answer text.
type ProgressDetailObserver interface {
	ReportStep(step int)
	ReportThoughtStats(chars int, duration time.Duration)
	ReportToolStart(callID, toolName string)
	ReportToolFinish(callID, toolName string, success bool, duration time.Duration)
	ReportOutputStats(chars int, ttft time.Duration)
	ReportOutputRetract()
}

// isSafeProgressToolName restricts progress-card tool telemetry to known
// built-in tool identifiers so untrusted or dynamic names never leak.
func isSafeProgressToolName(name string) bool {
	if safeProgressToolStage(name) != "" {
		return true
	}
	switch name {
	case "grep_chunks", "get_document_info", "get_document_content",
		"list_knowledge_chunks", "get_related_documents",
		"wiki_read_source_doc", "query_knowledge_graph",
		"web_search", "web_fetch", "image_analysis", "query_understand",
		"data_analysis", "data_schema", "database_query", "todo_write",
		"read_skill", "execute_skill_script",
		"list_sandbox_files", "read_sandbox_file",
		"list_session_artifacts", "octo_message_search":
		return true
	default:
		return false
	}
}

// safeProgressToolStage maps only known tool identities to public, fixed
// descriptions. Tool arguments, model thoughts and outputs never enter cards.
func safeProgressToolStage(name string) string {
	switch name {
	case "search_knowledge", "knowledge_search":
		return "knowledge"
	case "list_documents", "read_document", "octo_knowledge_documents":
		return "documents"
	case "source_browse", "github_release_lookup", "wiki_search", "wiki_read_page":
		return "source"
	case "octo_configuration":
		return "configuration"
	case "octo_knowledge_preview":
		return "preview"
	case "octo_knowledge_confirm":
		return "confirmation"
	case "octo_contacts":
		return "contacts"
	case "octo_issues":
		return "issues"
	case "shell_exec":
		return "shell"
	case "shell_exec_async":
		return "shell_async"
	case "write_sandbox_file", "edit_sandbox_file":
		return "workspace_edit"
	case "deliver_artifact", "deliver_text_file", "octo_send_markdown":
		return "save"
	case "octo_report":
		return "report"
	default:
		return ""
	}
}

// FileDownloader is an optional interface that adapters can implement to support
// downloading file attachments from the IM platform. It allows file/image
// messages to be supplied to QA as attachments; when a knowledge_base_id is
// configured, the same capability also enables asynchronous knowledge-base save.
type FileDownloader interface {
	// DownloadFile downloads a file resource from the IM platform.
	// Returns the file content reader, the resolved file name, and any error.
	DownloadFile(ctx context.Context, msg *IncomingMessage) (io.ReadCloser, string, error)
}

// InlineImageProvider extracts bounded image references from one text message.
// Each resulting message must still pass the platform's normal file download checks.
type InlineImageProvider interface {
	InlineImages(msg *IncomingMessage) ([]*IncomingMessage, error)
}

// VoiceTranscriber is an optional interface that adapters can implement to
// transcribe inbound voice messages when explicitly enabled on the channel.
type VoiceTranscriber interface {
	TranscribeVoice(ctx context.Context, msg *IncomingMessage, audioURL string, audioSize int64) (string, error)
}
