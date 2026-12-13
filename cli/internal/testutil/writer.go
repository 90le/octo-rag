package testutil

import "io"

// ClosedPipe simulates a downstream command that no longer accepts output.
type ClosedPipe struct{}

func (ClosedPipe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
