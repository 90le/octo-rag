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
	Attachment                 = shared.Attachment
	BotDMCandidate             = shared.BotDMCandidate
	BotDeliveryGroup           = shared.BotDeliveryGroup
	BotDeliveryTargetsResponse = shared.BotDeliveryTargetsResponse
	BotFriendVerifyResult      = shared.BotFriendVerifyResult
	Configuration              = shared.Configuration
	Contact                    = shared.Contact
	DeliveryTarget             = shared.DeliveryTarget
	Issue                      = shared.Issue
	IssueEvent                 = shared.IssueEvent
	IssueFilter                = shared.IssueFilter
	IssueInput                 = shared.IssueInput
	IssuePage                  = shared.IssuePage
	IssueUpdate                = shared.IssueUpdate
	KnowledgeTarget            = shared.KnowledgeTarget
	ManagedDocument            = shared.ManagedDocument
	ManagedDocumentPage        = shared.ManagedDocumentPage
	ManagedDocumentQuery       = shared.ManagedDocumentQuery
	ManagementExecutor         = shared.ManagementExecutor
	ManagementInput            = shared.ManagementInput
	ManualReplyTarget          = shared.ManualReplyTarget
	Principal                  = shared.Principal
	Proposal                   = shared.Proposal
	QualitySource              = shared.QualitySource
	QualityTurn                = shared.QualityTurn
	Report                     = shared.Report
	ReportArtifact             = shared.ReportArtifact
	ReportRun                  = shared.ReportRun
	ReportRunDelivery          = shared.ReportRunDelivery
	ReportRunViewV3            = shared.ReportRunViewV3
	ReportSchedule             = shared.ReportSchedule
	ReportSink                 = shared.ReportSink
	RetrievalTrace             = shared.RetrievalTrace
	SessionArtifact            = shared.SessionArtifact
	SessionArtifactResult      = shared.SessionArtifactResult
	SourceCitation             = shared.SourceCitation
	SourceEvidenceCheck        = shared.SourceEvidenceCheck
	TurnCarrier                = shared.TurnCarrier
)

// Principal & turn context helpers.
func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return shared.WithPrincipal(ctx, principal)
}

func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	return shared.PrincipalFromContext(ctx)
}

// ValidatedPrincipal refreshes the native authorization before an outbound
// integration uses scoped metadata such as citation links.
func ValidatedPrincipal(ctx context.Context) (Principal, error) {
	return shared.ValidatedPrincipal(ctx)
}

func WithReportAuthority(ctx context.Context, p Principal) context.Context {
	return shared.WithReportAuthority(ctx, p)
}

func ValidateReportAuthority(ctx context.Context) error {
	return shared.ValidateReportAuthority(ctx)
}

func WithReportSink(ctx context.Context, sink ReportSink) context.Context {
	return shared.WithReportSink(ctx, sink)
}

// Confirmation parses transport-origin message text, never model arguments.
func Confirmation(text string) (id string, cancel bool, ok bool) {
	return shared.Confirmation(text)
}

// Retrieval trace & evidence helpers.
func SourceCitations(ctx context.Context) []SourceCitation {
	return shared.SourceCitations(ctx)
}

func WithRetrievalTrace(ctx context.Context) context.Context {
	return shared.WithRetrievalTrace(ctx)
}

func EnsureRetrievalTrace(ctx context.Context) context.Context {
	return shared.EnsureRetrievalTrace(ctx)
}

func SetCitationRenderingEnabled(ctx context.Context, enabled bool) {
	shared.SetCitationRenderingEnabled(ctx, enabled)
}

func CitationRenderingEnabled(ctx context.Context) bool {
	return shared.CitationRenderingEnabled(ctx)
}

func TrackRetrieval(tool types.Tool) types.Tool {
	return delivery.TrackRetrieval(tool)
}

func RecordWikiEvidence(ctx context.Context, evidence []types.WikiReadEvidence) {
	shared.RecordWikiEvidence(ctx, evidence)
}

func RecordQualityTurn(ctx context.Context, refs []*types.SearchResult, failed bool) {
	shared.RecordQualityTurn(ctx, refs, failed)
}

func RecordDocumentEvidence(ctx context.Context, evidence []types.DocumentReadEvidence) {
	shared.RecordDocumentEvidence(ctx, evidence)
}

func EncodedQualityTurn(ctx context.Context) string {
	return shared.EncodedQualityTurn(ctx)
}

