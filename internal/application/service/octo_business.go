package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octocontract"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// NewOctoBusiness reuses the native knowledge services. No HTTP loopback,
// secondary credentials, or another Agent/runtime is involved.
func NewOctoBusiness(db *gorm.DB, kbs interfaces.KnowledgeBaseService, knowledge interfaces.KnowledgeService) *octobusiness.Service {
	s := octobusiness.NewService(db, kbs, knowledge)
	s.Management = func(ctx context.Context, p octobusiness.Principal, in octobusiness.ManagementInput, preview bool) (map[string]any, error) {
		if !p.CanManageScope || p.IsDirect || p.ScopeID == "" || (in.ScopeID != "" && in.ScopeID != p.ScopeID) {
			return nil, octobusiness.ErrDenied
		}
		store := octointegration.NewStore(db)
		scope, err := store.Get(ctx, p.TenantID, p.ScopeID)
		if err != nil {
			return nil, err
		}
		if scope.AccountID != p.AccountID || scope.GroupID != p.GroupID || scope.SubareaID != p.SubareaID {
			return nil, octobusiness.ErrDenied
		}
		canManage := false
		currentManaged, err := store.ManagedKnowledgeBases(ctx, p.TenantID, p.ScopeID)
		if err != nil {
			return nil, err
		}
		for _, id := range p.ManageKnowledgeBaseIDs {
			if id == in.KnowledgeBaseID {
				for _, currentID := range currentManaged {
					if currentID == id {
						canManage = true
					}
				}
			}
		}
		if in.Action == "create_kb" {
			if !scope.AllowKnowledgeCreation || strings.TrimSpace(in.Name) == "" || len(in.Name) > 300 {
				return nil, octobusiness.ErrDenied
			}
			// A visible KB supplies existing model/parser defaults. No model,
			// credential, or storage path can be supplied by a chat argument.
			templateID := in.KnowledgeBaseID
			if templateID == "" && len(p.KnowledgeBaseIDs) > 0 {
				templateID = p.KnowledgeBaseIDs[0]
			}
			visible := false
			for _, id := range p.KnowledgeBaseIDs {
				if id == templateID {
					visible = true
				}
			}
			if !visible {
				return nil, errors.New("请先在页面完成知识库默认模型配置并绑定一个可用知识库")
			}
			var template types.KnowledgeBase
			if err = db.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, templateID).First(&template).Error; err != nil {
				return nil, err
			}
			revision := octoManagementRevision(scope, template.ID, template.UpdatedAt)
			if in.ExpectedRevision != "" && in.ExpectedRevision != revision {
				return nil, octobusiness.ErrConflict
			}
			if preview {
				return map[string]any{"action": in.Action, "name": in.Name, "scope": scope.DisplayName, "template_knowledge_base": template.Name, "revision": revision, "notice": "创建空文档知识库并只绑定当前区域；不复制原资料，不发布内容。"}, nil
			}
			id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(p.MessageID+":"+p.ScopeID+":"+in.Name)).String()
			created := &types.KnowledgeBase{ID: id, Name: strings.TrimSpace(in.Name), Type: types.KnowledgeBaseTypeDocument, EmbeddingModelID: template.EmbeddingModelID, SummaryModelID: template.SummaryModelID, ChunkingConfig: template.ChunkingConfig, StorageProviderConfig: template.StorageProviderConfig, StorageBackendID: template.StorageBackendID, VectorStoreID: template.VectorStoreID}
			created, err = kbs.CreateKnowledgeBase(ctx, created)
			if err != nil {
				return nil, err
			}
			if err = store.SetBinding(ctx, p.TenantID, p.ScopeID, created.ID, true, true); err != nil {
				return nil, err
			}
			return map[string]any{"knowledge_base_id": created.ID, "name": created.Name, "bound_scope_id": p.ScopeID}, nil
		}
		if !canManage {
			return nil, octobusiness.ErrDenied
		}
		var kb types.KnowledgeBase
		if err = db.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, in.KnowledgeBaseID).First(&kb).Error; err != nil {
			return nil, err
		}
		if in.Action == "delete_kb" && kb.IMVisibility == types.KBIMVisibilityTenantPublic {
			return nil, fmt.Errorf("%w: %s", octobusiness.ErrConflict, repository.ErrKnowledgeBaseTenantPublic)
		}
		uses, err := store.Uses(ctx, p.TenantID, kb.ID)
		if err != nil {
			return nil, err
		}
		effectiveUses, err := store.EffectiveUses(ctx, p.TenantID, kb.ID)
		if err != nil {
			return nil, err
		}
		var inheritedScopes []struct {
			ID        string
			UpdatedAt time.Time
		}
		if scope.SubareaID == "" {
			if err = db.WithContext(ctx).Model(&octointegration.Scope{}).Select("id, updated_at").Where("tenant_id = ? AND account_id = ? AND group_id = ? AND inherit_parent = ?", p.TenantID, p.AccountID, p.GroupID, true).Order("id").Find(&inheritedScopes).Error; err != nil {
				return nil, err
			}
		}
		revision := octoManagementRevision(scope, kb.ID, kb.UpdatedAt, uses, currentManaged, inheritedScopes, effectiveUses)
		if in.ExpectedRevision != "" && in.ExpectedRevision != revision {
			return nil, octobusiness.ErrConflict
		}
		if in.Action == "bind" || in.Action == "unbind" {
			if preview {
				return map[string]any{"action": in.Action, "scope": scope.DisplayName, "knowledge_base_id": kb.ID, "knowledge_base_name": kb.Name, "revision": revision, "notice": "只改变当前区域的使用关系，不删除知识库或原始资料。解绑保留已授权的管理权限；撤销管理授权需在管理页面单独执行。"}, nil
			}
			err = store.SetBinding(ctx, p.TenantID, p.ScopeID, kb.ID, in.Action == "bind", true)
			return map[string]any{"knowledge_base_id": kb.ID, "scope_id": p.ScopeID, "bound": in.Action == "bind"}, err
		}
		if in.Action != "delete_kb" {
			return nil, octobusiness.ErrInvalid
		}
		inheritingSubareas := 0
		for _, use := range effectiveUses {
			if use.ScopeID == p.ScopeID {
				continue
			}
			// A child that only inherits this exact parent's read binding loses
			// that read access together with the parent. Keep the existing chat
			// deletion policy, but show its actual impact in the preview.
			if use.QueryMode == "inherited" && use.FromScopeID == p.ScopeID && !use.CanManage {
				inheritingSubareas++
				continue
			}
			// Direct, independent inherited, or management-only use belongs to
			// another scope and requires administrator review before deletion.
			return nil, errors.New("此知识库还被其他区域读取或维护；可解绑本区，删除整个库请在管理页面核对影响")
		}
		// A scoped group grant must not remove a knowledge asset shared with an
		// organization or directly attached to an independent IM channel.
		var shares, channels int64
		if err = db.WithContext(ctx).Model(&types.KnowledgeBaseShare{}).Where("knowledge_base_id = ? AND source_tenant_id = ?", kb.ID, p.TenantID).Count(&shares).Error; err != nil {
			return nil, err
		}
		if err = db.WithContext(ctx).Table("im_channels").Where("knowledge_base_id = ? AND tenant_id = ? AND deleted_at IS NULL", kb.ID, p.TenantID).Count(&channels).Error; err != nil {
			return nil, err
		}
		if shares > 0 || channels > 0 {
			return nil, errors.New("此知识库还被组织共享或直接渠道配置使用；请在管理页面核对所有影响后删除。")
		}
		if preview {
			return map[string]any{"action": in.Action, "knowledge_base_id": kb.ID, "name": kb.Name, "inheriting_subareas": inheritingSubareas, "revision": revision, "notice": "删除知识库及其生成索引、资料副本；保留服务器原始文件和远程仓库。此操作无法通过聊天撤销。"}, nil
		}
		grant, err := access.ResolveKB(ctx, access.KBRequest{Caller: types.CallerFromContext(ctx)}, &kb, types.OrgRoleEditor, nil, nil)
		if err != nil {
			return nil, err
		}
		// The proposal has revalidated the native sender, exact scope and
		// management grant. The repository repeats the grant check while
		// holding the KB lock, then removes only this scope's references in
		// the same transaction as the soft-delete.
		deleteCtx := repository.WithVerifiedOctoScopeDeletion(grant.Context(ctx), p.TenantID, p.ScopeID, p.UserID)
		err = kbs.DeleteKnowledgeBase(deleteCtx, kb.ID)
		if errors.Is(err, repository.ErrKnowledgeBaseTenantPublic) {
			return nil, fmt.Errorf("%w: %s", octobusiness.ErrConflict, repository.ErrKnowledgeBaseTenantPublic)
		}
		if errors.Is(err, repository.ErrKnowledgeBaseInUse) {
			return nil, fmt.Errorf("%w: 知识库仍有其他 Octo 区域在查询或维护，或本区维护授权已变化；请核对使用范围后再删除", octobusiness.ErrConflict)
		}
		return map[string]any{"knowledge_base_id": kb.ID, "deletion_requested": err == nil}, err
	}
	return s
}

