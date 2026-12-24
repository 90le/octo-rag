package types

import (
	"context"
	"slices"
)

// OctoQuestionTextKey holds the transport-validated question without the
// addressed Bot's native mention.
const OctoQuestionTextKey = "octo_question_text"

// OctoAddressedQuestion reads the normalized text of a native mention.
func OctoAddressedQuestion(extra map[string]string) (string, bool) {
	text, ok := extra[OctoQuestionTextKey]
	return text, ok && extra["octo_addressed"] == "true"
}

type (
	imKnowledgeScopeKey      struct{}
	imPublicWebAuthorizerKey struct{}
)

// IMWebAuthorizer rechecks a native IM scope immediately before public network
// access. It is provided by the admitted channel, not by a model or user prompt.
type IMWebAuthorizer func(context.Context) error

func WithIMPublicWebAuthorizer(ctx context.Context, authorize IMWebAuthorizer) context.Context {
	if authorize == nil {
		return ctx
	}
	return context.WithValue(ctx, imPublicWebAuthorizerKey{}, authorize)
}

func IMPublicWebAuthorizer(ctx context.Context) IMWebAuthorizer {
	authorize, _ := ctx.Value(imPublicWebAuthorizerKey{}).(IMWebAuthorizer)
	return authorize
}

func HasIMKnowledgeScope(ctx context.Context) bool {
	_, ok := ctx.Value(imKnowledgeScopeKey{}).([]string)
	return ok
}

// WithIMKnowledgeScope is set by the native IM admission policy, never by a
// model argument or HTTP identity header. A copy prevents later scope mutation.
func WithIMKnowledgeScope(ctx context.Context, ids []string) context.Context {
	// A newly admitted scope (including a delegated worker) must supply
	// its own live authorizer; never inherit a parent turn's web permission.
	ctx = context.WithValue(ctx, imPublicWebAuthorizerKey{}, IMWebAuthorizer(nil))
	return context.WithValue(ctx, imKnowledgeScopeKey{}, append([]string(nil), ids...))
}

// IMKnowledgeScopeAllows checks the original channel policy independently of
// the agent's selected knowledge bases. An explicitly empty scope denies all.
func IMKnowledgeScopeAllows(ctx context.Context, kbID string) bool {
	ids, scoped := ctx.Value(imKnowledgeScopeKey{}).([]string)
	if !scoped {
		return true
	}
	for _, id := range ids {
		if id != "" && id == kbID {
			return true
		}
	}
	return false
}

func RestrictIMAgentConfig(ctx context.Context, config *AgentConfig) *AgentConfig {
	ids, ok := ctx.Value(imKnowledgeScopeKey{}).([]string)
	if !ok || config == nil {
		return config
	}
	out := *config
	out.KnowledgeBases = append([]string(nil), ids...)
	out.KnowledgeIDs = nil
	allowed := map[string]bool{}
	for _, id := range ids {
		allowed[id] = true
	}
	out.SearchTargets = nil
	for _, target := range config.SearchTargets {
		if target != nil && allowed[target.KnowledgeBaseID] {
			out.SearchTargets = append(out.SearchTargets, target)
		}
	}
	out.LocalBrowserEnabled = false
	// A saved Agent switch alone never grants a public IM channel network access.
	// The trusted channel must also attach an exact-scope reauthorizer.
	out.WebSearchEnabled = out.WebSearchEnabled && IMPublicWebAuthorizer(ctx) != nil
	// The runtime AgentConfig uses tool names, not the quick-answer
	// WebFetchEnabled/DataAnalysisEnabled fields. Web tools are registered
	// separately from the authorized switch; never inherit analysis tools.
	out.AllowedTools = slices.DeleteFunc(slices.Clone(config.AllowedTools), func(name string) bool {
		switch name {
		case "web_search", "web_fetch", "data_analysis", "data_schema", "database_query":
			return true
		}
		return false
	})
	out.MCPSelectionMode = "none"
	out.MCPServices = nil
	out.PinnedMCPServiceIDs = nil
	grant, granted := IMSandboxGrantFromContext(ctx)
	if !granted || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) || config.SandboxConfigID != grant.ConfigID {
		out.SandboxConfigID = ""
	}
	if out.SandboxConfigID == "" || !granted || !grant.AllowSkills {
		out.SkillsEnabled = false
		out.AllowedSkills = nil
		out.TenantSkills = nil
		out.PinnedSkillNames = nil
	}
	// Never consult a local host skill tree in an IM turn.
	out.SkillDirs = nil
	off := false
	out.MemoryEnabled = &off
	out.SharedAgentReadOnly = true
	return &out
}
