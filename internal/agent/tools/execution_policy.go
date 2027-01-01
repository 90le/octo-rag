package tools

import (
	"encoding/json"
	"path"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/agent/policy"
)

// ConcurrencyMode governs how the agent engine schedules a tool call within a
// multi-tool round.
type ConcurrencyMode int

const (
	// ConcurrencyBarrier drains all prior calls, runs this call synchronously,
	// and completes before any later call starts.
	ConcurrencyBarrier ConcurrencyMode = iota
	// ConcurrencyParallel allows concurrent execution with other parallel and
	// keyed calls (subject to read-after-write key checks in the scheduler).
	ConcurrencyParallel
	// ConcurrencyKeyed allows concurrent execution across distinct resource
	// keys while strictly serializing calls that share the same key in model
	// order.
	ConcurrencyKeyed
)

// CanRunConcurrently is an explicit allowlist of built-in reads. Mutations,
// arbitrary code, and unknown/MCP tools form execution barriers. In particular,
// a file write must finish before the next shell or skill call starts.
func CanRunConcurrently(name string) bool {
	switch name {
	case ToolSourceBrowse, ToolGitHubReleaseLookup, ToolSearchKnowledge, ToolReadDocument, ToolListDocuments,
		ToolQueryKnowledgeGraph, ToolSearchConversations,
		ToolSearchMemory, ToolDataSchema, ToolDataAnalysis, ToolFindOperations,
		ToolWebSearch, ToolWebFetch,
		ToolReadFile, ToolListSandboxFiles,
		ToolWikiSearch, ToolWikiReadPage, ToolWikiReadIssue:
		return true
	default:
		return false
	}
}

// ClassifyConcurrency returns the scheduling mode and (for ConcurrencyKeyed)
// the normalized resource key for a tool call. Any tool that may prompt for
// confirmation/approval or whose target key cannot be parsed fails closed to
// ConcurrencyBarrier.
func ClassifyConcurrency(name, rawArgs string, registry *ToolRegistry) (ConcurrencyMode, string) {
	if toolMayRequireApproval(name, registry) {
		return ConcurrencyBarrier, ""
	}
	if CanRunConcurrently(name) {
		return ConcurrencyParallel, ""
	}
	switch name {
	case ToolThinking:
		return ConcurrencyKeyed, "thinking"
	case ToolTodoWrite:
		return ConcurrencyKeyed, "todo_write"
	case ToolRunOperation:
		if isReadOnlyOperationCall(rawArgs, registry) {
			return ConcurrencyParallel, ""
		}
		return ConcurrencyBarrier, ""
	case ToolWriteSandboxFile, ToolEditSandboxFile:
		if key := extractSandboxPathKey(rawArgs); key != "" {
			return ConcurrencyKeyed, key
		}
		return ConcurrencyBarrier, ""
	case ToolWikiWritePage, ToolWikiReplaceText:
		if key := extractWikiSlugKey(rawArgs); key != "" {
			return ConcurrencyKeyed, key
		}
		return ConcurrencyBarrier, ""
	default:
		return ConcurrencyBarrier, ""
	}
}

// ExtractReadResourceKey returns the resource key a read tool depends on when
// mutations to that same resource domain appear in the same round. An empty
// string means the read is independent (or, for directory/search scans, handled
// separately via ReadDependsOnDomain).
func ExtractReadResourceKey(name, rawArgs string) string {
	switch name {
	case ToolReadFile:
		return extractSandboxPathKey(rawArgs)
	case ToolWikiReadPage:
		return extractWikiSlugKey(rawArgs)
	default:
		return ""
	}
}

// ReadDependsOnDomain reports whether a read tool scans an entire mutation
// domain (such as directory listing or wiki search) and must drain prior
// mutations in that domain before running.
func ReadDependsOnDomain(name string) string {
	switch name {
	case ToolListSandboxFiles:
		return "sandbox:"
	case ToolWikiSearch:
		return "wiki:"
	default:
		return ""
	}
}

func toolMayRequireApproval(name string, registry *ToolRegistry) bool {
	if registry == nil {
		return false
	}
	tool, err := registry.GetTool(name)
	if err != nil || tool == nil {
		return false
	}
	if confirmed, ok := tool.(*ConfirmedTool); ok {
		verdict := policy.Decide(policy.Action{Risk: confirmed.risk}, confirmed.access.Rules())
		if verdict != policy.Allow {
			return true
		}
		tool = confirmed.inner
	}
	switch t := tool.(type) {
	case *WriteSandboxFileTool:
		return t.approvals.Gate != nil || t.approvals.Reviewer != nil
	case *EditSandboxFileTool:
		return t.approvals.Gate != nil || t.approvals.Reviewer != nil
	}
	return false
}

func isReadOnlyOperationCall(rawArgs string, registry *ToolRegistry) bool {
	if registry == nil || strings.TrimSpace(rawArgs) == "" {
		return false
	}
	tool, err := registry.GetTool(ToolRunOperation)
	if err != nil || tool == nil {
		return false
	}
	if confirmed, ok := tool.(*ConfirmedTool); ok {
		tool = confirmed.inner
	}
	runOp, ok := tool.(*RunOperationTool)
	if !ok || runOp == nil || runOp.rt.Catalog == nil {
		return false
	}
	var input struct {
		Operation string `json:"operation"`
	}
	if json.Unmarshal([]byte(rawArgs), &input) != nil {
		return false
	}
	opID := strings.TrimSpace(input.Operation)
	if opID == "" {
		return false
	}
	op, ok := runOp.rt.Catalog.Get(opID)
	return ok && op.Risk == operations.RiskRead
}

func extractSandboxPathKey(rawArgs string) string {
	if strings.TrimSpace(rawArgs) == "" {
		return ""
	}
	var input struct {
		Path string `json:"path"`
	}
	if json.Unmarshal([]byte(rawArgs), &input) != nil {
		return ""
	}
	p := strings.TrimSpace(input.Path)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	clean := path.Clean(p)
	if clean == "." || clean == "" {
		return ""
	}
	// Normalize relative paths the same way sandbox writes resolve them so
	// "output/a.py" and "/workspace/output/a.py" collide on one key.
	if !strings.HasPrefix(clean, "/") {
		clean = "/workspace/" + strings.TrimPrefix(clean, "./")
		clean = path.Clean(clean)
	}
	return "sandbox:" + clean
}

func extractWikiSlugKey(rawArgs string) string {
	if strings.TrimSpace(rawArgs) == "" {
		return ""
	}
	var input struct {
		Slug string `json:"slug"`
	}
	if json.Unmarshal([]byte(rawArgs), &input) != nil {
		return ""
	}
	slug, err := normalizeAndValidateWikiSlug(input.Slug)
	if err != nil || slug == "" {
		return ""
	}
	return "wiki:" + slug
}
