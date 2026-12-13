package types

import (
	"strings"
	"testing"
)

func TestChannelCollaborationInlineReport(t *testing.T) {
	source := MessageAttachment{
		FileName: "readme.txt", FileType: "txt", Content: "参考资料", Outline: "not delegated",
	}
	got, ok := InlineChannelReportAttachment(source)
	if !ok || got.ContentMode != AttachmentContentModeFull || got.Content != source.Content ||
		got.TokenCount != 2 || got.Outline != "" {
		t.Fatalf("invalid inline report projection: %+v", got)
	}
	batch := MessageAttachments{source, {Content: "second", TokenCount: AgentAttachmentInlineTokens - 2}}
	reports, ok := InlineChannelReportBatch(batch)
	if !ok || len(reports) != 2 || reports[0].Outline != "" {
		t.Fatal("a valid worker partition was not projected")
	}
	batch[1].TokenCount++
	if reports, ok := InlineChannelReportBatch(batch); ok || reports != nil {
		t.Fatal("over-budget batch was partially delegated")
	}
	for _, invalid := range []MessageAttachment{
		{Content: "partial", SelectedChunks: 1, TotalChunks: 2},
		{Content: "partial", IsTruncated: true},
		{Content: "remote", ID: "other-session"},
		{Content: "remote", URL: "storage://other-file"},
		{Content: "pending", Status: "pending"},
		{Content: "external", ContentMode: AttachmentContentModeOnDemand},
		{Content: "missing image", ImageCount: 1},
		{Content: strings.Repeat("x", 2*AgentAttachmentInlineTokens+1), TokenCount: 1},
		{Content: "unknown", TokenCount: AgentAttachmentInlineTokens + 1},
		{Content: "   "},
	} {
		if _, ok := InlineChannelReportAttachment(invalid); ok {
			t.Fatal("a partial, oversized or external report was admitted")
		}
	}
}
