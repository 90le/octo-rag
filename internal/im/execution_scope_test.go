package im

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type scopeTestAdapter struct {
	Adapter
	scope *ExecutionScope
	err   error
}

func TestGeneratedFileDefaultPreservesExistingScopeSerialization(t *testing.T) {
	scope := &ExecutionScope{AccountID: "account", ScopeID: "scope", KnowledgeBaseIDs: []string{"kb"}, Revision: "r"}
	raw, err := json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ReadIssueKnowledgeBaseIDs":null,"AccountID":"account","ScopeID":"scope",` +
		`"ManageKnowledgeBaseIDs":null,"ReadIssueScopeIDs":null,"CanManageScope":false,` +
		`"AllowKnowledgeCreation":false,"AllowPublicWeb":false,"KnowledgeBaseIDs":["kb"],"Revision":"r"}`
	if string(raw) != want {
		t.Fatalf("disabled capability changed existing session scope: %s", raw)
	}
	fingerprint := ExecutionScopeFingerprint(scope)
	scope.AllowGeneratedFiles = true
	if fingerprint == ExecutionScopeFingerprint(scope) {
		t.Fatal("changing generated-file permission did not invalidate the session scope")
	}
}

type syntheticScopedKB struct {
	interfaces.KnowledgeBaseService
	searched []string
}

func (s *syntheticScopedKB) GetKnowledgeBasesByIDsOnly(
	_ context.Context, ids []string,
) ([]*types.KnowledgeBase, error) {
	kb := &types.KnowledgeBase{ID: ids[0]}
	kb.IndexingStrategy.KeywordEnabled = true
	return []*types.KnowledgeBase{kb}, nil
}

func (s *syntheticScopedKB) ResolveEmbeddingModelKeys(
	context.Context, []*types.KnowledgeBase,
) map[string]string {
	return nil
}

func (s *syntheticScopedKB) HybridSearch(
	_ context.Context, _ string, params types.SearchParams,
) ([]*types.SearchResult, error) {
	s.searched = append([]string(nil), params.KnowledgeBaseIDs...)
	return []*types.SearchResult{{
		ID: "synthetic-chunk", KnowledgeID: "synthetic-document", KnowledgeBaseID: "allowed",
		Content: "SYNTHETIC_IM_SEARCH_MARKER", KnowledgeTitle: "synthetic", Score: 0.9,
	}}, nil
}

func TestScopedKnowledgeSearchReturnsSyntheticCitation(t *testing.T) {
	requested := &types.CustomAgent{Config: types.CustomAgentConfig{
		AllowedTools: []string{tools.ToolSearchKnowledge},
	}}
	scoped, err := scopeAgent(requested, &ExecutionScope{KnowledgeBaseIDs: []string{"allowed"}, Revision: "r"})
	if err != nil || !reflect.DeepEqual(scoped.Config.AllowedTools, []string{tools.ToolSearchKnowledge}) {
		t.Fatalf("scoped search tool not enabled: %+v %v", scoped, err)
	}
	kb := &syntheticScopedKB{}
	targets := types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "allowed"}}
	search := tools.NewSearchKnowledgeTool(kb, nil, nil, targets, nil, nil)
	result, err := search.Execute(context.Background(), json.RawMessage(`{"query":"marker","mode":"keyword"}`))
	if err != nil || result == nil || !result.Success {
		t.Fatalf("synthetic scoped search failed: %+v %v", result, err)
	}
	rows, ok := result.Data["results"].([]map[string]interface{})
	if !ok || len(rows) != 1 || rows[0]["knowledge_base_id"] != "allowed" ||
		rows[0]["knowledge_id"] != "synthetic-document" || rows[0]["chunk_id"] != "synthetic-chunk" {
		t.Fatalf("synthetic citation is missing: %+v", result.Data)
	}
	if !reflect.DeepEqual(kb.searched, []string{"allowed"}) {
		t.Fatalf("search scope changed: %v", kb.searched)
	}
}

