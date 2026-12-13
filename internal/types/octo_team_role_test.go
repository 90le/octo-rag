package types

import "testing"

func TestOctoTeamRoleLabel(t *testing.T) {
	for name, want := range map[string]string{
		"feedback": "客户反馈", "product_data": "产品数据", "competitors": "竞品研究", "strategy": "产品策略",
		"report_2": "报告 2", "research_4": "资料调研 4", "analyst_1": "分析 1",
		"custom_name": "", "report_0": "", "analyst_5": "", "research_01": "",
		"report_1_annex": "", "strategy\ninternal": "", "": "",
	} {
		if got := OctoTeamRoleLabel(name); got != want {
			t.Errorf("OctoTeamRoleLabel(%q) = %q, want %q", name, got, want)
		}
	}
}
