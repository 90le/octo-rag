package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type imProjectSourceFixture struct {
	*imWorkspaceTestFixture
	ctx          context.Context
	scope        WorkspaceScope
	store        *WorkspaceManifestStore
	originalBody []byte
	originalSHA  string
	handle       string
	sources      []types.ResumeSource
}

func newIMProjectSourceFixture(t *testing.T) *imProjectSourceFixture {
	t.Helper()
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationID: "group-sources", SessionID: "s-sources", ProjectOnly: true,
	})
	kb := types.KnowledgeBase{
		ID: "kb", TenantID: 7, Name: "source-kb", Type: "document",
		IndexingStrategy: types.IndexingStrategy{VectorEnabled: true, WikiEnabled: true},
	}
	require.NoError(t, f.db.Create(&kb).Error)
	baseTime := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	document := types.Knowledge{
		ID: "doc-1", TenantID: 7, KnowledgeBaseID: "kb", Title: "source",
		FileName: "source.pdf", Type: "file", EnableStatus: "enabled",
		FileHash: strings.Repeat("c", 64), UpdatedAt: baseTime,
	}
	require.NoError(t, f.db.Create(&document).Error)
	var storedDocument types.Knowledge
	require.NoError(t, f.db.Where("id = ? AND tenant_id = ?", "doc-1", 7).Take(&storedDocument).Error)
	documentView := octobusiness.ManagedDocument{
		KnowledgeBaseID: storedDocument.KnowledgeBaseID, KnowledgeID: storedDocument.ID,
		Title: storedDocument.Title, Type: storedDocument.Type, PublicationStatus: "not_manual",
		ParseStatus: storedDocument.ParseStatus, EnableStatus: storedDocument.EnableStatus,
		Revision: storedDocument.UpdatedAt.UTC().Format(time.RFC3339Nano),
		Notice:   "Only status is returned for imported files. Use the native document page for file editing; do not replace an imported file with guessed manual content.",
	}
	documentDigest, err := types.ResumeDocumentDigest(documentView)
	require.NoError(t, err)
	chunk := types.Chunk{
		ID: "chunk-1", TenantID: 7, KnowledgeID: "doc-1", KnowledgeBaseID: "kb",
		Content: "chunk body", ContentRevision: 2, IsEnabled: true,
		IndexStatus: "ready", ChunkType: types.ChunkTypeText,
	}
	require.NoError(t, f.db.Create(&chunk).Error)
	wiki := types.WikiPage{
		ID: "wiki-1", TenantID: 7, KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide",
		PageType: "concept", Status: types.WikiPageStatusPublished, Content: "wiki body",
		Version: 2, SourceRefs: types.StringArray{"doc-1|source"},
		UpdatedAt: baseTime.Add(time.Hour),
	}
	require.NoError(t, f.db.Create(&wiki).Error)

	body := []byte("original bytes")
	sha := workspaceDigest(body)
	require.NoError(t, os.MkdirAll(filepath.Join(f.root, "sources"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(f.root, "sources", "source.pdf"), body, 0o600))
	handle := "abcdefghijklmnopqrstuv"
	resource := types.StoredResource{
		ID: "res-1", Handle: handle, TenantID: 7, Provider: "local",
		PhysicalPath: "sources/source.pdf", LocationHash: strings.Repeat("d", 64),
		Kind: "file", MimeType: "application/pdf", OriginalName: "source.pdf",
		Size: int64(len(body)), ContentHash: sha, Lifecycle: types.ResourceLifecyclePersistent,
		State: types.ResourceStateActive,
	}
	require.NoError(t, f.db.Create(&resource).Error)
	require.NoError(t, f.db.Create(&types.ResourceBinding{
		ID: "binding-1", ResourceID: resource.ID, TenantID: 7,
		OwnerType: types.ResourceOwnerKnowledge, OwnerID: document.ID,
		Relation: types.ResourceRelationSourceFile,
	}).Error)
	require.NoError(t, f.db.Create(&octointegration.OpenKnowledgePolicy{
		TenantID: 7, Revision: "publish-1", Snapshot: "{}",
	}).Error)
	require.NoError(t, f.db.Exec(
		"CREATE TABLE octo_open_knowledge_files (tenant_id BIGINT,policy_revision TEXT,knowledge_base_id TEXT,knowledge_id TEXT,name TEXT,sha256 TEXT,revision TEXT,resource_id TEXT)",
	).Error)
	require.NoError(t, f.db.Exec(
		"INSERT INTO octo_open_knowledge_files VALUES (7,'publish-1','kb','doc-1','source.pdf',?,'source-v1','res-1')",
		sha,
	).Error)

	ctx := types.WithIMOriginals(actor.ctx, "publish-1")
	ctx = types.WithIMOriginalCheck(ctx, func(_ context.Context, kbID, docID, resourceID string) (string, error) {
		if kbID != "kb" || docID != "doc-1" || resourceID != "res-1" {
			return "", ErrWorkspaceUnavailable
		}
		return sha, nil
	})
	store, scope, err := EnsureIMWorkspaceProject(ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	sources := []types.ResumeSource{
		{
			Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			ChunkID: "chunk-1", ContentRevision: 2, Digest: workspaceDigest([]byte("chunk body")),
		},
		{
			Kind: types.ResumeSourceKindDocument, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			DocumentRevision: documentView.Revision,
			DocumentState:    documentView.PublicationStatus + "/" + documentView.EnableStatus + "/" + documentView.ParseStatus,
			Digest:           documentDigest,
		},
		{
			Kind: types.ResumeSourceKindResource, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			ResourceRef: "resource://" + handle, ResourceID: "res-1", ResourceKind: "file",
			ResourceRelation: types.ResourceRelationSourceFile,
			Digest:           types.ResumeResourceDigest(sha, "", ""),
		},
		{
			Kind: types.ResumeSourceKindResource, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			ResourceRef: "original://opaque", ResourceID: "res-1", ResourceKind: "original",
			DocumentRevision: "source-v1", Digest: sha,
		},
	}
	return &imProjectSourceFixture{
		imWorkspaceTestFixture: f, ctx: ctx, scope: scope, store: store,
		originalBody: body, originalSHA: sha, handle: handle, sources: sources,
	}
}

func TestIMProjectResumeSourcesMapAllSourceKinds(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	originals, refs, err := workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, f.sources, nil, true,
	)
	require.NoError(t, err)
	require.Len(t, originals, 1)
	original := originals[0]
	require.Equal(t, f.originalSHA, original.SourceSHA256)
	require.Equal(t, f.originalSHA, original.SHA256)
	require.Equal(t, int64(len(f.originalBody)), original.Size)
	require.Zero(t, original.ImageIndex)
	require.Equal(t, "original", original.Kind)
	require.Equal(t, "source.pdf", original.Name)
	require.Equal(t, "source-v1", original.SourceRevision)
	require.Equal(t, "publish-1", original.PolicyRevision)

	// Chunks, documents, and resource proofs all collapse into a single
	// lightweight document-level ref rather than per-chunk SHA-256 ledgers.
	require.Len(t, refs, 1, "chunk, document, and resource proofs deduplicate to one document ref")
	require.Equal(t, types.WorkspaceSourceDocument, refs[0].Kind)
	require.Equal(t, "kb", refs[0].KnowledgeBaseID)
	require.Equal(t, "doc-1", refs[0].KnowledgeID)

	// A persisted revision carrying these server-derived sources revalidates
	// every original/resource/document/chunk constraint at save time.
	turn, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 1<<20), workingFence, nil)
	require.NoError(t, err)
	edit := workspaceEdit("sourced-file", "body")
	edit.Path = "sourced.txt"
	edit.Sources = originals
	edit.SourceRefs = refs
	manifest, err := turn.Save(f.ctx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	require.Equal(t, originals, manifest.Files[0].Sources)
	require.Equal(t, refs, manifest.Files[0].SourceRefs)
	require.True(t, slices.ContainsFunc(originals, func(ref types.KnowledgeOriginalRef) bool {
		return ref.Size == int64(len(f.originalBody)) && ref.ImageIndex == 0 && ref.Kind == "original"
	}))
}

