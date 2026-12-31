package octo

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

const (
	// maxInlineImageBytes bounds native type:2 inline image delivery. Larger
	// images (up to maxGeneratedFileBytes = 20 MiB) gracefully fall back to
	// type:8 file delivery with no per-format bypass toggles.
	maxInlineImageBytes = 10 << 20
	maxImageDimension   = 65535
)

var (
	errRichMediaPayloadTooLarge = errors.New("octo rich-media payload exceeds 9 KiB limit")
	errRichMediaInvalidImage    = errors.New("octo rich-media image invalid or untrusted")
	errRichMediaTooManyImages   = errors.New("octo rich-media exceeds 4 inline images")
)

// richMediaImage describes a validated CDN-hosted image ready for native
// type:14 rich-text composition.
type richMediaImage struct {
	URL    string `json:"url"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// richMediaBlock is one entry in an Octo type:14 content array.
type richMediaBlock struct {
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	URL    string `json:"url,omitempty"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// richMediaMessage is a single outbound payload produced by composeRichMediaPlan.
type richMediaMessage struct {
	Type       int
	Payload    map[string]any
	Plain      string
	ImageCount int
}

// richMediaPlan is the pure, deterministic outbound plan for text + images.
type richMediaPlan struct {
	Messages      []richMediaMessage
	SkippedImages []string
}

// imageDimensions parses pixel dimensions and normalized format ("png", "jpeg",
// "gif", "webp") from raw image bytes using pure bounds-checked header parsing.
func imageDimensions(data []byte) (width, height int, format string, ok bool) {
	if len(data) < 10 {
		return 0, 0, "", false
	}
	// PNG: 8-byte signature + IHDR chunk (length 4 + "IHDR" 4 + width 4 + height 4)
	if len(data) >= 24 &&
		data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G' &&
		data[4] == 0x0d && data[5] == 0x0a && data[6] == 0x1a && data[7] == 0x0a &&
		string(data[12:16]) == "IHDR" {
		w := binary.BigEndian.Uint32(data[16:20])
		h := binary.BigEndian.Uint32(data[20:24])
		if w > 0 && h > 0 && w <= maxImageDimension && h <= maxImageDimension {
			return int(w), int(h), "png", true
		}
		return 0, 0, "", false
	}
	// GIF: "GIF87a" or "GIF89a" + little-endian uint16 width, height
	if (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") && len(data) >= 10 {
		w := int(binary.LittleEndian.Uint16(data[6:8]))
		h := int(binary.LittleEndian.Uint16(data[8:10]))
		if validImageDimensions(w, h) {
			return w, h, "gif", true
		}
		return 0, 0, "", false
	}
	// WebP: "RIFF" <4-byte size> "WEBP" <chunk4cc> ...
	if len(data) >= 16 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return parseWebPDimensions(data)
	}
	// JPEG: SOI (0xFF 0xD8) followed by marker segments until SOF*
	if data[0] == 0xff && data[1] == 0xd8 {
		return parseJPEGDimensions(data)
	}
	return 0, 0, "", false
}

func validImageDimensions(w, h int) bool {
	return w > 0 && h > 0 && w <= maxImageDimension && h <= maxImageDimension
}

func parseWebPDimensions(data []byte) (int, int, string, bool) {
	chunk := string(data[12:16])
	switch chunk {
	case "VP8 ":
		// Lossy VP8 bitstream: 12-byte RIFF/WEBP + 8-byte chunk header + 3-byte frame tag + 3-byte start code + 4-byte dims
		if len(data) < 30 {
			return 0, 0, "", false
		}
		if data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0, "", false
		}
		w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
		if validImageDimensions(w, h) {
			return w, h, "webp", true
		}
	case "VP8L":
		// Lossless VP8L: chunk header at 12..20, signature 0x2f at 20, 4-byte packed dims at 21..25
		if len(data) < 25 || data[20] != 0x2f {
			return 0, 0, "", false
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		w := int(bits&0x3fff) + 1
		h := int((bits>>14)&0x3fff) + 1
		if validImageDimensions(w, h) {
			return w, h, "webp", true
		}
	case "VP8X":
		// Extended VP8X: flags at 20..24, 24-bit (width-1) at 24..27, 24-bit (height-1) at 27..30
		if len(data) < 30 {
			return 0, 0, "", false
		}
		w := (int(data[24]) | int(data[25])<<8 | int(data[26])<<16) + 1
		h := (int(data[27]) | int(data[28])<<8 | int(data[29])<<16) + 1
		if validImageDimensions(w, h) {
			return w, h, "webp", true
		}
	}
	return 0, 0, "", false
}

