package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type selectedOriginal struct {
	ref  types.KnowledgeOriginalRef
	data []byte
}

func (*selectedOriginal) CanShowCandidates() bool          { return false }
func (*selectedOriginal) Revalidate(context.Context) error { return nil }
func (s *selectedOriginal) Read(_ context.Context, _ *types.Knowledge, _ int, dst io.Writer) (types.KnowledgeOriginalRef, error) {
	_, err := dst.Write(s.data)
	return s.ref, err
}

func TestOpenOriginalPrivateFrames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text    string
		private bool
	}{
		{"把汽车方案.pptx原件只私发给我", true},
		{"请把汽车方案.pptx仅私聊发我", true},
		{"这份 PPT 仅私聊发送", true},
		{"请将 Q1.xls 私聊发给我", true},
		{"请把 report.docx 私信给我", true},
		{"请将 README.md 私聊发给我", true},
		{"这个功能仅本人可见吗.", false},
		{"1.0 版本支持私聊吗", false},
		{"Pro. 仅本人可见", false},
		{"请分别咨询 ADM、魔方 Pro 和 Mixreach.", false},
		{"私信是什么意思？", false},
		{"请把原文件私信给我", true},
		{"please send deck.pptx to me privately", true},
		{"私信功能怎么用？", false},
		{"如何在知识库中设置文件权限？", false},
		{"把汽车方案原件发到本群", false},
		{"/stop", false},
	} {
		m := &im.IncomingMessage{Platform: Platform, ChatType: im.ChatTypeGroup, Content: tc.text, UserID: "user", Extra: map[string]string{"octo_original_payload": "{\"type\":1,\"content\":\"secret\"}", "octo_message_id": "123"}}
		m.ProtectPrivateOriginal(&im.ExecutionScope{OpenOriginals: "policy"})
		data, err := json.Marshal(m)
		require.NoError(t, err)
		var restored im.IncomingMessage
		require.NoError(t, json.Unmarshal(data, &restored))
		require.Equal(t, tc.private, restored.PrivateOriginalReply(), tc.text)
		payload, text := nativeReplyPayload(&restored, 2, "secret")
		if tc.private {
			require.Equal(t, "此请求仅限私聊，请到私聊查看或继续。", text)
			require.Equal(t, map[string]any{"type": 1, "content": "此请求仅限私聊，请到私聊查看或继续。"}, payload)
			require.ErrorIs(t, (&Adapter{}).SendGeneratedFile(context.Background(), &restored, "deck.pptx", []byte("secret"), ""), im.ErrScopeDenied)
		} else {
			require.Contains(t, text, "secret")
		}
	}
}

