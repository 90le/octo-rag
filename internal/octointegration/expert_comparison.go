package octointegration

import (
	"context"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// A shared metric may be copied only from this closed, read-only grammar.
// Arbitrary prose cannot be split safely. Resolve both names independently
// against authorized registrations, never forward the other product's name.
var metricComparison = regexp.MustCompile(`^(?:请问|请比较|对比一下|对比|比较)? *([\p{Han}A-Za-z0-9_-]{1,80}?) *(?:和|与|、|及|vs) *([\p{Han}A-Za-z0-9_-]{1,80}?) *的? *(曝光量|点击量|点击率|转化率|访问量|去重规则|统计口径|统计周期|更新频率|数据范围|数据时效|计费口径|UV|PV) *(?:为什么不一致|为何不同|为什么不同|有什么区别|有何差异|有什么差异|有什么不同|不一致的原因|差异|区别|对比)[?。!]*$`)

// ExpertComparison returns only two fixed metric questions, never a destination.
func ExpertComparison(raw string) []RelayProductQuestion {
	if strings.ContainsAny(raw, "\r\n;；") || relayLocalOnly(raw) {
		return nil
	}
	match := metricComparison.FindStringSubmatch(strings.Join(strings.Fields(norm.NFKC.String(raw)), " "))
	if match == nil || strings.EqualFold(match[1], match[2]) {
		return nil
	}
	var out []RelayProductQuestion
	for _, name := range match[1:3] {
		out = append(out, RelayProductQuestion{Product: name, Question: name + " 的" + match[3] + "如何定义? 请分行列出统计口径、统计周期和去重规则,每项用字段名加冒号说明。"})
	}
	return out
}

func (s *RelayStore) comparisonParts(ctx context.Context, tenant uint64, in RelayRouteInput, parts []RelayProductQuestion) ([]RelayProductQuestion, error) {
	seen := map[string]bool{}
	for i, part := range parts {
		sub := in
		sub.Product, sub.Question = part.Product, part.Question
		d, err := s.Route(ctx, tenant, sub)
		if err != nil || seen[d.TargetID] || (d.Action != "product" && d.Action != "joint") {
			return nil, ErrRelayDenied
		}
		view, err := s.readRule(ctx, tenant, d.TargetID)
		if err != nil || !view.Enabled || view.Revision != d.Revision || view.Rule == nil || !relayProductMatches(view.Rule, part.Product) {
			return nil, ErrRelayDenied
		}
		parts[i].Product = view.Rule.Name
		seen[d.TargetID] = true
	}
	return parts, nil
}
