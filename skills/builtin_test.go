package bundledskills

import (
	"io/fs"
	"strings"
	"testing"
)

func TestBuiltinFilesEmbedDualPPTSkillsWithSharedKit(t *testing.T) {
	wantNames := []string{"minglue-ppt", "executive-pptx"}
	gotNames := Names()
	if len(gotNames) != len(wantNames) {
		t.Fatalf("Names() = %v, want %v", gotNames, wantNames)
	}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Fatalf("Names()[%d] = %q, want %q", i, gotNames[i], wantNames[i])
		}
	}

	requiredPerSkill := map[string][]string{
		"minglue-ppt": {
			"SKILL.md",
			"octo-runtime.json",
			"scripts/build.mjs",
			"scripts/octo.mjs",
			"scripts/player.mjs",
		},
		"executive-pptx": {
			"SKILL.md",
			"octo-runtime.json",
			"assets/lucide-icons.json",
			"scripts/build.mjs",
			"scripts/consulting_charts.py",
			"scripts/html2pptx_pro.mjs",
			"scripts/render_pptx_qa.py",
		},
	}
	requiredShared := []string{
		"shared/scripts/index.mjs",
		"shared/scripts/schema.mjs",
		"shared/scripts/charts-svg.mjs",
		"shared/scripts/layouts.mjs",
		"shared/scripts/qa-core.mjs",
		"shared/scripts/logic-lint.mjs",
		"shared/assets/checksums.json",
		"shared/assets/lucide-icons.json",
		"shared/assets/brands/minglue/brand.json",
		"shared/assets/brands/minglue/tokens.json",
		"shared/assets/brands/minglue/decorations/cover-light-bg.png",
		"shared/assets/brands/minglue/decorations/cover-light-outline.svg",
		"shared/assets/brands/minglue/attribution/yewen-horizontal.svg",
		"shared/assets/brands/minglue/attribution/yewen-horizontal-dark.svg",
		"shared/assets/brands/minglue/icons/ai-chip.svg",
	}

	for _, name := range wantNames {
		files, err := Files(name)
		if err != nil {
			t.Fatalf("Files(%q) error: %v", name, err)
		}
		var totalBytes int
		for rel, data := range files {
			totalBytes += len(data)
			if strings.Contains(rel, "tests/") || strings.HasSuffix(rel, "DESIGN_SPEC.md") {
				t.Errorf("Files(%q) unexpectedly embedded non-runtime file %q", name, rel)
			}
		}
		// Keep embedded footprint lean (< 1 MiB uncompressed per materialized bundle).
		if totalBytes == 0 || totalBytes > 1<<20 {
			t.Errorf("Files(%q) totalBytes = %d, want (0, 1MiB]", name, totalBytes)
		}
		for _, rel := range append(requiredPerSkill[name], requiredShared...) {
			if len(files[rel]) == 0 {
				t.Errorf("Files(%q) missing or empty %q", name, rel)
			}
		}
	}

	for _, bad := range []string{"", "../minglue-ppt", "_shared", "octo-release", "unknown"} {
		if _, err := Files(bad); err != fs.ErrNotExist {
			t.Errorf("Files(%q) err = %v, want fs.ErrNotExist", bad, err)
		}
	}
}
