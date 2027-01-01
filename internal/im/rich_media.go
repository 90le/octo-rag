package im

import (
	"context"
	"path"
	"strings"
)

const (
	// maxRichMediaInlineImages mirrors Octo's type:14 cap (4 images per message).
	maxRichMediaInlineImages = 4
	// maxRichMediaInlineImageBytes mirrors Octo's inline image limit (10 MiB).
	maxRichMediaInlineImageBytes = 10 << 20
)

// RichMediaAttachment carries one bounded, in-memory generated image eligible
// for combined text + image (Octo type:14) delivery.
type RichMediaAttachment struct {
	Name        string
	Data        []byte
	ContentType string
}

// richMediaReplySender is an optional adapter capability for delivering a
// single text + small-image turn as one combined rich-text message (with
// internal seamless fallback to separate image/file + text messages).
type richMediaReplySender interface {
	SendRichMediaReply(ctx context.Context, in *IncomingMessage, text string, images []RichMediaAttachment) error
}

type imRichMediaPending struct {
	images    []RichMediaAttachment
	sentNames []string
	authorize func(context.Context) error
	delivered bool
}

func isSupportedRichMediaImageExt(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	default:
		return false
	}
}
