package format

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRenderProgressCardCompactSingleAgentStructure(t *testing.T) {
	t.Parallel()

	res := RenderProgressCard(ProgressCardInput{
		Mode:            CardModeCompact,
		ReasoningID:     "rid-1",
		State:           "reasoning",
		Elapsed:         12 * time.Second,
		DetailLevel:     ProgressDetailDetailed,
		Expansion:       ProgressExpansionExpanded,
		Step:            3,
		ThinkingSeconds: 4,
		ThinkingChars:   320,
		OutputChars:     0,
		TTFTMs:          1200,
		PendingQueue:    2,
		ActiveToolLabel: "wiki_read_page",
		Timeline: []ProgressTimelineEntry{
			{ToolName: "search_knowledge", Status: "done", DurationMs: 420},
			{ToolName: "wiki_read_page", Status: "active"},
		},
		Files: &ProgressFileSection{
			Saved: 2,
			Sent:  1,
			Names: []string{"/workspace/output/report.pdf", "summary.md"},
		},
	})

	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)

	// Wire envelope & AdaptiveCard 1.5 structure.
	require.Equal(t, 17, res.Payload["type"])
	require.Equal(t, CardProfileOctoV1, res.Payload["profile"])
	require.Equal(t, CardVersion15, res.Payload["card_version"])
	require.NotEmpty(t, res.Payload["plain"])

	// Header, badge, active status, single-line summary bar.
	require.Contains(t, text, "回复进度")
	require.Contains(t, text, "第 3 步")
	require.Equal(t, "正在阅读知识百科", res.StatusLabel)
	require.Equal(t, "Accent", res.StatusTone)
	require.Contains(t, res.Summary, "已用时 12 秒")
	require.Contains(t, res.Summary, "首字 1.2s")
	require.Contains(t, res.Summary, "第 3 步")
	require.Contains(t, res.Summary, "2 次工具")
	require.Contains(t, res.Summary, "排队中 2 条")
	require.Contains(t, res.Summary, "已发 1 个文件")

	// Compact interactive toggles + embedded SVG chevrons.
	require.Contains(t, text, `"Action.ToggleVisibility"`)
	require.Contains(t, text, "data:image/svg+xml,")
	require.Contains(t, text, `"p_details"`)
	require.Contains(t, text, `"pa_open"`)
	require.Contains(t, text, `"pl_details"`)
	require.Contains(t, text, `"pt_details"`)
	require.Contains(t, text, `"pf_details"`)

	// Sections content.
	require.Contains(t, text, "实时动态")
	require.Contains(t, text, "深度思考：已思考 4 秒，320 字符")
	require.Contains(t, text, "工具执行")
	require.Contains(t, text, "执行中 1/2")
	require.Contains(t, text, "检索知识库 (420ms)")
	require.Contains(t, text, "文件交付")
	require.Contains(t, text, "report.pdf")
	require.Contains(t, text, "summary.md")
	// Directory path must be stripped from filenames.
	require.NotContains(t, text, "/workspace/output/")

	// Zero legacy bureaucratic boilerplate.
	for _, banned := range []string{
		"仅查询当前会话可访问的资料",
		"仅在独立工作区中编辑文件，尚未外发",
		"核对原文与问题的关联",
		"仅查询当前允许访问的来源",
		"为本次任务准备隔离环境",
	} {
		require.NotContains(t, text, banned)
	}
}

