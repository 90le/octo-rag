package octo

// Only the number of distinct rendered sources crosses the display boundary.
type progressEvidence struct {
	sources int
}

func (p *progressCard) ReportVisibleSources(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n < 0 {
		n = 0
	}
	p.evidence.sources = n
}
