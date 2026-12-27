package im

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"path"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type trackingIMFileService struct {
	mu      sync.Mutex
	files   map[string][]byte
	deleted []string
	nextSeq int
}

func newTrackingIMFileService() *trackingIMFileService {
	return &trackingIMFileService{files: make(map[string][]byte)}
}

func (f *trackingIMFileService) CheckConnectivity(context.Context) error { return nil }

func (f *trackingIMFileService) SaveFile(context.Context, *multipart.FileHeader, uint64, string) (string, error) {
	return "", errors.New("unexpected SaveFile")
}

func (f *trackingIMFileService) SaveBytes(
	_ context.Context, content []byte, tenantID uint64, filename string, _ bool,
) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSeq++
	ref := fmt.Sprintf("local://%d/%d_%s", tenantID, f.nextSeq, filename)
	f.files[ref] = append([]byte(nil), content...)
	return ref, nil
}

func (f *trackingIMFileService) GetFile(_ context.Context, filePath string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[filePath]
	if !ok {
		return nil, fmt.Errorf("missing file %s", filePath)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *trackingIMFileService) GetFileURL(_ context.Context, filePath string) (string, error) {
	return "https://files.example.test/" + filePath, nil
}

func (f *trackingIMFileService) DeleteFile(_ context.Context, filePath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, filePath)
	f.deleted = append(f.deleted, filePath)
	return nil
}

func (f *trackingIMFileService) CopyFile(context.Context, string, uint64, string) (string, error) {
	return "", errors.New("unexpected CopyFile")
}

func newIMAttachmentTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.Tenant{},
		&types.Session{},
		&types.Message{},
		&types.MessageArtifactRecord{},
		&types.TemporaryDocument{},
		&types.CustomAgent{},
		&types.Model{},
		&types.WebSearchProviderEntity{},
		&types.TenantSandboxConfigEntity{},
		&types.TenantSkillEntity{},
	))
	return db
}

type multiFileIMTestAdapter struct {
	*lifecycleTestAdapter
	mu    sync.Mutex
	files map[string]struct {
		name    string
		content []byte
	}
	inline []*IncomingMessage
}

func (a *multiFileIMTestAdapter) InlineImages(*IncomingMessage) ([]*IncomingMessage, error) {
	return a.inline, nil
}

func (a *multiFileIMTestAdapter) DownloadFile(_ context.Context, msg *IncomingMessage) (io.ReadCloser, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := msg.FileKey
	if key == "" {
		key = msg.FileName
	}
	entry, ok := a.files[key]
	if !ok {
		return nil, "", fmt.Errorf("missing test attachment %q", key)
	}
	return io.NopCloser(bytes.NewReader(entry.content)), entry.name, nil
}

