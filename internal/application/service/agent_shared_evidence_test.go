package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type sharedEvidenceChunks struct {
	interfaces.ChunkService
	repo interfaces.ChunkRepository
}

func (s sharedEvidenceChunks) GetRepository() interfaces.ChunkRepository { return s.repo }

type sharedEvidenceWikiPages struct {
	interfaces.WikiPageService
	page *types.WikiPage
	err  error
}

func (s *sharedEvidenceWikiPages) GetPageBySlug(_ context.Context, kbID, slug string) (*types.WikiPage, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.page == nil || s.page.KnowledgeBaseID != kbID || s.page.Slug != slug {
		return nil, errors.New("wiki page not found")
	}
	return s.page, nil
}

type wikiEvidenceModel struct {
	resultTestChat
	t     *testing.T
	calls int
}

func (m *wikiEvidenceModel) GetModelID() string   { return "wiki-evidence" }
func (m *wikiEvidenceModel) GetModelName() string { return "wiki-evidence" }
func (m *wikiEvidenceModel) ChatStream(
	_ context.Context, msgs []chat.Message, _ *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	m.calls++
	out := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls"}
	if m.calls == 1 {
		out.ToolCalls = []types.LLMToolCall{{
			ID: "wiki-1", Type: "function",
			Function: types.FunctionCall{Name: tools.ToolWikiReadPage, Arguments: `{"slugs":["guide"]}`},
		}}
	} else {
		require.Equal(m.t, "tool", msgs[len(msgs)-1].Role)
		require.Contains(m.t, msgs[len(msgs)-1].Content, "wiki body")
		out.FinishReason = "stop"
		out.Content = "wiki-only answer"
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- out
	close(ch)
	return ch, nil
}

func TestSharedEvidenceChannelWorkerKeepsTextOnlyGrant(t *testing.T) {
	f := newChannelTestTurn(t)
	f.ctx = types.WithIMOriginals(f.ctx, "release-1")
	turn := f.attach(t)
	worker, stop := turn.workerContext(f.ctx, &collaboration.Binding{Scope: f.scope, Child: &collaboration.Work{Scope: f.scope}}, []string{"kb"})
	defer stop()
	release, scoped := types.IMOriginalsFromContext(worker)
	require.True(t, scoped)
	require.Empty(t, release)
	require.Equal(t, "release-1", evidenceRelease(worker))
	require.True(t, types.IMKnowledgeScopeAllows(worker, "kb"))
	require.False(t, types.IMKnowledgeScopeAllows(worker, "other"))
	require.Nil(t, worker.Value(channelTestSecret{}))
}

func TestSharedEvidenceIMParentWorkerAndFreshReview(t *testing.T) {
	svc, engine := childRecallFixture()
	coordinator, _, _, _ := collaborationService(t)
	runtime := coordinator.Runtime
	base := collaboration.WithBinding(childRecallContext(t.Context(), "root", "unused"), nil)
	base = types.WithIMOriginals(types.WithIMKnowledgeScope(base, []string{"kb"}), "release-1")
	parent, err := runtime.AcquireParent(base, collaboration.Scope{TenantID: 1, UserID: "viewer", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	ctx, stop := parent.Start(base)
	defer stop()
	require.NoError(t, runtime.Configure(ctx, parent.Scope, parent.ParentOwner, nil))
	params := types.SearchParams{QueryText: "lookup", MatchCount: 2, SkipContextEnrichment: true}
	hits, err := svc.HybridSearch(ctx, "kb", params)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Len(t, svc.childRecall.entries, 1)
	hits[0].Content = "private edit"
	runtime.Run = func(call context.Context, w collaboration.Work) (collaboration.Result, error) {
		bound := &collaboration.Binding{Runtime: runtime, Scope: w.Scope, Child: &w}
		worker := collaboration.WithBinding(call, bound)
		inherited, checkErr := bound.EvidenceSources(worker)
		if checkErr != nil || len(inherited) != 0 {
			return collaboration.Result{}, collaboration.ErrScope
		}
		hits, err := svc.HybridSearch(worker, "kb", params)
		if err != nil {
			return collaboration.Result{}, err
		}
		if len(hits) != 1 || hits[0].Content != "current answer" {
			return collaboration.Result{}, collaboration.ErrScope
		}
		own, checkErr := bound.EvidenceSources(worker)
		if checkErr != nil || len(own) != 1 || own[0].Member != w.Member.ID || own[0].Chunk != "chunk" {
			return collaboration.Result{}, collaboration.ErrScope
		}
		return collaboration.Result{Answer: "reviewed"}, nil
	}
	_, err = runtime.Spawn(ctx, parent.Scope, "spawn", "research", "a", "{}", "verify")
	require.NoError(t, err)
	runtime.Tick(base)
	require.Eventually(t, func() bool {
		group, err := runtime.Store.Read(ctx, parent.Scope)
		return err == nil && group.Members[0].Runs[0].State == "succeeded" && len(group.SharedEvidence) == 2
	}, 5*time.Second, 10*time.Millisecond)
	require.EqualValues(t, 1, engine.retrieveCalls.Load())
	original, err := svc.HybridSearch(types.WithRequireCompleteRetrieval(ctx), "kb", params)
	require.NoError(t, err)
	require.Len(t, original, 1)
	require.Equal(t, "current answer", original[0].Content)
	require.EqualValues(t, 2, engine.retrieveCalls.Load())
	group, err := runtime.Store.Read(ctx, parent.Scope)
	require.NoError(t, err)
	var refs []collaboration.EvidenceVersion
	for _, r := range group.SharedEvidence {
		refs = append(refs, r)
	}
	doc := svc.kgRepo.(*childRecallDocuments).doc
	c := svc.chunkRepo.(*childRecallChunks).chunks["chunk"]
	history := &agentHistoryEvidence{documents: &historyEvidenceDocuments{doc: doc}, chunks: sharedEvidenceChunks{repo: svc.chunkRepo}, targets: types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, TenantID: 1, KnowledgeBaseID: "kb"}}}
	require.True(t, history.currentShared(ctx, refs))
	// The worker can revalidate the same source but cannot read originals.
	worker := withEvidenceRelease(types.WithIMOriginals(ctx, ""), "release-1")
	rev, ok := types.IMOriginalsFromContext(worker)
	require.True(t, ok)
	require.Empty(t, rev)
	require.True(t, history.currentShared(worker, refs))
	require.False(t, history.currentShared(withEvidenceRelease(worker, "release-2"), refs))
	require.False(t, history.currentShared(types.WithIMOriginals(ctx, "release-2"), refs))
	require.False(t, history.currentShared(types.WithIMKnowledgeScope(ctx, nil), refs))
	doc.EnableStatus = "disabled"
	require.False(t, history.currentShared(ctx, refs))
	doc.EnableStatus = "enabled"
	doc.OctoContentRevision++
	require.False(t, history.currentShared(ctx, refs))
	doc.OctoContentRevision--
	c.ContentRevision++
	require.False(t, history.currentShared(ctx, refs))
	c.ContentRevision--
	c.Content = "silent change"
	require.False(t, history.currentShared(ctx, refs))
}

type directEvidenceRepo struct{ pageEvidenceChunkRepo }

func (r directEvidenceRepo) ListChunksByID(_ context.Context, tenant uint64, ids []string) ([]*types.Chunk, error) {
	if tenant != r.chunk.TenantID || len(ids) != 1 || ids[0] != r.chunk.ID {
		return nil, collaboration.ErrScope
	}
	return []*types.Chunk{r.chunk}, nil
}

func TestSharedEvidenceDirectDocumentStaysOutOfIndependentSibling(t *testing.T) {
	base, h, _ := historyEvidenceFixture()
	base = types.WithIMOriginals(types.WithIMKnowledgeScope(base, []string{"kb"}), "")
	base = withChildSearchScope(base, h.targets)
	row := h.chunks.(*historyEvidenceChunks).chunk
	row.ChunkType = types.ChunkTypeText
	row.Content = "short text ![hidden](resource://private)"
	h.chunks = sharedEvidenceChunks{repo: directEvidenceRepo{pageEvidenceChunkRepo{chunk: row}}}
	h.documents = pageEvidenceDocs{h.documents.(*historyEvidenceDocuments)}
	doc := tools.NewReadDocumentTool(h.documents, h.chunks, h.targets).WithEvidenceRecorder(h.rememberDocument)
	coordinator, _, _, _ := collaborationService(t)
	r := coordinator.Runtime
	parent, err := r.AcquireParent(base, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	ctx, stop := parent.Start(base)
	defer stop()
	require.NoError(t, r.Configure(ctx, parent.Scope, parent.ParentOwner, nil))
	held := make(chan struct{})
	release := make(chan struct{})
	ready := make(chan *collaboration.Binding, 1)
	r.Run = func(call context.Context, w collaboration.Work) (collaboration.Result, error) {
		b := &collaboration.Binding{Runtime: r, Scope: w.Scope, Child: &w}
		worker := collaboration.WithBinding(call, b)
		if w.Member.Name == "reader" {
			result, err := doc.Execute(worker, json.RawMessage(`{"id":"doc"}`))
			if err != nil {
				return collaboration.Result{}, err
			}
			if !result.Success || len(result.ResultSources) != 1 || len(result.Output) > 4096 {
				return collaboration.Result{}, collaboration.ErrScope
			}
			if err := b.MessageParent(worker, "progress", "available now"); err != nil {
				return collaboration.Result{}, err
			}
			close(held)
		} else {
			ready <- b
		}
		select {
		case <-release:
		case <-call.Done():
		}
		return collaboration.Result{Answer: "done"}, nil
	}
	r.Poll = 10 * time.Millisecond
	r.Prune = nil
	r.Start(base)
	defer func() {
		close(release)
		require.NoError(t, r.Stop(context.Background()))
	}()
	_, err = r.Spawn(ctx, parent.Scope, "first", "reader", "a", "{}", "read")
	require.NoError(t, err)
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not post live message")
	}
	_, err = r.Spawn(ctx, parent.Scope, "second", "reviewer", "b", "{}", "review message")
	require.NoError(t, err)
	var reviewer *collaboration.Binding
	select {
	case reviewer = <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("reviewer not claimed")
	}
	require.Empty(t, reviewer.Child.Run.InputRuns, "reader is still running")
	refs, err := reviewer.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Empty(t, refs, "a live sibling progress message is not an input")
	group, err := r.Store.Read(ctx, parent.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 2)
	readerRun := group.Members[0].Runs[0].ID
	reviewerRun := group.Members[1].Runs[0].ID
	require.NoError(t, r.Store.Change(ctx, parent.Scope, func(g *collaboration.Group) error {
		for _, m := range g.Members {
			if m.ID == group.Members[1].ID {
				v := m.Runs[0]
				if v.ID != reviewerRun {
					return collaboration.ErrScope
				}
				v.InputRuns = []string{readerRun}
			}
		}
		return nil
	}))
	refs, err = reviewer.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Equal(t, row.ID, refs[0].Chunk)
	require.True(t, h.currentShared(ctx, refs))
	row.ContentRevision++
	require.False(t, h.currentShared(ctx, refs))
	parentRefs, err := parent.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, parentRefs, 1)
	require.Equal(t, row.ID, parentRefs[0].Chunk)
	require.False(t, h.currentShared(ctx, parentRefs))
}

