package skills

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillarchive"
)

// The IM store rechecks the current grant and pinned sandbox for every
// batch and verification. The manager retains no permissions or file bodies.
type imStageStore interface {
	StageIMSkillBatch(context.Context, string, string, []sandbox.SessionWorkspaceFile, bool) error
	VerifyIMSkill(context.Context, string, string, string) (bool, error)
}

type imStage struct{ dir, digest string }

// Called with stageMu held. Only publish a fresh directory after a complete
// round trip. A failed or modified tree must never be repaired in place.
func (m *Manager) prepareIMStage(ctx context.Context, store imStageStore, key, sid, name string) (string, error) {
	ctx = sandbox.WithIMSkillStaging(ctx)
	if old, ok := m.imStages[key]; ok {
		intact, err := store.VerifyIMSkill(ctx, sid, old.dir, old.digest)
		if err != nil {
			return "", err
		}
		if intact {
			return old.dir, nil
		}
		delete(m.imStages, key)
	}
	src, ok := m.resolveSource(name).(interface {
		StagingIndex(string) (*skillarchive.Index, error)
	})
	if !ok {
		return "", errors.New("approved Skill archive unavailable")
	}
	index, err := src.StagingIndex(name)
	if err != nil {
		return "", err
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	dir := path.Join(sandbox.SessionWorkspaceRoot, ".skills", name, hex.EncodeToString(nonce[:]))
	files, err := imStageFiles(index, dir)
	if err != nil {
		return "", err
	}
	sum, err := writeIMStage(ctx, store, sid, dir, index, files)
	if err != nil {
		return "", fmt.Errorf("stage Skill %q: %w; command was not started", name, err)
	}
	intact, err := store.VerifyIMSkill(ctx, sid, dir, sum)
	if err != nil {
		return "", err
	}
	if !intact {
		return "", fmt.Errorf("Skill %q failed integrity verification; command was not started", name)
	}
	if m.imStages == nil {
		m.imStages = make(map[string]imStage)
	}
	m.imStages[key] = imStage{dir, sum}
	return dir, nil
}

// Preflight the complete sorted index before decompressing or transferring
// anything. Check actual lengths and ZIP CRC again while reading.
func imStageFiles(index *skillarchive.Index, dir string) ([]string, error) {
	files := index.Names()
	if len(files) > sandbox.IMMaxSkillFiles {
		return nil, fmt.Errorf("IM Skill exceeds %d files", sandbox.IMMaxSkillFiles)
	}
	kept := files[:0]
	entries := make(map[string]bool, len(files))
	var total int64
	manifest := false
	for _, rel := range files {
		if rel == "" || rel == "." || path.Clean(rel) != rel || path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") ||
			strings.ContainsAny(rel, "\\\x00") || !utf8.ValidString(rel) || len(dir)+1+len(rel) > 4096 {
			return nil, errors.New("invalid IM Skill resource path")
		}
		if skipStagedSkillRel(rel) {
			continue
		}
		// Linux limits each name by bytes. The index is sorted, so a file
		// blocking a parent directory always precedes its descendants.
		start := 0
		for i, part := range strings.Split(rel, "/") {
			if len(part) > 255 || (i > 0 && entries[rel[:start-1]]) {
				return nil, errors.New("invalid IM Skill resource path")
			}
			start += len(part) + 1
		}
		entries[rel] = true
		size := index.Size(rel)
		if size < 0 || size > sandbox.IMMaxSkillFileBytes {
			return nil, fmt.Errorf("IM Skill resource %q exceeds %d bytes", rel, sandbox.IMMaxSkillFileBytes)
		}
		total += size
		if total > sandbox.IMMaxSkillBytes {
			return nil, fmt.Errorf("IM Skill exceeds %d bytes", sandbox.IMMaxSkillBytes)
		}
		manifest = manifest || rel == SkillFileName
		kept = append(kept, rel)
	}
	if !manifest {
		return nil, errors.New("missing SKILL.md in IM Skill")
	}
	return kept, nil
}

func writeIMStage(
	ctx context.Context, store imStageStore, sid, dir string, index *skillarchive.Index, files []string,
) (string, error) {
	sum := sha256.New()
	first := true
	for len(files) > 0 {
		var batch []sandbox.SessionWorkspaceFile
		left := int64(sandbox.IMMaxSkillFileBytes)
		for len(files) > 0 && index.Size(files[0]) <= left {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			rel := files[0]
			data, err := index.Read(rel)
			if err != nil {
				return "", err
			}
			if int64(len(data)) != index.Size(rel) {
				return "", errors.New("IM Skill resource size mismatch")
			}
			_, _ = fmt.Fprintf(sum, "%d:%s:%d:", len(rel), rel, len(data))
			sum.Write(data)
			batch = append(batch, sandbox.SessionWorkspaceFile{Path: dir + "/" + rel, Content: data})
			files = files[1:]
			left -= int64(len(data))
		}
		if len(batch) == 0 {
			return "", errors.New("IM Skill resource exceeds batch budget")
		}
		if err := store.StageIMSkillBatch(ctx, sid, dir, batch, first); err != nil {
			return "", err
		}
		first = false
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
