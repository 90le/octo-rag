package tools

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSessionMutationEpochIsolation(t *testing.T) {
	beforeA := sandboxMutationEpoch("session-epoch-a")
	beforeB := sandboxMutationEpoch("session-epoch-b")

	noteSandboxMutation("session-epoch-a")
	assert.Greater(t, sandboxMutationEpoch("session-epoch-a"), beforeA)
	assert.Equal(t, beforeB, sandboxMutationEpoch("session-epoch-b"),
		"mutating session A must not invalidate session B's read cache")

	// Empty sessionID acts as a global barrier across all sessions.
	midA := sandboxMutationEpoch("session-epoch-a")
	midB := sandboxMutationEpoch("session-epoch-b")
	noteSandboxMutation("")
	assert.Greater(t, sandboxMutationEpoch("session-epoch-a"), midA)
	assert.Greater(t, sandboxMutationEpoch("session-epoch-b"), midB)
}
