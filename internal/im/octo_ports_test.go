package im

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type testOctoBusinessPort struct {
	db      *gorm.DB
	service *octobusiness.Service
}

func newTestOctoBusinessPort(db *gorm.DB, services ...*octobusiness.Service) OctoBusinessPort {
	var svc *octobusiness.Service
	if len(services) > 0 {
		svc = services[0]
	}
	return &testOctoBusinessPort{db: db, service: svc}
}

type testOctoIntegrationPort struct {
	db        *gorm.DB
	knowledge interfaces.KnowledgeService
}

func newTestOctoIntegrationPort(db *gorm.DB, knowledge interfaces.KnowledgeService) OctoIntegrationPort {
	return &testOctoIntegrationPort{db: db, knowledge: knowledge}
}

func wireTestOctoService(s *Service) *Service {
	if s == nil {
		return nil
	}
	s.ConfigureOctoPorts(
		newTestOctoBusinessPort(s.db),
		newTestOctoIntegrationPort(s.db, s.knowledgeService),
	)
	return s
}

func withTestOctoPorts(ctx context.Context, db *gorm.DB, knowledge interfaces.KnowledgeService) context.Context {
	ctx = withOctoBusinessPort(ctx, newTestOctoBusinessPort(db))
	ctx = withOctoIntegrationPort(ctx, newTestOctoIntegrationPort(db, knowledge))
	return ctx
}

func toBusinessPrincipal(p OctoPrincipal) octobusiness.Principal {
	out := octobusiness.Principal{
		AllowOriginalDelivery:     p.AllowOriginalDelivery,
		CanCreateKnowledgeBase:    p.CanCreateKnowledgeBase,
		AllowGeneratedFiles:       p.AllowGeneratedFiles,
		AllowFileDelivery:         p.AllowFileDelivery,
		TenantID:                  p.TenantID,
		AccountID:                 p.AccountID,
		ChannelID:                 p.ChannelID,
		ScopeID:                   p.ScopeID,
		ScopeName:                 p.ScopeName,
		GroupID:                   p.GroupID,
		SubareaID:                 p.SubareaID,
		UserID:                    p.UserID,
		UserName:                  p.UserName,
		MessageID:                 p.MessageID,
		MessageText:               p.MessageText,
		QuotedReplyID:             p.QuotedReplyID,
		KnowledgeBaseIDs:          p.KnowledgeBaseIDs,
		ManageKnowledgeBaseIDs:    p.ManageKnowledgeBaseIDs,
		ReadIssueScopeIDs:         p.ReadIssueScopeIDs,
		ReadIssueKnowledgeBaseIDs: p.ReadIssueKnowledgeBaseIDs,
		CanManageScope:            p.CanManageScope,
		IsDirect:                  p.IsDirect,
		Console:                   p.Console,
	}
	if len(p.Attachments) > 0 {
		out.Attachments = make([]octobusiness.Attachment, 0, len(p.Attachments))
		for _, att := range p.Attachments {
			out.Attachments = append(out.Attachments, octobusiness.Attachment{
				Name: att.Name,
				URL:  att.URL,
				Type: att.Type,
			})
		}
	}
	if p.Validate != nil {
		validate := p.Validate
		out.Validate = func(callCtx context.Context) (octobusiness.Principal, error) {
			next, err := validate(callCtx)
			if err != nil {
				return octobusiness.Principal{}, err
			}
			return toBusinessPrincipal(next), nil
		}
	}
	return out
}

func fromBusinessPrincipal(p octobusiness.Principal) OctoPrincipal {
	out := OctoPrincipal{
		AllowOriginalDelivery:     p.AllowOriginalDelivery,
		CanCreateKnowledgeBase:    p.CanCreateKnowledgeBase,
		AllowGeneratedFiles:       p.AllowGeneratedFiles,
		AllowFileDelivery:         p.AllowFileDelivery,
		TenantID:                  p.TenantID,
		AccountID:                 p.AccountID,
		ChannelID:                 p.ChannelID,
		ScopeID:                   p.ScopeID,
		ScopeName:                 p.ScopeName,
		GroupID:                   p.GroupID,
		SubareaID:                 p.SubareaID,
		UserID:                    p.UserID,
		UserName:                  p.UserName,
		MessageID:                 p.MessageID,
		MessageText:               p.MessageText,
		QuotedReplyID:             p.QuotedReplyID,
		KnowledgeBaseIDs:          p.KnowledgeBaseIDs,
		ManageKnowledgeBaseIDs:    p.ManageKnowledgeBaseIDs,
		ReadIssueScopeIDs:         p.ReadIssueScopeIDs,
		ReadIssueKnowledgeBaseIDs: p.ReadIssueKnowledgeBaseIDs,
		CanManageScope:            p.CanManageScope,
		IsDirect:                  p.IsDirect,
		Console:                   p.Console,
	}
	if len(p.Attachments) > 0 {
		out.Attachments = make([]OctoAttachment, 0, len(p.Attachments))
		for _, att := range p.Attachments {
			out.Attachments = append(out.Attachments, OctoAttachment{
				Name: att.Name,
				URL:  att.URL,
				Type: att.Type,
			})
		}
	}
	if p.Validate != nil {
		validate := p.Validate
		out.Validate = func(callCtx context.Context) (OctoPrincipal, error) {
			next, err := validate(callCtx)
			if err != nil {
				return OctoPrincipal{}, err
			}
			return fromBusinessPrincipal(next), nil
		}
	}
	return out
}