func TestScopedKnowledgeToolRejectsUnauthorizedKB(t *testing.T) {
	requested := &types.CustomAgent{Config: types.CustomAgentConfig{AllowedTools: []string{tools.ToolSearchKnowledge}}}
	scoped, err := scopeAgent(requested, &ExecutionScope{KnowledgeBaseIDs: []string{"allowed"}, Revision: "r"})
	if err != nil || !reflect.DeepEqual(
		tools.EffectiveAllowedTools(scoped.Config.AllowedTools), []string{tools.ToolSearchKnowledge},
	) {
		t.Fatalf("scoped search tool not enabled: %+v %v", scoped, err)
	}
	search := tools.NewSearchKnowledgeTool(nil, nil, nil, types.SearchTargets{{KnowledgeBaseID: "allowed"}}, nil, nil)
	result, err := search.Execute(
		context.Background(), json.RawMessage(`{"query":"test","knowledge_base_ids":["forbidden"]}`),
	)
	if err == nil || result == nil || result.Success {
		t.Fatal("search accepted an out-of-scope knowledge base")
	}
}

func (a *scopeTestAdapter) AuthorizeExecution(context.Context, *IMChannel, *IncomingMessage) (*ExecutionScope, error) {
	return a.scope, a.err
}

func TestOctoExecutionRequiresExplicitScope(t *testing.T) {
	channel := &IMChannel{Platform: "octo"}
	if _, err := authorizeExecution(context.Background(), nil, channel, nil); err == nil {
		t.Fatal("missing authorizer accepted")
	}
	for _, scope := range []*ExecutionScope{nil, {Revision: "1"}, {KnowledgeBaseIDs: []string{"kb"}}, {KnowledgeBaseIDs: []string{""}, Revision: "1"}} {
		if _, err := authorizeExecution(context.Background(), &scopeTestAdapter{scope: scope}, channel, nil); err == nil {
			t.Fatal("empty/widening scope accepted")
		}
	}
	a := &scopeTestAdapter{scope: &ExecutionScope{KnowledgeBaseIDs: []string{"b", "a", "a"}, Revision: "r1"}}
	got, err := authorizeExecution(context.Background(), a, channel, nil)
	if err != nil || len(got.KnowledgeBaseIDs) != 2 || got.KnowledgeBaseIDs[0] != "a" {
		t.Fatal("scope normalization failed")
	}
	a.scope.KnowledgeBaseIDs[0] = "changed"
	if got.KnowledgeBaseIDs[0] != "a" {
		t.Fatal("shared slice exposed")
	}
	other := *got
	other.Revision = "r2"
	if scopeFingerprint(got) == scopeFingerprint(&other) {
		t.Fatal("revision not bound")
	}
	other = *got
	other.AllowPublicWeb = true
	if scopeFingerprint(got) == scopeFingerprint(&other) {
		t.Fatal("public web permission not bound to scope fingerprint")
	}
}

