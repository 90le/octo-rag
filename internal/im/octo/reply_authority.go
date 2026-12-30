package octo

import (
	"encoding/json"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
)

func encodeAuthority(scope *im.ExecutionScope) string { b, _ := json.Marshal(scope); return string(b) }

func permitsScopeRevision(oldRev, curRev string) bool {
	if oldRev == curRev {
		return true
	}
	oldBase, oldSuffix, oldOpen := strings.Cut(oldRev, ":open:")
	curBase, curSuffix, curOpen := strings.Cut(curRev, ":open:")
	if strings.TrimSpace(oldBase) == "" || oldBase != curBase {
		return false
	}
	if oldOpen && (!curOpen || strings.TrimSpace(oldSuffix) == "") {
		return false
	}
	if curOpen && strings.TrimSpace(curSuffix) == "" {
		return false
	}
	return true
}

// Successful management can add a KB or remove only its query binding while
// retaining the administrator's asset grant. That must not hide the receipt.
// Loss of any knowledge used to produce an answer still rejects deferred output.
func permitsReply(authority string, current *im.ExecutionScope) bool {
	var old im.ExecutionScope
	if authority == "" || current == nil || json.Unmarshal([]byte(authority), &old) != nil {
		return false
	}
	if old.AccountID != current.AccountID || old.ScopeID != current.ScopeID ||
		!permitsScopeRevision(old.Revision, current.Revision) {
		return false
	}
	if (old.OpenOriginals != "" || len(old.OriginalKnowledgeBaseIDs) > 0) &&
		(strings.TrimSpace(current.OpenOriginals) == "" || !subset(old.OriginalKnowledgeBaseIDs, current.OriginalKnowledgeBaseIDs)) {
		return false
	}
	// An answer may contain external evidence fetched while this grant existed.
	// Do not deliver it after an administrator revokes public web access.
	if old.AllowPublicWeb && !current.AllowPublicWeb {
		return false
	}
	if old.AllowProject && !current.AllowProject {
		return false
	}
	if strings.HasPrefix(old.ScopeID, "dm:") && ((old.AllowSandboxShell && !current.AllowSandboxShell) ||
		(old.AllowSandboxSkills && !current.AllowSandboxSkills)) {
		return false
	}
	// Administrative catalog reads can contain unpublished draft bodies even
	// when public query access is unchanged. Conservatively retain every original
	// management grant through delivery; a query binding cannot replace it.
	if (old.CanManageScope && !current.CanManageScope) || !subset(old.ManageKnowledgeBaseIDs, current.ManageKnowledgeBaseIDs) {
		return false
	}
	knowledge := append(append([]string(nil), current.KnowledgeBaseIDs...), current.ManageKnowledgeBaseIDs...)
	if !subset(old.KnowledgeBaseIDs, knowledge) || !subset(old.ReadIssueScopeIDs, current.ReadIssueScopeIDs) {
		return false
	}
	issueKnowledge := append(append([]string(nil), current.KnowledgeBaseIDs...), current.ReadIssueKnowledgeBaseIDs...)
	return subset(old.ReadIssueKnowledgeBaseIDs, issueKnowledge)
}

func subset(need, available []string) bool {
	set := map[string]bool{}
	for _, id := range available {
		set[id] = true
	}
	for _, id := range need {
		if !set[id] {
			return false
		}
	}
	return true
}
