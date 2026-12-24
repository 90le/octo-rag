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
	"github.com/Tencent/WeKnora/internal/models/chat"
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
	refs    []agenttools.ResultPageProof
	bytes   int
}

type turnResults struct {
	auth             string
	mu               sync.Mutex
	tenant           uint64
	owner            types.Principal
	session, message string
	items            map[string]*storedResult
	used             int
	stale            bool
	expired          map[agenttools.ResultPageProof]string
	generation       uint64
	revision         string
	scoped           bool
	current          func(context.Context, []agenttools.ResultPageProof) bool
}

// EnableResultPages extends an already authorized read_file. Never add a new
// sandbox, tool grant, host path, or capability for a delegated worker.
func (e *AgentEngine) EnableResultPages(ctx context.Context, session, message string, current func(context.Context, []agenttools.ResultPageProof) bool) {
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
	revision, scoped := types.IMOriginalsFromContext(ctx)
	e.resultPages = &turnResults{revision: revision, scoped: scoped, expired: make(map[agenttools.ResultPageProof]string), tenant: tenant, owner: owner.Normalize(), auth: types.PrincipalAuthSourceFromContext(ctx), session: session, message: message, current: current, items: make(map[string]*storedResult)}
	reader.WithResultPages(e.readResultPage)
}

