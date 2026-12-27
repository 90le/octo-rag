package openaicompletions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

var dsmlTestOptions = &api.Options{Tools: []api.Tool{{
	Type: "function", Function: api.FunctionDef{Name: "search_knowledge"},
}}}

const dsmlSample = "先查一下。\n<｜DSML｜function_calls>\n" +
	"<｜DSML｜invoke name=\"search_knowledge\">\n" +
	"<｜DSML｜parameter name=\"query\" string=\"true\">c2p_tber_0024</｜DSML｜parameter>\n" +
	"<｜DSML｜parameter name=\"limit\" string=\"false\">5</｜DSML｜parameter>\n" +
	"</｜DSML｜invoke>\n" +
	"<｜DSML｜invoke name=\"search_knowledge\">\n" +
	"<｜DSML｜parameter name=\"query\" string=\"true\">c2p_err_0024 是什么故障</｜DSML｜parameter>\n" +
	"</｜DSML｜invoke>\n" +
	"</｜DSML｜function_calls>"

func TestExtractDSMLToolCalls(t *testing.T) {
	rest, calls := extractDSMLToolCalls(dsmlSample, dsmlTestOptions)
	if rest != "先查一下。\n" {
		t.Fatalf("rest = %q", rest)
	}
	if len(calls) != 2 || calls[0].Function.Name != "search_knowledge" {
		t.Fatalf("calls = %+v", calls)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatal(err)
	}
	if args["query"] != "c2p_tber_0024" || args["limit"] != float64(5) {
		t.Fatalf("args = %v", args)
	}
	if calls[0].ID == "" || calls[0].ID == calls[1].ID {
		t.Fatalf("ids = %q %q", calls[0].ID, calls[1].ID)
	}
}

