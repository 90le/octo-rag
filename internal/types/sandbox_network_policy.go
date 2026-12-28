// Sandbox network policy stored on a tenant sandbox config.
//
// One sandbox config carries one network policy, applied to every sandbox
// created from it — chat sessions, skill installs and connectivity probes
// alike. The provider-facing translation lives in internal/sandbox; this file
// is only the stored shape, its secret handling, and its validation.

package types

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// SandboxNetworkPolicy is the admin-facing network policy for one sandbox
// config. DenyEgressByDefault is phrased so the zero value IS the intended
// default (outbound open). Inbound is not a switch: it is always
// credential-required. AllowPublicInbound stays on the wire so old payloads
// still decode, then is cleared on save and ignored at resolve.
type SandboxNetworkPolicy struct {
	// DenyEgressByDefault installs a 0.0.0.0/0 deny-all, after which only
	// AllowOut (and L7 rule targets) can reach the network. false allows
	// public egress, which is what skill installs need.
	DenyEgressByDefault bool `json:"deny_egress_by_default,omitempty"`

	// AllowPublicInbound is accepted on the wire for old payloads and then
	// cleared. Inbound is always credential-required; a true value has no
	// runtime effect.
	AllowPublicInbound bool `json:"allow_public_inbound,omitempty"`

	// AllowOut accepts IPv4, IPv4 CIDR, a DNS name, or a single-label
	// wildcard such as "*.example.com". Domain entries are only meaningful
	// together with a deny-all; see ValidateSandboxNetworkPolicy.
	AllowOut []string `json:"allow_out,omitempty"`

	// DenyOut accepts IPv4 and IPv4 CIDR only. Neither provider can deny a
	// domain: denial is a pure longest-prefix match on the destination IP.
	DenyOut []string `json:"deny_out,omitempty"`
}

// Clone returns a deep copy of the sandbox network policy.
func (p *SandboxNetworkPolicy) Clone() *SandboxNetworkPolicy {
	if p == nil {
		return nil
	}
	out := *p
	out.AllowOut = append([]string(nil), p.AllowOut...)
	out.DenyOut = append([]string(nil), p.DenyOut...)

	return &out
}

const DenyAllIPv4 = "0.0.0.0/0"

// ValidateSandboxNetworkPolicy rejects a policy the provider would refuse, or
// would silently accept without doing what the admin meant. Errors are plain
// values; the service layer wraps them as bad-request responses.
func ValidateSandboxNetworkPolicy(cfg *TenantSandboxConfig) error {
	if cfg == nil || cfg.Network == nil {
		return nil
	}
	p := cfg.Network
	backend := strings.TrimSpace(strings.ToLower(cfg.SandboxType))

	if backend == "docker" && (len(p.AllowOut) > 0 || len(p.DenyOut) > 0) {
		return errors.New(
			"docker 后端只能整体开关出网，无法按 IP、域名或 HTTP 规则放行；" +
				"请清空放行/拒绝列表")
	}

	allowKeys := make(map[string]string, len(p.AllowOut))
	hasDomainAllow := false
	for _, target := range p.AllowOut {
		kind, key, err := classifyNetworkTarget(target, true)
		if err != nil {
			return fmt.Errorf("allow_out %q: %w", target, err)
		}
		if prior, seen := allowKeys[key]; seen {
			return fmt.Errorf("allow_out 中 %q 与 %q 是同一个目标，请只保留一条", prior, target)
		}
		allowKeys[key] = target
		if kind == targetDomain {
			hasDomainAllow = true
		}
	}

	denyKeys := make(map[string]string, len(p.DenyOut))
	deniesEverything := p.DenyEgressByDefault
	for _, target := range p.DenyOut {
		kind, key, err := classifyNetworkTarget(target, false)
		if err != nil {
			return fmt.Errorf("deny_out %q: %w", target, err)
		}
		if kind == targetDomain {
			return fmt.Errorf(
				"deny_out 不支持域名（%q）：拒绝判定只按目的 IP 匹配。"+
					"如需只放行少数域名，请启用「默认拒绝」并把它们写进 allow_out", target)
		}
		if prior, seen := denyKeys[key]; seen {
			return fmt.Errorf("deny_out 中 %q 与 %q 是同一个目标，请只保留一条", prior, target)
		}
		denyKeys[key] = target
		if key == DenyAllIPv4 {
			deniesEverything = true
		}
	}

	if hasDomainAllow && !deniesEverything {
		return errors.New(
			"allow_out 里有域名时必须同时兜底拒绝其余流量：" +
				"启用「默认拒绝」，或在 deny_out 中加入 0.0.0.0/0。" +
				"否则未经 DNS 学习的目的 IP 仍会默认放行，白名单形同虚设")
	}

	return nil
}

