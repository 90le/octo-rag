package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

var ErrScopeDenied = errors.New("IM execution scope denied")

// Native QA keeps QuotedContext out of retrieval/rewrite input and appends it
// only at the LLM prompt stage. Channel documents use that same context path.
func addExecutionContext(ctx context.Context, request *types.QARequest) {
	if st := imTurnStateFromContext(ctx); st != nil && st.executionContext != "" {
		request.QuotedContext += "\n\n" + st.executionContext
	}
}

// ExecutionScope is produced by trusted adapter code, never decoded from message
// text or a callback's self-reported roles. Empty KBs deny execution explicitly.
type ExecutionScope struct {
	AllowOriginalDelivery bool     `json:"allow_original_delivery,omitempty"`
	OriginalAudience      []string `json:"-"`
	// CompletedUnbindKB is a native receipt proof, never a knowledge grant.
	CompletedUnbindKB         string   `json:"-"`
	OriginalKnowledgeBaseIDs  []string `json:"original_knowledge_base_ids,omitempty"`
	OpenOriginals             string   `json:"open_originals,omitempty"`
	ReadIssueKnowledgeBaseIDs []string
	AccountID                 string
	ScopeID                   string
	ScopeName                 string `json:"-"`
	ManageKnowledgeBaseIDs    []string
	ReadIssueScopeIDs         []string
	CanManageScope            bool
	AllowKnowledgeCreation    bool
	// Exact-scope, default-off public web permission. Included in the scope
	// fingerprint so revocation invalidates queued work and session reuse.
	AllowPublicWeb bool
	// Generated files are separately enabled by the Octo channel administrator.
	AllowGeneratedFiles bool `json:"allow_generated_files,omitempty"`
	// Generic file delivery is separate from legacy Markdown delivery.
	AllowFileDelivery bool `json:"allow_file_delivery,omitempty"`
	// Independent capabilities participate in session scope fingerprints.
	AllowSandboxShell       bool `json:"allow_sandbox_shell,omitempty"`
	AllowSandboxSkills      bool `json:"allow_sandbox_skills,omitempty"`
	AllowProject            bool `json:"allow_project,omitempty"`
	AllowVoiceTranscription bool `json:"allow_voice_transcription,omitempty"`

	KnowledgeBaseIDs []string
	Revision         string
	SenderName       string `json:"-"`
	// Settings read on every admission and card refresh. Changing the team's
	// presentation or limits must not replace the authorized conversation.
	TeamPolicy *OctoTeamPolicy `json:"-"`
	// MaxAttachmentBytes is the channel's configured single-attachment direct
	// delivery limit in bytes. Zero falls back to sandbox.IMMaxAttachmentBytes (20 MiB).
	MaxAttachmentBytes int64 `json:"-"`
}

// EffectiveMaxAttachmentBytes returns the single-attachment direct delivery
// limit in bytes, defaulting to sandbox.IMMaxAttachmentBytes (20 MiB).
func (s *ExecutionScope) EffectiveMaxAttachmentBytes() int64 {
	if s != nil && s.MaxAttachmentBytes > 0 {
		return s.MaxAttachmentBytes
	}
	return sandbox.IMMaxAttachmentBytes
}

// ExecutionAuthorizer runs at admission and again when a queued request executes.
// Adapter implementations must validate native sender identity and membership.
type ExecutionAuthorizer interface {
	AuthorizeExecution(context.Context, *IMChannel, *IncomingMessage) (*ExecutionScope, error)
}

type ExecutionContextProvider interface {
	ExecutionContext(context.Context, *IncomingMessage) (string, skills.SkillSource, error)
}

type freshAdmittedScope struct {
	adapter   Adapter
	channelID string
	tenantID  uint64
	messageID string
	scope     *ExecutionScope
	at        time.Time
	consumed  atomic.Bool
}

const freshAdmittedScopeTTL = 2 * time.Second

// WithFreshAdmittedScope carries a freshly verified ExecutionScope from a
// durable intake receiver into HandleMessage on the same synchronous call
// chain so HandleMessage does not immediately repeat AuthorizeExecution.
// It is single-use, bounded to freshAdmittedScopeTTL, and stripped before
// queueing so the post-dequeue monotonic recheck always runs live.
func WithFreshAdmittedScope(
	ctx context.Context,
	adapter Adapter,
	channelID string,
	tenantID uint64,
	msg *IncomingMessage,
	scope *ExecutionScope,
) context.Context {
	if ctx == nil || adapter == nil || channelID == "" || tenantID == 0 || msg == nil || msg.MessageID == "" || scope == nil {
		return ctx
	}
	cloned, err := scope.ValidateAndClone()
	if err != nil {
		return ctx
	}
	admitted := &freshAdmittedScope{
		adapter:   adapter,
		channelID: channelID,
		tenantID:  tenantID,
		messageID: msg.MessageID,
		scope:     cloned,
		at:        time.Now(),
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.freshAdmitted = admitted
	})
}