func TestDSMLFilterStreamedByteByByte(t *testing.T) {
	f := dsmlFilter{options: dsmlTestOptions}
	shown := ""
	for i := range len(dsmlSample) {
		shown += f.Feed(dsmlSample[i : i+1])
	}
	rest, calls := f.Flush(true)
	if shown != "先查一下。\n" || rest != "" {
		t.Fatalf("shown = %q rest = %q", shown, rest)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
}

func TestDSMLFilterPassesPlainText(t *testing.T) {
	f := dsmlFilter{options: dsmlTestOptions}
	shown := f.Feed("a < b and <c")
	rest, calls := f.Flush(true)
	if shown+rest != "a < b and <c" || calls != nil {
		t.Fatalf("shown=%q rest=%q calls=%v", shown, rest, calls)
	}
}

func TestDSMLMalformedKeptVisible(t *testing.T) {
	in := "x <｜DSML｜function_calls> broken"
	rest, calls := extractDSMLToolCalls(in, dsmlTestOptions)
	if rest != in || calls != nil {
		t.Fatalf("rest=%q calls=%v", rest, calls)
	}
}

// deepseek-flash repeats the bar on both sides and shortens the envelope tag
// to calls, so the single-bar sample above never matched what it emits.
const dsmlDoubledSample = "先查一下。\n<｜｜DSML｜｜ calls>\n" +
	"<｜｜DSML｜｜invoke name=\"confirm\">\n" +
	"<｜｜DSML｜｜parameter name=\"arguments\" string=\"false\">{\"deviceId\": 15}</｜｜DSML｜｜parameter>\n" +
	"</｜｜DSML｜｜invoke>\n" +
	"</｜｜DSML｜｜ calls>"

var dsmlDoubledOptions = &api.Options{Tools: []api.Tool{{
	Type: "function", Function: api.FunctionDef{Name: "confirm"},
}}}

func TestExtractDSMLToolCallsDoubledBars(t *testing.T) {
	rest, calls := extractDSMLToolCalls(dsmlDoubledSample, dsmlDoubledOptions)
	if rest != "先查一下。\n" {
		t.Fatalf("rest = %q", rest)
	}
	if len(calls) != 1 || calls[0].Function.Name != "confirm" {
		t.Fatalf("calls = %+v", calls)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatal(err)
	}
	// The leaked call carries its arguments as one JSON parameter, so they stay
	// nested under the parameter name.
	if nested, ok := args["arguments"].(map[string]any); !ok || nested["deviceId"] != float64(15) {
		t.Fatalf("args = %v", args)
	}
}

func TestDSMLFilterStreamedDoubledBars(t *testing.T) {
	f := dsmlFilter{options: dsmlDoubledOptions}
	shown := ""
	for i := range len(dsmlDoubledSample) {
		shown += f.Feed(dsmlDoubledSample[i : i+1])
	}
	rest, calls := f.Flush(true)
	if shown != "先查一下。\n" || rest != "" {
		t.Fatalf("shown = %q rest = %q", shown, rest)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
}

func TestDSMLToolArgumentSanitizationAndPreambleBacktickRecovery(t *testing.T) {
	block := `<｜DSML｜function_calls><｜DSML｜invoke name="search_knowledge">` +
		`<｜DSML｜parameter name="query" string="true">alpha</｜DSML｜parameter>` +
		`</｜DSML｜invoke></｜DSML｜function_calls>`

	t.Run("preamble with closed inline code and closed fences recovers", func(t *testing.T) {
		recoverCases := []struct {
			name        string
			preamble    string
			wantContent string
		}{
			{
				name:        "closed_inline_backtick",
				preamble:    "Let me check `foo` now.\n",
				wantContent: "Let me check `foo` now.\n",
			},
			{
				name:        "closed_double_backtick",
				preamble:    "Use `` `bar` `` first.\n",
				wantContent: "Use `` `bar` `` first.\n",
			},
			{
				name:        "closed_triple_backtick_fence",
				preamble:    "```go\nfmt.Println(\"ok\")\n```\n",
				wantContent: "```go\nfmt.Println(\"ok\")\n```\n",
			},
			{
				name:        "closed_tilde_fence",
				preamble:    "~~~txt\nsample\n~~~\n",
				wantContent: "~~~txt\nsample\n~~~\n",
			},
		}
		for _, tc := range recoverCases {
			t.Run(tc.name, func(t *testing.T) {
				full := tc.preamble + block
				rest, calls := extractDSMLToolCalls(full, dsmlTestOptions)
				require.Equal(t, tc.wantContent, rest)
				require.Len(t, calls, 1)
				require.Equal(t, `{"query":"alpha"}`, calls[0].Function.Arguments)

				f := dsmlFilter{options: dsmlTestOptions}
				var shown strings.Builder
				for i := range len(full) {
					shown.WriteString(f.Feed(full[i : i+1]))
				}
				tail, streamCalls := f.Flush(true)
				require.Equal(t, tc.wantContent, shown.String()+tail)
				require.Len(t, streamCalls, 1)
				require.Equal(t, `{"query":"alpha"}`, streamCalls[0].Function.Arguments)
			})
		}
	})

	t.Run("unclosed fences and inline spans stay unrecovered", func(t *testing.T) {
		stayCases := []string{
			"Example:\n```xml\n" + block + "\n```",
			"Example:\n```xml\n" + block,
			"Example:\n~~~xml\n" + block + "\n~~~",
			"Example: `" + block + "`",
			"Unclosed `inline span\n" + block,
		}
		for _, in := range stayCases {
			rest, calls := extractDSMLToolCalls(in, dsmlTestOptions)
			require.Equal(t, in, rest)
			require.Nil(t, calls)
		}
	})

	t.Run("sanitizeDSMLInToolCallArguments strips leaked tails and preserves docs", func(t *testing.T) {
		cases := []struct {
			name        string
			input       string
			want        string
			wantChanged bool
		}{
			{
				name:        "closing_parameter_invoke_function_calls",
				input:       `{"query":"alpha</｜DSML｜parameter>\n</｜DSML｜invoke>\n</｜DSML｜function_calls>"}`,
				want:        `{"query":"alpha"}`,
				wantChanged: true,
			},
			{
				name:        "halfwidth_and_zwsp_variants",
				input:       "{\"query\":\"alpha</\u200b|DSML\u200b|parameter>\\n<|\u200bDSML|parameter name=\\\"limit\\\" string=\\\"false\\\">5</|DSML|parameter>\\n</|DSML|invoke>\"}",
				want:        `{"query":"alpha"}`,
				wantChanged: true,
			},
			{
				name:        "unclosed_leaked_parameter_tail",
				input:       `{"query":"alpha<｜DSML｜parameter name=\"limit\" string=\"false\">10","id":9007199254740993}`,
				want:        `{"id":9007199254740993,"query":"alpha"}`,
				wantChanged: true,
			},
			{
				name:        "nested_object_and_doubled_bars",
				input:       `{"nested":{"path":"/workspace/input/a.md</｜｜DSML｜｜parameter>\n</｜｜DSML｜｜ calls>"}}`,
				want:        `{"nested":{"path":"/workspace/input/a.md"}}`,
				wantChanged: true,
			},
			{
				name:        "legitimate_markdown_fenced_dsml_doc_untouched",
				input:       "{\"path\":\"guide.md\",\"content\":\"# DSML\\n```xml\\n<｜DSML｜function_calls>\\n<｜DSML｜invoke name=\\\"search\\\">\\n<｜DSML｜parameter name=\\\"q\\\">hi</｜DSML｜parameter>\\n</｜DSML｜invoke>\\n</｜DSML｜function_calls>\\n```\"}",
				wantChanged: false,
			},
			{
				name:        "legitimate_balanced_dsml_block_untouched",
				input:       `{"content":"Example:\n<｜DSML｜function_calls>\n<｜DSML｜invoke name=\"a\">\n<｜DSML｜parameter name=\"x\">1</｜DSML｜parameter>\n</｜DSML｜invoke>\n</｜DSML｜function_calls>"}`,
				wantChanged: false,
			},
			{
				name:        "legitimate_prose_after_tag_untouched",
				input:       `{"content":"The </｜DSML｜parameter> tag closes a parameter in DSML."}`,
				wantChanged: false,
			},
			{
				name:        "legitimate_fenced_doc_plus_leaked_tail_strips_only_tail",
				input:       "{\"content\":\"# Guide\\n```xml\\n<｜DSML｜function_calls>\\n```</｜DSML｜parameter>\\n</｜DSML｜invoke>\"}",
				want:        "{\"content\":\"# Guide\\n```xml\\n<｜DSML｜function_calls>\\n```\"}",
				wantChanged: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, changed := sanitizeDSMLInToolCallArguments(tc.input)
				require.Equal(t, tc.wantChanged, changed)
				if tc.wantChanged {
					require.Equal(t, tc.want, got)
				} else {
					require.Equal(t, tc.input, got)
				}
			})
		}
	})

	t.Run("Chat and ChatStream sanitize native tool call arguments", func(t *testing.T) {
		t.Setenv("SSRF_WHITELIST", "127.0.0.1")
		dirtyArgs := `{"query":"hello</｜DSML｜parameter>\n</｜DSML｜invoke>"}`
		cleanArgs := `{"query":"hello"}`

		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if !stream {
						_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
							"message": map[string]any{
								"tool_calls": []any{map[string]any{
									"id":   "call-1",
									"type": "function",
									"function": map[string]any{
										"name":      "search_knowledge",
										"arguments": dirtyArgs,
									},
								}},
							},
							"finish_reason": "tool_calls",
						}}})
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					split := len(dirtyArgs) / 2
					chunks := []map[string]any{
						{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{
							"index": 0, "id": "call-1", "type": "function",
							"function": map[string]any{"name": "search_knowledge", "arguments": dirtyArgs[:split]},
						}}}}}},
						{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{
							"index":    0,
							"function": map[string]any{"arguments": dirtyArgs[split:]},
						}}}, "finish_reason": "tool_calls"}}},
					}
					for _, chunk := range chunks {
						b, _ := json.Marshal(chunk)
						_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
					}
					_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				}))
				defer srv.Close()

				c := New(Config{
					Endpoint: api.Endpoint{BaseURL: srv.URL, Model: "m"},
					Settings: api.DefaultOpenAICompletions(),
				})
				msgs := []api.Message{{Role: "user", Content: "test"}}
				if !stream {
					resp, err := c.Chat(context.Background(), msgs, dsmlTestOptions)
					require.NoError(t, err)
					require.Len(t, resp.ToolCalls, 1)
					require.Equal(t, cleanArgs, resp.ToolCalls[0].Function.Arguments)
					return
				}
				ch, err := c.ChatStream(context.Background(), msgs, dsmlTestOptions)
				require.NoError(t, err)
				var finalCalls []types.LLMToolCall
				for resp := range ch {
					require.NotEqual(t, types.ResponseTypeError, resp.ResponseType, resp.Content)
					if resp.Done {
						finalCalls = resp.ToolCalls
					}
				}
				require.Len(t, finalCalls, 1)
				require.Equal(t, cleanArgs, finalCalls[0].Function.Arguments)
			})
		}
	})
}
