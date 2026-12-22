package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// withIMSandboxGrant binds a possible sandbox identity, never permission to
// deliver files or execute scripts. Each consumer must revalidate and check
// the pin immediately before every operation.
func (s *Service) withIMSandboxGrant(
	ctx context.Context,
	adapter Adapter,
	channel *IMChannel,
	msg *IncomingMessage,
	mapping *ChannelSession,
	session *types.Session,
	agent *types.CustomAgent,
	scope *ExecutionScope,
) context.Context {
	return withBoundIMSandboxGrant(ctx, s.bindOctoExecution(ctx, adapter, channel, msg, mapping, session, agent, scope), agent, scope)
}

func withBoundIMSandboxGrant(ctx context.Context, binding *octoExecutionBinding, agent *types.CustomAgent, scope *ExecutionScope) context.Context {
	if binding == nil || agent == nil || scope == nil ||
		(!scope.AllowFileDelivery && !scope.AllowSandboxShell && !scope.AllowSandboxSkills) {
		return ctx
	}
	configID := strings.TrimSpace(agent.Config.SandboxConfigID)
	if configID == "" || configID == types.SandboxConfigIDGlobalDefault || sandbox.IsHostSkillTarget(configID) {
		return ctx
	}
	sandboxDigest, err := types.IMSandboxAgentDigest(agent.Config)
	if err != nil {
		return ctx
	}
	skillsSelected := agent.Config.SkillsSelectionMode == "all" ||
		(agent.Config.SkillsSelectionMode == "selected" && len(agent.Config.SelectedSkills) > 0)
	grant := types.IMSandboxGrant{
		ManagedRequired:     agent.Config.IMManagedSandbox != nil,
		AgentID:             agent.ID,
		SessionID:           binding.sessionID,
		TenantID:            binding.tenantID,
		ConfigID:            configID,
		AgentSandboxDigest:  sandboxDigest,
		AllowShell:          scope.AllowSandboxShell,
		AllowSkills:         scope.AllowSandboxSkills && skillsSelected,
		SkillsRequested:     scope.AllowSandboxSkills,
		SkillsSelectionMode: agent.Config.SkillsSelectionMode,
		SelectedSkillNames:  append([]string(nil), agent.Config.SelectedSkills...),
	}
	grant.Revalidate = func(checkCtx context.Context) error {
		// The exact Agent and scope digests include the named sandbox and
		// all three independent permission switches checked above.
		fresh, err := binding.recheck(checkCtx)
		if err == nil && grant.ManagedRequired {
			if current, ok := types.IMSandboxGrantFromContext(checkCtx); ok && current.ManagedSelected {
				allowed, checkErr := managedChannelIDs(fresh)
				if checkErr != nil || !slices.Contains(allowed, current.ConfigID) {
					return types.ErrIMSandboxDenied
				}
			}
		}
		return err
	}
	ctx = types.WithIMSandboxGrant(ctx, grant)
	if !binding.msg.hasOctoIdentity() || binding.msg.octoIdentityGeneration == "" || binding.mappingID == "" {
		return ctx
	}
	// Native revisions concatenate several UUIDs and a timestamp. Keep the
	// identity opaque and bounded, without folding the current publication
	// eligibility into ownership. Revalidate still compares the full scope.
	revision := scope.Revision
	if scope.OpenOriginals != "" {
		revision = strings.TrimSuffix(revision, ":open:"+scope.OpenOriginals)
	}
	if strings.TrimSpace(revision) == "" {
		return ctx
	}
	generation := sha256.Sum256([]byte(revision))
	identity := types.IMWorkspaceIdentity{
		TenantID: binding.tenantID, SessionID: binding.sessionID, AgentID: binding.agentID, Subject: binding.msg.UserID,
		ConnectionID: binding.channelID, MappingID: binding.mappingID, AccountID: binding.accountID,
		BotGeneration: binding.msg.octoIdentityGeneration, ScopeID: binding.scopeID, Revision: hex.EncodeToString(generation[:]),
		Delivery: scope.AllowFileDelivery,
	}
	switch binding.msg.ChatType {
	case ChatTypeDirect:
		identity.ConversationKind, identity.ConversationID = "private", binding.msg.UserID
		if binding.msg.Extra["octo_group_id"] != "" || binding.msg.Extra["octo_subarea_id"] != "" {
			return ctx
		}
	case ChatTypeGroup:
		identity.ConversationKind, identity.ConversationID = "group", binding.msg.Extra["octo_group_id"]
		if sub := binding.msg.Extra["octo_subarea_id"]; sub != "" {
			identity.ConversationKind, identity.SubchannelID = "subchannel", sub
		}
	default:
		return ctx
	}
	return types.WithIMWorkspaceIdentity(ctx, identity)
}

// ConfigureIMEnvironmentSelector binds the office selector before starting adapters.
func (s *Service) ConfigureIMEnvironmentSelector(selectEnv func(context.Context, []string) (context.Context, error), preview func(context.Context, *types.CustomAgent, []string, bool) bool) {
	s.selectIMEnvironment = selectEnv
	s.previewIMEnvironment = preview
}

func managedChannelIDs(ch *IMChannel) ([]string, error) {
	if ch == nil || !ch.isOcto() {
		return nil, types.ErrIMSandboxDenied
	}
	config, err := ParseCredentials(ch.Credentials)
	if err != nil {
		return nil, types.ErrIMSandboxDenied
	}
	return managedCandidateIDs(config)
}

func managedCandidateIDs(config map[string]any) ([]string, error) {
	raw, ok := config["im_sandbox_candidate_ids"]
	if !ok {
		return nil, nil
	}
	ids, ok := raw.([]any)
	if !ok || len(ids) > 8 {
		return nil, types.ErrIMSandboxDenied
	}
	var out []string
	for _, v := range ids {
		id, ok := v.(string)
		if !ok || strings.TrimSpace(id) != id || id == "" || len(id) > 36 || slices.Contains(out, id) || id == types.SandboxConfigIDGlobalDefault || sandbox.IsHostSkillTarget(id) {
			return nil, types.ErrIMSandboxDenied
		}
		out = append(out, id)
	}
	return out, nil
}
