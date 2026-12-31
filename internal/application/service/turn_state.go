package service

import (
	"context"
	"maps"
	"slices"
)

// serviceTurnStateKey is unexported and deliberately NOT registered in
// types.ContextKeysClonedAcrossDetach so logger.CloneContext never leaks
// request- or turn-scoped internal service state across detached clones.
type serviceTurnStateKey struct{}

// serviceTurnState consolidates all private per-turn/per-task internal state
// in internal/application/service behind a single copy-on-write context carrier.
type serviceTurnState struct {
	agentSetupSandbox          *agentSetupSandbox
	agentSandboxBlocked        bool
	agentImageAnalysis         agentImageAnalysis
	childSource                childSource
	hasChildSource             bool
	childSearchScope           childSearchScope
	hasChildSearchScope        bool
	channelCheckpoint          *channelCheckpoint
	evidenceRelease            string
	hasEvidenceRelease         bool
	imProjectSourceCheck       func(context.Context) error
	imProjectSourceEvidence    IMProjectSourceEvidence
	hasIMProjectSourceEvidence bool
	imSandboxConfigBaseline    [32]byte
	hasIMSandboxConfigBaseline bool
	imSandboxFreshTurn         bool
	imSkillFingerprint         [32]byte
	hasIMSkillFingerprint      bool
	imAdmittedSkills           []imSkillIdentity
	hasIMAdmittedSkills        bool
	imSkillRevalidator         imSkillRevalidator
	managedTurn                *managedTurn
	skillTurnGuard             skillTurnGuard
	webSandboxRead             bool
	shellReadRun               string
	shellReadBudget            int
	workspaceObjectRead        string
	hasWorkspaceObjectRead     bool
	workspaceLanded            int64
	hasWorkspaceLanded         bool
	attempt                    int
	deleteTaskRetried          bool
	kbActivitySuppressed       bool
	kbActivityTask             kbActivityTaskMetadata
	hasKBActivityTask          bool
	knowledgeCleanup           knowledgeCleanupScope
	hasKnowledgeCleanup        bool
	preparedFileImport         preparedFileImportScope
	hasPreparedFileImport      bool
	wikiCorrection             bool
	wikiDraftRead              wikiDraftRead
	hasWikiDraftRead           bool
	wikiMeter                  wikiMeter
	hasWikiMeter               bool
	wikiPageRawRead            bool
	wikiRetryStream            bool
}

func (s *serviceTurnState) clone() *serviceTurnState {
	if s == nil {
		return &serviceTurnState{}
	}
	copied := *s
	if s.hasIMProjectSourceEvidence {
		copied.imProjectSourceEvidence.Originals = slices.Clone(s.imProjectSourceEvidence.Originals)
		copied.imProjectSourceEvidence.References = slices.Clone(s.imProjectSourceEvidence.References)
		copied.imProjectSourceEvidence.ResumeSources = slices.Clone(s.imProjectSourceEvidence.ResumeSources)
	}
	if s.hasIMAdmittedSkills {
		copied.imAdmittedSkills = slices.Clone(s.imAdmittedSkills)
	}
	if s.hasChildSearchScope {
		copied.childSearchScope.owners = maps.Clone(s.childSearchScope.owners)
	}
	if s.hasKnowledgeCleanup {
		copied.knowledgeCleanup.bindings = maps.Clone(s.knowledgeCleanup.bindings)
	}
	if s.hasWikiMeter {
		copied.wikiMeter.claims = slices.Clone(s.wikiMeter.claims)
	}
	return &copied
}

func serviceTurnStateFromContext(ctx context.Context) *serviceTurnState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(serviceTurnStateKey{}).(*serviceTurnState)
	return state
}

// withServiceTurnState shallow-copies the parent *serviceTurnState (and clones
// owned slices/maps) before invoking mutate so derived or sibling contexts
// never mutate parent state in-place.
func withServiceTurnState(ctx context.Context, mutate func(*serviceTurnState)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	next := serviceTurnStateFromContext(ctx).clone()
	if mutate != nil {
		mutate(next)
	}
	return context.WithValue(ctx, serviceTurnStateKey{}, next)
}

func withAgentSetupSandbox(ctx context.Context, setup *agentSetupSandbox) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.agentSetupSandbox = setup
	})
}

func agentSetupSandboxFromContext(ctx context.Context) *agentSetupSandbox {
	if s := serviceTurnStateFromContext(ctx); s != nil {
		return s.agentSetupSandbox
	}
	return nil
}

