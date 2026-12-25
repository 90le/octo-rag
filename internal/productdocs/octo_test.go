package productdocs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOctoGuidesStaySeparateFromUpstreamAndOperations(t *testing.T) {
	lib, err := Default()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(lib.Docs("product")), 8)
	for _, name := range []string{
		"configuration",
		"knowledge-ops",
		"datasources",
		"im-sandbox",
		"getting-started",
		"features-reference",
		"api-reference",
		"clients-and-sdk",
	} {
		doc, _, ok := lib.Doc("product/" + name)
		require.True(t, ok, "missing embedded guide product/%s", name)
		require.Equal(t, octoDocsRoot+"product/"+name+".md", doc.URL())
		linked, _, ok := lib.Doc(doc.URL())
		require.True(t, ok)
		require.Same(t, doc, linked)
	}
	for _, doc := range lib.Docs("") {
		require.True(t, strings.HasPrefix(doc.Path, "product/"), "unexpected doc path %q", doc.Path)
		require.False(t, strings.HasPrefix(doc.Path, "ops/"), "ops doc leaked: %q", doc.Path)
		require.False(t, strings.HasPrefix(doc.Path, "history/"), "history doc leaked: %q", doc.Path)
	}
	for _, ref := range []string{
		"ops/runbook",
		"../ops/releases.md",
		"ops/acceptance",
		"history/OCTO-STATUS",
		"../history/roadmap-v1.x-archive.md",
	} {
		_, _, ok := lib.Doc(ref)
		require.False(t, ok, "forbidden ref %q should not resolve", ref)
	}
	require.NotEmpty(t, lib.Search("运营报告", "product", 5))
	require.Equal(t, octoDocsRoot+"product/knowledge-ops.md", resolveLink("product/configuration", "knowledge-ops.md"))
}
