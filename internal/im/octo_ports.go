package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/relayplanner"
	"github.com/Tencent/WeKnora/internal/types"
)

// Octo port sentinel errors mirror the business and integration domain errors
// without introducing package dependencies from internal/im.
var (
	ErrOctoDenied       = errors.New("operation is not authorized in this conversation")
	ErrOctoInvalid      = errors.New("invalid knowledge operation")
	ErrOctoPlatform     = errors.New("octo platform verification failed")
	ErrOctoEncryption   = errors.New("octo credential encryption unavailable")
	ErrOctoRelayDenied  = errors.New("relay disabled or unavailable")
	ErrOctoRelayRevoked = errors.New("relay delegation revoked")
	ErrOctoRelayNotSent = errors.New("relay question was not sent")
)

// IsOctoDeniedError reports whether err represents an Octo authorization or scope denial.
func IsOctoDeniedError(err error) bool {
	return errors.Is(err, ErrOctoDenied) || errors.Is(err, ErrScopeDenied)
}

// OctoReportAccessError gives operators a field-specific, safe diagnosis while
// preserving ErrOctoDenied matching via errors.Is.
type OctoReportAccessError string

// Error returns the safe operator-facing diagnosis code.
func (e OctoReportAccessError) Error() string { return string(e) }

// Unwrap returns ErrOctoDenied so errors.Is checks treat access errors as denied.
func (e OctoReportAccessError) Unwrap() error { return ErrOctoDenied }

// ReportAccessError wraps a safe field-specific diagnosis code in ErrOctoDenied.
func ReportAccessError(code string) error { return OctoReportAccessError(code) }

// OctoAccessBlocker constants identify canonical external-consultation blocker reasons.
const (
	OctoAccessBlockerNone                    = ""
	OctoAccessBlockerChannelOff              = "channel_off"
	OctoAccessBlockerAgentPolicyDisabled     = "agent_policy_disabled"
	OctoAccessBlockerScopePolicyDisabled     = "scope_policy_disabled"
	OctoAccessBlockerLocalOnly               = "local_only"
	OctoAccessBlockerDMNotSupported          = "dm_not_supported"
	OctoAccessBlockerAttachmentTurn          = "attachment_turn"
	OctoAccessBlockerAttachmentRequest       = "attachment_request_blocked"
	OctoAccessBlockerNoTargets               = "no_targets"
	OctoAccessBlockerTargetCooldown          = "target_cooldown"
	OctoAccessBlockerTargetRestrictedMention = "target_restricted_mention"
	OctoAccessBlockerPreflightFailed         = "preflight_failed"
)

// OctoTeam and OctoRelay constants identify fixed-team seat kinds and relay intents.
const (
	OctoTeamLocal       = "local"
	OctoTeamProduct     = "octo_product"
	OctoCoordinatorSeat = "team_coordinator"
	OctoRelayConsult    = "consult"
	OctoRelayRequest    = "request"
)

// OctoExternalAccessFixPath returns a concise, non-sensitive remediation hint for a blocker.
func OctoExternalAccessFixPath(blocker string) string {
	switch blocker {
	case OctoAccessBlockerChannelOff:
		return "请在【渠道设置 → 协作】开启当前 IM 渠道的协作模式并保存。"
	case OctoAccessBlockerAgentPolicyDisabled:
		return "请在【智能体 → 协作与专家】启用外部咨询策略并保存。"
	case OctoAccessBlockerScopePolicyDisabled:
		return "请在【Octo 群与 Bot】为当前群或子区启用外部咨询策略并保存。"
	case OctoAccessBlockerLocalOnly:
		return "当前请求或策略限定仅本地回答，如需外部咨询请取消本地限制或调整【智能体 → 协作与专家】策略。"
	case OctoAccessBlockerDMNotSupported:
		return "当前渠道未开启私聊外部转询，请在【渠道设置 → 协作】开启「允许私聊外部智能体转询」并保存。"
	case OctoAccessBlockerAttachmentTurn:
		return "带附件或非文本消息暂不支持外部产品转询，请发送纯文本提问。"
	case OctoAccessBlockerAttachmentRequest:
		return "带附件消息不支持外部办理请求，请改用只读咨询或发送纯文本请求。"
	case OctoAccessBlockerTargetCooldown:
		return "当前范围已授权的外部产品助手暂时处于故障冷却中，请稍后再试。"
	case OctoAccessBlockerTargetRestrictedMention:
		return "当前提问涉及的目标未对本群或当前角色开放，请在【Octo 群与 Bot → 外部智能体】核对授权范围。"
	case OctoAccessBlockerPreflightFailed:
		return "当前群/子区或智能体绑定尚未完成核验，请在【Octo 群与 Bot】检查绑定与核验状态后重试。"
	case OctoAccessBlockerNoTargets:
		return "请在【Octo 群与 Bot → 外部智能体】启用并授权适用于当前群/子区的外部助手。"
	default:
		return ""
	}
}

