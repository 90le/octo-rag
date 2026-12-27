package reports

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/stretchr/testify/require"
)

func TestReportFileMarkdownArtifact(t *testing.T) {
	from := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	artifact, err := ReportFile(&shared.Report{
		Scope:       "Weekly Ops",
		From:        &from,
		To:          &to,
		GeneratedAt: to,
		Operations: &shared.OperationalReport{
			Template: "maintenance",
			Metrics:  map[string]int64{"backlog": 3},
		},
	}, "markdown")
	require.NoError(t, err)
	require.Equal(t, "knowledge-operations-20261227.md", artifact.Name)
	require.Contains(t, artifact.Content, "Weekly Ops")
	require.Equal(t, "text/markdown; charset=utf-8", artifact.ContentType)
}

func TestReportsServiceRequiresConsolePrincipal(t *testing.T) {
	svc := NewService(shared.NewBase(nil, nil, nil, nil))
	_, err := svc.Report(t.Context(), shared.IssueFilter{})
	require.ErrorIs(t, err, shared.ErrDenied)
}
