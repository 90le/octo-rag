package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

type octoBusinessPortAdapter struct {
	db       *gorm.DB
	business *octobusiness.Service
}

func newOctoBusinessPort(db *gorm.DB, business *octobusiness.Service) im.OctoBusinessPort {
	return &octoBusinessPortAdapter{db: db, business: business}
}

func (a *octoBusinessPortAdapter) WithPrincipal(ctx context.Context, principal im.OctoPrincipal) context.Context {
	return octobusiness.WithPrincipal(ctx, toBusinessPrincipal(principal))
}

func (a *octoBusinessPortAdapter) PrincipalFromContext(ctx context.Context) (im.OctoPrincipal, bool) {
	p, ok := octobusiness.PrincipalFromContext(ctx)
	if !ok {
		return im.OctoPrincipal{}, false
	}
	return fromBusinessPrincipal(p), true
}

func (a *octoBusinessPortAdapter) ValidatedPrincipal(ctx context.Context) (im.OctoPrincipal, error) {
	p, err := octobusiness.ValidatedPrincipal(ctx)
	if err != nil {
		return im.OctoPrincipal{}, fromBusinessError(err)
	}
	return fromBusinessPrincipal(p), nil
}

func (a *octoBusinessPortAdapter) WithRetrievalTrace(ctx context.Context) context.Context {
	return octobusiness.WithRetrievalTrace(ctx)
}

func (a *octoBusinessPortAdapter) EnsureRetrievalTrace(ctx context.Context) context.Context {
	return octobusiness.EnsureRetrievalTrace(ctx)
}

func (a *octoBusinessPortAdapter) CitationRenderingEnabled(ctx context.Context) bool {
	return octobusiness.CitationRenderingEnabled(ctx)
}

func (a *octoBusinessPortAdapter) SourceCitations(ctx context.Context) []im.OctoSourceCitation {
	in := octobusiness.SourceCitations(ctx)
	if len(in) == 0 {
		return nil
	}
	out := make([]im.OctoSourceCitation, len(in))
	for i, c := range in {
		out[i] = im.OctoSourceCitation{
			KnowledgeBaseID: c.KnowledgeBaseID,
			Repository:      c.Repository,
			URL:             c.URL,
			Path:            c.Path,
			Revision:        c.Revision,
			Citable:         c.Citable,
			Title:           c.Title,
			OfficialRelease: c.OfficialRelease,
		}
	}
	return out
}

func (a *octoBusinessPortAdapter) RecordQualityTurn(ctx context.Context, refs []*types.SearchResult, failed bool) {
	octobusiness.RecordQualityTurn(ctx, refs, failed)
}

func (a *octoBusinessPortAdapter) EncodedQualityTurn(ctx context.Context) string {
	return octobusiness.EncodedQualityTurn(ctx)
}

func (a *octoBusinessPortAdapter) VerifyIMSourceEvidence(ctx context.Context, check im.OctoSourceEvidenceCheck) error {
	err := octobusiness.VerifyIMSourceEvidence(ctx, a.db, octobusiness.SourceEvidenceCheck{
		TenantID:              check.TenantID,
		AllowedKnowledgeBases: check.AllowedKnowledgeBases,
		OpenOriginals:         check.OpenOriginals,
		References:            check.References,
		QualityJSON:           check.QualityJSON,
		RequireSources:        check.RequireSources,
	})
	return fromBusinessError(err)
}

func (a *octoBusinessPortAdapter) WithReportSink(ctx context.Context, sink im.OctoReportSink) context.Context {
	return octobusiness.WithReportSink(ctx, toBusinessReportSink(sink))
}

func (a *octoBusinessPortAdapter) WithFileDeliverySink(
	ctx context.Context, sink im.OctoReportSink, validate func(context.Context) error,
) context.Context {
	return octobusiness.WithFileDeliverySink(ctx, toBusinessReportSink(sink), toBusinessValidator(validate))
}

func (a *octoBusinessPortAdapter) WithFileDeliveryExtraCheck(
	ctx context.Context, check func(context.Context) error,
) context.Context {
	return octobusiness.WithFileDeliveryExtraCheck(ctx, toBusinessValidator(check))
}

func (a *octoBusinessPortAdapter) WithCurrentFileDeliveryAuthority(
	ctx context.Context, general bool,
) (context.Context, error) {
	next, err := octobusiness.WithCurrentFileDeliveryAuthority(ctx, general)
	return next, fromBusinessError(err)
}

