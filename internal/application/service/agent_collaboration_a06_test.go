package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	excelize "github.com/xuri/excelize/v2"
)

type a06ControlledClock struct {
	mu      sync.Mutex
	elapsed time.Duration
}

func (c *a06ControlledClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.elapsed += d
}

type a06EngineTool struct {
	tools.BaseTool
	execute func(context.Context, json.RawMessage) (*types.ToolResult, error)
}

func (t *a06EngineTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	return t.execute(ctx, args)
}

type a06ToolState struct {
	mu         sync.Mutex
	counts     map[string]int
	script     string
	dir        string
	xlsx       string
	digest     string
	beforeTest func(context.Context) error
}

func (s *a06ToolState) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[name]
}

func (s *a06ToolState) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, n := range s.counts {
		total += n
	}
	return total
}

func (s *a06ToolState) tool(name string) *a06EngineTool {
	return &a06EngineTool{
		BaseTool: tools.NewBaseTool(name, "A06 synthetic "+name, json.RawMessage(`{"type":"object"}`)),
		execute: func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			s.mu.Lock()
			s.counts[name]++
			n := s.counts[name]
			s.mu.Unlock()
			switch name {
			case "search_knowledge", "read_document", "list_documents":
				return &types.ToolResult{Success: true, Output: fmt.Sprintf("合成广告监测资料 #%d", n)}, nil
			case "todo_write":
				return tools.NewTodoWriteTool().Execute(ctx, args)
			case "write_script":
				p := filepath.Join(s.dir, fmt.Sprintf("generate_%d.go", n))
				if err := os.WriteFile(p, []byte(a06XLSXScript), 0o600); err != nil {
					return nil, err
				}
				s.mu.Lock()
				s.script = p
				s.mu.Unlock()
				return &types.ToolResult{Success: true, Output: "脚本已写入：" + filepath.Base(p)}, nil
			case "shell":
				var input struct {
					Mode string `json:"mode"`
				}
				_ = json.Unmarshal(args, &input)
				if input.Mode != "run" {
					out, err := exec.CommandContext(ctx, "go", "version").CombinedOutput()
					if err != nil {
						return nil, fmt.Errorf("shell probe: %w: %s", err, out)
					}
					return &types.ToolResult{Success: true, Output: strings.TrimSpace(string(out))}, nil
				}
				if s.beforeTest != nil {
					if err := s.beforeTest(ctx); err != nil {
						return nil, err
					}
				}
				s.mu.Lock()
				script := s.script
				s.mu.Unlock()
				if script == "" {
					return nil, fmt.Errorf("generation script was not written")
				}
				cmd := exec.CommandContext(ctx, "go", "run", script)
				cmd.Dir = s.dir
				cmd.Env = append(os.Environ(), "GO111MODULE=off", "GOTOOLCHAIN=local", "A06_XLSX="+s.xlsx)
				out, err := cmd.CombinedOutput()
				if err != nil {
					return nil, fmt.Errorf("xlsx script failed: %w: %s", err, out)
				}
				raw, err := os.ReadFile(s.xlsx)
				if err != nil {
					return nil, err
				}
				sum := sha256.Sum256(raw)
				digest := hex.EncodeToString(sum[:])
				s.mu.Lock()
				s.digest = digest
				s.mu.Unlock()
				return &types.ToolResult{Success: true, Output: fmt.Sprintf("A06_XLSX_OK digest=%s file=%s", digest, filepath.Base(s.xlsx))}, nil
			default:
				return nil, fmt.Errorf("unexpected synthetic tool %s", name)
			}
		},
	}
}

type a06EngineModel struct {
	mu       sync.Mutex
	calls    int
	schedule [][]string
	state    *a06ToolState
	clock    *a06ControlledClock
	final    string
}

func a06Stream(resp types.StreamResponse) <-chan types.StreamResponse {
	ch := make(chan types.StreamResponse, 1)
	ch <- resp
	close(ch)
	return ch
}

