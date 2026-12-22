//go:build docker_integration

package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/repository"
	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
)

const reportQuestion = "请分析汽车报告第15至30页，逐页列出转化量和出处，不发送文件。"

type reportIndex struct{ historyGateIndex }

type reportSource struct{ *openManualSource }

func (s *reportSource) GetKnowledgeFile(ctx context.Context, id string) (io.ReadCloser, string, error) {
	r, _, err := s.originalSourceFixture.GetKnowledgeFile(ctx, id)
	return r, "report.pdf", err
}

func (*reportIndex) HybridSearch(ctx context.Context, kb string, p types.SearchParams) ([]*types.SearchResult, error) {
	if _, ok := types.IMOriginalsFromContext(ctx); !ok || kb != "kb" || p.QueryText != "汽车报告" {
		return nil, fmt.Errorf("invalid report scope")
	}
	return []*types.SearchResult{{ID: "report-title", KnowledgeBaseID: kb, KnowledgeID: "deck", KnowledgeTitle: "汽车报告", Content: "汽车报告", ChunkType: types.ChunkTypeText, Score: 1}}, nil
}

// Reuse the native bot fixture. No answer text is seeded in the index. The
// scripted model must discover a document handle and receive the physical pages.
type reportModel struct {
	*teamModel
	mu    sync.Mutex
	turns []string
}

func (m *reportModel) ChatStream(ctx context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "无可核验资料", Done: true, FinishReason: "stop"}
	if types.CollaborationQueryFromContext(ctx) == reportQuestion {
		var body string
		for _, msg := range msgs {
			if msg.Role == "tool" {
				body = msg.Content
			}
		}
		m.turns = append(m.turns, body)
		var tool, args string
		switch len(m.turns) {
		case 1:
			tool, args = "search_knowledge", `{"query":"汽车报告","mode":"keyword"}`
		case 2:
			id := regexp.MustCompile(`doc://[0-9]+`).FindString(body)
			if id == "" {
				return nil, fmt.Errorf("document handle unavailable")
			}
			tool, args = "read_document", fmt.Sprintf(`{"id":%q,"pdf_pages":[15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30]}`, id)
		case 3:
			var answer strings.Builder
			for _, match := range regexp.MustCompile(`Page ([0-9]+): AutoLab conversions = ([0-9]+)`).FindAllStringSubmatch(body, -1) {
				fmt.Fprintf(&answer, "《汽车报告》第%s页转化量%s。\n", match[1], match[2])
			}
			if answer.Len() > 0 {
				r.Content = answer.String()
			} else if strings.Contains(body, "encrypted") {
				r.Content = "《汽车报告》第15至30页已加密，无法读取。"
			}
		}
		if tool != "" {
			found := false
			for _, spec := range opts.Tools {
				if spec.Function.Name == tool {
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("unregistered %s", tool)
			}
			r.Content = ""
			r.FinishReason = "tool_calls"
			r.ToolCalls = []types.LLMToolCall{{ID: "report-" + tool, Type: "function", Function: types.FunctionCall{Name: tool, Arguments: args}}}
		}
	}
	out := make(chan types.StreamResponse, 1)
	out <- r
	close(out)
	return out, nil
}

type reportOffice struct{ cfg *types.TenantSandboxConfig }

func (r reportOffice) Load(_ context.Context, tenant uint64, id string) (sandbox.ResolvedTenantSandboxConfig, error) {
	if tenant != 1 || id != "office" {
		return sandbox.ResolvedTenantSandboxConfig{}, types.ErrIMSandboxDenied
	}
	return sandbox.ResolvedTenantSandboxConfig{Found: true, Config: r.cfg}, nil
}

func (reportOffice) WorkspaceScriptsDisabled(context.Context, uint64) (bool, error) {
	return false, nil
}

// Docker integration runs on the CI daemon. Only its disk attestation is
// simulated, as in the isolated office renderer tests.
func (reportOffice) VerifyIMSandboxDisk(_ context.Context, tenant uint64, _, _ string, c container.InspectResponse) error {
	if tenant != 1 || c.ID == "" || c.HostConfig == nil || string(c.HostConfig.NetworkMode) != "none" {
		return types.ErrIMSandboxDenied
	}
	return nil
}

