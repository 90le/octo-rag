// Package service provides application services, including controlled submission of workspace drafts.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"gorm.io/gorm"
)

const maxWorkspaceDraftBytes = 200000

// ErrInvalidWorkspaceDraft indicates a file or revision unsuitable for a manual draft.
var ErrInvalidWorkspaceDraft = errors.New("请选择项目内的有效文件路径和版本，内容须为非空 UTF-8 文本，不含 NUL 或需过滤的脚本，最多 200000 字节")

// WorkspaceDraftContent deliberately omits storage locations and source proofs.
type WorkspaceDraftContent struct {
	RelPath, Title, Content, SHA256, RevisionID string
	VersionID                                   string `json:"-"`
	Size                                        int64
}

func workspaceDraftPath(name string) (string, error) {
	rel, project := strings.CutPrefix(name, "/workspace/project/")
	if !project {
		rel = strings.TrimPrefix(name, "/workspace/")
	}
	first, _, _ := strings.Cut(rel, "/")
	first = strings.ToLower(first)
	if !restorableProjectPath(rel) || first == "input" || first == ".skills" ||
		first == "project" || (!project && first == "output") {
		return "", ErrInvalidWorkspaceDraft
	}
	return rel, nil
}

// ResolveWorkspaceDraftContent reads a committed revision in the caller's project.
func ResolveWorkspaceDraftContent(ctx context.Context, db *gorm.DB, files interfaces.FileService, resolver interfaces.StorageBackendResolver, name, revision string) (WorkspaceDraftContent, error) {
	var zero WorkspaceDraftContent
	rel, err := workspaceDraftPath(name)
	if err != nil || revision != "" && !workspaceID(revision) {
		return zero, ErrInvalidWorkspaceDraft
	}
	if ctx == nil || db == nil || types.SharedSandboxSessionIDFromContext(ctx) != "" {
		return zero, ErrWorkspaceUnavailable
	}
	var read SessionWorkspaceReadResult
	if d := sessionFiles(ctx); d != nil && revision == "" {
		sid, _ := types.SessionIDFromContext(ctx)
		handled, err := d.withDirect(ctx, sid, func(call context.Context, _ *directWorkspaceOp) error {
			// The overlay and the immutable base must be inspected under the
			// same direct-operation lock. Never fall back to an older edit.
			if _, staged := d.staged[rel]; staged {
				return fmt.Errorf("请先将文件保存到项目，再预览知识库草稿。%w", ErrInvalidWorkspaceDraft)
			}
			base := d.owner.base
			file, ok := projectFile(base, rel)
			if !ok || base.RevisionID == "" {
				return ErrWorkspaceUnavailable
			}
			if _, err := d.owner.sealedProvenance(call); err != nil {
				return ErrWorkspaceUnavailable
			}
			if file.Size > maxWorkspaceDraftBytes {
				return ErrInvalidWorkspaceDraft
			}
			var e error
			read, e = d.service.ReadVersion(d.manifestContext(call), d.owner.scope, rel, base.RevisionID)
			return e
		})
		// Once hydrated, a container may have edited the head. Never substitute
		// a stale manifest or read unverified container bytes for the current file.
		if !handled || err != nil {
			if errors.Is(err, ErrInvalidWorkspaceDraft) {
				return zero, err
			}
			return zero, ErrWorkspaceUnavailable
		}
	} else {
		ws, scope, err := OpenSessionWorkspace(ctx, db, files, resolver)
		if err != nil {
			return zero, ErrWorkspaceUnavailable
		}
		// Check the authorized manifest before loading even a historical object.
		m, err := ws.manifest(ctx, scope, revision)
		if err != nil {
			return zero, ErrWorkspaceUnavailable
		}
		f, ok := projectFile(m, rel)
		if !ok {
			return zero, ErrWorkspaceUnavailable
		}
		if f.Size > maxWorkspaceDraftBytes {
			return zero, ErrInvalidWorkspaceDraft
		}
		if revision == "" {
			read, err = ws.ReadFile(ctx, scope, rel, maxWorkspaceDraftBytes)
		} else {
			read, err = ws.ReadVersion(ctx, scope, rel, revision)
		}
		if err != nil {
			return zero, ErrWorkspaceUnavailable
		}
	}
	if read.RevisionID == "" || read.Size != int64(len(read.Data)) || read.SHA256 != workspaceDigest(read.Data) || revision != "" && revision != read.RevisionID {
		return zero, ErrWorkspaceUnavailable
	}
	body := string(read.Data)
	if read.Size > maxWorkspaceDraftBytes || len(bytes.TrimSpace(read.Data)) == 0 || !utf8.Valid(read.Data) || bytes.IndexByte(read.Data, 0) >= 0 || secutils.CleanMarkdown(body) != body {
		return zero, ErrInvalidWorkspaceDraft
	}
	base := path.Base(rel)
	title := strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
	if title == "" {
		title = base
	}
	return WorkspaceDraftContent{RelPath: rel, Title: title, Content: body, SHA256: read.SHA256, Size: read.Size, RevisionID: read.RevisionID, VersionID: read.VersionID}, nil
}

// WorkspaceDraftService is the Web entry point. Keep the preview server-side
// and pass its handle only on an explicit confirmation from the same session.
type WorkspaceDraftService struct {
	DB        *gorm.DB
	Files     interfaces.FileService
	Resolver  interfaces.StorageBackendResolver
	Knowledge interfaces.KnowledgeService
}

// WorkspaceDraftPreview binds the displayed file and target to a single-use server-side confirmation.
type WorkspaceDraftPreview struct {
	WorkspaceDraftContent
	KnowledgeBaseID, KnowledgeBaseName string
	pin                                *workspaceDraftPin
}

