package skills

import (
	"archive/zip"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillarchive"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	cachedBundleCount = 4
	maxBundleEntries  = skillarchive.MaxFiles
)

// TenantSkillSource exposes the skills an administrator installed into one
// sandbox config's snapshot image.
//
// The three disclosure levels come from different places on purpose: name,
// description and the SKILL.md body are columns on the row, so the request
// path never waits on object storage to tell the model what a skill is, while
// individual resource files come from the uploaded archive. Execution uses
// neither - the files are already in the image.
type TenantSkillSource struct {
	// root is the absolute directory that holds installed skill dirs
	// (image root on remote sandboxes, ~/.weknora/skills on Lite).
	root string

	byName map[string]*types.TenantSkillEntity
	// order preserves the repository's ordering so the system prompt is stable
	// between turns.
	order []string

	// loadBundle fetches the skill zip. It may be nil when the deployment
	// cannot serve bundles, in which case only the levels backed by the row
	// are available. Callers that leave install.BundleRef empty should resolve
	// the catalog object here.
	loadBundle func(row *types.TenantSkillEntity) ([]byte, error)

	// Indexed compressed archives live for this run only. A cache hit does
	// not replace authorization on file access or staging batches.
	cache *skillarchive.Cache
}

// NewTenantSkillSource builds a source over the rows of one sandbox config.
// Callers pass every row; the source itself decides which are usable.
func NewTenantSkillSource(
	rows []*types.TenantSkillEntity, loadBundle func(row *types.TenantSkillEntity) ([]byte, error),
) *TenantSkillSource {
	return NewTenantSkillSourceAt(sandbox.SkillsImageRoot, rows, loadBundle)
}

// NewTenantSkillSourceAt serves skills installed under root: the image root
// on remote sandboxes, ~/.weknora/skills on Lite.
func NewTenantSkillSourceAt(
	root string, rows []*types.TenantSkillEntity, loadBundle func(row *types.TenantSkillEntity) ([]byte, error),
) *TenantSkillSource {
	src := &TenantSkillSource{
		root:       root,
		byName:     make(map[string]*types.TenantSkillEntity, len(rows)),
		loadBundle: loadBundle,
		cache:      skillarchive.NewCache(cachedBundleCount, skillarchive.CacheBytes, skillBundleFileIndex),
	}
	for _, row := range rows {
		if !usableSkillRow(row) {
			continue
		}
		if _, exists := src.byName[row.Name]; exists {
			continue
		}
		src.byName[row.Name] = row
		src.order = append(src.order, row.Name)
	}
	return src
}

func (s *TenantSkillSource) skillDir(name string) (string, error) {
	return sandbox.SkillDirUnder(s.root, name)
}

// usableSkillRow is the one place "the agent can actually run this" is decided
// for a single row. A row that is still installing, failed, or was disabled by
// an administrator is invisible: telling the model about a skill it cannot
// invoke costs it turns and gains nothing.
//
// The name guard is not defensive: every path this source hands out is
// skillDir(row.Name), which joins the name under the skills root. A name
// that is not a single path segment yields a path outside the skill, or outside
// the root entirely, and those paths reach the model in discovery metadata and
// in SkillFile.Path even though execution would refuse them. Filtering the row
// out here is what keeps them from ever being spoken. sandbox.IsValidSkillName
// is the same rule SkillDirUnder enforces, so this cannot disagree with it.
func usableSkillRow(row *types.TenantSkillEntity) bool {
	return row != nil &&
		row.Enabled &&
		row.Status == types.SkillStatusReady &&
		sandbox.IsValidSkillName(row.Name)
}

// DiscoverSkills returns Level 1 metadata for every usable skill.
func (s *TenantSkillSource) DiscoverSkills() ([]*SkillMetadata, error) {
	metadata := make([]*SkillMetadata, 0, len(s.order))
	for _, name := range s.order {
		row := s.byName[name]
		basePath, err := s.skillDir(row.Name)
		if err != nil {
			return nil, err
		}
		metadata = append(metadata, &SkillMetadata{
			Name:        row.Name,
			Description: row.Description,
			BasePath:    basePath,
		})
	}
	return metadata, nil
}

// LoadSkillInstructions returns Level 2 from the row.
func (s *TenantSkillSource) LoadSkillInstructions(name string) (*Skill, error) {
	row, err := s.row(name)
	if err != nil {
		return nil, err
	}
	basePath, err := s.skillDir(row.Name)
	if err != nil {
		return nil, err
	}
	return &Skill{
		Name:         row.Name,
		Description:  row.Description,
		BasePath:     basePath,
		FilePath:     path.Join(basePath, SkillFileName),
		Instructions: row.Instructions,
		Loaded:       true,
	}, nil
}

// LoadSkillFile returns one Level 3 resource out of the uploaded archive.
//
// The archive is read rather than the image: reading a file out of the image
// would need a sandbox, and read_file must work whether or not this turn has
// already booted one.
func (s *TenantSkillSource) LoadSkillFile(name, relativePath string) (*SkillFile, error) {
	row, err := s.row(name)
	if err != nil {
		return nil, err
	}
	clean, err := safeSkillRelPath(relativePath)
	if err != nil {
		return nil, err
	}
	index, err := s.bundleIndex(row)
	if err != nil {
		return nil, err
	}
	content, err := index.Read(clean)
	if errors.Is(err, skillarchive.ErrMissing) {
		return nil, fmt.Errorf("file not found in skill %s: %s", name, relativePath)
	}
	if err != nil {
		return nil, err
	}
	basePath, err := s.skillDir(row.Name)
	if err != nil {
		return nil, err
	}
	return &SkillFile{
		Name: relativePath,
		// The path the model sees is the in-image one, because that is where
		// it can act on the file.
		Path:     path.Join(basePath, clean),
		Content:  string(content),
		IsScript: IsScript(clean),
	}, nil
}

