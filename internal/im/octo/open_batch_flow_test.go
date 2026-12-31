package octo

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
)

const (
	batchSend     = "把 batch 里的资料都发我看看"
	batchContinue = "请继续把 batch 目录的所有原件按类别逐件发到本群，允许部分交付"
	batchArchive  = "请把 batch 目录的所有原件按类别打包发到本群"
)

// Only the ordinary model asks for the batch. The test never signs selections,
// dispatches files itself or replaces the production delivery journal.
type batchEntryModel struct {
	*teamModel
	mu         sync.Mutex
	step       int
	selections []string
}

func (m *batchEntryModel) ChatStream(_ context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "已核对批次。", Done: true, FinishReason: "stop"}
	var tool, args string
	switch m.step {
	case 0:
		tool, args = "list_documents", `{"knowledge_base_id":"kb","original":{"folder":"batch","batch":true}}`
	case 1:
		for _, msg := range slices.Backward(msgs) {
			if msg.Role != "tool" {
				continue
			}
			ref := regexp.MustCompile(`original://[a-f0-9-]{36}`).FindString(msg.Content)
			if ref != "" {
				m.selections = append(m.selections, ref)
				tool, args = "deliver_artifact", fmt.Sprintf(`{"selection":%q}`, ref)
			}
			break
		}
	}
	m.step++
	if tool != "" {
		found := false
		for _, def := range opts.Tools {
			if def.Function.Name == tool {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("no registered %s", tool)
		}
		r.Content = ""
		r.FinishReason = "tool_calls"
		r.ToolCalls = []types.LLMToolCall{{ID: "batch-" + tool, Type: "function", Function: types.FunctionCall{Name: tool, Arguments: args}}}
	}
	out := make(chan types.StreamResponse, 1)
	out <- r
	close(out)
	return out, nil
}

type batchSource struct {
	*openManualSource
	data     map[string][]byte
	failRead atomic.Bool
}

func (f *batchSource) GetKnowledgeFile(_ context.Context, id string) (io.ReadCloser, string, error) {
	if id == "source-07" && f.failRead.Swap(false) {
		return nil, "", io.ErrUnexpectedEOF
	}
	data, ok := f.data[id]
	if !ok {
		return nil, "", fmt.Errorf("unknown source %s", id)
	}
	return io.NopCloser(bytes.NewReader(data)), "case.md", nil
}

func (f *batchSource) ListPagedKnowledgeByKnowledgeBaseID(ctx context.Context, kb string, p *types.Pagination, filter types.KnowledgeListFilter) (*types.PageResult, error) {
	if kb != "kb" {
		return nil, errors.New("unexpected kb")
	}
	rows, total, err := repository.NewKnowledgeRepository(f.db).ListPagedKnowledgeByKnowledgeBaseID(ctx, 1, kb, p, filter)
	return &types.PageResult{Total: total, Data: rows}, err
}