// OctoAttachment describes an incoming attachment carried on an OctoPrincipal.
type OctoAttachment struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Type string `json:"type"`
}

// OctoPrincipal is constructed by trusted IM admission code, never from tool or
// HTTP input. Validate refreshes native roles/bindings at every invocation.
type OctoPrincipal struct {
	AllowOriginalDelivery                                        bool
	CanCreateKnowledgeBase                                       bool
	AllowGeneratedFiles                                          bool
	AllowFileDelivery                                            bool
	TenantID                                                     uint64
	AccountID, ChannelID, ScopeID, ScopeName, GroupID, SubareaID string
	UserID, UserName, MessageID, MessageText                     string
	QuotedReplyID                                                string
	Attachments                                                  []OctoAttachment
	KnowledgeBaseIDs, ManageKnowledgeBaseIDs                     []string
	ReadIssueScopeIDs                                            []string
	ReadIssueKnowledgeBaseIDs                                    []string
	CanManageScope, IsDirect, Console                            bool
	Validate                                                     func(context.Context) (OctoPrincipal, error)
}

// OctoDeliveredTextFile holds an in-memory text artifact staged or delivered in an IM turn.
type OctoDeliveredTextFile struct {
	Name        string `json:"name"`
	Content     string `json:"content"`
	ContentType string `json:"content_type"`
}

// OctoReportArtifact contains generated data only, never a server filesystem path.
type OctoReportArtifact struct {
	Name        string `json:"name"`
	Content     string `json:"content"`
	ContentType string `json:"content_type"`
}

// OctoReportSink delivers a generated report or text file through the current conversation.
type OctoReportSink func(context.Context, *OctoReportArtifact) error

// OctoReport represents a generated knowledge or operations report transferred across ports.
type OctoReport struct {
	Counts      map[string]int64 `json:"counts"`
	Total       int64            `json:"total"`
	Truncated   bool             `json:"truncated"`
	From        *time.Time       `json:"from"`
	To          *time.Time       `json:"to"`
	GeneratedAt time.Time        `json:"generated_at"`
	Scope       string           `json:"scope"`
	Notice      string           `json:"notice"`
	// Opaque carries the underlying business report object across the port
	// boundary without exposing unexported operational report fields.
	Opaque any `json:"-"`
}

// OctoDeliveryTarget describes a group, subarea, or DM recipient for report delivery.
type OctoDeliveryTarget struct {
	Key          string `json:"key"`
	Kind         string `json:"kind"`
	GroupID      string `json:"group_id"`
	SubareaID    string `json:"subarea_id"`
	UID          string `json:"uid"`
	Label        string `json:"label"`
	ChannelKind  string `json:"channel_kind"`
	BoundKBCount int    `json:"bound_kb_count"`
	Inherited    bool   `json:"inherited"`
}

