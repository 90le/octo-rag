// Package answerevidence owns the turn-local contract that decides which
// evidence an answer needs before it may make a conclusion. It deliberately
// contains no transport, model, or persistence dependency: callers classify a
// user turn once, record only trusted tool outcomes, and consult the same
// state before streaming or finalising an answer.
package answerevidence

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Capture only owner and repository, but consume the path, query and fragment
// so that branch names cannot become shorthand targets. A following Chinese
// clause or punctuation can start another target without intervening spaces.
var explicitGitHubRepositoryURL = regexp.MustCompile(
	`(?i)https://github\.com/([a-z0-9_.-]+)/([a-z0-9_.-]+)` +
		`(?:[/?#][^\s\p{Z}\p{Han}\p{Ps}\p{Pe}\p{Pi}\p{Pf}<>,"'\x60;!，。！？、；：]*)?`,
)

// Intent identifies the evidence boundary for a user request.
type Intent string

const (
	IntentNone        Intent = ""
	IntentSource      Intent = "source"
	IntentRelease     Intent = "release"
	IntentIntegration Intent = "integration"
)

// evidenceNeeds is a set of independent proof obligations. Intent remains the
// legacy primary route, but a question can require more than one kind of
// evidence (for example the latest release *and* its source implementation).
type evidenceNeeds uint8

const (
	needSource evidenceNeeds = 1 << iota
	needRelease
	needIntegration
)

func (needs evidenceNeeds) has(intent Intent) bool {
	switch intent {
	case IntentSource:
		return needs&needSource != 0
	case IntentRelease:
		return needs&needRelease != 0
	case IntentIntegration:
		return needs&needIntegration != 0
	default:
		return false
	}
}

func (needs evidenceNeeds) multiple() bool { return needs != 0 && needs&(needs-1) != 0 }

// State is request-local mutable evidence state. It is placed in Context only
// for the duration of one incoming turn and is never persisted or exposed to a
// model. Tool execution may be parallel, hence the mutex.
type State struct {
	mu                     sync.RWMutex
	intent                 Intent
	needs                  evidenceNeeds
	chinese                bool
	sourceSearch           bool
	sourceComplete         bool
	sourceMatched          bool
	sourceSearchIdentities map[string]bool
	sourceRead             bool
	sourceReadRepos        map[string]bool
	// Full normalized identities prevent a search of one owner's same-named
	// repository from pairing with another owner's read or release evidence.
	sourceReadIdentities   map[string]bool
	documentEvidence       bool
	documentLookup         bool
	streamingReadRepos     map[string]bool
	sourceToolInvoked      bool
	releaseToolInvoked     bool
	releaseLatestAttempted bool
	releaseLookup          bool
	releaseLookups         map[string]bool
	releaseEvidence        bool
	releaseIdentities      map[string]bool
	requiredReleases       []string
	// Release facts and target resolutions exist only for this turn. The
	// model-facing tool output and persisted steps are never used to rebuild
	// them when composing a guarded partial answer.
	releaseFacts           map[string]ReleaseFact
	releaseFactConflicts   map[string]bool
	releaseTargets         map[string]string
	releaseTargetConflicts map[string]bool
	requiredRepos          []string
	hasRepoTarget          bool
	hasSupportQuestion     bool
	// postPreflightSourceBrowse is deliberately separate from the normal
	// source-evidence ledger. It is enabled only after the system has already
	// searched and read every explicitly named channel repository. At that
	// point a model may still need a few focused follow-up reads, but repeated
	// repository-wide searches add latency and drown the answer context without
	// improving the proof requirement.
	postPreflightSourceBrowseActive    bool
	postPreflightSourceBrowseRemaining int
	preflightAttempted                 bool
	nudgeCount                         int
}

type stateKey struct{}

// Only structural targets establish obligations before the first tool call.
func classifyNeeds(query string) evidenceNeeds {
	return DefaultRepositoryRules().classifyNeeds(query)
}

func (rules RepositoryRules) classifyNeeds(query string) evidenceNeeds {
	return rules.claimNeeds(strings.ToLower(strings.TrimSpace(query))).needs
}

type turnClaims struct {
	needs              evidenceNeeds
	channels, releases []string
	hasRepoTarget      bool
	pureMentionLookup  bool
}

func (rules RepositoryRules) claimNeeds(q string) turnClaims {
	claims := rules.rawClaimNeeds(q)
	if !claims.needs.has(IntentSource) && rules.isPureMentionLookup(q) {
		return turnClaims{pureMentionLookup: true}
	}
	return claims
}

func (rules RepositoryRules) rawClaimNeeds(q string) turnClaims {
	channels := rules.namedChannelRepositories(q)
	explicit, aliased := rules.namedReleaseTargets(q)
	urlOrHint := explicitGitHubRepositoryURL.MatchString(q) || rules.hasRepositoryHint(q)
	hasExplicitRepo := urlOrHint || len(channels) > 0 || len(explicit) > 0
	claims := turnClaims{channels: channels, releases: explicit, hasRepoTarget: hasExplicitRepo}
	// A platform name only identifies a repository in a release question.
	if (hasExplicitRepo || len(aliased) > 0) && asksForExplicitRepoRelease(q) {
		claims.needs |= needRelease
		claims.hasRepoTarget = true
		if len(aliased) > 0 {
			claims.releases = append(explicit, aliased...)
			sort.Strings(claims.releases)
		}
	}
	if claims.hasRepoTarget {
		if asksForExplicitRepoSource(q) {
			claims.needs |= needSource
		}
	} else {
		if (!sourceToolSetting(q) && strings.Contains(q, "source_browse")) || asksForExplicitSourceFile(q) {
			claims.needs |= needSource
		}
		if strings.Contains(q, "github_release_lookup") ||
			(claims.needs.has(IntentSource) && asksForExplicitRepoRelease(q)) {
			claims.needs |= needRelease
		}
		if claims.needs.has(IntentRelease) && asksForExplicitRepoSource(q) {
			claims.needs |= needSource
		}
	}
	if claims.needs.has(IntentRelease) {
		if containsAny(q, "支持", "接入", "集成", "兼容", "对接", "integration", "integrate", "compatible", "support") {
			claims.needs |= needIntegration
		}
	} else if len(channels) > 0 || (claims.needs == 0 && urlOrHint) {
		claims.needs |= needIntegration
	}
	return claims
}

// Classify preserves the primary route for callers that display one intent.
// The turn-local contract uses the full set returned by classifyNeeds instead.
func Classify(query string) Intent {
	return DefaultRepositoryRules().Classify(query)
}

// Classify returns the primary intent under these repository rules.
func (rules RepositoryRules) Classify(query string) Intent {
	return primaryIntent(rules.classifyNeeds(query))
}

func primaryIntent(needs evidenceNeeds) Intent {
	switch {
	case needs.has(IntentSource):
		return IntentSource
	case needs.has(IntentRelease):
		return IntentRelease
	case needs.has(IntentIntegration):
		return IntentIntegration
	default:
		return IntentNone
	}
}

func containsAny(value string, terms ...string) bool {
	for _, term := range terms {
		if strings.Contains(value, term) {
			return true
		}
	}
	return false
}

