package im

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

const octoSessionMetadataVersion = 2

type octoOwnerIdentity struct {
	AccountID string `json:"account_id"`
	BotUID    string `json:"bot_uid"`
}

const octoLegacyEmptyOwnerGeneration = "legacy-empty-owner-generation-v1"

// Rows migrated before owner_identity_generation existed keep the column's
// empty default. Treat only that exact value as a controlled legacy
// generation. Callers still have to prove the current locked channel row and
// credentials match before using it.
func octoOwnerGeneration(value string) (token string, legacy bool, ok bool) {
	if value == "" {
		return octoLegacyEmptyOwnerGeneration, true, true
	}
	if strings.TrimSpace(value) != value {
		return "", false, false
	}
	return value, false, true
}

func octoOwnerGenerationKey(value string) string {
	token, _, ok := octoOwnerGeneration(value)
	if !ok {
		return ""
	}
	return token
}

func octoOwnerGenerationMatches(left, right string) bool {
	leftToken, leftLegacy, leftOK := octoOwnerGeneration(left)
	rightToken, rightLegacy, rightOK := octoOwnerGeneration(right)
	return leftOK && rightOK && leftToken == rightToken && leftLegacy == rightLegacy
}

type octoStableSessionIdentity struct {
	Version               int    `json:"version"`
	TenantID              uint64 `json:"tenant_id"`
	ConnectionID          string `json:"connection_id"`
	AgentID               string `json:"agent_id"`
	AccountID             string `json:"account_id"`
	BotUID                string `json:"bot_uid"`
	BotGeneration         string `json:"bot_generation"`
	LegacyOwnerGeneration bool   `json:"legacy_owner_generation,omitempty"`
	UserID                string `json:"user_id"`
	ChatID                string `json:"chat_id"`
	Conversation          string `json:"conversation"`
	ConversationID        string `json:"conversation_id"`
	SubchannelID          string `json:"subchannel_id"`
	ThreadID              string `json:"thread_id"`
	ScopeID               string `json:"scope_id"`
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// octoCanonicalSubarea folds the native Octo fields into one room identity.
// Real transport messages put the subarea in Extra["octo_subarea_id"] and
// leave ThreadID empty, while some internally rebuilt messages carry only
// ThreadID. Both forms are equivalent; conflicting or non-canonical values
// are rejected instead of silently choosing one track.
func octoCanonicalSubarea(msg *IncomingMessage) (string, bool) {
	if msg == nil || msg.Platform != platformOcto {
		return "", false
	}
	extra := ""
	if msg.Extra != nil {
		extra = msg.Extra["octo_subarea_id"]
	}
	if strings.TrimSpace(extra) != extra || strings.TrimSpace(msg.ThreadID) != msg.ThreadID {
		return "", false
	}
	if extra != "" && msg.ThreadID != "" && extra != msg.ThreadID {
		return "", false
	}
	subarea := extra
	if subarea == "" {
		subarea = msg.ThreadID
	}
	if msg.ChatType == ChatTypeDirect && subarea != "" {
		return "", false
	}
	return subarea, true
}

func sameOctoSubarea(left, right *IncomingMessage) bool {
	leftSubarea, leftOK := octoCanonicalSubarea(left)
	rightSubarea, rightOK := octoCanonicalSubarea(right)
	return leftOK && rightOK && leftSubarea == rightSubarea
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
		msg.executionScope == nil {
		return "", ErrScopeDenied
	}
	generation, legacyGeneration, generationOK := octoOwnerGeneration(msg.octoIdentityGeneration)
	if !generationOK ||
		strings.TrimSpace(msg.executionScope.ScopeID) == "" ||
		(msg.executionScope.AccountID != "" && msg.executionScope.AccountID != owner.AccountID) {
		return "", ErrScopeDenied
	}
	subarea, ok := octoCanonicalSubarea(msg)
	if !ok {
		return "", ErrScopeDenied
	}
	identity := octoStableSessionIdentity{
		Version: 1, TenantID: tenantID, ConnectionID: channelID, AgentID: agentID,
		AccountID: owner.AccountID, BotUID: owner.BotUID, BotGeneration: generation, LegacyOwnerGeneration: legacyGeneration,
		// Keep the historical native representation (empty ThreadID and
		// SubchannelID carrying the subarea) so existing v2 mappings retain
		// their stable identity while dual-track messages hash identically.
		UserID: msg.UserID, ChatID: msg.ChatID, ScopeID: msg.executionScope.ScopeID,
	}
	switch msg.ChatType {
	case ChatTypeDirect:
		if msg.Extra["octo_group_id"] != "" || subarea != "" {
			return "", ErrScopeDenied
		}
		identity.Conversation = "private"
		identity.ConversationID = msg.UserID
	case ChatTypeGroup:
		identity.ConversationID = msg.Extra["octo_group_id"]
		if strings.TrimSpace(identity.ConversationID) == "" {
			return "", ErrScopeDenied
		}
		if subarea != "" {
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
	encoded, ok := octoSessionMetadataJSON(map[string]json.RawMessage{
		"mapping_origin": json.RawMessage(`"v2_native"`),
	}, stableIdentity, scopeFingerprint(scope))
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
		Version        json.RawMessage `json:"version"`
		StableIdentity string          `json:"stable_identity"`
	}
	if json.Unmarshal(raw, &metadata) != nil || !octoMetadataVersionIsCurrent(metadata.Version) ||
		!validDigest(metadata.StableIdentity) {
		return ""
	}
	return metadata.StableIdentity
}

func octoMetadataExecutionScope(raw []byte) string {
	var metadata map[string]json.RawMessage
	if json.Unmarshal(raw, &metadata) != nil {
		return ""
	}
	var scope string
	if value, ok := metadata["execution_scope"]; ok && json.Unmarshal(value, &scope) == nil && validDigest(scope) {
		return scope
	}
	return ""
}

func octoMetadataCheckpointScope(raw []byte) string {
	var metadata map[string]json.RawMessage
	if json.Unmarshal(raw, &metadata) != nil {
		return ""
	}
	var scope string
	if value, ok := metadata["legacy_checkpoint_scope"]; ok &&
		json.Unmarshal(value, &scope) == nil && validDigest(scope) {
		return scope
	}
	return ""
}

func octoMetadataVersionIsCurrent(raw json.RawMessage) bool {
	var number int
	if json.Unmarshal(raw, &number) == nil {
		return number == octoSessionMetadataVersion
	}
	var text string
	return json.Unmarshal(raw, &text) == nil && text == strconv.Itoa(octoSessionMetadataVersion)
}

// matchOctoSessionMetadata reuses a mapping only after confirming the same
// stable native identity. The current authorization is recorded separately;
// changing it must not discard output pointers, receipts or other metadata.
func matchOctoSessionMetadata(
	mapping *ChannelSession, stableIdentity string, scope *ExecutionScope, legacyOwnershipProven bool,
) (types.JSON, bool) {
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
	// Preserve the last pre-upgrade authorization stamp as a compatibility
	// hint only for locating checkpoints created by older releases. It is
	// never used as an authorization decision.
	if _, hasHint := raw["legacy_checkpoint_scope"]; !hasHint {
		if value, ok := raw["execution_scope"]; ok {
			var prior string
			if json.Unmarshal(value, &prior) == nil && validDigest(prior) {
				raw["legacy_checkpoint_scope"], _ = json.Marshal(prior)
			}
		}
	}

	if version, ok := raw["version"]; ok {
		if !octoMetadataVersionIsCurrent(version) {
			return nil, false
		}
		var recordedIdentity string
		if value, ok := raw["stable_identity"]; !ok || json.Unmarshal(value, &recordedIdentity) != nil || recordedIdentity != stableIdentity {
			return nil, false
		}
		return octoSessionMetadataJSON(raw, stableIdentity, current)
	}
	// A v1 mapping had no stable identity. If its authorization stamp still
	// matches, it can upgrade directly. If only unrelated authorization fields
	// changed, the caller must prove that the native channel, user, Agent and
	// ScopeID still describe the same original scope before upgrading in place.
	if _, hasIdentity := raw["stable_identity"]; hasIdentity {
		return nil, false
	}
	var recorded string
	exact := false
	if value, ok := raw["execution_scope"]; ok &&
		json.Unmarshal(value, &recorded) == nil && recorded == current {
		exact = true
	}
	if !exact && !legacyOwnershipProven {
		return nil, false
	}
	delete(raw, "mapping_origin")
	raw["legacy_mapping_origin"] = json.RawMessage(`"1"`)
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
	// Existing authorization checks decode metadata as map[string]string.
	// Keep every top-level value a string so the v2 marker cannot make an
	// otherwise unchanged scope appear invalid. Readers also accept the
	// numeric form used briefly by unreleased candidates.
	put("version", strconv.Itoa(octoSessionMetadataVersion))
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
