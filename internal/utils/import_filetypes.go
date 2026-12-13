package utils

import (
	"sort"
	"strings"
)

// supportedImportFileExtensions is the single source of truth for extensions
// accepted by every knowledge import path: direct upload, file-URL download,
// the worker's post-download re-check and data source connectors. Keeping one
// set avoids the drift that let direct upload accept xlsx while URL import
// rejected it (#2447). Locally registered parser formats are checked against
// this set by docparser's contract test to prevent advertised-but-rejected
// formats (#4598).
var supportedImportFileExtensions = map[string]struct{}{
	"pdf": {}, "txt": {}, "docx": {}, "doc": {}, "wps": {}, "epub": {},
	"html": {}, "htm": {}, "mhtml": {}, "md": {}, "markdown": {},
	// The fork accepted MDX from the start; GitHub's own file list offers it
	// and the markdown parser reads it.
	"mdx":   {},
	"xmind": {},
	"png":   {}, "jpg": {}, "jpeg": {}, "gif": {},
	"bmp": {}, "tiff": {}, "webp": {},
	"csv": {}, "xlsx": {}, "xls": {}, "et": {}, "pptx": {}, "ppt": {}, "dps": {}, "json": {},
	// These formats require the optional anydoc parser. Availability is checked
	// separately from the import allowlist by the parser engine registry.
	"docm": {}, "odp": {}, "ods": {}, "odt": {}, "pptm": {}, "rtf": {}, "xlsm": {},
	"mp3": {}, "wav": {}, "m4a": {}, "flac": {}, "ogg": {},
}

// NormalizeImportExtension lowercases an extension and strips surrounding
// whitespace and one leading dot, so callers can pass "xlsx", ".XLSX" or a
// raw user-supplied file_type.
func NormalizeImportExtension(ext string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
}

// IsSupportedImportExtension reports whether a bare extension can be imported.
func IsSupportedImportExtension(ext string) bool {
	ext = NormalizeImportExtension(ext)
	if ext == "" {
		return false
	}
	_, ok := supportedImportFileExtensions[ext]
	return ok
}

// SupportedImportExtensions returns a sorted copy of the supported extensions.
func SupportedImportExtensions() []string {
	out := make([]string, 0, len(supportedImportFileExtensions))
	for ext := range supportedImportFileExtensions {
		out = append(out, ext)
	}
	sort.Strings(out)
	return out
}

// AgentFileTypeGroup returns the file extensions selected by one agent filter.
// Search and chat must agree. This is NOT a parser mapping: WPS spreadsheets
// are importable documents, but .et must not enter XLS/XLSX table analysis.
func AgentFileTypeGroup(ext string) []string {
	ext = NormalizeImportExtension(ext)
	switch ext {
	case "doc", "docx", "wps":
		return []string{"doc", "docx", "wps"}
	case "xls", "xlsx":
		return []string{"xls", "xlsx"}
	case "jpg", "jpeg", "png":
		return []string{"jpg", "jpeg", "png"}
	default:
		return []string{ext}
	}
}