func (m *a06EngineModel) ChatStream(ctx context.Context, _ []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	if _, bounded := ctx.Deadline(); bounded {
		return nil, fmt.Errorf("root context acquired a 300s collaboration deadline")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.calls++
	call := m.calls
	m.mu.Unlock()
	if call <= len(m.schedule) {
		var calls []types.LLMToolCall
		for i, name := range m.schedule[call-1] {
			args := `{}`
			if name == "todo_write" {
				args = `{"task":"汽车客户广告监测参数","steps":[{"id":"one","description":"整理参数","status":"completed"}]}`
			}
			calls = append(calls, types.LLMToolCall{
				ID: fmt.Sprintf("round-%d-call-%d", call, i+1), Type: "function",
				Function: types.FunctionCall{Name: name, Arguments: args},
			})
		}
		return a06Stream(types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls", ToolCalls: calls,
		}), nil
	}
	if call == len(m.schedule)+1 {
		if m.state.total() != 38 {
			return nil, fmt.Errorf("expected 38 tool calls before round 28, got %d", m.state.total())
		}
		m.clock.advance(300*time.Second + 225*time.Millisecond)
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("root cancelled after crossing 300s: %w", err)
		}
		return a06Stream(types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls",
			ToolCalls: []types.LLMToolCall{{
				ID: "round-28-run-script", Type: "function",
				Function: types.FunctionCall{Name: "shell", Arguments: `{"mode":"run"}`},
			}},
		}), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	digest := ""
	if m.state != nil {
		m.state.mu.Lock()
		digest = m.state.digest
		m.state.mu.Unlock()
	}
	answer := m.final
	if answer == "" {
		answer = fmt.Sprintf("A06_XLSX_OK digest=%s file=%s", digest, filepath.Base(m.state.xlsx))
	}
	return a06Stream(types.StreamResponse{
		ResponseType: types.ResponseTypeAnswer, Content: answer, Done: true, FinishReason: "stop",
	}), nil
}

func (*a06EngineModel) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return nil, fmt.Errorf("unexpected non-streaming model call")
}
func (*a06EngineModel) GetModelName() string { return "a06-engine-replay" }
func (*a06EngineModel) GetModelID() string   { return "a06-engine-replay-model" }

func TestA06AttachChannelAgentEngineToolPathCrosses300Seconds(t *testing.T) {
	f := newChannelTestTurn(t)
	f.cfg.MaxIterations = types.UnlimitedMaxIterations
	f.cfg.MaxContextTokens = 128000
	f.cfg.MaxCompletionTokens = 4096
	f.cfg.Collaboration = &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4, TimeoutSeconds: 300,
	}
	dir := t.TempDir()
	clock := &a06ControlledClock{}
	state := &a06ToolState{
		counts: map[string]int{}, dir: dir,
		xlsx: filepath.Join(dir, "汽车客户广告监测参数.xlsx"),
	}
	registry := tools.NewToolRegistry()
	for _, name := range []string{"search_knowledge", "read_document", "list_documents", "todo_write", "shell", "write_script"} {
		registry.RegisterTool(state.tool(name))
	}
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
	model := &a06EngineModel{schedule: schedule, state: state, clock: clock}
	engine := agent.NewAgentEngine(f.cfg, model, registry, nil, nil, nil, "parent", "")
	require.NotNil(t, engine)

	handled, err := f.service.attachChannel(f.ctx, engine, registry, f.cfg, "parent", "message")
	require.NoError(t, err)
	require.True(t, handled)
	turn := f.service.channelTurn(f.scope)
	require.NotNil(t, turn)
	defer turn.parent.End(false)
	group := f.group(t)
	require.Equal(t, 300, group.Config.TimeoutSeconds)
	require.True(t, group.Deadline.IsZero(), "collaboration timeout must not become the root deadline")

	runCtx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	result, err := engine.Execute(runCtx, "parent", "message", "生成汽车客户广告监测参数表", nil)
	require.NoError(t, err)
	require.True(t, result.IsComplete)
	require.Len(t, result.RoundSteps, 29, "28 tool rounds followed by the final answer")
	require.Len(t, result.RoundSteps[27].ToolCalls, 1)
	require.GreaterOrEqual(t, model.calls, 29)
	require.Equal(t, 39, state.total(), "27 rounds/38 calls plus one post-300s script execution")
	require.Equal(t, 17, state.count("search_knowledge"))
	require.Equal(t, 11, state.count("read_document"))
	require.Equal(t, 3, state.count("list_documents"))
	require.Equal(t, 3, state.count("shell"))
	require.Equal(t, 3, state.count("write_script"))
	require.Equal(t, 2, state.count("todo_write"))
	require.GreaterOrEqual(t, clock.elapsed, 300*time.Second+225*time.Millisecond)
	require.NotEmpty(t, state.digest)
	require.Contains(t, result.FinalAnswer, "A06_XLSX_OK")
	require.Contains(t, result.FinalAnswer, state.digest)
	require.Contains(t, result.FinalAnswer, "汽车客户广告监测参数.xlsx")
	require.Empty(t, f.group(t).Members, "automatic collaboration must stay at zero delegations")

	opened, err := excelize.OpenFile(state.xlsx)
	require.NoError(t, err)
	defer func() { _ = opened.Close() }()
	require.ElementsMatch(t, []string{"广告监测参数", "来源清单"}, opened.GetSheetList())
	rows, err := opened.GetRows("广告监测参数")
	require.NoError(t, err)
	require.Equal(t, []string{"品牌", "车型", "参数项", "参数值", "出处"}, rows[0])
	require.Equal(t, []string{"示例汽车", "示例车型", "广告监测窗口", "30 天", "合成知识库/广告监测规范.md#L12"}, rows[1])
	require.Equal(t, []string{"示例汽车", "示例车型", "归因模型", "末次点击", "合成知识库/归因口径.md#L8"}, rows[2])
	sources, err := opened.GetRows("来源清单")
	require.NoError(t, err)
	require.Equal(t, []string{"来源", "版本", "适用范围", "参数依据"}, sources[0])
}

