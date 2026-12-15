package im

import (
	"testing"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoRevisionInputPinned(t *testing.T) {
	msg := &IncomingMessage{Platform: platformOcto, MessageType: MessageTypeFile, FileKey: "test", Content: "请让成员 media 修订此附件，另存为新版本并发给我"}
	require.Equal(t, "media", revisionMember(msg))
	a := types.MessageAttachment{FileName: "note.txt", FileType: ".txt", Content: "abc", FileSize: 3}
	d := &imDownloadedAttachment{fileName: a.FileName, content: []byte(a.Content)}
	read := func(files ...types.MessageAttachment) any {
		return withRevisionInput(t.Context(), msg, d, files).Value(approvedTextKey{})
	}
	require.NotNil(t, read(a))
	require.Nil(t, read(a, a))
	for _, change := range []func(*types.MessageAttachment){
		func(f *types.MessageAttachment) { f.Content = "xxx" },
		func(f *types.MessageAttachment) { f.IsTruncated = true },
		func(f *types.MessageAttachment) { f.URL = "external" },
		func(f *types.MessageAttachment) { f.FileSize = 1 },
		func(f *types.MessageAttachment) { f.FileName = "another.txt" },
	} {
		bad := a
		change(&bad)
		require.Nil(t, read(bad))
	}
	msg.Content += "，不要发"
	require.Nil(t, read(a))
	msg.Content = "请让成员 media 修订此附件，另存为新版本并发给我"
	msg.MessageType = MessageTypeText
	require.Nil(t, read(a))
}

func TestOctoRevisionRosterSelection(t *testing.T) {
	f := newBridgeFixture(t)
	q := "请让成员 media 修订此附件，另存为新版本并发给我"
	f.send(t, f.input(t, "owner", "group", q))
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	defer req.cancel()
	b := req.octoBinding
	b.msg.FileKey = "file"
	b.msg.MessageType = MessageTypeFile
	roster := &oi.TeamTemplate{ID: "team", Revision: 1, LeadAgentID: b.agentID, Policy: oi.TeamPolicy{AllowMemberSkills: true}, Config: types.CollaborationConfig{Mode: "auto"}, Experts: map[string]oi.TeamExpertRef{}, SkillDigests: map[string]string{}}
	dir := testIMExperts{team: roster, grants: map[string][]oi.InternalExpert{}}
	for _, name := range []string{"media", "other"} {
		e := oi.InternalExpert{ID: name, AgentID: "worker-" + name, Revision: 2, AgentVersion: "version", SandboxConfigID: "sandbox", Name: name, Responsibility: "校对", AllowDelegation: true, Skills: []string{"guide"}, KnowledgeBaseIDs: []string{"kb"}}
		roster.Config.Members = append(roster.Config.Members, types.CollaborationMember{Name: name, AgentID: e.AgentID, SkillNames: []string{"guide"}})
		roster.Experts[name] = oi.TeamExpertRef{ID: name, Revision: 2}
		roster.SkillDigests[name] = "digest"
		dir.grants["scope:group"] = append(dir.grants["scope:group"], e)
	}
	resolve := func() (*octoExpertSelection, error) {
		return b.selectExperts(req.ctx, dir, req.channel, req.agent, q, []string{"kb"}, nil)
	}
	sel, err := resolve()
	require.NoError(t, err)
	require.NotNil(t, sel)
	require.NotNil(t, sel.plan)
	require.Len(t, sel.plan.Members, 1)
	require.Equal(t, "media", sel.plan.Members[0].Name)
	dir.grants["scope:group"][0].Revision++
	require.ErrorIs(t, sel.current(resolve()), ErrScopeDenied)
}