func TestScopedAgentCannotFallBackToAllKnowledge(t *testing.T) {
	original := &types.CustomAgent{Config: types.CustomAgentConfig{KBSelectionMode: "all", KnowledgeBases: []string{"private"}, MCPSelectionMode: "all", SandboxConfigID: "sandbox", SkillsSelectionMode: "all", WebSearchEnabled: true}}
	copy, err := scopeAgent(original, &ExecutionScope{KnowledgeBaseIDs: []string{"public"}, Revision: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if copy.Config.KBSelectionMode != "selected" || len(copy.Config.KnowledgeBases) != 1 || copy.Config.KnowledgeBases[0] != "public" {
		t.Fatal("scope not applied")
	}
	if copy.Config.MCPSelectionMode != "none" || copy.Config.SandboxConfigID != "" || copy.Config.WebSearchEnabled {
		t.Fatal("unapproved external capability retained")
	}
	if original.Config.KBSelectionMode != "all" || original.Config.SandboxConfigID != "sandbox" {
		t.Fatal("shared Agent modified")
	}
	if _, err = scopeAgent(nil, &ExecutionScope{KnowledgeBaseIDs: []string{"public"}}); err == nil {
		t.Fatal("missing Agent fell back")
	}
}

func TestOctoScopeDocumentsDoNotPolluteRetrievalQuery(t *testing.T) {
	request := &types.QARequest{Query: "如何安装 CLI？", QuotedContext: "原生引用"}
	ctx := withIMTurnState(context.Background(), func(s *imTurnState) {
		s.executionContext = "GROUP.md: 本群约定"
	})
	addExecutionContext(ctx, request)
	if request.Query != "如何安装 CLI？" {
		t.Fatal("channel documents became search query")
	}
	if request.QuotedContext != "原生引用\n\nGROUP.md: 本群约定" {
		t.Fatal("context lost")
	}
}

func TestScopedAgentPreservesExplicitNativeSourceReader(t *testing.T) {
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{AllowedTools: []string{"source_browse", "shell_exec"}}}
	out, err := scopeAgent(agent, &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r"})
	if err != nil || len(out.Config.AllowedTools) != 1 || out.Config.AllowedTools[0] != "source_browse" {
		t.Fatal("native source capability lost or execution widened")
	}
}

func TestScopedAgentPreservesConfiguredKnowledgeTools(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		want    []string
	}{
		{"current names", []string{
			tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments, "shell_exec",
		}, []string{tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments}},
		{"legacy names", []string{
			tools.LegacyToolKnowledgeSearch, tools.LegacyToolGrepChunks,
			tools.LegacyToolGetDocumentInfo, tools.LegacyToolListKnowledgeChunks,
		}, []string{tools.ToolSearchKnowledge, tools.ToolReadDocument}},
		{"explicit restriction", []string{tools.ToolSourceBrowse, "shell_exec"}, []string{tools.ToolSourceBrowse}},
		{"explicitly empty", []string{}, []string{"__no_scoped_tools__"}},
		{"previously scoped empty", []string{"__no_scoped_tools__"}, []string{"__no_scoped_tools__"}},
		{"only unsafe", []string{"shell_exec"}, []string{"__no_scoped_tools__"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			original := &types.CustomAgent{Config: types.CustomAgentConfig{
				KBSelectionMode: "all", AllowedTools: slices.Clone(tc.allowed),
			}}
			scope := &ExecutionScope{KnowledgeBaseIDs: []string{"authorized-kb"}, Revision: "r"}
			out, err := scopeAgent(original, scope)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out.Config.AllowedTools, tc.want) {
				t.Fatalf("allowed tools = %v, want %v", out.Config.AllowedTools, tc.want)
			}
			if out.Config.KBSelectionMode != "selected" ||
				!reflect.DeepEqual(out.Config.KnowledgeBases, []string{"authorized-kb"}) {
				t.Fatalf("knowledge scope widened: %+v", out.Config)
			}
			if !reflect.DeepEqual(original.Config.AllowedTools, tc.allowed) ||
				original.Config.KBSelectionMode != "all" {
				t.Fatal("shared Agent configuration was mutated")
			}
		})
	}
}

