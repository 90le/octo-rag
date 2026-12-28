package im

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// OctoTeamPolicy holds only public administrator settings. Session identity,
// billing visibility and access to tools or other scopes are never configurable
// here. Mode "off" is explicit, even when the bound agent has a required team.
type OctoTeamPolicy struct {
	Mode                 string   `json:"mode"`
	MaxConcurrency       int      `json:"max_concurrency"`
	TimeoutSeconds       int      `json:"timeout_seconds"`
	ExternalMaxBatch     int      `json:"external_max_batch,omitempty"`
	ExternalMaxTurnCalls int      `json:"external_max_turn_calls,omitempty"`
	PolicyVersion        int      `json:"policy_version,omitempty"`
	PolicyExplicit       []string `json:"policy_explicit,omitempty"`
	ProgressCard         bool     `json:"progress_card"`
	ShowNames            bool     `json:"show_names"`
	ShowTools            bool     `json:"show_tools"`
	AllowAdminStop       bool     `json:"allow_admin_stop"`
	AllowDMExternalRelay bool     `json:"allow_dm_external_relay,omitempty"`
	// Derived per-field sources for an in-memory effective policy. Never
	// serialized into channel credentials or the public admin response.
	PolicySources map[string]string `json:"-"`
}

// AllowsDMExternalRelay requires both channel collaboration and explicit opt-in.
func (p OctoTeamPolicy) AllowsDMExternalRelay() bool {
	return p.Mode != types.CollaborationModeOff && p.AllowDMExternalRelay
}

// DefaultOctoTeamPolicy supplies the settings for an unconfigured channel.
func DefaultOctoTeamPolicy() OctoTeamPolicy {
	return OctoTeamPolicy{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 0,
		PolicyVersion: types.CollaborationPolicyVersion,
		ProgressCard:  true, ShowNames: true, ShowTools: true, AllowAdminStop: true,
	}
}

// legacyOctoTeamPolicy is the pre-v1.4 implicit default. It is returned when
// an existing channel has no stored collaboration policy so omission never
// becomes a silent widening from 600 seconds to unlimited.
func legacyOctoTeamPolicy() OctoTeamPolicy {
	return OctoTeamPolicy{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4,
		TimeoutSeconds: types.CollaborationLegacyTimeoutSeconds,
		ProgressCard:   true, ShowNames: true, ShowTools: true, AllowAdminStop: true,
	}
}

func disabledOctoTeamPolicy() OctoTeamPolicy {
	return OctoTeamPolicy{
		Mode: types.CollaborationModeOff, MaxConcurrency: 4,
		PolicyVersion: types.CollaborationPolicyVersion,
	}
}

var errOctoTeamPolicy = errors.New("invalid Octo collaboration settings")

// ReadOctoTeamPolicy defaults only absent fields. A malformed stored policy
// disables delegation and public progress without blocking ordinary replies.
func ReadOctoTeamPolicy(config map[string]any) (OctoTeamPolicy, error) {
	return readOctoTeamPolicy(config, true)
}

