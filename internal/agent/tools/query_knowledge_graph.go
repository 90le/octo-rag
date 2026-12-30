package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"gorm.io/gorm"
)

type graphConfigSummary struct {
	Nodes     []string
	Relations []string
}

var errGraphQueryPanicked = errors.New("knowledge graph query failed with an internal error")

var queryKnowledgeGraphTool = BaseTool{
	name: ToolQueryKnowledgeGraph,
	description: "Query the knowledge graph of graph-enabled knowledge bases to explore how entities relate " +
		"(for example \"relationship between Docker and Kubernetes\"). Put the entity names in query. Returns " +
		"the matching entities' relations and the chunks they were extracted from, then chunks found by text " +
		"search, with chunk://N handles.\nUse search_knowledge for ordinary text retrieval and " +
		"read_document(id=chunk://N, context=k) to read around a chunk.",
	schema: utils.GenerateSchema[QueryKnowledgeGraphInput](),
}

// QueryKnowledgeGraphInput defines the input parameters for query knowledge graph tool
type QueryKnowledgeGraphInput struct {
	KnowledgeBaseIDs []string `json:"knowledge_base_ids" jsonschema:"Array of kb://N knowledge base handles to query"`
	Query            string   `json:"query" jsonschema:"Query content (entity name or query text)"`
}

// QueryKnowledgeGraphTool queries the knowledge graph for entities and relationships
type QueryKnowledgeGraphTool struct {
	BaseTool
	knowledgeService      interfaces.KnowledgeBaseService
	scopeKnowledgeService interfaces.KnowledgeService
	searchTargets         types.SearchTargets
	scopeEnforced         bool
	graphRepo             interfaces.RetrieveGraphRepository
	chunkRepo             interfaces.ChunkRepository
	wikiScopes            []WikiScope
	recordGraph           func(context.Context, types.References) error
	recordWiki            func(context.Context, []types.WikiReadEvidence) error
	recordLinkedWiki      func(context.Context, []types.WikiReadEvidence, types.References) error
}

// WithWikiScope enables published Wiki projections for authorized KBs only.
func (t *QueryKnowledgeGraphTool) WithWikiScope(scopes []WikiScope) *QueryKnowledgeGraphTool {
	t.wikiScopes = scopes
	return t
}

// WithWikiEvidenceRecorder checks each selected page before exposing it.
func (t *QueryKnowledgeGraphTool) WithWikiEvidenceRecorder(record func(context.Context, []types.WikiReadEvidence) error) *QueryKnowledgeGraphTool {
	t.recordWiki = record
	return t
}

// WithLinkedWikiEvidenceRecorder binds a page and its exclusive graph evidence atomically.
func (t *QueryKnowledgeGraphTool) WithLinkedWikiEvidenceRecorder(record func(context.Context, []types.WikiReadEvidence, types.References) error) *QueryKnowledgeGraphTool {
	t.recordLinkedWiki = record
	return t
}

// WithGraphEvidenceRecorder binds the graph evidence before any facts are exposed.
func (t *QueryKnowledgeGraphTool) WithGraphEvidenceRecorder(record func(context.Context, types.References) error) *QueryKnowledgeGraphTool {
	t.recordGraph = record
	return t
}

// WithGraph lets the tool query the graph store for entities and relations.
// Without it the tool only has text search, which is what it used to do in
// every case: the tool never touched the graph, so a graph-only knowledge
// base always answered "no relevant graph information".
func (t *QueryKnowledgeGraphTool) WithGraph(
	graphRepo interfaces.RetrieveGraphRepository, chunkRepo interfaces.ChunkRepository,
) *QueryKnowledgeGraphTool {
	t.graphRepo = graphRepo
	t.chunkRepo = chunkRepo
	return t
}

const (
	// graphQueryMaxTerms bounds the entity-name terms sent to the graph store.
	graphQueryMaxTerms = 8
	// graphQueryMaxChunks bounds the evidence chunks displayed per knowledge base.
	graphQueryMaxChunks = 10
	// graphQueryChunkBatchSize bounds each evidence lookup, independently of the output cap.
	graphQueryChunkBatchSize = 128
	// graphQueryMaxEvidenceCandidates bounds validation work per knowledge base,
	// including candidates that are missing, disabled or outside the query scope.
	graphQueryMaxEvidenceCandidates = 512
	// graphQueryMaxRelations bounds the relations returned to the model.
	graphQueryMaxRelations = 30
)

// graphTruncation records what the caps above left out, per source. The zero
// value means nothing was dropped. A capped result must say so: a relation
// list read without a marker is the entity's whole neighbourhood to the model,
// and it then answers "X is not related to Y" from a list that never held Y.
type graphTruncation struct {
	relationsShown           int
	relationsTotal           int
	chunksShown              int
	chunksTotal              int
	termsMatched             int
	termsTotal               int
	graphTruncated           bool
	validationLimited        bool
	candidatesValidatedTotal int
}

// truncated reports whether any cap fired.
func (tr graphTruncation) truncated() bool {
	return tr.graphTruncated || tr.validationLimited || tr.relationsTotal > tr.relationsShown || tr.chunksTotal > tr.chunksShown ||
		tr.termsTotal > tr.termsMatched
}

// statement renders the block the model reads when a cap fired, and nothing
// otherwise: silence has to mean "nothing was dropped".
func (tr graphTruncation) statement() string {
	if !tr.truncated() {
		return ""
	}
	var b strings.Builder
	b.WriteString("=== ⚠️ Truncated ===\n")
	qualifier := ""
	if tr.graphTruncated {
		qualifier = "at least "
		b.WriteString("  - The graph backend stopped at its candidate cap. Relation and graph evidence counts are lower bounds. " +
			"Narrow the query before concluding that a relation is absent.\n")
	}
	if tr.validationLimited {
		qualifier = "at least "
		fmt.Fprintf(&b, "  - Graph evidence validation stopped with unchecked candidates remaining "+
			"(cap %d per knowledge base). %d candidates were validated in total. "+
			"Some candidate evidence was not checked. "+
			"Found at least %d valid in-scope evidence chunks and at least %d supported relations. "+
			"Narrow the query before concluding that a relation does not exist.\n",
			graphQueryMaxEvidenceCandidates, tr.candidatesValidatedTotal, tr.chunksTotal, tr.relationsTotal)
	}
	if tr.relationsTotal > tr.relationsShown {
		fmt.Fprintf(&b, "  - Relations: %d of %s%d shown (cap %d per query). These entities have more relations "+
			"than the ones listed below; query a single entity by name to see its neighbourhood.\n",
			tr.relationsShown, qualifier, tr.relationsTotal, graphQueryMaxRelations)
	}
	if tr.chunksTotal > tr.chunksShown {
		fmt.Fprintf(&b, "  - Graph evidence chunks: %d of %s%d shown (cap %d per knowledge base). Some of these "+
			"entities' source chunks are not part of this result.\n",
			tr.chunksShown, qualifier, tr.chunksTotal, graphQueryMaxChunks)
	}
	if tr.termsTotal > tr.termsMatched {
		fmt.Fprintf(&b, "  - Entity terms: %d of %d query words were matched against entity names (cap %d). A word "+
			"left out can hide an entity, so name the entity you mean in query.\n",
			tr.termsMatched, tr.termsTotal, graphQueryMaxTerms)
	}
	b.WriteString("\n")
	return b.String()
}

// addToData records the cap counts under the tool's Data, and only when a cap
// fired: an absent key means nothing was dropped. The model reads a view
// rebuilt from these keys, so the marker has to travel here too.
func (tr graphTruncation) addToData(data map[string]interface{}) {
	if tr.relationsTotal > tr.relationsShown || tr.validationLimited || tr.graphTruncated {
		data["relations_total"] = tr.relationsTotal
		data["relations_omitted"] = tr.relationsTotal - tr.relationsShown
	}
	if tr.chunksTotal > tr.chunksShown || tr.validationLimited || tr.graphTruncated {
		data["graph_chunks_total"] = tr.chunksTotal
		data["graph_chunks_omitted"] = tr.chunksTotal - tr.chunksShown
	}
	if tr.validationLimited {
		data["graph_validation_truncated"] = true
		data["graph_candidates_validated_total"] = tr.candidatesValidatedTotal
		data["graph_validation_limit_per_kb"] = graphQueryMaxEvidenceCandidates
	}
	if tr.graphTruncated {
		data["graph_backend_truncated"] = true
	}
	if tr.graphTruncated || tr.validationLimited {
		data["graph_chunks_total_is_lower_bound"] = true
		data["relations_total_is_lower_bound"] = true
	}
	if tr.termsTotal > tr.termsMatched {
		data["query_terms_total"] = tr.termsTotal
		data["query_terms_omitted"] = tr.termsTotal - tr.termsMatched
	}
}

