package types

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Collaboration modes and resource limits apply to Web and channel turns.
const (
	CollaborationModeAuto          = "auto"
	CollaborationModeRequired      = "required"
	CollaborationModeOff           = "off"
	MaxCollaborationConcurrency    = 4
	MaxCollaborationMembers        = 16
	MinCollaborationTimeoutSeconds = 10
	MaxCollaborationTimeoutSeconds = 3600
	// CollaborationPolicyVersion marks policies saved under v1.4 semantics,
	// where timeout_seconds=0 explicitly means unlimited. Version 0 keeps the
	// legacy interpretation so existing rows never widen silently.
	CollaborationPolicyVersion        = 1
	CollaborationLegacyTimeoutSeconds = 600
	CollaborationExternalWaitSeconds  = 600
	CollaborationWebLegacyConcurrency = 3
	MinExternalMaxBatch               = 1
	DefaultExternalMaxBatch           = 3
	MaxExternalMaxBatch               = 8
	MinExternalMaxTurnCalls           = 1
	DefaultExternalMaxTurnCalls       = 16
	MaxExternalMaxTurnCalls           = 32
)

// CollaborationConfig is a requested policy. It never grants access to a resource
// or identifies the caller. A zero timeout or resource limit means no explicit
// ceiling; zero concurrency falls back to the server group default.
type CollaborationConfig struct {
	CostLimitMicros int64  `json:"cost_limit_micros,omitempty" yaml:"cost_limit_micros,omitempty"`
	CostCurrency    string `json:"cost_currency,omitempty" yaml:"cost_currency,omitempty"`
	ModelCallLimit  int    `json:"model_call_limit,omitempty" yaml:"model_call_limit,omitempty"`
	TokenLimit      int64  `json:"token_limit,omitempty" yaml:"token_limit,omitempty"`
	// PolicyVersion 0 preserves a pre-v1.4 row; version 1 accepts an explicit
	// zero as unlimited. PolicyExplicit records only fields intentionally set
	// by the editor, so an omitted field can keep the stored value.
	PolicyVersion  int      `json:"policy_version,omitempty" yaml:"policy_version,omitempty"`
	PolicyExplicit []string `json:"policy_explicit,omitempty" yaml:"policy_explicit,omitempty"`
	// Derived at the authenticated merge boundary, never trusted from the caller.
	PolicyOrigin         string                `json:"-" yaml:"-"`
	PolicySources        map[string]string     `json:"-" yaml:"-"`
	Mode                 string                `json:"mode" yaml:"mode"`
	MaxConcurrency       int                   `json:"max_concurrency,omitempty" yaml:"max_concurrency,omitempty"`
	TimeoutSeconds       int                   `json:"timeout_seconds,omitempty" yaml:"timeout_seconds,omitempty"`
	ExternalMaxBatch     int                   `json:"external_max_batch,omitempty" yaml:"external_max_batch,omitempty"`
	ExternalMaxTurnCalls int                   `json:"external_max_turn_calls,omitempty" yaml:"external_max_turn_calls,omitempty"`
	Members              []CollaborationMember `json:"members" yaml:"members"`
}

// NormalizeExternalMaxBatch returns ExternalMaxBatch normalized to 1..8,
// defaulting 0 to DefaultExternalMaxBatch (3).
func NormalizeExternalMaxBatch(v int) int {
	if v == 0 {
		return DefaultExternalMaxBatch
	}
	if v < MinExternalMaxBatch {
		return MinExternalMaxBatch
	}
	if v > MaxExternalMaxBatch {
		return MaxExternalMaxBatch
	}
	return v
}

// NormalizeExternalMaxTurnCalls returns ExternalMaxTurnCalls normalized to 1..32,
// defaulting 0 to DefaultExternalMaxTurnCalls (16), and bounded by max(1, maxIterations-1)
// when maxIterations > 1.
func NormalizeExternalMaxTurnCalls(v, maxIterations int) int {
	if v == 0 {
		v = DefaultExternalMaxTurnCalls
	} else if v < MinExternalMaxTurnCalls {
		v = MinExternalMaxTurnCalls
	} else if v > MaxExternalMaxTurnCalls {
		v = MaxExternalMaxTurnCalls
	}
	if maxIterations > 1 {
		limit := max(1, maxIterations-1)
		if v > limit {
			v = limit
		}
	}
	return v
}

