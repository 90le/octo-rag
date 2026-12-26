package types

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Stable field names used by policy metadata and source maps.
const (
	CollaborationFieldMode                 = "mode"
	CollaborationFieldMaxConcurrency       = "max_concurrency"
	CollaborationFieldTimeoutSeconds       = "timeout_seconds"
	CollaborationFieldModelCallLimit       = "model_call_limit"
	CollaborationFieldTokenLimit           = "token_limit"
	CollaborationFieldCostLimit            = "cost_limit"
	CollaborationFieldCostCurrency         = "cost_currency"
	CollaborationFieldExternalMaxBatch     = "external_max_batch"
	CollaborationFieldExternalMaxTurnCalls = "external_max_turn_calls"
)

var collaborationPolicyFields = []string{
	CollaborationFieldMode,
	CollaborationFieldMaxConcurrency,
	CollaborationFieldTimeoutSeconds,
	CollaborationFieldModelCallLimit,
	CollaborationFieldTokenLimit,
	CollaborationFieldCostLimit,
	CollaborationFieldCostCurrency,
	CollaborationFieldExternalMaxBatch,
	CollaborationFieldExternalMaxTurnCalls,
}

// Stable effective-policy sources. These are descriptive, never authority.
const (
	PolicySourceSystemDefault  = "system_default"
	PolicySourceDeployment     = "deployment"
	PolicySourceChannel        = "channel"
	PolicySourceAgent          = "agent"
	PolicySourceTurn           = "turn"
	PolicySourceLegacy         = "legacy"
	PolicySourceLegacyAuto     = "legacy_auto"
	PolicySourceLegacyFallback = "legacy_fallback"
)

// Policy state labels describe how an effective field was resolved.
const (
	PolicyStateDefault   = "default"
	PolicyStateLimited   = "limited"
	PolicyStateUnlimited = "unlimited"
	PolicyStateOff       = "off"
	PolicyStateSet       = "set"
	PolicyStateLegacy    = "legacy"
)

// ValidCollaborationPolicyField reports whether a field may appear in the
// explicit-field metadata. Unknown names fail closed at validation.
func ValidCollaborationPolicyField(field string) bool {
	for _, known := range collaborationPolicyFields {
		if field == known {
			return true
		}
	}
	return false
}

func validPolicyExplicit(fields []string) bool {
	if len(fields) > len(collaborationPolicyFields) {
		return false
	}
	seen := map[string]bool{}
	for _, field := range fields {
		if !ValidCollaborationPolicyField(field) || seen[field] {
			return false
		}
		seen[field] = true
	}
	return true
}

// HasExplicit reports whether a field was explicitly chosen by an editor.
func (c *CollaborationConfig) HasExplicit(field string) bool {
	if c == nil {
		return false
	}
	for _, explicit := range c.PolicyExplicit {
		if explicit == field {
			return true
		}
	}
	return false
}

// AddExplicit records an intentionally set field once.
func (c *CollaborationConfig) AddExplicit(fields ...string) {
	if c == nil {
		return
	}
	for _, field := range fields {
		if ValidCollaborationPolicyField(field) && !c.HasExplicit(field) {
			c.PolicyExplicit = append(c.PolicyExplicit, field)
		}
	}
}

// CollaborationPolicyValue is one field in the server-resolved effective
// policy. Stored* carries what the saved agent or channel held; Source tells
// which layer produced the effective value.
type CollaborationPolicyValue struct {
	Mode           string    `json:"mode,omitempty"`
	Value          int64     `json:"value,omitempty"`
	Currency       string    `json:"currency,omitempty"`
	Deadline       time.Time `json:"deadline,omitzero"`
	State          string    `json:"state"`
	Source         string    `json:"source"`
	StoredMode     string    `json:"stored_mode,omitempty"`
	StoredValue    int64     `json:"stored_value,omitempty"`
	StoredCurrency string    `json:"stored_currency,omitempty"`
	StoredState    string    `json:"stored_state,omitempty"`
	RequiresReview bool      `json:"requires_review,omitempty"`
	Overridden     bool      `json:"overridden,omitempty"`
}

// CollaborationPolicyDifference explains a stored/effective difference that
// the settings page must show before the administrator confirms a change.
type CollaborationPolicyDifference struct {
	Field     string `json:"field"`
	Stored    string `json:"stored,omitempty"`
	Effective string `json:"effective,omitempty"`
	Reason    string `json:"reason"`
}

// CollaborationPolicyView is the single authoritative policy projection used
// by settings preview, readback and runtime provenance.
type CollaborationPolicyView struct {
	Surface                   string                          `json:"surface"`
	Legacy                    bool                            `json:"legacy,omitempty"`
	RequiresReview            bool                            `json:"requires_review,omitempty"`
	Mode                      CollaborationPolicyValue        `json:"mode"`
	MaxConcurrency            CollaborationPolicyValue        `json:"max_concurrency"`
	TimeoutSeconds            CollaborationPolicyValue        `json:"timeout_seconds"`
	ExternalMaxBatch          CollaborationPolicyValue        `json:"external_max_batch"`
	ExternalMaxTurnCalls      CollaborationPolicyValue        `json:"external_max_turn_calls"`
	ModelCallLimit            CollaborationPolicyValue        `json:"model_call_limit"`
	TokenLimit                CollaborationPolicyValue        `json:"token_limit"`
	CostLimit                 CollaborationPolicyValue        `json:"cost_limit"`
	MainTaskDeadline          CollaborationPolicyValue        `json:"main_task_deadline"`
	ExternalReplyWait         CollaborationPolicyValue        `json:"external_reply_wait"`
	ChildInheritsPolicy       bool                            `json:"child_inherits_policy"`
	ChildPermissionsIntersect bool                            `json:"child_permissions_intersect"`
	Differences               []CollaborationPolicyDifference `json:"differences,omitempty"`
	PolicyVersion             int                             `json:"policy_version,omitempty"`
}

