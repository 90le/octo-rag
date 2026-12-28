package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	imWorkspaceProjectVersion = 1
	imWorkspaceProjectsKey    = "octo_workspace_projects_v1"
	imWorkspaceProjectsLimit  = 16 << 10
	imWorkspaceProjectPrefix  = "prj_"
)

var (
	// ErrWorkspaceNoProject lets an IM adapter keep the existing no-project
	// behavior for a legacy mapping. It is distinct from a conflict or a
	// malformed, multiply-bound or wrong-owner reference.
	ErrWorkspaceNoProject = errors.New("workspace project is not bound")
	imWorkspaceProjectID  = regexp.MustCompile("^prj_[0-9a-f]{64}$")
)

type imWorkspaceOwner struct {
	Version          int    `json:"version"`
	TenantID         uint64 `json:"tenant_id"`
	Channel          string `json:"channel"`
	ConnectionID     string `json:"connection_id"`
	AgentID          string `json:"agent_id"`
	AccountID        string `json:"account_id"`
	BotGeneration    string `json:"bot_generation"`
	Subject          string `json:"subject"`
	ConversationID   string `json:"conversation_id"`
	ConversationKind string `json:"conversation_kind"`
	SubchannelID     string `json:"subchannel_id,omitempty"`
	SessionID        string `json:"session_id"`
	MappingID        string `json:"mapping_id"`
	ScopeID          string `json:"scope_id"`
	StableIdentity   string `json:"stable_identity"`
}

func imWorkspaceOwnerDigest(identity types.IMWorkspaceIdentity) string {
	raw, _ := json.Marshal(imWorkspaceOwner{
		Version: 1, TenantID: identity.TenantID, Channel: "im", ConnectionID: identity.ConnectionID,
		AgentID: identity.AgentID, AccountID: identity.AccountID, BotGeneration: identity.BotGeneration,
		Subject: identity.Subject, ConversationID: identity.ConversationID, ConversationKind: identity.ConversationKind,
		SubchannelID: identity.SubchannelID, SessionID: identity.SessionID, MappingID: identity.MappingID,
		ScopeID: identity.ScopeID, StableIdentity: identity.StableIdentity,
	})
	return workspaceDigest(raw)
}

func workspaceScopeDigest(scope WorkspaceScope) string {
	raw, _ := json.Marshal(scope)
	return workspaceDigest(raw)
}

type imWorkspaceProjectBinding struct {
	ProjectID   string `json:"project_id"`
	OwnerDigest string `json:"owner_digest"`
	ScopeDigest string `json:"scope_digest"`
	StorageKey  string `json:"storage_key"`
}

type imWorkspaceProjectCatalog struct {
	Version  int                         `json:"version"`
	Projects []imWorkspaceProjectBinding `json:"projects"`
}

type imWorkspaceMapping struct {
	ID          string     `gorm:"column:id;primaryKey"`
	Platform    string     `gorm:"column:platform"`
	UserID      string     `gorm:"column:user_id"`
	ChatID      string     `gorm:"column:chat_id"`
	ThreadID    string     `gorm:"column:thread_id"`
	SessionID   string     `gorm:"column:session_id"`
	TenantID    uint64     `gorm:"column:tenant_id"`
	AgentID     string     `gorm:"column:agent_id"`
	IMChannelID string     `gorm:"column:im_channel_id"`
	Status      string     `gorm:"column:status"`
	Metadata    types.JSON `gorm:"column:metadata"`
	DeletedAt   gorm.DeletedAt
}

func (imWorkspaceMapping) TableName() string { return "im_channel_sessions" }

