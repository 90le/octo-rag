package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// TestA06ExcelRegressionCrosses300SecondsWithoutCancellingRoot replays the
// filed incident with a controlled clock: automatic collaboration mode, zero
// delegates, 27 rounds / 38 tool calls, then round 28 continues after 300.225s
// to generate a real XLSX. The channel observer disconnects immediately after
// admission. The original simulated conversation must receive it exactly once.
func TestA06ExcelRegressionCrosses300SecondsWithoutCancellingRoot(t *testing.T) {
	f := newBridgeFixture(t)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 300,
	}
	clock := &controlledReplayClock{}
	xlsxPath := filepath.Join(t.TempDir(), "汽车客户广告监测参数.xlsx")
	var generatedDigest string
	var rounds, tools int
	f.sessions.run = func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		if ctx.Err() != nil {
			return ctx.Err()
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
		turn, ok := ctx.Value(octoTeamTurnKey{}).(*octoTeamTurn)
		if !ok || turn == nil {
			return fmt.Errorf("automatic collaboration turn was not admitted")
		}
		turn.mu.Lock()
		delegated := len(turn.status.Tasks)
		turn.mu.Unlock()
		if delegated != 0 {
			return fmt.Errorf("expected zero delegations, got %d", delegated)
		}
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
			return fmt.Errorf("invalid synthetic schedule length %d", len(schedule))
		}
		counts := map[string]int{}
		for round, calls := range schedule {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rounds = round + 1
			for _, name := range calls {
				tools++
				counts[name]++
			}
		}
		if rounds != 27 || tools != 38 || counts["search_knowledge"] != 17 || counts["read_document"] != 11 ||
			counts["list_documents"] != 3 || counts["todo_write"] != 2 || counts["shell"] != 2 || counts["write_script"] != 3 {
			return fmt.Errorf("unexpected replay counts rounds=%d tools=%d", rounds, tools)
		}
		// The old path cancelled the root at 300.225s. Advance the controlled
		// clock past that point and continue in round 28.
		clock.advance(300*time.Second + 225*time.Millisecond)
		if clock.elapsed <= 300*time.Second || ctx.Err() != nil {
			return fmt.Errorf("root did not survive past 300s: elapsed=%s err=%v", clock.elapsed, ctx.Err())
		}

		wb := excelize.NewFile()
		defer func() { _ = wb.Close() }()
		const sheet = "广告监测参数"
		if err := wb.SetSheetName("Sheet1", sheet); err != nil {
			return err
		}
		rows := [][]any{
			{"品牌", "车型", "参数项", "参数值", "出处"},
			{"示例汽车", "示例车型", "广告监测窗口", "30 天", "合成知识库/广告监测规范.md#L12"},
			{"示例汽车", "示例车型", "归因模型", "末次点击", "合成知识库/归因口径.md#L8"},
		}
		for i, row := range rows {
			cell, err := excelize.CoordinatesToCellName(1, i+1)
			if err != nil {
				return err
			}
			if err := wb.SetSheetRow(sheet, cell, &row); err != nil {
				return err
			}
		}
		const sources = "来源清单"
		if _, err := wb.NewSheet(sources); err != nil {
			return err
		}
		if err := wb.SetSheetRow(sources, "A1", &[]any{"来源", "版本", "适用范围", "参数依据"}); err != nil {
			return err
		}
		if err := wb.SaveAs(xlsxPath); err != nil {
			return err
		}
		raw, err := os.ReadFile(xlsxPath)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		generatedDigest = hex.EncodeToString(sum[:])
		return bus.Emit(ctx, event.Event{
			Type: event.EventAgentComplete, SessionID: req.Session.ID,
			Data: event.AgentCompleteData{FinalAnswer: "A06_XLSX_OK digest=" + generatedDigest + " file=" + filepath.Base(xlsxPath)},
		})
	}

	msg := f.input(t, "owner", "group", "按广告监测参数生成汽车客户方案表格")
	observer, disconnect := context.WithCancel(context.Background())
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
	case <-time.After(5 * time.Second):
		t.Fatal("detached task did not complete")
	}

	f.adapter.mu.Lock()
	replies := append([]string(nil), f.adapter.replies[msg.MessageID]...)
	f.adapter.mu.Unlock()
	require.Len(t, replies, 1, "original simulated conversation must receive exactly one delivery")
	require.Contains(t, replies[0], "A06_XLSX_OK")
	require.Contains(t, replies[0], generatedDigest)

	opened, err := excelize.OpenFile(xlsxPath)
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

	// Replaying the same native message cannot create a second task or send.
	require.NoError(t, f.service.HandleMessage(context.Background(), msg, "channel"))
	f.adapter.mu.Lock()
	require.Len(t, f.adapter.replies[msg.MessageID], 1)
	f.adapter.mu.Unlock()
}
