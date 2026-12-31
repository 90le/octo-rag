package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"path"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
)

type fileDeliveryAuthority struct {
	knowledge   bool
	fingerprint string
	general     bool
}

func fileDeliveryCapability(p shared.Principal, general bool) bool {
	if general {
		return p.AllowFileDelivery
	}
	return p.AllowGeneratedFiles
}

type fileDeliverySink struct {
	mu        sync.Mutex
	send      shared.ReportSink
	validate  func(context.Context) error
	attempts  map[string]bool
	unknown   map[string]bool
	delivered map[string]bool
	files     []deliveredTextFile
	closed    bool
}

type deliveredTextFile struct {
	file      shared.ReportArtifact
	authority fileDeliveryAuthority
	check     func(context.Context) error
	messageID string
	message   string
}

// DeliveredTextFiles returns copies of this turn's confirmed text deliveries.
// It rechecks the original authority and any operation-specific check; callers
// must retain the sink context and clear it when the turn ends.
func DeliveredTextFiles(ctx context.Context) ([]shared.ReportArtifact, error) {
	c, ok := shared.TurnCarrierFromContext(ctx)
	if !ok || ctx.Err() != nil {
		return nil, shared.ErrDenied
	}
	state, ok := c.FileDeliverySink.(*fileDeliverySink)
	if !ok || state == nil {
		return nil, shared.ErrDenied
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed {
		return nil, shared.ErrDenied
	}
	files := make([]shared.ReportArtifact, 0, len(state.files))
	for _, item := range state.files {
		principal, present := shared.PrincipalFromContext(ctx)
		if !present || principal.MessageID != item.messageID || principal.MessageText != item.message {
			return nil, shared.ErrDenied
		}
		checkCtx := shared.WithTurnCarrier(ctx, func(next *shared.TurnCarrier) {
			auth := item.authority
			next.FileDeliveryAuthority = &auth
			if item.check != nil {
				next.FileDeliveryExtraCheck = item.check
			}
		})
		if ValidateFileDeliveryAuthority(checkCtx) != nil || checkCtx.Err() != nil {
			return nil, shared.ErrDenied
		}
		files = append(files, item.file)
	}
	return files, nil
}

// ClearDeliveredTextFiles drops retained content when the turn is finished.
func ClearDeliveredTextFiles(ctx context.Context) {
	c, ok := shared.TurnCarrierFromContext(ctx)
	if !ok {
		return
	}
	state, ok := c.FileDeliverySink.(*fileDeliverySink)
	if !ok || state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	clear(state.files)
	state.files = nil
	state.closed = true
}

// WithFileDeliverySink enables bounded file delivery to the original turn.
func WithFileDeliverySink(ctx context.Context, sink shared.ReportSink, validate func(context.Context) error) context.Context {
	if sink == nil || validate == nil {
		return ctx
	}
	return shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) {
		c.FileDeliverySink = &fileDeliverySink{
			send: sink, validate: validate, attempts: map[string]bool{},
			unknown: map[string]bool{}, delivered: map[string]bool{},
		}
	})
}

// HasDeliveredFile reports a confirmed successful tool delivery in this turn.
func HasDeliveredFile(ctx context.Context) bool {
	c, ok := shared.TurnCarrierFromContext(ctx)
	if !ok {
		return false
	}
	state, ok := c.FileDeliverySink.(*fileDeliverySink)
	if !ok || state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return len(state.delivered) > 0
}

// HasFileDeliverySink reports whether the native channel admitted delivery.
func HasFileDeliverySink(ctx context.Context) bool {
	c, ok := shared.TurnCarrierFromContext(ctx)
	if !ok {
		return false
	}
	sink, ok := c.FileDeliverySink.(*fileDeliverySink)
	if !ok || sink == nil {
		return false
	}
	return sink.send != nil && sink.validate != nil
}