const a06XLSXScript = `package main

import (
	"archive/zip"
	"fmt"
	"os"
	"strings"
)

func esc(v string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(v)
}

func row(n int, values ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<row r=\"%d\">", n)
	for i, value := range values {
		fmt.Fprintf(&b, "<c r=\"%c%d\" t=\"inlineStr\"><is><t>%s</t></is></c>", 'A'+i, n, esc(value))
	}
	b.WriteString("</row>")
	return b.String()
}

func main() {
	path := os.Getenv("A06_XLSX")
	if path == "" {
		panic("missing A06_XLSX")
	}
	file, err := os.Create(path)
	if err != nil {
		panic(err)
	}
	z := zip.NewWriter(file)
	add := func(name, body string) {
		w, err := z.Create(name)
		if err != nil {
			panic(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			panic(err)
		}
	}
	add("[Content_Types].xml", "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>"+
		"<Types xmlns=\"http://schemas.openxmlformats.org/package/2006/content-types\">"+
		"<Default Extension=\"rels\" ContentType=\"application/vnd.openxmlformats-package.relationships+xml\"/>"+
		"<Default Extension=\"xml\" ContentType=\"application/xml\"/>"+
		"<Override PartName=\"/xl/workbook.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml\"/>"+
		"<Override PartName=\"/xl/worksheets/sheet1.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml\"/>"+
		"<Override PartName=\"/xl/worksheets/sheet2.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml\"/>"+
		"</Types>")
	add("_rels/.rels", "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?><Relationships xmlns=\"http://schemas.openxmlformats.org/package/2006/relationships\"><Relationship Id=\"rId1\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument\" Target=\"xl/workbook.xml\"/></Relationships>")
	add("xl/workbook.xml", "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?><workbook xmlns=\"http://schemas.openxmlformats.org/spreadsheetml/2006/main\" xmlns:r=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships\"><sheets><sheet name=\"广告监测参数\" sheetId=\"1\" r:id=\"rId1\"/><sheet name=\"来源清单\" sheetId=\"2\" r:id=\"rId2\"/></sheets></workbook>")
	add("xl/_rels/workbook.xml.rels", "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>"+
		"<Relationships xmlns=\"http://schemas.openxmlformats.org/package/2006/relationships\">"+
		"<Relationship Id=\"rId1\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet\" Target=\"worksheets/sheet1.xml\"/>"+
		"<Relationship Id=\"rId2\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet\" Target=\"worksheets/sheet2.xml\"/>"+
		"</Relationships>")
	sheet1 := row(1, "品牌", "车型", "参数项", "参数值", "出处") +
		row(2, "示例汽车", "示例车型", "广告监测窗口", "30 天", "合成知识库/广告监测规范.md#L12") +
		row(3, "示例汽车", "示例车型", "归因模型", "末次点击", "合成知识库/归因口径.md#L8")
	add("xl/worksheets/sheet1.xml", "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?><worksheet xmlns=\"http://schemas.openxmlformats.org/spreadsheetml/2006/main\"><sheetData>"+sheet1+"</sheetData></worksheet>")
	sheet2 := row(1, "来源", "版本", "适用范围", "参数依据")
	add("xl/worksheets/sheet2.xml", "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?><worksheet xmlns=\"http://schemas.openxmlformats.org/spreadsheetml/2006/main\"><sheetData>"+sheet2+"</sheetData></worksheet>")
	if err := z.Close(); err != nil {
		panic(err)
	}
	if err := file.Close(); err != nil {
		panic(err)
	}
}
`
