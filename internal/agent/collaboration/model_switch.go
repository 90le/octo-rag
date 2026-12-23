package collaboration

import (
	"context"
	"time"
	"unicode/utf8"
)

const (
	ModelSwitchSourceExplicit     = "explicit"
	ModelSwitchSourceMainSnapshot = "main_snapshot"

	ModelSwitchBoundaryPaused      = "paused"
	ModelSwitchBoundaryNextRequest = "next_model_request"

	ModelSwitchPhaseRequested = "requested"
	ModelSwitchPhaseApplied   = "applied"
	ModelSwitchPhaseRejected  = "rejected"
)

// RunModelBinding is the applied model override for one logical task. The
// original delegated snapshot remains immutable; this record only selects the
// replacement model and its execution generation.
type RunModelBinding struct {
	ModelID    string `json:"model_id"`
	Source     string `json:"source"`
	Generation int64  `json:"generation"`
}

// ModelSwitchRequest binds an idempotent operator request to one run and
// control version. For main_snapshot the caller resolves the main model once;
// later changes to the main agent never mutate this stored concrete model.
type ModelSwitchRequest struct {
	RequestID              string    `json:"request_id"`
	CurrentModelID         string    `json:"current_model_id,omitempty"`
	ModelID                string    `json:"model_id"`
	Source                 string    `json:"source"`
	Operator               string    `json:"operator"`
	Reason                 string    `json:"reason,omitempty"`
	ExpectedControlVersion int64     `json:"expected_control_version"`
	RequestedAt            time.Time `json:"requested_at,omitzero"`
}

// ModelSwitchRecord is the bounded audit trail for model changes. It records
// only identity, authority and boundary metadata, never prompt or tool data.
type ModelSwitchRecord struct {
	RequestID              string    `json:"request_id"`
	FromModelID            string    `json:"from_model_id,omitempty"`
	ToModelID              string    `json:"to_model_id"`
	Source                 string    `json:"source"`
	Operator               string    `json:"operator"`
	Reason                 string    `json:"reason,omitempty"`
	Boundary               string    `json:"boundary,omitempty"`
	Phase                  string    `json:"phase"`
	ExpectedControlVersion int64     `json:"expected_control_version"`
	Generation             int64     `json:"generation,omitempty"`
	RequestedAt            time.Time `json:"requested_at,omitzero"`
	AppliedAt              time.Time `json:"applied_at,omitzero"`
}

// EffectiveModelID reports the applied override, or the original resolved
// model when no switch has taken effect.
func (v *Run) EffectiveModelID(original string) string {
	if v != nil && v.Model != nil && v.Model.ModelID != "" {
		return v.Model.ModelID
	}
	return original
}

func validModelSwitchField(s string, limit int) bool {
	return s != "" && len(s) <= limit && utf8.ValidString(s) && !containsControl(s)
}

func containsControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func (r ModelSwitchRequest) valid() bool {
	if !validModelSwitchField(r.RequestID, 512) || !validModelSwitchField(r.ModelID, 128) ||
		!validModelSwitchField(r.Operator, 128) || r.ExpectedControlVersion < 0 ||
		r.Source != ModelSwitchSourceExplicit && r.Source != ModelSwitchSourceMainSnapshot {
		return false
	}
	if len(r.CurrentModelID) > 128 || len(r.Reason) > 500 ||
		(r.CurrentModelID != "" && !validModelSwitchField(r.CurrentModelID, 128)) ||
		(r.Reason != "" && !validModelSwitchField(r.Reason, 500)) {
		return false
	}
	return true
}

func (r ModelSwitchRequest) record(phase, boundary string, generation int64, at time.Time) ModelSwitchRecord {
	out := ModelSwitchRecord{
		RequestID: r.RequestID, FromModelID: r.CurrentModelID, ToModelID: r.ModelID,
		Source: r.Source, Operator: r.Operator, Reason: r.Reason, Boundary: boundary,
		Phase: phase, ExpectedControlVersion: r.ExpectedControlVersion,
		Generation: generation, RequestedAt: r.RequestedAt,
	}
	if phase == ModelSwitchPhaseApplied {
		out.AppliedAt = at
	}
	return out
}

func applyModelSwitch(v *Run, req ModelSwitchRequest, boundary string, at time.Time) {
	original := req.CurrentModelID
	if original == "" {
		original = v.EffectiveModelID("")
	}
	v.ModelGeneration++
	v.Model = &RunModelBinding{
		ModelID: req.ModelID, Source: req.Source, Generation: v.ModelGeneration,
	}
	v.ControlVersion++
	v.PendingModelSwitch = nil
	v.appendModelSwitch(req.record(ModelSwitchPhaseApplied, boundary, v.ModelGeneration, at))
}

