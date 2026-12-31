// Package tools — edit_sandbox_file.
//
// Surgical text replacement for a file already in the session sandbox.
// write_sandbox_file is the right first step for a new script; this tool
// exists so a one-line path fix (or similar) does not force the model to
// regenerate the whole file — that burns tokens and often truncates.
//
// Design notes:
//   - Same writable scope as write_sandbox_file: session sandbox except
//     /workspace/input.
//   - One input shape: every change is an entry in edits[]. Each entry resolves
//     against the original content, so a batch is order-independent and
//     overlaps are rejected rather than silently corrupting the file.
//   - Default is a unique match (Cursor-style). Per-entry replace_all replaces
//     every occurrence. 0 matches or an ambiguous match without replace_all
//     fail without writing.
//   - Result is path + replacement count + size; contents are not echoed.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
)

// editSandboxMissingFieldHint is appended when schema validation fails
// (typically a truncated call that omitted path or old_string).
const editSandboxMissingFieldHint = "\nIf the previous call was truncated, retry with a complete JSON object: " +
	"put `path` first, then `edits` as an array of {old_string, new_string}. " +
	"Do not send the whole file — this tool replaces snippets."

// SandboxFileEditor reads then writes a session workspace file. Production
// uses *sandbox.SessionBoundManager via SessionFileStore.
type SandboxFileEditor interface {
	StatSessionFile(ctx context.Context, sessionID, filePath string) (*sandbox.RemoteStatEntry, error)
	ReadSessionFile(ctx context.Context, sessionID, filePath string) ([]byte, error)
	WriteSessionWorkspaceFile(ctx context.Context, sessionID, filePath string, content []byte) error
}

var editSandboxFileTool = BaseTool{
	name: ToolEditSandboxFile,
	description: `Apply exact text replacements to an existing text file inside the session sandbox,
excluding /workspace/input.
Read the relevant content first. Send edits as an array, even for one replacement. Every old_string matches the original file, must be unique unless replace_all=true, and must not overlap another edit. Include enough surrounding text to identify the intended occurrence.
All replacements are validated before writing; a failed match leaves the file unchanged. The result includes a diff. Use write_sandbox_file for new files.`,
	schema: utils.GenerateSchema[EditSandboxFileInput](),
}

