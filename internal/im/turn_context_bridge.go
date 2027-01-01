package im

import (
	"context"
	"slices"
	"sync/atomic"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
)

// imTurnStateKey is unexported and deliberately NOT registered in
// types.ContextKeysClonedAcrossDetach so logger.CloneContext never leaks
// request-scoped IM turn state across detached clones.
type imTurnStateKey struct{}

// imTurnState consolidates private per-turn IM execution, delivery, progress,
// and collaboration state behind a single copy-on-write context carrier.
type imTurnState struct {
	octoBusinessPort         OctoBusinessPort
	octoIntegrationPort      OctoIntegrationPort
	outputVerification       *outputVerification
	artifactTurn             *imArtifactTurn
	richMedia                *imRichMediaPending
	artifactListCheck        *atomic.Pointer[artifactListEligibility]
	octoArtifactGuard        bool
	fileRequest              bool
	saveOnly                 bool
	hasSaveOnly              bool
	prohibitPersistence      bool
	hasProhibitPersistence   bool
	prohibitFileDelivery     bool
	projectOutputIndependent bool
	projectOutputProof       appservice.IMProjectOutputProof
	completionState          *imCompletionState
	finalDeliveryCommit      func(context.Context) error
	executionContext         string
	octoTeamTurn             *octoTeamTurn
	resumingTeam             func(context.Context) error
	liveOctoChannel          *IMChannel
	admittedOctoScope        *ExecutionScope
	externalFileOrigins      []externalFileOrigin
	hasExternalFileOrigins   bool
	externalSources          *externalSources
	privateOriginalTurn      bool
	knowledgeDelivery        *knowledgeDeliveryState
	outputEditOrigin         *outputPointer
	outputBinding            *octoExecutionBinding
	octoTaskExecutionState   *octoTaskExecutionState
	octoTaskTerminalWrite    octoTaskTerminalWriteKind
	teamOutputOrigins        []string
	hasTeamOutputOrigins     bool
	textOutput               *textOutputStage
	turnAssistantBinding     *octoExecutionBinding
	projectTurnActive        bool
	projectTurnFinished      bool
	projectDeliveryBlocked   bool
	projectDeferredOriginals bool
	projectDeferredDelivery  bool
	projectTurnRequested     bool
	projectOutputStage       *imProjectOutputStage
	projectOutputCommitted   bool
	projectOutputRevision    string
	projectOutputPointer     bool
	projectOutputHeadOnly    bool
	projectOutputReceipt     string
	projectOutputUncertain   bool
	relayAuthCache           RelayAuthCacheCarrier
	freshAdmitted            *freshAdmittedScope
	sandboxUnavailable       bool
	sandboxUsed              *atomic.Bool
	inflight                 *inflightEntry
	sourceProof              *imSourceProof
	teamProgress             *TeamProgressConfig
	turnQuiescence           func(error)
	processingProgress       any
	progressToolsHidden      bool
	activeSteer              *activeSteerTurn
}

func (s *imTurnState) clone() *imTurnState {
	if s == nil {
		return &imTurnState{artifactListCheck: new(atomic.Pointer[artifactListEligibility])}
	}
	copied := *s
	copied.outputVerification = s.outputVerification.clone()
	if s.hasExternalFileOrigins {
		copied.externalFileOrigins = slices.Clone(s.externalFileOrigins)
	}
	if s.hasTeamOutputOrigins {
		copied.teamOutputOrigins = slices.Clone(s.teamOutputOrigins)
	}
	if s.teamProgress != nil {
		tp := *s.teamProgress
		tp.PlannedNames = slices.Clone(s.teamProgress.PlannedNames)
		copied.teamProgress = &tp
	}
	return &copied
}

func imTurnStateFromContext(ctx context.Context) *imTurnState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(imTurnStateKey{}).(*imTurnState)
	return state
}

// withIMTurnState shallow-copies the parent *imTurnState (and clones any owned
// slices or sub-configs) before invoking mutate so derived or sibling contexts
// never mutate parent state in-place.
func withIMTurnState(ctx context.Context, mutate func(*imTurnState)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	next := imTurnStateFromContext(ctx).clone()
	if mutate != nil {
		mutate(next)
	}
	return context.WithValue(ctx, imTurnStateKey{}, next)
}

// ensureIMSandboxUsedState ensures the context carries an imTurnState with a
// shared atomic sandbox-usage tracker so EventAgentToolCall and final failure
// rendering observe the same per-turn state across child contexts.
func ensureIMSandboxUsedState(ctx context.Context) context.Context {
	if st := imTurnStateFromContext(ctx); st != nil && st.sandboxUsed != nil {
		return ctx
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		if s.sandboxUsed == nil {
			s.sandboxUsed = &atomic.Bool{}
		}
	})
}
