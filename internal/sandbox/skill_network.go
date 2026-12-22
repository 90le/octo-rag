package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/Tencent/WeKnora/internal/types"
)

// SkillWebNetwork projects the same egress policy as ResolveEffectiveConfig
// without resolving credentials, contacting providers, or starting a session.
// Empty identity is unknown. A default-deny environment cannot be presumed to
// reach arbitrary external dependencies, even with specific exceptions.
func SkillWebNetwork(cfg *types.TenantSandboxConfig) (offline bool, identity string) {
	if cfg == nil || types.ValidateSandboxNetworkPolicy(cfg) != nil {
		return false, ""
	}
	clean := cfg.Network.CloneWithSecrets(func(string) string { return "" })
	effective := Config{Network: resolveNetworkPolicy(clean)}
	switch SandboxType(cfg.SandboxType) {
	case SandboxTypeDocker:
		if cfg.Docker == nil || ValidateDockerNetworkMode(cfg.Docker.NetworkMode) != nil {
			return false, ""
		}
		effective.DockerNetworkMode = cfg.Docker.NetworkMode
		applyDockerNetworkPolicy(&effective)
	case SandboxTypeCube:
		if cfg.Cube == nil {
			return false, ""
		}
	case SandboxTypeE2B:
		if cfg.E2B == nil {
			return false, ""
		}
	default:
		return false, ""
	}
	raw, err := json.Marshal(effective.Network)
	if err != nil {
		return false, ""
	}
	hash := sha256.Sum256(raw)
	return effective.Network.DeniesEgressByDefault(), cfg.SandboxType + ":" + hex.EncodeToString(hash[:])
}
