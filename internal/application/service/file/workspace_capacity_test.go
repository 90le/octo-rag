package file

import (
	"context"
	"testing"
)

func TestWorkspaceFreeBytesAvailability(t *testing.T) {
	local := &localFileService{baseDir: t.TempDir()}
	free, err := local.WorkspaceFreeBytes(context.Background())
	if err != nil || free <= 0 {
		t.Fatalf("local workspace capacity = %d, err=%v", free, err)
	}
	wrapped := &resourceCatalogFileService{inner: local}
	catalogFree, err := wrapped.WorkspaceFreeBytes(context.Background())
	if err != nil || catalogFree <= 0 {
		t.Fatalf("catalog workspace capacity = %d, err=%v", catalogFree, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := wrapped.WorkspaceFreeBytes(cancelled); err == nil {
		t.Fatal("cancelled capacity query must fail")
	}
}
