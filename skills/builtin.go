// Package bundledskills exposes only reviewed, public skill files. Channel
// instructions and development skills are never workspace catalog sources.
package bundledskills

import (
	"embed"
	"io/fs"
)

//go:embed executive-pptx/SKILL.md executive-pptx/assets/lucide-icons.json
//go:embed executive-pptx/scripts/consulting_charts.py executive-pptx/scripts/html2pptx_pro.mjs
//go:embed executive-pptx/scripts/render_pptx_qa.py
var catalog embed.FS

// Files returns a fresh skill-root tree from the sealed application bundle.
// Never turn a user-supplied name into a host filesystem path.
func Files(name string) (map[string][]byte, error) {
	if name != "executive-pptx" {
		return nil, fs.ErrNotExist
	}
	root, err := fs.Sub(catalog, name)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte)
	err = fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		out[path] = data
		return nil
	})
	return out, err
}
