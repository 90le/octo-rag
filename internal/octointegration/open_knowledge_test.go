package octointegration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
)

type openFixtureReader struct{}

func (openFixtureReader) GetKnowledgeFile(ctx context.Context, id string) (io.ReadCloser, string, error) {
	if tenant, _ := types.TenantIDFromContext(ctx); tenant != 1 || id != "file" {
		return nil, "", ErrInvalid
	}
	return io.NopCloser(strings.NewReader("abc")), "deck.pptx", nil
}

func openFixture(t *testing.T) (*Store, OpenKnowledgeConfig) {
	t.Helper()
	s := testStore(t)
	db := s.db
	require.NoError(t, db.Exec("INSERT INTO octo_connections(tenant_id,account_id,token,verified_identity,updated_at) VALUES (1,'acct',?,?,CURRENT_TIMESTAMP)", utils.EncPrefix+"fixture", `{"bot_uid":"bot"}`).Error)
	up, err := os.ReadFile("../../migrations/sqlite/000099_octo_open_knowledge.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(up)).Error)
	require.NoError(t, db.AutoMigrate(&types.StoredResource{}, &types.ResourceBinding{}))
	scope := createScope(t, s, 1, "acct", "group", "", false)
	require.NoError(t, db.Model(&Scope{}).Where("id = ?", scope.ID).Updates(map[string]any{"name_source": "octo", "verified_at": scope.CreatedAt, "sync_status": "verified", "member_questions_enabled": true}).Error)
	for _, q := range []string{
		"ALTER TABLE knowledge_bases ADD COLUMN name TEXT DEFAULT 'Knowledge'",
		"ALTER TABLE knowledge_bases ADD COLUMN type TEXT DEFAULT 'document'",
		"CREATE TABLE custom_agents(id TEXT, tenant_id INT, config TEXT, deleted_at DATETIME)",
		`INSERT INTO custom_agents VALUES ('alpha',1,'{"kb_selection_mode":"all"}',NULL)`,
		"CREATE TABLE im_channels(id TEXT, tenant_id INT, agent_id TEXT, name TEXT, credentials TEXT, platform TEXT, enabled BOOLEAN, deleted_at DATETIME)",
		`INSERT INTO im_channels VALUES ('channel',1,'alpha','test','{"account_id":"acct","bot_uid":"bot"}','octo',TRUE,NULL)`,
		`CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INT,knowledge_base_id TEXT,title TEXT,type TEXT,channel TEXT,parse_status TEXT,enable_status TEXT,file_name TEXT,file_path TEXT,file_hash TEXT,folder_path TEXT,metadata TEXT,updated_at DATETIME,deleted_at DATETIME,octo_lifecycle TEXT,octo_content_revision INT DEFAULT 0)`,
		`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,type,parse_status,enable_status,file_name,file_path,updated_at)
   VALUES ('file',1,'kb-a','file','completed','enabled','deck.pptx','resource://AbCdEfGhIjKlMnOpQrStUv',CURRENT_TIMESTAMP),
          ('legacy',1,'kb-a','file','completed','enabled','legacy.pdf','local://legacy.pdf',CURRENT_TIMESTAMP),
          ('disabled',1,'kb-a','file','completed','disabled','hidden.pdf','',CURRENT_TIMESTAMP)`,
	} {
		require.NoError(t, db.Exec(q).Error)
	}
	require.NoError(t, db.Create(&types.StoredResource{ID: "src", Handle: "AbCdEfGhIjKlMnOpQrStUv", Size: 3, TenantID: 1, Kind: "file", PhysicalPath: "local://file", LocationHash: "fixed"}).Error)
	require.NoError(t, db.Create(&types.ResourceBinding{TenantID: 1, ResourceID: "src", OwnerID: "file", OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile}).Error)
	return s, OpenKnowledgeConfig{KnowledgeBaseIDs: []string{"kb-a"}, ConfirmFullFiles: true, Channels: []OpenChannel{
		{ChannelID: "channel", AgentID: "alpha", AccountID: "acct", BotUID: "bot", EmployeeUIDs: []string{"alice"}, ScopeIDs: []string{scope.ID}, Private: true},
	}}
}

func TestOpenKnowledgePublicationSnapshot(t *testing.T) {
	s, in := openFixture(t)
	ctx := t.Context()
	var conn Connection
	read := func() Connection {
		var live Connection
		require.NoError(t, s.db.Where("tenant_id=1 AND account_id='acct'").Take(&live).Error)
		return live
	}
	conn = read()
	require.Empty(t, conn.OpenKnowledgeRevision)
	preview, err := s.OpenConfiguration(ctx, 1, &in, false, openFixtureReader{})
	require.NoError(t, err)
	require.Len(t, preview.AvailableChannels, 1)
	require.Len(t, preview.AvailableLibraries, 1)
	require.Len(t, preview.Files, 2)
	require.Equal(t, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", preview.Files[0].SHA256)
	require.Empty(t, preview.Files[1].SHA256)
	require.Empty(t, read().OpenKnowledgeRevision)
	_, err = s.OpenConfiguration(ctx, 1, &in, true, openFixtureReader{})
	require.ErrorIs(t, err, errStalePreview)
	in.PreviewToken = preview.PreviewToken
	saved, err := s.OpenConfiguration(ctx, 1, &in, true, openFixtureReader{})
	require.NoError(t, err)
	require.NotEmpty(t, saved.Revision)
	conn = read()
	require.Equal(t, saved.Revision, conn.OpenKnowledgeRevision)
	_, err = s.OpenConfiguration(ctx, 1, &in, true, openFixtureReader{})
	require.ErrorIs(t, err, errStalePreview)
	resolve := func(scopeID string, private bool) (*OpenScope, error) {
		return s.ResolveOpenScope(ctx, conn, "channel", "alpha", "bot", scopeID, private)
	}
	group, err := resolve(in.Channels[0].ScopeIDs[0], false)
	require.NoError(t, err)
	require.Equal(t, []string{"kb-a"}, group.KnowledgeIDs)
	other, err := resolve("unbound", false)
	require.NoError(t, err)
	require.Nil(t, other)
	private, err := resolve("", true)
	require.NoError(t, err)
	require.Equal(t, saved.Revision, private.Revision)
	check := func() (string, error) { return s.CheckOpenOriginal(ctx, 1, private.Revision, "kb-a", "file", "src") }
	digest, err := check()
	require.NoError(t, err)
	require.Equal(t, preview.Files[0].SHA256, digest)
	handleDigest, err := s.CheckOpenOriginal(ctx, 1, private.Revision, "kb-a", "file", "resource://AbCdEfGhIjKlMnOpQrStUv")
	require.NoError(t, err)
	require.Equal(t, digest, handleDigest)
	loaded, err := s.OpenConfiguration(ctx, 1, nil, false, nil)
	require.NoError(t, err)
	require.Equal(t, preview.Files, loaded.Files)
	_, err = s.CheckOpenOriginal(ctx, 1, private.Revision, "kb-a", "legacy", "src")
	require.Error(t, err)
	require.NoError(t, s.db.Exec("UPDATE knowledges SET octo_content_revision=1 WHERE id='file'").Error)
	_, err = check()
	require.Error(t, err)
	_, err = resolve("", true)
	require.NoError(t, err, "a changed original must not block other knowledge")
	revoke := OpenKnowledgeConfig{Revision: saved.Revision, Channels: []OpenChannel{}, KnowledgeBaseIDs: []string{}}
	cleared, err := s.OpenConfiguration(ctx, 1, &revoke, false, nil)
	require.NoError(t, err)
	revoke.PreviewToken = cleared.PreviewToken
	_, err = s.OpenConfiguration(ctx, 1, &revoke, true, nil)
	require.NoError(t, err)
	require.Empty(t, read().OpenKnowledgeRevision)
	_, err = resolve("", true)
	require.Error(t, err)
	var auditCount int64
	require.NoError(t, s.db.Model(&types.AuditLog{}).Where("action = ?", "octo.open_knowledge.updated").Count(&auditCount).Error)
	require.Equal(t, int64(2), auditCount)
}

func TestOpenKnowledgeRejectsForgedBindings(t *testing.T) {
	s, base := openFixture(t)
	for name, change := range map[string]func(*OpenKnowledgeConfig){
		"foreign tenant":       func(c *OpenKnowledgeConfig) { c.KnowledgeBaseIDs = []string{"kb-b"} },
		"unknown scope":        func(c *OpenKnowledgeConfig) { c.Channels[0].ScopeIDs = []string{"unknown"} },
		"not confirmed":        func(c *OpenKnowledgeConfig) { c.ConfirmFullFiles = false },
		"fake bot":             func(c *OpenKnowledgeConfig) { c.Channels[0].BotUID = "other" },
		"bot in employee list": func(c *OpenKnowledgeConfig) { c.Channels[0].EmployeeUIDs = []string{"bot"} },
		"forged agent":         func(c *OpenKnowledgeConfig) { c.Channels[0].AgentID = "foreign" },
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(base)
			require.NoError(t, err)
			var input OpenKnowledgeConfig
			require.NoError(t, json.Unmarshal(raw, &input))
			change(&input)
			_, err = s.OpenConfiguration(t.Context(), 1, &input, false, openFixtureReader{})
			require.Error(t, err)
		})
	}
	require.NoError(t, s.db.Exec(`UPDATE custom_agents SET config='{"kb_selection_mode":"none"}'`).Error)
	_, err := s.OpenConfiguration(t.Context(), 1, &base, false, nil)
	require.Error(t, err)
}

