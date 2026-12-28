package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"gorm.io/gorm"
)

const relayRoleDM = "dm"

func isDMScopeID(scopeID string) bool {
	return strings.HasPrefix(scopeID, "dm:") && len(scopeID) > 3
}

func validRelayRole(scope, role string) bool {
	if isDMScopeID(scope) {
		return role == relayRoleDM
	}
	return relayRole(role)
}

// DM scopes are per-user identities, never rows in octo_scopes. Bind the
// request to the exact live channel, including its verified bot identity.
func checkDMRelayChannel(db *gorm.DB, req ExternalAccessRequest) error {
	var row struct{ Credentials types.JSON }
	if err := db.Table("im_channels").Select("credentials").
		Where("tenant_id=? AND id=? AND agent_id=? AND platform=? AND enabled=? AND deleted_at IS NULL",
			req.TenantID, req.ChannelID, req.AgentID, "octo", true).Take(&row).Error; err != nil {
		return err
	}
	if !relayChannelAllowed(row.Credentials, func(cfg map[string]any) bool {
		fields, _ := cfg["collaboration"].(map[string]any)
		// Credentials.Value encrypts string array entries as well as mode.
		// The shared projection has already decoded mode.
		if explicit, ok := fields["policy_explicit"].([]any); ok {
			for j, value := range explicit {
				field, ok := value.(string)
				if !ok {
					return false
				}
				plain, err := utils.DecryptStoredSecret(field)
				if err != nil {
					return false
				}
				explicit[j] = plain
			}
		}
		mode, hasMode := fields["mode"]
		return fields["allow_dm_external_relay"] == true &&
			(!hasMode || mode == types.CollaborationModeAuto || mode == types.CollaborationModeRequired) &&
			(req.ChannelPolicyCheck == nil || req.ChannelPolicyCheck(cfg))
	}) {
		return errRelayChannelOff
	}
	var ref struct {
		Account string `json:"account_id"`
		Bot     string `json:"bot_uid"`
	}
	if json.Unmarshal(row.Credentials, &ref) != nil {
		return ErrIdentityUnverified
	}
	account, err := utils.DecryptStoredSecret(ref.Account)
	if err != nil || !validID(account) {
		return ErrIdentityUnverified
	}
	bot, err := utils.DecryptStoredSecret(ref.Bot)
	if err != nil || !validID(bot) {
		return ErrIdentityUnverified
	}
	var conn Connection
	if err := db.Where("tenant_id=? AND account_id=?", req.TenantID, account).Take(&conn).Error; err != nil {
		return err
	}
	if identity := conn.trustedIdentity(); identity == nil || identity.BotUID != bot || !strings.HasPrefix(conn.Token, utils.EncPrefix) {
		return ErrIdentityUnverified
	}
	return nil
}

// Canonical blocker codes returned by ResolveExternalAccess and shared across
// availability endpoints, simulation previews, and IM runtime diagnostics.
const (
	AccessBlockerNone                    = ""
	AccessBlockerChannelOff              = "channel_off"
	AccessBlockerAgentPolicyDisabled     = "agent_policy_disabled"
	AccessBlockerScopePolicyDisabled     = "scope_policy_disabled"
	AccessBlockerLocalOnly               = "local_only"
	AccessBlockerDMNotSupported          = "dm_not_supported"
	AccessBlockerAttachmentTurn          = "attachment_turn"
	AccessBlockerAttachmentRequest       = "attachment_request_blocked"
	AccessBlockerNoTargets               = "no_targets"
	AccessBlockerTargetCooldown          = "target_cooldown"
	AccessBlockerTargetRestrictedMention = "target_restricted_mention"
	AccessBlockerPreflightFailed         = "preflight_failed"
)