func (a *octoBusinessPortAdapter) WithKnowledgeOriginalAuthority(ctx context.Context) (context.Context, error) {
	next, err := octobusiness.WithKnowledgeOriginalAuthority(ctx)
	return next, fromBusinessError(err)
}

func (a *octoBusinessPortAdapter) ValidateFileDeliveryAuthority(ctx context.Context) error {
	return fromBusinessError(octobusiness.ValidateFileDeliveryAuthority(ctx))
}

func (a *octoBusinessPortAdapter) DeliveredTextFiles(ctx context.Context) ([]im.OctoReportArtifact, error) {
	files, err := octobusiness.DeliveredTextFiles(ctx)
	if err != nil {
		return nil, fromBusinessError(err)
	}
	out := make([]im.OctoReportArtifact, len(files))
	for i, f := range files {
		out[i] = fromBusinessReportArtifactValue(f)
	}
	return out, nil
}

func (a *octoBusinessPortAdapter) ClearDeliveredTextFiles(ctx context.Context) {
	octobusiness.ClearDeliveredTextFiles(ctx)
}

func (a *octoBusinessPortAdapter) HasDeliveredFile(ctx context.Context) bool {
	return octobusiness.HasDeliveredFile(ctx)
}

func (a *octoBusinessPortAdapter) WithSessionArtifactsTurn(
	ctx context.Context,
	access func(context.Context, string) (im.OctoSessionArtifactResult, error),
	canList bool,
) context.Context {
	if access == nil {
		return ctx
	}
	wrapped := func(c context.Context, selection string) (octobusiness.SessionArtifactResult, error) {
		res, err := access(c, selection)
		return toBusinessSessionArtifactResult(res), toBusinessError(err)
	}
	return octobusiness.WithSessionArtifactsTurn(ctx, wrapped, canList)
}

func (a *octoBusinessPortAdapter) RunSessionArtifactTools(ctx context.Context) (im.OctoSessionArtifactResult, error) {
	res, err := octobusiness.RunSessionArtifactTools(ctx)
	return fromBusinessSessionArtifactResult(res), fromBusinessError(err)
}

func (a *octoBusinessPortAdapter) BindReportHost(host im.OctoReportHost) {
	if a == nil || a.business == nil {
		return
	}
	if host == nil {
		a.business.ReportPrincipal = nil
		a.business.ReportDelivery = nil
		a.business.BotDeliveryTargets = nil
		a.business.BotVerifyFriend = nil
		a.business.MultiTargetDelivery = nil
		a.business.ResolveOctoUserNames = nil
		a.business.FindOctoUIDsByNickname = nil
		a.business.ManualReplyRecipientName = nil
		a.business.ManualReplyDelivery = nil
		return
	}
	a.business.ReportPrincipal = func(ctx context.Context, schedule octobusiness.ReportSchedule) (context.Context, error) {
		outCtx, err := host.ReportPrincipal(ctx, fromBusinessReportSchedule(schedule))
		return outCtx, toBusinessError(err)
	}
	a.business.ReportDelivery = func(
		ctx context.Context,
		schedule octobusiness.ReportSchedule,
		report *octobusiness.Report,
		file *octobusiness.ReportArtifact,
	) error {
		err := host.ReportDelivery(
			ctx,
			fromBusinessReportSchedule(schedule),
			fromBusinessReport(report),
			fromBusinessReportArtifact(file),
		)
		return toBusinessError(err)
	}
	a.business.BotDeliveryTargets = func(
		ctx context.Context, tenant uint64, channelID string,
	) (*octobusiness.BotDeliveryTargetsResponse, error) {
		res, err := host.BotDeliveryTargets(ctx, tenant, channelID)
		return toBusinessBotDeliveryTargetsResponse(res), toBusinessError(err)
	}
	a.business.BotVerifyFriend = func(
		ctx context.Context, tenant uint64, channelID, uid string,
	) (*octobusiness.BotFriendVerifyResult, error) {
		res, err := host.BotVerifyFriend(ctx, tenant, channelID, uid)
		return toBusinessBotFriendVerifyResult(res), toBusinessError(err)
	}
	a.business.MultiTargetDelivery = func(
		ctx context.Context,
		tenant uint64,
		channelID string,
		target octobusiness.DeliveryTarget,
		runKey string,
		report *octobusiness.Report,
		file *octobusiness.ReportArtifact,
	) (string, error) {
		rcpt, err := host.MultiTargetDelivery(
			ctx,
			tenant,
			channelID,
			fromBusinessDeliveryTarget(target),
			runKey,
			fromBusinessReport(report),
			fromBusinessReportArtifact(file),
		)
		return rcpt, toBusinessError(err)
	}
	a.business.ResolveOctoUserNames = host.ResolveOctoUserNames
	a.business.FindOctoUIDsByNickname = host.FindOctoUIDsByNickname
	a.business.ManualReplyRecipientName = func(
		ctx context.Context, target octobusiness.ManualReplyTarget,
	) (string, error) {
		name, err := host.ManualReplyRecipientName(ctx, fromBusinessManualReplyTarget(target))
		return name, toBusinessError(err)
	}
	a.business.ManualReplyDelivery = func(
		ctx context.Context, target octobusiness.ManualReplyTarget, id, body string,
	) (string, error) {
		rcpt, err := host.DeliverManualReply(ctx, fromBusinessManualReplyTarget(target), id, body)
		return rcpt, toBusinessError(err)
	}
}

