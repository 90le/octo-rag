package productdocs

import (
	"net/url"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/brand"
)

const octoDocsRoot = brand.RepositoryURL + "/blob/main/docs/"

// AllCategories lists all documentation categories exposed by the library.
func AllCategories() []Category {
	return slices.Clone(Categories)
}

func octoLink(docPath, target string) string {
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "mailto:") {
		return target
	}
	file, anchor, hasAnchor := strings.Cut(target, "#")
	var resolvedStr string
	if file == "" {
		resolvedStr = octoDocsRoot + docPath + ".md"
	} else {
		base, err := url.Parse(octoDocsRoot + docPath + ".md")
		if err != nil {
			return target
		}
		resolved, err := base.Parse(file)
		if err != nil {
			return target
		}
		resolvedStr = resolved.String()
	}
	if hasAnchor && anchor != "" {
		return resolvedStr + "#" + anchor
	}
	return resolvedStr
}

func isOctoGuide(path string) bool { return strings.HasPrefix(path, "product/") }
