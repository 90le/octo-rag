// Package octocontract defines the Octo integration port and its shared data types.
package octocontract

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/relayplanner"
	"github.com/Tencent/WeKnora/internal/types"
)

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

// Clone copies all mutable selections, including the verified audience.
func (s *OctoOpenScope) Clone() *OctoOpenScope {
	if s == nil {
		return nil
	}
	out := *s
	out.Channel.EmployeeUIDs = slices.Clone(s.Channel.EmployeeUIDs)
	out.Channel.ScopeIDs = slices.Clone(s.Channel.ScopeIDs)
	out.KnowledgeIDs = slices.Clone(s.KnowledgeIDs)
	return &out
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
