package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

type controlledReplayClock struct {
	elapsed time.Duration
}

func (c *controlledReplayClock) advance(d time.Duration) { c.elapsed += d }

type a06ReplayResult struct {
	xlsxPath, digest, reply string
	started, finished       time.Time
	elapsed, waited         time.Duration
	delegatedAfterWait      int
	rounds, tools           int
}

func replayA06Schedule(ctx context.Context) (int, int, error) {
	// 27 rounds, 38 tool calls: search 17, read_document 11, list_documents 3,
	// todo_write 2, shell 2, write script 3. No delegation tool is called.
	schedule := make([][]string, 0, 27)
	for range 17 {
		schedule = append(schedule, []string{"search_knowledge"})
	}
	for range 6 {
		schedule = append(schedule, []string{"read_document"})
	}
	schedule = append(schedule,
		[]string{"read_document", "read_document", "list_documents"},
		[]string{"read_document", "read_document", "read_document", "list_documents", "todo_write", "shell"},
		[]string{"list_documents", "todo_write", "shell", "write_script"},
		[]string{"write_script", "write_script"},
	)
	if len(schedule) != 27 {
		return 0, 0, fmt.Errorf("invalid synthetic schedule length %d", len(schedule))
	}
	counts := map[string]int{}
	rounds, tools := 0, 0
	for round, calls := range schedule {
		if ctx.Err() != nil {
			return rounds, tools, ctx.Err()
		}
		rounds = round + 1
		for _, name := range calls {
			tools++
			counts[name]++
		}
	}
	if rounds != 27 || tools != 38 || counts["search_knowledge"] != 17 || counts["read_document"] != 11 ||
		counts["list_documents"] != 3 || counts["todo_write"] != 2 || counts["shell"] != 2 || counts["write_script"] != 3 {
		return rounds, tools, fmt.Errorf("unexpected replay counts rounds=%d tools=%d", rounds, tools)
	}
	return rounds, tools, nil
}

