package octo

import (
	"encoding/json"
	"slices"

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

func openAudience(scope *octointegration.OpenScope, uid string, members []groupMember) bool {
	if uid == "" || uid == scope.Channel.BotUID || !slices.Contains(scope.Channel.EmployeeUIDs, uid) {
		return false
	}
	if members == nil {
		return scope.Channel.Private
	}
	seen := map[string]bool{}
	for _, m := range members {
		if m.UID == "" || seen[m.UID] {
			return false
		}
		seen[m.UID] = true
		if m.UID == scope.Channel.BotUID && flag(m.Robot) {
			continue
		}
		if (string(m.Robot) != "0" && string(m.Robot) != "false") || !slices.Contains(scope.Channel.EmployeeUIDs, m.UID) {
			return false
		}
	}
	return seen[uid]
}

func applyOpen(scope *im.ExecutionScope, open *octointegration.OpenScope) {
	if open == nil {
		return
	}
	resolved := types.ResolveIMEffectiveScope(scopeInput(scope.KnowledgeBaseIDs, scope.ManageKnowledgeBaseIDs, open))
	applyResolvedScope(scope, resolved, open)
}

func scopeInput(bound, managed []string, open *octointegration.OpenScope) types.IMEffectiveScopeInput {
	in := types.IMEffectiveScopeInput{BoundQueryIDs: bound, ManageIDs: managed, HasOpenScope: open != nil}
	if open != nil {
		in.OpenQueryIDs = open.KnowledgeIDs
	}
	return in
}

func applyResolvedScope(scope *im.ExecutionScope, resolved types.IMEffectiveScope, open *octointegration.OpenScope) {
	scope.KnowledgeBaseIDs = resolved.QueryKnowledgeBaseIDs
	scope.OriginalKnowledgeBaseIDs = resolved.OriginalKnowledgeBaseIDs
	scope.ManageKnowledgeBaseIDs = resolved.ManageKnowledgeBaseIDs
	if open == nil {
		return
	}
	scope.Revision += ":open:" + open.Revision
	scope.OpenOriginals = open.Revision
}

// validOpenThread requires every subarea member to be in the already verified
// parent roster. The native thread endpoint can omit the robot flag.
func validOpenThread(open *octointegration.OpenScope, parent, thread []groupMember) bool {
	group := map[string]bool{}
	for _, member := range parent {
		group[member.UID] = true
	}
	seen := map[string]bool{}
	for _, m := range thread {
		if !group[m.UID] || seen[m.UID] || m.UID == "" {
			return false
		}
		seen[m.UID] = true
		if m.UID == open.Channel.BotUID {
			if len(m.Robot) > 0 && !flag(m.Robot) {
				return false
			}
			continue
		}
		if !slices.Contains(open.Channel.EmployeeUIDs, m.UID) || (len(m.Robot) > 0 && string(m.Robot) != "false" && string(m.Robot) != "0") {
			return false
		}
	}
	return len(seen) > 0
}