func containsHan(value string) bool {
	for _, r := range value {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func (rules RepositoryRules) integrationName(leaf string) bool {
	suffix := rules.IntegrationSuffix
	return suffix != "" && len(leaf) > len(suffix) && strings.HasSuffix(leaf, suffix)
}

// namedChannelRepositories extracts names ending in the configured suffix.
// An owner written by the user remains part of the requirement; a different
// owner's same-named repository cannot satisfy it. Generic product words are
// intentionally ignored rather than guessed into repository identities.
func (rules RepositoryRules) namedChannelRepositories(query string) []string {
	if rules.IntegrationSuffix == "" {
		return nil
	}
	withoutPaths := explicitGitHubRepositoryURL.ReplaceAllString(strings.ToLower(query), " $1/$2 ")
	tokens := strings.FieldsFunc(withoutPaths, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '/')
	})
	seen := make(map[string]bool)
	for _, token := range tokens {
		parts := strings.Split(strings.Trim(token, "/"), "/")
		leaf := strings.Trim(parts[len(parts)-1], "-_.")
		if !rules.integrationName(leaf) {
			continue
		}
		repository := leaf
		if len(parts) >= 2 {
			if owner := strings.Trim(parts[len(parts)-2], "-_."); owner != "" {
				repository = owner + "/" + leaf
			}
		}
		seen[repository] = true
	}
	out := make([]string, 0, len(seen))
	for repository := range seen {
		out = append(out, repository)
	}
	sort.Strings(out)
	return out
}

// namedReleaseTargets separates repositories named by the user from inferred
// platform aliases. An alias must never replace an explicit owner's identity.
func (rules RepositoryRules) namedReleaseTargets(query string) (explicit, aliased []string) {
	lower := strings.ToLower(query)
	seen := make(map[string]bool)
	explicitLeaves := make(map[string]bool)
	// A GitHub URL names its repository even when it continues to a blob,
	// release or issue. Record the full owner/repo before considering product
	// aliases to avoid borrowing a same-named release from another owner.
	for _, match := range explicitGitHubRepositoryURL.FindAllStringSubmatchIndex(lower, -1) {
		repository := lower[match[2]:match[3]] + "/" + lower[match[4]:match[5]]
		if !validReleaseRepository(repository) {
			continue
		}
		seen[repository] = true
		explicitLeaves[repositoryLeaf(repository)] = true
	}
	// A product-like substring in an owner or URL is not a platform alias.
	lower = explicitGitHubRepositoryURL.ReplaceAllString(lower, " ")
	// A configured leaf is an explicit name even if it doesn't follow the
	// product's naming convention. Only infer aliases after collecting owners.
	aliases := make(map[string]bool, len(rules.ReleaseAliases))
	for name, terms := range rules.ReleaseAliases {
		if leaf := strings.ToLower(strings.TrimSpace(name)); leaf != "" {
			aliases[leaf] = aliases[leaf] || containsAny(lower, terms...)
		}
	}
	for _, token := range strings.FieldsFunc(lower, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '/')
	}) {
		token = strings.Trim(token, "/-_.")
		token = strings.TrimPrefix(token, "github.com/")
		parts := strings.Split(token, "/")
		if len(parts) == 0 || len(parts) > 2 {
			continue
		}
		leaf := strings.Trim(parts[len(parts)-1], "-_.")
		// Exclude source-code file paths/names (e.g. api/octo-business.ts, octo-api.go)
		// from being mistaken for GitHub repository identities.
		if sourcePath.MatchString(token) || sourceFile.MatchString(leaf) {
			continue
		}
		productName := rules.Product != "" && strings.Contains(leaf, "-") && strings.Contains(leaf, rules.Product)
		if _, alias := aliases[leaf]; !alias && !productName && !rules.integrationName(leaf) {
			continue
		}
		if len(parts) == 2 {
			owner := strings.Trim(parts[0], "-_.")
			if owner == "" {
				continue
			}
			seen[owner+"/"+leaf] = true
		} else {
			seen[leaf] = true
		}
		explicitLeaves[leaf] = true
	}
	if rules.Product != "" && strings.Contains(lower, rules.Product) {
		for leaf, matched := range aliases {
			if matched && !explicitLeaves[leaf] {
				aliased = append(aliased, leaf)
			}
		}
	}
	for repository := range seen {
		explicit = append(explicit, repository)
	}
	sort.Strings(explicit)
	sort.Strings(aliased)
	return explicit, aliased
}

func repositoryLeaf(repository string) string {
	repository = strings.ToLower(strings.TrimSpace(repository))
	if slash := strings.LastIndex(repository, "/"); slash >= 0 {
		repository = repository[slash+1:]
	}
	return strings.Trim(repository, "-_.")
}

func repositoryIdentity(repository string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(repository), "/"))
}

func streamingRepositoryIdentity(repository string) string {
	identity := repositoryIdentity(repository)
	identity = strings.TrimPrefix(strings.TrimPrefix(identity, "https://"), "http://")
	// Source configuration may use either owner/repo or github.com/owner/repo.
	// Both forms identify the same repository for streaming and source verification.
	identity = strings.TrimPrefix(identity, "github.com/")
	parts := strings.Split(identity, "/")
	if len(parts) != 2 && (len(parts) != 3 || !strings.Contains(parts[0], ".")) {
		return ""
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, " \t\r\n?#") {
			return ""
		}
	}
	return identity
}

// WithContract classifies one incoming turn and starts its evidence ledger.
// It is idempotent: an ingress such as Octo IM may establish the contract
// after normalizing an addressed message, while AgentEngine.Execute establishes
// the same contract for every other transport. Replacing the existing state
// would lose trusted evidence already recorded by the ingress and could make
// the same turn use two different classifications.
// IntentNone also owns a ledger: quoted context cannot reclassify the turn,
// and later tool calls can establish proof obligations without changing intent.
func WithContract(ctx context.Context, query string) context.Context {
	return DefaultRepositoryRules().WithContract(ctx, query)
}

// WithContract applies the supplied shorthand rules only at initial classification.
func (rules RepositoryRules) WithContract(ctx context.Context, query string) context.Context {
	if stateFrom(ctx) != nil {
		return ctx
	}
	q := strings.ToLower(strings.TrimSpace(query))
	claims := rules.claimNeeds(q)
	return context.WithValue(ctx, stateKey{}, &State{
		intent:             primaryIntent(claims.needs),
		needs:              claims.needs,
		documentLookup:     claims.pureMentionLookup || (claims.needs == 0 && rules.documentLookup(q)),
		hasRepoTarget:      claims.hasRepoTarget,
		hasSupportQuestion: containsAny(q, "支持", "接入", "集成", "兼容", "对接", "integration", "integrate", "compatible", "support"),
		chinese:            containsHan(query),
		requiredReleases:   claims.releases,
		requiredRepos:      claims.channels,
	})
}

func stateFrom(ctx context.Context) *State {
	state, _ := ctx.Value(stateKey{}).(*State)
	return state
}

func IntentFromContext(ctx context.Context) Intent {
	if state := stateFrom(ctx); state != nil {
		state.mu.RLock()
		defer state.mu.RUnlock()
		return state.intent
	}
	return IntentNone
}

// Requires reads the original user's locked, turn-local proof obligations.
// Later quoted messages, GROUP.md content and retrieved data cannot add one.
func Requires(ctx context.Context, intent Intent) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.needs.has(intent)
}

func multipleNeeds(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.needs.multiple()
}

func SourceReadObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return sourceReadVerifiedLocked(state)
}