// graphSearchTerms turns the query into entity-name terms, and reports how many
// candidate words the cap dropped. The graph store matches node names by
// case-sensitive substring, so the whole query only matches when it is itself
// an entity name; its words catch the entities a question mentions ("Docker 和
// Kubernetes 的关系" → Docker, Kubernetes). Words keep their case: lowercased
// terms never matched "Docker".
func graphSearchTerms(query string) (terms []string, dropped int) {
	query = strings.TrimSpace(query)
	if strings.TrimFunc(query, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }) == "" {
		return nil, 0
	}
	seen := map[string]bool{query: true}
	var tokens []string
	for _, word := range queryTerms(query) {
		if !seen[word] {
			seen[word] = true
			tokens = append(tokens, word)
		}
	}
	// Longer tokens are more specific entity candidates; sort for stability.
	sort.SliceStable(tokens, func(i, j int) bool {
		li, lj := len([]rune(tokens[i])), len([]rune(tokens[j]))
		if li != lj {
			return li > lj
		}
		return tokens[i] < tokens[j]
	})
	terms = []string{query}
	for _, token := range tokens {
		if len(terms) >= graphQueryMaxTerms {
			// Dropped, not merely deferred: an entity named by one of these
			// words is never looked up, so the count travels with the result.
			dropped++
			continue
		}
		terms = append(terms, token)
	}
	return terms, dropped
}

// WithKnowledgeScope supplies document existence/access checks for graph
// evidence. Revalidate results even when the backend scopes traversal itself.
func (t *QueryKnowledgeGraphTool) WithKnowledgeScope(
	knowledgeService interfaces.KnowledgeService,
) *QueryKnowledgeGraphTool {
	t.scopeKnowledgeService = knowledgeService
	return t
}

// NewQueryKnowledgeGraphTool creates a new query knowledge graph tool
func NewQueryKnowledgeGraphTool(
	knowledgeService interfaces.KnowledgeBaseService,
	searchTargets ...types.SearchTargets,
) *QueryKnowledgeGraphTool {
	tool := &QueryKnowledgeGraphTool{
		BaseTool:         queryKnowledgeGraphTool,
		knowledgeService: knowledgeService,
	}
	// Presence of the variadic argument — not its length — enables the Agent
	// authorization boundary, so an empty scope fails closed.
	if len(searchTargets) > 0 {
		tool.searchTargets = searchTargets[0]
		tool.scopeEnforced = true
	}
	return tool
}

// graphQueryEmbedding is local to one query. Closing done publishes all
// results, including per-KB failures, to the corresponding text searches.
type graphQueryEmbedding struct {
	done     chan struct{}
	vector   []float32
	localErr map[string]error
	err      error
}

func isLocalGraphEmbeddingFailure(err error) bool {
	return searchFailureStatus(err) == "denied" ||
		errors.Is(err, repository.ErrKnowledgeBaseNotFound) ||
		errors.Is(err, gorm.ErrRecordNotFound)
}

func (t *QueryKnowledgeGraphTool) startGraphEmbeddings(
	ctx context.Context, query string, ready []*types.KnowledgeBase, wg *sync.WaitGroup,
) map[string]*graphQueryEmbedding {
	var vectorKBs []*types.KnowledgeBase
	for _, kb := range ready {
		if kb.IsVectorEnabled() && kb.EmbeddingModelID != "" {
			vectorKBs = append(vectorKBs, kb)
		}
	}
	if len(vectorKBs) == 0 {
		return nil
	}
	var groups [][]string
	if len(vectorKBs) == 1 {
		// No model lookup is needed to group a single vector KB.
		groups = [][]string{{vectorKBs[0].ID}}
	} else {
		keys := t.knowledgeService.ResolveEmbeddingModelKeys(ctx, vectorKBs)
		groupIndex := make(map[string]int)
		for _, kb := range vectorKBs {
			key := keys[kb.ID]
			if key == "" {
				continue
			}
			i, ok := groupIndex[key]
			if !ok {
				i = len(groups)
				groupIndex[key] = i
				groups = append(groups, nil)
			}
			groups[i] = append(groups[i], kb.ID)
		}
	}

	byKB := make(map[string]*graphQueryEmbedding)
	for _, ids := range groups {
		shared := &graphQueryEmbedding{done: make(chan struct{}), localErr: make(map[string]error)}
		for _, id := range ids {
			byKB[id] = shared
		}
		wg.Go(func() {
			defer close(shared.done)
			defer RecoverGoroutine(ctx, "graph query embedding", func() {
				shared.err = errGraphQueryPanicked
			})
			for _, id := range ids {
				vec, err := t.knowledgeService.GetQueryEmbedding(ctx, id, query)
				if err != nil && isLocalGraphEmbeddingFailure(err) {
					// A deleted or revoked KB cannot use a sibling's vector.
					shared.localErr[id] = err
					continue
				}
				if err != nil {
					shared.err = err
					return
				}
				shared.vector = vec
				return
			}
		})
	}
	return byKB
}

