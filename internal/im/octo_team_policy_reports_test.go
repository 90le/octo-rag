package im

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestOctoTeamReportShards(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	msg.Content = "请对比这些报告"
	msg.FileKey = "current"
	files := make(types.MessageAttachments, 7)
	for i := range files {
		files[i] = types.MessageAttachment{
			FileName: "private-directory/private-file.pdf", FileType: ".pdf",
			Content: fmt.Sprintf("material %d", i+1), Outline: "not-for-workers",
		}
	}
	ids := []string{"kb"}
	for _, tc := range []struct {
		question string
		workers  int
	}{
		{"请对比这些报告", 4},
		{"用两个智能体对比这些报告", 4},
		{"Compare these reports", 4},
	} {
		msg.Content = tc.question
		plan, notice := octoCollaborationPlan(ch, msg, agent, ids, files...)
		if plan == nil || len(plan.Members) != tc.workers || notice != "" {
			t.Fatalf("expected %d report workers: %+v %q", tc.workers, plan, notice)
		}
		lookup := octoTeamReportAttachments(plan, files)
		if lookup == nil || lookup("foreign") != nil || lookup("report_0") != nil {
			t.Fatal("the attachment grant must be restricted to this team")
		}
		seen := make(map[string]bool)
		for i, m := range plan.Members {
			if m.Name != fmt.Sprintf("report_%d", i+1) || !strings.Contains(m.Role, fmt.Sprintf("每 %d 份", tc.workers)) {
				t.Fatalf("member %d has no strided report assignment: %+v", i+1, m)
			}
			assigned := lookup(m.Name)
			for j, file := range assigned {
				index := i + 1 + j*tc.workers
				if file.Content != fmt.Sprintf("material %d", index) || file.FileName != fmt.Sprintf("报告 %d.txt", index) ||
					file.ContentMode != types.AttachmentContentModeFull || file.URL != "" || file.ID != "" ||
					file.Outline != "" || seen[file.Content] {
					t.Fatalf("unexpected report in worker %d at position %d", i+1, j)
				}
				seen[file.Content] = true
			}
			if len(assigned) == 0 {
				t.Fatal("empty assignment")
			}
			assigned[0].Content = "mutated"
			if lookup(m.Name)[0].Content == "mutated" {
				t.Fatal("worker mutated the turn's report grant")
			}
		}
		if len(seen) != len(files) {
			t.Fatalf("processed %d of %d reports", len(seen), len(files))
		}
	}
}

func TestOctoTeamReportAdmission(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	msg.Content = "请对比这些报告"
	msg.FileKey = "current"
	first := types.MessageAttachment{FileName: "one.pdf", Content: "readable"}
	pair := types.MessageAttachments{first, {FileName: "two.pdf", Content: "other"}}
	ids := []string{"kb"}
	plan, _ := octoCollaborationPlan(ch, msg, agent, ids, pair...)
	if plan == nil || len(plan.Members) != 2 {
		t.Fatal("two distinct complete reports must be available")
	}
	for _, files := range []types.MessageAttachments{
		nil,
		{first},
		{first, {Content: " readable "}},
		{first, {Content: ""}},
		{first, {Content: "other", URL: "internal"}},
		{first, {Content: "other", ID: "external"}},
		{first, {Content: "other", IsTruncated: true}},
		{first, {Content: "other", FileType: ".png"}},
		{first, {Content: "other", FileType: ".mp3"}},
		{first, {Content: "other", ContentMode: "on_demand"}},
		{first, {Content: "other", TokenCount: types.AgentAttachmentInlineTokens + 1}},
	} {
		if got, _ := octoCollaborationPlan(ch, msg, agent, ids, files...); got != nil || octoTeamReportAttachments(plan, files) != nil {
			t.Fatal("incomplete or duplicate material must not be delegated")
		}
	}
	msg.Content = "/local 比较这些报告"
	if got, notice := octoCollaborationPlan(ch, msg, agent, ids, pair...); got != nil || notice != "" {
		t.Fatal("slash opt-out must prevail")
	}
	msg.Content = "不要使用多智能体，比较这些报告"
	if got, _ := octoCollaborationPlan(ch, msg, agent, ids, pair...); got == nil {
		t.Fatal("natural language string must not opt out via regex")
	}
	msg.Content = "用两个智能体比较这些报告"
	if got, _ := octoCollaborationPlan(ch, msg, agent, ids, first); got != nil {
		t.Fatal("a single attachment must stay single-agent")
	}
	big := types.MessageAttachments{
		{Content: "A", TokenCount: types.AgentAttachmentInlineTokens},
		{Content: "B"},
		{Content: "C"},
		{Content: "D"},
		{Content: "E"},
	}
	if got, notice := octoCollaborationPlan(ch, msg, agent, ids, big...); got != nil || notice == "" ||
		octoTeamReportAttachments(plan, big) != nil {
		t.Fatal("a partition over the worker's combined inline limit must fall back before spawning")
	}
	plan.Members[0].ModelID = "another"
	if octoTeamReportAttachments(plan, pair) != nil {
		t.Fatal("do not grant channel attachments to another model")
	}
}
