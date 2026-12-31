package types

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// ErrIMWorkspaceContainerLost means the bound container disappeared or was stopped mid-turn.
var ErrIMWorkspaceContainerLost = errors.New("IM workspace container lost")

// ErrIMWorkspaceLeaseLost means the turn's workspace reservation expired or lost its lease.
var ErrIMWorkspaceLeaseLost = errors.New("IM workspace lease lost")

// IMSandboxGrant is bound by the trusted IM adapter to one native principal,
// channel session, Agent and explicitly selected sandbox. It is not a file
// delivery grant. Every operation must call Revalidate and verify the pin.
type IMSandboxGrant struct {
	AgentID             string
	SessionID           string
	TenantID            uint64
	ConfigID            string
	ManagedRequired     bool
	ManagedSelected     bool
	AgentSandboxDigest  string
	SkillsSelectionMode string
	SelectedSkillNames  []string
	// These are admitted channel switches, not a substitute for Revalidate.
	AllowShell  bool
	AllowSkills bool
	// AllowProject is server-issued for the controlled project working copy.
	// It never grants Shell, Skill or file-delivery operations by itself.
	AllowProject bool
	// Does not replace the separate native delivery authorization. Never delegated.
	AllowFileDelivery bool
	SkillsRequested   bool
	TurnBarrier       *IMSandboxTurnBarrier
	Revalidate        func(context.Context) error
}

// IMSandboxAgentDigest identifies the security-relevant Agent configuration a
// clean workspace may be reused with. Inference, prompt and presentation
// settings take effect on the next turn without invalidating an active sandbox.
// Keep every capability, sandbox, skill, collaboration and scope field in the digest.
func IMSandboxAgentDigest(cfg CustomAgentConfig) (string, error) {
	cfg.ModelID = ""
	cfg.DeepTaskModelID = ""
	cfg.RerankModelID = ""
	cfg.Temperature = 0
	cfg.MaxCompletionTokens = 0
	cfg.ReasoningEffort = ""
	cfg.Thinking = nil
	cfg.CitationEnabled = nil
	cfg.MaxIterations = 0
	cfg.LLMCallTimeout = 0
	cfg.SystemPrompt = ""
	cfg.SystemPromptID = ""
	cfg.ContextTemplate = ""
	cfg.ContextTemplateID = ""
	cfg.AgentType = ""
	cfg.DepartmentTag = nil
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

// WithIMSandboxPolicy attaches the fingerprint of the admitted Agent, sandbox
// and installed Skill state to the current turn. Callers must still revalidate.
func WithIMSandboxPolicy(ctx context.Context, fingerprint string) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) { a.hasSandboxPolicy = true; a.sandboxPolicy = fingerprint })
}

// IMSandboxPolicyFromContext returns the admitted policy fingerprint, if present.
func IMSandboxPolicyFromContext(ctx context.Context) string {
	return imTurnAuthorityFromContext(ctx).sandboxPolicy
}

// IMSandboxRequests records the explicit channel requests even if no valid
// Agent sandbox was selected, so misconfiguration can be reported clearly.
type IMSandboxRequests struct{ Shell, Skills bool }

// WithIMSandboxRequests attaches the explicit channel requests to the context.
func WithIMSandboxRequests(ctx context.Context, shell, skills bool) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) {
		a.hasSandboxRequests = true
		a.sandboxRequests = IMSandboxRequests{Shell: shell, Skills: skills}
	})
}

// IMSandboxRequestsFromContext returns the channel requests, if present.
func IMSandboxRequestsFromContext(ctx context.Context) IMSandboxRequests {
	return imTurnAuthorityFromContext(ctx).sandboxRequests
}

// WithoutIMSandboxExecution masks any inherited sandbox authority for this
// turn while preserving the principal and knowledge scope in the parent.
func WithoutIMSandboxExecution(ctx context.Context) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) {
		a.hasSandboxGrant, a.hasSandboxRequests, a.hasSandboxPolicy = true, true, true
		a.sandboxGrant = IMSandboxGrant{}
		a.sandboxRequests = IMSandboxRequests{}
		a.sandboxPolicy = ""
	})
}

// WithIMSandboxGrant is for the trusted IM admission path, not user input.
func WithIMSandboxGrant(ctx context.Context, grant IMSandboxGrant) context.Context {
	grant.SelectedSkillNames = append([]string(nil), grant.SelectedSkillNames...)
	if grant.TurnBarrier == nil {
		grant.TurnBarrier = NewIMSandboxTurnBarrier()
	}
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) { a.hasSandboxGrant = true; a.sandboxGrant = grant })
}

// IsIMSandboxTurn checks the source of a turn, independently of whether it
// can execute anything. An incomplete or explicitly masked IM grant cannot
// turn an IM request into a Web request eligible for background work.
func IsIMSandboxTurn(ctx context.Context) bool {
	a := imTurnAuthorityFromContext(ctx)
	return a.hasKnowledgeScope || a.hasSandboxRequests || a.hasSandboxPolicy || a.hasSandboxGrant
}

// IMSandboxGrantFromContext returns a grant and whether its required fields are present.
func IMSandboxGrantFromContext(ctx context.Context) (IMSandboxGrant, bool) {
	a := imTurnAuthorityFromContext(ctx)
	grant, ok := a.sandboxGrant, a.hasSandboxGrant
	grant.SelectedSkillNames = append([]string(nil), grant.SelectedSkillNames...)
	return grant, ok && grant.SessionID != "" && grant.TenantID != 0 && grant.ConfigID != "" && grant.Revalidate != nil
}

// ErrIMSandboxDenied indicates that access to the IM sandbox was denied.
var ErrIMSandboxDenied = errors.New("IM sandbox access denied")
