// Package tools — write_sandbox_file.
//
// Lets the LLM write a text file into the current session's sandbox without
// stuffing the bytes through a shell_exec heredoc. shell_exec keeps an 8 KiB
// command cap; generated scripts (PPT builders, reports) routinely exceed it.
//
// Design notes:
//   - Session-scoped: the sandbox is resolved from ToolExecContext.SessionID.
//   - Path guardrail: writes stay under the session layout's WriteRoots and
//     never under InputDir (staged attachments are the user's, not ours).
//     Remote sessions collect OutputDir for download; host sessions with an
//     empty OutputDir edit in place. Only the InputDir half is enforced here;
//     "finished deliverable" is guidance the tool cannot judge.
//   - Content stays out of ToolResult.Data/Output: the model already has the
//     bytes it just sent. The result is path + size so the next call can
//     shell_exec the file.
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	persistent "github.com/Tencent/WeKnora/internal/workspace"
)

// maxWriteSandboxBytes is the absolute ceiling on one write. It is a resource
// guard, not a claim about what the model can emit: the real limit on a single
// call is the round's completion-token budget, which is usually far smaller.
// See writeBudgetBytes.
const maxWriteSandboxBytes = 256 * 1024

// maxSandboxFileBytes bounds the file a sequence of appends can build up. One
// call still cannot carry more than maxWriteSandboxBytes; this only stops an
// unbounded append loop from filling the sandbox.
const maxSandboxFileBytes = 8 * 1024 * 1024

// bytesPerCompletionToken converts the round's completion-token budget into
// the byte length the model can actually fit in `content`.
//
// Deliberately pessimistic. A CJK character is one token and three UTF-8
// bytes; ASCII source runs three to four bytes per token; JSON string escaping
// inflates both. Advertising a size the model cannot reach is exactly the
// failure this replaces — the model plans a 256KB write, gets cut off at the
// token cap, and retries the same doomed call — so the number must err low.
const bytesPerCompletionToken = 2

// completionTokensReservedForCall covers everything in the response that is
// not file content: the tool name, the path, JSON scaffolding, and any prose
// the model emits before deciding to call the tool.
const completionTokensReservedForCall = 512

// writeBudgetBytes is the largest `content` a single call can carry given the
// round's completion-token budget. A non-positive budget means the caller does
// not know, in which case only the hard cap applies.
func writeBudgetBytes(completionTokens int) int {
	if completionTokens <= 0 {
		return maxWriteSandboxBytes
	}
	usable := completionTokens - completionTokensReservedForCall
	if usable < 1 {
		usable = 1
	}
	return min(usable*bytesPerCompletionToken, maxWriteSandboxBytes)
}

// Write modes accepted by write_sandbox_file.
const (
	writeModeOverwrite = "overwrite"
	writeModeAppend    = "append"
)

// writeSandboxMissingFieldHint is appended when schema validation fails
// (typically a truncated call that only sent `content`).
const writeSandboxMissingFieldHint = "\nIf the previous call was truncated, retry with a complete JSON object: " +
	"put `path` first (e.g. /workspace/output/script.py), then `content`. Split large files."

// SandboxFileSink is the file-store slice write_sandbox_file needs.
// Production uses *sandbox.SessionBoundManager via SessionFileStore.
//
// It is not write-only: append mode has to see the file that is already there.
// The remote backends expose no atomic append, so this reads and rewrites the
// whole file, which is what edit_sandbox_file already does.
type SandboxFileSink interface {
	StatSessionFile(ctx context.Context, sessionID, filePath string) (*sandbox.RemoteStatEntry, error)
	ReadSessionFile(ctx context.Context, sessionID, filePath string) ([]byte, error)
	WriteSessionWorkspaceFile(ctx context.Context, sessionID, filePath string, content []byte) error
}

func activeIMWorkspace(ctx context.Context) bool {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	return ok && grant.AllowProject && grant.TurnBarrier.RequiresProjectHydration()
}

