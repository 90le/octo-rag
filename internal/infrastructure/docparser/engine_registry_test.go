package docparser

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/infrastructure/docparser/anydoc"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
)

// Locally advertised parser formats must pass the shared import gate used by
// direct uploads, URL imports, workers and datasource connectors (#4598).
// Check metadata even when a converter is not linked into this test build.
func TestLocalParserFormatsPassImportValidation(t *testing.T) {
	for _, engine := range ListAllEngines(true, nil, nil) {
		t.Run(engine.Name, func(t *testing.T) {
			for _, ext := range engine.FileTypes {
				if !utils.IsSupportedImportExtension(ext) {
					t.Errorf("engine advertises %q but the shared import gate rejects it", ext)
				}
			}
		})
	}
}

func TestListAllEnginesBuiltinIncludesDocumentFormats(t *testing.T) {
	engines := ListAllEngines(true, nil, nil)
	for _, engine := range engines {
		if engine.Name != "builtin" {
			continue
		}
		if !engine.Available {
			t.Fatalf("builtin engine is unavailable: %s", engine.UnavailableReason)
		}

		fileTypes := make(map[string]bool, len(engine.FileTypes))
		for _, fileType := range engine.FileTypes {
			fileTypes[fileType] = true
		}
		for _, want := range []string{"html", "htm", "xmind", "ppt", "pptx", "wps", "et", "dps"} {
			if !fileTypes[want] {
				t.Errorf("builtin engine file types do not include %q: %v", want, engine.FileTypes)
			}
		}
		return
	}

	t.Fatal("builtin engine not found")
}

func TestDefaultParserEnginePrefersAnydocWhenLinked(t *testing.T) {
	cases := []string{"docm", "odp", "ods", "odt", "pptm", "rtf", "xlsm"}
	if anydoc.Available() {
		for _, ft := range cases {
			if got := types.DefaultParserEngine(ft); got != AnydocEngineName {
				t.Errorf("DefaultParserEngine(%s) = %q, want anydoc when the binding is linked", ft, got)
			}
		}
		for _, ft := range []string{"docx", "epub", "wps", "et"} {
			if got := types.DefaultParserEngine(ft); got != "" {
				t.Errorf("DefaultParserEngine(%s) = %q, want builtin default", ft, got)
			}
		}
		for _, ft := range []string{"ppt", "pptx", "dps"} {
			if got := types.DefaultParserEngine(ft); got != "markitdown" {
				t.Errorf("DefaultParserEngine(%s) = %q, want markitdown", ft, got)
			}
		}
		if got := types.DefaultParserEngine("csv"); got != "" {
			t.Errorf("DefaultParserEngine(csv) = %q, want empty so the Go simple reader stays default", got)
		}
		// anydoc claims pdf but cannot model one, so linking the binding must
		// not move PDFs off builtin. This branch is where that is observable.
		for _, ft := range []string{"pdf", ".PDF"} {
			if got := types.DefaultParserEngine(ft); got != "" {
				t.Errorf("DefaultParserEngine(%q) = %q, want empty so PDFs stay on builtin", ft, got)
			}
		}
		return
	}
	for _, ft := range []string{"pptx", "ppt", "dps"} {
		if got := types.DefaultParserEngine(ft); got != "markitdown" {
			t.Fatalf("DefaultParserEngine(%s) = %q, want markitdown when anydoc is unavailable", ft, got)
		}
	}
	for _, ft := range []string{"docx", "wps", "et"} {
		if got := types.DefaultParserEngine(ft); got != "" {
			t.Fatalf("DefaultParserEngine(%s) = %q, want empty when anydoc is unavailable", ft, got)
		}
	}
}

