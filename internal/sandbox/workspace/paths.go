package workspace

import (
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxProjectPathBytes = 1024

// ResolvePathIn anchors a relative path at the layout root.
func ResolvePathIn(l Layout, value string) string {
	value = strings.TrimSpace(value)
	if !path.IsAbs(value) {
		root := l.Root
		if root == "" {
			root = Root
		}
		return path.Join(root, value)
	}
	return path.Clean(value)
}

// IsUnder reports whether p is root or lies beneath it. Both must be clean.
func IsUnder(p, root string) bool {
	if root == "/" {
		return strings.HasPrefix(p, "/")
	}
	return p == root || strings.HasPrefix(p, root+"/")
}

func underAny(p string, roots []string) bool {
	for _, root := range roots {
		if IsUnder(p, root) {
			return true
		}
	}
	return false
}

// ReadOnlyInputRoot returns the attachment root containing a clean absolute
// path. Shared machines reserve every session's input tree, not only the
// caller's: widening file access must not make another session's originals
// writable. This is a lexical tool rule, not an OS permission boundary.
func (l Layout) ReadOnlyInputRoot(clean string) string {
	if l.InputDir != "" && IsUnder(clean, l.InputDir) {
		return l.InputDir
	}
	if !l.IsSharedRemote() {
		return ""
	}
	if IsUnder(clean, InputDir) {
		return InputDir
	}
	relative, ok := strings.CutPrefix(clean, UserSessionsRoot+"/")
	if !ok {
		return ""
	}
	name, _, ok := strings.Cut(relative, "/")
	if !ok || name == "" {
		return ""
	}
	input := path.Join(UserSessionsRoot, name, "input")
	if IsUnder(clean, input) {
		return input
	}
	return ""
}

// CleanWriteFileIn normalizes a model-authored sandbox write and protects the
// attachment tree. A session-owned machine keeps today's rule (tools enforce
// WriteRoots); a shared machine additionally refuses anything outside the
// session's WriteRoots, so one session cannot write into a sibling's tree.
func CleanWriteFileIn(l Layout, filePath string) (string, error) {
	clean := ResolvePathIn(l, filePath)
	if !path.IsAbs(clean) || clean == "." || clean == "/" {
		return "", fmt.Errorf("sandbox: workspace write path %q must be an absolute file path", filePath)
	}
	if clean == l.Root || clean == l.OutputDir || clean == l.InputDir {
		return "", fmt.Errorf("sandbox: workspace write path %q is a directory, not a file", filePath)
	}
	if input := l.ReadOnlyInputRoot(clean); input != "" {
		return "", fmt.Errorf("sandbox: session input %s is read-only", input)
	}
	if l.ProjectDir != "" && IsUnder(clean, l.ProjectDir) {
		return "", fmt.Errorf("sandbox: project workspace %s requires the controlled project helper", l.ProjectDir)
	}
	if l.IsSharedRemote() && !underAny(clean, l.WriteRoots) {
		return "", fmt.Errorf("sandbox: workspace write path %q is outside the session workspace %s", filePath, l.Root)
	}
	return clean, nil
}

// CleanInputPathIn requires a path inside the layout's attachment tree.
func CleanInputPathIn(l Layout, filePath string) (string, error) {
	clean := path.Clean(strings.TrimSpace(filePath))
	if l.InputDir != "" && IsUnder(clean, l.InputDir) {
		return clean, nil
	}
	return "", fmt.Errorf("sandbox: session input path %q is outside %s", filePath, l.InputDir)
}

// CleanWorkDirIn requires an absolute working directory. Install calls keep
// the workspace/skills scope; a shared machine limits ordinary calls to
// WorkDirRoots; a session-owned machine allows any directory. None of these
// checks changes filesystem privileges.
func CleanWorkDirIn(l Layout, workDir string, allowSkillsRoot bool) (string, error) {
	clean := path.Clean(strings.TrimSpace(workDir))
	if !path.IsAbs(clean) {
		return "", fmt.Errorf("sandbox: work dir %q must be absolute", workDir)
	}
	var allowed []string
	switch {
	case allowSkillsRoot:
		allowed = []string{l.Root, SkillsImageRoot}
	case l.IsSharedRemote():
		allowed = l.WorkDirRoots
	default:
		return clean, nil
	}
	if underAny(clean, allowed) {
		return clean, nil
	}
	return "", fmt.Errorf("sandbox: work dir %q is outside allowed roots (%s)", workDir, strings.Join(allowed, ", "))
}

// ValidOutputDirIn reports whether dir may be used as the artifact directory.
// The workspace root itself is refused: it is the whole workspace, drafts
// included, and artifact collection reads that as "collects nothing".
func ValidOutputDirIn(l Layout, dir string) (string, bool) {
	root := l.Root
	if root == "" {
		root = Root
	}
	clean := path.Clean(strings.TrimSpace(dir))
	if !strings.HasPrefix(clean, root+"/") {
		return "", false
	}
	if l.ProjectDir != "" && IsUnder(clean, l.ProjectDir) {
		return "", false
	}
	return clean, true
}

// RunnableScriptIn reports whether scriptPath is a session-writable file that
// may be executed with an installed skill's interpreter. The attachment tree
// and the directory roots themselves are excluded.
func RunnableScriptIn(l Layout, scriptPath string) (string, bool) {
	clean := path.Clean(strings.TrimSpace(scriptPath))
	if clean == l.Root || clean == l.OutputDir || clean == l.InputDir {
		return "", false
	}
	if !strings.HasPrefix(clean, l.Root+"/") {
		return "", false
	}
	if l.ProjectDir != "" && IsUnder(clean, l.ProjectDir) {
		return "", false
	}
	if input := l.ReadOnlyInputRoot(clean); input != "" {
		return "", false
	}
	return clean, true
}

// CleanProjectRelativePathIn validates a file identifier relative to the
// controlled project root. Absolute paths, traversal, backslashes, control
// characters, oversized components and Git metadata are rejected.
func CleanProjectRelativePathIn(l Layout, filePath string) (string, error) {
	if l.ProjectDir == "" || filePath == "" || strings.TrimSpace(filePath) != filePath ||
		len(filePath) > maxProjectPathBytes || !utf8.ValidString(filePath) ||
		strings.ContainsAny(filePath, "\\\x00") || strings.IndexFunc(filePath, unicode.IsControl) >= 0 ||
		path.IsAbs(filePath) {
		return "", fmt.Errorf("sandbox: invalid project path")
	}
	clean := path.Clean(filePath)
	if clean != filePath || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("sandbox: invalid project path")
	}
	for _, part := range strings.Split(clean, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 ||
			strings.EqualFold(part, ".git") {
			return "", fmt.Errorf("sandbox: invalid project path")
		}
	}
	return clean, nil
}

