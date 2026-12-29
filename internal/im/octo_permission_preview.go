package im

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

// OctoPermissionPreview contains only capability gates, never identities,
// credentials, names of knowledge bases or a grant usable by another request.
type OctoPermissionPreview struct {
	ManagedEnvironment string              `json:"managed_environment,omitempty"`
	Decision           string              `json:"decision"`
	Reason             string              `json:"reason"`
	Capabilities       map[string]string   `json:"capabilities"`
	KnowledgeCount     int                 `json:"knowledge_count"`
	CheckedAt          time.Time           `json:"checked_at"`
	Restrictions       map[string][]string `json:"restrictions"`
}

func previewState(state, reason string) OctoPermissionPreview {
	out := OctoPermissionPreview{Decision: state, Reason: reason, Capabilities: map[string]string{}, CheckedAt: time.Now().UTC(), Restrictions: map[string][]string{}}
	for _, name := range []string{"knowledge", "public_web", "sandbox", "skills", "files", "legacy_files", "collaboration", "mcp", "relay"} {
		out.Capabilities[name] = state
		if reason != "authorized" {
			out.Restrictions[name] = []string{reason}
		}
	}
	return out
}

func deniedPreview(reason string) OctoPermissionPreview {
	out := previewState("denied", reason)
	out.Reason = "forbidden"
	return out
}

func (s *Service) previewAdmin(ctx context.Context, caller types.Caller) bool {
	var n int64
	return s != nil && s.db != nil && s.db.WithContext(ctx).Table("tenant_members AS m").
		Joins("JOIN users u ON u.id=m.user_id AND u.is_active=? AND u.deleted_at IS NULL", true).
		Where("m.tenant_id=? AND m.user_id=? AND m.status=? AND m.role IN ? AND m.deleted_at IS NULL",
			caller.TenantID, caller.UserID, "active", []types.TenantRole{types.TenantRoleOwner, types.TenantRoleAdmin}).
		Count(&n).Error == nil && n == 1
}

func validPreviewID(id string) bool {
	return validPrivateUID(id) && !strings.ContainsAny(id, "/\\?#%") && id != "." && id != ".."
}

