package types

import (
	"context"
	"testing"
)

func TestSharedSandboxDoesNotChangeTranscript(t *testing.T) {
	child := WithSessionID(context.Background(), "child")
	shared := WithSharedSandboxSessionID(child, "parent")
	if id, _ := SessionIDFromContext(shared); id != "child" || SharedSandboxSessionIDFromContext(shared) != "parent" || SharedSandboxSessionIDFromContext(child) != "" {
		t.Fatal("sandbox and conversation scope must be independent")
	}
}