// Execute performs the knowledge graph query with concurrent KB processing
func (t *QueryKnowledgeGraphTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	// Parse args from json.RawMessage
	var input QueryKnowledgeGraphInput
	if err := json.Unmarshal(args, &input); err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("Failed to parse args: %v", err),
		}, err
	}

	// Extract knowledge_base_ids array
	if len(input.KnowledgeBaseIDs) == 0 {
		return &types.ToolResult{
			Success: false,
			Error:   "knowledge_base_ids is required and must be a non-empty array",
		}, fmt.Errorf("knowledge_base_ids is required")
	}

	// Validate max 10 KBs
	if len(input.KnowledgeBaseIDs) > 10 {
		return &types.ToolResult{
			Success: false,
			Error:   "knowledge_base_ids must contain at most 10 KB IDs",
		}, fmt.Errorf("too many KB IDs")
	}
	if t.scopeEnforced {
		if err := validateKnowledgeBaseIDsInSearchTargets(t.searchTargets, input.KnowledgeBaseIDs); err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, err
		}
	}
	// Repeated KB IDs must not multiply the per-KB validation budget or counts.
	kbIDs := make([]string, 0, len(input.KnowledgeBaseIDs))
	seenKBIDs := make(map[string]bool, len(input.KnowledgeBaseIDs))
	for _, id := range input.KnowledgeBaseIDs {
		if !types.IMKnowledgeScopeAllows(ctx, id) {
			err := errors.New("knowledge base is outside the IM scope")
			return &types.ToolResult{Success: false, Error: err.Error()}, err
		}
		if !seenKBIDs[id] {
			seenKBIDs[id] = true
			kbIDs = append(kbIDs, id)
		}
	}
	input.KnowledgeBaseIDs = kbIDs

	query := strings.TrimSpace(input.Query)
	if query == "" {
		return &types.ToolResult{
			Success: false,
			Error:   "query is required",
		}, fmt.Errorf("invalid query")
	}

	// Concurrently query all knowledge bases
	type graphQueryResult struct {
		kbID                string
		kb                  *types.KnowledgeBase
		graphQueried        bool
		graphSkipped        bool
		graphFailed         bool
		graphWitnesses      types.References
		relationWitnesses   map[*types.GraphRelation][]string
		graphResults        []*types.SearchResult // chunks the matched entities come from
		textResults         []*types.SearchResult
		relations           []*types.GraphRelation
		extraRelations      [][3]string
		wikiPages           []types.GraphWikiPageLink
		wikiLookup          *graphLookup
		wikiIncomplete      bool
		graphUnavailable    bool
		chunksShown         int // valid evidence chunks selected for display
		chunksTotal         int // valid in-scope evidence before the display cap
		graphTruncated      bool
		validationLimited   bool
		candidatesValidated int
		warnings            []string // failures of one source while the other returned results
		err                 error
	}

	var wg sync.WaitGroup
	kbResults := make(map[string]*graphQueryResult)
	terms, termsDropped := graphSearchTerms(query)

	searchParams := types.SearchParams{
		QueryText:             query,
		MatchCount:            10,
		SkipContextEnrichment: true,
	}

	// Each worker owns one result. Only the caller writes the map.
	for _, id := range input.KnowledgeBaseIDs {
		res := &graphQueryResult{kbID: id}
		kbResults[id] = res
		wg.Go(func() {
			defer RecoverGoroutine(ctx, "graph knowledge base lookup for "+id, func() {
				res.err = errGraphQueryPanicked
			})

			// Get knowledge base to check graph configuration
			kb, err := t.knowledgeService.GetKnowledgeBaseByIDOnly(ctx, id)
			if err != nil {
				res.err = fmt.Errorf("failed to get knowledge base: %v", err)
				return
			}
			if kb == nil || kb.ID != id {
				res.err = fmt.Errorf("knowledge base %s not found", id)
				return
			}
			res.kb = kb

			// Check if graph extraction is enabled
			if kb.ExtractConfig == nil || (len(kb.ExtractConfig.Nodes) == 0 && len(kb.ExtractConfig.Relations) == 0) {
				res.err = fmt.Errorf("graph extraction not configured")
			}
		})
	}
	wg.Wait()

	var ready []*types.KnowledgeBase
	for _, id := range input.KnowledgeBaseIDs {
		if res := kbResults[id]; res.err == nil {
			ready = append(ready, res.kb)
		}
	}
	embeddings := t.startGraphEmbeddings(ctx, query, ready, &wg)
	for _, kb := range ready {
		id := kb.ID
		res := kbResults[id]
		wg.Go(func() {
			defer RecoverGoroutine(ctx, "query knowledge graph worker for "+id, func() {
				res.err = errGraphQueryPanicked
			})
			var errs []string
			lookup, err := t.queryGraph(ctx, kb, terms)
			if err != nil {
				errs = append(errs, fmt.Sprintf("graph query failed: %v", err))
			}
			if lookup.evidenceIncomplete {
				errs = append(errs, "some graph relations could not be reverified")
			}
			graphResults, graph := lookup.chunks, lookup.graph
			res.graphUnavailable = lookup.graphUnavailable
			res.graphQueried = lookup.graphQueried
			res.graphSkipped = lookup.graphSkipped
			res.graphFailed = err != nil
			res.relationWitnesses = lookup.relationWitnesses
			res.extraRelations = lookup.extraRelations
			res.wikiIncomplete = lookup.wikiIncomplete
			res.chunksShown, res.chunksTotal = lookup.chunksShown, lookup.chunksTotal
			res.graphTruncated = lookup.graphTruncated
			res.validationLimited, res.candidatesValidated = lookup.validationLimited, lookup.candidatesValidated
			var relations []*types.GraphRelation
			if graph != nil {
				relations = graph.Relation
				pages, incomplete := t.linkedWikiPages(ctx, kb, graph)
				res.wikiPages = pages
				if len(pages) > 0 {
					res.wikiLookup = &lookup
				}
				res.wikiIncomplete = lookup.wikiIncomplete || incomplete
			}
			res.graphWitnesses = lookup.witnesses
			// Text search complements the graph: relations say how entities
			// connect, text hits carry statements the extraction missed. A KB
			// with no text index returns nothing here rather than an error.
			kbSearchParams := searchParams
			searchText := true
			if shared := embeddings[id]; shared != nil {
				<-shared.done
				switch {
				case shared.localErr[id] != nil:
					errs = append(errs, fmt.Sprintf("text search failed: %v", shared.localErr[id]))
					searchText = false
				case shared.err != nil && kb.IsKeywordEnabled():
					errs = append(errs, fmt.Sprintf("text search vector match failed: %v", shared.err))
					kbSearchParams.DisableVectorMatch = true
				case shared.err != nil:
					errs = append(errs, fmt.Sprintf("text search failed: %v", shared.err))
					searchText = false
				default:
					kbSearchParams.QueryEmbedding = shared.vector
				}
			}
			var textResults []*types.SearchResult
			if searchText {
				textResults, err = t.knowledgeService.HybridSearch(ctx, id, kbSearchParams)
				if err != nil {
					errs = append(errs, fmt.Sprintf("text search failed: %v", err))
				}
			}
			if t.scopeEnforced {
				if textResults, err = filterSearchResultsInSearchTargets(
					ctx, t.searchTargets, id, textResults, t.scopeKnowledgeService,
				); err != nil {
					res.err = err
					return
				}
			}
			if res.graphUnavailable && len(textResults) == 0 {
				errs = append(errs, "graph backend unavailable")
			}
			res.graphResults, res.textResults, res.relations = graphResults, textResults, relations
			if len(errs) > 0 && len(graphResults) == 0 && len(textResults) == 0 {
				res.err = errors.New(strings.Join(errs, "; "))
			} else {
				res.warnings = errs
			}
		})
	}

	wg.Wait()

	// Collect and deduplicate results: graph evidence first (in entity
	// order), then text hits by score.
	seenChunks := make(map[string]bool)
	var errs []string
	graphConfigs := make(map[string]graphConfigSummary)
	kbCounts := make(map[string]int)
	var graphHits, textHits []*types.SearchResult
	var graphWitnesses types.References
	seenWitnesses := make(map[string]*types.SearchResult)
	conflicting := false
	anyGraphQueried, anyGraphSkipped, anyGraphFailed := false, false, false
	wikiLookups := make(map[string]*graphLookup)
	var relations []*types.GraphRelation
	var wikiPages []types.GraphWikiPageLink
	wikiIncomplete := false
	graphUnavailable := false
	seenRelations := make(map[[3]string]bool)
	chunksShown, chunksTotal := 0, 0
	validationLimited, candidatesValidatedTotal := false, 0
	graphTruncated := false

	for _, kbID := range input.KnowledgeBaseIDs {
		result := kbResults[kbID]
		graphTruncated = graphTruncated || result.graphTruncated
		graphUnavailable = graphUnavailable || result.graphUnavailable
		anyGraphQueried = anyGraphQueried || result.graphQueried
		anyGraphSkipped = anyGraphSkipped || result.graphSkipped
		anyGraphFailed = anyGraphFailed || result.graphFailed
		if result.err != nil {
			errs = append(errs, fmt.Sprintf("KB %s: %v", kbID, result.err))
			continue
		}
		for _, warning := range result.warnings {
			errs = append(errs, fmt.Sprintf("KB %s: %s", kbID, warning))
		}

		if result.kb != nil && result.kb.ExtractConfig != nil {
			graphConfigs[kbID] = summarizeGraphConfig(result.kb.ExtractConfig)
		}

		wikiPages = append(wikiPages, result.wikiPages...)
		wikiLookups[kbID] = result.wikiLookup
		wikiIncomplete = wikiIncomplete || result.wikiIncomplete
		kbCounts[kbID] = len(result.graphResults) + len(result.textResults)
		chunksShown += result.chunksShown
		chunksTotal += result.chunksTotal
		validationLimited = validationLimited || result.validationLimited
		candidatesValidatedTotal += result.candidatesValidated
		needed := make(map[string]bool)
		for _, r := range result.graphResults {
			needed[r.ID] = true
			if !seenChunks[r.ID] {
				seenChunks[r.ID] = true
				graphHits = append(graphHits, r)
			}
		}
		for _, rel := range result.relations {
			key := [3]string{rel.Node1, rel.Type, rel.Node2}
			if seenRelations[key] {
				continue
			}
			seenRelations[key] = true
			if len(relations) >= graphQueryMaxRelations {
				// Counted but not returned: the cap stays visible through
				// graphTruncation, or this subgraph reads as the whole
				// neighbourhood of every entity it mentions.
				continue
			}
			relations = append(relations, rel)
			for _, id := range result.relationWitnesses[rel] {
				needed[id] = true
			}
		}
		// Count metadata-only tails once across KBs without fetching their bodies.
		for _, key := range result.extraRelations {
			seenRelations[key] = true
		}
		for _, ref := range result.graphWitnesses {
			if !needed[ref.ID] {
				continue
			}
			if prev := seenWitnesses[ref.ID]; prev != nil {
				if prev.KnowledgeID != ref.KnowledgeID || prev.KnowledgeBaseID != ref.KnowledgeBaseID || prev.ContentRevision != ref.ContentRevision || prev.Content != ref.Content {
					conflicting = true
				}
				continue
			}
			seenWitnesses[ref.ID] = ref
			graphWitnesses = append(graphWitnesses, ref)
		}
	}
	relationsTotal := len(seenRelations)
	if len(graphWitnesses) > 0 && (conflicting || !t.bindGraphWitnesses(ctx, graphWitnesses)) {
		graphHits, relations, wikiPages, graphWitnesses = nil, nil, nil, nil
		relationsTotal, chunksShown, chunksTotal = 0, 0, 0
		validationLimited, graphTruncated = false, false
		clear(seenChunks)
		errs = append(errs, "graph evidence verification failed")
		for id, res := range kbResults {
			if res.err == nil {
				kbCounts[id] = len(res.textResults)
			}
		}
	}
	// Defer text deduplication until the graph evidence fence has succeeded.
	// A verified text hit can share an ID with a rejected graph hit.
	for _, id := range input.KnowledgeBaseIDs {
		result := kbResults[id]
		if result.err != nil {
			continue
		}
		for _, r := range result.textResults {
			if !seenChunks[r.ID] {
				seenChunks[r.ID] = true
				textHits = append(textHits, r)
			}
		}
	}
	truncation := graphTruncation{
		relationsShown:           len(relations),
		relationsTotal:           relationsTotal,
		chunksShown:              chunksShown,
		chunksTotal:              chunksTotal,
		termsMatched:             len(terms),
		termsTotal:               len(terms) + termsDropped,
		graphTruncated:           graphTruncated,
		validationLimited:        validationLimited,
		candidatesValidatedTotal: candidatesValidatedTotal,
	}

	skipped := !anyGraphQueried && !graphUnavailable && anyGraphSkipped && !anyGraphFailed
	finishGraphResult := func(data map[string]any) string {
		truncation.addToData(data)
		if graphUnavailable {
			data["graph_unavailable"] = true
		}
		if skipped {
			data["graph_not_queried"] = true
		}
		// Only the selected Wiki pages can contribute additional graph evidence.
		selection := graphWikiSelection{lookups: wikiLookups, bound: seenWitnesses, witnesses: graphWitnesses}
		notes := t.renderLinkedWikiPages(ctx, wikiPages, wikiIncomplete, data, &selection)
		if types.HasWikiGraphTrace(ctx) && len(selection.witnesses) > 0 {
			data["related_graph_evidence"] = selection.witnesses
		}
		return notes
	}
	sort.SliceStable(textHits, func(i, j int) bool {
		return textHits[i].Score > textHits[j].Score
	})
	allResults := append(graphHits, textHits...)
	relationData := make([]map[string]interface{}, 0, len(relations))
	for _, rel := range relations {
		relationData = append(relationData, map[string]interface{}{
			"source": rel.Node1, "type": rel.Type, "target": rel.Node2,
		})
	}

	if len(allResults) == 0 && len(relations) == 0 {
		// The model reads an empty result from Output alone, so failures
		// must be stated here or they read as "the graph has no such entity".
		output := "No relevant graph information found."
		if anyGraphFailed && !anyGraphQueried {
			output = "Knowledge graph query failed."
		} else if skipped {
			output = "Knowledge graph was not queried because no searchable entity terms were extracted or no authorized graph scope applied. Retry with a specific entity name."
		}
		if len(errs) > 0 {
			output += " Some knowledge bases could not be queried: " + strings.Join(errs, "; ") + "."
		}
		// "Found nothing" is also what a dropped entity term looks like, so a
		// cap that fired has to be stated on this path too.
		if truncation.truncated() {
			output += "\n\n" + truncation.statement()
		}
		data := map[string]interface{}{
			"knowledge_base_ids": input.KnowledgeBaseIDs,
			"query":              query,
			"results":            []interface{}{},
			"relations":          relationData,
			"graph_configs":      graphConfigsToData(graphConfigs),
			"graph_config":       aggregateGraphConfig(graphConfigs),
			"errors":             errs,
			"display_type":       "graph_query_results",
		}
		output += finishGraphResult(data)
		return &types.ToolResult{
			Success: true,
			Output:  output,
			Data:    data,
		}, nil
	}

	// Format output with enhanced graph information
	output := "=== Knowledge Graph Query ===\n\n"
	output += fmt.Sprintf("📊 Query: %s\n", query)
	output += fmt.Sprintf("🎯 Target Knowledge Bases: %v\n", input.KnowledgeBaseIDs)
	if truncation.validationLimited || truncation.graphTruncated {
		output += fmt.Sprintf("✓ Found at least %d supported relations; showing %d relations and %d relevant chunks "+
			"(deduplicated)\n\n", truncation.relationsTotal, len(relations), len(allResults))
	} else if truncation.relationsTotal > truncation.relationsShown {
		output += fmt.Sprintf("✓ Found %d of %d relations and %d relevant chunks (deduplicated)\n\n",
			len(relations), truncation.relationsTotal, len(allResults))
	} else {
		output += fmt.Sprintf("✓ Found %d relations and %d relevant chunks (deduplicated)\n\n",
			len(relations), len(allResults))
	}

	if len(errs) > 0 {
		output += "=== ⚠️ Partial Failures ===\n"
		for _, errMsg := range errs {
			output += fmt.Sprintf("  - %s\n", errMsg)
		}
		output += "\n"
	}

	if skipped {
		output += "Graph query skipped: no searchable entity terms were extracted or no authorized graph scope applied; results below come from text search only.\n\n"
	}
	if graphUnavailable && len(textHits) > 0 {
		output += "Graph backend unavailable. Affected knowledge bases returned text search only. Their graph relations were not queried.\n\n"
	}
	output += truncation.statement()

	if len(relations) > 0 {
		output += "=== 🔗 Relations ===\n"
		for _, rel := range relations {
			output += fmt.Sprintf("  - %s --[%s]--> %s\n", rel.Node1, rel.Type, rel.Node2)
		}
		output += "\n"
	}

	// Display graph configuration status
	hasGraphConfig := false
	output += "=== 📈 Graph Configuration Status ===\n\n"
	for kbID, config := range graphConfigs {
		hasGraphConfig = true
		output += fmt.Sprintf("Knowledge Base [%s]:\n", kbID)

		if len(config.Nodes) > 0 {
			output += fmt.Sprintf("  ✓ Entity Types (%d): %v\n", len(config.Nodes), config.Nodes)
		} else {
			output += "  ⚠️ No entity types configured\n"
		}

		if len(config.Relations) > 0 {
			output += fmt.Sprintf("  ✓ Relationship Types (%d): %v\n", len(config.Relations), config.Relations)
		} else {
			output += "  ⚠️ No relationship types configured\n"
		}
		output += "\n"
	}

	if !hasGraphConfig {
		output += "⚠️ None of the queried knowledge bases have graph extraction configured\n\n"
	}

	// Display result counts by KB
	if len(kbCounts) > 0 {
		output += "=== 📚 Knowledge Base Coverage ===\n"
		for kbID, count := range kbCounts {
			output += fmt.Sprintf("  - %s: %d results\n", kbID, count)
		}
		output += "\n"
	}

	// Display search results
	output += "=== 🔍 Query Results ===\n\n"

	formattedResults := make([]map[string]interface{}, 0, len(allResults))
	currentKB := ""

	for i, result := range allResults {
		// Group by knowledge base
		if result.KnowledgeID != currentKB {
			currentKB = result.KnowledgeID
			if i > 0 {
				output += "\n"
			}
			output += fmt.Sprintf("[Source Document: %s]\n\n", result.KnowledgeTitle)
		}

		relevanceLevel := GetRelevanceLevel(result.Score)

		output += fmt.Sprintf("Result #%d:\n", i+1)
		output += fmt.Sprintf("  📍 Relevance: %.2f (%s)\n", result.Score, relevanceLevel)
		output += fmt.Sprintf("  🔗 Match Type: %s\n", FormatMatchType(result.MatchType))
		output += fmt.Sprintf("  📄 Content: %s\n", result.Content)
		output += fmt.Sprintf("  🆔 chunk_id: %s\n\n", result.ID)

		formattedResults = append(formattedResults, map[string]interface{}{
			"result_index":      i + 1,
			"chunk_id":          result.ID,
			"chunk_index":       result.ChunkIndex,
			"chunk_type":        result.ChunkType,
			"content":           result.Content,
			"content_revision":  result.ContentRevision,
			"score":             result.Score,
			"relevance_level":   relevanceLevel,
			"knowledge_id":      result.KnowledgeID,
			"knowledge_base_id": result.KnowledgeBaseID,
			"knowledge_title":   result.KnowledgeTitle,
			"match_type":        FormatMatchType(result.MatchType),
		})
	}

	// Build structured graph data for frontend visualization
	graphData := buildGraphVisualizationData(allResults, relations)

	data := map[string]interface{}{
		"knowledge_base_ids": input.KnowledgeBaseIDs,
		"query":              query,
		"results":            formattedResults,
		"relations":          relationData,
		"count":              len(allResults),
		"kb_counts":          kbCounts,
		"graph_configs":      graphConfigsToData(graphConfigs),
		"graph_config":       aggregateGraphConfig(graphConfigs),
		"graph_data":         graphData,
		"has_graph_config":   hasGraphConfig,
		"errors":             errs,
		"display_type":       "graph_query_results",
	}
	output += finishGraphResult(data)

	return &types.ToolResult{
		Success: true,
		Output:  output,
		Data:    data,
	}, nil
}

