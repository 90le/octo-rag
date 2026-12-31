// Package octobusiness contains the bounded knowledge-assistant operations shared
// by the native Octo channel and the authenticated WeKnora administration UI.
//
// This root package acts as a backward-compatible facade over the acyclic domain
// subpackages (shared, issues, quality, reports, delivery) and hosts cross-domain
// orchestrators.
package octobusiness

import (
	"context"

	"github.com/Tencent/WeKnora/internal/octobusiness/delivery"
	"github.com/Tencent/WeKnora/internal/octobusiness/issues"
	"github.com/Tencent/WeKnora/internal/octobusiness/reports"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// Re-exported constants.
const (
	ToolConfiguration      = shared.ToolConfiguration
	ToolContacts           = shared.ToolContacts
	ToolIssues             = shared.ToolIssues
	ToolKnowledgePreview   = shared.ToolKnowledgePreview
	ToolKnowledgeConfirm   = shared.ToolKnowledgeConfirm
	ToolKnowledgeDocuments = shared.ToolKnowledgeDocuments
	ToolReport             = shared.ToolReport

	ToolGroupKnowledgeOperations = shared.ToolGroupKnowledgeOperations
	IssueProposalAction          = shared.IssueProposalAction
	QualityTurnKey               = shared.QualityTurnKey
	TypeReportSend               = shared.TypeReportSend

	IMCurrentTurnGuidance = delivery.IMCurrentTurnGuidance
	DialogueGuidance      = delivery.DialogueGuidance
)

// Re-exported sentinel errors.
var (
	ErrDenied   = shared.ErrDenied
	ErrInvalid  = shared.ErrInvalid
	ErrConflict = shared.ErrConflict
	ErrClarify  = shared.ErrClarify
)

// Re-exported Go type aliases (preserving exact type identity across callers).
type (
	// Attachment aliases shared.Attachment.
	Attachment = shared.Attachment
	// BotDMCandidate aliases shared.BotDMCandidate.
	BotDMCandidate = shared.BotDMCandidate
	// BotDeliveryGroup aliases shared.BotDeliveryGroup.
	BotDeliveryGroup = shared.BotDeliveryGroup
	// BotDeliveryTargetsResponse aliases shared.BotDeliveryTargetsResponse.
	BotDeliveryTargetsResponse = shared.BotDeliveryTargetsResponse
	// BotFriendVerifyResult aliases shared.BotFriendVerifyResult.
	BotFriendVerifyResult = shared.BotFriendVerifyResult
	// Configuration aliases shared.Configuration.
	Configuration = shared.Configuration
	// Contact aliases shared.Contact.
	Contact = shared.Contact
	// DeliveryTarget aliases shared.DeliveryTarget.
	DeliveryTarget = shared.DeliveryTarget
	// Issue aliases shared.Issue.
	Issue = shared.Issue
	// IssueEvent aliases shared.IssueEvent.
	IssueEvent = shared.IssueEvent
	// IssueFilter aliases shared.IssueFilter.
	IssueFilter = shared.IssueFilter
	// IssueInput aliases shared.IssueInput.
	IssueInput = shared.IssueInput
	// IssuePage aliases shared.IssuePage.
	IssuePage = shared.IssuePage
	// IssueUpdate aliases shared.IssueUpdate.
	IssueUpdate = shared.IssueUpdate
	// KnowledgeTarget aliases shared.KnowledgeTarget.
	KnowledgeTarget = shared.KnowledgeTarget
	// ManagedDocument aliases shared.ManagedDocument.
	ManagedDocument = shared.ManagedDocument
	// ManagedDocumentPage aliases shared.ManagedDocumentPage.
	ManagedDocumentPage = shared.ManagedDocumentPage
	// ManagedDocumentQuery aliases shared.ManagedDocumentQuery.
	ManagedDocumentQuery = shared.ManagedDocumentQuery
	// ManagementExecutor aliases shared.ManagementExecutor.
	ManagementExecutor = shared.ManagementExecutor
	// ManagementInput aliases shared.ManagementInput.
	ManagementInput = shared.ManagementInput
	// ManualReplyTarget aliases shared.ManualReplyTarget.
	ManualReplyTarget = shared.ManualReplyTarget
	// Principal aliases shared.Principal.
	Principal = shared.Principal
	// Proposal aliases shared.Proposal.
	Proposal = shared.Proposal
	// QualitySource aliases shared.QualitySource.
	QualitySource = shared.QualitySource
	// QualityTurn aliases shared.QualityTurn.
	QualityTurn = shared.QualityTurn
	// Report aliases shared.Report.
	Report = shared.Report
	// ReportArtifact aliases shared.ReportArtifact.
	ReportArtifact = shared.ReportArtifact
	// ReportRun aliases shared.ReportRun.
	ReportRun = shared.ReportRun
	// ReportRunDelivery aliases shared.ReportRunDelivery.
	ReportRunDelivery = shared.ReportRunDelivery
	// ReportRunViewV3 aliases shared.ReportRunViewV3.
	ReportRunViewV3 = shared.ReportRunViewV3
	// ReportSchedule aliases shared.ReportSchedule.
	ReportSchedule = shared.ReportSchedule
	// ReportSink aliases shared.ReportSink.
	ReportSink = shared.ReportSink
	// RetrievalTrace aliases shared.RetrievalTrace.
	RetrievalTrace = shared.RetrievalTrace
	// SessionArtifact aliases shared.SessionArtifact.
	SessionArtifact = shared.SessionArtifact
	// SessionArtifactResult aliases shared.SessionArtifactResult.
	SessionArtifactResult = shared.SessionArtifactResult
	// OpenFileSource aliases shared.OpenFileSource.
	OpenFileSource = shared.OpenFileSource
	// SourceCitation aliases shared.SourceCitation.
	SourceCitation = shared.SourceCitation
	// SourceEvidenceCheck aliases shared.SourceEvidenceCheck.
	SourceEvidenceCheck = shared.SourceEvidenceCheck
	// TurnCarrier aliases shared.TurnCarrier.
	TurnCarrier = shared.TurnCarrier
)

// Principal & turn context helpers.

// WithPrincipal delegates to the underlying domain implementation.
func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return shared.WithPrincipal(ctx, principal)
}

