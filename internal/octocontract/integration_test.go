package octocontract_test

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octocontract"
	"github.com/Tencent/WeKnora/internal/octointegration"
)

// Both existing APIs must accept contract values without conversions.
var (
	_ im.OctoOpenChannel               = octointegration.OpenChannel{}
	_ im.OctoOpenScope                 = octointegration.OpenScope{}
	_ im.OctoIntegrationPort           = (octocontract.OctoIntegrationPort)(nil)
	_ octocontract.OctoIntegrationPort = (im.OctoIntegrationPort)(nil)
	_ im.OctoEffectiveBinding          = octointegration.EffectiveBinding{}
	_ im.OctoTeamExpertRef             = octointegration.TeamExpertRef{}
	_ im.OctoExternalAccessTarget      = octointegration.ExternalAccessTarget{}
)

func TestContractDoesNotImportImplementations(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("contract files: %v, %v", files, err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, impl := range []string{"im", "application", "octointegration", "octobusiness", "container"} {
				if strings.HasPrefix(path+"/", "github.com/Tencent/WeKnora/internal/"+impl+"/") {
					t.Errorf("%s imports implementation %s", file, path)
				}
			}
		}
	}
}

func TestVerifiedOwnerRequiresMatchingBot(t *testing.T) {
	c := octocontract.OctoConnectionInfo{VerifiedIdentity: []byte(`{"bot_uid":"bot","owner_uid":"owner"}`)}
	if c.VerifiedOwnerUID("other") != "" || c.VerifiedOwnerUID("bot") != "owner" {
		t.Fatal("owner verification lost bot binding")
	}
}

func TestDistributionName(t *testing.T) {
	for raw, want := range map[string]string{
		"../..":          "document",
		"dir\\file?.pdf": "file_.pdf",
		"a/b\u202ec.txt": "b_c.txt",
	} {
		if got := octocontract.DistributionName(raw); got != want {
			t.Errorf("DistributionName(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestOctoOpenScopeClone(t *testing.T) {
	var original *octocontract.OctoOpenScope
	if original.Clone() != nil {
		t.Fatal("legacy scope became an opt-in")
	}
	original = &octocontract.OctoOpenScope{Revision: "r", KnowledgeIDs: []string{"kb"}, Channel: octocontract.OctoOpenChannel{EmployeeUIDs: []string{"u"}, ScopeIDs: []string{"s"}}}
	clone := original.Clone()
	clone.Channel.EmployeeUIDs[0], clone.Channel.ScopeIDs[0], clone.KnowledgeIDs[0] = "other", "other", "other"
	if clone.Revision != "r" || original.Channel.EmployeeUIDs[0] != "u" || original.Channel.ScopeIDs[0] != "s" || original.KnowledgeIDs[0] != "kb" {
		t.Fatal("open scope clone shared authority")
	}
}
