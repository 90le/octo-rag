package types

import (
	"context"
	"slices"

	"gorm.io/gorm"
)

// OctoQuestionTextKey holds the transport-validated question without the
// addressed Bot's native mention.
const OctoQuestionTextKey = "octo_question_text"

// OctoAddressedQuestion reads the normalized text of a native mention.
func OctoAddressedQuestion(extra map[string]string) (string, bool) {
	text, ok := extra[OctoQuestionTextKey]
	return text, ok && extra["octo_addressed"] == "true"
}

// TenantPublicIMKnowledgeBasesQuery selects live tenant-wide IM query grants.
func TenantPublicIMKnowledgeBasesQuery(ctx context.Context, db *gorm.DB, tenantID uint64) *gorm.DB {
	return db.WithContext(ctx).Table("knowledge_bases").
		Where("tenant_id = ? AND im_visibility = ? AND is_temporary = FALSE AND deleted_at IS NULL", tenantID, KBIMVisibilityTenantPublic)
}

// TenantPublicIMKnowledgeBaseIDs lists query and original grants after native admission.
func TenantPublicIMKnowledgeBaseIDs(ctx context.Context, db *gorm.DB, tenantID uint64) ([]string, error) {
	ids := []string{}
	if db == nil {
		return ids, nil
	}
	err := TenantPublicIMKnowledgeBasesQuery(ctx, db, tenantID).Order("id ASC").Pluck("id", &ids).Error
	return ids, err
}

// MergeSortedUniqueIDs keeps invalid blank IDs visible to admission validators.
func MergeSortedUniqueIDs(groups ...[]string) []string {
	ids := []string{}
	for _, group := range groups {
		ids = append(ids, group...)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// IMEffectiveScopeInput separates explicit bindings, published selections and grants.
type IMEffectiveScopeInput struct {
	BoundQueryIDs  []string
	OpenQueryIDs   []string
	HasOpenScope   bool
	PublicQueryIDs []string
	ManageIDs      []string
}

// IMEffectiveScope keeps maintenance independent of query and original access.
type IMEffectiveScope struct {
	QueryKnowledgeBaseIDs    []string
	OriginalKnowledgeBaseIDs []string
	ManageKnowledgeBaseIDs   []string
	PublicKnowledgeBaseIDs   []string
	OpenKnowledgeBaseIDs     []string
}

// ResolveIMEffectiveScope includes legacy selections without displacing bindings.
// Keep independent slices so narrowing a downstream query cannot mutate the original grant.
func ResolveIMEffectiveScope(in IMEffectiveScopeInput) IMEffectiveScope {
	out := IMEffectiveScope{
		PublicKnowledgeBaseIDs: MergeSortedUniqueIDs(in.PublicQueryIDs),
		ManageKnowledgeBaseIDs: MergeSortedUniqueIDs(in.ManageIDs),
	}
	selected := in.BoundQueryIDs
	if in.HasOpenScope {
		out.OpenKnowledgeBaseIDs = MergeSortedUniqueIDs(in.OpenQueryIDs)
		selected = MergeSortedUniqueIDs(in.BoundQueryIDs, out.OpenKnowledgeBaseIDs)
	}
	out.QueryKnowledgeBaseIDs = MergeSortedUniqueIDs(selected, out.PublicKnowledgeBaseIDs)
	out.OriginalKnowledgeBaseIDs = slices.Clone(out.QueryKnowledgeBaseIDs)
	return out
}

// ResolveIMEffectiveScopeFromDB refreshes public grants on every authorization.
func ResolveIMEffectiveScopeFromDB(ctx context.Context, db *gorm.DB, tenantID uint64, in IMEffectiveScopeInput) (IMEffectiveScope, error) {
	public, err := TenantPublicIMKnowledgeBaseIDs(ctx, db, tenantID)
	if err != nil {
		return IMEffectiveScope{}, err
	}
	in.PublicQueryIDs = public
	return ResolveIMEffectiveScope(in), nil
}

// IMAuthoritySnapshot freezes a single IM turn's strictly separated
// knowledge scopes and sandbox requests at admission.
type IMAuthoritySnapshot struct {
	QueryKnowledgeBaseIDs    []string
	OriginalKnowledgeBaseIDs []string
	ManageKnowledgeBaseIDs   []string
	OpenOriginalsRevision    string
	HasOpenOriginals         bool
	SandboxRequests          IMSandboxRequests
	HasSandboxRequests       bool
}

// Never propagate this private key across detached contexts.
type (
	imTurnAuthorityKey struct{}
	imTurnAuthority    struct {
		hasKnowledgeScope                                     bool
		knowledgeBaseIDs, manageKnowledgeBaseIDs              []string
		publicWebAuthorizer                                   IMWebAuthorizer
		hasOpenOriginals, hasOriginalScope                    bool
		openOriginalsRevision                                 string
		originalScopeIDs                                      []string
		originalCheck                                         func(context.Context, string, string, string) (string, error)
		hasSandboxPolicy, hasSandboxRequests, hasSandboxGrant bool
		sandboxPolicy                                         string
		sandboxRequests                                       IMSandboxRequests
		sandboxGrant                                          IMSandboxGrant
		hasWorkspaceIdentity                                  bool
		workspaceIdentity                                     IMWorkspaceIdentity
	}
)

func imTurnAuthorityFromContext(ctx context.Context) *imTurnAuthority {
	if ctx != nil {
		if a, ok := ctx.Value(imTurnAuthorityKey{}).(*imTurnAuthority); ok {
			return a
		}
	}
	return &imTurnAuthority{}
}

func withIMTurnAuthority(ctx context.Context, mutate func(*imTurnAuthority)) context.Context {
	next := *imTurnAuthorityFromContext(ctx)
	next.knowledgeBaseIDs = slices.Clone(next.knowledgeBaseIDs)
	next.originalScopeIDs = slices.Clone(next.originalScopeIDs)
	next.manageKnowledgeBaseIDs = slices.Clone(next.manageKnowledgeBaseIDs)
	next.sandboxGrant.SelectedSkillNames = slices.Clone(next.sandboxGrant.SelectedSkillNames)
	mutate(&next)
	return context.WithValue(ctx, imTurnAuthorityKey{}, &next)
}

// WithIMAuthoritySnapshot installs the admitted scopes together, without
// carrying the previous turn's live authorizers or sandbox grants into the new turn.
func WithIMAuthoritySnapshot(ctx context.Context, snap IMAuthoritySnapshot) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) {
		a.hasKnowledgeScope = true
		a.knowledgeBaseIDs = slices.Clone(snap.QueryKnowledgeBaseIDs)
		a.manageKnowledgeBaseIDs = slices.Clone(snap.ManageKnowledgeBaseIDs)
		a.publicWebAuthorizer = nil
		a.originalCheck = nil
		a.hasOpenOriginals = snap.HasOpenOriginals || snap.OpenOriginalsRevision != ""
		a.openOriginalsRevision = snap.OpenOriginalsRevision
		a.hasOriginalScope = a.hasOpenOriginals
		a.originalScopeIDs = nil
		if a.hasOriginalScope {
			a.originalScopeIDs = slices.Clone(snap.OriginalKnowledgeBaseIDs)
		}
		a.hasSandboxRequests = snap.HasSandboxRequests
		a.sandboxRequests = IMSandboxRequests{}
		if snap.HasSandboxRequests {
			a.sandboxRequests = snap.SandboxRequests
		}
		a.hasSandboxPolicy = false
		a.sandboxPolicy = ""
		a.hasSandboxGrant = false
		a.sandboxGrant = IMSandboxGrant{}
		a.hasWorkspaceIdentity = false
		a.workspaceIdentity = IMWorkspaceIdentity{}
	})
}