func (p *testOctoBusinessPort) WithPrincipal(ctx context.Context, principal OctoPrincipal) context.Context {
	return octobusiness.WithPrincipal(ctx, toBusinessPrincipal(principal))
}

func (p *testOctoBusinessPort) PrincipalFromContext(ctx context.Context) (OctoPrincipal, bool) {
	bp, ok := octobusiness.PrincipalFromContext(ctx)
	if !ok {
		return OctoPrincipal{}, false
	}
	return fromBusinessPrincipal(bp), true
}

func (p *testOctoBusinessPort) ValidatedPrincipal(ctx context.Context) (OctoPrincipal, error) {
	bp, err := octobusiness.ValidatedPrincipal(ctx)
	if err != nil {
		return OctoPrincipal{}, err
	}
	return fromBusinessPrincipal(bp), nil
}

func (p *testOctoBusinessPort) WithRetrievalTrace(ctx context.Context) context.Context {
	return octobusiness.WithRetrievalTrace(ctx)
}

func (p *testOctoBusinessPort) EnsureRetrievalTrace(ctx context.Context) context.Context {
	return octobusiness.EnsureRetrievalTrace(ctx)
}

func (p *testOctoBusinessPort) CitationRenderingEnabled(ctx context.Context) bool {
	return octobusiness.CitationRenderingEnabled(ctx)
}

func (p *testOctoBusinessPort) SourceCitations(ctx context.Context) []OctoSourceCitation {
	src := octobusiness.SourceCitations(ctx)
	if len(src) == 0 {
		return nil
	}
	out := make([]OctoSourceCitation, 0, len(src))
	for _, s := range src {
		out = append(out, OctoSourceCitation{
			KnowledgeBaseID: s.KnowledgeBaseID,
			Repository:      s.Repository,
			URL:             s.URL,
			Path:            s.Path,
			Revision:        s.Revision,
			Citable:         s.Citable,
			Title:           s.Title,
			OfficialRelease: s.OfficialRelease,
		})
	}
	return out
}

func (p *testOctoBusinessPort) RecordQualityTurn(ctx context.Context, refs []*types.SearchResult, failed bool) {
	octobusiness.RecordQualityTurn(ctx, refs, failed)
}

func (p *testOctoBusinessPort) EncodedQualityTurn(ctx context.Context) string {
	return octobusiness.EncodedQualityTurn(ctx)
}

func (p *testOctoBusinessPort) VerifyIMSourceEvidence(ctx context.Context, check OctoSourceEvidenceCheck) error {
	return octobusiness.VerifyIMSourceEvidence(ctx, p.db, octobusiness.SourceEvidenceCheck{
		TenantID:              check.TenantID,
		AllowedKnowledgeBases: check.AllowedKnowledgeBases,
		OpenOriginals:         check.OpenOriginals,
		References:            check.References,
		QualityJSON:           check.QualityJSON,
		RequireSources:        check.RequireSources,
	})
}

func wrapTestReportSink(sink OctoReportSink) octobusiness.ReportSink {
	if sink == nil {
		return nil
	}
	return func(ctx context.Context, file *octobusiness.ReportArtifact) error {
		if file == nil {
			return sink(ctx, nil)
		}
		dto := &OctoReportArtifact{
			Name:        file.Name,
			Content:     file.Content,
			ContentType: file.ContentType,
		}
		err := sink(ctx, dto)
		file.Name = dto.Name
		return err
	}
}

func (p *testOctoBusinessPort) WithReportSink(ctx context.Context, sink OctoReportSink) context.Context {
	return octobusiness.WithReportSink(ctx, wrapTestReportSink(sink))
}

func (p *testOctoBusinessPort) WithFileDeliverySink(
	ctx context.Context, sink OctoReportSink, validate func(context.Context) error,
) context.Context {
	return octobusiness.WithFileDeliverySink(ctx, wrapTestReportSink(sink), validate)
}

func (p *testOctoBusinessPort) WithFileDeliveryExtraCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return octobusiness.WithFileDeliveryExtraCheck(ctx, check)
}

func (p *testOctoBusinessPort) WithCurrentFileDeliveryAuthority(ctx context.Context, general bool) (context.Context, error) {
	return octobusiness.WithCurrentFileDeliveryAuthority(ctx, general)
}

func (p *testOctoBusinessPort) WithKnowledgeOriginalAuthority(ctx context.Context) (context.Context, error) {
	return octobusiness.WithKnowledgeOriginalAuthority(ctx)
}

func (p *testOctoBusinessPort) ValidateFileDeliveryAuthority(ctx context.Context) error {
	return octobusiness.ValidateFileDeliveryAuthority(ctx)
}

func (p *testOctoBusinessPort) DeliveredTextFiles(ctx context.Context) ([]OctoReportArtifact, error) {
	files, err := octobusiness.DeliveredTextFiles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]OctoReportArtifact, 0, len(files))
	for _, f := range files {
		out = append(out, OctoReportArtifact{
			Name:        f.Name,
			Content:     f.Content,
			ContentType: f.ContentType,
		})
	}
	return out, nil
}

func (p *testOctoBusinessPort) ClearDeliveredTextFiles(ctx context.Context) {
	octobusiness.ClearDeliveredTextFiles(ctx)
}

func (p *testOctoBusinessPort) HasDeliveredFile(ctx context.Context) bool {
	return octobusiness.HasDeliveredFile(ctx)
}