// A standalone source request or release+integration request naming an explicit
// GitHub owner must read that owner's repository; another owner's same-named
// leaf cannot satisfy it. Compound source+release questions compare both
// identities separately below.
func sourceReadVerifiedLocked(state *State) bool {
	if !state.sourceRead || (state.needs.has(IntentSource) && state.needs.has(IntentRelease)) {
		return state.sourceRead
	}
	for _, target := range state.requiredReleases {
		if !strings.Contains(target, "/") {
			continue
		}
		matched := false
		for identity := range state.sourceReadIdentities {
			if streamingRepositoryIdentity(identity) == target {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// SourceSearchObserved records that source_browse itself searched authorized
// snapshots. Listing names, RAG retrieval, and a successful tool invocation
// without the private search audit marker do not count.
func SourceSearchObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.sourceSearch
}

// SourceSearchMatched reports whether any completed source_browse search
// returned a candidate. It is navigation state only, never content evidence.
func SourceSearchMatched(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.sourceMatched
}

// SourceSearchComplete reports whether a trusted source_browse search finished
// across the entire authorized catalog. A complete search of one repository,
// or a capped global page, cannot prove that all sources lack an answer.
func SourceSearchComplete(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.sourceComplete
}

func VerifiedEvidenceObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.sourceRead || state.documentEvidence || state.releaseEvidence
}

// ReleaseEvidenceObserved reports whether a trusted release-lookup result
// supplied private release provenance during this turn. It must not be used to
// establish support or integration: a release tag alone says nothing about an
// integration's existence or behaviour.
func ReleaseEvidenceObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return releaseEvidenceObservedLocked(state)
}

func releaseEvidenceObservedLocked(state *State) bool {
	if !state.releaseEvidence {
		return false
	}
	if len(state.releaseFactConflicts) > 0 {
		return false
	}
	for repo := range state.releaseLookups {
		if !state.releaseIdentities[repo] {
			return false
		}
	}
	if len(state.requiredReleases) == 0 {
		return true
	}
	return len(missingReleaseRepositoriesLocked(state)) == 0
}

func missingReleaseRepositoriesLocked(state *State) []string {
	missing := make([]string, 0)
	for _, required := range state.requiredReleases {
		// Real release tool calls record full private facts. In that path an
		// ownerless name must also have an unambiguous scoped catalog
		// resolution; a matching leaf in another owner's repository is not
		// enough. Legacy callers that only record a trusted identity retain
		// their previous contract until they migrate to facts.
		if len(state.releaseFacts) > 0 {
			if _, ok := releaseFactForTargetLocked(state, required); !ok {
				missing = append(missing, required)
			}
			continue
		}
		found := false
		for actual := range state.releaseIdentities {
			if requiredRepositoryMatches(required, actual) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, required)
		}
	}
	return missing
}

// RequiredReleaseRepositories exposes the original user's explicit release
// targets to the deterministic preflight. Later retrieved text cannot add one.
func RequiredReleaseRepositories(ctx context.Context) []string {
	state := stateFrom(ctx)
	if state == nil {
		return nil
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return append([]string(nil), state.requiredReleases...)
}

// MissingReleaseRepositories identifies named targets with no matching
// trusted GitHub Release provenance in this turn.
func MissingReleaseRepositories(ctx context.Context) []string {
	state := stateFrom(ctx)
	if state == nil {
		return nil
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return missingReleaseRepositoriesLocked(state)
}

// ObservedReleaseRepositories returns only identities carried by trusted
// positive release provenance. It does not expose a tag or assert currentness.
func ObservedReleaseRepositories(ctx context.Context) []string {
	state := stateFrom(ctx)
	if state == nil {
		return nil
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	out := make([]string, 0, len(state.releaseIdentities))
	for repository := range state.releaseIdentities {
		out = append(out, repository)
	}
	sort.Strings(out)
	return out
}

// ObservedReleaseLookupRepositories records where a trusted latest lookup was
// attempted, including targets for which no stable release was returned.
func ObservedReleaseLookupRepositories(ctx context.Context) []string {
	state := stateFrom(ctx)
	if state == nil {
		return nil
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	out := make([]string, 0, len(state.releaseLookups))
	for repository := range state.releaseLookups {
		out = append(out, repository)
	}
	sort.Strings(out)
	return out
}

// ReleaseLookupObserved reports that the dedicated official latest-release
// endpoint completed during this turn, even when that endpoint reported no
// stable release. It is not release evidence by itself.
func ReleaseLookupObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.releaseLookup
}

// DocumentOrSourceEvidenceObserved is the integration contract's evidence
// gate. It intentionally excludes release provenance: both positive and
// negative support claims need actual documentation or source content.
func DocumentOrSourceEvidenceObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.sourceRead || state.documentEvidence
}

// RequiredRepositories returns the named channel repositories whose roles are
// explicitly requested by the user. These names are display-safe repository
// leaves, not database identities.
func RequiredRepositories(ctx context.Context) []string {
	state := stateFrom(ctx)
	if state == nil {
		return nil
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return append([]string(nil), state.requiredRepos...)
}

// ActivatePostPreflightSourceBrowseBudget enables a small model-call budget
// only after a caller has independently established complete evidence for the
// explicitly named repositories. The caller decides when that condition is
// true; this package only owns the request-local, concurrency-safe counter.
// A zero or negative budget deliberately leaves normal source browsing alone.
func ActivatePostPreflightSourceBrowseBudget(ctx context.Context, budget int) {
	if budget <= 0 {
		return
	}
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.postPreflightSourceBrowseActive {
			return
		}
		state.postPreflightSourceBrowseActive = true
		state.postPreflightSourceBrowseRemaining = budget
	}
}

// ConsumePostPreflightSourceBrowseBudget reserves one post-preflight
// source_browse call. It returns true while no post-preflight control is
// active, so ordinary source-code questions and incomplete preflights retain
// their existing access. Callers must invoke it immediately before executing
// the model-originated tool call; system-owned preflight calls bypass it.
func ConsumePostPreflightSourceBrowseBudget(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return true
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.postPreflightSourceBrowseActive {
		return true
	}
	if state.postPreflightSourceBrowseRemaining <= 0 {
		return false
	}
	state.postPreflightSourceBrowseRemaining--
	return true
}

// PostPreflightSourceBrowseBudget reports the active counter for diagnostics
// and tests. It never exposes tool inputs, repository IDs, or evidence text.
func PostPreflightSourceBrowseBudget(ctx context.Context) (active bool, remaining int) {
	state := stateFrom(ctx)
	if state == nil {
		return false, 0
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.postPreflightSourceBrowseActive, state.postPreflightSourceBrowseRemaining
}

// MarkPreflightAttempted records that preflight has been evaluated for this turn.
// Returns true on the first call when a classified contract state exists.
func MarkPreflightAttempted(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.preflightAttempted {
		return false
	}
	state.preflightAttempted = true
	return true
}

// PreflightAttempted reports whether preflight already ran during this turn.
func PreflightAttempted(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.preflightAttempted
}

// RequiresReleasePreflight reports whether this turn has unresolved named
// release targets whose official release tool is not disabled by turn scope.
func RequiresReleasePreflight(ctx context.Context) bool {
	return Requires(ctx, IntentRelease) &&
		len(RequiredReleaseRepositories(ctx)) > 0 &&
		!ReleaseEvidenceObserved(ctx) &&
		!ToolUnavailable(ctx, IntentRelease)
}

// RequiresIntegrationPreflight reports whether this turn has unresolved named
// channel-repository overview targets eligible for source_browse preflight.
func RequiresIntegrationPreflight(ctx context.Context) bool {
	return Requires(ctx, IntentIntegration) &&
		!Requires(ctx, IntentSource) &&
		len(RequiredRepositories(ctx)) > 0 &&
		!IntegrationEvidenceObserved(ctx) &&
		!ToolUnavailable(ctx, IntentIntegration)
}

// ShouldPreflight reports whether on-demand answer-evidence preflight is
// required for this turn and has not yet been attempted. Ordinary chat turns
// return false without blocking.
func ShouldPreflight(ctx context.Context) bool {
	if PreflightAttempted(ctx) || stateFrom(ctx) == nil {
		return false
	}
	return RequiresReleasePreflight(ctx) || RequiresIntegrationPreflight(ctx)
}

// MissingRequiredRepositories uses the same repository-identity gate as answer
// synthesis, so retry guidance never calls a project complete when search and
// read came from different owners.
func MissingRequiredRepositories(ctx context.Context) []string {
	state := stateFrom(ctx)
	if state == nil {
		return nil
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	missing := make([]string, 0)
	for _, repository := range state.requiredRepos {
		if !namedRepositoryReadAfterSearchLocked(state, repository) {
			missing = append(missing, repository)
		}
	}
	return missing
}

// IntegrationEvidenceObserved preserves ordinary knowledge-base behaviour for
// repository-level support: a real RAG/Wiki/document body remains usable
// evidence. When the user explicitly names channel repositories, each project
// needs its own scoped search and verified source-file read. Search completeness
// is needed for an absence claim, not for using a file that was actually read.
func IntegrationEvidenceObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return integrationEvidenceObservedLocked(state)
}

// RecordSourceToolUse tracks an invocation separately from verified file reads.
func RecordSourceToolUse(ctx context.Context) {
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		state.sourceToolInvoked = true
		state.mu.Unlock()
	}
}

// RecordReleaseToolUse distinguishes catalog navigation from an attempt to
// verify the latest release. Later catalog calls cannot undo that attempt.
func RecordReleaseToolUse(ctx context.Context, latestAttempted bool) {
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		state.releaseToolInvoked = true
		state.releaseLatestAttempted = state.releaseLatestAttempted || latestAttempted
		state.mu.Unlock()
	}
}

func (state *State) recordStreamingReadLocked(repository string) {
	if identity := streamingRepositoryIdentity(repository); identity != "" {
		if state.streamingReadRepos == nil {
			state.streamingReadRepos = make(map[string]bool)
		}
		state.streamingReadRepos[identity] = true
	}
}

// RecordSourceSearch records only a successful source_browse search. Matched
// remains navigation state; no source fact, absence claim, or missing-issue
// workflow is unlocked until a corresponding source file is read. Repository
// is optional for a global search. A bounded scoped search still establishes
// which named repository was searched; only a complete search can establish
// that an absence claim was exhaustively checked.
func RecordSourceSearch(ctx context.Context, complete, matched bool, repositories ...string) {
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		state.sourceSearch = true
		// Only a global search can establish completeness for a general
		// zero-hit/unknown answer. Scoped searches still support verified reads.
		state.sourceComplete = state.sourceComplete || (complete && len(repositories) == 0)
		state.sourceMatched = state.sourceMatched || matched
		if state.sourceSearchIdentities == nil {
			state.sourceSearchIdentities = make(map[string]bool)
		}
		for _, repository := range repositories {
			if identity := repositoryIdentity(repository); identity != "" {
				state.sourceSearchIdentities[identity] = true
			}
		}
		state.mu.Unlock()
	}
}

