package utils

import (
	"net/url"
	"path"
	"strconv"
	"strings"
)

// IsWorkspaceObjectPath identifies the reserved /<tenant>/workspace/ segment.
// This is a denial check only. It must also catch aliases normalized by a local
// driver and explicit backend wrappers, without granting access to any path.
func IsWorkspaceObjectPath(raw string) bool {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if decoded, err := url.PathUnescape(raw); err == nil {
		raw = strings.ReplaceAll(decoded, "\\", "/")
	}
	for _, value := range []string{raw, path.Clean(raw)} {
		parts := strings.Split(value, "/")
		for i := 1; i < len(parts); i++ {
			if !strings.EqualFold(strings.TrimRight(parts[i], ". "), "workspace") {
				continue
			}
			j := i - 1
			for j >= 0 && (parts[j] == "" || parts[j] == ".") {
				j--
			}
			if j >= 0 {
				if _, err := strconv.ParseUint(parts[j], 10, 64); err == nil {
					return true
				}
			}
		}
	}
	return false
}
