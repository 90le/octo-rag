package im

import (
	"context"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

// octoRelayUnavailableReason inspects Octo channel, agent external-choice,
// strategy, and target cooldown state via octointegration without introducing
// a reverse dependency from shared channels code (internal/im/product_relay.go).
func octoRelayUnavailableReason(req *qaRequest) (code, hint string, resolved bool) {
	if req == nil || req.octoBinding == nil {
		return "", "", false
	}
	b := req.octoBinding
	hasDB := b.service != nil && b.service.db != nil
	var store *oi.Store
	checkCtx := context.Background()
	if hasDB {
		store = oi.NewStore(b.service.db)
		var ch IMChannel
		if err := b.service.db.WithContext(checkCtx).
			Where("id = ? AND tenant_id = ? AND platform = ? AND enabled = ?", b.channelID, b.tenantID, string(platformOcto), true).
			Take(&ch).Error; err == nil {
			if OctoTeamPolicyFor(&ch).Mode == types.CollaborationModeOff {
				return tools.ReasonChannelDisabled, "当前 IM 渠道已关闭协作，请在渠道设置中开启协作模式。", true
			}
		}
	}
	if req.agent != nil && req.agent.Config.Collaboration != nil && req.agent.Config.Collaboration.Mode == types.CollaborationModeOff {
		if store != nil {
			if !store.ExternalChoiceAllowed(checkCtx, b.tenantID, b.agentID, req.agent.Config.Collaboration) {
				return tools.ReasonExternalChoiceDisabled, "当前智能体已关闭协同，且尚未独立开启外部咨询授权。", true
			}
		} else {
			return tools.ReasonPolicyDisabled, "当前智能体已关闭协同与外部转询策略。", true
		}
	}
	if req.scope == nil || len(req.scope.KnowledgeBaseIDs) == 0 {
		return tools.ReasonNoAuthorizedTargets, "当前范围没有已授权的外部产品助手。", true
	}
	if store != nil {
		if _, strategy, err := store.ExpertRestrictions(checkCtx, b.tenantID, b.agentID, b.scopeID); err == nil && strategy == "local_only" {
			return tools.ReasonLocalOnly, "当前范围或智能体策略限定为仅本地回答（local_only）。", true
		}
		if avail, err := store.RelayTargetAvailability(checkCtx, b.tenantID, b.agentID, b.scopeID); err == nil {
			switch {
			case avail.EnabledCount == 0:
				return tools.ReasonNoAuthorizedTargets, "当前工作区尚未启用任何外部产品助手。", true
			case avail.MatchingCount == 0:
				return tools.ReasonNoAuthorizedTargets, "当前范围没有已授权的外部产品助手。", true
			case avail.CoolingCount >= avail.MatchingCount:
				return tools.ReasonTargetCooldown, "当前范围已授权的外部产品助手暂时处于故障冷却中，请稍后再试。", true
			}
		}
	}
	return "", "", false
}