func writeA06Workbook(path string) (string, error) {
	wb := excelize.NewFile()
	defer func() { _ = wb.Close() }()
	const sheet = "广告监测参数"
	if err := wb.SetSheetName("Sheet1", sheet); err != nil {
		return "", err
	}
	rows := [][]any{
		{"品牌", "车型", "参数项", "参数值", "出处"},
		{"示例汽车", "示例车型", "广告监测窗口", "30 天", "合成知识库/广告监测规范.md#L12"},
		{"示例汽车", "示例车型", "归因模型", "末次点击", "合成知识库/归因口径.md#L8"},
	}
	for i, row := range rows {
		cell, err := excelize.CoordinatesToCellName(1, i+1)
		if err != nil {
			return "", err
		}
		if err := wb.SetSheetRow(sheet, cell, &row); err != nil {
			return "", err
		}
	}
	const sources = "来源清单"
	if _, err := wb.NewSheet(sources); err != nil {
		return "", err
	}
	if err := wb.SetSheetRow(sources, "A1", &[]any{"来源", "版本", "适用范围", "参数依据"}); err != nil {
		return "", err
	}
	if err := wb.SaveAs(path); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func verifyA06Workbook(t *testing.T, path string) {
	t.Helper()
	opened, err := excelize.OpenFile(path)
	require.NoError(t, err)
	defer func() { _ = opened.Close() }()
	require.ElementsMatch(t, []string{"广告监测参数", "来源清单"}, opened.GetSheetList())
	values, err := opened.GetRows("广告监测参数")
	require.NoError(t, err)
	require.Equal(t, []string{"品牌", "车型", "参数项", "参数值", "出处"}, values[0])
	require.Equal(t, []string{"示例汽车", "示例车型", "广告监测窗口", "30 天", "合成知识库/广告监测规范.md#L12"}, values[1])
	require.Equal(t, []string{"示例汽车", "示例车型", "归因模型", "末次点击", "合成知识库/归因口径.md#L8"}, values[2])
	sourceRows, err := opened.GetRows("来源清单")
	require.NoError(t, err)
	require.Equal(t, []string{"来源", "版本", "适用范围", "参数依据"}, sourceRows[0])
}

func runA06SyntheticIM(
	t *testing.T, doneTimeout time.Duration,
	cross func(context.Context, *controlledReplayClock) (time.Duration, error),
) a06ReplayResult {
	t.Helper()
	f := newBridgeFixture(t)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 300,
	}
	clock := &controlledReplayClock{}
	xlsxPath := filepath.Join(t.TempDir(), "汽车客户广告监测参数.xlsx")
	var generatedDigest string
	var rounds, tools, delegatedAfterWait int
	var waited time.Duration
	f.sessions.run = func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
			return fmt.Errorf("auto-collaboration root acquired a hidden deadline: %v", deadline)
		}
		if types.ChannelCollaborationFromContext(ctx) == nil {
			return fmt.Errorf("automatic collaboration context was not attached")
		}
		if cfg := types.CollaborationConfigFromContext(ctx); cfg == nil || cfg.Mode != types.CollaborationModeAuto || cfg.TimeoutSeconds != 300 {
			return fmt.Errorf("unexpected automatic collaboration policy: %+v", cfg)
		}
		st := imTurnStateFromContext(ctx)
		if st == nil || st.octoTeamTurn == nil {
			return fmt.Errorf("automatic collaboration turn was not admitted")
		}
		turn := st.octoTeamTurn
		turn.mu.Lock()
		delegated := len(turn.status.Tasks)
		turn.mu.Unlock()
		if delegated != 0 {
			return fmt.Errorf("expected zero delegations, got %d", delegated)
		}
		var err error
		rounds, tools, err = replayA06Schedule(ctx)
		if err != nil {
			return err
		}
		waited, err = cross(ctx, clock)
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return fmt.Errorf("root was cancelled after crossing 300s: %w", err)
		}
		turn.mu.Lock()
		delegatedAfterWait = len(turn.status.Tasks)
		turn.mu.Unlock()
		if delegatedAfterWait != 0 {
			return fmt.Errorf("expected zero delegations after wait, got %d", delegatedAfterWait)
		}
		digest, err := writeA06Workbook(xlsxPath)
		if err != nil {
			return err
		}
		generatedDigest = digest
		return bus.Emit(ctx, event.Event{
			Type: event.EventAgentComplete, SessionID: req.Session.ID,
			Data: event.AgentCompleteData{FinalAnswer: "A06_XLSX_OK digest=" + generatedDigest + " file=" + filepath.Base(xlsxPath)},
		})
	}

	msg := f.input(t, "owner", "group", "按广告监测参数生成汽车客户方案表格")
	observer, disconnect := context.WithCancel(context.Background())
	started := time.Now()
	require.NoError(t, f.service.HandleMessage(observer, msg, "channel"))
	queue := f.service.qaQueue
	require.Len(t, queue.queue, 1)
	req := queue.queue[0]
	queue.queue = nil
	queue.perUser[req.userKey]--
	t.Cleanup(req.cancel)
	disconnect()
	require.NoError(t, req.ctx.Err(), "observer disconnect must not cancel the admitted task")

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.service.executeQARequest(req)
	}()
	select {
	case <-done:
	case <-time.After(doneTimeout):
		t.Fatal("detached task did not complete")
	}
	finished := time.Now()

	f.adapter.mu.Lock()
	replies := append([]string(nil), f.adapter.replies[msg.MessageID]...)
	f.adapter.mu.Unlock()
	require.Len(t, replies, 1, "original simulated conversation must receive exactly one delivery")
	require.Contains(t, replies[0], "A06_XLSX_OK")
	require.Contains(t, replies[0], generatedDigest)
	require.Contains(t, replies[0], filepath.Base(xlsxPath))
	verifyA06Workbook(t, xlsxPath)

	// Replaying the same native message cannot create a second task or send.
	require.NoError(t, f.service.HandleMessage(context.Background(), msg, "channel"))
	f.adapter.mu.Lock()
	require.Len(t, f.adapter.replies[msg.MessageID], 1)
	f.adapter.mu.Unlock()

	return a06ReplayResult{
		xlsxPath: xlsxPath, digest: generatedDigest, reply: replies[0],
		started: started, finished: finished, elapsed: finished.Sub(started),
		waited: waited, delegatedAfterWait: delegatedAfterWait, rounds: rounds, tools: tools,
	}
}

