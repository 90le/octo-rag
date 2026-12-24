package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
)

// WorkspacePolicy uses nil for inheritance. An explicit zero quota is never unlimited.
type WorkspacePolicy struct {
	Enabled         *bool  `json:"enabled,omitempty"`
	Web             *bool  `json:"web,omitempty"`
	IM              *bool  `json:"im,omitempty"`
	PersonalCleanup *bool  `json:"personal_cleanup,omitempty"`
	RestoreHistory  *bool  `json:"restore_history,omitempty"`
	SessionBytes    *int64 `json:"session_bytes,omitempty"`
	UserBytes       *int64 `json:"user_bytes,omitempty"`
	TenantBytes     *int64 `json:"tenant_bytes,omitempty"`
	FileBytes       *int64 `json:"file_bytes,omitempty"`
	IdleDays        *int64 `json:"idle_days,omitempty"`
	Versions        *int64 `json:"versions,omitempty"`
	ReminderDays    *int64 `json:"reminder_days,omitempty"`
	TrashDays       *int64 `json:"trash_days,omitempty"`
}

// One revision covers workspace defaults AND all named overrides so a stale
// editor cannot save against a different parent policy.
type workspaceSettings struct {
	Defaults  WorkspacePolicy            `json:"defaults"`
	Overrides map[string]WorkspacePolicy `json:"overrides"`
}

type workspacePolicyRow struct {
	TenantID  uint64 `gorm:"primaryKey;autoIncrement:false"`
	Revision  int64
	Settings  string
	UpdatedBy string
	Reason    string
	UpdatedAt time.Time
}

func (workspacePolicyRow) TableName() string { return "workspace_policies" }

// WorkspacePolicyScope binds an observed revision to its authenticated editor
// and target. A client echo is only a precondition, never an authorization.
type WorkspacePolicyScope struct {
	Tenant string `json:"tenant"`
	Actor  string `json:"actor"`
	Config string `json:"config"`
}

// WorkspacePolicyView returns stored defaults, overrides and their shared revision.
type WorkspacePolicyView struct {
	PreviewToken     string                            `json:"preview_token,omitempty"`
	Scope            *WorkspacePolicyScope             `json:"scope,omitempty"`
	Revision         int64                             `json:"revision"`
	Backend          string                            `json:"backend,omitempty"`
	ShorterRetention bool                              `json:"shorter_retention,omitempty"`
	Defaults         WorkspacePolicy                   `json:"defaults"`
	Override         *WorkspacePolicy                  `json:"override,omitempty"`
	Preview          map[string]WorkspacePolicyPreview `json:"preview,omitempty"`
}

// WorkspacePolicyPreview reflects stored policy only. It never grants project access.
type WorkspacePolicyPreview struct {
	PersonalCleanup bool              `json:"personal_cleanup"`
	RestoreHistory  bool              `json:"restore_history"`
	Allowed         bool              `json:"allowed_by_settings"`
	DeniedBy        string            `json:"denied_by,omitempty"`
	Limits          map[string]int64  `json:"limits"`
	Sources         map[string]string `json:"sources"`
}

// ErrWorkspacePolicyUnavailable indicates that the policy cannot safely be evaluated.
var ErrWorkspacePolicyUnavailable = errors.New("workspace persistence policy unavailable")

func (p WorkspacePolicy) limits() map[string]*int64 {
	return map[string]*int64{
		"session_bytes": p.SessionBytes, "user_bytes": p.UserBytes, "tenant_bytes": p.TenantBytes,
		"file_bytes": p.FileBytes, "idle_days": p.IdleDays, "versions": p.Versions,
		"reminder_days": p.ReminderDays, "trash_days": p.TrashDays,
	}
}

func (p WorkspacePolicy) valid() bool {
	for name, v := range p.limits() {
		if v != nil && (*v < 0 || (strings.HasSuffix(name, "_days") && *v > 36500) || (name == "versions" && *v > 1000000) || *v > 1<<53-1) {
			return false
		}
	}
	return true
}

func decodePolicy(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return ErrWorkspacePolicyUnavailable
	}
	return nil
}

