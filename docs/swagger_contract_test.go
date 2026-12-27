package docs_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	docs "github.com/Tencent/WeKnora/docs"
	"gopkg.in/yaml.v3"
)

type swaggerDocumentCase struct {
	name     string
	loadSpec func(t *testing.T) []byte
	parse    func([]byte, any) error
}

type swaggerParameter struct {
	Name     string  `json:"name" yaml:"name"`
	In       string  `json:"in" yaml:"in"`
	Type     string  `json:"type" yaml:"type"`
	Required bool    `json:"required" yaml:"required"`
	Maximum  float64 `json:"maximum" yaml:"maximum"`
	Enum     []any   `json:"enum" yaml:"enum"`
}

type swaggerOperation struct {
	Parameters []swaggerParameter `json:"parameters" yaml:"parameters"`
	Consumes   []string           `json:"consumes" yaml:"consumes"`
	Responses  map[string]struct {
		Schema runtimeSchema `json:"schema" yaml:"schema"`
	} `json:"responses" yaml:"responses"`
	Security []map[string][]string `json:"security" yaml:"security"`
	Agent    any                   `json:"x-agent" yaml:"x-agent"`
}

func swaggerDocuments() []swaggerDocumentCase {
	return []swaggerDocumentCase{
		{
			name: "registered document",
			loadSpec: func(t *testing.T) []byte {
				t.Helper()
				return []byte(docs.SwaggerInfo.ReadDoc())
			},
			parse: json.Unmarshal,
		},
		{
			name: "swagger.json",
			loadSpec: func(t *testing.T) []byte {
				t.Helper()
				return readSwaggerFile(t, "swagger.json")
			},
			parse: json.Unmarshal,
		},
		{
			name: "swagger.yaml",
			loadSpec: func(t *testing.T) []byte {
				t.Helper()
				return readSwaggerFile(t, "swagger.yaml")
			},
			parse: yaml.Unmarshal,
		},
	}
}

func TestKnowledgeSearchRouteContract(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			assertKnowledgeSearchRouteContract(t, tt.loadSpec(t), tt.parse)
		})
	}
}

func TestAutomationAssistantContract(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec struct {
				Definitions map[string]struct {
					Properties map[string]any `json:"properties" yaml:"properties"`
				} `json:"definitions" yaml:"definitions"`
			}
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{
				"internal_handler.CreateAutomationRequest",
				"github_com_Tencent_WeKnora_internal_types.AutomationPatch",
				"github_com_Tencent_WeKnora_internal_types.Automation",
			} {
				properties := spec.Definitions[name].Properties
				if _, ok := properties["agent_id"]; ok {
					t.Errorf("%s must not expose executor selection", name)
				}
				for _, field := range []string{"instruction", "model_id"} {
					if _, ok := properties[field]; !ok {
						t.Errorf("%s must expose %s", name, field)
					}
				}
			}
		})
	}
}

func TestReleaseAPIContracts(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec struct {
				BasePath    string                                 `json:"basePath" yaml:"basePath"`
				Paths       map[string]map[string]swaggerOperation `json:"paths" yaml:"paths"`
				Definitions map[string]struct {
					Properties map[string]struct {
						Type string `json:"type" yaml:"type"`
					} `json:"properties" yaml:"properties"`
				} `json:"definitions" yaml:"definitions"`
			}
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatal(err)
			}
			if spec.BasePath != "/api/v1" {
				t.Fatalf("unexpected API base path %q", spec.BasePath)
			}
			for path := range spec.Paths {
				if strings.HasPrefix(path, spec.BasePath+"/") {
					t.Errorf("route %s repeats the API base path", path)
				}
			}
			assertInfrastructureContracts(t, spec.Paths)
			for path, methods := range map[string][]string{
				"/mcp-oauth/callback":                   {"get"},
				"/sessions/{session_id}/generate_title": {"post"},
				"/knowledge/{id}/spans":                 {"get"},
				"/knowledge-bases/{id}/images":          {"get", "post"},
				"/wiki-search":                          {"post"},
				"/agents/tools":                         {"get"},
				"/system/admin/users":                   {"get"},
				"/system/admin/users/status":            {"post"},
				"/system/admin/model-catalog":           {"get", "put"},
				"/system/admin/model-catalog/preview":   {"post"},
			} {
				for _, method := range methods {
					if _, ok := spec.Paths[path][method]; !ok {
						t.Errorf("missing %s %s", method, path)
					}
				}
			}
			for _, name := range []string{"CatalogUpdate", "CatalogState", "CatalogRevision"} {
				definition := "github_com_Tencent_WeKnora_internal_application_service." + name
				if spec.Definitions[definition].Properties["overlay"].Type != "object" {
					t.Errorf("%s.overlay must be a JSON object", name)
				}
			}
		})
	}
}

