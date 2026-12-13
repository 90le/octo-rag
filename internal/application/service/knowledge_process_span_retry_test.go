package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser/anydoc"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

type spanRetryDocReader struct {
	interfaces.DocumentReader
	result *types.ReadResult
	err    error
}

func (r *spanRetryDocReader) Read(context.Context, *types.ReadRequest) (*types.ReadResult, error) {
	return r.result, r.err
}

type spanRetryFileService struct {
	interfaces.FileService
	getErr, readErr error
}

func (s spanRetryFileService) GetFile(context.Context, string) (io.ReadCloser, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	if s.readErr != nil {
		return io.NopCloser(iotest.ErrReader(s.readErr)), nil
	}
	return io.NopCloser(strings.NewReader("document")), nil
}

// Exercise convert's actual return value: a parser response with Error is
// acknowledged, whereas transport/file errors are returned for queue retry.
func TestConvertFailureSpanMatchesTaskOutcome(t *testing.T) {
	const budgetDetail = "resource limit exceeded (max_xml_nodes): part exceeds 2000000 xml nodes"
	budgetErr := fmt.Errorf("anydoc conversion failed for %q: %w: %s", "doc.xlsx", anydoc.ErrResourceLimit, budgetDetail)
	transient := errors.New("temporary read failure")
	for _, tc := range []struct {
		name, fileType          string
		missingReader           bool
		missingResult           bool
		parserError             string
		getErr, readErr, rpcErr error
		retryable               bool
		code                    string
		message                 string
	}{
		{name: "reader unavailable", missingReader: true, code: werrors.ErrCodeDocReaderUnavailable},
		{
			name: "parser rejects document", parserError: "unsupported document",
			code: werrors.ErrCodeDocReaderParseFailed,
		},
		{name: "file fetch fails", getErr: transient, retryable: true, code: werrors.ErrCodeDocReaderParseFailed},
		{name: "file read fails", readErr: transient, retryable: true, code: werrors.ErrCodeDocReaderParseFailed},
		{
			name:          "reader returns no result",
			missingResult: true,
			retryable:     true,
			code:          werrors.ErrCodeDocReaderParseFailed,
		},
		{name: "reader call fails", rpcErr: transient, retryable: true, code: werrors.ErrCodeDocReaderParseFailed},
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
		if tc.fileType == "" {
			tc.fileType = "pdf"
		}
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
					repo:          &embedFailureKnowledgeRepo{knowledge: knowledge},
					spanTracker:   tracker,
					tenantService: &stubTenantServiceForModelDelete{},
					fileSvc:       spanRetryFileService{getErr: tc.getErr, readErr: tc.readErr},
				}
				if !tc.missingReader {
					svc.documentReader = &spanRetryDocReader{
						result: &types.ReadResult{Error: tc.parserError}, err: tc.rpcErr,
					}
				}
				if tc.missingResult {
					svc.documentReader = &spanRetryDocReader{}
				}
				result, err := svc.convert(ctx, types.DocumentProcessPayload{
					FilePath: fileName, FileName: fileName, FileType: tc.fileType,
				}, &types.KnowledgeBase{ID: "kb"}, knowledge, types.EffectiveProcessConfig{
					ChunkingConfig: types.ChunkingConfig{
						ParserEngineRules: []types.ParserEngineRule{{FileTypes: []string{tc.fileType}, Engine: "builtin"}},
					},
				}, retried == 3)
				require.Nil(t, result)
				if tc.retryable {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				status, code, message := rootSpan(t, db, knowledge.ID, attempt)
				if tc.retryable && retried < 3 {
					require.Equal(t, types.ParseStatusProcessing, knowledge.ParseStatus)
					require.Equal(t, types.SpanStatusRunning, status)
					require.Empty(t, code)
					require.Empty(t, message)
				} else {
					require.Equal(t, types.ParseStatusFailed, knowledge.ParseStatus)
					require.Equal(t, types.SpanStatusFailed, status)
					require.Equal(t, tc.code, code)
					require.NotEmpty(t, message)
					if tc.message != "" {
						require.Equal(t, tc.message, message)
						require.Equal(t, tc.message, knowledge.ErrorMessage)
						if errors.Is(tc.rpcErr, anydoc.ErrResourceLimit) {
							require.NotContains(t, message, "DocReader logs")
							require.Contains(t, message, "too large")
							require.Contains(t, message, "max_xml_nodes")
							require.Contains(t, message, "2000000")
						}
					}
				}
			})
		}
	}
}

func TestDocumentReadFailureDoesNotOverwriteReplacement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*types.Knowledge)
		wantErr error
	}{
		{"file replaced", func(k *types.Knowledge) { k.FilePath = "new.pdf" }, nil},
		{"cancelled", func(k *types.Knowledge) { k.ParseStatus = types.ParseStatusCancelled }, nil},
		{"completed", func(k *types.Knowledge) { k.ParseStatus = types.ParseStatusCompleted }, nil},
		{"moved", func(k *types.Knowledge) { k.KnowledgeBaseID = "other" }, asynq.SkipRetry},
		{"tenant changed", func(k *types.Knowledge) { k.TenantID++ }, asynq.SkipRetry},
		{"new attempt", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := &types.Knowledge{
				ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", FilePath: "old.pdf",
				ParseStatus: types.ParseStatusProcessing,
			}
			current := *k
			tracker, db := setupSpanTrackerTest(t)
			ctx := types.WithTaskRetryMetadata(t.Context(), 3, 3)
			_, attempt, err := tracker.OpenAttempt(ctx, k.ID, "")
			require.NoError(t, err)
			ctx = withAttempt(ctx, attempt)
			tracker.BeginStage(ctx, k.ID, attempt, types.StageDocReader, nil)
			if tc.change != nil {
				tc.change(&current)
			} else {
				_, attempt, err = tracker.OpenAttempt(ctx, k.ID, "")
				require.NoError(t, err)
			}
			repo := &embedFailureKnowledgeRepo{knowledge: k, stored: &current}
			svc := &knowledgeService{repo: repo, spanTracker: tracker}

			result, err := svc.failDocumentRead(ctx, k, true, werrors.ErrCodeDocReaderParseFailed,
				"failed to get file", "failed to get file: old", errors.New("old"))

			require.Nil(t, result)
			require.ErrorIs(t, err, tc.wantErr)
			require.Empty(t, repo.updates)
			require.Equal(t, types.ParseStatusProcessing, k.ParseStatus)
			status, code, _ := rootSpan(t, db, k.ID, attempt)
			require.Equal(t, types.SpanStatusRunning, status)
			require.Empty(t, code)
		})
	}
}

func TestDocumentReadFailureRetriesUnreadableOwnership(t *testing.T) {
	k := processingKnowledge()
	repo := &pipelineReadFailRepo{err: errors.New("database unavailable")}
	svc := &knowledgeService{repo: repo}

	_, err := svc.failDocumentRead(t.Context(), k, true, werrors.ErrCodeDocReaderParseFailed,
		"failed to get file", "failed to get file: old", errors.New("old"))

	require.ErrorIs(t, err, repo.err)
	require.Zero(t, repo.updates)
	require.Equal(t, types.ParseStatusProcessing, k.ParseStatus)
}