func TestOpenKnowledgePreviewMatchesRuntimeIntersection(t *testing.T) {
	s, in := openFixture(t)
	ctx := t.Context()
	require.NoError(t, s.db.Exec("INSERT INTO knowledge_bases(id,tenant_id) VALUES('another',1)").Error)
	require.NoError(t, s.db.Exec(`UPDATE custom_agents SET config='{"kb_selection_mode":"selected","knowledge_bases":["kb-a"]}'`).Error)
	for _, empty := range [][]string{{}, {"another"}} {
		in.KnowledgeBaseIDs = empty
		_, err := s.OpenConfiguration(ctx, 1, &in, false, openFixtureReader{})
		require.Error(t, err)
	}
	in.KnowledgeBaseIDs = []string{"another", "kb-a"}
	p, err := s.OpenConfiguration(ctx, 1, &in, false, openFixtureReader{})
	require.NoError(t, err)
	require.Equal(t, []string{"kb-a"}, p.AvailableChannels[0].Eligible)
	require.Equal(t, []string{"kb-a"}, p.AvailableChannels[0].Effective)
	in.PreviewToken = p.PreviewToken
	_, err = s.OpenConfiguration(ctx, 1, &in, true, openFixtureReader{})
	require.NoError(t, err)
	var conn Connection
	require.NoError(t, s.db.First(&conn).Error)
	live, err := s.ResolveOpenScope(ctx, conn, "channel", "alpha", "bot", "", true)
	require.NoError(t, err)
	require.Equal(t, p.AvailableChannels[0].Effective, live.KnowledgeIDs)
	require.NoError(t, s.db.Exec(`UPDATE custom_agents SET config='{"kb_selection_mode":"all"}'`).Error)
	view, err := s.OpenConfiguration(ctx, 1, nil, false, nil)
	require.NoError(t, err)
	require.Empty(t, view.AvailableChannels[0].Effective)
	in.Revision = view.Revision
	fresh, err := s.OpenConfiguration(ctx, 1, &in, false, openFixtureReader{})
	require.NoError(t, err)
	require.Equal(t, []string{"another", "kb-a"}, fresh.AvailableChannels[0].Effective)
	_, err = s.OpenConfiguration(ctx, 1, &in, true, openFixtureReader{})
	require.ErrorIs(t, err, errStalePreview)
	_, err = s.ResolveOpenScope(ctx, conn, "channel", "alpha", "bot", "", true)
	require.Error(t, err)
}