// CollaborationPolicyLayer describes an additional policy layer (such as a
// bound team template or secondary override) merged by ResolveCollaborationPolicy.
type CollaborationPolicyLayer struct {
	Source string
	Config *CollaborationConfig
}

// CollaborationPolicyInput describes the server-owned layers for one
// effective policy calculation. Turn is a per-turn narrower override.
type CollaborationPolicyInput struct {
	Surface                        string
	Agent                          *CollaborationConfig
	Channel                        *CollaborationConfig
	Turn                           *CollaborationConfig
	ExtraLayers                    []CollaborationPolicyLayer
	DeploymentModelCallLimit       int
	DeploymentExternalMaxBatch     int
	DeploymentExternalMaxTurnCalls int
	MaxIterations                  int
	MainTaskDeadline               time.Time
	MainTaskDeadlineSource         string
}

// CollaborationPolicyResolution returns both the effective config used by the
// runtime and the projection used by settings and diagnostics.
type CollaborationPolicyResolution struct {
	Config *CollaborationConfig
	View   CollaborationPolicyView
}

type policyCandidate struct {
	value    int64
	source   string
	legacy   bool
	explicit bool
}

type policyAccumulator struct {
	value             int64
	source            string
	limited           bool
	explicitUnlimited string
	requiresReview    bool
}

func (a *policyAccumulator) add(c policyCandidate) {
	if c.source == "" {
		return
	}
	if c.value > 0 {
		if !a.limited || c.value < a.value {
			a.value, a.source, a.limited = c.value, c.source, true
		} else if c.value == a.value && !strings.Contains(a.source, c.source) {
			a.source += "+" + c.source
		}
		if c.legacy {
			a.requiresReview = true
		}
		return
	}
	if c.explicit && !a.limited {
		a.explicitUnlimited = c.source
		a.source = c.source
	}
}

