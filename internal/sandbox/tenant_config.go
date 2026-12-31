// Package sandbox: tenant sandbox configuration resolution.
//
// ResolveEffectiveConfig turns one stored config into the *Config a manager is
// built from. A named config is self-contained: provider fields are never
// inherited from process configuration; they come from the workspace config or
// they are missing and the config is refused (see config_required.go).
//
// Field-level inheritance was tried first and removed. It made the stored row an
// incomplete picture of where a sandbox actually lives, which broke three things
// at once: identity comparison had to resolve against the baseline to decide
// whether an edit stranded anything, editing .env silently re-pointed configs
// that had left fields blank without cordoning their live sandboxes, and a
// config whose provider differed from the deployment mode inherited built-in
// constants instead — quietly dialling 127.0.0.1.
//
// What still comes from the baseline is deliberately narrow: the deployment's
// script execution timeout, which is an operational guardrail rather than part
// of a backend's identity. A nil tenant config is used only by low-level
// callers that explicitly request the supplied baseline.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// CheckPrivateEndpointPolicy is also applied to previously saved configs.
// A workspace admin alone cannot opt the deployment into private networking.
func CheckPrivateEndpointPolicy(cfg *types.TenantSandboxConfig) error {
	if cfg != nil && cfg.AllowPrivateEndpoints &&
		!strings.EqualFold(os.Getenv("WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS"), "true") {
		return fmt.Errorf(
			"%w: private sandbox endpoints require deployment opt-in (WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS)",
			ErrUnsafeOutboundURL,
		)
	}
	return nil
}

// ResolveEffectiveConfig returns the Config to build a tenant's sandbox manager
// from, or an error when the stored config is unsafe (ErrUnsafeOutboundURL) or
// incomplete (ErrSandboxConfigIncomplete).
//
// The overrideX helpers still read as "override" below even though the provider
// fields were just cleared: they assign only non-empty values, which is exactly
// what is needed to let an omitted TTL fall through to its built-in default.
func ResolveEffectiveConfig(
	tenantCfg *types.TenantSandboxConfig,
	global *Config,
) (*Config, error) {
	if global == nil {
		return nil, fmt.Errorf("sandbox: global config is required")
	}
	if err := CheckPrivateEndpointPolicy(tenantCfg); err != nil {
		return nil, err
	}
	effective := *global
	if tenantCfg == nil {
		effective.Network = resolveNetworkPolicy(nil)
		return &effective, nil
	}
	// Keep the baseline's cross-cutting settings, drop everything provider
	// scoped: from here on the stored config is the only source for endpoints,
	// credentials, domains and templates.
	clearProviderFields(&effective)

	if tenantCfg.SandboxType != "" {
		resolved, err := ParseSandboxType(tenantCfg.SandboxType)
		if err != nil {
			return nil, err
		}
		effective.Type = resolved
	}
	overrideSeconds(&effective.DefaultTimeout, tenantCfg.DefaultTimeoutSec)
	// Terminal idle is workspace policy, not a deployment default: an omitted
	// value must fall back to the built-in 15 minutes, never to whatever the
	// process Config happened to carry.
	effective.TerminalIdleDisconnect = 0
	overrideSeconds(&effective.TerminalIdleDisconnect, tenantCfg.TerminalIdleDisconnectSec)
	effective.TerminalIdleDisconnect = EffectiveTerminalIdleDisconnect(effective.TerminalIdleDisconnect)
	effective.AllowPrivateEndpoints = tenantCfg.AllowPrivateEndpoints
	effective.Network = resolveNetworkPolicy(tenantCfg.Network)
	if tenantCfg.EnvVars != nil {
		effective.EnvVars = cloneMetadata(tenantCfg.EnvVars)
	}
	if docker := tenantCfg.Docker; docker != nil {
		overrideString(&effective.DockerImage, docker.Image)
		if err := ValidateDockerNetworkMode(docker.NetworkMode); err != nil {
			return nil, err
		}
		overrideString(&effective.DockerHost, docker.Host)
		overrideString(&effective.DockerTLSCertPath, docker.TLSCertPath)
		overrideString(&effective.DockerNetworkMode, docker.NetworkMode)
		overrideString(&effective.DockerRuntime, docker.Runtime)
		if docker.CPULimit > 0 {
			effective.DockerCPULimit = docker.CPULimit
		}
		if docker.MemoryLimitMB > 0 {
			effective.DockerMemoryBytes = int64(docker.MemoryLimitMB) * 1024 * 1024
		}
		if docker.WorkspaceTmpfsMB != 0 {
			memBytes := effective.DockerMemoryBytes
			if memBytes <= 0 {
				memBytes = DefaultDockerMemoryLimit
			}
			if err := ValidateDockerWorkspaceTmpfsMB(docker.WorkspaceTmpfsMB, memBytes); err != nil {
				return nil, err
			}
			effective.DockerWorkspaceTmpfsBytes = int64(docker.WorkspaceTmpfsMB) << 20
		}
		if docker.PidsLimit > 0 {
			effective.DockerPidsLimit = int64(docker.PidsLimit)
		}
		overrideSeconds(&effective.DockerIdleTTL, docker.IdleTTLSeconds)
		overrideSeconds(&effective.DockerHTTPTimeout, docker.HTTPTimeoutSec)
	}

	switch effective.Type {
	case SandboxTypeDocker:
		applyDockerRuntimeDefaults(&effective)
		// Deliberately computed from the STORED docker block, not from
		// effective.DockerHost: a blank host is resolved from the environment
		// by applyDockerRuntimeDefaults, and that resolved value must never
		// reach the fingerprint (see dockerLocalDaemonIdentity).
		if snapshot := DockerSkillImageOverride(tenantCfg); snapshot != "" {
			effective.DockerImage = snapshot
		}
	}
	// Deliberately after the runtime defaults: TTLs and HTTP timeouts have
	// built-in fallbacks, endpoints and credentials do not.
	if err := RequireCompleteConfig(&effective); err != nil {
		return nil, err
	}
	// The daemon endpoint is judged on the RESOLVED host, which is why this
	// cannot move up next to the other Docker fields: applyDockerRuntimeDefaults
	// is what fills a blank host in from DOCKER_HOST or the current docker
	// context, and that value is what this config will actually dial. Checking
	// only what the admin typed would let a deployment whose DOCKER_HOST is a
	// plaintext tcp:// daemon save a config that then fails at its first
	// sandbox, with an error the settings form never had a chance to show.
	// It runs after RequireCompleteConfig so a missing image — a field the
	// admin can see and fix — is still the first thing reported.
	if effective.Type == SandboxTypeDocker {
		if err := ValidateDockerHost(
			effective.DockerHost, effective.AllowPrivateEndpoints,
		); err != nil {
			return nil, err
		}
		if err := ValidateDockerRemoteTLS(
			effective.DockerHost, effective.DockerTLSCertPath,
		); err != nil {
			return nil, err
		}
		applyDockerNetworkPolicy(&effective)
	}
	return &effective, nil
}

