package types

import "strings"

// OctoTeamRoleLabel is the complete list of built-in roles safe for a shared
// channel. Never use a custom member name, task description or prompt as a
// display fallback. The card can number unknown members by their position.
func OctoTeamRoleLabel(name string) string {
	switch name {
	case "feedback":
		return "客户反馈"
	case "product_data":
		return "产品数据"
	case "competitors":
		return "竞品研究"
	case "strategy":
		return "产品策略"
	}
	family, number, _ := strings.Cut(name, "_")
	if len(number) != 1 || number[0] < '1' || number[0] > '4' {
		return ""
	}
	switch family {
	case "report":
		return "报告 " + number
	case "research":
		return "资料调研 " + number
	case "analyst":
		return "分析 " + number
	}
	return ""
}