// OctoReportSchedule represents a configured scheduled or manual report plan.
type OctoReportSchedule struct {
	ID                  string               `json:"id"`
	TenantID            uint64               `json:"-"`
	Name                string               `json:"name"`
	ChannelID           string               `json:"channel_id"`
	ScopeID             string               `json:"scope_id"`
	RecipientType       string               `json:"recipient_type"`
	RecipientUID        string               `json:"recipient_uid"`
	Weekday             int                  `json:"weekday"`
	Hour                int                  `json:"hour"`
	Minute              int                  `json:"minute"`
	Timezone            string               `json:"timezone"`
	Format              string               `json:"format"`
	Enabled             bool                 `json:"enabled"`
	CreatedBy           string               `json:"created_by"`
	NextRunAt           time.Time            `json:"next_run_at"`
	LastRunAt           *time.Time           `json:"last_run_at"`
	LastStatus          string               `json:"last_status"`
	LastError           string               `json:"last_error"`
	CreatedAt           time.Time            `json:"created_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
	RunKey              string               `json:"-"`
	Template            string               `json:"template"`
	Frequency           string               `json:"frequency"`
	Period              string               `json:"period"`
	Mode                string               `json:"mode"`
	Lookback            int                  `json:"lookback"`
	IntervalDays        int                  `json:"interval_days"`
	MonthDay            int                  `json:"month_day"`
	Threshold           int                  `json:"threshold"`
	MinimumUsers        int                  `json:"minimum_users"`
	OnlyChanges         bool                 `json:"only_changes"`
	Instruction         string               `json:"instruction"`
	Topic               string               `json:"topic"`
	QuietStart          int                  `json:"quiet_start"`
	QuietEnd            int                  `json:"quiet_end"`
	CooldownHours       int                  `json:"cooldown_hours"`
	SenderChannelID     string               `json:"sender_channel_id"`
	DeliveryTargetsJSON string               `json:"-"`
	ScopeFilterJSON     string               `json:"scope_filter_json"`
	DeliveryTargets     []OctoDeliveryTarget `json:"delivery_targets"`
	Manual              bool                 `json:"-"`
}

// OctoBotDeliveryGroup describes an Octo group or subarea available for report delivery.
type OctoBotDeliveryGroup struct {
	Key          string `json:"key"`
	GroupID      string `json:"group_id"`
	SubareaID    string `json:"subarea_id"`
	Kind         string `json:"kind"`
	Label        string `json:"label"`
	BoundKBCount int    `json:"bound_kb_count"`
	Inherited    bool   `json:"inherited"`
}

// OctoBotDMCandidate describes a direct-message candidate for report delivery.
type OctoBotDMCandidate struct {
	UID    string `json:"uid"`
	Name   string `json:"name"`
	Source string `json:"source"`
}

// OctoBotDeliveryTargetsResponse lists groups and DM candidates reachable by a Bot.
type OctoBotDeliveryTargetsResponse struct {
	ChannelID    string                 `json:"channel_id"`
	AccountID    string                 `json:"account_id"`
	BotName      string                 `json:"bot_name"`
	Groups       []OctoBotDeliveryGroup `json:"groups"`
	DMCandidates []OctoBotDMCandidate   `json:"dm_candidates"`
}

// OctoBotFriendVerifyResult reports whether a Bot can send direct messages to a UID.
type OctoBotFriendVerifyResult struct {
	OK            bool     `json:"ok"`
	UID           string   `json:"uid"`
	Name          string   `json:"name"`
	IsCreator     bool     `json:"is_creator"`
	ReasonCode    string   `json:"reason_code,omitempty"`
	ReasonMessage string   `json:"reason_message,omitempty"`
	SuggestedBots []string `json:"suggested_bots,omitempty"`
}

// OctoManualReplyTarget identifies a verified inbox message targeted by a manual reply.
type OctoManualReplyTarget struct {
	TenantID                                 uint64
	ChannelID, ScopeID, AccountID, LibraryID string
	InboxID, SourceDigest                    string
	IsDirect                                 bool
}

// OctoManualSourceDigest binds a prepared reply to the evidence loaded by Octo's adapter.
func OctoManualSourceDigest(input, authority string) string {
	sum := sha256.Sum256([]byte(input + "\x00" + authority))
	return hex.EncodeToString(sum[:])
}

// OctoSessionArtifact describes one session artifact entry exposed to artifact tools.
type OctoSessionArtifact struct {
	Number int    `json:"number"`
	Name   string `json:"name,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	State  string `json:"state"`
}

// OctoSessionArtifactResult reports the outcome of inspecting or delivering session artifacts.
type OctoSessionArtifactResult struct {
	Uncertain      bool                  `json:"uncertain,omitempty"`
	Accepted       bool                  `json:"accepted,omitempty"`
	Files          []OctoSessionArtifact `json:"files,omitempty"`
	ExpiresAt      int64                 `json:"expires_at,omitempty"`
	Selection      string                `json:"selection,omitempty"`
	SelectionUntil int64                 `json:"selection_until,omitempty"`
	Message        string                `json:"message,omitempty"`
}

// OctoSourceCitation holds trusted turn-local provenance for a retrieved source.
type OctoSourceCitation struct {
	KnowledgeBaseID string
	Repository      string
	URL             string
	Path            string
	Revision        string
	Citable         bool
	Title           string
	OfficialRelease bool
}

// OctoSourceEvidenceCheck describes a server-built provenance verification request.
type OctoSourceEvidenceCheck struct {
	TenantID              uint64
	AllowedKnowledgeBases map[string]bool
	OpenOriginals         string
	References            types.References
	QualityJSON           string
	RequireSources        bool
}

