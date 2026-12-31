package octo

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestReplyAuthorityAllowsSuccessfulBindingButNotPartialRevocation(t *testing.T) {
	t.Parallel()
	old := &im.ExecutionScope{AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"a", "b"}, ReadIssueScopeIDs: []string{"s"}}
	current := *old
	current.KnowledgeBaseIDs = []string{"a", "b", "created"}
	if !permitsReply(encodeAuthority(old), &current) {
		t.Fatal("successful creation hid its receipt")
	}
	current.KnowledgeBaseIDs = []string{"b"}
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("removed KB answer disclosed through remaining KB")
	}
	current.ManageKnowledgeBaseIDs = []string{"a"}
	if !permitsReply(encodeAuthority(old), &current) {
		t.Fatal("authorized administrator lost unbind receipt")
	}
	current.ScopeID = "other"
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("scope changed")
	}
}

func TestReplyAuthorityRejectsDraftAfterManagementRevocationWithReadBindingRetained(t *testing.T) {
	t.Parallel()
	old := &im.ExecutionScope{AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"}, ManageKnowledgeBaseIDs: []string{"kb"}, CanManageScope: true}
	current := *old
	if !permitsReply(encodeAuthority(old), &current) {
		t.Fatal("unchanged manager denied")
	}
	current.ManageKnowledgeBaseIDs = nil
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("draft disclosed after management grant revoked while public query remained")
	}
	current = *old
	current.CanManageScope = false
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("draft disclosed after native group manager role lost")
	}
	current = *old
	current.KnowledgeBaseIDs = nil
	if !permitsReply(encodeAuthority(old), &current) {
		t.Fatal("explicit management-only asset lost authorized maintenance receipt")
	}
}

func TestReplyAuthorityRejectsRevokedPublicWebEvidence(t *testing.T) {
	t.Parallel()
	old := &im.ExecutionScope{AccountID: "a", ScopeID: "group", Revision: "r", KnowledgeBaseIDs: []string{"kb"}, AllowPublicWeb: true}
	current := *old
	if !permitsReply(encodeAuthority(old), &current) {
		t.Fatal("unchanged public web scope denied")
	}
	current.AllowPublicWeb = false
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("external evidence delivered after public web revocation")
	}
	old.AllowPublicWeb = false
	current.AllowPublicWeb = true
	if !permitsReply(encodeAuthority(old), &current) {
		t.Fatal("new grant unnecessarily invalidated already private answer")
	}
}

func TestReplyAuthorityRejectsRevokedProjectCapability(t *testing.T) {
	t.Parallel()
	old := &im.ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowProject: true}
	current := *old
	if !permitsReply(encodeAuthority(old), &current) {
		t.Fatal("unchanged project scope denied")
	}
	current.AllowProject = false
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("project-derived result delivered after project revocation")
	}
}

