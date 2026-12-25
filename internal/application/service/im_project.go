package service

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

func (m *imGuardedSandbox) projectStore() (sandbox.IMProjectFileStore, error) {
	store, ok := m.backend.(sandbox.IMProjectFileStore)
	if !ok {
		return nil, errors.New("octo sandbox: controlled project transfer is unavailable")
	}
	return store, nil
}

// RestoreIMProjectFile uses a dedicated project-write barrier entry. It does
// not require Shell permission or the Skill staging marker.
func (m *imGuardedSandbox) RestoreIMProjectFile(
	ctx context.Context,
	sessionID, relativePath, digest string,
	size int64,
	input io.Reader,
) error {
	store, err := m.projectStore()
	if err != nil {
		return err
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject || grant.SessionID != sessionID {
		return types.ErrIMSandboxDenied
	}
	safe, id, done, err := m.guardKind(ctx, sessionID, imGuardProjectWrite)
	if err != nil {
		return fmt.Errorf("IM project sandbox guard: %w", err)
	}
	defer done()
	if err := m.withAuthorizationWatch(safe, sessionID, id, true, func(call context.Context) error {
		return store.RestoreIMProjectFile(call, sessionID, id, relativePath, digest, size, input)
	}); err != nil {
		return fmt.Errorf("IM project restore helper: %w", err)
	}
	return nil
}

// InspectIMProject is available only after project writes have been closed
// and in-flight sandbox operations are quiescent.
func (m *imGuardedSandbox) InspectIMProject(
	ctx context.Context, sessionID string,
) (sandbox.IMProjectSnapshot, error) {
	store, err := m.projectStore()
	if err != nil {
		return sandbox.IMProjectSnapshot{}, err
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject || grant.SessionID != sessionID {
		return sandbox.IMProjectSnapshot{}, types.ErrIMSandboxDenied
	}
	safe, id, done, err := m.guardKind(ctx, sessionID, imGuardProjectRead)
	if err != nil {
		return sandbox.IMProjectSnapshot{}, err
	}
	defer done()
	var snapshot sandbox.IMProjectSnapshot
	err = m.withAuthorizationWatch(safe, sessionID, id, true, func(call context.Context) error {
		var cause error
		snapshot, cause = store.InspectIMProject(call, sessionID, id)
		return cause
	})
	if err != nil {
		return sandbox.IMProjectSnapshot{}, err
	}
	return snapshot, nil
}

// ReadIMProjectFile performs the bounded final read after project writes are
// quiescent. It is not the generic output delivery reader.
func (m *imGuardedSandbox) ReadIMProjectFile(
	ctx context.Context,
	sessionID, relativePath, digest string,
	size, maxBytes int64,
) ([]byte, error) {
	store, err := m.projectStore()
	if err != nil {
		return nil, err
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject || grant.SessionID != sessionID {
		return nil, types.ErrIMSandboxDenied
	}
	safe, id, done, err := m.guardKind(ctx, sessionID, imGuardProjectRead)
	if err != nil {
		return nil, err
	}
	defer done()
	var data []byte
	err = m.withAuthorizationWatch(safe, sessionID, id, true, func(call context.Context) error {
		var cause error
		data, cause = store.ReadIMProjectFile(call, sessionID, id, relativePath, digest, size, maxBytes)
		return cause
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}