func withAgentSandboxBlocked(ctx context.Context, blocked bool) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.agentSandboxBlocked = blocked
	})
}

func withChildSource(ctx context.Context, source childSource) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.childSource = source
		s.hasChildSource = true
	})
}

func childSourceFromContext(ctx context.Context) (childSource, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasChildSource {
		return s.childSource, true
	}
	return childSource{}, false
}

func withEvidenceRelease(ctx context.Context, revision string) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.evidenceRelease = revision
		s.hasEvidenceRelease = true
	})
}

func withIMSandboxFreshTurn(ctx context.Context, fresh bool) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.imSandboxFreshTurn = fresh
	})
}

func withIMSandboxConfigBaselineValue(ctx context.Context, fingerprint [32]byte) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.imSandboxConfigBaseline = fingerprint
		s.hasIMSandboxConfigBaseline = true
	})
}

func imSandboxConfigBaselineFromContext(ctx context.Context) ([32]byte, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasIMSandboxConfigBaseline {
		return s.imSandboxConfigBaseline, true
	}
	return [32]byte{}, false
}

func withIMSkillFingerprint(ctx context.Context, fingerprint [32]byte) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.imSkillFingerprint = fingerprint
		s.hasIMSkillFingerprint = true
	})
}

func imSkillFingerprintFromContext(ctx context.Context) ([32]byte, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasIMSkillFingerprint {
		return s.imSkillFingerprint, true
	}
	return [32]byte{}, false
}

func withIMAdmittedSkills(ctx context.Context, skills []imSkillIdentity) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.imAdmittedSkills = slices.Clone(skills)
		s.hasIMAdmittedSkills = true
	})
}

func imAdmittedSkillsFromContext(ctx context.Context) ([]imSkillIdentity, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasIMAdmittedSkills {
		return slices.Clone(s.imAdmittedSkills), true
	}
	return nil, false
}

func imSkillRevalidatorFromContext(ctx context.Context) (imSkillRevalidator, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.imSkillRevalidator != nil {
		return s.imSkillRevalidator, true
	}
	return nil, false
}

func skillTurnGuardFromContext(ctx context.Context) (skillTurnGuard, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.skillTurnGuard != nil {
		return s.skillTurnGuard, true
	}
	return nil, false
}

func withShellReadScope(ctx context.Context, runID string, budget int) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.shellReadRun = runID
		s.shellReadBudget = budget
	})
}

func withWikiRetryStream(ctx context.Context, enabled bool) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.wikiRetryStream = enabled
	})
}

func withWorkspaceObjectRead(ctx context.Context, path string) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.workspaceObjectRead = path
		s.hasWorkspaceObjectRead = true
	})
}

func hasWorkspaceObjectRead(ctx context.Context, path string) bool {
	s := serviceTurnStateFromContext(ctx)
	return s != nil && s.hasWorkspaceObjectRead && s.workspaceObjectRead == path
}

func hasWikiRetryStream(ctx context.Context) bool {
	s := serviceTurnStateFromContext(ctx)
	return s != nil && s.wikiRetryStream
}

func withWikiPageRawRead(ctx context.Context, raw bool) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.wikiPageRawRead = raw
	})
}

func withWikiCorrection(ctx context.Context, correcting bool) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.wikiCorrection = correcting
	})
}

func hasWikiCorrection(ctx context.Context) bool {
	s := serviceTurnStateFromContext(ctx)
	return s != nil && s.wikiCorrection
}

func wikiMeterFromContext(ctx context.Context) (wikiMeter, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasWikiMeter {
		return s.wikiMeter, true
	}
	return wikiMeter{}, false
}

func knowledgeCleanupFromContext(ctx context.Context) (knowledgeCleanupScope, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasKnowledgeCleanup {
		return s.knowledgeCleanup, true
	}
	return knowledgeCleanupScope{}, false
}

func withWorkspaceLanded(ctx context.Context, landed int64) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.workspaceLanded = landed
		s.hasWorkspaceLanded = true
	})
}

func workspaceLandedFromContext(ctx context.Context) (int64, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasWorkspaceLanded {
		return s.workspaceLanded, true
	}
	return 0, false
}

func withWebSandboxRead(ctx context.Context, strict bool) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.webSandboxRead = strict
	})
}

func isWebSandboxRead(ctx context.Context) bool {
	s := serviceTurnStateFromContext(ctx)
	return s != nil && s.webSandboxRead
}

func wikiPageRawReadFromContext(ctx context.Context) bool {
	s := serviceTurnStateFromContext(ctx)
	return s != nil && s.wikiPageRawRead
}