// ResolveCollaborationPolicy is the only merge entry point for settings and
// runtime. It preserves legacy timeout behavior while allowing version 1 to
// express explicit unlimited values.
func ResolveCollaborationPolicy(in CollaborationPolicyInput) (CollaborationPolicyResolution, error) {
	surface := strings.ToLower(strings.TrimSpace(in.Surface))
	if surface == "" {
		surface = "web"
	}
	if surface != "web" && surface != "im" {
		return CollaborationPolicyResolution{}, errors.New("invalid collaboration policy surface")
	}
	if err := in.Agent.Validate(); err != nil {
		return CollaborationPolicyResolution{}, err
	}
	if err := in.Channel.Validate(); err != nil {
		return CollaborationPolicyResolution{}, err
	}
	if err := in.Turn.Validate(); err != nil {
		return CollaborationPolicyResolution{}, err
	}
	extraLegacy := false
	for _, layer := range in.ExtraLayers {
		if err := layer.Config.Validate(); err != nil {
			return CollaborationPolicyResolution{}, err
		}
		if layer.Config != nil && layer.Config.PolicyVersion < CollaborationPolicyVersion {
			extraLegacy = true
		}
	}

	agentLegacy := in.Agent != nil && in.Agent.PolicyVersion < CollaborationPolicyVersion
	channelLegacy := in.Channel != nil && in.Channel.PolicyVersion < CollaborationPolicyVersion
	stored := storedConfig(in)
	storedLegacy := stored != nil && stored.PolicyVersion < CollaborationPolicyVersion
	view := CollaborationPolicyView{
		Surface:                   surface,
		Legacy:                    agentLegacy || channelLegacy || extraLegacy,
		ChildInheritsPolicy:       true,
		ChildPermissionsIntersect: true,
		PolicyVersion:             storedPolicyVersion(in),
	}
	effective := baseCollaborationConfig(in)
	if effective != nil {
		effective.PolicySources = map[string]string{}
	}

	mode, modeSource, modeReview := resolveMode(in, agentLegacy, channelLegacy)
	view.Mode = CollaborationPolicyValue{Mode: mode, State: PolicyStateSet, Source: modeSource, RequiresReview: modeReview}
	if mode == CollaborationModeOff {
		view.Mode.State = PolicyStateOff
	}
	if stored != nil {
		view.Mode.StoredMode = stored.Mode
		view.Mode.StoredState = storedModeState(stored.Mode, storedLegacy)
		if stored.Mode != "" && stored.Mode != mode {
			view.Differences = append(view.Differences, CollaborationPolicyDifference{
				Field: CollaborationFieldMode, Stored: stored.Mode, Effective: mode, Reason: "effective_override",
			})
		}
	}
	if modeReview {
		view.RequiresReview = true
	}

	defaultConcurrency := int64(MaxCollaborationConcurrency)
	if surface == "web" && (agentLegacy || (in.Agent == nil && channelLegacy)) {
		defaultConcurrency = CollaborationWebLegacyConcurrency
	}
	concurrency := policyAccumulator{source: PolicySourceSystemDefault}
	concurrency.add(maxConcurrencyCandidate(in.Channel, PolicySourceChannel))
	concurrency.add(maxConcurrencyCandidate(in.Agent, PolicySourceAgent))
	for _, layer := range in.ExtraLayers {
		concurrency.add(maxConcurrencyCandidate(layer.Config, layerSource(layer)))
	}
	concurrency.add(maxConcurrencyCandidate(in.Turn, PolicySourceTurn))
	concurrencyValue, concurrencyState, concurrencySource := defaultConcurrency, PolicyStateDefault, PolicySourceSystemDefault
	if concurrency.limited {
		concurrencyValue, concurrencyState, concurrencySource = concurrency.value, PolicyStateLimited, concurrency.source
	} else if (agentLegacy || channelLegacy || extraLegacy) && storedMaxConcurrency(in) == 0 {
		concurrencySource = PolicySourceLegacyAuto
		concurrency.requiresReview = true
	}
	view.MaxConcurrency = CollaborationPolicyValue{
		Value: concurrencyValue, State: concurrencyState, Source: concurrencySource, RequiresReview: concurrency.requiresReview,
	}
	if stored != nil {
		view.MaxConcurrency.StoredValue = int64(stored.MaxConcurrency)
		view.MaxConcurrency.StoredState = storedNumberState(stored.MaxConcurrency > 0, storedLegacy, stored.HasExplicit(CollaborationFieldMaxConcurrency))
		if stored.MaxConcurrency > 0 && int64(stored.MaxConcurrency) != concurrencyValue {
			view.MaxConcurrency.Overridden = true
			view.Differences = append(view.Differences, CollaborationPolicyDifference{
				Field: CollaborationFieldMaxConcurrency, Stored: strconv.Itoa(stored.MaxConcurrency),
				Effective: strconv.FormatInt(concurrencyValue, 10), Reason: "effective_min",
			})
		}
	}
	if concurrency.requiresReview {
		view.RequiresReview = true
	}

	timeout := policyAccumulator{source: PolicySourceSystemDefault}
	timeout.add(timeoutCandidate(in.Channel, PolicySourceChannel, channelLegacy))
	timeout.add(timeoutCandidate(in.Agent, PolicySourceAgent, agentLegacy))
	for _, layer := range in.ExtraLayers {
		if layer.Config != nil {
			timeout.add(timeoutCandidate(layer.Config, layerSource(layer), layer.Config.PolicyVersion < CollaborationPolicyVersion))
		}
	}
	timeout.add(timeoutCandidate(in.Turn, PolicySourceTurn, false))
	timeoutValue, timeoutState, timeoutSource := int64(0), PolicyStateUnlimited, PolicySourceSystemDefault
	if timeout.limited {
		timeoutValue, timeoutState, timeoutSource = timeout.value, PolicyStateLimited, timeout.source
	} else if timeout.explicitUnlimited != "" {
		timeoutSource = timeout.explicitUnlimited
	}
	timeoutReview := timeout.requiresReview
	storedTimeoutValue, storedTimeoutState := int64(0), PolicyStateDefault
	timeoutOverridden := false
	if stored != nil {
		storedTimeoutValue = int64(stored.TimeoutSeconds)
		storedTimeoutState = storedNumberState(stored.TimeoutSeconds > 0, storedLegacy, stored.HasExplicit(CollaborationFieldTimeoutSeconds))
		if storedLegacy && stored.TimeoutSeconds == 0 && stored.Mode != CollaborationModeOff {
			timeoutReview = true
			view.Differences = append(view.Differences, CollaborationPolicyDifference{
				Field: CollaborationFieldTimeoutSeconds, Stored: "0/unset",
				Effective: strconv.Itoa(CollaborationLegacyTimeoutSeconds), Reason: "legacy_auto_600",
			})
		} else if storedLegacy && stored.TimeoutSeconds > 0 {
			timeoutReview = true
		}
		if stored.TimeoutSeconds > 0 && int64(stored.TimeoutSeconds) != timeoutValue {
			timeoutOverridden = true
			view.Differences = append(view.Differences, CollaborationPolicyDifference{
				Field: CollaborationFieldTimeoutSeconds, Stored: strconv.Itoa(stored.TimeoutSeconds),
				Effective: strconv.FormatInt(timeoutValue, 10), Reason: effectiveMinReason(timeoutSource),
			})
		}
	}
	view.TimeoutSeconds = CollaborationPolicyValue{
		Value: timeoutValue, State: timeoutState, Source: timeoutSource, RequiresReview: timeoutReview,
		StoredValue: storedTimeoutValue, StoredState: storedTimeoutState, Overridden: timeoutOverridden,
	}
	if timeoutReview {
		view.RequiresReview = true
	}

	modelCalls, modelState, modelSource, modelReview := resolveQuota(in, CollaborationFieldModelCallLimit, agentLegacy, channelLegacy)
	view.ModelCallLimit = quotaValue(in, CollaborationFieldModelCallLimit, int64(storedModelCallLimit(in)), storedLegacy, modelCalls, modelState, modelSource, modelReview)
	if modelReview {
		view.RequiresReview = true
	}
	if in.Agent != nil && modelCalls != int64(in.Agent.ModelCallLimit) {
		view.ModelCallLimit.Overridden = true
		view.Differences = append(view.Differences, CollaborationPolicyDifference{
			Field: CollaborationFieldModelCallLimit, Stored: strconv.Itoa(in.Agent.ModelCallLimit),
			Effective: strconv.FormatInt(modelCalls, 10), Reason: effectiveMinReason(modelSource),
		})
	}

	tokens, tokenState, tokenSource, tokenReview := resolveQuota(in, CollaborationFieldTokenLimit, agentLegacy, channelLegacy)
	view.TokenLimit = quotaValue(in, CollaborationFieldTokenLimit, storedTokenLimit(in), storedLegacy, tokens, tokenState, tokenSource, tokenReview)
	if tokenReview {
		view.RequiresReview = true
	}
	if in.Agent != nil && tokens != in.Agent.TokenLimit {
		view.TokenLimit.Overridden = true
		view.Differences = append(view.Differences, CollaborationPolicyDifference{
			Field: CollaborationFieldTokenLimit, Stored: strconv.FormatInt(in.Agent.TokenLimit, 10),
			Effective: strconv.FormatInt(tokens, 10), Reason: effectiveMinReason(tokenSource),
		})
	}

	cost, costCurrency, costState, costSource, costReview, err := resolveCost(in, agentLegacy, channelLegacy)
	if err != nil {
		return CollaborationPolicyResolution{}, err
	}
	storedCost, storedCostCurrency := int64(0), ""
	if in.Agent != nil {
		storedCost, storedCostCurrency = in.Agent.CostLimitMicros, in.Agent.CostCurrency
	} else if in.Channel != nil {
		storedCost, storedCostCurrency = in.Channel.CostLimitMicros, in.Channel.CostCurrency
	}
	view.CostLimit = quotaValue(in, CollaborationFieldCostLimit, storedCost, storedLegacy, cost, costState, costSource, costReview)
	view.CostLimit.Currency, view.CostLimit.StoredCurrency = costCurrency, storedCostCurrency
	if costReview {
		view.RequiresReview = true
	}
	if storedCost != cost || (cost > 0 && storedCost > 0 && costCurrency != storedCostCurrency) {
		view.CostLimit.Overridden = true
		view.Differences = append(view.Differences, CollaborationPolicyDifference{
			Field: CollaborationFieldCostLimit, Stored: strconv.FormatInt(storedCost, 10) + " " + storedCostCurrency,
			Effective: strconv.FormatInt(cost, 10) + " " + costCurrency, Reason: effectiveMinReason(costSource),
		})
	}

	view.MainTaskDeadline = mainDeadlineValue(in.MainTaskDeadline, in.MainTaskDeadlineSource)
	view.ExternalReplyWait = externalWaitValue(in)

	batchAcc := policyAccumulator{source: PolicySourceSystemDefault}
	if in.DeploymentExternalMaxBatch > 0 {
		batchAcc.add(policyCandidate{value: int64(NormalizeExternalMaxBatch(in.DeploymentExternalMaxBatch)), source: PolicySourceDeployment, explicit: true})
	}
	batchAcc.add(externalMaxBatchCandidate(in.Channel, PolicySourceChannel))
	batchAcc.add(externalMaxBatchCandidate(in.Agent, PolicySourceAgent))
	for _, layer := range in.ExtraLayers {
		batchAcc.add(externalMaxBatchCandidate(layer.Config, layerSource(layer)))
	}
	batchAcc.add(externalMaxBatchCandidate(in.Turn, PolicySourceTurn))
	batchValue, batchState, batchSource := int64(DefaultExternalMaxBatch), PolicyStateDefault, PolicySourceSystemDefault
	if batchAcc.limited {
		batchValue, batchState, batchSource = batchAcc.value, PolicyStateLimited, batchAcc.source
	}
	view.ExternalMaxBatch = CollaborationPolicyValue{
		Value: batchValue, State: batchState, Source: batchSource,
	}
	if stored != nil {
		view.ExternalMaxBatch.StoredValue = int64(stored.ExternalMaxBatch)
		view.ExternalMaxBatch.StoredState = storedNumberState(stored.ExternalMaxBatch > 0, storedLegacy, stored.HasExplicit(CollaborationFieldExternalMaxBatch))
		if stored.ExternalMaxBatch > 0 && int64(stored.ExternalMaxBatch) != batchValue {
			view.ExternalMaxBatch.Overridden = true
			view.Differences = append(view.Differences, CollaborationPolicyDifference{
				Field:     CollaborationFieldExternalMaxBatch,
				Stored:    strconv.Itoa(stored.ExternalMaxBatch),
				Effective: strconv.FormatInt(batchValue, 10),
				Reason:    effectiveMinReason(batchSource),
			})
		}
	}

	turnCallsAcc := policyAccumulator{source: PolicySourceSystemDefault}
	if in.DeploymentExternalMaxTurnCalls > 0 {
		turnCallsAcc.add(policyCandidate{value: int64(NormalizeExternalMaxTurnCalls(in.DeploymentExternalMaxTurnCalls, 0)), source: PolicySourceDeployment, explicit: true})
	}
	turnCallsAcc.add(externalMaxTurnCallsCandidate(in.Channel, PolicySourceChannel))
	turnCallsAcc.add(externalMaxTurnCallsCandidate(in.Agent, PolicySourceAgent))
	for _, layer := range in.ExtraLayers {
		turnCallsAcc.add(externalMaxTurnCallsCandidate(layer.Config, layerSource(layer)))
	}
	turnCallsAcc.add(externalMaxTurnCallsCandidate(in.Turn, PolicySourceTurn))
	turnCallsValue, turnCallsState, turnCallsSource := int64(DefaultExternalMaxTurnCalls), PolicyStateDefault, PolicySourceSystemDefault
	if turnCallsAcc.limited {
		turnCallsValue, turnCallsState, turnCallsSource = turnCallsAcc.value, PolicyStateLimited, turnCallsAcc.source
	}
	clampedTurnCalls := int64(NormalizeExternalMaxTurnCalls(int(turnCallsValue), in.MaxIterations))
	turnCallsCappedByIter := clampedTurnCalls != turnCallsValue
	if turnCallsCappedByIter {
		turnCallsValue = clampedTurnCalls
		turnCallsState = PolicyStateLimited
	}
	view.ExternalMaxTurnCalls = CollaborationPolicyValue{
		Value: turnCallsValue, State: turnCallsState, Source: turnCallsSource,
	}
	if stored != nil {
		view.ExternalMaxTurnCalls.StoredValue = int64(stored.ExternalMaxTurnCalls)
		view.ExternalMaxTurnCalls.StoredState = storedNumberState(stored.ExternalMaxTurnCalls > 0, storedLegacy, stored.HasExplicit(CollaborationFieldExternalMaxTurnCalls))
		if stored.ExternalMaxTurnCalls > 0 && int64(stored.ExternalMaxTurnCalls) != turnCallsValue {
			reason := effectiveMinReason(turnCallsSource)
			if turnCallsCappedByIter && int64(stored.ExternalMaxTurnCalls) > turnCallsValue && turnCallsSource == PolicySourceAgent {
				reason = "max_iterations_cap"
			}
			view.ExternalMaxTurnCalls.Overridden = true
			view.Differences = append(view.Differences, CollaborationPolicyDifference{
				Field:     CollaborationFieldExternalMaxTurnCalls,
				Stored:    strconv.Itoa(stored.ExternalMaxTurnCalls),
				Effective: strconv.FormatInt(turnCallsValue, 10),
				Reason:    reason,
			})
		}
	}

	if effective != nil {
		effective.Mode = mode
		if in.Turn != nil && in.Turn.Members != nil {
			effective.Members = in.Turn.Clone().Members
		}
		effective.MaxConcurrency = int(concurrencyValue)
		effective.TimeoutSeconds = int(timeoutValue)
		effective.ExternalMaxBatch = int(batchValue)
		effective.ExternalMaxTurnCalls = int(turnCallsValue)
		effective.ModelCallLimit = int(modelCalls)
		effective.TokenLimit = tokens
		effective.CostLimitMicros, effective.CostCurrency = cost, costCurrency
		effective.PolicySources[CollaborationFieldMode] = modeSource
		effective.PolicySources[CollaborationFieldMaxConcurrency] = concurrencySource
		effective.PolicySources[CollaborationFieldTimeoutSeconds] = timeoutSource
		effective.PolicySources[CollaborationFieldExternalMaxBatch] = batchSource
		effective.PolicySources[CollaborationFieldExternalMaxTurnCalls] = turnCallsSource
		effective.PolicySources[CollaborationFieldModelCallLimit] = modelSource
		effective.PolicySources[CollaborationFieldTokenLimit] = tokenSource
		effective.PolicySources[CollaborationFieldCostLimit] = costSource
		effective.PolicyOrigin = policyOrigin(view)
	}
	if effective != nil && mode == CollaborationModeOff {
		effective = &CollaborationConfig{
			Mode:                 CollaborationModeOff,
			ExternalMaxBatch:     int(batchValue),
			ExternalMaxTurnCalls: int(turnCallsValue),
			PolicySources: map[string]string{
				CollaborationFieldMode:                 modeSource,
				CollaborationFieldExternalMaxBatch:     batchSource,
				CollaborationFieldExternalMaxTurnCalls: turnCallsSource,
			},
		}
	}
	return CollaborationPolicyResolution{Config: effective, View: view}, nil
}

