package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

const maxArtifactReadBytes = 8 << 20

// agentArtifactFiles reads only persisted outputs, never another session's
// workspace. The model supplies a reference, not an owner or child session ID.
type agentArtifactFiles struct {
	db        *gorm.DB
	catalog   interfaces.ResourceCatalog
	files     func(context.Context, string) (interfaces.FileService, error)
	binding   *collaboration.Binding
	sessionID string
}

func (s *agentArtifactFiles) Read(ctx context.Context, ref string) ([]byte, error) {
	unavailable := fmt.Errorf("generated file is unavailable in this conversation")
	b := s.binding
	if b.Child == nil {
		if err := b.Runtime.CheckParent(ctx, b.Scope, b.ParentOwner); err != nil {
			return nil, unavailable
		}
	} else if err := b.Runtime.CheckOwner(ctx, *b.Child); err != nil {
		return nil, unavailable
	}
	var parentCount int64
	if err := s.db.WithContext(ctx).Table("sessions").
		Where("id = ? AND tenant_id = ? AND user_id = ? AND deleted_at IS NULL",
			b.Scope.SessionID, b.Scope.TenantID, b.Scope.UserID).
		Count(&parentCount).Error; err != nil || parentCount != 1 {
		return nil, unavailable
	}
	var name string
	if strings.HasPrefix(ref, "sandbox:") {
		var err error
		name, err = url.PathUnescape(strings.TrimPrefix(strings.TrimPrefix(ref, "sandbox:"), "//"))
		if err != nil || name == "" || strings.ContainsAny(name, "/\\") {
			return nil, unavailable
		}
	} else if _, ok := types.ParseResourcePath(ref); !ok {
		return nil, unavailable
	}
	// Own-session files remain usable in later turns. Child access is restricted
	// to completed run messages in this runtime-owned group, not a tenant-wide
	// catalog lookup or an arbitrary session ID from model arguments.
	allowed := s.db.Where("ma.session_id = ?", s.sessionID)
	if b.Child == nil {
		g, err := b.Runtime.Store.Read(ctx, b.Scope)
		if err != nil {
			return nil, unavailable
		}
		for _, child := range g.Members {
			for _, run := range child.Runs {
				if !run.CancelRequested && run.Result.CanDeliverArtifacts(run.State) && run.Result.MessageID != "" {
					allowed = allowed.Or("ma.session_id = ? AND ma.message_id = ?",
						child.SessionID, run.Result.MessageID)
				}
			}
		}
	}
	query := s.db.WithContext(ctx).Table("message_artifacts AS ma").Select("ma.*").
		Joins("JOIN messages m ON m.id = ma.message_id AND m.session_id = ma.session_id").
		Joins("JOIN sessions s ON s.id = ma.session_id").
		Where("s.tenant_id = ? AND s.user_id = ?", b.Scope.TenantID, b.Scope.UserID).
		Where("s.deleted_at IS NULL AND m.deleted_at IS NULL AND ma.deleted_at IS NULL").
		Where("m.role = ?", "assistant").Where(allowed)
	if name != "" {
		query = query.Where("ma.file_name = ?", name)
	} else {
		query = query.Where("ma.url = ?", ref)
	}
	var rows []types.MessageArtifactRecord
	if err := query.Find(&rows).Error; err != nil {
		return nil, unavailable
	}
	if len(rows) == 0 {
		return nil, tools.ErrArtifactNotFound
	}
	artifact := rows[0]
	for _, row := range rows[1:] {
		if row.URL != artifact.URL {
			return nil, fmt.Errorf("multiple generated files have this name; " +
				"use the exact resource:// reference from the child result")
		}
	}
	if artifact.FileSize > maxArtifactReadBytes {
		return nil, fmt.Errorf("generated file exceeds the 8 MiB read limit")
	}
	backend := ""
	if _, ok := types.ParseResourcePath(artifact.URL); ok {
		resource, err := s.catalog.Resolve(ctx, artifact.URL)
		if err != nil || resource == nil || resource.TenantID != b.Scope.TenantID {
			return nil, unavailable
		}
		backend = resource.StorageBackendID
	}
	fs, err := s.files(ctx, backend)
	if err != nil || fs == nil {
		return nil, unavailable
	}
	reader, err := fs.GetFile(ctx, artifact.URL)
	if err != nil {
		return nil, unavailable
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, maxArtifactReadBytes+1))
	if err != nil {
		return nil, unavailable
	}
	if len(data) > maxArtifactReadBytes {
		return nil, fmt.Errorf("generated file exceeds the 8 MiB read limit")
	}
	return data, nil
}

func (s *agentService) collaborationArtifactFiles(
	_ context.Context, b *collaboration.Binding, sessionID string,
) tools.ArtifactFileSource {
	if s.db == nil {
		return nil
	}
	return &agentArtifactFiles{
		db: s.db, binding: b, sessionID: sessionID,
		catalog: NewResourceCatalog(repository.NewResourceRepository(s.db)),
		files: func(ctx context.Context, backend string) (interfaces.FileService, error) {
			if s.storageResolver != nil {
				fs, _, err := s.storageResolver.ResolveFileService(
					ctx, &types.Tenant{ID: b.Scope.TenantID}, backend, "", "",
				)
				return fs, err
			}
			return s.fileService, nil
		},
	}
}