func TestRenderProgressCardAnsweringOutputCountAndTimelineOverflow(t *testing.T) {
	t.Parallel()

	timeline := make([]ProgressTimelineEntry, 0, 14)
	for i := range 14 {
		status := "done"
		if i == 13 {
			status = "failed"
		}
		timeline = append(timeline, ProgressTimelineEntry{
			ToolName:   "shell_exec",
			Status:     status,
			DurationMs: int64((i + 1) * 100),
		})
	}

	res := RenderProgressCard(ProgressCardInput{
		Mode:        CardModeCompact,
		State:       "answering",
		Elapsed:     65 * time.Second,
		DetailLevel: ProgressDetailDetailed,
		OutputChars: 1240,
		TTFTMs:      850,
		Timeline:    timeline,
	})

	require.Equal(t, "正在生成回复（已输出 1,240 字）", res.StatusLabel)
	require.Equal(t, "输出中", res.Badge)
	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)
	require.Contains(t, text, "另有 4 条更早记录")
	require.Contains(t, text, "异常 1/14")
	require.Contains(t, text, "正在生成：已输出 1,240 字")
	require.Contains(t, text, "运行沙箱命令 (1.4s)")
	require.Contains(t, res.Summary, "已用时 1 分 5 秒")
	require.Contains(t, res.Summary, "首字 850ms")
	require.Contains(t, res.Summary, "14 次工具")
}

func TestRenderProgressCardUnifiedTeamSectionAndTerminalAutoCollapse(t *testing.T) {
	t.Parallel()

	res := RenderProgressCard(ProgressCardInput{
		Mode:            CardModeCompact,
		State:           "completed",
		Elapsed:         42 * time.Second,
		DetailLevel:     ProgressDetailDetailed,
		Expansion:       ProgressExpansionAll, // must still auto-collapse on terminal!
		TeamReferences:  5,
		TeamAttachments: 2,
		StatusOverride:  "协作已回复",
		ToneOverride:    "Good",
		Team: &ProgressTeamSection{
			TaskID:       "012345abcdef",
			Title:        "多智能体协作 · 产品调研 · 012345abcdef",
			Summary:      "已完成 3/4",
			Detail:       "参与 4 个智能体 · 已完成 3/4 · 1 项超时",
			Tone:         "Warning",
			CommandTitle: "任务操作 · 在当前会话发送",
			CommandHint:  "查看详情 012345abcdef · 继续追问 012345abcdef 内容",
			Members: []ProgressTeamMember{
				{Label: "客户反馈", Stage: "已完成", Status: "done"},
				{Label: "产品数据", Stage: "已完成", Status: "done"},
				{Label: "竞品研究", Stage: "已完成", Status: "done"},
				{Label: "产品策略", Stage: "超时", Status: "failed"},
			},
		},
	})

	require.Equal(t, "已完成", res.Badge)
	require.Equal(t, "Good", res.StatusTone)
	require.Contains(t, res.Summary, "引用 5 条")
	require.Contains(t, res.Summary, "附件 2 个")

	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)
	require.Contains(t, text, "智能体分工")
	require.Contains(t, text, "已完成 3/4")
	require.Contains(t, text, "客户反馈 · 已完成")
	require.Contains(t, text, "产品策略 · 超时")
	// Live section is never rendered on terminal frames.
	require.NotContains(t, text, "实时动态")

	// Verify p_details is collapsed (isVisible: false) even though Expansion was All.
	require.Contains(t, text, `"id":"p_details","isVisible":false`)
}

func TestRenderProgressCardDisplayFallbackIsFlatTextOnly(t *testing.T) {
	t.Parallel()

	res := RenderProgressCard(ProgressCardInput{
		Mode:            CardModeDisplay,
		State:           "reasoning",
		Elapsed:         9 * time.Second,
		DetailLevel:     ProgressDetailDetailed,
		Step:            2,
		ActiveToolLabel: "search_knowledge",
		Timeline: []ProgressTimelineEntry{
			{ToolName: "search_knowledge", Status: "active"},
		},
	})

	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)
	require.Equal(t, 17, res.Payload["type"])
	require.Equal(t, CardProfileOctoV1, res.Payload["profile"])
	require.Contains(t, text, `"type":"AdaptiveCard"`)
	require.Contains(t, text, "回复进度 · 第 2 步")
	require.Contains(t, text, "正在检索知识库")
	// Flat display fallback must NOT contain SVG, Images, Containers, ColumnSets, or ToggleVisibility.
	require.NotContains(t, text, "data:image/svg+xml")
	require.NotContains(t, text, `"Action.ToggleVisibility"`)
	require.NotContains(t, text, `"type":"Image"`)
	require.NotContains(t, text, `"type":"Container"`)
	require.NotContains(t, text, `"type":"ColumnSet"`)
}