// CollaborationMember describes a named role. An absent resource list inherits
// the permitted scope. An explicit empty list must survive serialization.
type CollaborationMember struct {
	Name             string                `json:"name" yaml:"name"`
	Role             string                `json:"role,omitempty" yaml:"role,omitempty"`
	AgentID          string                `json:"agent_id,omitempty" yaml:"agent_id,omitempty"`
	ModelID          string                `json:"model_id,omitempty" yaml:"model_id,omitempty"`
	Lightweight      bool                  `json:"lightweight,omitempty" yaml:"lightweight,omitempty"`
	SkillNames       []string              `json:"skill_names" yaml:"skill_names"`
	KnowledgeBaseIDs []string              `json:"knowledge_base_ids" yaml:"knowledge_base_ids"`
	Pricing          *CollaborationPricing `json:"pricing,omitempty" yaml:"pricing,omitempty"`
}

// CollaborationPricing is a user-supplied estimate per million tokens.
// An absent quotation has no numeric cost, including zero.
type CollaborationPricing struct {
	Currency         string  `json:"currency" yaml:"currency"`
	InputPerMillion  float64 `json:"input_per_million" yaml:"input_per_million"`
	OutputPerMillion float64 `json:"output_per_million" yaml:"output_per_million"`
}

var collaborationName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// Validate checks representation and limits only. The runtime separately
// resolves every member's model, tools and knowledge against live grants.
func (c *CollaborationConfig) Validate() error {
	if c == nil {
		return nil
	}
	if c.CostLimitMicros < 0 || (c.CostLimitMicros == 0 && c.CostCurrency != "") ||
		(c.CostLimitMicros > 0 && c.CostCurrency != "CNY" && c.CostCurrency != "USD") {
		return errors.New("a collaboration cost ceiling requires a positive amount and CNY or USD")
	}
	if c.ModelCallLimit < 0 || c.TokenLimit < 0 {
		return errors.New("collaboration model and token limits must be non-negative")
	}
	if c.PolicyVersion < 0 || c.PolicyVersion > CollaborationPolicyVersion {
		return errors.New("unsupported collaboration policy version")
	}
	if !validPolicyExplicit(c.PolicyExplicit) {
		return errors.New("invalid collaboration policy explicit fields")
	}
	switch c.Mode {
	case "", CollaborationModeAuto, CollaborationModeRequired, CollaborationModeOff:
	default:
		return errors.New("invalid collaboration mode")
	}
	if c.MaxConcurrency < 0 || c.MaxConcurrency > MaxCollaborationConcurrency {
		return fmt.Errorf("collaboration concurrency must be between 1 and %d", MaxCollaborationConcurrency)
	}
	if c.ExternalMaxBatch < 0 || c.ExternalMaxBatch > MaxExternalMaxBatch {
		return fmt.Errorf("external max batch must be between %d and %d", MinExternalMaxBatch, MaxExternalMaxBatch)
	}
	if c.ExternalMaxTurnCalls < 0 || c.ExternalMaxTurnCalls > MaxExternalMaxTurnCalls {
		return fmt.Errorf("external max turn calls must be between %d and %d", MinExternalMaxTurnCalls, MaxExternalMaxTurnCalls)
	}
	if n := c.TimeoutSeconds; n != 0 && (n < MinCollaborationTimeoutSeconds || n > MaxCollaborationTimeoutSeconds) {
		return fmt.Errorf("collaboration timeout must be between %d and %d seconds",
			MinCollaborationTimeoutSeconds, MaxCollaborationTimeoutSeconds)
	}
	if len(c.Members) > MaxCollaborationMembers {
		return fmt.Errorf("maximum %d collaboration members", MaxCollaborationMembers)
	}
	seen := make(map[string]bool, len(c.Members))
	for i, m := range c.Members {
		if !collaborationName.MatchString(m.Name) || seen[m.Name] {
			return fmt.Errorf("invalid or duplicate collaboration member name at position %d", i+1)
		}
		seen[m.Name] = true
		if !utf8.ValidString(m.Role) || utf8.RuneCountInString(m.Role) > 500 || strings.IndexByte(m.Role, 0) >= 0 {
			return fmt.Errorf("invalid collaboration role at position %d", i+1)
		}
		if (m.AgentID != "" && !validMemberRef(m.AgentID, 64)) || (m.ModelID != "" && !validMemberRef(m.ModelID, 128)) ||
			!validMemberRefs(m.SkillNames) || !validMemberRefs(m.KnowledgeBaseIDs) {
			return fmt.Errorf("invalid collaboration resource at position %d", i+1)
		}
		if m.Lightweight && m.AgentID != "" {
			return fmt.Errorf("lightweight collaboration member cannot specify agent_id at position %d", i+1)
		}
		if p := m.Pricing; p != nil {
			if (p.Currency != "CNY" && p.Currency != "USD") ||
				!validMemberPrice(p.InputPerMillion) || !validMemberPrice(p.OutputPerMillion) {
				return fmt.Errorf("invalid collaboration pricing at position %d", i+1)
			}
		}
	}
	return nil
}

