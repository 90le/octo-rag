package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// Management executes the Management operation on Service.
func (s *Service) Management(ctx context.Context, p shared.Principal, in shared.ManagementInput, preview bool) (map[string]any, error) {
	// Only Confirm may execute a workspace proposal after claiming it.
	if !preview && in.WorkspacePath != "" {
		return nil, shared.ErrDenied
	}
	return s.management(ctx, p, &in, preview)
}

func workspaceDraftSession(ctx context.Context, p shared.Principal) (string, error) {
	identity, bound := types.IMWorkspaceIdentityFromContext(ctx)
	if !bound || !identity.Project || p.Console || identity.SessionID == "" || identity.StableIdentity == "" ||
		identity.TenantID != p.TenantID || identity.Subject != p.UserID || identity.ConnectionID != p.ChannelID ||
		identity.AccountID != p.AccountID || identity.ScopeID != p.ScopeID {
		return "", shared.ErrDenied
	}
	if sid, ok := types.SessionIDFromContext(ctx); ok && sid != identity.SessionID {
		return "", shared.ErrDenied
	}
	return shared.Digest(identity.SessionID, identity.StableIdentity), nil
}

func resolveWorkspaceDraft(ctx context.Context, p shared.Principal, in *shared.ManagementInput, preview bool) error {
	c, ok := shared.TurnCarrierFromContext(ctx)
	session, err := workspaceDraftSession(ctx, p)
	if err != nil || !ok || c.WorkspaceDraftReader == nil || !shared.Contains(p.ManageKnowledgeBaseIDs, in.KnowledgeBaseID) {
		return shared.ErrDenied
	}
	rev := in.WorkspaceRevision
	path := in.WorkspacePath
	if !preview {
		path = "/workspace/project/" + path // Stored paths are project-relative, even under output/.
		if in.WorkspaceSession != session || in.WorkspaceSHA256 == "" {
			return shared.ErrDenied
		}
		if in.WorkspaceLatest {
			rev = ""
		}
	}
	// A fresh principal may have lost query rights since turn admission.
	// Intersect the two scopes without widening a restricted call.
	if types.HasIMKnowledgeScope(ctx) {
		var readable []string
		for _, id := range p.KnowledgeBaseIDs {
			if types.IMKnowledgeScopeAllows(ctx, id) {
				readable = append(readable, id)
			}
		}
		ctx = types.WithIMKnowledgeScope(ctx, readable)
	}
	rel, title, body, actual, err := c.WorkspaceDraftReader.ReadWorkspaceDraft(ctx, path, rev)
	if errors.Is(err, fs.ErrInvalid) && preview {
		return shared.ArgumentError("请先将文件保存到项目，再选择有效路径和已提交的版本。文件须为非空 UTF-8 文本，不含 NUL 或需过滤的脚本，最多 200000 字节。")
	}
	if err != nil {
		return shared.ErrDenied
	}
	if rel == "" || actual == "" || !shared.ValidText(body, 200000) || !utf8.ValidString(body) || rev != "" && actual != rev {
		return shared.ErrConflict
	}
	sha := shared.Digest(body)
	if !preview {
		if actual != in.WorkspaceRevision || rel != in.WorkspacePath || sha != in.WorkspaceSHA256 || body != in.Content {
			return shared.ErrConflict
		}
		return nil
	}
	if in.Name == "" {
		in.Name = title
	}
	in.Content, in.WorkspacePath, in.WorkspaceRevision = body, rel, actual
	in.WorkspaceSHA256, in.WorkspaceLatest, in.WorkspaceSession = sha, rev == "", session
	return nil
}