// DenyOutCoversAllIPv4 reports whether a deny list blocks every IPv4
// destination. That is the second of the two ways an admin can express the
// deny-all fallback — the first being DenyEgressByDefault — and
// ValidateSandboxNetworkPolicy treats them as equivalent, so every consumer
// that asks "does this policy deny by default?" has to accept both or it will
// misjudge a config the admin was allowed to save.
//
// It normalises through classifyNetworkTarget rather than comparing strings so
// it cannot disagree with the validator about which entries count: any /0
// collapses onto 0.0.0.0/0, and surrounding whitespace is ignored. Entries the
// validator would reject are skipped here; rejecting them is its job.
func DenyOutCoversAllIPv4(denyOut []string) bool {
	for _, target := range denyOut {
		kind, key, err := classifyNetworkTarget(target, false)
		if err != nil || kind != targetIP {
			continue
		}
		if key == DenyAllIPv4 {
			return true
		}
	}
	return false
}

// CanonicalizeDenyOut rewrites any IPv4 /0 onto DenyAllIPv4 so providers that
// string-match 0.0.0.0/0 see the same deny-all the
// validator accepted. Other entries are copied as typed. Nil input stays nil.
func CanonicalizeDenyOut(denyOut []string) []string {
	if denyOut == nil {
		return nil
	}
	out := make([]string, 0, len(denyOut))
	for _, target := range denyOut {
		kind, key, err := classifyNetworkTarget(target, false)
		if err == nil && kind == targetIP && key == DenyAllIPv4 {
			out = append(out, DenyAllIPv4)
			continue
		}
		out = append(out, target)
	}
	return out
}

type networkTargetKind int

const (
	targetIP networkTargetKind = iota
	targetDomain
)

// classifyNetworkTarget normalises one allow/deny entry and reports whether it
// is an address or a domain. key is the normalised form both providers dedupe
// on: a bare IPv4 collapses onto its /32, a domain is lowercased with the
// trailing dot removed.
func classifyNetworkTarget(
	target string,
	allowWildcard bool,
) (kind networkTargetKind, key string, err error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return 0, "", errors.New("不能为空")
	}
	if strings.ContainsAny(trimmed, " \t") {
		return 0, "", errors.New("不能包含空格")
	}
	if ip := net.ParseIP(trimmed); ip != nil {
		if ip.To4() == nil {
			return 0, "", errors.New("暂不支持 IPv6")
		}
		return targetIP, ip.String() + "/32", nil
	}
	if _, network, cidrErr := net.ParseCIDR(trimmed); cidrErr == nil {
		if network.IP.To4() == nil {
			return 0, "", errors.New("暂不支持 IPv6 CIDR")
		}
		return targetIP, network.String(), nil
	}
	return classifyDomainTarget(trimmed, allowWildcard)
}

func classifyDomainTarget(
	trimmed string,
	allowWildcard bool,
) (networkTargetKind, string, error) {
	domain := strings.ToLower(strings.TrimSuffix(trimmed, "."))
	if strings.Contains(domain, ":") {
		return 0, "", errors.New("不能带端口")
	}
	wildcard := false
	if strings.HasPrefix(domain, "*.") {
		if !allowWildcard {
			return 0, "", errors.New("此处不支持通配域名")
		}
		wildcard = true
		domain = strings.TrimPrefix(domain, "*.")
	}
	if strings.Trim(domain, "0123456789.") == "" {
		return 0, "", errors.New("不是合法 IPv4 地址")
	}
	if domain == "" || strings.Contains(domain, "*") {
		return 0, "", errors.New("通配符只能是单层前缀，例如 *.example.com")
	}
	if strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") ||
		strings.Contains(domain, "..") {
		return 0, "", errors.New("不是合法域名")
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return 0, "", errors.New("不是合法域名")
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return 0, "", errors.New("不是合法域名")
		}
		for _, r := range label {
			isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
			if !isAlnum && r != '-' {
				return 0, "", errors.New("不是合法域名")
			}
		}
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return 0, "", errors.New("不是合法域名")
		}
	}
	key := domain
	if wildcard {
		key = "*." + domain
	}
	return targetDomain, key, nil
}