func seedBatchRelease(t *testing.T, b *teamBot, docs *batchSource, root string) {
	t.Helper()
	db := b.adapter.db
	docs.db = db
	token := utils.EncPrefix + "fixture"
	require.NoError(t, db.Exec("UPDATE octo_connections SET token=? WHERE account_id='account' AND tenant_id=1", token).Error)
	b.adapter.policy = runtimePolicy(db, b.adapter, "channel", 1, "account", token)
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 1, ID: "agent", Name: "Test", Config: types.CustomAgentConfig{KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}}).Error)
	now := time.Now().UTC()
	hashes := map[string]bool{}
	for n := 0; n < 20; n++ {
		id := fmt.Sprintf("source-%02d", n)
		group := fmt.Sprintf("group-%d", n/5)
		folder := path.Join("batch", group, id)
		// The ordinary App suite has no Python corpus job. Keep running the
		// complete flow there too. The release evidence job must independently
		// read and compare the exact frozen T0443-1 bytes.
		v := min(n, 18)
		raw := []byte(fmt.Sprintf("# 汽车行业案例 %02d V%d\n\n转化量 %d。\n", v/2, v%2+1, 100+v))
		if root != "" {
			file, err := os.ReadFile(filepath.Join(root, group, id, "case.md"))
			require.NoError(t, err)
			require.Equal(t, raw, file)
			raw = file
		}
		docs.data[id] = raw
		digest := fmt.Sprintf("%x", sha256.Sum256(raw))
		hashes[digest] = true
		handle := fmt.Sprintf("AbCdEfGhIjKlMnOpQrSt%02d", n)
		require.NoError(t, db.Create(&types.StoredResource{ID: id, Handle: handle, Size: int64(len(raw)), TenantID: 1, Kind: "file", OriginalName: "case.md", PhysicalPath: "local://" + id, LocationHash: "fixture-" + id, ContentHash: digest}).Error)
		require.NoError(t, db.Create(&types.ResourceBinding{TenantID: 1, ResourceID: id, OwnerID: id, OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile}).Error)
		require.NoError(t, db.Exec(`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,file_path,file_size,file_hash,folder_path,updated_at)
   VALUES (?,1,'kb','case.md','file','fixture','completed','enabled','case.md',?,?,?,?,CURRENT_TIMESTAMP)`, id, types.BuildResourcePath(handle), len(raw), digest, folder).Error)
		doc, err := docs.GetKnowledgeByIDOnly(b.ctx, id)
		require.NoError(t, err)
		version := min(n, 18)%2 + 1
		life := types.KnowledgeLifecycle{Revision: int64(version), State: "approved", Version: fmt.Sprintf("v%d", version), Product: "AutoLab", Owner: "owner", SourceRef: fmt.Sprintf("series-%02d", min(n, 18)/2), SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: now, ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour), Fingerprint: types.KnowledgeFingerprint(doc)}
		encoded, err := json.Marshal(life)
		require.NoError(t, err)
		require.NoError(t, db.Exec("UPDATE knowledges SET octo_lifecycle=? WHERE id=?", string(encoded), id).Error)
	}
	require.Len(t, hashes, 19)
	require.Equal(t, docs.data["source-18"], docs.data["source-19"])
	store := oi.NewStore(db)
	input := oi.OpenKnowledgeConfig{KnowledgeBaseIDs: []string{"kb"}, ConfirmFullFiles: true, Channels: []oi.OpenChannel{{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"user", "peer"}, ScopeIDs: []string{"scope"}, AllowOriginalDelivery: true}}}
	preview, err := store.OpenConfiguration(b.ctx, 1, &input, false, docs)
	require.NoError(t, err)
	input.PreviewToken = preview.PreviewToken
	_, err = store.OpenConfiguration(b.ctx, 1, &input, true, docs)
	require.NoError(t, err)
}

// Intercept only the native platform transport. A missing seventh response
// means bytes may have reached the group. A failed eighth presign cannot.
type (
	batchUpload struct {
		name string
		data []byte
	}
	batchTransport struct {
		bot      *teamBot
		mu       sync.Mutex
		mode     string
		presign  int
		failRead *atomic.Bool
		last     string
		receipt  string
		uploads  []batchUpload
	}
)

func (p *batchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case req.URL.Path == "/v1/bot/upload/presigned":
		p.presign++
		if p.presign == 1 && p.failRead != nil {
			p.failRead.Store(true)
		}
		p.last = req.URL.Query().Get("filename")
		size, err := strconv.Atoi(req.URL.Query().Get("fileSize"))
		if err != nil {
			return nil, err
		}
		if p.mode == "resume" && p.presign == 8 {
			return fileResponse(403, nil), nil
		}
		if p.mode == "revoke" || p.mode == "revoke-partial" {
			if err := p.bot.adapter.db.Exec("UPDATE knowledges SET enable_status='disabled' WHERE id='source-19'").Error; err != nil {
				return nil, err
			}
		}
		return fileResponse(200, map[string]any{"data": filePresignFixture(size)}), nil
	case req.Method == http.MethodPut && req.URL.String() == testCOSURL:
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		p.uploads = append(p.uploads, batchUpload{p.last, data})
		return fileResponse(200, nil), nil
	case req.URL.Path == "/v1/bot/sendMessage" && p.mode == "unknown" && len(p.uploads) == 7:
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(data))
		var frame teamFrame
		if err = json.Unmarshal(data, &frame); err != nil {
			return nil, err
		}
		if frame.Payload.Type == 8 {
			resp, err := p.bot.platform.RoundTrip(req)
			if err != nil {
				return nil, err
			}
			var result struct {
				ID string `json:"message_id"`
			}
			err = json.NewDecoder(resp.Body).Decode(&result)
			_ = resp.Body.Close()
			if err != nil {
				return nil, err
			}
			p.receipt = result.ID
			return nil, errors.New("simulated missing receipt")
		}
	}
	return p.bot.platform.RoundTrip(req)
}

