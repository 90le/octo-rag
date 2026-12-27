package octobusiness

import (
	"context"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/delivery"
	"github.com/Tencent/WeKnora/internal/octobusiness/issues"
	"github.com/Tencent/WeKnora/internal/octobusiness/quality"
	"github.com/Tencent/WeKnora/internal/octobusiness/reports"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"gorm.io/gorm"
)

type Service struct {
	db        *gorm.DB
	kb        interfaces.KnowledgeBaseService
	knowledge interfaces.KnowledgeService
	// Management validates and executes additional native operations (e.g. KB
	// creation/bindings). It must authorize on both preview and confirmation.
	Management          ManagementExecutor
	ReportPrincipal     func(context.Context, ReportSchedule) (context.Context, error)
	ReportDelivery      func(context.Context, ReportSchedule, *Report, *ReportArtifact) error
	BotDeliveryTargets  func(context.Context, uint64, string) (*BotDeliveryTargetsResponse, error)
	BotVerifyFriend     func(context.Context, uint64, string, string) (*BotFriendVerifyResult, error)
	MultiTargetDelivery func(context.Context, uint64, string,
		DeliveryTarget, string, *Report, *ReportArtifact) (string, error)
	ResolveOctoUserNames     func(context.Context, uint64, string, []string) map[string]string
	FindOctoUIDsByNickname   func(uint64, string) []string
	ManualReplyDelivery      func(context.Context, ManualReplyTarget, string, string) (string, error)
	ManualReplyRecipientName func(context.Context, ManualReplyTarget) (string, error)

	initOnce    sync.Once
	base        *shared.Base
	issuesSvc   *issues.Service
	qualitySvc  *quality.Service
	reportsSvc  *reports.Service
	deliverySvc *delivery.Service
}

func NewService(db *gorm.DB, kb interfaces.KnowledgeBaseService, knowledge interfaces.KnowledgeService) *Service {
	s := &Service{db: db, kb: kb, knowledge: knowledge}
	s.ensureInit()
	return s
}

func (s *Service) callbacksSnapshot() shared.Callbacks {
	return shared.Callbacks{
		KB:                       s.kb,
		Knowledge:                s.knowledge,
		Management:               s.Management,
		ReportPrincipal:          s.ReportPrincipal,
		ReportDelivery:           s.ReportDelivery,
		BotDeliveryTargets:       s.BotDeliveryTargets,
		BotVerifyFriend:          s.BotVerifyFriend,
		MultiTargetDelivery:      s.MultiTargetDelivery,
		ResolveOctoUserNames:     s.ResolveOctoUserNames,
		FindOctoUIDsByNickname:   s.FindOctoUIDsByNickname,
		ManualReplyDelivery:      s.ManualReplyDelivery,
		ManualReplyRecipientName: s.ManualReplyRecipientName,
	}
}

func (s *Service) ensureInit() {
	s.initOnce.Do(func() {
		s.base = shared.NewBase(s.db, s.kb, s.knowledge, s.callbacksSnapshot)
		s.issuesSvc = issues.NewService(s.base)
		s.issuesSvc.PurgeIssue = purgeTrashedIssueTx
		s.qualitySvc = quality.NewService(s.base)
		s.reportsSvc = reports.NewService(s.base)
		s.reportsSvc.SummarizeQuality = s.qualitySvc.SummarizeForOperationsReport
		s.reportsSvc.RunQualityReviews = s.qualitySvc.RunQualityReviews
		s.reportsSvc.LoadQualityOverview = s.qualitySvc.LoadOverviewForRichReport
		s.deliverySvc = delivery.NewService(s.base)
		s.deliverySvc.ConfirmIssue = s.issuesSvc.ConfirmIssue
	})
}

func (s *Service) Contacts(ctx context.Context, kb string) ([]Contact, error) {
	s.ensureInit()
	return s.issuesSvc.Contacts(ctx, kb)
}

func (s *Service) PutContact(ctx context.Context, input Contact) (*Contact, error) {
	s.ensureInit()
	return s.issuesSvc.PutContact(ctx, input)
}