// OctoConfirmation represents a parsed user confirmation or cancellation command.
type OctoConfirmation struct {
	ID     string
	Cancel bool
	OK     bool
}

var octoConfirmationRE = regexp.MustCompile(`(?i)^(确认|确认执行|确认保存|confirm|取消|取消操作|cancel)\s+(OP-[0-9a-f-]{36})[。.!！]?$`)

// ParseOctoConfirmation parses transport-origin confirmation message text.
func ParseOctoConfirmation(text string) OctoConfirmation {
	m := octoConfirmationRE.FindStringSubmatch(strings.TrimSpace(text))
	if len(m) != 3 {
		return OctoConfirmation{}
	}
	return OctoConfirmation{
		ID:     m[2],
		Cancel: strings.HasPrefix(m[1], "取消") || strings.EqualFold(m[1], "cancel"),
		OK:     true,
	}
}

// OctoScopeInfo mirrors a verified Octo group or subarea scope configuration.
type OctoScopeInfo struct {
	ID                     string     `json:"id"`
	TenantID               uint64     `json:"-"`
	AccountID              string     `json:"account_id"`
	GroupID                string     `json:"group_id"`
	SubareaID              string     `json:"subarea_id"`
	DisplayName            string     `json:"display_name"`
	NameSource             string     `json:"name_source"`
	SyncStatus             string     `json:"sync_status"`
	SyncError              string     `json:"sync_error"`
	CheckedAt              *time.Time `json:"checked_at"`
	VerifiedAt             *time.Time `json:"verified_at"`
	InheritParent          bool       `json:"inherit_parent"`
	MemberQuestionsEnabled bool       `json:"member_questions_enabled"`
	AllowKnowledgeCreation bool       `json:"allow_knowledge_creation"`
	AggregateChildIssues   bool       `json:"aggregate_child_issues"`
	AllowPublicWeb         bool       `json:"allow_public_web"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

// OctoEffectiveBinding represents an effective knowledge base binding for an Octo scope.
type OctoEffectiveBinding struct {
	CanManage       bool   `json:"can_manage"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	FromScopeID     string `json:"from_scope_id"`
	Inherited       bool   `json:"inherited"`
}