// validateManagedDocumentResumeSource keeps the knowledge-service boundary
// one-way: Octo document proof validation is assembled here, where the
// existing octobusiness integration is allowed, and injected back into resume
// validation through an agentService method.
func (s *agentService) validateManagedDocumentResumeSource(ctx context.Context, source types.ResumeSource) bool {
	if s == nil || s.db == nil || s.knowledgeService == nil {
		return false
	}
	ctx = octointegration.WithOpenFileSourceContext(ctx, s.knowledgeService)
	return NewOctoBusiness(s.db, s.knowledgeBaseService, s.knowledgeService).ValidateResumeSource(ctx, source)
}

func octoManagementRevision(values ...any) string {
	b, _ := json.Marshal(values)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Web reads pin the release recorded by the project. A live reference
// still has to match the exact document, resource, version and digest.
func checkPublishedWorkspaceSource(ctx context.Context, tx *gorm.DB, ref types.KnowledgeOriginalRef) bool {
	if !checkCurrentIMWorkspaceSource(ctx, tx, ref, ref.PolicyRevision) {
		return false
	}
	sha, err := octointegration.NewStore(tx).WithOpenFileSource(octointegration.OpenFileSourceFromContext(ctx)).
		CheckOpenOriginal(ctx, ref.TenantID, ref.PolicyRevision, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID)
	return err == nil && sha == ref.SourceSHA256
}

// IM project recovery follows the live approved release rather than pinning a
// tenant-wide policy revision. The source must still be the same stable
// document/resource and version with identical bytes in the current release.
func checkCurrentIMWorkspaceSource(ctx context.Context, tx *gorm.DB, ref types.KnowledgeOriginalRef, revision string) bool {
	if ctx == nil || ctx.Err() != nil || tx == nil || revision == "" || ref.TenantID == 0 || ref.KnowledgeBaseID == "" ||
		ref.KnowledgeID == "" || ref.ResourceID == "" || ref.SourceRevision == "" || ref.SourceSHA256 == "" {
		return false
	}
	if !types.IsIMOriginalsLiveMode(revision) {
		var count int64
		if tx.WithContext(ctx).Model(&octointegration.OpenKnowledgePolicy{}).
			Where("tenant_id = ? AND revision = ?", ref.TenantID, revision).Count(&count).Error != nil || count != 1 {
			return false
		}
	}
	current, err := workspaceOriginalFile(ctx, tx, ref.TenantID, revision, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID)
	return err == nil && current.Revision == ref.SourceRevision && current.ResourceID == ref.ResourceID &&
		current.KnowledgeBaseID == ref.KnowledgeBaseID && current.KnowledgeID == ref.KnowledgeID &&
		current.SHA256 == ref.SourceSHA256
}

// Keep both original lookup modes behind the knowledge-service adapter.
func workspaceOriginalFile(ctx context.Context, tx *gorm.DB, tenant uint64, revision, kb, doc, resource string) (imProjectOpenFile, error) {
	if types.IsIMOriginalsLiveMode(revision) {
		file, err := octointegration.NewStore(tx).WithOpenFileSource(octointegration.OpenFileSourceFromContext(ctx)).
			LiveOriginal(ctx, tenant, kb, doc)
		return imProjectOpenFile(file), err
	}
	var file imProjectOpenFile
	err := tx.WithContext(ctx).Table("octo_open_knowledge_files").
		Where("tenant_id = ? AND policy_revision = ? AND knowledge_base_id = ? AND knowledge_id = ? AND resource_id = ?",
			tenant, revision, kb, doc, resource).Take(&file).Error
	return file, err
}

// Knowledge-service project provenance hooks stay in this adapter file, which
// already owns the knowledge -> knowledge-ops integration boundary. The
// project source implementation itself remains free of reverse module imports.
func verifyIMProjectSourceEvidence(
	ctx context.Context,
	db *gorm.DB,
	tenant uint64,
	openOriginals string,
	references types.References,
	qualityJSON string,
) error {
	return octobusiness.VerifyIMSourceEvidence(ctx, db, octobusiness.SourceEvidenceCheck{
		TenantID: tenant, OpenOriginals: openOriginals,
		OpenFileSource: octointegration.OpenFileSourceFromContext(ctx),
		References:     references, QualityJSON: qualityJSON,
	})
}

func revalidateManagedDocumentResumeSource(document *types.Knowledge, source types.ResumeSource) bool {
	return octobusiness.RevalidateManagedDocumentResumeSource(document, source)
}

func imProjectDistributionName(file imProjectOpenFile) string {
	return octocontract.DistributionName(file.Name)
}

func withOpenKnowledgeFileSourceContext(ctx context.Context, source openKnowledgeFileSource) context.Context {
	if source == nil {
		return ctx
	}
	return octointegration.WithOpenFileSourceContext(ctx, source)
}