func (a *octoBusinessPortAdapter) RenderReportFile(report *im.OctoReport, format string) (*im.OctoReportArtifact, error) {
	if report == nil {
		return nil, im.ErrOctoInvalid
	}
	obReport := toBusinessReport(report)
	file, err := octobusiness.ReportFile(obReport, format)
	if err != nil {
		return nil, fromBusinessError(err)
	}
	return fromBusinessReportArtifact(file), nil
}

func (a *octoBusinessPortAdapter) ValidateReportAuthority(ctx context.Context) error {
	return fromBusinessError(octobusiness.ValidateReportAuthority(ctx))
}

type octoIntegrationPortAdapter struct {
	db        *gorm.DB
	knowledge interfaces.KnowledgeService
}

func newOctoIntegrationPort(db *gorm.DB, knowledge interfaces.KnowledgeService) im.OctoIntegrationPort {
	return &octoIntegrationPortAdapter{db: db, knowledge: knowledge}
}

func (a *octoIntegrationPortAdapter) BoundIMTeam(
	ctx context.Context, tenant uint64, accountID, scopeID, userID, leadAgentID string,
) (*im.OctoTeamTemplate, error) {
	if a == nil || a.db == nil {
		return nil, im.ErrOctoDenied
	}
	team, err := oi.NewStore(a.db).BoundIMTeam(ctx, tenant, accountID, scopeID, userID, leadAgentID)
	if err != nil {
		return nil, fromIntegrationError(err)
	}
	return fromOITeamTemplate(team), nil
}

func (a *octoIntegrationPortAdapter) CallableIMExperts(
	ctx context.Context, tenant uint64, accountID, scopeID, userID string,
) ([]im.OctoInternalExpert, error) {
	if a == nil || a.db == nil {
		return nil, im.ErrOctoDenied
	}
	experts, err := oi.NewStore(a.db).CallableIMExperts(ctx, tenant, accountID, scopeID, userID)
	if err != nil {
		return nil, fromIntegrationError(err)
	}
	out := make([]im.OctoInternalExpert, len(experts))
	for i, e := range experts {
		out[i] = fromOIInternalExpert(e)
	}
	return out, nil
}

func (a *octoIntegrationPortAdapter) ResolveIMExpert(
	ctx context.Context, tenant uint64, accountID, scopeID, userID, id string, revision int64,
) (im.OctoInternalExpert, error) {
	if a == nil || a.db == nil {
		return im.OctoInternalExpert{}, im.ErrOctoDenied
	}
	expert, err := oi.NewStore(a.db).ResolveIMExpert(ctx, tenant, accountID, scopeID, userID, id, revision)
	if err != nil {
		return im.OctoInternalExpert{}, fromIntegrationError(err)
	}
	return fromOIInternalExpert(expert), nil
}

func (a *octoIntegrationPortAdapter) ExpertRestrictions(
	ctx context.Context, tenant uint64, agentID, scopeID string,
) (func(string) bool, string, error) {
	if a == nil || a.db == nil {
		return func(string) bool { return false }, "local_only", im.ErrOctoRelayDenied
	}
	permit, strategy, err := oi.NewStore(a.db).ExpertRestrictions(ctx, tenant, agentID, scopeID)
	return permit, strategy, fromIntegrationError(err)
}

func (a *octoIntegrationPortAdapter) GetScope(
	ctx context.Context, tenant uint64, scopeID string,
) (*im.OctoScopeInfo, error) {
	if a == nil || a.db == nil {
		return nil, im.ErrOctoDenied
	}
	scope, err := oi.NewStore(a.db).Get(ctx, tenant, scopeID)
	if err != nil {
		return nil, fromIntegrationError(err)
	}
	return fromOIScope(scope), nil
}