// Only the first preview can populate pins. Confirmation must never refresh
// the stored payload, even when rechecking permissions or the target revision.
func (s *Service) management(ctx context.Context, p shared.Principal, in *shared.ManagementInput, preview bool) (map[string]any, error) {
	workspace := in.WorkspacePath != ""
	hasPins := in.WorkspaceRevision != "" || in.WorkspaceSHA256 != "" || in.WorkspaceLatest || in.WorkspaceSession != ""
	if (workspace && in.Action != "save_draft") || (!workspace && hasPins) {
		return nil, shared.ErrInvalid
	}
	if workspace && in.KnowledgeID != "" {
		return nil, shared.ArgumentError("工作区存草稿仅支持创建新的未发布草稿，不能覆盖已有知识库文档；请省略 knowledge_id。")
	}
	if (!workspace && len(in.Content) > 200000) || len(in.Name) > 300 {
		return nil, shared.ErrInvalid
	}
	cb := s.Callbacks()
	if in.Action != "rename" && in.Action != "save_draft" && in.Action != "publish" && in.Action != "delete_document" {
		if cb.Management == nil {
			return nil, shared.ErrInvalid
		}
		return cb.Management(ctx, p, *in, preview)
	}
	kb, err := s.CheckKB(ctx, p, in.KnowledgeBaseID, true)
	if err != nil {
		return nil, err
	}
	if in.Action == "rename" && !shared.ValidText(in.Name, 300) {
		return nil, shared.ErrInvalid
	}
	if workspace && preview {
		if err := resolveWorkspaceDraft(ctx, p, in, true); err != nil {
			return nil, err
		}
	}
	if in.Action == "save_draft" && (!shared.ValidText(in.Name, 300) || !shared.ValidText(in.Content, 200000)) {
		return nil, shared.ErrClarify
	}
	var knowledge *types.Knowledge
	knowledgeSvc := s.KnowledgeService()
	if in.KnowledgeID != "" {
		if knowledgeSvc == nil {
			return nil, shared.ErrInvalid
		}
		knowledge, err = knowledgeSvc.GetKnowledgeByID(types.WithExecutionTenant(ctx, p.TenantID), in.KnowledgeID)
		if err != nil {
			return nil, err
		}
		if knowledge == nil || knowledge.TenantID != p.TenantID || knowledge.KnowledgeBaseID != kb.ID {
			return nil, shared.ErrDenied
		}
	}
	if (in.Action == "publish" || in.Action == "delete_document") && knowledge == nil {
		return nil, shared.ErrInvalid
	}
	revision := kb.UpdatedAt.UTC().Format(time.RFC3339Nano)
	if knowledge != nil {
		revision = knowledge.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	if in.ExpectedRevision != "" && in.ExpectedRevision != revision {
		return nil, shared.ErrConflict
	}
	if in.Action == "publish" && (!shared.ValidText(in.Name, 300) || !shared.ValidText(in.Content, 200000)) {
		return nil, shared.ErrInvalid
	}
	if preview {
		result := map[string]any{
			"action": in.Action, "knowledge_base_id": kb.ID, "knowledge_base_name": kb.Name,
			"knowledge_id": in.KnowledgeID, "name": in.Name, "content": in.Content, "revision": revision,
			"notice": "Saving a draft does not publish it; deleting a document does not delete its original source.",
		}
		if workspace {
			result["workspace_path"], result["workspace_revision"] = in.WorkspacePath, in.WorkspaceRevision
			result["workspace_sha256"], result["size"] = in.WorkspaceSHA256, len(in.Content)
			if body := []rune(in.Content); len(body) > 16000 {
				if !in.WorkspaceLatest {
					return nil, shared.ArgumentError("该历史版本超过 16000 字预览上限且无法通过当前工作区文件完整核对，请先拆分内容或改用当前工作区版本后再存草稿。")
				}
				result["content"] = string(body[:12000]) + "\n\n...（预览已截断，完整正文请通过工作区文件读取确认）"
				result["content_truncated"] = true
			}
			result["notice"] = "Saving a draft does not publish it. 请在原会话发送完整确认命令，确认时将复核文件和来源权限。"
		}
		return result, nil
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID != p.TenantID {
		return nil, shared.ErrDenied
	}
	grant, err := access.ResolveKB(ctx, access.KBRequest{Caller: caller}, kb, types.OrgRoleEditor, nil, nil)
	if err != nil {
		return nil, err
	}
	if workspace {
		if err := resolveWorkspaceDraft(ctx, p, in, false); err != nil {
			return nil, err
		}
		// Content resolution may span a revocation or a target change.
		fresh, err := shared.CurrentPrincipal(ctx)
		if err != nil {
			return nil, err
		}
		live, err := s.CheckKB(ctx, fresh, in.KnowledgeBaseID, true)
		if err != nil {
			return nil, err
		}
		if !live.UpdatedAt.Equal(kb.UpdatedAt) {
			return nil, shared.ErrConflict
		}
		grant, err = access.ResolveKB(ctx, access.KBRequest{Caller: caller}, live, types.OrgRoleEditor, nil, nil)
		if err != nil {
			return nil, err
		}
	}
	ctx = grant.Context(ctx)
	if in.Action == "rename" {
		kbSvc := s.KBService()
		if kbSvc == nil {
			return nil, shared.ErrInvalid
		}
		updated, e := kbSvc.UpdateKnowledgeBase(ctx, kb.ID, in.Name, kb.Description, nil, nil)
		if e != nil {
			return nil, e
		}
		return map[string]any{"knowledge_base_id": updated.ID, "name": updated.Name}, nil
	}
	if knowledgeSvc == nil {
		return nil, shared.ErrInvalid
	}
	if in.Action == "delete_document" {
		err = knowledgeSvc.DeleteKnowledge(ctx, in.KnowledgeID)
		return map[string]any{"knowledge_id": in.KnowledgeID, "deleted": err == nil}, err
	}
	status := types.ManualKnowledgeStatusDraft
	if in.Action == "publish" {
		status = types.ManualKnowledgeStatusPublish
	}
	payload := &types.ManualKnowledgePayload{Title: in.Name, Content: in.Content, Status: status, Channel: "octo"}
	var saved *types.Knowledge
	if in.KnowledgeID != "" {
		saved, err = knowledgeSvc.UpdateManualKnowledge(ctx, in.KnowledgeID, payload)
	} else {
		saved, err = knowledgeSvc.CreateKnowledgeFromManual(ctx, kb.ID, payload, "octo")
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"knowledge_id": saved.ID, "title": in.Name, "status": status}, nil
}

// Propose executes the Propose operation on Service.
func (s *Service) Propose(ctx context.Context, in shared.ManagementInput) (*shared.Proposal, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if p.MessageID == "" {
		return nil, shared.ErrDenied
	}
	preview, err := s.management(ctx, p, &in, true)
	if err != nil {
		return nil, err
	}
	if revision, ok := preview["revision"].(string); ok {
		in.ExpectedRevision = revision
	}
	row, err := s.SaveProposal(ctx, p, in.Action, in.KnowledgeBaseID, in, preview)
	if row != nil && in.WorkspacePath != "" {
		row.Payload = nil
	}
	return row, err
}

// Confirm executes the Confirm operation on Service.
func (s *Service) Confirm(ctx context.Context, id string, cancel bool) (*shared.Proposal, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var row shared.Proposal
	q := s.DB.WithContext(ctx).Where("tenant_id = ? AND account_id = ? AND channel_id = ? AND scope_id = ? AND user_id = ? AND id = ?", p.TenantID, p.AccountID, p.ChannelID, p.ScopeID, p.UserID, id)
	if err = q.First(&row).Error; err != nil {
		return nil, err
	}
	if row.Action == shared.QualityAction {
		return nil, shared.ErrDenied
	}
	if !p.Console {
		nativeID, nativeCancel, ok := shared.Confirmation(p.MessageText)
		if !ok || nativeID != id || nativeCancel != cancel {
			command := "确认 " + row.ID
			if cancel {
				command = "取消 " + row.ID
			}
			return nil, shared.ArgumentError("尚未执行。请由当前操作人在本会话原样发送：" + command + "。仅回复“确认创建”“确认保存”或“取消”不能执行此操作。")
		}
	}
	if row.Action == shared.IssueProposalAction {
		if s.ConfirmIssue == nil {
			return nil, shared.ErrDenied
		}
		err = s.ConfirmIssue(ctx, p, &row, cancel)
		row.Payload = nil
		return &row, err
	}
	var in shared.ManagementInput
	if json.Unmarshal(row.Payload, &in) != nil {
		return nil, shared.ErrInvalid
	}
	if in.WorkspacePath != "" {
		if row.Action != "save_draft" || in.Action != row.Action || in.KnowledgeBaseID != row.KnowledgeBaseID {
			return nil, shared.ErrInvalid
		}
		// A new session can retain every principal field in the row lookup.
		// Verify the original workspace before either confirmation or cancellation.
		session, err := workspaceDraftSession(ctx, p)
		if err != nil || session != in.WorkspaceSession {
			return nil, shared.ErrDenied
		}
		row.Payload = nil
		if row.Status != "completed" {
			row.Result = nil
		}
	}
	if row.Status == "completed" || row.Status == "cancelled" {
		return &row, nil
	}
	if row.Status != "pending" || time.Now().After(row.ExpiresAt) {
		return nil, shared.ErrConflict
	}
	if !p.Console && row.SourceMessageID == p.MessageID {
		return nil, shared.ErrDenied
	}
	if !cancel && in.WorkspacePath != "" {
		// Older pending proposals may target an existing document or contain
		// a historical version that could not be reviewed in full.
		if in.KnowledgeID != "" || (!in.WorkspaceLatest && utf8.RuneCountInString(in.Content) > 16000) {
			return nil, shared.ErrInvalid
		}
		if in.WorkspaceRevision == "" || in.WorkspaceSHA256 == "" {
			return nil, shared.ErrConflict
		}
		// A direct card handler lacks a workspace grant. Leave the proposal
		// pending for an authorized native text confirmation.
		c, ok := shared.TurnCarrierFromContext(ctx)
		if !ok || c.WorkspaceDraftReader == nil {
			return nil, shared.ErrDenied
		}
		if _, err = s.CheckKB(ctx, p, in.KnowledgeBaseID, true); err != nil {
			return nil, err
		}
	} else if !cancel {
		if _, err = s.Management(ctx, p, in, true); err != nil {
			return nil, err
		}
	}
	next := "executing"
	if cancel {
		next = "cancelled"
	}
	r := s.DB.WithContext(ctx).Model(&shared.Proposal{}).Where("tenant_id = ? AND account_id = ? AND channel_id = ? AND scope_id = ? AND user_id = ? AND id = ? AND status = 'pending' AND expires_at > ?", p.TenantID, p.AccountID, p.ChannelID, p.ScopeID, p.UserID, id, time.Now()).Updates(map[string]any{"status": next, "updated_at": time.Now()})
	if r.Error != nil {
		return nil, r.Error
	}
	if r.RowsAffected != 1 {
		return nil, shared.ErrConflict
	}
	row.Status = next
	if cancel {
		return &row, nil
	}
	result, err := s.management(ctx, p, &in, false)
	if err != nil {
		_ = s.DB.WithContext(ctx).Model(&shared.Proposal{}).Where("id = ? AND status = 'executing'", id).Updates(map[string]any{"status": "failed", "updated_at": time.Now()}).Error
		return nil, err
	}
	encoded, _ := json.Marshal(result)
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Model(&shared.Proposal{}).Where("id = ? AND tenant_id = ? AND status = 'executing'", id, p.TenantID).Updates(map[string]any{"status": "completed", "result": types.JSON(encoded), "updated_at": time.Now()}).Error; e != nil {
			return e
		}
		return shared.Audit(tx, p, "octo.knowledge.executed", id, map[string]string{"action": in.Action, "knowledge_base_id": in.KnowledgeBaseID})
	})
	row.Status = "completed"
	row.Result = types.JSON(encoded)
	return &row, err
}
