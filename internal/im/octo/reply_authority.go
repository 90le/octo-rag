package octo

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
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

// Only a native confirmation of this sender's completed operation can
// account for a removed binding. Never use the original question as proof.
func completedUnbindKB(ctx context.Context, db *gorm.DB, tenant uint64, channel string, msg *im.IncomingMessage, scope *im.ExecutionScope) string {
	id, cancel, ok := octobusiness.Confirmation(msg.Extra["octo_command_text"])
	if !ok || cancel || msg.MessageID == "" {
		return ""
	}
	var op octobusiness.Proposal
	err := db.WithContext(ctx).Where("tenant_id = ? AND channel_id = ? AND account_id = ? AND scope_id = ? AND user_id = ?",
		tenant, channel, scope.AccountID, scope.ScopeID, msg.UserID).
		Where("id = ? AND action = ? AND status = ?", id, "unbind", "completed").Take(&op).Error
	if err != nil || op.SourceMessageID == msg.MessageID || !slices.Contains(scope.ManageKnowledgeBaseIDs, op.KnowledgeBaseID) {
		return ""
	}
	return op.KnowledgeBaseID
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
	// The confirmation has no document body. Exempt only the binding it
	// removed, never another KB, a normal answer or a file delivery.
	if id := current.CompletedUnbindKB; id != "" && old.CanManageScope && current.CanManageScope &&
		types.IsIMOriginalsLiveMode(old.OpenOriginals) && slices.Contains(old.ManageKnowledgeBaseIDs, id) &&
		slices.Contains(old.OriginalKnowledgeBaseIDs, id) && !slices.Contains(current.KnowledgeBaseIDs, id) {
		old.OriginalKnowledgeBaseIDs = slices.DeleteFunc(old.OriginalKnowledgeBaseIDs, func(kb string) bool { return kb == id })
		if len(old.OriginalKnowledgeBaseIDs) == 0 && len(current.KnowledgeBaseIDs) == 0 {
			old.OpenOriginals = ""
			old.AllowOriginalDelivery = false
		}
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
	if (old.AllowFileDelivery && !current.AllowFileDelivery) || (old.AllowOriginalDelivery && !current.AllowOriginalDelivery) {
		return false
	}
	if old.AllowVoiceTranscription && !current.AllowVoiceTranscription {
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