func (p *testOctoBusinessPort) WithSessionArtifactsTurn(
	ctx context.Context, access func(context.Context, string) (OctoSessionArtifactResult, error), canList bool,
) context.Context {
	var wrapped func(context.Context, string) (octobusiness.SessionArtifactResult, error)
	if access != nil {
		wrapped = func(callCtx context.Context, token string) (octobusiness.SessionArtifactResult, error) {
			res, err := access(callCtx, token)
			out := octobusiness.SessionArtifactResult{
				Uncertain:      res.Uncertain,
				Accepted:       res.Accepted,
				ExpiresAt:      res.ExpiresAt,
				Selection:      res.Selection,
				SelectionUntil: res.SelectionUntil,
				Message:        res.Message,
			}
			for _, f := range res.Files {
				out.Files = append(out.Files, octobusiness.SessionArtifact{
					Number: f.Number,
					Name:   f.Name,
					Bytes:  f.Bytes,
					State:  f.State,
				})
			}
			return out, err
		}
	}
	return octobusiness.WithSessionArtifactsTurn(ctx, wrapped, canList)
}

func (p *testOctoBusinessPort) RunSessionArtifactTools(ctx context.Context) (OctoSessionArtifactResult, error) {
	res, err := octobusiness.RunSessionArtifactTools(ctx)
	out := OctoSessionArtifactResult{
		Uncertain:      res.Uncertain,
		Accepted:       res.Accepted,
		ExpiresAt:      res.ExpiresAt,
		Selection:      res.Selection,
		SelectionUntil: res.SelectionUntil,
		Message:        res.Message,
	}
	for _, f := range res.Files {
		out.Files = append(out.Files, OctoSessionArtifact{
			Number: f.Number,
			Name:   f.Name,
			Bytes:  f.Bytes,
			State:  f.State,
		})
	}
	return out, err
}

func fromBusinessReportSchedule(s octobusiness.ReportSchedule) OctoReportSchedule {
	out := OctoReportSchedule{
		ID:                  s.ID,
		TenantID:            s.TenantID,
		Name:                s.Name,
		ChannelID:           s.ChannelID,
		ScopeID:             s.ScopeID,
		RecipientType:       s.RecipientType,
		RecipientUID:        s.RecipientUID,
		Weekday:             s.Weekday,
		Hour:                s.Hour,
		Minute:              s.Minute,
		Timezone:            s.Timezone,
		Format:              s.Format,
		Enabled:             s.Enabled,
		CreatedBy:           s.CreatedBy,
		NextRunAt:           s.NextRunAt,
		LastRunAt:           s.LastRunAt,
		LastStatus:          s.LastStatus,
		LastError:           s.LastError,
		CreatedAt:           s.CreatedAt,
		UpdatedAt:           s.UpdatedAt,
		RunKey:              s.RunKey,
		Template:            s.Template,
		Frequency:           s.Frequency,
		Period:              s.Period,
		Mode:                s.Mode,
		Lookback:            s.Lookback,
		IntervalDays:        s.IntervalDays,
		MonthDay:            s.MonthDay,
		Threshold:           s.Threshold,
		MinimumUsers:        s.MinimumUsers,
		OnlyChanges:         s.OnlyChanges,
		Instruction:         s.Instruction,
		Topic:               s.Topic,
		QuietStart:          s.QuietStart,
		QuietEnd:            s.QuietEnd,
		CooldownHours:       s.CooldownHours,
		SenderChannelID:     s.SenderChannelID,
		DeliveryTargetsJSON: s.DeliveryTargetsJSON,
		ScopeFilterJSON:     s.ScopeFilterJSON,
		Manual:              s.Manual,
	}
	for _, dt := range s.DeliveryTargets {
		out.DeliveryTargets = append(out.DeliveryTargets, OctoDeliveryTarget{
			Key:          dt.Key,
			Kind:         dt.Kind,
			GroupID:      dt.GroupID,
			SubareaID:    dt.SubareaID,
			UID:          dt.UID,
			Label:        dt.Label,
			ChannelKind:  dt.ChannelKind,
			BoundKBCount: dt.BoundKBCount,
			Inherited:    dt.Inherited,
		})
	}
	return out
}

func fromBusinessReport(r *octobusiness.Report) *OctoReport {
	if r == nil {
		return nil
	}
	return &OctoReport{
		Counts:      r.Counts,
		Total:       r.Total,
		Truncated:   r.Truncated,
		From:        r.From,
		To:          r.To,
		GeneratedAt: r.GeneratedAt,
		Scope:       r.Scope,
		Notice:      r.Notice,
		Opaque:      r,
	}
}

func toBusinessReport(r *OctoReport) *octobusiness.Report {
	if r == nil {
		return nil
	}
	if orig, ok := r.Opaque.(*octobusiness.Report); ok && orig != nil {
		return orig
	}
	return &octobusiness.Report{
		Counts:      r.Counts,
		Total:       r.Total,
		Truncated:   r.Truncated,
		From:        r.From,
		To:          r.To,
		GeneratedAt: r.GeneratedAt,
		Scope:       r.Scope,
		Notice:      r.Notice,
	}
}

func fromBusinessArtifact(a *octobusiness.ReportArtifact) *OctoReportArtifact {
	if a == nil {
		return nil
	}
	return &OctoReportArtifact{Name: a.Name, Content: a.Content, ContentType: a.ContentType}
}

func toBusinessArtifact(a *OctoReportArtifact) *octobusiness.ReportArtifact {
	if a == nil {
		return nil
	}
	return &octobusiness.ReportArtifact{Name: a.Name, Content: a.Content, ContentType: a.ContentType}
}

