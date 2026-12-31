package octo

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	relayActiveGroup = `{"group_no":"1234567890abcdef1234567890abcdef","status":1}`
	relaySender      = `{"uid":"sender_bot","role":2,"robot":1,"owner_uid":"one"}`
	relayExpert      = `{"uid":"expert_bot","role":0,"robot":1,"owner_uid":"two"}`
	relayViewer      = `{"uid":"viewer","role":1,"robot":0}`
)

func relayProbeFixture(t *testing.T, group, roster string, status int) (*Adapter, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("expected only authenticated GET without query parameters")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1/bot/groups/1234567890abcdef1234567890abcdef":
			_, _ = fmt.Fprint(w, group)
		case "/v1/bot/groups/1234567890abcdef1234567890abcdef/members":
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, roster)
		default:
			t.Error("unexpected probe path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return &Adapter{uid: "sender_bot", api: &apiClient{token: "fixture", base: server.URL, http: server.Client()}}, &calls
}

func TestRelayPreflightReadOnlyAudience(t *testing.T) {
	t.Parallel()
	probe := func(members ...string) string {
		t.Helper()
		a, calls := relayProbeFixture(t, relayActiveGroup, `{"success":true,"data":[`+strings.Join(members, ",")+`]}`, 200)
		got, err := a.PreflightRelay(t.Context(), "sender_bot", "1234567890abcdef1234567890abcdef", "expert_bot")
		if err != nil || got.MemberCount != 3 || got.BotCount != 2 || len(got.AudienceDigest) != 64 || calls.Load() != 2 {
			t.Fatalf("unexpected preflight: %+v err=%v calls=%d", got, err, calls.Load())
		}
		return got.AudienceDigest
	}
	base := probe(relaySender, relayExpert, relayViewer)
	if base != probe(relayExpert, relayViewer, relaySender) {
		t.Fatal("roster order should not matter")
	}
	if base == probe(relaySender, relayExpert, strings.Replace(relayViewer, "viewer", "other", 1)) ||
		base == probe(relaySender, strings.Replace(relayExpert, "two", "other", 1), relayViewer) {
		t.Fatal("membership and ownership changes must invalidate the snapshot")
	}
}

func TestRelayPreflightRejectsUnknownOrChangedMembership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, group, roster string
		status              int
		wantCalls           int32
	}{
		{"different group", `{"group_no":"other","status":1}`, "", 200, 1},
		{"disabled group", `{"group_no":"1234567890abcdef1234567890abcdef","status":2}`, "", 200, 1},
		{"forbidden", relayActiveGroup, "private server details", 403, 2},
		{"malformed", relayActiveGroup, "{", 200, 2},
		{"missing sender", relayActiveGroup, "[" + relayExpert + "]", 200, 2},
		{"missing target", relayActiveGroup, "[" + relaySender + "]", 200, 2},
		{"duplicate target", relayActiveGroup, "[" + relaySender + "," + relayExpert + "," + relayExpert + "]", 200, 2},
		{"human target", relayActiveGroup, "[" + relaySender + "," + strings.Replace(relayViewer, "viewer", "expert_bot", 1) + "]", 200, 2},
		{"unknown sender", relayActiveGroup, "[" + relayExpert + `,{"uid":"sender_bot","role":1,"owner_uid":"one"}]`, 200, 2},
		{"inactive bot", relayActiveGroup, "[" + relaySender + `,{"uid":"expert_bot","role":1,"robot":1}]`, 200, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, calls := relayProbeFixture(t, tc.group, tc.roster, tc.status)
			got, err := a.PreflightRelay(t.Context(), "sender_bot", "1234567890abcdef1234567890abcdef", "expert_bot")
			if err == nil || strings.Contains(err.Error(), "private") || got != (RelayPreflight{}) || calls.Load() != tc.wantCalls {
				t.Fatalf("unexpected response %+v err=%v calls=%d", got, err, calls.Load())
			}
		})
	}
}

func TestRelayPreflightRejectsBeforeNetwork(t *testing.T) {
	t.Parallel()
	a, calls := relayProbeFixture(t, "", "", 200)
	for _, tc := range [][3]string{
		{"other", "1234567890abcdef1234567890abcdef", "expert_bot"},
		{"sender_bot", "1234567890abcdef1234567890abcdef", "sender_bot"},
		{"sender_bot", "1234567890abcdef1234567890abcdef____1", "expert_bot"},
		{"sender_bot", "..", "expert_bot"},
		{"sender_bot", "1234567890abcdef1234567890abcdef?x", "expert_bot"},
		{"sender_bot", "1234567890abcdef1234567890abcdef/members", "expert_bot"},
		{"sender_bot", "1234567890abcdef1234567890abcdef", ""},
	} {
		if _, err := a.PreflightRelay(t.Context(), tc[0], tc[1], tc[2]); err == nil {
			t.Fatal("accepted unexpected routing")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.PreflightRelay(ctx, "sender_bot", "1234567890abcdef1234567890abcdef", "expert_bot"); err == nil || calls.Load() != 0 {
		t.Fatal("invalid or cancelled probe reached the network")
	}
	if _, _, _, err := ProbeRelay(t.Context(), "", "sender_bot", "1234567890abcdef1234567890abcdef", "expert_bot"); err == nil {
		t.Fatal("accepted empty credential")
	}
}

func TestRelayPreflightListsOnlyOtherActiveUserBots(t *testing.T) {
	t.Parallel()
	members := []string{
		relayViewer, relaySender, strings.Replace(relayExpert, "{", `{"name":"  Helper\nBot ",`, 1),
		`{"uid":"other","role":0,"robot":1,"owner_uid":"owner"}`,
		`{"uid":"inactive_bot","role":0,"robot":1}`,
		`{"uid":"another_bot","role":0,"robot":1,"owner_uid":"three","name":"Helper Bot"}`,
		`{"uid":"human_bot","role":0,"robot":0}`,
	}
	a, calls := relayProbeFixture(t, relayActiveGroup, "["+strings.Join(members, ",")+"]", 200)
	roster, err := a.relayRoster(t.Context(), "sender_bot", "1234567890abcdef1234567890abcdef")
	if err != nil || len(roster.bots) != 2 || roster.bots["expert_bot"] != "Helper Bot" || roster.bots["another_bot"] != "Helper Bot" || calls.Load() != 2 {
		t.Fatalf("unexpected target discovery %+v err=%v calls=%d", roster, err, calls.Load())
	}
	if bots, err := ListRelayBots(t.Context(), "", "sender_bot", "1234567890abcdef1234567890abcdef"); err == nil || bots != nil {
		t.Fatal("invalid credential exposed targets")
	}
}
