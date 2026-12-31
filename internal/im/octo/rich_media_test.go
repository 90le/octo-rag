package octo

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/stretchr/testify/require"
)

func makeMinimalPNG(w, h uint32) []byte {
	buf := make([]byte, 24)
	copy(buf[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	binary.BigEndian.PutUint32(buf[8:12], 13)
	copy(buf[12:16], []byte("IHDR"))
	binary.BigEndian.PutUint32(buf[16:20], w)
	binary.BigEndian.PutUint32(buf[20:24], h)
	return buf
}

func makeMinimalGIF(w, h uint16, version string) []byte {
	buf := make([]byte, 10)
	copy(buf[:6], []byte(version))
	binary.LittleEndian.PutUint16(buf[6:8], w)
	binary.LittleEndian.PutUint16(buf[8:10], h)
	return buf
}

func makeMinimalJPEG(w, h uint16, marker byte) []byte {
	// SOI + APP0 (length 16) + SOF0/SOF2 (length 11) + EOI
	var buf bytes.Buffer
	buf.Write([]byte{0xff, 0xd8})
	// APP0 segment with 4 bytes payload (length = 6)
	buf.Write([]byte{0xff, 0xe0, 0x00, 0x06, 'J', 'F', 'I', 'F'})
	// SOF segment: 0xff, marker, len(2)=11, precision(1)=8, height(2), width(2), comps(1)=3, padding(3)
	sof := []byte{0xff, marker, 0x00, 0x0b, 0x08, byte(h >> 8), byte(h), byte(w >> 8), byte(w), 0x03, 0, 0, 0}
	buf.Write(sof)
	buf.Write([]byte{0xff, 0xd9})
	return buf.Bytes()
}

func makeMinimalWebPVP8(w, h uint16) []byte {
	buf := make([]byte, 30)
	copy(buf[0:4], "RIFF")
	copy(buf[8:12], "WEBP")
	copy(buf[12:16], "VP8 ")
	buf[23], buf[24], buf[25] = 0x9d, 0x01, 0x2a
	binary.LittleEndian.PutUint16(buf[26:28], w)
	binary.LittleEndian.PutUint16(buf[28:30], h)
	return buf
}

func makeMinimalWebPVP8L(w, h uint32) []byte {
	buf := make([]byte, 25)
	copy(buf[0:4], "RIFF")
	copy(buf[8:12], "WEBP")
	copy(buf[12:16], "VP8L")
	buf[20] = 0x2f
	bits := ((w - 1) & 0x3fff) | (((h - 1) & 0x3fff) << 14)
	binary.LittleEndian.PutUint32(buf[21:25], bits)
	return buf
}

func makeMinimalWebPVP8X(w, h uint32) []byte {
	buf := make([]byte, 30)
	copy(buf[0:4], "RIFF")
	copy(buf[8:12], "WEBP")
	copy(buf[12:16], "VP8X")
	wm := w - 1
	hm := h - 1
	buf[24], buf[25], buf[26] = byte(wm), byte(wm>>8), byte(wm>>16)
	buf[27], buf[28], buf[29] = byte(hm), byte(hm>>8), byte(hm>>16)
	return buf
}

func TestImageDimensionsParsers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		data   []byte
		wantW  int
		wantH  int
		wantFm string
		wantOK bool
	}{
		{"png", makeMinimalPNG(1920, 1080), 1920, 1080, "png", true},
		{"gif87a", makeMinimalGIF(320, 240, "GIF87a"), 320, 240, "gif", true},
		{"gif89a", makeMinimalGIF(640, 480, "GIF89a"), 640, 480, "gif", true},
		{"jpeg_sof0", makeMinimalJPEG(800, 600, 0xc0), 800, 600, "jpeg", true},
		{"jpeg_sof2_progressive", makeMinimalJPEG(1024, 768, 0xc2), 1024, 768, "jpeg", true},
		{"webp_vp8", makeMinimalWebPVP8(1280, 720), 1280, 720, "webp", true},
		{"webp_vp8l", makeMinimalWebPVP8L(512, 256), 512, 256, "webp", true},
		{"webp_vp8x", makeMinimalWebPVP8X(4096, 2160), 4096, 2160, "webp", true},
		{"png_zero_dim", makeMinimalPNG(0, 100), 0, 0, "", false},
		{"truncated_png", makeMinimalPNG(10, 10)[:18], 0, 0, "", false},
		{"corrupt_jpeg_bad_len", []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x01, 0x00}, 0, 0, "", false},
		{"plain_text", []byte("hello world not an image"), 0, 0, "", false},
		{"empty", nil, 0, 0, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, h, fm, ok := imageDimensions(tc.data)
			require.Equal(t, tc.wantOK, ok)
			require.Equal(t, tc.wantW, w)
			require.Equal(t, tc.wantH, h)
			require.Equal(t, tc.wantFm, fm)
		})
	}
}