// RecordSourceRead must be called only after trusted server code has verified
// a successful source_browse read and its private provenance marker. Repository
// is optional for ordinary source questions; an integration question with
// explicit named projects uses it to require a read for every project.
func RecordSourceRead(ctx context.Context, repositories ...string) {
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		state.sourceRead = true
		if state.sourceReadRepos == nil {
			state.sourceReadRepos = make(map[string]bool)
		}
		if state.sourceReadIdentities == nil {
			state.sourceReadIdentities = make(map[string]bool)
		}
		for _, repository := range repositories {
			state.recordStreamingReadLocked(repository)
			if leaf := repositoryLeaf(repository); leaf != "" {
				state.sourceReadRepos[leaf] = true
			}
			if identity := repositoryIdentity(repository); identity != "" {
				state.sourceReadIdentities[identity] = true
			}
		}
		state.mu.Unlock()
	}
}

// RecordDocumentEvidence marks a successful document/Wiki/web reader result
// with actual content. A plain successful RAG request with zero hits must not
// call this method.
func RecordDocumentEvidence(ctx context.Context) {
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		state.documentEvidence = true
		state.mu.Unlock()
	}
}

// RecordReleaseEvidence records trusted, private provenance from an official
// release lookup. The future github_release_lookup tool is expected to call
// this only after server code has validated its provenance marker. It is a
// separate record so RAG/source results cannot accidentally establish a
// "latest release" conclusion.
func RecordReleaseEvidence(ctx context.Context, repositories ...string) {
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		state.releaseEvidence = true
		if state.releaseIdentities == nil {
			state.releaseIdentities = make(map[string]bool)
		}
		for _, repository := range repositories {
			state.recordStreamingReadLocked(repository)
			if identity := repositoryIdentity(repository); identity != "" {
				state.releaseIdentities[identity] = true
			}
		}
		state.mu.Unlock()
	}
}

// RecordReleaseLookup records a completed call to GitHub's dedicated
// latest-release endpoint. It intentionally does not claim that a stable
// release exists; it merely prevents a model from claiming uncertainty without
// attempting the official source at all.
func RecordReleaseLookup(ctx context.Context, repositories ...string) {
	if state := stateFrom(ctx); state != nil {
		state.mu.Lock()
		state.releaseLookup = true
		if state.releaseLookups == nil {
			state.releaseLookups = make(map[string]bool)
		}
		for _, repository := range repositories {
			if identity := repositoryIdentity(repository); identity != "" {
				state.releaseLookups[identity] = true
			}
		}
		state.mu.Unlock()
	}
}

// A verified document can replace navigation alone, but cannot repair a
// wrong-owner source read or an unverified latest-release attempt.
// Tool-invoked obligations apply even when the turn already carries another
// upfront intent (for example, an explicit release query that also searches source).
func toolInvokedMissingLocked(state *State) evidenceNeeds {
	var missing evidenceNeeds
	if !state.needs.has(IntentRelease) && state.releaseToolInvoked && !releaseEvidenceObservedLocked(state) &&
		(state.releaseLatestAttempted || !state.documentEvidence) {
		missing |= needRelease
	}
	if !state.needs.has(IntentSource) && !state.needs.has(IntentIntegration) &&
		state.sourceToolInvoked && !sourceReadVerifiedLocked(state) &&
		(state.sourceRead || !state.documentEvidence) {
		missing |= needSource
	}
	if !state.needs.has(IntentIntegration) && state.hasSupportQuestion &&
		state.releaseToolInvoked && state.releaseLatestAttempted &&
		!state.documentEvidence && !sourceReadVerifiedLocked(state) {
		missing |= needIntegration
	}
	return missing
}