func writeA06Evidence(t *testing.T, result a06ReplayResult) {
	t.Helper()
	dir := os.Getenv("OCTO_A06_EVIDENCE_DIR")
	if dir == "" {
		return
	}
	require.NoError(t, os.MkdirAll(dir, 0o755))
	raw, err := os.ReadFile(result.xlsxPath)
	require.NoError(t, err)
	copied := filepath.Join(dir, "a06-synthetic-im.xlsx")
	require.NoError(t, os.WriteFile(copied, raw, 0o600))
	report, err := json.MarshalIndent(map[string]any{
		"started_utc":    result.started.UTC().Format(time.RFC3339Nano),
		"finished_utc":   result.finished.UTC().Format(time.RFC3339Nano),
		"elapsed_ms":     result.elapsed.Milliseconds(),
		"waited_ms":      result.waited.Milliseconds(),
		"rounds":         result.rounds,
		"tools":          result.tools,
		"delegations":    result.delegatedAfterWait,
		"xlsx_sha256":    result.digest,
		"xlsx_copy":      copied,
		"delivery_count": 1,
		"reply":          result.reply,
	}, "", "  ")
	require.NoError(t, err)
	reportPath := filepath.Join(dir, "evidence.json")
	require.NoError(t, os.WriteFile(reportPath, append(report, '\n'), 0o600))
	t.Logf("A06 evidence saved: %s and %s", reportPath, copied)
}

// TestA06ExcelRegressionCrosses300SecondsWithoutCancellingRoot replays the
// filed incident with a controlled clock: automatic collaboration mode, zero
// delegates, 27 rounds / 38 tool calls, then round 28 continues after 300.225s
// to generate a real XLSX. The channel observer disconnects immediately after
// admission. The original simulated conversation must receive it exactly once.
func TestA06ExcelRegressionCrosses300SecondsWithoutCancellingRoot(t *testing.T) {
	result := runA06SyntheticIM(t, 5*time.Second, func(ctx context.Context, clock *controlledReplayClock) (time.Duration, error) {
		// The old path cancelled the root at 300.225s. Advance the controlled
		// clock past that point and continue in round 28.
		clock.advance(300*time.Second + 225*time.Millisecond)
		if clock.elapsed <= 300*time.Second || ctx.Err() != nil {
			return clock.elapsed, fmt.Errorf("root did not survive past 300s: elapsed=%s err=%v", clock.elapsed, ctx.Err())
		}
		return clock.elapsed, nil
	})
	require.Equal(t, 27, result.rounds)
	require.Equal(t, 38, result.tools)
	t.Logf("A06 controlled replay digest=%s", result.digest)
}

// TestIsolatedA06RealOver300SecondsSyntheticIM is the opt-in wall-clock
// companion. It uses the synthetic IM bridge and never connects to a real
// group, private chat, credential or provider.
func TestIsolatedA06RealOver300SecondsSyntheticIM(t *testing.T) {
	if os.Getenv("OCTO_ISOLATED_LONG_WAIT") != "1" {
		t.Skip("set OCTO_ISOLATED_LONG_WAIT=1 to run the real >300s synthetic IM A06 replay")
	}
	result := runA06SyntheticIM(t, 7*time.Minute, func(ctx context.Context, clock *controlledReplayClock) (time.Duration, error) {
		started := time.Now()
		timer := time.NewTimer(301 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return time.Since(started), ctx.Err()
		case <-timer.C:
		}
		waited := time.Since(started)
		if waited < 301*time.Second {
			return waited, fmt.Errorf("wall-clock wait too short: %s", waited)
		}
		clock.advance(waited)
		if err := ctx.Err(); err != nil {
			return waited, fmt.Errorf("task cancelled during real wait: %w", err)
		}
		return waited, nil
	})
	require.GreaterOrEqual(t, result.waited, 301*time.Second)
	require.GreaterOrEqual(t, result.elapsed, 301*time.Second)
	require.Equal(t, 27, result.rounds)
	require.Equal(t, 38, result.tools)
	require.Zero(t, result.delegatedAfterWait)
	writeA06Evidence(t, result)
	t.Logf("A06 isolated synthetic IM started=%s finished=%s elapsed=%s waited=%s xlsx=%s sha256=%s deliveries=1 reply=%q",
		result.started.UTC().Format(time.RFC3339Nano), result.finished.UTC().Format(time.RFC3339Nano),
		result.elapsed, result.waited, result.xlsxPath, result.digest, result.reply)
}
