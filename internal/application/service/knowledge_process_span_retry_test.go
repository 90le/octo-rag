package service

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser/anydoc"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type spanRetryDocReader struct {
	interfaces.DocumentReader
	err error
}

func (r *spanRetryDocReader) Read(context.Context, *types.ReadRequest) (*types.ReadResult, error) {
	return nil, r.err
}

type spanRetryFileService struct {
	interfaces.FileService
}

func (s spanRetryFileService) GetFile(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("document")), nil
}

func TestConvertPermanentRejectionSpan(t *testing.T) {
	const budgetDetail = "resource limit exceeded (max_xml_nodes): part exceeds 2000000 xml nodes"
	budgetErr := fmt.Errorf("anydoc conversion failed for %q: %w: %s", "doc.xlsx", anydoc.ErrResourceLimit, budgetDetail)
	for _, tc := range []struct {
		name, fileType string

		rpcErr        error
		code, message string
	}{
		{
			name:     "CSV expansion budget exceeded",
			fileType: "csv",
			rpcErr:   docparser.ErrCSVMarkdownTooLarge,
			code:     werrors.ErrCodeDocReaderParseFailed,
		},
		{
			// A resource limit is permanent even on the first attempt. Preserve
			// the converter's actual budget in both the document and root span.
			name:     "anydoc resource limit",
			fileType: "xlsx",
			rpcErr:   budgetErr,
			code:     werrors.ErrCodeDocReaderParseFailed,
			message:  budgetErr.Error(),
		},
		{
			name:     "anydoc encrypted document",
			fileType: "pdf",
			rpcErr:   fmt.Errorf("conversion failed for an uploaded file: %w", anydoc.ErrEncrypted),
			code:     werrors.ErrCodeDocReaderParseFailed,
			message:  "This document is encrypted. Upload a copy without password protection.",
		},
	} {
		for _, retried := range []int{0, 3} {
			name := tc.name + "/retry_available"
			if retried == 3 {
				name = tc.name + "/last_retry"
			}
			t.Run(name, func(t *testing.T) {
				tracker, db := setupSpanTrackerTest(t)
				ctx := types.WithTaskRetryMetadata(context.Background(), retried, 3)
				fileName := "doc." + tc.fileType
				knowledge := &types.Knowledge{
					ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", FilePath: fileName,
					ParseStatus: types.ParseStatusProcessing,
				}
				_, attempt, err := tracker.OpenAttempt(ctx, knowledge.ID, "")
				require.NoError(t, err)
				ctx = withAttempt(ctx, attempt)
				svc := &knowledgeService{
					repo:           &embedFailureKnowledgeRepo{knowledge: knowledge},
					spanTracker:    tracker,
					tenantService:  &stubTenantServiceForModelDelete{},
					fileSvc:        spanRetryFileService{},
					documentReader: &spanRetryDocReader{err: tc.rpcErr},
				}
				result, err := svc.convert(ctx, types.DocumentProcessPayload{
					FilePath: fileName, FileName: fileName, FileType: tc.fileType,
				}, &types.KnowledgeBase{ID: "kb"}, knowledge, types.EffectiveProcessConfig{
					ChunkingConfig: types.ChunkingConfig{
						ParserEngineRules: []types.ParserEngineRule{{FileTypes: []string{tc.fileType}, Engine: "builtin"}},
					},
				}, retried == 3)
				require.Nil(t, result)
				require.NoError(t, err)
				status, code, message := docReaderRootSpan(t, db, knowledge.ID, attempt)
				require.Equal(t, types.ParseStatusFailed, knowledge.ParseStatus)
				require.Equal(t, types.SpanStatusFailed, status)
				require.Equal(t, tc.code, code)
				require.NotEmpty(t, message)
				if tc.message != "" {
					require.Equal(t, tc.message, message)
					require.Equal(t, tc.message, knowledge.ErrorMessage)
				}
			})
		}
	}
}

func docReaderRootSpan(t *testing.T, db *gorm.DB, knowledgeID string, attempt int) (status, code, message string) {
	t.Helper()
	require.NoError(t, db.Raw(
		`SELECT status, COALESCE(error_code, ''), COALESCE(error_message, '')
		   FROM knowledge_processing_spans
		  WHERE knowledge_id = ? AND attempt = ? AND kind = 'root'`,
		knowledgeID, attempt).Row().Scan(&status, &code, &message))
	return status, code, message
}
