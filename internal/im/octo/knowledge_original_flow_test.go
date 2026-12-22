package octo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sync/atomic"
	"testing"

	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const sourceDeckName = "汽车方案.pptx"

// The data source is synthetic. The IM message, policy, tool registry, receipt
// journal and adapter are the same ones used by the normal channel.
type originalSourceFixture struct {
	interfaces.KnowledgeService
	db   *gorm.DB
	data []byte
	file string
}

func (f *originalSourceFixture) GetKnowledgeFile(_ context.Context, id string) (io.ReadCloser, string, error) {
	if id != "deck" {
		return nil, "", fmt.Errorf("invalid fixture id")
	}
	if f.file != "" {
		file, err := os.Open(f.file)
		return file, sourceDeckName, err
	}
	return io.NopCloser(bytes.NewReader(f.data)), sourceDeckName, nil
}

func (f *originalSourceFixture) GetKnowledgeByIDOnly(ctx context.Context, id string) (*types.Knowledge, error) {
	var k types.Knowledge
	err := f.db.WithContext(ctx).Where("id=? AND tenant_id=1", id).Take(&k).Error
	return &k, err
}

func (f *originalSourceFixture) GetKnowledgeByID(ctx context.Context, id string) (*types.Knowledge, error) {
	return f.GetKnowledgeByIDOnly(ctx, id)
}

func (f *originalSourceFixture) ListPagedKnowledgeByKnowledgeBaseID(ctx context.Context, kb string, _ *types.Pagination, _ types.KnowledgeListFilter) (*types.PageResult, error) {
	if kb != "kb" {
		return nil, fmt.Errorf("unexpected scope")
	}
	k, err := f.GetKnowledgeByIDOnly(ctx, "deck")
	if err != nil {
		return nil, err
	}
	return &types.PageResult{Total: 1, Data: []*types.Knowledge{k}}, nil
}

type originalEntryModel struct {
	*teamModel
	calls    atomic.Int32
	selected atomic.Bool
}

func (m *originalEntryModel) ChatStream(_ context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	response := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, Content: "核验结束。", FinishReason: "stop"}
	var tool, args string
	switch m.calls.Add(1) {
	case 1:
		tool = "list_documents"
		args = `{"knowledge_base_id":"kb","keyword":"汽车方案","original":{}}`
	case 2:
		for _, msg := range msgs {
			if msg.Role != "tool" {
				continue
			}
			ref := regexp.MustCompile(`original://[a-f0-9-]{36}`).FindString(msg.Content)
			if ref != "" {
				m.selected.Store(true)
				tool = "deliver_artifact"
				args = fmt.Sprintf(`{"selection":%q}`, ref)
				break
			}
		}
	}
	if tool != "" {
		found := false
		for _, def := range opts.Tools {
			if def.Function.Name == tool {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("missing original tool %s", tool)
		}
		response.Content = ""
		response.FinishReason = "tool_calls"
		response.ToolCalls = []types.LLMToolCall{{ID: "probe-" + tool, Type: "function", Function: types.FunctionCall{Name: tool, Arguments: args}}}
	}
	out := make(chan types.StreamResponse, 1)
	out <- response
	close(out)
	return out, nil
}

func seedOriginalRelease(t *testing.T, b *teamBot, docs *originalSourceFixture) {
	t.Helper()
	db := b.adapter.db
	docs.db = db
	token := utils.EncPrefix + "fixture"
	require.NoError(t, db.Exec("UPDATE octo_connections SET token=? WHERE account_id='account' AND tenant_id=1", token).Error)
	b.adapter.policy = runtimePolicy(db, b.adapter, "channel", 1, "account", token)
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 1, ID: "agent", Name: "Test", Config: types.CustomAgentConfig{KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}}).Error)
	const handle = "AbCdEfGhIjKlMnOpQrStUv"
	hash := sha256.New()
	reader, _, err := docs.GetKnowledgeFile(b.ctx, "deck")
	require.NoError(t, err)
	size, err := io.Copy(hash, reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	require.NoError(t, db.Create(&types.StoredResource{ID: "source", Handle: handle, Size: size, TenantID: 1, Kind: "file", OriginalName: sourceDeckName, PhysicalPath: "local://deck", LocationHash: "fixture", ContentHash: hex.EncodeToString(hash.Sum(nil))}).Error)
	require.NoError(t, db.Create(&types.ResourceBinding{TenantID: 1, ResourceID: "source", OwnerID: "deck", OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile}).Error)
	require.NoError(t, db.Exec("INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,file_path,file_size,updated_at) VALUES ('deck',1,'kb',?,'file','fixture','completed','enabled',?,?,?,CURRENT_TIMESTAMP)", sourceDeckName, sourceDeckName, types.BuildResourcePath(handle), size).Error)
	store := oi.NewStore(db)
	input := oi.OpenKnowledgeConfig{KnowledgeBaseIDs: []string{"kb"}, ConfirmFullFiles: true, Channels: []oi.OpenChannel{{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"user", "peer"}, ScopeIDs: []string{"scope"}, AllowOriginalDelivery: true}}}
	preview, err := store.OpenConfiguration(b.ctx, 1, &input, false, docs)
	require.NoError(t, err)
	input.PreviewToken = preview.PreviewToken
	_, err = store.OpenConfiguration(b.ctx, 1, &input, true, docs)
	require.NoError(t, err)
}