func imWorkspaceIdentityFromContext(ctx context.Context) (types.IMWorkspaceIdentity, error) {
	var zero types.IMWorkspaceIdentity
	if ctx == nil || ctx.Err() != nil {
		return zero, ErrWorkspaceUnavailable
	}
	principal, ok := types.PrincipalFromContext(ctx)
	if !ok || !principal.Valid() || principal.ActingVia != "" || principal.Type != types.PrincipalIMUser {
		return zero, ErrWorkspaceUnavailable
	}
	sessionID, _ := types.SessionIDFromContext(ctx)
	owner, _ := types.SessionTenantIDFromContext(ctx)
	activeTenant, activeOK := types.TenantIDFromContext(ctx)
	_, api := types.TenantAPIKeyScopeFromContext(ctx)
	delegated := collaboration.FromContext(ctx)
	if !activeOK || activeTenant != owner || owner == 0 || !workspaceID(sessionID) || api ||
		types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM ||
		(delegated != nil && (delegated.Child != nil || delegated.Closing)) || agentSandboxBlocked(ctx) {
		return zero, ErrWorkspaceUnavailable
	}
	native, ok := types.IMWorkspaceIdentityFromContext(ctx)
	if !ok || native.TenantID != owner || native.SessionID != sessionID || (!native.Delivery && !native.Project) ||
		strings.TrimSpace(native.Revision) == "" || !workspaceHash.MatchString(native.StableIdentity) ||
		!workspaceID(native.AgentID) || !workspaceID(native.Subject) || !workspaceID(native.ConnectionID) ||
		!workspaceID(native.MappingID) || !workspaceID(native.AccountID) || !workspaceID(native.BotGeneration) ||
		!workspaceID(native.ConversationID) || !workspaceID(native.ScopeID) ||
		principal.ID != fmt.Sprintf("%d:%s:octo:%s", owner, native.ConnectionID, native.Subject) {
		return zero, ErrWorkspaceUnavailable
	}
	switch native.ConversationKind {
	case "private":
		if native.SubchannelID != "" || native.ConversationID != native.Subject {
			return zero, ErrWorkspaceUnavailable
		}
	case "group":
		if native.SubchannelID != "" {
			return zero, ErrWorkspaceUnavailable
		}
	case "subchannel":
		if !workspaceID(native.SubchannelID) {
			return zero, ErrWorkspaceUnavailable
		}
	default:
		return zero, ErrWorkspaceUnavailable
	}
	return native, nil
}

func decodeIMWorkspaceMetadata(raw types.JSON) (map[string]json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return map[string]json.RawMessage{}, nil
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(raw, &metadata); err != nil || metadata == nil {
		return nil, ErrWorkspaceUnavailable
	}
	return metadata, nil
}

func imWorkspaceMetadataVersionCurrent(raw json.RawMessage) bool {
	var number int
	if json.Unmarshal(raw, &number) == nil {
		return number == 2
	}
	var text string
	return json.Unmarshal(raw, &text) == nil && text == "2"
}

func imWorkspaceStableIdentity(metadata map[string]json.RawMessage) (stable string, legacy bool, err error) {
	version, hasVersion := metadata["version"]
	recorded, hasStable := metadata["stable_identity"]
	if !hasStable {
		if hasVersion && imWorkspaceMetadataVersionCurrent(version) {
			return "", false, ErrWorkspaceUnavailable
		}
		return "", true, nil
	}
	if !hasVersion || !imWorkspaceMetadataVersionCurrent(version) ||
		json.Unmarshal(recorded, &stable) != nil || !workspaceHash.MatchString(stable) {
		return "", false, ErrWorkspaceUnavailable
	}
	if origin, ok := metadata["legacy_mapping_origin"]; ok {
		var marker string
		if json.Unmarshal(origin, &marker) != nil || marker != "1" {
			return "", false, ErrWorkspaceUnavailable
		}
		return stable, true, nil
	}
	// Older releases upgraded v1 rows in place without recording their
	// origin. Existing explicit bindings remain subject to full validation.
	if _, bound := metadata[imWorkspaceProjectsKey]; !bound {
		var origin string
		if json.Unmarshal(metadata["mapping_origin"], &origin) != nil || origin != "v2_native" {
			return stable, true, nil
		}
	}
	return stable, false, nil
}

func validateIMWorkspaceBinding(binding imWorkspaceProjectBinding) bool {
	return imWorkspaceProjectID.MatchString(binding.ProjectID) &&
		workspaceHash.MatchString(binding.OwnerDigest) &&
		workspaceHash.MatchString(binding.ScopeDigest) &&
		workspaceHash.MatchString(binding.StorageKey)
}

