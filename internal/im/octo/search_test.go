package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func searchTestFixture(t *testing.T, channelType, channelID, userID string, scope *im.ExecutionScope) (*Adapter, *im.IncomingMessage) {
	t.Helper()
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		if scope == nil {
			return nil, im.ErrScopeDenied
		}
		return scope, nil
	}
	chatType := im.ChatTypeGroup
	if channelType == "1" {
		chatType = im.ChatTypeDirect
	}
	caller := &im.IncomingMessage{
		Platform: Platform,
		UserID:   userID,
		ChatType: chatType,
		ChatID:   channelID,
		Extra: map[string]string{
			"octo_message_id":   "2098355867442221056",
			"octo_channel_id":   channelID,
			"octo_channel_type": channelType,
		},
	}
	return a, caller
}

func TestInt64IDPreservesSnowflakePrecision(t *testing.T) {
	t.Parallel()
	var fromNum, fromStr Int64ID
	require.NoError(t, json.Unmarshal([]byte(`9007199254740993`), &fromNum))
	require.Equal(t, int64(9007199254740993), fromNum.Int64())
	require.Equal(t, "9007199254740993", fromNum.String())

	require.NoError(t, json.Unmarshal([]byte(`"2098355867442221056"`), &fromStr))
	require.Equal(t, int64(2098355867442221056), fromStr.Int64())

	encoded, err := json.Marshal(fromStr)
	require.NoError(t, err)
	require.Equal(t, `"2098355867442221056"`, string(encoded))

	var bad Int64ID
	require.Error(t, json.Unmarshal([]byte(`-1`), &bad))
	require.Error(t, json.Unmarshal([]byte(`"not-a-number"`), &bad))
}

