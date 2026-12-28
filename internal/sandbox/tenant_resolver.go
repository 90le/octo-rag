// Package sandbox: per-config sandbox manager resolution.
//
// A manager is built for one (tenant, sandbox config) pair — a workspace holds
// several named configs and each agent selects one. Managers are built per
// request and deliberately NOT cached, mirroring modelService, which rebuilds
// model clients on every call (see internal/application/service/model.go).
//
// Caching was considered and rejected after checking what SessionBoundManager
// actually holds:
//
//   - remoteSessionLifecycle has no mutex; create/recover serialization lives
//     entirely in the shared binding store (Redis SET NX, or the in-memory
//     store's own lock), and that store is injected, so it stays a singleton
//     either way.
//   - SessionBoundManager.mu guards only the Cleanup idempotency flag.
//   - No handles are held across requests: Execute re-Connects every time.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/sandbox/admission"
	"github.com/Tencent/WeKnora/internal/types"
)

var imPolicyID = regexp.MustCompile(`^[a-f0-9]{64}$`)

// ErrSandboxConfigNotFound means the referenced config is gone (deleted, or
// never existed). Callers must surface it rather than degrade to the default
// backend: running an agent's scripts on a backend it was not pointed at is a
// silent, security-relevant substitution.
var ErrSandboxConfigNotFound = errors.New("sandbox: config not found")

// ErrSandboxConfigCordoned means the config's identity fields are mid-change.
// It is transient by construction (the cordon is a short lease), so callers
// should surface it as retriable.
var ErrSandboxConfigCordoned = errors.New("sandbox: config is being updated")

// ResolvedTenantSandboxConfig is what the loader reports about one config.
type ResolvedTenantSandboxConfig struct {
	// Config is nil when configID was empty (use the global default).
	Config *types.TenantSandboxConfig

	// Found is false when a non-empty configID matched no row.
	Found bool

	// Cordoned is true while the config's credentials are being replaced.
	Cordoned bool
}

// TenantSandboxConfigLoader fetches one stored sandbox config.
// Implemented in the application layer so this package stays free of
// repository dependencies.
type TenantSandboxConfigLoader interface {
	Load(ctx context.Context, tenantID uint64, configID string) (ResolvedTenantSandboxConfig, error)
}

// TenantSandboxResolver produces the Manager for a (tenant, config) pair.
type TenantSandboxResolver interface {
	// Resolve builds the manager for configID. An empty configID selects the
	// deployment-wide default manager.
	Resolve(ctx context.Context, tenantID uint64, configID string) (Manager, error)
}

// TenantSandboxResolverDeps bundles the resolver's wiring.
type TenantSandboxResolverDeps struct {
	// GlobalConfig supplies only built-in runtime tuning defaults.
	GlobalConfig *Config

	// DefaultManager serves tenants without their own configuration, which
	// preserves the pre-feature behaviour for existing deployments.
	DefaultManager Manager

	Loader  TenantSandboxConfigLoader
	Store   SessionSandboxBindingStore
	Checker SessionExistenceChecker
	// Optional trusted disk isolation verifier; nil keeps IM execution closed.
	IMDiskVerifier IMSandboxDiskVerifier

	// Bootstrapper customises the first sandbox create of individual sessions
	// (session fork). Optional: nil is the ordinary path.
	Bootstrapper SessionBootstrapper

	// Allocations, Admission and Namespace are passed to every session-bound
	// manager; see SessionBoundManagerConfig.
	Allocations AllocationDirectory
	Admission   admission.Registry
	Namespace   string
}

type tenantSandboxResolver struct {
	deps TenantSandboxResolverDeps
}

// NewTenantSandboxResolver validates the wiring and returns a resolver.
func NewTenantSandboxResolver(deps TenantSandboxResolverDeps) (TenantSandboxResolver, error) {
	if deps.GlobalConfig == nil {
		return nil, errors.New("sandbox: tenant resolver requires a global config")
	}
	if deps.Loader == nil {
		return nil, errors.New("sandbox: tenant resolver requires a config loader")
	}
	if deps.Store == nil {
		return nil, errors.New("sandbox: tenant resolver requires a binding store")
	}
	if deps.Checker == nil {
		return nil, errors.New("sandbox: tenant resolver requires a session checker")
	}
	return &tenantSandboxResolver{
		deps: deps,
	}, nil
}

