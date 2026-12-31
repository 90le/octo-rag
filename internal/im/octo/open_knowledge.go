package octo

import (
	"encoding/json"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

type completeMembers []groupMember

type groupMember struct {
	UID      string          `json:"uid"`
	Name     string          `json:"name"`
	Robot    json.RawMessage `json:"robot"`
	BotAdmin json.RawMessage `json:"bot_admin"`
	Role     json.RawMessage `json:"role"`
}

func applyResolvedScope(scope *im.ExecutionScope, resolved types.IMEffectiveScope, config map[string]any, private bool) {
	scope.KnowledgeBaseIDs = resolved.QueryKnowledgeBaseIDs
	scope.OriginalKnowledgeBaseIDs = resolved.OriginalKnowledgeBaseIDs
	scope.ManageKnowledgeBaseIDs = resolved.ManageKnowledgeBaseIDs
	scope.OriginalAudience = nil
	scope.OpenOriginals = ""
	scope.AllowOriginalDelivery = false
	if len(scope.OriginalKnowledgeBaseIDs) > 0 {
		scope.OpenOriginals = types.IMOriginalsLiveMode
		scope.AllowOriginalDelivery = !octointegration.OriginalDeliveryBlocked(config, private)
	}
}

// Native thread membership may omit the robot flag. In that case rely on
// the verified parent group to exclude bots from pickup recipients.
func originalAudience(bot string, parent, audience []groupMember, thread bool) []string {
	isHuman := func(m groupMember) bool {
		return string(m.Robot) == "0" || string(m.Robot) == "false"
	}
	members := make(map[string]bool, len(parent))
	disqualified := make(map[string]bool)
	for _, m := range parent {
		if m.UID == "" {
			continue
		}
		members[m.UID] = true
		if !isHuman(m) {
			disqualified[m.UID] = true
		}
	}
	// A conflicting flag anywhere in either response overrides a human
	// flag, including when the conflicting entry comes after the first match.
	for _, m := range audience {
		if m.UID != "" && !isHuman(m) && !(thread && len(m.Robot) == 0) {
			disqualified[m.UID] = true
		}
	}
	seen := make(map[string]bool)
	var ids []string
	for _, m := range audience {
		if m.UID != bot && members[m.UID] && !disqualified[m.UID] && !seen[m.UID] {
			seen[m.UID] = true
			ids = append(ids, m.UID)
		}
	}
	return ids
}