func (a *octoIntegrationPortAdapter) ListScopesByAccount(
	ctx context.Context, tenant uint64, accountID string,
) ([]im.OctoScopeInfo, error) {
	if a == nil || a.db == nil {
		return nil, im.ErrOctoDenied
	}
	var rows []oi.Scope
	if err := a.db.WithContext(ctx).
		Where("tenant_id = ? AND account_id = ?", tenant, accountID).
		Order("group_id, subarea_id, id").
		Find(&rows).Error; err != nil {
		return nil, fromIntegrationError(err)
	}
	out := make([]im.OctoScopeInfo, len(rows))
	for i := range rows {
		out[i] = *fromOIScope(&rows[i])
	}
	return out, nil
}

func (a *octoIntegrationPortAdapter) EffectiveBindings(
	ctx context.Context, tenant uint64, scopeID string,
) ([]im.OctoEffectiveBinding, error) {
	if a == nil || a.db == nil {
		return nil, im.ErrOctoDenied
	}
	bindings, err := oi.NewStore(a.db).Effective(ctx, tenant, scopeID)
	if err != nil {
		return nil, fromIntegrationError(err)
	}
	out := make([]im.OctoEffectiveBinding, len(bindings))
	for i, b := range bindings {
		out[i] = im.OctoEffectiveBinding{
			CanManage:       b.CanManage,
			KnowledgeBaseID: b.KnowledgeBaseID,
			FromScopeID:     b.FromScopeID,
			Inherited:       b.Inherited,
		}
	}
	return out, nil
}

func (a *octoIntegrationPortAdapter) GetConnection(
	ctx context.Context, tenant uint64, accountID string,
) (*im.OctoConnectionInfo, error) {
	if a == nil || a.db == nil {
		return nil, im.ErrOctoDenied
	}
	var conn oi.Connection
	if err := a.db.WithContext(ctx).
		Where("tenant_id = ? AND account_id = ?", tenant, accountID).
		First(&conn).Error; err != nil {
		return nil, fromIntegrationError(err)
	}
	return &im.OctoConnectionInfo{
		TenantID:              conn.TenantID,
		VerifiedIdentity:      slices.Clone(conn.VerifiedIdentity),
		OpenKnowledgeRevision: conn.OpenKnowledgeRevision,
		AccountID:             conn.AccountID,
		Token:                 conn.Token,
		UpdatedAt:             conn.UpdatedAt,
	}, nil
}

func (a *octoIntegrationPortAdapter) ResolveOpenScope(
	ctx context.Context, conn im.OctoConnectionInfo, channelID, agentID, bot, scopeID string, private bool,
) (*im.OctoOpenScope, error) {
	if a == nil || a.db == nil {
		return nil, im.ErrOctoDenied
	}
	open, err := oi.NewStore(a.db).ResolveOpenScope(ctx, toOIConnection(conn), channelID, agentID, bot, scopeID, private)
	if err != nil {
		return nil, fromIntegrationError(err)
	}
	if open == nil {
		return nil, nil
	}
	return &im.OctoOpenScope{
		Channel: im.OctoOpenChannel{
			AllowOriginalDelivery: open.Channel.AllowOriginalDelivery,
			ChannelID:             open.Channel.ChannelID,
			AgentID:               open.Channel.AgentID,
			AccountID:             open.Channel.AccountID,
			BotUID:                open.Channel.BotUID,
			EmployeeUIDs:          slices.Clone(open.Channel.EmployeeUIDs),
			ScopeIDs:              slices.Clone(open.Channel.ScopeIDs),
			Private:               open.Channel.Private,
		},
		Revision:     open.Revision,
		KnowledgeIDs: slices.Clone(open.KnowledgeIDs),
	}, nil
}

func (a *octoIntegrationPortAdapter) CheckDMFriend(
	ctx context.Context, conn im.OctoConnectionInfo, uid string,
) (bool, error) {
	if !strings.HasPrefix(conn.Token, utils.EncPrefix) {
		return false, fmt.Errorf("%w: %w", im.ErrOctoEncryption, oi.ErrEncryption)
	}
	token, err := utils.DecryptStoredSecret(conn.Token)
	if err != nil {
		return false, fmt.Errorf("%w: %w", im.ErrOctoEncryption, oi.ErrEncryption)
	}
	friend, err := oi.CheckDMFriend(ctx, token, uid, nil)
	return friend, fromIntegrationError(err)
}