type pdfEvidenceOriginalReader struct {
	digest  string
	revoked bool
}

func (r *pdfEvidenceOriginalReader) CanShowCandidates() bool { return true }
func (r *pdfEvidenceOriginalReader) Revalidate(context.Context) error {
	if r.revoked {
		return errors.New("revoked")
	}
	return nil
}

func (r *pdfEvidenceOriginalReader) Read(
	_ context.Context, k *types.Knowledge, _ int, stage io.Writer,
) (types.KnowledgeOriginalRef, error) {
	data := []byte(k.ID)
	n, err := stage.Write(data)
	return types.KnowledgeOriginalRef{
		TenantID: k.TenantID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID,
		SHA256: r.digest, Size: int64(n), Kind: "original",
	}, err
}

func TestSharedEvidencePhysicalPDFDocumentVersionAndRevocation(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	row := h.chunks.(*historyEvidenceChunks).chunk
	row.ChunkType = types.ChunkTypeText
	row.Content = "indexed text"
	row.IsEnabled = true
	h.chunks = sharedEvidenceChunks{repo: directEvidenceRepo{pageEvidenceChunkRepo{chunk: row}}}
	docs := pageEvidenceDocs{h.documents.(*historyEvidenceDocuments)}
	h.documents = docs
	doc := docs.doc
	doc.EnableStatus = "enabled"
	doc.FileType = "pdf"
	doc.FileName = "deck.pdf"
	doc.FilePath = "resource://AbCdEfGhIjKlMnOpQrStUv"
	digest := sha256.Sum256([]byte(doc.ID))
	originalDigest := hex.EncodeToString(digest[:])
	doc.FileHash = originalDigest
	reader := &pdfEvidenceOriginalReader{digest: originalDigest}
	originalRevoked := false
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ctx = types.WithIMOriginals(ctx, "release-1")
	ctx = types.WithKnowledgeOriginals(ctx, reader)
	ctx = types.WithIMOriginalCheck(ctx, func(_ context.Context, kb, id, resource string) (string, error) {
		if originalRevoked || kb != doc.KnowledgeBaseID || id != doc.ID || resource != doc.FilePath {
			return "", errors.New("original revoked")
		}
		return originalDigest, nil
	})
	ctx = types.WithPDFRenderer(ctx, func(_ context.Context, _ io.Reader, _ types.KnowledgeOriginalRef, _ []int) ([]types.PDFPage, error) {
		return []types.PDFPage{{Number: 1, Text: "authorized page", Method: "render"}}, nil
	})
	ctx = withChildSearchScope(ctx, h.targets)
	tool := tools.NewReadDocumentTool(h.documents, h.chunks, h.targets).ForOriginals(ctx).
		WithDocumentEvidenceRecorder(h.rememberDocumentVersion)
	coordinator, _, _, _ := collaborationService(t)
	r := coordinator.Runtime
	parent, err := r.AcquireParent(ctx, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	parentCtx, stop := parent.Start(ctx)
	defer stop()
	require.NoError(t, r.Configure(parentCtx, parent.Scope, parent.ParentOwner, nil))
	result, err := tool.Execute(parentCtx, json.RawMessage(`{"id":"doc","pdf_pages":[1]}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Len(t, result.ResultSources, 1)
	pageSource := result.ResultSources[0]
	require.Equal(t, tools.DocumentResultSourceID(doc.ID), pageSource.ID)
	require.Equal(t, doc.ID, pageSource.KnowledgeID)
	require.Equal(t, doc.KnowledgeBaseID, pageSource.KnowledgeBaseID)
	require.Equal(t, types.KnowledgeDistributionFingerprint(doc), pageSource.ResultDocumentVersion)
	require.Equal(t, originalDigest, pageSource.ResultDocumentDigest)
	require.Empty(t, pageSource.Content, "physical pages are document evidence, not fake chunks")
	require.NotEqual(t, row.ID, pageSource.ID)
	observed := *doc
	expectedVersion := types.KnowledgeDistributionFingerprint(&observed)
	expectedDigest := originalDigest

	// A regular chunk read can coexist with physical document evidence.
	require.NoError(t, h.rememberDocument(parentCtx, doc, types.References{{
		ID: row.ID, KnowledgeID: doc.ID, KnowledgeBaseID: doc.KnowledgeBaseID,
		Content: row.Content, ContentRevision: row.ContentRevision,
	}}))
	group, err := r.Store.Read(parentCtx, parent.Scope)
	require.NoError(t, err)
	require.Len(t, group.SharedEvidence, 2)
	refs := make([]collaboration.EvidenceVersion, 0, len(group.SharedEvidence))
	documentRefs := 0
	for _, ref := range group.SharedEvidence {
		refs = append(refs, ref)
		if ref.DocumentOnly() {
			documentRefs++
			require.Equal(t, doc.ID, ref.Document)
			require.Equal(t, doc.KnowledgeBaseID, ref.Library)
			require.Equal(t, types.KnowledgeDistributionFingerprint(doc), ref.Version)
			require.Equal(t, originalDigest, ref.Digest)
			require.Equal(t, "1", ref.Pages)
			require.Equal(t, "release-1", ref.Release)
			require.True(t, ref.Scoped)
		}
	}
	require.Equal(t, 1, documentRefs)
	require.True(t, h.currentShared(parentCtx, refs))

	// A text-only worker has no raw-original authority but still checks the
	// live document version, release and shared access.
	worker := withEvidenceRelease(types.WithIMOriginals(parentCtx, ""), "release-1")
	require.True(t, h.currentShared(worker, refs))
	require.False(t, h.currentShared(types.WithIMOriginals(parentCtx, "release-2"), refs))
	require.False(t, h.currentShared(types.WithIMKnowledgeScope(parentCtx, []string{"other"}), refs))

	// Original digest, document version, publication and access changes all
	// fail closed, including the derived answer/file completion boundary.
	changed := sha256.Sum256([]byte("changed"))
	originalDigest = hex.EncodeToString(changed[:])
	require.False(t, h.currentShared(parentCtx, refs))
	originalDigest = doc.FileHash
	doc.OctoContentRevision++
	require.False(t, h.currentShared(parentCtx, refs))
	doc.OctoContentRevision--
	doc.EnableStatus = "disabled"
	require.False(t, h.currentShared(parentCtx, refs))
	doc.EnableStatus = "enabled"
	originalRevoked = true
	require.False(t, h.currentShared(parentCtx, refs))
	originalRevoked = false

	// The recorder must bind the exact version and approved bytes checked
	// before rendering, not whatever another request publishes in between.
	doc.OctoContentRevision++
	require.ErrorIs(t, h.rememberDocumentVersion(parentCtx, &observed, expectedVersion, expectedDigest, "1"), collaboration.ErrScope)
	doc.OctoContentRevision--
	changedBetween := sha256.Sum256([]byte("changed between render and record"))
	originalDigest = hex.EncodeToString(changedBetween[:])
	require.ErrorIs(t, h.rememberDocumentVersion(parentCtx, &observed, expectedVersion, expectedDigest, "1"), collaboration.ErrScope)
	originalDigest = doc.FileHash
	group, err = r.Store.Read(parentCtx, parent.Scope)
	require.NoError(t, err)
	require.Len(t, group.SharedEvidence, 2, "a failed version check must not register evidence")

	replaced := sha256.Sum256([]byte("replaced"))
	doc.FileHash = hex.EncodeToString(replaced[:])
	require.False(t, h.currentShared(parentCtx, refs))
}

func TestSharedEvidencePartitionsReleaseAndInvalidatesSameText(t *testing.T) {
	for _, change := range []string{"chunk", "document", "release", "empty-vector"} {
		t.Run(change, func(t *testing.T) {
			svc, engine := childRecallFixture()
			ctx := types.WithIMOriginals(childRecallContext(t.Context(), "root", "member"), "one")
			params := types.SearchParams{QueryText: "lookup", MatchCount: 2, SkipContextEnrichment: true}
			if change == "empty-vector" {
				engine.canned[0].Content = ""
			}
			_, err := svc.HybridSearch(ctx, "kb", params)
			require.NoError(t, err)
			require.Len(t, svc.childRecall.entries, 1)
			switch change {
			case "chunk":
				svc.chunkRepo.(*childRecallChunks).chunks["chunk"].ContentRevision++
			case "document":
				svc.kgRepo.(*childRecallDocuments).doc.OctoContentRevision++
			case "release":
				ctx = types.WithIMOriginals(ctx, "two")
			case "empty-vector":
				svc.chunkRepo.(*childRecallChunks).chunks["chunk"].Content = "new bytes"
			}
			_, err = svc.HybridSearch(ctx, "kb", params)
			require.NoError(t, err)
			require.EqualValues(t, 2, engine.retrieveCalls.Load())
			if change != "release" {
				require.Empty(t, svc.childRecall.entries)
			}
		})
	}
}

func TestSharedEvidenceWikiOnlyAgentTurnBindsCompletionProof(t *testing.T) {
	base, h, _ := historyEvidenceFixture()
	doc := h.documents.(*historyEvidenceDocuments).doc
	doc.EnableStatus = "enabled"
	page := &types.WikiPage{
		ID: "wiki-guide", TenantID: 7, KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide",
		PageType: types.WikiPageTypeEntity, Status: types.WikiPageStatusPublished,
		Content: "wiki body", Version: 3, SourceRefs: types.StringArray{doc.ID},
	}
	pages := &sharedEvidenceWikiPages{page: page}
	h.wikiPages = pages

	ctx := types.WithPrincipal(base, types.Principal{Type: types.PrincipalIMUser, ID: "owner"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ctx = types.WithIMOriginals(ctx, "")
	ctx = withChildSearchScope(ctx, h.targets)
	ctx = octobusiness.WithRetrievalTrace(ctx)

	coordinator, _, _, _ := collaborationService(t)
	runtime := coordinator.Runtime
	parent, err := runtime.AcquireParent(ctx, collaboration.Scope{
		TenantID: 7, UserID: "u", SessionID: "parent", ID: "root",
	})
	require.NoError(t, err)
	require.NoError(t, runtime.Configure(ctx, parent.Scope, parent.ParentOwner, nil))

	readTool := tools.NewWikiReadPageTool(
		pages, h.documents,
		tools.NewWikiScopesFromSearchTargets(h.targets, []string{"kb"}),
		tools.NewWikiRouteResolver(),
	)
	readTool = tools.WithWikiReadEvidenceRecorder(readTool, h.rememberWiki)
	registry := tools.NewToolRegistry()
	registry.RegisterTool(octobusiness.TrackRetrieval(readTool))

	bus := event.NewEventBus()
	var terminal event.AgentCompleteData
	bus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentCompleteData)
		if ok {
			terminal = data
		}
		return nil
	})
	model := &wikiEvidenceModel{t: t}
	engine := agent.NewAgentEngine(
		&types.AgentConfig{MaxIterations: 4, MaxContextTokens: 64000, MaxCompletionTokens: 2048},
		model, registry, bus, nil, nil, "wiki-session", "",
	)
	engine.SetCollaboration(parent)
	engine.SetSharedEvidenceGuard(nil, h.currentShared)
	engine.SetWikiEvidenceRecorder(octobusiness.RecordWikiEvidence)

	state, err := engine.Execute(ctx, "wiki-session", "wiki-msg", "查询知识库 wiki", nil)
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Equal(t, 2, model.calls)
	require.True(t, terminal.RequiresEvidence, "the real AgentEngine must enter the evidence proof path")
	require.NotNil(t, terminal.RecheckEvidence)
	require.NoError(t, terminal.RecheckEvidence(ctx))
	proofCtx := event.WithCompletionEvidence(ctx)
	event.BindCompletionEvidence(proofCtx, terminal)
	require.True(t, event.HasCompletionEvidence(proofCtx))
	require.NoError(t, event.CheckCompletionEvidence(proofCtx))

	group, err := runtime.Store.Read(ctx, parent.Scope)
	require.NoError(t, err)
	require.Len(t, group.SharedEvidence, 1)
	var wikiRef collaboration.EvidenceVersion
	for _, ref := range group.SharedEvidence {
		wikiRef = ref
	}
	require.True(t, wikiRef.WikiOnly())
	require.Equal(t, "kb", wikiRef.Library)
	require.Equal(t, "guide", wikiRef.WikiSlug)
	require.Equal(t, "3", wikiRef.Version)
	require.Equal(t, types.WikiContentDigest("wiki body"), wikiRef.Digest)
	require.True(t, wikiRef.Scoped)

	octobusiness.RecordQualityTurn(ctx, nil, false)
	var quality octobusiness.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(octobusiness.EncodedQualityTurn(ctx)), &quality))
	require.Contains(t, quality.Sources, octobusiness.QualitySource{
		Library: "kb", WikiSlug: "guide", Version: 3,
		Digest:     types.WikiContentDigest("wiki body"),
		SourceDocs: types.CanonicalWikiSourceDocs(page.SourceRefs),
	})

	// The original reply cannot be replayed after any live wiki lifecycle
	// change. Restore between cases so each negative condition is isolated.
	page.Content = "edited wiki body"
	require.Error(t, terminal.RecheckEvidence(ctx))
	page.Content = "wiki body"
	page.Version++
	require.Error(t, terminal.RecheckEvidence(ctx))
	page.Version--
	page.Status = types.WikiPageStatusArchived
	require.Error(t, terminal.RecheckEvidence(ctx))
	page.Status = types.WikiPageStatusPublished
	doc.EnableStatus = "disabled"
	require.Error(t, terminal.RecheckEvidence(ctx))
	doc.EnableStatus = "enabled"
	pages.err = errors.New("wiki revoked")
	require.Error(t, terminal.RecheckEvidence(ctx))
	pages.err = nil
	require.NoError(t, terminal.RecheckEvidence(ctx))
}

type sharedGraphDocuments struct {
	*historyEvidenceDocuments
	backing *types.Knowledge
}

func (d sharedGraphDocuments) GetKnowledgeBatchWithSharedAccess(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{d.backing}, nil
}

type sharedGraphChunks struct {
	directEvidenceRepo
	reject bool
}

func (r *sharedGraphChunks) ListChunkEvidenceByIDOnly(context.Context, []string) ([]*types.Chunk, error) {
	return []*types.Chunk{r.chunk}, nil
}

func (r *sharedGraphChunks) ListChunksByIDOnly(context.Context, []string) ([]*types.Chunk, error) {
	return []*types.Chunk{r.chunk}, nil
}

func (r *sharedGraphChunks) ListChunksByID(ctx context.Context, owner uint64, ids []string) ([]*types.Chunk, error) {
	if r.reject {
		return nil, collaboration.ErrScope
	}
	return r.directEvidenceRepo.ListChunksByID(ctx, owner, ids)
}

type sharedWikiGraph struct {
	interfaces.RetrieveGraphRepository
	types.GraphWikiFusionRepository
}

func (sharedWikiGraph) RelationsForWikiPageWithEvidence(context.Context, types.NameSpace, string, int) (*types.GraphData, map[string]types.GraphWikiProof, bool, error) {
	return &types.GraphData{
		Node: []*types.GraphNode{
			{ID: "a", KnowledgeID: "B", Chunks: []string{"unrelated", "block"}},
			{ID: "b", KnowledgeID: "B", Chunks: []string{"block"}},
		},
		Relation: []*types.GraphRelation{{ID: "edge", SourceID: "a", TargetID: "b", Node1: "Acme", Type: "BACKED_BY_B", Node2: "Beta"}},
	}, map[string]types.GraphWikiProof{"edge": {ChunkID: "block", ContentRevision: 4}}, false, nil
}

func TestSharedEvidenceWikiGraphTracksSeparateDocument(t *testing.T) {
	base, h, _ := historyEvidenceFixture()
	a := h.documents.(*historyEvidenceDocuments)
	b := &types.Knowledge{ID: "B", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled"}
	h.documents = sharedGraphDocuments{a, b}
	c := &types.Chunk{ID: "block", KnowledgeID: b.ID, KnowledgeBaseID: "kb", TenantID: 7, Content: "private evidence", ContentRevision: 4, IsEnabled: true}
	repo := &sharedGraphChunks{directEvidenceRepo: directEvidenceRepo{pageEvidenceChunkRepo{chunk: c}}}
	h.chunks = sharedEvidenceChunks{repo: repo}
	h.wikiPages = &sharedEvidenceWikiPages{page: &types.WikiPage{
		ID: "page", Slug: "guide", TenantID: 7, KnowledgeBaseID: "kb", Status: "published", PageType: "entity",
		Version: 1, Content: "Wiki from A", SourceRefs: types.StringArray{a.doc.ID},
	}}
	base = withChildSearchScope(base, h.targets)
	coordinator, _, _, _ := collaborationService(t)
	runtime := coordinator.Runtime
	parent, err := runtime.AcquireParent(base, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	ctx, stop := parent.Start(base)
	defer stop()
	require.NoError(t, runtime.Configure(ctx, parent.Scope, parent.ParentOwner, nil))
	kb := &types.KnowledgeBase{ID: "kb", TenantID: 7, ExtractConfig: &types.ExtractConfig{Enabled: true}}
	kb.IndexingStrategy.WikiEnabled = true
	kb.IndexingStrategy.GraphEnabled = true
	svc := &agentService{
		knowledgeService: h.documents, chunkService: h.chunks, wikiPageService: h.wikiPages, graphRepo: sharedWikiGraph{},
		knowledgeBaseService: &countingAgentKnowledgeBaseService{kbs: map[string]*types.KnowledgeBase{"kb": kb}},
	}
	var tool types.Tool
	for _, spec := range builtinToolRegistrationSpecs {
		if spec.Name == tools.ToolWikiReadPage {
			tool = spec.Build(svc, ToolRegistrationContext{
				Ctx: ctx, Config: &types.AgentConfig{SearchTargets: h.targets, AllowedTools: []string{tools.ToolQueryKnowledgeGraph, tools.ToolWikiReadPage}}, WikiScopes: tools.NewWikiScopesFromKBIDs([]string{"kb"}),
				Capabilities: types.EffectiveCapabilities{GraphSearchEnabled: true, WikiReadEnabled: true},
			})
		}
	}
	require.NotNil(t, tool)
	read := func(want bool) {
		t.Helper()
		result, err := tool.Execute(ctx, json.RawMessage(`{"slugs":["guide"]}`))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Contains(t, result.Output, "Wiki from A")
		require.NotContains(t, result.Output, c.Content)
		if want {
			require.Contains(t, result.Output, "BACKED_BY_B")
		} else {
			require.NotContains(t, result.Output, "BACKED_BY_B")
			require.NotContains(t, result.Data, "related_graph_relations")
		}
	}
	repo.reject = true
	read(false)
	repo.reject = false
	c.ContentRevision++
	read(false)
	c.ContentRevision--
	read(true)
	refs, err := parent.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, refs, 2)
	require.True(t, h.currentShared(ctx, refs))
	b.EnableStatus = "disabled"
	require.False(t, h.currentShared(ctx, refs))
	b.EnableStatus = "enabled"
	b.OctoContentRevision++
	require.False(t, h.currentShared(ctx, refs))
	b.OctoContentRevision--
	c.ContentRevision++
	require.False(t, h.currentShared(ctx, refs))
	c.ContentRevision--
	c.DeletedAt.Valid = true
	require.False(t, h.currentShared(ctx, refs))
}

type sharedTaggedDocuments struct {
	*historyEvidenceDocuments
	repo interfaces.KnowledgeRepository
}

func (d sharedTaggedDocuments) GetKnowledgeTags(ctx context.Context, ids []string) (map[string][]*types.KnowledgeTag, error) {
	return d.repo.GetKnowledgeTags(ctx, ids)
}

func TestSharedEvidenceWikiGraphDocumentTagGrant(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&types.KnowledgeTag{}, &types.KnowledgeTagRelation{}))
	require.NoError(t, db.Exec("INSERT INTO knowledge_tags(id,tenant_id,knowledge_base_id,name) VALUES('grant',7,'kb','allowed')").Error)
	require.NoError(t, db.Exec("INSERT INTO knowledge_tag_relations(knowledge_id,tag_id) VALUES('doc','grant')").Error)
	base, h, ref := historyEvidenceFixture()
	h.targets[0].TagIDs = []string{"grant"}
	h.documents = sharedTaggedDocuments{h.documents.(*historyEvidenceDocuments), repository.NewKnowledgeRepository(db)}
	c := h.chunks.(*historyEvidenceChunks).chunk
	h.chunks = sharedEvidenceChunks{repo: directEvidenceRepo{pageEvidenceChunkRepo{chunk: c}}}
	base = withChildSearchScope(base, h.targets)
	coordinator, _, _, _ := collaborationService(t)
	runtime := coordinator.Runtime
	parent, err := runtime.AcquireParent(base, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	ctx, stop := parent.Start(base)
	defer stop()
	require.NoError(t, runtime.Configure(ctx, parent.Scope, parent.ParentOwner, nil))
	remember := func() error { return h.rememberWikiGraph(ctx, types.References{ref}) }
	require.Empty(t, c.TagID)
	require.NoError(t, remember())
	refs, err := parent.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.True(t, h.currentShared(ctx, refs))
	c.TagID = "different"
	require.ErrorIs(t, remember(), collaboration.ErrScope)
	require.False(t, h.currentShared(ctx, refs))
	c.TagID = ""
	require.NoError(t, db.Exec("DELETE FROM knowledge_tag_relations").Error)
	require.False(t, h.currentShared(ctx, refs))
	c.TagID = "grant"
	require.ErrorIs(t, remember(), collaboration.ErrScope)
}

type faqEvidenceDocuments struct{ *historyEvidenceDocuments }

func (faqEvidenceDocuments) GetKnowledgeTags(context.Context, []string) (map[string][]*types.KnowledgeTag, error) {
	return nil, errors.New("FAQ entries must not query document tags")
}

func TestSharedEvidenceFAQChunkTags(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	docs := h.documents.(*historyEvidenceDocuments)
	docs.doc.Type = types.KnowledgeTypeFAQ
	h.documents = faqEvidenceDocuments{docs}
	c := h.chunks.(*historyEvidenceChunks).chunk
	c.ChunkType = types.ChunkTypeFAQ
	h.chunks = sharedEvidenceChunks{repo: directEvidenceRepo{pageEvidenceChunkRepo{chunk: c}}}
	target := h.targets[0]
	target.TagIDs = []string{"faq-tag"}
	target.ScopeTagIDs = []string{"faq-tag"}
	check := func(tag string, want bool) {
		t.Helper()
		c.TagID = tag
		// Recompute the proof so a stale fingerprint cannot mask an authorization bug.
		version := evidenceVersion(docs.doc, c, sha256.Sum256([]byte(c.Content)))
		refs := []collaboration.EvidenceVersion{{
			Library: c.KnowledgeBaseID, Document: c.KnowledgeID, Chunk: c.ID, Version: hex.EncodeToString(version[:]),
		}}
		require.Equal(t, want, h.currentShared(ctx, refs), "tag %q, target %+v", tag, target)
	}
	check("faq-tag", true)
	check("wrong", false)
	check("", false)
	target.ScopeTagIDs = []string{"other"}
	check("faq-tag", false)
	check("other", false)
	target.TagIDs = nil
	check("other", true)
	target.ScopeTagIDs = nil
	target.TagIDs = []string{"faq-tag"}
	check("faq-tag", true)
}
