package tools

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestReadDocumentPDFPages(t *testing.T) {
	tool, repo := newReadDocumentFixture(5)
	k := tool.knowledgeService.(*readDocKnowledgeService).docs["doc-1"]
	k.EnableStatus = "enabled"
	k.FilePath = "resource://AbCdEfGhIjKlMnOpQrStUv"
	k.FileHash = fmt.Sprintf("%x", sha256.Sum256([]byte(k.ID)))
	for i, chunk := range repo.ordered {
		chunk.SourceLocators = types.SourceLocators{{Type: "pdf", Page: i + 15, SourceHash: k.FileHash, Mapping: "exact"}}
	}
	repo.ordered[0].Content = "approved index"
	repo.ordered[1].Content = "stale index"
	repo.ordered[1].SourceLocators[0].SourceHash = "old"
	// An exact fragment must never cause the tool to omit its page when
	// another chunk on that page is stale, edited or spans several pages.
	for _, chunk := range repo.ordered[2:] {
		chunk.SourceLocators[0].Page = 15
	}
	repo.ordered[2].SourceLocators[0].SourceHash = "old"
	repo.ordered[3].ContentRevision = 1
	repo.ordered[4].SourceLocators = append(repo.ordered[4].SourceLocators, types.SourceLocator{Page: 16})
	reader := &originalReaderStub{}
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "release"), reader)
	var recorded []*types.Knowledge
	var recordedVersions, recordedDigests, recordedPages []string
	var recordErr error
	tool.WithDocumentEvidenceRecorder(func(_ context.Context, doc *types.Knowledge, version, digest, pages string) error {
		recorded = append(recorded, doc)
		recordedVersions = append(recordedVersions, version)
		recordedDigests = append(recordedDigests, digest)
		recordedPages = append(recordedPages, pages)
		return recordErr
	})
	require.NotContains(t, string(tool.Parameters()), "pdf_pages")
	require.Contains(t, string(tool.ForOriginals(ctx).Parameters()), "pdf_pages")
	live := types.WithIMOriginalCheck(ctx, func(context.Context, string, string, string) (string, error) { return k.FileHash, nil })
	request := []byte(`{"id":"doc-1","pdf_pages":[15,16,17]}`)
	for _, args := range []string{`{"id":"doc-1","pdf_pages":[1,1]}`, `{"id":"doc-1","pdf_pages":[0]}`, `{"id":"doc-1","pdf_pages":[15],"offset":1}`} {
		got, err := tool.Execute(live, []byte(args))
		require.NoError(t, err)
		require.Equal(t, "invalid_page_request", got.Error)
	}
	for _, blocked := range []context.Context{ctx, types.WithIMOriginals(live, ""), types.WithIMKnowledgeScope(live, []string{"other"})} {
		got, err := tool.Execute(blocked, request)
		require.NoError(t, err)
		require.False(t, got.Success)
	}
	got, err := tool.Execute(live, request)
	require.NoError(t, err)
	require.Equal(t, "office_environment_unavailable", got.Error)
	require.Equal(t, &types.ToolOutcome{Retryable: true}, got.Outcome)
	require.Equal(t, []int{15, 16, 17}, got.Data["unread_pages"])
	require.False(t, got.Success)
	calls := 0
	revoke := false
	run := types.WithPDFRenderer(live, func(_ context.Context, input io.Reader, ref types.KnowledgeOriginalRef, nums []int) ([]types.PDFPage, error) {
		calls++
		require.Equal(t, []int{15, 16, 17}, nums)
		require.Equal(t, k.FileHash, ref.SHA256)
		data, err := io.ReadAll(input)
		require.NoError(t, err)
		require.Equal(t, k.ID, string(data))
		reader.revoked = revoke
		return []types.PDFPage{
			{Number: 15, Text: "full page from original", Method: "render"},
			{Number: 16, Text: "rendered text", Method: "render", Truncated: true},
			{Number: 17, Problem: "missing"},
		}, nil
	})
	got, err = tool.Execute(run, request)
	require.NoError(t, err)
	require.True(t, got.Success, got.Error)
	require.Equal(t, &types.ToolOutcome{
		NewEvidenceIDs:      []string{"pdf:kb-1:doc-1:p15", "pdf:kb-1:doc-1:p16"},
		Revision:            types.KnowledgeDistributionFingerprint(k),
		HasDocumentEvidence: true,
		CursorAdvanced:      true,
	}, got.Outcome)
	require.NotContains(t, got.Output, "approved index")
	require.Contains(t, got.Output, "full page from original")
	require.Contains(t, got.Output, "truncated")
	require.Contains(t, got.Output, "rendered text")
	require.NotContains(t, got.Output, "stale index")
	require.Contains(t, got.Output, "missing")
	require.Equal(t, false, got.Data["complete"])
	require.False(t, got.Outcome.Exhausted)
	require.True(t, got.Outcome.HasDocumentEvidence)
	require.Len(t, got.ResultSources, 1)
	source := got.ResultSources[0]
	require.Equal(t, DocumentResultSourceID(k.ID), source.ID)
	require.Equal(t, k.ID, source.KnowledgeID)
	require.Equal(t, k.KnowledgeBaseID, source.KnowledgeBaseID)
	require.Equal(t, types.KnowledgeDistributionFingerprint(k), source.ResultDocumentVersion)
	require.Equal(t, k.FileHash, source.ResultDocumentDigest)
	require.Equal(t, "15,16", source.ResultDocumentPages)
	require.Empty(t, source.Content)
	for _, chunk := range repo.ordered {
		require.NotEqual(t, chunk.ID, source.ID, "physical pages must not impersonate indexed chunks")
	}
	require.Len(t, recorded, 1)
	require.Equal(t, k.ID, recorded[0].ID)
	require.Equal(t, source.ResultDocumentVersion, recordedVersions[0])
	require.Equal(t, source.ResultDocumentDigest, recordedDigests[0])
	require.Equal(t, "15,16", recordedPages[0])
	require.Empty(t, recordErr)
	revoke = true
	got, err = tool.Execute(run, request)
	require.NoError(t, err)
	require.False(t, got.Success)
	require.Empty(t, got.Output)
	require.Equal(t, 2, calls)
	require.Len(t, recorded, 1, "revoked page reads must not register evidence")

	revoke = false
	reader.revoked = false
	recordErr = errors.New("evidence unavailable")
	got, err = tool.Execute(run, request)
	require.ErrorIs(t, err, recordErr)
	require.False(t, got.Success)
	require.Empty(t, got.Output)
	require.Equal(t, 3, calls)
	require.Len(t, recorded, 2, "a recorder failure still proves success path reached registration")
	require.Equal(t, source.ResultDocumentVersion, recordedVersions[1])
	require.Equal(t, source.ResultDocumentDigest, recordedDigests[1])
	require.Equal(t, "15,16", recordedPages[1])
}