func configureReportOffice(t *testing.T, b *teamBot) {
	t.Helper()
	cfg := sandbox.DefaultConfig()
	cfg.Type = sandbox.SandboxTypeDocker
	cfg.DockerImage = os.Getenv("DOCKER_INTEGRATION_IMAGE")
	cfg.DockerHost = os.Getenv("DOCKER_INTEGRATION_HOST")
	cfg.DefaultTimeout = 2 * time.Minute
	require.NotEmpty(t, cfg.DockerImage)
	office := reportOffice{cfg: &types.TenantSandboxConfig{ManagedProfile: "office", SandboxType: "docker", Docker: &types.DockerSandboxConfig{
		Host: cfg.DockerHost, Image: cfg.DockerImage, NetworkMode: "none",
	}}}
	db := b.adapter.db
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{TenantID: 1, ID: "office", Name: "office", SandboxType: "docker", Config: office.cfg}).Error)
	resolver, err := sandbox.NewTenantSandboxResolver(sandbox.TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: sandbox.NewDisabledManager(), Store: sandbox.NewMemorySessionSandboxBindingStore(),
		Checker: sandbox.PermissiveSessionExistenceChecker{}, Loader: office, IMDiskVerifier: office,
	})
	require.NoError(t, err)
	svc := app.NewTenantSkillService(repository.NewTenantSkillRepository(db), repository.NewTenantSandboxConfigRepository(db),
		nil, resolver, office, nil, nil, nil, nil, nil, nil, nil, app.HostSandboxManager{})
	ctx := types.WithCaller(context.WithValue(b.ctx, types.TenantIDContextKey, uint64(1)), types.Caller{TenantID: 1, UserID: "admin", Role: types.TenantRoleAdmin})
	probe, err := svc.CheckOfficeEnvironment(ctx, 1, "office")
	require.NoError(t, err)
	require.True(t, probe.Checks["render-v1"])
	b.bridge.ConfigureOfficePDF(svc)
}

func seedPDFRelease(t *testing.T, b *teamBot, docs *reportSource) int64 {
	t.Helper()
	db := b.adapter.db
	docs.db = db
	token := utils.EncPrefix + "fixture"
	require.NoError(t, db.Exec("UPDATE octo_connections SET token=? WHERE account_id='account' AND tenant_id=1", token).Error)
	b.adapter.policy = runtimePolicy(db, b.adapter, "channel", 1, "account", token)
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 1, ID: "agent", Name: "Test", Config: types.CustomAgentConfig{KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}}).Error)
	const handle = "AbCdEfGhIjKlMnOpQrStUv"
	stream, err := os.Open(docs.file)
	require.NoError(t, err)
	sum := sha256.New()
	size, err := io.Copy(sum, stream)
	require.NoError(t, err)
	require.NoError(t, stream.Close())
	sha := hex.EncodeToString(sum.Sum(nil))
	require.NoError(t, db.Create(&types.StoredResource{ID: "source", Handle: handle, Size: size, TenantID: 1, Kind: "file", OriginalName: "report.pdf", PhysicalPath: "local://report.pdf", LocationHash: "fixture", ContentHash: sha}).Error)
	require.NoError(t, db.Create(&types.ResourceBinding{TenantID: 1, ResourceID: "source", OwnerID: "deck", OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile}).Error)
	require.NoError(t, db.Exec(`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,file_path,file_size,file_hash,updated_at)
 VALUES ('deck',1,'kb','汽车报告','file','fixture','completed','enabled','report.pdf',?,?,?,CURRENT_TIMESTAMP)`, types.BuildResourcePath(handle), size, sha).Error)
	store := oi.NewStore(db)
	require.NoError(t, db.Create(&types.Chunk{TenantID: 1, ID: "report-title", KnowledgeID: "deck", KnowledgeBaseID: "kb", Content: "汽车报告", ChunkType: types.ChunkTypeText, IndexStatus: "ready", IsEnabled: true}).Error)
	input := oi.OpenKnowledgeConfig{KnowledgeBaseIDs: []string{"kb"}, ConfirmFullFiles: true, Channels: []oi.OpenChannel{{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"user", "peer"}, ScopeIDs: []string{"scope"}, AllowOriginalDelivery: true}}}
	preview, err := store.OpenConfiguration(b.ctx, 1, &input, false, docs)
	require.NoError(t, err)
	input.PreviewToken = preview.PreviewToken
	_, err = store.OpenConfiguration(b.ctx, 1, &input, true, docs)
	require.NoError(t, err)
	t.Logf("U03 released report.pdf bytes=%d SHA256=%s", size, sha)
	return size
}