func (s *Service) DeleteContact(ctx context.Context, id string) error {
	s.ensureInit()
	return s.issuesSvc.DeleteContact(ctx, id)
}

func (s *Service) CreateIssue(ctx context.Context, in IssueInput) (*Issue, error) {
	s.ensureInit()
	return s.issuesSvc.CreateIssue(ctx, in)
}

func (s *Service) ListIssues(ctx context.Context, f IssueFilter) (*IssuePage, error) {
	s.ensureInit()
	return s.issuesSvc.ListIssues(ctx, f)
}

func (s *Service) GetIssue(ctx context.Context, id string) (*Issue, []IssueEvent, error) {
	s.ensureInit()
	return s.issuesSvc.GetIssue(ctx, id)
}

func (s *Service) UpdateIssue(ctx context.Context, id string, in IssueUpdate) (*Issue, error) {
	s.ensureInit()
	return s.issuesSvc.UpdateIssue(ctx, id, in)
}

func (s *Service) ProposeIssue(ctx context.Context, in IssueInput) (*Proposal, error) {
	s.ensureInit()
	return s.issuesSvc.ProposeIssue(ctx, in)
}

// Configuration exposes only current conversation targets, including delegated
// assets that are no longer bound for retrieval.
func (s *Service) Configuration(ctx context.Context) (*Configuration, error) {
	s.ensureInit()
	return s.deliverySvc.Configuration(ctx)
}

func (s *Service) Documents(ctx context.Context, in ManagedDocumentQuery) (any, error) {
	s.ensureInit()
	return s.deliverySvc.Documents(ctx, in)
}

// ValidateResumeSource re-runs the exact authorized management read and checks
// that the returned document view has not changed.
func (s *Service) ValidateResumeSource(ctx context.Context, source types.ResumeSource) bool {
	if s == nil {
		return false
	}
	s.ensureInit()
	return s.deliverySvc.ValidateResumeSource(ctx, source)
}

func (s *Service) Propose(ctx context.Context, in ManagementInput) (*Proposal, error) {
	s.ensureInit()
	return s.deliverySvc.Propose(ctx, in)
}

func (s *Service) Confirm(ctx context.Context, id string, cancel bool) (*Proposal, error) {
	s.ensureInit()
	return s.deliverySvc.Confirm(ctx, id, cancel)
}

func (s *Service) Report(ctx context.Context, f IssueFilter) (*Report, error) {
	s.ensureInit()
	return s.reportsSvc.Report(ctx, f)
}

func (s *Service) ListReportSchedules(ctx context.Context) ([]ReportSchedule, error) {
	s.ensureInit()
	return s.reportsSvc.ListReportSchedules(ctx)
}

func (s *Service) PutReportSchedule(ctx context.Context, input ReportSchedule) (*ReportSchedule, error) {
	s.ensureInit()
	return s.reportsSvc.PutReportSchedule(ctx, input)
}

func (s *Service) DeleteReportSchedule(ctx context.Context, id string) error {
	s.ensureInit()
	return s.reportsSvc.DeleteReportSchedule(ctx, id)
}

// StartReports reuses the native cron and task-queue libraries in this process.
func (s *Service) StartReports(ctx context.Context, queue interfaces.TaskEnqueuer, models shared.QualityModelResolver) error {
	s.ensureInit()
	return s.reportsSvc.StartReports(ctx, queue, models)
}

func (s *Service) StopReports() {
	s.ensureInit()
	s.reportsSvc.StopReports()
}

func (s *Service) EnqueueDueReports(ctx context.Context, queue interfaces.TaskEnqueuer, now time.Time) error {
	s.ensureInit()
	return s.reportsSvc.EnqueueDueReports(ctx, queue, now)
}

func (s *Service) ProcessReportTask(ctx context.Context, task *asynq.Task) error {
	s.ensureInit()
	return s.reportsSvc.ProcessReportTask(ctx, task)
}