func TestOpenOriginalDeliveryRoundTrip(t *testing.T) {
	t.Parallel()
	const fileName = "汽车方案.pptx"
	for _, tc := range []struct {
		name, text, target string
		ack                bool
	}{
		{"thread", "请把汽车方案.pptx原件发到本子区", "group____2098355867442221056", true},
		{"group", "请把汽车方案.pptx原件发到本群", "group", true},
		{"direct", "把汽车方案原件发给我", "user", true},
		{"direct-public-only", "把汽车方案原件发给我", "", false},
		{"group-public-only", "把汽车方案原件发到本群", "", false},
		{"self", "把汽车方案原件只私发给我", "user", true},
		{"self-lost", "把汽车方案原件只私发给我", "user", false},
		{"direct-lost", "把汽车方案原件发给我", "user", false},
		{"peer", "把汽车方案原件发给@同事", "peer", true},
		{"missing-mention", "把汽车方案原件发给@同事", "", false},
		{"current", "把刚才查到的汽车方案原件发给我看看", "group____2098355867442221056", true},
		{"natural", "请把产品白皮书发一下", "group____2098355867442221056", true},
		{"short", "发下 Q1 报告原件", "group____2098355867442221056", true},
		{"spoof", "把汽车方案原件发送给@同事", "", false},
		{"spoof-span", "把汽车方案原件发给@同事", "", false},
		{"thread-to-parent", "请把汽车方案.pptx原件发到本群", "", false},
		{"mixed", "请把汽车方案.pptx原件发到本群", "", false},
		{"duplicate", "把汽车方案原件发到这里", "group____2098355867442221056", true},
		{"group-other", "请把汽车方案原件发到内部群[registered]", "registered", true},
		{"group-unavailable", "请把汽车方案原件发到内部群[unknown]", "", false},
		{"group-label", "请把汽车方案原件发到业务群", "", false},
		{"group-unverified", "请把汽车方案原件发到内部群[mixed]", "", false},
		{"group-subarea", "请把汽车方案原件发到内部群[registered____1]", "", false},
		{"group-lost", "请把汽车方案原件发到内部群[registered]", "", false},
		{"alias", "把汽车方案原件发到本群", "group", true},
		{"alias-reversed", "把汽车方案原件发到本群", "group", true},
		{"clean-name", "把汽车方案原件发到本群", "group", true},
		{"changed-knowledge", "把汽车方案原件发到这里", "", false},
		{"changed-resource", "把汽车方案原件发到这里", "", false},
		{"changed-revision", "把汽车方案原件发到这里", "", false},
		{"changed-hash", "把汽车方案原件发到这里", "", false},
		{"read-only", "查一下汽车方案.pptx，先不要发送", "", false},
		{"conflict", "把汽车方案只私发给我，发到内部群[registered]", "", false},
		{"lost-ack", "把汽车方案原件发到这里", "group____2098355867442221056", false},
		{"revoked", "把汽车方案原件发到这里", "", false},
		{"version", "把汽车方案原件发到这里", "", false},
		{"private-draft", "把汽车方案原件发到这里", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, msg, ctx, network := journalFixture(t)
			msg.Content = tc.text
			msg.MessageType = im.MessageTypeText
			delete(msg.Extra, im.OctoQuestionTextKey)
			if tc.name == "group-public-only" || tc.name == "group" || tc.name == "mixed" || tc.name == "clean-name" || strings.HasPrefix(tc.name, "alias") {
				msg.ChatID = "group"
				msg.Extra["octo_channel_type"] = "2"
				msg.Extra["octo_channel_id"] = "group"
				delete(msg.Extra, "octo_subarea_id")
			}
			if tc.name == "direct-public-only" || tc.name == "direct" || tc.name == "direct-lost" {
				msg.ChatType = im.ChatTypeDirect
				msg.ChatID = "user"
				msg.Extra["octo_channel_type"] = "1"
				msg.Extra["octo_channel_id"] = "user"
			}
			if tc.name == "peer" || tc.name == "spoof-span" {
				text := tc.text
				if tc.name == "spoof-span" {
					text = "本次只是提到了@同事"
				}
				payload, _ := json.Marshal(map[string]any{"type": 1, "content": text, "mention": wire.Mention{UIDs: []string{"peer"}, Entities: []wire.Entity{{UID: "peer", Offset: len(utf16.Encode([]rune(strings.TrimSuffix(text, "@同事")))), Length: 3}}}})
				msg.Extra["octo_original_payload"] = string(payload)
			}
			require.NoError(t, a.db.Exec("CREATE TABLE octo_open_knowledge_files(tenant_id INTEGER,policy_revision TEXT,knowledge_base_id TEXT,knowledge_id TEXT,name TEXT,resource_id TEXT,revision TEXT,sha256 TEXT)").Error)
			a.policy = func(_ context.Context, _ *im.IMChannel, m *im.IncomingMessage) (*im.ExecutionScope, error) {
				if m.ChatID == "unknown" || m.ChatID == "mixed" || (m.ChatID == "registered" && tc.name == "group-lost" && network.uploads > 0) {
					return nil, im.ErrScopeDenied
				}
				if tc.name == "mixed" || (m.UserID != "peer" && m.UserID != "user") {
					return nil, im.ErrScopeDenied
				}
				selected := "kb"
				if strings.HasSuffix(tc.name, "-public-only") {
					selected = "other"
				}
				return &im.ExecutionScope{KnowledgeBaseIDs: []string{"kb", "other"}, OriginalKnowledgeBaseIDs: []string{selected}, AllowOriginalDelivery: true, OpenOriginals: "policy", AccountID: "account"}, nil
			}
			original := &selectedOriginal{data: []byte("exact approved bytes")}
			sum := sha256.Sum256(original.data)
			hash := hex.EncodeToString(sum[:])
			original.ref = types.KnowledgeOriginalRef{TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", ResourceID: "resource", Kind: "original", PolicyRevision: "policy", SourceRevision: "v1", SHA256: hash, SourceSHA256: hash, Name: fileName, Size: int64(len(original.data))}
			if tc.name == "alias-reversed" {
				original.ref.Name = "汽车方案原件.pptx"
			}
			add := func(id, name string) {
				require.NoError(t, a.db.Exec("INSERT INTO octo_open_knowledge_files VALUES (1,'policy','kb',?,?,?, 'v1',?)", id, name, "resource", hash).Error)
			}
			add("doc", original.ref.Name)
			switch tc.name {
			case "duplicate", "alias-reversed":
				add("other", fileName)
			case "alias":
				add("other", "汽车方案原件.pptx")
			case "clean-name":
				add("other", "目录/汽车方案.pptx")
			}
			if tc.name == "private-draft" {
				original.ref.Kind = "project"
			}
			var actualTarget string
			var uploaded []byte
			network.ack = tc.ack
			a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/v1/bot/user/info") {
					require.Equal(t, "peer", r.URL.Query().Get("uid"))
					return fileResponse(200, map[string]string{"uid": "peer", "name": "同事"}), nil
				}
				if r.Method == http.MethodPut {
					data, e := io.ReadAll(r.Body)
					require.NoError(t, e)
					uploaded = data
				}
				if r.Method == http.MethodPost {
					data, e := io.ReadAll(r.Body)
					require.NoError(t, e)
					var body struct {
						Target  string         `json:"channel_id"`
						Payload map[string]any `json:"payload"`
					}
					require.NoError(t, json.Unmarshal(data, &body))
					actualTarget = body.Target
					if tc.name == "peer" || tc.name == "self" || tc.name == "self-lost" || tc.name == "group-other" {
						require.NotContains(t, body.Payload, "reply")
					}
					require.Equal(t, original.ref.Name, body.Payload["name"])
					r.Body = io.NopCloser(strings.NewReader(string(data)))
				}
				return network.RoundTrip(r)
			})
			p := octobusiness.Principal{TenantID: 1, AccountID: "account", ChannelID: a.channelID, UserID: msg.UserID, MessageID: msg.MessageID, MessageText: tc.text, KnowledgeBaseIDs: []string{"kb"}, AllowOriginalDelivery: true}
			p.Validate = func(context.Context) (octobusiness.Principal, error) { return p, nil }
			ctx = octobusiness.WithPrincipal(ctx, p)
			ctx = octobusiness.WithFileDeliverySink(ctx, func(context.Context, *octobusiness.ReportArtifact) error { return im.ErrScopeDenied }, func(context.Context) error { return nil })
			ctx = types.WithIMOriginals(ctx, "policy")
			ctx = types.WithKnowledgeOriginals(ctx, original)
			ctx = types.WithIMOriginalCheck(ctx, func(context.Context, string, string, string) (string, error) {
				if tc.name == "revoked" && uploaded != nil {
					return "", im.ErrScopeDenied
				}
				if tc.name == "version" {
					return "replacement", nil
				}
				return hash, nil
			})
			handle, _, err := types.OriginalCatalog(ctx).Select(ctx, 0, func(context.Context) (*types.Knowledge, error) {
				return &types.Knowledge{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb"}, nil
			})
			require.NoError(t, err)
			switch tc.name {
			case "changed-knowledge":
				original.ref.KnowledgeID = "different"
			case "changed-resource":
				original.ref.ResourceID = "different"
			case "changed-revision":
				original.ref.SourceRevision = "different"
			case "changed-hash":
				original.ref.SHA256 = "different"
			}
			for range 2 {
				result, err := a.DeliverKnowledgeOriginal(ctx, msg, handle)
				require.NoError(t, err)
				require.Equal(t, tc.ack, result.Accepted)
				if strings.HasPrefix(tc.name, "changed-") {
					require.Equal(t, "原件版本刚刚发生了更新，请重新获取后再发送。", result.Message)
				}
				if tc.name == "lost-ack" || tc.name == "self-lost" || tc.name == "direct-lost" {
					require.True(t, result.Uncertain)
					require.Equal(t, "原件投递结果待核对，未自动重发。", result.Message)
				} else if tc.ack {
					require.False(t, result.Uncertain)
					require.Equal(t, "平台已接受原件消息，尚未确认收件人下载。", result.Message)
				}
				if tc.target == "user" {
					msg.ProtectPrivateOriginal(&im.ExecutionScope{OpenOriginals: "policy"})
					if msg.ChatType == im.ChatTypeDirect {
						_, text := nativeReplyPayload(msg, 1, result.Message)
						require.Equal(t, result.Message, text)
					} else {
						_, text := nativeReplyPayload(msg, 5, result.Message)
						require.Equal(t, "此请求仅限私聊，请到私聊查看或继续。", text)
					}
				}
			}
			require.Equal(t, tc.target, actualTarget)
			if tc.target == "" {
				require.Zero(t, network.sends)
				if tc.name != "revoked" && tc.name != "group-lost" {
					require.Zero(t, network.uploads)
				}
				return
			}
			require.Equal(t, original.data, uploaded)
			require.Equal(t, 1, network.uploads)
			require.Equal(t, 1, network.sends)
			records := fileRecords(t, a, msg.MessageID)
			require.Len(t, records, 1)
			require.Equal(t, hash, records[0].ContentHash)
			if tc.ack {
				require.Equal(t, "sent", records[0].State)
				require.Equal(t, "123", records[0].PlatformMessageID)
			} else {
				require.Equal(t, "unknown", records[0].State)
			}
		})
	}
}

func TestResolveOriginalOrder(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"", "  ", "先不要发送", "只保存不发送", "发到内部群[]", "内部群[.",
		"内部群[..]", "内部群[bad@id]", "内部群[g]和内部群[h]", "发给@", "发给@甲和@乙", "发到本群，也发到本子区",
	} {
		_, ok := resolveOriginalOrder(text, false)
		require.False(t, ok, text)
	}
	current, ok := resolveOriginalOrder("把群公告原件发到这里", false)
	require.True(t, ok)
	require.Equal(t, originalOrder{}, current)
	for _, text := range []string{"只私发给我", "仅私发给我", "私发给我", "私信给我", "只发给我", "只发我", "单独发给我", "只私發給我", "to me privately"} {
		order, ok := resolveOriginalOrder("请把资料"+text, false)
		require.True(t, ok, text)
		require.Equal(t, originalOrder{direct: true}, order)
	}
	for _, text := range []string{"必须以附件", "只用附件", "仅以附件", "不要发链接", "不要取件链接"} {
		order, ok := resolveOriginalOrder("发下原件，"+text, false)
		require.True(t, ok, text)
		require.Equal(t, originalOrder{attachmentOnly: true}, order)
	}
}
