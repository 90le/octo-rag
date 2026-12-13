package types

import (
	"strings"
	"unicode/utf8"
)

// InlineChannelReportAttachment accepts a complete inline report from the
// admitted message. A worker has no access to the original attachment store,
// staging area, selected chunks, unparsed images or outstanding parse jobs.
func InlineChannelReportAttachment(a MessageAttachment) (MessageAttachment, bool) {
	if a.ID != "" || a.URL != "" || a.IsTruncated || a.ImageCount != 0 ||
		strings.TrimSpace(a.Content) == "" || !utf8.ValidString(a.Content) ||
		(a.Status != "" && a.Status != TemporaryDocumentStatusReady) ||
		(a.ContentMode != "" && a.ContentMode != AttachmentContentModeFull) ||
		a.SelectedChunks < a.TotalChunks {
		return MessageAttachment{}, false
	}
	tokens := max(a.TokenCount, (utf8.RuneCountInString(a.Content)+1)/2)
	if tokens > AgentAttachmentInlineTokens {
		return MessageAttachment{}, false
	}
	return MessageAttachment{
		FileName: a.FileName, FileType: a.FileType, FileSize: a.FileSize,
		Content: a.Content, TokenCount: tokens, ContentMode: AttachmentContentModeFull,
	}, true
}

// InlineChannelReportBatch applies the inline budget per worker. A failed
// partition must not turn into an apparently complete partial comparison.
func InlineChannelReportBatch(attachments MessageAttachments) (MessageAttachments, bool) {
	if len(attachments) == 0 || len(attachments) > MaxCollaborationMembers {
		return nil, false
	}
	remaining := AgentAttachmentInlineTokens
	reports := make(MessageAttachments, 0, len(attachments))
	for _, attachment := range attachments {
		report, ok := InlineChannelReportAttachment(attachment)
		if !ok || report.TokenCount > remaining {
			return nil, false
		}
		remaining -= report.TokenCount
		reports = append(reports, report)
	}
	return reports, true
}