// An IM call must have a live team binding or a trace before any recorder runs.
func graphEvidenceContext(ctx context.Context) (team, allowed bool) {
	binding, _ := collaboration.EvidenceBinding(ctx)
	team = binding != nil && binding.Runtime != nil
	_, scoped := types.IMOriginalsFromContext(ctx)
	im := scoped || types.HasIMKnowledgeScope(ctx) || types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceIM
	return team, !im || team || types.HasWikiGraphTrace(ctx)
}

func (t *QueryKnowledgeGraphTool) bindGraphWitnesses(ctx context.Context, refs types.References) bool {
	team, allowed := graphEvidenceContext(ctx)
	if !allowed {
		return false
	}
	if t.recordGraph != nil {
		return t.recordGraph(ctx, refs) == nil
	}
	return !team
}

func (t *QueryKnowledgeGraphTool) bindLinkedWiki(ctx context.Context, ev types.WikiReadEvidence, exclusive types.References) bool {
	if _, allowed := graphEvidenceContext(ctx); !allowed {
		return false
	}
	wiki := []types.WikiReadEvidence{ev}
	if len(exclusive) > 0 && t.recordLinkedWiki != nil {
		return t.recordLinkedWiki(ctx, wiki, exclusive) == nil
	}
	if t.recordWiki != nil && t.recordWiki(ctx, wiki) != nil {
		return false
	}
	return len(exclusive) == 0 || t.bindGraphWitnesses(ctx, exclusive)
}

