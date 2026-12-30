package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

// These caps protect transient memory, not the total turn budget. Each page
// comes from the already rendered model view, never a raw provider payload.
const (
	resultPageBytes    = 8 << 10
	resultStoreBytes   = 16 << 20
	resultStoreEntries = 64
	resultProofLimit   = 8192
)

var errExpiredPage = errors.New("paged evidence is no longer authorized; start a fresh search")

type storedResult struct {
	body      string
	digest    [32]byte
	accessSeq uint64
	tool      string
	refs      []agenttools.ResultPageProof
	bytes     int
}

type turnResults struct {
	auth             string
	mu               sync.Mutex
	tenant           uint64
	owner            types.Principal
	session, message string
	items            map[string]*storedResult
	used             int
	accessSeq        uint64
	// Previews and summaries outlive the cached bodies. Keep the originating
	// tool for each proof and track every tool, including shared sources.
	seenProofs        map[agenttools.ResultPageProof]string
	seenTools         map[string]struct{}
	proofsUnavailable bool
	revision          string
	scoped            bool
	current           func(context.Context, []agenttools.ResultPageProof) bool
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
	e.resultPages = &turnResults{
		revision: revision, scoped: scoped, tenant: tenant, owner: owner.Normalize(),
		auth: types.PrincipalAuthSourceFromContext(ctx), session: session, message: message,
		current: current, items: make(map[string]*storedResult),
		seenProofs: make(map[agenttools.ResultPageProof]string), seenTools: make(map[string]struct{}),
	}
	reader.WithResultPages(e.readResultPage)
}

func (e *AgentEngine) closeResultPages() {
	if s := e.resultPages; s != nil {
		s.mu.Lock()
		s.proofsUnavailable = s.proofsUnavailable || len(s.seenProofs) > 0
		s.seenProofs = nil
		s.seenTools = nil
		s.current = nil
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
	if s.items == nil || s.proofsUnavailable {
		return ""
	}
	for _, proof := range frozen {
		if _, seen := s.seenProofs[proof]; seen {
			continue
		}
		if len(s.seenProofs) >= resultProofLimit {
			s.proofsUnavailable = true
			return ""
		}
		s.seenProofs[proof] = tool
	}
	s.seenTools[tool] = struct{}{}
	// A bounded scan keeps eviction deterministic without a second index.
	for len(s.items) >= resultStoreEntries || s.used+size > resultStoreBytes {
		var oldest string
		for key, item := range s.items {
			if oldest == "" || item.accessSeq < s.items[oldest].accessSeq {
				oldest = key
			}
		}
		s.used -= s.items[oldest].bytes
		delete(s.items, oldest)
	}
	key := "result://" + uuid.NewString()
	s.accessSeq++
	s.items[key] = &storedResult{
		bytes: size, body: strings.Clone(body), digest: sha256.Sum256([]byte(body)),
		tool: tool, refs: frozen, accessSeq: s.accessSeq,
	}
	s.used += size
	return key
}

func (e *AgentEngine) hasPagedEvidence() bool {
	s := e.resultPages
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proofsUnavailable || len(s.seenProofs) > 0
}

func (s *turnResults) matchesContext(ctx context.Context) bool {
	owner, explicit := ctx.Value(types.PrincipalContextKey).(types.Principal)
	tenant, ok := types.TenantIDFromContext(ctx)
	revision, scoped := types.IMOriginalsFromContext(ctx)
	return ok && tenant == s.tenant && explicit && owner.Normalize() == s.owner &&
		types.PrincipalAuthSourceFromContext(ctx) == s.auth && revision == s.revision && scoped == s.scoped
}

// checkPagedEvidence verifies the entire turn, even after compaction or LRU
// eviction. Never hold the cache mutex during a service or registry lookup.
func (e *AgentEngine) checkPagedEvidence(ctx context.Context) error {
	s := e.resultPages
	if s == nil {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if s.proofsUnavailable {
			s.mu.Unlock()
			return errExpiredPage
		}
		if len(s.seenProofs) == 0 {
			s.mu.Unlock()
			return nil
		}
		current := s.current
		refs := make([]agenttools.ResultPageProof, 0, len(s.seenProofs))
		for ref := range s.seenProofs {
			refs = append(refs, ref)
		}
		tools := make([]string, 0, len(s.seenTools))
		for tool := range s.seenTools {
			tools = append(tools, tool)
		}
		s.mu.Unlock()

		if !s.matchesContext(ctx) || current == nil || e.toolRegistry == nil {
			return errExpiredPage
		}
		for _, tool := range tools {
			if _, err := e.toolRegistry.GetTool(tool); err != nil {
				return errExpiredPage
			}
		}
		valid := current(ctx, refs)
		if err := ctx.Err(); err != nil {
			return err
		}
		if !valid {
			return errExpiredPage
		}
		// Both sets only grow until close. Retry if another observation
		// added authority requirements during verification.
		s.mu.Lock()
		unchanged := !s.proofsUnavailable && len(refs) == len(s.seenProofs) && len(tools) == len(s.seenTools)
		s.mu.Unlock()
		if unchanged {
			return nil
		}
	}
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
		// Oversized or unverifiable results cannot provide a safe continuation.
		return "[Large result omitted. Narrow the original query to retrieve the required evidence.]", ""
	}
	return fmt.Sprintf("%s\n[Partial result. Use read_file path=%s line_offset=%d to continue this turn. Recheck missing evidence before answering.]", page, key, next), key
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

func (e *AgentEngine) readResultPage(ctx context.Context, in agenttools.ReadFileInput) *types.ToolResult {
	denied := &types.ToolResult{Error: "result page unavailable; run the original query again"}
	s := e.resultPages
	meta, ok := agenttools.ToolExecFromContext(ctx)
	if s == nil || !s.matchesContext(ctx) || !ok || meta == nil ||
		meta.SessionID != s.session || meta.AssistantMessageID != s.message || meta.UserID != s.owner.StorageID() ||
		in.LineOffset < 0 || in.MaxBytes < 0 || in.Offset != 0 || in.Limit != 0 || in.Query != "" || in.Regex || ctx.Err() != nil {
		return denied
	}
	s.mu.Lock()
	obj, current := s.items[in.Path], s.current
	s.mu.Unlock()
	if obj == nil || current == nil || sha256.Sum256([]byte(obj.body)) != obj.digest {
		return denied
	}
	if _, err := e.toolRegistry.GetTool(obj.tool); err != nil {
		return denied
	}
	// recheckContext already verifies all seenProofs (including obj.refs) via
	// checkPagedEvidence; avoid running current(ctx, ...) twice per page read.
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
	// Authorization runs outside the lock. A concurrent eviction or close wins.
	if s.items[in.Path] != obj || ctx.Err() != nil {
		return denied
	}
	s.accessSeq++
	obj.accessSeq = s.accessSeq
	message := strings.Clone(body)
	if next >= 0 {
		message += fmt.Sprintf("\n[Partial. next_line_offset=%d]", next)
	}
	return &types.ToolResult{Success: true, Output: "Read a temporary result excerpt.", ResultPage: message}
}