func decodeIMWorkspaceCatalog(metadata map[string]json.RawMessage) (imWorkspaceProjectCatalog, bool, error) {
	raw, present := metadata[imWorkspaceProjectsKey]
	if !present {
		return imWorkspaceProjectCatalog{}, false, nil
	}
	var encoded string
	if json.Unmarshal(raw, &encoded) != nil || encoded == "" || len(encoded) > imWorkspaceProjectsLimit {
		return imWorkspaceProjectCatalog{}, true, ErrWorkspaceUnavailable
	}
	decoder := json.NewDecoder(strings.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var catalog imWorkspaceProjectCatalog
	if decoder.Decode(&catalog) != nil || decoder.Decode(new(any)) != io.EOF ||
		catalog.Version != imWorkspaceProjectVersion || len(catalog.Projects) != 1 ||
		!validateIMWorkspaceBinding(catalog.Projects[0]) {
		return imWorkspaceProjectCatalog{}, true, ErrWorkspaceUnavailable
	}
	return catalog, true, nil
}

func encodeIMWorkspaceCatalog(binding imWorkspaceProjectBinding) (json.RawMessage, error) {
	raw, err := json.Marshal(imWorkspaceProjectCatalog{Version: imWorkspaceProjectVersion, Projects: []imWorkspaceProjectBinding{binding}})
	if err != nil || len(raw) > imWorkspaceProjectsLimit {
		return nil, ErrWorkspaceUnavailable
	}
	encoded, err := json.Marshal(string(raw))
	if err != nil {
		return nil, ErrWorkspaceUnavailable
	}
	return json.RawMessage(encoded), nil
}

func loadIMWorkspaceMapping(ctx context.Context, db *gorm.DB, identity types.IMWorkspaceIdentity, lock bool) (imWorkspaceMapping, error) {
	var mapping imWorkspaceMapping
	if db == nil {
		return mapping, ErrWorkspaceUnavailable
	}
	if lock && db.Name() == "sqlite" {
		// Upgrade the SQLite read snapshot to a writer before reading the row;
		// PostgreSQL uses FOR UPDATE below.
		update := db.WithContext(ctx).Model(&imWorkspaceMapping{}).
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", identity.MappingID, identity.TenantID).
			UpdateColumn("metadata", gorm.Expr("metadata"))
		if update.Error != nil || update.RowsAffected != 1 {
			return mapping, ErrWorkspaceUnavailable
		}
	}
	query := db.WithContext(ctx).Where(
		"id = ? AND tenant_id = ? AND session_id = ? AND im_channel_id = ? AND agent_id = ? AND platform = ? AND user_id = ? AND status = ?",
		identity.MappingID, identity.TenantID, identity.SessionID, identity.ConnectionID, identity.AgentID, "octo", identity.Subject, "active",
	)
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := query.Take(&mapping).Error; err != nil {
		return mapping, ErrWorkspaceUnavailable
	}
	if mapping.ID != identity.MappingID || mapping.TenantID != identity.TenantID || mapping.SessionID != identity.SessionID ||
		mapping.IMChannelID != identity.ConnectionID || mapping.AgentID != identity.AgentID || mapping.Platform != "octo" ||
		mapping.UserID != identity.Subject || mapping.Status != "active" {
		return imWorkspaceMapping{}, ErrWorkspaceUnavailable
	}
	switch identity.ConversationKind {
	case "private":
		if mapping.ChatID != "" || mapping.ThreadID != "" {
			return imWorkspaceMapping{}, ErrWorkspaceUnavailable
		}
	case "group":
		if mapping.ChatID != identity.ConversationID || mapping.ThreadID != "" {
			return imWorkspaceMapping{}, ErrWorkspaceUnavailable
		}
	case "subchannel":
		if mapping.ChatID != identity.ConversationID+"____"+identity.SubchannelID || mapping.ThreadID != identity.SubchannelID {
			return imWorkspaceMapping{}, ErrWorkspaceUnavailable
		}
	default:
		return imWorkspaceMapping{}, ErrWorkspaceUnavailable
	}
	return mapping, nil
}

func loadIMWorkspaceBindingState(ctx context.Context, db *gorm.DB, identity types.IMWorkspaceIdentity, lock bool) (map[string]json.RawMessage, bool, error) {
	mapping, err := loadIMWorkspaceMapping(ctx, db, identity, lock)
	if err != nil {
		return nil, false, err
	}
	metadata, err := decodeIMWorkspaceMetadata(mapping.Metadata)
	if err != nil {
		return nil, false, err
	}
	stable, legacy, err := imWorkspaceStableIdentity(metadata)
	if err != nil || stable != "" && stable != identity.StableIdentity {
		return nil, false, ErrWorkspaceUnavailable
	}
	return metadata, legacy, nil
}

func (a workspaceAccess) resolveIMWorkspaceBinding(ctx context.Context, db *gorm.DB, identity types.IMWorkspaceIdentity, lock bool) (imWorkspaceProjectBinding, error) {
	metadata, legacy, err := loadIMWorkspaceBindingState(ctx, db, identity, lock)
	if err != nil {
		return imWorkspaceProjectBinding{}, err
	}
	catalog, present, err := decodeIMWorkspaceCatalog(metadata)
	if err != nil {
		return imWorkspaceProjectBinding{}, err
	}
	if !present {
		return imWorkspaceProjectBinding{}, ErrWorkspaceNoProject
	}
	if legacy || catalog.Projects[0].OwnerDigest != imWorkspaceOwnerDigest(identity) {
		return imWorkspaceProjectBinding{}, ErrWorkspaceUnavailable
	}
	return catalog.Projects[0], nil
}

func newIMWorkspaceProjectID() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return imWorkspaceProjectPrefix + hex.EncodeToString(random[:]), nil
}

