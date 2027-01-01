package octo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	// ToolOctoMessageSearch is the read-only, caller-scope-bound Octo platform
	// message search and target resolution tool name.
	ToolOctoMessageSearch = "octo_message_search"

	defaultOctoSearchLimit        = 20
	maxOctoSearchLimit            = 50
	defaultOctoSearchAroundWindow = 10
	maxOctoSearchAroundWindow     = 25
	defaultOctoSpaceMembersLimit  = 50
	maxOctoSpaceMembersLimit      = 100
	maxOctoSearchQueryRunes       = 256
	maxOctoSearchSnippetRunes     = 1000
	maxOctoTargetQueryRunes       = 128
)

var errInvalidSearchArgs = errors.New("invalid Octo search arguments")

// Int64ID preserves exact 64-bit integer IDs (e.g. Octo snowflake message IDs)
// across JSON numbers and quoted strings without float64 precision loss.
type Int64ID int64

// Int64 returns the underlying 64-bit integer value.
func (id Int64ID) Int64() int64 { return int64(id) }

// String formats the 64-bit integer in base 10.
func (id Int64ID) String() string { return strconv.FormatInt(int64(id), 10) }

// MarshalJSON encodes the 64-bit integer as a decimal JSON string to preserve
// full precision across JSON consumers.
func (id Int64ID) MarshalJSON() ([]byte, error) {
	return json.Marshal(strconv.FormatInt(int64(id), 10))
}

// UnmarshalJSON parses a decimal JSON number or quoted string without float64
// precision loss.
func (id *Int64ID) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*id = 0
		return nil
	}
	var text string
	if trimmed[0] == '"' {
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return errors.New("invalid int64 string ID")
		}
		text = strings.TrimSpace(text)
		if text == "" {
			*id = 0
			return nil
		}
	} else {
		text = string(trimmed)
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil || parsed < 0 {
		return errors.New("invalid int64 ID")
	}
	*id = Int64ID(parsed)
	return nil
}

// MessageSearchRequest configures POST /v1/bot/messages/_search.
// ChannelID and ChannelType are optional assertions only; any mismatch against
// the caller's live-verified scope is rejected with im.ErrScopeDenied.
type MessageSearchRequest struct {
	ChannelID   string `json:"channel_id,omitempty"`
	ChannelType int    `json:"channel_type,omitempty"`
	Query       string `json:"query"`
	FromUID     string `json:"from_uid,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	StartTime   int64  `json:"start_time,omitempty"`
	EndTime     int64  `json:"end_time,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
}

// MessageSearchAroundRequest configures POST /v1/bot/messages/_search_around.
type MessageSearchAroundRequest struct {
	ChannelID       string  `json:"channel_id,omitempty"`
	ChannelType     int     `json:"channel_type,omitempty"`
	AnchorMessageID Int64ID `json:"anchor_message_id,omitempty"`
	AnchorSeq       uint32  `json:"anchor_seq,omitempty"`
	Before          int     `json:"before,omitempty"`
	After           int     `json:"after,omitempty"`
}

// FileSearchRequest configures POST /v1/bot/messages/_search_files.
type FileSearchRequest struct {
	ChannelID   string `json:"channel_id,omitempty"`
	ChannelType int    `json:"channel_type,omitempty"`
	Query       string `json:"query,omitempty"`
	FromUID     string `json:"from_uid,omitempty"`
	FileExt     string `json:"file_ext,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	StartTime   int64  `json:"start_time,omitempty"`
	EndTime     int64  `json:"end_time,omitempty"`
}

// MediaSearchRequest configures POST /v1/bot/messages/_search_media.
type MediaSearchRequest struct {
	ChannelID   string `json:"channel_id,omitempty"`
	ChannelType int    `json:"channel_type,omitempty"`
	MediaType   string `json:"media_type,omitempty"`
	FromUID     string `json:"from_uid,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	StartTime   int64  `json:"start_time,omitempty"`
	EndTime     int64  `json:"end_time,omitempty"`
}

// MessageSearchItem is one scope-verified message returned from Octo search.
type MessageSearchItem struct {
	MessageID   Int64ID `json:"message_id"`
	MessageSeq  uint32  `json:"message_seq,omitempty"`
	ChannelID   string  `json:"channel_id"`
	ChannelType int     `json:"channel_type"`
	FromUID     string  `json:"from_uid,omitempty"`
	FromName    string  `json:"from_name,omitempty"`
	Timestamp   int64   `json:"timestamp,omitempty"`
	PayloadType int     `json:"payload_type,omitempty"`
	Text        string  `json:"text,omitempty"`
	FileName    string  `json:"file_name,omitempty"`
	FileSize    int64   `json:"file_size,omitempty"`
	FileURL     string  `json:"file_url,omitempty"`
}

// MessageSearchResult carries bounded search results with explicit completeness
// and scope metadata (Invariant #5).
type MessageSearchResult struct {
	ScopeChannelID   string              `json:"scope_channel_id"`
	ScopeChannelType int                 `json:"scope_channel_type"`
	Items            []MessageSearchItem `json:"items"`
	Total            int                 `json:"total"`
	HasMore          bool                `json:"has_more"`
	Truncated        bool                `json:"truncated"`
	Complete         bool                `json:"complete"`
	FilteredOut      int                 `json:"filtered_out,omitempty"`
	NextCursor       string              `json:"next_cursor,omitempty"`
}