func (v *Run) appendModelSwitch(record ModelSwitchRecord) {
	const keep = 16
	if len(v.ModelSwitches) >= keep {
		copy(v.ModelSwitches, v.ModelSwitches[len(v.ModelSwitches)-keep+1:])
		v.ModelSwitches = v.ModelSwitches[:keep-1]
	}
	v.ModelSwitches = append(v.ModelSwitches, record)
}

func (v *Run) modelSwitchByRequestID(id string) (ModelSwitchRecord, bool) {
	if v.PendingModelSwitch != nil && v.PendingModelSwitch.RequestID == id {
		return v.PendingModelSwitch.record(ModelSwitchPhaseRequested, ModelSwitchBoundaryNextRequest, 0, v.PendingModelSwitch.RequestedAt), true
	}
	for i := len(v.ModelSwitches) - 1; i >= 0; i-- {
		if v.ModelSwitches[i].RequestID == id {
			return v.ModelSwitches[i], true
		}
	}
	return ModelSwitchRecord{}, false
}

// sameRequest reports whether an idempotent retry matches every stored field.
// A retry with the same request ID but different intent is a conflict.
func sameModelSwitch(previous ModelSwitchRecord, req ModelSwitchRequest) bool {
	return previous.RequestID == req.RequestID &&
		previous.FromModelID == req.CurrentModelID &&
		previous.ToModelID == req.ModelID &&
		previous.Source == req.Source &&
		previous.Operator == req.Operator &&
		previous.Reason == req.Reason &&
		previous.ExpectedControlVersion == req.ExpectedControlVersion
}

// RequestModelSwitch queues a model change for the next model request, or
// applies it immediately while the run is paused. authorize runs before any
// mutation and must recheck operator, tenant, tool/vision capability, data
// destination and model availability. The logical task clock, shared budget,
// workspace, evidence and committed results are never modified here.
func (r *Runtime) RequestModelSwitch(
	ctx context.Context, s Scope, taskID, runID string, req ModelSwitchRequest,
	authorize func(context.Context, string) error,
) error {
	if !validModelSwitchField(taskID, 128) || !validModelSwitchField(runID, 128) || !req.valid() || authorize == nil {
		return ErrInvalidControl
	}
	if err := authorize(ctx, req.ModelID); err != nil {
		return err
	}
	now := time.Now().UTC()
	if req.RequestedAt.IsZero() {
		req.RequestedAt = now
	}
	return r.Store.Change(ctx, s, func(g *Group) error {
		if err := r.admission(g); err != nil {
			return err
		}
		m, err := member(g, taskID)
		if err != nil || m.ID != taskID {
			return ErrScope
		}
		v := current(m)
		if v == nil || v.ID != runID || !active(v) || m.expired(v, now) {
			return ErrConflict
		}
		if previous, ok := v.modelSwitchByRequestID(req.RequestID); ok {
			if sameModelSwitch(previous, req) {
				return nil
			}
			return ErrConflict
		}
		// FromModelID is derived from the authoritative binding whenever one
		// exists. A caller-supplied value that contradicts it is rejected.
		if v.Model != nil && v.Model.ModelID != "" {
			if req.CurrentModelID != "" && req.CurrentModelID != v.Model.ModelID {
				return ErrConflict
			}
			req.CurrentModelID = v.Model.ModelID
		}
		if v.ControlVersion != req.ExpectedControlVersion {
			return ErrConflict
		}
		if v.PendingModelSwitch != nil && v.PendingModelSwitch.RequestID != req.RequestID {
			return ErrConflict
		}
		// Switching to the already-effective model is an idempotent no-op and
		// must not advance the generation or invalidate the active worker.
		if v.Model != nil && v.Model.ModelID == req.ModelID {
			boundary := ModelSwitchBoundaryNextRequest
			if v.Paused {
				boundary = ModelSwitchBoundaryPaused
			}
			v.appendModelSwitch(req.record(ModelSwitchPhaseApplied, boundary, v.ModelGeneration, now))
			return nil
		}
		if v.Paused {
			applyModelSwitch(v, req, ModelSwitchBoundaryPaused, now)
			return nil
		}
		pending := req
		v.PendingModelSwitch = &pending
		v.appendModelSwitch(req.record(ModelSwitchPhaseRequested, ModelSwitchBoundaryNextRequest, 0, now))
		return nil
	})
}

