package tools

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/skills"
)

// skillTreeSkipDirs are install/cache trees that walk the skill root but are
// not something the model should open. Listing them as a flat bullet list
// (or even as a tree) would dump thousands of paths into the turn.
var skillTreeSkipDirs = map[string]struct{}{
	".venv":        {},
	"node_modules": {},
	"__pycache__":  {},
	".git":         {},
}

type skillTreeNode struct {
	children map[string]*skillTreeNode
}

// listedSkillPaths is shared by the preview and the searchable index.
// Never sort a source-owned slice or let a filename create extra lines.
func listedSkillPaths(files []string) ([]string, int64) {
	paths := make([]string, 0, len(files))
	var size int64
filesLoop:
	for _, raw := range files {
		rel := strings.Trim(strings.ReplaceAll(raw, "\\", "/"), "/")
		if rel == "" || rel == skills.SkillFileName {
			continue
		}
		for part := range strings.SplitSeq(rel, "/") {
			if _, junk := skillTreeSkipDirs[part]; junk {
				continue filesLoop
			}
		}
		if strings.ContainsAny(rel, "\r\n\t\b\f\x1b") || isBinaryShellOutput(rel) {
			rel = strconv.Quote(rel)
		}
		size += int64(len(rel)) + 1
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	return paths, size
}

// Keep small trees intact. Bound the input to the recursive renderer, too:
// long chains of nested directories would otherwise amplify indentation.
func formatSkillFileTree(files []string) string {
	paths, size := listedSkillPaths(files)
	if size > 2048 || len(paths) > 64 {
		return skillFileSummary(paths)
	}
	for _, rel := range paths {
		if strings.Count(rel, "/") > 16 {
			return skillFileSummary(paths)
		}
	}
	return skillFileTree(paths)
}

// File names are hints. The execution tool still checks script membership,
// interpreter and authorization independently.
func skillFileSummary(paths []string) string {
	var scripts strings.Builder
	count := 0
	for _, rel := range paths {
		if !skills.IsScript(rel) {
			continue
		}
		count++
		if scripts.Len()+len(rel)+1 <= 1024 {
			scripts.WriteString(rel)
			scripts.WriteByte('\n')
		}
	}
	return fmt.Sprintf("%d files (%d scripts). Use read_file on the skill:// directory above with query or offset "+
		"to find all paths. Script preview:\n%s", len(paths), count, scripts.String())
}

func skillFileTree(paths []string) string {
	root := &skillTreeNode{children: map[string]*skillTreeNode{}}
	for _, rel := range paths {
		parts := strings.Split(rel, "/")
		n := root
		for _, part := range parts {
			if n.children == nil {
				n.children = map[string]*skillTreeNode{}
			}
			child := n.children[part]
			if child == nil {
				child = &skillTreeNode{}
				n.children[part] = child
			}
			n = child
		}
	}
	if len(root.children) == 0 {
		return ""
	}
	var b strings.Builder
	writeSkillFileTree(&b, root, "")
	return b.String()
}

func writeSkillFileTree(b *strings.Builder, n *skillTreeNode, indent string) {
	names := make([]string, 0, len(n.children))
	for name := range n.children {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		left, right := n.children[names[i]], n.children[names[j]]
		leftDir, rightDir := len(left.children) > 0, len(right.children) > 0
		if leftDir != rightDir {
			return leftDir
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		child := n.children[name]
		b.WriteString(indent)
		b.WriteString(name)
		if len(child.children) > 0 {
			b.WriteByte('/')
			b.WriteByte('\n')
			writeSkillFileTree(b, child, indent+"  ")
			continue
		}
		b.WriteByte('\n')
	}
}