func (e *AgentEngine) closeResultPages() {
	if s := e.resultPages; s != nil {
		s.mu.Lock()
		s.stale = true
		s.expired = nil
		s.generation++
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
	frozen := make([]agenttools.ResultPageProof, 0, len(refs))
	for _, ref := range refs {
		if ref == nil || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" || len(ref.MatchedImages) > 0 || len(ref.SubChunkID) > 0 || len(ref.EvidenceHandles) > 0 {
			return ""
		}
		if ref.ResultDocumentVersion != "" || ref.ResultDocumentDigest != "" {
			if ref.ID != agenttools.DocumentResultSourceID(ref.KnowledgeID) || ref.Content != "" || ref.ContentRevision != 0 ||
				ref.ResultDocumentVersion == "" || len(ref.ResultDocumentDigest) != 64 ||
				!types.ValidateDocumentPages(ref.ResultDocumentPages) {
				return ""
			}
			size += len(ref.KnowledgeID) + len(ref.ID) + len(ref.KnowledgeBaseID) + len(ref.ResultDocumentVersion) +
				len(ref.ResultDocumentDigest) + len(ref.ResultDocumentPages)
			if size > resultStoreBytes {
				return ""
			}
			frozen = append(frozen, agenttools.ResultPageProof{
				ID: ref.ID, KnowledgeID: ref.KnowledgeID, KnowledgeBaseID: ref.KnowledgeBaseID,
				DocumentVersion: ref.ResultDocumentVersion, DocumentDigest: ref.ResultDocumentDigest,
				DocumentPages: ref.ResultDocumentPages,
			})
			continue
		}
		if ref.ID == "" || ref.Content == "" {
			return ""
		}
		size += sha256.Size + len(ref.KnowledgeID) + len(ref.ID) + len(ref.KnowledgeBaseID)
		if size > resultStoreBytes {
			return ""
		}
		frozen = append(frozen, agenttools.ResultPageProof{ID: ref.ID, KnowledgeID: ref.KnowledgeID, KnowledgeBaseID: ref.KnowledgeBaseID, Digest: sha256.Sum256([]byte(ref.Content)), ContentRevision: ref.ContentRevision})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireLocked(time.Now())
	if s.items == nil || s.stale || len(s.items) >= resultStoreEntries || s.used+size > resultStoreBytes {
		return ""
	}
	key := "result://" + uuid.NewString()
	s.items[key] = &storedResult{bytes: size, body: strings.Clone(body), digest: sha256.Sum256([]byte(body)), expires: time.Now().Add(resultLifetime), tool: tool, refs: frozen}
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

func (e *AgentEngine) modelResultPage(call types.ToolCall, body string) (string, string) {
	if call.Result == nil || !call.Result.Success {
		return body, ""
	}
	if call.Name == agenttools.ToolReadFile && call.Result.ResultPage != "" {
		handle, _ := call.Args["path"].(string)
		return call.Result.ResultPage, strings.TrimSpace(handle)
	}
	if call.Name != agenttools.ToolSearchKnowledge && call.Name != agenttools.ToolReadDocument {
		return body, ""
	}
	limit := e.resultPageLimit()
	if len(body) <= limit {
		return body, ""
	}
	page, next := resultExcerpt(body, 0, limit)
	key := e.resultPages.store(call.Name, body, call.Result.ResultSources)
	if key == "" {
		// No untracked excerpt may enter the context after quota, expiry,
		// missing grants, or an unverifiable result.
		return "[Large result omitted. Narrow the original query to retrieve the required evidence.]", ""
	}
	return fmt.Sprintf("%s\n[Partial result. Use read_file path=%s line_offset=%d to continue this turn. Recheck missing evidence before answering.]", page, key, next), key
}

var errExpiredPage = errors.New("paged evidence is no longer available; start a fresh authorized request")

// A handle expiry releases the body. Keep only the version-bound proof
// for revalidating derived context at the next normal round.
func (s *turnResults) expireLocked(now time.Time) {
	for key, item := range s.items {
		if !now.Before(item.expires) {
			s.stale = true
			s.generation++
			for _, proof := range item.refs {
				if s.expired != nil {
					if len(s.expired) >= resultStoreEntries*128 {
						s.expired = nil // proof capacity exhausted: fail closed
						break
					}
					s.expired[proof] = item.tool
				}
			}
			s.used -= item.bytes
			delete(s.items, key)
		}
	}
}

// historyStep never mutates a result or slice concurrently referenced by
// event subscribers. Only the live model observation needs page material.
func historyStep(step types.AgentStep) types.AgentStep {
	copied := false
	for i, call := range step.ToolCalls {
		if call.Result == nil || (call.Result.ResultSources == nil && call.Result.ResultPage == "") {
			continue
		}
		if !copied {
			step.ToolCalls = append([]types.ToolCall(nil), step.ToolCalls...)
			copied = true
		}
		result := *call.Result
		result.ResultPage = ""
		result.ResultSources = nil
		step.ToolCalls[i].Result = &result
	}
	return step
}

func (e *AgentEngine) hasPagedEvidence() bool {
	s := e.resultPages
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stale || len(s.items) > 0 || len(s.expired) > 0
}

// Recheck previously paged evidence before sending it to a provider, even
// when the page has since been folded into a summary. A stale read must not
// be repaired with a query against a broader scope.
func (e *AgentEngine) checkPagedEvidence(ctx context.Context) error {
	return e.verifyPages(ctx, false)
}

// A fresh reasoning boundary may discard expired excerpts, but must first
// verify every source still represented by the history or its summary.
func (e *AgentEngine) refreshExpiredPages(ctx context.Context, messages []chat.Message) error {
	s := e.resultPages
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.expireLocked(time.Now())
	stale := s.stale
	generation := s.generation
	s.mu.Unlock()
	if !stale {
		return nil
	}
	if err := e.verifyPages(ctx, true); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil || s.generation != generation {
		return errExpiredPage
	}
	for i := range messages {
		m := &messages[i]
		if m.Role == "tool" && m.ResultHandle != "" && s.items[m.ResultHandle] == nil {
			m.Content = "[Temporary page expired. Repeat the original authorized query if the evidence is needed.]"
			m.ResultHandle = ""
			m.NoCheckpoint = true
		}
	}
	s.stale = false
	return nil
}

func (e *AgentEngine) verifyPages(ctx context.Context, renew bool) error {
	s := e.resultPages
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.expireLocked(time.Now())
	var refs []agenttools.ResultPageProof
	objects := make([]*storedResult, 0, len(s.items))
	for _, obj := range s.items {
		objects = append(objects, obj)
		refs = append(refs, obj.refs...)
	}
	for ref, tool := range s.expired {
		if _, err := e.toolRegistry.GetTool(tool); err != nil {
			s.mu.Unlock()
			return errExpiredPage
		}
		refs = append(refs, ref)
	}
	stale := s.stale
	gen := s.generation
	closed := s.items == nil || s.expired == nil
	s.mu.Unlock()
	if closed || (stale && !renew) {
		return errExpiredPage
	}
	for _, obj := range objects {
		if _, err := e.toolRegistry.GetTool(obj.tool); err != nil || sha256.Sum256([]byte(obj.body)) != obj.digest {
			return errExpiredPage
		}
	}
	if len(refs) == 0 {
		return nil
	}
	owner, explicit := ctx.Value(types.PrincipalContextKey).(types.Principal)
	tenant, _ := types.TenantIDFromContext(ctx)
	revision, scoped := types.IMOriginalsFromContext(ctx)
	if revision != s.revision || scoped != s.scoped || !explicit || owner.Normalize() != s.owner || tenant != s.tenant || types.PrincipalAuthSourceFromContext(ctx) != s.auth || !s.current(ctx, refs) {
		return errExpiredPage
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireLocked(time.Now())
	if s.generation != gen || (s.stale && !renew) || len(objects) != len(s.items) {
		return errExpiredPage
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
	s.expireLocked(time.Now())
	obj := s.items[in.Path]
	s.mu.Unlock()
	if obj == nil || !time.Now().Before(obj.expires) || sha256.Sum256([]byte(obj.body)) != obj.digest {
		return denied
	}
	if _, err := e.toolRegistry.GetTool(obj.tool); err != nil {
		return denied
	}
	if e.recheckContext(ctx) != nil {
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
	s.expireLocked(time.Now())
	if s.stale || s.items[in.Path] != obj || ctx.Err() != nil {
		return denied
	}
	message := strings.Clone(body)
	if next >= 0 {
		message += fmt.Sprintf("\n[Partial. next_line_offset=%d]", next)
	}
	return &types.ToolResult{Success: true, Output: "Read a temporary result excerpt.", ResultPage: message}
}