// ValidateFileDeliveryAuthority is repeated before and after uploading a file.
func ValidateFileDeliveryAuthority(ctx context.Context) error {
	c, ok := shared.TurnCarrierFromContext(ctx)
	if !ok || c.FileDeliveryAuthority == nil {
		return nil
	}
	expected, ok := c.FileDeliveryAuthority.(*fileDeliveryAuthority)
	if !ok || expected == nil {
		return nil
	}
	current, err := shared.CurrentPrincipal(ctx)
	allowed := fileDeliveryCapability(current, expected.general)
	if expected.knowledge {
		allowed = current.AllowOriginalDelivery
	}
	if err != nil || !allowed ||
		shared.ReportAuthority(current) != expected.fingerprint {
		return shared.ErrDenied
	}
	state, _ := c.FileDeliverySink.(*fileDeliverySink)
	if state == nil || state.validate == nil || state.validate(ctx) != nil {
		return shared.ErrDenied
	}
	if c.FileDeliveryExtraCheck != nil && c.FileDeliveryExtraCheck(ctx) != nil {
		return shared.ErrDenied
	}
	return nil
}

// WithFileDeliveryExtraCheck adds an operation-specific check, e.g. that a
// captured sandbox pin still belongs to the original session and agent.
func WithFileDeliveryExtraCheck(ctx context.Context, check func(context.Context) error) context.Context {
	if check == nil {
		return ctx
	}
	return shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) {
		c.FileDeliveryExtraCheck = check
	})
}

// WithKnowledgeOriginalAuthority authorizes only a revalidated open original.
func WithKnowledgeOriginalAuthority(ctx context.Context) (context.Context, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || p.Console || !p.AllowOriginalDelivery || !HasFileDeliverySink(ctx) {
		return ctx, shared.ErrDenied
	}
	ctx = shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) {
		c.FileDeliveryAuthority = &fileDeliveryAuthority{knowledge: true, fingerprint: shared.ReportAuthority(p)}
	})
	return ctx, ValidateFileDeliveryAuthority(ctx)
}

// WithCurrentFileDeliveryAuthority binds an internally-produced artifact to
// the current verified principal.
func WithCurrentFileDeliveryAuthority(ctx context.Context, general bool) (context.Context, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !fileDeliveryCapability(p, general) || !HasFileDeliverySink(ctx) {
		return ctx, shared.ErrDenied
	}
	ctx = shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) {
		c.FileDeliveryAuthority = &fileDeliveryAuthority{fingerprint: shared.ReportAuthority(p), general: general}
	})
	return ctx, ValidateFileDeliveryAuthority(ctx)
}

type fileDeliveryTool struct{}

type legacyMarkdownFileTool struct{}

// NewLegacyMarkdownFileTool returns the compatibility alias for Markdown file delivery.
func NewLegacyMarkdownFileTool() types.Tool { return &legacyMarkdownFileTool{} }

// Name returns the tool identifier.
func (*legacyMarkdownFileTool) Name() string { return "octo_send_markdown" }

// Description returns the tool description for the model.
func (*legacyMarkdownFileTool) Description() string {
	return "Compatibility alias for older Markdown tool calls."
}

// Parameters returns the JSON schema for tool arguments.
func (*legacyMarkdownFileTool) Parameters() json.RawMessage {
	return json.RawMessage(
		`{"type":"object","additionalProperties":false,"properties":{"content":{"type":"string"}},"re` +
			`quired":["content"]}`,
	)
}

