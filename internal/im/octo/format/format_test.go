package format

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

type stubWafError struct {
	status       int
	contentType  string
	officialCode string
	bodyIsHTML   bool
}

func (e *stubWafError) Error() string             { return "stub status error" }
func (e *stubWafError) HTTPStatus() int           { return e.status }
func (e *stubWafError) HTTPContentType() string   { return e.contentType }
func (e *stubWafError) OfficialErrorCode() string { return e.officialCode }
func (e *stubWafError) HasHTMLBody() bool         { return e.bodyIsHTML }

func TestSplitMessageAndOverflowHelpers(t *testing.T) {
	t.Parallel()

	require.Nil(t, SplitMessage("   ", 0))
	require.Equal(t, []string{"hello"}, SplitMessage("hello", 0))

	code := "```go\n" + strings.Repeat("fmt.Println(\"hello\")\n", 80) + "```"
	segs := SplitMessage(code, 300)
	require.GreaterOrEqual(t, len(segs), 3)
	for _, s := range segs {
		require.True(t, strings.HasPrefix(s, "```go\n"))
		require.True(t, strings.HasSuffix(s, "\n```"))
		require.LessOrEqual(t, utf8.RuneCountInString(s), 300)
	}

	name1 := OverflowMarkdownFilename("reply", "content-a")
	name2 := OverflowMarkdownFilename("reply", "content-a")
	name3 := OverflowMarkdownFilename("", "content-b")
	require.Equal(t, name1, name2)
	require.NotEqual(t, name1, name3)
	require.True(t, strings.HasPrefix(name3, "reply-"))
	require.True(t, strings.HasSuffix(name3, ".md"))

	lead := BuildOverflowLeadIn(strings.Repeat("正文内容。", 400), name1, SplitOptions{})
	require.Contains(t, lead, name1)
	require.LessOrEqual(t, EncodedPayloadBytes(map[string]any{"type": 1, "content": lead}), HardMaxPayloadBytes)
}

func TestCompactQuotePayload(t *testing.T) {
	t.Parallel()

	require.Nil(t, CompactQuotePayload(""))
	require.Nil(t, CompactQuotePayload("not-json"))

	small := `{"type":1,"content":"短提问"}`
	gotSmall := CompactQuotePayload(small)
	require.Equal(t, json.RawMessage(`"短提问"`), gotSmall["content"])

	huge := `{"type":1,"content":"` + strings.Repeat("超长问题内容", 400) + `"}`
	gotHuge := CompactQuotePayload(huge)
	require.Equal(t, json.RawMessage("1"), gotHuge["type"])
	var preview string
	require.NoError(t, json.Unmarshal(gotHuge["content"], &preview))
	require.True(t, strings.HasSuffix(preview, "…"))
	require.LessOrEqual(t, utf8.RuneCountInString(preview), QuotePreviewMaxRunes+1)

	hugeRich := `{"type":14,"content":[{"type":"text","text":"` + strings.Repeat("富文本问题", 400) + `"},{"type":"image","url":"https://cdn.example.com/a.png"}]}`
	gotRich := CompactQuotePayload(hugeRich)
	require.Equal(t, json.RawMessage("1"), gotRich["type"])
	require.NotEmpty(t, gotRich["content"])
}