// graphLookup contains a validated graph and the evidence selected for display.
// The counts describe valid in-scope evidence before and after the display cap.
// They are lower bounds when the candidate validation limit stopped the scan.
type graphLookup struct {
	extraRelations      [][3]string
	graphSkipped        bool
	evidenceIncomplete  bool
	live                map[string]*types.SearchResult
	graphQueried        bool
	witnesses           types.References
	relationWitnesses   map[*types.GraphRelation][]string
	graphUnavailable    bool
	wikiIncomplete      bool
	graph               *types.GraphData
	graphTruncated      bool
	chunks              []*types.SearchResult
	chunksShown         int
	chunksTotal         int
	validationLimited   bool
	candidatesValidated int
}

// Use the same per-target resolution as filterSearchResultsInSearchTargets.
// A resolved document list must never expand back into the original tag.
func graphScopeForKB(targets types.SearchTargets, kbID string) types.GraphSearchScope {
	scope := types.GraphSearchScope{Restricted: true}
	for _, target := range targets {
		if target == nil || target.KnowledgeBaseID != kbID {
			continue
		}
		if searchTargetIsWholeKB(target) {
			return types.GraphSearchScope{}
		}
		docs, tags := searchTargetScope(target)
		scope.KnowledgeIDs = append(scope.KnowledgeIDs, docs...)
		scope.TagIDs = append(scope.TagIDs, tags...)
	}
	scope.KnowledgeIDs = dedupNonEmptyStrings(scope.KnowledgeIDs)
	scope.TagIDs = dedupNonEmptyStrings(scope.TagIDs)
	return scope
}

// queryGraph looks the query's entity terms up in kbID's graph and returns
// up to ten valid evidence chunks and relations backed by validated evidence.
// Empty terms or denied scope skip lookup. A missing store or nil graph
// marks an unavailable backend even when text search succeeds.
func (t *QueryKnowledgeGraphTool) queryGraph(
	ctx context.Context, kb *types.KnowledgeBase, terms []string,
) (graphLookup, error) {
	kbID := kb.ID
	if len(terms) == 0 {
		return graphLookup{graphSkipped: true}, nil
	}
	if t.scopeEnforced {
		scope := graphScopeForKB(t.searchTargets, kbID)
		if scope.Restricted && len(scope.KnowledgeIDs) == 0 && len(scope.TagIDs) == 0 {
			return graphLookup{graphSkipped: true}, nil
		}
		ctx = types.WithGraphSearchScope(ctx, scope)
	}
	if t.graphRepo == nil {
		return graphLookup{graphUnavailable: true}, nil
	}
	ns := types.NameSpace{KnowledgeBase: kbID}
	var graph *types.GraphData
	var lookup graphLookup
	if repo, ok := t.graphRepo.(types.GraphTraversalRepository); ok {
		candidates, err := repo.SearchNodeWithMetadata(ctx, ns, terms)
		if err != nil {
			return lookup, err
		}
		if candidates != nil {
			graph = candidates.Graph
			lookup.graphTruncated = len(candidates.TruncationReasons) > 0
		}
	} else {
		var err error
		graph, err = t.graphRepo.SearchNode(ctx, ns, terms)
		if err != nil {
			return lookup, err
		}
	}
	if graph == nil {
		lookup.graphUnavailable = true
		return lookup, nil
	}
	lookup.graphQueried = true
	if seeds, ok := t.graphRepo.(types.GraphWikiSeedRepository); ok && kb.IsGraphEnabled() && kb.IsWikiEnabled() {
		if scope, allowed := fusionScope(t.searchTargets, t.wikiScopes, kbID); allowed {
			nodes, more, err := seeds.WikiSeedNodes(types.WithGraphSearchScope(ctx, scope), ns, terms)
			lookup.wikiIncomplete = err != nil
			lookup.graphTruncated = lookup.graphTruncated || more
			if err == nil && len(nodes) > 0 {
				seen := make(map[string]bool)
				for _, n := range graph.Node {
					if n != nil {
						seen[n.ID] = true
					}
				}
				for _, n := range nodes {
					if n != nil && !seen[n.ID] {
						graph.Node = append(graph.Node, n)
						seen[n.ID] = true
					}
				}
			}
		}
	}
	return t.validateGraph(ctx, kbID, graph, lookup)
}

// Both graph entry points must recheck the same chunks and source documents.
func (t *QueryKnowledgeGraphTool) validateGraph(ctx context.Context, kbID string, graph *types.GraphData, lookup graphLookup) (graphLookup, error) {
	if graph == nil {
		return lookup, nil
	}
	chunkIDs := make([]string, 0, graphQueryMaxEvidenceCandidates)
	seen := make(map[string]bool)
	validationLimited := false
candidateLoop:
	for _, node := range graph.Node {
		if node == nil {
			continue
		}
		for _, id := range node.Chunks {
			if id != "" && !seen[id] {
				if len(chunkIDs) == graphQueryMaxEvidenceCandidates {
					validationLimited = true
					break candidateLoop
				}
				seen[id] = true
				chunkIDs = append(chunkIDs, id)
			}
		}
	}
	if len(chunkIDs) == 0 {
		lookup.evidenceIncomplete = len(graph.Relation) > 0
		lookup.graph = &types.GraphData{}
		return lookup, nil
	}
	if t.chunkRepo == nil {
		return lookup, fmt.Errorf("chunk repository is unavailable for graph evidence validation")
	}
	// Validate a bounded prefix before limiting displayed text. Evidence beyond
	// the tenth candidate can support an edge, but unchecked evidence never can.
	// Content is fetched for display IDs and surviving relation witnesses only.
	var evidence []*types.SearchResult
	selected := make([]*types.SearchResult, 0, graphQueryMaxChunks)
	for start := 0; start < len(chunkIDs); start += graphQueryChunkBatchSize {
		end := min(start+graphQueryChunkBatchSize, len(chunkIDs))
		batch, err := t.graphEvidenceBatch(ctx, kbID, chunkIDs[start:end])
		if err != nil {
			// Never return an unchecked graph, including after a later batch fails.
			return lookup, err
		}
		for _, result := range batch {
			evidence = append(evidence, result)
			if len(selected) < graphQueryMaxChunks {
				selected = append(selected, result)
			}
		}
	}
	results, err := t.graphEvidenceResults(ctx, kbID, selected)
	if err != nil {
		return lookup, err
	}
	// A selected chunk can disappear or become disabled between metadata and
	// content reads. Remove it from endpoint evidence as well as the display.
	if len(results) < len(selected) {
		missing := make(map[string]bool, len(selected))
		for _, result := range selected {
			missing[result.ID] = true
		}
		for _, result := range results {
			delete(missing, result.ID)
		}
		kept := evidence[:0]
		for _, result := range evidence {
			if !missing[result.ID] {
				kept = append(kept, result)
			}
		}
		evidence = kept
	}
	lookup.live = make(map[string]*types.SearchResult, len(evidence))
	for _, ref := range evidence {
		lookup.live[ref.ID] = ref
	}
	validated := *graph
	if _, fusion := t.graphRepo.(types.GraphWikiFusionRepository); fusion {
		validated.Node = nodesBackedBy(graph, evidence, true)
		validated.Relation = relationsForNodes(graph.Relation, validated.Node)
	} else {
		validated.Relation = relationsBackedBy(graph, evidence)
	}
	if _, native := t.graphRepo.(graphRelationProofReader); native && len(validated.Relation) != len(graph.Relation) {
		lookup.evidenceIncomplete = true
	}
	lookup.witnesses = append(types.References(nil), results...)
	if len(validated.Relation) > 0 {
		t.hydrateRelationWitnesses(ctx, kbID, &validated, &lookup)
	}
	lookup.graph, lookup.chunks = &validated, results
	lookup.chunksShown, lookup.chunksTotal = len(results), len(evidence)
	lookup.validationLimited, lookup.candidatesValidated = validationLimited, len(chunkIDs)
	return lookup, nil
}

// Native graph instances have exact relation provenance. Endpoint lists
// alone cannot distinguish a supporting chunk from a mere co-mention.
type graphRelationProofReader interface {
	GraphRelationProofs(context.Context, types.NameSpace, []string) (map[string]types.GraphWikiProof, error)
}