func parseJPEGDimensions(data []byte) (int, int, string, bool) {
	i := 2
	for i < len(data) {
		// Scan for marker prefix 0xFF.
		if data[i] != 0xff {
			return 0, 0, "", false
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			return 0, 0, "", false
		}
		marker := data[i]
		i++
		// Standalone markers with no payload length.
		if marker == 0x00 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd8) {
			continue
		}
		// EOI (0xD9) or SOS (0xDA): stop scanning header segments.
		if marker == 0xd9 || marker == 0xda {
			return 0, 0, "", false
		}
		if i+2 > len(data) {
			return 0, 0, "", false
		}
		segLen := int(binary.BigEndian.Uint16(data[i : i+2]))
		if segLen < 2 || i+segLen > len(data) {
			return 0, 0, "", false
		}
		if isJPEGSOFMarker(marker) {
			if segLen < 7 || i+7 > len(data) {
				return 0, 0, "", false
			}
			h := int(binary.BigEndian.Uint16(data[i+3 : i+5]))
			w := int(binary.BigEndian.Uint16(data[i+5 : i+7]))
			if validImageDimensions(w, h) {
				return w, h, "jpeg", true
			}
			return 0, 0, "", false
		}
		i += segLen
	}
	return 0, 0, "", false
}

func isJPEGSOFMarker(marker byte) bool {
	switch marker {
	case 0xc0, 0xc1, 0xc2, 0xc3, 0xc5, 0xc6, 0xc7, 0xc9, 0xca, 0xcb, 0xcd, 0xce, 0xcf:
		return true
	default:
		return false
	}
}

func isSupportedInlineImageFormat(name, format string) bool {
	ext := strings.ToLower(path.Ext(name))
	switch format {
	case "png":
		return ext == ".png"
	case "jpeg":
		return ext == ".jpg" || ext == ".jpeg"
	case "gif":
		return ext == ".gif"
	case "webp":
		return ext == ".webp"
	default:
		return false
	}
}