func TestIMProjectWikiSourceProofCovered(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	quality := octobusiness.QualityTurn{
		Status: "answered",
		Sources: []octobusiness.QualitySource{{
			Library: "kb", WikiSlug: "guide", Version: 2, Digest: types.WikiContentDigest("wiki body"),
		}},
	}
	raw, err := json.Marshal(quality)
	require.NoError(t, err)
	refs, err := workspaceSourceRefsFromEvidence(f.ctx, f.db, f.scope, nil, string(raw))
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, refs[0].Kind)
	require.Equal(t, "kb", refs[0].KnowledgeBaseID)
	require.Equal(t, "doc-1", refs[0].KnowledgeID)

	// Wiki page content refresh does not invalidate document-level provenance
	// or legacy persisted Wiki refs while the KB and contributing doc stay live.
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1").
		UpdateColumns(map[string]any{"version": 3, "content": "updated"}).Error)
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, refs[0]))
	legacyWiki := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb",
		WikiSlug: "guide", WikiVersion: 2, Digest: types.WikiContentDigest("wiki body"),
	}
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyWiki))
	// Audit JSON truncation (Truncated=true) must not break workspace provenance
	// while retained sources remain authorized and published; status=failed still rejects.
	quality.Sources[0].SourceDocs = types.CanonicalWikiSourceDocs([]string{"doc-1"})
	quality.Truncated = true
	raw, err = json.Marshal(quality)
	require.NoError(t, err)
	refs, err = workspaceSourceRefsFromEvidence(f.ctx, f.db, f.scope, nil, string(raw))
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, refs[0].Kind)
	require.Equal(t, "doc-1", refs[0].KnowledgeID)

	quality.Status = "failed"
	raw, err = json.Marshal(quality)
	require.NoError(t, err)
	_, err = workspaceSourceRefsFromEvidence(f.ctx, f.db, f.scope, nil, string(raw))
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)

	// Published Wiki page with a dangling historical source_ref (deleted doc)
	// falls back to tracking the published Wiki page itself instead of failing,
	// and still rejects immediately if the Wiki page is unpublished.
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1").
		UpdateColumn("source_refs", types.StringArray{"deleted-historical-doc"}).Error)
	quality.Status = "retrieved"
	quality.Truncated = false
	quality.Sources[0].SourceDocs = types.CanonicalWikiSourceDocs([]string{"deleted-historical-doc"})
	raw, err = json.Marshal(quality)
	require.NoError(t, err)
	refs, err = workspaceSourceRefsFromEvidence(f.ctx, f.db, f.scope, nil, string(raw))
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Equal(t, types.WorkspaceSourceWiki, refs[0].Kind)
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, refs[0]))

	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1").
		UpdateColumn("status", types.WikiPageStatusDraft).Error)
	require.ErrorIs(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, refs[0]), ErrWorkspaceSourceProvenance)
	_, err = workspaceSourceRefsFromEvidence(f.ctx, f.db, f.scope, nil, string(raw))
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)
}

func TestIMProjectResumeDocumentProofRejectsChangeAfterValidation(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	// Simulate the server validator succeeding and then the managed document
	// changing before conversion loads the current row at the seal boundary.
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ? AND tenant_id = ?", "doc-1", 7).
		Updates(map[string]any{"title": "changed after validation", "updated_at": time.Now().UTC()}).Error)
	_, _, err := workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, f.sources, nil, true,
	)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable,
		"a document revision/state/digest changed after validation must not commit the old proof")
}

func TestIMProjectResumeSourceRejectsUnverifiedOrChangedProof(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	_, _, err := workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, f.sources, nil, false,
	)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "an unvalidated proof must not become durable provenance")

	badChunk := append([]types.ResumeSource(nil), f.sources...)
	badChunk[0].ContentRevision = -1
	_, _, err = workspaceSourceRefsFromResumeSources(f.ctx, f.db, f.files, f.scope, badChunk, nil, true)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	badResource := append([]types.ResumeSource(nil), f.sources...)
	badResource[2].Digest = strings.Repeat("e", 64)
	_, _, err = workspaceSourceRefsFromResumeSources(f.ctx, f.db, f.files, f.scope, badResource, nil, true)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "changed resource ProofDigest must fail")

	badOriginal := append([]types.ResumeSource(nil), f.sources...)
	badOriginal[3].Digest = strings.Repeat("f", 64)
	_, _, err = workspaceSourceRefsFromResumeSources(f.ctx, f.db, f.files, f.scope, badOriginal, nil, true)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	badScope := f.scope
	badScope.TenantID = 8
	_, _, err = workspaceSourceRefsFromResumeSources(f.ctx, f.db, f.files, badScope, f.sources, nil, true)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "cross-tenant resume proof must fail")

	require.NoError(t, f.db.Model(&types.ResourceBinding{}).
		Where("id = ?", "binding-1").Update("relation", types.ResourceRelationAttachment).Error)
	_, _, err = workspaceSourceRefsFromResumeSources(f.ctx, f.db, f.files, f.scope, f.sources, nil, true)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "resource revocation must fail closed")
}