func resolveMode(in CollaborationPolicyInput, agentLegacy, channelLegacy bool) (string, string, bool) {
	mode, source, review, set := CollaborationModeAuto, PolicySourceSystemDefault, false, false
	channelOff, agentOff := false, false
	channelRequired, agentRequired := false, false
	if in.Channel != nil && in.Channel.Mode != "" {
		mode, source, set = in.Channel.Mode, PolicySourceChannel, true
		channelOff = mode == CollaborationModeOff
		channelRequired = mode == CollaborationModeRequired
		if channelLegacy {
			review = true
		}
	}
	applyLayer := func(cfg *CollaborationConfig, layerSrc string, legacy bool) {
		if cfg == nil {
			return
		}
		if cfg.Mode != "" {
			layerOff := cfg.Mode == CollaborationModeOff
			layerRequired := cfg.Mode == CollaborationModeRequired
			switch {
			case layerOff || channelOff || agentOff:
				mode = CollaborationModeOff
				if source == PolicySourceChannel && layerOff && channelOff {
					source = "channel+" + layerSrc
				} else if layerOff && !channelOff && !agentOff {
					source = layerSrc
				}
				agentOff = agentOff || layerOff
				set = true
			case layerRequired || channelRequired || agentRequired:
				mode = CollaborationModeRequired
				if source == PolicySourceChannel && layerRequired && channelRequired {
					source = "channel+" + layerSrc
				} else if layerRequired && !channelRequired && !agentRequired {
					source = layerSrc
				}
				agentRequired = agentRequired || layerRequired
				set = true
			case !set:
				mode, source, set = cfg.Mode, layerSrc, true
			}
		}
		if legacy {
			review = true
		}
	}
	applyLayer(in.Agent, PolicySourceAgent, agentLegacy)
	for _, layer := range in.ExtraLayers {
		if layer.Config != nil {
			applyLayer(layer.Config, layerSource(layer), layer.Config.PolicyVersion < CollaborationPolicyVersion)
		}
	}
	if in.Turn != nil && in.Turn.Mode != "" {
		if mode != CollaborationModeOff || in.Turn.Mode == CollaborationModeOff {
			mode = in.Turn.Mode
			source = turnSource(in.Turn, CollaborationFieldMode, PolicySourceTurn)
		}
	} else if !set {
		mode = CollaborationModeAuto
	}
	return mode, source, review
}