func TestIMAttachmentPersistenceContracts(t *testing.T) {
	ctx := context.Background()
	session := &types.Session{ID: "im-session-1", TenantID: 7}
	tenant := &types.Tenant{ID: 7, Name: "Synthetic Tenant"}

	t.Run("no_op_when_db_or_storage_unavailable", func(t *testing.T) {
		adapter := &attachmentTestAdapter{
			lifecycleTestAdapter: &lifecycleTestAdapter{},
			content:              []byte("# Title\nnoop body"),
			fileName:             "noop.md",
		}
		msg := &IncomingMessage{MessageType: MessageTypeFile, FileName: "noop.md", FileSize: 17}

		attachments, _, _, err := (&Service{}).prepareIMAttachmentsForSession(ctx, session, tenant, msg, adapter)
		require.NoError(t, err)
		require.Len(t, attachments, 1)
		require.Empty(t, attachments[0].ID)
		require.Empty(t, attachments[0].URL)

		db := newIMAttachmentTestDB(t)
		attachments, _, _, err = (&Service{db: db}).prepareIMAttachmentsForSession(ctx, session, tenant, msg, adapter)
		require.NoError(t, err)
		require.Len(t, attachments, 1)
		require.Empty(t, attachments[0].ID)
		require.Empty(t, attachments[0].URL)
	})

	t.Run("persists_standalone_markdown_binary_inline_image_and_ready_quote", func(t *testing.T) {
		db := newIMAttachmentTestDB(t)
		files := newTrackingIMFileService()
		svc := &Service{db: db, defaultFileSvc: files}

		jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
		adapter := &multiFileIMTestAdapter{
			lifecycleTestAdapter: &lifecycleTestAdapter{},
			files: map[string]struct {
				name    string
				content []byte
			}{
				"md-key":    {name: "summary.md", content: []byte("# Synthetic\nhello world")},
				"bin-key":   {name: "archive.bin", content: []byte{0x01, 0x02, 0x03, 0x04}},
				"img-key":   {name: "diagram.jpg", content: jpeg},
				"quote-key": {name: "quoted.md", content: []byte("quoted markdown body")},
			},
		}

		// 1. Standalone markdown -> Status Ready
		mdMsg := &IncomingMessage{MessageType: MessageTypeFile, FileKey: "md-key", FileName: "summary.md", FileSize: 23}
		atts, _, _, err := svc.prepareIMAttachmentsForSession(ctx, session, tenant, mdMsg, adapter)
		require.NoError(t, err)
		require.Len(t, atts, 1)
		require.NotEmpty(t, atts[0].ID)
		require.NotEmpty(t, atts[0].URL)
		var mdDoc types.TemporaryDocument
		require.NoError(t, db.Where("id = ? AND tenant_id = ? AND session_id = ?", atts[0].ID, 7, session.ID).First(&mdDoc).Error)
		require.Equal(t, types.TemporaryDocumentStatusReady, mdDoc.Status)
		require.Equal(t, "# Synthetic\nhello world", mdDoc.Content)
		require.Equal(t, atts[0].URL, mdDoc.ResourceRef)
		require.WithinDuration(t, time.Now().Add(24*time.Hour), mdDoc.ExpiresAt, 2*time.Minute)

		// URL must stay excluded from DB JSON serialization.
		msgRow := createIMUserMessagePayload(session.ID, "q", "req-1", atts)
		require.NoError(t, db.Create(msgRow).Error)
		var reloaded types.Message
		require.NoError(t, db.First(&reloaded, "id = ?", msgRow.ID).Error)
		require.Len(t, reloaded.Attachments, 1)
		require.Equal(t, atts[0].ID, reloaded.Attachments[0].ID)
		require.Empty(t, reloaded.Attachments[0].URL)

		// 2. Binary unparsed attachment -> Status Uploaded
		binMsg := &IncomingMessage{MessageType: MessageTypeFile, FileKey: "bin-key", FileName: "archive.bin", FileSize: 4}
		binAtts, _, _, err := svc.prepareIMAttachmentsForSession(ctx, session, tenant, binMsg, adapter)
		require.NoError(t, err)
		require.Len(t, binAtts, 1)
		require.NotEmpty(t, binAtts[0].ID)
		require.NotEmpty(t, binAtts[0].URL)
		var binDoc types.TemporaryDocument
		require.NoError(t, db.Where("id = ? AND tenant_id = ? AND session_id = ?", binAtts[0].ID, 7, session.ID).First(&binDoc).Error)
		require.Equal(t, types.TemporaryDocumentStatusUploaded, binDoc.Status)

		// 3. Inline image + ready quoted attachment
		adapter.inline = []*IncomingMessage{{MessageType: MessageTypeImage, FileKey: "img-key", FileName: "diagram.jpg", FileSize: int64(len(jpeg))}}
		richMsg := &IncomingMessage{
			MessageType: MessageTypeText,
			Content:     "查看图片和引用文件",
			Quote: &QuotedMessage{
				MessageID:   "q-1",
				NonTextType: "file",
				FileKey:     "quote-key",
				FileName:    "quoted.md",
				FileSize:    20,
			},
		}
		richAtts, imgURLs, _, err := svc.prepareIMAttachmentsForSession(ctx, session, tenant, richMsg, adapter)
		require.NoError(t, err)
		require.Len(t, richAtts, 2)
		require.Len(t, imgURLs, 1)
		require.NotEmpty(t, richAtts[0].ID)
		require.NotEmpty(t, richAtts[0].URL)
		require.NotEmpty(t, richAtts[1].ID)
		require.NotEmpty(t, richAtts[1].URL)
		require.True(t, richMsg.Quote.AttachmentReady)

		// Unready / failed quoted attachment must NOT persist a TemporaryDocument.
		adapter.inline = nil
		var countBefore int64
		require.NoError(t, db.Model(&types.TemporaryDocument{}).Count(&countBefore).Error)
		failedQuoteMsg := &IncomingMessage{
			MessageType: MessageTypeText,
			Content:     "引用损坏文件",
			Quote: &QuotedMessage{
				MessageID:   "q-2",
				NonTextType: "file",
				FileKey:     "missing-key",
				FileName:    "missing.md",
				FileSize:    10,
			},
		}
		failedAtts, _, _, err := svc.prepareIMAttachmentsForSession(ctx, session, tenant, failedQuoteMsg, adapter)
		require.NoError(t, err)
		require.Empty(t, failedAtts)
		var countAfter int64
		require.NoError(t, db.Model(&types.TemporaryDocument{}).Count(&countAfter).Error)
		require.Equal(t, countBefore, countAfter)
	})

	t.Run("sanitizes_traversal_enforces_size_limit_and_rolls_back_on_db_error", func(t *testing.T) {
		db := newIMAttachmentTestDB(t)
		files := newTrackingIMFileService()
		svc := &Service{db: db, defaultFileSvc: files}

		// Directory prefix is stripped by secutils.SafeFileName.
		adapter := &attachmentTestAdapter{
			lifecycleTestAdapter: &lifecycleTestAdapter{},
			content:              []byte("safe content"),
			fileName:             "../../sub/safe-note.md",
		}
		msg := &IncomingMessage{MessageType: MessageTypeFile, FileName: "../../sub/safe-note.md", FileSize: 12}
		atts, _, _, err := svc.prepareIMAttachmentsForSession(ctx, session, tenant, msg, adapter)
		require.NoError(t, err)
		require.Len(t, atts, 1)
		require.Equal(t, "safe-note.md", atts[0].FileName)

		// ".." inside filename is rejected by secutils.SafeFileName.
		adapter.fileName = "evil..note.md"
		msgBad := &IncomingMessage{MessageType: MessageTypeFile, FileName: "evil..note.md", FileSize: 12}
		_, _, _, err = svc.prepareIMAttachmentsForSession(ctx, session, tenant, msgBad, adapter)
		require.Error(t, err)

		// MAX_FILE_SIZE_MB limit enforcement.
		t.Setenv("MAX_FILE_SIZE_MB", "1")
		oversized := make([]byte, 1*1024*1024+1)
		adapter.fileName = "big.md"
		adapter.content = oversized
		msgBig := &IncomingMessage{MessageType: MessageTypeFile, FileName: "big.md", FileSize: int64(len(oversized))}
		_, _, _, err = svc.prepareIMAttachmentsForSession(ctx, session, tenant, msgBig, adapter)
		require.Error(t, err)

		// DB Create failure triggers DeleteFile rollback.
		t.Setenv("MAX_FILE_SIZE_MB", "")
		noTableDB, err := gorm.Open(
			sqlite.Open("file:"+t.Name()+"_notable?mode=memory&cache=shared"),
			&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
		)
		require.NoError(t, err)
		sqlDB, err := noTableDB.DB()
		require.NoError(t, err)
		t.Cleanup(func() { _ = sqlDB.Close() })

		rollbackFiles := newTrackingIMFileService()
		svcFailDB := &Service{db: noTableDB, defaultFileSvc: rollbackFiles}
		adapter.fileName = "rollback.md"
		adapter.content = []byte("rollback body")
		msgRB := &IncomingMessage{MessageType: MessageTypeFile, FileName: "rollback.md", FileSize: 13}
		rbAtts, _, _, err := svcFailDB.prepareIMAttachmentsForSession(ctx, session, tenant, msgRB, adapter)
		require.NoError(t, err)
		require.Len(t, rbAtts, 1)
		require.Empty(t, rbAtts[0].ID)
		require.Empty(t, rbAtts[0].URL)
		require.Len(t, rollbackFiles.deleted, 1)
		require.Empty(t, rollbackFiles.files)
	})
}