func sandboxMutationLimit(ctx context.Context, sink SandboxFileSink, fallback int) int {
	if file, ok := sink.(*projectToolFile); ok && file.persistentIM {
		_, maxFile := sandbox.EffectiveIMProjectLimits(ctx)
		return int(maxFile)
	}
	return fallback
}

func unifiedWorkspaceSink(sink SandboxFileSink) bool {
	var store any = sink
	if f, ok := sink.(*projectToolFile); ok {
		store = f.store
	}
	unified, ok := store.(interface{ UnifiedWorkspacePaths() bool })
	return ok && unified.UnifiedWorkspacePaths()
}

func mutationPath(ctx context.Context, sink SandboxFileSink, file string) string {
	f, project := sink.(*projectToolFile)
	if unifiedWorkspaceSink(sink) || project && f.persistentIM && !sandbox.LegacyIMProject(ctx) {
		if rest, ok := strings.CutPrefix(file, sandbox.SessionProjectRoot+"/"); ok {
			return sandbox.SessionWorkspaceRoot + "/" + rest
		}
	}
	return file
}

func workspaceSizeNotice(ctx context.Context, sink SandboxFileSink, size int) string {
	maxAttach := types.EffectiveIMAttachmentBytes(ctx)
	if f, ok := sink.(*projectToolFile); ok && f.persistentIM && int64(size) > maxAttach {
		return fmt.Sprintf("文件已写入本轮会话工作区（%.1f MiB），超过 IM 渠道单附件 %d MiB 上限。提交成功后可登录网页版会话工作区下载，或拆分、压缩后再发送。\n", float64(size)/(1<<20), maxAttach>>20)
	}
	return ""
}

// Select the controlled store before any generic stat, read or write. Never
// normalize traversal into (or out of) the project working copy.
func sandboxWriteTarget(ctx context.Context, sink SandboxFileSink, layout sandbox.WorkspaceLayout,
	sid, raw, clean string, readLimit int64,
) (SandboxFileSink, error) {
	if layout.ProjectDir == "" || layout.IsHost() {
		return sink, nil
	}
	absolute := strings.TrimSpace(raw)
	if !path.IsAbs(absolute) {
		absolute = layout.Root + "/" + absolute
	}
	active := activeIMWorkspace(ctx)
	if active && (workspace.IsUnder(absolute, layout.Root) || workspace.IsUnder(clean, layout.Root)) {
		if absolute != clean || raw != strings.TrimSpace(raw) {
			return nil, sandbox.ErrIMProjectInvalid
		}
		if workspace.IsUnder(clean, layout.OutputDir) && clean != layout.OutputDir {
			return sink, nil
		}
		legacy := sandbox.LegacyIMProject(ctx)
		if legacy && !workspace.IsUnder(clean, layout.ProjectDir) {
			// Keep the ordinary container write path and its Shell authorization.
			// Never expose reserved input, skill or metadata paths for mutation.
			if _, err := workspace.IMWorkspaceRelative(absolute); err != nil {
				return nil, err
			}
			return sink, nil
		}
		rel, err := workspace.IMWorkspaceRelativeIn(absolute, legacy)
		if err != nil {
			return nil, err
		}
		absolute = layout.ProjectDir + "/" + rel
		clean = absolute
		_, readLimit = sandbox.EffectiveIMProjectLimits(ctx)
	}
	if !workspace.IsUnder(clean, layout.ProjectDir) && !workspace.IsUnder(absolute, layout.ProjectDir) {
		return sink, nil
	}
	rel, ok := strings.CutPrefix(absolute, layout.ProjectDir+"/")
	if types.IsIMSandboxTurn(ctx) && (raw != strings.TrimSpace(raw) || !persistent.IsSafePersistentPath(rel)) {
		return nil, fmt.Errorf("invalid persistent project path: rename the file or folder, " +
			"avoiding reserved device names, trailing dots or spaces, and special characters such as colon")
	}
	if _, err := workspace.CleanProjectRelativePathIn(layout, rel); !ok || absolute != clean || err != nil {
		return nil, sandbox.ErrIMProjectInvalid
	}
	if types.IsIMSandboxTurn(ctx) {
		grant, ok := types.IMSandboxGrantFromContext(ctx)
		identity, native := types.IMWorkspaceIdentityFromContext(ctx)
		if !ok || !grant.AllowProject || grant.SessionID != sid || !native || !identity.Project ||
			identity.SessionID != sid || identity.TenantID != grant.TenantID || grant.Revalidate(ctx) != nil {
			return nil, types.ErrIMSandboxDenied
		}
	}
	store, ok := sink.(sandbox.WorkingProjectFiles)
	if !ok {
		return nil, sandbox.ErrIMProjectInvalid
	}
	return &projectToolFile{store: store, limit: readLimit, persistentIM: active}, nil
}