func maxConcurrencyCandidate(c *CollaborationConfig, source string) policyCandidate {
	if c == nil || c.MaxConcurrency <= 0 {
		return policyCandidate{}
	}
	return policyCandidate{value: int64(c.MaxConcurrency), source: source, explicit: true}
}

func externalMaxBatchCandidate(c *CollaborationConfig, source string) policyCandidate {
	if c == nil || c.ExternalMaxBatch <= 0 {
		return policyCandidate{}
	}
	return policyCandidate{value: int64(NormalizeExternalMaxBatch(c.ExternalMaxBatch)), source: source, explicit: true}
}

func externalMaxTurnCallsCandidate(c *CollaborationConfig, source string) policyCandidate {
	if c == nil || c.ExternalMaxTurnCalls <= 0 {
		return policyCandidate{}
	}
	return policyCandidate{value: int64(NormalizeExternalMaxTurnCalls(c.ExternalMaxTurnCalls, 0)), source: source, explicit: true}
}

func timeoutCandidate(c *CollaborationConfig, source string, legacy bool) policyCandidate {
	if c == nil || c.Mode == CollaborationModeOff {
		return policyCandidate{}
	}
	if c.TimeoutSeconds > 0 {
		return policyCandidate{value: int64(c.TimeoutSeconds), source: source, legacy: legacy, explicit: true}
	}
	if legacy && c.PolicyVersion < CollaborationPolicyVersion {
		return policyCandidate{value: CollaborationLegacyTimeoutSeconds, source: PolicySourceLegacyAuto, legacy: true}
	}
	if c.PolicyVersion >= CollaborationPolicyVersion && c.HasExplicit(CollaborationFieldTimeoutSeconds) {
		return policyCandidate{source: source, explicit: true}
	}
	return policyCandidate{}
}