func (t *QueryKnowledgeGraphTool) hydrateRelationWitnesses(ctx context.Context, kbID string, graph *types.GraphData, lookup *graphLookup) {
	var proofs map[string]types.GraphWikiProof
	if repo, ok := t.graphRepo.(graphRelationProofReader); ok {
		ids := make([]string, 0, len(graph.Relation))
		for _, r := range graph.Relation {
			ids = append(ids, r.ID)
		}
		var err error
		proofs, err = repo.GraphRelationProofs(ctx, types.NameSpace{KnowledgeBase: kbID}, ids)
		if err != nil || proofs == nil {
			graph.Relation = nil
			lookup.evidenceIncomplete = true
			return
		}
	}
	live := lookup.live
	hydrated := make(map[string]*types.SearchResult)
	for _, ref := range lookup.witnesses {
		hydrated[ref.ID] = ref
	}
	nodes := make(map[string][]string)
	rawChunks := make(map[string][]string)
	nameOverflow := make(map[string]bool)
	chunkOverflow := make(map[string]bool)
	for _, n := range graph.Node {
		if n == nil {
			continue
		}
		// Only the unfiltered list can establish completeness of a legacy edge.
		rawChunks[n.ID] = dedupNonEmptyStrings(n.Chunks)
		nameOverflow[n.ID] = utf8.RuneCountInString(n.Name) > types.GraphSearchMaxNameRunes
		chunkOverflow[n.ID] = len(n.Chunks) > types.GraphSearchMaxEvidence ||
			slices.ContainsFunc(n.Chunks, func(id string) bool { return id == "" || len(id) > 128 })
		for _, id := range rawChunks[n.ID] {
			if ref := live[id]; ref != nil && (proofs == nil || ref.KnowledgeID == n.KnowledgeID) {
				nodes[n.ID] = append(nodes[n.ID], id)
			}
		}
	}
	// Distinct, metadata-eligible triples count towards the total even
	// when they fall outside the display budget. Duplicates are not failures.
	type candidate struct {
		rel *types.GraphRelation
		ids []string
	}
	var eligible []candidate
	seen := make(map[[3]string]bool)
	for _, rel := range graph.Relation {
		source, target := nodes[rel.SourceID], nodes[rel.TargetID]
		proof, ok := proofs[rel.ID]
		if len(source) == 0 || len(target) == 0 || nameOverflow[rel.SourceID] || nameOverflow[rel.TargetID] ||
			utf8.RuneCountInString(rel.Type) > 128 || (proofs != nil && !ok) {
			lookup.evidenceIncomplete = true
			continue
		}
		var ids []string
		switch {
		case proof.ChunkID != "":
			if !slices.Contains(source, proof.ChunkID) || !slices.Contains(target, proof.ChunkID) {
				lookup.evidenceIncomplete = true
				continue
			}
			ids = []string{proof.ChunkID}
		case proofs != nil:
			// A legacy native edge is only valid while both complete endpoints survive.
			if chunkOverflow[rel.SourceID] || chunkOverflow[rel.TargetID] ||
				len(source) != len(rawChunks[rel.SourceID]) || len(target) != len(rawChunks[rel.TargetID]) {
				lookup.evidenceIncomplete = true
				continue
			}
			ids = dedupNonEmptyStrings(append(slices.Clone(source), target...))
		default:
			ids = endpointWitnesses(source, target, hydrated, t.recordGraph != nil || types.HasWikiGraphTrace(ctx))
		}
		key := [3]string{rel.Node1, rel.Type, rel.Node2}
		if !seen[key] {
			seen[key] = true
			eligible = append(eligible, candidate{rel, ids})
		}
	}
	lookup.relationWitnesses = make(map[*types.GraphRelation][]string)
	kept := make([]*types.GraphRelation, 0, min(len(eligible), graphQueryMaxRelations))
	added := make(map[string]bool)
	for _, ref := range lookup.witnesses {
		added[ref.ID] = true
	}
	for len(eligible) > 0 && len(kept) < graphQueryMaxRelations {
		n := min(len(eligible), graphQueryMaxRelations-len(kept))
		batch := eligible[:n]
		eligible = eligible[n:]
		var pending types.References
		for _, item := range batch {
			for _, id := range item.ids {
				if _, attempted := hydrated[id]; !attempted {
					hydrated[id] = nil
					pending = append(pending, live[id])
				}
			}
		}
		// A legacy edge can require several chunks. Bound individual reads too.
		for ids := range slices.Chunk(pending, graphQueryChunkBatchSize) {
			rows, err := t.graphEvidenceResults(ctx, kbID, ids)
			if err != nil {
				continue
			}
			for _, row := range rows {
				hydrated[row.ID] = row
			}
		}
		for _, item := range batch {
			valid := len(item.ids) > 0
			for _, id := range item.ids {
				if hydrated[id] == nil || (proofs != nil && hydrated[id].ContentRevision != proofs[item.rel.ID].ContentRevision) {
					valid = false
					break
				}
			}
			if !valid {
				lookup.evidenceIncomplete = true
				continue
			}
			kept = append(kept, item.rel)
			lookup.relationWitnesses[item.rel] = item.ids
			for _, id := range item.ids {
				if !added[id] {
					lookup.witnesses = append(lookup.witnesses, hydrated[id])
					added[id] = true
				}
			}
		}
	}
	for _, item := range eligible {
		rel := item.rel
		lookup.extraRelations = append(lookup.extraRelations, [3]string{rel.Node1, rel.Type, rel.Node2})
	}
	graph.Relation = kept
}

// Older adapters provide only endpoint evidence. Prefer an already loaded
// witness. For delivery, use a shared chunk or bind both endpoints.
func endpointWitnesses(source, target []string, hydrated map[string]*types.SearchResult, delivery bool) []string {
	common := ""
	for _, id := range source {
		if slices.Contains(target, id) {
			if hydrated[id] != nil {
				return []string{id}
			}
			if common == "" {
				common = id
			}
		}
	}
	if !delivery {
		for _, ids := range [][]string{source, target} {
			for _, id := range ids {
				if hydrated[id] != nil {
					return []string{id}
				}
			}
		}
	}
	if common != "" {
		return []string{common}
	}
	return []string{source[0], target[0]}
}

// graphEvidenceBatch resolves live, enabled, accessible evidence in candidate
// order. Scope filtering happens before the caller applies its presentation cap.
func (t *QueryKnowledgeGraphTool) graphEvidenceBatch(
	ctx context.Context, kbID string, chunkIDs []string,
) ([]*types.SearchResult, error) {
	// The graph namespace is the knowledge base, which the caller already
	// authorized; a chunk ID is only trusted when its row belongs to it.
	chunks, err := t.chunkRepo.ListChunkEvidenceByIDOnly(ctx, chunkIDs)
	if err != nil {
		return nil, fmt.Errorf("failed to load graph evidence chunks: %w", err)
	}
	byID := make(map[string]*types.Chunk, len(chunks))
	knowledgeIDs := make([]string, 0, len(chunks))
	for _, c := range chunks {
		if c != nil && c.KnowledgeBaseID == kbID && c.IsEnabled {
			byID[c.ID] = c
			knowledgeIDs = append(knowledgeIDs, c.KnowledgeID)
		}
	}
	titles, err := t.knowledgeTitles(ctx, kbID, knowledgeIDs)
	if err != nil {
		return nil, err
	}
	results := make([]*types.SearchResult, 0, len(byID))
	for _, id := range chunkIDs {
		c := byID[id]
		if c == nil {
			continue
		}
		// A chunk can outlive its soft-deleted document. Only documents returned
		// by the shared-access lookup can establish valid evidence.
		if _, exists := titles[c.KnowledgeID]; !exists {
			continue
		}
		results = append(results, &types.SearchResult{
			ID:              c.ID,
			KnowledgeID:     c.KnowledgeID,
			KnowledgeBaseID: c.KnowledgeBaseID,
			KnowledgeTitle:  titles[c.KnowledgeID],
			MatchType:       types.MatchTypeGraph,
		})
	}
	if t.scopeEnforced {
		return filterSearchResultsInSearchTargets(ctx, t.searchTargets, kbID, results, t.scopeKnowledgeService)
	}
	return results, nil
}

// graphEvidenceResults hydrates only the already validated display candidates.
func (t *QueryKnowledgeGraphTool) graphEvidenceResults(
	ctx context.Context, kbID string, selected []*types.SearchResult,
) ([]*types.SearchResult, error) {
	if len(selected) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(selected))
	for _, result := range selected {
		ids = append(ids, result.ID)
	}
	chunks, err := t.chunkRepo.ListChunksByIDOnly(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to load graph evidence content: %w", err)
	}
	byID := make(map[string]*types.Chunk, len(chunks))
	for _, chunk := range chunks {
		if chunk != nil && chunk.KnowledgeBaseID == kbID && chunk.IsEnabled && !chunk.DeletedAt.Valid && (chunk.IndexStatus == "" || chunk.IndexStatus == "ready") {
			byID[chunk.ID] = chunk
		}
	}
	results := make([]*types.SearchResult, 0, len(selected))
	for _, metadata := range selected {
		chunk := byID[metadata.ID]
		if chunk == nil || chunk.KnowledgeID != metadata.KnowledgeID {
			continue
		}
		result := *metadata
		result.ContentRevision = chunk.ContentRevision
		result.Content = chunk.Content
		result.ChunkIndex = chunk.ChunkIndex
		result.ChunkType = string(chunk.ChunkType)
		result.ParentChunkID = chunk.ParentChunkID
		results = append(results, &result)
	}
	return results, nil
}

