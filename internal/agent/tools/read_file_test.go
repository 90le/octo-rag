package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func readFileSkills(t *testing.T) (*skills.Manager, string) {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"allowed", "other"} {
		dir := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: Test file resources\n---\n# Instructions\nUse the bundled guide.\n"), 0o644))
	}
	mgr := skills.NewManager(&skills.ManagerConfig{Enabled: true, SkillDirs: []string{root}, AllowedSkills: []string{"allowed"}}, sandbox.NewDisabledManager())
	require.NoError(t, mgr.Initialize(context.Background()))
	return mgr, filepath.Join(root, "allowed")
}

func TestReadFileCombinesSourcesWithoutGrantingHostAccess(t *testing.T) {
	mgr, dir := readFileSkills(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "guide.txt"), []byte("bundled guide\n"), 0o644))
	outside := filepath.Join(t.TempDir(), "private.txt")
	require.NoError(t, os.WriteFile(outside, []byte("host secret"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link.txt")))
	source := &fakeSandboxFileSource{stat: &sandbox.RemoteStatEntry{Type: sandbox.RemoteEntryFile, Size: 10}, data: []byte("workspace\n")}
	reader := NewReadFileTool(source).WithSkills(mgr, false)
	registry := NewToolRegistry()
	registry.RegisterTool(reader)
	read := func(address string) *types.ToolResult {
		args, err := json.Marshal(ReadFileInput{Path: address})
		require.NoError(t, err)
		result, err := registry.ExecuteTool(sandboxFileTestContext(), ToolReadFile, args)
		require.NoError(t, err)
		return result
	}
	result := read("input/file.txt")
	require.True(t, result.Success)
	require.Equal(t, "/workspace/input/file.txt", result.Data["path"])
	require.Contains(t, result.Output, "workspace")
	result = read("skill://allowed/SKILL.md")
	require.True(t, result.Success)
	require.Contains(t, result.Output, "Use the bundled guide")
	require.Contains(t, result.Output, "guide.txt")
	require.Contains(t, result.Output, "Execution is unavailable")
	require.NotContains(t, result.Output, dir, "host paths are not execution paths")
	require.NotContains(t, result.Data, "instructions")
	require.NotContains(t, result.Data, "content")
	result = read("skill://allowed/guide.txt")
	require.True(t, result.Success)
	require.Contains(t, result.Output, "bundled guide")
	result = read(outside)
	require.True(t, result.Success)
	require.Equal(t, outside, source.readPath)
	require.Contains(t, result.Output, "workspace",
		"absolute paths must read sandbox data, not the host file at that path")
	require.NotContains(t, result.Output, "host secret")
	for _, address := range []string{
		"skill://other/SKILL.md", "skill://unknown/SKILL.md", "skill://allowed/../other/SKILL.md",
		"skill://allowed//guide.txt", "skill://allowed/link.txt",
	} {
		result := read(address)
		require.False(t, result.Success, address)
		require.NotContains(t, result.Output, "host secret")
	}
	require.Equal(t, 2, source.readCalls, "skill and invalid skill paths must never touch sandbox storage")
}

func TestReadFileSkillPagesPreserveEveryLineAndSuppressBinary(t *testing.T) {
	mgr, dir := readFileSkills(t)
	var content strings.Builder
	for i := 0; i < 250; i++ {
		fmt.Fprintf(&content, "line-%03d-%s\n", i, strings.Repeat("文", 50))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "guide.txt"), []byte(content.String()), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "image.bin"), []byte{0, 1, 2, 3}, 0o644))
	registry := NewToolRegistry()
	registry.RegisterTool(NewReadFileTool(nil).WithSkills(mgr, false))
	var collected strings.Builder
	for offset, count := 1, 0; ; count++ {
		require.Less(t, count, 100)
		args, err := json.Marshal(ReadFileInput{Path: "skill://allowed/guide.txt", Offset: offset, MaxBytes: 2048})
		require.NoError(t, err)
		// Skill-only reading must not require a session or create a sandbox.
		result, err := registry.ExecuteTool(context.Background(), ToolReadFile, args)
		require.NoError(t, err)
		require.True(t, result.Success, "%+v", result)
		body := strings.SplitN(result.Output, "```\n", 2)[1]
		collected.WriteString(strings.SplitN(body, "```\n", 2)[0])
		next, more := result.Data["next_offset"].(int)
		if !more {
			break
		}
		require.Greater(t, next, offset)
		offset = next
	}
	require.Equal(t, content.String(), collected.String())
	result, err := registry.ExecuteTool(context.Background(), ToolReadFile, json.RawMessage(`{"path":"skill://allowed/image.bin"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, true, result.Data["binary"])
	require.Equal(t, 0, result.Data["returned_bytes"])
}

func TestReadFileInstalledSkillSelectsShellAndDisabledSkillsStayHidden(t *testing.T) {
	mgr := shellTestSkillEnvironment(t)
	reader := NewReadFileTool(nil).WithSkills(mgr, true)
	result, err := reader.Execute(context.Background(), json.RawMessage(`{"path":"skill://pdf-tools/SKILL.md"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, `shell_exec(skill_name="pdf-tools"`)
	require.Contains(t, result.Output, "$OCTO_SKILL_DIR")
	require.NotContains(t, result.Output, "execute_skill_script")
	result, err = NewReadFileTool(nil).Execute(context.Background(), json.RawMessage(`{"path":"skill://pdf-tools/SKILL.md"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
}

func TestInstructionSkillDoesNotAdvertiseAnotherSkillsRunner(t *testing.T) {
	source := skills.NewTenantSkillSource([]*types.TenantSkillEntity{
		{Name: "guide", Status: types.SkillStatusReady, Enabled: true, Instructions: "Use the supplied evidence."},
	}, nil)
	m := skills.NewManager(&skills.ManagerConfig{Enabled: true}, nil).WithInstructionSource(source)
	require.NoError(t, m.Initialize(t.Context()))
	for _, shell := range []bool{false, true} {
		reader := NewReadFileTool(nil).WithSkills(m, shell).WithIMSkillAccess(nil, ToolExecuteApprovedSkill)
		result := reader.readSkillResource(t.Context(), ReadFileInput{Path: "skill://guide/SKILL.md"})
		require.True(t, result.Success, result.Error)
		require.Contains(t, result.Output, "Instruction-only")
		require.Contains(t, result.Output, "Use the supplied evidence.")
		require.NotContains(t, result.Output, ToolExecuteApprovedSkill)
		require.NotContains(t, result.Output, ToolShellExec)
	}
}

func TestReadFileSkillIndexKeepsEntryPointsVisibleAndSearchable(t *testing.T) {
	files := []string{"scripts/report.py", "notes/overview.md"}
	for i := range 997 {
		files = append(files, fmt.Sprintf("assets/illustration-%04d-placeholder-for-catalog.svg", i))
	}
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, file := range append(files, "SKILL.md", "node_modules/package/script.js") {
		_, err := archive.CreateHeader(&zip.FileHeader{Name: file, Method: zip.Store})
		require.NoError(t, err)
	}
	require.NoError(t, archive.Close())
	loads := 0
	source := skills.NewTenantSkillSource([]*types.TenantSkillEntity{
		{
			ID: "installation", Name: "report", Enabled: true, Status: types.SkillStatusReady,
			Instructions: "Keep all required sections.",
		},
	}, func(*types.TenantSkillEntity) ([]byte, error) {
		loads++
		return buf.Bytes(), nil
	})
	manager := skills.NewManager(&skills.ManagerConfig{Enabled: true}, nil).WithTenantSource(source)
	require.NoError(t, manager.Initialize(t.Context()))
	reader := NewReadFileTool(nil).WithSkills(manager, false)
	checks, denyAt := 0, 0
	reader.WithIMSkillAccess(func(_ context.Context, _ string) error {
		checks++
		if checks == denyAt {
			return fmt.Errorf("revoked")
		}
		return nil
	}, ToolExecuteApprovedSkill)
	read := func(input ReadFileInput) *types.ToolResult {
		t.Helper()
		args, err := json.Marshal(input)
		require.NoError(t, err)
		result, err := reader.Execute(t.Context(), args)
		require.NoError(t, err)
		return result
	}
	const root = "skill://report/"
	instructions := read(ReadFileInput{Path: root + "SKILL.md"})
	require.True(t, instructions.Success, instructions.Error)
	require.Contains(t, instructions.Output, "Keep all required sections.")
	require.Contains(t, instructions.Output, "scripts/report.py")
	require.Contains(t, instructions.Output, ToolExecuteApprovedSkill)
	require.Contains(t, instructions.Output, root)
	require.NotContains(t, instructions.Output, "illustration-0000")
	require.Equal(t, false, instructions.Data["truncated"])
	// The original tree is still used for small skills. Compare just the
	// directory portion, in bytes, independently of tool headers or tokens.
	before, after := skillFileTree(files), formatSkillFileTree(files)
	t.Logf("999 listed paths: full directory=%d B, preview=%d B", len(before), len(after))
	require.Greater(t, len(before), DefaultMaxToolOutput)
	require.Less(t, len(after), 2048)
	search := read(ReadFileInput{Path: root, Query: "ASSETS 0996"})
	require.True(t, search.Success, search.Error)
	require.Contains(t, search.Output, "assets/illustration-0996-placeholder-for-catalog.svg")
	require.Equal(t, 1, search.Data["match_count"])
	require.Equal(t, len(files), search.Data["total_lines"])
	var listed []string
	for offset := 1; ; {
		page := read(ReadFileInput{Path: root, Offset: offset, Limit: 137})
		require.True(t, page.Success, page.Error)
		body := strings.Split(page.Output, "```\n")[1]
		listed = append(listed, strings.Split(strings.TrimSuffix(body, "\n"), "\n")...)
		next, more := page.Data["next_offset"].(int)
		if !more {
			break
		}
		require.Greater(t, next, offset)
		offset = next
	}
	require.ElementsMatch(t, files, listed)
	require.Equal(t, 1, loads)
	for _, invalid := range []string{root + "/", root + "../", "skill://unknown/"} {
		require.False(t, read(ReadFileInput{Path: invalid}).Success)
	}
	denyAt = checks + 2 // Revoked after the authorized listing but before disclosure.
	denied := read(ReadFileInput{Path: root})
	require.False(t, denied.Success)
	require.Empty(t, denied.Output)
	require.Contains(t, denied.Error, "revoked")
}

func TestReadFileSkillLongLineResumesOnRuneBoundaries(t *testing.T) {
	mgr, dir := readFileSkills(t)
	body := strings.Repeat("甲乙🙂", 12)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "reference.txt"), []byte(body), 0o644))
	reader := NewReadFileTool(nil).WithSkills(mgr, false)
	input := ReadFileInput{Path: "skill://allowed/reference.txt", MaxBytes: 17}
	var got strings.Builder
	for {
		result := reader.readSkillResource(t.Context(), input)
		require.True(t, result.Success, result.Error)
		got.WriteString(strings.TrimSuffix(strings.Split(result.Output, "```\n")[1], "\n"))
		next, more := result.Data["next_line_offset"].(int)
		if !more {
			break
		}
		require.Greater(t, next, input.LineOffset)
		input.LineOffset = next
		input.Offset = result.Data["next_offset"].(int)
	}
	require.Equal(t, body, got.String())
	input.LineOffset = -1
	require.False(t, reader.readSkillResource(t.Context(), input).Success)
	input.LineOffset, input.Query = 3, "甲"
	require.False(t, reader.readSkillResource(t.Context(), input).Success)
}