// ProjectPathIn returns the absolute sandbox path for a validated project
// file identifier. The controlled helper receives only the relative path.
func ProjectPathIn(l Layout, filePath string) (string, error) {
	clean, err := CleanProjectRelativePathIn(l, filePath)
	if err != nil {
		return "", err
	}
	return path.Join(l.ProjectDir, clean), nil
}

// IsProjectPathIn reports whether a layout-relative or absolute path resolves
// into the controlled project working copy.
func IsProjectPathIn(l Layout, value string) bool {
	if l.ProjectDir == "" || strings.TrimSpace(value) == "" {
		return false
	}
	return IsUnder(ResolvePathIn(l, value), l.ProjectDir)
}

// IMWorkspaceRelative accepts one persistent name, including the legacy
// absolute project alias. Never clean traversal across the reserved zones.
func IMWorkspaceRelative(value string) (string, error) {
	return IMWorkspaceRelativeIn(value, false)
}

// LegacyProjectPrefix identifies names that collide with the unified layout.
// Git metadata is invalid under both layouts.
func LegacyProjectPrefix(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	switch strings.ToLower(first) {
	case "input", ".skills", "output", "project":
		return true
	}
	return false
}

// IMWorkspaceRelativeIn requires the physical project directory on legacy
// turns. Other workspace paths are temporary, even for a matching basename.
// Callers must still check reserved names against the pinned base.
func IMWorkspaceRelativeIn(value string, legacy bool) (string, error) {
	rel, alias := strings.CutPrefix(value, ProjectDir+"/")
	if legacy && !alias {
		return "", fmt.Errorf("sandbox: persistent files require /workspace/project/ in this session")
	}
	if !alias {
		rel = strings.TrimPrefix(value, Root+"/")
	}
	if LegacyProjectPrefix(rel) && (!alias || !legacy) {
		return "", fmt.Errorf("sandbox: reserved workspace path")
	}
	return CleanProjectRelativePathIn(Layout{ProjectDir: ProjectDir}, rel)
}
