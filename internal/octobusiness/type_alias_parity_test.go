package octobusiness

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRootTypeAliasesExactIdentity(t *testing.T) {
	pairs := []struct {
		name string
		root reflect.Type
		sub  reflect.Type
	}{
		{"Attachment", reflect.TypeOf((*Attachment)(nil)), reflect.TypeOf((*shared.Attachment)(nil))},
		{"BotDMCandidate", reflect.TypeOf((*BotDMCandidate)(nil)), reflect.TypeOf((*shared.BotDMCandidate)(nil))},
		{"BotDeliveryGroup", reflect.TypeOf((*BotDeliveryGroup)(nil)), reflect.TypeOf((*shared.BotDeliveryGroup)(nil))},
		{"BotDeliveryTargetsResponse", reflect.TypeOf((*BotDeliveryTargetsResponse)(nil)), reflect.TypeOf((*shared.BotDeliveryTargetsResponse)(nil))},
		{"BotFriendVerifyResult", reflect.TypeOf((*BotFriendVerifyResult)(nil)), reflect.TypeOf((*shared.BotFriendVerifyResult)(nil))},
		{"Configuration", reflect.TypeOf((*Configuration)(nil)), reflect.TypeOf((*shared.Configuration)(nil))},
		{"Contact", reflect.TypeOf((*Contact)(nil)), reflect.TypeOf((*shared.Contact)(nil))},
		{"DeliveryTarget", reflect.TypeOf((*DeliveryTarget)(nil)), reflect.TypeOf((*shared.DeliveryTarget)(nil))},
		{"Issue", reflect.TypeOf((*Issue)(nil)), reflect.TypeOf((*shared.Issue)(nil))},
		{"IssueEvent", reflect.TypeOf((*IssueEvent)(nil)), reflect.TypeOf((*shared.IssueEvent)(nil))},
		{"IssueFilter", reflect.TypeOf((*IssueFilter)(nil)), reflect.TypeOf((*shared.IssueFilter)(nil))},
		{"IssueInput", reflect.TypeOf((*IssueInput)(nil)), reflect.TypeOf((*shared.IssueInput)(nil))},
		{"IssuePage", reflect.TypeOf((*IssuePage)(nil)), reflect.TypeOf((*shared.IssuePage)(nil))},
		{"IssueUpdate", reflect.TypeOf((*IssueUpdate)(nil)), reflect.TypeOf((*shared.IssueUpdate)(nil))},
		{"KnowledgeTarget", reflect.TypeOf((*KnowledgeTarget)(nil)), reflect.TypeOf((*shared.KnowledgeTarget)(nil))},
		{"ManagedDocument", reflect.TypeOf((*ManagedDocument)(nil)), reflect.TypeOf((*shared.ManagedDocument)(nil))},
		{"ManagedDocumentPage", reflect.TypeOf((*ManagedDocumentPage)(nil)), reflect.TypeOf((*shared.ManagedDocumentPage)(nil))},
		{"ManagedDocumentQuery", reflect.TypeOf((*ManagedDocumentQuery)(nil)), reflect.TypeOf((*shared.ManagedDocumentQuery)(nil))},
		{"ManagementExecutor", reflect.TypeOf((*ManagementExecutor)(nil)), reflect.TypeOf((*shared.ManagementExecutor)(nil))},
		{"ManagementInput", reflect.TypeOf((*ManagementInput)(nil)), reflect.TypeOf((*shared.ManagementInput)(nil))},
		{"ManualReplyTarget", reflect.TypeOf((*ManualReplyTarget)(nil)), reflect.TypeOf((*shared.ManualReplyTarget)(nil))},
		{"Principal", reflect.TypeOf((*Principal)(nil)), reflect.TypeOf((*shared.Principal)(nil))},
		{"Proposal", reflect.TypeOf((*Proposal)(nil)), reflect.TypeOf((*shared.Proposal)(nil))},
		{"QualitySource", reflect.TypeOf((*QualitySource)(nil)), reflect.TypeOf((*shared.QualitySource)(nil))},
		{"QualityTurn", reflect.TypeOf((*QualityTurn)(nil)), reflect.TypeOf((*shared.QualityTurn)(nil))},
		{"Report", reflect.TypeOf((*Report)(nil)), reflect.TypeOf((*shared.Report)(nil))},
		{"ReportArtifact", reflect.TypeOf((*ReportArtifact)(nil)), reflect.TypeOf((*shared.ReportArtifact)(nil))},
		{"ReportRun", reflect.TypeOf((*ReportRun)(nil)), reflect.TypeOf((*shared.ReportRun)(nil))},
		{"ReportRunDelivery", reflect.TypeOf((*ReportRunDelivery)(nil)), reflect.TypeOf((*shared.ReportRunDelivery)(nil))},
		{"ReportRunViewV3", reflect.TypeOf((*ReportRunViewV3)(nil)), reflect.TypeOf((*shared.ReportRunViewV3)(nil))},
		{"ReportSchedule", reflect.TypeOf((*ReportSchedule)(nil)), reflect.TypeOf((*shared.ReportSchedule)(nil))},
		{"ReportSink", reflect.TypeOf((*ReportSink)(nil)), reflect.TypeOf((*shared.ReportSink)(nil))},
		{"RetrievalTrace", reflect.TypeOf((*RetrievalTrace)(nil)), reflect.TypeOf((*shared.RetrievalTrace)(nil))},
		{"SessionArtifact", reflect.TypeOf((*SessionArtifact)(nil)), reflect.TypeOf((*shared.SessionArtifact)(nil))},
		{"SessionArtifactResult", reflect.TypeOf((*SessionArtifactResult)(nil)), reflect.TypeOf((*shared.SessionArtifactResult)(nil))},
		{"SourceCitation", reflect.TypeOf((*SourceCitation)(nil)), reflect.TypeOf((*shared.SourceCitation)(nil))},
		{"SourceEvidenceCheck", reflect.TypeOf((*SourceEvidenceCheck)(nil)), reflect.TypeOf((*shared.SourceEvidenceCheck)(nil))},
		{"TurnCarrier", reflect.TypeOf((*TurnCarrier)(nil)), reflect.TypeOf((*shared.TurnCarrier)(nil))},
	}
	for _, tc := range pairs {
		require.Equal(t, tc.sub, tc.root, "type %s must be a Go type alias (=), not a defined type", tc.name)
	}
	require.ErrorIs(t, ErrDenied, shared.ErrDenied)
	require.ErrorIs(t, ErrInvalid, shared.ErrInvalid)
	require.ErrorIs(t, ErrConflict, shared.ErrConflict)
	require.ErrorIs(t, ErrClarify, shared.ErrClarify)
}