func TestImageDimensionsAndRichMediaPlan(t *testing.T) {
	t.Parallel()

	png := make([]byte, 24)
	copy(png[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	binary.BigEndian.PutUint32(png[8:12], 13)
	copy(png[12:16], []byte("IHDR"))
	binary.BigEndian.PutUint32(png[16:20], 640)
	binary.BigEndian.PutUint32(png[20:24], 480)

	w, h, kind, ok := ImageDimensions(png)
	require.True(t, ok)
	require.Equal(t, 640, w)
	require.Equal(t, 480, h)
	require.Equal(t, "png", kind)
	require.True(t, IsSupportedInlineImageFormat("pic.PNG", kind))
	require.False(t, IsSupportedInlineImageFormat("pic.jpg", kind))

	var jpeg bytes.Buffer
	jpeg.Write([]byte{0xff, 0xd8, 0xff, 0xc0, 0x00, 0x0b, 0x08, 0x01, 0x00, 0x02, 0x00, 0x03, 0, 0, 0, 0xff, 0xd9})
	jw, jh, jk, jok := ImageDimensions(jpeg.Bytes())
	require.True(t, jok)
	require.Equal(t, 512, jw)
	require.Equal(t, 256, jh)
	require.Equal(t, "jpeg", jk)

	env := RichMediaEnvelope{
		ChannelType: 2,
		UserID:      "u1",
		UserName:    "Alice",
	}
	imgs := make([]RichMediaImage, 5)
	for i := range imgs {
		imgs[i] = RichMediaImage{URL: "https://cdn.deepminer.com.cn/a.png", Name: "a.png", Size: 10, Width: 100, Height: 100}
	}
	_, _, err := BuildRichTextPayload(env, "hi", imgs, true)
	require.ErrorIs(t, err, ErrRichMediaTooManyImages)

	plan := ComposeRichMediaPlan(env, "总结如下", append(imgs, RichMediaImage{URL: "", Name: "empty.png"}), true)
	require.Equal(t, []string{"empty.png"}, plan.SkippedImages)
	require.Len(t, plan.Messages, 2)
	for _, m := range plan.Messages {
		require.LessOrEqual(t, EncodedPayloadBytes(m.Payload), HardMaxPayloadBytes)
	}
}

func TestWafFallbackStateAndProgressHelpers(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	st := NewWafFallbackStateWithOptions(5*time.Minute, func() time.Time { return now }, nil)

	// Official 403 must never degrade.
	official403 := &stubWafError{status: 403, contentType: "application/json", officialCode: "err.shared.denied"}
	require.True(t, IsOfficialBusiness403(official403))
	require.False(t, IsWafBlockSignal(official403))
	dec := st.RecordFailureDecision(CardModeCompact, official403)
	require.False(t, dec.Degraded)
	require.Equal(t, CardModeCompact, dec.NextMode)

	// HTML WAF 403 degrades compact -> display -> typing.
	waf403 := &stubWafError{status: 403, contentType: "text/html", bodyIsHTML: true}
	require.True(t, IsWafBlockSignal(waf403))
	dec1 := st.RecordFailureDecision(CardModeCompact, waf403)
	require.True(t, dec1.Degraded)
	require.Equal(t, CardModeDisplay, dec1.NextMode)
	require.Equal(t, "waf_403_compact", dec1.Reason)

	dec2 := st.RecordFailureDecision(CardModeDisplay, waf403)
	require.True(t, dec2.Degraded)
	require.Equal(t, CardModeTyping, dec2.NextMode)

	// Cooldown restores compact mode.
	now = now.Add(5 * time.Minute)
	require.Equal(t, CardModeCompact, st.Mode())

	// Progress frame fingerprint ignores timerText drift.
	f1 := ProgressFrameFingerprint(map[string]any{"state": "reasoning", "statusLabel": "检索中", "timerText": "10s"})
	f2 := ProgressFrameFingerprint(map[string]any{"state": "reasoning", "statusLabel": "检索中", "timerText": "2h"})
	f3 := ProgressFrameFingerprint(map[string]any{"state": "answering", "statusLabel": "生成中", "timerText": "2h"})
	require.Len(t, f1, 64)
	require.Equal(t, f1, f2)
	require.NotEqual(t, f1, f3)

	card := ProgressDisplayCardPayload(map[string]any{"title": "处理进度", "statusLabel": "检索中", "timerText": "10s"})
	require.Equal(t, 17, card["type"])
	require.Equal(t, "octo/v1", card["profile"])
}