func imWorkspaceStorageKey(files interfaces.FileService, initialize bool) (string, error) {
	driver, ok := files.(workspaceDriver)
	if !ok || !driver.SupportsWorkspaceObjects() {
		return "", ErrWorkspaceUnavailable
	}
	key := driver.WorkspaceStoreKey(initialize)
	if !workspaceHash.MatchString(key) {
		return "", ErrWorkspaceUnavailable
	}
	return key, nil
}

func (a workspaceAccess) persistIMWorkspaceBinding(ctx context.Context, db *gorm.DB, identity types.IMWorkspaceIdentity, candidate imWorkspaceProjectBinding) (imWorkspaceProjectBinding, error) {
	var stored imWorkspaceProjectBinding
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		metadata, legacy, err := loadIMWorkspaceBindingState(ctx, tx, identity, true)
		if err != nil {
			return err
		}
		catalog, present, err := decodeIMWorkspaceCatalog(metadata)
		if err != nil {
			return err
		}
		if present {
			if catalog.Projects[0].OwnerDigest != imWorkspaceOwnerDigest(identity) {
				return ErrWorkspaceUnavailable
			}
			stored = catalog.Projects[0]
			return nil
		}
		if legacy {
			return ErrWorkspaceNoProject
		}
		if !validateIMWorkspaceBinding(candidate) || candidate.OwnerDigest != imWorkspaceOwnerDigest(identity) {
			return ErrWorkspaceUnavailable
		}
		encoded, err := encodeIMWorkspaceCatalog(candidate)
		if err != nil {
			return err
		}
		metadata[imWorkspaceProjectsKey] = encoded
		raw, err := json.Marshal(metadata)
		if err != nil || len(raw) > 1<<20 {
			return ErrWorkspaceUnavailable
		}
		update := tx.Model(&imWorkspaceMapping{}).
			Where("id = ? AND tenant_id = ? AND session_id = ? AND im_channel_id = ? AND agent_id = ? AND platform = ? AND user_id = ? AND status = ? AND deleted_at IS NULL",
				identity.MappingID, identity.TenantID, identity.SessionID, identity.ConnectionID, identity.AgentID, "octo", identity.Subject, "active").
			UpdateColumn("metadata", types.JSON(raw))
		if update.Error != nil || update.RowsAffected != 1 {
			return ErrWorkspaceUnavailable
		}
		stored = candidate
		return nil
	})
	if err != nil {
		return imWorkspaceProjectBinding{}, err
	}
	return stored, nil
}