// ExternalAccessRequest describes one external consultation eligibility check.
// IncludeAdminTargets must only be true for authenticated workspace-admin endpoints.
type ExternalAccessRequest struct {
	TenantID            uint64
	ChannelID           string
	AgentID             string
	ScopeID             string
	Role                string
	Question            string
	LocalOnly           bool
	DM                  bool
	AllowDM             bool
	HasAttachment       bool
	HasExplicitText     bool
	ChannelOff          bool
	Agent               *types.CustomAgent
	Scope               *Scope
	ChannelPolicyCheck  func(map[string]any) bool
	IncludeAdminTargets bool
	SkipTargetScan      bool
}

// ExternalAccessTarget describes one configured target for admin diagnostics only.
type ExternalAccessTarget struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ShortName string `json:"short_name,omitempty"`
	Reason    string `json:"reason"`
	Responded bool   `json:"responded"`
}

// ExternalAccessDecision is the single source of truth for external consultation
// eligibility, primary blocker attribution, and safe user/admin fix guidance.
type ExternalAccessDecision struct {
	Enabled             bool                   `json:"enabled"`
	PrimaryBlocker      string                 `json:"primary_blocker,omitempty"`
	FixPath             string                 `json:"fix_path,omitempty"`
	Strategy            string                 `json:"strategy,omitempty"`
	TextOnlyMode        bool                   `json:"text_only_mode,omitempty"`
	AttachmentsStripped bool                   `json:"attachments_stripped,omitempty"`
	AllowedTargets      []ExternalAccessTarget `json:"allowed_targets,omitempty"`
	BlockedTargets      []ExternalAccessTarget `json:"blocked_targets,omitempty"`

	availabilityReason string
	allTargets         []relayAvailability
	permit             func(string) bool
}

// ExternalAccessFixPath returns a concise, non-sensitive remediation hint for a blocker.
func ExternalAccessFixPath(blocker string) string {
	switch blocker {
	case AccessBlockerChannelOff:
		return "请在【渠道设置 → 协作】开启当前 IM 渠道的协作模式并保存。"
	case AccessBlockerAgentPolicyDisabled:
		return "请在【智能体 → 协作与专家】启用外部咨询策略并保存。"
	case AccessBlockerScopePolicyDisabled:
		return "请在【Octo 群与 Bot】为当前群或子区启用外部咨询策略并保存。"
	case AccessBlockerLocalOnly:
		return "当前请求或策略限定仅本地回答，如需外部咨询请取消本地限制或调整【智能体 → 协作与专家】策略。"
	case AccessBlockerDMNotSupported:
		return "当前渠道未开启私聊外部转询，请在【渠道设置 → 协作】开启「允许私聊外部智能体转询」并保存。"
	case AccessBlockerAttachmentTurn:
		return "带附件或非文本消息暂不支持外部产品转询，请发送纯文本提问。"
	case AccessBlockerAttachmentRequest:
		return "带附件消息不支持外部办理请求，请改用只读咨询或发送纯文本请求。"
	case AccessBlockerTargetCooldown:
		return "当前范围已授权的外部产品助手暂时处于故障冷却中，请稍后再试。"
	case AccessBlockerTargetRestrictedMention:
		return "当前提问涉及的目标未对本群或当前角色开放，请在【Octo 群与 Bot → 外部智能体】核对授权范围。"
	case AccessBlockerPreflightFailed:
		return "当前群/子区或智能体绑定尚未完成核验，请在【Octo 群与 Bot】检查绑定与核验状态后重试。"
	case AccessBlockerNoTargets:
		return "请在【Octo 群与 Bot → 外部智能体】启用并授权适用于当前群/子区的外部助手。"
	default:
		return ""
	}
}

func (s *Store) denyExternalAccess(d ExternalAccessDecision, blocker, availReason string) ExternalAccessDecision {
	d.Enabled = false
	d.PrimaryBlocker = blocker
	d.FixPath = ExternalAccessFixPath(blocker)
	d.availabilityReason = availReason
	return d
}

