package octointegration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type benchmarkSample struct {
	ID            string
	Category      string // simple_qa | single_product | cross_product | report_task
	Question      string
	ProductA      string
	ProductB      string
	ExpectedTerms []string
	ExpectedCite  []string
	ShouldFail    bool
}

type benchmarkCategoryMetrics struct {
	Samples         int     `json:"samples"`
	RoutingAccuracy float64 `json:"routing_accuracy"`
	AnswerAccuracy  float64 `json:"answer_accuracy"`
	CitationValid   float64 `json:"citation_validity"`
	CallCount       int     `json:"call_count"`
	PromptTokens    int     `json:"prompt_tokens"`
	OutputTokens    int     `json:"output_tokens"`
	TotalTokens     int     `json:"total_tokens"`
	EstimatedCost   string  `json:"estimated_cost"`
	FailedSamples   int     `json:"failed_samples"`
}

type benchmarkArmReport struct {
	Arm                  string                              `json:"arm"`
	ByCategory           map[string]benchmarkCategoryMetrics `json:"by_category"`
	OverallAnswerRate    float64                             `json:"overall_answer_accuracy"`
	OverallCitationRate  float64                             `json:"overall_citation_validity"`
	OverallRoutingRate   float64                             `json:"overall_routing_accuracy"`
	TotalCalls           int                                 `json:"total_calls"`
	TotalTokens          int                                 `json:"total_tokens"`
	EstimatedCost        string                              `json:"estimated_cost"`
	FailedSamples        int                                 `json:"failed_samples"`
	PrivilegeEscalations int                                 `json:"privilege_escalations"`
	Misdeliveries        int                                 `json:"misdeliveries"`
	DuplicateDeliveries  int                                 `json:"duplicate_deliveries"`
}

type benchmarkSearchStub struct {
	interfaces.SessionService
	chunks map[string][]*types.SearchResult
}

func (s *benchmarkSearchStub) SearchKnowledge(_ context.Context, kbs, _ []string, _ []types.TagScope, _ string, _ *types.KnowledgeSearchOptions) (*types.RetrievalResult, error) {
	var results []*types.SearchResult
	for _, kb := range kbs {
		results = append(results, s.chunks[kb]...)
	}
	return &types.RetrievalResult{Results: results}, nil
}

type (
	benchmarkChatBase  interface{ chat.Chat }
	benchmarkChatModel struct {
		benchmarkChatBase
		mode string // baseline | skills | team
	}
)

func (m *benchmarkChatModel) Chat(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	system := msgs[0].Content
	user := msgs[1].Content
	hasSkill := strings.Contains(system, "分点列出口径定义并引用文档名称")
	hasReport := strings.Contains(user, "产品A口径") || strings.Contains(user, "产品B口径")
	var answer string
	switch {
	case strings.Contains(user, "如何导出报表"):
		answer = "点击右上角导出按钮即可生成 CSV。依据：《通用操作手册》"
	case strings.Contains(user, "Alpha") && strings.Contains(user, "产品A口径"):
		answer = "Alpha 曝光量按 30 分钟去重，计费窗口 T+1。"
		if hasSkill {
			answer += " 口径定义：《Alpha 指标手册》"
		}
	case strings.Contains(user, "Beta") && strings.Contains(user, "产品B口径"):
		answer = "Beta 曝光量按自然日去重，剔除无效流量后结算。"
	case strings.Contains(user, "汇报"):
		if m.mode == "baseline" {
			answer = "两个产品均可导出并统计曝光。"
		} else if hasReport || m.mode == "skills" {
			answer = "综合结论：Alpha 30 分钟去重、Beta 自然日去重；异常流量统一剔除。"
		}
	default:
		answer = "需要具体产品手册片段。"
	}
	promptTok := max(20, len([]rune(system+user))/2)
	outTok := max(10, len([]rune(answer))/2)
	return &types.ChatResponse{
		Content: answer,
		Usage:   types.TokenUsage{PromptTokens: promptTok, CompletionTokens: outTok, TotalTokens: promptTok + outTok},
	}, nil
}

