package octo

import (
	"encoding/json"
	"path"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

const (
	maxInlineImageBytes = format.MaxInlineImageBytes
	maxImageDimension   = format.MaxImageDimension
)

var (
	errRichMediaPayloadTooLarge = format.ErrRichMediaPayloadTooLarge
	errRichMediaInvalidImage    = format.ErrRichMediaInvalidImage
	errRichMediaTooManyImages   = format.ErrRichMediaTooManyImages
)

type (
	richMediaImage   = format.RichMediaImage
	richMediaBlock   = format.RichMediaBlock
	richMediaMessage = format.RichMediaMessage
	richMediaPlan    = format.RichMediaPlan
)

func imageDimensions(data []byte) (width, height int, imgFormat string, ok bool) {
	return format.ImageDimensions(data)
}

func isSupportedInlineImageFormat(name, imgFormat string) bool {
	return format.IsSupportedInlineImageFormat(name, imgFormat)
}

// buildOutboundArtifactPayload constructs the native Octo payload for an
// already-uploaded artifact. Supported images within maxInlineImageBytes with
// valid dimensions use native type:2 inline image delivery; all other files,
// mismatched extensions, unparseable images, or oversized images (>10 MiB)
// gracefully fall back to type:8 file delivery.
func buildOutboundArtifactPayload(in *im.IncomingMessage, downloadURL, name string, data []byte) map[string]any {
	var payload map[string]any
	if len(data) > 0 && len(data) <= maxInlineImageBytes {
		if w, h, imgFormat, ok := imageDimensions(data); ok && isSupportedInlineImageFormat(name, imgFormat) {
			payload = map[string]any{
				"type":   2,
				"url":    downloadURL,
				"width":  w,
				"height": h,
				"name":   name,
				"size":   len(data),
			}
		}
	}
	if payload == nil {
		payload = map[string]any{
			"type": 8,
			"url":  downloadURL,
			"name": name,
			"size": len(data),
		}
	}
	if in != nil {
		if id := in.Extra["octo_message_id"]; wire.DecimalID(id) && in.UserID != "" {
			if original := compactOriginalQuotePayload(in.Extra["octo_original_payload"]); len(original) > 0 {
				payload["reply"] = map[string]any{
					"message_id": id,
					"from_uid":   in.UserID,
					"from_name":  in.UserName,
					"payload":    original,
				}
			}
		}
	}
	return payload
}

func validateRichMediaImage(img richMediaImage) (richMediaImage, error) {
	resolved, err := resolveOctoCDNURL(img.URL)
	if err != nil || resolved == "" || !validFileURL(resolved, false) || img.Size < 0 {
		return richMediaImage{}, errRichMediaInvalidImage
	}
	if img.Width < 0 || img.Height < 0 || img.Width > maxImageDimension || img.Height > maxImageDimension {
		return richMediaImage{}, errRichMediaInvalidImage
	}
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(img.Name), "\\", "/"))
	if img.Name == "" || name == "." || name == "/" || !validGeneratedFilename(name) {
		name = "image.png"
	}
	return richMediaImage{
		URL:    resolved,
		Name:   name,
		Size:   img.Size,
		Width:  img.Width,
		Height: img.Height,
	}, nil
}

func richMediaEnvelopeFor(in *im.IncomingMessage, kind int) format.RichMediaEnvelope {
	var original map[string]json.RawMessage
	if in != nil && in.Extra["octo_card_event_key"] == "" {
		original = compactOriginalQuotePayload(in.Extra["octo_original_payload"])
	}
	env := format.RichMediaEnvelope{
		ChannelType:   kind,
		Quote:         buildReplyQuoteObject(in, original),
		ValidateImage: validateRichMediaImage,
		BuildTextPayload: func(text string, includeMention bool) (map[string]any, string) {
			return nativeReplyPayloadWithQuote(in, kind, text, includeMention, original)
		},
	}
	if in != nil {
		env.UserID = in.UserID
		env.UserName = in.UserName
	}
	return env
}

// buildRichTextPayload builds a single Octo type:14 payload containing optional
// text and up to 4 validated CDN image blocks, strictly verifying the 9 KiB
// serialized JSON payload budget.
func buildRichTextPayload(
	in *im.IncomingMessage,
	kind int,
	text string,
	images []richMediaImage,
	includeMention bool,
) (map[string]any, string, error) {
	if in != nil && in.PrivateOriginalReply() {
		return map[string]any{"type": 1, "content": im.PrivateOriginalNotice}, im.PrivateOriginalNotice, nil
	}
	return format.BuildRichTextPayload(richMediaEnvelopeFor(in, kind), text, images, includeMention)
}

// composeRichMediaPlan composes text and images into one or more outbound
// payloads that strictly stay within the 9 KiB JSON payload budget and the
// 4-images-per-message limit. Invalid or untrusted image URLs are recorded in
// SkippedImages and never emitted.
func composeRichMediaPlan(
	in *im.IncomingMessage,
	kind int,
	text string,
	images []richMediaImage,
	includeMention bool,
) richMediaPlan {
	if in != nil && in.PrivateOriginalReply() {
		p, plain := nativeReplyPayloadWithOptions(in, kind, im.PrivateOriginalNotice, false)
		return richMediaPlan{
			Messages: []richMediaMessage{{Type: 1, Payload: p, Plain: plain}},
		}
	}
	return format.ComposeRichMediaPlan(richMediaEnvelopeFor(in, kind), text, images, includeMention)
}
