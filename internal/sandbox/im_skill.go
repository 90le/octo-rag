package sandbox

import (
	"context"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
)

// Approved IM package limits are independent of shell and file tool output.
const (
	IMMaxSkillFileBytes = 16 << 20
	IMMaxSkillBytes     = 128 << 20
	IMMaxSkillFiles     = 1000
)

//go:embed im_skill.py
var imSkillHelper string

func validIMSkillHex(value string, size int) bool {
	if len(value) != size || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func checkIMSkillTarget(ctx context.Context, sessionID, dir string) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowSkills || grant.SessionID != sessionID || !IsIMSkillStaging(ctx) {
		return types.ErrIMSandboxDenied
	}
	tail, ok := strings.CutPrefix(dir, SessionWorkspaceRoot+"/.skills/")
	name, nonce, _ := strings.Cut(tail, "/")
	if !ok || !utf8.ValidString(dir) || !IsValidSkillName(name) || !validIMSkillHex(nonce, 32) {
		return errors.New("octo sandbox: invalid Skill staging target")
	}
	return ctx.Err()
}

func imSkillRequest(dir, action string, count int) RemoteExecRequest {
	return RemoteExecRequest{
		Command: "python3", WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime,
		Args: []string{
			"-I", "-S", "-c", imSkillHelper, dir, action, strconv.Itoa(count),
			strconv.Itoa(IMMaxSkillFiles), strconv.Itoa(IMMaxSkillFileBytes), strconv.Itoa(IMMaxSkillBytes),
		},
	}
}

// Frame each raw name/body pair with byte lengths. No file contents, names
// or user commands are interpolated into the helper program or shell.
func imSkillBatchInput(dir string, files []SessionWorkspaceFile) (string, error) {
	if len(files) == 0 || len(files) > IMMaxSkillFiles {
		return "", errors.New("octo sandbox: invalid Skill batch count")
	}
	size, overhead := 0, 0
	for _, file := range files {
		if !strings.HasPrefix(file.Path, dir+"/") || path.Clean(file.Path) != file.Path ||
			len(file.Path) > 4096 || !utf8.ValidString(file.Path) || strings.ContainsAny(file.Path, "\\\x00") {
			return "", errors.New("octo sandbox: invalid Skill batch path")
		}
		if len(file.Content) > IMMaxSkillFileBytes-size {
			return "", errors.New("octo sandbox: Skill batch exceeds transfer limit")
		}
		size += len(file.Content)
		overhead += len(file.Path) - len(dir) - 1 + 16 // relative name and two decimal lengths
	}
	var input strings.Builder
	input.Grow(size + overhead)
	for _, file := range files {
		rel := strings.TrimPrefix(file.Path, dir+"/")
		fmt.Fprintf(&input, "%d %d\n", len(rel), len(file.Content))
		input.WriteString(rel)
		input.Write(file.Content)
	}
	return input.String(), nil
}

// StageIMSkillBatch writes one bounded batch to a fresh per-attempt directory.
// Only the first batch may create that directory. No file can be overwritten.
func (m *SessionBoundManager) StageIMSkillBatch(
	ctx context.Context, sessionID, sandboxID, dir string, files []SessionWorkspaceFile, first bool,
) (stageErr error) {
	if err := checkIMSkillTarget(ctx, sessionID, dir); err != nil {
		return err
	}
	action := "append"
	if first {
		action = "create"
	}
	req := imSkillRequest(dir, action, len(files))
	input, err := imSkillBatchInput(dir, files)
	if err != nil {
		return err
	}
	ctx, span := startSandboxSpan(ctx, "sandbox.skill.stage", map[string]interface{}{
		"files": len(files), "input_bytes": len(input), "first_batch": first,
	}, nil)
	defer func() { span.Finish(nil, nil, stageErr) }()
	req.Stdin = input
	result, err := m.execIMRequest(ctx, sessionID, sandboxID, req)
	if err != nil {
		return err
	}
	if result.ExitCode == 4 {
		return errors.New("octo sandbox: insufficient workspace for Skill; preserve existing outputs and retry in a fresh turn")
	}
	if result.ExitCode != 0 || result.Stdout != "ok" || result.Stderr != "" {
		return errors.New("octo sandbox: failed to stage Skill batch")
	}
	return nil
}

// VerifyIMSkill compares a bounded digest computed in the inspected sandbox
// with the expected package digest held only by the server.
func (m *SessionBoundManager) VerifyIMSkill(
	ctx context.Context, sessionID, sandboxID, dir, digest string,
) (intact bool, verifyErr error) {
	if err := checkIMSkillTarget(ctx, sessionID, dir); err != nil {
		return false, err
	}
	if !validIMSkillHex(digest, 64) {
		return false, errors.New("octo sandbox: invalid Skill digest")
	}
	ctx, span := startSandboxSpan(ctx, "sandbox.skill.verify", nil, nil)
	defer func() { span.Finish(map[string]interface{}{"intact": intact}, nil, verifyErr) }()
	result, err := m.execIMRequest(ctx, sessionID, sandboxID, imSkillRequest(dir, "verify", 0))
	if err != nil {
		return false, err
	}
	if result.ExitCode == 3 && result.Stdout == "" && result.Stderr == "" {
		return false, nil // missing directory
	}
	if result.ExitCode != 0 || result.Stderr != "" || !validIMSkillHex(result.Stdout, 64) {
		return false, errors.New("octo sandbox: Skill verification failed")
	}
	return result.Stdout == digest, nil
}