// PreviewOctoPermissions uses an existing authenticated adapter. It cannot
// start a connection, allocate a session, run tools or deliver a message.
func (s *Service) PreviewOctoPermissions(ctx context.Context, id, scopeID, uid string, private bool) (OctoPermissionPreview, error) {
	caller, err := webOwnerCaller(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	principal, _ := types.PrincipalFromContext(ctx)
	if err != nil || principal.ActingVia != "" || !caller.Role.HasPermission(types.TenantRoleAdmin) || caller.TenantID != tenant || !s.previewAdmin(ctx, caller) {
		return OctoPermissionPreview{}, ErrWebOwnerForbidden
	}
	unknown := previewState("unknown", "unverified")
	if !validPreviewID(id) || !validPreviewID(uid) || private != (scopeID == "") || private && id == "by-scope" ||
		!private && (!validPreviewID(scopeID) || strings.HasPrefix(scopeID, "dm:")) {
		return OctoPermissionPreview{}, ErrOctoPrivateInvalid
	}
	db := s.db.WithContext(ctx)
	var area *OctoScopeInfo
	msg := &IncomingMessage{Platform: platformOcto, UserID: uid, ChatType: ChatTypeDirect, MessageType: MessageTypeText}
	expected := "dm:" + uid
	if !private {
		area, err = s.integrationPort().GetScope(ctx, tenant, scopeID)
		if err != nil || area == nil {
			return unknown, nil
		}
		if !validPreviewID(area.AccountID) || !validPreviewID(area.GroupID) || area.SubareaID != "" && !validPreviewID(area.SubareaID) ||
			area.NameSource != "octo" || area.SyncStatus != "verified" || area.VerifiedAt == nil {
			return unknown, nil
		}
		expected = scopeID
		msg.ChatType = ChatTypeGroup
		msg.ChatID = area.GroupID
		if area.SubareaID != "" {
			msg.ChatID += "____" + area.SubareaID
		}
		msg.Extra = map[string]string{"octo_group_id": area.GroupID, "octo_subarea_id": area.SubareaID, "octo_channel_id": msg.ChatID}
	}
	query := db.Where("tenant_id = ? AND platform = ?", tenant, platformOcto)
	if id != "by-scope" {
		query = query.Where("id = ?", id)
	} else {
		query = query.Where("enabled = ?", true)
	}
	var rows []IMChannel
	if query.Find(&rows).Error != nil {
		return unknown, nil
	}
	var channel *IMChannel
	for i := range rows {
		cfg, e := ParseCredentials(rows[i].Credentials)
		if e != nil {
			return unknown, nil
		}
		if !private && GetString(cfg, "account_id") != area.AccountID {
			continue
		}
		if channel != nil {
			return unknown, nil
		}
		channel = &rows[i]
	}
	if channel == nil {
		return unknown, nil
	}
	cfg, err := ParseCredentials(channel.Credentials)
	account, bot := GetString(cfg, "account_id"), GetString(cfg, "bot_uid")
	if err != nil || !validPreviewID(account) || !validPreviewID(bot) || channel.AgentID == "" {
		return unknown, nil
	}
	if uid == bot {
		return deniedPreview("unsupported"), nil
	}
	if !channel.Enabled || channel.SessionMode != string(SessionModeUser) || channel.Mode != "websocket" {
		return deniedPreview("channel_disabled"), nil
	}
	if !private && !area.MemberQuestionsEnabled {
		return deniedPreview("scope_disabled"), nil
	}
	var dm OctoPrivatePolicy
	if private {
		dm, err = ReadOctoPrivatePolicy(channel, cfg)
		if err != nil {
			return unknown, nil
		}
		_, open, err := s.privatePreviewOpenScope(ctx, channel, account, bot)
		if err != nil {
			return unknown, nil
		}
		if open != nil {
			dm.KnowledgeIDs = open.KnowledgeIDs
		}
		effectiveIDs, _, err := s.privatePreviewIDs(ctx, tenant, dm.KnowledgeIDs)
		if err != nil {
			return unknown, nil
		}
		dm.KnowledgeIDs = effectiveIDs
		switch dm.Decision(uid, "", nil) {
		case "blocked", "disabled", "not_listed", "invalid_uid":
			return deniedPreview("private_denied"), nil
		}
		// Creator modes cannot resolve the owner until live admission. An
		// empty effective scope is already a definitive denial.
		if len(effectiveIDs) == 0 {
			return deniedPreview("no_knowledge"), nil
		}
	}
	adapter, cached, active := s.GetChannelAdapter(channel.ID)
	live, ok := adapter.(RuntimeStatusProvider)
	if !active || !ok || live.RuntimeStatus().State != "online" || !sameChannelRuntimeConfig(cached, channel) {
		return previewState("unknown", "offline"), nil
	}
	scope, e := authorizeExecution(ctx, adapter, channel, msg)
	if e != nil || scope == nil || scope.ScopeID != expected || scope.AccountID != account {
		return unknown, nil
	}
	if private && (!slices.Equal(scope.KnowledgeBaseIDs, dm.KnowledgeIDs) || scope.AllowPublicWeb ||
		scope.AllowSandboxShell != dm.Tools.Shell || scope.AllowSandboxSkills != dm.Tools.Skills ||
		scope.AllowFileDelivery != dm.Tools.Files || scope.AllowGeneratedFiles != dm.Tools.Legacy) {
		return unknown, nil
	}
	if s.agentService == nil {
		return unknown, nil
	}
	agent, e := s.agentService.GetAgentByID(ctx, channel.AgentID)
	if e != nil || agent == nil || agent.ID != channel.AgentID || agent.TenantID != tenant {
		return unknown, nil
	}
	out := previewOctoAgent(channel, agent, scope)
	if agent.Config.IMManagedSandbox != nil {
		out.ManagedEnvironment = "unavailable"
		ids, err := managedChannelIDs(channel)
		if err == nil && s.previewIMEnvironment != nil && (scope.AllowSandboxSkills || scope.AllowSandboxShell) &&
			s.previewIMEnvironment(ctx, agent, ids, scope.AllowSandboxSkills) {
			out.ManagedEnvironment = "candidate_ready"
		} else {
			for _, key := range []string{"sandbox", "skills"} {
				if out.Capabilities[key] != "denied" {
					out.restrict(key, "denied", "environment_unavailable")
				}
			}
		}
	}
	if _, ok := adapter.(generatedFileSender); !ok {
		for _, key := range []string{"files", "legacy_files"} {
			out.restrict(key, "denied", "adapter_unavailable")
		}
	}
	if out.Decision == "allowed" && out.Capabilities["relay"] != "denied" {
		if strings.HasSuffix(uid, "_bot") {
			out.restrict("relay", "denied", "unsupported")
		} else if _, ok := adapter.(ProductRelay); !ok {
			out.restrict("relay", "denied", "adapter_unavailable")
		} else if _, strategy, err := s.integrationPort().ExpertRestrictions(ctx, tenant, channel.AgentID, expected); err == nil && strategy == "local_only" {
			out.restrict("relay", "denied", "policy_disabled")
		}
	}
	if !s.previewAdmin(ctx, caller) {
		return OctoPermissionPreview{}, ErrWebOwnerForbidden
	}
	var current IMChannel
	currentAdapter, cached, active := s.GetChannelAdapter(channel.ID)
	currentStatus, ok := currentAdapter.(RuntimeStatusProvider)
	if db.Where("id=? AND tenant_id=?", channel.ID, tenant).Take(&current).Error != nil ||
		!active || !ok || currentStatus.RuntimeStatus().State != "online" || !sameChannelRuntimeConfig(cached, channel) || !sameChannelRuntimeConfig(&current, channel) ||
		!equalChannelCredentials(current.Credentials, channel.Credentials) || live.RuntimeStatus().State != "online" {
		return unknown, nil
	}
	if !private {
		fresh, err := s.integrationPort().GetScope(ctx, tenant, area.ID)
		if err != nil || fresh == nil || fresh.AccountID != area.AccountID ||
			fresh.GroupID != area.GroupID || fresh.SubareaID != area.SubareaID || !fresh.MemberQuestionsEnabled || fresh.SyncStatus != "verified" ||
			fresh.VerifiedAt == nil || fresh.NameSource != "octo" || fresh.AllowPublicWeb != scope.AllowPublicWeb || !fresh.UpdatedAt.Equal(area.UpdatedAt) {
			return unknown, nil
		}
	}
	return out, nil
}

func (p *OctoPermissionPreview) restrict(key, state, reason string) {
	if p.Capabilities[key] == "unknown" && state == "denied" {
		delete(p.Restrictions, key)
	}
	p.Capabilities[key] = state
	if !slices.Contains(p.Restrictions[key], reason) {
		p.Restrictions[key] = append(p.Restrictions[key], reason)
	}
}

func previewOctoAgent(channel *IMChannel, agent *types.CustomAgent, scope *ExecutionScope) OctoPermissionPreview {
	if channel == nil || agent == nil || scope == nil {
		return previewState("unknown", "unverified")
	}
	if len(scope.KnowledgeBaseIDs) == 0 {
		return deniedPreview("no_knowledge")
	}
	effective, err := scopeAgent(agent, scope)
	if err != nil || effective == nil {
		return previewState("unknown", "unverified")
	}
	out := previewState("allowed", "authorized")
	out.KnowledgeCount = len(scope.KnowledgeBaseIDs)
	out.restrict("mcp", "denied", "unsupported")
	if agent.IsAgentMode() && !slices.Contains(effective.Config.AllowedTools, tools.ToolSearchKnowledge) {
		out.restrict("knowledge", "denied", "agent_disabled")
		out.KnowledgeCount = 0
	}
	if !scope.AllowPublicWeb {
		out.restrict("public_web", "denied", "scope_disabled")
	}
	if !agent.Config.WebSearchEnabled || agent.Config.AllowedTools != nil && !slices.Contains(tools.NormalizeAllowedTools(agent.Config.AllowedTools), "web_search") {
		out.restrict("public_web", "denied", "agent_disabled")
	}
	if !scope.AllowGeneratedFiles {
		out.restrict("legacy_files", "denied", "scope_disabled")
	}
	if !scope.AllowFileDelivery {
		out.restrict("files", "denied", "scope_disabled")
	}
	if !agent.IsAgentMode() {
		for _, key := range []string{"skills", "sandbox", "collaboration"} {
			out.restrict(key, "denied", "agent_disabled")
		}
	}
	policy := OctoTeamPolicyFor(channel)
	if policy.Mode == types.CollaborationModeOff {
		out.restrict("collaboration", "denied", "channel_disabled")
	}
	if c := agent.Config.Collaboration; c != nil && (c.Mode == types.CollaborationModeOff || c.Validate() != nil) {
		out.restrict("collaboration", "denied", "agent_disabled")
	}
	// A particular team roster and the live worker grant are only resolved
	// once the actual user request is known. Never imply they can run here.
	if out.Capabilities["collaboration"] == "allowed" {
		out.restrict("collaboration", "unknown", "runtime_required")
	}
	if !scope.AllowSandboxShell {
		out.restrict("sandbox", "denied", "scope_disabled")
	}
	if !scope.AllowSandboxSkills {
		out.restrict("skills", "denied", "scope_disabled")
	}
	if agent.Config.SkillsSelectionMode != "all" && (agent.Config.SkillsSelectionMode != "selected" || len(agent.Config.SelectedSkills) == 0) {
		out.restrict("skills", "denied", "not_configured")
	}
	// No synthetic session, shell probe or installation. An enabled gate
	// alone does not imply a pin, live environment or executable skill.
	for _, key := range []string{"sandbox", "skills"} {
		if strings.TrimSpace(agent.Config.SandboxConfigID) == "" || ((scope.AllowSandboxShell || scope.AllowSandboxSkills) && effective.Config.SandboxConfigID == "") {
			out.restrict(key, "denied", "not_configured")
		}
		if out.Capabilities[key] == "allowed" {
			out.restrict(key, "unknown", "session_required")
		}
	}
	// DM scopes include the "dm:" prefix in the 128-byte relay ID limit.
	// A longer UID can still use ordinary private chat.
	direct := strings.HasPrefix(scope.ScopeID, "dm:")
	switch {
	case direct && !policy.AllowsDMExternalRelay():
		out.restrict("relay", "denied", "channel_disabled")
	case direct && (len(scope.ScopeID) > 128 || len(scope.ScopeID) == len("dm:")):
		out.restrict("relay", "denied", "unsupported")
	case direct && (!agent.IsAgentMode() || !agent.Config.EntryEnabled()):
		out.restrict("relay", "denied", "agent_disabled")
	default:
		// Target selection, cooldown and audience verification require a real turn.
		out.restrict("relay", "unknown", "runtime_required")
	}
	return out
}
