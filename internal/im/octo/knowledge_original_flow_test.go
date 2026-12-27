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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/octobusiness"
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

type fastPathDocSeed struct {
	id       string
	title    string
	fileName string
	fileType string
	handle   string
	data     []byte
}

type fastPathSourceFixture struct {
	interfaces.KnowledgeService
	db    *gorm.DB
	docs  map[string]fastPathDocSeed
	calls atomic.Int32
}

func (f *fastPathSourceFixture) GetKnowledgeFile(_ context.Context, id string) (io.ReadCloser, string, error) {
	doc, ok := f.docs[id]
	if !ok {
		return nil, "", fmt.Errorf("unknown doc %s", id)
	}
	return io.NopCloser(bytes.NewReader(doc.data)), doc.fileName, nil
}

func (f *fastPathSourceFixture) GetKnowledgeByIDOnly(ctx context.Context, id string) (*types.Knowledge, error) {
	var k types.Knowledge
	err := f.db.WithContext(ctx).Where("id=? AND tenant_id=1", id).Take(&k).Error
	return &k, err
}

func (f *fastPathSourceFixture) GetKnowledgeByID(ctx context.Context, id string) (*types.Knowledge, error) {
	return f.GetKnowledgeByIDOnly(ctx, id)
}

func (f *fastPathSourceFixture) ListPagedKnowledgeByKnowledgeBaseID(ctx context.Context, kb string, p *types.Pagination, filter types.KnowledgeListFilter) (*types.PageResult, error) {
	f.calls.Add(1)
	if kb != "kb" {
		return nil, fmt.Errorf("unexpected scope")
	}
	rows, total, err := repository.NewKnowledgeRepository(f.db).ListPagedKnowledgeByKnowledgeBaseID(ctx, 1, kb, p, filter)
	return &types.PageResult{Total: total, Data: rows}, err
}

type fastPathOriginalModel struct {
	*teamModel
	t              *testing.T
	keyword        string
	expectMissing  bool
	mu             sync.Mutex
	rounds         int
	toolSequence   []string
	deliveredCount int
	sawFastPrompt  bool
}

func (m *fastPathOriginalModel) ChatStream(_ context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rounds++
	round := m.rounds

	if len(msgs) > 0 && msgs[0].Role == "system" && strings.Contains(msgs[0].Content, "Knowledge-base original delivery:") {
		m.sawFastPrompt = true
	}

	hasTool := func(name string) bool {
		for _, def := range opts.Tools {
			if def.Function.Name == name {
				return true
			}
		}
		return false
	}

	resp := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Content: "未找到该知识库原件，未重新生成或发送文件。"}
	var tool, args string
	switch round {
	case 1:
		require.True(m.t, hasTool("list_documents"))
		require.True(m.t, hasTool("deliver_artifact"))
		tool = "list_documents"
		args = fmt.Sprintf(`{"knowledge_base_id":"kb","keyword":%q,"original":{}}`, m.keyword)
	case 2:
		var lastTool string
		for _, msg := range slices.Backward(msgs) {
			if msg.Role == "tool" {
				lastTool = msg.Content
				break
			}
		}
		if m.expectMissing {
			require.Contains(m.t, lastTool, `"status":"unavailable"`)
		} else {
			require.Contains(m.t, lastTool, `"status":"located"`)
			ref := regexp.MustCompile(`original://[a-f0-9-]{36}`).FindString(lastTool)
			require.NotEmpty(m.t, ref, "first list_documents call must resolve %q to original:// handle, got %s", m.keyword, lastTool)
			tool = "deliver_artifact"
			args = fmt.Sprintf(`{"selection":%q}`, ref)
		}
	case 3:
		if !m.expectMissing {
			var lastTool string
			for _, msg := range slices.Backward(msgs) {
				if msg.Role == "tool" {
					lastTool = msg.Content
					break
				}
			}
			require.Contains(m.t, lastTool, `"accepted":true`)
			m.deliveredCount++
			resp.Content = "原件已发送，请查收。"
		}
	}

	if tool != "" {
		m.toolSequence = append(m.toolSequence, tool)
		resp.Content = ""
		resp.FinishReason = "tool_calls"
		resp.ToolCalls = []types.LLMToolCall{{
			ID:       fmt.Sprintf("fast-%d-%s", round, tool),
			Type:     "function",
			Function: types.FunctionCall{Name: tool, Arguments: args},
		}}
	}
	out := make(chan types.StreamResponse, 1)
	out <- resp
	close(out)
	return out, nil
}

