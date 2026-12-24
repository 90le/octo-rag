package collaboration

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// EvidenceBinding resolves the live team generation for candidate reuse. A
// worker must not inherit its caller's parent binding or another group's cache.
func EvidenceBinding(ctx context.Context) (*Binding, string) {
	b := FromContext(ctx)
	if b != nil && b.Child != nil {
		if b.Closing || b.Scope != b.Child.Scope || (b.Runtime != nil && b.Child.Run.claimParent == "") {
			return nil, ""
		}
		return b, b.Child.Run.claimParent
	}
	b, _ = ctx.Value(budgetOwnerKey{}).(*Binding)
	if b == nil || b.Child != nil || b.Runtime == nil || b.Closing || b.ParentOwner == "" {
		return nil, ""
	}
	return b, b.ParentOwner
}

// CheckEvidenceOwner rechecks the lease after a concurrent candidate fill.
func (b *Binding) CheckEvidenceOwner(ctx context.Context) error {
	if b == nil || b.Runtime == nil {
		return ctx.Err()
	}
	if b.Child != nil {
		return b.Runtime.CheckOwner(ctx, *b.Child)
	}
	return b.Runtime.CheckParent(ctx, b.Scope, b.ParentOwner)
}

// EvidenceVersion is private provenance for derived work, never a read grant.
// It carries no source text, tool output, query or bearer token.
type EvidenceVersion struct {
	Library, Document, Chunk, WikiSlug, Version, Digest, Pages, Release, Member string
	Scoped                                                                      bool
}

// DocumentOnly reports provenance bound to a whole document version rather
// than an indexed chunk. Physical original reads need this distinction: a
// rendered page is not evidence for any particular chunk row.
func (v EvidenceVersion) DocumentOnly() bool {
	return v.Document != "" && v.Chunk == "" && v.WikiSlug == ""
}

// WikiOnly reports a published Wiki page version and content digest used as
// evidence without a source chunk citation.
func (v EvidenceVersion) WikiOnly() bool {
	return v.WikiSlug != "" && v.Library != "" && v.Document == "" && v.Chunk == ""
}

// EvidenceSources resolves a worker's previous and upstream dependencies
// without reading mailbox text, snapshots or answers. The leader checks all
// sources because member messages can be consumed before a result is final.
func (b *Binding) EvidenceSources(ctx context.Context) ([]EvidenceVersion, error) {
	if b == nil || b.Runtime == nil || b.Runtime.Store == nil {
		return nil, ErrScope
	}
	_, g, err := b.Runtime.Store.readParts(ctx, b.Scope, 0, true)
	if err != nil || len(g.SharedEvidence) == 0 {
		return nil, err
	}
	owners := map[string]bool{}
	if b.Child != nil {
		// A worker inherits its own evidence and the evidence of runs it
		// explicitly depends on. Parent evidence stays with the parent's
		// aggregation boundary: a child with narrower targets must not see or
		// be blocked by a source the parent read under different grants. Live
		// progress messages from siblings are likewise not this member's input.
		// Follow the current run's recorded inputs from the store, not the stale
		// copy taken at claim time; a follow-up can add dependencies.
		owners[b.Child.Member.ID] = true
		runs := map[string]*Run{}
		members := map[string]string{}
		for _, m := range g.Members {
			for _, v := range m.Runs {
				runs[v.ID], members[v.ID] = v, m.ID
			}
		}
		inputs := []string{b.Child.Run.ID}
		seen := map[string]bool{}
		for len(inputs) > 0 {
			id := inputs[0]
			inputs = inputs[1:]
			if seen[id] {
				continue
			}
			seen[id] = true
			v := runs[id]
			if v == nil {
				return nil, ErrScope
			}
			owners[members[id]] = true
			inputs = append(inputs, v.InputRuns...)
		}
	}
	refs := make([]EvidenceVersion, 0, len(g.SharedEvidence))
	for _, r := range g.SharedEvidence {
		if b.Child == nil || owners[r.Member] {
			refs = append(refs, r)
		}
	}
	return refs, nil
}

// RememberEvidence fences every accepted version before passing the search
// result to an agent. A new version never silently replaces an older one.
func (b *Binding) RememberEvidence(ctx context.Context, sources []EvidenceVersion) error {
	if b == nil || b.Runtime == nil || len(sources) == 0 {
		return nil
	}
	return b.Runtime.Store.Change(b.Context(ctx), b.Scope, func(g *Group) error {
		if g.Status != "active" || !b.Runtime.canAccess(g) || g.deadlineReached(time.Now()) {
			return ErrConflict
		}
		if b.Child != nil {
			if _, err := b.Runtime.ownedMember(g, *b.Child); err != nil {
				return err
			}
		} else if b.ParentOwner == "" || b.ParentOwner != g.ParentOwner || !time.Now().Before(g.ParentLease) {
			return ErrConflict
		}
		if g.SharedEvidence == nil {
			g.SharedEvidence = make(map[string]EvidenceVersion)
		}
		for _, source := range sources {
			if b.Child != nil {
				source.Member = b.Child.Member.ID
			}
			var key string
			switch {
			case source.WikiOnly():
				if source.Version == "" || len(source.Digest) != 64 {
					return ErrScope
				}
				key = source.Member + ":wiki:" + source.Library + ":" + source.WikiSlug
			case source.DocumentOnly():
				if source.Library == "" || source.Version == "" ||
					(source.Scoped && len(source.Digest) != 64) || !types.ValidateDocumentPages(source.Pages) {
					return ErrScope
				}
				key = source.Member + ":document:" + source.Document
			case source.Document != "" && source.Chunk != "":
				if source.Library == "" || source.Version == "" || source.WikiSlug != "" {
					return ErrScope
				}
				key = source.Member + ":" + source.Chunk
			default:
				return ErrScope
			}
			if previous, ok := g.SharedEvidence[key]; ok {
				switch {
				case source.DocumentOnly():
					if !sameDocumentVersion(previous, source) {
						return ErrScope
					}
					merged, valid := types.MergeDocumentPages(previous.Pages, source.Pages)
					if !valid {
						return ErrScope
					}
					source.Pages = merged
				case previous != source:
					return ErrScope
				}
			}
			g.SharedEvidence[key] = source
		}
		return nil
	})
}

func sameDocumentVersion(left, right EvidenceVersion) bool {
	return left.Library == right.Library && left.Document == right.Document && left.Chunk == right.Chunk &&
		left.WikiSlug == right.WikiSlug && left.Version == right.Version && left.Digest == right.Digest &&
		left.Release == right.Release && left.Scoped == right.Scoped && left.Member == right.Member
}