func consumeFreshAdmittedScope(ctx context.Context, adapter Adapter, channel *IMChannel, msg *IncomingMessage) (*ExecutionScope, bool) {
	if ctx == nil || adapter == nil || channel == nil || !channel.Enabled || msg == nil || msg.MessageID == "" {
		return nil, false
	}
	st := imTurnStateFromContext(ctx)
	if st == nil || st.freshAdmitted == nil {
		return nil, false
	}
	admitted := st.freshAdmitted
	if admitted.adapter != adapter ||
		admitted.channelID != channel.ID ||
		admitted.tenantID != channel.TenantID ||
		admitted.messageID != msg.MessageID ||
		time.Since(admitted.at) >= freshAdmittedScopeTTL {
		return nil, false
	}
	if !admitted.consumed.CompareAndSwap(false, true) {
		return nil, false
	}
	cloned, err := admitted.scope.ValidateAndClone()
	if err != nil {
		return nil, false
	}
	return cloned, true
}

func authorizeExecution(ctx context.Context, adapter Adapter, channel *IMChannel, msg *IncomingMessage) (*ExecutionScope, error) {
	authorizer, ok := adapter.(ExecutionAuthorizer)
	if !ok {
		if channel.Platform == "octo" {
			return nil, ErrScopeDenied
		}
		return nil, nil
	}
	scope, err := authorizer.AuthorizeExecution(ctx, channel, msg)
	if err != nil {
		return nil, err
	}
	return scope.ValidateAndClone()
}

// HasKnowledgeAccess reports query access or an explicit, actionable maintenance grant.
func (s *ExecutionScope) HasKnowledgeAccess() bool {
	return s != nil && (len(s.KnowledgeBaseIDs) > 0 || (s.CanManageScope && len(s.ManageKnowledgeBaseIDs) > 0))
}

// HasSandboxCapability reports the independent execution switches.
func (s *ExecutionScope) HasSandboxCapability() bool {
	return s != nil && (s.AllowSandboxShell || s.AllowSandboxSkills || s.AllowProject)
}

// MonotonicallyCovers reports whether this freshly authorized scope still
// grants every right admitted for the same caller and conversation. Callers
// must keep using the admitted scope, never adopt newly granted rights.
// Revisions may advance independently of grants. Original delivery still
// checks the admitted policy revision and each resource at the point of use.
func (s *ExecutionScope) MonotonicallyCovers(admitted *ExecutionScope) bool {
	if admitted == nil || !s.HasKnowledgeAccess() || strings.TrimSpace(s.Revision) == "" ||
		s.AccountID != admitted.AccountID || s.ScopeID != admitted.ScopeID {
		return false
	}
	if (admitted.OpenOriginals != "" || len(admitted.OriginalKnowledgeBaseIDs) > 0) && strings.TrimSpace(s.OpenOriginals) == "" {
		return false
	}
	return (!admitted.CanManageScope || s.CanManageScope) &&
		(!admitted.AllowKnowledgeCreation || s.AllowKnowledgeCreation) &&
		(!admitted.AllowPublicWeb || s.AllowPublicWeb) &&
		(!admitted.AllowGeneratedFiles || s.AllowGeneratedFiles) &&
		(!admitted.AllowFileDelivery || s.AllowFileDelivery) &&
		(!admitted.AllowOriginalDelivery || s.AllowOriginalDelivery) &&
		(!admitted.AllowSandboxShell || s.AllowSandboxShell) &&
		(!admitted.AllowSandboxSkills || s.AllowSandboxSkills) &&
		(!admitted.AllowProject || s.AllowProject) &&
		(!admitted.AllowVoiceTranscription || s.AllowVoiceTranscription) &&
		idSliceSubset(admitted.KnowledgeBaseIDs, s.KnowledgeBaseIDs) &&
		idSliceSubset(admitted.OriginalKnowledgeBaseIDs, s.OriginalKnowledgeBaseIDs) &&
		idSliceSubset(admitted.ManageKnowledgeBaseIDs, s.ManageKnowledgeBaseIDs) &&
		idSliceSubset(admitted.ReadIssueKnowledgeBaseIDs, s.ReadIssueKnowledgeBaseIDs) &&
		idSliceSubset(admitted.ReadIssueScopeIDs, s.ReadIssueScopeIDs)
}