func validMemberRef(s string, limit int) bool {
	return s != "" && len(s) <= limit && utf8.ValidString(s) &&
		strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) == -1
}

func validMemberRefs(refs []string) bool {
	if len(refs) > 128 {
		return false
	}
	seen := make(map[string]bool, len(refs))
	for _, s := range refs {
		if !validMemberRef(s, 256) || seen[s] {
			return false
		}
		seen[s] = true
	}
	return true
}

func validMemberPrice(n float64) bool {
	return !math.IsNaN(n) && n >= 0 && n <= 1e9
}

// Clone detaches mutable policy slices from a loaded agent or queued request.
func (c *CollaborationConfig) Clone() *CollaborationConfig {
	if c == nil {
		return nil
	}
	out := *c
	out.Members = slices.Clone(c.Members)
	out.PolicyExplicit = slices.Clone(c.PolicyExplicit)
	if c.PolicySources != nil {
		out.PolicySources = make(map[string]string, len(c.PolicySources))
		for k, v := range c.PolicySources {
			out.PolicySources[k] = v
		}
	}
	for i := range out.Members {
		m := &out.Members[i]
		m.SkillNames = slices.Clone(m.SkillNames)
		m.KnowledgeBaseIDs = slices.Clone(m.KnowledgeBaseIDs)
		if m.Pricing != nil {
			p := *m.Pricing
			m.Pricing = &p
		}
	}
	return &out
}

type (
	collaborationConfigKey struct{}
	collaborationQueryKey  struct{}
)

// WithCollaborationConfig pins the effective policy for this turn only.
func WithCollaborationConfig(ctx context.Context, cfg *CollaborationConfig) context.Context {
	return context.WithValue(ctx, collaborationConfigKey{}, cfg.Clone())
}

// CollaborationConfigFromContext returns a private copy of the turn policy.
func CollaborationConfigFromContext(ctx context.Context) *CollaborationConfig {
	cfg, _ := ctx.Value(collaborationConfigKey{}).(*CollaborationConfig)
	return cfg.Clone()
}

// WithCollaborationQuery keeps the parent request separate from model instructions.
func WithCollaborationQuery(ctx context.Context, query string) context.Context {
	return context.WithValue(ctx, collaborationQueryKey{}, query)
}

// CollaborationQueryFromContext retrieves the parent request for delegation.
func CollaborationQueryFromContext(ctx context.Context) string {
	query, _ := ctx.Value(collaborationQueryKey{}).(string)
	return query
}