// OctoConnectionInfo mirrors an Octo Bot connection record.
type OctoConnectionInfo struct {
	TenantID              uint64     `json:"-"`
	VerifiedIdentity      types.JSON `json:"-"`
	OpenKnowledgeRevision string     `json:"-"`
	AccountID             string     `json:"account_id"`
	Token                 string     `json:"-"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// VerifiedOwnerUID reads the owner UID verified for botUID from VerifiedIdentity.
func (c *OctoConnectionInfo) VerifiedOwnerUID(botUID string) string {
	if c == nil || len(c.VerifiedIdentity) == 0 {
		return ""
	}
	var identity struct {
		BotUID   string `json:"bot_uid"`
		OwnerUID string `json:"owner_uid"`
	}
	if json.Unmarshal(c.VerifiedIdentity, &identity) != nil || identity.BotUID == "" || identity.BotUID != botUID {
		return ""
	}
	if strings.TrimSpace(identity.OwnerUID) != identity.OwnerUID || len(identity.OwnerUID) > 128 {
		return ""
	}
	return identity.OwnerUID
}

// OctoOpenChannel represents a channel entry inside an open-knowledge publication policy.
type OctoOpenChannel struct {
	AllowOriginalDelivery bool     `json:"allow_original_delivery"`
	ChannelID             string   `json:"channel_id"`
	AgentID               string   `json:"agent_id"`
	AccountID             string   `json:"account_id"`
	BotUID                string   `json:"bot_uid"`
	EmployeeUIDs          []string `json:"employee_uids"`
	ScopeIDs              []string `json:"scope_ids"`
	Private               bool     `json:"private"`
}

// OctoOpenScope represents a resolved open-knowledge scope and authorized libraries.
type OctoOpenScope struct {
	Channel      OctoOpenChannel
	Revision     string
	KnowledgeIDs []string
}

// OctoInternalExpert describes a published internal workspace expert available to IM teams.
type OctoInternalExpert struct {
	ID               string
	AgentID          string
	Name             string
	Responsibility   string
	PositiveExamples []string
	NegativeExamples []string
	KnowledgeBaseIDs []string
	AllowDelegation  bool
	Revision         int64
	AgentVersion     string
	ModelID          string
	Skills           []string
}

// OctoTeamExpertRef pins a published expert revision referenced by a team template.
type OctoTeamExpertRef struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

// OctoTeamIMGrant identifies an IM account, scope, and user authorized for a team template.
type OctoTeamIMGrant struct {
	AccountID string `json:"account_id"`
	ScopeID   string `json:"scope_id"`
	UserID    string `json:"user_id"`
}

// OctoTeamSeat aliases collaboration.TeamSeat for fixed-team seat definitions.
type OctoTeamSeat = collaboration.TeamSeat

// OctoFixedTeam defines the coordinator and fixed seats of an immutable team template revision.
type OctoFixedTeam struct {
	CoordinatorAgentID string         `json:"coordinator_agent_id,omitempty"`
	Scenario           string         `json:"scenario,omitempty"`
	Instructions       string         `json:"instructions,omitempty"`
	Seats              []OctoTeamSeat `json:"seats"`
}

// HasCoordinator reports whether the fixed team uses a dedicated coordinator distinct from entry.
func (t *OctoFixedTeam) HasCoordinator(entry string) bool {
	return t != nil && t.CoordinatorAgentID != "" && t.CoordinatorAgentID != entry
}

// OctoTeamTemplate mirrors an immutable bound team template projection.
type OctoTeamTemplate struct {
	ID          string                       `json:"id"`
	Revision    int64                        `json:"revision"`
	Name        string                       `json:"name"`
	LeadAgentID string                       `json:"lead_agent_id"`
	Shared      bool                         `json:"shared"`
	Owned       bool                         `json:"owned"`
	Config      types.CollaborationConfig    `json:"config"`
	Experts     map[string]OctoTeamExpertRef `json:"experts"`
	IMGrants    []OctoTeamIMGrant            `json:"im_grants,omitempty"`
	FixedTeam   *OctoFixedTeam               `json:"fixed_team,omitempty"`
}

// OctoRelayTarget describes an authorized external relay destination Bot.
type OctoRelayTarget struct {
	TenantID           uint64
	ID                 string
	AccountID          string
	GroupID            string
	BotUID             string
	ConnectionRevision string
	Enabled            bool
	Revision           int64
}

// OctoRelayGroup identifies an Octo group or subarea associated with a relay target.
type OctoRelayGroup struct {
	AccountID   string
	GroupID     string
	SubareaID   string
	DisplayName string
}

// OctoRelayCandidateCard aliases relayplanner.Card for external relay candidate metadata.
type OctoRelayCandidateCard = relayplanner.Card

// OctoLeadToolAssignment carries one Lead-proposed external relay assignment.
type OctoLeadToolAssignment struct {
	Ref           string `json:"ref"`
	Question      string `json:"question"`
	Intent        string `json:"intent"`
	ContinueTopic bool   `json:"continue_topic"`
}

// OctoExternalAccessRequest describes an external consultation eligibility check input.
type OctoExternalAccessRequest struct {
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
	Scope               *OctoScopeInfo
	ChannelPolicyCheck  func(map[string]any) bool
	IncludeAdminTargets bool
	SkipTargetScan      bool
}

// OctoRelayAccessInput aliases OctoExternalAccessRequest for external relay callers.
type OctoRelayAccessInput = OctoExternalAccessRequest

// OctoExternalAccessTarget describes one configured target in an external access decision.
type OctoExternalAccessTarget struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ShortName string `json:"short_name,omitempty"`
	Reason    string `json:"reason"`
	Responded bool   `json:"responded"`
}

// OctoExternalAccessDecision holds the single-source external consultation eligibility verdict.
type OctoExternalAccessDecision struct {
	Enabled             bool                       `json:"enabled"`
	PrimaryBlocker      string                     `json:"primary_blocker,omitempty"`
	FixPath             string                     `json:"fix_path,omitempty"`
	Strategy            string                     `json:"strategy,omitempty"`
	TextOnlyMode        bool                       `json:"text_only_mode,omitempty"`
	AttachmentsStripped bool                       `json:"attachments_stripped,omitempty"`
	AllowedTargets      []OctoExternalAccessTarget `json:"allowed_targets,omitempty"`
	BlockedTargets      []OctoExternalAccessTarget `json:"blocked_targets,omitempty"`
}

// OctoRelayAccessDecision aliases OctoExternalAccessDecision for external relay callers.
type OctoRelayAccessDecision = OctoExternalAccessDecision

// OctoReportHost exposes IM adapter report & manual-reply operations to OctoBusinessPort
// without exposing internal adapter or service types.
type OctoReportHost interface {
	ReportPrincipal(ctx context.Context, schedule OctoReportSchedule) (context.Context, error)
	ReportDelivery(ctx context.Context, schedule OctoReportSchedule, report *OctoReport, file *OctoReportArtifact) error
	BotDeliveryTargets(ctx context.Context, tenant uint64, channelID string) (*OctoBotDeliveryTargetsResponse, error)
	BotVerifyFriend(ctx context.Context, tenant uint64, channelID, uid string) (*OctoBotFriendVerifyResult, error)
	MultiTargetDelivery(ctx context.Context, tenant uint64, channelID string, target OctoDeliveryTarget, runKey string, report *OctoReport, file *OctoReportArtifact) (string, error)
	ResolveOctoUserNames(ctx context.Context, tenant uint64, channelID string, uids []string) map[string]string
	FindOctoUIDsByNickname(tenant uint64, keyword string) []string
	ManualReplyRecipientName(ctx context.Context, target OctoManualReplyTarget) (string, error)
	DeliverManualReply(ctx context.Context, target OctoManualReplyTarget, id, body string) (string, error)
}

// OctoBusinessPort decouples internal/im from internal/octobusiness.
type OctoBusinessPort interface {
	WithPrincipal(ctx context.Context, principal OctoPrincipal) context.Context
	PrincipalFromContext(ctx context.Context) (OctoPrincipal, bool)
	ValidatedPrincipal(ctx context.Context) (OctoPrincipal, error)
	WithRetrievalTrace(ctx context.Context) context.Context
	EnsureRetrievalTrace(ctx context.Context) context.Context
	CitationRenderingEnabled(ctx context.Context) bool
	SourceCitations(ctx context.Context) []OctoSourceCitation
	RecordQualityTurn(ctx context.Context, refs []*types.SearchResult, failed bool)
	EncodedQualityTurn(ctx context.Context) string
	VerifyIMSourceEvidence(ctx context.Context, check OctoSourceEvidenceCheck) error

	WithReportSink(ctx context.Context, sink OctoReportSink) context.Context
	WithFileDeliverySink(ctx context.Context, sink OctoReportSink, validate func(context.Context) error) context.Context
	WithFileDeliveryExtraCheck(ctx context.Context, check func(context.Context) error) context.Context
	WithCurrentFileDeliveryAuthority(ctx context.Context, general bool) (context.Context, error)
	WithKnowledgeOriginalAuthority(ctx context.Context) (context.Context, error)
	ValidateFileDeliveryAuthority(ctx context.Context) error
	DeliveredTextFiles(ctx context.Context) ([]OctoReportArtifact, error)
	ClearDeliveredTextFiles(ctx context.Context)
	HasDeliveredFile(ctx context.Context) bool

	WithSessionArtifactsTurn(ctx context.Context, access func(context.Context, string) (OctoSessionArtifactResult, error), canList bool) context.Context
	RunSessionArtifactTools(ctx context.Context) (OctoSessionArtifactResult, error)

	BindReportHost(host OctoReportHost)
	RenderReportFile(report *OctoReport, format string) (*OctoReportArtifact, error)
	ValidateReportAuthority(ctx context.Context) error
}

// OctoIntegrationPort decouples internal/im from internal/octointegration.
type OctoIntegrationPort interface {
	BoundIMTeam(ctx context.Context, tenant uint64, accountID, scopeID, userID, leadAgentID string) (*OctoTeamTemplate, error)
	CallableIMExperts(ctx context.Context, tenant uint64, accountID, scopeID, userID string) ([]OctoInternalExpert, error)
	ResolveIMExpert(ctx context.Context, tenant uint64, accountID, scopeID, userID, id string, revision int64) (OctoInternalExpert, error)
	ExpertRestrictions(ctx context.Context, tenant uint64, agentID, scopeID string) (func(string) bool, string, error)

	GetScope(ctx context.Context, tenant uint64, scopeID string) (*OctoScopeInfo, error)
	ListScopesByAccount(ctx context.Context, tenant uint64, accountID string) ([]OctoScopeInfo, error)
	EffectiveBindings(ctx context.Context, tenant uint64, scopeID string) ([]OctoEffectiveBinding, error)
	GetConnection(ctx context.Context, tenant uint64, accountID string) (*OctoConnectionInfo, error)
	ResolveOpenScope(ctx context.Context, conn OctoConnectionInfo, channelID, agentID, bot, scopeID string, private bool) (*OctoOpenScope, error)
	CheckDMFriend(ctx context.Context, conn OctoConnectionInfo, uid string) (bool, error)

	CheckOpenOriginal(ctx context.Context, tenant uint64, revision, kbID, docID, resourceID string) (string, error)
	ReadOriginal(ctx context.Context, k *types.Knowledge, index int, stage io.Writer) (types.KnowledgeOriginalRef, error)

	ResolveExternalAccess(ctx context.Context, req OctoExternalAccessRequest) (OctoExternalAccessDecision, error)
	LeadRelayQuestion(original, proposed string) (string, bool)
	RequiresIntactMandate(original, proposed string) bool
	IndependentLeadTasks(original, a, intentA, b, intentB string) bool
}

// ConfigureOctoPorts installs the Octo business and integration ports on the IM service.
func (s *Service) ConfigureOctoPorts(business OctoBusinessPort, integration OctoIntegrationPort) {
	if s == nil {
		return
	}
	s.octoBusiness = business
	s.octoIntegration = integration
}

func (s *Service) businessPort() OctoBusinessPort {
	if s == nil || s.octoBusiness == nil {
		return noopOctoBusinessPort{}
	}
	return s.octoBusiness
}

func (s *Service) integrationPort() OctoIntegrationPort {
	if s == nil || s.octoIntegration == nil {
		return noopOctoIntegrationPort{}
	}
	return s.octoIntegration
}

type (
	octoBusinessPortKey    struct{}
	octoIntegrationPortKey struct{}
)

func withOctoBusinessPort(ctx context.Context, port OctoBusinessPort) context.Context {
	if ctx == nil || port == nil {
		return ctx
	}
	return context.WithValue(ctx, octoBusinessPortKey{}, port)
}

func octoBusinessPortFromContext(ctx context.Context) OctoBusinessPort {
	if ctx == nil {
		return nil
	}
	port, _ := ctx.Value(octoBusinessPortKey{}).(OctoBusinessPort)
	return port
}

func withOctoIntegrationPort(ctx context.Context, port OctoIntegrationPort) context.Context {
	if ctx == nil || port == nil {
		return ctx
	}
	return context.WithValue(ctx, octoIntegrationPortKey{}, port)
}

func octoIntegrationPortFromContext(ctx context.Context) OctoIntegrationPort {
	if ctx == nil {
		return nil
	}
	port, _ := ctx.Value(octoIntegrationPortKey{}).(OctoIntegrationPort)
	return port
}

func resolveOctoBusinessPortFromContext(ctx context.Context) OctoBusinessPort {
	if port := octoBusinessPortFromContext(ctx); port != nil {
		return port
	}
	return noopOctoBusinessPort{}
}

func resolveOctoIntegrationPortFromContext(ctx context.Context) OctoIntegrationPort {
	if port := octoIntegrationPortFromContext(ctx); port != nil {
		return port
	}
	return noopOctoIntegrationPort{}
}

type noopOctoBusinessPort struct{}

func (noopOctoBusinessPort) WithPrincipal(ctx context.Context, _ OctoPrincipal) context.Context {
	return ctx
}

func (noopOctoBusinessPort) PrincipalFromContext(context.Context) (OctoPrincipal, bool) {
	return OctoPrincipal{}, false
}

func (noopOctoBusinessPort) ValidatedPrincipal(context.Context) (OctoPrincipal, error) {
	return OctoPrincipal{}, ErrOctoDenied
}

func (noopOctoBusinessPort) WithRetrievalTrace(ctx context.Context) context.Context { return ctx }
func (noopOctoBusinessPort) EnsureRetrievalTrace(ctx context.Context) context.Context {
	return ctx
}
func (noopOctoBusinessPort) CitationRenderingEnabled(context.Context) bool        { return true }
func (noopOctoBusinessPort) SourceCitations(context.Context) []OctoSourceCitation { return nil }
func (noopOctoBusinessPort) RecordQualityTurn(context.Context, []*types.SearchResult, bool) {
}
func (noopOctoBusinessPort) EncodedQualityTurn(context.Context) string { return "" }
func (noopOctoBusinessPort) VerifyIMSourceEvidence(context.Context, OctoSourceEvidenceCheck) error {
	return ErrOctoDenied
}

func (noopOctoBusinessPort) WithReportSink(ctx context.Context, _ OctoReportSink) context.Context {
	return ctx
}

func (noopOctoBusinessPort) WithFileDeliverySink(ctx context.Context, _ OctoReportSink, _ func(context.Context) error) context.Context {
	return ctx
}

func (noopOctoBusinessPort) WithFileDeliveryExtraCheck(ctx context.Context, _ func(context.Context) error) context.Context {
	return ctx
}

func (noopOctoBusinessPort) WithCurrentFileDeliveryAuthority(ctx context.Context, _ bool) (context.Context, error) {
	return ctx, ErrOctoDenied
}

func (noopOctoBusinessPort) WithKnowledgeOriginalAuthority(ctx context.Context) (context.Context, error) {
	return ctx, ErrOctoDenied
}

func (noopOctoBusinessPort) ValidateFileDeliveryAuthority(context.Context) error {
	return ErrOctoDenied
}

func (noopOctoBusinessPort) DeliveredTextFiles(context.Context) ([]OctoReportArtifact, error) {
	return nil, ErrOctoDenied
}

func (noopOctoBusinessPort) ClearDeliveredTextFiles(context.Context) {}
func (noopOctoBusinessPort) HasDeliveredFile(context.Context) bool   { return false }
func (noopOctoBusinessPort) WithSessionArtifactsTurn(ctx context.Context, _ func(context.Context, string) (OctoSessionArtifactResult, error), _ bool) context.Context {
	return ctx
}

func (noopOctoBusinessPort) RunSessionArtifactTools(context.Context) (OctoSessionArtifactResult, error) {
	return OctoSessionArtifactResult{}, ErrOctoDenied
}

func (noopOctoBusinessPort) BindReportHost(OctoReportHost) {}
func (noopOctoBusinessPort) RenderReportFile(*OctoReport, string) (*OctoReportArtifact, error) {
	return nil, ErrOctoInvalid
}
func (noopOctoBusinessPort) ValidateReportAuthority(context.Context) error { return ErrOctoDenied }

type noopOctoIntegrationPort struct{}

func (noopOctoIntegrationPort) BoundIMTeam(context.Context, uint64, string, string, string, string) (*OctoTeamTemplate, error) {
	return nil, ErrOctoDenied
}

func (noopOctoIntegrationPort) CallableIMExperts(context.Context, uint64, string, string, string) ([]OctoInternalExpert, error) {
	return nil, ErrOctoDenied
}

func (noopOctoIntegrationPort) ResolveIMExpert(context.Context, uint64, string, string, string, string, int64) (OctoInternalExpert, error) {
	return OctoInternalExpert{}, ErrOctoDenied
}

func (noopOctoIntegrationPort) ExpertRestrictions(context.Context, uint64, string, string) (func(string) bool, string, error) {
	return func(string) bool { return false }, "local_only", ErrOctoRelayDenied
}

func (noopOctoIntegrationPort) GetScope(context.Context, uint64, string) (*OctoScopeInfo, error) {
	return nil, ErrOctoDenied
}

func (noopOctoIntegrationPort) ListScopesByAccount(context.Context, uint64, string) ([]OctoScopeInfo, error) {
	return nil, ErrOctoDenied
}

func (noopOctoIntegrationPort) EffectiveBindings(context.Context, uint64, string) ([]OctoEffectiveBinding, error) {
	return nil, ErrOctoDenied
}

func (noopOctoIntegrationPort) GetConnection(context.Context, uint64, string) (*OctoConnectionInfo, error) {
	return nil, ErrOctoDenied
}

func (noopOctoIntegrationPort) ResolveOpenScope(context.Context, OctoConnectionInfo, string, string, string, string, bool) (*OctoOpenScope, error) {
	return nil, ErrOctoDenied
}

func (noopOctoIntegrationPort) CheckDMFriend(context.Context, OctoConnectionInfo, string) (bool, error) {
	return false, ErrOctoDenied
}

func (noopOctoIntegrationPort) CheckOpenOriginal(context.Context, uint64, string, string, string, string) (string, error) {
	return "", ErrOctoDenied
}

func (noopOctoIntegrationPort) ReadOriginal(context.Context, *types.Knowledge, int, io.Writer) (types.KnowledgeOriginalRef, error) {
	return types.KnowledgeOriginalRef{}, ErrOctoDenied
}

func (noopOctoIntegrationPort) ResolveExternalAccess(context.Context, OctoExternalAccessRequest) (OctoExternalAccessDecision, error) {
	return OctoExternalAccessDecision{}, ErrOctoRelayDenied
}

func (noopOctoIntegrationPort) LeadRelayQuestion(string, string) (string, bool) { return "", false }
func (noopOctoIntegrationPort) RequiresIntactMandate(string, string) bool       { return true }
func (noopOctoIntegrationPort) IndependentLeadTasks(string, string, string, string, string) bool {
	return false
}