// PrincipalFromContext delegates to the underlying domain implementation.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	return shared.PrincipalFromContext(ctx)
}

// ValidatedPrincipal refreshes the native authorization before an outbound
// integration uses scoped metadata such as citation links.
func ValidatedPrincipal(ctx context.Context) (Principal, error) {
	return shared.ValidatedPrincipal(ctx)
}

// WithReportAuthority delegates to the underlying domain implementation.
func WithReportAuthority(ctx context.Context, p Principal) context.Context {
	return shared.WithReportAuthority(ctx, p)
}

// ValidateReportAuthority delegates to the underlying domain implementation.
func ValidateReportAuthority(ctx context.Context) error {
	return shared.ValidateReportAuthority(ctx)
}

// WithReportSink delegates to the underlying domain implementation.
func WithReportSink(ctx context.Context, sink ReportSink) context.Context {
	return shared.WithReportSink(ctx, sink)
}

// Confirmation parses transport-origin message text, never model arguments.
func Confirmation(text string) (id string, cancel bool, ok bool) {
	return shared.Confirmation(text)
}

// Retrieval trace & evidence helpers.

// SourceCitations delegates to the underlying domain implementation.
func SourceCitations(ctx context.Context) []SourceCitation {
	return shared.SourceCitations(ctx)
}

// WithRetrievalTrace delegates to the underlying domain implementation.
func WithRetrievalTrace(ctx context.Context) context.Context {
	return shared.WithRetrievalTrace(ctx)
}

// EnsureRetrievalTrace delegates to the underlying domain implementation.
func EnsureRetrievalTrace(ctx context.Context) context.Context {
	return shared.EnsureRetrievalTrace(ctx)
}