type imStagingSandboxManager struct {
	mu    sync.Mutex
	files map[string][]byte
}

func newIMStagingSandboxManager() *imStagingSandboxManager {
	return &imStagingSandboxManager{files: make(map[string][]byte)}
}

func (m *imStagingSandboxManager) Execute(context.Context, *sandbox.ExecuteConfig) (*sandbox.ExecuteResult, error) {
	return nil, errors.New("unexpected Execute")
}
func (m *imStagingSandboxManager) Cleanup(context.Context) error              { return nil }
func (m *imStagingSandboxManager) GetSandbox() sandbox.Sandbox                { return nil }
func (m *imStagingSandboxManager) GetType() sandbox.SandboxType               { return sandbox.SandboxTypeCube }
func (m *imStagingSandboxManager) SessionFileStore() sandbox.SessionFileStore { return m }
func (m *imStagingSandboxManager) SessionShellExecutor() sandbox.SessionShellExecutor {
	return nil
}

func (m *imStagingSandboxManager) EnsureSessionDir(context.Context, string, string) error {
	return nil
}

func (m *imStagingSandboxManager) StatSessionFile(_ context.Context, _ string, targetPath string) (*sandbox.RemoteStatEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path.Clean(targetPath)]
	if !ok {
		return nil, fmt.Errorf("not found: %s", targetPath)
	}
	return &sandbox.RemoteStatEntry{Path: path.Clean(targetPath), Type: sandbox.RemoteEntryFile, Size: int64(len(data))}, nil
}