// The PDF exclusion only matters because anydoc still claims the type. If a
// future anydoc drops pdf, the exclusion becomes dead code and should go with
// it — this guard runs in every build, tagged or not.
func TestPreferAnydocSkipsPDF(t *testing.T) {
	if !anydoc.Supports("pdf", "") {
		t.Fatal("anydoc no longer claims pdf; drop the explicit exclusion in preferAnydocWhenAvailable")
	}
	for _, ft := range []string{"pdf", ".PDF", " Pdf "} {
		if got := preferAnydocWhenAvailable(ft); got != "" {
			t.Errorf("preferAnydocWhenAvailable(%q) = %q, want empty so PDFs stay on builtin", ft, got)
		}
	}
}

// Self-hosted MinerU parses xlsx natively since 3.1.0, so the engine must
// advertise it; the parser settings UI only offers an engine for a file type
// when the engine lists it (#4099). xls is deliberately not advertised: only
// the 4.x docs list it and the engine cannot detect the server version, so an
// older server would fail at parse time.
func TestMinerUEngineAdvertisesXlsxOnly(t *testing.T) {
	var found bool
	for _, engine := range ListAllEngines(true, nil, nil) {
		if engine.Name != MinerUEngineName {
			continue
		}
		found = true
		fileTypes := make(map[string]bool, len(engine.FileTypes))
		for _, fileType := range engine.FileTypes {
			fileTypes[fileType] = true
		}
		if !fileTypes["xlsx"] {
			t.Errorf("mineru engine file types do not include %q: %v", "xlsx", engine.FileTypes)
		}
		// Guard against re-adding xls without a way to detect the server version.
		if fileTypes["xls"] {
			t.Errorf("mineru engine must not advertise %q: %v", "xls", engine.FileTypes)
		}
		// Formats it already served must stay.
		for _, keep := range []string{"pdf", "docx", "pptx"} {
			if !fileTypes[keep] {
				t.Errorf("mineru engine dropped %q: %v", keep, engine.FileTypes)
			}
		}
	}
	if !found {
		t.Fatal("mineru engine not found")
	}
}

func TestEngineDiscoveryCompatibility(t *testing.T) {
	remote := []types.ParserEngineInfo{
		{Name: BuiltinEngineName, Description: "remote", FileTypes: []string{"one"}},
		{Name: BuiltinEngineName, Description: "duplicate", FileTypes: []string{"two"}},
		{Name: "future", Available: true, FileTypes: []string{"future"}},
		{Name: "future", Description: "duplicate"},
		{Name: ""},
		{Name: " future "},
	}
	local := ListAllEngines(true, nil, nil)
	merged := ListAllEngines(true, nil, remote)
	if len(merged) != len(local)+1 || merged[len(local)].Name != "future" {
		t.Fatalf("duplicate or missing remote extension: %v", merged)
	}
	for i, item := range local {
		if merged[i].Name != item.Name {
			t.Fatalf("registration order changed: %v", merged)
		}
		if item.Name == BuiltinEngineName {
			got := merged[i]
			if got.Description != "remote" || !got.Available || len(got.FileTypes) != 1 || got.FileTypes[0] != "one" {
				t.Fatalf("local availability or remote metadata lost: %v", got)
			}
			got.FileTypes[0] = "mutated"
		}
	}
	merged[len(local)].FileTypes[0] = "mutated"
	if remote[0].FileTypes[0] != "one" || remote[2].FileTypes[0] != "future" {
		t.Fatal("discovery mutated shared RPC metadata")
	}
	offline := ListAllEngines(false, nil, remote)
	if len(offline) != len(local) {
		t.Fatal("retained disconnected remote-only engines")
	}
	for _, item := range offline {
		if item.Name == BuiltinEngineName && (item.Available || item.Description == "remote") {
			t.Fatalf("stale connected state: %v", item)
		}
	}
	// Older readers omit optional descriptions and file-type lists.
	older := ListAllEngines(true, nil, []types.ParserEngineInfo{{Name: BuiltinEngineName}})
	for i, item := range local {
		if item.Name == BuiltinEngineName && (older[i].Description != item.Description || len(older[i].FileTypes) != len(item.FileTypes)) {
			t.Fatalf("old discovery response erased local capabilities: %v", older[i])
		}
	}
}
