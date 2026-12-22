package service

import (
	"context"
	"errors"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
)

type officeProbeBackend interface {
	ProbeIMOffice(context.Context, uint64, string, func(context.Context) error) (sandbox.OfficeProbeResult, error)
}

type officeScope struct {
	tenant uint64
	config string
}

type officeReceipt struct {
	sandbox.OfficeProbeResult
	checkedAt time.Time
	// Archive identities already installed at the time of the synthetic run.
	installed map[string]bool
}

type officeProbeCache struct {
	mu       sync.Mutex
	receipts map[officeScope]officeReceipt
}

func (s *TenantSkillService) officeObservation(_ context.Context, env skillruntime.Environment, bundle, checkID string) (string, map[string]string, *skillruntime.Evidence) {
	if env.Channel != "octo-im" || !env.Offline || env.NetworkFingerprint != "im-none" || env.StagingPolicy != "im-staging-v1" || env.Verifier != "runtime-v1" {
		return "", nil, nil
	}
	cache := &s.officeChecks
	key := officeScope{env.Tenant, env.ConfigID}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	receipt, ok := cache.receipts[key]
	if !ok {
		return "", nil, nil
	}
	age := s.clock()().Sub(receipt.checkedAt)
	if age < 0 || age >= time.Hour || env.Image != receipt.Image {
		delete(cache.receipts, key)
		return "", nil, nil
	}
	env.Platform = receipt.Platform
	env.Capabilities = maps.Clone(receipt.Capabilities)
	passed, known := receipt.Checks[checkID]
	if !known || !receipt.installed[bundle] {
		return env.Platform, env.Capabilities, nil
	}
	return env.Platform, env.Capabilities, &skillruntime.Evidence{
		Fingerprint: env.Fingerprint(), BundleSHA256: bundle, CheckID: checkID, CheckedAt: receipt.checkedAt,
		Passed: passed && receipt.Failure == "",
	}
}

func (s *TenantSkillService) officeConfiguration(ctx context.Context, tenant uint64, id string) (*types.TenantSandboxConfigEntity, error) {
	if s.configs == nil || !hasNamedSandboxConfig(id) || workspaceScriptsDisabled(ctx, s.sandboxPolicy, tenant) {
		return nil, types.ErrIMSandboxDenied
	}
	entity, err := s.configs.GetByID(ctx, tenant, id)
	if err != nil || entity == nil || entity.Config == nil || entity.TenantID != tenant || entity.ID != id ||
		entity.CordonedAt != nil || entity.Config.ManagedProfile != "office" ||
		entity.Config.SandboxType != "docker" || entity.Config.Docker == nil || entity.Config.VolumeMount != nil {
		return nil, types.ErrIMSandboxDenied
	}
	return entity, nil
}

// CheckOfficeEnvironment never accepts a command, image, credential, file or
// session from the client. The existing image mutation lock serializes probes
// with installs. Observations expire locally; no permission is cached.
func (s *TenantSkillService) CheckOfficeEnvironment(ctx context.Context, tenant uint64, id string) (sandbox.OfficeProbeResult, error) {
	var result sandbox.OfficeProbeResult
	if tenant == 0 || !canActivateSkills(ctx, tenant) || types.IsIMSandboxTurn(ctx) {
		return result, apperrors.NewForbiddenError("office checks require workspace administration")
	}
	backend, ok := s.sandboxes.(officeProbeBackend)
	if !ok {
		return result, apperrors.NewValidationError("office probe unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	err := s.withConfigLock(ctx, tenant, id, func(locked context.Context) error {
		key := officeScope{tenant, id}
		cache := &s.officeChecks
		cache.mu.Lock()
		delete(cache.receipts, key)
		cache.mu.Unlock()
		cfg, err := s.officeConfiguration(locked, tenant, id)
		if err != nil {
			return err
		}
		current := func(call context.Context) error {
			if !canActivateSkills(call, tenant) {
				return types.ErrIMSandboxDenied
			}
			live, err := s.officeConfiguration(call, tenant, id)
			if err != nil || !cfg.UpdatedAt.Equal(live.UpdatedAt) || sandbox.SkillOwnerFingerprint(cfg.Config) != sandbox.SkillOwnerFingerprint(live.Config) {
				return types.ErrIMSandboxDenied
			}
			return nil
		}
		rows, err := s.skills.ListSkillsByConfig(locked, tenant, id)
		if err != nil {
			return err
		}
		installed := map[string]bool{}
		for _, row := range rows {
			if active := row.ServedView(); active != nil && active.TenantID == tenant && active.SandboxConfigID == id && active.Enabled {
				installed[active.BundleSHA256] = true
			}
		}
		result, err = backend.ProbeIMOffice(locked, tenant, id, current)
		if err != nil {
			return err
		}
		if current(locked) != nil || result.Image == "" || result.Image != strings.TrimSpace(os.Getenv(sandbox.IMTrustedImageEnv)) {
			return types.ErrIMSandboxDenied
		}
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.receipts == nil {
			cache.receipts = make(map[officeScope]officeReceipt)
		}
		if len(cache.receipts) >= 128 {
			var oldest officeScope
			for k, x := range cache.receipts {
				if oldest.tenant == 0 || x.checkedAt.Before(cache.receipts[oldest].checkedAt) {
					oldest = k
				}
			}
			delete(cache.receipts, oldest)
		}
		saved := result
		saved.Capabilities = maps.Clone(result.Capabilities)
		saved.Checks = maps.Clone(result.Checks)
		cache.receipts[key] = officeReceipt{saved, s.clock()(), installed}
		return nil
	})
	if errors.Is(err, types.ErrIMSandboxDenied) {
		return sandbox.OfficeProbeResult{}, apperrors.NewForbiddenError("office environment unavailable")
	}
	if err != nil {
		return sandbox.OfficeProbeResult{}, apperrors.NewInternalServerError("office environment check failed")
	}
	return result, nil
}
