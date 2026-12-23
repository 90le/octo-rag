package types

import (
	"context"
	"errors"
)

// CheckOriginalInputs revalidates the release identity of this turn's temporary inputs.
// Never use a locator token's two-minute lifetime as the source ACL.
func CheckOriginalInputs(ctx context.Context) error {
	c, _ := ctx.Value(originalCatalogKey{}).(*KnowledgeOriginalCatalog)
	if c == nil {
		return nil
	}
	c.mu.Lock()
	refs := make([]KnowledgeOriginalRef, 0, len(c.inputs))
	for _, r := range c.inputs {
		refs = append(refs, r)
	}
	c.mu.Unlock()
	for _, r := range refs {
		if err := validateOriginalInput(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func validateOriginalInput(ctx context.Context, r KnowledgeOriginalRef) error {
	tenant, _ := TenantIDFromContext(ctx)
	revision, ok := IMOriginalsFromContext(ctx)
	if ctx.Err() != nil || !ok || revision == "" || revision != r.PolicyRevision || tenant == 0 || r.TenantID != tenant || !IMKnowledgeScopeAllows(ctx, r.KnowledgeBaseID) ||
		r.SourceSHA256 == "" || r.SHA256 == "" || r.Size < 1 {
		return errOriginalUnavailable
	}
	digest, err := RecheckIMOriginal(ctx, r.KnowledgeBaseID, r.KnowledgeID, r.ResourceID)
	if err != nil || digest != r.SourceSHA256 {
		return errOriginalUnavailable
	}
	return nil
}

// HasOriginalInput checks membership and current source authorization.
func HasOriginalInput(ctx context.Context, ref KnowledgeOriginalRef) bool {
	c := OriginalCatalog(ctx)
	if c == nil || c.Check(ctx) != nil || validateOriginalInput(ctx, ref) != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.inputs {
		if entry == ref {
			return true
		}
	}
	return false
}

// RegisterOriginalInput pins provenance before exposing any bytes. A failed
// attempt remains in the turn's conservative dependency set until teardown.
func RegisterOriginalInput(ctx context.Context, handle string, ref KnowledgeOriginalRef) error {
	live, err := SelectedOriginal(ctx, handle)
	if err != nil || live != ref || validateOriginalInput(ctx, ref) != nil {
		return errOriginalUnavailable
	}
	c := OriginalCatalog(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inputs == nil {
		c.inputs = map[string]KnowledgeOriginalRef{}
	}
	for _, r := range c.inputs {
		if r == ref {
			return nil
		}
	}
	var total int64
	for _, item := range c.inputs {
		total += item.Size
	}
	if ref.Size > 192<<20-total {
		return ErrOriginalCapacity
	}
	if len(c.inputs) >= 16 {
		return errors.New("too many temporary source references")
	}
	c.inputs[handle] = ref
	return nil
}