// Each tool invocation owns one adapter. Stat and read consume the same
// bounded, verified bytes while the caller holds the per-file lock.
type projectToolFile struct {
	persistentIM bool
	store        sandbox.WorkingProjectFiles
	limit        int64
	current      []byte
	previous     string
}

func (f *projectToolFile) StatSessionFile(ctx context.Context, sid, file string) (*sandbox.RemoteStatEntry, error) {
	data, err := f.ReadSessionFile(ctx, sid, file)
	if err != nil {
		return nil, err
	}
	return &sandbox.RemoteStatEntry{Path: file, Type: sandbox.RemoteEntryFile, Size: int64(len(data))}, nil
}

func (f *projectToolFile) ReadSessionFile(ctx context.Context, sid, file string) ([]byte, error) {
	if f.previous == "" {
		data, err := f.store.ReadWorkingProjectFile(ctx, sid, file, f.limit)
		if err != nil {
			return nil, err
		}
		f.current = data
		f.previous = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return f.current, nil
}

func (f *projectToolFile) WriteSessionWorkspaceFile(ctx context.Context, sid, file string, data []byte) error {
	return f.store.WriteWorkingProjectFile(ctx, sid, file, data, f.previous)
}

// writeSandboxFileDescription carries one %s, filled with the size guidance
// derived from the round's completion-token budget.
const writeSandboxFileDescription = `Create, overwrite, or append a text file inside the session sandbox,
excluding /workspace/input.
/workspace/output is collected for download, so it holds finished deliverables only; put drafts, scratch and
intermediate files in any other directory under /workspace. Send both path and content (path first).
Use edit_sandbox_file for small changes to an existing file. File content does not pass through shell quoting.
Large files: first call uses mode=overwrite (default), subsequent calls use mode=append with only the next chunk. Keep calls in order and inspect the reported running byte count. A refused/truncated call wrote nothing; retry that chunk with complete JSON, never duplicate successful chunks.
%s
Binary content is not accepted. The result reports the absolute path and total size without echoing content.`

// WriteSandboxFileInput defines the input parameters for write_sandbox_file.
//
// The byte limit is deliberately absent from the `content` description: it
// depends on the agent's per-round token budget and is stated in the tool
// description, which is built per session.
type WriteSandboxFileInput struct {
	ExpectedSHA256 string `json:"expected_sha256,omitempty" jsonschema:"Require this current file SHA-256 from read_file."`
	Path           string `json:"path" jsonschema:"Absolute or /workspace-relative sandbox path to write, excluding /workspace/input. Use the artifact output directory for finished deliverables only; intermediate files belong elsewhere."` //nolint:lll // JSON schema tags must remain on one line.
	Content        string `json:"content" jsonschema:"Full text for overwrite or only the next chunk for append. Respect the per-call budget."`                                                                                                //nolint:lll // one-line struct tag
	Mode           string `json:"mode,omitempty" jsonschema:"How to apply content: 'overwrite' (default) replaces the file, 'append' adds to the end of an existing file. Use append to build a large file across several calls."`             //nolint:lll // one-line struct tag
}

// WriteSandboxFileTool writes a text file into the session sandbox.
type WriteSandboxFileTool struct {
	mutations *fileMutationQueue
	BaseTool
	sessionBound
	sink            SandboxFileSink
	sizeGuidance    string
	projectGuidance string
	approvals       HostApprovals
}

// NewWriteSandboxFileTool constructs the tool. `sink` MUST NOT be nil.
//
// completionTokens is the agent's per-round completion-token budget, which is
// what actually bounds how much the model can emit in one call. It shapes the
// size guidance in the description; it is not enforced, for the reasons in
// Execute. Pass 0 when it is not known.
func NewWriteSandboxFileTool(sink SandboxFileSink, completionTokens int) *WriteSandboxFileTool {
	return &WriteSandboxFileTool{
		BaseTool: BaseTool{
			name:   ToolWriteSandboxFile,
			schema: utils.GenerateSchema[WriteSandboxFileInput](),
		},
		sink:         sink,
		sizeGuidance: writeSizeGuidance(writeBudgetBytes(completionTokens)),
	}
}

// WithHostApprovals lets writes outside the host workspace be approved.
func (t *WriteSandboxFileTool) WithHostApprovals(h HostApprovals) *WriteSandboxFileTool {
	if t != nil {
		t.approvals = h
	}
	return t
}

// WithProjectGuidance adds the server-confirmed persistence contract.
func (t *WriteSandboxFileTool) WithProjectGuidance(guidance string) {
	t.projectGuidance = guidance
}

// Description is built from the session sandbox layout so host paths never
// hard-code /workspace.
func (t *WriteSandboxFileTool) Description() string {
	if t == nil {
		return ""
	}
	layout := t.boundLayout()
	description := writeSandboxDescription(layout, t.sizeGuidance)
	if t.projectGuidance != "" && layout.ProjectDir == sandbox.SessionProjectRoot && !layout.IsHost() {
		description = strings.Replace(description, fmt.Sprintf("capped at %d bytes", maxSandboxFileBytes), "capped at 100 MiB for persistent files and 8 MiB for temporary files", 1)
		description += "\n" + t.projectGuidance
	}
	return description
}

// Parameters rewrites workspace paths in the schema to match the session layout.
func (t *WriteSandboxFileTool) Parameters() json.RawMessage {
	if t == nil {
		return nil
	}
	return schemaForLayout(t.schema, t.boundLayout())
}

func (t *WriteSandboxFileTool) boundLayout() sandbox.WorkspaceLayout {
	if t == nil {
		return sandbox.RemoteWorkspaceLayout()
	}
	return t.describeLayout(t.sink)
}

func writeSandboxDescription(l sandbox.WorkspaceLayout, sizeGuidance string) string {
	if l.IsHost() {
		return fmt.Sprintf(hostWriteSandboxFileDescription, layoutRootOrGeneric(l), sizeGuidance)
	}
	return fmt.Sprintf(rewriteRemoteWorkspaceCopy(writeSandboxFileDescription, l), sizeGuidance)
}

const hostWriteSandboxFileDescription = "Create, overwrite, or append a text file in %s, " +
	"or in a directory already approved for this session. " +
	"A file outside that can be written once the write is approved; only that one file is opened.\n" +
	"Send both path and content (path first). Use edit_sandbox_file for small changes to an existing file. " +
	"File content does not pass through shell quoting.\n" +
	"Large files: first call uses mode=overwrite (default), " +
	"subsequent calls use mode=append with only the next chunk. " +
	"Keep calls in order and inspect the reported running byte count. " +
	"A refused/truncated call wrote nothing; retry that chunk with complete JSON, " +
	"never duplicate successful chunks.\n" +
	"%s\n" +
	"Binary content is not accepted. The result reports the absolute path and total size without echoing content."

// writeSizeGuidance states how much content one call should carry and why.
//
// The number is a forecast of what fits in one response, not a rule the tool
// enforces — a call that lands intact is written whatever its size. The reason
// to respect it is the real one: go far past it and the response gets cut off
// mid-string, and a truncated call is refused before it ever reaches the tool.
// A model told only a number treats it as arbitrary; told that its own response
// length is the constraint, it splits the file instead of retrying.
func writeSizeGuidance(maxBytes int) string {
	if maxBytes >= maxWriteSandboxBytes {
		return fmt.Sprintf(
			"Keep `content` under about %d bytes per call. A larger file must be built "+
				"with `mode: \"append\"`. The whole file is capped at %d bytes.",
			maxBytes, maxSandboxFileBytes)
	}
	return fmt.Sprintf(
		"Keep `content` under about %d bytes per call, because that is what fits in one "+
			"response at this agent's token budget. Go much past it and the response is cut "+
			"off mid-string, which makes the call unusable and it will be refused. Split "+
			"anything longer across several calls with `mode: \"append\"`. The whole file is "+
			"capped at %d bytes.",
		maxBytes, maxSandboxFileBytes)
}

// Execute writes the requested file into the current session's sandbox.
func (t *WriteSandboxFileTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	logger.Infof(ctx, "[Tool][WriteSandboxFile] Execute started")

	var input WriteSandboxFileInput
	if err := json.Unmarshal(args, &input); err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("Failed to parse args: %v", err),
		}, nil
	}

	if t.sink == nil {
		return &types.ToolResult{
			Success: false,
			Error:   "sandbox file writing is not available in this deployment",
		}, nil
	}

	sessionID := resolveSandboxSessionID(ctx)
	if sessionID == "" {
		return &types.ToolResult{
			Success: false,
			Error:   "no session ID in context; write_sandbox_file must run inside an agent turn",
		}, nil
	}

	layout, layoutErr := executeWorkspaceLayout(ctx, sessionID, t.sink)
	if layoutErr != nil {
		return layoutErr, nil
	}

	trimmed := strings.TrimSpace(input.Path)
	if trimmed == "" {
		return &types.ToolResult{
			Success: false,
			Error: fmt.Sprintf(
				"path is required; write under %s",
				layoutScopeName(layout),
			),
		}, nil
	}

	clean := resolveIn(layout, trimmed)
	sink, err := sandboxWriteTarget(ctx, t.sink, layout, sessionID, input.Path, clean, maxSandboxFileBytes)
	if err != nil {
		return &types.ToolResult{Error: err.Error()}, nil
	}
	rootDir, inScope := writableRootIn(layout, clean)
	if !inScope && !layout.IsHost() {
		return &types.ToolResult{
			Success: false,
			Error:   writeScopeErrorIn(layout, input.Path),
		}, nil
	}

	// Only the file-size limit is enforced here, deliberately not the per-call
	// budget the description advertises.
	//
	// That budget is a forecast of what fits in one response, derived from
	// token math whose bytes-per-token factor swings by 3x between ASCII and
	// CJK. Content that reaches this point already arrived intact — a response
	// cut off at the token cap was refused in act.go, and arguments closed by
	// JSON repair were refused there too. Rejecting a complete payload for
	// beating a wrong forecast discards work already paid for and forces the
	// model to re-emit it in chunks, which costs strictly more and is more
	// likely to truncate than the call that just succeeded. Nor would the check
	// catch what it looks like it catches: a truncated write is usually SMALLER
	// than the budget and passes straight through.
	fileLimit := sandboxMutationLimit(ctx, sink, maxSandboxFileBytes)
	chunk := []byte(input.Content)
	if len(chunk) > fileLimit {
		return &types.ToolResult{
			Success: false,
			Error: fmt.Sprintf(
				"content is %d bytes, past the %d-byte file limit. Write the first part now "+
					"and send the rest with mode=%q",
				len(chunk), fileLimit, writeModeAppend,
			),
		}, nil
	}
	if isBinaryShellOutput(string(chunk)) {
		return &types.ToolResult{
			Success: false,
			Error: "binary content is not accepted; write a text script and have it produce binary files under " +
				modelSafeLayoutPath(layout.OutputDir, "the artifact output directory"),
		}, nil
	}

	mode, modeErr := normalizeWriteMode(input.Mode)
	if modeErr != "" {
		return &types.ToolResult{Success: false, Error: modeErr}, nil
	}

	if !inScope {
		rootDir = path.Dir(clean)
		apply := func(current []byte, exists bool) ([]byte, error) {
			if mode != writeModeAppend {
				return chunk, nil
			}
			if !exists {
				return nil, fmt.Errorf("it does not exist yet; write the first chunk with mode=%q", writeModeOverwrite)
			}
			return append(append([]byte(nil), current...), chunk...), nil
		}
		var refusal string
		ctx, refusal = authorizeHostWrite(
			ctx, t.sink, t.approvals, ToolWriteSandboxFile, sessionID, clean, mode, apply, "",
		)
		if refusal != "" {
			return &types.ToolResult{Success: false, Error: refusal}, nil
		}
	}

	// Held across the read and the write: an append that reads its base while
	// a sibling call is mid-write appends to bytes that no longer exist.
	release := t.mutations.lockSession(ctx, sessionID, mutationPath(ctx, sink, clean))
	if release == nil {
		return &types.ToolResult{Error: ctx.Err().Error()}, nil
	}
	defer release()
	var content []byte
	for attempt := 1; ; attempt++ {
		if err := sharedMutationAllowed(ctx, sessionID); err != nil {
			return &types.ToolResult{Error: err.Error()}, nil
		}

		content = chunk
		previous := ""
		if mode == writeModeOverwrite && input.ExpectedSHA256 != "" {
			stat, err := sink.StatSessionFile(ctx, sessionID, clean)
			if lost := imWorkspaceUnhealthyResult(err); lost != nil {
				return lost, nil
			}
			if err != nil || stat == nil || stat.Type != sandbox.RemoteEntryFile || stat.Size > int64(fileLimit) {
				return &types.ToolResult{Error: "cannot verify expected_sha256: current file missing, inaccessible or too large; re-read before retrying"}, nil
			}
			current, err := sink.ReadSessionFile(ctx, sessionID, clean)
			if lost := imWorkspaceUnhealthyResult(err); lost != nil {
				return lost, nil
			}
			if err != nil || len(current) > fileLimit {
				return &types.ToolResult{Error: "cannot verify expected_sha256: current file unreadable or too large"}, nil
			}
			previous = sandboxSHA256(current)
			if conflict := sandboxConflict(input.ExpectedSHA256, current); conflict != nil {
				return conflict, nil
			}
		}
		if mode == writeModeAppend {
			existing, appendErr := readForAppend(ctx, sink, sessionID, clean, len(chunk))
			if appendErr != nil {
				return appendErr, nil
			}
			previous = sandboxSHA256(existing)
			if conflict := sandboxConflict(input.ExpectedSHA256, existing); conflict != nil {
				return conflict, nil
			}
			if len(existing)+len(chunk) > fileLimit {
				return &types.ToolResult{
					Success: false,
					Error: fmt.Sprintf(
						"appending %d bytes would take %s past the %d-byte file limit (currently %d)",
						len(chunk), clean, fileLimit, len(existing),
					),
				}, nil
			}
			content = make([]byte, 0, len(existing)+len(chunk))
			content = append(content, existing...)
			content = append(content, chunk...)
		}

		if err := sharedMutationAllowed(ctx, sessionID); err != nil {
			return &types.ToolResult{Error: err.Error()}, nil
		}
		err = writeSandboxVersion(ctx, sink, sessionID, clean, content, previous, input.ExpectedSHA256 != "")
		if lost := imWorkspaceUnhealthyResult(err); lost != nil {
			return lost, nil
		}
		if errors.Is(err, sandbox.ErrSandboxFileConflict) {
			if input.ExpectedSHA256 != "" || attempt == sandboxMutationAttempts {
				return currentSandboxConflict(ctx, sink, sessionID, clean), nil
			}
			resetSandboxVersion(sink)
			continue
		}
		if err != nil {
			logger.Warnf(ctx, "[Tool][WriteSandboxFile] write failed: session=%s path=%s err=%v",
				sessionID, clean, err)
			return &types.ToolResult{
				Success: false,
				Error:   fmt.Sprintf("failed to write %s: %v", clean, err),
			}, nil
		}

		break
	}
	// Report the path reachable by shell commands after hydration.
	if unifiedWorkspaceSink(sink) {
		clean = mutationPath(ctx, sink, clean)
	}
	logger.Infof(ctx, "[Tool][WriteSandboxFile] session=%s path=%s mode=%s chunk_bytes=%d total_bytes=%d",
		sessionID, clean, mode, len(chunk), len(content))

	// Check the whole file, not just this chunk: a chunk boundary lands in the
	// middle of the source, so only the assembled result can be judged.
	added := CountContentLines(string(chunk))

	digest := sandboxSHA256(content)
	body := string(content)
	if hint := pythonScriptSyntaxHint(clean, body, ToolEditSandboxFile); hint != "" {
		data := map[string]interface{}{
			"display_type": ToolWriteSandboxFile,
			"session_id":   sessionID,
			"path":         clean,
			"root":         rootDir,
			"name":         path.Base(clean),
			"size":         len(content),
			"sha256":       digest,
			"mode":         mode,
			"syntax_error": true,
		}
		attachSandboxDiffStats(data, added, 0)
		return &types.ToolResult{
			Success: false,
			Error:   hint,
			Output:  fmt.Sprintf("=== Wrote sandbox file with syntax problems: %s ===\n\n%s\n", clean, hint),
			Data:    data,
		}, nil
	}

	sizeLine := fmt.Sprintf("bytes=%d, lines=%d", len(content), CountContentLines(body))
	if mode == writeModeAppend {
		sizeLine = fmt.Sprintf("appended=%d, total_bytes=%d, total_lines=%d",
			len(chunk), len(content), CountContentLines(body))
	}
	if stat := formatSandboxDiffStat(added, 0); stat != "" {
		sizeLine = stat + ", " + sizeLine
	}
	var outBuilder strings.Builder
	_, _ = fmt.Fprintf(&outBuilder, "=== Wrote sandbox file: %s ===\n\n%s\n", clean, sizeLine)
	if tail := sandboxFileTailPreview(body); tail != "" && len(content) > 200 {
		outBuilder.WriteString("\nTail:\n```\n")
		outBuilder.WriteString(tail)
		outBuilder.WriteString("\n```\n")
	}
	if warn := sandboxIntegrityWarning(clean, mode, content, layoutOutputDir(layout)); warn != "" {
		outBuilder.WriteString("\n")
		outBuilder.WriteString(warn)
		outBuilder.WriteString("\n")
	}
	output := workspaceSizeNotice(ctx, sink, len(content)) + outBuilder.String() + "sha256=" + digest + "\n"
	data := map[string]interface{}{
		"display_type": ToolWriteSandboxFile,
		"session_id":   sessionID,
		"path":         clean,
		"root":         rootDir,
		"name":         path.Base(clean),
		"size":         len(content),
		"sha256":       digest,
		"mode":         mode,
		"appended":     len(chunk),
	}
	attachSandboxDiffStats(data, added, 0)
	return &types.ToolResult{
		Success:     true,
		Output:      output,
		OutputFiles: sandboxOutputLinksIn(layoutOutputDir(layout), clean),
		Data:        data,
	}, nil
}

