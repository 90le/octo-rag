package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"

	"gorm.io/gorm"
)

// StageFile writes only to a private, discardable staging sink. The caller
// must discard output on any error and reauthorize before publication. No
// signed locator or raw FileService is returned to the caller.
func (s *WorkspaceManifestStore) StageFile(ctx context.Context, scope WorkspaceScope, revision, fileID string, stage io.Writer) (stageErr error) {
	if stage == nil || !workspaceID(fileID) || !workspaceID(revision) {
		return fmt.Errorf("workspace stage arguments: %w", ErrWorkspaceUnavailable)
	}
	load := func() (workspaceObject, error) {
		var obj workspaceObject
		err := s.within(ctx, scope, "read", func(tx *gorm.DB, h workspaceHead) error {
			objects := map[string]workspaceObject{}
			m, err := s.load(ctx, tx, scope, h, revision, "read", objects)
			if err != nil {
				return err
			}
			for _, item := range m.Files {
				if item.FileID == fileID {
					obj = objects[item.Resource]
					return nil
				}
			}
			return ErrWorkspaceUnavailable
		})
		return obj, err
	}
	obj, err := load()
	if err != nil {
		return fmt.Errorf("workspace stage load: %w", err)
	}
	source, err := s.files.GetFile(context.WithValue(ctx, workspaceObjectReadKey{}, obj.PhysicalPath), obj.PhysicalPath)
	if err != nil || source == nil {
		return fmt.Errorf("workspace stage source: %w", ErrWorkspaceUnavailable)
	}
	defer func() {
		if source.Close() != nil {
			stageErr = fmt.Errorf("workspace stage source close: %w", ErrWorkspaceUnavailable)
		}
	}()
	sum := sha256.New()
	remaining := obj.Size
	dst := io.MultiWriter(sum, stage)
	for remaining > 0 {
		// Do not reuse the previous membership, ACL or lease across chunks.
		if current, err := load(); err != nil {
			return fmt.Errorf("workspace stage reload: %w", err)
		} else if current != obj {
			return fmt.Errorf("workspace stage reload changed: %w", ErrWorkspaceUnavailable)
		}
		n, err := io.CopyN(dst, source, min(remaining, 4<<20))
		if err != nil {
			return fmt.Errorf("workspace stage write: %w: %w", ErrWorkspaceUnavailable, err)
		}
		remaining -= n
	}
	if extra, err := io.Copy(io.Discard, io.LimitReader(source, 1)); err != nil {
		return fmt.Errorf("workspace stage source remainder: %w: %w", ErrWorkspaceUnavailable, err)
	} else if extra != 0 {
		return fmt.Errorf("workspace stage source length: %w", ErrWorkspaceUnavailable)
	} else if hex.EncodeToString(sum.Sum(nil)) != obj.ContentHash {
		return fmt.Errorf("workspace stage source digest: %w", ErrWorkspaceUnavailable)
	}
	if current, err := load(); err != nil {
		return fmt.Errorf("workspace stage final reload: %w", err)
	} else if current != obj {
		return fmt.Errorf("workspace stage final reload changed: %w", ErrWorkspaceUnavailable)
	}
	return nil
}

// PrepareRetirement returns only a revision-specific operation, with no
// staged bytes or cached authorization. A worker must rebind a valid current
// principal; a late job cannot release a newer revision or another generation.
func (s *WorkspaceManifestStore) PrepareRetirement(ctx context.Context, scope WorkspaceScope, id string) (func(context.Context) error, error) {
	if !workspaceID(id) {
		return nil, ErrWorkspaceUnavailable
	}
	err := s.within(ctx, scope, "retire", func(tx *gorm.DB, h workspaceHead) error {
		if id == h.CurrentID {
			return ErrWorkspaceConflict
		}
		var n int64
		if err := tx.Model(&workspaceRevision{}).Where("scope_key = ? AND id = ? AND retired_at IS NULL", h.ScopeKey, id).Count(&n).Error; err != nil || n != 1 {
			return ErrWorkspaceUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return func(worker context.Context) error { return s.Retire(worker, scope, id) }, nil
}
