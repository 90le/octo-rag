// Package bundledskills exposes only reviewed, public skill files. Channel
// instructions and development skills are never workspace catalog sources.
package bundledskills

import (
	"embed"
	"io/fs"
	"path"
)

//go:embed minglue-ppt/SKILL.md minglue-ppt/octo-runtime.json
//go:embed minglue-ppt/scripts/build.mjs minglue-ppt/scripts/octo.mjs minglue-ppt/scripts/player.mjs
//go:embed executive-pptx/SKILL.md executive-pptx/octo-runtime.json executive-pptx/assets/lucide-icons.json
//go:embed executive-pptx/scripts/build.mjs executive-pptx/scripts/consulting_charts.py
//go:embed executive-pptx/scripts/html2pptx_pro.mjs executive-pptx/scripts/render_pptx_qa.py
//go:embed _shared/minglue-kit/assets _shared/minglue-kit/scripts
var catalog embed.FS

var allowedBuiltinSkills = map[string]struct{}{
	"minglue-ppt":    {},
	"executive-pptx": {},
}

// Names returns the supported built-in skill names in deterministic order.
func Names() []string {
	return []string{"minglue-ppt", "executive-pptx"}
}

// Files returns a fresh skill-root tree from the sealed application bundle.
// Never turn a user-supplied name into a host filesystem path.
func Files(name string) (map[string][]byte, error) {
	if _, ok := allowedBuiltinSkills[name]; !ok {
		return nil, fs.ErrNotExist
	}
	out := make(map[string][]byte)
	if err := copySubtree(out, name, ""); err != nil {
		return nil, err
	}
	if err := copySubtree(out, "_shared/minglue-kit", "shared"); err != nil {
		return nil, err
	}
	return out, nil
}

func copySubtree(dst map[string][]byte, srcDir, dstPrefix string) error {
	root, err := fs.Sub(catalog, srcDir)
	if err != nil {
		return err
	}
	return fs.WalkDir(root, ".", func(rel string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(root, rel)
		if err != nil {
			return err
		}
		target := rel
		if dstPrefix != "" {
			target = path.Join(dstPrefix, rel)
		}
		dst[target] = data
		return nil
	})
}
