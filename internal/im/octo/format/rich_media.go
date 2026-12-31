package format

import (
	"encoding/binary"
	"errors"
	"path"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// MaxInlineImageBytes bounds native type:2 inline image delivery. Larger
	// images gracefully fall back to type:8 file delivery.
	MaxInlineImageBytes = 10 << 20
	// MaxImageDimension bounds valid decoded image width and height in pixels.
	MaxImageDimension = 65535
	// MaxRichTextImages caps the number of inline images in a single type:14 message.
	MaxRichTextImages = 4
)

var (
	// ErrRichMediaPayloadTooLarge reports that a rich-media payload exceeds the 9 KiB or rune cap.
	ErrRichMediaPayloadTooLarge = errors.New("octo rich-media payload exceeds 9 KiB limit")
	// ErrRichMediaInvalidImage reports an untrusted or invalid rich-media image descriptor.
	ErrRichMediaInvalidImage = errors.New("octo rich-media image invalid or untrusted")
	// ErrRichMediaTooManyImages reports more than MaxRichTextImages in a single rich-text message.
	ErrRichMediaTooManyImages = errors.New("octo rich-media exceeds 4 inline images")
)

// MentionEntity mirrors Octo's UTF-16 mention span JSON schema without
// importing wire or transport packages.
type MentionEntity struct {
	UID    string `json:"uid"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
}

// RichMediaImage describes a validated CDN-hosted image ready for native
// type:14 rich-text composition.
type RichMediaImage struct {
	URL    string `json:"url"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// RichMediaBlock is one entry in an Octo type:14 content array.
type RichMediaBlock struct {
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	URL    string `json:"url,omitempty"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// RichMediaMessage is a single outbound payload produced by ComposeRichMediaPlan.
type RichMediaMessage struct {
	Type       int
	Payload    map[string]any
	Plain      string
	ImageCount int
}

// RichMediaPlan is the pure, deterministic outbound plan for text + images.
type RichMediaPlan struct {
	Messages      []RichMediaMessage
	SkippedImages []string
}

// RichMediaEnvelope carries pure message metadata and callbacks required to
// build type:14 and fallback type:1 payloads without depending on internal/im.
type RichMediaEnvelope struct {
	ChannelType      int
	UserID           string
	UserName         string
	Quote            map[string]any
	ValidateImage    func(RichMediaImage) (RichMediaImage, error)
	BuildTextPayload func(text string, includeMention bool) (map[string]any, string)
}

// ImageDimensions parses pixel dimensions and normalized format ("png", "jpeg",
// "gif", "webp") from raw image bytes using pure bounds-checked header parsing.
func ImageDimensions(data []byte) (width, height int, imgFormat string, ok bool) {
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
		if w > 0 && h > 0 && w <= MaxImageDimension && h <= MaxImageDimension {
			return int(w), int(h), "png", true
		}
		return 0, 0, "", false
	}
	// GIF: "GIF87a" or "GIF89a" + little-endian uint16 width, height
	if (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") && len(data) >= 10 {
		w := int(binary.LittleEndian.Uint16(data[6:8]))
		h := int(binary.LittleEndian.Uint16(data[8:10]))
		if ValidImageDimensions(w, h) {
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

// ValidImageDimensions reports whether pixel dimensions are strictly positive
// and within MaxImageDimension.
func ValidImageDimensions(w, h int) bool {
	return w > 0 && h > 0 && w <= MaxImageDimension && h <= MaxImageDimension
}

func parseWebPDimensions(data []byte) (int, int, string, bool) {
	chunk := string(data[12:16])
	switch chunk {
	case "VP8 ":
		if len(data) < 30 {
			return 0, 0, "", false
		}
		if data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0, "", false
		}
		w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
		if ValidImageDimensions(w, h) {
			return w, h, "webp", true
		}
	case "VP8L":
		if len(data) < 25 || data[20] != 0x2f {
			return 0, 0, "", false
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		w := int(bits&0x3fff) + 1
		h := int((bits>>14)&0x3fff) + 1
		if ValidImageDimensions(w, h) {
			return w, h, "webp", true
		}
	case "VP8X":
		if len(data) < 30 {
			return 0, 0, "", false
		}
		w := (int(data[24]) | int(data[25])<<8 | int(data[26])<<16) + 1
		h := (int(data[27]) | int(data[28])<<8 | int(data[29])<<16) + 1
		if ValidImageDimensions(w, h) {
			return w, h, "webp", true
		}
	}
	return 0, 0, "", false
}

func parseJPEGDimensions(data []byte) (int, int, string, bool) {
	i := 2
	for i < len(data) {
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
		if marker == 0x00 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd8) {
			continue
		}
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
			if ValidImageDimensions(w, h) {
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

// IsSupportedInlineImageFormat reports whether the filename extension matches
// the sniffed image format for native type:2 inline delivery.
func IsSupportedInlineImageFormat(name, imgFormat string) bool {
	ext := strings.ToLower(path.Ext(name))
	switch imgFormat {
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

func defaultValidateRichMediaImage(img RichMediaImage) (RichMediaImage, error) {
	urlStr := strings.TrimSpace(img.URL)
	if urlStr == "" || img.Size < 0 || img.Width < 0 || img.Height < 0 ||
		img.Width > MaxImageDimension || img.Height > MaxImageDimension {
		return RichMediaImage{}, ErrRichMediaInvalidImage
	}
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(img.Name), "\\", "/"))
	if img.Name == "" || name == "." || name == "/" {
		name = "image.png"
	}
	return RichMediaImage{
		URL:    urlStr,
		Name:   name,
		Size:   img.Size,
		Width:  img.Width,
		Height: img.Height,
	}, nil
}

func (e RichMediaEnvelope) validateImage(img RichMediaImage) (RichMediaImage, error) {
	if e.ValidateImage != nil {
		return e.ValidateImage(img)
	}
	return defaultValidateRichMediaImage(img)
}

func (e RichMediaEnvelope) buildTextPayload(text string, includeMention bool) (map[string]any, string) {
	if e.BuildTextPayload != nil {
		return e.BuildTextPayload(text, includeMention)
	}
	payload := map[string]any{"type": 1}
	if includeMention && e.ChannelType != 1 && e.UserID != "" {
		label := "@" + e.UserName
		if e.UserName == "" {
			label = "@" + e.UserID
		}
		text = label + " " + text
		entity := MentionEntity{UID: e.UserID, Length: len(utf16.Encode([]rune(label)))}
		payload["mention"] = map[string]any{"uids": []string{e.UserID}, "entities": []MentionEntity{entity}}
	}
	payload["content"] = text
	if len(e.Quote) > 0 {
		payload["reply"] = e.Quote
	}
	return payload, text
}

// BuildRichTextPayload builds a single Octo type:14 payload containing optional
// text and up to 4 validated image blocks, strictly enforcing the 9 KiB JSON
// payload budget and HardMaxContentRunes.
func BuildRichTextPayload(
	env RichMediaEnvelope,
	text string,
	images []RichMediaImage,
	includeMention bool,
) (map[string]any, string, error) {
	if len(images) > MaxRichTextImages {
		return nil, "", ErrRichMediaTooManyImages
	}
	validImages := make([]RichMediaImage, 0, len(images))
	for _, img := range images {
		clean, err := env.validateImage(img)
		if err != nil {
			return nil, "", err
		}
		validImages = append(validImages, clean)
	}
	return buildRichTextPayloadValidated(env, text, validImages, includeMention, env.Quote)
}

func buildRichTextPayloadValidated(
	env RichMediaEnvelope,
	text string,
	images []RichMediaImage,
	includeMention bool,
	quote map[string]any,
) (map[string]any, string, error) {
	payload := map[string]any{"type": 14}
	mentionPrefix := ""
	if includeMention && env.ChannelType != 1 && env.UserID != "" {
		label := "@" + env.UserName
		if env.UserName == "" {
			label = "@" + env.UserID
		}
		mentionPrefix = label + " "
		entity := MentionEntity{UID: env.UserID, Length: len(utf16.Encode([]rune(label)))}
		payload["mention"] = map[string]any{"uids": []string{env.UserID}, "entities": []MentionEntity{entity}}
	}

	blocks := make([]RichMediaBlock, 0, len(images)+1)
	var plainBuilder strings.Builder
	fullText := mentionPrefix + text
	if fullText != "" {
		blocks = append(blocks, RichMediaBlock{Type: "text", Text: fullText})
		plainBuilder.WriteString(fullText)
	}
	for _, img := range images {
		blocks = append(blocks, RichMediaBlock{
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
	if len(blocks) == 0 || utf8.RuneCountInString(plain) > HardMaxContentRunes {
		return nil, "", ErrRichMediaPayloadTooLarge
	}
	payload["content"] = blocks
	payload["plain"] = plain
	if len(quote) > 0 {
		payload["reply"] = quote
	}
	if EncodedPayloadBytes(payload) > HardMaxPayloadBytes {
		return nil, "", ErrRichMediaPayloadTooLarge
	}
	return payload, plain, nil
}

// ComposeRichMediaPlan composes text and images into one or more outbound
// payloads that strictly stay within the 9 KiB JSON payload budget and the
// 4-images-per-message limit. Invalid images are recorded in SkippedImages and
// never emitted.
func ComposeRichMediaPlan(
	env RichMediaEnvelope,
	text string,
	images []RichMediaImage,
	includeMention bool,
) RichMediaPlan {
	var plan RichMediaPlan
	validImages := make([]RichMediaImage, 0, len(images))
	for _, img := range images {
		clean, err := env.validateImage(img)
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

	trimmed := strings.TrimSpace(text)
	if len(validImages) == 0 {
		if trimmed == "" {
			return plan
		}
		opts := SplitOptions{
			TargetRunes:     SegmentTargetRunes,
			MaxRunes:        HardMaxContentRunes,
			MaxPayloadBytes: HardMaxPayloadBytes,
			BuildPayload: func(segIdx int, s string) map[string]any {
				p, _ := env.buildTextPayload(s, includeMention && segIdx == 0)
				return p
			},
		}
		for i, seg := range SplitSegments(trimmed, opts) {
			p, plain := env.buildTextPayload(seg, includeMention && i == 0)
			plan.Messages = append(plan.Messages, RichMediaMessage{Type: 1, Payload: p, Plain: plain})
		}
		return plan
	}

	if len(validImages) <= MaxRichTextImages {
		if p, plain, err := buildRichTextPayloadValidated(env, trimmed, validImages, includeMention, env.Quote); err == nil {
			plan.Messages = []RichMediaMessage{{Type: 14, Payload: p, Plain: plain, ImageCount: len(validImages)}}
			return plan
		}
	}

	var textSegments []string
	if trimmed != "" {
		opts := SplitOptions{
			TargetRunes:     SegmentTargetRunes,
			MaxRunes:        HardMaxContentRunes,
			MaxPayloadBytes: HardMaxPayloadBytes,
			BuildPayload: func(segIdx int, s string) map[string]any {
				p, _ := env.buildTextPayload(s, includeMention && segIdx == 0)
				return p
			},
		}
		textSegments = SplitSegments(trimmed, opts)
	}

	imgIdx := 0
	for i, seg := range textSegments {
		isLastText := i == len(textSegments)-1
		mentionHere := includeMention && len(plan.Messages) == 0
		if isLastText && imgIdx < len(validImages) {
			batchEnd := min(imgIdx+MaxRichTextImages, len(validImages))
			for tryEnd := batchEnd; tryEnd > imgIdx; tryEnd-- {
				if p, plain, err := buildRichTextPayloadValidated(env, seg, validImages[imgIdx:tryEnd], mentionHere, env.Quote); err == nil {
					plan.Messages = append(plan.Messages, RichMediaMessage{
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
		p, plain := env.buildTextPayload(seg, mentionHere)
		plan.Messages = append(plan.Messages, RichMediaMessage{Type: 1, Payload: p, Plain: plain})
	}

	for imgIdx < len(validImages) {
		mentionHere := includeMention && len(plan.Messages) == 0
		batchEnd := min(imgIdx+MaxRichTextImages, len(validImages))
		packed := false
		for tryEnd := batchEnd; tryEnd > imgIdx; tryEnd-- {
			if p, plain, err := buildRichTextPayloadValidated(env, "", validImages[imgIdx:tryEnd], mentionHere, env.Quote); err == nil {
				plan.Messages = append(plan.Messages, RichMediaMessage{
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
			img := validImages[imgIdx]
			if p, plain, err := buildRichTextPayloadValidated(env, "", []RichMediaImage{img}, false, nil); err == nil {
				plan.Messages = append(plan.Messages, RichMediaMessage{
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
