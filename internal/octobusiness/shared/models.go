package shared

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

// Exported tool names, action keys, queue task types, and operational timeouts.
const (
	// ToolGroupKnowledgeOperations is the settings group and allowlist preset alias
	// that expands to the 7 focused Octo knowledge tools.
	ToolGroupKnowledgeOperations = "octo_knowledge_operations"

	ToolConfiguration      = "octo_configuration"
	ToolContacts           = "octo_contacts"
	ToolIssues             = "octo_issues"
	ToolKnowledgePreview   = "octo_knowledge_preview"
	ToolKnowledgeConfirm   = "octo_knowledge_confirm"
	ToolKnowledgeDocuments = "octo_knowledge_documents"
	ToolReport             = "octo_report"

	// IssueProposalAction identifies feedback previews in the shared confirmation UI.
	IssueProposalAction = "register_issue"
	QualityAction       = "review_quality"
	QualityTurnKey      = "octo_quality_turn_v1"

	// TypeReportSend is the internal queue event for a due report schedule.
	TypeReportSend      = "octo:report_send"
	ReportTaskTimeout   = 2 * time.Minute
	ReportRecoveryGrace = time.Minute
	IssueRetestLease    = 2 * time.Minute

	UnconfirmedReportMessage = "平台送达未获确认，严禁自动重发，请先核对原会话"
)

// Attachment represents Attachment data.
type Attachment struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Type string `json:"type"`
}

// Principal is constructed by trusted IM admission code, never from tool or
// HTTP input. Validate refreshes native roles/bindings at every invocation.
type Principal struct {
	AllowOriginalDelivery                                        bool
	CanCreateKnowledgeBase                                       bool
	AllowGeneratedFiles                                          bool
	AllowFileDelivery                                            bool
	TenantID                                                     uint64
	AccountID, ChannelID, ScopeID, ScopeName, GroupID, SubareaID string
	UserID, UserName, MessageID, MessageText                     string
	QuotedReplyID                                                string
	Attachments                                                  []Attachment
	KnowledgeBaseIDs, ManageKnowledgeBaseIDs                     []string
	ReadIssueScopeIDs                                            []string
	ReadIssueKnowledgeBaseIDs                                    []string
	CanManageScope, IsDirect, Console                            bool
	Validate                                                     func(context.Context) (Principal, error)
}

