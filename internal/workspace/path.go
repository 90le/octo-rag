// Package workspace defines path rules shared by tools and durable manifests.
package workspace

import (
	"io/fs"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

var workspaceDevice = regexp.MustCompile("(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])([.]|$)")

// IsSafePersistentPath reports whether a relative project file can be
// represented in a durable manifest without normalization or renaming.
func IsSafePersistentPath(value string) bool {
	if value == "." || !fs.ValidPath(value) || len(value) > 1024 || !norm.NFC.IsNormalString(value) || strings.ContainsAny(value, "\\:*?\"<>|") ||
		strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if len(part) > 255 || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || workspaceDevice.MatchString(part) || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}