func (p *testOctoBusinessPort) BindReportHost(host OctoReportHost) {
	if p.service == nil || host == nil {
		return
	}
	p.service.ReportPrincipal = func(ctx context.Context, schedule octobusiness.ReportSchedule) (context.Context, error) {
		return host.ReportPrincipal(ctx, fromBusinessReportSchedule(schedule))
	}
	p.service.ReportDelivery = func(ctx context.Context, schedule octobusiness.ReportSchedule, report *octobusiness.Report, file *octobusiness.ReportArtifact) error {
		return host.ReportDelivery(ctx, fromBusinessReportSchedule(schedule), fromBusinessReport(report), fromBusinessArtifact(file))
	}
	p.service.BotDeliveryTargets = func(ctx context.Context, tenant uint64, channelID string) (*octobusiness.BotDeliveryTargetsResponse, error) {
		res, err := host.BotDeliveryTargets(ctx, tenant, channelID)
		if err != nil || res == nil {
			return nil, err
		}
		out := &octobusiness.BotDeliveryTargetsResponse{
			ChannelID: res.ChannelID,
			AccountID: res.AccountID,
			BotName:   res.BotName,
		}
		for _, g := range res.Groups {
			out.Groups = append(out.Groups, octobusiness.BotDeliveryGroup{
				Key:          g.Key,
				GroupID:      g.GroupID,
				SubareaID:    g.SubareaID,
				Kind:         g.Kind,
				Label:        g.Label,
				BoundKBCount: g.BoundKBCount,
				Inherited:    g.Inherited,
			})
		}
		for _, c := range res.DMCandidates {
			out.DMCandidates = append(out.DMCandidates, octobusiness.BotDMCandidate{
				UID:    c.UID,
				Name:   c.Name,
				Source: c.Source,
			})
		}
		return out, nil
	}
	p.service.BotVerifyFriend = func(ctx context.Context, tenant uint64, channelID, uid string) (*octobusiness.BotFriendVerifyResult, error) {
		res, err := host.BotVerifyFriend(ctx, tenant, channelID, uid)
		if err != nil || res == nil {
			return nil, err
		}
		return &octobusiness.BotFriendVerifyResult{
			OK:            res.OK,
			UID:           res.UID,
			Name:          res.Name,
			IsCreator:     res.IsCreator,
			ReasonCode:    res.ReasonCode,
			ReasonMessage: res.ReasonMessage,
			SuggestedBots: res.SuggestedBots,
		}, nil
	}
	p.service.MultiTargetDelivery = func(ctx context.Context, tenant uint64, channelID string, target octobusiness.DeliveryTarget, runKey string, report *octobusiness.Report, file *octobusiness.ReportArtifact) (string, error) {
		return host.MultiTargetDelivery(ctx, tenant, channelID, OctoDeliveryTarget{
			Key:          target.Key,
			Kind:         target.Kind,
			GroupID:      target.GroupID,
			SubareaID:    target.SubareaID,
			UID:          target.UID,
			Label:        target.Label,
			ChannelKind:  target.ChannelKind,
			BoundKBCount: target.BoundKBCount,
			Inherited:    target.Inherited,
		}, runKey, fromBusinessReport(report), fromBusinessArtifact(file))
	}
	p.service.ResolveOctoUserNames = host.ResolveOctoUserNames
	p.service.FindOctoUIDsByNickname = host.FindOctoUIDsByNickname
	p.service.ManualReplyRecipientName = func(ctx context.Context, target octobusiness.ManualReplyTarget) (string, error) {
		return host.ManualReplyRecipientName(ctx, OctoManualReplyTarget{
			TenantID:     target.TenantID,
			ChannelID:    target.ChannelID,
			ScopeID:      target.ScopeID,
			AccountID:    target.AccountID,
			LibraryID:    target.LibraryID,
			InboxID:      target.InboxID,
			SourceDigest: target.SourceDigest,
			IsDirect:     target.IsDirect,
		})
	}
	p.service.ManualReplyDelivery = func(ctx context.Context, target octobusiness.ManualReplyTarget, id, body string) (string, error) {
		return host.DeliverManualReply(ctx, OctoManualReplyTarget{
			TenantID:     target.TenantID,
			ChannelID:    target.ChannelID,
			ScopeID:      target.ScopeID,
			AccountID:    target.AccountID,
			LibraryID:    target.LibraryID,
			InboxID:      target.InboxID,
			SourceDigest: target.SourceDigest,
			IsDirect:     target.IsDirect,
		}, id, body)
	}
}

func (p *testOctoBusinessPort) RenderReportFile(report *OctoReport, format string) (*OctoReportArtifact, error) {
	a, err := octobusiness.ReportFile(toBusinessReport(report), format)
	if err != nil {
		return nil, err
	}
	return fromBusinessArtifact(a), nil
}

func (p *testOctoBusinessPort) ValidateReportAuthority(ctx context.Context) error {
	return octobusiness.ValidateReportAuthority(ctx)
}

