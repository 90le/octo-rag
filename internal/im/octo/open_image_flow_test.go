//go:build docker_integration

package octo

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
)

const imageQuestion = "请使用知识库中的 008.bmp 原图制作一页汽车方案，核对来源和画面，只留在沙箱中，不要发送文件。"

type imageSource struct{ *originalSourceFixture }

func (s *imageSource) GetKnowledgeFile(ctx context.Context, id string) (io.ReadCloser, string, error) {
	r, _, err := s.originalSourceFixture.GetKnowledgeFile(ctx, id)
	return r, "008.bmp", err
}

type imageModel struct {
	*teamModel
	mu             sync.Mutex
	digest, script string
	turns          []string
}

func (m *imageModel) ChatStream(ctx context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	response := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, Content: "未完成。", FinishReason: "stop"}
	if types.CollaborationQueryFromContext(ctx) == imageQuestion {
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
			tool, args = "list_documents", `{"knowledge_base_id":"kb","keyword":"008.bmp","original":{"knowledge_id":"deck"}}`
		case 2:
			ref := regexp.MustCompile(`original://[a-f0-9-]{36}`).FindString(body)
			if ref != "" {
				tool, args = "read_file", fmt.Sprintf(`{"path":%q}`, ref)
			}
		case 3:
			// Never turn a free-form model response into a command. The only input
			// path accepted here is the one derived from the frozen test fixture.
			path := "/workspace/input/kb/" + m.digest + ".bmp"
			if strings.Contains(body, path) && strings.Contains(body, `"knowledge_id":"deck"`) && strings.Contains(body, `"sha256":"`+m.digest+`"`) {
				command := "python3 -c " + sandbox.ShellQuote(m.script) + " " + path + " " + m.digest
				payload, err := json.Marshal(map[string]string{"command": command})
				if err != nil {
					return nil, err
				}
				tool, args = "shell_exec", string(payload)
			}
		case 4:
			if strings.Contains(body, "U04=") && strings.Contains(body, ";end") {
				response.Content = "已核验一页演示稿，来源 008.bmp，仅临时保存。"
			}
		}
		if tool != "" {
			exists := false
			for _, spec := range opts.Tools {
				if spec.Function.Name == tool {
					exists = true
				}
			}
			if !exists {
				return nil, fmt.Errorf("office tool missing: %s", tool)
			}
			response.Content = ""
			response.FinishReason = "tool_calls"
			response.ToolCalls = []types.LLMToolCall{{ID: "image-" + tool, Type: "function", Function: types.FunctionCall{Name: tool, Arguments: args}}}
		}
	}
	out := make(chan types.StreamResponse, 1)
	out <- response
	close(out)
	return out, nil
}

func seedImageRelease(t *testing.T, b *teamBot, source *imageSource, digest string, office reportOffice) {
	t.Helper()
	db := b.adapter.db
	source.db = db
	token := utils.EncPrefix + "fixture"
	require.NoError(t, db.Exec("UPDATE octo_connections SET token=? WHERE account_id='account' AND tenant_id=1", token).Error)
	b.adapter.policy = runtimePolicy(db, b.adapter, "channel", 1, "account", token)
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{TenantID: 1, ID: "office", Name: "office", SandboxType: "docker", Config: office.cfg}).Error)
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 1, ID: "agent", Name: "Test", Config: types.CustomAgentConfig{SandboxConfigID: "office", KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}}).Error)
	const handle = "AbCdEfGhIjKlMnOpQrStUv"
	size := int64(len(source.data))
	require.NoError(t, db.Create(&types.StoredResource{ID: "source", Handle: handle, Size: size, TenantID: 1, Kind: "file", OriginalName: "008.bmp", PhysicalPath: "local://008.bmp", LocationHash: "fixture", ContentHash: digest}).Error)
	require.NoError(t, db.Create(&types.ResourceBinding{TenantID: 1, ResourceID: "source", OwnerID: "deck", OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile}).Error)
	require.NoError(t, db.Exec(`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,file_path,file_size,file_hash,updated_at)
VALUES ('deck',1,'kb','008.bmp','file','fixture','completed','enabled','008.bmp',?,?,?,CURRENT_TIMESTAMP)`, types.BuildResourcePath(handle), size, digest).Error)
	store := oi.NewStore(db)
	in := oi.OpenKnowledgeConfig{KnowledgeBaseIDs: []string{"kb"}, ConfirmFullFiles: true, Channels: []oi.OpenChannel{{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"user", "peer"}, ScopeIDs: []string{"scope"}, AllowOriginalDelivery: true}}}
	preview, err := store.OpenConfiguration(b.ctx, 1, &in, false, source)
	require.NoError(t, err)
	in.PreviewToken = preview.PreviewToken
	_, err = store.OpenConfiguration(b.ctx, 1, &in, true, source)
	require.NoError(t, err)
}