func TestIMProjectResumeResourceRejectsChangedPhysicalBytes(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	resourceOnly := []types.ResumeSource{f.sources[2]}
	originalOnly := []types.ResumeSource{f.sources[3]}
	_, _, err := workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, f.sources, nil, true,
	)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(f.root, "sources", "source.pdf"), []byte("tampered bytes"), 0o600))
	_, _, err = workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, resourceOnly, nil, true,
	)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable,
		"a sealed conversion must re-read the current resource bytes")
	_, _, err = workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, originalOnly, nil, true,
	)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable,
		"an approved original must also fail closed when its bytes changed")

	require.NoError(t, os.WriteFile(filepath.Join(f.root, "sources", "source.pdf"), f.originalBody, 0o600))
	_, _, err = workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, f.sources, nil, true,
	)
	require.NoError(t, err)
}

func TestIMProjectResumeDocumentConversionRejectsDraft(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	metadata, err := types.NewManualKnowledgeMetadata(
		"draft body", types.ManualKnowledgeStatusDraft, 1,
	).ToJSON()
	require.NoError(t, err)
	updated := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	draft := types.Knowledge{
		ID: "doc-draft", TenantID: 7, KnowledgeBaseID: "kb", Title: "Draft",
		Type: types.KnowledgeTypeManual, Metadata: metadata,
		ParseStatus: "draft", EnableStatus: "disabled", UpdatedAt: updated,
	}
	require.NoError(t, f.db.Create(&draft).Error)
	view := octobusiness.ManagedDocument{
		KnowledgeBaseID: draft.KnowledgeBaseID, KnowledgeID: draft.ID,
		Title: draft.Title, Type: draft.Type,
		PublicationStatus: types.ManualKnowledgeStatusDraft,
		ParseStatus:       draft.ParseStatus, EnableStatus: draft.EnableStatus,
		Revision: updated.UTC().Format(time.RFC3339Nano),
		Content:  "draft body", ContentAvailable: true,
	}
	digest, err := types.ResumeDocumentDigest(view)
	require.NoError(t, err)
	source := types.ResumeSource{
		Kind:            types.ResumeSourceKindDocument,
		KnowledgeBaseID: draft.KnowledgeBaseID, KnowledgeID: draft.ID,
		DocumentRevision: view.Revision,
		DocumentState:    view.PublicationStatus + "/" + view.EnableStatus + "/" + view.ParseStatus,
		Digest:           digest,
	}
	_, _, err = workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, []types.ResumeSource{source}, nil, true,
	)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable,
		"a draft managed document cannot enter long-lived project provenance")
}

func TestIMProjectRealSessionValidateResumeSources(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	knowledge := &knowledgeService{repo: repository.NewKnowledgeRepository(f.db)}
	chunks := &chunkService{chunkRepository: repository.NewChunkRepository(f.db)}
	kbs := &knowledgeBaseService{repo: repository.NewKnowledgeBaseRepository(f.db)}
	agent := &agentService{
		db: f.db, knowledgeService: knowledge, fileService: f.files,
	}
	sessions := &sessionService{
		knowledgeService: knowledge, chunkService: chunks,
		knowledgeBaseService: kbs, agentService: agent,
	}
	req := &types.QARequest{KnowledgeBaseIDs: []string{"kb"}}
	resourceSource := []types.ResumeSource{f.sources[2]}
	require.NoError(t, sessions.ValidateResumeSources(f.ctx, req, resourceSource))
	require.NoError(t, sessions.ValidateIMProjectResumeSources(f.ctx, req, resourceSource))

	require.NoError(t, os.WriteFile(filepath.Join(f.root, "sources", "source.pdf"), []byte("tampered bytes"), 0o600))
	require.Error(t, sessions.ValidateResumeSources(f.ctx, req, resourceSource),
		"the real session validator must re-read current resource bytes")
	require.Error(t, sessions.ValidateIMProjectResumeSources(f.ctx, req, resourceSource))
	require.NoError(t, os.WriteFile(filepath.Join(f.root, "sources", "source.pdf"), f.originalBody, 0o600))

	require.Error(t, sessions.ValidateIMProjectResumeSources(
		types.WithIMKnowledgeScope(f.ctx, []string{"other"}), req, resourceSource,
	), "cross-scope validation must fail closed")
}

func TestIMProjectRegisteredOriginalPreservesRealImageFields(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	imageSHA := workspaceDigest([]byte("png-bytes"))
	registered := types.KnowledgeOriginalRef{
		TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc-1", ResourceID: "res-1",
		PolicyRevision: "publish-1", SourceRevision: "source-v1",
		SourceSHA256: f.originalSHA, SHA256: imageSHA,
		Size: int64(len("png-bytes")), Name: "image-2.png", Kind: "source_image",
		Version: "source-v1", ImageIndex: 2,
	}
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindResource, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
		ResourceRef: "original://opaque", ResourceID: "res-1", ResourceKind: "source_image",
		DocumentRevision: "source-v1", Digest: f.originalSHA,
	}
	originals, _, err := workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, []types.ResumeSource{source},
		[]types.KnowledgeOriginalRef{registered}, true,
	)
	require.NoError(t, err)
	require.Equal(t, []types.KnowledgeOriginalRef{registered}, originals,
		"registered OriginalCatalog metadata must preserve image Size/ImageIndex")

	changed := source
	changed.Digest = strings.Repeat("f", 64)
	_, _, err = workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, []types.ResumeSource{changed},
		[]types.KnowledgeOriginalRef{registered}, true,
	)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	require.NoError(t, os.WriteFile(filepath.Join(f.root, "sources", "source.pdf"), []byte("tampered bytes"), 0o600))
	_, _, err = workspaceSourceRefsFromResumeSources(
		f.ctx, f.db, f.files, f.scope, []types.ResumeSource{source},
		[]types.KnowledgeOriginalRef{registered}, true,
	)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable,
		"registered originals must also re-read their physical source bytes")
}