type failingOpenReader struct{}

func (failingOpenReader) GetKnowledgeFile(context.Context, string) (io.ReadCloser, string, error) {
	return nil, "", io.ErrUnexpectedEOF
}

func TestOpenKnowledgePublishAtomicAndRevocable(t *testing.T) {
	s, in := openFixture(t)
	ctx := t.Context()
	_, err := s.OpenConfiguration(ctx, 1, &in, false, failingOpenReader{})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	proposal, err := s.OpenConfiguration(ctx, 1, &in, false, openFixtureReader{})
	require.NoError(t, err)
	in.PreviewToken = proposal.PreviewToken
	published, err := s.OpenConfiguration(ctx, 1, &in, true, openFixtureReader{})
	require.NoError(t, err)
	check := func() (string, error) { return s.CheckOpenOriginal(ctx, 1, published.Revision, "kb-a", "file", "src") }
	_, err = check()
	require.NoError(t, err)
	require.NoError(t, s.db.Exec("UPDATE resources SET expires_at=CURRENT_TIMESTAMP WHERE id='src'").Error)
	_, err = check()
	require.Error(t, err)
	require.NoError(t, s.db.Exec("UPDATE resources SET expires_at=NULL WHERE id='src'").Error)
	require.NoError(t, s.db.Exec("INSERT INTO knowledges(id,tenant_id,knowledge_base_id,type,enable_status,updated_at) VALUES ('new',1,'kb-a','file','enabled',CURRENT_TIMESTAMP)").Error)
	_, err = check()
	require.NoError(t, err, "unrelated new document cannot invalidate an existing source")
	_, err = s.CheckOpenOriginal(ctx, 1, published.Revision, "kb-a", "new", "src")
	require.Error(t, err)
	revoke := OpenKnowledgeConfig{Revision: published.Revision}
	preview, err := s.OpenConfiguration(ctx, 1, &revoke, false, nil)
	require.NoError(t, err)
	revoke.PreviewToken = preview.PreviewToken
	require.NoError(t, s.db.Migrator().DropTable(&types.AuditLog{}))
	_, err = s.OpenConfiguration(ctx, 1, &revoke, true, nil)
	require.Error(t, err)
	current, err := s.OpenConfiguration(ctx, 1, nil, false, nil)
	require.NoError(t, err)
	require.Equal(t, published.Revision, current.Revision)
	require.Equal(t, published.Files, current.Files)
	_, err = check()
	require.NoError(t, err)
}