func (m *imStagingSandboxManager) ReadSessionFile(_ context.Context, _ string, targetPath string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path.Clean(targetPath)]
	if !ok {
		return nil, fmt.Errorf("not found: %s", targetPath)
	}
	return append([]byte(nil), data...), nil
}

func (m *imStagingSandboxManager) ListSessionFiles(_ context.Context, _ string, dir string) ([]sandbox.RemoteDirEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cleanDir := path.Clean(dir)
	entries := make([]sandbox.RemoteDirEntry, 0)
	for p, data := range m.files {
		if strings.HasPrefix(p, cleanDir+"/") {
			entries = append(entries, sandbox.RemoteDirEntry{Path: p, Size: int64(len(data)), Type: sandbox.RemoteEntryFile})
		}
	}
	return entries, nil
}

func (m *imStagingSandboxManager) WriteSessionInputFile(_ context.Context, _ string, targetPath string, content []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[path.Clean(targetPath)] = append([]byte(nil), content...)
	return nil
}

func (m *imStagingSandboxManager) WriteSessionWorkspaceFile(ctx context.Context, sessionID, targetPath string, content []byte) error {
	return m.WriteSessionInputFile(ctx, sessionID, targetPath, content)
}

func (m *imStagingSandboxManager) WriteSessionWorkspaceFiles(ctx context.Context, sessionID string, files []sandbox.SessionWorkspaceFile) error {
	for _, f := range files {
		if err := m.WriteSessionWorkspaceFile(ctx, sessionID, f.Path, f.Content); err != nil {
			return err
		}
	}
	return nil
}

func (m *imStagingSandboxManager) RemoveSessionInputPath(_ context.Context, _ string, targetPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cleanTarget := path.Clean(targetPath)
	for p := range m.files {
		if p == cleanTarget || strings.HasPrefix(p, cleanTarget+"/") {
			delete(m.files, p)
		}
	}
	return nil
}

type imStagingSandboxResolver struct{ mgr sandbox.Manager }

func (r imStagingSandboxResolver) Resolve(context.Context, uint64, string) (sandbox.Manager, error) {
	return r.mgr, nil
}

type imStagingModelService struct {
	interfaces.ModelService
	chatModel chat.Chat
}

