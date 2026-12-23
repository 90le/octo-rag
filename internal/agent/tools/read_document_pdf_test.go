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
	var recordErr error
	tool.WithDocumentEvidenceRecorder(func(_ context.Context, doc *types.Knowledge) error {
		recorded = append(recorded, doc)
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
	require.NotContains(t, got.Output, "approved index")
	require.Contains(t, got.Output, "full page from original")
	require.Contains(t, got.Output, "truncated")
	require.Contains(t, got.Output, "rendered text")
	require.NotContains(t, got.Output, "stale index")
	require.Contains(t, got.Output, "missing")
	require.Equal(t, false, got.Data["complete"])
	require.Empty(t, got.ResultSources, "physical pages must not impersonate indexed chunks")
	require.Len(t, recorded, 1)
	require.Equal(t, k.ID, recorded[0].ID)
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
}
