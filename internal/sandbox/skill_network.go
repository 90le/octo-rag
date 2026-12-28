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
	effective := Config{Network: resolveNetworkPolicy(cfg.Network)}
	switch SandboxType(cfg.SandboxType) {
	case SandboxTypeDocker:
		if cfg.Docker == nil || ValidateDockerNetworkMode(cfg.Docker.NetworkMode) != nil {
			return false, ""
		}
		effective.DockerNetworkMode = cfg.Docker.NetworkMode
		applyDockerNetworkPolicy(&effective)
	default:
		return false, ""
	}
	// Existing workspace fingerprints include two trailing nulls. Freeze the
	// original field names and order independently of the runtime policy.
	p := effective.Network
	raw, err := json.Marshal(struct {
		AllowInternetAccess *bool
		AllowPublicTraffic  *bool
		AllowOut            []string
		DenyOut             []string
		CubeRules           []struct{}
		E2BHostRules        []struct{}
	}{
		AllowInternetAccess: p.AllowInternetAccess,
		AllowPublicTraffic:  p.AllowPublicTraffic,
		AllowOut:            p.AllowOut,
		DenyOut:             p.DenyOut,
	})
	if err != nil {
		return false, ""
	}
	hash := sha256.Sum256(raw)
	return effective.Network.DeniesEgressByDefault(), cfg.SandboxType + ":" + hex.EncodeToString(hash[:])
}