// normalizeWriteMode resolves the requested mode, returning a message for the
// model when it is not one this tool knows.
func normalizeWriteMode(requested string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "", writeModeOverwrite:
		return writeModeOverwrite, ""
	case writeModeAppend:
		return writeModeAppend, ""
	default:
		return "", fmt.Sprintf("unknown mode %q; use %q (default) or %q",
			requested, writeModeOverwrite, writeModeAppend)
	}
}

// readForAppend returns the bytes an append must be added to. A missing file
// is refused rather than quietly created: a stat or read that fails for any
// other reason is indistinguishable from "not there yet", and creating the
// file would drop everything written so far. Failing tells the model exactly
// which call to repeat.
func readForAppend(
	ctx context.Context, sink SandboxFileSink, sessionID, filePath string, chunkBytes int,
) ([]byte, *types.ToolResult) {
	stat, err := sink.StatSessionFile(ctx, sessionID, filePath)
	if lost := imWorkspaceUnhealthyResult(err); lost != nil {
		return nil, lost
	}
	if err != nil || stat == nil {
		return nil, &types.ToolResult{Error: fmt.Sprintf(
			"cannot append to %s: it does not exist yet (%v). Write the first chunk with mode=%q, then append the rest",
			filePath, err, writeModeOverwrite)}
	}
	if stat.Type != sandbox.RemoteEntryFile {
		return nil, &types.ToolResult{Error: fmt.Sprintf("cannot append to %s: it is not a regular file", filePath)}
	}
	// Refuse a known oversized append before downloading the existing file.
	// Execute still checks the actual bytes in case the file grows after Stat.
	fileLimit := sandboxMutationLimit(ctx, sink, maxSandboxFileBytes)
	if stat.Size > int64(fileLimit-chunkBytes) {
		return nil, &types.ToolResult{Error: fmt.Sprintf(
			"appending %d bytes would take %s past the %d-byte file limit (currently %d)",
			chunkBytes, filePath, fileLimit, stat.Size,
		)}
	}
	existing, err := sink.ReadSessionFile(ctx, sessionID, filePath)
	if err != nil {
		if lost := imWorkspaceUnhealthyResult(err); lost != nil {
			return nil, lost
		}
		return nil, &types.ToolResult{Error: fmt.Sprintf("cannot append to %s: reading the current contents failed: %v", filePath, err)}
	}
	return existing, nil
}

