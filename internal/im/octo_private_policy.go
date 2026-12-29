package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
)

var (
	// ErrOctoPrivateInvalid indicates an unusable private access configuration.
	ErrOctoPrivateInvalid = errors.New("invalid Octo private access policy")
	// ErrOctoPrivatePreview requires rechecking the draft against current settings.
	ErrOctoPrivatePreview = errors.New("preview the current Octo private access policy before saving")
)

const (
	octoPrivateDisabled = "disabled"
	octoPrivateOwner    = "creator_only"
	octoPrivateFriends  = "creator_and_friends"
	octoPrivateList     = "allowlist"
)

// OctoPrivateTools controls these permissions for direct conversations only.
type OctoPrivateTools struct {
	Files  bool `json:"allow_file_delivery"`
	Shell  bool `json:"allow_sandbox_shell"`
	Skills bool `json:"allow_sandbox_skills"`
	Legacy bool `json:"allow_generated_files"`
}

// OctoPrivatePolicy is the effective DM configuration. Legacy channels inherit
// their existing knowledge and tools until a private policy is saved.
type OctoPrivatePolicy struct {
	Mode         string           `json:"mode"`
	AllowedUIDs  []string         `json:"allowed_uids"`
	BlockedUIDs  []string         `json:"blocked_uids"`
	KnowledgeIDs []string         `json:"knowledge_base_ids"`
	Tools        OctoPrivateTools `json:"tools"`
}

var octoPrivateKeys = []string{
	"allowed_dm_uids", "dm_allowlist_uids", "blocked_dm_uids", "dm_access_mode", "dm_knowledge_base_ids", "dm_tools",
}