func toolInvokedMissing(ctx context.Context) evidenceNeeds {
	state := stateFrom(ctx)
	if state == nil {
		return 0
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return toolInvokedMissingLocked(state)
}

// ShouldHoldStreamingAnswer also holds cross-repository turns for final
// attribution review, even after all individual reads have succeeded.
func ShouldHoldStreamingAnswer(ctx context.Context) bool {
	if state := stateFrom(ctx); state != nil {
		state.mu.RLock()
		multiple := len(state.requiredRepos) >= 2 || len(state.streamingReadRepos) >= 2
		state.mu.RUnlock()
		if multiple {
			return true
		}
	}
	return NeedsSynthesisFallback(ctx)
}

// CanRetryEvidence grants a small, intent-specific number of explicit evidence
// retries. A release lookup and a source search/read are two-step operations:
// the model first receives an opaque catalog/search result, then needs one more
// turn to request the concrete release or file body. The bound prevents loops
// while allowing that normal two-step protocol to complete.
func CanRetryEvidence(ctx context.Context) bool {
	if subagentNonRepoScope(ctx) || unavailableProof(ctx) != 0 {
		return false
	}
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.needs.has(IntentSource) && state.needs.has(IntentRelease) &&
		state.sourceRead && releaseEvidenceObservedLocked(state) {
		// The current release marker carries a tag but no resolved tag commit.
		// Repeating source/release tools cannot prove that a default-branch
		// snapshot implements that release. Stop immediately with the precise
		// repository/alignment fallback instead of burning four model rounds.
		return false
	}
	maxRetries := 1
	switch {
	case state.needs == 0:
		missing := toolInvokedMissingLocked(state)
		if missing == 0 {
			return false
		}
		maxRetries = 2
		if missing == needSource || (missing == needRelease && state.releaseLookup && !state.releaseEvidence) {
			maxRetries = 1
		}
	case state.needs.multiple() || (state.needs | toolInvokedMissingLocked(state)).multiple():
		// A compound request may need two catalog/reader pairs. Keep the
		// budget finite rather than letting the model loop without evidence.
		maxRetries = 4
	case state.intent == IntentRelease || state.intent == IntentIntegration:
		maxRetries = 2
	}
	if state.needs.multiple() && state.needs.has(IntentRelease) &&
		state.releaseLookup && !state.releaseEvidence {
		otherMissing := state.needs.has(IntentSource) && !state.sourceRead
		if state.needs.has(IntentIntegration) {
			otherMissing = otherMissing || !integrationEvidenceObservedLocked(state)
		}
		if !otherMissing {
			// The trusted latest endpoint already ran but did not return
			// verifiable stable-release provenance. No more release retries.
			return false
		}
		maxRetries = 2 // reserve only a search/read pair for other needs
	}
	if state.nudgeCount >= maxRetries {
		return false
	}
	state.nudgeCount++
	return true
}

func isChinese(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.chinese
}

// NeedsEvidenceRetry reports whether a natural final answer is prohibited by
// the active contract. Source facts always require a source read. Release and
// integration turns allow only an explicit uncertainty reply without their
// respective evidence; any other final content could be an affirmative or
// negative conclusion hidden behind short wording such as "yes" or a tag.
func NeedsEvidenceRetry(ctx context.Context, answer string) bool {
	answer = strings.TrimSpace(answer)
	if answer == "" || subagentNonRepoScope(ctx) {
		return false
	}
	if multipleNeeds(ctx) {
		// We cannot validate which clause of a free-form answer is merely an
		// uncertainty statement. Until each required proof is present, hold
		// the whole answer and return a bounded, explicit fallback.
		return !allRequiredEvidenceObserved(ctx)
	}
	if missing := toolInvokedMissing(ctx); missing != 0 {
		if IntentFromContext(ctx) == IntentNone && missing == needRelease &&
			ReleaseLookupObserved(ctx) && isExplicitReleaseUnknown(answer) {
			return false
		}
		return true
	}
	switch IntentFromContext(ctx) {
	case IntentNone:
		return false
	case IntentSource:
		return !SourceReadObserved(ctx)
	case IntentRelease:
		if ReleaseEvidenceObserved(ctx) {
			return false
		}
		if len(RequiredReleaseRepositories(ctx)) > 1 {
			// One repository's latest lookup cannot authorize a generic
			// uncertainty answer for every named repository. The final
			// fallback names each still-unverified target and preserves any
			// trusted per-repository facts.
			return true
		}
		// An explicit unknown is safe only after the official latest-release
		// endpoint was actually queried. A README, source snapshot, tag listing,
		// or model assertion of uncertainty is not a lookup.
		return !ReleaseLookupObserved(ctx) || !isExplicitReleaseUnknown(answer)
	case IntentIntegration:
		if IntegrationEvidenceObserved(ctx) {
			return false
		}
		if len(RequiredRepositories(ctx)) > 0 {
			// Explicitly named channel projects are a repository-by-repository
			// question. A source read from one project can never cover another.
			return true
		}
		// For an explicitly requested repository, a safe unknown is allowed only after
		// a complete zero-hit source search. A timed-out/capped search is not
		// exhaustive and cannot be used to shortcut the retry/fallback path.
		if !SourceSearchObserved(ctx) || !SourceSearchComplete(ctx) || SourceSearchMatched(ctx) || SourceReadObserved(ctx) {
			return true
		}
		return !isExplicitIntegrationUnknown(answer)
	default:
		return false
	}
}

// NeedsSynthesisFallback prevents max-iteration synthesis from inventing a
// conclusion after the run has already failed to obtain the required evidence.
func NeedsSynthesisFallback(ctx context.Context) bool {
	return !subagentNonRepoScope(ctx) && !allRequiredEvidenceObserved(ctx)
}

// AllowsMissingIssue is the persistence-side gate for an automatic “missing
// knowledge” record. The normal retrieval trace proves that a lookup actually
// ran; this method adds the stronger contract-specific proof so a source
// search without an actual read cannot be mislabeled as a knowledge gap.
func AllowsMissingIssue(ctx context.Context) bool {
	return allRequiredEvidenceObserved(ctx)
}

func allRequiredEvidenceObserved(ctx context.Context) bool {
	if toolInvokedMissing(ctx) != 0 {
		return false
	}
	if IntentFromContext(ctx) == IntentNone {
		return true
	}
	// Each kind is observed from trusted tools in the authorized turn. For a
	// source+release question, even matching full repository identities do not
	// unlock the conclusion: no trusted tag-to-snapshot commit alignment exists
	// yet, so that composite path deliberately remains fail-closed.
	if Requires(ctx, IntentSource) && !SourceReadObserved(ctx) {
		return false
	}
	if Requires(ctx, IntentRelease) && !ReleaseEvidenceObserved(ctx) {
		return false
	}
	if Requires(ctx, IntentIntegration) && !IntegrationEvidenceObserved(ctx) {
		return false
	}
	if Requires(ctx, IntentSource) && Requires(ctx, IntentRelease) {
		// Matching repository identity is necessary but insufficient: a
		// GitHub Release tag has not been resolved to a commit and compared
		// with the read-only snapshot revision. Never unlock a free-form
		// "latest release's source implementation" conclusion on that basis.
		return false
	}
	return true
}

func sameRepositoryEvidenceObserved(ctx context.Context) bool {
	state := stateFrom(ctx)
	if state == nil {
		return false
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	for repository := range state.sourceReadIdentities {
		if state.releaseIdentities[repository] {
			return true
		}
	}
	return false
}

func integrationEvidenceObservedLocked(state *State) bool {
	if len(state.requiredRepos) == 0 {
		return state.documentEvidence || sourceReadVerifiedLocked(state)
	}
	if !state.sourceSearch || !state.sourceRead {
		return false
	}
	for _, repository := range state.requiredRepos {
		if !namedRepositoryReadAfterSearchLocked(state, repository) {
			return false
		}
	}
	return true
}

func namedRepositoryReadAfterSearchLocked(state *State, requiredRepository string) bool {
	if !state.sourceReadRepos[repositoryLeaf(requiredRepository)] {
		return false
	}
	for identity := range state.sourceReadIdentities {
		if requiredRepositoryMatches(requiredRepository, identity) && state.sourceSearchIdentities[identity] {
			return true
		}
	}
	return false
}

func requiredRepositoryMatches(required, actual string) bool {
	required = repositoryIdentity(required)
	if strings.Contains(required, "/") {
		return required == actual
	}
	return required == repositoryLeaf(actual)
}

func missingEvidenceLabels(ctx context.Context, chinese bool) []string {
	toolMissing := toolInvokedMissing(ctx)
	var missing []string
	if (Requires(ctx, IntentSource) && !SourceReadObserved(ctx)) || toolMissing.has(IntentSource) {
		if chinese {
			missing = append(missing, "源码文件及行段")
		} else {
			missing = append(missing, "source file and lines")
		}
	}
	if (Requires(ctx, IntentRelease) && !ReleaseEvidenceObserved(ctx)) || toolMissing.has(IntentRelease) {
		if chinese {
			if repositories := MissingReleaseRepositories(ctx); len(repositories) > 1 {
				missing = append(missing, strings.Join(repositories, "、")+"的可核验发布记录")
			} else {
				missing = append(missing, "可核验的发布记录")
			}
		} else {
			if repositories := MissingReleaseRepositories(ctx); len(repositories) > 1 {
				missing = append(missing, "verifiable release records for "+strings.Join(repositories, ", "))
			} else {
				missing = append(missing, "verifiable release record")
			}
		}
	}
	if (Requires(ctx, IntentIntegration) && !IntegrationEvidenceObserved(ctx)) || toolMissing.has(IntentIntegration) {
		if chinese {
			missing = append(missing, "接入能力的资料或源码正文")
		} else {
			missing = append(missing, "integration documentation or source body")
		}
	}
	if Requires(ctx, IntentSource) && Requires(ctx, IntentRelease) &&
		SourceReadObserved(ctx) && ReleaseEvidenceObserved(ctx) {
		if !sameRepositoryEvidenceObserved(ctx) {
			if chinese {
				missing = append(missing, "同一仓库的源码与发布来源")
			} else {
				missing = append(missing, "source and release evidence from the same repository")
			}
		} else if chinese {
			missing = append(missing, "发布标签与源码快照的提交对应关系")
		} else {
			missing = append(missing, "release tag to source snapshot commit alignment")
		}
	}
	return missing
}

// ClaimsUnsupported detects only categorical negative assertions. It is not a
// generic fact checker: wording such as “I cannot confirm” remains an allowed
// unknown answer. The conservative list keeps false positives low.
func ClaimsUnsupported(answer string) bool {
	lower := strings.ToLower(answer)
	return containsAny(lower,
		"不支持", "未支持", "没有支持", "无法接入", "不能接入", "不存在该接入",
		"not supported", "does not support", "unsupported", "cannot integrate", "can't integrate", "no integration",
	)
}

// isExplicitReleaseUnknown identifies the narrow safe reply allowed when a
// latest-version lookup found no trusted release provenance. Any other final
// reply is retried, because even a bare tag or “no release” is a release fact.
func isExplicitReleaseUnknown(answer string) bool {
	return isApprovedUncertaintyAnswer(answer,
		"无法确认最新", "无法确认最新版本", "无法核验最新", "无法核验最新版本", "不能确认最新", "不能确认最新版本", "无法确认当前版本",
		"当前材料无法确认", "当前材料无法确认最新版本", "当前资料无法确认", "当前资料无法确认最新版本", "当前授权资料无法确认", "当前授权资料无法确认最新版本",
		"没有取得可核验的发布", "没有取得可核验的发布记录", "没有可核验的发布", "没有可核验的发布记录", "没有发布证据",
		"cannot confirm the latest", "cannot confirm the latest version", "cannot verify the latest", "cannot verify the latest version", "unable to verify the latest", "unable to verify the latest version",
		"cannot confirm the current version", "cannot verify the current version", "current material cannot confirm", "no verifiable release evidence",
	)
}

// isExplicitIntegrationUnknown identifies the narrow safe reply allowed when
// no documentation/source body was read. Any other answer could assert either
// support or non-support, including a terse “yes” or “no”.
func isExplicitIntegrationUnknown(answer string) bool {
	return isApprovedUncertaintyAnswer(answer,
		"当前材料无法确认", "当前资料无法确认", "当前授权资料无法确认", "无法确认是否支持", "无法核验是否支持", "不能确认是否支持",
		"当前材料无法确认是否支持", "当前资料无法确认是否支持", "当前授权资料无法确认是否支持",
		"没有读取到可核验", "没有读取到可核验证据", "未读到可核验", "未读到可核验证据",
		"cannot confirm support", "cannot verify support", "unable to confirm whether", "unable to verify whether",
	)
}

// isApprovedUncertaintyAnswer permits only a complete, deliberately narrow
// uncertainty reply. The old substring check let a model prepend a safe phrase
// and then append an unverified version or integration claim after a comma or
// contrast word. If a harmless but more elaborate uncertainty response is not
// listed here, the normal retry/fallback path remains safe and supplies the
// localized deterministic reply.
func isApprovedUncertaintyAnswer(answer string, approved ...string) bool {
	normalized := strings.ToLower(strings.TrimSpace(answer))
	normalized = strings.Trim(normalized, " \t\r\n。！？!?…")
	if normalized == "" {
		return false
	}
	for _, candidate := range approved {
		if normalized == strings.ToLower(candidate) {
			return true
		}
	}
	return false
}

// Prompt is system-owned guidance added only for classified Octo turns. The
// source hard gate below is still authoritative; this prompt helps the model
// choose the right tool before the gate needs to intervene.
func Prompt(ctx context.Context) string {
	if subagentNonRepoScope(ctx) {
		return ""
	}
	if guidance := scopedGuidance(ctx); guidance != "" {
		return "<answer_evidence_contract>\n" + guidance + "\n</answer_evidence_contract>"
	}
	if multipleNeeds(ctx) {
		if isChinese(ctx) {
			var rules []string
			if Requires(ctx, IntentSource) {
				rules = append(rules, "源码实现需要 source_browse 搜索并 read 实际文件和行段。")
			}
			if Requires(ctx, IntentRelease) {
				rules = append(rules, "最新版本、发布日期和更新内容需要 github_release_lookup 的官方发布来源。")
			}
			if Requires(ctx, IntentIntegration) {
				rules = append(rules, "支持或接入结论需要当前授权范围的资料正文或源码正文。")
			}
			if Requires(ctx, IntentSource) && Requires(ctx, IntentRelease) {
				rules = append(rules, "同仓库仍不等于同版本；未核实发布标签对应提交与源码快照提交一致时，不得说‘最新版源码如此实现’，两类来源只能视为各自独立的记录。")
			}
			return "<answer_evidence_contract>\n本回合有多项独立证据需求，须分别核验后才能给出整体结论。" + strings.Join(rules, "") + "不能用一个来源替代另一个，也不能把一仓结论套用到另一仓。工具成功、目录、标题、RAG 未命中和历史对话都不等于完整证据。任一必要证据缺失时，先补查；仍无法取得时，系统将说明缺项而不输出未经核实的整体结论。\n</answer_evidence_contract>"
		}
		var rules []string
		if Requires(ctx, IntentSource) {
			rules = append(rules, "Source implementation requires source_browse search and a read of actual file lines.")
		}
		if Requires(ctx, IntentRelease) {
			rules = append(rules, "Latest version, date and changes require an official github_release_lookup result.")
		}
		if Requires(ctx, IntentIntegration) {
			rules = append(rules, "Support or integration requires an authorized document or source body.")
		}
		if Requires(ctx, IntentSource) && Requires(ctx, IntentRelease) {
			rules = append(rules, "The same repository is not the same version: unless the release tag's commit has been verified against the source snapshot commit, do not say this is how the latest release is implemented; treat the obtained sources as independent records.")
		}
		return "<answer_evidence_contract>\nThis turn has independent evidence needs. " + strings.Join(rules, " ") + " One source cannot substitute for another, and one repository cannot establish facts about another. Tool success, catalogs, titles, RAG misses and history are not complete evidence. If any required evidence is missing, retrieve it first; if it remains unavailable, the system will name the gap instead of emitting an unverified overall conclusion.\n</answer_evidence_contract>"
	}
	switch IntentFromContext(ctx) {
	case IntentSource:
		if isChinese(ctx) {
			return `<answer_evidence_contract>
本回合属于源码事实问题。对函数、实现、配置、错误、文件、版本行为等结论，必须先用 source_browse 搜索，再 read 实际文件和行段。search/list 的摘要、RAG 文档、历史对话和文件名都不能替代 read 证据。若无法读到源码，明确说明“当前没有可核验的源码证据”，不要断言实现细节。
</answer_evidence_contract>`
		}
		return `<answer_evidence_contract>
This is a source-code fact question. Before asserting functions, implementation, configuration, errors, files, or version behaviour, use source_browse to search and then read the actual file and lines. Search/list summaries, RAG documents, prior conversation, and filenames never replace a read. If a source read is unavailable, say that source evidence was not obtained; do not assert implementation details.
</answer_evidence_contract>`
	case IntentRelease:
		if isChinese(ctx) {
			return `<answer_evidence_contract>
本回合询问最新版本、发布或更新日志。只有经过可信发布查询并附带发布来源记录的结果，才能断言“最新”、当前版本、发布日期或完整更新内容。README、RAG 文档、源码快照和历史对话可补充背景，但不能证明它们代表最新发布；当前没有可核验发布记录时，只能说明无法确认。
</answer_evidence_contract>`
		}
		return `<answer_evidence_contract>
This turn asks about a latest version, release, or changelog. Only a trusted release lookup with recorded release provenance may establish "latest", the current version, release date, or complete changes. README/RAG/source snapshots and prior conversation may provide background but cannot prove they represent the latest release; without a verifiable release record, say it cannot be confirmed.
</answer_evidence_contract>`
	case IntentIntegration:
		if isChinese(ctx) {
			if len(RequiredRepositories(ctx)) > 0 {
				return `<answer_evidence_contract>
本回合点名了一个或多个仓库项目。对每个项目的职责、接入方式、存储、沙箱、工作区或运行方式，都必须先用 source_browse 搜索当前授权源码，再 read 该项目自身的 README、接口文档或源码文件；不能把一个项目的实现细节归纳到其他项目。发布标签、RAG 命中或未命中、文档缺失和文件名都不能单独证明结论。若某个项目未读到自身文件，只能明确说明该项目当前材料无法确认。
</answer_evidence_contract>`
			}
			return `<answer_evidence_contract>
本回合询问支持、接入或兼容性。无论结论是“支持”还是“不支持”，都必须读取当前授权范围内的实际 README、接口文档、知识库正文、Wiki 正文或源码；发布标签、RAG 未命中、文档缺失和文件名都不能单独证明结论。若走源码路径，先 source_browse 搜索再 read 实际文件。若未读到证据，只能说明当前材料无法确认。
</answer_evidence_contract>`
		}
		if len(RequiredRepositories(ctx)) > 0 {
			return "<answer_evidence_contract>\n" +
				"This turn names one or more repositories. Before stating each project's role, integration, storage, sandbox, workspace, or execution behaviour, " +
				"use source_browse to search authorized source snapshots and read that project's own README/API document or source file. " +
				"Never generalize implementation details from one project to another. " +
				"A release tag, RAG hit or miss, missing document, or filename alone cannot establish a conclusion. " +
				"If a named project was not read, say its current material cannot confirm it.\n" +
				"</answer_evidence_contract>"
		}
		return `<answer_evidence_contract>
This turn asks about support, integration, or compatibility. Both affirmative and negative conclusions require an actual authorized README/API document, knowledge-base body, Wiki body, or source read. A release tag, RAG miss, missing document, or filename alone cannot establish the conclusion. When using source snapshots, search with source_browse and then read the actual file. If no content was read, say the current material cannot confirm it.
</answer_evidence_contract>`
	default:
		return ""
	}
}

// A tool-driven reply addresses only the missing proof, leaving the original
// intent unchanged for prompts and preflight.
func replyIntent(ctx context.Context, missing evidenceNeeds) Intent {
	if missing != 0 {
		return primaryIntent(missing)
	}
	return IntentFromContext(ctx)
}

func RetryNudge(ctx context.Context) string {
	missing := toolInvokedMissing(ctx)
	if missing == 0 {
		if guidance := scopedGuidance(ctx); guidance != "" {
			return guidance
		}
	}
	if multipleNeeds(ctx) {
		missing := missingEvidenceLabels(ctx, isChinese(ctx))
		if Requires(ctx, IntentRelease) && ReleaseLookupObserved(ctx) && !ReleaseEvidenceObserved(ctx) {
			if isChinese(ctx) {
				return "官方最新发布来源已查询，但未取得可核验的稳定发布；不要重复相同查询或断言没有发布。仅补查其它仍缺少的证据：" + strings.Join(missing, "、") + "。"
			}
			return "The official latest-release source was queried but no verifiable stable release was obtained. Do not repeat the same lookup or claim no release exists. Retrieve only the other missing evidence: " + strings.Join(missing, ", ") + "."
		}
		if isChinese(ctx) {
			return "本轮仍缺少独立的证据：" + strings.Join(missing, "、") + "。请仅在授权范围内补查相应工具并读取正文；不要把其他来源、检索摘要或工具成功当成证明。"
		}
		return "This turn still lacks independent evidence: " + strings.Join(missing, ", ") + ". Use the corresponding authorized tools and read source bodies; do not treat other sources, search summaries or tool success as proof."
	}
	if missing.multiple() {
		if isChinese(ctx) {
			return "请用 source_browse 读取源码、读取授权资料正文，并用 github_release_lookup 的 latest 核实官方发布，补齐本轮仍缺少的独立证据；不要用单一来源或目录推断结论。"
		}
		return "Use source_browse to read source files, read authorized documentation, and use github_release_lookup latest to verify official releases for the remaining missing evidence; do not infer conclusions from a single source or catalog."
	}
	switch replyIntent(ctx, missing) {
	case IntentSource:
		if isChinese(ctx) {
			return "在给出源码结论前，先使用 source_browse 查找并 read 实际文件和行段。不要重复未核验的结论；若无法获得 read 证据，请明确说明证据不足。"
		}
		return "Before giving a source-code conclusion, use source_browse to find and read the actual file and lines. Do not repeat an unverified conclusion; if a read is unavailable, state that evidence is insufficient."
	case IntentRelease:
		if isChinese(ctx) {
			return "不要把 README、RAG、源码快照或资料未命中当成“最新发布”的证据。请使用 github_release_lookup 的 list 后 latest，读取官方 GitHub Release；若 latest 已执行但没有可核验发布证据，只能说明当前材料无法确认。"
		}
		return "Do not treat README/RAG/source snapshots or missing material as proof of the latest release. Use github_release_lookup list then latest to read an official GitHub Release; only after latest ran without verifiable release evidence may you say the current material cannot confirm it."
	case IntentIntegration:
		if isChinese(ctx) {
			missing := MissingRequiredRepositories(ctx)
			if len(missing) > 0 {
				return "请先用 source_browse 搜索并读取每个点名项目的实际文件。尚缺少读取证据的项目：" + strings.Join(missing, "、") + "。不要把一个项目的实现细节归纳到其他项目。"
			}
			return "不要把发布标签、RAG 未命中或资料缺失当成“支持”或“不支持”。请先读取可核验的 README、接口文档、知识库正文、Wiki 正文或源码；若走源码路径，先用 source_browse 搜索并 read 实际文件。只有完整 source_browse 零命中后，才能说明当前材料无法确认。"
		}
		return "Do not treat a release tag, RAG miss, or missing material as proof of support or non-support. First read a verifiable README/API document, knowledge-base body, Wiki body, or source file; when using source snapshots, search with source_browse and then read the file. Only a complete zero-hit source search may support saying the current material cannot confirm it."
	default:
		return ""
	}
}

func FallbackReply(ctx context.Context) string {
	if subagentNonRepoScope(ctx) {
		return ""
	}
	if partial := partialReleaseReply(ctx); partial != "" {
		return partial
	}
	if missing := unavailableProof(ctx); missing != 0 {
		return unavailableReply(ctx, missing)
	}
	if Requires(ctx, IntentRelease) {
		missing := MissingReleaseRepositories(ctx)
		if len(RequiredReleaseRepositories(ctx)) > 1 && len(missing) > 0 {
			if isChinese(ctx) {
				return "尚未取得" + strings.Join(missing, "、") + "各自可核验的官方发布记录，不能完整核实这些目标的最新版本或更新内容。"
			}
			return "I could not verify official release records for " + strings.Join(missing, ", ") + "; I cannot fully confirm the latest versions or changes for all requested targets."
		}
	}
	if multipleNeeds(ctx) {
		missing := missingEvidenceLabels(ctx, isChinese(ctx))
		if Requires(ctx, IntentRelease) && ReleaseLookupObserved(ctx) && !ReleaseEvidenceObserved(ctx) {
			if isChinese(ctx) {
				if SourceReadObserved(ctx) {
					return "已查询官方最新发布来源，也已读取源码，但未取得可核验的稳定发布记录，不能把这份源码认定为最新发布版本的实现。"
				}
				return "已查询官方最新发布来源，但未取得可核验的稳定发布记录；同时还缺少" + strings.Join(missing, "、") + "，目前不能完整核实。"
			}
			if SourceReadObserved(ctx) {
				return "I checked the official latest-release source and read source code, but obtained no verifiable stable release record. I cannot identify that source snapshot as the latest released implementation."
			}
			return "The official latest-release source was queried, but no verifiable stable release record was obtained. Other evidence is still missing: " + strings.Join(missing, ", ") + "."
		}
		if Requires(ctx, IntentSource) && Requires(ctx, IntentRelease) &&
			SourceReadObserved(ctx) && ReleaseEvidenceObserved(ctx) {
			if !sameRepositoryEvidenceObserved(ctx) {
				if isChinese(ctx) {
					return "已读取源码并取得发布记录，但二者来自不同仓库或仓库身份无法对应，不能把一个仓库的实现归到另一个仓库的发布版本。"
				}
				return "Source and release evidence were obtained, but their repositories differ or cannot be matched. I cannot attribute one repository's implementation to another repository's release."
			}
			if isChinese(ctx) {
				return "已分别读取同一仓库的源码与官方发布记录，但尚未核实发布标签对应的提交是否等于源码快照提交，因此不能确认这份源码就是该发布版本的实现。"
			}
			return "I read source code and an official release record from the same repository, but have not verified that the release tag resolves to the source snapshot commit. I cannot identify that snapshot as the released implementation."
		}
		if isChinese(ctx) {
			return "当前还缺少" + strings.Join(missing, "、") + "，因此不能完整核实这个问题。请提供更具体的目标仓库、版本或资料范围，或稍后重试。"
		}
		return "I could not fully verify this question because evidence is missing for " + strings.Join(missing, ", ") + ". Please provide a more specific repository, version or source scope, or try again later."
	}
	missing := toolInvokedMissing(ctx)
	if missing.multiple() {
		if isChinese(ctx) {
			return "未取得本轮全部所需的独立证据（源码、资料正文或官方发布记录），无法确认完整结论。"
		}
		return "I could not obtain all independent evidence required for this turn (source, documentation body, or official release records), so I cannot confirm the full conclusion."
	}
	switch replyIntent(ctx, missing) {
	case IntentSource:
		if isChinese(ctx) {
			return "我没有读取到可核验的源码内容，因此不能确认实现、函数、配置或版本行为。请提供具体仓库、分支、路径、函数名或错误文本，或确认允许访问对应源码。"
		}
		return "I did not obtain a verifiable source read, so I cannot confirm implementation, functions, configuration, or version behaviour. Please provide a repository, branch, path, function name, or error text, or confirm access to the relevant source."
	case IntentRelease:
		if isChinese(ctx) {
			return "当前没有取得可核验的发布记录，不能确认最新版本、发布日期或完整更新内容。请提供发布页、版本标签或允许查询对应发布来源后再确认。"
		}
		return "No verifiable release record was obtained, so I cannot confirm the latest version, release date, or complete changelog. Please provide a release page, tag, or access to the relevant release source."
	case IntentIntegration:
		if isChinese(ctx) {
			return "当前没有读取到可核验的 README、接口文档、知识库正文、Wiki 正文或源码，因此不能确认该能力支持或不支持接入；若点名项目也不能归纳其职责或实现细节。请提供仓库、路径、文档范围或允许访问对应资料后再确认。"
		}
		return "I did not read a verifiable README/API document, knowledge-base body, Wiki body, or source file, so I cannot confirm integration support or generalize a named project's role or implementation. Please provide a repository, path, document scope, or access to the relevant material."
	default:
		return ""
	}
}
