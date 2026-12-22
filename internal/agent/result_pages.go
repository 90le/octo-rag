package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

// These caps protect transient memory, not the total turn budget. Each page
// comes from the already rendered model view, never a raw provider payload.
const (
	resultPageBytes    = 8 << 10
	resultStoreBytes   = 4 << 20
	resultStoreEntries = 16
	resultLifetime     = 10 * time.Minute
)

type storedResult struct {
	body    string
	digest  [32]byte
	expires time.Time
	tool    string
	refs    types.References
	read    bool
}

type turnResults struct {
	auth             string
	mu               sync.Mutex
	tenant           uint64
	owner            types.Principal
	session, message string
	items            map[string]*storedResult
	used             int
	current          func(context.Context, types.References) bool
}

// EnableResultPages extends an already authorized read_file. Never add a new
// sandbox, tool grant, host path, or capability for a delegated worker.
func (e *AgentEngine) EnableResultPages(ctx context.Context, session, message string, current func(context.Context, types.References) bool) {
	if session == "" || message == "" || current == nil || e.toolRegistry == nil {
		return
	}
	tenant, ok := types.TenantIDFromContext(ctx)
	owner, explicit := ctx.Value(types.PrincipalContextKey).(types.Principal)
	if !ok || tenant == 0 || !explicit || !owner.Valid() {
		return
	}
	tool, err := e.toolRegistry.GetTool(agenttools.ToolReadFile)
	reader, ok := tool.(*agenttools.ReadFileTool)
	if err != nil || !ok {
		return
	}
	e.resultPages = &turnResults{tenant: tenant, owner: owner.Normalize(), auth: types.PrincipalAuthSourceFromContext(ctx), session: session, message: message, current: current, items: make(map[string]*storedResult)}
	reader.WithResultPages(e.readResultPage)
}

func (e *AgentEngine) closeResultPages() {
	if s := e.resultPages; s != nil {
		s.mu.Lock()
		s.items = nil
		s.used = 0
		s.mu.Unlock()
	}
}

func (s *turnResults) store(tool, body string, refs types.References) string {
	if s == nil || len(refs) == 0 || len(refs) > 128 || len(body) > resultStoreBytes || !utf8.ValidString(body) {
		return ""
	}
	size := len(body)
	frozen := make(types.References, 0, len(refs))
	for _, ref := range refs {
		if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" || ref.Content == "" || len(ref.MatchedImages) > 0 || len(ref.SubChunkID) > 0 || len(ref.EvidenceHandles) > 0 {
			return ""
		}
		size += len(ref.Content) + len(ref.KnowledgeID) + len(ref.ID) + len(ref.KnowledgeBaseID)
		if size > resultStoreBytes {
			return ""
		}
		frozen = append(frozen, &types.SearchResult{ID: ref.ID, KnowledgeID: ref.KnowledgeID, KnowledgeBaseID: ref.KnowledgeBaseID, Content: strings.Clone(ref.Content), ContentRevision: ref.ContentRevision})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil || len(s.items) >= resultStoreEntries || s.used+size > resultStoreBytes {
		return ""
	}
	key := "result://" + uuid.NewString()
	s.items[key] = &storedResult{body: strings.Clone(body), digest: sha256.Sum256([]byte(body)), expires: time.Now().Add(resultLifetime), tool: tool, refs: frozen}
	s.used += size
	return key
}

func resultExcerpt(body string, offset, limit int) (string, int) {
	start := 0
	for i := 0; i < offset; i++ {
		if start >= len(body) {
			return "", -1
		}
		_, size := utf8.DecodeRuneInString(body[start:])
		start += size
	}
	end := min(len(body), start+limit)
	for end < len(body) && end > start && !utf8.RuneStart(body[end]) {
		end--
	}
	page := body[start:end]
	if end == len(body) {
		return page, -1
	}
	return page, offset + utf8.RuneCountInString(page)
}

func (e *AgentEngine) resultPageLimit() int {
	if e.config != nil && e.config.MaxContextTokens > 0 {
		return min(resultPageBytes, max(256, e.config.MaxContextTokens/16))
	}
	return resultPageBytes
}

