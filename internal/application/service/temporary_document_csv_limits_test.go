package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

func TestTemporaryDocumentCSVExpansionFailure(t *testing.T) {
	for _, saveErr := range []error{nil, errors.New("database unavailable")} {
		t.Run("save_failure="+strconv.FormatBool(saveErr != nil), func(t *testing.T) {
			options, err := json.Marshal(types.TemporaryDocumentCreateOptions{
				ParserEngine: "simple", ResourceTenantID: 9,
			})
			require.NoError(t, err)
			doc := &types.TemporaryDocument{
				ID: "doc", TenantID: 1, FileType: ".csv", FileName: "wide.csv", ResourceRef: "local://wide.csv",
				ProcessingOptions: options,
			}
			repo := &parserResultRepo{document: doc, saveErr: saveErr}
			svc := &temporaryDocumentService{
				repo: repo, tenantService: parserResultTenants{},
				fileService: parserResultFiles{body: strings.Repeat("x\n", 10000) + strings.Repeat(",", 9999) + "x\n"},
			}
			raw, err := json.Marshal(types.TemporaryDocumentTaskPayload{TenantID: 1, DocumentID: "doc"})
			require.NoError(t, err)
			err = svc.Process(t.Context(), asynq.NewTask("temporary-document", raw))
			if saveErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, saveErr)
			}
			require.Zero(t, repo.readyCalls)
			require.Equal(t, doc.TenantID, repo.failedTenantID)
			require.Equal(t, doc.ID, repo.failedDocumentID)
			require.Contains(t, repo.failedMessage, docparser.ErrCSVMarkdownTooLarge.Error())
		})
	}
}

func TestTemporaryDocumentParseFailureRetryPolicy(t *testing.T) {
	oversized := fmt.Errorf("parse document: %w", docparser.ErrCSVMarkdownTooLarge)
	transient := errors.New(strings.Repeat("错", 700))
	writeErr := errors.New("storage unavailable")
	retry := temporaryDocumentRetry{managed: true, count: 0, max: 2}
	last := temporaryDocumentRetry{managed: true, count: 2, max: 2}
	payload := types.TemporaryDocumentTaskPayload{TenantID: 1, DocumentID: "doc"}
	for _, tc := range []struct {
		name                       string
		attempt                    temporaryDocumentRetry
		parseErr, saveErr, wantErr error
		saved                      bool
	}{
		{"permanent", retry, oversized, nil, nil, true},
		{"permanent-save-failed", retry, oversized, writeErr, writeErr, true},
		{"transient", retry, transient, nil, transient, false},
		{"exhausted", last, transient, nil, transient, true},
		{"exhausted-save-failed", last, transient, writeErr, writeErr, true},
		{"lite", temporaryDocumentRetry{}, transient, nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &parserResultRepo{saveErr: tc.saveErr}
			svc := &temporaryDocumentService{repo: repo}
			err := svc.recordParseFailure(t.Context(), payload, tc.parseErr, tc.attempt)
			require.ErrorIs(t, err, tc.wantErr)
			require.Equal(t, tc.saved, repo.failedMessage != "")
			if tc.saved && tc.parseErr == transient {
				require.True(t, utf8.ValidString(repo.failedMessage))
				require.Equal(t, strings.Repeat("错", 2000/3), repo.failedMessage)
			}
		})
	}
}
