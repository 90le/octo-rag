package answerevidence

import "context"

type (
	unavailableToolsKey struct{}
	subagentScopeKey    struct{}
)

// DocumentLookup uses the original turn, never attachments or a quoted answer.
func DocumentLookup(ctx context.Context) bool {
	lookup, _ := ctx.Value(classifiedNoneKey{}).(bool)
	return lookup
}

// WithSubagentScope marks a child collaboration execution that lacks both
// source-browsing and official release-lookup tools, so non-repository
// workspace/document outputs are not overwritten by release/source fallbacks.
func WithSubagentScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, subagentScopeKey{}, true)
}

func subagentScope(ctx context.Context) bool {
	scoped, _ := ctx.Value(subagentScopeKey{}).(bool)
	return scoped
}

func subagentNonRepoScope(ctx context.Context) bool {
	if !subagentScope(ctx) {
		return false
	}
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return !state.hasRepoTarget && len(state.requiredReleases) == 0 && len(state.requiredRepos) == 0
}

// WithToolScope narrows the available proof paths for this execution without
// changing the original obligations observed by the IM and streaming layers.
func WithToolScope(ctx context.Context, source, release bool) context.Context {
	disabled, _ := ctx.Value(unavailableToolsKey{}).(evidenceNeeds)
	if !source {
		disabled |= needSource
	}
	if !release {
		disabled |= needRelease
	}
	return context.WithValue(ctx, unavailableToolsKey{}, disabled)
}

// ToolUnavailable also guards evidence replayed from a suspended run.
func ToolUnavailable(ctx context.Context, intent Intent) bool {
	disabled, _ := ctx.Value(unavailableToolsKey{}).(evidenceNeeds)
	return disabled.has(intent)
}

// An ambiguous product question may be answered as documented when its
// specialized tool is absent. Never promote a document hit to repository
// provenance or change the contract shared with other executions.
func documentOnlyScope(ctx context.Context) bool {
	state := stateFrom(ctx)
	return state != nil && state.documentAlternative && ToolUnavailable(ctx, state.intent)
}

func documentedAnswer(ctx context.Context) bool {
	if !documentOnlyScope(ctx) {
		return false
	}
	state := stateFrom(ctx)
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.documentEvidence
}

func unavailableProof(ctx context.Context) evidenceNeeds {
	if documentedAnswer(ctx) || subagentNonRepoScope(ctx) {
		return 0
	}
	var missing evidenceNeeds
	if ToolUnavailable(ctx, IntentSource) && (Requires(ctx, IntentSource) ||
		(Requires(ctx, IntentIntegration) && len(RequiredRepositories(ctx)) > 0)) {
		missing |= needSource
	}
	if ToolUnavailable(ctx, IntentRelease) && Requires(ctx, IntentRelease) {
		missing |= needRelease
	}
	return missing
}

func unavailableReply(ctx context.Context, missing evidenceNeeds) string {
	if isChinese(ctx) {
		switch missing {
		case needSource:
			return "当前对话无法查阅源码，不能核实具体实现。"
		case needRelease:
			return "当前对话无法查询官方发布记录，不能核实最新版本。"
		default:
			return "当前对话无法查阅源码和官方发布记录，不能核实最新版本的实现。"
		}
	}
	switch missing {
	case needSource:
		return "Source access is unavailable in this conversation. I cannot verify the implementation."
	case needRelease:
		return "Official release records are unavailable in this conversation. I cannot verify the latest version."
	default:
		return "I cannot verify the latest implementation without access to source and official release records."
	}
}

func scopedGuidance(ctx context.Context) string {
	if DocumentLookup(ctx) {
		return "Use authorized documents or visible citations. " +
			"Answer only the current request. Use prior turns to resolve references, not as a backlog of questions. " +
			"For attribution, search the original spelling first and respect explicit exclusions. " +
			"Lead with the exact file name and a verified page or section when available. " +
			"Quote a short matching passage. " +
			"Keep near matches separate. " +
			"Never silently correct a term or infer equivalence or version from similar spelling. " +
			"If only a near match exists, say the exact term is unverified and ask for clarification. " +
			"For a simple lookup, stop once the requested evidence is verified. " +
			"Omit unrelated files and repeated titles while retaining required citations. " +
			"For settings, explain the relevant controls. " +
			"If the source cannot be verified, explain what is missing. " +
			"Do not infer a file name or request repository access."
	}
	if documentOnlyScope(ctx) {
		return "Use an authorized document passage and attribute the answer to that document. " +
			"Do not claim to have inspected source code or verified the latest official release."
	}
	if missing := unavailableProof(ctx); missing != 0 {
		return unavailableReply(ctx, missing)
	}
	if Requires(ctx, IntentIntegration) && ToolUnavailable(ctx, IntentSource) && !Requires(ctx, IntentRelease) {
		if isChinese(ctx) {
			return "请依据当前授权的文档或 Wiki 正文确认支持或兼容性。目录、标题和检索未命中不能证明结论，证据不足时请说明无法确认。"
		}
		return "Verify support or compatibility with an authorized document or wiki passage. Titles and missing results prove neither support nor lack of support."
	}
	return ""
}
