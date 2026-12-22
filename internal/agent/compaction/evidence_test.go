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

func TestWriteReceiptCheckpointOmitsPayloadAndRequiresCleanHistory(t *testing.T) {
	cfg := testSettings()
	cfg.PreserveEvidence = true
	c := New(&stubChat{response: "PRIVATE_DRAFT"}, newEstimator(t), cfg)
	written := storedTurn("stored", 1, "/workspace/private-path")
	written = written[:len(written)-1]
	written[0].Content = "只改第八页，禁止发送。待办：核对案例。"
	written[1].Content = ""
	written[1].ToolCalls[0].Function.Arguments = `{"path":"/workspace/private-path","content":"PRIVATE_CONTENT","api_key":"PRIVATE_CREDENTIAL"}`
	written[2].Content = "saved PRIVATE_RECEIPT"
	live := []chat.Message{{Role: "system", Content: "trusted"}, {Role: "user", Content: filler(1000)}}
	run := func(turn []chat.Message) *Result {
		out, err := c.Compact(t.Context(), withStoredHistory(live, turn), ReasonThreshold)
		require.NoError(t, err)
		return out
	}
	out := run(written)
	require.NotNil(t, out.Checkpoint)
	require.Contains(t, out.Checkpoint.Summary, written[0].Content)
	for _, secret := range []string{"PRIVATE_DRAFT", "private-path", "PRIVATE_CONTENT", "PRIVATE_CREDENTIAL", "PRIVATE_RECEIPT"} {
		require.NotContains(t, out.Checkpoint.Summary, secret)
	}
	for _, mutate := range []func([]chat.Message){
		func(m []chat.Message) { m[0].NoCheckpoint = true },
		func(m []chat.Message) { m[0].Kind = MemberResultKind },
		func(m []chat.Message) { m[0].Content = "resource://private-source" },
		func(m []chat.Message) { m[2].Content = "待办：核验文件" },
		func(m []chat.Message) { m[2].Name = "read_file" },
		func(m []chat.Message) { m[2].ToolCallID = "foreign" },
	} {
		turn := append([]chat.Message(nil), written...)
		mutate(turn)
		require.Nil(t, run(turn).Checkpoint)
	}
}

func TestPrivatePlainTextBeforeWriteStaysInCurrentTurnOnly(t *testing.T) {
	cfg := testSettings()
	cfg.PreserveEvidence = true
	c := New(&stubChat{response: "file saved"}, newEstimator(t), cfg)
	for _, text := range []string{"/workspace/private-path", `C:\Documents\internal.xlsx`, "../confidential/notes", "Bearer private-value", "令牌：private-value"} {
		for _, role := range []string{"user", "assistant"} {
			lead := storedTurn("lead", 0, "")
			if role == "user" {
				lead[0].Content = text
			} else {
				lead[1].Content = text
			}
			written := storedTurn("write", 1, "out")
			written = written[:3]
			written[0].Content = "禁止发送。待办：检查数字"
			written[1].Content = ""
			written[2].Content = "saved"
			in := withStoredHistory([]chat.Message{{Role: "system", Content: "trusted"}, {Role: "user", Content: filler(1000)}}, lead, written)
			out, err := c.Compact(t.Context(), in, ReasonThreshold)
			require.NoError(t, err)
			require.Nil(t, out.Checkpoint)
			require.True(t, out.Messages[1].NoCheckpoint)
			records, _, err := previousEvidence(out.Summary)
			require.NoError(t, err)
			require.Contains(t, records, evidenceLine{Role: "user", Text: written[0].Content})
			if role == "user" {
				require.Contains(t, records, evidenceLine{Role: "user", Text: text})
			}
		}
	}
}

func TestEvidenceRetentionPriorityNeverReordersConversation(t *testing.T) {
	c := New(&stubChat{}, newEstimator(t), testSettings())
	lines := []evidenceLine{{"user", "U1"}, {"assistant", "A1"}, {"user", "U2"}, {"assistant", "A2"}}
	for _, trim := range []bool{false, true} {
		input := append([]evidenceLine(nil), lines...)
		want := lines
		if trim {
			input[1].Text = filler(2000)
			want = []evidenceLine{lines[0], lines[2], lines[3]}
		}
		text, err := c.withEvidence("summary", input)
		require.NoError(t, err)
		got, _, err := previousEvidence(text)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func TestSensitiveSourceCannotReenterCheckpointViaSecondFold(t *testing.T) {
	for _, kind := range []string{"tool", "member", "authorized-old-answer", "ordinary"} {
		t.Run(kind, func(t *testing.T) {
			cfg := testSettings()
			cfg.PreserveEvidence = true
			c := New(&stubChat{response: "prior prose"}, newEstimator(t), cfg)
			old := storedTurn("old", 0, "")
			marker := "来源 private fact 42"
			if kind == "ordinary" {
				marker = "来源 plain text"
			}
			old[1].Content = marker
			switch kind {
			case "tool":
				old = storedTurn("old", 1, "/workspace/source")
				old[2].Content = marker
			case "member":
				old[1].Kind = MemberResultKind
			case "authorized-old-answer":
				old[1].NoCheckpoint = true
			}
			// A long final user message keeps the previous complete turn
			// entirely on the summarized side of the cut.
			live := []chat.Message{{Role: "system", Content: "trusted"}, {Role: "user", Content: filler(1000)}}
			first, err := c.Compact(t.Context(), withStoredHistory(live, old), ReasonThreshold)
			require.NoError(t, err)
			require.Contains(t, first.Summary, marker)
			require.Equal(t, kind != "ordinary", first.Messages[1].NoCheckpoint)
			input := withStoredHistory(live, first.Messages[1:2], storedTurn("next", 0, ""))
			next, err := c.Compact(t.Context(), input, ReasonThreshold)
			require.NoError(t, err)
			require.Contains(t, next.Summary, marker)
			if kind == "ordinary" {
				require.NotNil(t, next.Checkpoint)
				return
			}
			require.Nil(t, first.Checkpoint)
			require.Nil(t, next.Checkpoint)
			require.True(t, next.Messages[1].NoCheckpoint)
		})
	}
}

func TestRejectedDraftPreservesUnlabelledIncrementWithoutCheckpoint(t *testing.T) {
	cfg := testSettings()
	cfg.PreserveEvidence = true
	c := New(&stubChat{response: "invented 99%"}, newEstimator(t), cfg)
	increment := storedTurn("next", 0, "")
	increment[1].Content = "客户选择了海棠色"
	input := withStoredHistory([]chat.Message{{Role: "system", Content: "trusted"}, {Role: "user", Content: filler(1000)}}, []chat.Message{SummaryMessage("previous prose")}, increment)
	out, err := c.Compact(t.Context(), input, ReasonThreshold)
	require.NoError(t, err)
	require.True(t, out.Degraded)
	require.Nil(t, out.Checkpoint)
	require.Equal(t, input, out.Messages)
	require.Zero(t, out.Freed())
	require.NotContains(t, out.Summary, "99%")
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
