// Package types defines the core data structures and interfaces used throughout the WeKnora system.
package types

import (
	"context"
	"slices"
	"time"
)

// GraphSearchScope limits a single KB traversal to explicitly allowed documents
// or tags. A restricted scope with neither grant authorizes no candidates.
type GraphSearchScope struct {
	Restricted   bool
	KnowledgeIDs []string
	TagIDs       []string
}

type graphSearchScopeKey struct{}

type wikiGraphTraceKey struct{}

// WithWikiGraphTrace marks the call wrapped by the delivery evidence collector.
func WithWikiGraphTrace(ctx context.Context) context.Context {
	return context.WithValue(ctx, wikiGraphTraceKey{}, true)
}

// HasWikiGraphTrace reports whether the collector will consume private graph evidence.
func HasWikiGraphTrace(ctx context.Context) bool {
	active, _ := ctx.Value(wikiGraphTraceKey{}).(bool)
	return active
}

// GraphTraversalRepository exposes candidate limits to callers that need to
// distinguish a complete neighbourhood from a bounded retrieval result.
type GraphTraversalRepository interface {
	SearchNodeWithMetadata(context.Context, NameSpace, []string) (*GraphSearchCandidates, error)
}

// GraphWikiPageLink carries provenance for the same live-source checks as Wiki
// reads. Never serialize raw source references or internal authorization fields.
type GraphWikiPageLink struct {
	PageID          string      `json:"page_id"`
	Slug            string      `json:"slug"`
	Title           string      `json:"title"`
	PageType        string      `json:"page_type"`
	Summary         string      `json:"summary"`
	MatchedEntities StringArray `json:"matched_entities"`
	KnowledgeBaseID string      `json:"knowledge_base_id"`
	TenantID        uint64      `json:"-"`
	Status          string      `json:"-"`
	Content         string      `json:"-"`
	Version         int         `json:"-"`
	SourceRefs      StringArray `json:"-"`
	UpdatedAt       time.Time   `json:"-"`

	// One snapshot witness per matched entity name, never exposed on the wire.
	MentionProofs map[string]GraphWikiProof `json:"-" gorm:"-"`
}

// GraphWikiFusionRepository is optional for graph backends.
type GraphWikiFusionRepository interface {
	LinkedWikiPagesForEntities(context.Context, NameSpace, []string, int) ([]GraphWikiPageLink, error)
	RelationsForWikiPage(context.Context, NameSpace, string, int) (*GraphData, bool, error)
}

// GraphWikiSeedRepository finds visible linked entity instances even when
// traversal cannot reach them through any edge.
type GraphWikiSeedRepository interface {
	WikiSeedNodes(context.Context, NameSpace, []string) ([]*GraphNode, bool, error)
}

// GraphWikiContentRepository loads bodies only for the authorized display
// batch. A page that changed since candidate selection must be omitted.
type GraphWikiContentRepository interface {
	WikiPageContents(context.Context, []GraphWikiPageLink) (map[string]string, error)
}

// GraphWikiProof identifies a concrete relation witness in the graph snapshot.
// An empty ChunkID denotes legacy evidence requiring both complete endpoints.
type GraphWikiProof struct {
	ChunkID         string
	ContentRevision int
}

// GraphWikiEvidenceRepository distinguishes direct edge proofs from unrelated
// co-mentions on the same endpoint. Proofs are keyed by document-scoped edge ID.
type GraphWikiEvidenceRepository interface {
	RelationsForWikiPageWithEvidence(context.Context, NameSpace, string, int) (*GraphData, map[string]GraphWikiProof, bool, error)
}

// WithGraphSearchScope snapshots the grants before graph lookup.
func WithGraphSearchScope(ctx context.Context, scope GraphSearchScope) context.Context {
	scope.KnowledgeIDs = slices.Clone(scope.KnowledgeIDs)
	scope.TagIDs = slices.Clone(scope.TagIDs)
	return context.WithValue(ctx, graphSearchScopeKey{}, scope)
}

// GraphSearchScopeFromContext returns the graph authorization for this lookup.
func GraphSearchScopeFromContext(ctx context.Context) (GraphSearchScope, bool) {
	scope, ok := ctx.Value(graphSearchScopeKey{}).(GraphSearchScope)
	return scope, ok
}

// Entity represents a node in the knowledge graph extracted from document chunks.
// Each entity corresponds to a meaningful concept, person, place or thing identified in the text.
type Entity struct {
	ID          string   // Unique identifier for the entity
	ChunkIDs    []string // References to document chunks where this entity appears
	Frequency   int      `json:"-"`                                                                      // Number of occurrences in the corpus
	Degree      int      `json:"-"`                                                                      // Number of connections to other entities
	Title       string   `json:"title" jsonschema:"display name of the entity"`                          // Display name of the entity
	Type        string   `json:"type" jsonschema:"type of the entity"`                                   // Classification of the entity (e.g., person, concept, organization)
	Description string   `json:"description" jsonschema:"brief explanation or context about the entity"` // Brief explanation or context about the entity
}

// Relationship represents a connection between two entities in the knowledge graph.
// It captures the semantic connection between entities identified in the document chunks.
type Relationship struct {
	ID             string   `json:"-"`                                                                          // Unique identifier for the relationship
	ChunkIDs       []string `json:"-"`                                                                          // References to document chunks where this relationship is established
	CombinedDegree int      `json:"-"`                                                                          // Sum of degrees of the connected entities, used for ranking
	Weight         float64  `json:"-"`                                                                          // Strength of the relationship based on textual evidence
	Source         string   `json:"source" jsonschema:"ID of the entity where the relationship starts"`         // ID of the entity where the relationship starts
	Target         string   `json:"target" jsonschema:"ID of the entity where the relationship ends"`           // ID of the entity where the relationship ends
	Description    string   `json:"description" jsonschema:"description of how these entities are related"`     // Description of how these entities are related
	Strength       int      `json:"strength" jsonschema:"normalized measure of relationship importance (1-10)"` // Normalized measure of relationship importance (1-10)
}