func (a *octoIntegrationPortAdapter) CheckOpenOriginal(
	ctx context.Context, tenant uint64, revision, kbID, docID, resourceID string,
) (string, error) {
	if a == nil || a.db == nil {
		return "", im.ErrOctoDenied
	}
	sum, err := oi.NewStore(a.db).CheckOpenOriginal(ctx, tenant, revision, kbID, docID, resourceID)
	return sum, fromIntegrationError(err)
}

func (a *octoIntegrationPortAdapter) ReadOriginal(
	ctx context.Context, k *types.Knowledge, index int, stage io.Writer,
) (types.KnowledgeOriginalRef, error) {
	if a == nil || a.db == nil || a.knowledge == nil {
		return types.KnowledgeOriginalRef{}, im.ErrOctoDenied
	}
	ref, err := oi.NewStore(a.db).ReadOriginal(ctx, a.knowledge, k, index, stage)
	return ref, fromIntegrationError(err)
}

func (a *octoIntegrationPortAdapter) ResolveExternalAccess(
	ctx context.Context, req im.OctoExternalAccessRequest,
) (im.OctoExternalAccessDecision, error) {
	var store *oi.Store
	if a != nil && a.db != nil {
		store = oi.NewStore(a.db)
	}
	decision, err := store.ResolveExternalAccess(ctx, oi.ExternalAccessRequest{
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
		Scope:               toOIScope(req.Scope),
		ChannelPolicyCheck:  req.ChannelPolicyCheck,
		IncludeAdminTargets: req.IncludeAdminTargets,
		SkipTargetScan:      req.SkipTargetScan,
	})
	return fromOIExternalAccessDecision(decision), fromIntegrationError(err)
}

func (a *octoIntegrationPortAdapter) LeadRelayQuestion(original, proposed string) (string, bool) {
	return oi.LeadRelayQuestion(original, proposed)
}

func (a *octoIntegrationPortAdapter) RequiresIntactMandate(original, proposed string) bool {
	return oi.RequiresIntactMandate(original, proposed)
}

func (a *octoIntegrationPortAdapter) IndependentLeadTasks(original, left, intentA, right, intentB string) bool {
	return oi.IndependentLeadTasks(original, left, intentA, right, intentB)
}

func toBusinessError(err error) error {
	if err == nil {
		return nil
	}
	var access im.OctoReportAccessError
	if errors.As(err, &access) {
		return octobusiness.ReportAccessError(string(access))
	}
	if im.IsOctoDeniedError(err) {
		return fmt.Errorf("%s: %w", err.Error(), octobusiness.ErrDenied)
	}
	if errors.Is(err, im.ErrOctoInvalid) {
		return fmt.Errorf("%s: %w", err.Error(), octobusiness.ErrInvalid)
	}
	return err
}

func fromBusinessError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, octobusiness.ErrDenied) {
		return fmt.Errorf("%w: %w", im.ErrOctoDenied, err)
	}
	if errors.Is(err, octobusiness.ErrInvalid) {
		return fmt.Errorf("%w: %w", im.ErrOctoInvalid, err)
	}
	return err
}

func fromIntegrationError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, oi.ErrRelayDenied):
		return fmt.Errorf("%w: %w", im.ErrOctoRelayDenied, err)
	case errors.Is(err, oi.ErrRelayRevoked):
		return fmt.Errorf("%w: %w", im.ErrOctoRelayRevoked, err)
	case errors.Is(err, oi.ErrRelayNotSent):
		return fmt.Errorf("%w: %w", im.ErrOctoRelayNotSent, err)
	case errors.Is(err, oi.ErrPlatform):
		return fmt.Errorf("%w: %w", im.ErrOctoPlatform, err)
	case errors.Is(err, oi.ErrEncryption):
		return fmt.Errorf("%w: %w", im.ErrOctoEncryption, err)
	case errors.Is(err, oi.ErrInvalid):
		return fmt.Errorf("%w: %w", im.ErrOctoInvalid, err)
	default:
		return err
	}
}