// Legacy connection readers run against pre-activation schemas in both
// upgrade probes and old integrations. They must not order by a new column.
func TestOpenKnowledgeLegacyConnection(t *testing.T) {
	s := testStore(t)
	require.False(t, s.db.Migrator().HasColumn(&Connection{}, "open_knowledge_revision"))
	require.NoError(t, s.db.Exec("INSERT INTO octo_connections(tenant_id,account_id,token,verified_identity,updated_at) VALUES (1,'prior','fixture','{}',CURRENT_TIMESTAMP)").Error)
	var conn Connection
	require.NoError(t, s.db.Where("tenant_id = ? AND account_id = ?", 1, "prior").First(&conn).Error)
	require.Empty(t, conn.OpenKnowledgeRevision)
	live, err := s.ResolveOpenScope(t.Context(), conn, "channel", "alpha", "bot", "scope", false)
	require.NoError(t, err)
	require.Nil(t, live)
}

func TestOpenOriginalDeliveryChannelOverrides(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		raw                     map[string]any
		groupBlocked, dmBlocked bool
	}{
		{"unset", nil, false, false},
		{"explicit deny", map[string]any{"allow_file_delivery": false}, true, true},
		{"invalid", map[string]any{"allow_file_delivery": "true"}, true, true},
		{"dm deny", map[string]any{"allow_file_delivery": true, "dm_tools": map[string]any{"allow_file_delivery": false}}, false, true},
		{"group deny dominates", map[string]any{"allow_file_delivery": false, "dm_tools": map[string]any{"allow_file_delivery": true}}, true, true},
		{"unknown override", map[string]any{"dm_tools": nil}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.groupBlocked, OriginalDeliveryBlocked(tc.raw, false))
			require.Equal(t, tc.dmBlocked, OriginalDeliveryBlocked(tc.raw, true))
		})
	}
}

