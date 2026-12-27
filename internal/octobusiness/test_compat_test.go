package octobusiness

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/delivery"
	"github.com/Tencent/WeKnora/internal/octobusiness/quality"
	"github.com/Tencent/WeKnora/internal/octobusiness/reports"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

const (
	managedDocumentContentLimit = delivery.ManagedDocumentContentLimit
	reportTaskTimeout           = shared.ReportTaskTimeout
	reportRecoveryGrace         = shared.ReportRecoveryGrace
	qualityTurnMaxBytes         = shared.QualityTurnMaxBytes
	qualityTurnMaxSources       = shared.QualityTurnMaxSources
)

var (
	errReplySource        = shared.ErrReplySource
	errRemediationChanged = shared.ErrRemediationChanged
	errRetestUnavailable  = shared.ErrRetestUnavailable
	errRetestIncomplete   = shared.ErrRetestIncomplete
	errQualityAnalysis    = shared.ErrQualityAnalysis
)

type (
	issueProposalPayload        = shared.IssueProposalPayload
	convertQualityInput         = shared.ConvertQualityInput
	qualityPage                 = shared.QualityPage
	remediationInput            = shared.RemediationInput
	remediationView             = shared.RemediationView
	remediationRecord           = shared.RemediationRecord
	remediationPlan             = shared.RemediationPlan
	repairSource                = shared.RepairSource
	issueRetest                 = shared.IssueRetest
	retestReview                = shared.RetestReview
	retestRecord                = shared.RetestRecord
	manualReply                 = shared.ManualReply
	qualityReview               = shared.QualityReview
	qualityReviewView           = shared.QualityReviewView
	qualitySettings             = shared.QualitySettings
	qualityAttempt              = shared.QualityAttempt
	qualityFilter               = shared.QualityFilter
	qualityFilterV3             = shared.QualityFilterV3
	qualityScope                = shared.QualityScope
	qualityRow                  = shared.QualityRow
	qualityBatchInput           = shared.QualityBatchInput
	qualityAnalysisInput        = shared.QualityAnalysisInput
	qualityConfirmation         = quality.QualityConfirmation
	qualityFinding              = shared.QualityFinding
	qualityExcerpt              = shared.QualityExcerpt
	qualityQuote                = shared.QualityQuote
	qualityLibrary              = shared.QualityLibrary
	qualityStatistics           = shared.QualityStatistics
	qualityModelResolver        = shared.QualityModelResolver
	qualityInbox                = quality.QualityInboxRow
	operationalReport           = shared.OperationalReport
	issueBatchInput             = shared.IssueBatchInput
	issueBatchTarget            = shared.IssueBatchTarget
	consoleIssueInput           = shared.ConsoleIssueInput
	agentTriageFilterInput      = shared.AgentTriageFilterInput
	agentTriageApplyInput       = shared.AgentTriageApplyInput
	agentTriageLinkInput        = shared.AgentTriageLinkInput
	agentTriageCreateIssueInput = shared.AgentTriageCreateIssueInput
	issueEvidence               = shared.IssueEvidence
	reportTask                  = shared.ReportTask
)

var (
	retrievalTraceFromContext          = shared.RetrievalTraceFromContext
	retrievalReady                     = shared.RetrievalReady
	currentPrincipal                   = shared.CurrentPrincipal
	managedDocumentView                = delivery.ManagedDocumentView
	managedDocumentState               = delivery.ManagedDocumentState
	explicitlyRequestsFile             = types.ExplicitlyRequestsFile
	octoChannelAccountID               = shared.OctoChannelAccountID
	qualityWorkerContext               = quality.QualityWorkerContext
	qualityDefaults                    = quality.QualityDefaults
	nextReportTime                     = reports.NextReportTime
	reportWindow                       = reports.ReportWindow
	nextWeekly                         = reports.NextWeekly
	qualityStats                       = quality.QualityStats
	qualityMatches                     = quality.QualityMatches
	qualityQuestionKey                 = quality.QualityQuestionKey
	validQualityFinding                = quality.ValidQualityFinding
	normalizeQualityFinding            = quality.NormalizeQualityFinding
	suggestedIssueKind                 = quality.SuggestedIssueKind
	qualityIssueKey                    = shared.QualityIssueKey
	digest                             = shared.Digest
	fmtTenant                          = shared.FmtTenant
	projectInterruptedReportDeliveries = reports.ProjectInterruptedReportDeliveries
	defaultKnowledgeTarget             = shared.DefaultKnowledgeTarget
	createReviewedIssue                = func(
		ctx context.Context, s *Service, p Principal, scope *qualityScope, proposal Proposal,
		input qualityConfirmation, finding qualityFinding, source qualityRow,
	) (*Issue, error) {
		return quality.CreateReviewedIssue(ctx, s.db, p, scope, proposal, input, finding, source)
	}
	guardQualityGap = quality.GuardQualityGap
	assessQuality   = func(
		ctx context.Context, models qualityModelResolver, modelID string, excerpts []qualityExcerpt,
	) (qualityFinding, error) {
		return quality.AssessQualityWithTopics(ctx, models, modelID, excerpts, nil)
	}
)

