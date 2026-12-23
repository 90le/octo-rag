package service

import (
	"bytes"
	"context"
	"io"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

type originalInputBackend interface {
	StageIMOriginalInput(context.Context, string, string, io.Reader, types.KnowledgeOriginalRef) (string, error)
}

// Open-scope resource:// previews may be transcoded. Only the byte-exact,
// current source is fit for an office input, and it goes through the same
// guarded sink as a direct original:// selection.
func (r *kbResourceReader) stageOpenedSource(ctx context.Context, k *types.Knowledge, data []byte, digest string) (string, error) {
	writer, ok := r.sandboxStore.(tools.OriginalInputWriter)
	if !ok || r.authorizeKBStage(ctx) != nil {
		return "", types.ErrIMSandboxDenied
	}
	version := types.KnowledgeDistributionFingerprint(k)
	handle, ref, err := types.OriginalCatalog(ctx).Select(ctx, 0, func(call context.Context) (*types.Knowledge, error) {
		fresh, err := r.knowledgeService.GetKnowledgeByIDOnly(call, k.ID)
		if err != nil || fresh == nil || fresh.ID != k.ID || fresh.TenantID != k.TenantID || fresh.KnowledgeBaseID != k.KnowledgeBaseID ||
			version == "" || types.KnowledgeDistributionFingerprint(fresh) != version {
			return nil, types.ErrIMSandboxDenied
		}
		return tools.AuthorizeLoadedKnowledge(call, r.searchTargets, fresh, r.knowledgeService)
	})
	if err != nil || ref.Kind != "original" || ref.SHA256 != digest || ref.Size != int64(len(data)) || types.RegisterOriginalInput(ctx, handle, ref) != nil {
		return "", types.ErrIMSandboxDenied
	}
	return writer.StageOriginalInput(ctx, r.sessionID, bytes.NewReader(data), ref)
}

// StageOriginalInput holds the same barrier and pin as skill execution.
// Authorization is polled while Docker streams the file and checked on return.
func (m *imGuardedSandbox) StageOriginalInput(ctx context.Context, sid string, input io.Reader, ref types.KnowledgeOriginalRef) (string, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	backend, supported := m.backend.(originalInputBackend)
	if !ok || !supported || grant.SessionID != sid || grant.TenantID != ref.TenantID || (!grant.AllowShell && !grant.AllowSkills) {
		return "", types.ErrIMSandboxDenied
	}
	safe, id, done, err := m.guard(ctx, sid)
	if err != nil {
		return "", err
	}
	defer done()
	var target string
	err = m.withAuthorizationWatch(safe, sid, id, true, func(call context.Context) error {
		var cause error
		target, cause = backend.StageIMOriginalInput(call, sid, id, input, ref)
		return cause
	})
	if err != nil {
		return "", err
	}
	return target, nil
}