func (a workspaceAccess) openIMWorkspaceBinding(ctx context.Context, db *gorm.DB, files interfaces.FileService,
	identity types.IMWorkspaceIdentity, binding imWorkspaceProjectBinding,
) (*WorkspaceManifestStore, WorkspaceScope, error) {
	if db == nil || files == nil || a.admit == nil || !validateIMWorkspaceBinding(binding) ||
		binding.OwnerDigest != imWorkspaceOwnerDigest(identity) {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	actor, err := a.actor(ctx, db.WithContext(ctx), binding.ProjectID)
	if err != nil || actor.scope.Channel != "im" || workspaceScopeDigest(actor.scope) != binding.ScopeDigest {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	key, err := imWorkspaceStorageKey(files, false)
	if err != nil || key != binding.StorageKey {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	return a.openActor(ctx, db, files, binding.ProjectID, actor)
}

// ResolveIMWorkspaceProject returns only the server-issued project locator
// persisted for this verified native mapping. It does not grant access; the
// caller must still open and authorize the project.
func ResolveIMWorkspaceProject(ctx context.Context, db *gorm.DB) (string, error) {
	if db == nil {
		return "", ErrWorkspaceUnavailable
	}
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil {
		return "", ErrWorkspaceUnavailable
	}
	a := workspaceAccess{}
	binding, err := a.resolveIMWorkspaceBinding(ctx, db, identity, false)
	if errors.Is(err, ErrWorkspaceNoProject) {
		return "", ErrWorkspaceNoProject
	}
	if err != nil {
		return "", ErrWorkspaceUnavailable
	}
	return binding.ProjectID, nil
}

// OpenIMWorkspaceProject opens the project already bound to this native Octo
// mapping. A legacy mapping without a project returns ErrWorkspaceNoProject.
func OpenIMWorkspaceProject(ctx context.Context, db *gorm.DB, files interfaces.FileService,
	shares access.SharedAgentFileLookup, admit WorkspaceAdmission,
) (*WorkspaceManifestStore, WorkspaceScope, error) {
	if db == nil || files == nil || admit == nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	a := workspaceAccess{shares: shares, admit: admit}
	binding, err := a.resolveIMWorkspaceBinding(ctx, db, identity, false)
	if errors.Is(err, ErrWorkspaceNoProject) {
		return nil, WorkspaceScope{}, ErrWorkspaceNoProject
	}
	if err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	return a.openIMWorkspaceBinding(ctx, db, files, identity, binding)
}

// EnsureIMWorkspaceProject opens an existing project or allocates one under
// the mapping row lock for a current v2 native identity. Legacy no-project
// mappings remain degraded and return ErrWorkspaceNoProject.
func EnsureIMWorkspaceProject(ctx context.Context, db *gorm.DB, files interfaces.FileService,
	shares access.SharedAgentFileLookup, admit WorkspaceAdmission,
) (*WorkspaceManifestStore, WorkspaceScope, error) {
	if db == nil || files == nil || admit == nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	a := workspaceAccess{shares: shares, admit: admit}
	binding, err := a.resolveIMWorkspaceBinding(ctx, db, identity, false)
	if err == nil {
		return a.openIMWorkspaceBinding(ctx, db, files, identity, binding)
	}
	if !errors.Is(err, ErrWorkspaceNoProject) {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	if _, legacy, stateErr := loadIMWorkspaceBindingState(ctx, db, identity, false); stateErr != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	} else if legacy {
		return nil, WorkspaceScope{}, ErrWorkspaceNoProject
	}

	projectID, err := newIMWorkspaceProjectID()
	if err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	actor, err := a.actor(ctx, db.WithContext(ctx), projectID)
	if err != nil || actor.scope.Channel != "im" {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	if _, _, err = a.openActor(ctx, db, files, projectID, actor); err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	storageKey, err := imWorkspaceStorageKey(files, true)
	if err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	candidate := imWorkspaceProjectBinding{
		ProjectID: projectID, OwnerDigest: imWorkspaceOwnerDigest(identity),
		ScopeDigest: workspaceScopeDigest(actor.scope), StorageKey: storageKey,
	}
	stored, err := a.persistIMWorkspaceBinding(ctx, db, identity, candidate)
	if errors.Is(err, ErrWorkspaceNoProject) {
		return nil, WorkspaceScope{}, ErrWorkspaceNoProject
	}
	if err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	return a.openIMWorkspaceBinding(ctx, db, files, identity, stored)
}
