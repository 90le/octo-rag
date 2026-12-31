package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// DeriveIMProjectLimits computes the effective IM active-project and single-file
// byte limits from the workspace persistence policy and the sandbox's /workspace
// tmpfs headroom (75% of configured tmpfs; 384 MiB at the 512 MiB default).
func DeriveIMProjectLimits(tmpfsBytes, policySessionBytes, policyFileBytes int64) types.IMProjectLimits {
	headroom := sandbox.IMProjectHeadroomBytes(tmpfsBytes)
	maxProject := headroom
	if policySessionBytes > 0 && policySessionBytes < maxProject {
		maxProject = policySessionBytes
	}
	maxFile := int64(sandbox.IMMaxProjectFileBytes)
	if policyFileBytes > 0 {
		maxFile = policyFileBytes
	}
	if maxFile > maxProject {
		maxFile = maxProject
	}
	return types.IMProjectLimits{
		MaxProjectBytes: maxProject,
		MaxFileBytes:    maxFile,
	}
}

func (m *IMProjectTurnManager) resolveEffectiveProjectLimits(
	ctx context.Context, tenant uint64, pin SandboxPin, guard *imGuardedSandbox,
) types.IMProjectLimits {
	var tmpfsBytes int64
	if guard != nil && guard.backend != nil {
		if provider, ok := guard.backend.(interface{ EffectiveIMWorkspaceTmpfsBytes() int64 }); ok {
			tmpfsBytes = provider.EffectiveIMWorkspaceTmpfsBytes()
		}
	}
	var policySessionBytes, policyFileBytes int64
	if m != nil && m.db != nil && m.db.Config != nil && m.db.Statement != nil && tenant != 0 {
		svc := TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(m.db)}
		if cfg, _, err := svc.loadWorkspaceSettings(ctx, tenant); err == nil {
			d := computeWorkspaceDecision(
				WorkspacePolicyInput{Channel: "im", Writable: true, StorageRemaining: 1<<53 - 1},
				cfg.Defaults, nil, cfg.Overrides[pin.ConfigID],
			)
			policySessionBytes = d.Limits["session_bytes"]
			policyFileBytes = d.Limits["file_bytes"]
		}
	}
	return DeriveIMProjectLimits(tmpfsBytes, policySessionBytes, policyFileBytes)
}

func (t *IMProjectTurn) tmpfsHeadroomBytes() int64 {
	var tmpfsBytes int64
	if t != nil && t.guard != nil && t.guard.backend != nil {
		if provider, ok := t.guard.backend.(interface{ EffectiveIMWorkspaceTmpfsBytes() int64 }); ok {
			tmpfsBytes = provider.EffectiveIMWorkspaceTmpfsBytes()
		}
	}
	return sandbox.IMProjectHeadroomBytes(tmpfsBytes)
}

func effectiveIMProjectLimits(ctx context.Context) (maxProjectBytes, maxFileBytes int64) {
	return sandbox.EffectiveIMProjectLimits(ctx)
}

func effectiveIMAttachmentBytes(ctx context.Context) int64 {
	return types.EffectiveIMAttachmentBytes(ctx)
}

func effectiveIMAttachmentBatchBytes(ctx context.Context) int64 {
	return types.EffectiveIMAttachmentBatchBytes(ctx)
}