func TestIMProjectProvenanceRevalidatesResumeProofAtSeal(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	scope := f.scope
	turn := &IMProjectTurn{
		manager: &IMProjectTurnManager{db: f.db},
		scope:   scope,
	}
	proof := []types.ResumeSource{{
		Kind: types.ResumeSourceKindDocument, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
		DocumentRevision: "document-rev-1", DocumentState: "published/enabled/ready",
		Digest: workspaceDigest([]byte("managed document view")),
	}}
	for _, change := range []struct {
		name string
		err  error
	}{
		{name: "stale document revision", err: errors.New("revision changed")},
		{name: "document state changed", err: errors.New("state changed")},
		{name: "document digest changed", err: errors.New("digest changed")},
		{name: "resource proof digest changed", err: errors.New("proof digest changed")},
	} {
		t.Run(change.name, func(t *testing.T) {
			calls := 0
			ctx := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{
				ResumeSources: proof,
				ValidateResumeSources: func(context.Context, []types.ResumeSource) error {
					calls++
					if calls == 1 {
						return nil // preflight succeeded before the race
					}
					return change.err // seal-time revalidation observes the change
				},
			})
			ev, _ := imProjectSourceEvidenceFromContext(ctx)
			require.NoError(t, ev.ValidateResumeSources(ctx, proof))
			_, err := turn.projectProvenance(ctx)
			require.ErrorIs(t, err, ErrWorkspaceUnavailable)
			require.Equal(t, 2, calls, "seal callback must re-run the exact server validator")
		})
	}
}

func TestIMProjectVerifyRevisionWithoutSandboxPinOrContainer(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	turn, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 1<<20), workingFence, nil)
	require.NoError(t, err)
	edit := workspaceEdit("verify-file", "body")
	edit.Path = "verify.txt"
	saved, err := turn.Save(f.ctx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	require.NotEmpty(t, saved.RevisionID)

	// Deliberately omit sandbox resolver/fallback and delete the pin row. A
	// current channel grant plus the persisted project scope must still verify
	// the exact revision without touching a container.
	require.NoError(t, f.db.Model(&types.Session{}).Where("id = ?", f.scope.SessionID).
		Updates(map[string]any{"sandbox_config_id": "", "sandbox_config_tenant_id": 0}).Error)
	manager := &IMProjectTurnManager{db: f.db, files: f.files}
	require.NoError(t, manager.VerifyRevision(f.ctx, saved.RevisionID))

	// The same manager still fails closed on a revoked source or grant.
	revoked := f.ctx
	grant, ok := types.IMSandboxGrantFromContext(revoked)
	require.True(t, ok)
	grant.AllowProject = false
	revoked = types.WithIMSandboxGrant(revoked, grant)
	require.ErrorIs(t, manager.VerifyRevision(revoked, saved.RevisionID), ErrWorkspaceUnavailable)
}

func TestIMProjectProvenanceRejectsIncompleteResumeProofOnCommit(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	turn := &IMProjectTurn{
		manager: &IMProjectTurnManager{db: f.db},
		scope:   f.scope,
	}
	sentinel := errors.New("incomplete result source proof")
	ctx := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{
		ResumeSourcesErr: sentinel,
	})
	_, err := turn.projectProvenance(ctx)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.ErrorIs(t, err, sentinel)
}

func TestIMProjectLargeExportUsesLiveUniqueChunkSources(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	var sources []types.ResumeSource
	for i := range 81 {
		c := types.Chunk{ID: fmt.Sprintf("source-%d", i), TenantID: 7, KnowledgeID: "doc-1", KnowledgeBaseID: "kb", Content: "updated", ContentRevision: 4, IsEnabled: true, IndexStatus: "ready", ChunkType: types.ChunkTypeText}
		require.NoError(t, f.db.Create(&c).Error)
		src := f.sources[0]
		src.ChunkID = c.ID
		sources = append(sources, src, src)
	}
	manager, proof := independentProjectExport(t, f, sources)
	// 81 chunks from the same document collapse into 1 lightweight document ref
	// rather than an 81-entry per-chunk SHA-256 ledger.
	require.Len(t, proof.ProjectSourceRefs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, proof.ProjectSourceRefs[0].Kind)
	require.Equal(t, "doc-1", proof.ProjectSourceRefs[0].KnowledgeID)
	// Disabling a single chunk does not break document-level visibility;
	// disabling the document itself revokes access.
	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "source-80").UpdateColumn("is_enabled", false).Error)
	require.NoError(t, manager.VerifyOutputRevision(f.ctx, "", "export", false, false, proof))
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc-1").UpdateColumn("enable_status", "disabled").Error)
	require.ErrorIs(t, manager.VerifyOutputRevision(f.ctx, "", "export", false, false, proof), ErrWorkspaceUnavailable)
}