// VerifyIMSourceEvidence revalidates every source represented by the answer.
func VerifyIMSourceEvidence(ctx context.Context, db *gorm.DB, check SourceEvidenceCheck) error {
	return delivery.VerifyIMSourceEvidence(ctx, db, check)
}

// Report & file delivery helpers.
func ReportAccessError(code string) error {
	return shared.ReportAccessError(code)
}

func ReportFile(r *Report, format string) (*ReportArtifact, error) {
	return reports.ReportFile(r, format)
}

func ManualSourceDigest(input, authority string) string {
	return issues.ManualSourceDigest(input, authority)
}

func RevalidateManagedDocumentResumeSource(document *types.Knowledge, source types.ResumeSource) bool {
	return delivery.RevalidateManagedDocumentResumeSource(document, source)
}

func DeliveredTextFiles(ctx context.Context) ([]ReportArtifact, error) {
	return delivery.DeliveredTextFiles(ctx)
}

func ClearDeliveredTextFiles(ctx context.Context) {
	delivery.ClearDeliveredTextFiles(ctx)
}

func WithFileDeliverySink(ctx context.Context, sink ReportSink, validate func(context.Context) error) context.Context {
	return delivery.WithFileDeliverySink(ctx, sink, validate)
}

func HasDeliveredFile(ctx context.Context) bool {
	return delivery.HasDeliveredFile(ctx)
}

func HasFileDeliverySink(ctx context.Context) bool {
	return delivery.HasFileDeliverySink(ctx)
}

func ValidateFileDeliveryAuthority(ctx context.Context) error {
	return delivery.ValidateFileDeliveryAuthority(ctx)
}

func WithFileDeliveryExtraCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return delivery.WithFileDeliveryExtraCheck(ctx, check)
}

func WithKnowledgeOriginalAuthority(ctx context.Context) (context.Context, error) {
	return delivery.WithKnowledgeOriginalAuthority(ctx)
}

func WithCurrentFileDeliveryAuthority(ctx context.Context, general bool) (context.Context, error) {
	return delivery.WithCurrentFileDeliveryAuthority(ctx, general)
}

func NewLegacyMarkdownFileTool() types.Tool {
	return delivery.NewLegacyMarkdownFileTool()
}

func NewFileDeliveryTool() types.Tool {
	return delivery.NewFileDeliveryTool()
}

// Pure file-delivery intent helpers delegated to internal/types.
func ExplicitlyProhibitsFileDelivery(text string) bool {
	return types.ExplicitlyProhibitsFileDelivery(text)
}

func WantsFileDelivery(text string) bool {
	return types.WantsFileDelivery(text)
}

func WantsFileSaveOnly(text string) bool {
	return types.WantsFileSaveOnly(text)
}

func WantsExplicitFileSend(text string) bool {
	return types.WantsExplicitFileSend(text)
}

func HasNamedArtifact(text string) bool {
	return types.HasNamedArtifact(text)
}

func WantsAllFiles(text string) bool {
	return types.WantsAllFiles(text)
}

func IsOpenEndedMultiFileRequest(text string) bool {
	return types.IsOpenEndedMultiFileRequest(text)
}

func MatchesRequestedArtifactType(text, name string) bool {
	return types.MatchesRequestedArtifactType(text, name)
}

func MentionsArtifactName(text, name string) bool {
	return types.MentionsArtifactName(text, name)
}

// Session artifacts helpers.
func WithSessionArtifacts(ctx context.Context, access func(context.Context, string) (SessionArtifactResult, error)) context.Context {
	return delivery.WithSessionArtifacts(ctx, access)
}

func WithSessionArtifactsTurn(
	ctx context.Context,
	access func(context.Context, string) (SessionArtifactResult, error),
	canList bool,
) context.Context {
	return delivery.WithSessionArtifactsTurn(ctx, access, canList)
}

func ValidateSessionArtifactsAccess(ctx context.Context) error {
	return delivery.ValidateSessionArtifactsAccess(ctx)
}

func SessionArtifactTools(ctx context.Context) []types.Tool {
	return delivery.SessionArtifactTools(ctx)
}

func RunSessionArtifactTools(ctx context.Context) (SessionArtifactResult, error) {
	return delivery.RunSessionArtifactTools(ctx)
}

// HasHistoricalPreviewCommand identifies the Octo action snapshot that must
// stay on the client.
func HasHistoricalPreviewCommand(text string) bool {
	return delivery.HasHistoricalPreviewCommand(text)
}
