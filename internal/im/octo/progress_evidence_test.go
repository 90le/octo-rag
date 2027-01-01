package octo

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/stretchr/testify/require"
)

func TestProgressRetractsPreambleBeforeTool(t *testing.T) {
	t.Parallel()
	p := &progressCard{}
	p.Report("knowledge")
	p.Report("answer")
	p.ReportOutputStats(120, 0)
	p.Report("answer:retract")
	require.Equal(t, []string{"knowledge"}, p.progressHistory())
	require.False(t, p.hasActiveOutput())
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
			res, ok := p.renderCard(CardModeCompact, "test", state, nil, waiting, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
			require.True(t, ok)
			if state == "completed" && !waiting {
				require.Equal(t, "已回复，引用 2 个来源", res.StatusLabel)
			} else {
				require.NotContains(t, res.StatusLabel, "引用")
			}
		}
	}
	p.ReportVisibleSources(0)
	res, ok := p.renderCard(CardModeCompact, "test", "completed", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.NotContains(t, res.StatusLabel, "引用")
}