// TargetResolveRequest configures GET /v1/bot/resolve/targets.
type TargetResolveRequest struct {
	Query string `json:"query"`
	Kind  string `json:"kind,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// ResolvedTarget is one live-scope-filtered candidate from /v1/bot/resolve/targets.
type ResolvedTarget struct {
	ID          Int64ID `json:"id,omitempty"`
	Kind        string  `json:"kind,omitempty"`
	UID         string  `json:"uid,omitempty"`
	ChannelID   string  `json:"channel_id,omitempty"`
	ChannelType int     `json:"channel_type,omitempty"`
	Name        string  `json:"name,omitempty"`
}

// TargetResolveResult carries bounded, scope-filtered target resolution results.
type TargetResolveResult struct {
	ScopeChannelID   string           `json:"scope_channel_id"`
	ScopeChannelType int              `json:"scope_channel_type"`
	Targets          []ResolvedTarget `json:"targets"`
	HasMore          bool             `json:"has_more"`
	Truncated        bool             `json:"truncated"`
	Complete         bool             `json:"complete"`
	FilteredOut      int              `json:"filtered_out,omitempty"`
}

// SpaceMembersRequest configures GET /v1/bot/space/members.
type SpaceMembersRequest struct {
	Query  string `json:"query,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// SpaceMember is one member returned by GET /v1/bot/space/members.
type SpaceMember struct {
	ID         Int64ID `json:"id,omitempty"`
	UID        string  `json:"uid"`
	Name       string  `json:"name,omitempty"`
	Role       string  `json:"role,omitempty"`
	Department string  `json:"department,omitempty"`
}

// SpaceMembersResult carries bounded, scope-filtered space member results.
type SpaceMembersResult struct {
	ScopeChannelID   string        `json:"scope_channel_id"`
	ScopeChannelType int           `json:"scope_channel_type"`
	Members          []SpaceMember `json:"members"`
	Total            int           `json:"total"`
	HasMore          bool          `json:"has_more"`
	Truncated        bool          `json:"truncated"`
	Complete         bool          `json:"complete"`
	FilteredOut      int           `json:"filtered_out,omitempty"`
}

// MessageSearcher exposes read-only, live-scope-verified Octo message search
// and target resolution operations.
type MessageSearcher interface {
	SearchMessages(ctx context.Context, caller *im.IncomingMessage, req MessageSearchRequest) (*MessageSearchResult, error)
	SearchMessagesAround(ctx context.Context, caller *im.IncomingMessage, req MessageSearchAroundRequest) (*MessageSearchResult, error)
	SearchFiles(ctx context.Context, caller *im.IncomingMessage, req FileSearchRequest) (*MessageSearchResult, error)
	SearchMedia(ctx context.Context, caller *im.IncomingMessage, req MediaSearchRequest) (*MessageSearchResult, error)
	ResolveTargets(ctx context.Context, caller *im.IncomingMessage, req TargetResolveRequest) (*TargetResolveResult, error)
	ListSpaceMembers(ctx context.Context, caller *im.IncomingMessage, req SpaceMembersRequest) (*SpaceMembersResult, error)
}

var _ MessageSearcher = (*Adapter)(nil)

type verifiedSearchScope struct {
	scope       *im.ExecutionScope
	channelID   string
	channelType int
	groupID     string
	subareaID   string
	userID      string
}

func (a *Adapter) callerChannelScope(caller *im.IncomingMessage) (string, int, wire.Scope, bool) {
	if a == nil || a.api == nil || caller == nil || caller.Platform != Platform ||
		caller.UserID == "" || caller.UserID == a.uid || caller.Extra == nil {
		return "", 0, wire.Scope{}, false
	}
	kind, err := strconv.Atoi(caller.Extra["octo_channel_type"])
	if err != nil || (kind != 1 && kind != 2 && kind != 5) {
		return "", 0, wire.Scope{}, false
	}
	target := caller.Extra["octo_channel_id"]
	if kind == 1 {
		target = caller.UserID
	}
	parsed, err := wire.ParseScope(target, byte(kind))
	if err != nil {
		return "", 0, wire.Scope{}, false
	}
	return target, kind, parsed, true
}

// resolveAuthorizedSearchScope enforces live AuthorizeExecution on every call
// and refuses any cross-channel or cross-type request unless explicitly matching
// the caller's live-verified scope.
func (a *Adapter) resolveAuthorizedSearchScope(
	ctx context.Context,
	caller *im.IncomingMessage,
	requestedChannelID string,
	requestedChannelType int,
) (verifiedSearchScope, error) {
	if err := ctx.Err(); err != nil {
		return verifiedSearchScope{}, err
	}
	target, kind, parsed, ok := a.callerChannelScope(caller)
	if !ok {
		return verifiedSearchScope{}, im.ErrScopeDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, caller)
	if err != nil {
		if errors.Is(err, im.ErrScopeDenied) {
			return verifiedSearchScope{}, im.ErrScopeDenied
		}
		return verifiedSearchScope{}, err
	}
	if scope == nil {
		return verifiedSearchScope{}, im.ErrScopeDenied
	}
	reqCh := strings.TrimSpace(requestedChannelID)
	if reqCh != "" && reqCh != target {
		return verifiedSearchScope{}, im.ErrScopeDenied
	}
	if requestedChannelType != 0 && requestedChannelType != kind {
		return verifiedSearchScope{}, im.ErrScopeDenied
	}
	return verifiedSearchScope{
		scope:       scope,
		channelID:   target,
		channelType: kind,
		groupID:     parsed.Group,
		subareaID:   parsed.Subarea,
		userID:      caller.UserID,
	}, nil
}

// AuthorizeSearchTarget verifies whether caller is allowed to search a
// different explicit target conversation. Both caller and target must pass live
// AuthorizeExecution within the exact same AccountID.
func (a *Adapter) AuthorizeSearchTarget(
	ctx context.Context,
	caller, target *im.IncomingMessage,
) (*im.ExecutionScope, error) {
	if a == nil || caller == nil || target == nil || caller.Platform != Platform || target.Platform != Platform {
		return nil, im.ErrScopeDenied
	}
	callerScope, err := a.AuthorizeExecution(ctx, nil, caller)
	if err != nil || callerScope == nil {
		return nil, im.ErrScopeDenied
	}
	targetScope, err := a.AuthorizeExecution(ctx, nil, target)
	if err != nil || targetScope == nil {
		return nil, im.ErrScopeDenied
	}
	if callerScope.AccountID == "" || callerScope.AccountID != targetScope.AccountID {
		return nil, im.ErrScopeDenied
	}
	return targetScope, nil
}

func clampBoundedInt(v, def, maxVal int) int {
	if v <= 0 {
		return def
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func validSearchUID(uid string) bool {
	return uid == "" || (len(uid) <= 128 && !strings.ContainsAny(uid, " \r\n\t/\\?#%"))
}

// SearchMessages wraps POST /v1/bot/messages/_search scoped strictly to the
// caller's live-verified channel.
func (a *Adapter) SearchMessages(
	ctx context.Context,
	caller *im.IncomingMessage,
	req MessageSearchRequest,
) (*MessageSearchResult, error) {
	verified, err := a.resolveAuthorizedSearchScope(ctx, caller, req.ChannelID, req.ChannelType)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(req.Query)
	if query == "" || utf8.RuneCountInString(query) > maxOctoSearchQueryRunes {
		return nil, errInvalidSearchArgs
	}
	fromUID := strings.TrimSpace(req.FromUID)
	if !validSearchUID(fromUID) || req.StartTime < 0 || req.EndTime < 0 ||
		(req.EndTime > 0 && req.StartTime > req.EndTime) {
		return nil, errInvalidSearchArgs
	}
	limit := clampBoundedInt(req.Limit, defaultOctoSearchLimit, maxOctoSearchLimit)
	body := map[string]any{
		"channel_id":   verified.channelID,
		"channel_type": verified.channelType,
		"query":        query,
		"limit":        limit,
	}
	if fromUID != "" {
		body["from_uid"] = fromUID
	}
	if req.StartTime > 0 {
		body["start_time"] = req.StartTime
	}
	if req.EndTime > 0 {
		body["end_time"] = req.EndTime
	}
	if cursor := strings.TrimSpace(req.Cursor); cursor != "" && len(cursor) <= 256 {
		body["cursor"] = cursor
	}
	var raw json.RawMessage
	if err := a.api.post(ctx, "/v1/bot/messages/_search", body, &raw); err != nil {
		return nil, err
	}
	return parseMessageSearchResponse(raw, verified, limit)
}

// SearchMessagesAround wraps POST /v1/bot/messages/_search_around scoped
// strictly to the caller's live-verified channel.
func (a *Adapter) SearchMessagesAround(
	ctx context.Context,
	caller *im.IncomingMessage,
	req MessageSearchAroundRequest,
) (*MessageSearchResult, error) {
	verified, err := a.resolveAuthorizedSearchScope(ctx, caller, req.ChannelID, req.ChannelType)
	if err != nil {
		return nil, err
	}
	if req.AnchorMessageID <= 0 && req.AnchorSeq == 0 {
		return nil, errInvalidSearchArgs
	}
	before := clampBoundedInt(req.Before, defaultOctoSearchAroundWindow, maxOctoSearchAroundWindow)
	after := clampBoundedInt(req.After, defaultOctoSearchAroundWindow, maxOctoSearchAroundWindow)
	body := map[string]any{
		"channel_id":   verified.channelID,
		"channel_type": verified.channelType,
		"before":       before,
		"after":        after,
	}
	if req.AnchorMessageID > 0 {
		body["message_id"] = req.AnchorMessageID.Int64()
	}
	if req.AnchorSeq > 0 {
		body["message_seq"] = req.AnchorSeq
	}
	var raw json.RawMessage
	if err := a.api.post(ctx, "/v1/bot/messages/_search_around", body, &raw); err != nil {
		return nil, err
	}
	return parseMessageSearchResponse(raw, verified, before+after+1)
}

// SearchFiles wraps POST /v1/bot/messages/_search_files scoped strictly to the
// caller's live-verified channel.
func (a *Adapter) SearchFiles(
	ctx context.Context,
	caller *im.IncomingMessage,
	req FileSearchRequest,
) (*MessageSearchResult, error) {
	verified, err := a.resolveAuthorizedSearchScope(ctx, caller, req.ChannelID, req.ChannelType)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(req.Query)
	if utf8.RuneCountInString(query) > maxOctoSearchQueryRunes {
		return nil, errInvalidSearchArgs
	}
	fromUID := strings.TrimSpace(req.FromUID)
	fileExt := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(req.FileExt)), ".")
	if !validSearchUID(fromUID) || len(fileExt) > 16 || strings.ContainsAny(fileExt, " \r\n\t/\\") ||
		req.StartTime < 0 || req.EndTime < 0 || (req.EndTime > 0 && req.StartTime > req.EndTime) {
		return nil, errInvalidSearchArgs
	}
	limit := clampBoundedInt(req.Limit, defaultOctoSearchLimit, maxOctoSearchLimit)
	body := map[string]any{
		"channel_id":   verified.channelID,
		"channel_type": verified.channelType,
		"limit":        limit,
	}
	if query != "" {
		body["query"] = query
	}
	if fromUID != "" {
		body["from_uid"] = fromUID
	}
	if fileExt != "" {
		body["file_ext"] = fileExt
	}
	if req.StartTime > 0 {
		body["start_time"] = req.StartTime
	}
	if req.EndTime > 0 {
		body["end_time"] = req.EndTime
	}
	var raw json.RawMessage
	if err := a.api.post(ctx, "/v1/bot/messages/_search_files", body, &raw); err != nil {
		return nil, err
	}
	return parseMessageSearchResponse(raw, verified, limit)
}

// SearchMedia wraps POST /v1/bot/messages/_search_media scoped strictly to the
// caller's live-verified channel.
func (a *Adapter) SearchMedia(
	ctx context.Context,
	caller *im.IncomingMessage,
	req MediaSearchRequest,
) (*MessageSearchResult, error) {
	verified, err := a.resolveAuthorizedSearchScope(ctx, caller, req.ChannelID, req.ChannelType)
	if err != nil {
		return nil, err
	}
	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	switch mediaType {
	case "", "image", "gif", "video":
	default:
		return nil, errInvalidSearchArgs
	}
	fromUID := strings.TrimSpace(req.FromUID)
	if !validSearchUID(fromUID) || req.StartTime < 0 || req.EndTime < 0 ||
		(req.EndTime > 0 && req.StartTime > req.EndTime) {
		return nil, errInvalidSearchArgs
	}
	limit := clampBoundedInt(req.Limit, defaultOctoSearchLimit, maxOctoSearchLimit)
	body := map[string]any{
		"channel_id":   verified.channelID,
		"channel_type": verified.channelType,
		"limit":        limit,
	}
	if mediaType != "" {
		body["media_type"] = mediaType
	}
	if fromUID != "" {
		body["from_uid"] = fromUID
	}
	if req.StartTime > 0 {
		body["start_time"] = req.StartTime
	}
	if req.EndTime > 0 {
		body["end_time"] = req.EndTime
	}
	var raw json.RawMessage
	if err := a.api.post(ctx, "/v1/bot/messages/_search_media", body, &raw); err != nil {
		return nil, err
	}
	return parseMessageSearchResponse(raw, verified, limit)
}

// ResolveTargets wraps GET /v1/bot/resolve/targets with bounded parsing, exact
// int64 ID preservation, and strict live scope filtering so callers can never
// enumerate foreign groups or unauthorized users.
func (a *Adapter) ResolveTargets(
	ctx context.Context,
	caller *im.IncomingMessage,
	req TargetResolveRequest,
) (*TargetResolveResult, error) {
	verified, err := a.resolveAuthorizedSearchScope(ctx, caller, "", 0)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(req.Query)
	if query == "" || utf8.RuneCountInString(query) > maxOctoTargetQueryRunes {
		return nil, errInvalidSearchArgs
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	switch kind {
	case "", "user", "member", "group", "channel", "subarea":
	default:
		return nil, errInvalidSearchArgs
	}
	limit := clampBoundedInt(req.Limit, defaultOctoSearchLimit, maxOctoSearchLimit)
	params := url.Values{
		"query": []string{query},
		"limit": []string{strconv.Itoa(limit)},
	}
	if kind != "" {
		params.Set("type", kind)
	}
	var raw json.RawMessage
	if err := a.api.request(ctx, http.MethodGet, "/v1/bot/resolve/targets?"+params.Encode(), nil, &raw); err != nil {
		return nil, err
	}
	var allowedMembers map[string]bool
	if verified.channelType == 2 || verified.channelType == 5 {
		allowedMembers, err = a.fetchVerifiedChannelMembers(ctx, verified)
		if err != nil {
			return nil, err
		}
	}
	return parseTargetResolveResponse(raw, verified, allowedMembers, limit)
}

// ListSpaceMembers wraps GET /v1/bot/space/members with bounded parsing, exact
// int64 ID preservation, and strict live channel roster filtering regardless of
// per-group management grants (Invariants #2 and #4: DM callers see only
// themselves; group/subarea callers see only live-verified channel members).
func (a *Adapter) ListSpaceMembers(
	ctx context.Context,
	caller *im.IncomingMessage,
	req SpaceMembersRequest,
) (*SpaceMembersResult, error) {
	verified, err := a.resolveAuthorizedSearchScope(ctx, caller, "", 0)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(req.Query)
	if utf8.RuneCountInString(query) > maxOctoTargetQueryRunes || req.Offset < 0 {
		return nil, errInvalidSearchArgs
	}
	limit := clampBoundedInt(req.Limit, defaultOctoSpaceMembersLimit, maxOctoSpaceMembersLimit)
	params := url.Values{
		"limit": []string{strconv.Itoa(limit)},
	}
	if query != "" {
		params.Set("query", query)
	}
	if req.Offset > 0 {
		params.Set("offset", strconv.Itoa(req.Offset))
	}
	var raw json.RawMessage
	if err := a.api.request(ctx, http.MethodGet, "/v1/bot/space/members?"+params.Encode(), nil, &raw); err != nil {
		return nil, err
	}
	var allowedMembers map[string]bool
	if verified.channelType == 1 {
		allowedMembers = map[string]bool{verified.userID: true}
	} else {
		allowedMembers, err = a.fetchVerifiedChannelMembers(ctx, verified)
		if err != nil {
			return nil, err
		}
	}
	return parseSpaceMembersResponse(raw, verified, allowedMembers, limit)
}

func (a *Adapter) fetchVerifiedChannelMembers(
	ctx context.Context,
	verified verifiedSearchScope,
) (map[string]bool, error) {
	path := "/v1/bot/groups/" + url.PathEscape(verified.groupID) + "/members"
	if verified.channelType == 5 && verified.subareaID != "" {
		path = "/v1/bot/groups/" + url.PathEscape(verified.groupID) + "/threads/" + url.PathEscape(verified.subareaID) + "/members"
	}
	var roster completeMembers
	if err := a.api.request(ctx, http.MethodGet, path, nil, &roster); err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(roster))
	for _, m := range roster {
		if m.UID != "" {
			allowed[m.UID] = true
		}
	}
	return allowed, nil
}

type rawSearchMessage struct {
	ID          Int64ID         `json:"message_id"`
	AltID       Int64ID         `json:"id"`
	Sequence    uint32          `json:"message_seq"`
	FromUID     string          `json:"from_uid"`
	FromName    string          `json:"from_name"`
	ChannelID   string          `json:"channel_id"`
	ChannelType int             `json:"channel_type"`
	Timestamp   int64           `json:"timestamp"`
	Deleted     json.RawMessage `json:"is_deleted"`
	Payload     json.RawMessage `json:"payload"`
	Content     string          `json:"content"`
	FileName    string          `json:"file_name"`
	FileSize    int64           `json:"file_size"`
	FileURL     string          `json:"file_url"`
}

func parseMessageSearchResponse(
	raw json.RawMessage,
	verified verifiedSearchScope,
	limit int,
) (*MessageSearchResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty Octo search response")
	}
	var (
		rawItems   []rawSearchMessage
		total      int
		hasMore    bool
		nextCursor string
	)
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rawItems); err != nil {
			return nil, errors.New("invalid Octo search array response")
		}
		total = len(rawItems)
	} else {
		var envelope struct {
			Messages   []rawSearchMessage `json:"messages"`
			Items      []rawSearchMessage `json:"items"`
			Results    []rawSearchMessage `json:"results"`
			Total      int                `json:"total"`
			HasMore    bool               `json:"has_more"`
			NextCursor string             `json:"next_cursor"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			return nil, errors.New("invalid Octo search response")
		}
		switch {
		case len(envelope.Messages) > 0:
			rawItems = envelope.Messages
		case len(envelope.Items) > 0:
			rawItems = envelope.Items
		default:
			rawItems = envelope.Results
		}
		total = envelope.Total
		hasMore = envelope.HasMore
		nextCursor = envelope.NextCursor
	}

	out := &MessageSearchResult{
		ScopeChannelID:   verified.channelID,
		ScopeChannelType: verified.channelType,
		Items:            make([]MessageSearchItem, 0, min(len(rawItems), limit)),
		Total:            total,
		HasMore:          hasMore,
		NextCursor:       nextCursor,
	}
	truncated := false
	for _, entry := range rawItems {
		if flag(entry.Deleted) {
			continue
		}
		// Defense-in-depth: never pass through items belonging to another channel.
		if (entry.ChannelID != "" && entry.ChannelID != verified.channelID) ||
			(entry.ChannelType != 0 && entry.ChannelType != verified.channelType) {
			out.FilteredOut++
			continue
		}
		if len(out.Items) >= limit {
			truncated = true
			break
		}
		msgID := entry.ID
		if msgID == 0 {
			msgID = entry.AltID
		}
		item := MessageSearchItem{
			MessageID:   msgID,
			MessageSeq:  entry.Sequence,
			ChannelID:   verified.channelID,
			ChannelType: verified.channelType,
			FromUID:     entry.FromUID,
			FromName:    entry.FromName,
			Timestamp:   entry.Timestamp,
			Text:        truncateOctoRunes(strings.TrimSpace(entry.Content), maxOctoSearchSnippetRunes),
			FileName:    entry.FileName,
			FileSize:    max(0, entry.FileSize),
		}
		if len(entry.Payload) > 0 {
			if decoded, ok := decodeOctoPayloadJSON(entry.Payload); ok {
				item.PayloadType = decoded.Type
				if text := strings.TrimSpace(decoded.Text()); text != "" {
					item.Text = truncateOctoRunes(text, maxOctoSearchSnippetRunes)
				}
				if decoded.Name != "" && item.FileName == "" {
					item.FileName = attachmentFileName(&decoded)
				}
				if decoded.Size > 0 && item.FileSize == 0 {
					item.FileSize = decoded.Size
				}
				if decoded.URL != "" {
					if resolved, err := resolveOctoCDNURL(decoded.URL); err == nil && validFileURL(resolved, false) {
						item.FileURL = resolved
					}
				}
			}
		}
		if item.FileURL == "" && entry.FileURL != "" {
			if resolved, err := resolveOctoCDNURL(entry.FileURL); err == nil && validFileURL(resolved, false) {
				item.FileURL = resolved
			}
		}
		out.Items = append(out.Items, item)
	}
	if out.Total < len(out.Items) {
		out.Total = len(out.Items)
	}
	out.Truncated = truncated
	out.Complete = !out.HasMore && !out.Truncated && out.FilteredOut == 0
	return out, nil
}

func decodeOctoPayloadJSON(raw json.RawMessage) (wire.Payload, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return wire.Payload{}, false
	}
	if trimmed[0] == '"' {
		var encoded string
		if json.Unmarshal(trimmed, &encoded) != nil {
			return wire.Payload{}, false
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return wire.Payload{}, false
		}
		trimmed = decoded
	}
	var p wire.Payload
	if json.Unmarshal(trimmed, &p) != nil {
		return wire.Payload{}, false
	}
	return p, true
}

type rawResolvedTarget struct {
	ID          Int64ID `json:"id"`
	TargetID    Int64ID `json:"target_id"`
	Kind        string  `json:"kind"`
	Type        string  `json:"type"`
	UID         string  `json:"uid"`
	ChannelID   string  `json:"channel_id"`
	ChannelType int     `json:"channel_type"`
	Name        string  `json:"name"`
}

func parseTargetResolveResponse(
	raw json.RawMessage,
	verified verifiedSearchScope,
	allowedMembers map[string]bool,
	limit int,
) (*TargetResolveResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty Octo target resolve response")
	}
	var (
		rawTargets []rawResolvedTarget
		hasMore    bool
	)
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rawTargets); err != nil {
			return nil, errors.New("invalid Octo target resolve array")
		}
	} else {
		var envelope struct {
			Targets []rawResolvedTarget `json:"targets"`
			Items   []rawResolvedTarget `json:"items"`
			Results []rawResolvedTarget `json:"results"`
			HasMore bool                `json:"has_more"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			return nil, errors.New("invalid Octo target resolve response")
		}
		switch {
		case len(envelope.Targets) > 0:
			rawTargets = envelope.Targets
		case len(envelope.Items) > 0:
			rawTargets = envelope.Items
		default:
			rawTargets = envelope.Results
		}
		hasMore = envelope.HasMore
	}

	out := &TargetResolveResult{
		ScopeChannelID:   verified.channelID,
		ScopeChannelType: verified.channelType,
		Targets:          make([]ResolvedTarget, 0, min(len(rawTargets), limit)),
		HasMore:          hasMore,
	}
	truncated := false
	for _, entry := range rawTargets {
		id := entry.ID
		if id == 0 {
			id = entry.TargetID
		}
		kind := strings.ToLower(strings.TrimSpace(entry.Kind))
		if kind == "" {
			kind = strings.ToLower(strings.TrimSpace(entry.Type))
		}
		if !targetInLiveScope(entry, kind, verified, allowedMembers) {
			out.FilteredOut++
			continue
		}
		if len(out.Targets) >= limit {
			truncated = true
			break
		}
		out.Targets = append(out.Targets, ResolvedTarget{
			ID:          id,
			Kind:        kind,
			UID:         entry.UID,
			ChannelID:   entry.ChannelID,
			ChannelType: entry.ChannelType,
			Name:        entry.Name,
		})
	}
	out.Truncated = truncated
	out.Complete = !out.HasMore && !out.Truncated && out.FilteredOut == 0
	return out, nil
}