func TestBuildRichTextPayloadAndComposePlanBudget(t *testing.T) {
	t.Parallel()
	in := &im.IncomingMessage{
		Platform: Platform,
		UserID:   "u1",
		UserName: "Alice",
		Extra: map[string]string{
			"octo_message_id":       "2098355867442221056",
			"octo_channel_id":       "group123",
			"octo_channel_type":     "2",
			"octo_original_payload": `{"type":1,"content":"请生成图表"}`,
		},
	}
	imgs := []richMediaImage{
		{URL: "https://cdn.deepminer.com.cn/charts/1.png", Name: "1.png", Size: 1024, Width: 800, Height: 600},
		{URL: "charts/2.jpg", Name: "2.jpg", Size: 2048, Width: 640, Height: 480},
	}

	payload, plain, err := buildRichTextPayload(in, 2, "结果如下：", imgs, true)
	require.NoError(t, err)
	require.Equal(t, 14, payload["type"])
	require.Contains(t, plain, "@Alice 结果如下：")
	require.Contains(t, plain, "[图片]")
	require.LessOrEqual(t, encodedPayloadBytes(payload), octoHardMaxPayloadBytes)

	// Reject untrusted CDN image URLs.
	_, _, err = buildRichTextPayload(in, 2, "hi", []richMediaImage{{URL: "https://evil.example.com/a.png"}}, false)
	require.ErrorIs(t, err, errRichMediaInvalidImage)

	// Reject > 4 images in a single buildRichTextPayload call.
	five := make([]richMediaImage, 5)
	for i := range five {
		five[i] = richMediaImage{URL: "https://cdn.deepminer.com.cn/f/img.png", Name: "img.png", Size: 100}
	}
	_, _, err = buildRichTextPayload(in, 2, "hi", five, false)
	require.ErrorIs(t, err, errRichMediaTooManyImages)

	// composeRichMediaPlan splits long text + 6 images + skips untrusted image,
	// with EVERY emitted payload strictly <= 9 KiB and <= 4 images.
	longText := strings.Repeat("这是很长的一段分析说明用于验证分段预算。", 260)
	mixed := append(five,
		richMediaImage{URL: "https://cdn.deepminer.com.cn/f/6.png", Name: "6.png", Size: 100, Width: 400, Height: 300},
		richMediaImage{URL: "https://untrusted.example.org/x.png", Name: "bad.png", Size: 100},
	)
	plan := composeRichMediaPlan(in, 2, longText, mixed, true)
	require.Equal(t, []string{"bad.png"}, plan.SkippedImages)
	require.GreaterOrEqual(t, len(plan.Messages), 3)
	totalImages := 0
	for i, m := range plan.Messages {
		raw, err := json.Marshal(m.Payload)
		require.NoError(t, err)
		require.LessOrEqual(t, len(raw), octoHardMaxPayloadBytes, "message %d exceeded 9 KiB", i)
		require.LessOrEqual(t, m.ImageCount, maxRichTextImages)
		totalImages += m.ImageCount
		if i == 0 {
			require.Contains(t, m.Payload, "mention")
		} else {
			require.NotContains(t, m.Payload, "mention")
		}
	}
	require.Equal(t, 6, totalImages)
}

func TestSendGeneratedFileUsesNativeType2ForValidImagesAndFallsBackToType8(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		fileName   string
		data       []byte
		mime       string
		wantType   int
		wantWidth  int
		wantHeight int
	}{
		{"valid_png", "chart.png", makeMinimalPNG(800, 600), "image/png", 2, 800, 600},
		{"valid_webp", "diagram.webp", makeMinimalWebPVP8L(512, 384), "image/webp", 2, 512, 384},
		{"corrupt_png_falls_back", "broken.png", []byte("not-actually-a-png"), "image/png", 8, 0, 0},
		{"mismatched_ext_falls_back", "spoofed.txt", makeMinimalPNG(100, 100), "text/plain", 8, 0, 0},
		{"non_image_file", "report.html", []byte("<h1>Hi</h1>"), "text/html", 8, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, msg := generatedFileFixture(t)
			var sentType, sentWidth, sentHeight int
			a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/api/v1/bot/upload/presigned":
					return fileResponse(200, map[string]any{"data": filePresignFixture(len(tc.data))}), nil
				case r.Method == http.MethodPut:
					return fileResponse(200, nil), nil
				case r.URL.Path == "/api/v1/bot/sendMessage":
					var body struct {
						Payload struct {
							Type   int `json:"type"`
							Width  int `json:"width"`
							Height int `json:"height"`
						} `json:"payload"`
					}
					require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					sentType = body.Payload.Type
					sentWidth = body.Payload.Width
					sentHeight = body.Payload.Height
					return fileResponse(200, map[string]any{"message_id": "2098355867442221099"}), nil
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					return fileResponse(500, nil), nil
				}
			})
			require.NoError(t, a.SendGeneratedFile(context.Background(), msg, tc.fileName, tc.data, tc.mime))
			require.Equal(t, tc.wantType, sentType)
			require.Equal(t, tc.wantWidth, sentWidth)
			require.Equal(t, tc.wantHeight, sentHeight)
		})
	}
}

