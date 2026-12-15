package octointegration

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const relayConfirmationTTL = 5 * time.Minute

type relayGrant struct {
	TenantID    uint64
	TargetID    string
	Revision    int64
	GrantDigest string
}

func (relayGrant) TableName() string { return "octo_relay_grants" }

func relayAdmin(ctx context.Context, tenant uint64) string {
	actor, ok := types.UserIDFromContext(ctx)
	caller := types.CallerFromContext(ctx)
	_, apiKey := types.TenantAPIKeyScopeFromContext(ctx)
	if !ok || apiKey || tenant == 0 || tenant != caller.TenantID || actor != caller.UserID || !caller.Role.HasPermission(types.TenantRoleAdmin) {
		return ""
	}
	return actor
}

// The signature is scoped to this actor and draft. The digest also binds
// the tenant, destination, credential, rule, source scopes and live roster.
func relayConfirmation(actor, digest string, revision, expiry int64) string {
	key := utils.GetAESKey()
	if actor == "" || len(key) != 32 {
		return ""
	}
	derive := hmac.New(sha256.New, key)
	_, _ = derive.Write([]byte("octo/relay/enable/v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	stamp := strconv.FormatInt(expiry, 10)
	_, _ = mac.Write([]byte(relayDigest(actor, digest, strconv.FormatInt(revision, 10), stamp)))
	return stamp + "." + hex.EncodeToString(mac.Sum(nil))
}

func relayConfirmationExpiry(token string) int64 {
	stamp, signature, ok := strings.Cut(token, ".")
	if !ok || len(signature) != sha256.Size*2 {
		return 0
	}
	expiry, err := strconv.ParseInt(stamp, 10, 64)
	now := time.Now().Unix()
	if err != nil || expiry <= now || expiry > now+int64(relayConfirmationTTL/time.Second) {
		return 0
	}
	return expiry
}

// EnableRelayTarget binds a single admin action to the current preflight.
// Legacy clients still submit separate acknowledgements. Never mix protocols.
func (h *Handler) EnableRelayTarget(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	workspace, id := tenant(c), c.Param("target_id")
	if relayAdmin(ctx, workspace) == "" {
		respond(c, 0, nil, access.ErrForbidden)
		return
	}
	var req struct {
		Revision     int64      `json:"revision"`
		Confirmation string     `json:"confirmation_token"`
		Enable       *bool      `json:"enable"`
		Readonly     *bool      `json:"confirm_readonly"`
		Audience     *bool      `json:"confirm_audience"`
		Context      *bool      `json:"confirm_context"`
		Candidate    *RelayRule `json:"candidate_rule"`
	}
	if !relayBody(c, &req) {
		return
	}
	valid := req.Readonly != nil && *req.Readonly && req.Audience != nil && *req.Audience
	if req.Enable != nil {
		valid = *req.Enable && req.Readonly == nil && req.Audience == nil && req.Context == nil
	}
	if !validID(id) || req.Revision < 1 || !valid || req.Confirmation == "" {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	if relayConfirmationExpiry(req.Confirmation) == 0 {
		respond(c, 0, nil, errStalePreview)
		return
	}
	if req.Enable == nil && (req.Context == nil || !*req.Context) {
		view, err := h.store.Relay(nil).readRule(ctx, workspace, id)
		if err != nil {
			respond(c, 0, nil, err)
			return
		}
		if req.Candidate != nil {
			view.Rule = req.Candidate
		}
		if view.Rule != nil && view.Rule.BusinessContext != "" {
			respond(c, 0, nil, ErrInvalid)
			return
		}
	}
	data, err := h.probeTarget(ctx, workspace, id, req.Revision, req.Confirmation, req.Candidate)
	respond(c, http.StatusOK, data, err)
}

type relayAffectedScope struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type relaySnapshot struct {
	connection         Connection
	connectionRevision string
	scopes             []relayAffectedScope
	digest             string
	blocked            string
}

type relaySourceBinding struct {
	channel, agent, digest string
}

func relaySourceBindings(db *gorm.DB, tenant uint64, scopes []Scope, lock bool) ([]string, error) {
	b, err := verifiedSourceBindings(db, tenant, scopes, lock)
	if err != nil {
		return nil, err
	}
	var digests []string
	for _, v := range b {
		digests = append(digests, v.digest)
	}
	return digests, nil
}

// IM credentials are normally decoded by im.Credentials.Scan. Avoid importing
// the IM service here (it consumes this package) and read only its two Octo
// references with the same strict secret decoder. Never return credentials.
func verifiedSourceBindings(db *gorm.DB, tenant uint64, scopes []Scope, lock bool) ([]relaySourceBinding, error) {
	var rows []struct {
		ID          string
		AgentID     string
		Credentials types.JSON
	}
	query := db.Table("im_channels").Select("id, agent_id, credentials").
		Where("tenant_id = ? AND platform = ? AND enabled = ? AND deleted_at IS NULL", tenant, "octo", true)
	if lock {
		query = query.Clauses(clause.Locking{Strength: "SHARE"})
	}
	if err := query.Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	accounts := map[string]relaySourceBinding{}
	for _, scope := range scopes {
		accounts[scope.AccountID] = relaySourceBinding{}
	}
	// Shared rules can cover many areas. Load each account once even if
	// multiple groups and subareas use the same channel.
	var connections []Connection
	lookup := db
	if lock {
		lookup = db.Clauses(clause.Locking{Strength: "SHARE"})
	}
	if err := lookup.Where("tenant_id = ? AND account_id IN ?", tenant, slices.Collect(maps.Keys(accounts))).
		Order("account_id").Find(&connections).Error; err != nil {
		return nil, err
	}
	byAccount := make(map[string]*Connection, len(connections))
	for i := range connections {
		byAccount[connections[i].AccountID] = &connections[i]
	}
	for _, row := range rows {
		var ref struct {
			Account string `json:"account_id"`
			Bot     string `json:"bot_uid"`
		}
		if json.Unmarshal(row.Credentials, &ref) != nil {
			return nil, ErrIdentityUnverified
		}
		account, err := utils.DecryptStoredSecret(ref.Account)
		if err != nil {
			return nil, ErrIdentityUnverified
		}
		previous, needed := accounts[account]
		if !needed {
			continue
		}
		bot, err := utils.DecryptStoredSecret(ref.Bot)
		if err != nil || previous.digest != "" || !validID(row.ID) || !validID(row.AgentID) || !validID(bot) {
			return nil, ErrIdentityUnverified
		}
		conn := byAccount[account]
		if conn == nil {
			return nil, ErrIdentityUnverified
		}
		identity := conn.trustedIdentity()
		if identity == nil || identity.BotUID != bot || !strings.HasPrefix(conn.Token, utils.EncPrefix) {
			return nil, ErrIdentityUnverified
		}
		accounts[account] = relaySourceBinding{row.ID, row.AgentID, relayDigest(row.ID, row.AgentID, account, bot, identity.OwnerUID, conn.Token)}
	}
	var sources []relaySourceBinding
	for _, scope := range scopes {
		if accounts[scope.AccountID].digest == "" {
			return nil, ErrIdentityUnverified
		}
		sources = append(sources, accounts[scope.AccountID])
	}
	return sources, nil
}

// Read all authorization inputs again after the platform request. Lock local
// rows only while committing a change, never across remote I/O.
func loadRelaySnapshot(ctx context.Context, db *gorm.DB, t RelayTarget, audience string, lock bool, candidate *RelayRule) (relaySnapshot, error) {
	var out relaySnapshot
	query := func() *gorm.DB {
		if lock {
			return db.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		return db
	}
	var latest RelayTarget
	if err := query().Where("tenant_id = ? AND id = ?", t.TenantID, t.ID).Take(&latest).Error; err != nil {
		return out, err
	}
	if latest != t {
		return out, errStalePreview
	}
	view, err := NewStore(db).Relay(nil).readRule(ctx, t.TenantID, t.ID)
	if err != nil {
		return out, err
	}
	if view.Revision != t.Revision || view.Rule == nil {
		return out, errStalePreview
	}
	if candidate != nil {
		if !t.Enabled || !candidate.valid() {
			return out, ErrInvalid
		}
		view.Rule = candidate
	}
	if view.Rule.expired(time.Now()) {
		return out, ErrInvalid
	}
	if err := query().Where("tenant_id = ? AND account_id = ?", t.TenantID, t.AccountID).Take(&out.connection).Error; err != nil {
		return out, err
	}
	out.connectionRevision, err = connectionRevision(db, t)
	if err != nil {
		return out, err
	}
	var scopes []Scope
	if err := query().Where("tenant_id = ? AND id IN ?", t.TenantID, view.Rule.ScopeIDs).Order("id").Find(&scopes).Error; err != nil {
		return out, err
	}
	if err := validateRelayScopes(db, t, view.Rule.ScopeIDs); err != nil {
		return out, err
	}
	rule, err := json.Marshal(view.Rule)
	if err != nil {
		return out, err
	}
	// The decision grants Bot-authored knowledge questions only. Any future
	// expansion of the disclosure policy needs a distinct policy version.
	fields := []string{
		"bot-only/read-only/v1", strconv.FormatUint(t.TenantID, 10), t.ID, t.AccountID, t.GroupID, t.BotUID,
		out.connectionRevision, relayDigest(out.connection.Token), audience, string(rule),
	}
	for _, scope := range scopes {
		fields = append(fields, scope.ID, scope.AccountID, scope.GroupID, scope.SubareaID, scope.DisplayName)
		out.scopes = append(out.scopes, relayAffectedScope{scope.ID, scope.DisplayName})
	}
	if view.Rule.Strategy == "local_only" {
		out.blocked = "local_only"
		return out, nil
	}
	sources, err := relaySourceBindings(db, t.TenantID, scopes, lock)
	if errors.Is(err, ErrIdentityUnverified) {
		out.blocked = "source_unavailable"
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.digest = relayDigest(append(fields, sources...)...)
	return out, nil
}

func (h *Handler) finishRelayProbe(ctx context.Context, t RelayTarget, conn *Connection, audience, confirmation string, result gin.H, candidate *RelayRule) (gin.H, error) {
	actor := relayAdmin(ctx, t.TenantID)
	err := h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		snap, err := loadRelaySnapshot(ctx, tx, t, audience, confirmation != "", candidate)
		if err != nil {
			return err
		}
		if snap.connection.Token != conn.Token || !snap.connection.UpdatedAt.Equal(conn.UpdatedAt) || !bytes.Equal(snap.connection.VerifiedIdentity, conn.VerifiedIdentity) {
			return errStalePreview
		}
		if confirmation == "" {
			if actor != "" {
				result["affected_scopes"] = snap.scopes
				if snap.blocked != "" {
					result["blocked_reason"] = snap.blocked
				} else if !t.Enabled || candidate != nil {
					expiry := time.Now().Add(relayConfirmationTTL).Unix()
					result["confirmation_token"] = relayConfirmation(actor, snap.digest, t.Revision, expiry)
					result["expires_at"] = expiry
				}
			} else {
				result["blocked_reason"] = "admin_required"
			}
			return relayEvent(ctx, tx, t.TenantID, t.ID, t.Revision, "preflight")
		}
		expiry := relayConfirmationExpiry(confirmation)
		if expiry == 0 || t.Enabled != (candidate != nil) || snap.digest == "" || !hmac.Equal([]byte(confirmation), []byte(relayConfirmation(actor, snap.digest, t.Revision, expiry))) {
			return errStalePreview
		}
		next := t.Revision + 1
		values := map[string]any{"enabled": true, "revision": next, "connection_revision": snap.connectionRevision}
		// Keep the approved revision live until confirmation and grant insertion succeed atomically.
		encoded, err := encodeRelayRule(tx, t, candidate, true)
		if err != nil {
			return err
		}
		values["rule_json"] = encoded
		changed := tx.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ? AND revision = ? AND enabled = ?", t.TenantID, t.ID, t.Revision, t.Enabled).
			Updates(values)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return errStalePreview
		}
		if err := tx.Create(&relayGrant{t.TenantID, t.ID, next, snap.digest}).Error; err != nil {
			return err
		}
		result = gin.H{"enabled": true, "revision": next}
		return relayEvent(ctx, tx, t.TenantID, t.ID, next, "enabled")
	})
	return result, err
}

// CheckRelayGrant compares the currently enabled revision with a fresh target
// roster. The channel must independently check the caller, role and exact scope.
func (s *Store) CheckRelayGrant(ctx context.Context, t RelayTarget, audienceDigest string) error {
	if !t.Enabled || t.TenantID == 0 || t.Revision < 1 || !validID(t.ID) || audienceDigest == "" {
		return ErrRelayDenied
	}
	db := s.db.WithContext(ctx)
	snap, err := loadRelaySnapshot(ctx, db, t, audienceDigest, false, nil)
	if errors.Is(err, errStalePreview) {
		return ErrRelayDenied
	}
	if errors.Is(err, ErrInvalid) || errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrRelayRevoked
	}
	if err != nil {
		return err
	}
	if snap.digest == "" {
		return ErrRelayRevoked
	}
	var grant relayGrant
	err = db.Table("octo_relay_grants g").Select("g.*").
		Joins("JOIN octo_relay_targets t ON t.tenant_id = g.tenant_id AND t.id = g.target_id AND t.revision = g.revision").
		Where("g.tenant_id = ? AND g.target_id = ? AND g.revision = ? AND t.enabled = ?", t.TenantID, t.ID, t.Revision, true).Take(&grant).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrRelayRevoked
	}
	if err != nil {
		return err
	}
	if snap.connectionRevision != t.ConnectionRevision || grant.GrantDigest != snap.digest {
		return ErrRelayRevoked
	}
	return ctx.Err()
}