func targetInLiveScope(
	entry rawResolvedTarget,
	kind string,
	verified verifiedSearchScope,
	allowedMembers map[string]bool,
) bool {
	if verified.channelType == 1 {
		// Direct message: only self user/DM channel is in scope.
		if entry.UID != "" {
			return entry.UID == verified.userID && (entry.ChannelID == "" || entry.ChannelID == verified.channelID)
		}
		return entry.ChannelID == verified.channelID && (entry.ChannelType == 0 || entry.ChannelType == 1)
	}
	// Group or subarea: channels must match the live-verified channel; users
	// must appear in the live-verified channel roster.
	switch kind {
	case "group", "channel", "subarea":
		return entry.ChannelID == verified.channelID &&
			(entry.ChannelType == 0 || entry.ChannelType == verified.channelType)
	case "user", "member":
		return entry.UID != "" && allowedMembers[entry.UID]
	default:
		if entry.UID != "" && entry.ChannelID == "" {
			return allowedMembers[entry.UID]
		}
		if entry.ChannelID != "" {
			return entry.ChannelID == verified.channelID &&
				(entry.ChannelType == 0 || entry.ChannelType == verified.channelType)
		}
		return false
	}
}

type rawSpaceMember struct {
	ID         Int64ID `json:"id"`
	MemberID   Int64ID `json:"member_id"`
	UserID     Int64ID `json:"user_id"`
	UID        string  `json:"uid"`
	Name       string  `json:"name"`
	Role       string  `json:"role"`
	Department string  `json:"department"`
}

