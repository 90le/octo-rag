package im

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

type runtimeStatusTestAdapter struct {
	lifecycleTestAdapter
	state ChannelRuntimeStatus
	diag  *ChannelRuntimeDiagnostics
}

func (a *runtimeStatusTestAdapter) RuntimeStatus() ChannelRuntimeStatus { return a.state }
func (a *runtimeStatusTestAdapter) ChannelRuntimeDiagnostics() *ChannelRuntimeDiagnostics {
	return a.diag
}

func TestRuntimeStatusDoesNotConfuseEnabledOrInitializedWithOnline(t *testing.T) {
	a := &runtimeStatusTestAdapter{state: ChannelRuntimeStatus{State: "stopped", ErrorCode: "server_disconnect_12"}}
	s := &Service{channels: map[string]*channelState{"test": {Channel: &IMChannel{ID: "test", Enabled: true}, Adapter: a}}}
	if s.channelRuntimeStatus("test", true).State != "stopped" {
		t.Fatal("enabled stopped transport reported online")
	}
	if s.channelRuntimeStatus("test", false).State != "disabled" {
		t.Fatal("disabled configuration ignored")
	}
	if s.channelRuntimeStatus("absent", true).State != "unavailable" {
		t.Fatal("uninitialized transport reported online")
	}
	s.channels["test"].Adapter = &lifecycleTestAdapter{}
	if s.channelRuntimeStatus("test", true).State != "initialized" {
		t.Fatal("other adapter readiness invented")
	}
	ch := IMChannel{Enabled: true, RuntimeStatus: &a.state}
	b, _ := json.Marshal(SummarizeIMChannel(ch))
	if !strings.Contains(string(b), `"runtime_status":{"state":"stopped","error_code":"server_disconnect_12"`) {
		t.Fatalf("summary lost runtime diagnosis: %s", b)
	}
}

func TestRuntimeDiagnosticsVisibleOnlyToAdmins(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := &runtimeStatusTestAdapter{
		state: ChannelRuntimeStatus{State: "online"},
		diag: &ChannelRuntimeDiagnostics{
			LastFrameAt:           &now,
			LastPongAt:            &now,
			LastAckAt:             &now,
			LastAcceptedAt:        &now,
			LastDropReason:        "scope_denied",
			HeartbeatFailures:     2,
			RESTHeartbeatFailures: 1,
			IntakeTimeouts:        3,
			IntakeQueueDepth:      4,
			IntakeOldestWaitMs:    125,
			ExecQueueDepth:        5,
			ReconnectCount:        6,
		},
	}
	s := &Service{channels: map[string]*channelState{
		"octo-1": {Channel: &IMChannel{ID: "octo-1", Platform: "octo", Enabled: true}, Adapter: a},
	}}
	status := s.channelRuntimeStatus("octo-1", true)
	if status.Diagnostics == nil || status.Diagnostics.ReconnectCount != 6 || status.Diagnostics.ExecQueueDepth != 5 {
		t.Fatalf("expected runtime diagnostics attached, got %+v", status.Diagnostics)
	}
	ch := IMChannel{ID: "octo-1", Platform: "octo", Enabled: true, RuntimeStatus: status}

	// Default SummarizeIMChannel strips diagnostics.
	if SummarizeIMChannel(ch).RuntimeStatus.Diagnostics != nil {
		t.Fatal("SummarizeIMChannel must strip diagnostics without admin role")
	}
	// Non-admin role strips diagnostics.
	for _, role := range []types.TenantRole{types.TenantRoleViewer, types.TenantRole("member"), ""} {
		got := SummarizeIMChannelsForRole([]IMChannel{ch}, role)
		if got[0].RuntimeStatus.Diagnostics != nil {
			t.Fatalf("role %q must not see diagnostics", role)
		}
	}
	// Admin and Owner roles receive all 13 diagnostic fields.
	for _, role := range []types.TenantRole{types.TenantRoleAdmin, types.TenantRoleOwner} {
		got := SummarizeIMChannelsForRole([]IMChannel{ch}, role)
		d := got[0].RuntimeStatus.Diagnostics
		if d == nil || d.HeartbeatFailures != 2 || d.RESTHeartbeatFailures != 1 ||
			d.IntakeTimeouts != 3 || d.IntakeQueueDepth != 4 || d.IntakeOldestWaitMs != 125 ||
			d.ExecQueueDepth != 5 || d.ReconnectCount != 6 || d.LastDropReason != "scope_denied" {
			t.Fatalf("role %q got unexpected diagnostics: %+v", role, d)
		}
	}
}