func TestIMProjectChunkProvenanceAcrossRetrievalPaths(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	old := f.sources[0]
	ref := &types.SearchResult{ID: old.ChunkID, KnowledgeBaseID: old.KnowledgeBaseID, KnowledgeID: old.KnowledgeID, Content: "chunk body", ContentRevision: old.ContentRevision}
	raw, err := json.Marshal(octobusiness.QualityTurn{Status: "answered", Sources: []octobusiness.QualitySource{{
		Library: old.KnowledgeBaseID, ChunkID: old.ChunkID, ContentRevision: old.ContentRevision, ContentDigest: old.Digest,
	}}})
	require.NoError(t, err)
	ctx := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{
		References: types.References{ref}, QualityJSON: string(raw), ResumeSources: []types.ResumeSource{old},
		ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return nil },
	})
	turn := &IMProjectTurn{scope: f.scope, manager: &IMProjectTurnManager{db: f.db, files: f.files}}
	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", old.ChunkID).UpdateColumns(map[string]any{"content": "synced", "content_revision": 5}).Error)
	got, err := turn.projectProvenance(ctx)
	require.NoError(t, err)
	require.Len(t, got.SourceRefs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, got.SourceRefs[0].Kind)
	require.Equal(t, old.KnowledgeBaseID, got.SourceRefs[0].KnowledgeBaseID)
	require.Equal(t, old.KnowledgeID, got.SourceRefs[0].KnowledgeID)
	_, err = turn.projectProvenance(types.WithIMKnowledgeScope(ctx, []string{"unbound"}))
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestIMProjectWikiRebuildRetainsOriginalDocuments(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	require.NoError(t, f.db.Create(&types.Knowledge{ID: "doc-2", TenantID: 7, KnowledgeBaseID: "kb", Type: "file", EnableStatus: "enabled"}).Error)
	page := f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1")
	original := types.StringArray{"doc-2|second", "doc-1|first"}
	require.NoError(t, page.UpdateColumn("source_refs", original).Error)
	source := octobusiness.QualitySource{Library: "kb", WikiSlug: "guide", Version: 2, Digest: types.WikiContentDigest("wiki body"), SourceDocs: types.CanonicalWikiSourceDocs(original)}
	raw, err := json.Marshal(octobusiness.QualityTurn{Status: "answered", Sources: []octobusiness.QualitySource{source}})
	require.NoError(t, err)
	convert := func() ([]types.WorkspaceSourceRef, error) {
		return workspaceSourceRefsFromEvidence(f.ctx, f.db, f.scope, nil, string(raw))
	}
	require.NoError(t, page.UpdateColumns(map[string]any{"version": 4, "content": "updated"}).Error)
	refs, err := convert()
	require.NoError(t, err)
	// Both contributing documents are recorded as lightweight document refs.
	require.Len(t, refs, 2)
	for _, r := range refs {
		require.Equal(t, types.WorkspaceSourceDocument, r.Kind)
		require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, r))
	}
	require.NoError(t, page.UpdateColumns(map[string]any{"source_refs": types.StringArray{"doc-2"}, "version": 5}).Error)
	rebuilt, err := convert()
	require.NoError(t, err)
	require.Len(t, rebuilt, 2)
	require.NoError(t, f.db.Delete(&types.Knowledge{}, "id = ?", "doc-1").Error)
	// Deleting doc-1 revokes the doc-1 ref while doc-2 remains valid.
	var doc1Ref types.WorkspaceSourceRef
	for _, r := range refs {
		if r.KnowledgeID == "doc-1" {
			doc1Ref = r
		}
	}
	require.ErrorIs(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, doc1Ref), ErrWorkspaceUnavailable)
	// Deleting historical doc-1 while wiki-1 remains published keeps live doc-2
	// rather than blocking the published Wiki page; unpublishing wiki-1 fails closed.
	afterDelete, err := convert()
	require.NoError(t, err)
	require.Len(t, afterDelete, 1)
	require.Equal(t, "doc-2", afterDelete[0].KnowledgeID)
	require.NoError(t, page.UpdateColumn("status", types.WikiPageStatusDraft).Error)
	_, err = convert()
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)
	require.NoError(t, page.UpdateColumn("status", types.WikiPageStatusPublished).Error)
	bad := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb",
		WikiSlug: "guide", WikiVersion: 2, Digest: types.WikiContentDigest("wiki body"),
		SourceDocs: types.CanonicalWikiSourceDocs([]string{strings.Repeat("x", 129)}),
	}
	require.ErrorIs(t, validateWorkspaceSourceRef(f.scope, bad), ErrWorkspaceManifest)
}

func TestIMProjectWikiZeroSourceRefsIndexPageAllowedAndRevoked(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	// Reproduce the production Wiki "index" (NULL source_refs) and zero-ref
	// concept pages that live Wiki tools legitimately return and record as
	// WikiSourceDocsNone ("[]").
	require.NoError(t, f.db.Create(&types.WikiPage{
		ID: "wiki-index", TenantID: 7, KnowledgeBaseID: "kb", Slug: "index", Title: "Index",
		PageType: "index", Status: types.WikiPageStatusPublished, Content: "# Directory", Version: 11,
		SourceRefs: nil, UpdatedAt: time.Now().UTC(),
	}).Error)
	require.NoError(t, f.db.Create(&types.WikiPage{
		ID: "wiki-concept-zero", TenantID: 7, KnowledgeBaseID: "kb", Slug: "concept/zero", Title: "Concept Zero",
		PageType: "concept", Status: types.WikiPageStatusPublished, Content: "# Concept", Version: 2,
		SourceRefs: types.StringArray{}, UpdatedAt: time.Now().UTC(),
	}).Error)

	quality := octobusiness.QualityTurn{
		Status: "retrieved",
		Sources: []octobusiness.QualitySource{
			{Library: "kb", WikiSlug: "index", Version: 11, Digest: types.WikiContentDigest("# Directory"), SourceDocs: types.WikiSourceDocsNone},
			{Library: "kb", WikiSlug: "concept/zero", Version: 2, Digest: types.WikiContentDigest("# Concept"), SourceDocs: types.WikiSourceDocsNone},
			{Library: "kb", WikiSlug: "guide", Version: 2, Digest: types.WikiContentDigest("wiki body"), SourceDocs: types.CanonicalWikiSourceDocs([]string{"doc-1"})},
		},
	}
	raw, err := json.Marshal(quality)
	require.NoError(t, err)

	refs, err := workspaceSourceRefsFromEvidence(f.ctx, f.db, f.scope, nil, string(raw))
	require.NoError(t, err)
	require.Len(t, refs, 3)

	var indexRef types.WorkspaceSourceRef
	for _, ref := range refs {
		require.NoError(t, validateWorkspaceSourceRef(f.scope, ref))
		require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, ref))
		if ref.WikiSlug == "index" {
			indexRef = ref
		}
	}
	require.Equal(t, types.WikiSourceDocsNone, indexRef.SourceDocs)

	// Commit a real project revision carrying the zero-ref Wiki index provenance.
	body := []byte("<html>deck</html>")
	turn, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 1<<20), workingFence, nil)
	require.NoError(t, err)
	saved, err := turn.Save(f.ctx, []WorkspaceDelta{{
		FileID: "deck", Path: "deck.html", Kind: "file", Size: int64(len(body)), SHA256: workspaceDigest(body),
		SourceRefs: refs,
		Open:       func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
	}})
	require.NoError(t, err)
	require.Len(t, saved.Files, 1)

	// Unpublishing or deleting the index page must still fail closed with
	// ErrWorkspaceSourceProvenance (and backwards-compatible ErrWorkspaceUnavailable).
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-index").UpdateColumn("status", types.WikiPageStatusDraft).Error)
	err = VerifyWorkspaceSource(f.ctx, f.db, f.scope, indexRef)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-index").UpdateColumn("status", types.WikiPageStatusPublished).Error)
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, indexRef))

	require.NoError(t, f.db.Delete(&types.WikiPage{}, "id = ?", "wiki-index").Error)
	err = VerifyWorkspaceSource(f.ctx, f.db, f.scope, indexRef)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)

	// Legacy persisted Wiki refs verify at KB + published-page + document level
	// without failing on empty SourceDocs or wiki refreshes, while deleting the
	// underlying page or KB still fails closed.
	legacyZero := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb",
		WikiSlug: "concept/zero", WikiVersion: 2, Digest: types.WikiContentDigest("# Concept"),
	}
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyZero))
	require.NoError(t, f.db.Delete(&types.WikiPage{}, "id = ?", "wiki-concept-zero").Error)
	require.ErrorIs(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyZero), ErrWorkspaceSourceProvenance)

	// Context cancellation or missing DB tx must NOT be misclassified as provenance revocation.
	canceledCtx, cancel := context.WithCancel(f.ctx)
	cancel()
	err = VerifyWorkspaceSource(canceledCtx, f.db, f.scope, indexRef)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, errors.Is(err, ErrWorkspaceSourceProvenance))

	err = VerifyWorkspaceSource(f.ctx, nil, f.scope, indexRef)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.False(t, errors.Is(err, ErrWorkspaceSourceProvenance))
}