func (s *TenantSandboxConfigService) loadWorkspaceSettings(ctx context.Context, tenant uint64) (workspaceSettings, int64, error) {
	var row workspacePolicyRow
	var cfg workspaceSettings
	db := repository.GormDB(s.repo)
	if db == nil || tenant == 0 {
		return cfg, 0, ErrWorkspacePolicyUnavailable
	}
	res := db.WithContext(ctx).Where("tenant_id = ?", tenant).Find(&row)
	if res.Error != nil {
		return cfg, 0, ErrWorkspacePolicyUnavailable
	}
	if res.RowsAffected == 0 {
		return workspaceSettings{Overrides: make(map[string]WorkspacePolicy)}, 0, nil
	}
	if row.Revision < 1 || decodePolicy([]byte(row.Settings), &cfg) != nil || cfg.Overrides == nil || !cfg.Defaults.valid() {
		return workspaceSettings{}, 0, ErrWorkspacePolicyUnavailable
	}
	for _, p := range cfg.Overrides {
		if !p.valid() {
			return workspaceSettings{}, 0, ErrWorkspacePolicyUnavailable
		}
	}
	return cfg, row.Revision, nil
}

func (s *TenantSandboxConfigService) workspaceBackend(ctx context.Context, tenant uint64, id string) (*types.TenantSandboxConfigEntity, error) {
	e, err := s.Get(ctx, tenant, id)
	if err != nil {
		return nil, ErrWorkspacePolicyUnavailable
	}
	if e == nil || e.TenantID != tenant || e.ID != id || e.Config == nil || e.IsCordoned(time.Now(), types.SandboxCordonLease) {
		return nil, apperrors.NewNotFoundError("sandbox config unavailable")
	}
	return e, nil
}

