package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/moby/moby/api/types/container"
)

// IMTrustedImageEnv must identify an administrator-audited, immutable Docker
// image ID whose filesystem contains no private data, credentials, or skills.
// A digest proves identity, not the safety of image contents; operators must
// inspect the image independently before configuring it.
const IMTrustedImageEnv = "OCTO_IM_SANDBOX_CLEAN_IMAGE_ID"

// Resource and execution limits for IM sandboxes.
const (
	IMMaxCPU                   = 2.0
	IMMaxMemoryBytes     int64 = 3 * 1024 * 1024 * 1024
	IMMaxPIDs            int64 = 384
	IMDefaultCommandTime       = 120 * time.Second
	IMMaxCommandTime           = 600 * time.Second
	IMMaxListingTime           = 10 * time.Second
	IMMaxOutputBytes           = 256 * 1024
)

// ErrIMDiskLimitUnavailable rejects a backend that cannot enforce the IM
// read-only root and bounded temporary filesystem configuration.
var ErrIMDiskLimitUnavailable = errors.New("octo sandbox: bounded temporary filesystem isolation is unavailable")

// IMSandboxDiskVerifier is an optional additional trusted deployment check.
// The built-in container inspection always verifies the tmpfs limits and
// read-only root, whether or not an additional verifier is supplied.
type IMSandboxDiskVerifier interface {
	VerifyIMSandboxDisk(context.Context, uint64, string, string, container.InspectResponse) error
}

var imImageID = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// restrictIMSandboxConfig isolates Octo from the selected backend's shared
// snapshot, environment and network. Non-IM and file-only contexts are not
// changed. An explicitly requested execution capability fails visibly if a
// dedicated, audited base image is not configured.
func restrictIMSandboxConfig(
	ctx context.Context,
	configID string,
	tenant *types.TenantSandboxConfig,
	effective *Config,
) error {
	if !types.HasIMKnowledgeScope(ctx) {
		return nil
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) || grant.ConfigID != configID {
		return fmt.Errorf("octo sandbox: no execution authorization")
	}
	if tenant == nil || tenant.SandboxType != string(SandboxTypeDocker) || tenant.Docker == nil || effective == nil ||
		effective.Type != SandboxTypeDocker {
		return fmt.Errorf("octo sandbox: isolated Docker backend required")
	}
	if tenant.VolumeMount != nil {
		return fmt.Errorf("octo sandbox: shared volume configuration is not permitted")
	}
	image := strings.TrimSpace(os.Getenv(IMTrustedImageEnv))
	if !imImageID.MatchString(image) {
		return fmt.Errorf("octo sandbox: %s must name an audited clean image by sha256 image ID", IMTrustedImageEnv)
	}
	effective.DockerImage = image
	effective.TemplateFromSnapshot = false
	effective.EnvVars = nil
	effective.DesktopEnabled = false
	effective.DockerNetworkMode = "none"
	disabled := false
	effective.Network = RemoteNetworkPolicy{AllowInternetAccess: &disabled, AllowPublicTraffic: &disabled}
	if effective.DockerCPULimit <= 0 || effective.DockerCPULimit > IMMaxCPU {
		effective.DockerCPULimit = IMMaxCPU
	}
	if effective.DockerMemoryBytes <= 0 || effective.DockerMemoryBytes > IMMaxMemoryBytes {
		effective.DockerMemoryBytes = IMMaxMemoryBytes
	}
	effective.DockerWorkspaceTmpfsBytes = EffectiveIMWorkspaceTmpfsBytes(
		effective.DockerWorkspaceTmpfsBytes,
		effective.DockerMemoryBytes,
	)
	if effective.DockerPidsLimit <= 0 || effective.DockerPidsLimit > IMMaxPIDs {
		effective.DockerPidsLimit = IMMaxPIDs
	}
	// ResolveEffectiveConfig inherits the generic 60s default when a
	// tenant omits timeout_sec. Preserve an explicitly configured 60s.
	if effective.DefaultTimeout <= 0 || (tenant.DefaultTimeoutSec <= 0 && effective.DefaultTimeout == DefaultTimeout) {
		effective.DefaultTimeout = IMDefaultCommandTime
	} else if effective.DefaultTimeout > IMMaxCommandTime {
		effective.DefaultTimeout = IMMaxCommandTime
	}
	return nil
}

type imSkillStagingKey struct{}

// WithIMSkillStaging marks writes made by the trusted approved-bundle loader.
// It does not confer permission and cannot be populated by tool arguments.
func WithIMSkillStaging(ctx context.Context) context.Context {
	return context.WithValue(ctx, imSkillStagingKey{}, true)
}

// IsIMSkillStaging reports whether the context marks trusted Skill staging.
func IsIMSkillStaging(ctx context.Context) bool {
	ok, _ := ctx.Value(imSkillStagingKey{}).(bool)
	return ok
}