func TestScopedAgentDistinguishesMissingAndEmptyToolsAfterRoundTrip(t *testing.T) {
	scope := &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, AllowPublicWeb: true}
	defaults := []string{
		tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments,
		tools.ToolWikiSearch, tools.ToolWikiReadPage, tools.ToolThinking, tools.ToolTodoWrite,
		"octo_knowledge_operations", tools.ToolWebSearch, tools.ToolWebFetch,
	}
	for _, tc := range []struct {
		name string
		data string
		want []string
	}{
		{"old config", `{}`, defaults},
		{"null", `{"allowed_tools":null}`, defaults},
		{"empty", `{"allowed_tools":[]}`, []string{"__no_scoped_tools__"}},
		{"documents only", `{"allowed_tools":["knowledge_search"]}`, []string{tools.ToolSearchKnowledge}},
		{"source only", `{"allowed_tools":["source_browse"]}`, []string{tools.ToolSourceBrowse}},
		{"releases only", `{"allowed_tools":["github_release_lookup"]}`, []string{tools.ToolGitHubReleaseLookup}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &types.CustomAgent{}
			if err := json.Unmarshal([]byte(tc.data), &agent.Config); err != nil {
				t.Fatal(err)
			}
			agent.Config.WebSearchEnabled = true
			out, err := scopeAgent(agent, scope)
			if err != nil {
				t.Fatal(err)
			}
			enabled := tools.EffectiveAllowedTools(out.Config.AllowedTools)
			if !slices.Equal(enabled, tc.want) {
				t.Fatalf("scoped tools = %v, want %v", enabled, tc.want)
			}
			if !out.Config.WebSearchEnabled || !out.Config.WebFetchEnabled {
				t.Fatal("independent web search switches changed")
			}
		})
	}
}

func TestScopedAgentPreservesExplicitGitHubReleaseLookup(t *testing.T) {
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{AllowedTools: []string{"github_release_lookup", "shell_exec"}}}
	out, err := scopeAgent(agent, &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r"})
	if err != nil || len(out.Config.AllowedTools) != 1 || out.Config.AllowedTools[0] != "github_release_lookup" {
		t.Fatal("native GitHub release lookup lost or execution widened")
	}
}

func TestIMProjectOnlyScopePreservesNamedSandbox(t *testing.T) {
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{
		SandboxConfigID:     "named-cfg",
		SkillsSelectionMode: "all",
		AllowedTools:        []string{"shell_exec"},
	}}
	scope := &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowProject: true}
	out, err := scopeAgent(agent, scope)
	if err != nil {
		t.Fatal(err)
	}
	if out.Config.SandboxConfigID != "named-cfg" {
		t.Fatalf("project-only scope dropped the named sandbox: %+v", out.Config)
	}
	if out.Config.SkillsSelectionMode != "none" || len(out.Config.SelectedSkills) != 0 {
		t.Fatalf("project-only scope enabled skills: %+v", out.Config)
	}
	if slices.Contains(out.Config.AllowedTools, "shell_exec") {
		t.Fatalf("project-only scope enabled shell: %v", out.Config.AllowedTools)
	}
	if agent.Config.SandboxConfigID != "named-cfg" || agent.Config.SkillsSelectionMode != "all" {
		t.Fatal("shared Agent configuration was mutated")
	}
	scope.AllowProject = false
	out, err = scopeAgent(agent, scope)
	if err != nil {
		t.Fatal(err)
	}
	if out.Config.SandboxConfigID != "" {
		t.Fatalf("revoked project scope kept the named sandbox: %+v", out.Config)
	}
}