// IMAuthoritySnapshotFromContext returns a private copy of an admitted scope.
func IMAuthoritySnapshotFromContext(ctx context.Context) (IMAuthoritySnapshot, bool) {
	a := imTurnAuthorityFromContext(ctx)
	if !a.hasKnowledgeScope {
		return IMAuthoritySnapshot{}, false
	}
	return IMAuthoritySnapshot{
		QueryKnowledgeBaseIDs:    slices.Clone(a.knowledgeBaseIDs),
		OriginalKnowledgeBaseIDs: slices.Clone(a.originalScopeIDs),
		ManageKnowledgeBaseIDs:   slices.Clone(a.manageKnowledgeBaseIDs),
		OpenOriginalsRevision:    a.openOriginalsRevision,
		HasOpenOriginals:         a.hasOpenOriginals,
		SandboxRequests:          a.sandboxRequests,
		HasSandboxRequests:       a.hasSandboxRequests,
	}, true
}

// IMWebAuthorizer rechecks a native IM scope immediately before public network
// access. It is provided by the admitted channel, not by a model or user prompt.
type IMWebAuthorizer func(context.Context) error

// WithIMPublicWebAuthorizer binds a live check for this admitted turn.
func WithIMPublicWebAuthorizer(ctx context.Context, authorize IMWebAuthorizer) context.Context {
	if authorize == nil {
		return ctx
	}
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) { a.publicWebAuthorizer = authorize })
}

// IMPublicWebAuthorizer returns the live check, if authorized.
func IMPublicWebAuthorizer(ctx context.Context) IMWebAuthorizer {
	return imTurnAuthorityFromContext(ctx).publicWebAuthorizer
}

// HasIMKnowledgeScope distinguishes an empty IM scope from an unscoped caller.
func HasIMKnowledgeScope(ctx context.Context) bool {
	return imTurnAuthorityFromContext(ctx).hasKnowledgeScope
}

// WithIMKnowledgeScope is set by the native IM admission policy, never by a
// model argument or HTTP identity header. A copy prevents later scope mutation.
func WithIMKnowledgeScope(ctx context.Context, ids []string) context.Context {
	// A newly admitted scope (including a delegated worker) must supply
	// its own live authorizer; never inherit a parent turn's web permission.
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) {
		a.hasKnowledgeScope = true
		a.knowledgeBaseIDs = slices.Clone(ids)
		a.publicWebAuthorizer = nil
	})
}

// IMKnowledgeScopeAllows checks the original channel policy independently of
// the agent's selected knowledge bases. An explicitly empty scope denies all.
func IMKnowledgeScopeAllows(ctx context.Context, kbID string) bool {
	a := imTurnAuthorityFromContext(ctx)
	return !a.hasKnowledgeScope || (kbID != "" && slices.Contains(a.knowledgeBaseIDs, kbID))
}

// RestrictIMAgentConfig applies admitted capabilities to a private configuration copy.
func RestrictIMAgentConfig(ctx context.Context, config *AgentConfig) *AgentConfig {
	a := imTurnAuthorityFromContext(ctx)
	if !a.hasKnowledgeScope || config == nil {
		return config
	}
	ids := a.knowledgeBaseIDs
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
