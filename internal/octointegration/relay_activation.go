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
	"math"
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

// EnableRelayTarget binds the reviewed purpose and audience to a fresh
// administrator preflight. Old clients can authorize only the old policy.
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
		Revision       int64   `json:"revision"`
		Confirmation   string  `json:"confirmation_token"`
		ConsultExpired bool    `json:"consult_expired"`
		Purpose        *string `json:"purpose"`
		AudiencePolicy *string `json:"audience_policy"`
		Readonly       *bool   `json:"confirm_readonly"`
		Audience       *bool   `json:"confirm_audience"`
		Context        *bool   `json:"confirm_context"`
	}
	if !relayBody(c, &req) {
		return
	}
	if !validID(id) || req.Revision < 1 || req.Revision == math.MaxInt64 || req.Confirmation == "" {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	if relayConfirmationExpiry(req.Confirmation) == 0 {
		respond(c, 0, nil, errStalePreview)
		return
	}
	view, err := h.store.Relay(nil).editableRule(ctx, workspace, id)
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	if view.Revision != req.Revision || view.Rule == nil || (view.Enabled && !view.Pending) {
		respond(c, 0, nil, errStalePreview)
		return
	}
	rule := view.Rule
	if req.Purpose == nil && req.AudiencePolicy == nil {
		if req.ConsultExpired || rule.ConsultExpired || rule.Purpose != "" || rule.AudiencePolicy == "group" || req.Readonly == nil || !*req.Readonly ||
			req.Audience == nil || !*req.Audience || (rule.BusinessContext != "" && (req.Context == nil || !*req.Context)) {
			respond(c, 0, nil, ErrInvalid)
			return
		}
	} else if req.Readonly != nil || req.Audience != nil || req.Context != nil ||
		req.ConsultExpired != rule.ConsultExpired || (req.Purpose != nil && *req.Purpose != rule.Purpose) || req.AudiencePolicy == nil || *req.AudiencePolicy != rule.audience() {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	data, err := h.probeTarget(ctx, workspace, id, req.Revision, req.Confirmation)
	respond(c, http.StatusOK, data, err)
}

type relayAffectedScope struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

func (r RelayRule) audience() string {
	if r.AudiencePolicy == "group" {
		return "group"
	}
	return "strict"
}

type relaySnapshot struct {
	rule               *RelayRule
	pending            bool
	connection         Connection
	connectionRevision string
	scopes             []relayAffectedScope
	digest             string
	blocked            string
}

// IM credentials are normally decoded by im.Credentials.Scan. Avoid importing
// the IM service here (it consumes this package) and read only its two Octo
// references with the same strict secret decoder. Never return credentials.
func relaySourceBindings(db *gorm.DB, tenant uint64, scopes []Scope, lock bool) ([]string, error) {
	return relaySourceAgentBindings(db, tenant, scopes, lock, "", nil)
}

var errRelayChannelOff = errors.New("relay channel policy unavailable")

// Unlike the live IM Credentials scanner, this projection reads raw JSON.
// Only decode the policy. Never pass bot credentials to the policy callback.
func relayChannelAllowed(raw []byte, policy func(map[string]any) bool) bool {
	if policy == nil {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return false
	}
	cfg := map[string]any{}
	if value, exists := obj["collaboration"]; exists {
		var fields map[string]any
		if json.Unmarshal(value, &fields) != nil || fields == nil {
			return false
		}
		if value, ok := fields["mode"]; ok {
			mode, ok := value.(string)
			if !ok {
				return false
			}
			plain, err := utils.DecryptStoredSecret(mode)
			if err != nil || plain == "" {
				return false
			}
			fields["mode"] = plain
		}
		cfg["collaboration"] = fields
	}
	return policy(cfg)
}

func relaySourceAgentBindings(db *gorm.DB, tenant uint64, scopes []Scope, lock bool, agent string, policy func(map[string]any) bool) ([]string, error) {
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
	accounts := map[string]string{}
	for _, scope := range scopes {
		accounts[scope.AccountID] = ""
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
		if err != nil || previous != "" || !validID(row.ID) || !validID(row.AgentID) || !validID(bot) || (agent != "" && row.AgentID != agent) {
			return nil, ErrIdentityUnverified
		}
		if agent != "" && !relayChannelAllowed(row.Credentials, policy) {
			return nil, errRelayChannelOff
		}
		conn := byAccount[account]
		if conn == nil {
			return nil, ErrIdentityUnverified
		}
		identity := conn.trustedIdentity()
		if identity == nil || identity.BotUID != bot || !strings.HasPrefix(conn.Token, utils.EncPrefix) {
			return nil, ErrIdentityUnverified
		}
		accounts[account] = relayDigest(row.ID, row.AgentID, account, bot, identity.OwnerUID, conn.Token)
	}
	var sources []string
	for _, scope := range scopes {
		if accounts[scope.AccountID] == "" {
			return nil, ErrIdentityUnverified
		}
		sources = append(sources, accounts[scope.AccountID])
	}
	return sources, nil
}

// Read all authorization inputs again after the platform request. Lock local
// rows only while committing a change, never across remote I/O.
func loadRelaySnapshot(ctx context.Context, db *gorm.DB, t RelayTarget, audience RelayAudience, editRevision int64, lock bool) (relaySnapshot, error) {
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
	store := NewStore(db).Relay(nil)
	var view relayRuleView
	var err error
	if editRevision > 0 {
		view, err = store.editableRule(ctx, t.TenantID, t.ID)
	} else {
		view, err = store.readRule(ctx, t.TenantID, t.ID)
	}
	if err != nil {
		return out, err
	}
	if view.Rule == nil || (editRevision > 0 && view.Revision != editRevision) || (editRevision == 0 && view.Revision != t.Revision) {
		return out, errStalePreview
	}
	out.rule, out.pending = view.Rule, view.Pending
	digest := audience.Digest
	if out.rule.audience() == "group" {
		switch {
		case audience.GroupDigest != "":
			digest = relayDigest("managed-group/v1", audience.GroupDigest)
		case editRevision > 0 && (!t.Enabled || view.Pending):
			// Only a new authorization may choose the stricter policy.
			// Show this to the administrator before issuing the token.
			out.rule.AudiencePolicy = "strict"
		default:
			out.blocked = "audience_unverified"
		}
	}
	if err := query().Where("tenant_id = ? AND account_id = ?", t.TenantID, t.AccountID).Take(&out.connection).Error; err != nil {
		return out, err
	}
	if out.blocked != "" {
		return out, nil
	}
	if editRevision > 0 {
		out.connectionRevision, err = connectionRevision(db, t)
	} else {
		out.connectionRevision, err = connectionRevisionMatches(db, t)
	}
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
	// Preserve the exact historical digest. Older applications cannot validate
	// the new grant using their read-only serializer, even after a rollback.
	version := "bot-only/read-only/v1"
	if view.Rule.Purpose != "" || view.Rule.AudiencePolicy != "" {
		version = "bot-only/reviewed-purpose/v2"
	}
	fields := []string{
		version, strconv.FormatUint(t.TenantID, 10), t.ID, t.AccountID, t.GroupID, t.BotUID,
		out.connectionRevision, relayDigest(out.connection.Token), digest, string(rule),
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

func (h *Handler) finishRelayProbe(ctx context.Context, t RelayTarget, conn *Connection, audience RelayAudience, revision int64, confirmation string, result gin.H) (gin.H, error) {
	actor := relayAdmin(ctx, t.TenantID)
	err := h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		snap, err := loadRelaySnapshot(ctx, tx, t, audience, revision, confirmation != "")
		if err != nil {
			return err
		}
		if snap.connection.Token != conn.Token || !snap.connection.UpdatedAt.Equal(conn.UpdatedAt) || !bytes.Equal(snap.connection.VerifiedIdentity, conn.VerifiedIdentity) {
			return errStalePreview
		}
		canEnable := !t.Enabled || snap.pending
		if canEnable && snap.blocked == "" {
			pending, err := relayNeedsReconciliation(tx, t)
			if err != nil {
				return err
			}
			if pending {
				snap.blocked = "pending_delivery"
			}
		}
		// A rolled-back writer may reuse a candidate's revision number.
		// Its new paused head must not accept a token issued against the old head.
		review := relayDigest(snap.digest, strconv.FormatInt(t.Revision, 10), strconv.FormatBool(t.Enabled))
		if confirmation == "" {
			if actor != "" {
				result["affected_scopes"] = snap.scopes
				result["effective_audience_policy"] = snap.rule.audience()
				if snap.blocked != "" {
					result["blocked_reason"] = snap.blocked
				} else if canEnable {
					expiry := time.Now().Add(relayConfirmationTTL).Unix()
					result["confirmation_token"] = relayConfirmation(actor, review, revision, expiry)
					result["expires_at"] = expiry
				}
			} else {
				result["blocked_reason"] = "admin_required"
			}
			return relayEvent(ctx, tx, t.TenantID, t.ID, revision, "preflight")
		}
		expiry := relayConfirmationExpiry(confirmation)
		if expiry == 0 || !canEnable || snap.blocked != "" || snap.digest == "" || !hmac.Equal([]byte(confirmation), []byte(relayConfirmation(actor, review, revision, expiry))) {
			return errStalePreview
		}
		raw, err := json.Marshal(snap.rule)
		if err != nil {
			return err
		}
		next, err := nextRelayRevision(tx, t, revision)
		if err != nil {
			return err
		}
		changed := tx.Model(&RelayTarget{}).Where("tenant_id=? AND id=? AND revision=? AND enabled=?", t.TenantID, t.ID, t.Revision, t.Enabled).
			UpdateColumns(map[string]any{"enabled": true, "revision": next, "connection_revision": snap.connectionRevision, "rule_json": string(raw)})
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return errStalePreview
		}
		if err = closeCandidate(tx, t); err != nil {
			return err
		}
		record := relayRevision{TenantID: t.TenantID, TargetID: t.ID, Revision: next, BaseRevision: revision, State: "activated", RuleJSON: string(raw)}
		if err = tx.Create(&record).Error; err != nil {
			return err
		}
		if err = tx.Create(&relayGrant{t.TenantID, t.ID, next, snap.digest}).Error; err != nil {
			return err
		}
		result = gin.H{"enabled": true, "revision": next}
		return relayEvent(ctx, tx, t.TenantID, t.ID, next, "enabled")
	})
	if err == nil {
		InvalidateEnabledRelayTargetsCache(h.store.db, t.TenantID)
	}
	return result, err
}

// CheckRelayGrant compares the currently enabled revision with a fresh target
// roster. The channel must independently check the caller, role and exact scope.
func (s *Store) CheckRelayGrant(ctx context.Context, t RelayTarget, audienceDigest string) error {
	return s.CheckRelayAudience(ctx, t, RelayAudience{Digest: audienceDigest})
}

// CheckRelayAudience revalidates the active revision only. A managed audience
// requires a fresh directory proof at every step, including after a restart.
func (s *Store) CheckRelayAudience(ctx context.Context, t RelayTarget, audience RelayAudience) error {
	if !t.Enabled || t.TenantID == 0 || t.Revision < 1 || !validID(t.ID) || audience.Digest == "" {
		return ErrRelayDenied
	}
	db := s.db.WithContext(ctx)
	snap, err := loadRelaySnapshot(ctx, db, t, audience, 0, false)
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