func TestScopedAgentPublicWebNeedsExactScopeAndAgentEnablement(t *testing.T) {
	selected := []string{tools.ToolWebSearch, tools.ToolWebFetch, "shell_exec"}
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{
		WebSearchEnabled: true, AllowedTools: slices.Clone(selected),
	}}
	closed, err := scopeAgent(agent, &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r"})
	if err != nil || closed.Config.WebSearchEnabled || closed.Config.WebFetchEnabled {
		t.Fatalf("default scoped web was not closed: %+v %v", closed, err)
	}
	for _, tool := range closed.Config.AllowedTools {
		if tool == "web_search" || tool == "web_fetch" {
			t.Fatal("closed scope exposed a web tool")
		}
	}
	opened, err := scopeAgent(agent, &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowPublicWeb: true})
	if err != nil || !opened.Config.WebSearchEnabled || !opened.Config.WebFetchEnabled {
		t.Fatalf("authorized scope lacked public search/fetch: %+v %v", opened, err)
	}
	seen := map[string]bool{}
	for _, tool := range opened.Config.AllowedTools {
		seen[tool] = true
	}
	if !seen["web_search"] || !seen["web_fetch"] || seen["shell_exec"] {
		t.Fatalf("unexpected public tool allowlist: %v", opened.Config.AllowedTools)
	}
	if agent.Config.WebFetchEnabled || !slices.Equal(agent.Config.AllowedTools, selected) {
		t.Fatal("shared Agent was mutated")
	}
	agent.Config.WebSearchEnabled = false
	withoutProvider, err := scopeAgent(agent, &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowPublicWeb: true})
	if err != nil || withoutProvider.Config.WebSearchEnabled || withoutProvider.Config.WebFetchEnabled {
		t.Fatalf("scope bypassed original Agent search gate: %+v %v", withoutProvider, err)
	}
	agent.Config.WebSearchEnabled = true
	agent.Config.AllowedTools = []string{"knowledge_search"}
	restricted, err := scopeAgent(agent, &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowPublicWeb: true})
	if err != nil || len(restricted.Config.AllowedTools) != 1 ||
		restricted.Config.AllowedTools[0] != tools.ToolSearchKnowledge {
		t.Fatalf("Agent explicit tool selection widened: %+v %v", restricted, err)
	}
}

func TestSandboxRequestsRequireIndependentAgentSelection(t *testing.T) {
	scope := &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowGeneratedFiles: true}
	original := scopeFingerprint(scope)
	agent := &types.CustomAgent{
		Config: types.CustomAgentConfig{
			SandboxConfigID:     "sandbox",
			SkillsSelectionMode: "selected",
			SelectedSkills:      []string{"allowed"},
		},
	}
	for _, tc := range []struct {
		name          string
		shell, skills bool
		wantMode      string
	}{
		{"legacy markdown", false, false, "none"},
		{"shell only", true, false, "none"},
		{"skills only", false, true, "selected"},
		{"both", true, true, "selected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := *scope
			next.AllowSandboxShell = tc.shell
			next.AllowSandboxSkills = tc.skills
			if (tc.shell || tc.skills) && scopeFingerprint(&next) == original {
				t.Fatal("switch absent from fingerprint")
			}
			got, err := scopeAgent(agent, &next)
			if err != nil {
				t.Fatal(err)
			}
			wantID := ""
			if tc.shell || tc.skills {
				wantID = "sandbox"
			}
			if got.Config.SandboxConfigID != wantID || got.Config.SkillsSelectionMode != tc.wantMode {
				t.Fatalf("unexpected scope: %+v", got.Config)
			}
			if tc.skills {
				got.Config.SelectedSkills[0] = "other"
				if agent.Config.SelectedSkills[0] != "allowed" {
					t.Fatal("selection shared")
				}
			}
		})
	}
	host := *agent
	host.Config.SandboxConfigID = "host"
	got, err := scopeAgent(
		&host,
		&ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowSandboxShell: true},
	)
	if err != nil || got.Config.SandboxConfigID != "" {
		t.Fatal("host config admitted")
	}
}

func TestFileDeliveryScopeFingerprintIsIndependentOfLegacyMarkdown(t *testing.T) {
	legacy := &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r", AllowGeneratedFiles: true}
	if legacy.AllowFileDelivery || legacy.AllowSandboxShell || legacy.AllowSandboxSkills || legacy.AllowPublicWeb {
		t.Fatal("legacy permission widened")
	}
	newer := *legacy
	newer.AllowFileDelivery = true
	if scopeFingerprint(&newer) == scopeFingerprint(legacy) {
		t.Fatal("generic file delivery not bound to scope")
	}
	newer.AllowGeneratedFiles = false
	if !newer.AllowFileDelivery {
		t.Fatal("generic permission depends on Markdown")
	}
}

