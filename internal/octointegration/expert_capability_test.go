package octointegration

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExpertCapabilityMatchingDoesNotGrantAccess(t *testing.T) {
	rule := sampleRelayRule("allowed")
	rule.Aliases = nil
	rule.Exclusions = nil
	rule.Responsibility = "负责地域编码映射"
	e := InternalExpert{ID: "restricted", Name: rule.Name, Responsibility: rule.Responsibility, PositiveExamples: rule.PositiveExamples, NegativeExamples: rule.NegativeExamples, Skills: []string{"private"}, KnowledgeBaseIDs: []string{"sensitive"}}
	require.Equal(t, rule.capability(), e.capability())
	for _, q := range []string{"地域编码映射是什么", "Example 如何采购", "只查本地 Example", "同步怎么设置", "其他问题"} {
		m, why := e.preview(q)
		ok, reason := rule.preview(q, "allowed", "member", false)
		require.Equal(t, ok, m, q)
		require.Equal(t, reason, why, q)
	}
	require.True(t, e.Matches("同步怎么设置"))
	require.False(t, e.AllowDelegation)
	for _, scope := range []string{"internal", "other"} {
		ok, why := rule.preview("同步怎么设置", scope, "member", false)
		require.False(t, ok)
		require.Equal(t, "outside_rule", why)
	}
}