// SetCitationRenderingEnabled delegates to the underlying domain implementation.
func SetCitationRenderingEnabled(ctx context.Context, enabled bool) {
	shared.SetCitationRenderingEnabled(ctx, enabled)
}

// CitationRenderingEnabled delegates to the underlying domain implementation.
func CitationRenderingEnabled(ctx context.Context) bool {
	return shared.CitationRenderingEnabled(ctx)
}

// TrackRetrieval delegates to the underlying domain implementation.
func TrackRetrieval(tool types.Tool) types.Tool {
	return delivery.TrackRetrieval(tool)
}

// RecordWikiEvidence delegates to the underlying domain implementation.
func RecordWikiEvidence(ctx context.Context, evidence []types.WikiReadEvidence) {
	shared.RecordWikiEvidence(ctx, evidence)
}

// RecordQualityTurn delegates to the underlying domain implementation.
func RecordQualityTurn(ctx context.Context, refs []*types.SearchResult, failed bool) {
	shared.RecordQualityTurn(ctx, refs, failed)
}

// RecordDocumentEvidence delegates to the underlying domain implementation.
func RecordDocumentEvidence(ctx context.Context, evidence []types.DocumentReadEvidence) {
	shared.RecordDocumentEvidence(ctx, evidence)
}

// EncodedQualityTurn delegates to the underlying domain implementation.
func EncodedQualityTurn(ctx context.Context) string {
	return shared.EncodedQualityTurn(ctx)
}

// VerifyIMSourceEvidence revalidates every source represented by the answer.
func VerifyIMSourceEvidence(ctx context.Context, db *gorm.DB, check SourceEvidenceCheck) error {
	return delivery.VerifyIMSourceEvidence(ctx, db, check)
}

// Report & file delivery helpers.

// ReportAccessError delegates to the underlying domain implementation.
func ReportAccessError(code string) error {
	return shared.ReportAccessError(code)
}

// ReportFile delegates to the underlying domain implementation.
func ReportFile(r *Report, format string) (*ReportArtifact, error) {
	return reports.ReportFile(r, format)
}

// ManualSourceDigest delegates to the underlying domain implementation.
func ManualSourceDigest(input, authority string) string {
	return issues.ManualSourceDigest(input, authority)
}

// RevalidateManagedDocumentResumeSource delegates to the underlying domain implementation.
func RevalidateManagedDocumentResumeSource(document *types.Knowledge, source types.ResumeSource) bool {
	return delivery.RevalidateManagedDocumentResumeSource(document, source)
}

// DeliveredTextFiles delegates to the underlying domain implementation.
func DeliveredTextFiles(ctx context.Context) ([]ReportArtifact, error) {
	return delivery.DeliveredTextFiles(ctx)
}

// ClearDeliveredTextFiles delegates to the underlying domain implementation.
func ClearDeliveredTextFiles(ctx context.Context) {
	delivery.ClearDeliveredTextFiles(ctx)
}

// WithFileDeliverySink delegates to the underlying domain implementation.
func WithFileDeliverySink(ctx context.Context, sink ReportSink, validate func(context.Context) error) context.Context {
	return delivery.WithFileDeliverySink(ctx, sink, validate)
}

// HasDeliveredFile delegates to the underlying domain implementation.
func HasDeliveredFile(ctx context.Context) bool {
	return delivery.HasDeliveredFile(ctx)
}

// HasFileDeliverySink delegates to the underlying domain implementation.
func HasFileDeliverySink(ctx context.Context) bool {
	return delivery.HasFileDeliverySink(ctx)
}

// ValidateFileDeliveryAuthority delegates to the underlying domain implementation.
func ValidateFileDeliveryAuthority(ctx context.Context) error {
	return delivery.ValidateFileDeliveryAuthority(ctx)
}

// WithFileDeliveryExtraCheck delegates to the underlying domain implementation.
func WithFileDeliveryExtraCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return delivery.WithFileDeliveryExtraCheck(ctx, check)
}