// WorkspacePolicySettings is management-only. Never expose a lender's settings
// through a session pin or accept a tenant supplied in the request body.
func (s *TenantSandboxConfigService) WorkspacePolicySettings(ctx context.Context, tenant uint64, id string, edit *WorkspacePolicyEdit) (WorkspacePolicyView, error) {
	var out WorkspacePolicyView
	caller, ok := types.TenantIDFromContext(ctx)
	actor, _ := types.UserIDFromContext(ctx)
	sessionTenant, _ := types.SessionTenantIDFromContext(ctx)
	if !ok || sessionTenant != tenant || caller != tenant || tenant == 0 || !types.TenantRoleFromContext(ctx).HasPermission(types.TenantRoleAdmin) || actor == "" {
		return out, apperrors.NewForbiddenError("workspace admin required")
	}
	scope := WorkspacePolicyScope{Tenant: strconv.FormatUint(tenant, 10), Actor: actor, Config: id}
	// Existing API clients may send revision-only patches. Browser writes always
	// carry the GET scope, including when Axios retries after refreshing a token.
	if edit != nil && edit.ExpectedScope != nil && *edit.ExpectedScope != scope {
		return out, apperrors.NewForbiddenError("workspace policy scope changed")
	}
	out.Scope = &scope
	var backendVersion time.Time
	if id != "" {
		backend, err := s.workspaceBackend(ctx, tenant, id)
		if err != nil {
			return out, err
		}
		out.Backend = backend.Config.SandboxType
		backendVersion = backend.UpdatedAt.UTC()
	}
	cfg, rev, err := s.loadWorkspaceSettings(ctx, tenant)
	if err != nil {
		return out, err
	}
	disabled, err := s.WorkspaceScriptsDisabled(ctx, tenant)
	if err != nil {
		return out, ErrWorkspacePolicyUnavailable
	}
	if edit != nil {
		before := computeWorkspaceDecision(WorkspacePolicyInput{}, cfg.Defaults, nil, cfg.Overrides[id])
		if edit.Revision == nil || *edit.Revision != rev {
			return out, apperrors.NewConflictError("reload workspace policy")
		}
		p := cfg.Defaults
		if id != "" {
			p = cfg.Overrides[id]
		}
		patch := bytes.TrimSpace(edit.Patch)
		reason := strings.TrimSpace(edit.Reason)
		if len(patch) == 0 || patch[0] != '{' || reason == "" || len(reason) > 512 || decodePolicy(patch, &p) != nil || !p.valid() {
			return out, apperrors.NewBadRequestError("invalid workspace policy or reason")
		}
		if id == "" {
			cfg.Defaults = p
		} else {
			cfg.Overrides[id] = p
		}
		// An optimistic precondition, never an authorization. The stored
		// config ID, provider and update time identify a backend version
		// without serializing its credentials. Old PATCH clients have neither
		// field and still require admin permission and the shared revision.
		if edit.PreviewOnly || edit.ExpectedScope != nil || edit.PreviewToken != "" {
			raw, err := json.Marshal([]any{scope, rev, disabled, out.Backend, backendVersion, edit.Patch, reason})
			if err != nil {
				return out, err
			}
			digest := sha256.Sum256(raw)
			token := hex.EncodeToString(digest[:])
			if edit.PreviewOnly {
				out.PreviewToken = token
			} else if edit.PreviewToken != token || edit.ExpectedScope == nil {
				return WorkspacePolicyView{}, apperrors.NewConflictError("workspace policy preview changed")
			}
		}
		after := computeWorkspaceDecision(WorkspacePolicyInput{}, cfg.Defaults, nil, cfg.Overrides[id])
		for _, key := range []string{"idle_days", "trash_days", "versions"} {
			if after.Limits[key] < before.Limits[key] {
				out.ShorterRetention = true
			}
			if out.ShorterRetention && !edit.ConfirmShorterRetention && !edit.PreviewOnly {
				return out, apperrors.NewBadRequestError("confirm shorter workspace retention")
			}
		}
		if !edit.PreviewOnly {
			raw, err := json.Marshal(cfg)
			if err != nil {
				return out, err
			}
			row := workspacePolicyRow{TenantID: tenant, Revision: rev + 1, Settings: string(raw), UpdatedBy: actor, UpdatedAt: time.Now().UTC(), Reason: reason}
			db := repository.GormDB(s.repo).WithContext(ctx)
			if rev == 0 {
				db = db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
			} else {
				db = db.Where("tenant_id = ? AND revision = ?", tenant, rev).Updates(&row)
			}
			if db.Error != nil {
				return out, ErrWorkspacePolicyUnavailable
			}
			if db.RowsAffected != 1 {
				return out, apperrors.NewConflictError("reload workspace policy")
			}
			rev++
		}
	}
	out.Revision = rev
	out.Defaults = cfg.Defaults
	if id != "" {
		p := cfg.Overrides[id]
		out.Override = &p
	}
	out.Preview = make(map[string]WorkspacePolicyPreview)
	for _, channel := range []string{"web", "im"} {
		d := computeWorkspaceDecision(WorkspacePolicyInput{Channel: channel, Writable: true, StorageRemaining: 1<<53 - 1}, cfg.Defaults, nil, cfg.Overrides[id])
		if channel == "im" && id != "" && out.Backend != "docker" {
			d.DeniedBy = "backend"
		}
		if disabled {
			d.DeniedBy = "scripts_disabled"
		}
		out.Preview[channel] = WorkspacePolicyPreview{
			Allowed: d.DeniedBy == "", DeniedBy: d.DeniedBy, Limits: d.Limits, Sources: d.Sources,
			PersonalCleanup: d.CanCleanup && !disabled && d.DeniedBy != "backend",
			RestoreHistory:  d.CanRestoreHistory && d.DeniedBy == "",
		}
	}
	return out, nil
}

// WorkspacePolicyEdit applies a partial update against the observed revision.
type WorkspacePolicyEdit struct {
	PreviewToken            string                `json:"preview_token,omitempty"`
	ExpectedScope           *WorkspacePolicyScope `json:"expected_scope,omitempty"`
	PreviewOnly             bool                  `json:"-"`
	ConfirmShorterRetention bool                  `json:"confirm_shorter_retention"`
	Revision                *int64                `json:"revision"`
	Patch                   json.RawMessage       `json:"patch"`
	Reason                  string                `json:"reason"`
}