func TestOriginalDeliveryFromNativeQuestion(t *testing.T) {
	for _, tc := range []struct {
		question string
		want     int32
	}{
		{"请把汽车方案.pptx原件发到本群", 1},
		{"查一下汽车方案.pptx，先不要发送", 0},
	} {
		t.Run(tc.question, func(t *testing.T) {
			files := filesvc.NewLocalFileService(t.TempDir(), "")
			docs := &originalSourceFixture{data: []byte("synthetic-original-payload")}
			model := &originalEntryModel{teamModel: &teamModel{}}
			b := newTeamBot(t, teamScenario{mode: "off", originals: true, chatOverride: model, index: &historyGateIndex{}, documents: docs, files: files})
			b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
			seedOriginalRelease(t, b, docs)
			var uploads atomic.Int32
			b.adapter.api.http.Transport = fileRoundTripper(func(req *http.Request) (*http.Response, error) {
				switch {
				case req.URL.Path == "/v1/bot/upload/presigned":
					if req.URL.Query().Get("filename") != sourceDeckName {
						return nil, fmt.Errorf("wrong original name")
					}
					return fileResponse(200, map[string]any{"data": filePresignFixture(len(docs.data))}), nil
				case req.Method == http.MethodPut && req.URL.String() == testCOSURL:
					payload, err := io.ReadAll(req.Body)
					if err != nil || !bytes.Equal(payload, docs.data) {
						return nil, fmt.Errorf("unexpected bytes")
					}
					uploads.Add(1)
					return fileResponse(200, nil), nil
				default:
					return b.platform.RoundTrip(req)
				}
			})
			b.input("401", "user", tc.question, true)
			b.await("inbox and native release", func() bool {
				_, done := b.finished.Load("octo:bot:401")
				return done && b.inputState("401") == "delivered"
			})
			require.True(t, model.selected.Load(), "the model must receive a live selection via the registered tool")
			require.Equal(t, tc.want, uploads.Load())
			var messages int32
			for _, frame := range b.platform.snapshot() {
				if frame.Payload.Type == 8 {
					messages++
					require.Equal(t, "group", frame.Channel)
					require.Equal(t, "401", frame.Payload.Reply.ID)
				}
				require.NotContains(t, frame.Payload.Content, "original://")
			}
			require.Equal(t, tc.want, messages)
		})
	}
}

type originalNoToolModel struct {
	*teamModel
	called atomic.Bool
}

func (m *originalNoToolModel) ChatStream(context.Context, []chat.Message, *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.called.Store(true)
	out := make(chan types.StreamResponse, 1)
	out <- types.StreamResponse{
		ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop",
		Content: "汽车方案.pptx original://test confidential-output https://private.invalid/item",
	}
	close(out)
	return out, nil
}

// A model that disregards the private-only instruction must not leak the
// source, its identity or its handle in a reply, progress frame or quote.
func TestOriginalPrivateRequestWithoutTool(t *testing.T) {
	for _, question := range []string{"请把汽车方案.pptx原件只私发给我", "请把汽车方案.pptx仅私聊发我", "这份 PPT 仅私聊发送", "请将 Q1.xls 私聊发给我"} {
		t.Run(question, func(t *testing.T) { testPrivateNoTool(t, question) })
	}
}

func testPrivateNoTool(t *testing.T, question string) {
	t.Helper()
	files := filesvc.NewLocalFileService(t.TempDir(), "")
	docs := &originalSourceFixture{data: []byte("private-content")}
	model := &originalNoToolModel{teamModel: &teamModel{}}
	b := newTeamBot(t, teamScenario{mode: "off", originals: true, cards: true, chatOverride: model, index: &historyGateIndex{}, documents: docs, files: files})
	b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
	seedOriginalRelease(t, b, docs)
	var visible, forbidden atomic.Int32
	b.adapter.api.http.Transport = fileRoundTripper(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/v1/bot/upload/presigned":
			forbidden.Add(1)
			return fileResponse(403, nil), nil
		case "/v1/bot/sendMessage", "/v1/bot/message/edit":
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			_ = req.Body.Close()
			req.Body = io.NopCloser(bytes.NewReader(body))
			visible.Add(1)
			var normalized any
			if err = json.Unmarshal(body, &normalized); err != nil {
				return nil, err
			}
			canonical, err := json.Marshal(normalized)
			if err != nil {
				return nil, err
			}
			for _, marker := range []string{"汽车方案", "pptx", "original://", "confidential-output", "private.invalid", "private-content", "Q1.xls", "仅私聊发送"} {
				if bytes.Contains(canonical, []byte(marker)) {
					forbidden.Add(1)
				}
			}
		}
		return b.platform.RoundTrip(req)
	})
	b.input("402", "user", question, true)
	b.await("private-only request resolved", func() bool { return b.inputState("402") == "delivered" })
	require.True(t, model.called.Load(), "the ordinary entry model must decide the action")
	require.Positive(t, visible.Load())
	require.Zero(t, forbidden.Load())
}