func TestBuildOutboundArtifactPayloadOversizedImageFallsBackToType8(t *testing.T) {
	t.Parallel()
	oversized := make([]byte, maxInlineImageBytes+1)
	copy(oversized, makeMinimalPNG(1024, 768))
	payload := buildOutboundArtifactPayload(nil, testCDNURL, "huge.png", oversized)
	require.Equal(t, 8, payload["type"])
	require.NotContains(t, payload, "width")
	require.NotContains(t, payload, "height")
}

func TestQuotedType14PreservesAllFourInlineImages(t *testing.T) {
	t.Parallel()
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	raw := &wire.Message{
		ID: "9001", Sender: "user1", Channel: "group1", ChannelType: 2,
		Payload: json.RawMessage(`{
			"type": 1,
			"content": "@bot 对比这四张图",
			"mention": {"uids": ["bot"], "entities": [{"uid": "bot", "offset": 0, "length": 4}]},
			"reply": {
				"message_id": "8999",
				"from_uid": "user2",
				"payload": {
					"type": 14,
					"content": [
						{"type": "text", "text": "四张产品图"},
						{"type": "image", "url": "https://cdn.deepminer.com.cn/f/1.png", "name": "1.png", "size": 101},
						{"type": "image", "url": "files/2.png", "name": "2.png", "size": 202},
						{"type": "image", "url": "files/3.jpg", "name": "3.jpg", "size": 303},
						{"type": "image", "url": "files/4.webp", "name": "4.webp", "size": 404}
					]
				}
			}
		}`),
	}
	msg, err := a.Normalize(raw)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.NotNil(t, msg.Quote)
	require.Equal(t, "image", msg.Quote.NonTextType)
	require.Equal(t, "https://cdn.deepminer.com.cn/f/1.png", msg.Quote.FileKey)
	require.Equal(t, "1.png", msg.Quote.FileName)
	require.Len(t, msg.Quote.Attachments, 4)
	require.Equal(t, "https://cdn.deepminer.com.cn/f/1.png", msg.Quote.Attachments[0].FileKey)
	require.Equal(t, "https://cdn.deepminer.com.cn/files/2.png", msg.Quote.Attachments[1].FileKey)
	require.Equal(t, "https://cdn.deepminer.com.cn/files/3.jpg", msg.Quote.Attachments[2].FileKey)
	require.Equal(t, "https://cdn.deepminer.com.cn/files/4.webp", msg.Quote.Attachments[3].FileKey)
}

func TestRecipientUIDType14Handling(t *testing.T) {
	t.Parallel()
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.profileCache = map[string]cachedOctoProfile{}
	a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/bot/user/info") {
			return fileResponse(200, map[string]any{"uid": "peer1", "name": "张三"}), nil
		}
		return fileResponse(404, nil), nil
	})

	// Type 14 with explicit server plain text -> accepted.
	withPlain := &im.IncomingMessage{
		UserID: "sender1",
		Extra: map[string]string{
			"octo_original_payload": `{"type":14,"plain":"请发给@张三","content":[{"type":"text","text":"请发给@张三"}],"mention":{"uids":["peer1"],"entities":[{"uid":"peer1","offset":3,"length":3}]}}`,
		},
	}
	require.Equal(t, "peer1", a.recipientUID(context.Background(), withPlain, "@张三"))

	// Type 14 text-only without plain -> accepted.
	textOnly := &im.IncomingMessage{
		UserID: "sender1",
		Extra: map[string]string{
			"octo_original_payload": `{"type":14,"content":[{"type":"text","text":"请发给@张三"}],"mention":{"uids":["peer1"],"entities":[{"uid":"peer1","offset":3,"length":3}]}}`,
		},
	}
	require.Equal(t, "peer1", a.recipientUID(context.Background(), textOnly, "@张三"))

	// Type 14 with image block and NO server plain -> fails closed because
	// synthetic "[图片]" placeholders cannot guarantee UTF-16 offset alignment.
	imageNoPlain := &im.IncomingMessage{
		UserID: "sender1",
		Extra: map[string]string{
			"octo_original_payload": `{"type":14,"content":[{"type":"image","url":"files/a.png"},{"type":"text","text":"请发给@张三"}],"mention":{"uids":["peer1"],"entities":[{"uid":"peer1","offset":7,"length":3}]}}`,
		},
	}
	require.Equal(t, "", a.recipientUID(context.Background(), imageNoPlain, "@张三"))
}