func fromIntegrationTeam(team *oi.TeamTemplate) *OctoTeamTemplate {
	if team == nil {
		return nil
	}
	out := &OctoTeamTemplate{
		ID:          team.ID,
		Revision:    team.Revision,
		Name:        team.Name,
		LeadAgentID: team.LeadAgentID,
		Shared:      team.Shared,
		Owned:       team.Owned,
		Config:      team.Config,
	}
	if len(team.Experts) > 0 {
		out.Experts = make(map[string]OctoTeamExpertRef, len(team.Experts))
		for k, v := range team.Experts {
			out.Experts[k] = OctoTeamExpertRef{ID: v.ID, Revision: v.Revision}
		}
	}
	for _, g := range team.IMGrants {
		out.IMGrants = append(out.IMGrants, OctoTeamIMGrant{
			AccountID: g.AccountID,
			ScopeID:   g.ScopeID,
			UserID:    g.UserID,
		})
	}
	if team.FixedTeam != nil {
		out.FixedTeam = &OctoFixedTeam{
			CoordinatorAgentID: team.FixedTeam.CoordinatorAgentID,
			Scenario:           team.FixedTeam.Scenario,
			Instructions:       team.FixedTeam.Instructions,
			Seats:              append([]OctoTeamSeat(nil), team.FixedTeam.Seats...),
		}
	}
	return out
}

func fromIntegrationExpert(e oi.InternalExpert) OctoInternalExpert {
	return OctoInternalExpert{
		ID:               e.ID,
		AgentID:          e.AgentID,
		Name:             e.Name,
		Responsibility:   e.Responsibility,
		PositiveExamples: e.PositiveExamples,
		NegativeExamples: e.NegativeExamples,
		KnowledgeBaseIDs: e.KnowledgeBaseIDs,
		AllowDelegation:  e.AllowDelegation,
		Revision:         e.Revision,
		AgentVersion:     e.AgentVersion,
		ModelID:          e.ModelID,
		Skills:           e.Skills,
	}
}

func fromIntegrationScope(s *oi.Scope) *OctoScopeInfo {
	if s == nil {
		return nil
	}
	return &OctoScopeInfo{
		ID:                     s.ID,
		TenantID:               s.TenantID,
		AccountID:              s.AccountID,
		GroupID:                s.GroupID,
		SubareaID:              s.SubareaID,
		DisplayName:            s.DisplayName,
		NameSource:             s.NameSource,
		SyncStatus:             s.SyncStatus,
		SyncError:              s.SyncError,
		CheckedAt:              s.CheckedAt,
		VerifiedAt:             s.VerifiedAt,
		InheritParent:          s.InheritParent,
		MemberQuestionsEnabled: s.MemberQuestionsEnabled,
		AllowKnowledgeCreation: s.AllowKnowledgeCreation,
		AggregateChildIssues:   s.AggregateChildIssues,
		AllowPublicWeb:         s.AllowPublicWeb,
		CreatedAt:              s.CreatedAt,
		UpdatedAt:              s.UpdatedAt,
	}
}

func (p *testOctoIntegrationPort) BoundIMTeam(
	ctx context.Context, tenant uint64, accountID, scopeID, userID, leadAgentID string,
) (*OctoTeamTemplate, error) {
	if p.db == nil {
		return nil, ErrOctoDenied
	}
	team, err := oi.NewStore(p.db).BoundIMTeam(ctx, tenant, accountID, scopeID, userID, leadAgentID)
	if err != nil {
		return nil, err
	}
	return fromIntegrationTeam(team), nil
}

func (p *testOctoIntegrationPort) CallableIMExperts(
	ctx context.Context, tenant uint64, accountID, scopeID, userID string,
) ([]OctoInternalExpert, error) {
	if p.db == nil {
		return nil, ErrOctoDenied
	}
	experts, err := oi.NewStore(p.db).CallableIMExperts(ctx, tenant, accountID, scopeID, userID)
	if err != nil {
		return nil, err
	}
	out := make([]OctoInternalExpert, 0, len(experts))
	for _, e := range experts {
		out = append(out, fromIntegrationExpert(e))
	}
	return out, nil
}

func (p *testOctoIntegrationPort) ResolveIMExpert(
	ctx context.Context, tenant uint64, accountID, scopeID, userID, id string, revision int64,
) (OctoInternalExpert, error) {
	if p.db == nil {
		return OctoInternalExpert{}, ErrOctoDenied
	}
	e, err := oi.NewStore(p.db).ResolveIMExpert(ctx, tenant, accountID, scopeID, userID, id, revision)
	if err != nil {
		return OctoInternalExpert{}, err
	}
	return fromIntegrationExpert(e), nil
}

func (p *testOctoIntegrationPort) ExpertRestrictions(
	ctx context.Context, tenant uint64, agentID, scopeID string,
) (func(string) bool, string, error) {
	if p.db == nil {
		return func(string) bool { return false }, "local_only", ErrOctoRelayDenied
	}
	return oi.NewStore(p.db).ExpertRestrictions(ctx, tenant, agentID, scopeID)
}

func (p *testOctoIntegrationPort) GetScope(ctx context.Context, tenant uint64, scopeID string) (*OctoScopeInfo, error) {
	if p.db == nil {
		return nil, ErrOctoDenied
	}
	s, err := oi.NewStore(p.db).Get(ctx, tenant, scopeID)
	if err != nil {
		return nil, err
	}
	return fromIntegrationScope(s), nil
}

func (p *testOctoIntegrationPort) ListScopesByAccount(
	ctx context.Context, tenant uint64, accountID string,
) ([]OctoScopeInfo, error) {
	if p.db == nil {
		return nil, ErrOctoDenied
	}
	var rows []oi.Scope
	if err := p.db.WithContext(ctx).Where("tenant_id = ? AND account_id = ?", tenant, accountID).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]OctoScopeInfo, 0, len(rows))
	for i := range rows {
		out = append(out, *fromIntegrationScope(&rows[i]))
	}
	return out, nil
}

