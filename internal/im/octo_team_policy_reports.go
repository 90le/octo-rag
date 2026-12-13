package im

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/types"
)

// Only consider distinct complete text from this admitted turn. A missing
// report must not leave the impression that every attachment was compared.
func octoTeamInlineReports(files types.MessageAttachments) types.MessageAttachments {
	if len(files) < 2 {
		return nil
	}
	reports := make(types.MessageAttachments, 0, len(files))
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		report, ok := types.InlineChannelReportAttachment(file)
		if !ok {
			return nil
		}
		if docparser.IsImageFormat(report.FileType) || docparser.IsAudioFormat(report.FileType) {
			return nil // A parser placeholder or OCR text is not the original media.
		}
		content := strings.TrimSpace(report.Content)
		if seen[content] {
			continue
		}
		seen[content] = true
		report.FileName = fmt.Sprintf("报告 %d.txt", len(reports)+1)
		report.FileType, report.FileSize = ".txt", int64(len(report.Content))
		reports = append(reports, report)
	}
	return reports
}

// octoTeamReportAttachments binds each admitted report to exactly one worker.
// It is held in memory by the trusted turn only. Do not put file content into
// a role, durable task query, public progress snapshot or resumption token.
func octoTeamReportAttachments(plan *types.CollaborationConfig, files types.MessageAttachments) func(string) types.MessageAttachments {
	byMember := octoTeamReportBatches(plan, octoTeamInlineReports(files))
	if len(byMember) == 0 {
		return nil
	}
	return func(name string) types.MessageAttachments {
		return slices.Clone(byMember[name])
	}
}

func octoTeamReportBatches(plan *types.CollaborationConfig, reports types.MessageAttachments) map[string]types.MessageAttachments {
	if plan == nil || plan.Mode != types.CollaborationModeRequired || len(plan.Members) < 2 || len(plan.Members) > 4 {
		return nil
	}
	for i, m := range plan.Members {
		if m.Name != fmt.Sprintf("report_%d", i+1) || m.AgentID != "" || m.ModelID != "" ||
			m.SkillNames != nil || m.KnowledgeBaseIDs != nil {
			return nil
		}
	}
	if len(reports) < len(plan.Members) {
		return nil
	}
	byMember := make(map[string]types.MessageAttachments, len(plan.Members))
	for i, report := range reports {
		name := plan.Members[i%len(plan.Members)].Name
		byMember[name] = append(byMember[name], report)
	}
	for name, batch := range byMember {
		safe, ok := types.InlineChannelReportBatch(batch)
		if !ok {
			return nil
		}
		byMember[name] = safe
	}
	return byMember
}