func assertInfrastructureContracts(t *testing.T, paths map[string]map[string]swaggerOperation) {
	t.Helper()
	for _, path := range []string{
		"/sessions/{session_id}/title",
		"/mcp-services/oauth/callback",
		"/agent/secure-forms/{prompt_id}",
	} {
		if _, exists := paths[path]; exists {
			t.Errorf("unregistered path %s must not be advertised", path)
		}
	}

	resolve := paths["/models/catalog/resolve"]
	get, post := resolve["get"], resolve["post"]
	provider := false
	for _, param := range get.Parameters {
		if param.In != "query" {
			t.Errorf("GET catalog resolution must accept query parameters only, got %s", param.In)
		}
		if param.Name == "provider" && param.Required {
			provider = true
		}
	}
	if !provider || len(get.Consumes) != 0 {
		t.Error("GET catalog resolution requires a provider query and no request body")
	}
	if len(post.Parameters) != 1 || post.Parameters[0].In != "body" || !post.Parameters[0].Required ||
		len(post.Consumes) != 1 || post.Consumes[0] != "application/json" || post.Agent != nil {
		t.Error("POST catalog resolution requires its own JSON body contract without an agent operation")
	}

	for _, resource := range []string{"models", "datasource", "web-search-providers", "mcp-services"} {
		path := "/" + resource + "/{id}/credentials"
		put, del := paths[path]["put"], paths[path+"/{field}"]["delete"]
		if _, ok := put.Responses["200"]; !ok || put.Agent != nil || len(put.Security) == 0 {
			t.Errorf("PUT %s must document authenticated status metadata without an agent operation", path)
		}
		if _, ok := del.Responses["204"]; !ok || del.Agent != nil || len(del.Security) == 0 {
			t.Errorf("DELETE %s/{field} must document authenticated no-content success without an agent operation", path)
		}
	}
}

func TestGraphSearchContract(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec struct {
				Paths       map[string]map[string]any `json:"paths" yaml:"paths"`
				Definitions map[string]struct {
					Properties map[string]any `json:"properties" yaml:"properties"`
				} `json:"definitions" yaml:"definitions"`
			}
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatal(err)
			}
			methods := spec.Paths["/knowledge-bases/{id}/graph-search"]
			if methods["post"] == nil || len(methods) != 1 {
				t.Fatal("graph-search must be documented as a POST-only endpoint")
			}
			const prefix = "github_com_Tencent_WeKnora_internal_types."
			for definition, fields := range map[string][]string{
				"GraphAnchor": {"name", "knowledge_id"},
				"GraphSearchRequest": {
					"query", "mode", "anchors", "max_nodes", "max_relations", "max_source_chunks",
				},
				"GraphSearchResult":      {"entities", "relationships", "source_chunks", "meta"},
				"GraphSearchEntity":      {"id", "knowledge_id", "document_title", "source_chunk_ids"},
				"GraphSearchRelation":    {"source_id", "target_id", "source_chunk_ids"},
				"GraphSearchSourceChunk": {"content_truncated", "title_truncated"},
				"GraphSearchMeta":        {"truncated", "truncation_reasons"},
			} {
				properties := spec.Definitions[prefix+definition].Properties
				for _, field := range fields {
					if properties[field] == nil {
						t.Errorf("%s.%s must be documented", definition, field)
					}
				}
				for _, hidden := range []string{"tenant_id", "knowledge_base_id", "element_id", "metadata"} {
					if definition != "GraphSearchResult" && properties[hidden] != nil {
						t.Errorf("%s leaks internal field %s", definition, hidden)
					}
				}
			}
		})
	}
}