func (e *AgentEngine) modelResultPage(call types.ToolCall, body string) string {
	if call.Result == nil || !call.Result.Success {
		return body
	}
	if call.Name == agenttools.ToolReadFile && call.Result.ResultPage != "" {
		return call.Result.ResultPage
	}
	if call.Name != agenttools.ToolSearchKnowledge && call.Name != agenttools.ToolReadDocument {
		return body
	}
	limit := e.resultPageLimit()
	if len(body) <= limit {
		return body
	}
	page, next := resultExcerpt(body, 0, limit)
	key := e.resultPages.store(call.Name, body, call.Result.ResultSources)
	if key == "" {
		return strings.Clone(page) + "\n[Partial result. Narrow the original query for missing evidence.]"
	}
	return fmt.Sprintf("%s\n[Partial result. Use read_file path=%s line_offset=%d to continue this turn. Recheck missing evidence before answering.]", page, key, next)
}

func (e *AgentEngine) hasPagedEvidence() bool {
	s := e.resultPages
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, obj := range s.items {
		if obj.read {
			return true
		}
	}
	return false
}

// Recheck previously paged evidence before sending it to a provider, even
// when the page has since been folded into a summary. A stale read must not
// be repaired with a query against a broader scope.
func (e *AgentEngine) checkPagedEvidence(ctx context.Context) error {
	s := e.resultPages
	if s == nil {
		return nil
	}
	s.mu.Lock()
	var refs types.References
	for _, obj := range s.items {
		if obj.read {
			refs = append(refs, obj.refs...)
		}
	}
	s.mu.Unlock()
	if len(refs) == 0 {
		return nil
	}
	owner, explicit := ctx.Value(types.PrincipalContextKey).(types.Principal)
	tenant, _ := types.TenantIDFromContext(ctx)
	if !explicit || owner.Normalize() != s.owner || tenant != s.tenant || types.PrincipalAuthSourceFromContext(ctx) != s.auth || !s.current(ctx, refs) {
		return errors.New("paged evidence is no longer available; start a fresh authorized request")
	}
	return ctx.Err()
}

func (e *AgentEngine) readResultPage(ctx context.Context, in agenttools.ReadFileInput) *types.ToolResult {
	denied := &types.ToolResult{Error: "result page unavailable; run the original query again"}
	s := e.resultPages
	meta, ok := agenttools.ToolExecFromContext(ctx)
	owner, explicit := ctx.Value(types.PrincipalContextKey).(types.Principal)
	tenant, _ := types.TenantIDFromContext(ctx)
	if s == nil || !ok || meta == nil || !explicit || owner.Normalize() != s.owner || tenant != s.tenant || types.PrincipalAuthSourceFromContext(ctx) != s.auth ||
		meta.SessionID != s.session || meta.AssistantMessageID != s.message || meta.UserID != s.owner.StorageID() ||
		in.LineOffset < 0 || in.MaxBytes < 0 || in.Offset != 0 || in.Limit != 0 || in.Query != "" || in.Regex || ctx.Err() != nil {
		return denied
	}
	s.mu.Lock()
	obj := s.items[in.Path]
	s.mu.Unlock()
	if obj == nil || !time.Now().Before(obj.expires) || sha256.Sum256([]byte(obj.body)) != obj.digest {
		return denied
	}
	if _, err := e.toolRegistry.GetTool(obj.tool); err != nil {
		return denied
	}
	if e.recheckContext(ctx) != nil || !s.current(ctx, obj.refs) {
		return denied
	}
	limit := e.resultPageLimit()
	if in.MaxBytes > 0 {
		limit = int(min(int64(limit), in.MaxBytes))
	}
	body, next := resultExcerpt(obj.body, in.LineOffset, limit)
	if body == "" {
		return denied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items[in.Path] != obj || !time.Now().Before(obj.expires) || ctx.Err() != nil {
		return denied
	}
	obj.read = true
	message := strings.Clone(body)
	if next >= 0 {
		message += fmt.Sprintf("\n[Partial. next_line_offset=%d]", next)
	}
	return &types.ToolResult{Success: true, Output: "Read a temporary result excerpt.", ResultPage: message}
}