func (m *imStagingModelService) GetChatModel(context.Context, string) (chat.Chat, error) {
	return m.chatModel, nil
}

func (m *imStagingModelService) GetModel(_ context.Context, id string) (*types.Model, error) {
	return &types.Model{
		ID:       id,
		TenantID: 7,
		Name:     "synthetic-chat",
		Type:     types.ModelTypeKnowledgeQA,
		Status:   types.ModelStatusActive,
		Parameters: types.ModelParameters{
			ContextWindow: 128000,
		},
	}, nil
}

func (m *imStagingModelService) GetModelByID(ctx context.Context, id string) (*types.Model, error) {
	return m.GetModel(ctx, id)
}

func (m *imStagingModelService) ListModels(context.Context) ([]*types.Model, error) {
	return nil, nil
}

type imStagingScriptedChat struct {
	mu          sync.Mutex
	round       int
	toolOutputs []string
	promptSeen  string
}

func (c *imStagingScriptedChat) GetModelID() string   { return "chat-model" }
func (c *imStagingScriptedChat) GetModelName() string { return "synthetic-chat" }

func (c *imStagingScriptedChat) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return nil, errors.New("unexpected non-streaming Chat")
}

func (c *imStagingScriptedChat) ChatStream(_ context.Context, messages []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.round++

	var resp types.StreamResponse
	switch c.round {
	case 1:
		for _, msg := range messages {
			if msg.Role == "user" {
				c.promptSeen = msg.Content
			}
		}
		resp = types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer,
			FinishReason: "tool_calls",
			Done:         true,
			ToolCalls: []types.LLMToolCall{{
				ID:   "call-ordinal-1",
				Type: "function",
				Function: types.FunctionCall{
					Name:      tools.ToolReadFile,
					Arguments: `{"path":"attachment://1"}`,
				},
			}},
		}
	case 2:
		lastTool := messages[len(messages)-1].Content
		c.toolOutputs = append(c.toolOutputs, lastTool)
		match := regexp.MustCompile(`path="(/workspace/input/[^"]+/first-note\.md)"`).FindStringSubmatch(c.promptSeen)
		if len(match) < 2 {
			return nil, fmt.Errorf("missing staged /workspace/input path in prompt: %s", c.promptSeen)
		}
		argsJSON, _ := json.Marshal(tools.ReadFileInput{Path: match[1]})
		resp = types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer,
			FinishReason: "tool_calls",
			Done:         true,
			ToolCalls: []types.LLMToolCall{{
				ID:   "call-workspace-1",
				Type: "function",
				Function: types.FunctionCall{
					Name:      tools.ToolReadFile,
					Arguments: string(argsJSON),
				},
			}},
		}
	case 3:
		lastTool := messages[len(messages)-1].Content
		c.toolOutputs = append(c.toolOutputs, lastTool)
		resp = types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer,
			FinishReason: "tool_calls",
			Done:         true,
			ToolCalls: []types.LLMToolCall{{
				ID:   "call-ordinal-2",
				Type: "function",
				Function: types.FunctionCall{
					Name:      tools.ToolReadFile,
					Arguments: `{"path":"attachment://2"}`,
				},
			}},
		}
	default:
		lastTool := messages[len(messages)-1].Content
		c.toolOutputs = append(c.toolOutputs, lastTool)
		resp = types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer,
			Content:      "已核对附件1和附件2内容。",
			FinishReason: "stop",
			Done:         true,
		}
	}

	ch := make(chan types.StreamResponse, 1)
	ch <- resp
	close(ch)
	return ch, nil
}