type workspaceDraftPin struct {
	session, user, kb, rel, title, revision, sha string
	latest                                       bool
	tenant                                       uint64
	kbUpdated, expires                           time.Time
	used                                         atomic.Bool
}

func (s *WorkspaceDraftService) editor(ctx context.Context, id string) (*access.KBAccess, error) {
	caller := types.CallerFromContext(ctx)
	if s.DB == nil || types.IsIMSandboxTurn(ctx) || caller.UserID == "" || !caller.Role.HasPermission(access.CreatorRoleFloor) || id == "" {
		return nil, access.ErrForbidden
	}
	member, err := repository.NewTenantMemberRepository(s.DB).Get(ctx, caller.UserID, caller.TenantID)
	if err != nil || member == nil || member.Status != types.TenantMemberStatusActive {
		return nil, access.ErrForbidden
	}
	var kb types.KnowledgeBase
	if s.DB.WithContext(ctx).Where("id=? AND tenant_id=?", id, caller.TenantID).First(&kb).Error != nil {
		return nil, access.ErrForbidden
	}
	// ResolveKB grants same-tenant access. Apply the Web ownership rule too,
	// capped by both the authenticated role and the live membership.
	role := caller.Role
	if member.Role.Level() < role.Level() {
		role = member.Role
	}
	if _, err := access.CheckOwnershipOrRole(
		access.OwnershipRequest{UserID: caller.UserID, Role: role, Enforce: true},
		types.TenantRoleAdmin, func() (string, error) { return kb.CreatorID, nil },
	); err != nil {
		return nil, access.ErrForbidden
	}
	return access.ResolveKB(ctx, access.KBRequest{Caller: caller}, &kb, types.OrgRoleEditor, nil, nil)
}

// PreviewWorkspaceDraftSubmission checks editor access and pins the committed file without writing knowledge.
func (s *WorkspaceDraftService) PreviewWorkspaceDraftSubmission(ctx context.Context, kbID, name, revision, title string) (*WorkspaceDraftPreview, error) {
	grant, err := s.editor(ctx, kbID)
	if err != nil {
		return nil, err
	}
	file, err := ResolveWorkspaceDraftContent(ctx, s.DB, s.Files, s.Resolver, name, revision)
	if err != nil {
		return nil, err
	}
	if title != "" {
		file.Title = title
	}
	if len(file.Title) > 300 || strings.TrimSpace(file.Title) == "" || strings.ContainsRune(file.Title, 0) || !utf8.ValidString(file.Title) {
		return nil, ErrInvalidWorkspaceDraft
	}
	sid, _ := types.SessionIDFromContext(ctx)
	pin := &workspaceDraftPin{
		session: sid, user: grant.Caller.UserID, tenant: grant.Caller.TenantID, kb: kbID, kbUpdated: grant.KnowledgeBase.UpdatedAt,
		rel: file.RelPath, title: file.Title, revision: file.RevisionID, latest: revision == "", sha: file.SHA256, expires: time.Now().Add(15 * time.Minute),
	}
	return &WorkspaceDraftPreview{WorkspaceDraftContent: file, KnowledgeBaseID: kbID, KnowledgeBaseName: grant.KnowledgeBase.Name, pin: pin}, nil
}

// SubmitWorkspaceFileAsDraft revalidates the confirmed preview and creates only an unpublished draft.
func (s *WorkspaceDraftService) SubmitWorkspaceFileAsDraft(ctx context.Context, preview *WorkspaceDraftPreview, expectedSHA256 string) (*types.Knowledge, error) {
	if preview == nil || preview.pin == nil || s.Knowledge == nil {
		return nil, access.ErrForbidden
	}
	p := preview.pin
	sid, _ := types.SessionIDFromContext(ctx)
	caller := types.CallerFromContext(ctx)
	if sid != p.session || caller.UserID != p.user || caller.TenantID != p.tenant {
		return nil, access.ErrForbidden
	}
	if expectedSHA256 != p.sha || p.used.Load() || !time.Now().Before(p.expires) {
		return nil, ErrWorkspaceConflict
	}
	_, err := s.editor(ctx, p.kb)
	if err != nil {
		return nil, err
	}
	revision := p.revision
	if p.latest {
		revision = ""
	}
	file, err := ResolveWorkspaceDraftContent(ctx, s.DB, s.Files, s.Resolver, projectRoot+"/"+p.rel, revision)
	if err != nil {
		return nil, err
	}
	if p.latest {
		// The verified object may have become historical during the read.
		ws, scope, err := OpenSessionWorkspace(ctx, s.DB, s.Files, s.Resolver)
		if err != nil {
			return nil, err
		}
		head, err := ws.manifest(ctx, scope, "")
		if err != nil {
			return nil, err
		}
		if head == nil || head.RevisionID != p.revision {
			return nil, ErrWorkspaceConflict
		}
	}
	grant, err := s.editor(ctx, p.kb)
	if err != nil {
		return nil, err
	}
	if file.SHA256 != p.sha || file.RevisionID != p.revision || !grant.KnowledgeBase.UpdatedAt.Equal(p.kbUpdated) ||
		!time.Now().Before(p.expires) || !p.used.CompareAndSwap(false, true) {
		return nil, ErrWorkspaceConflict
	}
	return s.Knowledge.CreateKnowledgeFromManual(grant.Context(ctx), p.kb, &types.ManualKnowledgePayload{
		Title: p.title, Content: file.Content, Status: types.ManualKnowledgeStatusDraft, Channel: "web",
	}, "web")
}