func resolveQuota(in CollaborationPolicyInput, field string, agentLegacy, channelLegacy bool) (int64, string, string, bool) {
	acc := policyAccumulator{source: PolicySourceSystemDefault}
	if field == CollaborationFieldModelCallLimit && in.Surface == "web" && in.DeploymentModelCallLimit > 0 {
		acc.add(policyCandidate{value: int64(in.DeploymentModelCallLimit), source: PolicySourceDeployment, explicit: true})
	}
	add := func(c *CollaborationConfig, source string, legacy bool) {
		if c == nil {
			return
		}
		var value int64
		switch field {
		case CollaborationFieldModelCallLimit:
			value = int64(c.ModelCallLimit)
		case CollaborationFieldTokenLimit:
			value = c.TokenLimit
		}
		acc.add(policyCandidate{value: value, source: source, legacy: legacy, explicit: c.HasExplicit(field)})
	}
	add(in.Channel, PolicySourceChannel, channelLegacy)
	add(in.Agent, PolicySourceAgent, agentLegacy)
	for _, layer := range in.ExtraLayers {
		if layer.Config != nil {
			add(layer.Config, layerSource(layer), layer.Config.PolicyVersion < CollaborationPolicyVersion)
		}
	}
	add(in.Turn, PolicySourceTurn, false)
	value, state, source := int64(0), PolicyStateDefault, PolicySourceSystemDefault
	if acc.limited {
		value, state, source = acc.value, PolicyStateLimited, acc.source
	} else if acc.explicitUnlimited != "" {
		state, source = PolicyStateUnlimited, acc.explicitUnlimited
	}
	return value, state, source, acc.requiresReview
}

func quotaValue(in CollaborationPolicyInput, field string, stored int64, legacy bool, value int64, state, source string, review bool) CollaborationPolicyValue {
	return CollaborationPolicyValue{
		Value: value, State: state, Source: source, StoredValue: stored,
		StoredState:    storedNumberState(stored > 0, legacy, explicitForField(storedConfig(in), field)),
		RequiresReview: review,
	}
}