// GQ-10: Synthetic IM .md attachments persist to TemporaryDocument with non-empty ID & URL,
// stage into /workspace/input/ in chronological order, and read_file("attachment://1") +
// read_file("/workspace/input/...") both return the exact synthetic Markdown content.
func TestIMAttachmentStagingToWorkspaceInputAndOrdinalAddress(t *testing.T) {
	db := newIMAttachmentTestDB(t)
	localFiles := filesvc.NewLocalFileService(t.TempDir(), "")
	tenant := &types.Tenant{ID: 7, Name: "Synthetic Tenant"}
	require.NoError(t, db.Create(tenant).Error)

	session := &types.Session{ID: "gq10-session", TenantID: 7}
	require.NoError(t, db.Create(session).Error)

	customAgent := &types.CustomAgent{
		ID:       "gq10-agent",
		TenantID: 7,
		Name:     "Synthetic Agent",
		Config: types.CustomAgentConfig{
			AgentMode:        types.AgentModeSmartReasoning,
			ModelID:          "chat-model",
			SandboxConfigID:  "cfg-remote",
			MultiTurnEnabled: true,
			AllowedTools:     []string{tools.ToolReadFile},
		},
	}
	require.NoError(t, db.Create(customAgent).Error)

	firstMD := "# Synthetic Report One\nAlpha metric = 42\n"
	secondMD := "# Synthetic Report Two\nBeta metric = 99\n"

	imSvc := &Service{db: db, defaultFileSvc: localFiles}
	adapter := &multiFileIMTestAdapter{
		lifecycleTestAdapter: &lifecycleTestAdapter{},
		files: map[string]struct {
			name    string
			content []byte
		}{
			"k1": {name: "first-note.md", content: []byte(firstMD)},
			"k2": {name: "second-note.md", content: []byte(secondMD)},
		},
	}

	ctx := types.WithTenantScope(context.Background(), 7, tenant, "zh-CN")
	msgRepo := repository.NewMessageRepository(db)

	att1, _, _, err := imSvc.prepareIMAttachmentsForSession(ctx, session, tenant, &IncomingMessage{
		MessageType: MessageTypeFile, FileKey: "k1", FileName: "first-note.md", FileSize: int64(len(firstMD)),
	}, adapter)
	require.NoError(t, err)
	require.Len(t, att1, 1)
	require.NotEmpty(t, att1[0].ID)
	require.NotEmpty(t, att1[0].URL)
	userMsg1 := createIMUserMessagePayload(session.ID, "先看第一个文档", "req-1", att1)
	userMsg1.CreatedAt = time.Now().Add(-2 * time.Minute)
	_, err = msgRepo.CreateMessage(ctx, userMsg1)
	require.NoError(t, err)

	att2, _, _, err := imSvc.prepareIMAttachmentsForSession(ctx, session, tenant, &IncomingMessage{
		MessageType: MessageTypeFile, FileKey: "k2", FileName: "second-note.md", FileSize: int64(len(secondMD)),
	}, adapter)
	require.NoError(t, err)
	require.Len(t, att2, 1)
	require.NotEmpty(t, att2[0].ID)
	require.NotEmpty(t, att2[0].URL)
	userMsg2 := createIMUserMessagePayload(session.ID, "请读取刚发的文档", "req-2", att2)
	userMsg2.CreatedAt = time.Now().Add(-1 * time.Minute)
	_, err = msgRepo.CreateMessage(ctx, userMsg2)
	require.NoError(t, err)

	// Verify TemporaryDocument rows are strictly scoped to (TenantID, SessionID).
	var docs []types.TemporaryDocument
	require.NoError(t, db.Where("tenant_id = ? AND session_id = ?", 7, session.ID).Find(&docs).Error)
	require.Len(t, docs, 2)

	sandboxMgr := newIMStagingSandboxManager()
	sandboxResolver := imStagingSandboxResolver{mgr: sandboxMgr}
	scriptedChat := &imStagingScriptedChat{}
	modelSvc := &imStagingModelService{chatModel: scriptedChat}
	tenantSvc := appservice.NewTenantService(repository.NewTenantRepository(db), repository.NewStorageBackendRepository(db), nil)
	msgSvc := appservice.NewMessageService(msgRepo, nil, nil, nil, nil, nil, nil, nil)
	eventBus := event.NewEventBus()

	agentSvc := appservice.NewAgentServiceFromDeps(appservice.AgentServiceDeps{
		Core: appservice.AgentCoreDeps{
			Cfg:            &config.Config{},
			ModelService:   modelSvc,
			EventBus:       eventBus,
			DB:             db,
			TenantService:  tenantSvc,
			MessageService: msgSvc,
		},
		Knowledge: appservice.AgentKnowledgeDeps{
			FileService: localFiles,
		},
		Execution: appservice.AgentExecutionDeps{
			SandboxMgr:      sandboxMgr,
			SandboxResolver: sandboxResolver,
		},
	})

	sessionSvc := appservice.NewSessionService(
		&config.Config{},
		repository.NewSessionRepository(db),
		msgRepo,
		nil, nil, nil,
		modelSvc,
		tenantSvc,
		nil,
		agentSvc,
		nil,
		repository.NewWebSearchProviderRepository(db),
		nil, nil,
		sandboxMgr,
		sandboxResolver,
		nil,
		nil,
		appservice.HostSandboxManager{},
		nil,
		repository.NewTenantSandboxConfigRepository(db),
		repository.NewTenantSkillRepository(db),
		nil, nil,
	)

	qaBus := event.NewEventBus()
	var finalAnswer string
	var busToolOutputs []string
	qaBus.On(event.EventAgentToolResult, func(_ context.Context, evt event.Event) error {
		if data, ok := evt.Data.(event.AgentToolResultData); ok {
			busToolOutputs = append(busToolOutputs, data.Output)
		}
		return nil
	})
	qaBus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		if data, ok := evt.Data.(event.AgentCompleteData); ok {
			finalAnswer = data.FinalAnswer
		}
		return nil
	})

	err = sessionSvc.AgentQA(ctx, &types.QARequest{
		Session:            session,
		Query:              "读取附件1和工作区输入文件",
		CustomAgent:        customAgent,
		AssistantMessageID: "assistant-msg-1",
		UserMessageID:      userMsg2.ID,
	}, qaBus)
	require.NoError(t, err)
	require.Equal(t, "已核对附件1和附件2内容。", finalAnswer)

	// Verify chronological slot alignment in <sandbox_attachments>.
	firstIdx := strings.Index(scriptedChat.promptSeen, `name="first-note.md"`)
	secondIdx := strings.Index(scriptedChat.promptSeen, `name="second-note.md"`)
	require.Greater(t, firstIdx, -1)
	require.Greater(t, secondIdx, firstIdx, "first-note.md must precede second-note.md chronologically")
	require.Contains(t, scriptedChat.promptSeen, fmt.Sprintf(`attachment_path="%s" attachment_ordinal="attachment://1"`, types.AttachmentPath(att1[0].ID)))
	require.Contains(t, scriptedChat.promptSeen, fmt.Sprintf(`attachment_path="%s" attachment_ordinal="attachment://2"`, types.AttachmentPath(att2[0].ID)))

	// Verify both read_file("attachment://1") and read_file("/workspace/input/...") returned exact synthetic content.
	require.Len(t, scriptedChat.toolOutputs, 3)
	require.Contains(t, scriptedChat.toolOutputs[0], firstMD)
	require.Contains(t, scriptedChat.toolOutputs[1], firstMD)
	require.Contains(t, scriptedChat.toolOutputs[2], secondMD)
	require.Len(t, busToolOutputs, 3)
	require.Contains(t, busToolOutputs[0], firstMD)
	require.Contains(t, busToolOutputs[1], firstMD)
	require.Contains(t, busToolOutputs[2], secondMD)

	// Verify raw bytes were physically staged into /workspace/input/.
	stagedEntries, err := sandboxMgr.ListSessionFiles(ctx, session.ID, "/workspace/input")
	require.NoError(t, err)
	require.Len(t, stagedEntries, 2)
	var foundFirst bool
	for _, entry := range stagedEntries {
		if strings.HasSuffix(entry.Path, "/first-note.md") {
			foundFirst = true
			raw, readErr := sandboxMgr.ReadSessionFile(ctx, session.ID, entry.Path)
			require.NoError(t, readErr)
			require.Equal(t, firstMD, string(raw))
		}
	}
	require.True(t, foundFirst)
}