func toBusinessPrincipal(p im.OctoPrincipal) octobusiness.Principal {
	attachments := make([]octobusiness.Attachment, len(p.Attachments))
	for i, att := range p.Attachments {
		attachments[i] = octobusiness.Attachment{Name: att.Name, URL: att.URL, Type: att.Type}
	}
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
		Attachments:               attachments,
		KnowledgeBaseIDs:          slices.Clone(p.KnowledgeBaseIDs),
		ManageKnowledgeBaseIDs:    slices.Clone(p.ManageKnowledgeBaseIDs),
		ReadIssueScopeIDs:         slices.Clone(p.ReadIssueScopeIDs),
		ReadIssueKnowledgeBaseIDs: slices.Clone(p.ReadIssueKnowledgeBaseIDs),
		CanManageScope:            p.CanManageScope,
		IsDirect:                  p.IsDirect,
		Console:                   p.Console,
	}
	if p.Validate != nil {
		validate := p.Validate
		out.Validate = func(ctx context.Context) (octobusiness.Principal, error) {
			fresh, err := validate(ctx)
			if err != nil {
				return octobusiness.Principal{}, toBusinessError(err)
			}
			return toBusinessPrincipal(fresh), nil
		}
	}
	return out
}

func fromBusinessPrincipal(p octobusiness.Principal) im.OctoPrincipal {
	attachments := make([]im.OctoAttachment, len(p.Attachments))
	for i, att := range p.Attachments {
		attachments[i] = im.OctoAttachment{Name: att.Name, URL: att.URL, Type: att.Type}
	}
	out := im.OctoPrincipal{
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
		Attachments:               attachments,
		KnowledgeBaseIDs:          slices.Clone(p.KnowledgeBaseIDs),
		ManageKnowledgeBaseIDs:    slices.Clone(p.ManageKnowledgeBaseIDs),
		ReadIssueScopeIDs:         slices.Clone(p.ReadIssueScopeIDs),
		ReadIssueKnowledgeBaseIDs: slices.Clone(p.ReadIssueKnowledgeBaseIDs),
		CanManageScope:            p.CanManageScope,
		IsDirect:                  p.IsDirect,
		Console:                   p.Console,
	}
	if p.Validate != nil {
		validate := p.Validate
		out.Validate = func(ctx context.Context) (im.OctoPrincipal, error) {
			fresh, err := validate(ctx)
			if err != nil {
				return im.OctoPrincipal{}, fromBusinessError(err)
			}
			return fromBusinessPrincipal(fresh), nil
		}
	}
	return out
}

func toBusinessReportSink(sink im.OctoReportSink) octobusiness.ReportSink {
	if sink == nil {
		return nil
	}
	return func(ctx context.Context, file *octobusiness.ReportArtifact) error {
		dto := fromBusinessReportArtifact(file)
		err := toBusinessError(sink(ctx, dto))
		if file != nil && dto != nil {
			file.Name = dto.Name
		}
		return err
	}
}

func toBusinessValidator(validate func(context.Context) error) func(context.Context) error {
	if validate == nil {
		return nil
	}
	return func(ctx context.Context) error {
		return toBusinessError(validate(ctx))
	}
}

func fromBusinessReportArtifact(file *octobusiness.ReportArtifact) *im.OctoReportArtifact {
	if file == nil {
		return nil
	}
	out := fromBusinessReportArtifactValue(*file)
	return &out
}

func fromBusinessReportArtifactValue(file octobusiness.ReportArtifact) im.OctoReportArtifact {
	return im.OctoReportArtifact{
		Name:        file.Name,
		Content:     file.Content,
		ContentType: file.ContentType,
	}
}

func fromBusinessReport(report *octobusiness.Report) *im.OctoReport {
	if report == nil {
		return nil
	}
	var counts map[string]int64
	if report.Counts != nil {
		counts = make(map[string]int64, len(report.Counts))
		for k, v := range report.Counts {
			counts[k] = v
		}
	}
	return &im.OctoReport{
		Counts:      counts,
		Total:       report.Total,
		Truncated:   report.Truncated,
		From:        report.From,
		To:          report.To,
		GeneratedAt: report.GeneratedAt,
		Scope:       report.Scope,
		Notice:      report.Notice,
		Opaque:      report,
	}
}

func toBusinessReport(report *im.OctoReport) *octobusiness.Report {
	if report == nil {
		return nil
	}
	if orig, ok := report.Opaque.(*octobusiness.Report); ok && orig != nil {
		return orig
	}
	var counts map[string]int64
	if report.Counts != nil {
		counts = make(map[string]int64, len(report.Counts))
		for k, v := range report.Counts {
			counts[k] = v
		}
	}
	return &octobusiness.Report{
		Counts:      counts,
		Total:       report.Total,
		Truncated:   report.Truncated,
		From:        report.From,
		To:          report.To,
		GeneratedAt: report.GeneratedAt,
		Scope:       report.Scope,
		Notice:      report.Notice,
	}
}