// Resolve builds the manager from the selected config's current settings.
func (r *tenantSandboxResolver) Resolve(
	ctx context.Context,
	tenantID uint64,
	configID string,
) (Manager, error) {
	if strings.TrimSpace(configID) == "" ||
		configID == types.SandboxConfigIDGlobalDefault {
		return NewDisabledManager(), nil
	}

	resolved, err := r.deps.Loader.Load(ctx, tenantID, configID)
	if err != nil {
		return nil, fmt.Errorf(
			"sandbox: load workspace %d config %q: %w", tenantID, configID, err)
	}
	if !resolved.Found {
		return nil, fmt.Errorf("%w: %s", ErrSandboxConfigNotFound, configID)
	}
	if resolved.Cordoned {
		return nil, fmt.Errorf("%w: %s", ErrSandboxConfigCordoned, configID)
	}

	effective, err := ResolveEffectiveConfig(resolved.Config, r.deps.GlobalConfig)
	if err != nil {
		return nil, err
	}
	if err := restrictIMSandboxConfig(ctx, configID, resolved.Config, effective); err != nil {
		return nil, err
	}
	if err := EnsureDockerBackendAllowed(effective.Type); err != nil {
		return nil, err
	}

	switch effective.Type {
	case SandboxTypeDisabled:
		return NewDisabledManager(), nil
	case SandboxTypeDocker:
		client, err := r.buildClient(effective)
		if err != nil {
			return nil, err
		}
		if docker, ok := client.(*DockerRemoteClient); ok && types.HasIMKnowledgeScope(ctx) {
			docker.restrictToIM()
		}
		if docker, ok := client.(*DockerRemoteClient); ok && docker.sweeper != nil {
			tenant := strconv.FormatUint(tenantID, 10)
			docker.sweeper.scope = map[string]string{
				remoteMetadataTenantID: tenant,
				remoteMetadataConfigID: configID,
			}
			docker.sweeper.scopeKey = tenant + "\x00" + configID
		}
		bootstrapper := r.deps.Bootstrapper
		if types.HasIMKnowledgeScope(ctx) {
			// A fork snapshot could contain another session's files or skills.
			bootstrapper = nil
		}
		manager, err := NewSessionBoundManager(SessionBoundManagerConfig{
			Config:          effective,
			Client:          client,
			Store:           r.deps.Store,
			Checker:         r.deps.Checker,
			IMDiskVerifier:  r.deps.IMDiskVerifier,
			SkipHealthProbe: true,
			ConfigID:        configID,
			ConfigTenantID:  tenantID,
			Bootstrapper:    bootstrapper,
			Allocations:     r.deps.Allocations,
			Admission:       r.deps.Admission,
			Namespace:       r.deps.Namespace,
		})
		if err != nil {
			return nil, err
		}
		if types.HasIMKnowledgeScope(ctx) {
			fingerprint := types.IMSandboxPolicyFromContext(ctx)
			if !imPolicyID.MatchString(fingerprint) {
				return nil, errors.New("octo sandbox: turn policy unavailable")
			}
			manager.lifecycle.createRequest.Metadata = map[string]string{remoteMetadataIMPolicy: fingerprint}
		}
		return manager, nil
	default:
		return NewDisabledManager(), nil
	}
}

// buildClient constructs a client for the selected Docker daemon.
func (r *tenantSandboxResolver) buildClient(cfg *Config) (RemoteSandboxClient, error) {
	switch cfg.Type {
	case SandboxTypeDocker:
		return NewDockerRemoteClient(cfg)
	default:
		return nil, fmt.Errorf("sandbox: provider %q has no remote client", cfg.Type)
	}
}

// NewRemoteClientForCheck builds a throwaway client for connectivity probes.
// It is never cached and never handed to a manager.
//
// Docker enforces the outbound policy when dialing TCP endpoints. The endpoints being probed come
// straight off an admin's unsaved form, so save-time ValidateOutboundURL has
// not necessarily run against the address this client will actually dial, and
// even when it has, a hostname can resolve to a public address during
// validation and to 169.254.169.254 at dial time.
func NewRemoteClientForCheck(cfg *Config) (RemoteSandboxClient, error) {
	if cfg == nil {
		return nil, errors.New("sandbox: config is required")
	}
	switch cfg.Type {
	case SandboxTypeDocker:
		if err := EnsureDockerBackendAllowed(SandboxTypeDocker); err != nil {
			return nil, err
		}
		return NewDockerRemoteClientForCheck(cfg)
	default:
		return nil, fmt.Errorf("sandbox: provider %q cannot be probed", cfg.Type)
	}
}