func readOctoTeamPolicy(config map[string]any, allowMissing bool) (OctoTeamPolicy, error) {
	if config == nil {
		if allowMissing {
			return DefaultOctoTeamPolicy(), nil
		}
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	raw, ok := config["collaboration"]
	if !ok {
		if allowMissing {
			return DefaultOctoTeamPolicy(), nil
		}
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	fields, ok := raw.(map[string]any)
	if !ok || fields == nil {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	version := 0
	if value, present := fields["policy_version"]; present {
		n, ok := policyInteger(value)
		if !ok || n < 0 || n > types.CollaborationPolicyVersion {
			return disabledOctoTeamPolicy(), errOctoTeamPolicy
		}
		version = n
	}
	p := legacyOctoTeamPolicy()
	if version >= types.CollaborationPolicyVersion {
		p = DefaultOctoTeamPolicy()
	}
	for key, value := range fields {
		// json.Unmarshal accepts null and case-insensitive keys by default.
		// Neither should silently override an administrator's explicit choice.
		switch key {
		case "mode", "max_concurrency", "timeout_seconds", "external_max_batch", "external_max_turn_calls",
			"policy_version", "policy_explicit", "progress_card", "show_names", "show_tools", "allow_admin_stop", "allow_dm_external_relay":
			if value == nil {
				return disabledOctoTeamPolicy(), errOctoTeamPolicy
			}
		default:
			return disabledOctoTeamPolicy(), errOctoTeamPolicy
		}
	}
	data, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(data, &p) != nil {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	if p.PolicyVersion < types.CollaborationPolicyVersion && p.TimeoutSeconds == 0 &&
		p.Mode != types.CollaborationModeOff {
		p.TimeoutSeconds = types.CollaborationLegacyTimeoutSeconds
	}
	if !validOctoTeamPolicy(p) {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	if p.PolicyVersion < types.CollaborationPolicyVersion && p.Mode == types.CollaborationModeOff {
		p.TimeoutSeconds = 0
	}
	return p, nil
}

func validOctoTeamPolicy(p OctoTeamPolicy) bool {
	if p.PolicyVersion < 0 || p.PolicyVersion > types.CollaborationPolicyVersion {
		return false
	}
	seenExplicit := make(map[string]bool, len(p.PolicyExplicit))
	for _, field := range p.PolicyExplicit {
		// An Octo channel owns execution limits only. Quota fields belong to
		// the agent/turn policy and cannot be persisted through channel edits.
		switch field {
		case types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
			types.CollaborationFieldTimeoutSeconds,
			types.CollaborationFieldExternalMaxBatch, types.CollaborationFieldExternalMaxTurnCalls:
		default:
			return false
		}
		if seenExplicit[field] {
			return false
		}
		seenExplicit[field] = true
	}
	if p.PolicyVersion < types.CollaborationPolicyVersion && p.TimeoutSeconds == 0 &&
		p.Mode != types.CollaborationModeOff {
		// The old API could not express an explicit unlimited timeout.
		return false
	}
	configured := types.CollaborationConfig{
		Mode: p.Mode, MaxConcurrency: p.MaxConcurrency, TimeoutSeconds: p.TimeoutSeconds,
		ExternalMaxBatch: p.ExternalMaxBatch, ExternalMaxTurnCalls: p.ExternalMaxTurnCalls,
		PolicyVersion: p.PolicyVersion, PolicyExplicit: p.PolicyExplicit,
	}
	return p.Mode != "" && p.MaxConcurrency != 0 && configured.Validate() == nil
}

// CollaborationConfig projects the public channel policy into the common
// policy resolver without exposing channel-only presentation switches.
func (p OctoTeamPolicy) CollaborationConfig() *types.CollaborationConfig {
	return &types.CollaborationConfig{
		Mode: p.Mode, MaxConcurrency: p.MaxConcurrency, TimeoutSeconds: p.TimeoutSeconds,
		ExternalMaxBatch: p.ExternalMaxBatch, ExternalMaxTurnCalls: p.ExternalMaxTurnCalls,
		PolicyVersion: p.PolicyVersion, PolicyExplicit: append([]string(nil), p.PolicyExplicit...),
	}
}

// ExternalPolicyLimits resolves the effective clamped (ExternalMaxBatch,
// ExternalMaxTurnCalls) for a channel, agent policy, and max iterations.
func ExternalPolicyLimits(channel *IMChannel, agent *types.CollaborationConfig, maxIterations int) (maxBatch, maxTurnCalls int) {
	policy, _ := resolveOctoAgentPolicy(channel, agent)
	maxBatch = types.NormalizeExternalMaxBatch(policy.ExternalMaxBatch)
	maxTurnCalls = types.NormalizeExternalMaxTurnCalls(policy.ExternalMaxTurnCalls, maxIterations)
	return maxBatch, maxTurnCalls
}

// AddExplicit records an intentionally set channel policy field once.
func (p *OctoTeamPolicy) AddExplicit(fields ...string) {
	if p == nil {
		return
	}
	for _, field := range fields {
		if !types.ValidCollaborationPolicyField(field) {
			continue
		}
		found := false
		for _, existing := range p.PolicyExplicit {
			if existing == field {
				found = true
				break
			}
		}
		if !found {
			p.PolicyExplicit = append(p.PolicyExplicit, field)
		}
	}
}

func equalOctoTeamPolicy(a, b OctoTeamPolicy) bool {
	a.PolicySources, b.PolicySources = nil, nil
	return reflect.DeepEqual(a, b)
}

// OctoTeamPolicyFor reads the current authorized channel, never message metadata.
func OctoTeamPolicyFor(channel *IMChannel) OctoTeamPolicy {
	if channel == nil || !channel.isOcto() || IsEmptyOrNullCredentials(channel.Credentials) {
		return disabledOctoTeamPolicy()
	}
	cfg, err := ParseCredentials(channel.Credentials)
	if err != nil {
		return disabledOctoTeamPolicy()
	}
	policy, _ := ReadOctoTeamPolicy(cfg)
	return policy
}

// PrepareOctoTeamSave keeps older editors from re-enabling disabled features
// when they replace the credential object without knowing about collaboration.
// Only a collaboration-only patch retains all other credentials. Full Octo
// edits keep their existing replacement and private-preview semantics.
func PrepareOctoTeamSave(current, next *IMChannel) error {
	if next == nil || !next.isOcto() {
		return nil
	}
	cfg, err := decodeCredentialsObject(next.Credentials)
	if err != nil || cfg == nil {
		return errOctoTeamPolicy
	}
	policy := DefaultOctoTeamPolicy()
	raw, patch := cfg["collaboration"]
	if current != nil {
		previous, err := decodeCredentialsObject(current.Credentials)
		if err != nil || previous == nil {
			return errOctoTeamPolicy
		}
		policy, err = readOctoTeamPolicy(previous, true)
		if err != nil && !patch {
			return errOctoTeamPolicy
		}
		if bytes.Equal(current.Credentials, next.Credentials) {
			return err
		}
		if !patch {
			if _, stored := previous["collaboration"]; !stored {
				return nil
			}
			cfg["collaboration"] = policy
			encoded, err := json.Marshal(cfg)
			if err != nil {
				return errOctoTeamPolicy
			}
			next.Credentials = Credentials(encoded)
			return nil
		} else if len(cfg) == 1 {
			previous["collaboration"] = cfg["collaboration"]
			cfg = previous
		}
	} else if !patch {
		// Materialize the v1.4 default on new channels so an absent key can
		// keep representing a legacy row.
		policy = DefaultOctoTeamPolicy()
		cfg["collaboration"] = policy
		encoded, err := json.Marshal(cfg)
		if err != nil {
			return errOctoTeamPolicy
		}
		next.Credentials = Credentials(encoded)
		return nil
	}
	policy, err = applyOctoTeamPatch(policy, raw, current != nil)
	if err != nil {
		return err
	}
	cfg["collaboration"] = policy
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return errOctoTeamPolicy
	}
	next.Credentials = Credentials(encoded)
	return nil
}

// PreviewOctoTeamPolicy computes the collaboration policy that a
// collaboration-only channel patch would persist, without writing anything.
// It wraps the exact patch through PrepareOctoTeamSave so preview and save
// agree field for field: omitted fields keep stored concurrency/timeout,
// legacy upgrades keep 600s, and fields Octo cannot store (quotas, members)
// are rejected instead of being silently accepted by the preview.
func PreviewOctoTeamPolicy(current *IMChannel, patch json.RawMessage) (OctoTeamPolicy, error) {
	trimmed := bytes.TrimSpace(patch)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return OctoTeamPolicy{}, errOctoTeamPolicy
	}
	credentials := make([]byte, 0, len(trimmed)+20)
	credentials = append(credentials, `{"collaboration":`...)
	credentials = append(credentials, trimmed...)
	credentials = append(credentials, '}')
	next := &IMChannel{Platform: string(platformOcto), Credentials: Credentials(credentials)}
	if err := PrepareOctoTeamSave(current, next); err != nil {
		return OctoTeamPolicy{}, err
	}
	cfg, err := decodeCredentialsObject(next.Credentials)
	if err != nil {
		return OctoTeamPolicy{}, errOctoTeamPolicy
	}
	return readOctoTeamPolicy(cfg, true)
}

func applyOctoTeamPatch(policy OctoTeamPolicy, raw any, existing bool) (OctoTeamPolicy, error) {
	fields, ok := raw.(map[string]any)
	if !ok || fields == nil {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	wasLegacy := policy.PolicyVersion < types.CollaborationPolicyVersion
	newVersion := false
	if value, present := fields["policy_version"]; present {
		n, ok := policyInteger(value)
		if !ok || n < 0 || n > types.CollaborationPolicyVersion {
			return disabledOctoTeamPolicy(), errOctoTeamPolicy
		}
		if n >= types.CollaborationPolicyVersion {
			newVersion = true
		}
		// A legacy client cannot downgrade a saved v1.4 policy.
		if !existing || policy.PolicyVersion >= types.CollaborationPolicyVersion || n >= types.CollaborationPolicyVersion {
			policy.PolicyVersion = n
		}
	}
	if newVersion && policy.PolicyVersion < types.CollaborationPolicyVersion {
		policy.PolicyVersion = types.CollaborationPolicyVersion
	}
	if !existing && !newVersion {
		// New channels created by an older client retain the former 600s
		// default until an administrator confirms a v1.4 policy.
		policy = legacyOctoTeamPolicy()
	}
	for key, value := range fields {
		switch key {
		case "mode", "max_concurrency", "timeout_seconds", "external_max_batch", "external_max_turn_calls",
			"policy_version", "policy_explicit", "progress_card", "show_names", "show_tools", "allow_admin_stop", "allow_dm_external_relay":
			if value == nil {
				return disabledOctoTeamPolicy(), errOctoTeamPolicy
			}
		default:
			return disabledOctoTeamPolicy(), errOctoTeamPolicy
		}
	}
	data, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(data, &policy) != nil {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	if policy.PolicyVersion >= types.CollaborationPolicyVersion {
		for _, field := range []string{
			types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
			types.CollaborationFieldTimeoutSeconds,
			types.CollaborationFieldExternalMaxBatch, types.CollaborationFieldExternalMaxTurnCalls,
		} {
			if _, present := fields[field]; present {
				policy.AddExplicit(field)
			}
		}
		if existing && wasLegacy {
			if _, present := fields["timeout_seconds"]; !present && policy.TimeoutSeconds > 0 {
				// Upgrading a legacy policy preserves its effective 600s as a
				// confirmed value instead of turning it into unlimited.
				policy.AddExplicit(types.CollaborationFieldTimeoutSeconds)
			}
		}
	}
	if policy.PolicyVersion < types.CollaborationPolicyVersion && policy.TimeoutSeconds == 0 &&
		policy.Mode != types.CollaborationModeOff {
		policy.TimeoutSeconds = types.CollaborationLegacyTimeoutSeconds
	}
	if !validOctoTeamPolicy(policy) {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	return policy, nil
}

func policyInteger(value any) (int, bool) {
	switch n := value.(type) {
	case json.Number:
		parsed, err := strconv.Atoi(string(n))
		return parsed, err == nil
	case float64:
		return int(n), n == float64(int(n))
	case int:
		return n, true
	case int64:
		return int(n), int64(int(n)) == n
	default:
		return 0, false
	}
}

// The database retires IM sessions when stored account_id or bot_uid changes.
// Re-encrypting either value with a fresh nonce would look like an identity
// change. Use Credentials.Value to keep strings encrypted. Patch only the
// team when possible and preserve both identity values on mixed editor saves.
func octoTeamCredentialsUpdate(dialect string, current, next Credentials) (any, error) {
	old, err := decodeCredentialsObject(current)
	if err != nil {
		return nil, errOctoTeamPolicy
	}
	cfg, err := decodeCredentialsObject(next)
	if err != nil {
		return nil, errOctoTeamPolicy
	}
	team, present := cfg["collaboration"]
	delete(old, "collaboration")
	delete(cfg, "collaboration")
	if !present {
		return next, nil
	}
	if !reflect.DeepEqual(old, cfg) {
		for _, key := range []string{"account_id", "bot_uid"} {
			if GetString(old, key) == "" || GetString(old, key) != GetString(cfg, key) {
				return next, nil
			}
		}
		// A mixed save still replaces all the other settings, including keys
		// deliberately removed by the editor. Retain only unchanged identities.
		switch dialect {
		case "postgres":
			return gorm.Expr(`CAST(? AS jsonb) || jsonb_build_object(
				'account_id', credentials->'account_id', 'bot_uid', credentials->'bot_uid')`, next), nil
		case "sqlite":
			return gorm.Expr(`json_set(CAST(? AS TEXT),
				'$.account_id', json_extract(CAST(credentials AS TEXT), '$.account_id'),
				'$.bot_uid', json_extract(CAST(credentials AS TEXT), '$.bot_uid'))`, next), nil
		default:
			return next, nil
		}
	}
	raw, err := json.Marshal(team)
	if err != nil {
		return nil, errOctoTeamPolicy
	}
	switch dialect {
	case "postgres":
		return gorm.Expr("jsonb_set(credentials, '{collaboration}', CAST(? AS jsonb))", Credentials(raw)), nil
	case "sqlite":
		return gorm.Expr("json_set(CAST(credentials AS TEXT), '$.collaboration', json(CAST(? AS TEXT)))", Credentials(raw)), nil
	default:
		return next, nil
	}
}