func (s *Service) checkKB(ctx context.Context, p Principal, id string, write bool) (*types.KnowledgeBase, error) {
	s.ensureInit()
	return s.base.CheckKB(ctx, p, id, write)
}

func (s *Service) manualReplyTarget(ctx context.Context, issue *Issue, target string) (ManualReplyTarget, *shared.EvidenceMessage, error) {
	s.ensureInit()
	return s.issuesSvc.ManualReplyTarget(ctx, issue, target)
}

func (s *Service) pendingQualityReviews(ctx context.Context, now time.Time, tenant uint64) ([]qualityReview, error) {
	s.ensureInit()
	return s.qualitySvc.PendingQualityReviews(ctx, now, tenant)
}

func (s *Service) scheduleQualityCandidates(ctx context.Context, setting qualitySettings, now time.Time) error {
	s.ensureInit()
	return s.qualitySvc.ScheduleQualityCandidates(ctx, setting, now)
}

func (s *Service) fallbackBotDeliveryTargets(ctx context.Context, tenant uint64, channelID string) (*BotDeliveryTargetsResponse, error) {
	s.ensureInit()
	return s.reportsSvc.FallbackBotDeliveryTargets(ctx, tenant, channelID)
}

func (s *Service) discoverQualityReviews(ctx context.Context, now time.Time, schedule func(context.Context, qualitySettings, time.Time) error) error {
	s.ensureInit()
	return s.qualitySvc.DiscoverQualityReviews(ctx, now, schedule)
}

func (s *Service) runQualityReviews(ctx context.Context, models qualityModelResolver) error {
	s.ensureInit()
	return s.qualitySvc.RunQualityReviews(ctx, models)
}

func (s *Service) runQualityReviewsForTenant(ctx context.Context, tenant uint64, models qualityModelResolver) error {
	s.ensureInit()
	return s.qualitySvc.RunQualityReviewsForTenant(ctx, tenant, models)
}

func (s *Service) reportShouldSkip(ctx context.Context, plan ReportSchedule, report *Report, run ReportRun) (string, error) {
	s.ensureInit()
	return s.reportsSvc.ReportShouldSkip(ctx, plan, report, run)
}

func (s *Service) batchIssues(ctx context.Context, in issueBatchInput) ([]shared.OperationResult, error) {
	s.ensureInit()
	return s.issuesSvc.BatchIssues(ctx, in)
}

func (s *Service) queryQualityV3(ctx context.Context, scopeID string, f qualityFilterV3) (*qualityPage, error) {
	s.ensureInit()
	return s.qualitySvc.QueryQualityV3(ctx, scopeID, f)
}

func (s *Service) retryFailedQualityReviews(ctx context.Context, scopeID, messageID string) (int64, error) {
	s.ensureInit()
	return s.qualitySvc.RetryFailedQualityReviews(ctx, scopeID, messageID)
}

func (s *Service) remediation(ctx context.Context, issue *Issue) (*remediationView, error) {
	s.ensureInit()
	return s.issuesSvc.Remediation(ctx, issue)
}

func (s *Service) saveRemediation(ctx context.Context, p Principal, issue *Issue, in remediationInput) error {
	s.ensureInit()
	return s.issuesSvc.SaveRemediation(ctx, p, issue, in)
}

func (s *Service) setRemediationMode(ctx context.Context, p Principal, issue *Issue, mode, reason string) error {
	s.ensureInit()
	return s.issuesSvc.SetRemediationMode(ctx, p, issue, mode, reason)
}

func (s *Service) deliverMultiTargetRun(ctx context.Context, p Principal, runID, onlyDeliveryID string) (*ReportRunViewV3, error) {
	s.ensureInit()
	return s.reportsSvc.DeliverMultiTargetRun(ctx, p, runID, onlyDeliveryID)
}

func (s *Service) qualityBatch(ctx context.Context, in qualityBatchInput) ([]shared.OperationResult, error) {
	s.ensureInit()
	return s.qualitySvc.QualityBatch(ctx, in)
}

func (s *Service) createConsoleIssue(ctx context.Context, in consoleIssueInput) (*Issue, error) {
	s.ensureInit()
	return s.issuesSvc.CreateConsoleIssue(ctx, in)
}

func (s *Service) claimIssueCoordinator(ctx context.Context, p Principal, issue *Issue) error {
	s.ensureInit()
	return s.issuesSvc.ClaimIssueCoordinator(ctx, p, issue)
}