// The channel retains ownership of live output, receipt and project checks.
// The model cannot select a session or supply an authority callback.
type (
	imArtifactVerifierKey struct{}
	imArtifactVerifier    func(context.Context, types.MessageArtifactRecord) error
)

// WithIMSessionArtifactVerifier binds the native channel's current authority.
func WithIMSessionArtifactVerifier(ctx context.Context, verify func(context.Context, types.MessageArtifactRecord) error) context.Context {
	ctx = context.WithValue(ctx, imArtifactEvidenceKey{}, &imArtifactEvidence{})
	return context.WithValue(ctx, imArtifactVerifierKey{}, imArtifactVerifier(verify))
}

type imSessionArtifactFiles struct {
	db        *gorm.DB
	sessionID string
	tenantID  uint64
	principal types.Principal
	barrier   *types.IMSandboxTurnBarrier
	verify    imArtifactVerifier
	catalog   interfaces.ResourceCatalog
	files     func(context.Context, string) (interfaces.FileService, error)
}

func imArtifactCaller(ctx context.Context, sessionID string, tenantID uint64) (types.Principal, bool) {
	if ctx == nil || ctx.Err() != nil || sessionID == "" || tenantID == 0 {
		return types.Principal{}, false
	}
	sid, _ := types.SessionIDFromContext(ctx)
	owner, _ := types.SessionTenantIDFromContext(ctx)
	tenant, hasTenant := types.TenantIDFromContext(ctx)
	p, ok := types.PrincipalFromContext(ctx)
	return p, ok && sid == sessionID && owner == tenantID && (!hasTenant || tenant == tenantID) &&
		(p.Type == types.PrincipalIMUser || types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceIM)
}

func (s *agentService) registerIMArtifactReader(ctx context.Context, registry *tools.ToolRegistry, sessionID string) {
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	p, ok := imArtifactCaller(ctx, sessionID, tenant)
	if !ok || s.db == nil {
		return
	}
	verify, _ := ctx.Value(imArtifactVerifierKey{}).(imArtifactVerifier)
	grant, granted := types.IMSandboxGrantFromContext(ctx)
	if verify == nil || (granted && !grant.AllowFileDelivery) {
		return
	}
	source := &imSessionArtifactFiles{
		db: s.db, sessionID: sessionID, tenantID: tenant, principal: p, verify: verify, barrier: grant.TurnBarrier,
		catalog: NewResourceCatalog(repository.NewResourceRepository(s.db)),
		files: func(call context.Context, backend string) (interfaces.FileService, error) {
			if s.storageResolver == nil {
				if backend != "" {
					return nil, types.ErrIMSandboxDenied
				}
				return s.fileService, nil
			}
			fs, _, err := s.storageResolver.ResolveFileService(call, &types.Tenant{ID: tenant}, backend, "", "")
			return fs, err
		},
	}
	if existing, err := registry.GetTool(tools.ToolReadFile); err == nil {
		if reader, ok := existing.(*tools.ReadFileTool); ok {
			reader.WithArtifacts(source)
		}
	} else {
		registry.RegisterTool(tools.NewReadFileTool(nil).WithArtifacts(source))
	}
}

func (s *imSessionArtifactFiles) authorized(ctx context.Context) bool {
	p, ok := imArtifactCaller(ctx, s.sessionID, s.tenantID)
	if !ok || p != s.principal {
		return false
	}
	grant, granted := types.IMSandboxGrantFromContext(ctx)
	if s.barrier != grant.TurnBarrier {
		return false
	}
	if !granted {
		return s.verify != nil && grant.TurnBarrier == nil && grant.SessionID == ""
	}
	return grant.SessionID == s.sessionID && grant.TenantID == s.tenantID &&
		s.verify != nil && grant.AllowFileDelivery && grant.Revalidate(ctx) == nil
}