func (p *testOctoIntegrationPort) EffectiveBindings(
	ctx context.Context, tenant uint64, scopeID string,
) ([]OctoEffectiveBinding, error) {
	if p.db == nil {
		return nil, ErrOctoDenied
	}
	rows, err := oi.NewStore(p.db).Effective(ctx, tenant, scopeID)
	if err != nil {
		return nil, err
	}
	out := make([]OctoEffectiveBinding, 0, len(rows))
	for _, b := range rows {
		out = append(out, OctoEffectiveBinding{
			CanManage:       b.CanManage,
			KnowledgeBaseID: b.KnowledgeBaseID,
			FromScopeID:     b.FromScopeID,
			Inherited:       b.Inherited,
		})
	}
	return out, nil
}

func (p *testOctoIntegrationPort) GetConnection(
	ctx context.Context, tenant uint64, accountID string,
) (*OctoConnectionInfo, error) {
	if p.db == nil {
		return nil, ErrOctoDenied
	}
	var conn oi.Connection
	if err := p.db.WithContext(ctx).Where("tenant_id = ? AND account_id = ?", tenant, accountID).First(&conn).Error; err != nil {
		return nil, err
	}
	return &OctoConnectionInfo{
		TenantID:              conn.TenantID,
		VerifiedIdentity:      conn.VerifiedIdentity,
		OpenKnowledgeRevision: conn.OpenKnowledgeRevision,
		AccountID:             conn.AccountID,
		Token:                 conn.Token,
		UpdatedAt:             conn.UpdatedAt,
	}, nil
}

func (p *testOctoIntegrationPort) ResolveOpenScope(
	ctx context.Context, conn OctoConnectionInfo, channelID, agentID, bot, scopeID string, private bool,
) (*OctoOpenScope, error) {
	if p.db == nil {
		return nil, ErrOctoDenied
	}
	open, err := oi.NewStore(p.db).ResolveOpenScope(ctx, oi.Connection{
		TenantID:              conn.TenantID,
		VerifiedIdentity:      conn.VerifiedIdentity,
		OpenKnowledgeRevision: conn.OpenKnowledgeRevision,
		AccountID:             conn.AccountID,
		Token:                 conn.Token,
		UpdatedAt:             conn.UpdatedAt,
	}, channelID, agentID, bot, scopeID, private)
	if err != nil || open == nil {
		return nil, err
	}
	return &OctoOpenScope{
		Channel: OctoOpenChannel{
			AllowOriginalDelivery: open.Channel.AllowOriginalDelivery,
			ChannelID:             open.Channel.ChannelID,
			AgentID:               open.Channel.AgentID,
			AccountID:             open.Channel.AccountID,
			BotUID:                open.Channel.BotUID,
			EmployeeUIDs:          open.Channel.EmployeeUIDs,
			ScopeIDs:              open.Channel.ScopeIDs,
			Private:               open.Channel.Private,
		},
		Revision:     open.Revision,
		KnowledgeIDs: open.KnowledgeIDs,
	}, nil
}

func (p *testOctoIntegrationPort) CheckDMFriend(ctx context.Context, conn OctoConnectionInfo, uid string) (bool, error) {
	if len(conn.Token) < len(utils.EncPrefix) || conn.Token[:len(utils.EncPrefix)] != utils.EncPrefix {
		return false, ErrOctoEncryption
	}
	token, err := utils.DecryptStoredSecret(conn.Token)
	if err != nil {
		return false, ErrOctoEncryption
	}
	return oi.CheckDMFriend(ctx, token, uid, nil)
}

func (p *testOctoIntegrationPort) CheckOpenOriginal(
	ctx context.Context, tenant uint64, revision, kbID, docID, resourceID string,
) (string, error) {
	if p.db == nil {
		return "", ErrOctoDenied
	}
	return oi.NewStore(p.db).CheckOpenOriginal(ctx, tenant, revision, kbID, docID, resourceID)
}

func (p *testOctoIntegrationPort) ReadOriginal(
	ctx context.Context, k *types.Knowledge, index int, stage io.Writer,
) (types.KnowledgeOriginalRef, error) {
	if p.db == nil {
		return types.KnowledgeOriginalRef{}, ErrOctoDenied
	}
	return oi.NewStore(p.db).ReadOriginal(ctx, p.knowledge, k, index, stage)
}

