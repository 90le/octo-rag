package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	fileService "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestParentReadsOnlyDeliveredArtifactsWithOriginalStorage(t *testing.T) {
	catalog, db := newResourceCatalogForTest(t)
	require.NoError(t, db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}, &types.MessageArtifactRecord{}))
	require.NoError(t, db.Exec(`CREATE TABLE sessions (
 id TEXT PRIMARY KEY, tenant_id INTEGER, user_id TEXT, deleted_at DATETIME)`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE messages (
 id TEXT PRIMARY KEY, session_id TEXT, role TEXT, deleted_at DATETIME)`).Error)
	scope := collaboration.Scope{ID: "parent-answer", SessionID: "parent", TenantID: 7, UserID: "alice"}
	r := collaboration.New(collaboration.NewStore(db), nil)
	b, err := r.AcquireParent(t.Context(), scope)
	require.NoError(t, err)
	memory := &webPageMemoryFiles{objects: map[string]string{}}
	fs := fileService.NewResourceCatalogFileService(memory, catalog)
	refs := map[string]string{}
	for _, name := range []string{"parent", "child", "sibling", "cancelled", "failed", "interrupted", "unrelated", "foreign", "deleted"} {
		user := "alice"
		if name == "foreign" {
			user = "bob"
		}
		require.NoError(t, db.Exec("INSERT INTO sessions(id,tenant_id,user_id) VALUES(?,7,?)", name, user).Error)
		require.NoError(t, db.Exec("INSERT INTO messages(id,session_id,role) VALUES(?,?,'assistant')",
			name+"-answer", name).Error)
		ref, err := fs.SaveBytes(t.Context(), []byte("# Chapter\n"+name+" text\nlast line"), 7, name+".md", false)
		require.NoError(t, err)
		refs[name] = ref
		records := types.NewMessageArtifactRecords(name, name+"-answer", types.MessageArtifacts{{
			URL: ref, FileName: "report.md", FileType: ".md",
		}})
		require.NoError(t, db.Create(&records).Error)
	}
	require.NoError(t, db.Exec("UPDATE message_artifacts SET deleted_at = CURRENT_TIMESTAMP "+
		"WHERE session_id = 'deleted'").Error)
	require.NoError(t, r.Store.Change(b.Context(t.Context()), scope, func(g *collaboration.Group) error {
		for _, name := range []string{"child", "sibling", "cancelled", "failed", "interrupted", "foreign", "deleted"} {
			state := "succeeded"
			if name == "failed" || name == "interrupted" {
				// Failure and cancellation can preserve MessageID for transcript cleanup.
				// Persisted bytes alone must not grant the parent a result.
				state = name
			}
			g.Members = append(g.Members, &collaboration.Member{
				ID: name, Name: name, SessionID: name,
				Runs: []*collaboration.Run{{
					ID: name + "-run", State: state, CancelRequested: name == "cancelled", Result: collaboration.Result{MessageID: name + "-answer"},
				}},
			})
		}
		return nil
	}))
	require.NoError(t, db.Model(&types.StoredResource{}).
		Where("handle = ?", strings.TrimPrefix(refs["child"], "resource://")).
		Update("storage_backend_id", "original").Error)
	var lastBackend string
	source := &agentArtifactFiles{
		db: db, catalog: catalog, binding: b, sessionID: "parent",
		files: func(_ context.Context, backend string) (interfaces.FileService, error) {
			lastBackend = backend
			return fs, nil
		},
	}
	tool := tools.NewReadFileTool(nil).WithArtifacts(source)
	read := func(path string) *types.ToolResult {
		result, err := tool.Execute(t.Context(), []byte(`{"path":"`+path+`","offset":2,"limit":1}`))
		require.NoError(t, err)
		return result
	}
	got := read(refs["child"])
	require.True(t, got.Success, got.Error)
	require.Contains(t, got.Output, "child text")
	require.Equal(t, "original", lastBackend)
	require.Equal(t, 3, got.Data["next_offset"])
	require.True(t, read(refs["parent"]).Success)
	sibling := read(refs["sibling"])
	require.True(t, sibling.Success, sibling.Error)
	require.Contains(t, sibling.Output, "sibling text")
	reads := memory.reads
	for _, ref := range []string{refs["cancelled"], refs["failed"], refs["interrupted"], refs["unrelated"], refs["foreign"], refs["deleted"], "sandbox:../report.md"} {
		require.False(t, read(ref).Success, ref)
	}
	require.Equal(t, reads, memory.reads, "unauthorized references must not reach file storage")
	ambiguous := read("sandbox:report.md")
	require.False(t, ambiguous.Success)
	require.Contains(t, ambiguous.Error, "multiple generated files")
	require.NoError(t, db.Exec("UPDATE message_artifacts SET file_name='chapter.md' WHERE session_id='child'").Error)
	require.True(t, read("sandbox:chapter.md").Success)
	// A recovered engine binds a new reader, using persisted rows rather than a byte cache.
	later := *source
	content, err := later.Read(t.Context(), refs["child"])
	require.NoError(t, err)
	require.Contains(t, string(content), "child text")
	require.NoError(t, r.Cancel(t.Context(), scope))
	_, err = later.Read(t.Context(), refs["child"])
	require.Error(t, err, "cancelled parents cannot retain read capability")
}

type imArtifactResolver struct {
	interfaces.StorageBackendResolver
	fs   interfaces.FileService
	last string
}

func (r *imArtifactResolver) ResolveFileService(_ context.Context, tenant *types.Tenant, backend, _, _ string) (interfaces.FileService, string, error) {
	if tenant.ID != 7 {
		return nil, "", types.ErrIMSandboxDenied
	}
	r.last = backend
	return r.fs, "local", nil
}

func TestIMArtifactReadScopeAndRevocation(t *testing.T) {
	catalog, db := newResourceCatalogForTest(t)
	require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, db.Exec("CREATE TABLE sessions(id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)").Error)
	require.NoError(t, db.Exec("CREATE TABLE messages(id TEXT PRIMARY KEY, session_id TEXT, role TEXT, deleted_at DATETIME)").Error)
	require.NoError(t, db.Exec("INSERT INTO sessions VALUES ('main',7,NULL),('other',7,NULL),('foreign',8,NULL)").Error)
	memory := &webPageMemoryFiles{objects: map[string]string{}}
	fs := fileService.NewResourceCatalogFileService(memory, catalog)
	resolver := &imArtifactResolver{fs: fs}
	svc := &agentService{db: db, storageResolver: resolver}
	add := func(sid, id, name, role string) string {
		require.NoError(t, db.Exec("INSERT INTO messages VALUES(?,?,?,NULL)", id, sid, role).Error)
		ref, err := fs.SaveBytes(t.Context(), []byte(id), 7, id+".txt", false)
		require.NoError(t, err)
		rows := types.NewMessageArtifactRecords(sid, id, types.MessageArtifacts{{URL: ref, FileName: name, FileSize: int64(len(id)), ContentHash: artifactContentHash([]byte(id))}})
		require.NoError(t, db.Create(&rows).Error)
		return ref
	}
	one := add("main", "first", "note.md", "assistant")
	other := add("other", "second", "note.md", "assistant")
	foreign := add("foreign", "third", "note.md", "assistant")
	input := add("main", "user", "input.md", "user")
	ctx := types.WithSessionID(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), "main")
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "actor"})
	grantOK, sourceOK := true, true
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{SessionID: "main", TenantID: 7, ConfigID: "cfg", AllowFileDelivery: true, Revalidate: func(context.Context) error {
		if !grantOK {
			return types.ErrIMSandboxDenied
		}
		return nil
	}})
	ctx = WithIMSessionArtifactVerifier(ctx, func(_ context.Context, a types.MessageArtifactRecord) error {
		if !sourceOK || a.SessionID != "main" {
			return types.ErrIMSandboxDenied
		}
		return nil
	})
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	grant.AllowFileDelivery = false
	denied := types.WithIMSandboxGrant(ctx, grant)
	registry := tools.NewToolRegistry()
	svc.registerIMArtifactReader(denied, registry, "main")
	_, err := registry.GetTool("read_file")
	require.Error(t, err)
	existing := tools.NewReadFileTool(nil).WithAttachments(imExistingReaders{}).WithKnowledgeResources(imExistingReaders{})
	registry.RegisterTool(existing)
	before := existing.Description()
	svc.registerIMArtifactReader(denied, registry, "main")
	require.Equal(t, before, existing.Description())
	for _, path := range []string{"attachment://", one} {
		raw, _ := json.Marshal(map[string]string{"path": path})
		result, err := existing.Execute(denied, raw)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Contains(t, result.Output, "existing.txt")
	}
	require.NotContains(t, existing.Description(), "sandbox:<filename>")
	registry = tools.NewToolRegistry()
	svc.registerIMArtifactReader(ctx, registry, "main")
	reader, err := registry.GetTool("read_file")
	require.NoError(t, err)
	read := func(call context.Context, path string) *types.ToolResult {
		raw, err := json.Marshal(map[string]string{"path": path})
		require.NoError(t, err)
		got, err := reader.Execute(call, raw)
		require.NoError(t, err)
		return got
	}
	got := read(ctx, "sandbox:note.md")
	require.True(t, got.Success, got.Error)
	require.Contains(t, got.Output, "first")
	require.Empty(t, resolver.last)
	require.NoError(t, db.Model(&types.StoredResource{}).Where("handle = ?", strings.TrimPrefix(one, "resource://")).Update("storage_backend_id", "named-local").Error)
	require.True(t, read(ctx, one).Success)
	require.Equal(t, "named-local", resolver.last)
	reads := memory.reads
	for _, path := range []string{"sandbox:../note.md", "sandbox://note.md", "sandbox:..%2Fnote.md", "sandbox:%5Cnote.md", "sandbox:..", "resource://invalid", other, foreign, input} {
		require.False(t, read(ctx, path).Success, path)
	}
	for _, call := range []context.Context{
		types.WithSessionID(ctx, "other"), context.WithValue(ctx, types.TenantIDContextKey, uint64(8)),
		context.WithValue(ctx, types.SessionTenantIDContextKey, uint64(8)), types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "actor"}),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "stranger"}), types.WithoutIMSandboxExecution(ctx),
	} {
		require.False(t, read(call, one).Success)
	}
	require.False(t, read(denied, one).Success)
	grantOK = false
	require.False(t, read(ctx, one).Success)
	grantOK, sourceOK = true, false
	require.False(t, read(ctx, one).Success)
	sourceOK = true
	add("main", "next", "note.md", "assistant")
	require.Contains(t, read(ctx, "sandbox:note.md").Error, "resource://")
	require.NoError(t, db.Exec("UPDATE message_artifacts SET file_size=? WHERE url=?", maxArtifactReadBytes+1, one).Error)
	require.False(t, read(ctx, one).Success)
	require.Equal(t, reads, memory.reads)
	require.NoError(t, db.Exec("UPDATE message_artifacts SET file_size=5 WHERE url=?", one).Error)
	require.True(t, read(ctx, one).Success)
	memory.objects["local://7/exports/first.txt"] = strings.Repeat("x", maxArtifactReadBytes+1)
	require.False(t, read(ctx, one).Success)
	reads = memory.reads
	for _, table := range []string{"message_artifacts", "messages", "sessions"} {
		require.NoError(t, db.Exec("UPDATE "+table+" SET deleted_at=CURRENT_TIMESTAMP").Error)
		require.False(t, read(ctx, one).Success)
		require.NoError(t, db.Exec("UPDATE "+table+" SET deleted_at=NULL").Error)
	}
	require.Equal(t, reads, memory.reads)
}

func TestIMArtifactLocalBackends(t *testing.T) {
	for _, backend := range []string{"", "named-local"} {
		t.Run("local-"+backend, func(t *testing.T) {
			catalog, db := newResourceCatalogForTest(t)
			require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
			require.NoError(t, db.Exec("CREATE TABLE sessions(id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)").Error)
			require.NoError(t, db.Exec("CREATE TABLE messages(id TEXT PRIMARY KEY, session_id TEXT, role TEXT, deleted_at DATETIME)").Error)
			require.NoError(t, db.Exec("INSERT INTO sessions VALUES ('thread',7,NULL)").Error)
			require.NoError(t, db.Exec("INSERT INTO messages VALUES ('reply','thread','assistant',NULL)").Error)
			ctx := types.WithSessionID(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), "thread")
			ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sample-actor"})
			ctx = WithIMSessionArtifactVerifier(ctx, func(_ context.Context, row types.MessageArtifactRecord) error {
				if row.MessageID != "reply" {
					return types.ErrIMSandboxDenied
				}
				return nil
			})
			local := fileService.NewLocalFileService(t.TempDir(), "")
			if backend != "" {
				local = fileService.NewBackendScopedFileService(backend, local)
			}
			fs := fileService.NewResourceCatalogFileService(local, catalog)
			body := []byte("saved note")
			ref, err := fs.SaveBytes(ctx, body, 7, "note.md", false)
			require.NoError(t, err)
			rows := types.NewMessageArtifactRecords("thread", "reply", types.MessageArtifacts{{
				URL: ref, FileName: "note.md", FileSize: int64(len(body)), ContentHash: artifactContentHash(body),
			}})
			require.NoError(t, db.Create(&rows).Error)
			resolver := &imArtifactResolver{fs: fs, last: "unresolved"}
			svc := &agentService{db: db, storageResolver: resolver}
			registry := tools.NewToolRegistry()
			reader := tools.NewReadFileTool(nil)
			registry.RegisterTool(reader)
			svc.registerIMArtifactReader(ctx, registry, "thread")
			result, err := reader.Execute(ctx, []byte(`{"path":"sandbox:note.md"}`))
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.Contains(t, result.Output, string(body))
			require.Equal(t, backend, resolver.last)
		})
	}
}

type imListingStub struct{ types.Tool }

func (imListingStub) Name() string { return "list_session_artifacts" }
func (imListingStub) Execute(ctx context.Context, _ json.RawMessage) (*types.ToolResult, error) {
	SetIMArtifactReadPaths(ctx, types.MessageArtifacts{
		{URL: types.ResourceScheme + strings.Repeat("a", types.ResourceHandleLength), FileName: "note.md"},
		{URL: types.ResourceScheme + strings.Repeat("b", types.ResourceHandleLength), FileName: "note.md"},
		{URL: "local://7/exports/legacy.txt", FileName: "legacy.txt"},
	})
	return &types.ToolResult{Success: true, Output: `{"files":[{"number":1,"name":"note.md","state":"sent"},{"number":2,"state":"deleted"},{"number":3,"state":"saved","name":"legacy.txt"}]}`}, nil
}

func TestIMArtifactListReadPaths(t *testing.T) {
	registry := tools.NewToolRegistry()
	imArtifactToolRegistrar{registry}.RegisterTool(imListingStub{})
	list, err := registry.GetTool("list_session_artifacts")
	require.NoError(t, err)
	result, err := list.Execute(t.Context(), nil)
	require.NoError(t, err)
	require.Contains(t, result.Output, "resource://"+strings.Repeat("a", types.ResourceHandleLength))
	require.Equal(t, 1, strings.Count(result.Output, "read_path"))
	require.NotContains(t, result.Output, "sandbox:legacy.txt")
}

func TestIMProjectMirroredOutputAcrossStops(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "sample-actor", ConversationID: "group-project", ProjectOnly: true})
	_, err := ResolveIMWorkspaceProject(actor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
	actor.identity.Delivery = true
	actor.ctx = types.WithIMWorkspaceIdentity(actor.ctx, actor.identity)
	catalog := NewResourceCatalog(repository.NewResourceRepository(f.db))
	var firstRef string
	for round := 1; round <= 3; round++ {
		ctx, active, b, _ := openContinuityTurn(actor.ctx, t, f, round, "report.md")
		start := active.turn.request
		guard := active.guard
		turn := active
		require.Error(t, active.MirrorOutput(actor.ctx, "report.md", []byte("unbound")))
		switch round {
		case 1:
			require.Empty(t, b.body)
			require.NoError(t, active.MirrorOutput(ctx, "report.md", []byte("first")))
			require.Equal(t, "first", b.body)
		case 2:
			reader := tools.NewReadFileTool(imProjectToolReader{guard})
			out, err := reader.Execute(ctx, []byte(`{"path":"/workspace/project/report.md"}`))
			require.NoError(t, err)
			require.True(t, out.Success, out.Error)
			require.Contains(t, out.Output, "first")
			require.NoError(t, active.MirrorOutput(ctx, "report.md", []byte("second")))
			require.Equal(t, "second", b.body)
		case 3:
			require.Equal(t, "second", b.body)
			edit, err := tools.NewEditSandboxFileTool(guard).Execute(ctx, []byte(`{"path":"/workspace/project/report.md","edits":[{"old_string":"second","new_string":"draft"}]}`))
			require.NoError(t, err)
			require.True(t, edit.Success, edit.Error)
			require.Error(t, active.MirrorOutput(ctx, "report.md", []byte("export")))
			require.Equal(t, "draft", b.body)
		}
		data := []byte(b.body)
		manifest, changed, err := turn.Finish(ctx)
		require.NoError(t, err)
		require.True(t, changed)
		require.Empty(t, b.body)
		require.Len(t, manifest.Files, 1)
		require.EqualValues(t, round, manifest.Sequence)
		require.Equal(t, workspaceDigest(data), manifest.Files[0].SHA256)
		if round == 3 {
			continue
		}
		ref, err := f.files.SaveBytes(ctx, data, 7, fmt.Sprintf("output-%d.md", round), false)
		require.NoError(t, err)
		require.NotEqual(t, manifest.Files[0].Resource, ref)
		require.NoError(t, catalog.Bind(ctx, ref, types.ResourceOwnerMessage, start.TurnID, types.ResourceRelationArtifact))
		artifact := types.MessageArtifact{URL: ref, FileName: "report.md", ContentHash: workspaceDigest(data), FileSize: int64(len(data))}
		rows := types.NewMessageArtifactRecords(actor.session, start.TurnID, types.MessageArtifacts{artifact})
		require.NoError(t, f.db.Create(&rows).Error)
		require.Error(t, active.BindMirroredDelivery(ctx, manifest.RevisionID, start.TurnID, 1, artifact))
		require.NoError(t, active.BindMirroredDelivery(ctx, manifest.RevisionID, start.TurnID, 0, artifact))
		if round == 1 {
			firstRef = ref
		} else {
			r, err := f.files.GetFile(ctx, firstRef)
			require.NoError(t, err)
			saved, err := io.ReadAll(r)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			require.Equal(t, "first", string(saved))
		}
	}
}

func openContinuityTurn(parent context.Context, t *testing.T, f *imWorkspaceTestFixture, round int, name string) (context.Context, *IMProjectTurn, *projectTurnTestContainer, *int) {
	t.Helper()
	session, _ := types.SessionIDFromContext(parent)
	pinner := NewSessionSandboxPinner(f.db)
	// Mirror resolveIMSandboxForExecution's normalization of a legacy pin.
	require.NoError(t, pinner.recordOwner(parent, session, 7))
	pin, found, err := pinner.read(parent, session)
	require.NoError(t, err)
	require.True(t, found)
	manager := &IMProjectTurnManager{db: f.db, files: f.files, pinner: pinner}
	grant, _ := types.IMSandboxGrantFromContext(parent)
	grant.AllowFileDelivery = true
	grant.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx := types.WithIMSandboxGrant(parent, grant)
	validated, err := validateIMSandboxPin(ctx, pinner, session, false)
	require.NoError(t, err)
	ctx, err = validated.withBaseline(ctx)
	require.NoError(t, err)
	fingerprint, err := validated.fingerprint()
	require.NoError(t, err)
	b := &projectTurnTestContainer{imProjectBackend: &imProjectBackend{imTestBackend: &imTestBackend{}}}
	b.ensureFn = func(context.Context, string, bool) (string, error) { return fmt.Sprintf("container-%d", round), nil }
	b.stopFn = func(context.Context, string, string) error { b.body = ""; return nil }
	attempts := 0
	b.restoreFn = func(_ context.Context, _, _, rel, sha string, size int64, in io.Reader) error {
		attempts++
		data, err := io.ReadAll(in)
		if err != nil || (name != "" && (rel != name || b.body != "")) || int64(len(data)) != size || digestOf(string(data)) != sha {
			return sandbox.ErrIMProjectInvalid
		}
		b.body = string(data)
		return nil
	}
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		size := int64(len(b.body))
		return sandbox.IMProjectSnapshot{Present: true, TotalBytes: size, Files: []sandbox.IMProjectFile{
			{Path: name, Size: size, SHA256: digestOf(b.body)},
		}}, nil
	}
	b.readFn = func(context.Context, string, string, string, string, int64, int64) ([]byte, error) {
		return []byte(b.body), nil
	}
	guard := &imGuardedSandbox{backend: b, pinner: pinner, configFingerprint: fingerprint}
	start := IMProjectTurnStart{TurnID: fmt.Sprintf("assistant-%d", round), Fence: workingFence}
	turn, err := manager.beginGuarded(ctx, start, guard, grant, pin)
	require.NoError(t, err)
	ctx = tools.WithToolExecContext(turn.Apply(ctx), &tools.ToolExecContext{SessionID: session})

	active := turn.(*IMProjectTurn)

	return ctx, active, b, &attempts
}

type imExistingReaders struct{ interfaces.AttachmentReader }

func (imExistingReaders) List(context.Context) ([]interfaces.AttachmentDocument, error) {
	return []interfaces.AttachmentDocument{{Attachment: types.MessageAttachment{ID: "item", FileName: "existing.txt"}}}, nil
}

func (imExistingReaders) ReadKnowledgeResource(context.Context, string, bool) (*tools.KnowledgeResourceReadResult, error) {
	return &tools.KnowledgeResourceReadResult{OriginalName: "existing.txt", TooLarge: true}, nil
}

func TestIMProjectMirrorChecksBeforeWriting(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "sample", ConversationID: "sample-chat", ProjectOnly: true})
	_, err := f.policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "", policyPatch(1, `{"enabled":true,"im":true,"file_bytes":512,"session_bytes":600}`))
	require.NoError(t, err)
	ctx, first, _, calls := openContinuityTurn(actor.ctx, t, f, 1, "Note.md")
	require.Error(t, first.MirrorOutput(ctx, "large.md", make([]byte, 1024)))
	require.Error(t, first.MirrorOutput(ctx, "file-only.md", make([]byte, 513)), "below session limit but above file limit")
	require.Zero(t, *calls)
	require.NoError(t, first.MirrorOutput(ctx, "Note.md", make([]byte, 400)))
	require.Error(t, first.MirrorOutput(ctx, "note.md", []byte("collision")))
	require.Error(t, first.MirrorOutput(ctx, "other.md", make([]byte, 300)))
	require.Equal(t, 1, *calls)
	v1, changed, err := first.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	ctx, second, b, calls := openContinuityTurn(actor.ctx, t, f, 2, "Note.md")
	require.Equal(t, 1, *calls)
	require.ErrorIs(t, second.MirrorOutput(ctx, "note.md", []byte("export")), ErrWorkspaceConflict)
	require.Error(t, second.MirrorOutput(ctx, "other.md", make([]byte, 300)))
	require.Error(t, second.MirrorOutput(ctx, "large.md", make([]byte, 1024)))
	require.Equal(t, 1, *calls, "only the base restore may reach the container")
	require.Len(t, b.body, 400)
	ctx = WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{RequireSourceRevalidation: true})
	_, changed, err = second.Finish(ctx)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, v1.RevisionID, second.HeadRevision())
	require.True(t, second.UnchangedProvenance().Valid())
}

func TestIMProjectMirrorYieldsQuotaToWorkingEdits(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "sample", ConversationID: "working", ProjectOnly: true})
	_, err := f.policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "", policyPatch(1, `{"enabled":true,"im":true,"session_bytes":600}`))
	require.NoError(t, err)
	ctx, turn, b, _ := openContinuityTurn(actor.ctx, t, f, 1, "copy.md")
	require.NoError(t, turn.MirrorOutput(ctx, "copy.md", make([]byte, 350)))
	// The working tree is only enumerable after the freeze. Both files
	// fit individually, but committing both would exceed the session limit.
	working := strings.Repeat("w", 350)
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		return sandbox.IMProjectSnapshot{Present: true, TotalBytes: 700, Files: []sandbox.IMProjectFile{
			{Path: "copy.md", Size: 350, SHA256: digestOf(b.body)},
			{Path: "working.md", Size: 350, SHA256: digestOf(working)},
		}}, nil
	}
	b.readFn = func(_ context.Context, _, _, rel, _ string, _, _ int64) ([]byte, error) {
		if rel == "working.md" {
			return []byte(working), nil
		}
		return []byte(b.body), nil
	}
	saved, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, saved.Files, 1)
	require.Equal(t, "working.md", saved.Files[0].Path)
	require.Equal(t, digestOf(working), saved.Files[0].SHA256)
}

func TestIMProjectReadIndependentArtifactCarriesSources(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	manager, proof := independentProjectExport(t, f, f.sources)
	ctx := WithIMSessionArtifactVerifier(f.ctx, func(call context.Context, row types.MessageArtifactRecord) error {
		if err := manager.VerifyOutputRevision(call, "", row.MessageID, false, false, proof); err != nil {
			return err
		}
		CaptureIMOutputProof(call, proof)
		return nil
	})
	ctx, turn, _, _ := openContinuityTurn(ctx, t, f.imWorkspaceTestFixture, 2, "report.md")
	require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, f.db.Exec("CREATE TABLE messages(id TEXT PRIMARY KEY, session_id TEXT, role TEXT, deleted_at DATETIME)").Error)
	require.NoError(t, f.db.Exec("INSERT INTO messages VALUES ('export',?,'assistant',NULL)", f.scope.SessionID).Error)
	body := []byte("verified original")
	ref, err := f.files.SaveBytes(ctx, body, 7, "original.md", false)
	require.NoError(t, err)
	rows := types.NewMessageArtifactRecords(f.scope.SessionID, "export", types.MessageArtifacts{{FileName: "original.md", URL: ref, FileSize: int64(len(body)), ContentHash: workspaceDigest(body)}})
	require.NoError(t, f.db.Create(&rows).Error)
	registry := tools.NewToolRegistry()
	svc := &agentService{db: f.db, fileService: f.files}
	svc.registerIMArtifactReader(ctx, registry, f.scope.SessionID)
	reader, err := registry.GetTool("read_file")
	require.NoError(t, err)
	got, err := reader.Execute(ctx, []byte(`{"path":"sandbox:original.md"}`))
	require.NoError(t, err)
	require.True(t, got.Success, got.Error)
	require.NoError(t, turn.MirrorOutput(ctx, "report.md", []byte("derived: "+got.Output)))
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.ElementsMatch(t, proof.ProjectSources, m.Files[0].Sources)
	require.ElementsMatch(t, proof.ProjectSourceRefs, m.Files[0].SourceRefs)
	verify := func() error { return manager.VerifyOutputRevision(ctx, m.RevisionID, m.TurnID, true, false) }
	require.NoError(t, verify())
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc-1").UpdateColumn("enable_status", "disabled").Error)
	require.Error(t, verify())
	_, err = turn.store.Read(ctx, turn.scope, m.RevisionID)
	require.Error(t, err)
	_, err = turn.store.Head(ctx, turn.scope)
	require.Error(t, err)
}

func TestIMSessionArtifactAuthorizedNameResolution(t *testing.T) {
	catalog, db := newResourceCatalogForTest(t)
	require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, db.Exec("CREATE TABLE sessions(id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)").Error)
	require.NoError(t, db.Exec("CREATE TABLE messages(id TEXT PRIMARY KEY, session_id TEXT, role TEXT, deleted_at DATETIME)").Error)
	require.NoError(t, db.Exec("INSERT INTO sessions VALUES ('thread',7,NULL)").Error)
	memory := &webPageMemoryFiles{objects: map[string]string{}}
	fs := fileService.NewResourceCatalogFileService(memory, catalog)
	ctx := types.WithSessionID(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), "thread")
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "sample"})
	save := func(id string) string {
		require.NoError(t, db.Exec("INSERT INTO messages VALUES (?,'thread','assistant',NULL)", id).Error)
		ref, err := fs.SaveBytes(ctx, []byte(id), 7, id+".md", false)
		require.NoError(t, err)
		rows := types.NewMessageArtifactRecords("thread", id, types.MessageArtifacts{{
			URL: ref, FileName: "note.md", FileSize: int64(len(id)), ContentHash: artifactContentHash([]byte(id)),
		}})
		require.NoError(t, db.Create(&rows).Error)
		return ref
	}
	evicted := save("batch-1")
	save("batch-13")
	checks := map[string]int{}
	ctx = WithIMSessionArtifactVerifier(ctx, func(call context.Context, row types.MessageArtifactRecord) error {
		checks[row.MessageID]++
		if row.MessageID == "batch-1" {
			return types.ErrIMSandboxDenied
		}
		CaptureIMOutputProof(call, IMProjectOutputProof{ProjectSourceRefs: []types.WorkspaceSourceRef{{KnowledgeID: row.MessageID}}})
		return nil
	})
	registry := tools.NewToolRegistry()
	reader := tools.NewReadFileTool(nil).WithKnowledgeResources(imExistingReaders{})
	registry.RegisterTool(reader)
	svc := &agentService{db: db, fileService: fs}
	svc.registerIMArtifactReader(ctx, registry, "thread")
	read := func(path string) *types.ToolResult {
		raw, err := json.Marshal(map[string]string{"path": path})
		require.NoError(t, err)
		result, err := reader.Execute(ctx, raw)
		require.NoError(t, err)
		return result
	}
	// A true miss can fall through to the KB reader. A denied row cannot.
	require.True(t, read(types.ResourceScheme+strings.Repeat("z", types.ResourceHandleLength)).Success)
	require.False(t, read(evicted).Success)
	require.Zero(t, memory.reads)
	clear(checks)
	result := read("sandbox:note.md")
	require.True(t, result.Success, result.Error)
	require.Contains(t, result.Output, "batch-13")
	require.Equal(t, 1, memory.reads)
	require.Equal(t, map[string]int{"batch-1": 1, "batch-13": 2}, checks)
	evidence := ctx.Value(imArtifactEvidenceKey{}).(*imArtifactEvidence)
	require.Equal(t, []types.WorkspaceSourceRef{{KnowledgeID: "batch-13"}}, evidence.sources.SourceRefs)
	save("batch-14")
	require.Contains(t, read("sandbox:note.md").Error, "resource://")
	require.Equal(t, 1, memory.reads)
	require.Len(t, evidence.sources.SourceRefs, 1)
}

// The shared single-file fixture only models writes to report.md. Check
// the exact path and compare-and-swap digest of the missing note here.
type deletedNoteContainer struct {
	*projectTurnTestContainer
	path, previous string
}

func (b *deletedNoteContainer) WriteWorkingProjectFile(_ context.Context, _, file string, _ []byte, previous string) error {
	b.path, b.previous = file, previous
	return sandbox.ErrIMProjectInvalid
}

func TestIMProjectMirrorDoesNotRecreateDeletedBase(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "sample", ConversationID: "deletion", ProjectOnly: true})
	ctx, first, _, _ := openContinuityTurn(actor.ctx, t, f, 1, "note.md")
	require.NoError(t, first.MirrorOutput(ctx, "note.md", []byte("original")))
	v1, changed, err := first.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	ctx, second, b, calls := openContinuityTurn(actor.ctx, t, f, 2, "note.md")
	require.Equal(t, "original", b.body)
	b.body = ""
	missing := &deletedNoteContainer{projectTurnTestContainer: b}
	second.guard.backend = missing
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		return sandbox.IMProjectSnapshot{Present: true}, nil
	}
	err = second.MirrorOutput(ctx, "note.md", []byte("export"))
	require.ErrorIs(t, err, sandbox.ErrIMProjectInvalid)
	require.Equal(t, "/workspace/project/note.md", missing.path)
	require.Equal(t, digestOf("original"), missing.previous)
	require.Equal(t, 1, *calls, "only the initial restore may use create-only writes")
	require.Empty(t, b.body)
	m, changed, err := second.Finish(ctx)
	require.ErrorContains(t, err, "deletion is not supported")
	require.False(t, changed)
	require.Nil(t, m)
	head, err := second.store.Head(ctx, second.scope)
	require.NoError(t, err)
	require.Equal(t, v1.RevisionID, head.RevisionID)
	require.Equal(t, digestOf("original"), head.Files[0].SHA256)
}

func TestIMProjectMirrorKeepsUnrelatedCopyOnFoldConflict(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "sample", ConversationID: "collision", ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(actor.ctx, t, f, 1, "note.md")
	tree := map[string]string{"Note.md": "working"}
	b.restoreFn = func(_ context.Context, _, _, name, sha string, size int64, in io.Reader) error {
		data, err := io.ReadAll(in)
		if err != nil || int64(len(data)) != size || digestOf(string(data)) != sha {
			return sandbox.ErrIMProjectInvalid
		}
		tree[name] = string(data)
		return nil
	}
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		snapshot := sandbox.IMProjectSnapshot{Present: true}
		for _, name := range []string{"Note.md", "note.md", "report.md"} {
			body := tree[name]
			size := int64(len(body))
			snapshot.TotalBytes += size
			snapshot.Files = append(snapshot.Files, sandbox.IMProjectFile{Path: name, Size: size, SHA256: digestOf(body)})
		}
		return snapshot, nil
	}
	b.readFn = func(_ context.Context, _, _, name, _ string, _, _ int64) ([]byte, error) {
		return []byte(tree[name]), nil
	}
	require.NoError(t, turn.MirrorOutput(ctx, "note.md", []byte("export")))
	require.NoError(t, turn.MirrorOutput(ctx, "report.md", []byte("report")))
	saved, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, saved.Files, 2)
	hashes := map[string]string{}
	for _, file := range saved.Files {
		hashes[file.Path] = file.SHA256
	}
	require.Equal(t, map[string]string{"Note.md": digestOf("working"), "report.md": digestOf("report")}, hashes)
}

func TestIMProjectPartialCleanupAndRename(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	originals, refs, err := workspaceSourceRefsFromResumeSources(f.ctx, f.db, f.files, f.scope, f.sources, nil, true)
	require.NoError(t, err)
	seed, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 1024), workingFence, nil)
	require.NoError(t, err)
	draft, report := workspaceEdit("draft", "draft"), workspaceEdit("report", "report")
	draft.Path, report.Path = "draft.md", "report.md"
	draft.Sources, draft.SourceRefs = originals, refs
	base, err := seed.Save(f.ctx, []WorkspaceDelta{draft, report})
	require.NoError(t, err)
	ctx, turn, b, restored := openContinuityTurn(f.ctx, t, f.imWorkspaceTestFixture, 1, "")
	require.Equal(t, 2, *restored)
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		return sandbox.IMProjectSnapshot{Present: true, TotalBytes: report.Size, Files: []sandbox.IMProjectFile{{Path: report.Path, Size: report.Size, SHA256: report.SHA256}}}, nil
	}
	b.readFn = func(context.Context, string, string, string, string, int64, int64) ([]byte, error) {
		t.Fatal("deleting a draft must not read unchanged bytes")
		return nil, sandbox.ErrIMProjectInvalid
	}
	reduced, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, reduced.Files, 1)
	kept := reduced.Files[0]
	require.Equal(t, report.FileID, kept.FileID)
	require.Equal(t, base.Files[1].Resource, kept.Resource)
	require.ElementsMatch(t, refs, kept.SourceRefs)
	require.ElementsMatch(t, originals, kept.Sources)
	ctx, turn, b, _ = openContinuityTurn(f.ctx, t, f.imWorkspaceTestFixture, 2, report.Path)
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		return sandbox.IMProjectSnapshot{Present: true, TotalBytes: report.Size, Files: []sandbox.IMProjectFile{{Path: "final.md", Size: report.Size, SHA256: report.SHA256}}}, nil
	}
	renamed, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	kept.Path = "final.md"
	require.Equal(t, []WorkspaceFile{kept}, renamed.Files)
	// Provenance is enforced at KB/document level: disabling a single chunk
	// leaves the published document accessible, while disabling/deleting the
	// parent document revokes access to the derived revision.
	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk-1").UpdateColumn("is_enabled", false).Error)
	_, err = f.store.Read(ctx, f.scope, renamed.RevisionID)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc-1").UpdateColumn("enable_status", "disabled").Error)
	_, err = f.store.Read(ctx, f.scope, renamed.RevisionID)
	require.Error(t, err)
}

func TestWorkspaceTurnRejectsInvalidDeletion(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	seed, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 1024), workingFence, nil)
	require.NoError(t, err)
	base, err := seed.Save(f.ctx, []WorkspaceDelta{workspaceEdit("report", "body", "input"), workspaceEdit("input", "source")})
	require.NoError(t, err)
	for _, bad := range []WorkspaceDelta{
		{FileID: "absent", Delete: true},
		{FileID: "report", Delete: true, Path: "report.md"},
		{FileID: "report", Delete: true, SHA256: digestOf("body")},
		{FileID: "report", Delete: true, Size: 1},
		{FileID: "report", Delete: true, Open: workspaceEdit("report", "body").Open},
		{FileID: "input", Delete: true},
	} {
		req := workspaceRequest(base.RevisionID, 0)
		req.ReserveActualBytes = true
		turn, err := f.store.BeginTurn(f.ctx, f.scope, req, workingFence, nil)
		require.NoError(t, err)
		_, err = turn.Save(f.ctx, []WorkspaceDelta{bad})
		require.ErrorIs(t, err, ErrWorkspaceManifest)
	}
	protected := map[string]WorkspaceFile{"report": {FileID: "report", SourceDeps: &types.WorkspaceSourceDeps{DocIDs: []string{"doc"}}}}
	require.ErrorIs(t, removeWorkspaceFile(protected, WorkspaceDelta{FileID: "report", Delete: true}), ErrWorkspaceManifest)
	head, err := f.store.Head(f.ctx, f.scope)
	require.NoError(t, err)
	require.Equal(t, base.RevisionID, head.RevisionID)
}

func TestIMProjectRenameWithNewProvenanceAndMirror(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	seed, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 1024), workingFence, nil)
	require.NoError(t, err)
	old := workspaceEdit("report", "body")
	old.Path = "before.md"
	base, err := seed.Save(f.ctx, []WorkspaceDelta{old})
	require.NoError(t, err)
	ctx, turn, b, _ := openContinuityTurn(f.ctx, t, f.imWorkspaceTestFixture, 1, old.Path)
	ctx = WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{
		ResumeSources: f.sources[:1], ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return nil },
	})
	tree := map[string]string{"after.md": b.body}
	b.restoreFn = func(_ context.Context, _, _, name, hash string, size int64, in io.Reader) error {
		data, err := io.ReadAll(in)
		if err != nil || int64(len(data)) != size || digestOf(string(data)) != hash {
			return sandbox.ErrIMProjectInvalid
		}
		tree[name] = string(data)
		return nil
	}
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		snap := sandbox.IMProjectSnapshot{Present: true}
		for _, name := range []string{"after.md", "copy.md"} {
			size := int64(len(tree[name]))
			snap.TotalBytes += size
			snap.Files = append(snap.Files, sandbox.IMProjectFile{Path: name, Size: size, SHA256: digestOf(tree[name])})
		}
		return snap, nil
	}
	b.readFn = func(_ context.Context, _, _, name, _ string, _, _ int64) ([]byte, error) {
		return []byte(tree[name]), nil
	}
	require.NoError(t, turn.MirrorOutput(ctx, "copy.md", []byte("optional")))
	saved, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, saved.Files, 2)
	renamed, ok := projectFile(saved, "after.md")
	require.True(t, ok)
	require.Equal(t, old.FileID, renamed.FileID)
	require.Equal(t, base.Files[0].Resource, renamed.Resource)
	require.NotEqual(t, base.Files[0].VersionID, renamed.VersionID)
	require.Len(t, renamed.SourceRefs, 1)
	mirror, ok := projectFile(saved, "copy.md")
	require.True(t, ok)
	require.Equal(t, digestOf("optional"), mirror.SHA256)
}