func seedFastPathRelease(t *testing.T, b *teamBot, docs *fastPathSourceFixture, seeds []fastPathDocSeed) {
	t.Helper()
	db := b.adapter.db
	docs.db = db
	token := utils.EncPrefix + "fixture"
	require.NoError(t, db.Exec("UPDATE octo_connections SET token=?, verified_identity=? WHERE account_id='account' AND tenant_id=1",
		token, `{"bot_uid":"bot","owner_uid":"user"}`).Error)
	var ch im.IMChannel
	require.NoError(t, db.Where("id = ? AND tenant_id = ?", "channel", 1).First(&ch).Error)
	cfg, err := im.ParseCredentials(ch.Credentials)
	require.NoError(t, err)
	cfg["dm_access_mode"] = "creator_and_friends"
	updatedCreds, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, db.Model(&im.IMChannel{}).Where("id = ? AND tenant_id = ?", "channel", 1).Update("credentials", im.Credentials(updatedCreds)).Error)
	require.NoError(t, db.Where("id = ? AND tenant_id = ?", "channel", 1).First(&ch).Error)
	b.bridge.StopChannel("channel")
	require.NoError(t, b.bridge.StartChannel(&ch))
	b.adapter.policy = runtimePolicy(db, b.adapter, "channel", 1, "account", token)
	require.NoError(t, db.Create(&types.CustomAgent{
		TenantID: 1, ID: "agent", Name: "Test",
		Config: types.CustomAgentConfig{KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}},
	}).Error)

	for _, seed := range seeds {
		docs.docs[seed.id] = seed
		sum := sha256.Sum256(seed.data)
		hashHex := hex.EncodeToString(sum[:])
		require.NoError(t, db.Create(&types.StoredResource{
			ID: "res-" + seed.id, Handle: seed.handle, Size: int64(len(seed.data)), TenantID: 1,
			Kind: "file", OriginalName: seed.fileName, PhysicalPath: "local://" + seed.id,
			LocationHash: "fixture-" + seed.id, ContentHash: hashHex,
		}).Error)
		require.NoError(t, db.Create(&types.ResourceBinding{
			TenantID: 1, ResourceID: "res-" + seed.id, OwnerID: seed.id,
			OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile,
		}).Error)
		require.NoError(t, db.Exec(
			`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,file_type,file_path,file_size,updated_at)
			 VALUES (?,1,'kb',?,'file','fixture','completed','enabled',?,?,?,?,CURRENT_TIMESTAMP)`,
			seed.id, seed.title, seed.fileName, seed.fileType, types.BuildResourcePath(seed.handle), len(seed.data),
		).Error)
	}

	store := oi.NewStore(db)
	input := oi.OpenKnowledgeConfig{
		KnowledgeBaseIDs: []string{"kb"},
		ConfirmFullFiles: true,
		Channels: []oi.OpenChannel{{
			ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot",
			EmployeeUIDs: []string{"user", "peer"}, ScopeIDs: []string{"scope"}, Private: true, AllowOriginalDelivery: true,
		}},
	}
	preview, err := store.OpenConfiguration(b.ctx, 1, &input, false, docs)
	require.NoError(t, err)
	input.PreviewToken = preview.PreviewToken
	_, err = store.OpenConfiguration(b.ctx, 1, &input, true, docs)
	require.NoError(t, err)
}

type promptCaptureModel struct {
	onSystem func(string)
}

func (m *promptCaptureModel) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return &types.ChatResponse{Content: "ok"}, nil
}

func (m *promptCaptureModel) ChatStream(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	if len(msgs) > 0 && msgs[0].Role == "system" && m.onSystem != nil {
		m.onSystem(msgs[0].Content)
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "done", Done: true, FinishReason: "stop"}
	close(ch)
	return ch, nil
}

func (m *promptCaptureModel) GetModelName() string { return "capture-model" }
func (m *promptCaptureModel) GetModelID() string   { return "capture-model" }

type fastPathCatalogReaderStub struct {
	canShow bool
	revoked bool
}