func fromBusinessDeliveryTarget(t octobusiness.DeliveryTarget) im.OctoDeliveryTarget {
	return im.OctoDeliveryTarget{
		Key:          t.Key,
		Kind:         t.Kind,
		GroupID:      t.GroupID,
		SubareaID:    t.SubareaID,
		UID:          t.UID,
		Label:        t.Label,
		ChannelKind:  t.ChannelKind,
		BoundKBCount: t.BoundKBCount,
		Inherited:    t.Inherited,
	}
}

func fromBusinessReportSchedule(s octobusiness.ReportSchedule) im.OctoReportSchedule {
	targets := make([]im.OctoDeliveryTarget, len(s.DeliveryTargets))
	for i, t := range s.DeliveryTargets {
		targets[i] = fromBusinessDeliveryTarget(t)
	}
	return im.OctoReportSchedule{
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
		DeliveryTargets:     targets,
		Manual:              s.Manual,
	}
}

func toBusinessBotDeliveryTargetsResponse(res *im.OctoBotDeliveryTargetsResponse) *octobusiness.BotDeliveryTargetsResponse {
	if res == nil {
		return nil
	}
	groups := make([]octobusiness.BotDeliveryGroup, len(res.Groups))
	for i, g := range res.Groups {
		groups[i] = octobusiness.BotDeliveryGroup{
			Key:          g.Key,
			GroupID:      g.GroupID,
			SubareaID:    g.SubareaID,
			Kind:         g.Kind,
			Label:        g.Label,
			BoundKBCount: g.BoundKBCount,
			Inherited:    g.Inherited,
		}
	}
	dm := make([]octobusiness.BotDMCandidate, len(res.DMCandidates))
	for i, c := range res.DMCandidates {
		dm[i] = octobusiness.BotDMCandidate{
			UID:    c.UID,
			Name:   c.Name,
			Source: c.Source,
		}
	}
	return &octobusiness.BotDeliveryTargetsResponse{
		ChannelID:    res.ChannelID,
		AccountID:    res.AccountID,
		BotName:      res.BotName,
		Groups:       groups,
		DMCandidates: dm,
	}
}

func toBusinessBotFriendVerifyResult(res *im.OctoBotFriendVerifyResult) *octobusiness.BotFriendVerifyResult {
	if res == nil {
		return nil
	}
	return &octobusiness.BotFriendVerifyResult{
		OK:            res.OK,
		UID:           res.UID,
		Name:          res.Name,
		IsCreator:     res.IsCreator,
		ReasonCode:    res.ReasonCode,
		ReasonMessage: res.ReasonMessage,
		SuggestedBots: slices.Clone(res.SuggestedBots),
	}
}

func fromBusinessManualReplyTarget(t octobusiness.ManualReplyTarget) im.OctoManualReplyTarget {
	return im.OctoManualReplyTarget{
		TenantID:     t.TenantID,
		ChannelID:    t.ChannelID,
		ScopeID:      t.ScopeID,
		AccountID:    t.AccountID,
		LibraryID:    t.LibraryID,
		InboxID:      t.InboxID,
		SourceDigest: t.SourceDigest,
		IsDirect:     t.IsDirect,
	}
}

func toBusinessSessionArtifactResult(res im.OctoSessionArtifactResult) octobusiness.SessionArtifactResult {
	files := make([]octobusiness.SessionArtifact, len(res.Files))
	for i, f := range res.Files {
		files[i] = octobusiness.SessionArtifact{
			Number: f.Number,
			Name:   f.Name,
			Bytes:  f.Bytes,
			State:  f.State,
		}
	}
	return octobusiness.SessionArtifactResult{
		Uncertain:      res.Uncertain,
		Accepted:       res.Accepted,
		Files:          files,
		ExpiresAt:      res.ExpiresAt,
		Selection:      res.Selection,
		SelectionUntil: res.SelectionUntil,
		Message:        res.Message,
	}
}

func fromBusinessSessionArtifactResult(res octobusiness.SessionArtifactResult) im.OctoSessionArtifactResult {
	files := make([]im.OctoSessionArtifact, len(res.Files))
	for i, f := range res.Files {
		files[i] = im.OctoSessionArtifact{
			Number: f.Number,
			Name:   f.Name,
			Bytes:  f.Bytes,
			State:  f.State,
		}
	}
	return im.OctoSessionArtifactResult{
		Uncertain:      res.Uncertain,
		Accepted:       res.Accepted,
		Files:          files,
		ExpiresAt:      res.ExpiresAt,
		Selection:      res.Selection,
		SelectionUntil: res.SelectionUntil,
		Message:        res.Message,
	}
}