func (s *Service) resolveUncertainReply(ctx context.Context, issueID, replyID, resolution, note string) (*manualReply, error) {
	s.ensureInit()
	return s.issuesSvc.ResolveUncertainReply(ctx, issueID, replyID, resolution, note)
}

func (s *Service) resolveUncertainReportDelivery(ctx context.Context, p Principal, runID, deliveryID, resolution, note string) (*ReportRunViewV3, error) {
	s.ensureInit()
	return s.reportsSvc.ResolveUncertainReportDelivery(ctx, p, runID, deliveryID, resolution, note)
}

func (s *Service) deleteTrashedIssue(ctx context.Context, id string) error {
	s.ensureInit()
	return s.issuesSvc.DeleteTrashedIssue(ctx, id)
}

func (s *Service) writeQualitySettings(ctx context.Context, models qualityModelResolver, settings qualitySettings) (qualitySettings, error) {
	s.ensureInit()
	return s.qualitySvc.WriteQualitySettings(ctx, models, settings)
}

func (s *Service) beginIssueRetest(ctx context.Context, p Principal, issue *Issue, questionID string, now time.Time, run *retestRecord) (*retestRecord, error) {
	s.ensureInit()
	return s.issuesSvc.BeginIssueRetest(ctx, p, issue, questionID, now, run)
}

func (s *Service) reviewIssueRetest(ctx context.Context, p Principal, issue *Issue, id string, input retestReview) (*retestRecord, error) {
	s.ensureInit()
	return s.issuesSvc.ReviewIssueRetest(ctx, p, issue, id, input)
}

func (s *Service) finishIssueRetest(ctx context.Context, issue *Issue, run *retestRecord, result *issueRetest, runErr error) error {
	s.ensureInit()
	return s.issuesSvc.FinishIssueRetest(ctx, issue, run, result, runErr)
}

func (s *Service) requireVerifiedRepair(ctx context.Context, issue *Issue) error {
	s.ensureInit()
	return s.issuesSvc.RequireVerifiedRepair(ctx, issue)
}

func (s *Service) validateRunVersion(ctx context.Context, issue *Issue, run *retestRecord) error {
	s.ensureInit()
	return s.issuesSvc.ValidateRunVersion(ctx, issue, run)
}

func (s *Service) recoverInterruptedReports(ctx context.Context, now time.Time) error {
	s.ensureInit()
	return s.reportsSvc.RecoverInterruptedReports(ctx, now)
}

func (s *Service) recoverReportDelivery(ctx context.Context, p Principal, run *ReportRun, d ReportRunDelivery, cutoff time.Time) ([]ReportRunDelivery, error) {
	s.ensureInit()
	return s.reportsSvc.RecoverReportDelivery(ctx, p, run, d, cutoff)
}

func (s *Service) saveReportDelivery(ctx context.Context, p Principal, run *ReportRun, d ReportRunDelivery, previous string, attempt int, staleAt *time.Time) ([]ReportRunDelivery, error) {
	s.ensureInit()
	return s.reportsSvc.SaveReportDelivery(ctx, p, run, d, previous, attempt, staleAt)
}

func (s *Service) addReportRetests(ctx context.Context, issueIDs *gorm.DB, tenant uint64, from, to time.Time, metrics map[string]int64) error {
	s.ensureInit()
	return s.base.AddReportRetests(ctx, issueIDs, tenant, from, to, metrics)
}

func (s *Service) analyzeQuality(ctx context.Context, models qualityModelResolver, input qualityAnalysisInput) (*shared.QualityDraft, error) {
	s.ensureInit()
	return s.qualitySvc.AnalyzeQuality(ctx, models, input)
}

func (s *Service) confirmQuality(ctx context.Context, id string, input qualityConfirmation) (*Issue, error) {
	s.ensureInit()
	return s.qualitySvc.ConfirmQuality(ctx, id, input)
}

func (s *Service) qualityScope(ctx context.Context, scopeID string) (*qualityScope, error) {
	s.ensureInit()
	return s.qualitySvc.QualityScope(ctx, scopeID)
}

func (s *Service) markUnavailableQualitySources(ctx context.Context, tenant uint64, rows []qualityRow) error {
	s.ensureInit()
	return s.qualitySvc.MarkUnavailableQualitySources(ctx, tenant, rows)
}

func (s *Service) readQualitySettings(ctx context.Context, tenant uint64) (qualitySettings, error) {
	s.ensureInit()
	return s.qualitySvc.ReadQualitySettings(ctx, tenant)
}

func (s *Service) prepareRun(ctx context.Context, issue *Issue, original, scenario string, revision int) (*retestRecord, error) {
	s.ensureInit()
	return s.issuesSvc.PrepareRun(ctx, issue, original, scenario, revision)
}

func (s *Service) issueQuery(ctx context.Context, p Principal, f IssueFilter) *gorm.DB {
	s.ensureInit()
	return s.base.IssueQuery(ctx, p, f)
}