// The fixture's legacy release has a different revision. A live turn must
// derive the source identity from the current binding, never that snapshot.
func newLiveProjectSourceFixture(t *testing.T) *imProjectSourceFixture {
	t.Helper()
	f := newIMProjectSourceFixture(t)
	f.ctx = types.WithIMOriginalScope(f.ctx, types.IMOriginalsLiveMode, []string{"kb"})
	require.NoError(t, f.db.Exec("UPDATE knowledges SET file_path=? WHERE id='doc-1'", types.BuildResourcePath(f.handle)).Error)
	file, err := octointegration.NewStore(f.db).LiveOriginal(f.ctx, 7, "kb", "doc-1")
	require.NoError(t, err)
	require.Equal(t, f.originalSHA, file.SHA256)
	f.sources[3].DocumentRevision = file.Revision
	return f
}

func TestIMProjectSourceLiveOriginal(t *testing.T) {
	f := newLiveProjectSourceFixture(t)
	resolve := func(ctx context.Context, src types.ResumeSource, registered []types.KnowledgeOriginalRef) ([]types.KnowledgeOriginalRef, []types.WorkspaceSourceRef, error) {
		return workspaceSourceRefsFromResumeSources(ctx, f.db, f.files, f.scope, []types.ResumeSource{src}, registered, true)
	}
	// In live mode, resource and original ResumeSources map to lightweight
	// document-level provenance verified at the KB + published-document boundary.
	origs, docRefs, err := resolve(f.ctx, f.sources[2], nil)
	require.NoError(t, err)
	require.Empty(t, origs)
	require.Len(t, docRefs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, docRefs[0].Kind)
	require.Equal(t, "kb", docRefs[0].KnowledgeBaseID)
	require.Equal(t, "doc-1", docRefs[0].KnowledgeID)

	registered := []types.KnowledgeOriginalRef{{
		TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc-1", ResourceID: "res-1",
		PolicyRevision: types.IMOriginalsLiveMode, SourceRevision: f.sources[3].DocumentRevision,
		SourceSHA256: f.originalSHA, SHA256: f.originalSHA, Size: int64(len(f.originalBody)),
		Name: "source.pdf", Kind: "original",
	}}
	gotOrigs, gotDocs, err := resolve(f.ctx, f.sources[3], registered)
	require.NoError(t, err)
	require.Equal(t, registered, gotOrigs)
	require.Equal(t, docRefs, gotDocs)

	turn, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 1<<20), workingFence, nil)
	require.NoError(t, err)
	edit := workspaceEdit("sourced-file", "body")
	edit.Path, edit.Sources, edit.SourceRefs = "sourced.txt", registered, docRefs
	manifest, err := turn.Save(f.ctx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	_, err = f.store.Read(f.ctx, f.scope, manifest.RevisionID)
	require.NoError(t, err)

	// Out-of-scope KB, revoked original scope, and disabled document all fail closed.
	_, _, err = resolve(types.WithIMKnowledgeScope(f.ctx, []string{"other"}), f.sources[3], registered)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = f.store.Read(types.WithIMOriginalScope(f.ctx, types.IMOriginalsLiveMode, []string{"other"}), f.scope, manifest.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc-1").Update("enable_status", "disabled").Error)
	_, _, err = resolve(f.ctx, f.sources[3], registered)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = f.store.Read(f.ctx, f.scope, manifest.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestResumeSourceLiveOriginal(t *testing.T) {
	f := newLiveProjectSourceFixture(t)
	svc := &agentService{db: f.db}
	src := f.sources[3]
	require.True(t, svc.resumeOriginalSourceCurrent(f.ctx, src))
	require.False(t, svc.resumeOriginalSourceCurrent(types.WithIMKnowledgeScope(f.ctx, []string{"other"}), src))
	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	require.False(t, svc.resumeOriginalSourceCurrent(cancelled, src))
	bad := src
	bad.Digest = strings.Repeat("0", 64)
	require.False(t, svc.resumeOriginalSourceCurrent(f.ctx, bad))
	bad = src
	bad.DocumentRevision = "source-v1"
	require.False(t, svc.resumeOriginalSourceCurrent(f.ctx, bad))
	for _, change := range []string{
		"enable_status='disabled'", "deleted_at=CURRENT_TIMESTAMP", "octo_content_revision=2",
		`type='manual',metadata='{"status":"draft","content":"original bytes"}'`,
	} {
		t.Run(change, func(t *testing.T) {
			tx := f.db.Begin()
			require.NoError(t, tx.Error)
			defer tx.Rollback()
			require.NoError(t, tx.Exec("UPDATE knowledges SET "+change+" WHERE id='doc-1'").Error)
			check := &agentService{db: tx}
			require.False(t, check.resumeOriginalSourceCurrent(f.ctx, src))
		})
	}
}

func projectSourceSession(f *imProjectSourceFixture) *sessionService {
	return &sessionService{
		knowledgeService:     &knowledgeService{repo: repository.NewKnowledgeRepository(f.db)},
		chunkService:         &chunkService{chunkRepository: repository.NewChunkRepository(f.db)},
		knowledgeBaseService: &knowledgeBaseService{repo: repository.NewKnowledgeBaseRepository(f.db)},
		agentService:         &agentService{db: f.db},
	}
}

func TestIMProjectSourceReparse(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	sessions := projectSourceSession(f)
	req := &types.QARequest{KnowledgeBaseIDs: []string{"kb"}}
	validate := func(ctx context.Context, sources []types.ResumeSource) error {
		return sessions.ValidateIMProjectCommitSources(ctx, req, sources)
	}
	source := f.sources[0]
	ref := &types.SearchResult{ID: source.ChunkID, KnowledgeID: source.KnowledgeID, KnowledgeBaseID: "kb", Content: "chunk body", ContentRevision: 2}
	raw := `{"sources":[{"library":"kb","chunk_id":"chunk-1"}]}`
	ctx := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{
		References: types.References{ref}, QualityJSON: raw, ResumeSources: []types.ResumeSource{source},
		ValidateResumeSources: validate,
	})
	turn := &IMProjectTurn{scope: f.scope, manager: &IMProjectTurnManager{db: f.db, files: f.files}}
	// Audit truncation alone must not block project provenance when references
	// and retained sources are authorized; status=failed still blocks.
	for _, truncRaw := range []string{`{"truncated":true}`, `{"truncated":true,"sources":[{"library":"kb","chunk_id":"chunk-1"}]}`} {
		truncated := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{References: types.References{ref}, QualityJSON: truncRaw})
		prov, provErr := turn.projectProvenance(truncated)
		require.NoError(t, provErr)
		require.Len(t, prov.SourceRefs, 1)
	}
	failedQuality := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{References: types.References{ref}, QualityJSON: `{"status":"failed"}`})
	_, err := turn.projectProvenance(failedQuality)
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)
	// Rich chunk metadata (MatchedImages/SubChunkID) without CitationSources
	// resolves via its authorized parent document instead of failing closed.
	richRef := *ref
	richRef.MatchedImages = []types.MatchedImage{{URL: "https://example.com/img.png"}}
	richRef.SubChunkID = []string{"sub-1"}
	richCtx := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{References: types.References{&richRef}})
	richProv, richErr := turn.projectProvenance(richCtx)
	require.NoError(t, richErr)
	require.Len(t, richProv.SourceRefs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, richProv.SourceRefs[0].Kind)
	before, err := turn.projectProvenance(ctx)
	require.NoError(t, err)
	require.Len(t, before.SourceRefs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, before.SourceRefs[0].Kind)
	verify := func() error { return VerifyWorkspaceSource(ctx, f.db, f.scope, before.SourceRefs[0]) }
	// Document-level provenance remains valid across chunk disable/reparse/purge
	// while the parent document itself is enabled and published.
	require.NoError(t, f.db.Exec("UPDATE chunks SET is_enabled=false").Error)
	require.NoError(t, verify())
	require.NoError(t, f.db.Exec("UPDATE chunks SET deleted_at=CURRENT_TIMESTAMP").Error)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET active_parse_generation=1").Error)
	require.NoError(t, verify())
	require.Error(t, sessions.ValidateResumeSources(ctx, req, []types.ResumeSource{source}))
	require.NoError(t, validate(ctx, []types.ResumeSource{source}))
	require.Error(t, validate(types.WithIMKnowledgeScope(ctx, []string{"other"}), []types.ResumeSource{source}))
	after, err := turn.projectProvenance(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, after.SourceRefs)
	require.NoError(t, f.db.Unscoped().Delete(&types.Chunk{}, "id = ?", source.ChunkID).Error)
	require.NoError(t, verify())
	require.NoError(t, validate(ctx, []types.ResumeSource{source}))
	purged, err := turn.projectProvenance(ctx)
	require.NoError(t, err)
	require.Len(t, purged.SourceRefs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, purged.SourceRefs[0].Kind)
	// Disabling or deleting the document itself still fails closed.
	require.NoError(t, f.db.Exec("UPDATE knowledges SET enable_status='disabled'").Error)
	require.ErrorIs(t, verify(), ErrWorkspaceSourceProvenance)
	_, err = turn.projectProvenance(ctx)
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)
}