func validPrivateUID(uid string) bool {
	return uid != "" && len(uid) <= 128 && !strings.ContainsFunc(uid, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func privateIDs(raw any) ([]string, error) {
	values, ok := raw.([]any)
	if !ok || len(values) > 100 {
		return nil, ErrOctoPrivateInvalid
	}
	ids := make([]string, 0, len(values))
	for _, value := range values {
		s, ok := value.(string)
		if !ok || !validPrivateUID(s) {
			return nil, ErrOctoPrivateInvalid
		}
		ids = append(ids, s)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// ReadOctoPrivatePolicy applies the same defaults during execution and preview.
func ReadOctoPrivatePolicy(ch *IMChannel, cfg map[string]any) (OctoPrivatePolicy, error) {
	p := OctoPrivatePolicy{
		Mode: octoPrivateList, AllowedUIDs: []string{}, BlockedUIDs: []string{}, KnowledgeIDs: []string{},
	}
	if raw, exists := cfg["dm_access_mode"]; exists {
		mode, _ := raw.(string)
		switch mode {
		case octoPrivateDisabled, octoPrivateOwner, octoPrivateFriends, octoPrivateList:
			p.Mode = mode
		default:
			return p, ErrOctoPrivateInvalid
		}
	}
	allowKey := "allowed_dm_uids"
	if _, ok := cfg["dm_allowlist_uids"]; ok {
		allowKey = "dm_allowlist_uids"
	}
	for key, dest := range map[string]*[]string{
		allowKey: &p.AllowedUIDs, "blocked_dm_uids": &p.BlockedUIDs, "dm_knowledge_base_ids": &p.KnowledgeIDs,
	} {
		if raw, exists := cfg[key]; exists {
			ids, err := privateIDs(raw)
			if err != nil {
				return p, err
			}
			*dest = ids
		}
	}
	if _, exists := cfg["dm_knowledge_base_ids"]; !exists && ch != nil && ch.KnowledgeBaseID != "" {
		p.KnowledgeIDs = []string{ch.KnowledgeBaseID}
	}
	tools := cfg
	if raw, exists := cfg["dm_tools"]; exists {
		var ok bool
		tools, ok = raw.(map[string]any)
		if !ok || len(tools) != 4 {
			return p, ErrOctoPrivateInvalid
		}
		for _, key := range []string{
			"allow_file_delivery", "allow_sandbox_shell", "allow_sandbox_skills", "allow_generated_files",
		} {
			if _, ok := tools[key].(bool); !ok {
				return p, ErrOctoPrivateInvalid
			}
		}
	}
	p.Tools = OctoPrivateTools{
		Files: GetExplicitBool(tools, "allow_file_delivery"), Shell: GetExplicitBool(tools, "allow_sandbox_shell"),
		Skills: GetExplicitBool(tools, "allow_sandbox_skills"), Legacy: GetBool(tools, "allow_generated_files"),
	}
	return p, nil
}

func (p OctoPrivatePolicy) needsVerifiedCreator() bool {
	return p.Mode == octoPrivateOwner || p.Mode == octoPrivateFriends
}

// AudienceDecision evaluates the UID without inheriting a knowledge scope.
// checkFriend is called only for a non-creator in the friends mode.
func (p OctoPrivatePolicy) AudienceDecision(uid, owner string, checkFriend func() (bool, error)) string {
	switch {
	case !validPrivateUID(uid):
		return "invalid_uid"
	case slices.Contains(p.BlockedUIDs, uid):
		return "blocked"
	case p.Mode == octoPrivateDisabled:
		return "disabled"
	case p.needsVerifiedCreator() && owner == "":
		return "creator_unverified"
	case p.Mode == octoPrivateFriends:
		if uid == owner {
			return "allowed"
		}
		if checkFriend == nil {
			return "friend_unavailable"
		}
		friend, err := checkFriend()
		if err != nil {
			return "friend_unavailable"
		}
		if !friend {
			return "not_friend"
		}
		return "allowed"
	case p.Mode == octoPrivateOwner && uid != owner:
		return "not_creator"
	case p.Mode == octoPrivateList && !slices.Contains(p.AllowedUIDs, uid):
		return "not_listed"
	case p.Mode == octoPrivateOwner || p.Mode == octoPrivateList:
		return "allowed"
	default:
		return "disabled"
	}
}

// Decision also requires a knowledge scope for private questions.
func (p OctoPrivatePolicy) Decision(uid, owner string, checkFriend func() (bool, error)) string {
	if len(p.KnowledgeIDs) == 0 {
		// Do not query the platform when no knowledge can be used. Still
		// return a definitive local denial such as blacklisted or disabled.
		result := p.AudienceDecision(uid, owner, nil)
		if result == "allowed" || result == "friend_unavailable" {
			return "no_knowledge"
		}
		return result
	}
	return p.AudienceDecision(uid, owner, checkFriend)
}

// OctoPrivatePreview reports the same policy the next message would encounter.
type OctoPrivatePreview struct {
	EffectivePublicIDs []string            `json:"effective_public_knowledge_ids,omitempty"`
	EffectiveOpenIDs   []string            `json:"effective_open_knowledge_ids,omitempty"`
	Token              string              `json:"token,omitempty"`
	OwnerUID           string              `json:"creator_uid,omitempty"`
	Decision           string              `json:"decision,omitempty"`
	Problem            string              `json:"problem,omitempty"`
	Policy             OctoPrivatePolicy   `json:"policy"`
	Previous           *OctoPrivateSummary `json:"previous,omitempty"`
}

// OctoPrivateSummary avoids putting native UIDs in the channel overview.
type OctoPrivateSummary struct {
	Mode      string `json:"mode"`
	Allowed   int    `json:"allowed"`
	Blocked   int    `json:"blocked"`
	Knowledge int    `json:"knowledge"`
}

func (p OctoPrivatePolicy) summary() OctoPrivateSummary {
	count := 0
	if p.Mode == octoPrivateList {
		for _, uid := range p.AllowedUIDs {
			if !slices.Contains(p.BlockedUIDs, uid) {
				count++
			}
		}
	}
	return OctoPrivateSummary{p.Mode, count, len(p.BlockedUIDs), len(p.KnowledgeIDs)}
}

// OctoPrivatePolicyPreview evaluates the draft without sending or reconnecting
// the Bot. Only a friends-mode UID test can need a read-only platform check.
func (s *Service) OctoPrivatePolicyPreview(
	ctx context.Context, current, proposed *IMChannel, uid string,
) (OctoPrivatePreview, error) {
	return s.previewOctoPrivatePolicy(ctx, current, proposed, uid, s.previewDMFriend)
}

func (s *Service) previewDMFriend(ctx context.Context, conn OctoConnectionInfo, uid string) (bool, error) {
	return s.integrationPort().CheckDMFriend(ctx, conn, uid)
}

// privatePreviewOpenScope resolves the same channel and agent selection for
// both previews. A failed lookup must not fall back to explicit bindings.
func (s *Service) privatePreviewOpenScope(ctx context.Context, channel *IMChannel, account, bot string) (*OctoConnectionInfo, *OctoOpenScope, error) {
	port := s.integrationPort()
	conn, err := port.GetConnection(ctx, channel.TenantID, account)
	if err != nil {
		return nil, nil, err
	}
	if conn == nil || conn.TenantID != channel.TenantID || conn.AccountID != account {
		return nil, nil, ErrOctoPrivateInvalid
	}
	open, err := port.ResolveOpenScope(ctx, *conn, channel.ID, channel.AgentID, bot, "", true)
	return conn, open, err
}

// privatePreviewIDs mirrors native admission without importing the adapter.
// Keep the explicit policy unchanged: only its bindings may be persisted.
func (s *Service) privatePreviewIDs(ctx context.Context, tenant uint64, explicit []string) (effective, public []string, err error) {
	if s.db != nil {
		err = s.db.WithContext(ctx).Table("knowledge_bases").
			Where("tenant_id = ? AND im_visibility = ? AND is_temporary = FALSE AND deleted_at IS NULL", tenant, types.KBIMVisibilityTenantPublic).
			Order("id ASC").Pluck("id", &public).Error
		if err != nil {
			return nil, nil, err
		}
	}
	effective = append(slices.Clone(explicit), public...)
	slices.Sort(effective)
	return slices.Compact(effective), public, nil
}

func (s *Service) previewOctoPrivatePolicy(
	ctx context.Context, current, proposed *IMChannel, uid string,
	checkFriend func(context.Context, OctoConnectionInfo, string) (bool, error),
) (OctoPrivatePreview, error) {
	if s == nil || proposed == nil {
		return OctoPrivatePreview{}, ErrOctoPrivateInvalid
	}
	cfg, err := ParseCredentials(proposed.Credentials)
	if err != nil {
		return OctoPrivatePreview{}, ErrOctoPrivateInvalid
	}
	p, err := ReadOctoPrivatePolicy(proposed, cfg)
	if err != nil {
		return OctoPrivatePreview{}, err
	}
	out := OctoPrivatePreview{Policy: p}
	if current != nil {
		if config, err := ParseCredentials(current.Credentials); err == nil {
			if old, err := ReadOctoPrivatePolicy(current, config); err == nil {
				summary := old.summary()
				out.Previous = &summary
			}
		}
	}
	account, bot := GetString(cfg, "account_id"), GetString(cfg, "bot_uid")
	if account == "" || bot == "" {
		return out, ErrOctoPrivateInvalid
	}
	connPtr, open, err := s.privatePreviewOpenScope(ctx, proposed, account, bot)
	if err != nil {
		return out, err
	}
	conn := *connPtr
	originalPolicy := p
	out.OwnerUID = conn.VerifiedOwnerUID(bot)
	if open != nil {
		p.KnowledgeIDs = open.KnowledgeIDs
		out.EffectiveOpenIDs = open.KnowledgeIDs
	}
	effectiveIDs, publicIDs, err := s.privatePreviewIDs(ctx, proposed.TenantID, p.KnowledgeIDs)
	if err != nil {
		return out, err
	}
	out.EffectivePublicIDs = publicIDs
	switch {
	case p.needsVerifiedCreator() && out.OwnerUID == "":
		out.Problem = "creator_unverified"
	case len(effectiveIDs) == 0 &&
		(p.needsVerifiedCreator() || (p.Mode == octoPrivateList && len(p.AllowedUIDs) > 0)):
		out.Problem = "no_knowledge"
	case len(originalPolicy.KnowledgeIDs) > 0 && (p.Mode != octoPrivateDisabled || open != nil):
		if s.db == nil {
			return out, ErrOctoPrivateInvalid
		}
		var count int64
		if err := s.db.WithContext(ctx).Table("knowledge_bases").
			Where("tenant_id = ? AND id IN ? AND deleted_at IS NULL", proposed.TenantID, originalPolicy.KnowledgeIDs).
			Count(&count).Error; err != nil {
			return out, err
		}
		if count != int64(len(originalPolicy.KnowledgeIDs)) {
			out.Problem = "invalid_knowledge"
		}
	}
	if uid != "" {
		effective := p
		effective.KnowledgeIDs = effectiveIDs
		out.Decision = effective.Decision(uid, out.OwnerUID, func() (bool, error) {
			if out.Problem != "" {
				return false, ErrOctoPlatform
			}
			return checkFriend(ctx, conn, uid)
		})
	}
	if open != nil && uid != "" && !slices.Contains(open.Channel.EmployeeUIDs, uid) {
		out.Decision = "not_allowed"
	}
	if out.Problem != "" {
		if out.Decision == "allowed" || out.Decision == "friend_unavailable" {
			out.Decision = out.Problem
		}
		return out, nil
	}
	// Only the digest leaves the server; neither credentials nor ciphertext do.
	stamp := []any{proposed.TenantID, account, bot, conn.Token, out.OwnerUID, originalPolicy, p, publicIDs, conn.OpenKnowledgeRevision}
	if current != nil {
		stamp = append(stamp, current.ID, current.UpdatedAt, current.Credentials)
	}
	payload, err := json.Marshal(stamp)
	if err != nil {
		return out, err
	}
	sum := sha256.Sum256(payload)
	out.Token = hex.EncodeToString(sum[:])
	return out, nil
}

// PrepareOctoPrivateSave verifies a preview before persisting any policy change.
// Keeping the legacy key empty on opted-in rows makes rollback deny private
// conversation rather than missing a newer blacklist or granting older tools.
func (s *Service) PrepareOctoPrivateSave(ctx context.Context, current, next *IMChannel, stamp string) error {
	if next.Platform != "octo" {
		return nil
	}
	cfg, err := ParseCredentials(next.Credentials)
	if err != nil {
		return ErrOctoPrivateInvalid
	}
	nextPolicy, err := ReadOctoPrivatePolicy(next, cfg)
	if err != nil {
		return err
	}
	if current != nil && stamp == "" {
		prior, err := ParseCredentials(current.Credentials)
		if err != nil {
			return ErrOctoPrivateInvalid
		}
		oldPolicy, err := ReadOctoPrivatePolicy(current, prior)
		if err != nil {
			return err
		}
		if !samePrivatePolicy(oldPolicy, nextPolicy) || changesPrivateStorage(prior, cfg) {
			return ErrOctoPrivatePreview
		}
		if nextPolicy.needsVerifiedCreator() && (GetString(prior, "account_id") != GetString(cfg, "account_id") ||
			GetString(prior, "bot_uid") != GetString(cfg, "bot_uid")) {
			return ErrOctoPrivatePreview
		}
		if _, explicit := cfg["dm_access_mode"]; explicit {
			raw, e := privateIDs(cfg["allowed_dm_uids"])
			if e != nil || len(raw) > 0 {
				return ErrOctoPrivatePreview
			}
		}
		return nil
	}
	// Retain legacy API creation with no explicit private settings.
	if current == nil && stamp == "" && cfg["dm_access_mode"] == nil &&
		cfg["dm_allowlist_uids"] == nil && cfg["blocked_dm_uids"] == nil && cfg["dm_tools"] == nil &&
		len(nextPolicy.AllowedUIDs) == 0 {
		return nil
	}
	preview, err := s.OctoPrivatePolicyPreview(ctx, current, next, "")
	if err != nil {
		return err
	}
	if preview.Problem != "" {
		return ErrOctoPrivateInvalid
	}
	if stamp == "" || preview.Token != stamp {
		return ErrOctoPrivatePreview
	}
	cfg["dm_access_mode"] = nextPolicy.Mode
	cfg["allowed_dm_uids"] = []string{}
	cfg["dm_allowlist_uids"] = nextPolicy.AllowedUIDs
	cfg["blocked_dm_uids"] = nextPolicy.BlockedUIDs
	cfg["dm_knowledge_base_ids"] = nextPolicy.KnowledgeIDs
	cfg["dm_tools"] = nextPolicy.Tools
	raw, err := json.Marshal(cfg)
	next.Credentials = Credentials(raw)
	return err
}

func samePrivatePolicy(a, b OctoPrivatePolicy) bool {
	return a.Mode == b.Mode && a.Tools == b.Tools && slices.Equal(a.AllowedUIDs, b.AllowedUIDs) &&
		slices.Equal(a.BlockedUIDs, b.BlockedUIDs) && slices.Equal(a.KnowledgeIDs, b.KnowledgeIDs)
}

func changesPrivateStorage(a, b map[string]any) bool {
	for _, key := range []string{"dm_access_mode", "dm_allowlist_uids", "blocked_dm_uids", "dm_tools"} {
		_, left := a[key]
		_, right := b[key]
		if left != right {
			return true
		}
	}
	return false
}

// Octo compares transport settings separately because its permission gates
// read the durable row at admission and again before deferred outputs.
func equalChannelRuntimeCredentials(platform string, left, right []byte) bool {
	if platform != "octo" {
		return equalChannelCredentials(Credentials(left), Credentials(right))
	}
	a, ea := ParseCredentials(left)
	b, eb := ParseCredentials(right)
	if ea != nil || eb != nil {
		return equalChannelCredentials(Credentials(left), Credentials(right))
	}
	for _, key := range octoPrivateKeys {
		delete(a, key)
		delete(b, key)
	}
	for _, key := range []string{
		"allowed_bot_uids", "management_bot_uids", "allow_file_delivery",
		"allow_generated_files", "allow_sandbox_shell", "allow_sandbox_skills", "im_sandbox_candidate_ids",
		"auto_recover_on_kick", "kick_recover_interval_sec", "collaboration",
	} {
		delete(a, key)
		delete(b, key)
	}
	l, _ := json.Marshal(a)
	r, _ := json.Marshal(b)
	return string(l) == string(r)
}