func TestOpenPDFNativeQuestion(t *testing.T) {
	sandbox.ClearDockerBackendEnabledOverride()
	t.Cleanup(sandbox.ClearDockerBackendEnabledOverride)
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	for _, key := range []string{"OCTO_TEST_PDF_INPUT", "OCTO_TEST_PDF_ENCRYPTED"} {
		t.Run(key, func(t *testing.T) {
			input := os.Getenv(key)
			if input == "" && os.Getenv("WEKNORA_REQUIRE_INTEGRATION") != "1" {
				t.Skip("requires isolated office PDF corpus")
			}
			require.NotEmpty(t, input)
			model := &reportModel{teamModel: &teamModel{}}
			docs := &reportSource{&openManualSource{originalSourceFixture: &originalSourceFixture{file: input}}}
			chunks := &openManualChunks{}
			files := filesvc.NewLocalFileService(t.TempDir(), "")
			b := newTeamBot(t, teamScenario{pdf: true, mode: "off", originals: true, chatOverride: model, index: &reportIndex{}, documents: docs, chunks: chunks, files: files})
			chunks.repo = repository.NewChunkRepository(b.adapter.db)
			transport := &noUploadTransport{RoundTripper: b.platform}
			b.adapter.api.http.Transport = transport
			configureReportOffice(t, b)
			size := seedPDFRelease(t, b, docs)
			if key == "OCTO_TEST_PDF_INPUT" {
				require.Greater(t, size, int64(100<<20))
			}
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			initial, peak := mem.HeapAlloc, mem.HeapAlloc
			b.input("491", "user", reportQuestion, true)
			b.await("native PDF answer", func() bool {
				runtime.ReadMemStats(&mem)
				peak = max(peak, mem.HeapAlloc)
				_, done := b.finished.Load("octo:bot:491")
				return done && b.inputState("491") == "delivered"
			})
			t.Logf("U03 Go heap before=%d sampled peak=%d input=%d", initial, peak, size)
			require.Zero(t, transport.attempts.Load())
			model.mu.Lock()
			turns := append([]string(nil), model.turns...)
			model.mu.Unlock()
			require.Len(t, turns, 3)
			require.Contains(t, turns[1], "汽车报告")
			var replies []string
			for _, frame := range b.platform.snapshot() {
				if frame.Payload.Type == 0 || frame.Payload.Type == 17 {
					continue
				}
				require.Equal(t, 1, frame.Payload.Type)
				require.Equal(t, "491", frame.Payload.Reply.ID)
				require.Equal(t, "user", frame.Payload.Reply.Sender)
				replies = append(replies, frame.Payload.Content)
			}
			require.Len(t, replies, 1)
			if key == "OCTO_TEST_PDF_ENCRYPTED" {
				require.Contains(t, replies[0], "已加密")
				require.NotContains(t, replies[0], "转化量")
				return
			}
			require.Equal(t, 16, strings.Count(turns[2], "rendered_sha256"))
			for i := 15; i <= 30; i++ {
				require.Contains(t, turns[2], fmt.Sprintf("Page %d: AutoLab conversions = %d", i, 3100+i))
				require.Contains(t, replies[0], fmt.Sprintf("《汽车报告》第%d页转化量%d。", i, 3100+i))
			}
		})
	}
}
