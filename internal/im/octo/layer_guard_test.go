package octo

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const octoModulePrefix = "github.com/Tencent/WeKnora/"

func collectPackageImports(t *testing.T, dir string, includeTests bool) []string {
	t.Helper()
	entries, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	require.NotEmpty(t, entries, "expected Go files in %s", dir)

	fset := token.NewFileSet()
	seen := map[string]struct{}{}
	var imports []string
	for _, file := range entries {
		if !includeTests && strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		require.NoError(t, err, "parse imports in %s", file)
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			require.NoError(t, err)
			if _, ok := seen[path]; !ok {
				seen[path] = struct{}{}
				imports = append(imports, path)
			}
		}
	}
	return imports
}

func matchesForbiddenImport(imp, rule string) bool {
	if imp == rule || strings.HasPrefix(imp, rule+"/") {
		return true
	}
	if strings.HasPrefix(rule, "internal/") {
		full := octoModulePrefix + rule
		if imp == full || strings.HasPrefix(imp, full+"/") {
			return true
		}
	}
	return false
}

func TestOctoSubpackageLayeringGuard(t *testing.T) {
	t.Parallel()

	rules := []struct {
		pkgDir       string
		includeTests bool
		forbidden    []string
	}{
		{
			pkgDir:       "format",
			includeTests: true,
			forbidden: []string{
				"net/http",
				"gorm.io",
				"database/sql",
				"internal/im/octo/client",
				"internal/im/octo/wire",
				octoModulePrefix + "internal/im",
			},
		},
		{
			pkgDir:       "client",
			includeTests: false,
			forbidden: []string{
				"gorm.io",
				"database/sql",
				octoModulePrefix + "internal/im",
			},
		},
		{
			pkgDir:       "wire",
			includeTests: false,
			forbidden: []string{
				"gorm.io",
				"database/sql",
				octoModulePrefix + "internal/im",
			},
		},
	}

	for _, tc := range rules {
		t.Run(tc.pkgDir, func(t *testing.T) {
			imports := collectPackageImports(t, tc.pkgDir, tc.includeTests)
			for _, imp := range imports {
				// Allow internal/im/octo/format and internal/im/octo/wire inside client,
				// while strictly banning internal/im (root) and internal/im/octo (parent).
				if tc.pkgDir == "client" && (imp == octoModulePrefix+"internal/im/octo/format" || imp == octoModulePrefix+"internal/im/octo/wire") {
					continue
				}
				for _, rule := range tc.forbidden {
					if rule == octoModulePrefix+"internal/im" {
						if imp == rule || imp == octoModulePrefix+"internal/im/octo" ||
							(strings.HasPrefix(imp, rule+"/") && !strings.HasPrefix(imp, octoModulePrefix+"internal/im/octo/")) {
							t.Errorf("package %s must not import %q", tc.pkgDir, imp)
						}
						continue
					}
					if matchesForbiddenImport(imp, rule) {
						t.Errorf("package %s must not import %q (forbidden rule %q)", tc.pkgDir, imp, rule)
					}
				}
			}
		})
	}
}

func TestOctoSubpackageImportGraphAcyclic(t *testing.T) {
	t.Parallel()

	const rootPkg = octoModulePrefix + "internal/im/octo"
	graph := map[string][]string{}
	fset := token.NewFileSet()

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "plugin-skills") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		relDir := filepath.ToSlash(filepath.Dir(path))
		pkgPath := rootPkg
		if relDir != "." {
			pkgPath = rootPkg + "/" + relDir
		}
		parsed, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range parsed.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if imp == rootPkg || strings.HasPrefix(imp, rootPkg+"/") {
				graph[pkgPath] = append(graph[pkgPath], imp)
			}
		}
		if _, ok := graph[pkgPath]; !ok {
			graph[pkgPath] = nil
		}
		return nil
	})
	require.NoError(t, err)
	require.Contains(t, graph, rootPkg)
	require.Contains(t, graph, rootPkg+"/format")
	require.Contains(t, graph, rootPkg+"/client")
	require.Contains(t, graph, rootPkg+"/wire")

	// Three-color DFS (0=unvisited, 1=visiting, 2=visited) guarantees DAG acyclicity.
	color := map[string]int{}
	var dfs func(node string, stack []string)
	dfs = func(node string, stack []string) {
		color[node] = 1
		stack = append(stack, node)
		for _, next := range graph[node] {
			switch color[next] {
			case 1:
				t.Fatalf("import cycle detected: %s -> %s", strings.Join(stack, " -> "), next)
			case 0:
				dfs(next, stack)
			}
		}
		color[node] = 2
	}
	for pkg := range graph {
		if color[pkg] == 0 {
			dfs(pkg, nil)
		}
	}
}