// WorkspacePolicyInput holds trusted server inputs. Callers obtain grants, pin, ceilings and usage
// again before committing; a preview is neither a grant nor a reservation.
type WorkspacePolicyInput struct {
	// Only the current native admission can authorize writing the initiating
	// IM user's own project. It never promotes the synthetic workspace role.
	nativeWriter                                      bool
	SessionTenant                                     uint64
	Pin                                               SandboxPin
	Channel                                           string
	Supported, Isolated, Authorized, Writable, Frozen bool
	FileDelivery, SandboxOnly, TextOnly, Stopped      bool
	// Project is the trusted server-side project capability. It is independent
	// of file delivery and never inferred from Shell or Skill permissions.
	Project                           bool
	HardLimits                        WorkspacePolicy
	SessionUsed, UserUsed, TenantUsed int64
	StorageRemaining                  int64
}

// WorkspaceDecision describes permitted actions and the remaining capacity for this turn.
type WorkspaceDecision struct {
	storageRemaining                                 int64
	OwnerTenant                                      uint64
	OwnerRevision, ProviderRevision                  int64
	CanRead, CanWrite, CanCleanup, CanRestoreHistory bool
	Remaining                                        int64
	Limits                                           map[string]int64
	Sources                                          map[string]string
	DeniedBy                                         string
}

func (d *WorkspaceDecision) tighten(p WorkspacePolicy, source string) {
	for key, limit := range p.limits() {
		if limit == nil {
			continue
		}
		if v, exists := d.Limits[key]; !exists || *limit < v {
			d.Limits[key] = *limit
			d.Sources[key] = source
		}
	}
	if p.PersonalCleanup != nil && !*p.PersonalCleanup {
		d.CanCleanup = false
	}
	if p.RestoreHistory != nil && !*p.RestoreHistory {
		d.CanRestoreHistory = false
	}
}

func (p WorkspacePolicy) allows(channel string, inherit bool) bool {
	enabled := p.Enabled
	allowed := p.Web
	if channel == "im" {
		allowed = p.IM
	}
	return (enabled == nil && inherit || enabled != nil && *enabled) && (allowed == nil && inherit || allowed != nil && *allowed)
}

// ResolveWorkspacePolicy intersects session, provider and deployment restrictions.
func (s *TenantSandboxConfigService) ResolveWorkspacePolicy(ctx context.Context, in WorkspacePolicyInput) (WorkspaceDecision, error) {
	deny := func(reason string) (WorkspaceDecision, error) { return WorkspaceDecision{DeniedBy: reason}, nil }
	sessionTenant, ok := types.SessionTenantIDFromContext(ctx)
	if !ok || sessionTenant != in.SessionTenant {
		return deny("tenant")
	}
	if !in.Supported || !in.Isolated || !in.Authorized || in.Frozen || in.Stopped || in.Pin.IsZero() || in.SandboxOnly ||
		in.SessionTenant == 0 || (in.Channel != "web" && in.Channel != "im") {
		return deny("scope")
	}
	provider := in.Pin.TenantOr(in.SessionTenant)
	active, activeOK := types.TenantIDFromContext(ctx)
	if !activeOK || active == 0 || (active != sessionTenant && active != provider) {
		return deny("tenant")
	}
	if in.Channel == "im" && (provider != in.SessionTenant || (!in.FileDelivery && !in.Project)) {
		return deny("im")
	}
	if !in.HardLimits.valid() || min(in.StorageRemaining, in.SessionUsed, in.UserUsed, in.TenantUsed) < 0 {
		return WorkspaceDecision{}, ErrWorkspacePolicyUnavailable
	}
	owner, rev, err := s.loadWorkspaceSettings(ctx, in.SessionTenant)
	if err != nil {
		return WorkspaceDecision{}, err
	}

	machine, providerRev := owner, rev
	if provider != in.SessionTenant {
		// The active role can belong to a lending workspace. Resolve the
		// session owner's current membership independently before inspecting
		// the provider. A provider admin grant must never confer write access.
		actor, actorOK := types.UserIDFromContext(ctx)
		if !actorOK || actor == "" {
			return deny("membership")
		}
		member, membershipErr := repository.NewTenantMemberRepository(repository.GormDB(s.repo)).Get(ctx, actor, sessionTenant)
		if membershipErr != nil {
			return WorkspaceDecision{}, ErrWorkspacePolicyUnavailable
		}
		if member == nil || member.Status != types.TenantMemberStatusActive || !member.Role.IsValid() {
			return deny("membership")
		}
		in.Writable = in.Writable && member.Role.HasPermission(types.TenantRoleContributor)
		machine, providerRev, err = s.loadWorkspaceSettings(ctx, provider)
		if err != nil {
			return WorkspaceDecision{}, err
		}

	}
	if _, err = s.workspaceBackend(ctx, provider, in.Pin.ConfigID); err != nil {
		return WorkspaceDecision{}, ErrWorkspacePolicyUnavailable
	}
	for _, tenant := range []uint64{in.SessionTenant, provider} {
		disabled, readErr := s.WorkspaceScriptsDisabled(ctx, tenant)
		if readErr != nil {
			return WorkspaceDecision{}, ErrWorkspacePolicyUnavailable
		}
		if disabled {
			return deny("scripts_disabled")
		}
		if provider == in.SessionTenant {
			break
		}
	}
	var lender *WorkspacePolicy
	if provider != in.SessionTenant {
		lender = &machine.Defaults
	}
	writer := types.TenantRoleFromContext(ctx).HasPermission(types.TenantRoleContributor)
	in.Writable = in.Writable && (writer || in.Channel == "im" && in.nativeWriter) && !in.TextOnly
	d := computeWorkspaceDecision(in, owner.Defaults, lender, machine.Overrides[in.Pin.ConfigID])
	d.OwnerTenant = in.SessionTenant
	d.OwnerRevision = rev
	d.ProviderRevision = providerRev
	return d, nil
}