func resolveCost(in CollaborationPolicyInput, agentLegacy, channelLegacy bool) (int64, string, string, string, bool, error) {
	acc := policyAccumulator{source: PolicySourceSystemDefault}
	currency := ""
	add := func(c *CollaborationConfig, source string, legacy bool) error {
		if c == nil {
			return nil
		}
		if c.CostLimitMicros > 0 {
			if currency != "" && currency != c.CostCurrency {
				return errors.New("collaboration cost currencies differ")
			}
			currency = c.CostCurrency
			acc.add(policyCandidate{value: c.CostLimitMicros, source: source, legacy: legacy, explicit: true})
			return nil
		}
		acc.add(policyCandidate{source: source, legacy: legacy, explicit: c.HasExplicit(CollaborationFieldCostLimit)})
		return nil
	}
	if err := add(in.Channel, PolicySourceChannel, channelLegacy); err != nil {
		return 0, "", "", "", false, err
	}
	if err := add(in.Agent, PolicySourceAgent, agentLegacy); err != nil {
		return 0, "", "", "", false, err
	}
	for _, layer := range in.ExtraLayers {
		if layer.Config != nil {
			if err := add(layer.Config, layerSource(layer), layer.Config.PolicyVersion < CollaborationPolicyVersion); err != nil {
				return 0, "", "", "", false, err
			}
		}
	}
	if err := add(in.Turn, PolicySourceTurn, false); err != nil {
		return 0, "", "", "", false, err
	}
	value, state, source := int64(0), PolicyStateDefault, PolicySourceSystemDefault
	if acc.limited {
		value, state, source = acc.value, PolicyStateLimited, acc.source
	} else if acc.explicitUnlimited != "" {
		state, source = PolicyStateUnlimited, acc.explicitUnlimited
	}
	if value == 0 {
		currency = ""
	}
	return value, currency, state, source, acc.requiresReview, nil
}

func baseCollaborationConfig(in CollaborationPolicyInput) *CollaborationConfig {
	switch {
	case in.Agent != nil:
		return in.Agent.Clone()
	case in.Turn != nil:
		return in.Turn.Clone()
	case in.Channel != nil:
		return in.Channel.Clone()
	default:
		return nil
	}
}

func storedConfig(in CollaborationPolicyInput) *CollaborationConfig {
	if in.Agent != nil {
		return in.Agent
	}
	if in.Channel != nil {
		return in.Channel
	}
	return nil
}

func storedPolicyVersion(in CollaborationPolicyInput) int {
	if stored := storedConfig(in); stored != nil {
		return stored.PolicyVersion
	}
	return 0
}

func storedModelCallLimit(in CollaborationPolicyInput) int {
	if in.Agent != nil {
		return in.Agent.ModelCallLimit
	}
	if in.Channel != nil {
		return in.Channel.ModelCallLimit
	}
	return 0
}

func storedTokenLimit(in CollaborationPolicyInput) int64 {
	if in.Agent != nil {
		return in.Agent.TokenLimit
	}
	if in.Channel != nil {
		return in.Channel.TokenLimit
	}
	return 0
}

func storedMaxConcurrency(in CollaborationPolicyInput) int {
	if in.Agent != nil {
		return in.Agent.MaxConcurrency
	}
	if in.Channel != nil {
		return in.Channel.MaxConcurrency
	}
	return 0
}

func explicitForField(c *CollaborationConfig, field string) bool {
	return c != nil && c.HasExplicit(field)
}

func turnSource(turn *CollaborationConfig, field, fallback string) string {
	if turn != nil && turn.PolicySources != nil && turn.PolicySources[field] != "" {
		return turn.PolicySources[field]
	}
	return fallback
}

func storedModeState(mode string, legacy bool) string {
	if mode == "" {
		if legacy {
			return PolicyStateLegacy
		}
		return PolicyStateDefault
	}
	if legacy {
		return PolicyStateLegacy
	}
	return PolicyStateSet
}

func storedNumberState(positive, legacy, explicit bool) string {
	if positive {
		return PolicyStateLimited
	}
	if legacy {
		return PolicyStateLegacy
	}
	if explicit {
		return PolicyStateUnlimited
	}
	return PolicyStateDefault
}

func effectiveMinReason(source string) string {
	switch {
	case strings.Contains(source, PolicySourceDeployment):
		return "deployment_cap"
	case strings.Contains(source, PolicySourceChannel):
		return "channel_cap"
	case strings.Contains(source, PolicySourceTurn):
		return "turn_narrowed"
	default:
		return "effective_min"
	}
}

func mainDeadlineValue(deadline time.Time, source string) CollaborationPolicyValue {
	if deadline.IsZero() {
		return CollaborationPolicyValue{State: PolicyStateUnlimited, Source: PolicySourceSystemDefault}
	}
	if source == "" {
		source = PolicySourceLegacy
	}
	return CollaborationPolicyValue{Deadline: deadline, State: PolicyStateLimited, Source: source}
}

func externalWaitValue(in CollaborationPolicyInput) CollaborationPolicyValue {
	var value int64
	source := ""
	consider := func(c *CollaborationConfig, layer string) {
		if c == nil || c.TimeoutSeconds <= 0 {
			return
		}
		n := int64(c.TimeoutSeconds)
		if value == 0 || n < value {
			value, source = n, layer
		} else if n == value && !strings.Contains(source, layer) {
			source += "+" + layer
		}
	}
	consider(in.Channel, PolicySourceChannel)
	consider(in.Agent, PolicySourceAgent)
	for _, layer := range in.ExtraLayers {
		consider(layer.Config, layerSource(layer))
	}
	if value <= 0 {
		return CollaborationPolicyValue{Value: CollaborationExternalWaitSeconds, State: PolicyStateLimited, Source: PolicySourceLegacyFallback}
	}
	if value > MaxCollaborationTimeoutSeconds {
		value = MaxCollaborationTimeoutSeconds
	}
	return CollaborationPolicyValue{Value: value, State: PolicyStateLimited, Source: source}
}