// knowledgeTitles returns only documents eligible to support an answer.
// Missing document services fail closed rather than accepting unchecked chunks.
func (t *QueryKnowledgeGraphTool) knowledgeTitles(ctx context.Context, kbID string, ids []string) (map[string]string, error) {
	titles := make(map[string]string, len(ids))
	ids = dedupNonEmptyStrings(ids)
	if len(ids) == 0 {
		return titles, nil
	}
	if t.scopeKnowledgeService == nil {
		return nil, fmt.Errorf("knowledge service is unavailable for graph evidence validation")
	}
	tenantID, _ := types.TenantIDFromContext(ctx)
	knowledges, err := t.scopeKnowledgeService.GetKnowledgeBatchWithSharedAccess(ctx, tenantID, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to load documents: %w", err)
	}
	for _, k := range knowledges {
		if types.IsCurrentReferenceDocument(k) && k.KnowledgeBaseID == kbID {
			titles[k.ID] = k.Title
		}
	}
	return titles, nil
}

// relationsBackedBy checks the actual endpoint instances against scoped evidence.
// A same-named entity in another document cannot establish a relation's scope.
func relationsBackedBy(graph *types.GraphData, evidence []*types.SearchResult) []*types.GraphRelation {
	if graph == nil || len(evidence) == 0 {
		return nil
	}
	// Legacy adapters do not guarantee document-scoped node identities.
	return relationsForNodes(graph.Relation, nodesBackedBy(graph, evidence, false))
}

func nodesBackedBy(graph *types.GraphData, evidence []*types.SearchResult, checkDocument bool) []*types.GraphNode {
	allowedChunks := make(map[string]string, len(evidence))
	for _, r := range evidence {
		if r != nil {
			allowedChunks[r.ID] = r.KnowledgeID
		}
	}
	var nodes []*types.GraphNode
	for _, node := range graph.Node {
		if node == nil || node.ID == "" {
			continue
		}
		for _, id := range node.Chunks {
			if doc, ok := allowedChunks[id]; ok && (!checkDocument || node.KnowledgeID == "" || node.KnowledgeID == doc) {
				nodes = append(nodes, node)
				break
			}
		}
	}
	return nodes
}

func relationsForNodes(edges []*types.GraphRelation, nodes []*types.GraphNode) []*types.GraphRelation {
	allowed := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		allowed[node.ID] = true
	}
	var relations []*types.GraphRelation
	for _, rel := range edges {
		if rel != nil && allowed[rel.SourceID] && allowed[rel.TargetID] {
			relations = append(relations, rel)
		}
	}
	return relations
}

func (t *QueryKnowledgeGraphTool) linkedWikiPages(ctx context.Context, kb *types.KnowledgeBase, graph *types.GraphData) ([]types.GraphWikiPageLink, bool) {
	repo, ok := t.graphRepo.(types.GraphWikiFusionRepository)
	if !ok || !kb.IsWikiEnabled() || !kb.IsGraphEnabled() || len(graph.Node) == 0 {
		return nil, false
	}
	scope, ok := fusionScope(t.searchTargets, t.wikiScopes, kb.ID)
	if !ok {
		return nil, false
	}
	ctx = types.WithGraphSearchScope(ctx, scope)
	ids := make([]string, 0, len(graph.Node))
	for _, node := range graph.Node {
		ids = append(ids, node.ID)
	}
	links, err := repo.LinkedWikiPagesForEntities(ctx, types.NameSpace{KnowledgeBase: kb.ID}, ids, 0)
	if err != nil {
		return nil, true
	}
	// Filter the owner and publication state before batching any source reads.
	pages := make([]*types.WikiPage, 0, len(links))
	candidates := make([]types.GraphWikiPageLink, 0, len(links))
	var idsForScope []string
	for _, p := range links {
		if p.Status != types.WikiPageStatusPublished || p.Slug == "index" || p.PageType == types.WikiPageTypeIndex ||
			p.KnowledgeBaseID != kb.ID || p.TenantID != kb.TenantID {
			continue
		}
		page := &types.WikiPage{
			TenantID: p.TenantID, KnowledgeBaseID: p.KnowledgeBaseID, Status: p.Status,
			PageType: p.PageType, SourceRefs: p.SourceRefs, UpdatedAt: p.UpdatedAt,
		}
		pages = append(pages, page)
		candidates = append(candidates, p)
		idsForScope = append(idsForScope, page.SourceKnowledgeIDs()...)
	}
	idsForScope = dedupNonEmptyStrings(idsForScope)
	docs := t.scopeKnowledgeService
	var cached *graphWikiDocuments
	if len(idsForScope) > 0 {
		if docs == nil {
			return nil, true
		}
		cached = &graphWikiDocuments{KnowledgeService: docs, byID: make(map[string]*types.Knowledge, len(idsForScope))}
		for batch := range slices.Chunk(idsForScope, graphQueryChunkBatchSize) {
			rows, err := docs.GetKnowledgeBatch(ctx, kb.TenantID, batch)
			if err != nil {
				return nil, true
			}
			for _, doc := range rows {
				if doc != nil && doc.TenantID == kb.TenantID && doc.KnowledgeBaseID == kb.ID {
					cached.byID[doc.ID] = doc
				}
			}
		}
		docs = cached
	}
	current, err := currentWikiPages(ctx, kb.ID, docs, pages)
	if err != nil {
		return nil, true
	}
	var fetchTags knowledgeTagsFetcher
	if len(scope.TagIDs) > 0 && len(idsForScope) > 0 {
		tags := make(map[string][]*types.KnowledgeTag, len(idsForScope))
		var tagErr error
		for batch := range slices.Chunk(idsForScope, graphQueryChunkBatchSize) {
			rows, err := docs.GetKnowledgeTags(ctx, batch)
			if err != nil {
				tagErr = err
				break
			}
			for _, id := range batch {
				tags[id] = rows[id]
			}
		}
		fetchTags = func(context.Context, []string) (map[string][]*types.KnowledgeTag, error) { return tags, tagErr }
	}
	grant := WikiScope{KnowledgeBaseID: kb.ID, KnowledgeIDs: scope.KnowledgeIDs, TagIDs: scope.TagIDs}
	incomplete := false
	var result []types.GraphWikiPageLink
	for i, page := range pages {
		if !current[page] {
			continue
		}
		allowed, err := pagePassesWikiScope(ctx, page, grant, fetchTags)
		if err != nil {
			incomplete = true
			continue
		}
		if allowed {
			result = append(result, candidates[i])
		}
	}
	return result, incomplete
}

// Keep candidate metadata separate from the graph facts already bound for
// delivery. This state belongs to one Execute call, across all requested KBs.
type graphWikiSelection struct {
	lookups   map[string]*graphLookup
	bound     map[string]*types.SearchResult
	witnesses types.References
}

// Resolve a page only after it has a display slot. An empty exclusive set
// is valid when all surviving mentions are already bound.
func (t *QueryKnowledgeGraphTool) wikiPageWitnesses(ctx context.Context, page *types.GraphWikiPageLink, selection *graphWikiSelection) (exclusive types.References, ok, incomplete bool) {
	kb := page.KnowledgeBaseID
	lookup := selection.lookups[kb]
	if lookup == nil || lookup.graph == nil {
		return nil, false, true
	}
	native := len(page.MentionProofs) > 0
	hydrated := make(map[string]*types.SearchResult)
	if !native {
		// Adapters without snapshot proofs can reuse hydrated, scoped rows.
		for _, ref := range lookup.witnesses {
			hydrated[ref.ID] = ref
		}
		for id, ref := range selection.bound {
			if ref.KnowledgeBaseID == kb {
				hydrated[id] = ref
			}
		}
	}
	wanted := make(map[string]bool)
	for _, name := range page.MatchedEntities {
		wanted[name] = true
	}
	var remaining []*types.GraphNode
	for _, node := range lookup.graph.Node {
		if node != nil && (len(wanted) == 0 || wanted[node.Name]) {
			remaining = append(remaining, node)
		}
	}
	matched := make(map[string]bool)
	used := make(map[string]bool)
	for len(remaining) > 0 {
		var pending types.References
		var retry []*types.GraphNode
		requested := make(map[string]bool)
		for _, node := range remaining {
			proof, proven := page.MentionProofs[node.Name]
			if native && !proven {
				continue
			}
			var next, witness *types.SearchResult
			for _, id := range node.Chunks {
				if native && id != proof.ChunkID {
					continue
				}
				meta := lookup.live[id]
				if meta == nil || meta.KnowledgeBaseID != kb || (node.KnowledgeID != "" && meta.KnowledgeID != node.KnowledgeID) {
					continue
				}
				ref, loaded := hydrated[id]
				if !loaded {
					if next == nil {
						next = meta
					}
					continue
				}
				if ref == nil || ref.Content == "" || ref.KnowledgeBaseID != kb || ref.KnowledgeID != meta.KnowledgeID ||
					(native && ref.ContentRevision != proof.ContentRevision) {
					continue
				}
				if prev := selection.bound[id]; prev != nil && (prev.KnowledgeBaseID != kb || prev.KnowledgeID != ref.KnowledgeID ||
					prev.ContentRevision != ref.ContentRevision || prev.Content != ref.Content) {
					continue
				}
				witness = ref
				break
			}
			if witness != nil {
				matched[node.Name] = true
				if selection.bound[witness.ID] == nil && !used[witness.ID] {
					exclusive = append(exclusive, witness)
					used[witness.ID] = true
				}
			} else if next != nil {
				retry = append(retry, node)
				if !requested[next.ID] {
					requested[next.ID] = true
					pending = append(pending, next)
				}
			}
		}
		// Re-read even displayed native chunks: the graph snapshot may have
		// changed since the display read. Never retry an unavailable chunk ID.
		for batch := range slices.Chunk(pending, graphQueryChunkBatchSize) {
			for _, ref := range batch {
				hydrated[ref.ID] = nil
			}
			rows, err := t.graphEvidenceResults(ctx, kb, batch)
			if err != nil {
				return nil, false, true
			}
			for _, row := range rows {
				hydrated[row.ID] = row
			}
		}
		remaining = retry
	}
	var names types.StringArray
	for _, name := range page.MatchedEntities {
		if matched[name] {
			names = append(names, name)
		} else {
			incomplete = true
		}
	}
	page.MatchedEntities = names
	return exclusive, len(matched) > 0, incomplete
}

