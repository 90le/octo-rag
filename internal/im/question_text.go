package im

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

// OctoQuestionTextKey is populated by the authenticated Octo adapter after
// validating native mention spans. Content remains available for commands and
// the original platform message remains available for reply quotations.
const OctoQuestionTextKey = types.OctoQuestionTextKey

// Capture the native caption before any file-only QA prompt is synthesized.
// Quoted messages and attachment metadata are never part of this text.
func imNativeQuestion(msg *IncomingMessage) string {
	if msg == nil {
		return ""
	}
	text, ok := types.OctoAddressedQuestion(msg.Extra)
	if msg.Platform != "octo" || !ok {
		return msg.Content
	}
	n := 0
	for i := range text {
		if n == maxContentLength {
			return text[:i]
		}
		n++
	}
	return text
}

func imQuestionText(msg *IncomingMessage) string {
	text := imNativeQuestion(msg)
	if msg == nil || msg.Platform != platformOcto {
		return text
	}
	if strings.TrimSpace(text) == "" && (msg.MessageType == MessageTypeFile || msg.MessageType == MessageTypeImage) {
		return fileOnlyQAContent(msg.FileName)
	}
	if strings.TrimSpace(text) == "" && msg.Quote != nil && msg.Quote.FileKey != "" {
		return quotedFileOnlyQAContent(msg.Quote.FileName)
	}

	return text
}

// bindIMTurnWeb runs only after native admission and session resolution.
// The original body narrows the outbound text. It grants no authority.
func bindIMTurnWeb(ctx context.Context, binding *octoExecutionBinding, adapter Adapter, channel *IMChannel, msg *IncomingMessage, scope *ExecutionScope, body string) context.Context {
	if scope == nil {
		return ctx
	}
	if !scope.AllowPublicWeb || strings.TrimSpace(strings.ReplaceAll(body, "[图片]", "")) == "" {
		return tools.WithScopedWebEgress(ctx, "")
	}
	admitted, scopeErr := scope.ValidateAndClone()
	ctx = types.WithIMPublicWebAuthorizer(ctx, func(checkCtx context.Context) error {
		if scopeErr != nil {
			return ErrScopeDenied
		}
		if binding != nil {
			if _, err := binding.recheck(checkCtx); err != nil {
				return err
			}
			return nil
		}
		current, err := authorizeExecution(checkCtx, adapter, channel, msg)
		if err != nil {
			return scopeLookupError(checkCtx, err)
		}
		if !current.MonotonicallyCovers(admitted) || !current.AllowPublicWeb {
			return ErrScopeDenied
		}
		return nil
	})
	return tools.WithScopedWebEgress(ctx, body)
}