func TestModelDeleteUsageContract(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			assertModelDeleteUsageContract(t, tt.loadSpec(t), tt.parse)
		})
	}
}

func TestFAQEnabledFilterContract(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			assertFAQEnabledFilterContract(t, tt.loadSpec(t), tt.parse)
		})
	}
}

func TestWikiPageBacklinkTitlesContract(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec struct {
				Paths map[string]map[string]struct {
					Responses map[string]struct {
						Schema struct {
							Ref string `json:"$ref" yaml:"$ref"`
						} `json:"schema" yaml:"schema"`
					} `json:"responses" yaml:"responses"`
				} `json:"paths" yaml:"paths"`
				Definitions map[string]struct {
					Properties map[string]map[string]any `json:"properties" yaml:"properties"`
				} `json:"definitions" yaml:"definitions"`
			}
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatal(err)
			}
			const detail = "github_com_Tencent_WeKnora_internal_types.WikiPageDetail"
			get := spec.Paths["/knowledgebase/{kb_id}/wiki/pages/{slug}"]["get"]
			if get.Responses["200"].Schema.Ref != "#/definitions/"+detail {
				t.Fatal("page detail response must expose backlink titles")
			}
			properties := spec.Definitions[detail].Properties
			titles := properties["in_link_titles"]
			values, ok := titles["additionalProperties"].(map[string]any)
			if titles["type"] != "object" || !ok || values["type"] != "string" {
				t.Fatal("in_link_titles must be a string-valued map")
			}
			for field := range spec.Definitions["github_com_Tencent_WeKnora_internal_types.WikiPage"].Properties {
				if _, ok := properties[field]; !ok {
					t.Errorf("page detail dropped existing field %s", field)
				}
			}
			if _, ok := spec.Paths["/knowledgebase/{kb_id}/wiki/page-titles"]; ok {
				t.Fatal("obsolete standalone title endpoint remains documented")
			}
		})
	}
}

func readSwaggerFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return data
}

func assertKnowledgeSearchRouteContract(t *testing.T, data []byte, parse func([]byte, any) error) {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]any `json:"paths" yaml:"paths"`
	}
	if err := parse(data, &spec); err != nil {
		t.Fatalf("parse generated Swagger document: %v", err)
	}

	knowledgeSearch, ok := spec.Paths["/knowledge-search"]
	if !ok {
		t.Fatal("generated Swagger document does not expose /knowledge-search")
	}
	if _, ok := knowledgeSearch["post"]; !ok {
		t.Fatal("generated Swagger document does not expose POST /knowledge-search")
	}

	if staleRoute, ok := spec.Paths["/sessions/search"]; ok {
		if _, ok := staleRoute["post"]; ok {
			t.Fatal("generated Swagger document still exposes stale POST /sessions/search")
		}
	}
}

func assertModelDeleteUsageContract(t *testing.T, data []byte, parse func([]byte, any) error) {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]any `json:"responses" yaml:"responses"`
		} `json:"paths" yaml:"paths"`
		Definitions map[string]map[string]any `json:"definitions" yaml:"definitions"`
	}
	if err := parse(data, &spec); err != nil {
		t.Fatalf("parse generated Swagger document: %v", err)
	}

	models, ok := spec.Paths["/models/{id}"]
	if !ok {
		t.Fatal("generated Swagger document does not expose /models/{id}")
	}
	deleteOperation, ok := models["delete"]
	if !ok {
		t.Fatal("generated Swagger document does not expose DELETE /models/{id}")
	}
	if _, ok := deleteOperation.Responses["400"]; !ok {
		t.Fatal("model DELETE Swagger contract does not document the model-in-use 400 response")
	}

	const errorCodeDefinition = "github_com_Tencent_WeKnora_internal_errors.ErrorCode"
	errorCodes, ok := spec.Definitions[errorCodeDefinition]
	if !ok {
		t.Fatalf("generated Swagger document does not expose %s", errorCodeDefinition)
	}
	enum, ok := errorCodes["enum"].([]any)
	if !ok {
		t.Fatalf("generated Swagger ErrorCode enum has unexpected shape: %#v", errorCodes["enum"])
	}
	enumVarNames, ok := errorCodes["x-enum-varnames"].([]any)
	if !ok {
		t.Fatalf("generated Swagger ErrorCode names have unexpected shape: %#v", errorCodes["x-enum-varnames"])
	}
	for i, value := range enum {
		if swaggerInteger(value) == 2300 {
			if i >= len(enumVarNames) || enumVarNames[i] != "ErrModelInUse" {
				t.Fatalf("error code 2300 must align with ErrModelInUse, got names=%v", enumVarNames)
			}
			return
		}
	}
	t.Fatal("generated Swagger ErrorCode enum does not include model-in-use code 2300")
}