func (s *imSessionArtifactFiles) Read(ctx context.Context, ref string) ([]byte, error) {
	unavailable := errors.New("generated file is unavailable in this conversation")
	if !s.authorized(ctx) || ref != strings.TrimSpace(ref) {
		return nil, unavailable
	}
	query := s.db.WithContext(ctx).Table("message_artifacts AS ma").Select("ma.*").
		Joins("JOIN messages m ON m.id = ma.message_id AND m.session_id = ma.session_id").
		Joins("JOIN sessions s ON s.id = ma.session_id").
		Where("ma.session_id = ? AND s.tenant_id = ? AND m.role = ?", s.sessionID, s.tenantID, "assistant").
		Where("s.deleted_at IS NULL AND m.deleted_at IS NULL AND ma.deleted_at IS NULL")
	if value, ok := strings.CutPrefix(ref, "sandbox:"); ok {
		name, err := url.PathUnescape(value)
		if err != nil || name == "" || name == "." || name == ".." || !utf8.ValidString(name) ||
			strings.ContainsAny(name, "/\\") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return nil, unavailable
		}
		query = query.Where("ma.file_name = ?", name)
	} else if _, ok := types.ParseResourcePath(ref); ok {
		query = query.Where("ma.url = ?", ref)
	} else {
		return nil, unavailable
	}
	var rows []types.MessageArtifactRecord
	if query.Find(&rows).Error != nil {
		return nil, unavailable
	}
	if len(rows) == 0 {
		return nil, tools.ErrArtifactNotFound
	}
	// Rows may outlive the channel's bounded output index. Only live
	// candidates participate in name resolution. Capture no sources here.
	var a types.MessageArtifactRecord
	found := false
	for _, row := range rows {
		if s.verify(ctx, row) != nil {
			continue
		}
		if !found {
			a, found = row, true
			continue
		}
		if row.URL != a.URL {
			return nil, errors.New("multiple generated files have this name; use the exact resource:// read_path from list_session_artifacts")
		}
	}
	if !found {
		// Do not fall through to the knowledge reader on an authority denial.
		return nil, unavailable
	}
	if _, ok := types.ParseResourcePath(a.URL); !ok || a.FileSize < 0 {
		return nil, unavailable
	}
	if a.FileSize > maxArtifactReadBytes {
		return nil, errors.New("generated file exceeds the 8 MiB read limit")
	}
	resource, err := s.catalog.Resolve(ctx, a.URL)
	if err != nil || resource == nil || resource.TenantID != s.tenantID {
		return nil, unavailable
	}
	fs, err := s.files(ctx, resource.StorageBackendID)
	if err != nil || fs == nil {
		return nil, unavailable
	}
	reader, err := fs.GetFile(ctx, a.URL)
	if err != nil || reader == nil {
		return nil, unavailable
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, maxArtifactReadBytes+1))
	// Collect only during the final authority check. Failed storage reads,
	// listings and unrelated resends must never contaminate the turn.
	var captured imProjectProvenance
	call := context.WithValue(ctx, imArtifactCaptureKey{}, &captured)
	if err != nil || len(data) > maxArtifactReadBytes || (a.FileSize != 0 && a.FileSize != int64(len(data))) ||
		(a.ContentHash != "" && a.ContentHash != artifactContentHash(data)) || !s.authorized(ctx) || s.verify(call, a) != nil {
		return nil, unavailable
	}
	evidence, _ := ctx.Value(imArtifactEvidenceKey{}).(*imArtifactEvidence)
	if evidence == nil || !evidence.add(captured) {
		return nil, unavailable
	}
	return data, nil
}

// Enrich only the model's JSON. The channel DTO also serves human-readable
// resend commands and passes through a fixed business port projection.
type imArtifactToolRegistrar struct{ agentToolRegistrar }

func (r imArtifactToolRegistrar) RegisterTool(tool types.Tool) {
	if tool.Name() == "list_session_artifacts" {
		tool = IMArtifactListTool{tool}
	}
	r.agentToolRegistrar.RegisterTool(tool)
}

// IMArtifactListTool decorates a native listing with authorized read paths.
type IMArtifactListTool struct{ types.Tool }

type imReadPathsKey struct{}

// SetIMArtifactReadPaths supplies exact, already authorized references for
// this one tool call. Nothing is retained in the session or resend message.
func SetIMArtifactReadPaths(ctx context.Context, files types.MessageArtifacts) {
	paths, _ := ctx.Value(imReadPathsKey{}).(map[int]string)
	if paths == nil {
		return
	}
	for i, file := range files {
		if file.Deleted() || file.FileSize < 0 || file.FileSize > maxArtifactReadBytes {
			continue
		}
		if _, ok := types.ParseResourcePath(file.URL); ok {
			// A second batch can contain the same name even when this list
			// contains only one item. Prefer the exact handle across turns.
			paths[i+1] = file.URL
		}
	}
}

// Execute runs the wrapped listing tool and attaches authorized read_path handles.
func (t IMArtifactListTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	paths := map[int]string{}
	result, err := t.Tool.Execute(context.WithValue(ctx, imReadPathsKey{}, paths), args)
	if err != nil || result == nil || !result.Success || len(paths) == 0 {
		return result, err
	}
	var body map[string]json.RawMessage
	var files []map[string]any
	if json.Unmarshal([]byte(result.Output), &body) != nil || json.Unmarshal(body["files"], &files) != nil {
		return result, nil
	}
	for i, file := range files {
		if path := paths[i+1]; path != "" && file["number"] == float64(i+1) && file["state"] != "deleted" {
			file["read_path"] = path
		}
	}
	body["files"], err = json.Marshal(files)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	result.Output = string(encoded)
	result.Data = map[string]any{"result": body}
	return result, nil
}
