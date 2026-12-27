package delivery

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// Management executes the Management operation on Service.
func (s *Service) Management(ctx context.Context, p shared.Principal, in shared.ManagementInput, preview bool) (map[string]any, error) {
	if len(in.Content) > 200000 || len(in.Name) > 300 {
		return nil, shared.ErrInvalid
	}
	cb := s.Callbacks()
	if in.Action != "rename" && in.Action != "save_draft" && in.Action != "publish" && in.Action != "delete_document" {
		if cb.Management == nil {
			return nil, shared.ErrInvalid
		}
		return cb.Management(ctx, p, in, preview)
	}
	kb, err := s.CheckKB(ctx, p, in.KnowledgeBaseID, true)
	if err != nil {
		return nil, err
	}
	if in.Action == "rename" && !shared.ValidText(in.Name, 300) {
		return nil, shared.ErrInvalid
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
		if knowledge.TenantID != p.TenantID || knowledge.KnowledgeBaseID != kb.ID {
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
		return map[string]any{
			"action": in.Action, "knowledge_base_id": kb.ID, "knowledge_base_name": kb.Name,
			"knowledge_id": in.KnowledgeID, "name": in.Name, "content": in.Content, "revision": revision,
			"notice": "Saving a draft does not publish it; deleting a document does not delete its original source.",
		}, nil
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID != p.TenantID {
		return nil, shared.ErrDenied
	}
	grant, err := access.ResolveKB(ctx, access.KBRequest{Caller: caller}, kb, types.OrgRoleEditor, nil, nil)
	if err != nil {
		return nil, err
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
	preview, err := s.Management(ctx, p, in, true)
	if err != nil {
		return nil, err
	}
	if revision, ok := preview["revision"].(string); ok {
		in.ExpectedRevision = revision
	}
	return s.SaveProposal(ctx, p, in.Action, in.KnowledgeBaseID, in, preview)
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
	if row.Status == "completed" || row.Status == "cancelled" {
		return &row, nil
	}
	if row.Status != "pending" || time.Now().After(row.ExpiresAt) {
		return nil, shared.ErrConflict
	}
	if !p.Console && row.SourceMessageID == p.MessageID {
		return nil, shared.ErrDenied
	}
	var in shared.ManagementInput
	if json.Unmarshal(row.Payload, &in) != nil {
		return nil, shared.ErrInvalid
	}
	if !cancel {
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
	result, err := s.Management(ctx, p, in, false)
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