func (p *batchTransport) snapshot() ([]batchUpload, int, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.uploads), p.presign, p.receipt
}

type batchManifestProbe struct {
	Folder string `json:"folder"`
	Items  []struct {
		Category    string `json:"category"`
		Folder      string `json:"folder"`
		KnowledgeID string `json:"knowledge_id"`
		Version     string `json:"version"`
		Name        string `json:"name"`
		Path        string `json:"path"`
		SHA         string `json:"sha256"`
		Size        int64  `json:"size"`
	} `json:"items"`
}

func checkBatchItems(t *testing.T, raw []byte, docs *batchSource) map[string]string {
	t.Helper()
	var m batchManifestProbe
	require.NoError(t, json.Unmarshal(raw, &m))
	require.Equal(t, "batch", m.Folder)
	require.Len(t, m.Items, 20)
	paths := map[string]string{}
	seen := map[string]bool{}
	for i, item := range m.Items {
		id := fmt.Sprintf("source-%02d", i)
		category := fmt.Sprintf("group-%d", i/5)
		require.Equal(t, id, item.KnowledgeID)
		require.Equal(t, category, item.Category)
		require.Equal(t, path.Join("batch", category, id), item.Folder)
		require.Equal(t, "case.md", item.Name)
		require.Equal(t, fmt.Sprintf("v%d", min(i, 18)%2+1), item.Version)
		require.Equal(t, int64(len(docs.data[id])), item.Size)
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(docs.data[id])), item.SHA)
		require.Equal(t, category, path.Dir(item.Path))
		require.True(t, strings.HasSuffix(item.Path, "-"+item.Version+"-case.md"))
		if seen[item.SHA] {
			require.Equal(t, paths[item.Path], item.SHA)
		}
		paths[item.Path] = item.SHA
		seen[item.SHA] = true
	}
	require.Len(t, paths, 19)
	require.Len(t, seen, 19)
	return paths
}

func checkBatchZip(t *testing.T, upload batchUpload, docs *batchSource, hash string) {
	t.Helper()
	require.Len(t, hash, 64)
	require.Equal(t, "originals-"+hash[:12]+".zip", upload.name)
	archive, err := zip.NewReader(bytes.NewReader(upload.data), int64(len(upload.data)))
	require.NoError(t, err)
	require.Len(t, archive.File, 20)
	var manifest []byte
	got := map[string]string{}
	for _, file := range archive.File {
		f, err := file.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(f)
		require.NoError(t, f.Close())
		require.NoError(t, err)
		if file.Name == "manifest.json" {
			manifest = data
			continue
		}
		require.NotContains(t, got, file.Name)
		got[file.Name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	require.Equal(t, checkBatchItems(t, manifest, docs), got)
	require.Equal(t, hash, fmt.Sprintf("%x", sha256.Sum256(manifest)))
}

func batchReply(t *testing.T, b *teamBot, id string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"type": 1, "content": "@bot " + batchContinue,
		"mention": wire.Mention{UIDs: []string{"bot"}, Entities: []wire.Entity{{UID: "bot", Length: 4}}},
		"reply":   map[string]any{"message_id": "501", "from_uid": "user", "payload": map[string]any{"type": 1, "content": batchSend}},
	})
	require.NoError(t, err)
	msg, err := b.adapter.Normalize(&wire.Message{ID: id, Sender: "user", Channel: b.channel, ChannelType: b.kind, Payload: payload})
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.NoError(t, b.adapter.accept(b.ctx, msg, b.handle))
}

