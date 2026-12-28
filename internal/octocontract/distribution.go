package octocontract

import (
	"path"
	"strings"
	"unicode"
)

// DistributionName returns the shared safe display name for an original file.
func DistributionName(raw string) string {
	name := path.Base(strings.ReplaceAll(raw, "\\", "/"))
	name = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || strings.ContainsRune(":*?\"<>|", c) {
			return '_'
		}
		return c
	}, name))
	if name == "" || name == "." || name == ".." || name == "/" {
		return "document"
	}
	return name
}
