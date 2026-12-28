package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The zero value must mean "egress open, inbound closed", which is what lets a
// config with no network block behave identically to one saved with defaults.
func TestSandboxNetworkPolicyZeroValueIsTheDefault(t *testing.T) {
	var p SandboxNetworkPolicy

	require.False(t, p.DenyEgressByDefault, "egress must default to allowed")
	require.False(t, p.AllowPublicInbound, "inbound must default to closed")

	encoded, err := json.Marshal(&p)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(encoded),
		"a default policy must serialize empty so it is indistinguishable from nil")
}

func TestValidateSandboxNetworkPolicyAcceptsDefaults(t *testing.T) {
	require.NoError(t, ValidateSandboxNetworkPolicy(nil))
	require.NoError(t, ValidateSandboxNetworkPolicy(&TenantSandboxConfig{SandboxType: "disabled"}))
	require.NoError(t, ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network:     &SandboxNetworkPolicy{},
	}))
}

func TestValidateSandboxNetworkPolicyDomainAllowNeedsDenyAll(t *testing.T) {
	// A domain allow-list without a deny-all is misleading rather than strict:
	// destinations the sandbox never resolved through DNS stay reachable.
	err := ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network:     &SandboxNetworkPolicy{AllowOut: []string{"api.example.com"}},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "0.0.0.0/0")

	// Either of the two ways to express deny-all is enough.
	require.NoError(t, ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network: &SandboxNetworkPolicy{
			DenyEgressByDefault: true,
			AllowOut:            []string{"api.example.com"},
		},
	}))
	require.NoError(t, ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network: &SandboxNetworkPolicy{
			AllowOut: []string{"api.example.com"},
			DenyOut:  []string{"0.0.0.0/0"},
		},
	}))
	// IP-only allow lists never need the fallback.
	require.NoError(t, ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network:     &SandboxNetworkPolicy{AllowOut: []string{"1.1.1.1", "203.0.113.0/24"}},
	}))
}

// DenyOutCoversAllIPv4 exists so every consumer of the policy agrees with the
// validator about what "deny all" looks like. It must therefore use the same
// normalisation the validator does, not a string compare: net.ParseCIDR
// collapses any /0 onto 0.0.0.0/0, and the validator trims whitespace.
func TestDenyOutCoversAllIPv4MatchesValidatorNormalisation(t *testing.T) {
	require.True(t, DenyOutCoversAllIPv4([]string{"0.0.0.0/0"}))
	require.True(t, DenyOutCoversAllIPv4([]string{"  0.0.0.0/0  "}))
	require.True(t, DenyOutCoversAllIPv4([]string{"1.2.3.4/0"}))
	require.True(t, DenyOutCoversAllIPv4([]string{"10.0.0.0/8", "0.0.0.0/0"}))

	require.False(t, DenyOutCoversAllIPv4(nil))
	require.False(t, DenyOutCoversAllIPv4([]string{}))
	require.False(t, DenyOutCoversAllIPv4([]string{"10.0.0.0/8"}))
	require.False(t, DenyOutCoversAllIPv4([]string{"0.0.0.0/32"}))
	require.False(t, DenyOutCoversAllIPv4([]string{"0.0.0.0"}))
	// Unparseable entries are the validator's problem, not this predicate's.
	require.False(t, DenyOutCoversAllIPv4([]string{"not a cidr"}))

	require.Equal(t, []string{DenyAllIPv4}, CanonicalizeDenyOut([]string{"1.2.3.4/0"}))
	require.Equal(t, []string{DenyAllIPv4}, CanonicalizeDenyOut([]string{"  0.0.0.0/0  "}))
	require.Equal(t, []string{"10.0.0.0/8", DenyAllIPv4}, CanonicalizeDenyOut([]string{"10.0.0.0/8", "1.2.3.4/0"}))
	require.Nil(t, CanonicalizeDenyOut(nil))

	// The two spellings the validator accepts must agree with the predicate.
	for _, policy := range []*SandboxNetworkPolicy{
		{AllowOut: []string{"api.example.com"}, DenyOut: []string{"0.0.0.0/0"}},
		{AllowOut: []string{"api.example.com"}, DenyOut: []string{"1.2.3.4/0"}},
	} {
		require.NoError(t, ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
			SandboxType: "disabled",
			Network:     policy,
		}))
		require.True(t, DenyOutCoversAllIPv4(policy.DenyOut))
	}
}

func TestValidateSandboxNetworkPolicyRejectsDomainInDenyOut(t *testing.T) {
	err := ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network:     &SandboxNetworkPolicy{DenyOut: []string{"api.example.com"}},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "deny_out")
}

func TestValidateSandboxNetworkPolicyRejectsBadTargets(t *testing.T) {
	for _, target := range []string{
		"*", ".example.com", "*.*.example.com",
		"api.*.example.com", "example.com:443", "999.999.999.999", "*.999.999", "",
	} {
		err := ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
			SandboxType: "disabled",
			Network: &SandboxNetworkPolicy{
				DenyEgressByDefault: true,
				AllowOut:            []string{target},
			},
		})
		require.Error(t, err, "target %q must be rejected", target)
	}
}

func TestValidateSandboxNetworkPolicyDockerRejectsFineGrained(t *testing.T) {
	err := ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "docker",
		Network:     &SandboxNetworkPolicy{AllowOut: []string{"1.1.1.1"}},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "docker")

	// The overall switches remain meaningful for Docker.
	require.NoError(t, ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "docker",
		Network:     &SandboxNetworkPolicy{DenyEgressByDefault: true},
	}))
}

func TestValidateSandboxNetworkPolicyRejectsDuplicateTargets(t *testing.T) {
	// The validator normalises map keys, so these two are one entry; accepting both
	// would let an admin believe they configured two.
	err := ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network: &SandboxNetworkPolicy{
			AllowOut: []string{"198.51.100.1", "198.51.100.1/32"},
		},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "198.51.100.1")

	err = ValidateSandboxNetworkPolicy(&TenantSandboxConfig{
		SandboxType: "disabled",
		Network: &SandboxNetworkPolicy{
			DenyEgressByDefault: true,
			AllowOut:            []string{"API.Example.com.", "api.example.com"},
		},
	})
	require.Error(t, err)
}