func (p *testOctoIntegrationPort) ResolveExternalAccess(
	ctx context.Context, req OctoExternalAccessRequest,
) (OctoExternalAccessDecision, error) {
	var scope *oi.Scope
	if req.Scope != nil {
		scope = &oi.Scope{
			ID:                     req.Scope.ID,
			TenantID:               req.Scope.TenantID,
			AccountID:              req.Scope.AccountID,
			GroupID:                req.Scope.GroupID,
			SubareaID:              req.Scope.SubareaID,
			DisplayName:            req.Scope.DisplayName,
			NameSource:             req.Scope.NameSource,
			SyncStatus:             req.Scope.SyncStatus,
			SyncError:              req.Scope.SyncError,
			CheckedAt:              req.Scope.CheckedAt,
			VerifiedAt:             req.Scope.VerifiedAt,
			InheritParent:          req.Scope.InheritParent,
			MemberQuestionsEnabled: req.Scope.MemberQuestionsEnabled,
			AllowKnowledgeCreation: req.Scope.AllowKnowledgeCreation,
			AggregateChildIssues:   req.Scope.AggregateChildIssues,
			AllowPublicWeb:         req.Scope.AllowPublicWeb,
			CreatedAt:              req.Scope.CreatedAt,
			UpdatedAt:              req.Scope.UpdatedAt,
		}
	}
	var store *oi.Store
	if p.db != nil {
		store = oi.NewStore(p.db)
	}
	dec, err := store.ResolveExternalAccess(ctx, oi.ExternalAccessRequest{
		TenantID:            req.TenantID,
		ChannelID:           req.ChannelID,
		AgentID:             req.AgentID,
		ScopeID:             req.ScopeID,
		Role:                req.Role,
		Question:            req.Question,
		LocalOnly:           req.LocalOnly,
		DM:                  req.DM,
		AllowDM:             req.AllowDM,
		HasAttachment:       req.HasAttachment,
		HasExplicitText:     req.HasExplicitText,
		ChannelOff:          req.ChannelOff,
		Agent:               req.Agent,
		Scope:               scope,
		ChannelPolicyCheck:  req.ChannelPolicyCheck,
		IncludeAdminTargets: req.IncludeAdminTargets,
		SkipTargetScan:      req.SkipTargetScan,
	})
	out := OctoExternalAccessDecision{
		Enabled:             dec.Enabled,
		PrimaryBlocker:      dec.PrimaryBlocker,
		FixPath:             dec.FixPath,
		Strategy:            dec.Strategy,
		TextOnlyMode:        dec.TextOnlyMode,
		AttachmentsStripped: dec.AttachmentsStripped,
	}
	for _, t := range dec.AllowedTargets {
		out.AllowedTargets = append(out.AllowedTargets, OctoExternalAccessTarget{
			ID: t.ID, Name: t.Name, ShortName: t.ShortName, Reason: t.Reason, Responded: t.Responded,
		})
	}
	for _, t := range dec.BlockedTargets {
		out.BlockedTargets = append(out.BlockedTargets, OctoExternalAccessTarget{
			ID: t.ID, Name: t.Name, ShortName: t.ShortName, Reason: t.Reason, Responded: t.Responded,
		})
	}
	return out, err
}

func (p *testOctoIntegrationPort) LeadRelayQuestion(original, proposed string) (string, bool) {
	return oi.LeadRelayQuestion(original, proposed)
}

func (p *testOctoIntegrationPort) RequiresIntactMandate(original, proposed string) bool {
	return oi.RequiresIntactMandate(original, proposed)
}

func (p *testOctoIntegrationPort) IndependentLeadTasks(original, a, intentA, b, intentB string) bool {
	return oi.IndependentLeadTasks(original, a, intentA, b, intentB)
}

