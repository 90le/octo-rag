package types

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DefaultSettings is the workspace's choice of default models, stored as
// JSONB on the tenant. An empty field leaves the slot to the deployment's
// default (the is_default flag a built-in model YAML sets).
//
// The default web search provider is not stored here: providers carry their
// own is_default flag, which the provider page already edits.
type DefaultSettings struct {
	// ChatModelID is the default KnowledgeQA model.
	ChatModelID string `json:"chat_model_id"`
	// UtilityModelID is the KnowledgeQA model for short generation tasks
	// such as writing MCP usage instructions. Empty follows the chat default.
	UtilityModelID string `json:"utility_model_id"`
	// EmbeddingModelID is the default Embedding model.
	EmbeddingModelID string `json:"embedding_model_id"`
	// RerankModelID is the default Rerank model.
	RerankModelID string `json:"rerank_model_id"`
	// VLMModelID is the default VLLM or vision-capable KnowledgeQA model.
	VLMModelID string `json:"vlm_model_id"`
	// ASRModelID is the default ASR model.
	ASRModelID string `json:"asr_model_id"`
}

// Keep normalization, change validation and the API's default_for ordering
// tied to one slot list. The utility choice must never override chat.
type defaultModelSlot struct {
	field     string
	id        *string
	modelType ModelType
	utility   bool
}

func (c *DefaultSettings) modelSlots() []defaultModelSlot {
	return []defaultModelSlot{
		{"chat_model_id", &c.ChatModelID, ModelTypeKnowledgeQA, false},
		{"utility_model_id", &c.UtilityModelID, ModelTypeKnowledgeQA, true},
		{"embedding_model_id", &c.EmbeddingModelID, ModelTypeEmbedding, false},
		{"rerank_model_id", &c.RerankModelID, ModelTypeRerank, false},
		{"vlm_model_id", &c.VLMModelID, ModelTypeVLLM, false},
		{"asr_model_id", &c.ASRModelID, ModelTypeASR, false},
	}
}

// Normalize trims every ID.
func (c *DefaultSettings) Normalize() {
	for _, slot := range c.modelSlots() {
		*slot.id = strings.TrimSpace(*slot.id)
	}
}

// ValidateChanges allows clearing or keeping stale selections so each can
// be repaired separately. Models must come from this workspace's model list.
func (c *DefaultSettings) ValidateChanges(previous DefaultSettings, models []*Model) error {
	byID := make(map[string]*Model, len(models))
	for _, model := range models {
		if model != nil {
			byID[model.ID] = model
		}
	}
	previous.Normalize()
	old := previous.modelSlots()
	for i, slot := range c.modelSlots() {
		id := *slot.id
		if id == "" || id == *old[i].id {
			continue
		}
		model := byID[id]
		switch {
		case model == nil:
			return fmt.Errorf("%s: model not found", slot.field)
		case !model.SupportsType(slot.modelType):
			return fmt.Errorf("%s must be a %s model", slot.field, slot.modelType)
		case model.Status != ModelStatusActive:
			return fmt.Errorf("%s: model is not active", slot.field)
		}
	}
	return nil
}

// ApplyModelDefaults projects workspace defaults onto a fresh model list.
// IsDefault remains specific to the model's native type. DefaultFor also
// represents cross-type vision choices and the utility purpose. Missing or
// inactive choices leave deployment defaults in effect.
func (c *DefaultSettings) ApplyModelDefaults(models []*Model) {
	if c == nil {
		return
	}
	for _, slot := range c.modelSlots() {
		id := *slot.id
		if id == "" || activeModelByID(models, id, slot.modelType) == nil {
			continue
		}
		purpose := string(slot.modelType)
		if slot.utility {
			purpose = "Utility"
		}
		for _, m := range models {
			if m == nil {
				continue
			}
			if m.ID == id && !slices.Contains(m.DefaultFor, purpose) {
				m.DefaultFor = append(m.DefaultFor, purpose)
			}
			if !slot.utility && m.Type == slot.modelType {
				m.IsDefault = m.ID == id
			}
		}
	}
}

// SupportsType includes chat models that can also be used for vision.
func (m *Model) SupportsType(modelType ModelType) bool {
	return m.Type == modelType || (modelType == ModelTypeVLLM &&
		m.Type == ModelTypeKnowledgeQA && m.Parameters.SupportsVision)
}

// PickUtilityModel resolves background defaults from ListModels, including
// workers whose context carries only a tenant ID. An explicit task model is
// handled by the caller before falling back here.
func PickUtilityModel(models []*Model) *Model {
	for _, m := range models {
		if m != nil && m.ID != "" && m.Type == ModelTypeKnowledgeQA && m.Status == ModelStatusActive &&
			slices.Contains(m.DefaultFor, "Utility") {
			return m
		}
	}
	return PickDefaultModel(models, ModelTypeKnowledgeQA)
}

// PickDefaultModel prefers a workspace purpose default, then a deployment
// default of the native type, then the first usable model.
func PickDefaultModel(models []*Model, modelType ModelType) *Model {
	var first, deploymentDefault *Model
	for _, m := range models {
		if m == nil || m.ID == "" || !m.SupportsType(modelType) || m.Status != ModelStatusActive {
			continue
		}
		if slices.Contains(m.DefaultFor, string(modelType)) {
			return m
		}
		if deploymentDefault == nil && m.Type == modelType && m.IsDefault {
			deploymentDefault = m
		}
		if first == nil {
			first = m
		}
	}
	if deploymentDefault != nil {
		return deploymentDefault
	}
	return first
}

// PickChatModel returns the active KnowledgeQA model to use for a background
// task: preferredID when it is usable, else the default, else the first
// active one. Nil means the workspace has no active chat model.
func PickChatModel(models []*Model, preferredID string) *Model {
	if preferredID != "" {
		if model := activeModelByID(models, preferredID, ModelTypeKnowledgeQA); model != nil {
			return model
		}
	}
	return PickDefaultModel(models, ModelTypeKnowledgeQA)
}

func activeModelByID(models []*Model, id string, modelType ModelType) *Model {
	for _, m := range models {
		if m != nil && m.ID == id && m.SupportsType(modelType) && m.Status == ModelStatusActive {
			return m
		}
	}
	return nil
}

// Value implements driver.Valuer for JSON storage.
func (c DefaultSettings) Value() (driver.Value, error) { return json.Marshal(c) }

// Scan implements sql.Scanner for JSON storage.
func (c *DefaultSettings) Scan(value interface{}) error {
	var b []byte
	switch v := value.(type) {
	case nil:
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		return fmt.Errorf("unsupported default settings type %T", value)
	}
	var next DefaultSettings
	if len(b) > 0 {
		if err := json.Unmarshal(b, &next); err != nil {
			return err
		}
		next.Normalize()
	}
	*c = next
	return nil
}
