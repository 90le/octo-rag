package octo

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProgressRetractsPreambleBeforeTool(t *testing.T) {
	t.Parallel()
	p := &progressCard{}
	p.Report("knowledge")
	p.Report("answer")
	p.Report("answer:retract")
	require.Equal(t, []string{"knowledge"}, p.progressHistory())
	p.Report("documents")
	p.Report("answer:retract")
	require.Equal(t, []string{"knowledge", "documents"}, p.progressHistory())
}

func TestVisibleSourcesRequireDeliveredAnswer(t *testing.T) {
	t.Parallel()
	p := &progressCard{}
	p.ReportVisibleSources(2)
	for _, state := range []string{"reasoning", "answering", "stopped", "error", "completed"} {
		for _, waiting := range []bool{false, true} {
			d := progressData("test", state, nil, waiting, 0)
			before := d["statusLabel"]
			p.appendEvidence(d)
			if state == "completed" && !waiting {
				require.Equal(t, "已回复，引用 2 个来源", d["statusLabel"])
			} else {
				require.Equal(t, before, d["statusLabel"])
			}
		}
	}
	p.ReportVisibleSources(0)
	d := progressData("test", "completed", nil, false, 0)
	p.appendEvidence(d)
	require.NotContains(t, d["statusLabel"], "引用")
}
