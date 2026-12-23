package im

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

const octoSessionMetadataVersion = 2

type octoOwnerIdentity struct {
	AccountID string `json:"account_id"`
	BotUID    string `json:"bot_uid"`
}

type octoStableSessionIdentity struct {
	Version        int    `json:"version"`
	TenantID       uint64 `json:"tenant_id"`
	ConnectionID   string `json:"connection_id"`
	AgentID        string `json:"agent_id"`
	AccountID      string `json:"account_id"`
	BotUID         string `json:"bot_uid"`
	BotGeneration  string `json:"bot_generation"`
	UserID         string `json:"user_id"`
	ChatID         string `json:"chat_id"`
	Conversation   string `json:"conversation"`
	ConversationID string `json:"conversation_id"`
	SubchannelID   string `json:"subchannel_id"`
	ScopeID        string `json:"scope_id"`
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// octoStableMappingIdentity contains only native facts that decide who owns
// the conversation. Publication scope, model capabilities and tool switches
// are checked on every turn and deliberately do not participate here.
func octoStableMappingIdentity(
	msg *IncomingMessage, tenantID uint64, agentID, channelID string, owner octoOwnerIdentity,
) (string, error) {
	if msg == nil || tenantID == 0 || strings.TrimSpace(agentID) == "" ||
		strings.TrimSpace(channelID) == "" || strings.TrimSpace(msg.UserID) == "" ||
		strings.TrimSpace(owner.AccountID) == "" || strings.TrimSpace(owner.BotUID) == "" ||
		strings.TrimSpace(msg.octoIdentityGeneration) == "" || msg.executionScope == nil ||
		strings.TrimSpace(msg.executionScope.ScopeID) == "" ||
		(msg.executionScope.AccountID != "" && msg.executionScope.AccountID != owner.AccountID) {
		return "", ErrScopeDenied
	}
	identity := octoStableSessionIdentity{
		Version: 1, TenantID: tenantID, ConnectionID: channelID, AgentID: agentID,
		AccountID: owner.AccountID, BotUID: owner.BotUID, BotGeneration: msg.octoIdentityGeneration,
		UserID: msg.UserID, ChatID: msg.ChatID, ScopeID: msg.executionScope.ScopeID,
	}
	switch msg.ChatType {
	case ChatTypeDirect:
		if msg.Extra["octo_group_id"] != "" || msg.Extra["octo_subarea_id"] != "" {
			return "", ErrScopeDenied
		}
		identity.Conversation = "private"
		identity.ConversationID = msg.UserID
	case ChatTypeGroup:
		identity.ConversationID = msg.Extra["octo_group_id"]
		if strings.TrimSpace(identity.ConversationID) == "" {
			return "", ErrScopeDenied
		}
		if subarea := msg.Extra["octo_subarea_id"]; subarea != "" {
			identity.Conversation = "subchannel"
			identity.SubchannelID = subarea
		} else {
			identity.Conversation = "group"
		}
	default:
		return "", ErrScopeDenied
	}
	raw, err := json.Marshal(identity)
	if err != nil {
		return "", ErrScopeDenied
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func newOctoSessionMetadata(stableIdentity string, scope *ExecutionScope) (types.JSON, error) {
	if !validDigest(stableIdentity) || scope == nil {
		return nil, ErrScopeDenied
	}
	encoded, ok := octoSessionMetadataJSON(map[string]json.RawMessage{}, stableIdentity, scopeFingerprint(scope))
	if !ok {
		return nil, ErrScopeDenied
	}
	return encoded, nil
}

// octoStableOwnerDigest identifies one native user's durable work in a
// mapping. Knowledge, tool and publication capabilities are checked on every
// turn but deliberately do not participate in this ownership identity.
func octoStableOwnerDigest(stableIdentity, mappingID, sessionID string) string {
	raw, _ := json.Marshal([]any{"octo-owner-v2", stableIdentity, mappingID, sessionID})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func octoMetadataStableIdentity(raw []byte) string {
	var metadata struct {
		Version        int    `json:"version"`
		StableIdentity string `json:"stable_identity"`
	}
	if json.Unmarshal(raw, &metadata) != nil || metadata.Version != octoSessionMetadataVersion ||
		!validDigest(metadata.StableIdentity) {
		return ""
	}
	return metadata.StableIdentity
}

// matchOctoSessionMetadata reuses a mapping only after confirming the same
// stable native identity. The current authorization is recorded separately;
// changing it must not discard output pointers, receipts or other metadata.
func matchOctoSessionMetadata(mapping *ChannelSession, stableIdentity string, scope *ExecutionScope) (types.JSON, bool) {
	if mapping == nil || scope == nil || !validDigest(stableIdentity) {
		return nil, false
	}
	current := scopeFingerprint(scope)
	if !validDigest(current) {
		return nil, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(mapping.Metadata, &raw) != nil || raw == nil {
		return nil, false
	}
	stableOwner := octoStableOwnerDigest(stableIdentity, mapping.ID, mapping.SessionID)
	migrateOctoMetadataOwners(raw, stableOwner)

	var recordedScope string
	if value, ok := raw["execution_scope"]; !ok || json.Unmarshal(value, &recordedScope) != nil || !validDigest(recordedScope) {
		return nil, false
	}
	if version, ok := raw["version"]; ok {
		var number int
		if json.Unmarshal(version, &number) != nil || number != octoSessionMetadataVersion {
			return nil, false
		}
		var recordedIdentity string
		if value, ok := raw["stable_identity"]; !ok || json.Unmarshal(value, &recordedIdentity) != nil || recordedIdentity != stableIdentity {
			return nil, false
		}
		return octoSessionMetadataJSON(raw, stableIdentity, current)
	}
	// Legacy mappings did not record a stable identity. Upgrade only when the
	// exact authorization still matches; otherwise a new mapping is required.
	if _, hasIdentity := raw["stable_identity"]; hasIdentity || recordedScope != current {
		return nil, false
	}
	return octoSessionMetadataJSON(raw, stableIdentity, current)
}

func octoSessionMetadataJSON(
	raw map[string]json.RawMessage, stableIdentity, current string,
) (types.JSON, bool) {
	put := func(key string, value any) {
		encoded, err := json.Marshal(value)
		if err != nil {
			panic(err)
		}
		raw[key] = encoded
	}
	put("version", octoSessionMetadataVersion)
	put("stable_identity", stableIdentity)
	put("execution_scope", current)
	// The old proof name was only an authorization digest. History evidence
	// and project sources are verified individually instead.
	delete(raw, "legacy_scope")
	encoded, err := json.Marshal(raw)
	return types.JSON(encoded), err == nil
}

// Existing outputs and receipts were stamped with an authorization-dependent
// owner. The mapping itself already proves the native owner, so migrate only
// that field and preserve every other key and stable object identity.
func migrateOctoMetadataOwners(raw map[string]json.RawMessage, owner string) {
	for _, key := range []string{"octo_output_pointers_v1", "octo_recent_teams"} {
		value, ok := raw[key]
		if !ok {
			continue
		}
		var encoded string
		if json.Unmarshal(value, &encoded) != nil || encoded == "" {
			continue
		}
		var rows []map[string]json.RawMessage
		if json.Unmarshal([]byte(encoded), &rows) != nil || rows == nil {
			continue
		}
		changed := false
		for i := range rows {
			if _, ok := rows[i]["Owner"]; !ok {
				continue
			}
			ownerJSON, err := json.Marshal(owner)
			if err != nil {
				return
			}
			rows[i]["Owner"] = ownerJSON
			changed = true
		}
		if !changed {
			continue
		}
		data, err := json.Marshal(rows)
		if err != nil {
			continue
		}
		encodedValue, err := json.Marshal(string(data))
		if err != nil {
			continue
		}
		raw[key] = encodedValue
	}
}

func validOctoOwnerIdentity(raw []byte) (octoOwnerIdentity, error) {
	var owner octoOwnerIdentity
	if !validWebOwnerIdentity(raw) || json.Unmarshal(raw, &owner) != nil ||
		strings.TrimSpace(owner.AccountID) == "" || strings.TrimSpace(owner.BotUID) == "" {
		return octoOwnerIdentity{}, errors.New("invalid Octo owner identity")
	}
	return owner, nil
}