func TestRenderProgressCardStoppedReceiptIsStrictlyMinimal(t *testing.T) {
	t.Parallel()

	res := RenderProgressCard(ProgressCardInput{
		Mode:            CardModeCompact,
		State:           "stopped",
		Elapsed:         120 * time.Second,
		Step:            5,
		ThinkingChars:   999,
		OutputChars:     500,
		PendingQueue:    3,
		ActiveToolLabel: "shell_exec",
		Timeline: []ProgressTimelineEntry{
			{ToolName: "shell_exec", Status: "active"},
		},
		Team: &ProgressTeamSection{
			TaskID:  "012345abcdef",
			Members: []ProgressTeamMember{{Label: "客户反馈", Stage: "运行中", Status: "active"}},
		},
		Files: &ProgressFileSection{Saved: 2, Sent: 1, Names: []string{"secret-doc.pdf"}},
	})

	require.Equal(t, "stopped", res.State)
	require.Equal(t, "任务已停止", res.StatusLabel)
	require.Equal(t, "已中断", res.Badge)
	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)
	for _, forbidden := range []string{"客户反馈", "secret-doc.pdf", "运行沙箱命令", "排队中", "深度思考", "012345abcdef"} {
		require.NotContains(t, text, forbidden)
	}
}

func TestRenderProgressCardZeroLeakageSanitization(t *testing.T) {
	t.Parallel()

	res := RenderProgressCard(ProgressCardInput{
		Mode:            CardModeCompact,
		State:           "reasoning",
		Elapsed:         5 * time.Second,
		DetailLevel:     ProgressDetailDetailed,
		ActiveToolLabel: "untrusted secret raw prompt",
		BackgroundNote:  "host DSH 10.20.30.40 Bearer sk-live1234567890 bf_token_abc12345 https://admin:pw@192.168.1.9/api",
		Notice:          "raw api_key=supersecret999 localhost:8080 172.16.0.9",
		Timeline: []ProgressTimelineEntry{
			{ToolName: "untrusted_custom_tool_with_secret_arg", Status: "active"},
			{ToolName: "edit_sandbox_file", Status: "done", DurationMs: 250},
		},
		Files: &ProgressFileSection{
			Saved: 1,
			Sent:  1,
			Names: []string{`/etc/shadow/secret_bf_12345678.txt`},
		},
	})

	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)

	for _, leaked := range []string{
		"untrusted secret",
		"untrusted_custom_tool",
		"DSH",
		"10.20.30.40",
		"sk-live1234567890",
		"bf_token_abc12345",
		"admin:pw",
		"192.168.1.9",
		"supersecret999",
		"localhost",
		"172.16.0.9",
		"/etc/shadow",
		"bf_12345678",
	} {
		require.NotContains(t, text, leaked, "sensitive string %q leaked into rendered card", leaked)
	}
	require.Contains(t, text, "执行工具")
	require.Contains(t, text, "编辑工作区文件 (250ms)")
}