func TestOpenBatchNativeQuestion(t *testing.T) {
	t.Parallel()
	root := os.Getenv("OCTO_TEST_BATCH_DIR")
	if os.Getenv("OCTO_TEST_BATCH_EVIDENCE") != "" {
		require.NotEmpty(t, root, "cannot produce release evidence without the frozen corpus")
	}
	type evidence struct {
		Paths             map[string]string `json:"relative_path_sha256,omitempty"`
		Manifest          string            `json:"manifest_sha256,omitempty"`
		Sent              int               `json:"sent"`
		AfterInterruption int               `json:"after_interruption,omitempty"`
	}
	var reportMu sync.Mutex
	report := map[string]evidence{}
	t.Cleanup(func() {
		if out := os.Getenv("OCTO_TEST_BATCH_EVIDENCE"); out != "" && !t.Failed() {
			reportMu.Lock()
			defer reportMu.Unlock()
			require.Len(t, report, 5)
			data, err := json.MarshalIndent(report, "", "  ")
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(out, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(out, "U10-batch.json"), data, 0o600))
		}
	})
	for _, mode := range []string{"zip", "resume", "unknown", "revoke", "revoke-partial", "read-error", "list-only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			model := &batchEntryModel{teamModel: &teamModel{}}
			docs := &batchSource{openManualSource: &openManualSource{originalSourceFixture: &originalSourceFixture{}}, data: map[string][]byte{}}
			files := filesvc.NewLocalFileService(t.TempDir(), "")
			b := newTeamBot(t, teamScenario{batch: true, mode: "off", originals: true, chatOverride: model, index: &historyGateIndex{}, documents: docs, files: files})
			b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
			seedBatchRelease(t, b, docs, root)
			transport := &batchTransport{bot: b, mode: mode}
			if mode == "read-error" {
				transport.failRead = &docs.failRead
			}
			b.adapter.api.http.Transport = transport
			db := b.adapter.db
			ask := func(id, question string) {
				model.mu.Lock()
				model.step = 0
				model.mu.Unlock()
				if question == batchContinue {
					batchReply(t, b, id)
				} else {
					b.input(id, "user", question, true)
				}
				b.await("batch reply "+id, func() bool {
					_, done := b.finished.Load("octo:bot:" + id)
					state := b.inputState(id)
					return done && (state == "delivered" || state == "failed")
				})
			}
			question := batchSend
			if mode == "zip" || mode == "revoke" {
				question = batchArchive
			}
			if mode == "list-only" {
				question = "只列出 batch 目录的原件清单，不要发送"
			}
			ask("501", question)
			model.mu.Lock()
			selections := slices.Clone(model.selections)
			model.mu.Unlock()
			require.Len(t, selections, 1, "registered entry model must obtain a batch reference")
			uploads, attempts, receipt := transport.snapshot()
			if mode == "list-only" {
				require.Zero(t, attempts)
				require.Empty(t, uploads)
				reportMu.Lock()
				report[mode] = evidence{}
				reportMu.Unlock()
				return
			}
			var snapshot struct {
				Manifest      string
				ManifestHash  string
				RootMessageID string
			}
			require.NoError(t, db.Table("octo_original_batches").Where("source_message_id = ?", "octo:bot:501").Take(&snapshot).Error)
			require.Equal(t, "octo:bot:501", snapshot.RootMessageID)
			require.Equal(t, snapshot.ManifestHash, fmt.Sprintf("%x", sha256.Sum256([]byte(snapshot.Manifest))))
			paths := checkBatchItems(t, []byte(snapshot.Manifest), docs)
			ev := evidence{Paths: paths, Manifest: snapshot.ManifestHash}
			if mode == "revoke" || mode == "revoke-partial" {
				require.Equal(t, 1, attempts)
				require.Empty(t, uploads, "revoked before upload")
				if mode == "revoke" {
					reportMu.Lock()
					report[mode] = ev
					reportMu.Unlock()
				}
				return
			}
			if mode == "zip" {
				require.Len(t, uploads, 1)
				checkBatchZip(t, uploads[0], docs, snapshot.ManifestHash)
			} else {
				expected := 7
				if mode == "resume" || mode == "read-error" {
					expected = 18
					if mode == "resume" {
						require.Equal(t, 19, attempts)
					} else {
						require.Equal(t, 18, attempts)
					}
					var reply string
					for _, frame := range b.platform.snapshot() {
						reply += frame.Payload.Content
					}
					require.Contains(t, reply, "平台已接受 18 个文件")
					require.Contains(t, reply, "1 个文件发送失败（case.md）")
					require.Len(t, uploads, expected)
					require.Equal(t, docs.data["source-08"], uploads[7].data)
					require.Equal(t, docs.data["source-18"], uploads[17].data)
				}
				require.Len(t, uploads, expected)
				ev.AfterInterruption = len(uploads)
				b.input("501", "user", question, true)
				duplicate, _, _ := transport.snapshot()
				require.Len(t, duplicate, expected, "repeated incoming message must be idempotent")
				if mode == "unknown" {
					require.NotEmpty(t, receipt)
					ask("502", batchContinue)
					waiting, _, _ := transport.snapshot()
					require.Len(t, waiting, 7, "no resend before receipt reconciliation")
					hash := fmt.Sprintf("%x", sha256.Sum256(uploads[6].data))
					updated := db.Model(&fileDeliveryEntry{}).Where("tenant_id=1 AND channel_id='channel' AND source_message_id=? AND state='unknown' AND content_hash=?", "octo:bot:501", hash).
						Updates(map[string]any{"state": "sent", "platform_message_id": receipt})
					require.NoError(t, updated.Error)
					require.EqualValues(t, 1, updated.RowsAffected)
				}
				ask("503", batchContinue)
				uploads, _, _ = transport.snapshot()
				require.Len(t, uploads, 19)
				got := map[string]string{}
				for _, u := range uploads {
					require.NotContains(t, got, u.name)
					got[u.name] = fmt.Sprintf("%x", sha256.Sum256(u.data))
				}
				for k, digest := range paths {
					require.Equal(t, digest, got[strings.ReplaceAll(k, "/", "-")])
				}
			}
			var receipts []fileDeliveryEntry
			require.NoError(t, db.Where("tenant_id=1 AND channel_id='channel' AND file_key <> ? AND state='sent'", fileDeliveryTurnKey).Find(&receipts).Error)
			require.Len(t, receipts, len(uploads))
			for _, r := range receipts {
				require.NotEmpty(t, r.PlatformMessageID)
			}
			sent := 0
			for _, frame := range b.platform.snapshot() {
				require.NotContains(t, frame.Payload.Content, "original://")
				if frame.Payload.Type == 8 {
					require.Equal(t, "group", frame.Channel)
					require.Equal(t, "user", frame.Payload.Reply.Sender)
					sent++
				}
			}
			require.Equal(t, len(uploads), sent)
			ev.Sent = sent
			if mode != "read-error" {
				reportMu.Lock()
				report[mode] = ev
				reportMu.Unlock()
			}
			t.Logf("U10 mode=%s logical=20 distinct=19 uploads=%d sent=%d manifest=%s", mode, len(uploads), sent, snapshot.ManifestHash)
		})
	}
}