func TestSearchEndpointsEnforceScopeAndFilterForeignChannelLeaks(t *testing.T) {
	t.Parallel()
	scope := &im.ExecutionScope{AccountID: "acc1", ScopeID: "grp:g1", Revision: "r1", KnowledgeBaseIDs: []string{"kb1"}}
	a, caller := searchTestFixture(t, "2", "group_alpha", "u1", scope)

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/bot/messages/_search":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, "group_alpha", body["channel_id"])
			require.Equal(t, float64(2), body["channel_type"])
			_, _ = w.Write([]byte(`{
				"messages": [
					{"message_id": 2098355867442221056, "message_seq": 10, "channel_id": "group_alpha", "channel_type": 2, "from_uid": "u2", "payload": {"type": 1, "content": "同群合法消息"}},
					{"message_id": 2098355867442221057, "message_seq": 11, "channel_id": "group_foreign", "channel_type": 2, "from_uid": "u9", "payload": {"type": 1, "content": "跨群泄露消息"}},
					{"message_id": 2098355867442221058, "message_seq": 12, "channel_id": "group_alpha", "channel_type": 2, "is_deleted": 1, "payload": {"type": 1, "content": "已删除"}}
				],
				"total": 3,
				"has_more": false
			}`))
		case "/v1/bot/messages/_search_around":
			_, _ = w.Write([]byte(`{"messages": [{"message_id": "9007199254740993", "channel_id": "group_alpha", "channel_type": 2, "payload": {"type": 1, "content": "上下文"}}], "has_more": false}`))
		case "/v1/bot/messages/_search_files":
			_, _ = w.Write([]byte(`{"messages": [{"message_id": 1001, "channel_id": "group_alpha", "channel_type": 2, "payload": {"type": 8, "name": "spec.pdf", "size": 512, "url": "https://cdn.deepminer.com.cn/f/spec.pdf"}}, {"message_id": 1002, "channel_id": "group_alpha", "channel_type": 2, "payload": {"type": 8, "name": "evil.pdf", "size": 10, "url": "https://evil.example.com/e.pdf"}}]}`))
		case "/v1/bot/messages/_search_media":
			_, _ = w.Write([]byte(`{"messages": [{"message_id": 2001, "channel_id": "group_alpha", "channel_type": 2, "payload": {"type": 2, "name": "shot.png", "size": 99, "url": "files/shot.png"}}], "has_more": true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	a.api.base = server.URL

	// Cross-group request MUST be rejected before any HTTP call.
	_, err := a.SearchMessages(context.Background(), caller, MessageSearchRequest{
		ChannelID: "group_other",
		Query:     "秘密",
	})
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.Zero(t, calls.Load())

	// In-scope search succeeds, drops foreign channel leak and deleted message,
	// preserves exact int64 message_id, and marks Complete=false honestly.
	res, err := a.SearchMessages(context.Background(), caller, MessageSearchRequest{Query: "合法"})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Equal(t, Int64ID(2098355867442221056), res.Items[0].MessageID)
	require.Equal(t, "同群合法消息", res.Items[0].Text)
	require.Equal(t, 1, res.FilteredOut)
	require.False(t, res.Complete)

	// _search_around preserves int64 > 2^53.
	around, err := a.SearchMessagesAround(context.Background(), caller, MessageSearchAroundRequest{AnchorMessageID: 9007199254740993})
	require.NoError(t, err)
	require.Len(t, around.Items, 1)
	require.Equal(t, Int64ID(9007199254740993), around.Items[0].MessageID)
	require.True(t, around.Complete)

	// _search_files preserves trusted CDN URL and strips untrusted URL.
	files, err := a.SearchFiles(context.Background(), caller, FileSearchRequest{Query: "pdf"})
	require.NoError(t, err)
	require.Len(t, files.Items, 2)
	require.Equal(t, "https://cdn.deepminer.com.cn/f/spec.pdf", files.Items[0].FileURL)
	require.Empty(t, files.Items[1].FileURL)

	// _search_media honors has_more -> Complete=false.
	media, err := a.SearchMedia(context.Background(), caller, MediaSearchRequest{MediaType: "image"})
	require.NoError(t, err)
	require.Len(t, media.Items, 1)
	require.Equal(t, "https://cdn.deepminer.com.cn/files/shot.png", media.Items[0].FileURL)
	require.True(t, media.HasMore)
	require.False(t, media.Complete)
}

func TestResolveTargetsAndSpaceMembersEnforceLiveScopeFiltering(t *testing.T) {
	t.Parallel()
	memberScope := &im.ExecutionScope{AccountID: "acc1", ScopeID: "grp:g1", Revision: "r1", KnowledgeBaseIDs: []string{"kb1"}}
	a, caller := searchTestFixture(t, "2", "group_alpha", "u1", memberScope)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/resolve/targets":
			_, _ = w.Write([]byte(`{
				"targets": [
					{"id": 9007199254740995, "kind": "user", "uid": "u2", "name": "同群同事"},
					{"id": 9007199254740996, "kind": "user", "uid": "outsider", "name": "外群成员"},
					{"id": 9007199254740997, "kind": "group", "channel_id": "group_alpha", "channel_type": 2, "name": "本群"},
					{"id": 9007199254740998, "kind": "group", "channel_id": "group_secret", "channel_type": 2, "name": "机密群"}
				]
			}`))
		case "/v1/bot/groups/group_alpha/members":
			_, _ = w.Write([]byte(`[{"uid":"u1"},{"uid":"u2"}]`))
		case "/v1/bot/space/members":
			_, _ = w.Write([]byte(`{
				"members": [
					{"id": 100000000000000001, "uid": "u1", "name": "张三"},
					{"id": 100000000000000002, "uid": "u2", "name": "李四"},
					{"id": 100000000000000003, "uid": "u3", "name": "王五（非本群）"}
				],
				"total": 3
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	a.api.base = server.URL

	resolved, err := a.ResolveTargets(context.Background(), caller, TargetResolveRequest{Query: "群"})
	require.NoError(t, err)
	require.Len(t, resolved.Targets, 2)
	require.Equal(t, Int64ID(9007199254740995), resolved.Targets[0].ID)
	require.Equal(t, "u2", resolved.Targets[0].UID)
	require.Equal(t, "group_alpha", resolved.Targets[1].ChannelID)
	require.Equal(t, 2, resolved.FilteredOut)
	require.False(t, resolved.Complete)

	// Non-manager group caller sees ONLY live-verified group members.
	members, err := a.ListSpaceMembers(context.Background(), caller, SpaceMembersRequest{})
	require.NoError(t, err)
	require.Len(t, members.Members, 2)
	require.Equal(t, Int64ID(100000000000000001), members.Members[0].ID)
	require.Equal(t, 1, members.FilteredOut)
	require.False(t, members.Complete)

	// Per-group CanManageScope MUST NOT widen read scope to enumerate members
	// outside the caller's live-verified group (Invariants #2 & #4).
	memberScope.CanManageScope = true
	managerMembers, err := a.ListSpaceMembers(context.Background(), caller, SpaceMembersRequest{})
	require.NoError(t, err)
	require.Len(t, managerMembers.Members, 2)
	require.Equal(t, 1, managerMembers.FilteredOut)
	require.False(t, managerMembers.Complete)

	// DM caller (even with CanManageScope) only sees self.
	dmScope := &im.ExecutionScope{AccountID: "acc1", ScopeID: "dm:u1", Revision: "r1", KnowledgeBaseIDs: []string{"kb1"}, CanManageScope: true}
	dmAdapter, dmCaller := searchTestFixture(t, "1", "u1", "u1", dmScope)
	dmAdapter.api.base = server.URL
	dmMembers, err := dmAdapter.ListSpaceMembers(context.Background(), dmCaller, SpaceMembersRequest{})
	require.NoError(t, err)
	require.Len(t, dmMembers.Members, 1)
	require.Equal(t, "u1", dmMembers.Members[0].UID)
	require.Equal(t, 2, dmMembers.FilteredOut)
	require.False(t, dmMembers.Complete)
}

func TestScopedMessageSearchToolRejectsModelChannelOverridesAndRevocation(t *testing.T) {
	t.Parallel()
	allowed := atomic.Bool{}
	allowed.Store(true)
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		if !allowed.Load() {
			return nil, im.ErrScopeDenied
		}
		return &im.ExecutionScope{AccountID: "acc1", ScopeID: "dm:u1", Revision: "r1", KnowledgeBaseIDs: []string{"kb1"}}, nil
	}
	caller := &im.IncomingMessage{
		Platform: Platform,
		UserID:   "u1",
		ChatType: im.ChatTypeDirect,
		Extra:    map[string]string{"octo_channel_id": "u1", "octo_channel_type": "1"},
	}

	var apiCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		apiCalls.Add(1)
		_, _ = w.Write([]byte(`{"messages": [{"message_id": 42, "channel_id": "u1", "channel_type": 1, "payload": {"type": 1, "content": "命中"}}]}`))
	}))
	defer server.Close()
	a.api.base = server.URL

	tool := NewScopedMessageSearchTool(a, caller)
	require.Equal(t, ToolOctoMessageSearch, tool.Name())

	// Model attempting to inject channel_id or group_id MUST be rejected.
	for _, args := range []string{
		`{"action":"messages","query":"hi","channel_id":"other_group"}`,
		`{"action":"messages","query":"hi","group_id":"other_group"}`,
		`{"action":"messages","query":"hi","tenant_id":2}`,
	} {
		res, err := tool.Execute(context.Background(), json.RawMessage(args))
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.False(t, res.Success)
		require.Equal(t, "scope_override_rejected", res.Error)
	}
	require.Zero(t, apiCalls.Load())

	// Legitimate read-only call succeeds within caller's verified scope.
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"messages","query":"命中"}`))
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Contains(t, res.Output, "命中")
	require.Equal(t, int32(1), apiCalls.Load())

	// Revocation immediately blocks subsequent tool executions.
	allowed.Store(false)
	res, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"messages","query":"命中"}`))
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.False(t, res.Success)
	require.Equal(t, "scope_denied", res.Error)
	require.Equal(t, int32(1), apiCalls.Load())
}
