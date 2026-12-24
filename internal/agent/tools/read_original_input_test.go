package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type stagedInputFixture struct {
	body      []byte
	version   string
	source    string
	writes    int
	temporary string
	revoke    bool
}

func TestReadFileOriginalInputPreviewLabel(t *testing.T) {
	const original = "original-tiff-sha256"
	tool := NewReadFileTool(nil).WithKnowledgeResources(&fakeKBResourceReader{
		fn: func(_ context.Context, ref string, _ bool) (*KnowledgeResourceReadResult, error) {
			return &KnowledgeResourceReadResult{
				ResourceRef: ref, Kind: "image", Relation: types.ResourceRelationSourceFile,
				Data: makeTinyPNG(t), MimeType: "image/png", OriginalName: "preview.png",
				SourceSHA256: original, TranscodedPreview: true, StagedPath: "/workspace/input/kb/source.tiff",
			}, nil
		},
	})
	result, err := tool.Execute(t.Context(), []byte(`{"path":"resource://AbCdEfGhIjKlMnOpQrStUv"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, "transcoded=true")
	require.Equal(t, original, result.Data["source_sha256"])
	require.Equal(t, true, result.Data["transcoded_preview"])
	require.Equal(t, "/workspace/input/kb/source.tiff", result.Data["sandbox_path"])
}

func (s *stagedInputFixture) CanShowCandidates() bool          { return false }
func (s *stagedInputFixture) Revalidate(context.Context) error { return nil }
func (s *stagedInputFixture) Read(_ context.Context, k *types.Knowledge, index int, dst io.Writer) (types.KnowledgeOriginalRef, error) {
	n, err := dst.Write(s.body)
	kind := "original"
	if index > 0 {
		kind = "source_image"
	}
	return types.KnowledgeOriginalRef{
		TenantID: k.TenantID, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID, ResourceID: "asset", Name: "chart.bmp",
		PolicyRevision: "live", SourceRevision: s.version, SourceSHA256: s.source, SHA256: fmt.Sprintf("%x", sha256.Sum256(s.body)), Size: int64(n), Kind: kind, ImageIndex: index,
	}, err
}

func (s *stagedInputFixture) StageOriginalInput(ctx context.Context, sid string, input io.Reader, ref types.KnowledgeOriginalRef) (string, error) {
	if !types.HasOriginalInput(ctx, ref) || sid != "session" {
		return "", errors.New("invalid source")
	}
	file := input.(*os.File)
	s.temporary = file.Name()
	raw, err := io.ReadAll(file)
	if err != nil || !bytes.Equal(raw, s.body) {
		return "", errors.New("changed source")
	}
	s.writes++
	if s.revoke {
		s.source = "changed"
	}
	return "/workspace/input/kb/" + ref.SHA256 + ".bmp", nil
}

func TestReadFileOriginalInput(t *testing.T) {
	for _, tc := range []string{"authorized", "stale", "revoked", "another-session", "no-grant", "text-only", "old-master", "preview", "foreign-handle", "no-environment"} {
		t.Run(tc, func(t *testing.T) {
			k := &types.Knowledge{ID: "report", KnowledgeBaseID: "approved", TenantID: 7}
			f := &stagedInputFixture{body: []byte("original pixels"), source: fmt.Sprintf("%x", sha256.Sum256([]byte("source deck"))), version: "v1"}
			ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"approved"})
			ctx = types.WithSessionID(ctx, "session")
			ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "live"), f)
			ctx = types.WithIMOriginalCheck(ctx, func(_ context.Context, kb, id, resource string) (string, error) {
				if kb != "approved" || id != "report" || resource != "asset" || tc == "old-master" {
					return "", errors.New("unverified")
				}
				return f.source, nil
			})
			grant := types.IMSandboxGrant{SessionID: "session", TenantID: 7, ConfigID: "office", AllowSkills: true, Revalidate: f.Revalidate}
			ctx = types.WithIMSandboxGrant(ctx, grant)
			handle, ref, err := types.OriginalCatalog(ctx).Select(ctx, 8, func(context.Context) (*types.Knowledge, error) { return k, nil })
			require.NoError(t, err)
			tool := NewReadFileTool(nil).WithOriginalInput("session", f)
			args := ReadFileInput{Path: handle}
			switch tc {
			case "stale":
				f.version = "v2"
			case "revoked":
				f.revoke = true
			case "another-session":
				ctx = types.WithSessionID(ctx, "other")
			case "no-grant":
				grant.AllowSkills = false
				ctx = types.WithIMSandboxGrant(ctx, grant)
			case "text-only":
				ctx = types.WithIMOriginals(ctx, "")
			case "preview":
				args.Detail = "brief"
			case "foreign-handle":
				ctx = types.WithKnowledgeOriginals(ctx, f)
			case "no-environment":
				tool = NewReadFileTool(nil)
			}
			raw, err := json.Marshal(args)
			require.NoError(t, err)
			result, err := tool.Execute(ctx, raw)
			require.NoError(t, err)
			if f.temporary != "" {
				_, statErr := os.Stat(f.temporary)
				require.ErrorIs(t, statErr, os.ErrNotExist)
			}
			if tc == "authorized" {
				require.True(t, result.Success, result.Error)
				require.Equal(t, 1, f.writes)
				require.Equal(t, ref.SHA256, result.Data["sha256"])
				require.Equal(t, ref.SourceSHA256, result.Data["source_sha256"])
				require.NotEqual(t, ref.SourceSHA256, ref.SHA256)
				require.NotNil(t, result.SourceProof)
				require.True(t, result.SourceProof.Complete)
				require.Len(t, result.SourceProof.Sources, 1)
				proof := result.SourceProof.Sources[0]
				require.Equal(t, types.ResumeSourceKindResource, proof.Kind)
				require.Equal(t, ref.ResourceID, proof.ResourceID)
				require.Equal(t, ref.SourceRevision, proof.DocumentRevision)
				require.Equal(t, ref.SourceSHA256, proof.Digest)
				require.NotContains(t, result.Output, string(f.body))
				require.NotContains(t, result.Output, f.temporary)
				require.NoError(t, types.CheckOriginalInputs(ctx))
				f.source = "withdrawn"
				require.Error(t, types.CheckOriginalInputs(ctx))
				return
			}
			require.False(t, result.Success)
			require.Empty(t, result.Output)
			if tc == "revoked" {
				require.Equal(t, 1, f.writes)
				require.Error(t, types.CheckOriginalInputs(ctx))
			} else {
				require.Zero(t, f.writes)
			}
		})
	}
}

func TestReadFileOriginalInputAndPagedResultsStaySeparate(t *testing.T) {
	tool := NewReadFileTool(nil).WithOriginalInput("session", &stagedInputFixture{})
	args := json.RawMessage(`{"path":"result://expired","line_offset":2}`)
	blocked, err := tool.Execute(t.Context(), args)
	require.NoError(t, err)
	require.False(t, blocked.Success)
	require.Equal(t, "result page unavailable", blocked.Error)
	calls := 0
	tool.WithResultPages(func(_ context.Context, input ReadFileInput) *types.ToolResult {
		calls++
		require.Equal(t, "result://expired", input.Path)
		require.Equal(t, 2, input.LineOffset)
		return &types.ToolResult{Error: "expired"}
	})
	require.Contains(t, tool.Description(), "result://")
	require.Contains(t, tool.Description(), "original://")
	result, err := tool.Execute(t.Context(), args)
	require.NoError(t, err)
	require.Equal(t, "expired", result.Error)
	original, err := tool.Execute(t.Context(), json.RawMessage(`{"path":"original://untrusted"}`))
	require.NoError(t, err)
	require.False(t, original.Success)
	require.Equal(t, 1, calls)
}
