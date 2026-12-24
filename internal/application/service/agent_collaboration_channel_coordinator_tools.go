package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"

	"github.com/Tencent/WeKnora/internal/types"
)

type coordinatorTool struct {
	tools.BaseTool
	lead *teamCoordinator
}

type coordinatorResult struct {
	Name, Kind, Status string
	Revision           int64
	Optional           bool
	Answer, Evidence   string
	Artifacts          []string
	runID              string
	sourceProof        *types.ToolSourceProof
}

func (c *teamCoordinator) tools() []types.Tool {
	var out []types.Tool
	add := func(name, description, schema string) {
		out = append(out, &coordinatorTool{BaseTool: tools.NewBaseTool(name, description, json.RawMessage(schema)), lead: c})
	}
	const empty = `{"type":"object","properties":{},"additionalProperties":false}`
	add("team_roster", "查看本轮可用成员、职责、前置依赖和复核对象。", empty)
	add("team_assign", "选择一个或多个席位执行已授权职责。可按需追加名单内成员，重复分派同一席位须保留原任务。questions 的键为外部席位名，值为按员工意图组织的独立任务，只补充该成员需要的背景。", `{"type":"object","properties":{"members":{"type":"array","items":{"type":"string"},"minItems":1},"questions":{"type":"object","additionalProperties":{"type":"string"}}},"required":["members"],"additionalProperties":false}`)
	add("team_results", "读取已就绪成员的证据和原件名称。没有新结果时最多等待 30 秒，未完成成员可稍后继续查询。", empty)
	add("team_followup", "向已读结果的同一内部或外部成员补问缺失事实。", `{"type":"object","properties":{"member":{"type":"string"},"question":{"type":"string"}},"required":["member","question"],"additionalProperties":false}`)
	return out
}