func TestIMProjectSourceLiveDocumentRefresh(t *testing.T) {
	f := newLiveProjectSourceFixture(t)
	var doc types.Knowledge
	require.NoError(t, f.db.Take(&doc).Error)
	ref := &types.SearchResult{
		ID: types.DocumentResultSourceID(doc.ID), KnowledgeID: doc.ID, KnowledgeBaseID: "kb",
		ResultDocumentVersion: types.KnowledgeDistributionFingerprint(&doc), ResultDocumentDigest: f.originalSHA, ResultDocumentPages: "1",
	}
	ctx := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{References: types.References{ref}})
	turn := &IMProjectTurn{scope: f.scope, manager: &IMProjectTurnManager{db: f.db, files: f.files}}
	before, err := turn.projectProvenance(ctx)
	require.NoError(t, err)
	require.Len(t, before.SourceRefs, 1)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET octo_content_revision=3").Error)
	require.NoError(t, VerifyWorkspaceSource(ctx, f.db, f.scope, before.SourceRefs[0]))
	after, err := turn.projectProvenance(ctx)
	require.NoError(t, err)
	require.NotEqual(t, before.SourceRefs, after.SourceRefs)
	require.NoError(t, f.db.Exec("UPDATE resource_bindings SET relation='attachment'").Error)
	_, err = turn.projectProvenance(ctx)
	require.ErrorIs(t, err, ErrWorkspaceSourceProvenance)
}

