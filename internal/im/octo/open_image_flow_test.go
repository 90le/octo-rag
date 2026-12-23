//go:build docker_integration

package octo

import (
	"archive/zip"
	"bytes"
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
	"github.com/Tencent/WeKnora/internal/types/interfaces"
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
	mu     sync.Mutex
	digest string
	turns  []string
}

func (m *imageModel) ChatStream(ctx context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	response := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, Content: "未完成。", FinishReason: "stop"}
	if types.CollaborationQueryFromContext(ctx) == imageQuestion {
		for _, spec := range opts.Tools {
			if spec.Function.Name == "shell_exec" || spec.Function.Name == "shell_exec_async" {
				return nil, fmt.Errorf("unexpected general shell capability")
			}
		}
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
			// Only a verified input can be passed to the pinned skill. No script
			// content or general shell command is supplied by the model.
			path := "/workspace/input/kb/" + m.digest + ".bmp"
			if strings.Contains(body, path) && strings.Contains(body, `"knowledge_id":"doc://1"`) &&
				strings.Contains(body, `"knowledge_base_id":"kb://1"`) && strings.Contains(body, `"sha256":"`+m.digest+`"`) {
				payload, err := json.Marshal(map[string]any{"skill_name": "u04", "script": "run.py", "args": []string{path, m.digest}})
				if err != nil {
					return nil, err
				}
				tool, args = "execute_approved_skill", string(payload)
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
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 1, ID: "agent", Name: "Test", Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, SkillsSelectionMode: "selected", SelectedSkills: []string{"u04"}, SandboxConfigID: "office", KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}}).Error)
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

type officeArchiveStorage struct {
	interfaces.StorageBackendResolver
	files interfaces.FileService
}

func (s officeArchiveStorage) ResolveFileService(_ context.Context, tenant *types.Tenant, _ string, _ string, _ string) (interfaces.FileService, string, error) {
	if tenant == nil || tenant.ID != 1 {
		return nil, "", types.ErrIMSandboxDenied
	}
	return s.files, "", nil
}

func seedOfficeSkill(t *testing.T, b *teamBot, files interfaces.FileService, script []byte) {
	t.Helper()
	const instructions = "Render a single verified original with run.py."
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	for name, body := range map[string][]byte{"SKILL.md": []byte("---\nname: u04\ndescription: office slide\n---\n" + instructions), "run.py": script} {
		w, err := archive.Create(name)
		require.NoError(t, err)
		_, err = w.Write(body)
		require.NoError(t, err)
	}
	require.NoError(t, archive.Close())
	digest := fmt.Sprintf("%x", sha256.Sum256(data.Bytes()))
	ref, err := files.SaveBytes(b.ctx, data.Bytes(), 1, "u04.zip", false)
	require.NoError(t, err)
	db := b.adapter.db
	require.NoError(t, db.Create(&types.TenantSkillEntity{ID: "u04-install", TenantID: 1, SandboxConfigID: "office", CatalogID: "u04-catalog", Name: "u04", Version: "v1", Description: "office slide", Instructions: instructions, Enabled: true, Status: types.SkillStatusReady, BundleRef: ref, BundleSHA256: digest}).Error)
	require.NoError(t, db.Exec("INSERT INTO octo_skill_versions(tenant_id,catalog_id,bundle_sha256,bundle_ref,execution,version,description,instructions,created_at) VALUES(1,'u04-catalog',?,?,'sandbox','v1','office slide',?,CURRENT_TIMESTAMP)", digest, ref, instructions).Error)
	require.NoError(t, db.Exec("INSERT INTO octo_skill_grants(tenant_id,agent_id,catalog_id,bundle_sha256,execution,name,updated_at) VALUES(1,'agent','u04-catalog',?,'sandbox','u04',CURRENT_TIMESTAMP)", digest).Error)
}

// TestOpenImageNativeQuestion exercises the real registered approved-skill
// tool, temporary SQLite grants, local archive and isolated Docker environment.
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
	office.cfg.SkillImage = &types.SkillImageConfig{SnapshotID: cfg.DockerImage, OwnerFingerprint: sandbox.SkillOwnerFingerprint(office.cfg)}
	require.True(t, sandbox.SkillImageActive(office.cfg))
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
	model := &imageModel{teamModel: &teamModel{}, digest: digest}
	docs := &imageSource{&originalSourceFixture{data: raw}}
	files := filesvc.NewLocalFileService(t.TempDir(), "")
	b := newTeamBot(t, teamScenario{officeResolver: resolver, officePolicy: office, officeStorage: officeArchiveStorage{files: files}, mode: "off", originals: true, index: &historyGateIndex{}, documents: docs, files: files, chatOverride: model})
	transport := &noUploadTransport{RoundTripper: b.platform}
	b.adapter.api.http.Transport = transport
	seedImageRelease(t, b, docs, digest, office)
	seedOfficeSkill(t, b, files, script)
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