func TestSubpackagesAreAcyclicAndIsolated(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok)
	rootDir := filepath.Dir(thisFile)
	const octoPrefix = "github.com/Tencent/WeKnora/internal/octobusiness"
	const sharedPkg = octoPrefix + "/shared"

	fset := token.NewFileSet()
	seenSubpackages := map[string]bool{}
	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(rootDir, path)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		if dir == "." {
			return nil
		}
		seenSubpackages[dir] = true
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			if dir == "shared" {
				require.False(t, importPath == octoPrefix || strings.HasPrefix(importPath, octoPrefix+"/"),
					"shared/%s must not import %s", d.Name(), importPath)
			} else if importPath == octoPrefix || strings.HasPrefix(importPath, octoPrefix+"/") {
				require.Equal(t, sharedPkg, importPath,
					"subpackage %s (%s) must only import shared inside internal/octobusiness, got %s",
					dir, d.Name(), importPath)
			}
		}
		return nil
	})
	require.NoError(t, err)
	for _, expected := range []string{"shared", "issues", "quality", "reports", "delivery"} {
		require.True(t, seenSubpackages[expected], "expected subpackage %q to exist", expected)
	}
}

func TestWithPrincipalSyncsDialogueTurnHook(t *testing.T) {
	imCtx := WithPrincipal(t.Context(), Principal{TenantID: 1, ChannelID: "ch-1", UserID: "u-1", Console: false})
	require.True(t, types.HasOctoDialogueTurn(imCtx))

	consoleCtx := WithPrincipal(t.Context(), Principal{TenantID: 1, ChannelID: "console", UserID: "admin", Console: true})
	require.False(t, types.HasOctoDialogueTurn(consoleCtx))
}