func TestRenderProgressCardBudgetDegradesGracefullyUnder16KiB(t *testing.T) {
	t.Parallel()

	timeline := make([]ProgressTimelineEntry, 0, 20)
	for i := range 20 {
		timeline = append(timeline, ProgressTimelineEntry{
			ToolName:   "search_knowledge",
			Status:     "done",
			DurationMs: int64((i + 1) * 150),
		})
	}
	members := make([]ProgressTeamMember, 0, 16)
	for i := range 16 {
		members = append(members, ProgressTeamMember{
			Label:  fmt.Sprintf("成员 %d", i+1),
			Stage:  "正在检索知识库并整理分析结果",
			Status: "active",
		})
	}
	names := make([]string, 0, 8)
	for i := range 8 {
		names = append(names, fmt.Sprintf("report-deliverable-%d.xlsx", i+1))
	}

	input := ProgressCardInput{
		Mode:            CardModeCompact,
		State:           "reasoning",
		Elapsed:         30 * time.Second,
		DetailLevel:     ProgressDetailDetailed,
		Step:            6,
		ThinkingChars:   800,
		ThinkingSeconds: 15,
		OutputChars:     400,
		TTFTMs:          1500,
		Timeline:        timeline,
		Team: &ProgressTeamSection{
			TaskID:       "012345abcdef",
			Title:        "多智能体协作 · 012345abcdef",
			Summary:      "已完成 8/16",
			Detail:       "参与 16 个智能体 · 已完成 8/16 · 8 项处理中",
			Members:      members,
			CommandTitle: "任务操作 · 在本群或子区 @机器人 发送",
			CommandHint:  "查看详情 012345abcdef · 停止任务 012345abcdef（或 /stop）",
		},
		Files: &ProgressFileSection{
			Saved: 8,
			Sent:  4,
			Names: names,
		},
	}

	// Default 16 KiB budget must fit comfortably.
	res16k, ok := RenderProgressCardWithBudget(input, DefaultProgressMaxPayloadBytes, 256)
	require.True(t, ok)
	raw16k, err := json.Marshal(res16k.Payload)
	require.NoError(t, err)
	require.LessOrEqual(t, len(raw16k)+256, DefaultProgressMaxPayloadBytes)

	// Tight budget forces graceful degradation to minimal without failing.
	resTight, ok := RenderProgressCardWithBudget(input, 1500, 64)
	require.True(t, ok)
	require.Equal(t, ProgressDetailMinimal, resTight.DetailLevel)
	rawTight, err := json.Marshal(resTight.Payload)
	require.NoError(t, err)
	require.LessOrEqual(t, len(rawTight)+64, 1500)

	// Impossibly tiny budget fails closed cleanly.
	_, ok = RenderProgressCardWithBudget(input, 100, 0)
	require.False(t, ok)
}

func TestRenderProgressCardFingerprintHourScaleDedupAndQuietReminder(t *testing.T) {
	t.Parallel()

	base := ProgressCardInput{
		Mode:            CardModeCompact,
		State:           "reasoning",
		DetailLevel:     ProgressDetailDetailed,
		Step:            2,
		ThinkingChars:   100,
		ThinkingSeconds: 5,
		Timeline:        []ProgressTimelineEntry{{ToolName: "search_knowledge", Status: "active"}},
	}

	b10s := base
	b10s.Elapsed = 10 * time.Second
	b45m := base
	b45m.Elapsed = 45*time.Minute + 12*time.Second
	b45m.ThinkingSeconds = 60
	b2h := base
	b2h.Elapsed = 2*time.Hour + 15*time.Minute
	b2h.ThinkingSeconds = 300

	r1 := RenderProgressCard(b10s)
	r2 := RenderProgressCard(b45m)
	r3 := RenderProgressCard(b2h)
	require.Len(t, r1.Fingerprint, 64)
	require.Equal(t, r1.Fingerprint, r2.Fingerprint)
	require.Equal(t, r1.Fingerprint, r3.Fingerprint)

	// Semantic change changes fingerprint.
	bChanged := b2h
	bChanged.Timeline = []ProgressTimelineEntry{
		{ToolName: "search_knowledge", Status: "done", DurationMs: 500},
		{ToolName: "read_document", Status: "active"},
	}
	require.NotEqual(t, r3.Fingerprint, RenderProgressCard(bChanged).Fingerprint)

	// Quiet reminder annotates Accent only, never overwrites Warning/Attention/Good.
	bQuiet := b45m
	bQuiet.Quiet = true
	rq := RenderProgressCard(bQuiet)
	require.True(t, strings.HasPrefix(rq.StatusLabel, "上次更新 · "))
	require.Equal(t, "Warning", rq.StatusTone)
	require.NotEqual(t, r2.Fingerprint, rq.Fingerprint)

	bWarn := bQuiet
	bWarn.StatusOverride = "有子任务等待审批或答复"
	bWarn.ToneOverride = "Warning"
	rw := RenderProgressCard(bWarn)
	require.Equal(t, "有子任务等待审批或答复", rw.StatusLabel)
	require.Equal(t, "Warning", rw.StatusTone)
}