func computeWorkspaceDecision(in WorkspacePolicyInput, owner WorkspacePolicy, provider *WorkspacePolicy, override WorkspacePolicy) WorkspaceDecision {
	d := WorkspaceDecision{
		CanRead: true, CanCleanup: in.Writable, CanRestoreHistory: in.Writable,
		Limits: make(map[string]int64), Sources: make(map[string]string),
	}
	defaults := map[string]int64{
		"session_bytes": 1 << 30, "user_bytes": 5 << 30, "tenant_bytes": 100 << 30,
		"file_bytes": 100 << 20, "idle_days": 30, "versions": 10, "reminder_days": 3, "trash_days": 7,
	}
	d.tighten(owner, "workspace")
	for k, v := range defaults {
		if _, ok := d.Limits[k]; !ok {
			d.Limits[k] = v
			d.Sources[k] = "default"
		}
	}
	d.tighten(in.HardLimits, "deployment")
	if provider != nil {
		d.tighten(*provider, "provider")
		for key, val := range provider.limits() {
			if val == nil && defaults[key] < d.Limits[key] {
				d.Limits[key] = defaults[key]
				d.Sources[key] = "provider"
			}
		}
	}
	d.tighten(override, "sandbox")
	deny := func(reason string) WorkspaceDecision {
		return WorkspaceDecision{DeniedBy: reason, Limits: d.Limits, Sources: d.Sources}
	}
	if !owner.allows(in.Channel, false) {
		return deny("workspace")
	}
	if provider != nil && !provider.allows(in.Channel, false) {
		return deny("provider")
	}
	if !override.allows(in.Channel, true) {
		return deny("sandbox")
	}
	if !in.HardLimits.allows(in.Channel, true) {
		return deny("deployment")
	}
	d.storageRemaining = in.StorageRemaining
	d.Remaining = max(int64(0), min(in.StorageRemaining, d.Limits["session_bytes"]-in.SessionUsed, d.Limits["user_bytes"]-in.UserUsed, d.Limits["tenant_bytes"]-in.TenantUsed))
	switch {
	case !in.Writable || in.TextOnly:
		d.DeniedBy = "read_only"
	case d.Remaining == 0 || d.Limits["file_bytes"] == 0 || d.Limits["versions"] == 0 || d.Limits["idle_days"] == 0:
		d.DeniedBy = "capacity"
	default:
		d.CanWrite = true
	}
	d.CanRestoreHistory = d.CanRestoreHistory && d.CanWrite
	return d
}