func TestLiveOriginalReadAndBatch(t *testing.T) {
	s, _ := openFixture(t)
	const rev = types.IMOriginalsLiveMode
	const hash = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1))
	ctx = types.WithIMOriginalScope(types.WithIMKnowledgeScope(ctx, []string{"kb-a"}), rev, []string{"kb-a"})
	exec := func(q string, args ...any) { t.Helper(); require.NoError(t, s.db.Exec(q, args...).Error) }
	exec("UPDATE resources SET content_hash=?", hash)
	exec("UPDATE knowledges SET folder_path='reports',file_hash=?", hash)
	exec("UPDATE knowledges SET file_path='local://1/legacy/old.pdf' WHERE id='legacy'")
	exec(`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,type,enable_status,title,metadata,updated_at)
		VALUES ('manual',1,'kb-a','manual','enabled','note','{"status":"publish","content":"abc","version":1}',CURRENT_TIMESTAMP)`)
	fs := originalTestFiles{"file": []byte("abc"), "manual": []byte("abc"), "legacy": []byte("abc")}
	calls := 0
	ctx = types.WithIMOriginalCheck(ctx, func(ctx context.Context, kb, doc, id string) (string, error) {
		calls++
		return s.CheckOpenOriginal(ctx, 1, rev, kb, doc, id)
	})
	var buf bytes.Buffer
	read := func(ctx context.Context, id string) (types.KnowledgeOriginalRef, error) {
		t.Helper()
		var k types.Knowledge
		require.NoError(t, s.db.Take(&k, "id=?", id).Error)
		buf.Reset()
		return s.ReadOriginal(ctx, fs, &k, 0, &buf)
	}
	ref, err := read(ctx, "file")
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Equal(t, "abc", buf.String())
	require.Equal(t, hash, ref.SHA256)
	require.Equal(t, "src", ref.ResourceID)
	require.Equal(t, rev, ref.PolicyRevision)
	for _, id := range []string{"src", "resource://AbCdEfGhIjKlMnOpQrStUv"} {
		require.NoError(t, s.VerifyOpenOriginalDigest(ctx, 1, rev, "kb-a", "file", id, hash))
		require.Error(t, s.VerifyOpenOriginalDigest(ctx, 1, rev, "kb-a", "file", id, strings.Repeat("0", 64)))
	}
	require.Error(t, s.VerifyOpenOriginalDigest(ctx, 1, rev, "kb-a", "file", "other", hash))
	require.Error(t, s.VerifyOpenOriginalDigest(ctx, 2, rev, "kb-a", "file", "src", hash))
	require.Error(t, s.VerifyOpenOriginalDigest(ctx, 1, rev, "kb-b", "file", "src", hash))
	outside := types.WithIMKnowledgeScope(ctx, []string{"other"})
	require.Error(t, s.VerifyOpenOriginalDigest(outside, 1, rev, "kb-a", "file", "src", hash))
	_, err = read(outside, "file")
	require.Error(t, err)
	require.Empty(t, buf.Bytes())
	fs["file"] = []byte("xyz")
	_, err = read(ctx, "file")
	require.Error(t, err)
	fs["file"] = []byte("abc")
	manual, err := read(ctx, "manual")
	require.NoError(t, err)
	require.Equal(t, "note.md", manual.Name)
	require.NoError(t, s.VerifyOpenOriginalDigest(ctx, 1, rev, "kb-a", "manual", manualExport, hash))
	legacy, err := read(ctx, "legacy")
	require.NoError(t, err)
	require.Equal(t, legacySource, legacy.ResourceID)
	require.NoError(t, s.VerifyOpenOriginalDigest(ctx, 1, rev, "kb-a", "legacy", legacySource, hash))
	entries := []types.OriginalBatchEntry{{Folder: "reports", Ref: ref}, {Folder: "reports", Ref: legacy}}
	checkBatch := func() error { return s.CheckOriginalBatch(ctx, 1, rev, "kb-a", entries) }
	require.NoError(t, checkBatch())
	entries[1].Folder = "other"
	require.Error(t, checkBatch())
	entries[1].Folder = "reports"
	exec("UPDATE knowledges SET octo_content_revision=2 WHERE id='file'")
	require.Error(t, checkBatch())
	updated, err := read(ctx, "file")
	require.NoError(t, err)
	require.NotEqual(t, ref.SourceRevision, updated.SourceRevision)
	entries[0].Ref = updated
	require.NoError(t, checkBatch())
	exec("UPDATE resources SET content_hash=''")
	_, err = read(ctx, "file")
	require.NoError(t, err, "valid document hash fallback")
	exec("UPDATE knowledges SET metadata=json_set(metadata,'$.status','draft') WHERE id='manual'")
	require.Error(t, s.VerifyOpenOriginalDigest(ctx, 1, rev, "kb-a", "manual", manualExport, hash))
	exec("UPDATE knowledges SET file_path='https://example.invalid/file' WHERE id='legacy'")
	require.Error(t, checkBatch())
	_, err = read(ctx, "legacy")
	require.ErrorIs(t, err, types.ErrOriginalNotReleased)
	exec("UPDATE resource_bindings SET owner_id='another'")
	_, err = read(ctx, "file")
	require.ErrorIs(t, err, types.ErrOriginalNotReleased)
	require.Empty(t, buf.Bytes())
}

