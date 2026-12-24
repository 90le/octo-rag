package types

// DerivedOutputWithheld distinguishes explicit revocation from a sparse update.
func (m *Message) DerivedOutputWithheld() bool { return m.derivedWithheld }

// WithholdDerivedOutput replaces a revoked result, including any preamble and
// earlier file registrations. Non-nil empty lists clear previous message rows.
func (m *Message) WithholdDerivedOutput() {
	m.derivedWithheld = true
	m.Content = "资料权限或版本已变化，请重新核验后再试。"
	m.Artifacts = MessageArtifacts{}
	m.AgentSteps = AgentSteps{}
	m.KnowledgeReferences = References{}
	m.ContextCheckpoint = nil
	m.SandboxCheckpoint = nil
	m.IsCompleted = false
	m.IsFallback = true
	m.RunState = MessageRunStateFailed
}