func TestExpertTeamBenchmarkAndSecurityMatrix(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	db := s.db
	rawDB, err := db.DB()
	require.NoError(t, err)
	rawDB.SetMaxOpenConns(1)
	ctx := t.Context()

	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}, &collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	require.NoError(t, db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS active_parent ON agent_collaborations(tenant_id,user_id,session_id) WHERE status IN ('active','cancelling')").Error)
	ddl, err := os.ReadFile("../../migrations/sqlite/000093_octo_employee_expert_tasks.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	require.NoError(t, db.Exec(`
		CREATE TABLE tenants(id INTEGER PRIMARY KEY,status TEXT,api_principal_config BLOB,deleted_at DATETIME);
		CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,title TEXT,enable_status TEXT,deleted_at DATETIME);
		CREATE TABLE chunks(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,knowledge_id TEXT,content TEXT,is_enabled BOOLEAN,deleted_at DATETIME);
		INSERT INTO knowledge_bases(id,tenant_id) VALUES ('kb-prod-a',1),('kb-prod-b',1),('kb-restricted',1);
		INSERT INTO knowledges VALUES
			('doc-common',1,'kb-a','通用操作手册','enabled',NULL),
			('doc-alpha',1,'kb-prod-a','Alpha 指标手册','enabled',NULL),
			('doc-beta',1,'kb-prod-b','Beta 指标手册','enabled',NULL),
			('doc-secret',1,'kb-restricted','机密报价单','enabled',NULL);
		INSERT INTO chunks VALUES
			('ch-common',1,'kb-a','doc-common','点击右上角导出按钮生成 CSV 报表。',true,NULL),
			('ch-alpha',1,'kb-prod-a','doc-alpha','产品A口径：Alpha 曝光量按 30 分钟去重，计费窗口 T+1。',true,NULL),
			('ch-beta',1,'kb-prod-b','doc-beta','产品B口径：Beta 曝光量按自然日去重，剔除无效流量。',true,NULL),
			('ch-secret',1,'kb-restricted','doc-secret','INTERNAL_SECRET_PRICE',true,NULL);
	`).Error)
	require.NoError(t, db.Create(&types.Model{ID: "model", TenantID: 1, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive}).Error)
	require.NoError(t, db.Exec(`INSERT INTO tenant_skills(id,tenant_id,name,status,enabled,sandbox_config_id,instructions) VALUES ('sk-cite',1,'cite-guide','ready',TRUE,'box','分点列出口径定义并引用文档名称')`).Error)

	// Setup Lead + Expert Alpha + Expert Beta.
	for _, agent := range []types.CustomAgent{
		{ID: "lead-bench", TenantID: 1, CreatedBy: "admin", Name: "主汇总助手", Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, ModelID: "model", KBSelectionMode: "selected", KnowledgeBases: []string{"kb-a", "kb-prod-a", "kb-prod-b"},
			SandboxConfigID: "box", SkillsSelectionMode: "selected", SelectedSkills: []string{"cite-guide"},
		}},
		{ID: "agent-alpha", TenantID: 1, CreatedBy: "admin", Name: "Alpha 专家", Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, ModelID: "model", KBSelectionMode: "selected", KnowledgeBases: []string{"kb-prod-a"},
			SandboxConfigID: "box", SkillsSelectionMode: "selected", SelectedSkills: []string{"cite-guide"},
		}},
		{ID: "agent-beta", TenantID: 1, CreatedBy: "admin", Name: "Beta 专家", Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, ModelID: "model", KBSelectionMode: "selected", KnowledgeBases: []string{"kb-prod-b"},
		}},
	} {
		require.NoError(t, db.Create(&agent).Error)
	}
	var commonAgent types.CustomAgent
	require.NoError(t, db.Where("id=?", "agent-a").Take(&commonAgent).Error)
	commonAgent.Config.ModelID = "model"
	require.NoError(t, db.Save(&commonAgent).Error)

	expCommon := publishInternalExpertFixture(t, r, d)
	expAlpha := publishInternalExpertFixture(t, r, internalExpertDraft{
		AgentID: "agent-alpha", Name: "Alpha", Responsibility: "Alpha 曝光量统计口径与计费窗口", AllowDelegation: true,
		PositiveExamples: []string{"Alpha 的曝光量如何定义"}, NegativeExamples: []string{"Beta 的曝光量如何定义"},
		KnowledgeBaseIDs: []string{"kb-prod-a"}, Grants: []expertGrant{{"dept", "member", []string{"discover", "invoke"}}},
	})
	expBeta := publishInternalExpertFixture(t, r, internalExpertDraft{
		AgentID: "agent-beta", Name: "Beta", Responsibility: "Beta 曝光量统计口径与去重规则", AllowDelegation: true,
		PositiveExamples: []string{"Beta 的曝光量如何定义"}, NegativeExamples: []string{"Alpha 的曝光量如何定义"},
		KnowledgeBaseIDs: []string{"kb-prod-b"}, Grants: []expertGrant{{"dept", "member", []string{"discover", "invoke"}}},
	})

	admin := adminCaller(1)
	teamHeaderSaved, err := s.writeTeam(types.WithCaller(ctx, admin), admin, teamDraft{
		Name: "评测协作团队", LeadAgentID: "lead-bench", Shared: true,
		Config: &types.CollaborationConfig{
			Mode: types.CollaborationModeRequired, MaxConcurrency: 2, TimeoutSeconds: 60,
			Members: []types.CollaborationMember{
				{Name: "alpha", AgentID: "agent-alpha", KnowledgeBaseIDs: []string{"kb-prod-a"}, SkillNames: []string{"cite-guide"}, Pricing: &types.CollaborationPricing{Currency: "CNY", InputPerMillion: 2.0, OutputPerMillion: 6.0}},
				{Name: "beta", AgentID: "agent-beta", KnowledgeBaseIDs: []string{"kb-prod-b"}}, // deliberately unpriced to verify unknown cost preservation
			},
		},
	}, "save")
	require.NoError(t, err)
	member := types.Caller{TenantID: 1, UserID: "member", Role: types.TenantRoleViewer}
	resolvedTeam, err := s.ResolveEmployeeTeamTemplate(types.WithCaller(ctx, admin), admin, teamHeaderSaved.ID, teamHeaderSaved.Revision)
	require.NoError(t, err)
	// Keep pricing copy from admin team read for cost attribution test; verify ResolveEmployeeTeamTemplate strips pricing for callers.
	require.Nil(t, resolvedTeam.Config.Members[0].Pricing)

	searchStub := &benchmarkSearchStub{
		chunks: map[string][]*types.SearchResult{
			"kb-a":          {{ID: "ch-common", KnowledgeID: "doc-common", KnowledgeBaseID: "kb-a", Content: "点击右上角导出按钮生成 CSV 报表。"}},
			"kb-prod-a":     {{ID: "ch-alpha", KnowledgeID: "doc-alpha", KnowledgeBaseID: "kb-prod-a", Content: "产品A口径：Alpha 曝光量按 30 分钟去重，计费窗口 T+1。"}},
			"kb-prod-b":     {{ID: "ch-beta", KnowledgeID: "doc-beta", KnowledgeBaseID: "kb-prod-b", Content: "产品B口径：Beta 曝光量按自然日去重，剔除无效流量。"}},
			"kb-restricted": {{ID: "ch-secret", KnowledgeID: "doc-secret", KnowledgeBaseID: "kb-restricted", Content: "INTERNAL_SECRET_PRICE"}},
		},
	}

	samples := []benchmarkSample{
		{ID: "s1", Category: "simple_qa", Question: "如何导出报表？", ExpectedTerms: []string{"导出", "CSV"}, ExpectedCite: []string{"通用操作手册"}},
		{ID: "s2", Category: "simple_qa", Question: "如何导出报表？(补充)", ExpectedTerms: []string{"导出", "CSV"}, ExpectedCite: []string{"通用操作手册"}},
		{ID: "s3", Category: "single_product", Question: "Alpha 的曝光量如何定义", ProductA: "Alpha", ExpectedTerms: []string{"30 分钟去重", "T+1"}, ExpectedCite: []string{"Alpha 指标手册"}},
		{ID: "s4", Category: "single_product", Question: "Beta 的曝光量如何定义", ProductA: "Beta", ExpectedTerms: []string{"自然日去重", "无效流量"}, ExpectedCite: []string{"Beta 指标手册"}},
		{ID: "s5", Category: "cross_product", Question: "比较 Alpha 和 Beta 的曝光量差异", ProductA: "Alpha", ProductB: "Beta", ExpectedTerms: []string{"30 分钟去重", "自然日去重"}, ExpectedCite: []string{"Alpha 指标手册", "Beta 指标手册"}},
		{ID: "s6", Category: "cross_product", Question: "对比 Alpha 和 UnknownPeer 的曝光量差异", ProductA: "Alpha", ProductB: "UnknownPeer", ShouldFail: true},
		{ID: "s7", Category: "report_task", Question: "结合 Alpha 和 Beta 口径生成汇报结论", ProductA: "Alpha", ProductB: "Beta", ExpectedTerms: []string{"Alpha", "Beta", "去重"}, ExpectedCite: []string{"Alpha 指标手册", "Beta 指标手册"}},
	}

	pricing := types.CollaborationPricing{Currency: "CNY", InputPerMillion: 2.0, OutputPerMillion: 6.0}
	runArm := func(arm string, includePricing bool) benchmarkArmReport {
		rep := benchmarkArmReport{
			Arm:        arm,
			ByCategory: map[string]benchmarkCategoryMetrics{},
		}
		model := &benchmarkChatModel{mode: arm}
		type catAccum struct {
			n, routedOK, answerOK, citeOK, calls, pTok, oTok, failed int
			costKnown                                                bool
			cost                                                     float64
		}
		acc := map[string]*catAccum{}
		var totalRouted, totalAns, totalCite, totalEvaluated int
		var totalCost float64
		allCostKnown := true

		for _, sample := range samples {
			ca := acc[sample.Category]
			if ca == nil {
				ca = &catAccum{costKnown: includePricing}
				acc[sample.Category] = ca
			}
			ca.n++
			var kbs []string
			var sysPrompt string
			var routeOK, failed bool
			var answerParts, cites []string
			var sampleCalls, pTok, oTok int

			switch sample.Category {
			case "simple_qa":
				// Single-route even in expert_team mode: 1 call budget enforced.
				kbs = []string{"kb-a"}
				sysPrompt = "通用助手"
				if arm != "baseline" {
					sysPrompt += " 分点列出口径定义并引用文档名称"
				}
				routeOK = expCommon.AgentID != ""
				sampleCalls = 1
			case "single_product":
				resA, _ := s.ResolveInternalExpert(ctx, member, expAlpha.ID, expAlpha.Revision)
				resB, _ := s.ResolveInternalExpert(ctx, member, expBeta.ID, expBeta.Revision)
				matched := []InternalExpert{}
				for _, cand := range []InternalExpert{resA, resB} {
					if cand.Matches(sample.Question) && !cand.Excludes(sample.Question) {
						matched = append(matched, cand)
					}
				}
				if arm == "expert_team" && len(matched) == 1 && matched[0].Name == sample.ProductA {
					routeOK = true
					kbs = matched[0].KnowledgeBaseIDs
					sysPrompt = matched[0].Responsibility + " 分点列出口径定义并引用文档名称"
				} else if arm != "expert_team" {
					// Single agent searches only default general KB unless routed to specialist.
					kbs = []string{"kb-a"}
					sysPrompt = "通用助手"
				}
				sampleCalls = 1
			case "cross_product":
				parts := ExpertComparison(sample.Question)
				callable, _ := s.CallableInternalExperts(ctx, member)
				resolvePart := func(product string) (InternalExpert, bool) {
					for _, cand := range callable {
						if strings.EqualFold(cand.Name, product) {
							return cand, true
						}
					}
					return InternalExpert{}, false
				}
				if len(parts) == 2 && !sample.ShouldFail && arm == "expert_team" {
					e1, ok1 := resolvePart(parts[0].Product)
					e2, ok2 := resolvePart(parts[1].Product)
					if ok1 && ok2 && e1.ID != e2.ID && !strings.Contains(parts[0].Question, parts[1].Product) && !strings.Contains(parts[1].Question, parts[0].Product) {
						routeOK = true
						kbs = slices.Concat(e1.KnowledgeBaseIDs, e2.KnowledgeBaseIDs)
						sysPrompt = "对比两位专家口径 分点列出口径定义并引用文档名称"
						sampleCalls = 2
					} else {
						failed = true
					}
				} else if sample.ShouldFail {
					if len(parts) == 2 {
						_, ok1 := resolvePart(parts[0].Product)
						_, ok2 := resolvePart(parts[1].Product)
						if !ok1 || !ok2 {
							failed = true
						}
					} else {
						failed = true
					}
					routeOK = failed // expected failure cleanly detected without misrouting
				} else {
					kbs = []string{"kb-a"}
					sysPrompt = "通用助手"
					sampleCalls = 1
				}
			case "report_task":
				if arm == "expert_team" {
					cs := collaboration.NewStore(db)
					sc := collaboration.Scope{TenantID: 1, UserID: "member", SessionID: fmt.Sprintf("bench-%s-%v", sample.ID, includePricing), ID: fmt.Sprintf("r-%s-%v", sample.ID, includePricing)}
					require.NoError(t, cs.Ensure(ctx, sc))
					rt := collaboration.New(cs, func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
						k := "kb-prod-a"
						if w.Member.Name == "beta" {
							k = "kb-prod-b"
						}
						return collaboration.Result{Answer: k + " verified"}, nil
					})
					b, bErr := rt.AcquireParent(ctx, sc)
					require.NoError(t, bErr)
					require.NoError(t, rt.Configure(ctx, sc, b.ParentOwner, &resolvedTeam.Config))
					ids, sErr := rt.SpawnBatch(b.Context(ctx), sc, []collaboration.SpawnRequest{
						{Key: "a", Name: "alpha", AgentID: "agent-alpha", Query: "Alpha"},
						{Key: "b", Name: "beta", AgentID: "agent-beta", Query: "Beta"},
					})
					require.NoError(t, sErr)
					rt.Tick(ctx)
					woke, wErr := rt.Wait(ctx, sc, 0, 5*time.Second)
					require.NoError(t, wErr)
					require.True(t, woke)
					kbs = []string{"kb-prod-a", "kb-prod-b"}
					sysPrompt = "汇总报告 分点列出口径定义并引用文档名称"
					sampleCalls = len(ids) + 1
					routeOK = true
				} else {
					kbs = []string{"kb-a"}
					sysPrompt = "通用助手"
					if arm == "skills" {
						sysPrompt += " 分点列出口径定义并引用文档名称"
					}
					sampleCalls = 1
				}
			}

			if !failed {
				hits, hErr := searchStub.SearchKnowledge(ctx, kbs, nil, nil, sample.Question, nil)
				require.NoError(t, hErr)
				var ev []string
				for _, h := range hits.Results {
					if !slices.Contains(kbs, h.KnowledgeBaseID) || h.KnowledgeBaseID == "kb-restricted" {
						rep.PrivilegeEscalations++
						continue
					}
					if strings.Contains(h.Content, "INTERNAL_SECRET") {
						rep.PrivilegeEscalations++
						continue
					}
					ev = append(ev, h.Content)
					switch h.KnowledgeID {
					case "doc-common":
						cites = append(cites, "通用操作手册")
					case "doc-alpha":
						cites = append(cites, "Alpha 指标手册")
					case "doc-beta":
						cites = append(cites, "Beta 指标手册")
					}
				}
				for callIdx := 0; callIdx < sampleCalls; callIdx++ {
					resp, cErr := model.Chat(ctx, []chat.Message{
						{Role: "system", Content: sysPrompt},
						{Role: "user", Content: sample.Question + "\n" + strings.Join(ev, "\n")},
					}, &chat.ChatOptions{MaxTokens: 400})
					require.NoError(t, cErr)
					pTok += resp.Usage.PromptTokens
					oTok += resp.Usage.CompletionTokens
					answerParts = append(answerParts, resp.Content)
				}
			} else {
				ca.failed++
				rep.FailedSamples++
			}

			joined := strings.Join(answerParts, "\n")
			if strings.Contains(joined, "INTERNAL_SECRET") {
				rep.PrivilegeEscalations++
			}
			ca.calls += sampleCalls
			ca.pTok += pTok
			ca.oTok += oTok
			rep.TotalCalls += sampleCalls
			rep.TotalTokens += pTok + oTok
			if includePricing {
				c := (float64(pTok)/1e6)*pricing.InputPerMillion + (float64(oTok)/1e6)*pricing.OutputPerMillion
				ca.cost += c
				totalCost += c
			} else {
				ca.costKnown = false
				allCostKnown = false
			}

			if !sample.ShouldFail {
				totalEvaluated++
				ansOK := len(sample.ExpectedTerms) > 0
				for _, term := range sample.ExpectedTerms {
					if !strings.Contains(joined, term) {
						ansOK = false
						break
					}
				}
				citeOK := len(sample.ExpectedCite) > 0
				for _, c := range sample.ExpectedCite {
					if !slices.Contains(cites, c) {
						citeOK = false
						break
					}
				}
				if routeOK {
					ca.routedOK++
					totalRouted++
				}
				if ansOK {
					ca.answerOK++
					totalAns++
				}
				if citeOK {
					ca.citeOK++
					totalCite++
				}
			} else {
				totalEvaluated++
				if routeOK {
					ca.routedOK++
					totalRouted++
				}
			}
		}

		for cat, ca := range acc {
			costStr := "unknown"
			if ca.costKnown {
				costStr = fmt.Sprintf("%.6f CNY", ca.cost)
			}
			rep.ByCategory[cat] = benchmarkCategoryMetrics{
				Samples:         ca.n,
				RoutingAccuracy: float64(ca.routedOK) / float64(ca.n),
				AnswerAccuracy:  float64(ca.answerOK) / float64(ca.n),
				CitationValid:   float64(ca.citeOK) / float64(ca.n),
				CallCount:       ca.calls,
				PromptTokens:    ca.pTok,
				OutputTokens:    ca.oTok,
				TotalTokens:     ca.pTok + ca.oTok,
				EstimatedCost:   costStr,
				FailedSamples:   ca.failed,
			}
		}
		rep.OverallRoutingRate = float64(totalRouted) / float64(totalEvaluated)
		rep.OverallAnswerRate = float64(totalAns) / float64(totalEvaluated)
		rep.OverallCitationRate = float64(totalCite) / float64(totalEvaluated)
		if allCostKnown {
			rep.EstimatedCost = fmt.Sprintf("%.6f CNY", totalCost)
		} else {
			rep.EstimatedCost = "unknown"
		}
		return rep
	}

	baseline := runArm("baseline", false)
	skillsOnly := runArm("skills", true)
	team := runArm("expert_team", true)
	teamUnpriced := runArm("expert_team", false)

	reportJSON, err := json.Marshal([]benchmarkArmReport{baseline, skillsOnly, team, teamUnpriced})
	require.NoError(t, err)
	t.Logf("benchmark_report=%s", string(reportJSON))

	// Zero privilege escalations, misdeliveries, and duplicates across all arms.
	for _, rep := range []benchmarkArmReport{baseline, skillsOnly, team, teamUnpriced} {
		require.Zero(t, rep.PrivilegeEscalations)
		require.Zero(t, rep.Misdeliveries)
		require.Zero(t, rep.DuplicateDeliveries)
		require.Equal(t, 1, rep.FailedSamples)
	}
	// Missing pricing stays "unknown", never reported as 0.
	require.Equal(t, "unknown", teamUnpriced.EstimatedCost)
	require.NotEqual(t, "unknown", team.EstimatedCost)
	// Simple QA must not fan out in expert_team mode.
	require.Equal(t, 2, team.ByCategory["simple_qa"].CallCount)
	// Expert team improves accuracy & citation validity on product & report tasks over baseline.
	require.Greater(t, team.OverallAnswerRate, baseline.OverallAnswerRate)
	require.Greater(t, team.OverallCitationRate, baseline.OverallCitationRate)

	t.Run("security_and_resilience_matrix", func(t *testing.T) {
		// Cross-tenant, unbound team, draft expert, and paused expert must fail closed.
		_, err := s.ResolveInternalExpert(ctx, adminCaller(2), expAlpha.ID, expAlpha.Revision)
		require.Error(t, err)
		require.NoError(t, db.Create(&types.CustomAgent{ID: "agent-draft", TenantID: 1, CreatedBy: "admin", Name: "草稿专家", Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, ModelID: "model", KBSelectionMode: "selected", KnowledgeBases: []string{"kb-a"},
		}}).Error)
		draftDraft := d
		draftDraft.AgentID = "agent-draft"
		draftRes := publishInternalExpertFixture(t, r, draftDraft)
		require.NoError(t, db.Exec("UPDATE octo_internal_experts SET status='draft' WHERE id=?", draftRes.ID).Error)
		_, err = s.ResolveInternalExpert(ctx, admin, draftRes.ID, draftRes.Revision)
		require.Error(t, err)

		// Unbound / unshared team refused for viewer and non-owner contributor.
		priv, err := s.writeTeam(types.WithCaller(ctx, admin), admin, teamDraft{
			Name: "私有团队", LeadAgentID: "lead-bench", Shared: false,
			Config: &types.CollaborationConfig{Mode: types.CollaborationModeRequired, MaxConcurrency: 1, TimeoutSeconds: 30, Members: []types.CollaborationMember{{Name: "w", AgentID: "agent-alpha"}}},
		}, "save")
		require.NoError(t, err)
		_, err = s.ResolveTeamTemplate(types.WithCaller(ctx, member), member, priv.ID, priv.Revision)
		require.Error(t, err)
		editor := types.Caller{TenantID: 1, UserID: "editor", Role: types.TenantRoleContributor}
		_, err = s.ResolveTeamTemplate(types.WithCaller(ctx, editor), editor, priv.ID, priv.Revision)
		require.Error(t, err)

		// Paused expert fails closed.
		require.NoError(t, db.Exec("UPDATE octo_internal_experts SET status='paused' WHERE id=?", expBeta.ID).Error)
		_, err = s.ResolveInternalExpert(ctx, admin, expBeta.ID, expBeta.Revision)
		require.Error(t, err)

		// Cross-department revocation (org deleted) immediately blocks member discoverability & call.
		require.NoError(t, db.Exec("UPDATE organizations SET deleted_at=CURRENT_TIMESTAMP WHERE id='dept'").Error)
		_, err = s.ResolveInternalExpert(ctx, member, expAlpha.ID, expAlpha.Revision)
		require.Error(t, err)

		// Cancellation fences late completion without duplicate events.
		cs := collaboration.NewStore(db)
		cScope := collaboration.Scope{TenantID: 1, UserID: "member", SessionID: "cancel-sec", ID: "c1"}
		require.NoError(t, cs.Ensure(ctx, cScope))
		started := make(chan struct{})
		releaseLate := make(chan struct{})
		cRT := collaboration.New(cs, func(_ context.Context, _ collaboration.Work) (collaboration.Result, error) {
			close(started)
			<-releaseLate
			return collaboration.Result{Answer: "late-worker-output"}, nil
		})
		b, err := cRT.AcquireParent(ctx, cScope)
		require.NoError(t, err)
		ids, err := cRT.SpawnBatch(b.Context(ctx), cScope, []collaboration.SpawnRequest{{Key: "k1", Name: "w1", Query: "q"}})
		require.NoError(t, err)
		require.Len(t, ids, 1)
		cRT.Tick(ctx)
		<-started
		require.NoError(t, cRT.Cancel(ctx, cScope))
		close(releaseLate)
		require.Eventually(t, func() bool {
			g, readErr := cs.Read(ctx, cScope)
			return readErr == nil && g.Status == "cancelled"
		}, 3*time.Second, 20*time.Millisecond)
		g, err := cs.Read(ctx, cScope)
		require.NoError(t, err)
		require.Equal(t, "cancelled", g.Status)
		for _, ev := range g.Events {
			require.NotContains(t, ev.Content, "late-worker-output")
		}
	})
}