func TestOpenBatchNativePrivacyAndNegation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, question string
		private        bool
	}{
		{"private-only", "请把 batch 目录的所有原件按类别打包只私发给我", true},
		{"negative", "请把 batch 目录的所有原件按类别打包，但别发到本群", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			model := &batchEntryModel{teamModel: &teamModel{}}
			docs := &batchSource{openManualSource: &openManualSource{originalSourceFixture: &originalSourceFixture{}}, data: map[string][]byte{}}
			files := filesvc.NewLocalFileService(t.TempDir(), "")
			b := newTeamBot(t, teamScenario{batch: true, mode: "off", cards: true, originals: true, chatOverride: model, index: &historyGateIndex{}, documents: docs, files: files})
			b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
			// This release permits group questions only; a private-only order cannot
			// silently become a group attachment when the recipient DM is unavailable.
			seedBatchRelease(t, b, docs, os.Getenv("OCTO_TEST_BATCH_DIR"))
			transport := &batchTransport{bot: b, mode: tc.name}
			b.adapter.api.http.Transport = transport
			b.input("507", "user", tc.question, true)
			b.await("batch negative reply", func() bool { return b.inputState("507") == "delivered" })
			model.mu.Lock()
			count := len(model.selections)
			model.mu.Unlock()
			require.Equal(t, 1, count, "entry model attempted delivery of a selected batch")
			uploads, presigns, _ := transport.snapshot()
			require.Zero(t, presigns)
			require.Empty(t, uploads)
			frames := b.platform.snapshot()
			require.NotEmpty(t, frames)
			for _, f := range frames {
				require.NotEqual(t, 8, f.Payload.Type)
				require.NotContains(t, f.Payload.Content, "original://")
				if tc.private {
					raw, err := json.Marshal(f)
					require.NoError(t, err)
					for _, forbidden := range []string{"batch", "source-", "case.md", "group-", "原件", "原始", "original://"} {
						require.NotContains(t, string(raw), forbidden)
					}
				}
			}
		})
	}
}