func TestLiveOriginalDeniesRevokedSource(t *testing.T) {
	for _, change := range []string{
		"UPDATE resources SET lifecycle='temporary'", "UPDATE resources SET expires_at=CURRENT_TIMESTAMP",
		"UPDATE resources SET state='deleted'", "UPDATE resources SET deleted_at=CURRENT_TIMESTAMP",
		"UPDATE resources SET size=0", "UPDATE resources SET content_hash='bad'",
		"UPDATE resource_bindings SET relation='attachment'", "UPDATE resource_bindings SET tenant_id=2",
		"UPDATE knowledges SET enable_status='disabled'", "UPDATE knowledges SET deleted_at=CURRENT_TIMESTAMP",
		"UPDATE knowledges SET type='url'",
		"UPDATE knowledge_bases SET is_temporary=TRUE", "UPDATE knowledge_bases SET type='faq'",
		"UPDATE knowledge_bases SET deleted_at=CURRENT_TIMESTAMP",
	} {
		t.Run(change, func(t *testing.T) {
			s, _ := openFixture(t)
			require.NoError(t, s.db.Exec("UPDATE resources SET content_hash=?", strings.Repeat("a", 64)).Error)
			check := func() error {
				return s.VerifyOpenOriginalDigest(t.Context(), 1, types.IMOriginalsLiveMode, "kb-a", "file", "src", strings.Repeat("a", 64))
			}
			require.NoError(t, check())
			require.NoError(t, s.db.Exec(change).Error)
			require.Error(t, check())
		})
	}
}

func TestLiveOriginalMissingStore(t *testing.T) {
	for _, s := range []*Store{nil, {}} {
		_, err := s.LiveOriginal(t.Context(), 1, "kb", "doc")
		require.Error(t, err)
		_, err = s.CheckOpenOriginal(t.Context(), 1, types.IMOriginalsLiveMode, "kb", "doc", "src")
		require.Error(t, err)
	}
}
