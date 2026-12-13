package service

import (
	"context"
	"strings"

	"gorm.io/gorm"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// OwnedWebSandboxSession asks for the same owner-scoped read as any other
// mutation, with an additional live channel lookup. An administrator's right
// to read or reply to a conversation never implies a right to run a PTY.
func OwnedWebSandboxSession(ctx context.Context, sessions interfaces.SessionService, sessionID string) (*types.Session, error) {
	if sessions == nil || sessionID == "" || types.IsIMSandboxTurn(ctx) {
		return nil, apperrors.ErrSessionNotFound
	}
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 {
		return nil, apperrors.ErrSessionNotFound
	}
	s, err := sessions.GetOwnedSession(context.WithValue(ctx, webSandboxReadKey{}, true), sessionID)
	if err != nil {
		return nil, err
	}
	if !types.SessionAllowsWebSandbox(s) || s.ID != sessionID || s.TenantID != tenant {
		return nil, apperrors.ErrSessionNotFound
	}
	if uid, ok := types.UserIDFromContext(ctx); ok && uid != "" && s.UserID != "" && s.UserID != uid {
		return nil, apperrors.ErrSessionNotFound
	}
	return s, nil
}

type webSandboxReadKey struct{}

// attachWebSandboxOrigin never relies on the client's current channel or
// agent. GetIMPlatform deliberately includes mappings retired by /clear.
func (s *sessionService) attachWebSandboxOrigin(ctx context.Context, session *types.Session) error {
	if session == nil {
		return apperrors.ErrSessionNotFound
	}
	var err error
	strict, _ := ctx.Value(webSandboxReadKey{}).(bool)
	if session.IMPlatform == "" || strict {
		platform, lookupErr := s.sessionRepo.GetIMPlatform(ctx, session.TenantID, session.ID)
		err = lookupErr
		if platform != "" {
			session.IMPlatform = platform
		}
	}
	allowed := err == nil && types.SessionAllowsWebSandbox(session)
	session.WebSandboxAllowed = &allowed
	return err
}

// webSandboxAllowed precedes placement, existing-pin lookup, Lite fallback,
// and manager access. It uses the conversation tenant, never a shared
// agent's configuration tenant. A missing/failed lookup cannot choose a
// different backend. With no persistent session there is nothing to route.
func (p *SessionSandboxPinner) webSandboxAllowed(ctx context.Context, sessionID string) (bool, error) {
	if types.IsIMSandboxTurn(ctx) {
		return false, nil
	}
	if p == nil || strings.TrimSpace(sessionID) == "" {
		return true, nil
	}
	if p.db == nil || sessionID != strings.TrimSpace(sessionID) {
		return false, apperrors.ErrSessionNotFound
	}
	var row struct {
		TenantID        uint64
		OwnerAuthSource string
		Description     string
		Octo            bool
	}
	result := p.db.WithContext(ctx).Model(&types.Session{}).Where("sessions.id = ?", sessionID).
		Select("sessions.tenant_id, sessions.owner_auth_source, sessions.description, EXISTS (SELECT 1 FROM im_channel_sessions ics WHERE ics.session_id = sessions.id AND ics.platform = ?) AS octo", "octo").Scan(&row)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected != 1 {
		return false, gorm.ErrRecordNotFound
	}
	if tenant, ok := types.SandboxTenantIDFromContext(ctx); ok && tenant != 0 && tenant != row.TenantID {
		return false, apperrors.ErrSessionNotFound
	}
	return !row.Octo && types.SessionAllowsWebSandbox(&types.Session{OwnerAuthSource: row.OwnerAuthSource, Description: row.Description}), nil
}

// Host and remote workspace clients also accept lightweight pin readers.
// The persistent reader always checks provenance before consulting a placer.
func canUseWebSandbox(ctx context.Context, pins sessionSandboxPinReader, sessionID string) bool {
	if types.IsIMSandboxTurn(ctx) {
		return false
	}
	if p, ok := pins.(interface {
		webSandboxAllowed(context.Context, string) (bool, error)
	}); ok {
		allowed, err := p.webSandboxAllowed(ctx, sessionID)
		return err == nil && allowed
	}
	return true
}
