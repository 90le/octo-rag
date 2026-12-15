package octo

import "fmt"

// Only the number of distinct rendered sources crosses the display boundary.
type progressEvidence struct {
	sources int
}

func (p *progressCard) ReportVisibleSources(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.evidence.sources = n
}

// Called with p.mu held. Delivery, confirmation and partial results take
// priority over citation counts. Team frames already carry their own count.
func (p *progressCard) appendEvidence(data map[string]any) {
	if p.evidence.sources <= 0 || data["state"] != "completed" ||
		data["statusLabel"] != "答复已发送" || (p.team != nil && len(p.team.Tasks) > 0) {
		return
	}
	data["statusLabel"] = fmt.Sprintf("已回复，引用 %d 个来源", p.evidence.sources)
}