func TestExecutionScopeValidationAndSnapshot(t *testing.T) {
	for _, s := range []*ExecutionScope{
		nil,
		{Revision: "r"},
		{Revision: " ", KnowledgeBaseIDs: []string{"kb"}},
		{Revision: "r", KnowledgeBaseIDs: []string{"kb", " "}},
		{Revision: "r", ManageKnowledgeBaseIDs: []string{"kb"}},
		{Revision: "r", CanManageScope: true, ManageKnowledgeBaseIDs: []string{""}},
		{Revision: "r", KnowledgeBaseIDs: []string{"kb"}, OriginalKnowledgeBaseIDs: []string{"kb"}},
		{Revision: "r", KnowledgeBaseIDs: []string{"kb"}, OriginalKnowledgeBaseIDs: []string{"other"}, OpenOriginals: "rev"},
		{Revision: "r", KnowledgeBaseIDs: []string{"kb", "other"}, OriginalKnowledgeBaseIDs: []string{"kb"}, OpenOriginals: types.IMOriginalsLiveMode},
		{Revision: "r", CanManageScope: true, ManageKnowledgeBaseIDs: []string{"kb"}, OpenOriginals: types.IMOriginalsLiveMode},
	} {
		_, err := s.ValidateAndClone()
		require.ErrorIs(t, err, ErrScopeDenied)
	}
	maintenance, err := (&ExecutionScope{Revision: "r", CanManageScope: true, ManageKnowledgeBaseIDs: []string{"m"}, KnowledgeBaseIDs: []string{}}).ValidateAndClone()
	require.NoError(t, err)
	require.Nil(t, maintenance.KnowledgeBaseIDs)
	require.Nil(t, maintenance.OriginalKnowledgeBaseIDs)
	require.False(t, maintenance.HasSandboxCapability())
	s := &ExecutionScope{
		Revision: "r", KnowledgeBaseIDs: []string{"z", "kb", "kb"}, OriginalKnowledgeBaseIDs: []string{"kb", "kb"}, OpenOriginals: "rev",
		ManageKnowledgeBaseIDs: []string{"m"}, OriginalAudience: []string{"a"}, ReadIssueScopeIDs: []string{"s"}, ReadIssueKnowledgeBaseIDs: []string{"i"}, AllowSandboxShell: true,
	}
	got, err := s.ValidateAndClone()
	require.NoError(t, err)
	require.True(t, got.HasSandboxCapability())
	for _, ids := range [][]string{s.KnowledgeBaseIDs, s.OriginalKnowledgeBaseIDs, s.ManageKnowledgeBaseIDs, s.OriginalAudience, s.ReadIssueScopeIDs, s.ReadIssueKnowledgeBaseIDs} {
		ids[0] = "bad"
	}
	snap := got.AuthoritySnapshot()
	require.Equal(t, types.IMAuthoritySnapshot{QueryKnowledgeBaseIDs: []string{"kb", "z"}, OriginalKnowledgeBaseIDs: []string{"kb"}, ManageKnowledgeBaseIDs: []string{"m"}, HasOpenOriginals: true, OpenOriginalsRevision: "rev", HasSandboxRequests: true, SandboxRequests: types.IMSandboxRequests{Shell: true}}, snap)
	snap.QueryKnowledgeBaseIDs[0], snap.ManageKnowledgeBaseIDs[0], snap.OriginalKnowledgeBaseIDs[0] = "bad", "bad", "bad"
	require.Equal(t, []string{"kb", "m", "kb", "a", "s", "i"}, []string{got.KnowledgeBaseIDs[0], got.ManageKnowledgeBaseIDs[0], got.OriginalKnowledgeBaseIDs[0], got.OriginalAudience[0], got.ReadIssueScopeIDs[0], got.ReadIssueKnowledgeBaseIDs[0]})
}