func (s *fastPathCatalogReaderStub) CanShowCandidates() bool { return s.canShow }
func (s *fastPathCatalogReaderStub) Revalidate(context.Context) error {
	if s.revoked {
		return fmt.Errorf("revoked")
	}
	return nil
}

func (s *fastPathCatalogReaderStub) Read(_ context.Context, k *types.Knowledge, index int, w io.Writer) (types.KnowledgeOriginalRef, error) {
	data := []byte("payload-" + k.ID)
	n, err := w.Write(data)
	sum := sha256.Sum256(data)
	return types.KnowledgeOriginalRef{
		TenantID: k.TenantID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID,
		Name: k.FileName, Kind: "original", SHA256: hex.EncodeToString(sum[:]),
		Size: int64(n), ImageIndex: index,
	}, err
}

func TestKBOriginalDeliveryFastPathWithinFiveSteps(t *testing.T) {
	seeds := []fastPathDocSeed{
		{
			id: "doc-pdf", title: "产品标准介绍", fileName: "产品标准介绍.pdf", fileType: "pdf",
			handle: "PdfHandle0123456789abc", data: []byte("synthetic-pdf-original-bytes"),
		},
		{
			id: "doc-docx", title: "产品标准介绍", fileName: "产品标准介绍.docx", fileType: "docx",
			handle: "DocxHandle123456789abc", data: []byte("synthetic-docx-distractor-bytes"),
		},
		{
			id: "doc-xlsx", title: "维度说明.xlsx", fileName: "维度说明.xlsx", fileType: "xlsx",
			handle: "XlsxHandle123456789abc", data: []byte("synthetic-xlsx-original-bytes"),
		},
	}

	t.Run("authorized_fast_path_delivery_within_5_steps", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			question string
			keyword  string
			wantSeed fastPathDocSeed
		}{
			{
				name:     "pdf_with_brackets_and_extension_fallback",
				question: "把《产品标准介绍.pdf》原件发给我",
				keyword:  "《产品标准介绍.pdf》",
				wantSeed: seeds[0],
			},
			{
				name:     "xlsx_with_brackets_and_short_verb",
				question: "把《维度说明.xlsx》原件发我",
				keyword:  "《维度说明.xlsx》",
				wantSeed: seeds[2],
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				files := filesvc.NewLocalFileService(t.TempDir(), "")
				docs := &fastPathSourceFixture{docs: map[string]fastPathDocSeed{}}
				model := &fastPathOriginalModel{teamModel: &teamModel{}, t: t, keyword: tc.keyword}
				b := newTeamBot(t, teamScenario{
					mode: "off", originals: true, chatOverride: model,
					index: &historyGateIndex{}, documents: docs, files: files,
				})
				b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
				b.channel = "user"
				b.kind = 1
				seedFastPathRelease(t, b, docs, seeds)

				var uploads atomic.Int32
				b.adapter.api.http.Transport = fileRoundTripper(func(req *http.Request) (*http.Response, error) {
					switch {
					case req.URL.Path == "/v1/bot/user/info":
						return fileResponse(200, map[string]string{"uid": "user", "name": "user"}), nil
					case req.URL.Path == "/api/v1/bot/messages/sync":
						return fileResponse(200, map[string]any{"start_message_seq": 0, "end_message_seq": 0, "messages": []any{}}), nil
					case req.URL.Path == "/v1/bot/upload/presigned":
						if req.URL.Query().Get("filename") != tc.wantSeed.fileName {
							return nil, fmt.Errorf("unexpected filename %q", req.URL.Query().Get("filename"))
						}
						return fileResponse(200, map[string]any{"data": filePresignFixture(len(tc.wantSeed.data))}), nil
					case req.Method == http.MethodPut && req.URL.String() == testCOSURL:
						payload, err := io.ReadAll(req.Body)
						if err != nil || !bytes.Equal(payload, tc.wantSeed.data) {
							return nil, fmt.Errorf("unexpected payload bytes")
						}
						uploads.Add(1)
						return fileResponse(200, nil), nil
					default:
						return b.platform.RoundTrip(req)
					}
				})

				b.input("501", "user", tc.question, false)
				b.await("fast path original delivery", func() bool {
					_, done := b.finished.Load("octo:bot:501")
					return done && b.inputState("501") == "delivered"
				})

				model.mu.Lock()
				require.True(t, model.sawFastPrompt, "authorized turn must inject fast-path KB original guidance")
				require.LessOrEqual(t, model.rounds, 5, "fast path must complete within <= 5 agent steps")
				require.Equal(t, []string{"list_documents", "deliver_artifact"}, model.toolSequence)
				require.Equal(t, 1, model.deliveredCount)
				model.mu.Unlock()
				require.Equal(t, int32(1), uploads.Load())

				var fileFrames int32
				for _, frame := range b.platform.snapshot() {
					if frame.Payload.Type == 8 {
						fileFrames++
						require.Equal(t, 1, frame.Kind)
						require.Equal(t, "user", frame.Channel)
					}
					require.NotContains(t, frame.Payload.Content, "original://")
				}
				require.Equal(t, int32(1), fileFrames)
			})
		}
	})

	t.Run("missing_file_fails_fast_within_3_steps_without_recreating", func(t *testing.T) {
		files := filesvc.NewLocalFileService(t.TempDir(), "")
		docs := &fastPathSourceFixture{docs: map[string]fastPathDocSeed{}}
		model := &fastPathOriginalModel{
			teamModel: &teamModel{}, t: t, keyword: "《不存在的文档.pdf》", expectMissing: true,
		}
		b := newTeamBot(t, teamScenario{
			mode: "off", originals: true, chatOverride: model,
			index: &historyGateIndex{}, documents: docs, files: files,
		})
		b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
		b.channel = "user"
		b.kind = 1
		seedFastPathRelease(t, b, docs, seeds)

		var uploads atomic.Int32
		b.adapter.api.http.Transport = fileRoundTripper(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/v1/bot/user/info":
				return fileResponse(200, map[string]string{"uid": "user", "name": "user"}), nil
			case "/api/v1/bot/messages/sync":
				return fileResponse(200, map[string]any{"start_message_seq": 0, "end_message_seq": 0, "messages": []any{}}), nil
			case "/v1/bot/upload/presigned":
				uploads.Add(1)
				return fileResponse(403, nil), nil
			default:
				return b.platform.RoundTrip(req)
			}
		})

		b.input("502", "user", "把《不存在的文档.pdf》原件发给我", false)
		b.await("missing file fast fail", func() bool {
			_, done := b.finished.Load("octo:bot:502")
			return done && b.inputState("502") == "delivered"
		})

		model.mu.Lock()
		require.LessOrEqual(t, model.rounds, 3, "missing file must fail fast in <= 3 steps")
		require.Equal(t, []string{"list_documents"}, model.toolSequence)
		require.Zero(t, model.deliveredCount)
		model.mu.Unlock()
		require.Zero(t, uploads.Load())
	})

	t.Run("fail_closed_acl_and_prompt_gating", func(t *testing.T) {
		db := newTeamDB(t)
		require.NoError(t, db.Exec(
			`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,file_type,updated_at)
			 VALUES ('doc-1',1,'kb','产品标准介绍','file','fixture','completed','enabled','secret-a.pdf','pdf',CURRENT_TIMESTAMP),
			        ('doc-2',1,'kb','产品标准介绍','file','fixture','completed','enabled','secret-b.pdf','pdf',CURRENT_TIMESTAMP)`,
		).Error)
		docs := &fastPathSourceFixture{db: db, docs: map[string]fastPathDocSeed{}}
		targets := types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb", TenantID: 1}}

		// 1. Unauthorized turn with BOTH deliver_artifact (session artifacts only) and
		// list_documents (no OriginalCatalog): fast-path prompt MUST NOT be injected,
		// and list_documents(..., original:{}) must fail closed without touching DB.
		noOriginalCtx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1))
		noOriginalCtx = octobusiness.WithPrincipal(noOriginalCtx, octobusiness.Principal{
			TenantID: 1, AllowFileDelivery: true, AllowOriginalDelivery: false,
		})
		noOriginalCtx = octobusiness.WithFileDeliverySink(noOriginalCtx,
			func(context.Context, *octobusiness.ReportArtifact) error { return im.ErrScopeDenied },
			func(context.Context) error { return nil },
		)
		noOriginalCtx = octobusiness.WithSessionArtifactsTurn(noOriginalCtx,
			func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
				return octobusiness.SessionArtifactResult{}, nil
			}, true,
		)
		regNoOrig := agenttools.NewToolRegistry()
		listNoOrig := agenttools.NewListDocumentsTool(docs, targets).ForOriginals(noOriginalCtx)
		regNoOrig.RegisterTool(listNoOrig)
		for _, tool := range octobusiness.SessionArtifactTools(noOriginalCtx) {
			regNoOrig.RegisterTool(tool)
		}
		require.NotContains(t, string(listNoOrig.Parameters()), `"original"`)
		res, err := regNoOrig.ExecuteTool(noOriginalCtx, "list_documents", json.RawMessage(`{"knowledge_base_id":"kb","keyword":"《产品标准介绍.pdf》","original":{}}`))
		require.NoError(t, err)
		require.Contains(t, res.Output, `"status":"unavailable"`)
		require.NotContains(t, res.Output, "not_found_in_authorized_kbs")
		require.NotContains(t, res.Output, "secret-a")
		require.Zero(t, docs.calls.Load())

		promptNoOrig := agent.BuildSystemPromptWithOptions(
			[]*agent.KnowledgeBaseInfo{{ID: "kb"}}, false,
			&agent.BuildSystemPromptOptions{SelectedTools: regNoOrig.ListTools(), OriginalCatalogEnabled: false},
			"System",
		)
		require.NotContains(t, promptNoOrig, "Knowledge-base original delivery:")

		// Also verify AgentEngine.buildSystemPrompt disables OriginalCatalogEnabled when
		// OriginalCatalog is on ctx AND deliver_artifact is session-artifact-only (AllowOriginalDelivery=false).
		captureSystemPrompt := func(execCtx context.Context, reg *agenttools.ToolRegistry) string {
			var captured string
			captureModel := &promptCaptureModel{onSystem: func(s string) { captured = s }}
			engine := agent.NewAgentEngine(
				&types.AgentConfig{MaxIterations: 2, MaxContextTokens: 32000, MaxCompletionTokens: 1024},
				captureModel, reg, event.NewEventBus(),
				[]*agent.KnowledgeBaseInfo{{ID: "kb", Name: "kb"}}, nil, "sess-prompt-gate", "System",
			)
			_, execErr := engine.Execute(execCtx, "sess-prompt-gate", "msg-1", "把《产品标准介绍.pdf》原件发给我", nil)
			require.NoError(t, execErr)
			return captured
		}
		openButDeniedCtx := types.WithIMKnowledgeScope(
			types.WithKnowledgeOriginals(types.WithIMOriginals(noOriginalCtx, "policy"), &fastPathCatalogReaderStub{canShow: true}),
			[]string{"kb"},
		)
		regMixed := agenttools.NewToolRegistry()
		regMixed.RegisterTool(agenttools.NewListDocumentsTool(docs, targets).ForOriginals(openButDeniedCtx))
		for _, tool := range octobusiness.SessionArtifactTools(openButDeniedCtx) {
			regMixed.RegisterTool(tool)
		}
		require.NotContains(t, captureSystemPrompt(openButDeniedCtx, regMixed), "Knowledge-base original delivery:")

		// When AllowOriginalDelivery=true and both list_documents(original) and deliver_artifact(original)
		// are registered with a valid OriginalCatalog, AgentEngine injects the fast-path prompt.
		fullAuthCtx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1)), []string{"kb"})
		fullAuthCtx = octobusiness.WithPrincipal(fullAuthCtx, octobusiness.Principal{
			TenantID: 1, AllowOriginalDelivery: true,
		})
		fullAuthCtx = octobusiness.WithFileDeliverySink(fullAuthCtx,
			func(context.Context, *octobusiness.ReportArtifact) error { return im.ErrScopeDenied },
			func(context.Context) error { return nil },
		)
		fullAuthCtx = types.WithKnowledgeOriginals(types.WithIMOriginals(fullAuthCtx, "policy"), &fastPathCatalogReaderStub{canShow: true})
		fullAuthCtx = octobusiness.WithSessionArtifacts(fullAuthCtx,
			func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
				return octobusiness.SessionArtifactResult{}, nil
			},
		)
		regAuth := agenttools.NewToolRegistry()
		regAuth.RegisterTool(agenttools.NewListDocumentsTool(docs, targets).ForOriginals(fullAuthCtx))
		for _, tool := range octobusiness.SessionArtifactTools(fullAuthCtx) {
			regAuth.RegisterTool(tool)
		}
		require.Contains(t, captureSystemPrompt(fullAuthCtx, regAuth), "Knowledge-base original delivery:")

		// 2. Group chat (!CanShowCandidates) with OriginalCatalog and ambiguous docs:
		// must fail closed with continue_in_verified_dm and zero candidate/doc leakage.
		groupReader := &fastPathCatalogReaderStub{canShow: false}
		groupCtx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1)), []string{"kb"})
		groupCtx = types.WithKnowledgeOriginals(types.WithIMOriginals(groupCtx, "policy"), groupReader)
		listGroup := agenttools.NewListDocumentsTool(docs, targets).ForOriginals(groupCtx)
		res, err = listGroup.Execute(groupCtx, json.RawMessage(`{"knowledge_base_id":"kb","keyword":"《产品标准介绍.pdf》","original":{}}`))
		require.NoError(t, err)
		require.Contains(t, res.Output, `"status":"continue_in_verified_dm"`)
		require.NotContains(t, res.Output, "doc-1")
		require.NotContains(t, res.Output, "secret-a")
		require.NotContains(t, res.Output, "产品标准介绍")

		// 3. Unauthorized KB scope or revoked catalog must fail closed with "unavailable" and 0 DB calls.
		docs.calls.Store(0)
		unscopedCtx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1)), []string{"other-kb"})
		unscopedCtx = types.WithKnowledgeOriginals(types.WithIMOriginals(unscopedCtx, "policy"), &fastPathCatalogReaderStub{canShow: true})
		listUnscoped := agenttools.NewListDocumentsTool(docs, targets).ForOriginals(unscopedCtx)
		res, err = listUnscoped.Execute(unscopedCtx, json.RawMessage(`{"knowledge_base_id":"kb","keyword":"《产品标准介绍.pdf》","original":{}}`))
		require.NoError(t, err)
		require.Equal(t, `{"status":"unavailable"}`, res.Output)
		require.Zero(t, docs.calls.Load())

		revokedCtx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1)), []string{"kb"})
		revokedCtx = types.WithKnowledgeOriginals(types.WithIMOriginals(revokedCtx, "policy"), &fastPathCatalogReaderStub{canShow: true, revoked: true})
		listRevoked := agenttools.NewListDocumentsTool(docs, targets).ForOriginals(revokedCtx)
		res, err = listRevoked.Execute(revokedCtx, json.RawMessage(`{"knowledge_base_id":"kb","keyword":"《产品标准介绍.pdf》","original":{}}`))
		require.NoError(t, err)
		require.Equal(t, `{"status":"unavailable"}`, res.Output)
		require.Zero(t, docs.calls.Load())

		// 4. Authorized extension fallback when Title has no extension and FileName is opaque:
		// "《报告模板.pdf》" matches Title="报告模板", FileName="opaque_01.pdf", FileType="pdf"
		// while ignoring distractor Title="报告模板", FileName="opaque_02.docx", FileType="docx".
		require.NoError(t, db.Exec(
			`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,file_type,updated_at)
			 VALUES ('doc-ext-pdf',1,'kb','报告模板','file','fixture','completed','enabled','opaque_01.pdf','pdf',CURRENT_TIMESTAMP),
			        ('doc-ext-docx',1,'kb','报告模板','file','fixture','completed','enabled','opaque_02.docx','docx',CURRENT_TIMESTAMP)`,
		).Error)
		dmCtx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1)), []string{"kb"})
		dmCtx = types.WithKnowledgeOriginals(types.WithIMOriginals(dmCtx, "policy"), &fastPathCatalogReaderStub{canShow: true})
		listDM := agenttools.NewListDocumentsTool(docs, targets).ForOriginals(dmCtx)
		res, err = listDM.Execute(dmCtx, json.RawMessage(`{"knowledge_base_id":"kb","keyword":"《报告模板.pdf》","original":{}}`))
		require.NoError(t, err)
		require.Contains(t, res.Output, `"status":"located"`)
		require.Contains(t, res.Output, `"knowledge_id":"doc-ext-pdf"`)
		require.NotContains(t, res.Output, "doc-ext-docx")
	})
}
