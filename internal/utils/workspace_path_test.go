package utils

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReservedWorkspacePaths(t *testing.T) {
	for _, p := range []string{
		"local://7/workspace/doc.md", "storage://cfg/local://7/workspace/doc.md",
		"s3://bucket/prefix/7/workspace/doc.md", "local://7/content/../workspace/doc.md",
		"local://7/%77orkspace/doc.md", "local://7/WORKSPACE./doc.md", "local://7\\workspace\\doc.md",
	} {
		require.True(t, IsWorkspaceObjectPath(p), p)
		require.False(t, validSignedStoragePath(p, 7), p)
	}
	for _, p := range []string{"local://7/exports/workspace.docx", "resource://abcdefghijklmnopqrstuv", "s3://workspace/7/exports/photo.png"} {
		require.False(t, IsWorkspaceObjectPath(p), p)
	}
}