// Issue represents Issue data.
type Issue struct {
	ID               string     `json:"id" gorm:"primaryKey"`
	TenantID         uint64     `json:"-"`
	AccountID        string     `json:"account_id"`
	ChannelID        string     `json:"channel_id"`
	ScopeID          string     `json:"scope_id"`
	ScopeName        string     `json:"scope_name"`
	GroupID          string     `json:"group_id"`
	SubareaID        string     `json:"subarea_id"`
	IsDirect         bool       `json:"is_direct"`
	KnowledgeBaseID  string     `json:"knowledge_base_id"`
	Kind             string     `json:"kind"`
	Title            string     `json:"title"`
	Description      string     `json:"description"`
	Expected         string     `json:"expected"`
	Steps            string     `json:"steps"`
	ReporterUID      string     `json:"reporter_uid"`
	ReporterName     string     `json:"reporter_name"`
	MessageID        string     `json:"message_id"`
	OriginalMessage  string     `json:"original_message"`
	Attachments      types.JSON `json:"attachments" gorm:"type:json" swaggertype:"array,object"`
	OwnerUID         string     `json:"owner_uid"`
	OwnerName        string     `json:"owner_name"`
	Status           string     `json:"status"`
	ArchiveState     string     `json:"archive_state"`
	IdempotencyKey   string     `json:"-" gorm:"uniqueIndex"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	CoordinatorUID   string     `json:"coordinator_uid,omitempty" gorm:"-"`
	CoordinatorName  string     `json:"coordinator_name,omitempty" gorm:"-"`
	VerificationMode string     `json:"verification_mode,omitempty" gorm:"-"`
	RemediationState string     `json:"remediation_state,omitempty" gorm:"-"`
	RetestTotal      int        `json:"retest_total" gorm:"-"`
	RetestVerified   int        `json:"retest_verified" gorm:"-"`
	RetestPending    int        `json:"retest_pending" gorm:"-"`
	StrictPassed     int        `json:"strict_passed" gorm:"-"`
	ReplySent        int        `json:"reply_sent" gorm:"-"`
	ReplyUncertain   int        `json:"reply_uncertain" gorm:"-"`
	DerivedHint      string     `json:"derived_hint,omitempty" gorm:"-"`
	DerivedHintLabel string     `json:"derived_hint_label,omitempty" gorm:"-"`
	DerivedHintTone  string     `json:"derived_hint_tone,omitempty" gorm:"-"`
}

// TableName returns the GORM database table name for Issue.
func (Issue) TableName() string { return "octo_knowledge_issues" }

// IssueEvent represents IssueEvent data.
type IssueEvent struct {
	ID             string    `json:"id" gorm:"primaryKey"`
	TenantID       uint64    `json:"-"`
	IssueID        string    `json:"issue_id"`
	ActorUID       string    `json:"actor_uid"`
	ActorName      string    `json:"actor_name"`
	Status         string    `json:"status"`
	Note           string    `json:"note"`
	IdempotencyKey string    `json:"-" gorm:"uniqueIndex"`
	CreatedAt      time.Time `json:"created_at"`
}

// TableName returns the GORM database table name for IssueEvent.
func (IssueEvent) TableName() string { return "octo_knowledge_issue_events" }

// Contact represents Contact data.
type Contact struct {
	ID              string    `json:"id" gorm:"primaryKey"`
	TenantID        uint64    `json:"-"`
	KnowledgeBaseID string    `json:"knowledge_base_id"`
	Topic           string    `json:"topic"`
	Name            string    `json:"name"`
	UID             string    `json:"uid"`
	Details         string    `json:"details"`
	IsDefault       bool      `json:"is_default"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// TableName returns the GORM database table name for Contact.
func (Contact) TableName() string { return "octo_knowledge_contacts" }

// Proposal represents Proposal data.
type Proposal struct {
	ID                  string     `json:"id" gorm:"primaryKey"`
	TenantID            uint64     `json:"-"`
	AccountID           string     `json:"-"`
	ChannelID           string     `json:"-"`
	ScopeID             string     `json:"-"`
	UserID              string     `json:"-"`
	Action              string     `json:"action"`
	KnowledgeBaseID     string     `json:"knowledge_base_id"`
	Payload             types.JSON `json:"payload" gorm:"type:json"`
	Status              string     `json:"status"`
	Result              types.JSON `json:"result,omitempty" gorm:"type:json"`
	SourceMessageID     string     `json:"-"`
	IdempotencyKey      string     `json:"-" gorm:"uniqueIndex"`
	ExpiresAt           time.Time  `json:"expires_at"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	ConfirmationCommand string     `json:"confirmation_command,omitempty" gorm:"-"`
	CancellationCommand string     `json:"cancellation_command,omitempty" gorm:"-"`
}

// TableName returns the GORM database table name for Proposal.
func (Proposal) TableName() string { return "octo_knowledge_proposals" }

// IssueInput represents IssueInput data.
type IssueInput struct {
	Kind            string `json:"kind"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	Expected        string `json:"expected"`
	Steps           string `json:"steps"`
	// Semantic assessment is the Agent's responsibility, but unsupported saves
	// are rejected structurally. Retrieval outages are explicitly not gaps.
	MissingFields   []string `json:"missing_fields"`
	RetrievalStatus string   `json:"retrieval_status"`
}

// IssueFilter represents IssueFilter data.
type IssueFilter struct {
	ScopeID, KnowledgeBaseID, Kind, Status, Keyword string
	OwnerUID, Visibility                            string
	SourceType, ChannelID, Hint                     string
	ExactChannelID                                  string
	ExactLibraries                                  []string
	From, To                                        *time.Time
	Page, PageSize                                  int
}

// IssuePage represents IssuePage data.
type IssuePage struct {
	Items    []Issue          `json:"items"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
	Counts   map[string]int64 `json:"counts,omitempty"`
}

// IssueUpdate represents IssueUpdate data.
type IssueUpdate struct {
	Status         string  `json:"status"`
	OwnerUID       *string `json:"owner_uid"`
	OwnerName      *string `json:"owner_name"`
	OwnerContactID string  `json:"owner_contact_id,omitempty"`
	Note           string  `json:"note"`
	Title          *string `json:"title,omitempty"`
	Kind           *string `json:"kind,omitempty"`
	Description    *string `json:"description,omitempty"`
	Expected       *string `json:"expected,omitempty"`
	AutoArchive    bool    `json:"auto_archive,omitempty"`
}

// IssueBatchTarget represents IssueBatchTarget data.
type IssueBatchTarget struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updated_at"`
}

// IssueBatchInput represents IssueBatchInput data.
type IssueBatchInput struct {
	Targets   []IssueBatchTarget `json:"targets"`
	Action    string             `json:"action"`
	Status    string             `json:"status"`
	ContactID string             `json:"contact_id"`
	Note      string             `json:"note"`
}

// ConsoleIssueInput represents ConsoleIssueInput data.
type ConsoleIssueInput struct {
	Kind            string `json:"kind"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	ScopeID         string `json:"scope_id"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	Expected        string `json:"expected"`
	Steps           string `json:"steps"`
	OriginalMessage string `json:"original_message"`
	ContactID       string `json:"contact_id"`
	ClaimSelf       *bool  `json:"claim_self"`
}

// OperationResult represents OperationResult data.
type OperationResult struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// IssueProposalPayload represents IssueProposalPayload data.
type IssueProposalPayload struct {
	Issue         Issue  `json:"issue"`
	QuotedReplyID string `json:"quoted_reply_id,omitempty"`
}

// RemediationRecord stores remediation state and verification metadata for an issue.
// The console coordinator and the business contact on Issue belong to different identity domains.
type RemediationRecord struct {
	IssueID          string          `gorm:"primaryKey" json:"-"`
	TenantID         uint64          `json:"-"`
	Coordinator      string          `json:"coordinator"`
	Revision         int             `json:"revision"`
	VerificationMode string          `gorm:"default:strict" json:"verification_mode"`
	Plan             RemediationPlan `gorm:"serializer:json;type:text" json:"plan"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// TableName returns the GORM database table name for RemediationRecord.
func (RemediationRecord) TableName() string { return "octo_issue_remediations" }

// RemediationPlan represents RemediationPlan data.
type RemediationPlan struct {
	Cause          string        `json:"cause"`
	Acceptance     string        `json:"acceptance"`
	Paraphrase     string        `json:"paraphrase"`
	Counterexample string        `json:"counterexample"`
	WaitForUpdate  bool          `json:"wait_for_update"`
	Source         *RepairSource `json:"source,omitempty"`
}

// RepairSource represents RepairSource data.
type RepairSource struct {
	DocumentID string `json:"document_id"`
	Version    string `json:"version"`
	Path       string `json:"path"`
	DataSource string `json:"data_source"`
	ExternalID string `json:"external_id"`
}

// RemediationView represents RemediationView data.
type RemediationView struct {
	RemediationRecord
	State     string        `json:"state"`
	Published *RepairSource `json:"published,omitempty"`
}

// RemediationInput represents RemediationInput data.
type RemediationInput struct {
	Revision       int    `json:"revision"`
	Cause          string `json:"cause"`
	Acceptance     string `json:"acceptance"`
	Paraphrase     string `json:"paraphrase"`
	Counterexample string `json:"counterexample"`
	DocumentID     string `json:"document_id"`
	WaitForUpdate  bool   `json:"wait_for_update"`
}

// RetestRecord represents RetestRecord data.
type RetestRecord struct {
	ID                string     `gorm:"primaryKey" json:"id"`
	TenantID          uint64     `json:"-"`
	IssueID           string     `json:"-"`
	ActorUID          string     `json:"actor_uid"`
	QuestionMessageID string     `json:"question_message_id"`
	Scenario          string     `json:"scenario"`
	Question          string     `json:"question"`
	PlanRevision      int        `json:"plan_revision"`
	DocumentID        string     `json:"document_id"`
	SourceVersion     string     `json:"source_version"`
	DocumentCited     bool       `json:"document_cited"`
	State             string     `json:"state"`
	Answer            string     `json:"answer"`
	ModelID           string     `json:"model_id"`
	Sources           []string   `gorm:"serializer:json" json:"sources"`
	ErrorCode         string     `json:"error_code"`
	ReviewState       string     `json:"review_state"`
	ReviewNote        string     `json:"review_note"`
	ReviewerUID       string     `json:"reviewer_uid"`
	ReviewedAt        *time.Time `json:"reviewed_at"`
	FinishedAt        *time.Time `json:"finished_at"`
	CreatedAt         time.Time  `json:"created_at"`
}

// TableName returns the GORM database table name for RetestRecord.
func (RetestRecord) TableName() string { return "octo_issue_retests" }

// RetestReview represents RetestReview data.
type RetestReview struct {
	State string `json:"state"`
	Note  string `json:"note"`
}

// IssueRetest represents IssueRetest data.
type IssueRetest struct {
	CitedDocuments []string
	ID             string   `json:"id"`
	Answer         string   `json:"answer"`
	ModelID        string   `json:"model_id"`
	Sources        []string `json:"sources"`
}

// IssueEvidence represents IssueEvidence data.
type IssueEvidence struct {
	Referenced        []QualitySource
	Materials         []QualityExcerpt `json:"materials,omitempty"`
	Question          string           `json:"question,omitempty"`
	QuestionMessageID string           `json:"question_message_id,omitempty"`
	Answer            string           `json:"answer,omitempty"`
	AnswerMessageID   string           `json:"answer_message_id,omitempty"`
}

// EvidenceInbox represents EvidenceInbox data.
type EvidenceInbox struct {
	Input, Authority, Reply, State string
}

// EvidenceMessage represents EvidenceMessage data.
type EvidenceMessage struct {
	MessageType, UserID, UserName, Content string
	Extra                                  map[string]string
	Quote                                  *struct {
		MessageID, SenderID, Content string
		IsBotMessage                 bool
	}
}

// SourcesFor executes the SourcesFor operation on EvidenceMessage.
func (m EvidenceMessage) SourcesFor(library string) []QualitySource {
	var turn QualityTurn
	if json.Unmarshal([]byte(m.Extra[QualityTurnKey]), &turn) != nil {
		return nil
	}
	var result []QualitySource
	seen := map[QualitySource]bool{}
	for _, src := range turn.Sources {
		if src.Library != library || seen[src] || (src.ChunkID == "") == (src.WikiSlug == "") {
			continue
		}
		result = append(result, src)
		seen[src] = true
		if len(result) == 8 {
			break
		}
	}
	return result
}

// Message executes the Message operation on EvidenceInbox.
func (r EvidenceInbox) Message(issue *Issue) *EvidenceMessage {
	var input EvidenceMessage
	var auth struct {
		AccountID, ScopeID string
		KnowledgeBaseIDs   []string
	}
	if json.Unmarshal([]byte(r.Input), &input) != nil || json.Unmarshal([]byte(r.Authority), &auth) != nil ||
		input.UserID != issue.ReporterUID || auth.AccountID != issue.AccountID ||
		!Contains(auth.KnowledgeBaseIDs, issue.KnowledgeBaseID) {
		return nil
	}
	if issue.IsDirect {
		if auth.ScopeID != "" && auth.ScopeID != issue.ScopeID {
			return nil
		}
		return &input
	}
	if auth.ScopeID != issue.ScopeID ||
		input.Extra["octo_group_id"] != issue.GroupID || input.Extra["octo_subarea_id"] != issue.SubareaID {
		return nil
	}
	return &input
}

// OriginalQuestionID executes the OriginalQuestionID operation on EvidenceMessage.
func (m EvidenceMessage) OriginalQuestionID() string {
	id, user := m.OriginalQuestionAnchor()
	if user != m.UserID {
		return ""
	}
	return id
}

// OriginalQuestionAnchor executes the OriginalQuestionAnchor operation on EvidenceMessage.
func (m EvidenceMessage) OriginalQuestionAnchor() (string, string) {
	var payload struct {
		Reply struct {
			ID      json.RawMessage `json:"message_id"`
			Payload struct {
				Reply struct {
					ID   json.RawMessage `json:"message_id"`
					User string          `json:"from_uid"`
				} `json:"reply"`
			} `json:"payload"`
		} `json:"reply"`
	}
	if m.Quote == nil || json.Unmarshal([]byte(m.Extra["octo_original_payload"]), &payload) != nil ||
		DecimalNativeID(payload.Reply.ID) != m.Quote.MessageID {
		return "", ""
	}
	return DecimalNativeID(payload.Reply.Payload.Reply.ID), payload.Reply.Payload.Reply.User
}

// ManualReplyTarget is resolved from the retained inbox before delivery.
type ManualReplyTarget struct {
	TenantID                                 uint64
	ChannelID, ScopeID, AccountID, LibraryID string
	InboxID, SourceDigest                    string
	IsDirect                                 bool
}

// ManualReply represents ManualReply data.
type ManualReply struct {
	ID        string    `json:"id" gorm:"primaryKey"`
	TenantID  uint64    `json:"-"`
	IssueID   string    `json:"-"`
	ActorUID  string    `json:"actor_uid"`
	ChannelID string    `json:"channel_id"`
	ScopeName string    `json:"scope_name"`
	Target    string    `json:"target"`
	UserName  string    `json:"user_name"`
	UserUID   string    `json:"user_uid"`
	MessageID string    `json:"message_id"`
	Body      string    `json:"body"`
	Signature string    `json:"-"`
	Status    string    `json:"status"`
	Receipt   string    `json:"receipt"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName returns the GORM database table name for ManualReply.
func (ManualReply) TableName() string { return "octo_issue_replies" }

// ManagementInput represents ManagementInput data.
type ManagementInput struct {
	Action            string `json:"action"`
	KnowledgeBaseID   string `json:"knowledge_base_id"`
	KnowledgeID       string `json:"knowledge_id,omitempty"`
	Name              string `json:"name,omitempty"`
	Content           string `json:"content,omitempty"`
	ScopeID           string `json:"scope_id,omitempty"`
	WorkspacePath     string `json:"workspace_path,omitempty"`
	WorkspaceRevision string `json:"workspace_revision,omitempty"`
	// Server-only proposal pins. A latest-file preview must still read the
	// current head on confirmation, not silently select an old revision.
	WorkspaceSHA256  string `json:"workspace_sha256,omitempty"`
	WorkspaceLatest  bool   `json:"workspace_latest,omitempty"`
	WorkspaceSession string `json:"workspace_session,omitempty"`
	// ExpectedRevision is captured by preview, never a tool argument.
	ExpectedRevision string `json:"expected_revision,omitempty"`
}

// ManagementExecutor extends the same preview/confirm lifecycle using native
// service methods. dryRun=true must have no side effects; both phases recheck
// current native permissions. Return a concise impact preview when dry-running.
type ManagementExecutor func(context.Context, Principal, ManagementInput, bool) (map[string]any, error)

// KnowledgeTarget represents KnowledgeTarget data.
type KnowledgeTarget struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Name            string `json:"name"`
}

// Configuration represents Configuration data.
type Configuration struct {
	CanCreateKnowledgeBase   bool              `json:"can_create_knowledge_base"`
	ScopeID                  string            `json:"scope_id"`
	ScopeName                string            `json:"scope_name"`
	GroupID                  string            `json:"group_id"`
	SubareaID                string            `json:"subarea_id"`
	IsDirect                 bool              `json:"is_direct"`
	CanManageScope           bool              `json:"can_manage_scope"`
	ReadableKnowledgeBases   []KnowledgeTarget `json:"readable_knowledge_bases"`
	ManageableKnowledgeBases []KnowledgeTarget `json:"manageable_knowledge_bases"`
}

// ManagedDocumentQuery represents ManagedDocumentQuery data.
type ManagedDocumentQuery struct {
	Action          string `json:"action"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	KnowledgeID     string `json:"knowledge_id"`
	Keyword         string `json:"keyword"`
	Page            int    `json:"page"`
	PageSize        int    `json:"page_size"`
}

// ManagedDocument represents ManagedDocument data.
type ManagedDocument struct {
	KnowledgeBaseID   string `json:"knowledge_base_id"`
	KnowledgeID       string `json:"knowledge_id"`
	Title             string `json:"title"`
	Type              string `json:"type"`
	PublicationStatus string `json:"publication_status"`
	ParseStatus       string `json:"parse_status"`
	EnableStatus      string `json:"enable_status"`
	Revision          string `json:"revision"`
	Content           string `json:"content,omitempty"`
	ContentAvailable  bool   `json:"content_available"`
	Notice            string `json:"notice,omitempty"`
}

// ManagedDocumentPage represents ManagedDocumentPage data.
type ManagedDocumentPage struct {
	KnowledgeBaseID string            `json:"knowledge_base_id"`
	Items           []ManagedDocument `json:"items"`
	Total           int64             `json:"total"`
	Page            int               `json:"page"`
	PageSize        int               `json:"page_size"`
	Notice          string            `json:"notice"`
}

// SessionArtifact is the only projection of an original visible to the caller.
// Its position is stable even when another item in the batch has been deleted.
type SessionArtifact struct {
	Number int    `json:"number"`
	Name   string `json:"name,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	State  string `json:"state"`
}

// SessionArtifactResult contains no storage keys, object URLs, sender IDs or
// file contents. A selection, if present, refers only to the requested subset.
type SessionArtifactResult struct {
	Uncertain      bool              `json:"uncertain,omitempty"`
	Accepted       bool              `json:"accepted,omitempty"`
	Files          []SessionArtifact `json:"files,omitempty"`
	ExpiresAt      int64             `json:"expires_at,omitempty"`
	Selection      string            `json:"selection,omitempty"`
	SelectionUntil int64             `json:"selection_until,omitempty"`
	Message        string            `json:"message,omitempty"`
}

// SourceCitation is turn-local transport metadata derived only from trusted
// tool provenance. It is not a model-provided citation tag and is never stored
// with chat history. OfficialRelease tells IM rendering that the release URL
// was system-retrieved for this turn and may therefore be appended even when a
// model forgot to render an inline source handle.
type SourceCitation struct {
	KnowledgeBaseID string
	Repository      string
	URL             string
	Path            string
	Revision        string
	Citable         bool
	Title           string
	OfficialRelease bool
}

// OpenFileSource aliases octointegration.OpenFileSource.
type OpenFileSource = octointegration.OpenFileSource

// SourceEvidenceCheck is the trusted, server-built provenance snapshot for one
// IM delivery. References come from server-retrieved results and QualityJSON
// comes from the turn-local retrieval trace, never from model output.
type SourceEvidenceCheck struct {
	TenantID              uint64
	AllowedKnowledgeBases map[string]bool
	OpenOriginals         string
	OpenFileSource        OpenFileSource
	References            types.References
	QualityJSON           string
	RequireSources        bool
}

// QualitySource identifies a retrieved Wiki page, a cited chunk or a
// version-bound physical document page read.
type QualitySource struct {
	SourceDocs      string `json:"source_docs,omitempty"`
	Library         string `json:"library"`
	WikiSlug        string `json:"wiki_slug,omitempty"`
	Version         int    `json:"wiki_version,omitempty"`
	Digest          string `json:"wiki_digest,omitempty"`
	ChunkID         string `json:"chunk_id,omitempty"`
	ContentRevision int    `json:"content_revision,omitempty"`
	ContentDigest   string `json:"content_digest,omitempty"`
	DocumentID      string `json:"document_id,omitempty"`
	DocumentVersion string `json:"document_version,omitempty"`
	DocumentDigest  string `json:"document_digest,omitempty"`
	DocumentPages   string `json:"document_pages,omitempty"`
}

// QualityTurn records a completed question-answer attempt, including retrieval health.
type QualityTurn struct {
	Status    string          `json:"status"`
	Sources   []QualitySource `json:"sources,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// QualityModelResolver defines the QualityModelResolver contract.
type QualityModelResolver interface {
	GetChatModel(context.Context, string) (chat.Chat, error)
}

// QualityFilter represents QualityFilter data.
type QualityFilter struct {
	LibraryID, Keyword, Outcome, Topic, Group string
	From, To                                  time.Time
	Page, PageSize                            int
}

// QualityFilterV3 represents QualityFilterV3 data.
type QualityFilterV3 struct {
	QualityFilter
	SourceType string // "" | "group" | "subarea" | "dm"
	ChannelID  string
	IncludeDM  bool
}

// ConvertQualityInput represents ConvertQualityInput data.
type ConvertQualityInput struct {
	ScopeID         string `json:"scope_id"`
	ChannelID       string `json:"channel_id"`
	IsDirect        bool   `json:"is_direct"`
	Title           string `json:"title"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Kind            string `json:"kind"` // missing | bug | suggestion
	Note            string `json:"note"`
	ContactID       string `json:"contact_id"`
}

// QualityReview represents QualityReview data.
type QualityReview struct {
	TenantID          uint64
	ChannelID         string
	ScopeID           string
	MessageID         string
	LibraryID         string
	State             string
	Suggestion        string
	ModelID           string
	Finding           string
	EvidenceSignature string
	AttemptCount      int
	AvailableAt       *time.Time
	Disposition       string
	Topic             string
	GroupID           string
	IssueID           string
	UpdatedAt         time.Time
}

// TableName returns the GORM database table name for QualityReview.
func (QualityReview) TableName() string { return "octo_quality_reviews" }

// QualityReviewView represents QualityReviewView data.
type QualityReviewView struct {
	State          string         `json:"state"`
	Suggestion     string         `json:"suggestion"`
	Category       string         `json:"category,omitempty"`
	Title          string         `json:"title,omitempty"`
	Reason         string         `json:"reason"`
	SuggestionText string         `json:"suggestion_text,omitempty"`
	Confidence     string         `json:"confidence,omitempty"`
	IssueKind      string         `json:"issue_kind,omitempty"`
	RootCause      string         `json:"root_cause,omitempty"`
	SuggestedReply string         `json:"suggested_reply,omitempty"`
	Evidence       []QualityQuote `json:"evidence,omitempty"`
	ModelID        string         `json:"model_id,omitempty"`
	Disposition    string         `json:"disposition"`
	Topic          string         `json:"topic"`
	IssueID        string         `json:"issue_id"`
	LibraryID      string         `json:"library_id"`
	UpdatedAt      *time.Time     `json:"updated_at,omitempty"`
}

// View executes the View operation on QualityReview.
func (review QualityReview) View() QualityReviewView {
	var finding QualityFinding
	_ = json.Unmarshal([]byte(review.Finding), &finding)
	var updatedAt *time.Time
	if !review.UpdatedAt.IsZero() {
		t := review.UpdatedAt
		updatedAt = &t
	}
	return QualityReviewView{
		State:          review.State,
		Suggestion:     review.Suggestion,
		Category:       finding.Category,
		Title:          LimitQualityText(finding.Title, 160),
		Reason:         LimitQualityText(finding.Reason, 600),
		SuggestionText: LimitQualityText(finding.Suggestion, 600),
		Confidence:     finding.Confidence,
		IssueKind:      finding.IssueKind,
		RootCause:      finding.RootCause,
		SuggestedReply: LimitQualityText(finding.SuggestedReply, 600),
		Evidence:       finding.Evidence,
		ModelID:        review.ModelID,
		Disposition:    review.Disposition,
		Topic:          review.Topic,
		IssueID:        review.IssueID,
		LibraryID:      review.LibraryID,
		UpdatedAt:      updatedAt,
	}
}

// QualityAttempt represents QualityAttempt data.
type QualityAttempt struct {
	ID        string
	TenantID  uint64
	ChannelID string
	ScopeID   string
	MessageID string
	StartedAt time.Time
}

// TableName returns the GORM database table name for QualityAttempt.
func (QualityAttempt) TableName() string { return "octo_quality_attempts" }

// QualitySettings represents QualitySettings data.
type QualitySettings struct {
	TenantID      uint64    `json:"-" gorm:"primaryKey"`
	Enabled       bool      `json:"enabled"`
	ModelID       string    `json:"model_id"`
	PerRun        int       `json:"per_run"`
	DailyLimit    int       `json:"daily_limit"`
	SamplePercent int       `json:"sample_percent"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// TableName returns the GORM database table name for QualitySettings.
func (QualitySettings) TableName() string { return "octo_quality_settings" }

// QualityScope represents QualityScope data.
type QualityScope struct {
	*octointegration.Scope
	ChannelID string
	ModelID   string
	Libraries []QualityLibrary
}

// Permits executes the Permits operation on QualityScope.
func (q *QualityScope) Permits(id string) bool {
	for _, library := range q.Libraries {
		if library.ID == id {
			return true
		}
	}
	return false
}

// QualityLibrary represents QualityLibrary data.
type QualityLibrary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// QualityRow represents QualityRow data.
type QualityRow struct {
	ID                 string             `json:"id"`
	Question           string             `json:"question"`
	Answer             string             `json:"answer"`
	Outcome            string             `json:"outcome"`
	CreatedAt          time.Time          `json:"created_at"`
	Repeats            int                `json:"unanswered_repeats"`
	GroupKey           string             `json:"group_key"`
	Sources            []QualitySource    `json:"sources,omitempty"`
	UnavailableSources int                `json:"unavailable_sources"`
	Review             *QualityReviewView `json:"review,omitempty"`
	SourceType         string             `json:"source_type,omitempty"`
	ScopeID            string             `json:"scope_id,omitempty"`
	ScopeName          string             `json:"scope_name,omitempty"`
	ChannelID          string             `json:"channel_id,omitempty"`
	BotName            string             `json:"bot_name,omitempty"`
	AskerName          string             `json:"asker_name,omitempty"`
	Interrupted        bool               `json:"interrupted,omitempty"`
	AgentTrace         []string           `json:"agent_trace,omitempty"`
	UserID             string             `json:"-"`
	Name               string             `json:"-"`
	Libraries          []string           `json:"-"`
}

// QualityPage represents QualityPage data.
type QualityPage struct {
	Rows       []QualityRow      `json:"rows"`
	Libraries  []QualityLibrary  `json:"libraries"`
	SampleSize int               `json:"sample_size"`
	Truncated  bool              `json:"truncated"`
	Since      time.Time         `json:"since"`
	Until      time.Time         `json:"until"`
	Total      int               `json:"total"`
	Stats      QualityStatistics `json:"stats"`
}

// QualityStatistics represents QualityStatistics data.
type QualityStatistics struct {
	Questions   int             `json:"questions"`
	Users       int             `json:"users"`
	Reviewed    int             `json:"reviewed"`
	NeedsReview int             `json:"needs_review"`
	Unavailable int             `json:"unavailable"`
	Failed      int             `json:"failed"`
	Groups      []QualityGroup  `json:"groups"`
	Days        []QualityBucket `json:"days"`
	Topics      []QualityBucket `json:"topics"`
	Similar     []QualityPair   `json:"similar"`
	Counts      map[string]int  `json:"counts,omitempty"`
}

// QualityBucket represents QualityBucket data.
type QualityBucket struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

// QualityGroup represents QualityGroup data.
type QualityGroup struct {
	ID        string          `json:"id"`
	Question  string          `json:"question"`
	Count     int             `json:"count"`
	Users     int             `json:"users"`
	Gaps      int             `json:"gaps"`
	Example   string          `json:"example_id"`
	People    map[string]bool `json:"-"`
	Libraries []string        `json:"-"`
}

// QualityPair represents QualityPair data.
type QualityPair struct {
	A QualityGroup `json:"a"`
	B QualityGroup `json:"b"`
}

// QualityExcerpt represents QualityExcerpt data.
type QualityExcerpt struct {
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	ID      string `json:"id"`
	Label   string `json:"label"`
	Text    string `json:"text,omitempty"`
	Status  string `json:"status,omitempty"`
}

// QualityFinding represents QualityFinding data.
type QualityFinding struct {
	Topic          string         `json:"topic,omitempty"`
	Category       string         `json:"category"`
	Title          string         `json:"title"`
	Reason         string         `json:"reason"`
	Suggestion     string         `json:"suggestion"`
	Confidence     string         `json:"confidence,omitempty"`
	IssueKind      string         `json:"issue_kind,omitempty"`
	RootCause      string         `json:"root_cause,omitempty"`
	SuggestedReply string         `json:"suggested_reply,omitempty"`
	Evidence       []QualityQuote `json:"evidence"`
}

// QualityQuote represents QualityQuote data.
type QualityQuote struct {
	Ref   string `json:"ref"`
	Quote string `json:"quote"`
}

// QualityDraft represents QualityDraft data.
type QualityDraft struct {
	ID        string           `json:"id,omitempty"`
	ExpiresAt *time.Time       `json:"expires_at,omitempty"`
	Finding   QualityFinding   `json:"finding"`
	Excerpts  []QualityExcerpt `json:"excerpts"`
}

// QualityAnalysisInput represents QualityAnalysisInput data.
type QualityAnalysisInput struct {
	ScopeID   string   `json:"scope_id"`
	LibraryID string   `json:"library_id"`
	Messages  []string `json:"message_ids"`
	UseReview bool     `json:"use_review"`
}

// QualityProposal represents QualityProposal data.
type QualityProposal struct {
	RunID     string               `json:"run_id"`
	Input     QualityAnalysisInput `json:"input"`
	Finding   QualityFinding       `json:"finding"`
	Signature string               `json:"signature"`
}

// QualityBatchInput represents QualityBatchInput data.
type QualityBatchInput struct {
	ScopeID   string   `json:"scope_id"`
	LibraryID string   `json:"library_id"`
	Messages  []string `json:"message_ids"`
	Action    string   `json:"action"`
	Value     string   `json:"value"`
}

// QualityStatusView represents QualityStatusView data.
type QualityStatusView struct {
	Enabled       bool   `json:"enabled"`
	ModelID       string `json:"model_id"`
	PerRun        int    `json:"per_run"`
	DailyLimit    int    `json:"daily_limit"`
	SamplePercent int    `json:"sample_percent"`
	TodayUsed     int64  `json:"today_used"`
	Queued        int64  `json:"queued"`
	Working       int64  `json:"working"`
	Failed        int64  `json:"failed"`
	Done          int64  `json:"done"`
	DMReviewed    int64  `json:"dm_reviewed"`
	RunningNow    bool   `json:"running_now"`
}

// AgentTriageFilterInput represents AgentTriageFilterInput data.
type AgentTriageFilterInput struct {
	ScopeID         string `json:"scope_id"`
	SourceType      string `json:"source_type"`
	ChannelID       string `json:"channel_id"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Keyword         string `json:"keyword"`
	From            string `json:"from"`
	To              string `json:"to"`
}

// AgentTriageItem represents AgentTriageItem data.
type AgentTriageItem struct {
	MessageID         string  `json:"message_id"`
	Question          string  `json:"question"`
	SourceType        string  `json:"source_type"`
	ScopeName         string  `json:"scope_name"`
	ScopeID           string  `json:"scope_id"`
	ChannelID         string  `json:"channel_id"`
	KnowledgeBaseID   string  `json:"knowledge_base_id"`
	KnowledgeBaseName string  `json:"knowledge_base_name"`
	Topic             string  `json:"topic"`
	Reason            string  `json:"reason"`
	Confidence        string  `json:"confidence,omitempty"`
	SuggestedKind     string  `json:"suggested_kind,omitempty"`
	SuggestedTitle    string  `json:"suggested_title,omitempty"`
	TargetIssueID     string  `json:"target_issue_id,omitempty"`
	TargetIssueTitle  string  `json:"target_issue_title,omitempty"`
	Similarity        float64 `json:"similarity,omitempty"`
}

// AgentTriagePreview represents AgentTriagePreview data.
type AgentTriagePreview struct {
	ActiveTotal    int               `json:"active_total"`
	AutoDismiss    []AgentTriageItem `json:"auto_dismiss"`
	AutoWatch      []AgentTriageItem `json:"auto_watch"`
	AutoLink       []AgentTriageItem `json:"auto_link"`
	CreateIssue    []AgentTriageItem `json:"create_issue"`
	UnreviewedIDs  []string          `json:"unreviewed_ids"`
	FailedIDs      []string          `json:"failed_ids"`
	ExistingTopics []string          `json:"existing_topics"`
}

// AgentTriageLinkInput represents AgentTriageLinkInput data.
type AgentTriageLinkInput struct {
	MessageID string `json:"message_id"`
	IssueID   string `json:"issue_id"`
}

// AgentTriageCreateIssueInput represents AgentTriageCreateIssueInput data.
type AgentTriageCreateIssueInput struct {
	MessageID       string `json:"message_id"`
	ScopeID         string `json:"scope_id"`
	ChannelID       string `json:"channel_id"`
	IsDirect        bool   `json:"is_direct"`
	Title           string `json:"title"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Kind            string `json:"kind"`
	Note            string `json:"note"`
	Topic           string `json:"topic"`
}

// AgentTriageApplyInput represents AgentTriageApplyInput data.
type AgentTriageApplyInput struct {
	DismissIDs       []string                      `json:"dismiss_ids"`
	WatchIDs         []string                      `json:"watch_ids"`
	ArchiveIDs       []string                      `json:"archive_ids"`
	Links            []AgentTriageLinkInput        `json:"links"`
	CreateIssues     []AgentTriageCreateIssueInput `json:"create_issues"`
	ClaimCreated     bool                          `json:"claim_created"`
	EnqueueReviewIDs []string                      `json:"enqueue_review_ids"`
	RunAINow         bool                          `json:"run_ai_now"`
}

// AgentTriageApplyResult represents AgentTriageApplyResult data.
type AgentTriageApplyResult struct {
	Dismissed      int  `json:"dismissed"`
	Watched        int  `json:"watched"`
	Archived       int  `json:"archived"`
	Linked         int  `json:"linked"`
	CreatedIssues  int  `json:"created_issues"`
	EnqueuedReview int  `json:"enqueued_review"`
	AIRunStarted   bool `json:"ai_run_started"`
	Skipped        int  `json:"skipped"`
}

// OperationalReport represents OperationalReport data.
type OperationalReport struct {
	Template string           `json:"template"`
	Metrics  map[string]int64 `json:"metrics"`
	Topics   []QualityBucket  `json:"topics"`
	Limited  bool             `json:"limited"`
	Analysis string           `json:"analysis"`
	Advice   []string         `json:"advice"`
	Previous map[string]int64 `json:"previous,omitempty"`
}

// Report represents Report data.
type Report struct {
	Counts      map[string]int64   `json:"counts"`
	Items       []Issue            `json:"items"`
	Total       int64              `json:"total"`
	Truncated   bool               `json:"truncated"`
	From        *time.Time         `json:"from"`
	To          *time.Time         `json:"to"`
	GeneratedAt time.Time          `json:"generated_at"`
	Scope       string             `json:"scope"`
	Notice      string             `json:"notice"`
	Operations  *OperationalReport `json:"operations,omitempty"`
}

// ReportArtifact contains generated data only, never a server filesystem path.
type ReportArtifact struct {
	Name        string `json:"name"`
	Content     string `json:"content"`
	ContentType string `json:"content_type"`
	SaveOnly    bool   `json:"save_only,omitempty"`
}

// ReportSink delivers a generated report through the current conversation.
type ReportSink func(context.Context, *ReportArtifact) error

// DeliveryTarget represents one Octo destination (a joined group/subarea,
// bound or unbound, or a verified friend DM) for multi-target report delivery.
type DeliveryTarget struct {
	Key          string `json:"key"`          // group:<group_id>[:<subarea_id>] | dm:<uid>
	Kind         string `json:"kind"`         // group | dm
	GroupID      string `json:"group_id"`     // populated for kind=group
	SubareaID    string `json:"subarea_id"`   // optional subarea
	UID          string `json:"uid"`          // populated for kind=dm
	Label        string `json:"label"`        // human display name
	ChannelKind  string `json:"channel_kind"` // 主群 | 子区 | 私聊
	BoundKBCount int    `json:"bound_kb_count"`
	Inherited    bool   `json:"inherited"`
}

// ReportSchedule represents ReportSchedule data.
type ReportSchedule struct {
	ID                  string           `json:"id" gorm:"primaryKey"`
	TenantID            uint64           `json:"-"`
	Name                string           `json:"name"`
	ChannelID           string           `json:"channel_id"`
	ScopeID             string           `json:"scope_id"`
	RecipientType       string           `json:"recipient_type"`
	RecipientUID        string           `json:"recipient_uid"`
	Weekday             int              `json:"weekday"`
	Hour                int              `json:"hour"`
	Minute              int              `json:"minute"`
	Timezone            string           `json:"timezone"`
	Format              string           `json:"format"`
	Enabled             bool             `json:"enabled"`
	CreatedBy           string           `json:"created_by"`
	NextRunAt           time.Time        `json:"next_run_at"`
	LastRunAt           *time.Time       `json:"last_run_at"`
	LastStatus          string           `json:"last_status"`
	LastError           string           `json:"last_error"`
	CreatedAt           time.Time        `json:"created_at"`
	UpdatedAt           time.Time        `json:"updated_at"`
	RunKey              string           `json:"-" gorm:"-"`
	Template            string           `json:"template"`
	Frequency           string           `json:"frequency"`
	Period              string           `json:"period"`
	Mode                string           `json:"mode"`
	Lookback            int              `json:"lookback"`
	IntervalDays        int              `json:"interval_days"`
	MonthDay            int              `json:"month_day"`
	Threshold           int              `json:"threshold"`
	MinimumUsers        int              `json:"minimum_users"`
	OnlyChanges         bool             `json:"only_changes"`
	Instruction         string           `json:"instruction"`
	Topic               string           `json:"topic"`
	QuietStart          int              `json:"quiet_start"`
	QuietEnd            int              `json:"quiet_end"`
	CooldownHours       int              `json:"cooldown_hours"`
	SenderChannelID     string           `json:"sender_channel_id"`
	DeliveryTargetsJSON string           `json:"-"`
	ScopeFilterJSON     string           `json:"scope_filter_json"`
	DeliveryTargets     []DeliveryTarget `json:"delivery_targets" gorm:"-"`
	Manual              bool             `json:"-" gorm:"-"`
}

// TableName returns the GORM database table name for ReportSchedule.
func (ReportSchedule) TableName() string { return "octo_report_schedules" }

// ValidationSource executes the ValidationSource operation on ReportSchedule.
func (s ReportSchedule) ValidationSource() ReportSchedule {
	if s.Mode == "generate" {
		s.RecipientType, s.RecipientUID = "source", ""
	}
	return s
}

// ReportRun represents ReportRun data.
type ReportRun struct {
	ID          string     `json:"id" gorm:"primaryKey"`
	TenantID    uint64     `json:"-"`
	ScheduleID  string     `json:"schedule_id"`
	DueAt       time.Time  `json:"due_at"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	FromAt      *time.Time `json:"from"`
	ToAt        *time.Time `json:"to"`
	Target      string     `json:"target"`
	Snapshot    string     `json:"-"`
	Fingerprint string     `json:"-"`
	Authority   string     `json:"-"`
	Revision    *time.Time `json:"-"`
	ErrorCode   string     `json:"error_code"`
	Summary     string     `json:"summary" gorm:"-"`
}

// TableName returns the GORM database table name for ReportRun.
func (ReportRun) TableName() string { return "octo_report_runs" }

// ReportTask represents ReportTask data.
type ReportTask struct {
	TenantID   uint64    `json:"tenant_id"`
	ScheduleID string    `json:"schedule_id"`
	DueAt      time.Time `json:"due_at"`
	Revision   time.Time `json:"revision"`
}

// ReportDates represents ReportDates data.
type ReportDates struct {
	From *time.Time `json:"from"`
	To   *time.Time `json:"to"`
}

// ReportRunDelivery records per-target delivery receipts and failure/uncertain
// isolation for a ReportRun so already-sent or uncertain targets are never resent.
type ReportRunDelivery struct {
	ID             string     `json:"id" gorm:"primaryKey"`
	TenantID       uint64     `json:"-"`
	RunID          string     `json:"run_id"`
	ScheduleID     string     `json:"schedule_id"`
	SenderChannel  string     `json:"sender_channel"`
	TargetKey      string     `json:"target_key"`
	TargetKind     string     `json:"target_kind"`
	TargetLabel    string     `json:"target_label"`
	Status         string     `json:"status"` // pending | sending | sent | failed | uncertain
	Receipt        string     `json:"receipt"`
	ErrorCode      string     `json:"error_code"`
	ErrorMessage   string     `json:"error_message"`
	IdempotencyKey string     `json:"-" gorm:"uniqueIndex"`
	AttemptCount   int        `json:"attempt_count"`
	SentAt         *time.Time `json:"sent_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// TableName returns the table that stores report run deliveries.
func (ReportRunDelivery) TableName() string { return "octo_report_run_deliveries" }

// BotDeliveryGroup is one group or subarea that the Bot can deliver reports to.
type BotDeliveryGroup struct {
	Key          string `json:"key"`
	GroupID      string `json:"group_id"`
	SubareaID    string `json:"subarea_id"`
	Kind         string `json:"kind"` // 主群 | 子区
	Label        string `json:"label"`
	BoundKBCount int    `json:"bound_kb_count"`
	Inherited    bool   `json:"inherited"`
}

// BotDMCandidate is a user the Bot can address through a direct message.
type BotDMCandidate struct {
	UID    string `json:"uid"`
	Name   string `json:"name"`
	Source string `json:"source"` // recent_dm | contact | creator
}

// BotDeliveryTargetsResponse lists the delivery targets available to a Bot: the
// groups it belongs to and the users it can message directly.
type BotDeliveryTargetsResponse struct {
	ChannelID    string             `json:"channel_id"`
	AccountID    string             `json:"account_id"`
	BotName      string             `json:"bot_name"`
	Groups       []BotDeliveryGroup `json:"groups"`
	DMCandidates []BotDMCandidate   `json:"dm_candidates"`
}

// BotFriendVerifyResult reports whether the Bot may message a user directly,
// and the reason when it may not.
type BotFriendVerifyResult struct {
	OK            bool     `json:"ok"`
	UID           string   `json:"uid"`
	Name          string   `json:"name"`
	IsCreator     bool     `json:"is_creator"`
	ReasonCode    string   `json:"reason_code,omitempty"`
	ReasonMessage string   `json:"reason_message,omitempty"`
	SuggestedBots []string `json:"suggested_bots,omitempty"`
}

// ReportRunViewV3 is the detailed view of a report run shown in the operations console.
type ReportRunViewV3 struct {
	ReportRun
	SenderChannelID string              `json:"sender_channel_id"`
	ScheduleName    string              `json:"schedule_name"`
	Template        string              `json:"template"`
	Deliveries      []ReportRunDelivery `json:"deliveries"`
}

// OperationalReportQualitySummary carries quality metrics and top topics into
// operational report generation without coupling reports/ to quality/.
type OperationalReportQualitySummary struct {
	Stats           QualityStatistics
	Repeated        int
	AttentionPeople int
	Limited         bool
	Previous        map[string]int64
}

// IsDirectQualityScope reports whether scopeID represents a direct-message scope.
func IsDirectQualityScope(scopeID string) bool {
	s := strings.TrimSpace(scopeID)
	return s == "" || strings.HasPrefix(s, "dm:")
}

// CanonicalQualityReviewScopeID normalizes DM scope IDs to "" for review rows.
func CanonicalQualityReviewScopeID(sourceType, scopeID string) string {
	if sourceType == "dm" || IsDirectQualityScope(scopeID) {
		return ""
	}
	return strings.TrimSpace(scopeID)
}
