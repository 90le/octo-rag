package im

import (
	"context"
)

type reportSender interface {
	ReportContext(context.Context, OctoReportSchedule) (context.Context, error)
	DeliverReport(
		context.Context,
		OctoReportSchedule,
		*OctoReport,
		*OctoReportArtifact,
	) error
}

type multiTargetReportSender interface {
	ListBotDeliveryTargets(context.Context, uint64) (*OctoBotDeliveryTargetsResponse, error)
	VerifyBotFriend(context.Context, uint64, string) (*OctoBotFriendVerifyResult, error)
	DeliverReportToTarget(
		context.Context,
		uint64,
		OctoDeliveryTarget,
		string,
		*OctoReport,
		*OctoReportArtifact,
	) (string, error)
	ResolveUserNames(context.Context, uint64, []string) map[string]string
	FindCachedUIDsByNickname(uint64, string) []string
}

type manualReplySender interface {
	ManualReplyRecipientName(context.Context, OctoManualReplyTarget) (string, error)
	DeliverManualReply(context.Context, OctoManualReplyTarget, string, string) (string, error)
}

type octoReportHost struct {
	service *Service
}

// ConfigureOctoReports binds this Service as the IM report delivery host on the
// configured OctoBusinessPort.
func (s *Service) ConfigureOctoReports() {
	if s == nil {
		return
	}
	s.businessPort().BindReportHost(&octoReportHost{service: s})
}

func (h *octoReportHost) lookup(schedule OctoReportSchedule) (reportSender, error) {
	if h == nil || h.service == nil {
		return nil, ReportAccessError("channel")
	}
	a, ch, ok := h.service.GetChannelAdapter(schedule.ChannelID)
	if !ok || ch.TenantID != schedule.TenantID || ch.Platform != "octo" || !ch.Enabled {
		return nil, ReportAccessError("channel")
	}
	r, ok := a.(reportSender)
	if !ok {
		return nil, ReportAccessError("channel")
	}
	return r, nil
}

func (h *octoReportHost) lookupMulti(tenant uint64, channelID string) (multiTargetReportSender, error) {
	if h == nil || h.service == nil {
		return nil, ReportAccessError("channel")
	}
	a, ch, ok := h.service.GetChannelAdapter(channelID)
	if !ok || ch.TenantID != tenant || ch.Platform != "octo" || !ch.Enabled {
		return nil, ReportAccessError("channel")
	}
	m, ok := a.(multiTargetReportSender)
	if !ok {
		return nil, ReportAccessError("channel")
	}
	return m, nil
}

func (h *octoReportHost) findManualSender(target OctoManualReplyTarget) (manualReplySender, error) {
	if h == nil || h.service == nil {
		return nil, ErrOctoDenied
	}
	a, ch, ok := h.service.GetChannelAdapter(target.ChannelID)
	if !ok || ch.TenantID != target.TenantID || ch.Platform != "octo" || !ch.Enabled {
		return nil, ErrOctoDenied
	}
	sender, ok := a.(manualReplySender)
	if !ok {
		return nil, ErrOctoDenied
	}
	return sender, nil
}

func (h *octoReportHost) ReportPrincipal(ctx context.Context, schedule OctoReportSchedule) (context.Context, error) {
	r, err := h.lookup(schedule)
	if err != nil {
		return nil, err
	}
	return r.ReportContext(ctx, schedule)
}

func (h *octoReportHost) ReportDelivery(
	ctx context.Context, schedule OctoReportSchedule, report *OctoReport, file *OctoReportArtifact,
) error {
	r, err := h.lookup(schedule)
	if err != nil {
		return err
	}
	return r.DeliverReport(ctx, schedule, report, file)
}

func (h *octoReportHost) BotDeliveryTargets(
	ctx context.Context, tenant uint64, channelID string,
) (*OctoBotDeliveryTargetsResponse, error) {
	m, err := h.lookupMulti(tenant, channelID)
	if err != nil {
		return nil, err
	}
	return m.ListBotDeliveryTargets(ctx, tenant)
}

func (h *octoReportHost) BotVerifyFriend(
	ctx context.Context, tenant uint64, channelID, uid string,
) (*OctoBotFriendVerifyResult, error) {
	m, err := h.lookupMulti(tenant, channelID)
	if err != nil {
		return nil, err
	}
	return m.VerifyBotFriend(ctx, tenant, uid)
}

func (h *octoReportHost) MultiTargetDelivery(
	ctx context.Context, tenant uint64, channelID string, target OctoDeliveryTarget,
	runKey string, report *OctoReport, file *OctoReportArtifact,
) (string, error) {
	m, err := h.lookupMulti(tenant, channelID)
	if err != nil {
		return "", err
	}
	return m.DeliverReportToTarget(ctx, tenant, target, runKey, report, file)
}

func (h *octoReportHost) ResolveOctoUserNames(
	ctx context.Context, tenant uint64, channelID string, uids []string,
) map[string]string {
	if h == nil || h.service == nil || h.service.db == nil || len(uids) == 0 {
		return nil
	}
	if channelID != "" {
		if m, err := h.lookupMulti(tenant, channelID); err == nil {
			return m.ResolveUserNames(ctx, tenant, uids)
		}
	}
	channels, err := h.service.ListChannelsByTenant(ctx, tenant)
	if err != nil {
		return nil
	}
	for _, ch := range channels {
		if ch.Platform != "octo" || !ch.Enabled {
			continue
		}
		if m, err := h.lookupMulti(tenant, ch.ID); err == nil {
			return m.ResolveUserNames(ctx, tenant, uids)
		}
	}
	return nil
}

func (h *octoReportHost) FindOctoUIDsByNickname(tenant uint64, keyword string) []string {
	if h == nil || h.service == nil || h.service.db == nil {
		return nil
	}
	channels, err := h.service.ListChannelsByTenant(context.Background(), tenant)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, ch := range channels {
		if ch.Platform != "octo" || !ch.Enabled {
			continue
		}
		if m, err := h.lookupMulti(tenant, ch.ID); err == nil {
			for _, uid := range m.FindCachedUIDsByNickname(tenant, keyword) {
				if !seen[uid] {
					seen[uid] = true
					out = append(out, uid)
				}
			}
		}
	}
	return out
}

func (h *octoReportHost) ManualReplyRecipientName(
	ctx context.Context, target OctoManualReplyTarget,
) (string, error) {
	sender, err := h.findManualSender(target)
	if err != nil {
		return "", err
	}
	return sender.ManualReplyRecipientName(ctx, target)
}

func (h *octoReportHost) DeliverManualReply(
	ctx context.Context, target OctoManualReplyTarget, id, body string,
) (string, error) {
	sender, err := h.findManualSender(target)
	if err != nil {
		return "", err
	}
	return sender.DeliverManualReply(ctx, target, id, body)
}
