package types

import "context"

// WorkspaceSourceDeps records live identities, never an authorization snapshot.
type WorkspaceSourceDeps struct {
	KBIDs  []string `json:"kb_ids,omitempty"`
	DocIDs []string `json:"doc_ids,omitempty"`
}

// IMWorkspaceIdentity freezes channel facts supplied by native admission, not
// by the model. It is only meaningful alongside a live IMSandboxGrant.
type IMWorkspaceIdentity struct {
	TenantID                                                                       uint64
	SessionID, AgentID, Subject, ConnectionID, MappingID, AccountID, BotGeneration string
	ConversationID, ConversationKind, SubchannelID, ScopeID, Revision              string
	StableIdentity                                                                 string
	Delivery                                                                       bool
	Project                                                                        bool
}

// WithIMWorkspaceIdentity binds one verified native turn to the original user.
func WithIMWorkspaceIdentity(ctx context.Context, identity IMWorkspaceIdentity) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) { a.hasWorkspaceIdentity = true; a.workspaceIdentity = identity })
}

// IMWorkspaceIdentityFromContext does not itself authorize access.
func IMWorkspaceIdentityFromContext(ctx context.Context) (IMWorkspaceIdentity, bool) {
	a := imTurnAuthorityFromContext(ctx)
	return a.workspaceIdentity, a.hasWorkspaceIdentity
}

// WorkspaceSourceDocument, WorkspaceSourceChunk and WorkspaceSourceWiki are
// the durable source kinds supported by WorkspaceSourceRef.
const (
	WorkspaceSourceDocument = "document"
	WorkspaceSourceChunk    = "chunk"
	WorkspaceSourceWiki     = "wiki"
)

// WorkspaceSourceRef is the durable, content-free proof of a current
// document, chunk or wiki source. Original files keep using
// KnowledgeOriginalRef because their release and byte checks are distinct.
type WorkspaceSourceRef struct {
	SourceDocs      string `json:"source_docs,omitempty"`
	Kind            string `json:"kind"`
	TenantID        uint64 `json:"tenant_id"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	KnowledgeID     string `json:"knowledge_id,omitempty"`
	ChunkID         string `json:"chunk_id,omitempty"`
	WikiSlug        string `json:"wiki_slug,omitempty"`
	Version         string `json:"version,omitempty"`
	ContentRevision int    `json:"content_revision,omitempty"`
	WikiVersion     int    `json:"wiki_version,omitempty"`
	Digest          string `json:"digest"`
}

// ProjectWritesOpen checks admission without taking the first container's
// startup slot. The turn-local staging lock serializes edits with handoff.
func (b *IMSandboxTurnBarrier) ProjectWritesOpen() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.sealed && !b.projectSealed && (b.workerStop == nil || b.workerStop.Err() == nil)
}