// buildOutboundArtifactPayload constructs the native Octo payload for an
// already-uploaded artifact. Supported images within maxInlineImageBytes with
// valid dimensions use native type:2 inline image delivery; all other files,
// mismatched extensions, unparseable images, or oversized images (>10 MiB)
// gracefully fall back to type:8 file delivery.
func buildOutboundArtifactPayload(in *im.IncomingMessage, downloadURL, name string, data []byte) map[string]any {
	var payload map[string]any
	if len(data) > 0 && len(data) <= maxInlineImageBytes {
		if w, h, format, ok := imageDimensions(data); ok && isSupportedInlineImageFormat(name, format) {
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
	if len(images) > maxRichTextImages {
		return nil, "", errRichMediaTooManyImages
	}
	validImages := make([]richMediaImage, 0, len(images))
	for _, img := range images {
		clean, err := validateRichMediaImage(img)
		if err != nil {
			return nil, "", err
		}
		validImages = append(validImages, clean)
	}
	var original map[string]json.RawMessage
	if in != nil && in.Extra["octo_card_event_key"] == "" {
		original = compactOriginalQuotePayload(in.Extra["octo_original_payload"])
	}
	return buildRichTextPayloadWithQuote(in, kind, text, validImages, includeMention, original)
}

func buildRichTextPayloadWithQuote(
	in *im.IncomingMessage,
	kind int,
	text string,
	images []richMediaImage,
	includeMention bool,
	original map[string]json.RawMessage,
) (map[string]any, string, error) {
	payload := map[string]any{"type": 14}
	mentionPrefix := ""
	if includeMention && kind != 1 && in != nil {
		label := "@" + in.UserName
		if in.UserName == "" {
			label = "@" + in.UserID
		}
		mentionPrefix = label + " "
		entity := wire.Entity{UID: in.UserID, Length: len(utf16.Encode([]rune(label)))}
		payload["mention"] = map[string]any{"uids": []string{in.UserID}, "entities": []wire.Entity{entity}}
	}

	blocks := make([]richMediaBlock, 0, len(images)+1)
	var plainBuilder strings.Builder
	fullText := mentionPrefix + text
	if fullText != "" {
		blocks = append(blocks, richMediaBlock{Type: "text", Text: fullText})
		plainBuilder.WriteString(fullText)
	}
	for _, img := range images {
		blocks = append(blocks, richMediaBlock{
			Type:   "image",
			URL:    img.URL,
			Name:   img.Name,
			Size:   img.Size,
			Width:  img.Width,
			Height: img.Height,
		})
		if plainBuilder.Len() > 0 && !strings.HasSuffix(plainBuilder.String(), "\n") {
			plainBuilder.WriteByte('\n')
		}
		plainBuilder.WriteString("[图片]")
	}
	plain := plainBuilder.String()
	if len(blocks) == 0 || utf8.RuneCountInString(plain) > octoHardMaxContentRunes {
		return nil, "", errRichMediaPayloadTooLarge
	}
	payload["content"] = blocks
	payload["plain"] = plain
	if quote := buildReplyQuoteObject(in, original); quote != nil {
		payload["reply"] = quote
	}
	if encodedPayloadBytes(payload) > octoHardMaxPayloadBytes {
		return nil, "", errRichMediaPayloadTooLarge
	}
	return payload, plain, nil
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
	var plan richMediaPlan
	if in != nil && in.PrivateOriginalReply() {
		p, plain := nativeReplyPayloadWithOptions(in, kind, im.PrivateOriginalNotice, false)
		plan.Messages = []richMediaMessage{{Type: 1, Payload: p, Plain: plain}}
		return plan
	}

	validImages := make([]richMediaImage, 0, len(images))
	for _, img := range images {
		clean, err := validateRichMediaImage(img)
		if err != nil {
			label := strings.TrimSpace(img.Name)
			if label == "" {
				label = "image"
			}
			plan.SkippedImages = append(plan.SkippedImages, label)
			continue
		}
		validImages = append(validImages, clean)
	}

	var original map[string]json.RawMessage
	if in != nil && in.Extra["octo_card_event_key"] == "" {
		original = compactOriginalQuotePayload(in.Extra["octo_original_payload"])
	}

	trimmed := strings.TrimSpace(text)
	// Text-only path: use standard type:1 segmentation.
	if len(validImages) == 0 {
		if trimmed == "" {
			return plan
		}
		opts := octoSplitOptions{
			TargetRunes:     octoSegmentTargetRunes,
			MaxRunes:        octoHardMaxContentRunes,
			MaxPayloadBytes: octoHardMaxPayloadBytes,
			BuildPayload: func(segIdx int, s string) map[string]any {
				p, _ := nativeReplyPayloadWithQuote(in, kind, s, includeMention && segIdx == 0, original)
				return p
			},
		}
		for i, seg := range splitOctoSegments(trimmed, opts) {
			p, plain := nativeReplyPayloadWithQuote(in, kind, seg, includeMention && i == 0, original)
			plan.Messages = append(plan.Messages, richMediaMessage{Type: 1, Payload: p, Plain: plain})
		}
		return plan
	}

	// Fast path: all text + up to 4 images fit in a single type:14 payload.
	if len(validImages) <= maxRichTextImages {
		if p, plain, err := buildRichTextPayloadWithQuote(in, kind, trimmed, validImages, includeMention, original); err == nil {
			plan.Messages = []richMediaMessage{{Type: 14, Payload: p, Plain: plain, ImageCount: len(validImages)}}
			return plan
		}
	}

	// Multi-message composition: pack first batch of images with as much text as
	// fits, or split text first and then pack image batches within 9 KiB.
	var textSegments []string
	if trimmed != "" {
		opts := octoSplitOptions{
			TargetRunes:     octoSegmentTargetRunes,
			MaxRunes:        octoHardMaxContentRunes,
			MaxPayloadBytes: octoHardMaxPayloadBytes,
			BuildPayload: func(segIdx int, s string) map[string]any {
				p, _ := nativeReplyPayloadWithQuote(in, kind, s, includeMention && segIdx == 0, original)
				return p
			},
		}
		textSegments = splitOctoSegments(trimmed, opts)
	}

	// Try attaching the first image batch to the final text segment when it fits
	// comfortably within 9 KiB; otherwise emit text segments then image batches.
	imgIdx := 0
	for i, seg := range textSegments {
		isLastText := i == len(textSegments)-1
		mentionHere := includeMention && len(plan.Messages) == 0
		if isLastText && imgIdx < len(validImages) {
			batchEnd := min(imgIdx+maxRichTextImages, len(validImages))
			for tryEnd := batchEnd; tryEnd > imgIdx; tryEnd-- {
				if p, plain, err := buildRichTextPayloadWithQuote(in, kind, seg, validImages[imgIdx:tryEnd], mentionHere, original); err == nil {
					plan.Messages = append(plan.Messages, richMediaMessage{
						Type:       14,
						Payload:    p,
						Plain:      plain,
						ImageCount: tryEnd - imgIdx,
					})
					imgIdx = tryEnd
					isLastText = false
					break
				}
			}
			if !isLastText {
				continue
			}
		}
		p, plain := nativeReplyPayloadWithQuote(in, kind, seg, mentionHere, original)
		plan.Messages = append(plan.Messages, richMediaMessage{Type: 1, Payload: p, Plain: plain})
	}

	// Pack remaining images into type:14 batches of up to 4 images, each <= 9 KiB.
	for imgIdx < len(validImages) {
		mentionHere := includeMention && len(plan.Messages) == 0
		batchEnd := min(imgIdx+maxRichTextImages, len(validImages))
		packed := false
		for tryEnd := batchEnd; tryEnd > imgIdx; tryEnd-- {
			if p, plain, err := buildRichTextPayloadWithQuote(in, kind, "", validImages[imgIdx:tryEnd], mentionHere, original); err == nil {
				plan.Messages = append(plan.Messages, richMediaMessage{
					Type:       14,
					Payload:    p,
					Plain:      plain,
					ImageCount: tryEnd - imgIdx,
				})
				imgIdx = tryEnd
				packed = true
				break
			}
		}
		if !packed {
			// Even 1 image with quote exceeded 9 KiB: drop quote preview on this
			// image-only batch or fall back to type:2 standalone inline image.
			img := validImages[imgIdx]
			if p, plain, err := buildRichTextPayloadWithQuote(in, kind, "", []richMediaImage{img}, false, nil); err == nil {
				plan.Messages = append(plan.Messages, richMediaMessage{
					Type:       14,
					Payload:    p,
					Plain:      plain,
					ImageCount: 1,
				})
			} else {
				plan.SkippedImages = append(plan.SkippedImages, img.Name)
			}
			imgIdx++
		}
	}
	return plan
}