// TestOpenImageNativeQuestion runs the native channel with a scripted model,
// the registered tools and the real isolated office image. This test uses
// the shell grant; the installed skill path has its own integration case.
func TestOpenImageNativeQuestion(t *testing.T) {
	sandbox.ClearDockerBackendEnabledOverride()
	t.Cleanup(sandbox.ClearDockerBackendEnabledOverride)
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	cfg := sandbox.DefaultConfig()
	cfg.Type = sandbox.SandboxTypeDocker
	cfg.DockerHost = os.Getenv("DOCKER_INTEGRATION_HOST")
	cfg.DockerImage = os.Getenv("DOCKER_INTEGRATION_IMAGE")
	cfg.DefaultTimeout = 2 * time.Minute
	require.NotEmpty(t, cfg.DockerImage)
	office := reportOffice{cfg: &types.TenantSandboxConfig{ManagedProfile: "office", SandboxType: "docker", Docker: &types.DockerSandboxConfig{Host: cfg.DockerHost, Image: cfg.DockerImage, NetworkMode: "none"}}}
	resolver, err := sandbox.NewTenantSandboxResolver(sandbox.TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: sandbox.NewDisabledManager(), Store: sandbox.NewMemorySessionSandboxBindingStore(), Checker: sandbox.PermissiveSessionExistenceChecker{}, Loader: office, IMDiskVerifier: office,
	})
	require.NoError(t, err)
	raw, err := os.ReadFile(os.Getenv("OCTO_TEST_IMAGE_INPUT"))
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	script, err := os.ReadFile("../../../scripts/u04_office.py")
	require.NoError(t, err)
	model := &imageModel{teamModel: &teamModel{}, script: string(script), digest: digest}
	docs := &imageSource{&originalSourceFixture{data: raw}}
	files := filesvc.NewLocalFileService(t.TempDir(), "")
	b := newTeamBot(t, teamScenario{officeResolver: resolver, officePolicy: office, mode: "off", originals: true, index: &historyGateIndex{}, documents: docs, files: files, chatOverride: model})
	transport := &noUploadTransport{RoundTripper: b.platform}
	b.adapter.api.http.Transport = transport
	seedImageRelease(t, b, docs, digest, office)
	b.input("498", "user", imageQuestion, true)
	b.await("native image read and render", func() bool {
		_, done := b.finished.Load("octo:bot:498")
		return done && b.inputState("498") == "delivered"
	})
	require.Zero(t, transport.attempts.Load())
	model.mu.Lock()
	turns := append([]string(nil), model.turns...)
	model.mu.Unlock()
	require.Len(t, turns, 4, "%v", turns)
	require.Contains(t, turns[1], "original://")
	require.Contains(t, turns[2], digest)
	match := regexp.MustCompile(`U04=([A-Za-z0-9+/=]+);end`).FindStringSubmatch(turns[3])
	require.Len(t, match, 2, "%s", turns[3])
	page, err := base64.StdEncoding.DecodeString(match[1])
	require.NoError(t, err)
	require.Contains(t, string(page), "008.bmp")
	require.Contains(t, string(page), digest)
	replies := 0
	for _, frame := range b.platform.snapshot() {
		if frame.Payload.Type == 0 || frame.Payload.Type == 17 {
			continue
		}
		require.Equal(t, 1, frame.Payload.Type)
		require.Equal(t, "498", frame.Payload.Reply.ID)
		require.Equal(t, "user", frame.Payload.Reply.Sender)
		require.Contains(t, frame.Payload.Content, "008.bmp")
		require.NotContains(t, frame.Payload.Content, "U04=")
		replies++
	}
	require.Equal(t, 1, replies)
	out := os.Getenv("OCTO_TEST_U04_OUTPUT")
	require.NotEmpty(t, out)
	require.NoError(t, os.MkdirAll(out, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(out, "slide.html"), page, 0o600))
	t.Logf("U04 staged 008.bmp SHA256=%s, HTML bytes=%d, no attachment sent", digest, len(page))
}
