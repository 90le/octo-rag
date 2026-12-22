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
	scope.KnowledgeBaseIDs = slices.Clone(open.KnowledgeIDs)
	scope.Revision += ":open:" + open.Revision
	scope.OpenOriginals = types.IMOriginals{}
	for _, f := range open.Files {
		if f.ResourceID != "" && f.SHA256 != "" {
			scope.OpenOriginals[f.KnowledgeID] = types.IMOriginal{ResourceID: f.ResourceID, SHA256: f.SHA256}
		}
	}
}
