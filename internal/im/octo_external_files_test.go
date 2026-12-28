package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type externalFileTestAdapter struct {
	*stageTestAdapter
	allowed bool
}

func (a *externalFileTestAdapter) CheckExternalOriginal(_ context.Context, _, _, _, _, target string, revision int64) error {
	if !a.allowed || target != "approved" || revision != 3 {
		return ErrScopeDenied
	}
	return nil
}

func TestExternalFileSelectionUsesOnlyNativeReferences(t *testing.T) {
	s := &externalSources{}
	active := true
	body := "test"
	candidate := ExternalAgentFile{Name: "report.md", TargetID: "approved", Revision: 3, Proof: "p", Size: 4, Check: func(context.Context) error {
		if !active {
			return ErrScopeDenied
		}
		return nil
	}, Read: func(context.Context) ([]byte, error) { return []byte(body), nil }}
	ref := s.registerFile(candidate)
	require.NotEmpty(t, ref)
	require.Equal(t, ref, s.registerFile(candidate))
	got, err := s.ReadFile(t.Context(), ref)
	require.NoError(t, err)
	require.Equal(t, "test", got)
	body = "edit"
	_, err = s.ReadFile(t.Context(), ref)
	require.ErrorIs(t, err, ErrScopeDenied)
	body = "test"
	active = false
	_, err = s.ReadFile(t.Context(), ref)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.ErrorIs(t, s.SelectFiles([]string{ref, ref}, false), ErrScopeDenied)
	require.ErrorIs(t, s.SelectFiles([]string{"invented"}, false), ErrScopeDenied)
	require.NoError(t, s.SelectFiles([]string{ref}, true))
	require.ErrorIs(t, s.SelectFiles([]string{ref}, false), ErrScopeDenied)
}

func TestExternalFileOriginalsAndReceipts(t *testing.T) {
	testExternalOriginalsAndReceipts(t, "group")
}

func TestProductRelayDMExternalOriginalResend(t *testing.T) {
	testExternalOriginalsAndReceipts(t, "")
}

func newExternalOriginalFixture(
	t *testing.T, chat string,
) (*resendFixture, *appservice.ArtifactCollector, *editMessages) {
	t.Helper()
	f := newResendFixture(t)
	if chat == "" {
		f.setPolicy(t, `{"allow_dm_external_relay":true}`)
	}
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	files := &editObjects{resendFiles: f.files}
	f.service.defaultFileSvc = files
	collector := appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{})
	f.service.ConfigureArtifactCollector(collector)
	msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
	f.service.messageService = msgs
	return f, collector, msgs
}

func TestExternalFileSelectedFollowUpHonorsOptOut(t *testing.T) {
	for _, tc := range []struct {
		prompt   string
		names    []string
		want     []string
		saveOnly bool
		block    bool
	}{
		{"随便发吧", []string{"guide.txt"}, []string{"guide.txt"}, false, false},
		{"请发送 report.pdf", []string{"details.xlsx", "other.pdf", "report.pdf"}, []string{"report.pdf"}, false, false},
		{"请发送 PDF 文件", []string{"report.pdf", "details.xlsx"}, []string{"report.pdf"}, false, false},
		{"不要发附件", []string{"guide.txt"}, nil, false, false},
		{"不要保存", []string{"guide.txt"}, nil, false, false},
		{"不要保存", []string{"guide.txt"}, nil, true, false},
		{"随便发吧", []string{"guide.txt"}, nil, false, true},
		{"随便写", []string{"guide.txt"}, nil, true, true},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			f, _, msgs := newExternalOriginalFixture(t, "group")
			req := f.admit(t, "owner", "group", tc.prompt, "")
			defer req.cancel()
			req.octoBinding.adapter = &externalFileTestAdapter{
				&stageTestAdapter{f.transport, func(string) error { return nil }}, true,
			}
			msg, err := msgs.CreateMessage(req.ctx, &types.Message{
				SessionID: req.session.ID, Role: "assistant", Content: "draft",
			})
			require.NoError(t, err)
			src := &externalSources{}
			ctx := f.service.businessContext(req.ctx, req, req.scope)
			ctx = withIMTurnState(ctx, func(s *imTurnState) {
				s.externalSources = src
				s.prohibitPersistence = tc.block
				s.outputBinding = req.octoBinding
				s.textOutput = &textOutputStage{}
			})
			bindTextOutput(ctx, msg)
			var refs, reads []string
			checks := 0
			for _, name := range tc.names {
				ref := src.registerFile(ExternalAgentFile{
					Name: name, TargetID: "approved", Revision: 3, Proof: name, Size: int64(len(name)),
					Check: func(context.Context) error { checks++; return nil },
					Read: func(context.Context) ([]byte, error) {
						reads = append(reads, name)
						return []byte(name), nil
					},
				})
				require.NotEmpty(t, ref)
				refs = append(refs, ref)
			}
			require.NoError(t, src.SelectFiles(refs, tc.saveOnly))
			summary, handled := f.service.deliverExternalFiles(ctx, msg, nil)
			require.True(t, handled)
			require.Equal(t, tc.want, reads, summary)
			if len(tc.want) > 0 {
				require.Positive(t, checks)
				require.Equal(t, [][]byte{[]byte(tc.want[0])}, f.transport.sent, summary)
			} else {
				require.Zero(t, checks)
				require.Zero(t, f.service.defaultFileSvc.(*editObjects).writes)
				require.Empty(t, src.files.outputs)
				require.Zero(t, f.transport.attempts)
				require.Empty(t, f.transport.sent)
				require.Contains(t, summary, "未发送附件")
			}
		})
	}
}