func idSliceSubset(admitted, current []string) bool {
	if len(admitted) == 0 || slices.Equal(admitted, current) {
		return true
	}
	available := make(map[string]struct{}, len(current))
	for _, id := range current {
		available[id] = struct{}{}
	}
	for _, id := range admitted {
		if _, ok := available[id]; !ok {
			return false
		}
	}
	return true
}

// coversAdmission keeps the exact digest check for legacy bindings that
// lack an immutable admission snapshot.
func (s *ExecutionScope) coversAdmission(admitted *ExecutionScope, digest string) bool {
	if admitted == nil {
		return s != nil && scopeFingerprint(s) == digest
	}
	return s.MonotonicallyCovers(admitted)
}

// ValidateAndClone verifies admission and preserves nil slices for canonical fingerprints.
func (s *ExecutionScope) ValidateAndClone() (*ExecutionScope, error) {
	if !s.HasKnowledgeAccess() || strings.TrimSpace(s.Revision) == "" {
		return nil, ErrScopeDenied
	}
	for _, ids := range [][]string{s.KnowledgeBaseIDs, s.ManageKnowledgeBaseIDs, s.ReadIssueKnowledgeBaseIDs} {
		for _, id := range ids {
			if strings.TrimSpace(id) == "" {
				return nil, ErrScopeDenied
			}
		}
	}
	out := *s
	out.KnowledgeBaseIDs = append([]string(nil), types.MergeSortedUniqueIDs(s.KnowledgeBaseIDs)...)
	out.OriginalKnowledgeBaseIDs = append([]string(nil), types.MergeSortedUniqueIDs(s.OriginalKnowledgeBaseIDs)...)
	if types.IsIMOriginalsLiveMode(s.OpenOriginals) &&
		(len(out.KnowledgeBaseIDs) == 0 || !slices.Equal(out.KnowledgeBaseIDs, out.OriginalKnowledgeBaseIDs)) {
		return nil, ErrScopeDenied
	}
	for _, id := range out.OriginalKnowledgeBaseIDs {
		if _, ok := slices.BinarySearch(out.KnowledgeBaseIDs, id); !ok || strings.TrimSpace(s.OpenOriginals) == "" {
			return nil, ErrScopeDenied
		}
	}
	out.ManageKnowledgeBaseIDs = append([]string(nil), s.ManageKnowledgeBaseIDs...)
	out.ReadIssueScopeIDs = append([]string(nil), s.ReadIssueScopeIDs...)
	out.ReadIssueKnowledgeBaseIDs = append([]string(nil), s.ReadIssueKnowledgeBaseIDs...)
	out.OriginalAudience = append([]string(nil), s.OriginalAudience...)
	if s.TeamPolicy != nil {
		team := *s.TeamPolicy
		team.PolicyExplicit = append([]string(nil), team.PolicyExplicit...)
		team.PolicySources = maps.Clone(team.PolicySources)
		out.TeamPolicy = &team
	}
	return &out, nil
}

// AuthoritySnapshot copies only admitted rights and requests, never live checks.
func (s *ExecutionScope) AuthoritySnapshot() types.IMAuthoritySnapshot {
	return types.IMAuthoritySnapshot{
		QueryKnowledgeBaseIDs:    slices.Clone(s.KnowledgeBaseIDs),
		OriginalKnowledgeBaseIDs: slices.Clone(s.OriginalKnowledgeBaseIDs),
		ManageKnowledgeBaseIDs:   slices.Clone(s.ManageKnowledgeBaseIDs),
		OpenOriginalsRevision:    s.OpenOriginals,
		HasOpenOriginals:         s.OpenOriginals != "",
		SandboxRequests:          types.IMSandboxRequests{Shell: s.AllowSandboxShell, Skills: s.AllowSandboxSkills},
		HasSandboxRequests:       true,
	}
}