// Execute runs the tool with the supplied arguments.
func (*legacyMarkdownFileTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var input struct {
		Content string `json:"content"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(args) || decoder.Decode(&input) != nil {
		return shared.ToolResult(nil, shared.ArgumentError("Invalid legacy file arguments."))
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return shared.ToolResult(nil, shared.ArgumentError("Invalid legacy file arguments."))
	}
	forward, err := json.Marshal(map[string]string{"name": "knowledge-summary.md", "content": input.Content})
	if err != nil {
		return shared.ToolResult(nil, err)
	}
	return (&fileDeliveryTool{}).Execute(shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) {
		c.LegacyMarkdownCall = true
	}), forward)
}

// NewFileDeliveryTool sends small text artifacts without requiring a sandbox.
// Binary artifacts come from the session sandbox's collected output instead.
func NewFileDeliveryTool() types.Tool { return &fileDeliveryTool{} }

// Name returns the tool identifier.
func (*fileDeliveryTool) Name() string { return "deliver_text_file" }

// Description returns the tool description for the model.
func (*fileDeliveryTool) Description() string {
	return "Use when the user wants a small UTF-8 text file created, saved, or delivered in this conversation, " +
		"including multi-turn follow-ups. Do not call for ordinary Q&A when no file was requested. " +
		"Honor the user's filename, format, save-only and do-not-send instructions. Set save_only=true to stage " +
		"without sending whenever the user asked to save only, including in an earlier turn of this conversation. " +
		"Provide complete text with relevant source references. For binary files, " +
		"generate them in the session sandbox output directory instead. Do not choose a recipient or " +
		"read a server path. Only claim delivery after success."
}

// Parameters returns the JSON schema for tool arguments.
func (*fileDeliveryTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":` +
		`{"name":{"type":"string","minLength":1,"description":"File name with extension, without a path."},` +
		`"content":{"type":"string","minLength":1,"description":"Complete UTF-8 text content."},` +
		`"save_only":{"type":"boolean","description":"Set true to stage the file without sending whenever the user asked to save only (including in an earlier turn of this conversation)."}},` +
		`"required":["name","content"]}`)
}