// ResolveExternalAccess computes one consistent access verdict and fix path for
// UI availability views, dry-run simulation previews, and runtime IM explanations.
// Restricted target names and IDs are populated only when req.IncludeAdminTargets is true.
func (s *Store) ResolveExternalAccess(ctx context.Context, req ExternalAccessRequest) (ExternalAccessDecision, error) {
	d := ExternalAccessDecision{Strategy: "inherit"}
	if req.HasAttachment && req.HasExplicitText {
		d.TextOnlyMode = true
		d.AttachmentsStripped = true
	}
	switch {
	case req.DM && (!req.AllowDM || req.ChannelOff):
		d = s.denyExternalAccess(d, AccessBlockerDMNotSupported, "policy_disabled")
	case req.HasAttachment && !req.HasExplicitText:
		d = s.denyExternalAccess(d, AccessBlockerAttachmentTurn, "binding")
	case req.LocalOnly:
		d = s.denyExternalAccess(d, AccessBlockerLocalOnly, "local")
	case req.ChannelOff:
		d = s.denyExternalAccess(d, AccessBlockerChannelOff, "channel")
	}
	if s == nil || s.db == nil || req.TenantID == 0 || !validID(req.AgentID) || !validID(req.ScopeID) {
		if d.PrimaryBlocker == AccessBlockerNone {
			d = s.denyExternalAccess(d, AccessBlockerPreflightFailed, "binding")
		}
		return d, nil
	}
	db := s.db.WithContext(ctx)
	if req.DM {
		if d.PrimaryBlocker != AccessBlockerNone {
			return d, nil
		}
		if !isDMScopeID(req.ScopeID) || !validID(req.ChannelID) || (req.Role != "" && req.Role != relayRoleDM) {
			return s.denyExternalAccess(d, AccessBlockerPreflightFailed, "binding"), nil
		}
		req.Role = relayRoleDM
		if err := checkDMRelayChannel(db, req); err != nil {
			if errors.Is(err, errRelayChannelOff) {
				return s.denyExternalAccess(d, AccessBlockerDMNotSupported, "policy_disabled"), nil
			}
			if errors.Is(err, ErrIdentityUnverified) || errors.Is(err, gorm.ErrRecordNotFound) {
				err = nil
			}
			return s.denyExternalAccess(d, AccessBlockerPreflightFailed, "binding"), err
		}
	} else if isDMScopeID(req.ScopeID) || req.Role == relayRoleDM {
		return s.denyExternalAccess(d, AccessBlockerPreflightFailed, "binding"), nil
	}
	var agent types.CustomAgent
	hasAgent := false
	switch {
	case req.Agent != nil && !req.DM:
		agent = *req.Agent
		hasAgent = true
	default:
		err := db.Where("tenant_id=? AND id=?", req.TenantID, req.AgentID).Take(&agent).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) && slices.Contains(types.GetBuiltinAgentIDs(), req.AgentID) {
				agent = types.CustomAgent{ID: req.AgentID, TenantID: req.TenantID, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
				hasAgent = true
			} else if d.PrimaryBlocker == AccessBlockerNone {
				return s.denyExternalAccess(d, AccessBlockerPreflightFailed, "entry"), err
			} else {
				return d, err
			}
		} else {
			hasAgent = true
		}
	}
	var scope Scope
	hasScope := false
	switch {
	case req.DM:
		// The channel and connection were verified above.
	case req.Scope != nil:
		scope = *req.Scope
		hasScope = true
	default:
		err := db.Where("tenant_id=? AND id=?", req.TenantID, req.ScopeID).Take(&scope).Error
		if err != nil {
			if d.PrimaryBlocker == AccessBlockerNone {
				return s.denyExternalAccess(d, AccessBlockerPreflightFailed, "unverified"), err
			}
			return d, err
		}
		hasScope = true
	}

	if d.PrimaryBlocker == AccessBlockerNone {
		switch {
		case hasAgent && (!agent.Config.EntryEnabled() || !agent.IsAgentMode()):
			d = s.denyExternalAccess(d, AccessBlockerPreflightFailed, "entry")
		case hasScope && (scope.NameSource != "octo" || scope.SyncStatus != "verified" || scope.VerifiedAt == nil || !scope.MemberQuestionsEnabled):
			d = s.denyExternalAccess(d, AccessBlockerPreflightFailed, "unverified")
		default:
			if hasScope {
				if _, err := relaySourceAgentBindings(db, req.TenantID, []Scope{scope}, false, req.AgentID, req.ChannelPolicyCheck); err != nil {
					if errors.Is(err, errRelayChannelOff) {
						d = s.denyExternalAccess(d, AccessBlockerChannelOff, "channel")
					} else {
						d = s.denyExternalAccess(d, AccessBlockerPreflightFailed, "binding")
					}
				}
			}
		}
	}
	if d.PrimaryBlocker == AccessBlockerNone {
		d = s.evaluatePolicyBlockers(db, req.TenantID, req.AgentID, req.ScopeID, agent.Config.Collaboration, d)
	}
	if req.SkipTargetScan && !req.IncludeAdminTargets {
		if d.PrimaryBlocker == AccessBlockerNone {
			d.Enabled = true
		}
		return d, nil
	}

	permit := d.permit
	var rows []relayRuleRow
	if err := db.Model(&RelayTarget{}).Select("*").Where("tenant_id=?", req.TenantID).Order("id").Find(&rows).Error; err != nil {
		return d, err
	}
	var grants []relayGrant
	if err := db.Table("octo_relay_grants AS g").Select("g.target_id, g.revision").
		Joins("JOIN octo_relay_targets AS t ON g.tenant_id=t.tenant_id AND g.target_id=t.id AND g.revision=t.revision").
		Where("g.tenant_id=? AND g.grant_digest<>''", req.TenantID).Find(&grants).Error; err != nil {
		return d, err
	}
	authorized := map[relaySelectionPin]bool{}
	for _, g := range grants {
		authorized[relaySelectionPin{g.TargetID, g.Revision}] = true
	}
	responded := map[relaySelectionPin]bool{}
	if req.IncludeAdminTargets {
		var replies []struct {
			TargetID       string
			TargetRevision int64
		}
		if err := db.Table("octo_relay_threads AS t").Distinct("t.target_id", "t.target_revision").
			Joins("JOIN octo_relay_turns AS r ON r.tenant_id=t.tenant_id AND r.thread_id=t.id").
			Where("t.tenant_id=? AND t.scope_id=? AND r.answer_ref<>''", req.TenantID, req.ScopeID).Find(&replies).Error; err != nil {
			return d, err
		}
		for _, r := range replies {
			responded[relaySelectionPin{r.TargetID, r.TargetRevision}] = true
		}
	}
	var connections []Connection
	if err := db.Select("account_id", "verified_identity", "updated_at").Where("tenant_id=?", req.TenantID).Find(&connections).Error; err != nil {
		return d, err
	}
	connectionsByAccount := make(map[string]*Connection, len(connections))
	for i := range connections {
		conn := &connections[i]
		connectionsByAccount[conn.AccountID] = conn
	}

	cooled := s.coolingTargets(db, req.TenantID, rows)
	allItems := make([]relayAvailability, 0, len(rows))
	var allowedTargets, blockedTargets []ExternalAccessTarget
	var coolingMatches, mentionedBlocked int

	for _, row := range rows {
		t := row.RelayTarget
		v, err := row.view()
		name, shortName := t.BotUID, ""
		if err == nil && v.Rule != nil {
			name, shortName = v.Rule.Name, v.Rule.ShortName
		}
		var itemReason string
		switch {
		case !t.Enabled:
			itemReason = "paused"
		case err != nil || v.Rule == nil:
			itemReason = "invalid"
		case req.Role != "":
			itemReason = relayBindingReason(t, v.Rule, req.ScopeID, req.Role, permit)
		default:
			switch {
			case !slices.Contains(v.Rule.ScopeIDs, req.ScopeID):
				itemReason = "scope"
			case v.Rule.Strategy == "local_only":
				itemReason = "local"
			case permit != nil && !permit(t.ID):
				itemReason = "policy"
			}
		}
		connOK := false
		if conn := connectionsByAccount[t.AccountID]; conn != nil && t.ConnectionRevision != "" {
			if stable, legacy, _, revErr := connectionRevisions(conn, t.BotUID); revErr == nil {
				connOK = t.ConnectionRevision == stable || (legacy != "" && t.ConnectionRevision == legacy)
			}
		}
		switch {
		case itemReason != "":
			if !req.DM && t.Enabled && err == nil && v.Rule != nil && req.Question != "" && discoveryCapability(v.Rule).mention(req.Question) != "" {
				mentionedBlocked++
			}
		case d.availabilityReason != "":
			itemReason = d.availabilityReason
		case hasScope && t.GroupID == scope.GroupID:
			itemReason = "sameGroup"
		case !authorized[relaySelectionPin{t.ID, t.Revision}] || !connOK:
			itemReason = "grant"
		case err == nil && v.Rule != nil && !relayCardSafe(discoveryCapability(v.Rule)):
			itemReason = "invalid"
		case cooled[relaySelectionPin{t.ID, t.Revision}]:
			itemReason = "cooldown"
			coolingMatches++
		default:
			itemReason = "ready"
		}
		if req.IncludeAdminTargets {
			apiReason := itemReason
			if apiReason == "cooldown" {
				// Preserve legacy per-target API enum while PrimaryBlocker stays exact.
				apiReason = "cooldown"
			}
			allItems = append(allItems, relayAvailability{
				ID: t.ID, Name: name, ShortName: shortName, Reason: apiReason,
				Responded: responded[relaySelectionPin{t.ID, t.Revision}],
			})
			target := ExternalAccessTarget{
				ID: t.ID, Name: name, ShortName: shortName, Reason: itemReason,
				Responded: responded[relaySelectionPin{t.ID, t.Revision}],
			}
			if itemReason == "ready" {
				allowedTargets = append(allowedTargets, target)
			} else {
				blockedTargets = append(blockedTargets, target)
			}
		} else if itemReason == "ready" {
			allowedTargets = append(allowedTargets, ExternalAccessTarget{ID: t.ID, Reason: itemReason})
		}
	}

	if d.PrimaryBlocker == AccessBlockerNone {
		switch {
		case len(allowedTargets) > 0:
			d.Enabled = true
		case mentionedBlocked > 0:
			d = s.denyExternalAccess(d, AccessBlockerTargetRestrictedMention, "policy")
		case coolingMatches > 0:
			d = s.denyExternalAccess(d, AccessBlockerTargetCooldown, "cooldown")
		default:
			d = s.denyExternalAccess(d, AccessBlockerNoTargets, "scope")
		}
	}
	if req.IncludeAdminTargets {
		d.AllowedTargets = allowedTargets
		d.BlockedTargets = blockedTargets
		d.allTargets = allItems
	} else {
		d.AllowedTargets = nil
		d.BlockedTargets = nil
	}
	return d, nil
}