func assertFAQEnabledFilterContract(t *testing.T, data []byte, parse func([]byte, any) error) {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]swaggerOperation `json:"paths" yaml:"paths"`
	}
	if err := parse(data, &spec); err != nil {
		t.Fatalf("parse generated Swagger document: %v", err)
	}

	faqEntries, ok := spec.Paths["/knowledge-bases/{id}/faq/entries"]
	if !ok {
		t.Fatal("generated Swagger document does not expose FAQ entries route")
	}
	getOperation, ok := faqEntries["get"]
	if !ok {
		t.Fatal("generated Swagger document does not expose GET FAQ entries")
	}
	for _, parameter := range getOperation.Parameters {
		if parameter.Name != "is_enabled" {
			continue
		}
		if parameter.In != "query" || parameter.Type != "boolean" || parameter.Required {
			t.Fatalf("is_enabled must be an optional boolean query parameter, got %#v", parameter)
		}
		return
	}
	t.Fatal("GET FAQ entries does not document the is_enabled query parameter")
}

func swaggerInteger(value any) int {
	switch number := value.(type) {
	case int:
		return number
	case float64:
		return int(number)
	default:
		return 0
	}
}

func TestNotificationInboxContract(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec struct {
				Paths map[string]map[string]swaggerOperation `json:"paths" yaml:"paths"`
			}
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatal(err)
			}
			if _, ok := spec.Paths["/notifications/read"]["delete"]; !ok {
				t.Fatal("missing clear-read notification endpoint")
			}
			for _, parameter := range spec.Paths["/notifications"]["get"].Parameters {
				if parameter.Name == "cursor" && parameter.In == "query" && parameter.Type == "string" {
					return
				}
			}
			t.Fatal("notification listing must document its history cursor")
		})
	}
}

// Public runtime schemas must stay separate from private collaboration state.
type runtimeSchema struct {
	Ref        string                   `json:"$ref" yaml:"$ref"`
	Type       string                   `json:"type" yaml:"type"`
	Enum       []any                    `json:"enum" yaml:"enum"`
	Required   []string                 `json:"required" yaml:"required"`
	Properties map[string]runtimeSchema `json:"properties" yaml:"properties"`
	Items      *runtimeSchema           `json:"items" yaml:"items"`
}