// Execute applies a coordinator action against the current roster.
func (t *coordinatorTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	c := t.lead
	var a struct {
		Questions map[string]string `json:"questions"`
		Members   []string          `json:"members"`
		Member    string            `json:"member"`
		Question  string            `json:"question"`
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, collaboration.ErrScope
	}
	if t.Name() == "team_results" {
		results, err := c.readResults(ctx)
		if err != nil {
			return nil, coordinatorFailure{err}
		}
		raw, err := json.Marshal(results)
		return &types.ToolResult{
			Success: err == nil, Output: string(raw), SourceProof: coordinatorResultsSourceProof(results),
		}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	g, err := c.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var data any
	d := collaboration.FixedDecision{Actor: c.actor, Revision: c.plan, Inputs: c.observed, CoordinatorRunID: c.runID}
	switch t.Name() {
	case "team_roster":
		var rows []collaboration.TeamSeat
		for _, s := range c.team.Seats {
			if s.Kind == "octo_product" && c.assignProducts != nil {
				summary, ok := c.roster[s.Name]
				if !ok {
					continue
				}
				s.Role += " · " + summary
			} else if s.Kind == "octo_product" {
				p, ok := c.products[s.Name]
				if !ok || p.Check(ctx) != nil {
					continue
				}
			}
			s.Ref = ""
			rows = append(rows, s)
		}
		data = rows
	case "team_assign":
		// Keep newly bound grants private until the entire batch is admitted.
		next := &teamCoordinator{parent: c.parent, team: c.team, roster: c.roster, assignProducts: c.assignProducts, products: maps.Clone(c.products), productTasks: maps.Clone(c.productTasks)}
		defer func() {
			for name, grant := range next.products {
				if _, exists := c.products[name]; !exists {
					grant.Close()
				}
			}
		}()
		if err := next.bindSelectedProducts(ctx, a.Members, a.Questions); err != nil {
			return nil, err
		}
		var batch []collaboration.SpawnRequest
		for _, name := range a.Members {
			s, ok := c.seat(name)
			if !ok {
				return nil, collaboration.ErrScope
			}
			r := collaboration.SpawnRequest{
				Name: name, Key: "fixed:" + name, Target: g.FixedTeam.Plan.Seats[name].Target,
				Role: s.Role, DependsOn: s.Dependencies(), ExplicitPlan: true,
			}
			if s.ReviewOf != "" {
				r.ReviewOf = []string{s.ReviewOf}
			}
			switch s.Kind {
			case "octo_product":
				p, ok := next.products[name]
				if !ok || p.Check == nil {
					return nil, collaboration.ErrScope
				}
				if err := p.Check(ctx); err != nil {
					return nil, coordinatorFailure{err}
				}
				r.Config, r.Query = p.Ticket, p.Ticket
			case "local":
				w, ok := c.workers[name]
				if !ok || w.ticket == "" {
					return nil, collaboration.ErrScope
				}
				r.Config = w.ticket
				inputs := map[string]string{}
				for _, dep := range s.Dependencies() {
					id, res, ok := g.FixedEvidence(dep)
					if !ok || c.observed[dep] != id || !c.permitsInput(ctx, g, name, dep) {
						return nil, collaboration.ErrScope
					}
					if product, ok := c.products[dep]; ok {
						answer, err := readFixedProduct(ctx, g, dep, id, product)
						if err != nil {
							return nil, err
						}
						inputs[dep] = answer
					} else {
						inputs[dep] = res.Answer
					}
				}
				payload := map[string]any{"question": c.query, "assignment": s.Role, "review_of": s.ReviewOf, "untrusted_evidence": inputs}
				if goal := coordinatorRevisionGoal(g); goal != "" {
					// Internal seats receive the revised goal in their own
					// durable assignment query. External product questions
					// remain only in the authorized product ticket.
					payload["goal_revision"] = g.PlanRevision
					payload["revision_goal"] = goal
				}
				raw, _ := json.Marshal(payload)
				r.Query = string(raw)
			default:
				return nil, collaboration.ErrScope
			}
			batch = append(batch, r)
		}
		_, err = c.parent.Runtime.SpawnBatch(c.parent.FixedContext(ctx, d), c.parent.Scope, batch)
		if err == nil {
			c.products, c.productTasks = next.products, next.productTasks
			c.assignmentVersion++
		}
		data = a.Members
	case "team_followup":
		s, ok := c.seat(a.Member)
		if !ok || (s.Kind != "local" && s.Kind != "octo_product") || c.observed[s.Name] == "" || strings.TrimSpace(a.Question) == "" {
			return nil, collaboration.ErrScope
		}
		expected := c.observed[s.Name]
		query := a.Question
		var finish func(bool)
		if s.Kind == "octo_product" {
			p, ok := c.products[s.Name]
			previous, e := fixedProductHandle(g, s.Name, expected, p)
			if !ok || e != nil || p.Followup == nil || p.Check == nil {
				return nil, collaboration.ErrScope
			}
			if err := p.Check(ctx); err != nil {
				return nil, coordinatorFailure{err}
			}
			query, finish, err = p.Followup(ctx, previous, a.Question)
			if err != nil {
				return nil, coordinatorFailure{err}
			}
			if finish == nil || query == "" {
				return nil, collaboration.ErrScope
			}
		}
		_, err = c.parent.Runtime.SendWithSourceProof(
			c.parent.FixedContext(ctx, d), c.parent.Scope, "fixed:followup:"+expected,
			s.Name, query, expected, true, tools.CurrentSourceProof(ctx),
		)
		if finish != nil {
			finish(err == nil)
		}
		if err == nil {
			c.assignmentVersion++
			delete(c.observed, s.Name)
		}
		data = s.Name
	default:
		return nil, collaboration.ErrScope
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(data)
	return &types.ToolResult{Success: err == nil, Output: string(raw)}, err
}

func (c *teamCoordinator) permitsInput(ctx context.Context, g *collaboration.Group, receiver, source string) bool {
	if p, ok := c.products[source]; ok {
		return p.Check(ctx) == nil
	}
	if c.memberKBs != nil {
		from, sourceOK := c.memberKBs[source]
		to, receiverOK := c.memberKBs[receiver]
		if !sourceOK || !receiverOK {
			return false
		}
		for _, id := range from {
			if !slices.Contains(to, id) {
				return false
			}
		}
		return true
	}
	var from, to *types.CollaborationMember
	for i, m := range g.Config.Members {
		if m.Name == source {
			from = &g.Config.Members[i]
		}
		if m.Name == receiver {
			to = &g.Config.Members[i]
		}
	}
	if from == nil || to == nil || from.KnowledgeBaseIDs == nil {
		return false
	}
	for _, id := range from.KnowledgeBaseIDs {
		if !slices.Contains(to.KnowledgeBaseIDs, id) {
			return false
		}
	}
	return true
}

func (c *teamCoordinator) results(ctx context.Context, g *collaboration.Group) ([]coordinatorResult, error) {
	var out []coordinatorResult
	for _, s := range c.team.Seats {
		row := coordinatorResult{Name: s.Name, Kind: s.Kind, Revision: s.Revision, Optional: s.Optional, Status: "not_started"}
		if s.Kind == "octo_product" {
			p, ok := c.products[s.Name]
			if !ok {
				if _, available := c.roster[s.Name]; !available || len(c.products) > 0 {
					row.Status = "unavailable"
				}
				out = append(out, row)
				continue
			}
			if err := p.Check(ctx); err != nil {
				return nil, err
			}
		}
		for _, m := range g.Members {
			if m.Name == s.Name {
				row.Status = "incomplete"
				if len(m.Runs) > 0 {
					run := m.Runs[len(m.Runs)-1]
					row.runID = run.ID
					switch run.State {
					case "queued", "running", "waiting", "failed", "cancelled":
						row.Status = run.State
					}
				}
				break
			}
		}
		if id, sessionID, res, ok := g.FixedEvidenceWithSession(s.Name); ok {
			row.Status, row.runID, row.Answer, row.Evidence = "succeeded", id, res.Answer, res.Evidence
			sources, proofErr := collaboration.ValidateResultSourceProof(res, "succeeded", sessionID)
			row.sourceProof = &types.ToolSourceProof{Complete: proofErr == nil, Sources: sources}
			if s.Kind == "octo_product" {
				answer, err := readFixedProduct(ctx, g, s.Name, id, c.products[s.Name])
				if err != nil {
					return nil, err
				}
				row.Answer = answer
				row.sourceProof = &types.ToolSourceProof{Complete: false}
			}
			for _, f := range res.Artifacts.Live() {
				row.Artifacts = append(row.Artifacts, f.FileName)
			}
		}
		out = append(out, row)
	}
	return out, nil
}

func coordinatorResultsSourceProof(rows []coordinatorResult) *types.ToolSourceProof {
	proof := &types.ToolSourceProof{Complete: true}
	seen := make(map[types.ResumeSource]bool)
	for _, row := range rows {
		if row.Status != "succeeded" {
			continue
		}
		if row.sourceProof == nil {
			if row.Answer != "" || row.Evidence != "" || len(row.Artifacts) > 0 {
				return &types.ToolSourceProof{Complete: false}
			}
			continue
		}
		if !row.sourceProof.Complete {
			return &types.ToolSourceProof{Complete: false}
		}
		for _, source := range row.sourceProof.Sources {
			if seen[source] {
				continue
			}
			if len(proof.Sources) >= 4096 {
				return &types.ToolSourceProof{Complete: false}
			}
			seen[source] = true
			proof.Sources = append(proof.Sources, source)
		}
	}
	return proof
}

func readFixedProduct(ctx context.Context, g *collaboration.Group, name, id string, p collaboration.FixedProductGrant) (string, error) {
	h, err := fixedProductHandle(g, name, id, p)
	if err != nil {
		return "", err
	}
	return p.Read(ctx, h)
}

func fixedProductHandle(g *collaboration.Group, name, id string, p collaboration.FixedProductGrant) (collaboration.ExecutionHandle, error) {
	for _, m := range g.Members {
		if m.Name != name || m.Target.Kind != collaboration.MemberOctoProduct || len(m.Runs) == 0 || m.ConfigJSON != p.Ticket || p.Read == nil {
			continue
		}
		r := m.Runs[len(m.Runs)-1]
		if r.ID != id || r.Remote == nil || r.Remote.MemberID != m.ID || r.Remote.RunID != id || r.Remote.Digest == "" {
			return collaboration.ExecutionHandle{}, collaboration.ErrScope
		}
		return *r.Remote, nil
	}
	return collaboration.ExecutionHandle{}, collaboration.ErrScope
}

// bindSelectedProducts runs only after the coordinator selects the seats.
// No router or model can substitute a different recipient during binding.
func (c *teamCoordinator) bindSelectedProducts(ctx context.Context, names []string, questions map[string]string) error {
	if c.assignProducts == nil {
		if len(questions) > 0 {
			return collaboration.ErrScope
		}
		return nil
	}
	seen := map[string]bool{}
	count := 0
	fresh := map[string]string{}
	for _, name := range names {
		seat, ok := c.seat(name)
		if !ok || seen[name] {
			return collaboration.ErrScope
		}
		seen[name] = true
		if seat.Kind != "octo_product" {
			continue
		}
		if _, ok := c.roster[name]; !ok || strings.TrimSpace(questions[name]) == "" {
			return collaboration.ErrScope
		}
		count++
		if existing, bound := c.products[name]; bound {
			if existing.Check == nil || c.productTasks[name] != questions[name] {
				return collaboration.ErrScope
			}
			if err := existing.Check(ctx); err != nil {
				return coordinatorFailure{err}
			}
		} else {
			fresh[name] = questions[name]
		}
	}
	if count != len(questions) || count > collaboration.FixedProductLimit {
		return collaboration.ErrScope
	}
	if len(fresh) == 0 {
		return nil
	}
	if len(c.products)+len(fresh) > collaboration.FixedProductLimit {
		return collaboration.ErrScope
	}
	grants, err := c.assignProducts(ctx, c.parent, fresh)
	valid := err == nil && len(grants) == len(fresh)
	for name := range fresh {
		g := grants[name]
		valid = valid && g.Ticket != "" && g.Check != nil && g.Read != nil && g.Close != nil
		if valid {
			err = g.Check(ctx)
			valid = err == nil
		}
	}
	if !valid {
		for name, g := range grants {
			if _, old := c.products[name]; !old && g.Close != nil {
				g.Close()
			}
		}
		if err != nil {
			return coordinatorFailure{err}
		}
		return collaboration.ErrScope
	}
	if c.products == nil {
		c.products = map[string]collaboration.FixedProductGrant{}
	}
	if c.productTasks == nil {
		c.productTasks = map[string]string{}
	}
	maps.Copy(c.products, grants)
	maps.Copy(c.productTasks, fresh)
	return nil
}

// readResults releases the coordinator lock for mailbox waits, authorization
// and product reads. Only observations of the same assignment may be committed.
// A single fresh terminal result is enough to unblock independent follow-ups.
func (c *teamCoordinator) readResults(ctx context.Context) ([]coordinatorResult, error) {
	until := time.Now().Add(30 * time.Second)
	for {
		c.mu.Lock()
		seen := maps.Clone(c.seenRuns)
		version := c.assignmentVersion
		view := teamCoordinator{team: c.team, roster: c.roster, products: maps.Clone(c.products)}
		c.mu.Unlock()
		g, err := c.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		busy, fresh := false, false
		for _, m := range g.Members {
			if len(m.Runs) == 0 {
				continue
			}
			r := m.Runs[len(m.Runs)-1]
			switch r.State {
			case "queued", "running", "waiting":
				busy = true
			default:
				fresh = fresh || seen[m.Name] != r.ID
			}
		}
		if remaining := time.Until(until); busy && !fresh && remaining > 0 {
			// Recheck live authorization at least once a second even if the
			// mailbox remains quiet until the tool's bounded wait expires.
			if _, err = c.parent.Wait(ctx, g.NextSequence, min(remaining, time.Second)); err != nil {
				return nil, err
			}
			continue
		}
		results, err := view.results(ctx, g)
		if err != nil {
			return nil, err
		}
		latest, err := c.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		if !sameCoordinatorResults(g, latest) {
			if time.Now().Before(until) {
				continue
			}
			return nil, collaboration.ErrConflict
		}
		c.mu.Lock()
		if version != c.assignmentVersion {
			c.mu.Unlock()
			return nil, collaboration.ErrConflict
		}
		c.observed = map[string]string{}
		c.seenRuns = map[string]string{}
		for _, row := range results {
			switch row.Status {
			case "succeeded":
				c.observed[row.Name] = row.runID
				c.seenRuns[row.Name] = row.runID
			case "failed", "cancelled", "incomplete":
				c.seenRuns[row.Name] = row.runID
			}
		}
		c.mu.Unlock()
		return results, nil
	}
}

// Follow-up and retry can replace a run before posting a new mailbox event.
func sameCoordinatorResults(before, after *collaboration.Group) bool {
	if before.NextSequence != after.NextSequence || len(before.Members) != len(after.Members) {
		return false
	}
	for i, m := range before.Members {
		n := after.Members[i]
		if m.ID != n.ID || len(m.Runs) != len(n.Runs) {
			return false
		}
		if len(m.Runs) == 0 {
			continue
		}
		a, b := m.Runs[len(m.Runs)-1], n.Runs[len(n.Runs)-1]
		if a.ID != b.ID || a.State != b.State || a.CancelRequested != b.CancelRequested || a.Attempt != b.Attempt {
			return false
		}
	}
	return true
}