func TestOctoPortsNilAndUnconfiguredFailClosed(t *testing.T) {
	var nilSvc *Service
	emptySvc := &Service{}
	ctx := context.Background()

	// Unconfigured / nil services return non-nil fail-closed noop ports and never panic.
	for _, svc := range []*Service{nilSvc, emptySvc} {
		bp := svc.businessPort()
		ip := svc.integrationPort()
		require.NotNil(t, bp)
		require.NotNil(t, ip)

		_, ok := bp.PrincipalFromContext(ctx)
		require.False(t, ok)
		_, err := bp.ValidatedPrincipal(ctx)
		require.ErrorIs(t, err, ErrOctoDenied)
		require.ErrorIs(t, bp.VerifyIMSourceEvidence(ctx, OctoSourceEvidenceCheck{}), ErrOctoDenied)
		_, err = bp.WithCurrentFileDeliveryAuthority(ctx, true)
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = bp.WithKnowledgeOriginalAuthority(ctx)
		require.ErrorIs(t, err, ErrOctoDenied)
		require.ErrorIs(t, bp.ValidateFileDeliveryAuthority(ctx), ErrOctoDenied)
		_, err = bp.DeliveredTextFiles(ctx)
		require.ErrorIs(t, err, ErrOctoDenied)
		require.False(t, bp.HasDeliveredFile(ctx))
		_, err = bp.RunSessionArtifactTools(ctx)
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = bp.RenderReportFile(&OctoReport{}, "markdown")
		require.ErrorIs(t, err, ErrOctoInvalid)
		require.ErrorIs(t, bp.ValidateReportAuthority(ctx), ErrOctoDenied)
		bp.ClearDeliveredTextFiles(ctx)
		bp.BindReportHost(nil)

		_, err = ip.BoundIMTeam(ctx, 1, "acc", "scope", "user", "agent")
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = ip.CallableIMExperts(ctx, 1, "acc", "scope", "user")
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = ip.ResolveIMExpert(ctx, 1, "acc", "scope", "user", "exp", 1)
		require.ErrorIs(t, err, ErrOctoDenied)
		allow, strategy, err := ip.ExpertRestrictions(ctx, 1, "agent", "scope")
		require.ErrorIs(t, err, ErrOctoRelayDenied)
		require.Equal(t, "local_only", strategy)
		require.False(t, allow("t1"))
		_, err = ip.GetScope(ctx, 1, "scope")
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = ip.ListScopesByAccount(ctx, 1, "acc")
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = ip.EffectiveBindings(ctx, 1, "scope")
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = ip.GetConnection(ctx, 1, "acc")
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = ip.ResolveOpenScope(ctx, OctoConnectionInfo{}, "ch", "agent", "bot", "scope", false)
		require.ErrorIs(t, err, ErrOctoDenied)
		allowedFriend, err := ip.CheckDMFriend(ctx, OctoConnectionInfo{}, "uid")
		require.ErrorIs(t, err, ErrOctoDenied)
		require.False(t, allowedFriend)
		_, err = ip.CheckOpenOriginal(ctx, 1, "rev", "kb", "doc", "res")
		require.ErrorIs(t, err, ErrOctoDenied)
		_, err = ip.ReadOriginal(ctx, &types.Knowledge{}, 0, io.Discard)
		require.ErrorIs(t, err, ErrOctoDenied)
		dec, err := ip.ResolveExternalAccess(ctx, OctoExternalAccessRequest{TenantID: 1})
		require.ErrorIs(t, err, ErrOctoRelayDenied)
		require.False(t, dec.Enabled)
		_, ok = ip.LeadRelayQuestion("orig", "prop")
		require.False(t, ok)
		require.True(t, ip.RequiresIntactMandate("orig", "prop"))
		require.False(t, ip.IndependentLeadTasks("orig", "a", OctoRelayConsult, "b", OctoRelayConsult))
	}

	// Nil/empty context helpers fail closed without panicking.
	var nilCtx context.Context
	require.Nil(t, octoBusinessPortFromContext(nilCtx))
	require.Nil(t, octoIntegrationPortFromContext(nilCtx))
	_, ok := resolveOctoBusinessPortFromContext(nilCtx).PrincipalFromContext(ctx)
	require.False(t, ok)
	_, err := resolveOctoIntegrationPortFromContext(nilCtx).GetScope(ctx, 1, "scope")
	require.ErrorIs(t, err, ErrOctoDenied)

	// ConfigureOctoReports with 0 args on nil/empty Service does not panic.
	nilSvc.ConfigureOctoReports()
	emptySvc.ConfigureOctoReports()

	// Receiverless / helper paths fail closed when ports or inputs are nil/unconfigured.
	require.ErrorIs(t, verifyIMSourceEvidence(ctx, nil, sourceEvidenceCheck{}), ErrScopeDenied)
	require.Empty(t, encodedIMQualityTurn(ctx))
	_, err = (&octoExecutionBinding{}).liveChannel(ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	_, err = (&octoExecutionBinding{}).checkOpenOriginal(ctx, "kb", "doc", "res")
	require.ErrorIs(t, err, ErrScopeDenied)
	_, err = (turnKnowledgeReader{}).Read(ctx, &types.Knowledge{}, 0, io.Discard)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.ErrorIs(t, ((*OriginalPickup)(nil)).Check(ctx), ErrScopeDenied)
	require.ErrorIs(t, (&OriginalPickup{}).Check(ctx), ErrScopeDenied)
	_, _, err = ((*OriginalPickup)(nil)).Stage(ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	_, _, err = (&OriginalPickup{}).Stage(ctx)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.ErrorIs(t, ((*OriginalPickup)(nil)).Stream(ctx, io.Discard, nil, 0, 1), ErrScopeDenied)
	require.ErrorIs(t, (&OriginalPickup{}).Stream(ctx, io.Discard, nil, 0, 1), ErrScopeDenied)
	policy, err := ReadOctoPrivatePolicy(nil, map[string]any{})
	require.NoError(t, err)
	require.Empty(t, policy.KnowledgeIDs)
	_, err = emptySvc.OctoPrivatePolicyPreview(ctx, nil, nil, "")
	require.ErrorIs(t, err, ErrOctoPrivateInvalid)
	_, err = nilSvc.OctoPrivatePolicyPreview(ctx, nil, &IMChannel{}, "")
	require.ErrorIs(t, err, ErrOctoPrivateInvalid)
	emptyHost := &octoReportHost{service: emptySvc}
	require.Nil(t, emptyHost.ResolveOctoUserNames(ctx, 1, "ch", []string{"u1"}))
	require.Nil(t, emptyHost.FindOctoUIDsByNickname(1, "kw"))

	dec, err := octoRelayAccessDecision(&qaRequest{
		octoBinding: &octoExecutionBinding{service: emptySvc, tenantID: 1, channelID: "ch", agentID: "agent", scopeID: "scope"},
	}, false, false)
	require.ErrorIs(t, err, ErrOctoRelayDenied)
	require.False(t, dec.Enabled)

	lead := &leadConsultation{
		BaseTool: tools.NewBaseTool(tools.ToolConsultProduct, "", nil),
		ctx:      ctx,
		original: "请查询口径",
		cards:    []ProductCapability{{Ref: "r1", Summary: "助手", Target: OctoRelayTarget{ID: "t1", Enabled: true}}},
	}
	toolCtx := tools.WithProductConsultation(ctx, "s1", lead)
	toolCtx = tools.WithToolExecContext(toolCtx, &tools.ToolExecContext{SessionID: "s1"})
	res, err := lead.Execute(toolCtx, json.RawMessage(`{"assignments":[{"ref":"r1","question":"请查询口径"}]}`))
	require.ErrorIs(t, err, ErrScopeDenied)
	require.False(t, res.Success)

	// Verify helper functions fail closed on nil/unconfigured ports too.
	require.False(t, (&FixedProductPlan{}).Team.FixedTeam != nil)
	targets := map[string]OctoRelayTarget{"t1": {ID: "t1", Enabled: true, Revision: 1}}
	(&FixedProductPlan{}).Filter(targets)
	require.Empty(t, targets)
	_, err = emptySvc.previewDMFriend(ctx, OctoConnectionInfo{Token: utils.EncPrefix + "abc"}, "uid")
	require.ErrorIs(t, err, ErrOctoDenied)
}