// StagingIndex exposes a version-bound archive for guarded execution.
func (s *TenantSkillSource) StagingIndex(name string) (*skillarchive.Index, error) {
	row, err := s.row(name)
	if err != nil {
		return nil, err
	}
	return s.bundleIndex(row)
}

// ListSkillFiles lists the archive contents of one skill, sorted so repeated
// calls within a turn do not look like different answers.
func (s *TenantSkillSource) ListSkillFiles(name string) ([]string, error) {
	row, err := s.row(name)
	if err != nil {
		return nil, err
	}
	index, err := s.bundleIndex(row)
	if err != nil {
		return nil, err
	}
	return index.Names(), nil
}

// GetSkillBasePath returns the skill's directory inside the image.
func (s *TenantSkillSource) GetSkillBasePath(name string) (string, error) {
	row, err := s.row(name)
	if err != nil {
		return "", err
	}
	return s.skillDir(row.Name)
}

// RemoteScriptPath returns the absolute in-image path of one script. It is
// keyed on the skill name, which is also the directory the installer wrote.
//
// It deliberately does not consult the archive. The image is what executes,
// and a skill whose archive failed to store - the install logs a warning and
// carries on - is still installed and runnable.
func (s *TenantSkillSource) RemoteScriptPath(name, relativePath string) (string, error) {
	row, err := s.row(name)
	if err != nil {
		return "", err
	}
	clean, err := safeSkillRelPath(relativePath)
	if err != nil {
		return "", err
	}
	basePath, err := s.skillDir(row.Name)
	if err != nil {
		return "", err
	}
	return path.Join(basePath, clean), nil
}

func (s *TenantSkillSource) row(name string) (*types.TenantSkillEntity, error) {
	if row, ok := s.byName[name]; ok {
		return row, nil
	}
	return nil, fmt.Errorf("skill not found: %s", name)
}

// safeSkillRelPath normalises a caller-supplied relative path and refuses
// anything that leaves the skill directory.
func safeSkillRelPath(relativePath string) (string, error) {
	trimmed := strings.TrimSpace(relativePath)
	if trimmed == "" {
		return "", fmt.Errorf("skill file path is required")
	}
	if path.IsAbs(trimmed) {
		return "", fmt.Errorf("invalid skill file path: %s", relativePath)
	}
	clean := path.Clean(trimmed)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid skill file path: %s", relativePath)
	}
	return clean, nil
}

func (s *TenantSkillSource) bundleIndex(row *types.TenantSkillEntity) (*skillarchive.Index, error) {
	if s.loadBundle == nil {
		return nil, fmt.Errorf("skill bundles are not available in this deployment")
	}
	key := skillarchive.Key(row.TenantID, row.BundleSHA256, row.BundleRef, row.CatalogID, row.ID)
	archive, err := s.cache.Load(key, func() ([]byte, error) {
		raw, err := s.loadBundle(row)
		if err != nil {
			return nil, fmt.Errorf("download bundle of skill %s: %w", row.Name, err)
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("skill %s has no stored bundle; its files cannot be read", row.Name)
		}
		return raw, nil
	})
	if err != nil {
		return nil, err
	}
	return archive.Index()
}

// skillBundleFileIndex counts only files under the selected skill root.
// Legacy repository archives can also have unrelated directories and files.
func skillBundleFileIndex(reader *zip.Reader) (map[string]*zip.File, error) {
	if len(reader.File) > skillarchive.MaxZipEntries {
		return nil, fmt.Errorf("archive holds more than %d entries", skillarchive.MaxZipEntries)
	}

	raw := make(map[string]*zip.File, len(reader.File))
	for _, entry := range reader.File {
		info := entry.FileInfo()
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		name := path.Clean(entry.Name)
		if name == "." || path.IsAbs(name) ||
			name == ".." || strings.HasPrefix(name, "../") {
			return nil, fmt.Errorf("entry %q escapes the archive root", entry.Name)
		}
		raw[name] = entry
	}
	prefix, err := skillZipRootPrefix(raw)
	if err != nil {
		return nil, err
	}
	out := raw
	if prefix != "" {
		out = make(map[string]*zip.File, len(raw))
		for name, entry := range raw {
			if !strings.HasPrefix(name, prefix+"/") {
				continue
			}
			out[strings.TrimPrefix(name, prefix+"/")] = entry
		}
		if _, ok := out[SkillFileName]; !ok {
			return nil, fmt.Errorf("%s is missing from the archive", SkillFileName)
		}
	}
	if len(out) > maxBundleEntries {
		return nil, fmt.Errorf("archive holds more than %d files", maxBundleEntries)
	}
	return out, nil
}

func skillZipRootPrefix(raw map[string]*zip.File) (string, error) {
	if _, ok := raw[SkillFileName]; ok {
		return "", nil
	}
	prefix := ""
	for name := range raw {
		if path.Base(name) != SkillFileName {
			continue
		}
		dir := path.Dir(name)
		if dir == "." || strings.Contains(dir, "/") {
			continue
		}
		if prefix != "" && prefix != dir {
			return "", fmt.Errorf("archive holds more than one skill")
		}
		prefix = dir
	}
	if prefix == "" {
		return "", fmt.Errorf("%s is missing from the archive", SkillFileName)
	}
	return prefix, nil
}