func TestReadDocumentPDFPagesReportsProblemWithoutDocumentEvidence(t *testing.T) {
	tool, _ := newReadDocumentFixture(1)
	k := tool.knowledgeService.(*readDocKnowledgeService).docs["doc-1"]
	k.EnableStatus = "enabled"
	k.FilePath = "resource://AbCdEfGhIjKlMnOpQrStUv"
	k.FileHash = fmt.Sprintf("%x", sha256.Sum256([]byte(k.ID)))
	reader := &originalReaderStub{}
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb-1"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "release"), reader)
	live := types.WithIMOriginalCheck(ctx, func(context.Context, string, string, string) (string, error) { return k.FileHash, nil })
	recorded := 0
	tool.WithDocumentEvidenceRecorder(func(_ context.Context, _ *types.Knowledge, _, _, _ string) error {
		recorded++
		return nil
	})
	calls := 0
	run := types.WithPDFRenderer(live, func(_ context.Context, _ io.Reader, _ types.KnowledgeOriginalRef, nums []int) ([]types.PDFPage, error) {
		calls++
		require.Equal(t, []int{15, 16}, nums)
		return []types.PDFPage{
			{Number: 15, Problem: "encrypted"},
			{Number: 16, Problem: "encrypted"},
		}, nil
	})

	got, err := tool.Execute(run, []byte(`{"id":"doc-1","pdf_pages":[15,16]}`))
	require.NoError(t, err)
	require.True(t, got.Success, got.Error)
	require.Contains(t, got.Output, `"problem":"encrypted"`)
	require.Equal(t, false, got.Data["complete"])
	require.Empty(t, got.ResultSources)
	require.NotNil(t, got.Outcome)
	require.False(t, got.Outcome.Exhausted)
	require.False(t, got.Outcome.HasDocumentEvidence)
	require.Zero(t, recorded, "problem-only pages must not register a document text proof")
	require.Equal(t, 1, calls)

	clean := types.WithPDFRenderer(live, func(context.Context, io.Reader, types.KnowledgeOriginalRef, []int) ([]types.PDFPage, error) {
		return []types.PDFPage{{Number: 15, Method: "render", Text: "page one"}, {Number: 16, Method: "render", Text: "page two"}}, nil
	})
	got, err = tool.Execute(clean, []byte(`{"id":"doc-1","pdf_pages":[15,16]}`))
	require.NoError(t, err)
	require.True(t, got.Success, got.Error)
	require.NotNil(t, got.Outcome)
	require.True(t, got.Outcome.Exhausted)
	require.True(t, got.Outcome.HasDocumentEvidence)
	require.False(t, got.Outcome.Retryable)
	require.Equal(t, 1, recorded)
}