// Execute runs the tool with the supplied arguments.
func (*fileDeliveryTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || (!p.AllowGeneratedFiles && !p.AllowFileDelivery) || !HasFileDeliverySink(ctx) {
		return shared.ToolResult(nil, shared.ErrDenied)
	}
	carrier, carrierOK := shared.TurnCarrierFromContext(ctx)
	legacyCall := carrierOK && carrier.LegacyMarkdownCall
	if types.ExplicitlyProhibitsPersistence(p.MessageText) {
		return shared.ToolResult(nil, shared.ArgumentError("The user prohibited saving files for this message."))
	}
	promptSaveOnly := !legacyCall && types.WantsFileSaveOnly(p.MessageText)
	if !promptSaveOnly && types.ExplicitlyProhibitsFileDelivery(p.MessageText) {
		return shared.ToolResult(nil, shared.ArgumentError("The user prohibited file delivery for this message."))
	}
	var input struct {
		Name     string `json:"name"`
		Content  string `json:"content"`
		SaveOnly bool   `json:"save_only"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(args) || decoder.Decode(&input) != nil {
		return shared.ToolResult(nil, shared.ArgumentError("Supply exactly one object with a file name and text content."))
	}
	var extra any
	name := strings.TrimSpace(input.Name)
	if decoder.Decode(&extra) != io.EOF || name == "" || name == "." || name != path.Base(name) ||
		strings.ContainsAny(input.Name, "\\\r\n\x00") || strings.Contains(name, "..") || path.Ext(name) == "" || len(name) > 255 ||
		!utf8.ValidString(name) || !utf8.ValidString(input.Content) ||
		strings.ContainsRune(input.Content, 0) || strings.TrimSpace(input.Content) == "" || len(input.Content) > 1<<20 {
		return shared.ToolResult(
			nil,
			shared.ArgumentError("Use a plain file name with extension and nonempty UTF-8 content up to 1 MiB."),
		)
	}
	saveOnly := !legacyCall && (promptSaveOnly || input.SaveOnly)
	legacyMode := p.AllowGeneratedFiles && strings.EqualFold(path.Ext(name), ".md") &&
		(!p.AllowFileDelivery || legacyCall)
	if legacyMode {
		if !saveOnly && !types.ExplicitlyRequestsFile(p.MessageText) {
			return shared.ToolResult(nil, shared.ArgumentError("The user must explicitly request a file or attachment."))
		}
		name = "knowledge-summary.md"
	} else if !p.AllowFileDelivery {
		return shared.ToolResult(nil, shared.ErrDenied)
	}
	if !legacyMode && !p.IsDirect && !types.IsOpenEndedMultiFileRequest(p.MessageText) {
		target := types.FileDeliveryTargetText(p.MessageText)
		if (types.HasNamedDeliveryTarget(p.MessageText) && !types.MentionsArtifactName(target, name)) ||
			!types.MatchesRequestedArtifactType(target, name) {
			return shared.ToolResult(nil, shared.ArgumentError("Use the filename and format selected by the user."))
		}
	}
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".xlsx", ".xls", ".docx", ".doc", ".pptx", ".ppt", ".rtf", ".pdf",
		".zip", ".tar", ".gz", ".tgz", ".7z", ".rar",
		".png", ".jpg", ".jpeg", ".gif", ".webp",
		".mp3", ".wav", ".m4a", ".ogg", ".flac",
		".mp4", ".mov", ".webm", ".mkv",
		".exe", ".bin":
		return shared.ToolResult(nil, shared.ArgumentError("This tool only produces text; generate binary files in the sandbox."))
	}
	contentType := mime.TypeByExtension(ext)
	switch ext {
	case ".md":
		contentType = "text/markdown; charset=utf-8"
	case ".csv":
		contentType = "text/csv; charset=utf-8"
	}
	if contentType == "" {
		contentType = "text/plain; charset=utf-8"
	}
	if !strings.HasPrefix(contentType, "text/") && !strings.Contains(contentType, "json") &&
		!strings.Contains(contentType, "xml") && !strings.Contains(contentType, "yaml") &&
		!strings.Contains(contentType, "toml") {
		return shared.ToolResult(nil, shared.ArgumentError("This tool only produces text; generate binary files in the sandbox."))
	}
	state := carrier.FileDeliverySink.(*fileDeliverySink)
	state.mu.Lock()
	defer state.mu.Unlock()
	hash := sha256.Sum256([]byte(input.Content))
	attempt := name + "\x00" + hex.EncodeToString(hash[:])
	if state.closed || state.attempts[attempt] || state.unknown[name] || len(state.attempts) >= 5 ||
		(legacyMode && len(state.attempts) != 0) {
		return shared.ToolResult(nil, errors.New("this file was already attempted or the per-message limit was reached"))
	}
	ctx, err = WithCurrentFileDeliveryAuthority(ctx, !legacyMode)
	if err != nil {
		return shared.ToolResult(nil, err)
	}
	state.attempts[attempt] = true
	file := &shared.ReportArtifact{Name: name, Content: input.Content, ContentType: contentType, SaveOnly: saveOnly}
	if file.SaveOnly {
		ctx = types.WithFileSaveOnly(ctx)
	}
	if err := state.send(ctx, file); err != nil {
		if outcome, ok := err.(interface{ DeliveryOutcome() string }); ok &&
			outcome.DeliveryOutcome() == "deferred" && ctx.Err() == nil &&
			ValidateFileDeliveryAuthority(ctx) == nil {
			if saveOnly {
				return shared.ToolResult(map[string]any{
					"saved": false, "delivered": false, "pending_project_commit": true, "name": file.Name,
				}, nil)
			}
			return shared.ToolResult(map[string]any{
				"saved": true, "delivered": false, "pending_team_delivery": true, "name": file.Name,
			}, nil)
		}
		if outcome, ok := err.(interface{ DeliveryOutcome() string }); !ok || outcome.DeliveryOutcome() != "failed" {
			state.unknown[name] = true
		}
		return shared.ToolResult(nil, err)
	}
	if ctx.Err() != nil || ValidateFileDeliveryAuthority(ctx) != nil {
		state.unknown[name] = true
		return shared.ToolResult(nil, shared.ErrDenied)
	}
	if saveOnly {
		return shared.ToolResult(map[string]any{"saved": true, "delivered": false, "name": file.Name}, nil)
	}
	authorityCarrier, _ := shared.TurnCarrierFromContext(ctx)
	authority := authorityCarrier.FileDeliveryAuthority.(*fileDeliveryAuthority)
	check := authorityCarrier.FileDeliveryExtraCheck
	state.files = append(state.files, deliveredTextFile{
		file:      shared.ReportArtifact{Name: name, Content: input.Content, ContentType: contentType},
		authority: *authority, check: check,
		messageID: p.MessageID, message: p.MessageText,
	})
	state.delivered[name] = true
	return shared.ToolResult(map[string]any{"delivered": true, "name": file.Name}, nil)
}