// WithKnowledgeOriginalAuthority delegates to the underlying domain implementation.
func WithKnowledgeOriginalAuthority(ctx context.Context) (context.Context, error) {
	return delivery.WithKnowledgeOriginalAuthority(ctx)
}

// WithCurrentFileDeliveryAuthority delegates to the underlying domain implementation.
func WithCurrentFileDeliveryAuthority(ctx context.Context, general bool) (context.Context, error) {
	return delivery.WithCurrentFileDeliveryAuthority(ctx, general)
}

// NewLegacyMarkdownFileTool delegates to the underlying domain implementation.
func NewLegacyMarkdownFileTool() types.Tool {
	return delivery.NewLegacyMarkdownFileTool()
}

// NewFileDeliveryTool delegates to the underlying domain implementation.
func NewFileDeliveryTool() types.Tool {
	return delivery.NewFileDeliveryTool()
}

// Pure file-delivery intent helpers delegated to internal/types.

// ExplicitlyProhibitsFileDelivery delegates to the underlying domain implementation.
func ExplicitlyProhibitsFileDelivery(text string) bool {
	return types.ExplicitlyProhibitsFileDelivery(text)
}

// WantsFileDelivery delegates to the underlying domain implementation.
func WantsFileDelivery(text string) bool {
	return types.WantsFileDelivery(text)
}

// WantsFileSaveOnly delegates to the underlying domain implementation.
func WantsFileSaveOnly(text string) bool {
	return types.WantsFileSaveOnly(text)
}

// WantsExplicitFileSend delegates to the underlying domain implementation.
func WantsExplicitFileSend(text string) bool {
	return types.WantsExplicitFileSend(text)
}

// HasNamedArtifact delegates to the underlying domain implementation.
func HasNamedArtifact(text string) bool {
	return types.HasNamedArtifact(text)
}

// WantsAllFiles delegates to the underlying domain implementation.
func WantsAllFiles(text string) bool {
	return types.WantsAllFiles(text)
}

// IsOpenEndedMultiFileRequest delegates to the underlying domain implementation.
func IsOpenEndedMultiFileRequest(text string) bool {
	return types.IsOpenEndedMultiFileRequest(text)
}

// MatchesRequestedArtifactType delegates to the underlying domain implementation.
func MatchesRequestedArtifactType(text, name string) bool {
	return types.MatchesRequestedArtifactType(text, name)
}

// MentionsArtifactName delegates to the underlying domain implementation.
func MentionsArtifactName(text, name string) bool {
	return types.MentionsArtifactName(text, name)
}

// Session artifacts helpers.

// WithSessionArtifacts delegates to the underlying domain implementation.
func WithSessionArtifacts(ctx context.Context, access func(context.Context, string) (SessionArtifactResult, error)) context.Context {
	return delivery.WithSessionArtifacts(ctx, access)
}

// WithSessionArtifactsTurn delegates to the underlying domain implementation.
func WithSessionArtifactsTurn(
	ctx context.Context,
	access func(context.Context, string) (SessionArtifactResult, error),
	canList bool,
) context.Context {
	return delivery.WithSessionArtifactsTurn(ctx, access, canList)
}

// ValidateSessionArtifactsAccess delegates to the underlying domain implementation.
func ValidateSessionArtifactsAccess(ctx context.Context) error {
	return delivery.ValidateSessionArtifactsAccess(ctx)
}

// SessionArtifactTools delegates to the underlying domain implementation.
func SessionArtifactTools(ctx context.Context) []types.Tool {
	return delivery.SessionArtifactTools(ctx)
}

// RunSessionArtifactTools delegates to the underlying domain implementation.
func RunSessionArtifactTools(ctx context.Context) (SessionArtifactResult, error) {
	return delivery.RunSessionArtifactTools(ctx)
}

// HasHistoricalPreviewCommand identifies the Octo action snapshot that must
// stay on the client.
func HasHistoricalPreviewCommand(text string) bool {
	return delivery.HasHistoricalPreviewCommand(text)
}