func fromOITeamTemplate(team *oi.TeamTemplate) *im.OctoTeamTemplate {
	if team == nil {
		return nil
	}
	var experts map[string]im.OctoTeamExpertRef
	if team.Experts != nil {
		experts = make(map[string]im.OctoTeamExpertRef, len(team.Experts))
		for k, v := range team.Experts {
			experts[k] = im.OctoTeamExpertRef{ID: v.ID, Revision: v.Revision}
		}
	}
	var grants []im.OctoTeamIMGrant
	if team.IMGrants != nil {
		grants = make([]im.OctoTeamIMGrant, len(team.IMGrants))
		for i, g := range team.IMGrants {
			grants[i] = im.OctoTeamIMGrant{
				AccountID: g.AccountID,
				ScopeID:   g.ScopeID,
				UserID:    g.UserID,
			}
		}
	}
	var fixed *im.OctoFixedTeam
	if team.FixedTeam != nil {
		fixed = &im.OctoFixedTeam{
			CoordinatorAgentID: team.FixedTeam.CoordinatorAgentID,
			Scenario:           team.FixedTeam.Scenario,
			Instructions:       team.FixedTeam.Instructions,
			Seats:              slices.Clone(team.FixedTeam.Seats),
		}
	}
	return &im.OctoTeamTemplate{
		ID:          team.ID,
		Revision:    team.Revision,
		Name:        team.Name,
		LeadAgentID: team.LeadAgentID,
		Shared:      team.Shared,
		Owned:       team.Owned,
		Config:      *team.Config.Clone(),
		Experts:     experts,
		IMGrants:    grants,
		FixedTeam:   fixed,
	}
}

func fromOIInternalExpert(e oi.InternalExpert) im.OctoInternalExpert {
	return im.OctoInternalExpert{
		ID:               e.ID,
		AgentID:          e.AgentID,
		Name:             e.Name,
		Responsibility:   e.Responsibility,
		PositiveExamples: slices.Clone(e.PositiveExamples),
		NegativeExamples: slices.Clone(e.NegativeExamples),
		KnowledgeBaseIDs: slices.Clone(e.KnowledgeBaseIDs),
		AllowDelegation:  e.AllowDelegation,
		Revision:         e.Revision,
		AgentVersion:     e.AgentVersion,
		ModelID:          e.ModelID,
		Skills:           slices.Clone(e.Skills),
	}
}

func fromOIScope(s *oi.Scope) *im.OctoScopeInfo {
	if s == nil {
		return nil
	}
	return &im.OctoScopeInfo{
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

func toOIScope(s *im.OctoScopeInfo) *oi.Scope {
	if s == nil {
		return nil
	}
	return &oi.Scope{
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

func toOIConnection(c im.OctoConnectionInfo) oi.Connection {
	return oi.Connection{
		TenantID:              c.TenantID,
		VerifiedIdentity:      slices.Clone(c.VerifiedIdentity),
		OpenKnowledgeRevision: c.OpenKnowledgeRevision,
		AccountID:             c.AccountID,
		Token:                 c.Token,
		UpdatedAt:             c.UpdatedAt,
	}
}

func fromOIExternalAccessDecision(d oi.ExternalAccessDecision) im.OctoExternalAccessDecision {
	toTargets := func(in []oi.ExternalAccessTarget) []im.OctoExternalAccessTarget {
		if in == nil {
			return nil
		}
		out := make([]im.OctoExternalAccessTarget, len(in))
		for i, t := range in {
			out[i] = im.OctoExternalAccessTarget{
				ID:        t.ID,
				Name:      t.Name,
				ShortName: t.ShortName,
				Reason:    t.Reason,
				Responded: t.Responded,
			}
		}
		return out
	}
	return im.OctoExternalAccessDecision{
		Enabled:             d.Enabled,
		PrimaryBlocker:      d.PrimaryBlocker,
		FixPath:             d.FixPath,
		Strategy:            d.Strategy,
		TextOnlyMode:        d.TextOnlyMode,
		AttachmentsStripped: d.AttachmentsStripped,
		AllowedTargets:      toTargets(d.AllowedTargets),
		BlockedTargets:      toTargets(d.BlockedTargets),
	}
}