func layerSource(layer CollaborationPolicyLayer) string {
	if strings.TrimSpace(layer.Source) != "" {
		return layer.Source
	}
	return PolicySourceAgent
}

// CollaborationViewConfig projects stored collaboration settings for UI/API
// readback using ResolveCollaborationPolicy as the single authority for legacy
// timeout (600s) and Web concurrency (3) materialization, stripping members when
// the caller cannot edit the agent.
func CollaborationViewConfig(stored *CollaborationConfig, editable bool) *CollaborationConfig {
	if stored == nil {
		return nil
	}
	view := stored.Clone()
	if view.PolicyVersion < CollaborationPolicyVersion && view.Mode != CollaborationModeOff {
		if resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface: "web",
			Agent:   view,
		}); err == nil {
			if view.TimeoutSeconds == 0 {
				view.TimeoutSeconds = int(resolution.View.TimeoutSeconds.Value)
			}
			if view.MaxConcurrency == 0 {
				view.MaxConcurrency = int(resolution.View.MaxConcurrency.Value)
			}
		}
	}
	if !editable {
		view.Members = nil
	}
	return view
}

// CollaborationTurnExpandsCeiling reports whether a per-turn override attempts
// to replace members, raise collaboration mode, or widen any stored resource
// ceiling (including legacy 600s / Web concurrency 3 defaults) as resolved by
// ResolveCollaborationPolicy.
func CollaborationTurnExpandsCeiling(surface string, stored, turn *CollaborationConfig) (bool, error) {
	if turn == nil {
		return false, nil
	}
	if turn.Members != nil {
		return true, nil
	}
	if stored == nil {
		stored = &CollaborationConfig{}
	}
	storedRes, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
		Surface: surface,
		Agent:   stored,
	})
	if err != nil {
		return false, err
	}
	mergedRes, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
		Surface: surface,
		Agent:   stored,
		Turn:    turn,
	})
	if err != nil {
		return false, err
	}
	storedMode := storedRes.View.Mode.Mode
	if (mergedRes.View.Mode.Mode == CollaborationModeRequired && storedMode != CollaborationModeRequired) ||
		(storedMode == CollaborationModeOff && turn.Mode != "" && turn.Mode != CollaborationModeOff) {
		return true, nil
	}
	if turn.MaxConcurrency > int(storedRes.View.MaxConcurrency.Value) {
		return true, nil
	}
	storedTimeout := storedRes.View.TimeoutSeconds.Value
	timeoutExpanded := storedTimeout > 0 && int64(turn.TimeoutSeconds) > storedTimeout
	if storedTimeout > 0 && turn.PolicyVersion >= CollaborationPolicyVersion &&
		turn.HasExplicit(CollaborationFieldTimeoutSeconds) && turn.TimeoutSeconds == 0 {
		timeoutExpanded = true
	}
	if timeoutExpanded {
		return true, nil
	}
	quotaWidened := func(field string, storedValue, turnValue int64) bool {
		if storedValue <= 0 {
			return false
		}
		if turnValue > storedValue {
			return true
		}
		return turn.PolicyVersion >= CollaborationPolicyVersion &&
			turn.HasExplicit(field) && turnValue == 0
	}
	if quotaWidened(CollaborationFieldModelCallLimit, storedRes.View.ModelCallLimit.Value, int64(turn.ModelCallLimit)) ||
		quotaWidened(CollaborationFieldTokenLimit, storedRes.View.TokenLimit.Value, turn.TokenLimit) ||
		quotaWidened(CollaborationFieldCostLimit, storedRes.View.CostLimit.Value, turn.CostLimitMicros) {
		return true, nil
	}
	if int64(turn.ExternalMaxBatch) > storedRes.View.ExternalMaxBatch.Value {
		return true, nil
	}
	if int64(turn.ExternalMaxTurnCalls) > storedRes.View.ExternalMaxTurnCalls.Value {
		return true, nil
	}
	return false, nil
}

func policyOrigin(view CollaborationPolicyView) string {
	hasAgent, hasTurn, hasChannel, hasDeployment := false, false, false, false
	for _, field := range []CollaborationPolicyValue{view.ModelCallLimit, view.TokenLimit, view.CostLimit} {
		if field.Value <= 0 {
			continue
		}
		hasAgent = hasAgent || strings.Contains(field.Source, PolicySourceAgent)
		hasTurn = hasTurn || strings.Contains(field.Source, PolicySourceTurn)
		hasChannel = hasChannel || strings.Contains(field.Source, PolicySourceChannel)
		hasDeployment = hasDeployment || strings.Contains(field.Source, PolicySourceDeployment)
	}
	switch {
	case hasAgent && hasTurn:
		return "agent+turn"
	case hasAgent:
		return "agent"
	case hasTurn:
		return "turn"
	case hasChannel:
		return "channel"
	case hasDeployment:
		return "deployment"
	default:
		return ""
	}
}
