package octobusiness

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type workspaceDraftReaderStub struct {
	reads    int
	revision string
}

func (r *workspaceDraftReaderStub) ReadWorkspaceDraft(context.Context, string, string) (string, string, string, string, error) {
	r.reads++
	return "report.md", "report", strings.Repeat("文", 16001), r.revision, nil
}

func TestWorkspaceDraftMaintenanceBoundary(t *testing.T) {
	s := testService(t)
	require.NoError(t, s.db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='kb-a'").Error)
	reader := &workspaceDraftReaderStub{}
	turn := func(p Principal) context.Context {
		ctx := types.WithIMWorkspaceIdentity(principalContext(p), types.IMWorkspaceIdentity{
			TenantID: p.TenantID, Subject: p.UserID, ConnectionID: p.ChannelID, ScopeID: p.ScopeID, AccountID: p.AccountID,
			Project: true, SessionID: "session", StableIdentity: shared.Digest("stable"),
		})
		return shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) { c.WorkspaceDraftReader = reader })
	}
	tool := focusedToolByName(t, s, ToolKnowledgePreview)
	require.Contains(t, string(tool.Parameters()), "workspace_path")
	require.NotContains(t, string(tool.Parameters()), "workspace_sha256")
	p := testPrincipal()
	input := ManagementInput{Action: "save_draft", KnowledgeBaseID: "kb-a", WorkspacePath: "report.md", Content: "injected", WorkspaceSHA256: "forged"}
	viewer := p
	viewer.ManageKnowledgeBaseIDs = nil
	_, err := s.Propose(turn(viewer), input)
	require.ErrorIs(t, err, ErrDenied)
	_, err = s.Propose(principalContext(p), input)
	require.ErrorIs(t, err, ErrDenied)
	for _, action := range []string{"publish", "rename", "create_kb", "delete_document", "bind", "unbind", "delete_kb"} {
		bad := input
		bad.Action = action
		_, err = s.Propose(turn(p), bad)
		require.ErrorIs(t, err, ErrInvalid)
		result, e := tool.Execute(turn(p), []byte(fmt.Sprintf(`{"action":%q,"workspace_path":"report.md","name":"report","knowledge_id":"doc","content":"text","knowledge_base_id":"kb-a"}`, action)))
		require.NoError(t, e)
		require.False(t, result.Success)
		require.Contains(t, result.Error, "workspace_path")
	}
	for _, args := range []string{
		`{"action":"publish","workspace_path":"","name":"report","content":"inline","knowledge_id":"doc"}`,
		`{"action":"save_draft","workspace_path":"report.md","workspace_sha256":"bad"}`,
		`{"action":"save_draft","workspace_revision":"rev","content":"inline","name":"report"}`,
	} {
		result, e := tool.Execute(turn(p), []byte(args))
		require.NoError(t, e)
		require.False(t, result.Success)
	}
	var n int64
	require.NoError(t, s.db.Model(&Proposal{}).Count(&n).Error)
	require.Zero(t, n)
	require.Zero(t, reader.reads)

	_, err = s.Propose(turn(p), input)
	require.ErrorIs(t, err, shared.ErrConflict)
	require.NoError(t, s.db.Model(&Proposal{}).Count(&n).Error)
	require.Zero(t, n)
	reader.revision = "rev"
	existing := input
	existing.KnowledgeID = "existing"
	_, err = s.Propose(turn(p), existing)
	require.ErrorContains(t, err, "请省略 knowledge_id")
	historical := input
	historical.WorkspaceRevision = reader.revision
	_, err = s.Propose(turn(p), historical)
	require.ErrorContains(t, err, "历史版本超过 16000")
	require.NoError(t, s.db.Model(&Proposal{}).Count(&n).Error)
	require.Zero(t, n)
	reader.reads = 0
	row, err := s.Propose(turn(p), input)
	require.NoError(t, err)
	require.Equal(t, 1, reader.reads)
	var pending Proposal
	require.NoError(t, s.db.Where("id=?", row.ID).First(&pending).Error)
	var pin ManagementInput
	require.NoError(t, json.Unmarshal(pending.Payload, &pin))
	require.Equal(t, strings.Repeat("文", 16001), pin.Content)
	require.Equal(t, shared.Digest(pin.Content), pin.WorkspaceSHA256)
	var preview map[string]any
	require.NoError(t, json.Unmarshal(row.Result, &preview))
	require.Equal(t, true, preview["content_truncated"])
	require.Equal(t, strings.Repeat("文", 12000)+"\n\n...（预览已截断，完整正文请通过工作区文件读取确认）", preview["content"])
	require.EqualValues(t, len(pin.Content), preview["size"])
	require.Equal(t, "rev", pin.WorkspaceRevision)
	_, err = s.deliverySvc.Management(turn(p), p, pin, false)
	require.ErrorIs(t, err, ErrDenied)
	viewer.MessageID = "reply"
	viewer.MessageText = row.ConfirmationCommand
	_, err = s.Confirm(turn(viewer), row.ID, false)
	require.ErrorIs(t, err, ErrDenied)
	p.MessageID, p.MessageText = viewer.MessageID, viewer.MessageText
	_, err = s.Confirm(principalContext(p), row.ID, false)
	require.ErrorIs(t, err, ErrDenied)
	pin.KnowledgeID = "existing"
	update, err := json.Marshal(pin)
	require.NoError(t, err)
	require.NoError(t, s.db.Model(&pending).UpdateColumn("payload", types.JSON(update)).Error)
	_, err = s.Confirm(turn(p), row.ID, false)
	require.ErrorIs(t, err, ErrInvalid)
	pin.KnowledgeID = ""
	pin.WorkspaceLatest = false
	history, err := json.Marshal(pin)
	require.NoError(t, err)
	require.NoError(t, s.db.Model(&pending).UpdateColumn("payload", types.JSON(history)).Error)
	_, err = s.Confirm(turn(p), row.ID, false)
	require.ErrorIs(t, err, ErrInvalid)
	pin.WorkspaceLatest = true
	// A legacy staged proposal has the right content hash but no committed
	// revision. It can be cancelled, never rebound to a later commit.
	pin.WorkspaceRevision = ""
	legacy, err := json.Marshal(pin)
	require.NoError(t, err)
	require.NoError(t, s.db.Model(&pending).UpdateColumn("payload", types.JSON(legacy)).Error)
	_, err = s.Confirm(turn(p), row.ID, false)
	require.ErrorIs(t, err, shared.ErrConflict)
	p.MessageText = row.CancellationCommand
	_, err = s.Confirm(principalContext(p), row.ID, true)
	require.ErrorIs(t, err, ErrDenied)
	for _, mutate := range []func(*types.IMWorkspaceIdentity){
		func(id *types.IMWorkspaceIdentity) { id.StableIdentity = shared.Digest("new") },
		func(id *types.IMWorkspaceIdentity) { id.Subject = "other" },
		func(id *types.IMWorkspaceIdentity) { id.ScopeID = "other" },
		func(id *types.IMWorkspaceIdentity) { id.ConnectionID = "other" },
		func(id *types.IMWorkspaceIdentity) { id.AccountID = "other" },
		func(id *types.IMWorkspaceIdentity) { id.TenantID++ },
	} {
		call := turn(p)
		id, _ := types.IMWorkspaceIdentityFromContext(call)
		mutate(&id)
		_, err = s.Confirm(types.WithIMWorkspaceIdentity(call, id), row.ID, true)
		require.ErrorIs(t, err, ErrDenied)
	}
	cancelled, err := s.Confirm(turn(p), row.ID, true)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelled.Status)
	require.Empty(t, cancelled.Payload)
	require.Empty(t, cancelled.Result)
	require.Equal(t, 1, reader.reads)
}
