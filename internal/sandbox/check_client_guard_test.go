package sandbox

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRetiredBackendsCannotBeSelectedOrProbed(t *testing.T) {
	for _, name := range []string{"cube", "e2b", "desktop"} {
		t.Run(name, func(t *testing.T) {
			require.False(t, IsNamedSandboxBackendType(name))
			_, err := ParseSandboxType(name)
			require.ErrorIs(t, err, ErrUnsupportedSandboxType)
			cfg := &Config{Type: SandboxType(name)}
			require.Error(t, ValidateConfig(cfg))
			_, err = NewRemoteClientForCheck(cfg)
			require.Error(t, err)
			_, err = ResolveEffectiveConfig(&types.TenantSandboxConfig{SandboxType: name}, &Config{Type: SandboxTypeDocker})
			require.ErrorIs(t, err, ErrUnsupportedSandboxType)
			_, err = NewManagerFromType(name, "")
			require.Error(t, err)
		})
	}
}
