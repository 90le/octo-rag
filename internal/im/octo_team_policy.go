package im

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// OctoTeamPolicy holds only public administrator settings. Session identity,
// billing visibility and access to tools or other scopes are never configurable
// here. Mode "off" is explicit, even when the bound agent has a required team.
type OctoTeamPolicy struct {
	Mode           string `json:"mode"`
	MaxConcurrency int    `json:"max_concurrency"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	ProgressCard   bool   `json:"progress_card"`
	ShowNames      bool   `json:"show_names"`
	ShowTools      bool   `json:"show_tools"`
	AllowAdminStop bool   `json:"allow_admin_stop"`
}

// DefaultOctoTeamPolicy supplies the settings for an unconfigured channel.
func DefaultOctoTeamPolicy() OctoTeamPolicy {
	return OctoTeamPolicy{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 600,
		ProgressCard: true, ShowNames: true, ShowTools: true, AllowAdminStop: true,
	}
}

func disabledOctoTeamPolicy() OctoTeamPolicy {
	return OctoTeamPolicy{Mode: types.CollaborationModeOff, MaxConcurrency: 4, TimeoutSeconds: 600}
}

var errOctoTeamPolicy = errors.New("invalid Octo collaboration settings")

// ReadOctoTeamPolicy defaults only absent fields. A malformed stored policy
// disables delegation and public progress without blocking ordinary replies.
func ReadOctoTeamPolicy(config map[string]any) (OctoTeamPolicy, error) {
	return DefaultOctoTeamPolicy().apply(config)
}

func (p OctoTeamPolicy) apply(config map[string]any) (OctoTeamPolicy, error) {
	raw, ok := config["collaboration"]
	if !ok {
		return p, nil
	}
	fields, ok := raw.(map[string]any)
	if !ok || fields == nil {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	for key, value := range fields {
		// json.Unmarshal accepts null and case-insensitive keys by default.
		// Neither should silently override an administrator's explicit choice.
		switch key {
		case "mode", "max_concurrency", "timeout_seconds", "progress_card", "show_names", "show_tools", "allow_admin_stop":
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
	configured := types.CollaborationConfig{
		Mode: p.Mode, MaxConcurrency: p.MaxConcurrency, TimeoutSeconds: p.TimeoutSeconds,
	}
	if p.Mode == "" || p.MaxConcurrency == 0 || p.TimeoutSeconds == 0 || configured.Validate() != nil {
		return disabledOctoTeamPolicy(), errOctoTeamPolicy
	}
	return p, nil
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
	_, patch := cfg["collaboration"]
	if current != nil {
		previous, err := decodeCredentialsObject(current.Credentials)
		if err != nil || previous == nil {
			return errOctoTeamPolicy
		}
		policy, err = ReadOctoTeamPolicy(previous)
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
		} else if len(cfg) == 1 {
			previous["collaboration"] = cfg["collaboration"]
			cfg = previous
		}
	} else if !patch {
		return nil
	}
	policy, err = policy.apply(cfg)
	if err != nil {
		return err
	}
	cfg["collaboration"] = policy
	raw, err := json.Marshal(cfg)
	if err != nil {
		return errOctoTeamPolicy
	}
	next.Credentials = Credentials(raw)
	return nil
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
