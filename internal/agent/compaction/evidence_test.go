package compaction

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/models/chat"
)

func TestTenFoldsRetainVerbatimEvidenceAndRevisions(t *testing.T) {
	est := newEstimator(t)
	settings := testSettings()
	settings.PreserveEvidence = true
	llm := &stubChat{response: "Draft complete."}
	c := New(llm, est, settings)
	messages := []chat.Message{
		{Role: "system", Content: "trusted runtime"},
		{Role: "user", Content: "只改第 8 页。严禁外发，未经审批不得交付。"},
		{Role: "assistant", ReasoningContent: "private thought", Content: "待办：复核数据，保存 V2"},
	}
	facts := []string{"只改第 8 页", "严禁外发", "未经审批不得交付", "待办：复核数据", "保存 V2"}
	peak := 0
	start := time.Now()
	for i := 1; i <= 10; i++ {
		constraint := fmt.Sprintf("修订 %d：保留上版素材，禁止变更原始文件", i)
		source := fmt.Sprintf("来源 resource://evidence-%d 第 %d 页，转化率 %d%%，金额 %d 万元", i, i+3, i+11, i*100)
		facts = append(facts, constraint, source)
		id := fmt.Sprintf("lookup-%d", i)
		messages = append(messages, chat.Message{Role: "user", Content: constraint},
			chat.Message{Role: "assistant", ToolCalls: []chat.ToolCall{{ID: id, Type: "function", Function: chat.FunctionCall{Name: "search_knowledge", Arguments: "{}"}}}},
			chat.Message{Role: "tool", ToolCallID: id, Name: "search_knowledge", Content: source + "\n" + filler(700)},
			chat.Message{Role: "assistant", Content: "done"},
			chat.Message{Role: "user", Content: "继续核对"})
		result, err := c.Compact(t.Context(), messages, ReasonThreshold)
		require.NoError(t, err)
		require.False(t, result.Degraded)
		require.True(t, result.SplitTurn, "one history request and one prefix request per fold")
		require.Positive(t, result.Freed())
		peak = max(peak, result.TokensBefore)
		for _, fact := range facts {
			require.Contains(t, result.Summary, fact)
		}
		require.NotContains(t, result.Summary, "private thought")
		require.Equal(t, "trusted runtime", result.Messages[0].Content)
		require.Equal(t, "继续核对", result.Messages[len(result.Messages)-1].Content)
		messages = result.Messages
	}
	require.Equal(t, 20, llm.calls)
	estimated := 0
	for _, p := range llm.prompts {
		estimated += est.EstimateString(p)
		require.NotContains(t, p, "private thought")
	}
	t.Logf("folds=10 calls=%d peak_estimate=%d cumulative_prompt_estimate=%d elapsed=%v", llm.calls, peak, estimated, time.Since(start))
}

func TestEvidenceRejectsInventedFactsAndOversizedConstraints(t *testing.T) {
	s := testSettings()
	s.PreserveEvidence = true
	llm := &stubChat{response: "verified 99% resource://wrong"}
	c := New(llm, newEstimator(t), s)
	messages := reactTurn(20)
	messages[1].Content = "do not send; verified 12% resource://original"
	out, err := c.Compact(context.Background(), messages, ReasonThreshold)
	require.NoError(t, err)
	require.True(t, out.Degraded)
	require.NotContains(t, out.Summary, "99%")
	require.Contains(t, out.Summary, messages[1].Content)
	calls := llm.calls
	messages[1].Content = strings.Repeat("preserve this constraint ", 5000)
	_, err = c.Compact(t.Context(), messages, ReasonThreshold)
	require.ErrorIs(t, err, ErrEvidenceBudget)
	require.Equal(t, calls, llm.calls)
}

func TestFailedSummaryKeepsPreviousEvidenceAndNewGoal(t *testing.T) {
	s := testSettings()
	s.PreserveEvidence = true
	llm := &stubChat{err: errors.New("provider unavailable")}
	c := New(llm, newEstimator(t), s)
	prior, err := c.withEvidence("prior verified summary", []evidenceLine{{Role: "user", Text: "only deliver after approval"}})
	require.NoError(t, err)
	messages := reactTurn(20)
	messages = append([]chat.Message{messages[0], SummaryMessage("Past conversation only.\n\n" + prior)}, messages[1:]...)
	out, err := c.Compact(t.Context(), messages, ReasonThreshold)
	require.NoError(t, err)
	require.True(t, out.Degraded)
	for _, want := range []string{"only deliver after approval", "build me a deck", "prior verified summary"} {
		require.Contains(t, out.Summary, want)
	}
	require.LessOrEqual(t, llm.calls, 4)
}

func TestOfficePayloadsStayBoundedAndOutOfCheckpoints(t *testing.T) {
	s := testSettings()
	s.PreserveEvidence = true
	for _, kind := range []string{"json", "ocr", "table", "list"} {
		t.Run(kind, func(t *testing.T) {
			var body strings.Builder
			body.WriteString("来源 resource://asset-42\n")
			for i := range 5000 {
				switch kind {
				case "json":
					fmt.Fprintf(&body, `{"index":%d,"private":"RAW-CELL"}`, i)
				case "ocr":
					fmt.Fprintf(&body, "OCR RAW-CELL %d 万元\n", i)
				case "table":
					fmt.Fprintf(&body, "| RAW-CELL | %d |\n", i)
				case "list":
					fmt.Fprintf(&body, "%d. RAW-CELL\n", i)
				}
			}
			body.WriteString("\nhttps://example.invalid/private?token=redacted")
			msgs := withStoredHistory(reactTurn(20), storedTurn("a", 1, "/workspace/input/file"))
			msgs[3].Content = body.String()
			c := New(&stubChat{response: "reviewed"}, newEstimator(t), s)
			out, err := c.Compact(t.Context(), msgs, ReasonThreshold)
			require.NoError(t, err)
			require.Nil(t, out.Checkpoint)
			require.Contains(t, out.Summary, "resource://asset-42")
			require.NotContains(t, out.Summary, "token=redacted")
			require.LessOrEqual(t, strings.Count(out.Summary, "RAW-CELL"), 3)
			require.Less(t, len(out.Summary), 4096)
		})
	}
}

func TestIndependentWindowsAndProactiveBoundary(t *testing.T) {
	for _, windows := range [][2]int{{1000000, 128000}, {128000, 1000000}} {
		for _, w := range windows {
			s := Settings{Enabled: true, MaxContextTokens: w, ReserveTokens: 16000}.Normalize()
			boundary := s.Threshold() - s.Threshold()/4
			require.False(t, s.NeedsCompaction(boundary-1))
			require.True(t, s.NeedsCompaction(boundary))
			require.True(t, s.NeedsCompaction(w+100))
			require.Equal(t, w == 128000, s.NeedsCompaction(100000))
		}
	}
}