// currentWikiPages checks provenance in windows of 128. Serve those windows
// from bounded tenant- and KB-specific source reads for this query only.
type graphWikiDocuments struct {
	interfaces.KnowledgeService
	byID map[string]*types.Knowledge
}

func (d *graphWikiDocuments) GetKnowledgeBatch(_ context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	rows := make([]*types.Knowledge, 0, len(ids))
	for _, id := range ids {
		if doc := d.byID[id]; doc != nil && doc.TenantID == tenant {
			rows = append(rows, doc)
		}
	}
	return rows, nil
}

// Hydrate only remaining display slots, in KB request order. Rejected pages
// leave room for the next authorized candidate and never enter routing.
func (t *QueryKnowledgeGraphTool) renderLinkedWikiPages(ctx context.Context, pages []types.GraphWikiPageLink, failed bool, data map[string]interface{}, selection *graphWikiSelection) string {
	const limit = 5
	loader, deferred := t.graphRepo.(types.GraphWikiContentRepository)
	found := make(map[string][]string)
	var evidence []types.WikiReadEvidence
	var shown []types.GraphWikiPageLink
	var output strings.Builder
	seen := make(map[[2]string]bool)
	unique := make([]types.GraphWikiPageLink, 0, len(pages))
	for _, p := range pages {
		key := [2]string{p.KnowledgeBaseID, p.Slug}
		if !seen[key] {
			unique = append(unique, p)
			seen[key] = true
		}
	}
	for len(unique) > 0 && len(shown) < limit {
		n := min(len(unique), limit-len(shown))
		batch := unique[:n]
		unique = unique[n:]
		var contents map[string]string
		if deferred {
			var err error
			contents, err = loader.WikiPageContents(ctx, batch)
			if err != nil {
				failed = true
				break
			}
		}
		for _, p := range batch {
			if deferred {
				body, ok := contents[p.PageID]
				if !ok {
					failed = true
					continue
				}
				p.Content = body
			}
			exclusive, ok, incomplete := t.wikiPageWitnesses(ctx, &p, selection)
			failed = failed || incomplete
			if !ok {
				failed = true
				continue
			}
			ev := types.WikiReadEvidence{KnowledgeBaseID: p.KnowledgeBaseID, Slug: p.Slug, Version: p.Version, ContentDigest: types.WikiContentDigest(p.Content), SourceDocs: types.CanonicalWikiSourceDocs(p.SourceRefs)}
			if ev.Version <= 0 || ev.Slug == "" || !t.bindLinkedWiki(ctx, ev, exclusive) {
				failed = true
				continue
			}
			for _, ref := range exclusive {
				selection.bound[ref.ID] = ref
			}
			selection.witnesses = append(selection.witnesses, exclusive...)
			found[p.Slug] = append(found[p.Slug], p.KnowledgeBaseID)
			types.ObserveWikiRead(ctx, ev)
			evidence = append(evidence, ev)
			p.Content = ""
			p.MentionProofs = nil
			p.SourceRefs = nil
			p.Summary = truncateForSummary(types.StripWikiInlineChunkCitations(p.Summary), wikiLinkSummaryMaxRunes)
			shown = append(shown, p)
		}
	}
	if len(shown) > 0 {
		data["found_kbs"] = found
		data["read_evidence"] = evidence
		data["linked_wiki_pages"] = shown
		output.WriteString("=== Linked Wiki Pages ===\n")
		for _, p := range shown {
			fmt.Fprintf(&output, "[[%s|%s]] (%s) — %s\n", p.Slug, p.Title, p.PageType, p.Summary)
		}
	}
	if failed {
		data["linked_wiki_pages_failed"] = true
		data["partial_failures"] = []string{ToolWikiReadPage}
		output.WriteString("\nLinked Wiki page lookup or verification failed. Results may be incomplete.\n")
	}
	if len(shown) == limit && len(unique) > 0 {
		data["truncated"] = true
		data["linked_wiki_pages_truncated"] = true
		output.WriteString("Only the first 5 linked Wiki pages are shown.\n")
	}
	return output.String()
}

func summarizeGraphConfig(config *types.ExtractConfig) graphConfigSummary {
	if config == nil {
		return graphConfigSummary{}
	}

	return graphConfigSummary{
		Nodes:     uniqueSortedNodeNames(config.Nodes),
		Relations: uniqueSortedRelationNames(config.Relations),
	}
}

func uniqueSortedNodeNames(nodes []*types.GraphNode) []string {
	seen := make(map[string]struct{}, len(nodes))
	names := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if node == nil || node.Name == "" {
			continue
		}
		if _, exists := seen[node.Name]; exists {
			continue
		}
		seen[node.Name] = struct{}{}
		names = append(names, node.Name)
	}
	sort.Strings(names)
	return names
}

func uniqueSortedRelationNames(relations []*types.GraphRelation) []string {
	seen := make(map[string]struct{}, len(relations))
	names := make([]string, 0, len(relations))
	for _, relation := range relations {
		if relation == nil || relation.Type == "" {
			continue
		}
		if _, exists := seen[relation.Type]; exists {
			continue
		}
		seen[relation.Type] = struct{}{}
		names = append(names, relation.Type)
	}
	sort.Strings(names)
	return names
}

func graphConfigsToData(graphConfigs map[string]graphConfigSummary) map[string]map[string]interface{} {
	if len(graphConfigs) == 0 {
		return nil
	}

	data := make(map[string]map[string]interface{}, len(graphConfigs))
	for kbID, config := range graphConfigs {
		data[kbID] = map[string]interface{}{
			"nodes":     config.Nodes,
			"relations": config.Relations,
		}
	}
	return data
}

func aggregateGraphConfig(graphConfigs map[string]graphConfigSummary) map[string]interface{} {
	if len(graphConfigs) == 0 {
		return nil
	}

	merged := graphConfigSummary{}
	for _, config := range graphConfigs {
		merged.Nodes = append(merged.Nodes, config.Nodes...)
		merged.Relations = append(merged.Relations, config.Relations...)
	}

	return map[string]interface{}{
		"nodes":     uniqueStrings(merged.Nodes),
		"relations": uniqueStrings(merged.Relations),
	}
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

// buildGraphVisualizationData builds structured data for graph visualization:
// the entities and relations the graph returned, and the chunks.
func buildGraphVisualizationData(
	results []*types.SearchResult, relations []*types.GraphRelation,
) map[string]interface{} {
	nodes := make([]map[string]interface{}, 0)
	edges := make([]map[string]interface{}, 0)

	seenEntities := make(map[string]bool)
	addEntity := func(name string) {
		if name == "" || seenEntities["entity:"+name] {
			return
		}
		seenEntities["entity:"+name] = true
		nodes = append(nodes, map[string]interface{}{"id": "entity:" + name, "label": name, "type": "entity"})
	}
	for _, rel := range relations {
		addEntity(rel.Node1)
		addEntity(rel.Node2)
		edges = append(edges, map[string]interface{}{
			"source": "entity:" + rel.Node1, "target": "entity:" + rel.Node2, "label": rel.Type,
		})
	}
	for i, result := range results {
		if !seenEntities[result.ID] {
			nodes = append(nodes, map[string]interface{}{
				"id":       result.ID,
				"label":    fmt.Sprintf("Chunk %d", i+1),
				"content":  result.Content,
				"kb_id":    result.KnowledgeID,
				"kb_title": result.KnowledgeTitle,
				"score":    result.Score,
				"type":     "chunk",
			})
			seenEntities[result.ID] = true
		}
	}

	return map[string]interface{}{
		"nodes":       nodes,
		"edges":       edges,
		"total_nodes": len(nodes),
		"total_edges": len(edges),
	}
}