func TestOctoActorOriginRejectsContextDrift(t *testing.T) {
	o := octoActorOrigin{tenantID: 1, sessionID: "s", principal: types.Principal{Type: types.PrincipalIMUser, ID: "u"}}
	ctx := types.WithPrincipal(types.WithSessionID(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1)), "s"), o.principal)
	require.NoError(t, o.verifyContext(ctx))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, o.verifyContext(cancelled), context.Canceled)
	require.NotErrorIs(t, o.verifyContext(cancelled), ErrScopeDenied)
	for _, other := range []context.Context{types.WithSessionID(ctx, "other"), context.WithValue(ctx, types.TenantIDContextKey, uint64(2)), types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "other"})} {
		require.ErrorIs(t, o.verifyContext(other), ErrScopeDenied)
	}
}

func TestExecutionScopeMonotonicallyCovers(t *testing.T) {
	base := &ExecutionScope{
		AccountID: "account", ScopeID: "group", Revision: "v1",
		KnowledgeBaseIDs: []string{"a", "b"}, OriginalKnowledgeBaseIDs: []string{"a"}, OpenOriginals: "policy",
		ManageKnowledgeBaseIDs: []string{"a"}, ReadIssueKnowledgeBaseIDs: []string{"b"}, ReadIssueScopeIDs: []string{"group"},
		CanManageScope: true, AllowKnowledgeCreation: true, AllowPublicWeb: true, AllowGeneratedFiles: true,
		AllowFileDelivery: true, AllowOriginalDelivery: true, AllowSandboxShell: true, AllowSandboxSkills: true, AllowProject: true,
	}
	require.False(t, (*ExecutionScope)(nil).MonotonicallyCovers(base))
	require.False(t, base.MonotonicallyCovers(nil))
	require.False(t, (&ExecutionScope{Revision: "v"}).MonotonicallyCovers(&ExecutionScope{}))
	wider := *base
	wider.Revision, wider.OpenOriginals = "v2", "new-policy"
	wider.KnowledgeBaseIDs = []string{"b", "extra", "a"}
	require.True(t, wider.MonotonicallyCovers(base))
	require.False(t, base.MonotonicallyCovers(&wider))
	for name, revoke := range map[string]func(*ExecutionScope){
		"account":     func(s *ExecutionScope) { s.AccountID += " " },
		"scope":       func(s *ExecutionScope) { s.ScopeID = "other" },
		"revision":    func(s *ExecutionScope) { s.Revision = " " },
		"query":       func(s *ExecutionScope) { s.KnowledgeBaseIDs = []string{"a", "other"} },
		"originals":   func(s *ExecutionScope) { s.OriginalKnowledgeBaseIDs = []string{"b"} },
		"policy":      func(s *ExecutionScope) { s.OpenOriginals = " " },
		"manage":      func(s *ExecutionScope) { s.ManageKnowledgeBaseIDs = nil },
		"issue kb":    func(s *ExecutionScope) { s.ReadIssueKnowledgeBaseIDs = nil },
		"issue scope": func(s *ExecutionScope) { s.ReadIssueScopeIDs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			current := wider
			revoke(&current)
			require.False(t, current.MonotonicallyCovers(base))
		})
	}
	for _, field := range []string{
		"CanManageScope", "AllowKnowledgeCreation", "AllowPublicWeb", "AllowGeneratedFiles",
		"AllowFileDelivery", "AllowOriginalDelivery", "AllowSandboxShell", "AllowSandboxSkills", "AllowProject",
	} {
		t.Run(field, func(t *testing.T) {
			narrower := *base
			reflect.ValueOf(&narrower).Elem().FieldByName(field).SetBool(false)
			require.True(t, base.MonotonicallyCovers(&narrower))
			require.False(t, narrower.MonotonicallyCovers(base))
		})
	}
	policyOnly := *base
	policyOnly.OriginalKnowledgeBaseIDs = nil
	revoked := policyOnly
	revoked.OpenOriginals = ""
	require.False(t, revoked.MonotonicallyCovers(&policyOnly))
}