func TestRuntimeAndChannelContracts(t *testing.T) {
	for _, doc := range swaggerDocuments() {
		t.Run(doc.name, func(t *testing.T) {
			var spec struct {
				Paths       map[string]map[string]swaggerOperation `json:"paths" yaml:"paths"`
				Definitions map[string]runtimeSchema               `json:"definitions" yaml:"definitions"`
			}
			if err := doc.parse(doc.loadSpec(t), &spec); err != nil {
				t.Fatal(err)
			}
			for path, method := range map[string]string{
				"/agents/{id}/effective-capabilities": "get",
				"/embed/{channel_id}/sessions":        "get",
				"/octo/business/report-runs":          "get",
				"/octo/business/issues":               "get",
				"/octo/relay/targets":                 "get",
				"/knowledgebase/{kb_id}/wiki/search":  "get",
				"/wiki-search":                        "post",
				"/agent/tool-approvals/{pending_id}":  "post",
				"/agent/prompts/{prompt_id}":          "post",
			} {
				op := spec.Paths[path][method]
				for _, code := range []string{"200", "400"} {
					if _, ok := op.Responses[code]; !ok {
						t.Errorf("%s %s missing %s", method, path, code)
					}
				}
			}
			assertAppError := func(path string, op swaggerOperation, code string) {
				t.Helper()
				root := op.Responses[code].Schema
				const name = "github_com_Tencent_WeKnora_internal_errors.AppError"
				if root.Type != "object" || root.Properties["success"].Type != "boolean" || root.Properties["error"].Ref != "#/definitions/"+name {
					t.Errorf("%s %s must wrap AppError under error alongside success", path, code)
				}
				for _, field := range []string{"code", "message", "details"} {
					if _, ok := spec.Definitions[name].Properties[field]; !ok {
						t.Errorf("missing nested error.%s", field)
					}
				}
			}
			for _, path := range []string{"register", "login", "refresh", "change-password", "register-by-invite", "invitations/lookup"} {
				assertAppError("/auth/"+path, spec.Paths["/auth/"+path]["post"], "429")
			}
			for path, names := range map[string][]string{
				"/agents/{id}/effective-capabilities": {"channel", "im_platform"},
				"/embed/{channel_id}/sessions":        {"limit", "cursor"},
				"/octo/business/report-runs":          {"offset", "page", "page_size", "limit", "status", "schedule_id"},
				"/octo/relay/targets":                 {"limit", "offset", "catalog"},
			} {
				params := spec.Paths[path]["get"].Parameters
				for _, name := range names {
					if !slices.ContainsFunc(params, func(p swaggerParameter) bool { return p.In == "query" && p.Name == name && !p.Required }) {
						t.Errorf("%s missing optional query parameter %s", path, name)
					}
				}
			}
			embed := spec.Paths["/embed/{channel_id}/sessions"]["get"]
			if !slices.ContainsFunc(embed.Parameters, func(p swaggerParameter) bool { return p.Name == "Authorization" && p.In == "header" && p.Required }) {
				t.Fatal("visitor history requires an Embed authorization header")
			}
			if !slices.ContainsFunc(embed.Parameters, func(p swaggerParameter) bool { return p.Name == "limit" && p.Maximum == 50 }) {
				t.Error("wrong Embed session page cap")
			}
			preview := spec.Paths["/agents/{id}/effective-capabilities"]["get"]
			assertAppError("/agents/{id}/effective-capabilities", preview, "400")
			if embed.Responses["400"].Schema.Properties["error"].Type != "string" {
				t.Error("direct Embed errors must retain their string response")
			}
			if !slices.ContainsFunc(preview.Parameters, func(p swaggerParameter) bool {
				return p.Name == "channel" && slices.Equal(p.Enum, []any{"web", "im", "embed", "api"})
			}) {
				t.Error("invalid channel selection")
			}
			runPage := spec.Paths["/octo/business/report-runs"]["get"].Responses["200"].Schema.Properties
			if runPage["attention_total"].Type != "integer" || runPage["total"].Type != "integer" ||
				runPage["data"].Items == nil || runPage["data"].Items.Ref != "#/definitions/internal_octobusiness.ReportRunViewV3" {
				t.Error("report list must include both totals and per-run receipts")
			}
			wiki := spec.Paths["/knowledgebase/{kb_id}/wiki/search"]["get"].Responses["200"].Schema
			if wiki.Properties["pages"].Type != "array" {
				t.Error("missing Wiki search envelope")
			}
			const group = "/sessions/{session_id}/collaboration/{group_id}"
			const collaboration = "github_com_Tencent_WeKnora_internal_agent_collaboration."
			const usageTypes = "github_com_Tencent_WeKnora_internal_types."
			for path, method := range map[string]string{
				"/sessions/{id}/collaboration/{group_id}": "get",
				group + "/cancel":                         "post",
				group + "/goals":                          "post",
				group + "/tasks/{task_id}/control":        "post",
			} {
				op := spec.Paths[path][method]
				if op.Responses["200"].Schema.Properties["data"].Ref != "#/definitions/"+collaboration+"StatusSnapshot" {
					t.Errorf("%s must return the public snapshot", path)
				}
				if len(op.Security) != 1 || len(op.Security[0]) != 1 || op.Security[0]["Bearer"] == nil || op.Agent != nil {
					t.Errorf("only interactive Web callers may access %s", path)
				}
				for _, code := range []string{"200", "400", "403", "404"} {
					if _, ok := op.Responses[code]; !ok {
						t.Errorf("%s missing %s", path, code)
					}
				}
				if method == "post" {
					assertAppError(path, op, "409")
				}
			}
			for name, required := range map[string][]string{
				"CancelCollaborationRequest":  {"expected"},
				"ReviseCollaborationRequest":  {"expected", "goal", "keep", "no_files", "request_id"},
				"CollaborationRunRef":         {"run_id", "task_id"},
				"ControlCollaborationRequest": {"action", "control_version", "run_id"},
			} {
				got := spec.Definitions["internal_handler_session."+name].Required
				slices.Sort(got)
				if !slices.Equal(got, required) {
					t.Errorf("%s requires %v, got %v", name, required, got)
				}
			}
			control := spec.Definitions["internal_handler_session.ControlCollaborationRequest"].Properties
			status := spec.Definitions[collaboration+"StatusSnapshot"].Properties
			if status["first_issue"].Ref != "#/definitions/"+collaboration+"Issue" || status["stop_reason"].Type != "string" {
				t.Error("expected a bounded incident projection and a separate stop reason")
			}
			if !slices.Equal(control["action"].Enum, []any{"pause", "resume", "retry", "takeover"}) {
				t.Error("wrong task action set")
			}
			for name, fields := range map[string][]string{
				usageTypes + "CollaborationUsage":          {"business", "summary", "legacy", "retry", "total"},
				usageTypes + "AttemptTotals":               {"calls", "pending", "unknown", "prompt_tokens", "completion_tokens", "total_tokens", "cache_read_tokens", "cache_write_tokens", "cache_miss_tokens", "cache_reported", "cache_unsupported", "unsplit"},
				collaboration + "StatusSnapshot":           {"can_cancel", "can_revise_goals", "first_issue", "group_id", "model_usage", "no_files", "plan_revision", "revision", "status", "stop_reason", "tasks"},
				collaboration + "Issue":                    {"actor", "at", "code", "plan_revision", "policy_source", "run_id", "step"},
				collaboration + "TaskStatus":               {"actions", "agent_id", "control_version", "depends_on", "display_name", "error", "id", "latest_message", "model_id", "name", "progress", "prompt_id", "review", "role", "run_id", "session_id", "status", "step_id", "usage", "wait_reason", "waiting_for"},
				"internal_handler.EmbedVisitorSessionPage": {"has_more", "next_cursor", "sessions"},
				"internal_handler.EmbedVisitorSession":     {"created_at", "has_messages", "id", "sig", "title", "updated_at"},
			} {
				props := spec.Definitions[name].Properties
				if len(props) != len(fields) {
					t.Errorf("%s: review any expansion of public fields", name)
				}
				for _, field := range fields {
					if _, ok := props[field]; !ok {
						t.Errorf("%s missing %s", name, field)
					}
				}
			}
			issueSource := spec.Definitions[collaboration+"Issue"].Properties["policy_source"]
			if issueSource.Type != "string" {
				t.Error("issue policy_source must be a bounded provenance label")
			}
			for _, name := range []string{"internal_octobusiness.ReportRunViewV3", "github_com_Tencent_WeKnora_internal_octobusiness_shared.ReportRunDelivery"} {
				fields := spec.Definitions[name].Properties
				if fields["status"].Type != "string" {
					t.Errorf("%s must include status", name)
				}
				for _, field := range []string{"tenant_id", "snapshot", "authority", "fingerprint", "idempotency_key"} {
					if _, ok := fields[field]; ok {
						t.Errorf("%s leaked private field %s", name, field)
					}
				}
			}
		})
	}
}