// TestIMProjectSourceDeletedChunks verifies that legacy chunk provenance refs
// verify at the KB/document visibility level: chunk reparsing/removal does not
// break workspace files while the parent document is active and authorized,
// whereas disabling/deleting/drafting the parent document or removing the KB
// from scope fails closed.
func TestIMProjectSourceDeletedChunks(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	src := f.sources[0]
	legacyChunkRef := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceChunk, TenantID: 7, KnowledgeBaseID: src.KnowledgeBaseID,
		KnowledgeID: src.KnowledgeID, ChunkID: src.ChunkID, ContentRevision: src.ContentRevision, Digest: src.Digest,
	}
	// Deleting the individual chunk does not break a legacy persisted chunk ref
	// as long as the parent document and KB remain authorized and published.
	require.NoError(t, repository.NewChunkRepository(f.db).DeleteChunk(f.ctx, 7, src.ChunkID))
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyChunkRef))

	// Removing KB from IM scope fails closed.
	require.ErrorIs(t, VerifyWorkspaceSource(types.WithIMKnowledgeScope(f.ctx, []string{"other"}), f.db, f.scope, legacyChunkRef), ErrWorkspaceSourceProvenance)

	// Disabling or deleting the parent document fails closed.
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", src.KnowledgeID).UpdateColumn("enable_status", "disabled").Error)
	require.ErrorIs(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyChunkRef), ErrWorkspaceSourceProvenance)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", src.KnowledgeID).UpdateColumn("enable_status", "enabled").Error)
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyChunkRef))
	require.NoError(t, f.db.Delete(&types.Knowledge{}, "id = ?", src.KnowledgeID).Error)
	require.ErrorIs(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyChunkRef), ErrWorkspaceSourceProvenance)
}

func TestIMProjectSourceLightweightDocumentProvenanceAndLegacyWikiCompat(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	// Simulate 20 real chunks + wiki references pointing to the same document:
	// provenance collapses to a single compact document-level ref instead of a
	// huge per-chunk/wiki SHA-256 ledger.
	refs := make(types.References, 0, 20)
	for i := range 20 {
		chunkID := fmt.Sprintf("chunk-extra-%d", i)
		body := fmt.Sprintf("chunk body %d", i)
		require.NoError(t, f.db.Create(&types.Chunk{
			ID: chunkID, TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			Content: body, ContentRevision: 1, IsEnabled: true, IndexStatus: "ready",
			ChunkType: types.ChunkTypeText,
		}).Error)
		refs = append(refs, &types.SearchResult{
			ID:              chunkID,
			KnowledgeBaseID: "kb",
			KnowledgeID:     "doc-1",
			Content:         body,
			ContentRevision: 1,
		})
	}
	ctx := WithIMProjectSourceEvidence(f.ctx, IMProjectSourceEvidence{
		References:            refs,
		ResumeSources:         f.sources[:2], // chunk + wiki for doc-1
		ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return nil },
	})
	turn := &IMProjectTurn{scope: f.scope, manager: &IMProjectTurnManager{db: f.db, files: f.files}}
	prov, err := turn.projectProvenance(ctx)
	require.NoError(t, err)
	require.Len(t, prov.SourceRefs, 1, "many chunks + wiki for one doc must collapse to a single document-level ref")
	require.Equal(t, types.WorkspaceSourceDocument, prov.SourceRefs[0].Kind)
	require.Equal(t, "kb", prov.SourceRefs[0].KnowledgeBaseID)
	require.Equal(t, "doc-1", prov.SourceRefs[0].KnowledgeID)
	require.Empty(t, prov.SourceRefs[0].ChunkID)
	require.Empty(t, prov.SourceRefs[0].WikiSlug)

	// Legacy persisted WorkspaceSourceWiki rows still verify at KB/document visibility level
	// even if the wiki page digest changed, while drafting/deleting the wiki or revoking KB fails closed.
	legacyWiki := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb",
		WikiSlug: "guide", WikiVersion: 1, Digest: strings.Repeat("a", 64),
	}
	require.NoError(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyWiki))
	require.ErrorIs(t, VerifyWorkspaceSource(types.WithIMKnowledgeScope(f.ctx, []string{"other"}), f.db, f.scope, legacyWiki), ErrWorkspaceSourceProvenance)
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("slug = ?", "guide").UpdateColumn("status", types.WikiPageStatusDraft).Error)
	require.ErrorIs(t, VerifyWorkspaceSource(f.ctx, f.db, f.scope, legacyWiki), ErrWorkspaceSourceProvenance)
}

func TestIMProjectCommitAndResumeSourcesLiveModeSurvivesSyncAndBlocksRevocation(t *testing.T) {
	f := newLiveProjectSourceFixture(t)
	sessions := projectSourceSession(f)
	req := &types.QARequest{KnowledgeBaseIDs: []string{"kb"}}

	// Simulate chunk, document, resource, and source_image ResumeSources from
	// a long multi-agent turn during which a background datasource sync updated
	// the chunk/document/file bytes while keeping the document published.
	sources := []types.ResumeSource{
		{
			Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			ChunkID: "chunk-1", ContentRevision: 1, Digest: strings.Repeat("1", 64),
		},
		{
			Kind: types.ResumeSourceKindDocument, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			DocumentRevision: "old-rev-before-sync", Digest: strings.Repeat("2", 64),
		},
		{
			Kind: types.ResumeSourceKindResource, KnowledgeBaseID: "kb", KnowledgeID: "doc-1",
			ResourceRef: "original://opaque", ResourceID: "res-1", ResourceKind: "source_image",
			DocumentRevision: "old-rev-before-sync", Digest: strings.Repeat("3", 64),
		},
	}
	// Mutate chunk index_status to pending and mutate file bytes on disk to
	// simulate a mid-turn background sync.
	require.NoError(t, f.db.Exec("UPDATE chunks SET index_status='pending', content_revision=9").Error)
	require.NoError(t, os.WriteFile(filepath.Join(f.root, "sources", "source.pdf"), []byte("synced new bytes"), 0o600))

	require.NoError(t, sessions.ValidateIMProjectCommitSources(f.ctx, req, sources))
	_, refs, err := workspaceSourceRefsFromResumeSources(f.ctx, f.db, nil, f.scope, sources, nil, true)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, refs[0].Kind)

	// Real revocations still fail closed: KB out of scope, disabled doc, deleted doc.
	require.Error(t, sessions.ValidateIMProjectCommitSources(types.WithIMKnowledgeScope(f.ctx, []string{"other"}), req, sources))
	_, _, err = workspaceSourceRefsFromResumeSources(types.WithIMKnowledgeScope(f.ctx, []string{"other"}), f.db, nil, f.scope, sources, nil, true)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	require.NoError(t, f.db.Exec("UPDATE knowledges SET enable_status='disabled' WHERE id='doc-1'").Error)
	require.Error(t, sessions.ValidateIMProjectCommitSources(f.ctx, req, sources))
	_, _, err = workspaceSourceRefsFromResumeSources(f.ctx, f.db, nil, f.scope, sources, nil, true)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}
