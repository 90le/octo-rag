package sandbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMProjectRejectsWrongSandboxBinding(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	wrongClaim := WithIMExpectedSandbox(f.ctx, sid, "different")
	_, err = f.mgr.InspectIMProject(wrongClaim, sid, id)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	err = f.mgr.RestoreIMProjectFile(
		wrongClaim, sid, id, "deck.txt", strings.Repeat("a", 64), 1, strings.NewReader("x"),
	)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.ReadIMProjectFile(wrongClaim, sid, id, "deck.txt", strings.Repeat("a", 64), 1, 16)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.InspectIMProject(WithIMExpectedSandbox(f.ctx, sid, "different"), sid, "different")
	require.Error(t, err)
	require.Empty(t, f.engine.executed)
}

func TestIMProjectBackendRejectsUnsafeInputBeforeExecution(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	grant, ok := types.IMSandboxGrantFromContext(f.ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowSkills = false, false
	ctx := WithIMExpectedSandbox(types.WithIMSandboxGrant(f.ctx, grant), sid, id)
	for _, rel := range []string{"../output/x", "/workspace/output/x", "a/../../x", ".git/config"} {
		require.ErrorIs(t, f.mgr.RestoreIMProjectFile(
			ctx, sid, id, rel, strings.Repeat("a", 64), 1, bytes.NewReader([]byte("x")),
		), ErrIMProjectInvalid, rel)
	}
	require.ErrorIs(t, f.mgr.RestoreIMProjectFile(
		ctx, sid, id, "deck.txt", "not-a-digest", 1, strings.NewReader("x"),
	), ErrIMProjectInvalid)
	require.ErrorIs(t, f.mgr.RestoreIMProjectFile(
		ctx, sid, id, "deck.txt", strings.Repeat("a", 64), IMMaxProjectFileBytes+1, strings.NewReader("x"),
	), ErrIMProjectCapacity)
	_, err = f.mgr.ReadIMProjectFile(ctx, sid, id, "deck.txt", strings.Repeat("a", 64), 2, 1)
	require.ErrorIs(t, err, ErrIMProjectCapacity)
	require.Empty(t, f.engine.executed)
}

func TestIMProjectSnapshotRejectsTampering(t *testing.T) {
	fileDigest := strings.Repeat("a", 64)
	files := []IMProjectFile{
		{Path: "a.txt", Size: 1, SHA256: fileDigest},
		{Path: "dir/b.txt", Size: 2, SHA256: fileDigest},
	}
	canonical := fmt.Sprintf("5:a.txt:1:%s\n9:dir/b.txt:2:%s\n", fileDigest, fileDigest)
	sum := sha256.Sum256([]byte(canonical))
	digest := hex.EncodeToString(sum[:])
	if got := imProjectDigest(files); got != digest {
		t.Fatalf("canonical digest mismatch: %s != %s", got, digest)
	}
	valid := IMProjectSnapshot{Present: true, Digest: digest, TotalBytes: 3, Files: files}
	require.NoError(t, validateIMProjectSnapshot(valid))

	for name, mutate := range map[string]func(*IMProjectSnapshot){
		"digest": func(s *IMProjectSnapshot) { s.Digest = strings.Repeat("b", 64) },
		"total":  func(s *IMProjectSnapshot) { s.TotalBytes = 4 },
		"unsorted": func(s *IMProjectSnapshot) {
			s.Files[0], s.Files[1] = s.Files[1], s.Files[0]
		},
		"escape": func(s *IMProjectSnapshot) { s.Files[1].Path = "../output/b.txt" },
		"size":   func(s *IMProjectSnapshot) { s.Files[1].Size = IMMaxProjectFileBytes + 1 },
		"absent": func(s *IMProjectSnapshot) { s.Present = false },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			candidate.Files = append([]IMProjectFile(nil), valid.Files...)
			mutate(&candidate)
			require.ErrorIs(t, validateIMProjectSnapshot(candidate), ErrIMProjectInvalid)
		})
	}
}
