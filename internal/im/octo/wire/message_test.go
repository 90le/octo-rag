package wire

import (
	"encoding/json"
	"testing"
)

func TestSubareaIsNotConversationThread(t *testing.T) {
	t.Parallel()
	s, err := ParseScope("group____2098355867442221056", 5)
	if err != nil || s.Group != "group" || s.Subarea != "2098355867442221056" {
		t.Fatal("subarea lost")
	}
	for _, id := range []string{"group____", "group____12____34", "group____1e20", "group/../../secret"} {
		if _, err = ParseScope(id, 5); err == nil {
			t.Fatalf("accepted %s", id)
		}
	}
	if _, err = ParseScope("group____123", 2); err == nil {
		t.Fatal("subarea accepted as main group")
	}
}

func TestIDsAndNativeMentions(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`"2098355867442221056"`, `2098355867442221056`} {
		if ReadID(json.RawMessage(raw)) != "2098355867442221056" {
			t.Fatal("precision lost")
		}
	}
	for _, raw := range []string{`2.098355867442221e18`, `null`, `-1`, `"12/34"`} {
		if ReadID(json.RawMessage(raw)) != "" {
			t.Fatal("invalid ID accepted")
		}
	}
	p := Payload{Content: json.RawMessage(`"@bot @all"`)}
	if p.AddressedTo("bot") {
		t.Fatal("text mention accepted")
	}
	p.Mention.Entities = []Entity{{UID: "bot", Offset: 0, Length: 4}}
	if !p.AddressedTo("bot") {
		t.Fatal("UID mention ignored")
	}
}

func TestRichTextFallbackPreservesTextAndImagePlaceholders(t *testing.T) {
	t.Parallel()
	p := Payload{Type: 14, Content: json.RawMessage(`[
		{"type":"text","text":"请比较"},
		{"type":"image","url":"a.png"},
		{"type":"text","text":"和"},
		{"type":"image","url":"b.png"}
	]`)}
	if got := p.Text(); got != "请比较[图片]和[图片]" {
		t.Fatalf("fallback text = %q", got)
	}
	p.Plain = "服务端文本"
	if p.Text() != "服务端文本" {
		t.Fatal("server-provided plain text was not preferred")
	}
	p.Plain = ""
	p.Content = json.RawMessage(`"旧版文本"`)
	if p.Text() != "旧版文本" {
		t.Fatal("legacy string content was not preserved")
	}
}
