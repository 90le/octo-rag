package sandbox

import (
	"context"
	_ "embed"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

//go:embed im_original_input.py
var imOriginalInputScript string

func originalInputName(ref types.KnowledgeOriginalRef) string {
	ext := strings.ToLower(path.Ext(ref.Name))
	switch ext {
	case ".pdf", ".pptx", ".xlsx", ".docx", ".png", ".jpg", ".jpeg", ".webp", ".bmp", ".gif", ".tif", ".tiff", ".csv", ".txt", ".md", ".svg", ".html", ".json":
	default:
		ext = ".bin"
	}
	return ref.SHA256 + ext
}

// StageIMOriginalInput writes only a server-selected, verified input. The
// fixed helper never executes document contents or opens an output path.
func (m *SessionBoundManager) StageIMOriginalInput(ctx context.Context, sid, id string, input io.Reader, ref types.KnowledgeOriginalRef) (string, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || grant.SessionID != sid || (!grant.AllowShell && !grant.AllowSkills) || grant.TenantID != ref.TenantID || grant.Revalidate(ctx) != nil ||
		!validIMSkillHex(ref.SHA256, 64) || input == nil || ref.Size <= 0 || ref.Size > 192<<20 || !types.HasOriginalInput(ctx, ref) {
		return "", types.ErrIMSandboxDenied
	}
	name := originalInputName(ref)
	out, err := m.execIMRequest(ctx, sid, id, RemoteExecRequest{
		Command: "/usr/local/bin/python3", Args: []string{"-I", "-B", "-S", "-c", imOriginalInputScript, name, strconv.FormatInt(ref.Size, 10)},
		WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime, officeInput: io.LimitReader(input, ref.Size),
	})
	if err != nil {
		return "", err
	}
	if out != nil && out.ExitCode == 4 {
		return "", types.ErrOriginalCapacity
	}
	if out == nil || !out.IsSuccess() || out.Stdout != ref.SHA256 || out.Stderr != "" || !types.HasOriginalInput(ctx, ref) || grant.Revalidate(ctx) != nil {
		return "", types.ErrIMSandboxDenied
	}
	return path.Join(SessionInputRoot, "kb", name), nil
}