// SandboxEdit is one targeted replacement.
type SandboxEdit struct {
	OldString  string `json:"old_string" jsonschema:"Exact text to find, unique in the file and not overlapping any other edit in this call."` //nolint:lll // one-line struct tag
	NewString  string `json:"new_string" jsonschema:"Replacement text. Use an empty string to delete the matched text."`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"If true, replace every occurrence of this old_string instead of requiring it to be unique."` //nolint:lll // one-line struct tag
}

// sandboxEditList tolerates the shapes models actually emit for an array
// parameter: the array itself, a single object, or the array serialized as a
// JSON string. Rejecting those would spend a round on a formatting mistake the
// model cannot see, when the intent is unambiguous.
type sandboxEditList []SandboxEdit

func (l *sandboxEditList) UnmarshalJSON(data []byte) error {
	var asArray []SandboxEdit
	if err := json.Unmarshal(data, &asArray); err == nil {
		*l = asArray
		return nil
	}

	var single SandboxEdit
	if err := json.Unmarshal(data, &single); err == nil {
		*l = sandboxEditList{single}
		return nil
	}

	var asString string
	if err := json.Unmarshal(data, &asString); err == nil {
		return l.UnmarshalJSON([]byte(asString))
	}

	return fmt.Errorf("edits must be an array of {old_string, new_string} objects")
}

// EditSandboxFileInput defines the input parameters for edit_sandbox_file.
//
// There is deliberately one shape. A flat old_string/new_string pair alongside
// edits[] would save a model a dozen bytes on a one-line fix and cost it a
// choice it can get wrong, plus a rule about which of the two replace_all
// attaches to. Every replacement goes in edits[], and a single-element array is
// the ordinary way to change one thing.
type EditSandboxFileInput struct {
	ExpectedSHA256 string          `json:"expected_sha256,omitempty" jsonschema:"Require this current file SHA-256 from read_file."`
	Path           string          `json:"path" jsonschema:"Absolute or /workspace-relative sandbox path of an existing text file (not /workspace/input)."` //nolint:lll // one-line struct tag
	Edits          sandboxEditList `json:"edits" jsonschema:"Array of non-overlapping replacements against the original file. Send all edits in one call."` //nolint:lll // one-line struct tag
}

// EditSandboxFileTool applies an exact string replacement to a sandbox file.
type EditSandboxFileTool struct {
	mutations *fileMutationQueue
	BaseTool
	sessionBound
	editor    SandboxFileEditor
	approvals HostApprovals
}

// NewEditSandboxFileTool constructs the tool. `editor` MUST NOT be nil.
func NewEditSandboxFileTool(editor SandboxFileEditor) *EditSandboxFileTool {
	return &EditSandboxFileTool{
		BaseTool: BaseTool{
			name:   editSandboxFileTool.name,
			schema: editSandboxFileTool.schema,
		},
		editor: editor,
	}
}

// WithHostApprovals lets edits outside the host workspace be approved.
func (t *EditSandboxFileTool) WithHostApprovals(h HostApprovals) *EditSandboxFileTool {
	if t != nil {
		t.approvals = h
	}
	return t
}

// Description is built from the session sandbox layout so host paths never
// hard-code /workspace.
func (t *EditSandboxFileTool) Description() string {
	layout := t.boundLayout()
	if layout.IsHost() {
		return fmt.Sprintf(hostEditSandboxFileDescription, layoutRootOrGeneric(layout))
	}
	return rewriteRemoteWorkspaceCopy(editSandboxFileTool.description, layout)
}

// Parameters rewrites workspace paths in the schema to match the session layout.
func (t *EditSandboxFileTool) Parameters() json.RawMessage {
	return schemaForLayout(editSandboxFileTool.schema, t.boundLayout())
}

func (t *EditSandboxFileTool) boundLayout() sandbox.WorkspaceLayout {
	if t == nil {
		return sandbox.RemoteWorkspaceLayout()
	}
	return t.describeLayout(t.editor)
}

const hostEditSandboxFileDescription = "Apply exact text replacements to an existing text file in %s, " +
	"or in a directory already approved for this session. " +
	"A file outside that can be edited once the change is approved; only that one file is opened.\n" +
	"Read the relevant content first. Send edits as an array, even for one replacement. \n" +
	"Every old_string matches the original file, must be unique unless replace_all=true, " +
	"and must not overlap another edit. \n" +
	"Include enough surrounding text to identify the intended occurrence.\n" +
	"All replacements are validated before writing; a failed match leaves the file unchanged. " +
	"The result includes a diff. Use write_sandbox_file for new files."

// Execute reads the file, applies the replacement, and writes it back.
func (t *EditSandboxFileTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	logger.Infof(ctx, "[Tool][EditSandboxFile] Execute started")

	var input EditSandboxFileInput
	if err := json.Unmarshal(args, &input); err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("Failed to parse args: %v", err),
		}, nil
	}

	if t.editor == nil {
		return &types.ToolResult{
			Success: false,
			Error:   "sandbox file editing is not available in this deployment",
		}, nil
	}

	sessionID := resolveSandboxSessionID(ctx)
	if sessionID == "" {
		return &types.ToolResult{
			Success: false,
			Error:   "no session ID in context; edit_sandbox_file must run inside an agent turn",
		}, nil
	}

	layout, layoutErr := executeWorkspaceLayout(ctx, sessionID, t.editor)
	if layoutErr != nil {
		return layoutErr, nil
	}

	trimmed := strings.TrimSpace(input.Path)
	if trimmed == "" {
		return &types.ToolResult{
			Success: false,
			Error: fmt.Sprintf(
				"path is required; edit a file inside the session sandbox (not %s)",
				modelSafeLayoutPath(layout.InputDir, "the attachment directory"),
			),
		}, nil
	}

	clean := resolveIn(layout, trimmed)
	editor, err := sandboxWriteTarget(ctx, t.editor, layout, sessionID, input.Path, clean, maxWriteSandboxBytes)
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
	if !inScope {
		rootDir = path.Dir(clean)
		apply := func(current []byte, exists bool) ([]byte, error) {
			if !exists {
				return nil, fmt.Errorf("the file does not exist")
			}
			if len(current) > maxWriteSandboxBytes || isBinaryShellOutput(string(current)) {
				return nil, fmt.Errorf("the file cannot be edited")
			}
			updated, _, err := applySandboxEdits(string(current), input.Edits, maxWriteSandboxBytes)
			if err != nil {
				return nil, err
			}
			if len(updated) > maxWriteSandboxBytes || isBinaryShellOutput(updated) {
				return nil, fmt.Errorf("the result cannot be written")
			}
			return []byte(updated), nil
		}
		var refusal string
		ctx, refusal = authorizeHostWrite(
			ctx, t.editor, t.approvals, ToolEditSandboxFile, sessionID, clean, "edit", apply,
			sandboxEditsPreview(input.Edits),
		)
		if refusal != "" {
			return &types.ToolResult{Success: false, Error: refusal}, nil
		}
	}

	// This tool is read-modify-write, so it has to hold the path against
	// concurrent siblings for the whole span, not just the write.
	fileLimit := sandboxMutationLimit(ctx, editor, maxWriteSandboxBytes)
	release := t.mutations.lockSession(ctx, sessionID, mutationPath(ctx, editor, clean))
	if release == nil {
		return &types.ToolResult{Error: ctx.Err().Error()}, nil
	}
	defer release()
	var raw, content []byte
	var updated string
	var replacements int
	for attempt := 1; ; attempt++ {
		if err := sharedMutationAllowed(ctx, sessionID); err != nil {
			return &types.ToolResult{Error: err.Error()}, nil
		}

		stat, err := editor.StatSessionFile(ctx, sessionID, clean)
		if err != nil {
			if lost := imWorkspaceUnhealthyResult(err); lost != nil {
				return lost, nil
			}
			return &types.ToolResult{
				Success: false,
				Error:   fmt.Sprintf("failed to stat %s: %v", clean, err),
			}, nil
		}
		if stat != nil && stat.Type == sandbox.RemoteEntryDir {
			return &types.ToolResult{
				Success: false,
				Error:   fmt.Sprintf("%s is a directory; edit_sandbox_file only edits files", clean),
			}, nil
		}
		if stat != nil && stat.Size > int64(fileLimit) {
			return &types.ToolResult{
				Success: false,
				Error: fmt.Sprintf(
					"file too large to edit (%d bytes; max %d). Split the work or rewrite a smaller file with write_sandbox_file",
					stat.Size, fileLimit,
				),
			}, nil
		}

		raw, err = editor.ReadSessionFile(ctx, sessionID, clean)
		if err != nil {
			if lost := imWorkspaceUnhealthyResult(err); lost != nil {
				return lost, nil
			}
			return &types.ToolResult{
				Success: false,
				Error:   fmt.Sprintf("failed to read %s: %v", clean, err),
			}, nil
		}
		if len(raw) > fileLimit {
			return &types.ToolResult{
				Success: false,
				Error: fmt.Sprintf(
					"file too large to edit (%d bytes; max %d)",
					len(raw), fileLimit,
				),
			}, nil
		}
		if conflict := sandboxConflict(input.ExpectedSHA256, raw); conflict != nil {
			return conflict, nil
		}
		if isBinaryShellOutput(string(raw)) {
			return &types.ToolResult{
				Success: false,
				Error: "binary files cannot be edited; write a text script and have it produce binary artifacts under " +
					modelSafeLayoutPath(layout.OutputDir, "the artifact output directory"),
			}, nil
		}

		updated, replacements, err = applySandboxEdits(string(raw), input.Edits, fileLimit)
		if err != nil {
			return &types.ToolResult{
				Success: false,
				Error:   err.Error(),
			}, nil
		}

		content = []byte(updated)
		previous := sandboxSHA256(raw)
		if isBinaryShellOutput(updated) {
			return &types.ToolResult{
				Success: false,
				Error:   "replacement would introduce binary content, which is not accepted",
			}, nil
		}

		if err := sharedMutationAllowed(ctx, sessionID); err != nil {
			return &types.ToolResult{Error: err.Error()}, nil
		}
		err = writeSandboxVersion(ctx, editor, sessionID, clean, content, previous, input.ExpectedSHA256 != "")
		if lost := imWorkspaceUnhealthyResult(err); lost != nil {
			return lost, nil
		}
		if errors.Is(err, sandbox.ErrSandboxFileConflict) {
			if input.ExpectedSHA256 != "" || attempt == sandboxMutationAttempts {
				return currentSandboxConflict(ctx, editor, sessionID, clean), nil
			}
			resetSandboxVersion(editor)
			continue
		}
		if err != nil {
			logger.Warnf(ctx, "[Tool][EditSandboxFile] write failed: session=%s path=%s err=%v",
				sessionID, clean, err)
			return &types.ToolResult{
				Success: false,
				Error:   fmt.Sprintf("failed to write %s: %v", clean, err),
			}, nil
		}

		break
	}
	logger.Infof(ctx, "[Tool][EditSandboxFile] session=%s path=%s replacements=%d bytes=%d",
		sessionID, clean, replacements, len(content))

	// Reuse the streamed count: the general batch stats helper indexes
	// every occurrence, which is only safe for bounded multi-edit batches.
	var added, removed int
	if len(input.Edits) == 1 {
		added = replacements * CountContentLines(input.Edits[0].NewString)
		removed = replacements * CountContentLines(input.Edits[0].OldString)
	} else {
		added, removed = sandboxEditDiffStats(string(raw), input.Edits)
	}

	digest := sandboxSHA256(content)
	if hint := pythonScriptSyntaxHint(clean, updated, ToolEditSandboxFile); hint != "" {
		data := map[string]interface{}{
			"display_type": ToolEditSandboxFile,
			"session_id":   sessionID,
			"path":         clean,
			"root":         rootDir,
			"name":         path.Base(clean),
			"size":         len(content),
			"sha256":       digest,
			"replacements": replacements,
			"syntax_error": true,
		}
		attachSandboxDiffStats(data, added, removed)
		return &types.ToolResult{
			Success: false,
			Error:   hint,
			Output:  fmt.Sprintf("=== Edited sandbox file with syntax problems: %s ===\n\n%s\n", clean, hint),
			Data:    data,
		}, nil
	}

	diffStat := formatSandboxDiffStat(added, removed)
	if diffStat == "" {
		diffStat = fmt.Sprintf("replacements=%d", replacements)
	}
	output := fmt.Sprintf(
		"=== Edited sandbox file: %s ===\n\n%s\nreplacements=%d\nbytes=%d\n",
		clean, diffStat, replacements, len(content),
	)
	data := map[string]interface{}{
		"display_type": ToolEditSandboxFile,
		"session_id":   sessionID,
		"path":         clean,
		"root":         rootDir,
		"name":         path.Base(clean),
		"size":         len(content),
		"sha256":       digest,
		"replacements": replacements,
	}
	attachSandboxDiffStats(data, added, removed)
	return &types.ToolResult{
		Success:     true,
		Output:      workspaceSizeNotice(ctx, editor, len(content)) + output + "sha256=" + digest + "\n",
		OutputFiles: sandboxOutputLinksIn(layoutOutputDir(layout), clean),
		Data:        data,
	}, nil
}

// Cleanup releases any resources.
func (t *EditSandboxFileTool) Cleanup(ctx context.Context) error {
	return nil
}

const maxMultiEditMatches = 65536

// The two-argument Skill editor retains its existing file limit. Sandbox
// callers supply the active layout's byte ceiling before any output allocation.
func applySandboxEdits(content string, edits []SandboxEdit, limit ...int) (string, int, error) {
	maxBytes := maxWriteSandboxBytes
	if len(limit) > 0 {
		maxBytes = limit[0]
	}
	if len(edits) == 0 {
		return "", 0, fmt.Errorf("edits is required: an array of {old_string, new_string}, with one entry even for a single change")
	}
	if len(edits) == 1 {
		return applySingleSandboxEdit(content, edits[0], maxBytes)
	}
	return applySandboxEditBatch(content, edits, maxBytes)
}

func checkSandboxEditSize(size int64, maxBytes int) error {
	if size < 0 || int64(int(size)) != size || (maxBytes > 0 && size > int64(maxBytes)) {
		return fmt.Errorf("result too large (%d bytes; max %d). Shrink new_string or split the file", size, maxBytes)
	}
	return nil
}

// Compute counts without indexing matches. Uniqueness includes overlapping
// occurrences; replace_all follows strings.Count's non-overlapping semantics.
func sandboxEditMatches(content string, e SandboxEdit, index int, multi bool) (first, count int, err error) {
	if err := validateSandboxEdit(e, index, multi); err != nil {
		return 0, 0, err
	}
	if e.ReplaceAll {
		count = strings.Count(content, e.OldString)
		if count == 0 {
			return 0, 0, notFoundSandboxEditError(index, multi)
		}
		return 0, count, nil
	}
	first = strings.Index(content, e.OldString)
	if first < 0 {
		return 0, 0, notFoundSandboxEditError(index, multi)
	}
	next := strings.Index(content[first+1:], e.OldString)
	if next < 0 {
		return first, 1, nil
	}
	// The edit is already ambiguous. Limit further scanning to a single
	// diagnostic probe, even for millions of overlapping matches.
	second := first + 1 + next
	if strings.Contains(content[second+1:], e.OldString) {
		return 0, 0, ambiguousSandboxEditError(index, multi, 3)
	}
	return 0, 0, ambiguousSandboxEditError(index, multi, 2)
}

func applySingleSandboxEdit(content string, e SandboxEdit, maxBytes int) (string, int, error) {
	first, count, err := sandboxEditMatches(content, e, 0, false)
	if err != nil {
		return "", 0, err
	}
	size := int64(len(content)) + int64(count)*(int64(len(e.NewString))-int64(len(e.OldString)))
	if err := checkSandboxEditSize(size, maxBytes); err != nil {
		return "", 0, err
	}
	var out strings.Builder
	out.Grow(int(size))
	for range count {
		pos := first
		if e.ReplaceAll {
			pos = strings.Index(content, e.OldString)
		}
		out.WriteString(content[:pos])
		out.WriteString(e.NewString)
		content = content[pos+len(e.OldString):]
	}
	out.WriteString(content)
	return out.String(), count, nil
}

// Resolve every span against the original bytes. Check the final size only
// after detecting overlap: shrinking edits can offset growing edits.
func applySandboxEditBatch(content string, edits []SandboxEdit, maxBytes int) (string, int, error) {
	type span struct{ start, end, index int }
	var spans []span
	for i, e := range edits {
		first, count, err := sandboxEditMatches(content, e, i, true)
		if err != nil {
			return "", 0, err
		}
		if count > maxMultiEditMatches-len(spans) {
			return "", 0, fmt.Errorf("batch exceeds %d matches. Run a single replace_all edit or use a script", maxMultiEditMatches)
		}
		offset := 0
		for range count {
			start := first
			if e.ReplaceAll {
				start = offset + strings.Index(content[offset:], e.OldString)
			}
			offset = start + len(e.OldString)
			spans = append(spans, span{start, offset, i})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	size := int64(len(content))
	for i, s := range spans {
		if i > 0 && s.start < spans[i-1].end {
			return "", 0, overlappingSandboxEditError(spans[i-1].index, s.index)
		}
		size += int64(len(edits[s.index].NewString)) - int64(s.end-s.start)
	}
	if err := checkSandboxEditSize(size, maxBytes); err != nil {
		return "", 0, err
	}
	var out strings.Builder
	out.Grow(int(size))
	prev := 0
	for _, s := range spans {
		out.WriteString(content[prev:s.start])
		out.WriteString(edits[s.index].NewString)
		prev = s.end
	}
	out.WriteString(content[prev:])
	return out.String(), len(spans), nil
}

// indexAllNonOverlapping returns the start offset of every occurrence of sub,
// counting the same way strings.Count does: after a match, scanning resumes
// past it rather than one byte in.
func indexAllNonOverlapping(content, sub string) []int {
	return indexSandboxMatches(content, sub, len(sub))
}

func indexSandboxMatches(content, sub string, step int) []int {
	var found []int
	if sub == "" {
		return found
	}
	for offset := 0; ; {
		i := strings.Index(content[offset:], sub)
		if i < 0 {
			return found
		}
		found = append(found, offset+i)
		offset += i + step
	}
}

func validateSandboxEdit(e SandboxEdit, index int, multi bool) error {
	if e.OldString == "" {
		if multi {
			return fmt.Errorf(
				"edits[%d].old_string is required; copy the exact text to change, including whitespace",
				index,
			)
		}
		return fmt.Errorf("old_string is required; copy the exact text to change, including whitespace")
	}
	if e.OldString == e.NewString {
		if multi {
			return fmt.Errorf("edits[%d].old_string and new_string are identical; no change would be made", index)
		}
		return fmt.Errorf("old_string and new_string are identical; no change would be made")
	}
	return nil
}

func notFoundSandboxEditError(index int, multi bool) error {
	if multi {
		return fmt.Errorf(
			"edits[%d].old_string was not found in the file. Copy the exact text (including whitespace) from the file",
			index)
	}
	return fmt.Errorf("old_string was not found in the file. Copy the exact text (including whitespace) from the file")
}

func ambiguousSandboxEditError(index int, multi bool, occurrences int) error {
	field := "old_string"
	if multi {
		field = fmt.Sprintf("edits[%d].old_string", index)
	}
	qualifier := ""
	if occurrences >= 3 {
		qualifier = "at least "
	}
	return fmt.Errorf("%s matched %s%d times. Include more surrounding context so it is unique, or set replace_all", field, qualifier, occurrences)
}

func overlappingSandboxEditError(a, b int) error {
	return fmt.Errorf(
		"edits[%d] and edits[%d] cover overlapping text. Merge them into one edit that spans both changes",
		a, b)
}