type externalPolicyEvaluation struct {
	permit   func(string) bool
	strategy string
	blocker  string
	reason   string
}

func (s *Store) evaluateExternalPolicyRules(db *gorm.DB, tenantID uint64, agentID, scopeID string, collab *types.CollaborationConfig) (externalPolicyEvaluation, error) {
	deny := func(string) bool { return false }
	out := externalPolicyEvaluation{permit: deny, strategy: "inherit"}
	if s == nil || db == nil || tenantID == 0 || !validID(agentID) || (scopeID != "" && !validID(scopeID)) {
		out.blocker = AccessBlockerPreflightFailed
		out.reason = "policy"
		return out, ErrRelayDenied
	}
	if collab != nil && collab.Validate() != nil {
		out.blocker = AccessBlockerAgentPolicyDisabled
		out.reason = "policy"
		return out, ErrRelayDenied
	}
	var policies []ExpertPolicy
	q := db.Where("tenant_id = ?", tenantID)
	if scopeID != "" && !isDMScopeID(scopeID) {
		q = q.Where("(kind = 'agent' AND owner_id = ?) OR (kind = 'scope' AND owner_id = ?)", agentID, scopeID)
	} else {
		q = q.Where("kind = 'agent' AND owner_id = ?", agentID)
	}
	if err := q.Find(&policies).Error; err != nil {
		out.blocker = AccessBlockerPreflightFailed
		out.reason = "policy"
		return out, err
	}
	var agentPol, scopePol *ExpertPolicy
	for i := range policies {
		switch policies[i].Kind {
		case "agent":
			agentPol = &policies[i]
		case "scope":
			scopePol = &policies[i]
		}
	}
	var selected [][]string
	if agentPol != nil {
		v, err := agentPol.view()
		if err != nil {
			out.blocker = AccessBlockerAgentPolicyDisabled
			out.reason = "policy"
			return out, err
		}
		out.strategy = NormalizeExpertStrategy(v.Strategy)
		if v.Mode == "disabled" {
			out.blocker = AccessBlockerAgentPolicyDisabled
			out.reason = "policy"
			return out, nil
		}
		if v.Strategy == "local_only" {
			out.blocker = AccessBlockerLocalOnly
			out.reason = "policy"
			return out, nil
		}
		if v.Mode == "selected" {
			selected = append(selected, v.TargetIDs)
		}
	}
	if scopePol != nil {
		v, err := scopePol.view()
		if err != nil {
			out.blocker = AccessBlockerScopePolicyDisabled
			out.reason = "policy"
			return out, err
		}
		if v.Mode == "disabled" {
			out.blocker = AccessBlockerScopePolicyDisabled
			out.reason = "policy"
			return out, nil
		}
		if v.Strategy == "local_only" {
			out.blocker = AccessBlockerLocalOnly
			out.reason = "policy"
			return out, nil
		}
		if v.Mode == "selected" {
			selected = append(selected, v.TargetIDs)
		}
	}
	out.permit = func(id string) bool {
		for _, list := range selected {
			if !slices.Contains(list, id) {
				return false
			}
		}
		return validID(id)
	}
	return out, nil
}