func scopeFingerprint(scope *ExecutionScope) string {
	if scope == nil {
		return ""
	}
	data, _ := json.Marshal(scope)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func sessionScopeMetadata(scope *ExecutionScope) types.JSON {
	if scope == nil {
		return nil
	}
	data, _ := json.Marshal(map[string]string{"execution_scope": scopeFingerprint(scope)})
	return types.JSON(data)
}

func sessionScopeMatches(session *ChannelSession, scope *ExecutionScope) bool {
	if scope == nil {
		return true
	}
	var metadata map[string]string
	if json.Unmarshal(session.Metadata, &metadata) != nil {
		return false
	}
	return metadata["execution_scope"] == scopeFingerprint(scope)
}

// scopeAgent uses a per-request deep copy. An IM user must not mutate the shared
// Agent configuration or widen a selected knowledge collection through a tool.
// Public scoped channels initially expose audited read-only knowledge tools.
// Additional tools require an explicit capability policy before being enabled.
func scopeAgent(agent *types.CustomAgent, scope *ExecutionScope) (*types.CustomAgent, error) {
	if agent != nil && !agent.Config.EntryEnabled() {
		return nil, ErrScopeDenied
	}
	if scope == nil {
		return agent, nil
	}
	if agent == nil || !scope.HasKnowledgeAccess() {
		return nil, ErrScopeDenied
	}
	data, err := json.Marshal(agent)
	if err != nil {
		return nil, err
	}
	var out types.CustomAgent
	if err = json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	out.Config.KBSelectionMode = "selected"
	out.Config.KnowledgeBases = append([]string(nil), scope.KnowledgeBaseIDs...)
	out.Config.MCPSelectionMode = "none"
	out.Config.MCPServices = nil
	out.Config.SkillsSelectionMode = "none"
	out.Config.SelectedSkills = nil
	out.Config.SandboxConfigID = ""
	configID := strings.TrimSpace(agent.Config.SandboxConfigID)
	if scope.HasSandboxCapability() && configID != "" &&
		configID != types.SandboxConfigIDGlobalDefault && !sandbox.IsHostSkillTarget(configID) {
		out.Config.SandboxConfigID = configID
		if scope.AllowSandboxSkills {
			switch agent.Config.SkillsSelectionMode {
			case "all":
				out.Config.SkillsSelectionMode = "all"
			case "selected":
				if len(agent.Config.SelectedSkills) > 0 {
					out.Config.SkillsSelectionMode = "selected"
					out.Config.SelectedSkills = append([]string(nil), agent.Config.SelectedSkills...)
				}
			}
		}
	}
	// The original Agent's search setting is a second, tenant-controlled gate.
	// An explicitly authorized Octo scope can also fetch public pages to verify
	// search results; the runtime tool still enforces public-URL restrictions.
	out.Config.WebSearchEnabled = scope.AllowPublicWeb && agent.Config.WebSearchEnabled
	out.Config.WebFetchEnabled = out.Config.WebSearchEnabled
	out.Config.DataAnalysisEnabled = false
	off := false
	out.Config.MemoryEnabled = &off
	out.Config.AllowedTools = scopedReadTools(&agent.Config, scope)
	if len(out.Config.AllowedTools) == 0 {
		// Empty often means default tools upstream; keep an explicit non-match.
		out.Config.AllowedTools = []string{"__no_scoped_tools__"}
	}
	return &out, nil
}

// scopedReadTools is shared by admission and revalidation. The empty-list
// sentinel used for dispatch is not a capability.
func scopedReadTools(cfg *types.CustomAgentConfig, scope *ExecutionScope) []string {
	// source_browse and github_release_lookup are supplied by native, read-only
	// source capabilities. Each keeps its own full-KB grant validation; do not
	// add a channel-specific file relay or repository identifier input.
	readTools := []string{
		tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments,
		tools.ToolSourceBrowse, tools.ToolGitHubReleaseLookup, tools.ToolWikiSearch,
		tools.ToolWikiReadPage, tools.ToolThinking, tools.ToolTodoWrite, "octo_knowledge_operations",
	}
	enabledTools := tools.NormalizeAllowedTools(cfg.AllowedTools)
	if scope != nil && scope.AllowPublicWeb && cfg.WebSearchEnabled {
		readTools = append(readTools, "web_search", "web_fetch")
	}
	var allowed []string
	// Preserve the channel's legacy defaults (including Wiki, knowledge
	// operations and separately gated web access), but never infer repository
	// access from a missing list. An explicit empty list inherits nothing.
	for _, name := range readTools {
		inherited := cfg.AllowedTools == nil && name != tools.ToolSourceBrowse && name != tools.ToolGitHubReleaseLookup
		if inherited || slices.Contains(enabledTools, name) {
			allowed = append(allowed, name)
		}
	}
	return allowed
}

// ExecutionScopeFingerprint binds deferred output to the exact authorized input
// scope. Display names are excluded by JSON tags; permission fields are retained.
func ExecutionScopeFingerprint(scope *ExecutionScope) string { return scopeFingerprint(scope) }
