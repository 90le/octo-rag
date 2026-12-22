package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Simulate only the office selector, sandbox and model. The normal adapter
// dispatch, persisted channel, admission, queue, locking and rechecks run.
type managedBridgeSessions struct {
	*bridgeSessions
	prepared []string
	revoke   func() error
	calls    chan [2]string
}

func (s *managedBridgeSessions) PrepareIMSandboxTurn(ctx context.Context) (context.Context, error) {
	g, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !g.ManagedSelected || g.Revalidate(ctx) != nil {
		return nil, types.ErrIMSandboxDenied
	}
	s.prepared = append(s.prepared, g.ConfigID)
	if s.revoke != nil {
		if err := s.revoke(); err != nil {
			return nil, err
		}
	}
	return ctx, nil
}

func (s *managedBridgeSessions) AgentQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	g, _ := types.IMSandboxGrantFromContext(ctx)
	s.calls <- [2]string{g.ConfigID, req.CustomAgent.Config.SandboxConfigID}
	return bus.Emit(ctx, event.Event{ID: "done", Type: event.EventAgentComplete, SessionID: req.Session.ID, Data: event.AgentCompleteData{FinalAnswer: "ok"}})
}

func TestOctoIMManagedEnvironmentFlow(t *testing.T) {
	for _, mode := range []string{"allowed", "revoked-before-prepare", "revoked-during-prepare", "revoked-with-prepare-error"} {
		t.Run(mode, func(t *testing.T) {
			f := newResendFixture(t)
			f.transport.allow = false
			sessions := &managedBridgeSessions{bridgeSessions: f.sessions, calls: make(chan [2]string, 2)}
			f.service.sessionService = sessions
			agent := f.service.agentService.(*stubIMAgentService).agent
			agent.Config.IMManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"first", "second"}}
			db := f.service.db
			require.NoError(t, db.Exec("ALTER TABLE sessions ADD COLUMN sandbox_config_id TEXT").Error)
			const initial = `{"account_id":"account","bot_uid":"bot","im_sandbox_candidate_ids":["first","second"]}`
			const restricted = `{"account_id":"account","bot_uid":"bot","im_sandbox_candidate_ids":["first"]}`
			f.service.channels["channel"].Channel.Credentials = Credentials(initial)
			set := func(value string) error {
				return db.Exec("UPDATE im_channels SET credentials=? WHERE id='channel'", []byte(value)).Error
			}
			require.NoError(t, set(initial))
			req := f.admit(t, "owner", "group", "检查办公环境", "")
			require.NoError(t, db.Exec("UPDATE sessions SET sandbox_config_id='second' WHERE id=?", req.session.ID).Error)
			var selections [][]string
			f.service.ConfigureIMEnvironmentSelector(func(ctx context.Context, ids []string) (context.Context, error) {
				selections = append(selections, ids)
				grant, ok := types.IMSandboxGrantFromContext(ctx)
				if !ok || grant.ConfigID != "named-sandbox" || !grant.ManagedRequired || grant.Revalidate(ctx) != nil {
					return nil, types.ErrIMSandboxDenied
				}
				grant.ConfigID = "second"
				grant.ManagedSelected = true
				return types.WithIMSandboxGrant(ctx, grant), nil
			}, nil)
			switch mode {
			case "revoked-before-prepare":
				f.adapter.revoked.Store(true)
			case "revoked-during-prepare":
				sessions.revoke = func() error { return set(restricted) }
			case "revoked-with-prepare-error":
				sessions.revoke = func() error {
					if err := set(restricted); err != nil {
						return err
					}
					return types.ErrIMSandboxDenied
				}
			}
			f.service.executeQARequest(req)
			if mode == "revoked-before-prepare" {
				require.Empty(t, selections)
				require.Empty(t, sessions.prepared)
			} else {
				require.Equal(t, [][]string{{"first", "second"}}, selections)
				require.Equal(t, []string{"second"}, sessions.prepared)
			}
			if mode == "allowed" {
				require.Len(t, sessions.calls, 1)
				require.Equal(t, [2]string{"second", "second"}, <-sessions.calls)
			} else {
				require.Empty(t, sessions.calls, "no model or alternate sandbox after revocation")
			}
			require.Equal(t, "named-sandbox", agent.Config.SandboxConfigID)
			var pinned string
			require.NoError(t, db.Raw("SELECT sandbox_config_id FROM sessions WHERE id = ?", req.session.ID).Row().Scan(&pinned))
			require.Equal(t, "second", pinned)
		})
	}
}
