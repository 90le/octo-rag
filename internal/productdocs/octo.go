package productdocs

import (
	"io/fs"
	"net/url"
	"strings"

	"github.com/Tencent/WeKnora/docs"
	"github.com/Tencent/WeKnora/internal/brand"
)

const octoDocsRoot = brand.RepositoryURL + "/blob/main/docs/"

// AllCategories lists Octo guides separately from the website sidebar.
func AllCategories() []Category {
	return append([]Category{{Dir: "product", Label: brand.ChineseName}}, Categories...)
}

func categoryPages(category Category, fallback fs.FS) fs.FS {
	if category.Dir == "product" {
		return docs.OctoGuides
	}
	return fallback
}

func octoLink(docPath, target string) string {
	base, err := url.Parse(octoDocsRoot + docPath + ".md")
	if err != nil {
		return target
	}
	resolved, err := base.Parse(target)
	if err != nil {
		return target
	}
	return resolved.String()
}

func isOctoGuide(path string) bool { return strings.HasPrefix(path, "product/") }