func testExternalOriginalsAndReceipts(t *testing.T, chat string) {
	t.Helper()
	f, collector, msgs := newExternalOriginalFixture(t, chat)
	req := f.admit(t, "owner", chat, "请发送所有文件 report.txt、summary.txt 和 local.txt", "")
	transport := &externalFileTestAdapter{&stageTestAdapter{f.transport, func(name string) error {
		if name == "summary.txt" {
			return teamFileFailure{}
		}
		return nil
	}}, true}
	req.octoBinding.adapter = transport
	msg, err := msgs.CreateMessage(req.ctx, &types.Message{SessionID: req.session.ID, Role: "assistant", Content: "draft"})
	require.NoError(t, err)
	stage := &textOutputStage{}
	src := &externalSources{}
	ctx := f.service.businessContext(req.ctx, req, req.scope)
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.externalSources = src
		s.outputBinding = req.octoBinding
		s.textOutput = stage
	})
	bindTextOutput(ctx, msg)
	allow := func(context.Context) error { return nil }
	local, err := collector.PersistDeliveredText(ctx, msg.SessionID, msg.ID, req.octoBinding.tenantID, "local.txt", []byte("local"), allow)
	require.NoError(t, err)
	stage.files = types.MessageArtifacts{local}
	require.NoError(t, req.octoBinding.commitOutputBatch(ctx, msg, stage.files, true, true, 0))
	var refs []string
	for _, name := range []string{"report.txt", "summary.txt", "unused.txt"} {
		ref := src.registerFile(ExternalAgentFile{Name: name, TargetID: "approved", Revision: 3, Proof: name, Check: allow, Read: func(context.Context) ([]byte, error) { return []byte(name), nil }})
		require.NotEmpty(t, ref)
		refs = append(refs, ref)
	}
	require.NoError(t, src.SelectFiles(refs[:2], false))
	summary, handled := f.service.deliverExternalFiles(ctx, msg, nil)
	require.True(t, handled)
	require.Contains(t, summary, "summary.txt")
	require.Equal(t, [][]byte{[]byte("report.txt")}, f.transport.sent)
	msg.IsCompleted = true
	require.NoError(t, msgs.UpdateMessage(ctx, msg))
	recordOctoOutputs(ctx, msg, nil)
	pointer, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Len(t, pointer.Hashes, 3)
	require.Equal(t, local.ContentHash, pointer.Hashes[0])
	require.Equal(t, []string{"sent", "failed"}, pointer.States[1:])
	// A later receipt has no live member ticket. Re-open only the explicitly
	// selected original and preserve the already confirmed local and remote files.
	// The wire quote carries the native decimal ID, never the internal
	// inbox key. Only the verified adapter can translate between them.
	require.Equal(t, "octo:bot:1", req.msg.MessageID)
	retry := f.admit(t, "owner", chat, "重发文件 3", "1")
	retry.octoBinding.adapter = transport
	transport.check = func(string) error { return nil }
	f.service.executeQARequest(retry)
	require.Equal(t, 1, f.transport.lookups)
	require.Equal(t, [][]byte{[]byte("report.txt"), []byte("summary.txt")}, f.transport.sent)
	if chat == "" {
		f.setPolicy(t, `{"allow_dm_external_relay":false}`)
	} else {
		transport.allowed = false
	}
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.ErrorIs(t, err, ErrScopeDenied)
	denied := f.admit(t, "owner", chat, "重发文件 2", "1")
	denied.octoBinding.adapter = transport
	f.service.executeQARequest(denied)
	require.Equal(t, 2, f.transport.lookups)
	require.Len(t, f.transport.sent, 2)
}

func TestExternalFileDocumentUsesApprovedReader(t *testing.T) {
	active := true
	s := &externalSources{parse: func(_ context.Context, r *types.ReadRequest) (*types.ReadResult, error) {
		require.Equal(t, "pptx", r.FileType)
		require.Equal(t, "report.pptx", r.FileName)
		require.Equal(t, []byte("slides"), r.FileContent)
		return &types.ReadResult{MarkdownContent: "第一张幻灯片"}, nil
	}}
	ref := s.registerFile(ExternalAgentFile{Name: "report.pptx", Size: 6, TargetID: "agent", Revision: 1, Proof: "proof", Check: func(context.Context) error {
		if !active {
			return ErrScopeDenied
		}
		return nil
	}, Read: func(context.Context) ([]byte, error) { return []byte("slides"), nil }})
	require.NotEmpty(t, ref)
	got, err := s.ReadFile(t.Context(), ref)
	require.NoError(t, err)
	require.Equal(t, "第一张幻灯片", got)
	active = false
	_, err = s.ReadFile(t.Context(), ref)
	require.ErrorIs(t, err, ErrScopeDenied)
}