func TestReplyAuthorityAllowsOpenKnowledgeRevisionWidening(t *testing.T) {
	t.Parallel()
	old := &im.ExecutionScope{
		AccountID: "a", ScopeID: "s", Revision: "ch1ag1ts1:open:rev1",
		OpenOriginals: "rev1", KnowledgeBaseIDs: []string{"kb-a"}, OriginalKnowledgeBaseIDs: []string{"kb-a"},
	}
	widened := *old
	widened.Revision = "ch1ag1ts1:open:rev2"
	widened.OpenOriginals = "rev2"
	widened.KnowledgeBaseIDs = []string{"kb-a", "kb-b"}
	widened.OriginalKnowledgeBaseIDs = []string{"kb-a", "kb-b"}
	if !permitsReply(encodeAuthority(old), &widened) {
		t.Fatal("widening open knowledge policy must not block reply delivery")
	}
	rotated := widened
	rotated.Revision = "ch1ag2ts1:open:rev2"
	if permitsReply(encodeAuthority(old), &rotated) {
		t.Fatal("base channel/agent revision change must still reject reply")
	}
	revokedOpen := widened
	revokedOpen.OpenOriginals = ""
	if permitsReply(encodeAuthority(old), &revokedOpen) {
		t.Fatal("revoked open originals must still reject reply")
	}
	strippedOpen := widened
	strippedOpen.Revision = "ch1ag1ts1"
	if permitsReply(encodeAuthority(old), &strippedOpen) {
		t.Fatal("removing :open: revision suffix must reject reply")
	}
	blankSuffix := widened
	blankSuffix.Revision = "ch1ag1ts1:open:"
	if permitsReply(encodeAuthority(old), &blankSuffix) {
		t.Fatal("blank :open: revision suffix must reject reply")
	}
	nonOpen := &im.ExecutionScope{AccountID: "a", ScopeID: "s", Revision: "ch1ag1ts1", KnowledgeBaseIDs: []string{"kb-a"}}
	if !permitsReply(encodeAuthority(nonOpen), &widened) {
		t.Fatal("enabling open knowledge on same base revision must allow reply")
	}
	emptyOld := &im.ExecutionScope{AccountID: "a", ScopeID: "s", KnowledgeBaseIDs: []string{"kb-a"}}
	emptyCur := &im.ExecutionScope{AccountID: "a", ScopeID: "s", KnowledgeBaseIDs: []string{"kb-a", "kb-b"}}
	if !permitsReply(encodeAuthority(emptyOld), emptyCur) {
		t.Fatal("matching empty revisions must stay compatible with synthetic scopes")
	}
	blankBase := &im.ExecutionScope{AccountID: "a", ScopeID: "s", Revision: ":open:rev1", KnowledgeBaseIDs: []string{"kb-a"}}
	if permitsReply(encodeAuthority(blankBase), emptyCur) {
		t.Fatal("blank base revision before :open: must not match empty revision")
	}
}

func TestLiveOriginalScopeRevocation(t *testing.T) {
	t.Parallel()
	old := &im.ExecutionScope{
		AccountID: "a", ScopeID: "group", Revision: "r", OpenOriginals: types.IMOriginalsLiveMode,
		KnowledgeBaseIDs: []string{"a", "b"}, OriginalKnowledgeBaseIDs: []string{"a", "b"}, AllowOriginalDelivery: true,
	}
	fresh, err := old.ValidateAndClone()
	if err != nil || !fresh.MonotonicallyCovers(old) || !permitsReply(encodeAuthority(old), fresh) {
		t.Fatal("unchanged live scope denied")
	}
	fresh.KnowledgeBaseIDs, fresh.OriginalKnowledgeBaseIDs = []string{"a"}, []string{"a"}
	fresh.ManageKnowledgeBaseIDs = []string{"b"}
	if fresh.MonotonicallyCovers(old) || permitsReply(encodeAuthority(old), fresh) {
		t.Fatal("maintenance substituted for revoked query and original access")
	}
}

func TestLiveUnbindReceiptIsLimitedToTheConfirmedLibrary(t *testing.T) {
	t.Parallel()
	old := &im.ExecutionScope{
		AccountID: "a", ScopeID: "s", Revision: "r", CanManageScope: true, ManageKnowledgeBaseIDs: []string{"a", "b"},
		KnowledgeBaseIDs: []string{"a", "b"}, OriginalKnowledgeBaseIDs: []string{"a", "b"}, OpenOriginals: types.IMOriginalsLiveMode, AllowOriginalDelivery: true,
	}
	current := *old
	current.KnowledgeBaseIDs, current.OriginalKnowledgeBaseIDs = []string{"a"}, []string{"a"}
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("management alone authorized a revoked answer")
	}
	current.CompletedUnbindKB = "b"
	if !permitsReply(encodeAuthority(old), &current) || current.MonotonicallyCovers(old) {
		t.Fatal("receipt exception must not restore execution rights")
	}
	current.KnowledgeBaseIDs, current.OriginalKnowledgeBaseIDs = nil, nil
	current.OpenOriginals, current.AllowOriginalDelivery = "", false
	if permitsReply(encodeAuthority(old), &current) {
		t.Fatal("a second revocation must block the receipt")
	}
}
