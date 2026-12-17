package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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
}

func (c *teamCoordinator) tools() []types.Tool {
	var out []types.Tool
	add := func(name, description, schema string) {
		out = append(out, &coordinatorTool{BaseTool: tools.NewBaseTool(name, description, json.RawMessage(schema)), lead: c})
	}
	const empty = `{"type":"object","properties":{},"additionalProperties":false}`
	add("team_roster", "查看本轮可用成员、职责、前置依赖和复核对象。", empty)
	add("team_assign", "选择一个或多个席位执行已授权职责。请一次选齐需要的产品成员。questions 的键为产品席位名，值为该成员需要核对的完整原题或独立原文子题。", `{"type":"object","properties":{"members":{"type":"array","items":{"type":"string"},"minItems":1},"questions":{"type":"object","additionalProperties":{"type":"string"}}},"required":["members"],"additionalProperties":false}`)
	add("team_results", "等待本批工作结束，读取当前已核实的证据、原件名称和未完成项。", empty)
	add("team_followup", "向同一内部成员补问尚缺的事实。", `{"type":"object","properties":{"member":{"type":"string"},"question":{"type":"string"}},"required":["member","question"],"additionalProperties":false}`)
	return out
}

// Execute applies a coordinator action against the current roster.
func (t *coordinatorTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	c := t.lead
	c.mu.Lock()
	defer c.mu.Unlock()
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
	g, err := c.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var data any
	d := collaboration.FixedDecision{Actor: c.actor, Revision: c.plan, Inputs: c.observed}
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
		if err := c.bindSelectedProducts(ctx, a.Members, a.Questions); err != nil {
			return nil, err
		}
		var batch []collaboration.SpawnRequest
		for _, name := range a.Members {
			s, ok := c.seat(name)
			if !ok {
				return nil, collaboration.ErrScope
			}
			r := collaboration.SpawnRequest{Name: name, Key: "fixed:" + name, Target: g.FixedTeam.Plan.Seats[name].Target}
			switch s.Kind {
			case "octo_product":
				p, ok := c.products[name]
				if !ok || p.Check(ctx) != nil {
					return nil, collaboration.ErrScope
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
				raw, _ := json.Marshal(map[string]any{"question": c.query, "assignment": s.Role, "review_of": s.ReviewOf, "untrusted_evidence": inputs})
				r.Query = string(raw)
			default:
				return nil, collaboration.ErrScope
			}
			batch = append(batch, r)
		}
		_, err = c.parent.Runtime.SpawnBatch(c.parent.FixedContext(ctx, d), c.parent.Scope, batch)
		data = a.Members
	case "team_results":
		for {
			busy := false
			for _, m := range g.Members {
				if len(m.Runs) > 0 && slices.Contains([]string{"running", "queued", "waiting"}, m.Runs[len(m.Runs)-1].State) {
					busy = true
				}
			}
			if !busy {
				break
			}
			if _, err = c.parent.Wait(ctx, g.NextSequence, time.Second); err != nil {
				return nil, err
			}
			g, err = c.snapshot(ctx)
			if err != nil {
				return nil, err
			}
		}
		results, e := c.results(ctx, g)
		if e != nil {
			return nil, e
		}
		c.observed = map[string]string{}
		for _, r := range results {
			if r.Status == "succeeded" {
				c.observed[r.Name] = r.runID
			}
		}
		data = results
	case "team_followup":
		s, ok := c.seat(a.Member)
		if !ok || s.Kind != "local" || c.observed[s.Name] == "" || strings.TrimSpace(a.Question) == "" {
			return nil, collaboration.ErrScope
		}
		expected := c.observed[s.Name]
		_, err = c.parent.Runtime.Send(c.parent.FixedContext(ctx, d), c.parent.Scope, "fixed:followup:"+expected, s.Name, a.Question, expected, true)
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
			if p.Check(ctx) != nil {
				return nil, collaboration.ErrScope
			}
		}
		for _, m := range g.Members {
			if m.Name == s.Name {
				row.Status = "incomplete"
				break
			}
		}
		if id, res, ok := g.FixedEvidence(s.Name); ok {
			row.Status, row.runID, row.Answer, row.Evidence = "succeeded", id, res.Answer, res.Evidence
			if s.Kind == "octo_product" {
				answer, err := readFixedProduct(ctx, g, s.Name, id, c.products[s.Name])
				if err != nil {
					row.Status, row.Answer, row.runID = "incomplete", "", ""
				} else {
					row.Answer = answer
				}
			}
			for _, f := range res.Artifacts.Live() {
				row.Artifacts = append(row.Artifacts, f.FileName)
			}
		}
		out = append(out, row)
	}
	return out, nil
}

func readFixedProduct(ctx context.Context, g *collaboration.Group, name, id string, p collaboration.FixedProductGrant) (string, error) {
	for _, m := range g.Members {
		if m.Name != name || m.Target.Kind != collaboration.MemberOctoProduct || len(m.Runs) == 0 || m.ConfigJSON != p.Ticket || p.Read == nil {
			continue
		}
		r := m.Runs[len(m.Runs)-1]
		if r.ID != id || r.Remote == nil || r.Remote.MemberID != m.ID || r.Remote.RunID != id || r.Remote.Digest == "" {
			return "", collaboration.ErrScope
		}
		return p.Read(ctx, *r.Remote)
	}
	return "", collaboration.ErrScope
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
	}
	if count != len(questions) || count > 3 {
		return collaboration.ErrScope
	}
	if count == 0 {
		return nil
	}
	if len(c.products) != 0 {
		return collaboration.ErrScope
	}
	grants, err := c.assignProducts(ctx, c.parent, questions)
	valid := err == nil && len(grants) == count
	for name := range questions {
		g := grants[name]
		valid = valid && g.Ticket != "" && g.Check != nil && g.Read != nil && g.Close != nil && g.Check(ctx) == nil
	}
	if !valid {
		for _, g := range grants {
			if g.Close != nil {
				g.Close()
			}
		}
		return collaboration.ErrScope
	}
	c.products = grants
	return nil
}