// ClaimModelSwitch is called only at a safe model-request boundary. It returns
// Changed=true when the caller must replace its model client and refresh its
// work generation. A paused switch applied earlier is adopted here, after a
// fresh authorization of the new binding, without changing the task timer.
// A rejected candidate model leaves the previous binding in effect when that
// binding is still authorized; the caller keeps running with Changed=false and
// Rejected=true instead of failing the task.
func (r *Runtime) ClaimModelSwitch(
	ctx context.Context, w Work, authorize func(context.Context, string) error,
) (ModelBindingResult, error) {
	if authorize == nil {
		return ModelBindingResult{}, ErrInvalidControl
	}
	g, err := r.Store.Read(ctx, w.Scope)
	if err != nil {
		return ModelBindingResult{}, err
	}
	m, err := member(g, w.Member.ID)
	if err != nil || m.ID != w.Member.ID {
		return ModelBindingResult{}, ErrScope
	}
	v := current(m)
	now := time.Now()
	if v == nil || v.ID != w.Run.ID || v.Owner != w.Run.Owner || v.State != "running" ||
		v.CancelRequested || !now.Before(v.Lease) || m.expired(v, now) || g.DeadlineReached(now) {
		return ModelBindingResult{}, ErrConflict
	}
	if v.ModelGeneration < w.Run.ModelGeneration {
		return ModelBindingResult{}, ErrConflict
	}
	// A switch applied while paused (or at an earlier boundary this worker has
	// not adopted yet) must be reauthorized before the worker adopts it. A
	// revocation that happened while paused is never bypassed.
	if v.ModelGeneration > w.Run.ModelGeneration {
		if v.Model == nil || v.Model.ModelID == "" {
			return ModelBindingResult{}, ErrConflict
		}
		if err := authorize(ctx, v.Model.ModelID); err != nil {
			return ModelBindingResult{}, err
		}
		return ModelBindingResult{Binding: *v.Model, Changed: true, GenerationChanged: true}, nil
	}
	if v.PendingModelSwitch == nil {
		return ModelBindingResult{}, nil
	}
	pending := *v.PendingModelSwitch
	if err := authorize(ctx, pending.ModelID); err != nil {
		if rejectErr := r.rejectModelSwitch(ctx, w, pending.RequestID, now); rejectErr != nil {
			return ModelBindingResult{}, rejectErr
		}
		// Distinguish a rejected candidate from a lost authorization for the
		// binding already in use. Only the latter may stop the task.
		currentModel := pending.CurrentModelID
		var current *RunModelBinding
		if v.Model != nil {
			current, currentModel = v.Model, v.Model.ModelID
		}
		if currentModel != "" {
			if currentErr := authorize(ctx, currentModel); currentErr != nil {
				return ModelBindingResult{}, currentErr
			}
		}
		out := ModelBindingResult{Rejected: true, RejectionReason: err.Error()}
		if current != nil {
			out.Binding = *current
		}
		return out, nil
	}
	applied := false
	var binding RunModelBinding
	err = r.Store.Change(ctx, w.Scope, func(g *Group) error {
		m, e := member(g, w.Member.ID)
		if e != nil {
			return e
		}
		v := current(m)
		now := time.Now()
		if v == nil || v.ID != w.Run.ID || v.Owner != w.Run.Owner || v.State != "running" ||
			v.CancelRequested || !now.Before(v.Lease) || g.DeadlineReached(now) ||
			v.ModelGeneration != w.Run.ModelGeneration ||
			v.PendingModelSwitch == nil || v.PendingModelSwitch.RequestID != pending.RequestID {
			return ErrConflict
		}
		boundary := ModelSwitchBoundaryNextRequest
		if v.Paused {
			boundary = ModelSwitchBoundaryPaused
		}
		applyModelSwitch(v, *v.PendingModelSwitch, boundary, now)
		applied, binding = true, *v.Model
		return nil
	})
	if err != nil {
		return ModelBindingResult{}, err
	}
	return ModelBindingResult{Binding: binding, Changed: applied, GenerationChanged: applied}, nil
}

// ModelBindingResult reports the concrete model selected for the next request.
// Rejected is set when the requested candidate failed authorization but the
// current binding remains valid; the worker continues using Binding.
type ModelBindingResult struct {
	Binding           RunModelBinding
	Changed           bool
	GenerationChanged bool
	Rejected          bool
	RejectionReason   string
}

func (r *Runtime) rejectModelSwitch(ctx context.Context, w Work, requestID string, at time.Time) error {
	return r.Store.Change(ctx, w.Scope, func(g *Group) error {
		m, err := member(g, w.Member.ID)
		if err != nil {
			return err
		}
		v := current(m)
		if v == nil || v.ID != w.Run.ID || v.Owner != w.Run.Owner ||
			v.PendingModelSwitch == nil || v.PendingModelSwitch.RequestID != requestID {
			return ErrConflict
		}
		req := *v.PendingModelSwitch
		v.PendingModelSwitch = nil
		v.appendModelSwitch(req.record(ModelSwitchPhaseRejected, ModelSwitchBoundaryNextRequest, 0, at))
		return nil
	})
}