func TestReadFileActionableURIHintsDoNotHitSandbox(t *testing.T) {
	source := &fakeSandboxFileSource{
		stat: &sandbox.RemoteStatEntry{Type: sandbox.RemoteEntryFile, Size: 10},
		data: []byte("workspace\n"),
	}
	reader := NewReadFileTool(source)
	ctx := sandboxFileTestContext()

	execRead := func(path string) *types.ToolResult {
		t.Helper()
		args, err := json.Marshal(ReadFileInput{Path: path})
		require.NoError(t, err)
		res, err := reader.Execute(ctx, args)
		require.NoError(t, err)
		return res
	}

	t.Run("summary wiki slug variants", func(t *testing.T) {
		for _, tc := range []struct {
			input    string
			wantSlug string
		}{
			{input: "summary/07a20bb1-a662-47cf-9929-06fb5d5b5b5e", wantSlug: "summary/07a20bb1-a662-47cf-9929-06fb5d5b5b5e"},
			{input: "/summary/07a20bb1-a662-47cf-9929-06fb5d5b5b5e", wantSlug: "summary/07a20bb1-a662-47cf-9929-06fb5d5b5b5e"},
			{input: "  /Summary/abc-123  ", wantSlug: "summary/abc-123"},
		} {
			res := execRead(tc.input)
			require.False(t, res.Success, tc.input)
			require.Contains(t, res.Error, "Wiki page slug")
			require.Contains(t, res.Error, fmt.Sprintf("wiki_read_page(slug=%q)", tc.wantSlug))
		}
	})

	t.Run("weknora URI handles", func(t *testing.T) {
		for _, uri := range []string{
			"weknora://doc/123e4567-e89b-12d3-a456-426614174000",
			"weknora://kb/kb-123",
			"weknora://collection/alpha",
			"  WeKnora://doc/abc  ",
		} {
			res := execRead(uri)
			require.False(t, res.Success, uri)
			require.Contains(t, res.Error, "knowledge-base handles")
			require.Contains(t, res.Error, "read_document(id=...) or list_documents(...)")
		}
	})

	t.Run("resource URI without kbResources or artifacts", func(t *testing.T) {
		for _, r := range []*ReadFileTool{NewReadFileTool(nil), reader} {
			args, err := json.Marshal(ReadFileInput{Path: "resource://AbCdEfGhIjKlMnOpQrStUv"})
			require.NoError(t, err)
			res, err := r.Execute(ctx, args)
			require.NoError(t, err)
			require.False(t, res.Success)
			require.Contains(t, res.Error, "generated file access")
			require.Contains(t, res.Error, "read_document")
			require.Contains(t, res.Error, "list_documents")
			require.Contains(t, res.Error, "wiki_read_page")
		}
	})

	require.Zero(t, source.readCalls, "URI hints must return before calling sandbox workspace.read")

	t.Run("wired kbResources and artifacts stay intact", func(t *testing.T) {
		kbTool := NewReadFileTool(source).WithKnowledgeResources(&fakeKBResourceReader{
			fn: func(_ context.Context, ref string, _ bool) (*KnowledgeResourceReadResult, error) {
				return &KnowledgeResourceReadResult{
					ResourceRef: ref, Kind: "text", MimeType: "text/plain",
					OriginalName: "note.txt", Data: []byte("kb content\n"),
				}, nil
			},
		})
		res, err := kbTool.Execute(ctx, []byte(`{"path":"resource://AbCdEfGhIjKlMnOpQrStUv"}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
		require.Contains(t, res.Output, "kb content")

		artTool := NewReadFileTool(source).WithArtifacts(&memoryWebPages{
			pages: map[string]string{"resource://AbCdEfGhIjKlMnOpQrStUv": "artifact body\n"},
		})
		res, err = artTool.Execute(ctx, []byte(`{"path":"resource://AbCdEfGhIjKlMnOpQrStUv"}`))
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
		require.Contains(t, res.Output, "artifact body")
	})

	require.Zero(t, source.readCalls, "wired resource:// reads must not fall back to sandbox")
}