func parseSpaceMembersResponse(
	raw json.RawMessage,
	verified verifiedSearchScope,
	allowedMembers map[string]bool,
	limit int,
) (*SpaceMembersResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty Octo space members response")
	}
	var (
		rawList []rawSpaceMember
		total   int
		hasMore bool
	)
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rawList); err != nil {
			return nil, errors.New("invalid Octo space members array")
		}
		total = len(rawList)
	} else {
		var envelope struct {
			Members []rawSpaceMember `json:"members"`
			Items   []rawSpaceMember `json:"items"`
			Results []rawSpaceMember `json:"results"`
			List    []rawSpaceMember `json:"list"`
			Total   int              `json:"total"`
			HasMore bool             `json:"has_more"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			return nil, errors.New("invalid Octo space members response")
		}
		switch {
		case len(envelope.Members) > 0:
			rawList = envelope.Members
		case len(envelope.Items) > 0:
			rawList = envelope.Items
		case len(envelope.Results) > 0:
			rawList = envelope.Results
		default:
			rawList = envelope.List
		}
		total = envelope.Total
		hasMore = envelope.HasMore
	}

	out := &SpaceMembersResult{
		ScopeChannelID:   verified.channelID,
		ScopeChannelType: verified.channelType,
		Members:          make([]SpaceMember, 0, min(len(rawList), limit)),
		Total:            total,
		HasMore:          hasMore,
	}
	truncated := false
	for _, entry := range rawList {
		uid := strings.TrimSpace(entry.UID)
		if uid == "" {
			continue
		}
		if allowedMembers != nil && !allowedMembers[uid] {
			out.FilteredOut++
			continue
		}
		if len(out.Members) >= limit {
			truncated = true
			break
		}
		id := entry.ID
		if id == 0 {
			id = entry.MemberID
		}
		if id == 0 {
			id = entry.UserID
		}
		out.Members = append(out.Members, SpaceMember{
			ID:         id,
			UID:        uid,
			Name:       strings.TrimSpace(entry.Name),
			Role:       strings.TrimSpace(entry.Role),
			Department: strings.TrimSpace(entry.Department),
		})
	}
	if out.Total < len(out.Members) {
		out.Total = len(out.Members)
	}
	out.Truncated = truncated
	out.Complete = !out.HasMore && !out.Truncated && out.FilteredOut == 0
	return out, nil
}

// ScopedMessageSearchTool is a read-only agent tool permanently bound to one
// server-verified incoming conversation. Model arguments can never specify or
// override channel_id, channel_type, group_id, or tenant_id.
type ScopedMessageSearchTool struct {
	searcher MessageSearcher
	caller   *im.IncomingMessage
}

var _ types.Tool = (*ScopedMessageSearchTool)(nil)

// NewScopedMessageSearchTool constructs a read-only message search tool bound
// to the caller's live conversation scope.
func NewScopedMessageSearchTool(searcher MessageSearcher, caller *im.IncomingMessage) *ScopedMessageSearchTool {
	return &ScopedMessageSearchTool{searcher: searcher, caller: caller}
}

// ScopedMessageSearchTool returns a read-only message search tool permanently
// bound to the server-verified incoming conversation.
func (a *Adapter) ScopedMessageSearchTool(caller *im.IncomingMessage) types.Tool {
	if a == nil || caller == nil {
		return nil
	}
	return NewScopedMessageSearchTool(a, caller)
}

// Name returns the unique tool identifier.
func (t *ScopedMessageSearchTool) Name() string { return ToolOctoMessageSearch }

// Description returns the human-readable description of the read-only search tool.
func (t *ScopedMessageSearchTool) Description() string {
	return "On-demand read-only Octo platform message, file, media search and in-scope target resolution strictly bound to the current authorized conversation. Call only when the user explicitly asks to search historical chat messages, files, media, or members in this conversation; do not call for ordinary knowledge base questions."
}

var octoMessageSearchParameters = json.RawMessage(`{
	"type": "object",
	"additionalProperties": false,
	"required": ["action"],
	"properties": {
		"action": {
			"type": "string",
			"enum": ["messages", "around", "files", "media", "resolve_targets", "space_members"],
			"description": "Read-only search operation within the current conversation scope."
		},
		"query": {"type": "string", "description": "Search keyword or target name query."},
		"from_uid": {"type": "string", "description": "Optional sender UID filter."},
		"anchor_message_id": {"type": "string", "description": "Decimal int64 anchor message ID for action=around."},
		"anchor_seq": {"type": "integer", "description": "Anchor message sequence number for action=around."},
		"before": {"type": "integer", "description": "Messages before anchor (max 25)."},
		"after": {"type": "integer", "description": "Messages after anchor (max 25)."},
		"file_ext": {"type": "string", "description": "Optional file extension filter for action=files."},
		"media_type": {"type": "string", "enum": ["image", "gif", "video"], "description": "Optional media filter for action=media."},
		"kind": {"type": "string", "enum": ["user", "member", "group", "channel", "subarea"], "description": "Optional target kind for action=resolve_targets."},
		"limit": {"type": "integer", "description": "Result page size limit."},
		"offset": {"type": "integer", "description": "Offset for action=space_members."},
		"start_time": {"type": "integer", "description": "Optional start unix timestamp."},
		"end_time": {"type": "integer", "description": "Optional end unix timestamp."},
		"cursor": {"type": "string", "description": "Optional pagination cursor."}
	}
}`)

// Parameters returns the strict JSON Schema for read-only search arguments.
func (t *ScopedMessageSearchTool) Parameters() json.RawMessage {
	return octoMessageSearchParameters
}

var forbiddenSearchOverrideKeys = []string{
	"channel_id", "channel_type", "group_id", "subarea_id", "tenant_id", "account_id", "scope_id",
}

// Execute runs a live-scope-verified read-only search action and rejects any
// model-supplied channel, group, or tenant override arguments.
func (t *ScopedMessageSearchTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	if t == nil || t.searcher == nil || t.caller == nil {
		return &types.ToolResult{Success: false, Error: "scope_denied"}, im.ErrScopeDenied
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(args, &rawMap); err != nil {
		return &types.ToolResult{Success: false, Error: "invalid_arguments"}, nil
	}
	for _, key := range forbiddenSearchOverrideKeys {
		if _, exists := rawMap[key]; exists {
			return &types.ToolResult{
				Success: false,
				Error:   "scope_override_rejected",
				Output:  "禁止通过工具参数指定或切换会话、群组或租户范围；搜索仅限当前已授权会话。",
			}, im.ErrScopeDenied
		}
	}
	var input struct {
		Action          string  `json:"action"`
		Query           string  `json:"query"`
		FromUID         string  `json:"from_uid"`
		AnchorMessageID Int64ID `json:"anchor_message_id"`
		AnchorSeq       uint32  `json:"anchor_seq"`
		Before          int     `json:"before"`
		After           int     `json:"after"`
		FileExt         string  `json:"file_ext"`
		MediaType       string  `json:"media_type"`
		Kind            string  `json:"kind"`
		Limit           int     `json:"limit"`
		Offset          int     `json:"offset"`
		StartTime       int64   `json:"start_time"`
		EndTime         int64   `json:"end_time"`
		Cursor          string  `json:"cursor"`
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return &types.ToolResult{Success: false, Error: "invalid_arguments"}, nil
	}

	var (
		res any
		err error
	)
	switch input.Action {
	case "messages":
		res, err = t.searcher.SearchMessages(ctx, t.caller, MessageSearchRequest{
			Query:     input.Query,
			FromUID:   input.FromUID,
			Limit:     input.Limit,
			StartTime: input.StartTime,
			EndTime:   input.EndTime,
			Cursor:    input.Cursor,
		})
	case "around":
		res, err = t.searcher.SearchMessagesAround(ctx, t.caller, MessageSearchAroundRequest{
			AnchorMessageID: input.AnchorMessageID,
			AnchorSeq:       input.AnchorSeq,
			Before:          input.Before,
			After:           input.After,
		})
	case "files":
		res, err = t.searcher.SearchFiles(ctx, t.caller, FileSearchRequest{
			Query:     input.Query,
			FromUID:   input.FromUID,
			FileExt:   input.FileExt,
			Limit:     input.Limit,
			StartTime: input.StartTime,
			EndTime:   input.EndTime,
		})
	case "media":
		res, err = t.searcher.SearchMedia(ctx, t.caller, MediaSearchRequest{
			MediaType: input.MediaType,
			FromUID:   input.FromUID,
			Limit:     input.Limit,
			StartTime: input.StartTime,
			EndTime:   input.EndTime,
		})
	case "resolve_targets":
		res, err = t.searcher.ResolveTargets(ctx, t.caller, TargetResolveRequest{
			Query: input.Query,
			Kind:  input.Kind,
			Limit: input.Limit,
		})
	case "space_members":
		res, err = t.searcher.ListSpaceMembers(ctx, t.caller, SpaceMembersRequest{
			Query:  input.Query,
			Limit:  input.Limit,
			Offset: input.Offset,
		})
	default:
		return &types.ToolResult{Success: false, Error: "invalid_arguments"}, nil
	}
	if err != nil {
		if errors.Is(err, im.ErrScopeDenied) {
			return &types.ToolResult{
				Success: false,
				Error:   "scope_denied",
				Output:  "当前会话权限未通过实时校验，已拒绝消息检索。",
			}, im.ErrScopeDenied
		}
		if errors.Is(err, errInvalidSearchArgs) {
			return &types.ToolResult{
				Success: false,
				Error:   "invalid_arguments",
				Output:  "检索参数无效，请核对查询词、锚点编号或过滤条件后重试。",
			}, nil
		}
		// Invariant #5: never disguise search/service failures as "no results".
		return &types.ToolResult{
			Success: false,
			Error:   "search_unavailable",
			Output:  "平台消息检索暂时不可用，无法确认会话中是否存在相关历史消息。",
		}, nil
	}
	encoded, err := json.Marshal(res)
	if err != nil {
		return &types.ToolResult{Success: false, Error: "encode_failed"}, err
	}
	var data map[string]any
	_ = json.Unmarshal(encoded, &data)
	return &types.ToolResult{
		Success: true,
		Output:  string(encoded),
		Data:    data,
	}, nil
}