// Cleanup releases any resources.
func (t *WriteSandboxFileTool) Cleanup(ctx context.Context) error {
	return nil
}

func sandboxFileTailPreview(content string) string {
	const limit = 200
	tail := strings.TrimRight(content, "\r\n")
	// One extra byte distinguishes a truncated line from an exact fit.
	tail = tail[max(0, len(tail)-limit-1):]
	if last := strings.LastIndexByte(tail, '\n'); last >= 0 {
		tail = tail[strings.LastIndexByte(tail[:last], '\n')+1:]
	}
	if len(tail) > limit {
		return "..." + tail[len(tail)-(limit-3):]
	}
	return strings.Clone(tail)
}

func sandboxIntegrityWarning(cleanPath, mode string, content []byte, outputDir string) string {
	if len(content) == 0 && outputDir != "" && strings.HasPrefix(cleanPath, strings.TrimRight(outputDir, "/")+"/") {
		return "Warning: file written to the output directory is empty (0 bytes) " +
			"and will not be delivered; write complete content."
	}
	if mode != writeModeOverwrite || len(content) == 0 {
		return ""
	}
	ext := strings.ToLower(path.Ext(cleanPath))
	switch ext {
	case ".html", ".htm":
		lower := strings.ToLower(string(content))
		if (strings.Contains(lower, "<html") || strings.Contains(lower, "<!doctype")) &&
			!strings.Contains(lower, "</html>") {
			return "Warning: HTML appears incomplete (missing </html>). Use mode=\"append\" to finish writing the file."
		}
	case ".json":
		if !json.Valid(content) {
			return "Warning: JSON content is not valid JSON yet (may be truncated). " +
				"Use mode=\"append\" or edit_sandbox_file to complete/fix it."
		}
	}
	return ""
}