// clearProviderFields removes every provider-scoped value the deployment
// baseline carries so a named config cannot silently inherit one. TTLs and HTTP
// timeouts are cleared too: leaving them empty must fall back to the built-in
// default rather than to whatever this deployment happens to run, otherwise
// "inherits nothing" would still have an exception to explain.
func clearProviderFields(cfg *Config) {
	cfg.DockerImage = ""
	cfg.DockerHost = ""
	cfg.DockerTLSCertPath = ""
	cfg.DockerNetworkMode = ""
	cfg.DockerRuntime = ""
	cfg.DockerCPULimit = 0
	cfg.DockerMemoryBytes = 0
	cfg.DockerWorkspaceTmpfsBytes = 0
	cfg.DockerPidsLimit = 0
	cfg.DockerIdleTTL = 0
	cfg.DockerHTTPTimeout = 0
	cfg.Network = RemoteNetworkPolicy{}
}

// ErrUnsupportedSandboxType marks a sandbox type string we cannot honour. It is
// a sentinel so callers can classify it as bad input without matching on the
// message text.
var ErrUnsupportedSandboxType = errors.New("sandbox: unsupported sandbox type")

// ParseSandboxType maps a stored string onto a SandboxType. Unknown values are
// rejected so a typo surfaces when the admin saves the config, instead of
// silently disabling that tenant's sandbox at first use.
func ParseSandboxType(raw string) (SandboxType, error) {
	switch SandboxType(raw) {
	case SandboxTypeDocker:
		return SandboxTypeDocker, nil
	case SandboxTypeHost:
		return SandboxTypeHost, nil
	case SandboxTypeDisabled:
		return SandboxTypeDisabled, nil
	default:
		return "", fmt.Errorf("%w %q", ErrUnsupportedSandboxType, raw)
	}
}

// EffectiveTemplateID returns the template the given provider will use.
func EffectiveTemplateID(cfg *Config) string {
	if cfg == nil {
		return ""
	}
	switch cfg.Type {
	case SandboxTypeDocker:
		// The image is what a template ID is for the MicroVM backends: the
		// pre-baked filesystem a sandbox starts from.
		return cfg.DockerImage
	default:
		return ""
	}
}

func overrideString(dst *string, value string) {
	if value != "" {
		*dst = value
	}
}

func overrideSeconds(dst *time.Duration, seconds int) {
	if seconds > 0 {
		*dst = time.Duration(seconds) * time.Second
	}
}

// resolveNetworkPolicy turns the stored, admin-facing policy into the
// provider-facing one. This is the single place the inversions happen:
//
//   - DenyEgressByDefault -> AllowInternetAccess=false
//
// Inbound is always closed (AllowPublicTraffic=false). Stored
// AllowPublicInbound is dropped at the persistence boundary already
// (MergeSandboxConfigForUpdate); ignoring it again here means even a caller
// that reaches this function without going through that merge cannot open
// the sandbox URL.
//
// A nil stored policy is not "unset": it resolves to WeKnora's default of
// egress allowed and inbound closed, so every downstream consumer sees one
// fully specified policy and nobody re-derives the default.
func resolveNetworkPolicy(stored *types.SandboxNetworkPolicy) RemoteNetworkPolicy {
	allowEgress := true
	inboundPublic := false
	if stored != nil {
		allowEgress = !stored.DenyEgressByDefault
	}
	policy := RemoteNetworkPolicy{
		AllowInternetAccess: &allowEgress,
		AllowPublicTraffic:  &inboundPublic,
	}
	if stored == nil {
		return policy
	}
	policy.AllowOut = append([]string(nil), stored.AllowOut...)
	policy.DenyOut = types.CanonicalizeDenyOut(stored.DenyOut)
	if stored.DenyEgressByDefault && !types.DenyOutCoversAllIPv4(policy.DenyOut) {
		policy.DenyOut = append(policy.DenyOut, types.DenyAllIPv4)
	}

	return policy
}

// applyDockerNetworkPolicy maps docker.network_mode=none onto the resolved
// egress switch so DeniesEgressByDefault (and the deep connectivity check)
// agree with the network the adapter will actually create. The stored
// SandboxNetworkPolicy stays empty on Docker configs; this is the Docker
// form's overall switch expressed in the same field the rest of the stack
// already consults.
func applyDockerNetworkPolicy(cfg *Config) {
	if cfg == nil {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(cfg.DockerNetworkMode), "none") {
		return
	}
	allow := false
	cfg.Network.AllowInternetAccess = &allow
}
