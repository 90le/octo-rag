package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type draftTargetReader struct{ duringRead func() }

func (r *draftTargetReader) ReadWorkspaceDraft(context.Context, string, string) (string, string, string, string, error) {
	if r.duringRead != nil {
		r.duringRead()
	}
	return "notes.md", "notes", "draft", "rev", nil
}

func TestWorkspaceDraftConfirmRechecksTarget(t *testing.T) {
	for _, mode := range []string{"changed", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			require.NoError(t, err)
			raw, err := db.DB()
			require.NoError(t, err)
			defer func() { require.NoError(t, raw.Close()) }()
			require.NoError(t, db.AutoMigrate(&types.AuditLog{}, &types.KnowledgeBase{}, &shared.Proposal{}))
			require.NoError(t, db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 1, Name: "Reports"}).Error)
			svc := NewService(&shared.Base{DB: db})
			p := shared.Principal{TenantID: 1, AccountID: "account", UserID: "user", ScopeID: "scope", ChannelID: "channel", MessageID: "request", ManageKnowledgeBaseIDs: []string{"kb"}, KnowledgeBaseIDs: []string{"kb"}}
			reader := &draftTargetReader{}
			p.Validate = func(context.Context) (shared.Principal, error) { return p, nil }
			turn := func() context.Context {
				ctx := types.WithCaller(t.Context(), types.Caller{TenantID: 1, UserID: p.UserID, Role: types.TenantRoleContributor})
				ctx = types.WithIMWorkspaceIdentity(types.WithExecutionTenant(ctx, 1), types.IMWorkspaceIdentity{SessionID: "session", StableIdentity: "stable", TenantID: 1, ConnectionID: p.ChannelID, Subject: p.UserID, ScopeID: p.ScopeID, AccountID: p.AccountID, Project: true})
				return shared.WithTurnCarrier(shared.WithPrincipal(ctx, p), func(c *shared.TurnCarrier) { c.WorkspaceDraftReader = reader })
			}
			row, err := svc.Propose(turn(), shared.ManagementInput{Action: "save_draft", KnowledgeBaseID: "kb", WorkspacePath: "notes.md"})
			require.NoError(t, err)
			p.MessageID, p.MessageText = "confirmation", row.ConfirmationCommand
			expected := shared.ErrConflict
			reader.duringRead = func() {
				if mode == "revoked" {
					p.ManageKnowledgeBaseIDs = nil
					expected = shared.ErrDenied
					return
				}
				require.NoError(t, db.Model(&types.KnowledgeBase{}).Where("id=?", "kb").UpdateColumn("updated_at", time.Now().Add(time.Minute)).Error)
			}
			_, err = svc.Confirm(turn(), row.ID, false)
			require.ErrorIs(t, err, expected)
			var failed shared.Proposal
			require.NoError(t, db.First(&failed, "id=?", row.ID).Error)
			require.Equal(t, "failed", failed.Status)
		})
	}
}