func (s *Store) evaluatePolicyBlockers(db *gorm.DB, tenantID uint64, agentID, scopeID string, collab *types.CollaborationConfig, d ExternalAccessDecision) ExternalAccessDecision {
	eval, _ := s.evaluateExternalPolicyRules(db, tenantID, agentID, scopeID, collab)
	d.permit = eval.permit
	if eval.strategy != "" {
		d.Strategy = eval.strategy
	}
	if eval.blocker != AccessBlockerNone {
		return s.denyExternalAccess(d, eval.blocker, eval.reason)
	}
	return d
}

func (s *Store) coolingTargets(db *gorm.DB, tenantID uint64, rows []relayRuleRow) map[relaySelectionPin]bool {
	cooled := map[relaySelectionPin]bool{}
	if len(rows) == 0 {
		return cooled
	}
	ids := make([]string, 0, len(rows))
	revs := make(map[string]int64, len(rows))
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		ids = append(ids, row.ID)
		revs[row.ID] = row.Revision
	}
	if len(ids) == 0 {
		return cooled
	}
	now := time.Now().UnixNano()
	var healthRows []struct {
		TargetID string
		Revision int64
		Child    string
		Seq      uint32
	}
	if err := db.Table("octo_relay_claims").
		Select("target_id, revision, child, seq").
		Where("tenant_id = ? AND kind = 'health' AND target_id IN ? AND seq >= 3", tenantID, ids).
		Find(&healthRows).Error; err != nil {
		return cooled
	}
	for _, row := range healthRows {
		if revs[row.TargetID] != row.Revision {
			continue
		}
		if until, err := strconv.ParseInt(row.Child, 10, 64); err == nil && now < until {
			cooled[relaySelectionPin{row.TargetID, row.Revision}] = true
		}
	}
	return cooled
}
