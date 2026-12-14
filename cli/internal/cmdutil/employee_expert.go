package cmdutil

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/cli/internal/identity"
	sdk "github.com/Tencent/WeKnora/client"
)

const employeePrefix = "/api/v1/employee/"

var employeeID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// The launcher narrows the local surface. The server checks every grant,
// identity, revision, task owner and budget independently.
func employeeTools() map[string]bool {
	if !EmployeeMode() || identity.MixedConnection() {
		return nil
	}
	allowed := make(map[string]bool)
	for _, value := range strings.Split(identity.Env("EMPLOYEE_TOOLS"), ",") {
		name := strings.TrimSpace(value)
		switch name {
		case "expert_ask", "team_delegate", "task_get", "artifact_download":
			allowed[name] = true
		default:
			return nil
		}
	}
	return allowed
}

// EmployeeToolEnabled is shared by CLI discovery, MCP registration and calls.
func EmployeeToolEnabled(name string) bool { return employeeTools()[name] }

func employeeOperation(method, path string) string {
	if method == http.MethodPost {
		switch path {
		case employeePrefix + "experts/ask":
			return "expert_ask"
		case employeePrefix + "teams/delegate":
			return "team_delegate"
		}
	}
	if method == http.MethodGet && strings.HasPrefix(path, employeePrefix+"tasks/") {
		parts := strings.Split(strings.TrimPrefix(path, employeePrefix+"tasks/"), "/")
		if employeeID.MatchString(parts[0]) {
			if len(parts) == 1 {
				return "task_get"
			}
			if len(parts) == 3 && parts[1] == "artifacts" && employeeID.MatchString(parts[2]) {
				return "artifact_download"
			}
		}
	}
	return ""
}

// EmployeeRequest identifies the approved version and one logical submission.
type EmployeeRequest struct {
	ID             string `json:"id"`
	Revision       int64  `json:"revision"`
	Question       string `json:"question"`
	IdempotencyKey string `json:"idempotency_key"`
}

// EmployeeTask contains only employee-visible fields. Never forward raw wire JSON.
type EmployeeTask struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Answer    string `json:"answer,omitempty"`
	Artifacts []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artifacts,omitempty"`
}

func employeeRead(ctx context.Context, cli *sdk.Client, method, path string, body any) ([]byte, error) {
	op := employeeOperation(method, path)
	if !EmployeeToolEnabled(op) {
		return nil, NewError(CodeAuthForbidden, "employee operation unavailable")
	}
	resp, err := cli.Raw(ctx, method, path, body)
	if err != nil {
		return nil, NewError(CodeNetworkError, "employee request failed; reuse the original idempotency key if retrying")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, NewError(ClassifyHTTPStatus(resp.StatusCode), fmt.Sprintf("employee operation failed (HTTP %d)", resp.StatusCode))
	}
	if op == "artifact_download" {
		typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if err != nil || typ != "text/markdown" {
			return nil, NewError(CodeServerError, "expected a Markdown artifact")
		}
	}
	// JSON escaping can expand an otherwise valid 1 MiB answer sixfold.
	limit := int64(6<<20 + 4096)
	if op == "artifact_download" {
		limit = 1 << 20
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit || !utf8.Valid(data) {
		return nil, NewError(CodeServerError, "invalid or oversized employee response")
	}
	return data, nil
}

func safeEmployeeText(value string) bool {
	if CheckSafeText(value, "response") != nil {
		return false
	}
	for _, key := range []string{"API_KEY", "EXTERNAL_USER_TOKEN"} {
		if secret := strings.TrimSpace(identity.Env(key)); secret != "" && strings.Contains(value, secret) {
			return false
		}
	}
	return true
}

// RunEmployeeTask submits a scoped question or reads an existing task.
func RunEmployeeTask(ctx context.Context, cli *sdk.Client, op string, in EmployeeRequest) (*EmployeeTask, error) {
	if !employeeID.MatchString(in.ID) {
		return nil, NewError(CodeInputInvalidArgument, "invalid employee resource ID")
	}
	method, path := http.MethodPost, employeePrefix+"experts/ask"
	var body any
	switch op {
	case "task_get":
		method, path = http.MethodGet, employeePrefix+"tasks/"+in.ID
	case "expert_ask", "team_delegate":
		if in.Revision < 1 || !employeeID.MatchString(in.IdempotencyKey) || !utf8.ValidString(in.Question) || strings.TrimSpace(in.Question) == "" || utf8.RuneCountInString(in.Question) > 2000 || !safeEmployeeText(in.Question) {
			return nil, NewError(CodeInputInvalidArgument, "expected a positive revision, an idempotency key and a safe question of 1–2000 characters")
		}
		if op == "team_delegate" {
			path = employeePrefix + "teams/delegate"
		}
		body = in
	default:
		return nil, NewError(CodeAuthForbidden, "unknown employee operation")
	}
	data, err := employeeRead(ctx, cli, method, path, body)
	if err != nil {
		return nil, err
	}
	var result struct {
		Success bool         `json:"success"`
		Data    EmployeeTask `json:"data"`
	}
	invalid := NewError(CodeServerError, "invalid employee task response")
	task := &result.Data
	if json.Unmarshal(data, &result) != nil || !result.Success || !employeeID.MatchString(task.ID) || !safeEmployeeText(task.ID) ||
		(op == "task_get" && task.ID != in.ID) || len(task.Answer) > 1<<20 || !safeEmployeeText(task.Answer) {
		return nil, invalid
	}
	switch task.Status {
	case "succeeded", "running", "failed":
	default:
		return nil, invalid
	}
	for _, file := range task.Artifacts {
		if !employeeID.MatchString(file.ID) || !safeEmployeeText(file.ID) || !safeEmployeeText(file.Name) {
			return nil, invalid
		}
	}
	return task, nil
}

// EmployeeArtifact returns bounded Markdown. The server cannot choose a local filename.
func EmployeeArtifact(ctx context.Context, cli *sdk.Client, taskID, artifactID string) (string, error) {
	if !employeeID.MatchString(taskID) || !employeeID.MatchString(artifactID) {
		return "", NewError(CodeInputInvalidArgument, "invalid task or artifact ID")
	}
	data, err := employeeRead(ctx, cli, http.MethodGet, employeePrefix+"tasks/"+taskID+"/artifacts/"+artifactID, nil)
	if err != nil {
		return "", err
	}
	if !safeEmployeeText(string(data)) {
		return "", NewError(CodeServerError, "invalid employee artifact")
	}
	return string(data), nil
}
