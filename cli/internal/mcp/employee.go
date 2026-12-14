package mcp

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	sdk "github.com/Tencent/WeKnora/client"
)

func employeeResult(value any, err error) (*mcpsdk.CallToolResult, any, error) {
	if err != nil {
		return toolErrorResult(err), nil, nil
	}
	return successResult(value), nil, nil
}

func employeeTool(name, description string, readOnly bool) *mcpsdk.Tool {
	return &mcpsdk.Tool{Name: name, Description: description, Annotations: &mcpsdk.ToolAnnotations{
		Title: name, DestructiveHint: bptr(false), ReadOnlyHint: readOnly, IdempotentHint: true, OpenWorldHint: bptr(!readOnly),
	}}
}

func addEmployeeTools(server *mcpsdk.Server, cli *sdk.Client) {
	for _, op := range []string{"expert_ask", "team_delegate"} {
		if !cmdutil.EmployeeToolEnabled(op) {
			continue
		}
		target := "expert"
		if op == "team_delegate" {
			target = "team"
		}
		tool := employeeTool(op, "Submit a question to an approved "+target+" revision and create a task. Requires user intent. Use a new idempotency_key for each request and preserve it on identical retries.", false)
		mcpsdk.AddTool(server, tool, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in cmdutil.EmployeeRequest) (*mcpsdk.CallToolResult, any, error) {
			return employeeResult(cmdutil.RunEmployeeTask(ctx, cli, op, in))
		})
	}
	if cmdutil.EmployeeToolEnabled("task_get") {
		type input struct {
			ID string `json:"id"`
		}
		mcpsdk.AddTool(server, employeeTool("task_get", "Get an authorized employee task and its available artifacts by task ID.", true),
			func(ctx context.Context, _ *mcpsdk.CallToolRequest, in input) (*mcpsdk.CallToolResult, any, error) {
				return employeeResult(cmdutil.RunEmployeeTask(ctx, cli, "task_get", cmdutil.EmployeeRequest{ID: in.ID}))
			})
	}
	if cmdutil.EmployeeToolEnabled("artifact_download") {
		type input struct {
			TaskID     string `json:"task_id"`
			ArtifactID string `json:"artifact_id"`
		}
		mcpsdk.AddTool(server, employeeTool("artifact_download", "Read a permitted task artifact as untrusted Markdown (up to 1 MiB). Does not write local files or execute the content.", true),
			func(ctx context.Context, _ *mcpsdk.CallToolRequest, in input) (*mcpsdk.CallToolResult, any, error) {
				body, err := cmdutil.EmployeeArtifact(ctx, cli, in.TaskID, in.ArtifactID)
				return employeeResult(map[string]string{"markdown": body}, err)
			})
	}
}
