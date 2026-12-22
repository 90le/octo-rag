package octointegration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// OpenKnowledgePolicy stores one tenant-wide allowlist. Its revision is copied to each opted-in
// connection in the same transaction. Older channels never infer an opt-in.
type OpenKnowledgePolicy struct {
	TenantID uint64 `gorm:"primaryKey;autoIncrement:false"`
	Revision string
	Snapshot string
}

// TableName returns the tenant policy table.
func (OpenKnowledgePolicy) TableName() string { return "octo_open_knowledge_policies" }

// OpenChannel binds the approved employee list to one native channel and agent.
type OpenChannel struct {
	AllowOriginalDelivery bool     `json:"allow_original_delivery"`
	ChannelID             string   `json:"channel_id"`
	AgentID               string   `json:"agent_id"`
	AccountID             string   `json:"account_id"`
	BotUID                string   `json:"bot_uid"`
	EmployeeUIDs          []string `json:"employee_uids"`
	ScopeIDs              []string `json:"scope_ids"`
	Private               bool     `json:"private"`
}

// OpenKnowledgeConfig is the tenant administrator’s desired publication policy.
type OpenKnowledgeConfig struct {
	Revision         string        `json:"revision"`
	KnowledgeBaseIDs []string      `json:"knowledge_base_ids"`
	Channels         []OpenChannel `json:"channels"`
	ConfirmFullFiles bool          `json:"confirm_full_files"`
	PreviewToken     string        `json:"preview_token,omitempty"`
}

type openOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type openChannelOption struct {
	OriginalBlocked bool     `json:"original_delivery_blocked"`
	PrivateBlocked  bool     `json:"private_original_delivery_blocked"`
	Eligible        []string `json:"eligible_knowledge_base_ids"`
	Effective       []string `json:"effective_knowledge_base_ids"`
	anchor          string
	OpenChannel
	Name   string       `json:"name"`
	Scopes []openOption `json:"scopes"`
}

// OpenFile identifies the released version. Missing SHA256 means text only.
type OpenFile struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
	KnowledgeID     string `json:"knowledge_id"`
	Name            string `json:"name"`
	SHA256          string `json:"sha256"`
	Revision        string `json:"revision"`
	ResourceID      string `json:"resource_id"`
}

// OpenKnowledgePreview lists authorized choices and the exact candidate files.
type OpenKnowledgePreview struct {
	OpenKnowledgeConfig
	AvailableChannels  []openChannelOption `json:"available_channels"`
	AvailableLibraries []openOption        `json:"available_libraries"`
	Files              []OpenFile          `json:"files"`
}

type openSnapshot struct {
	Config  OpenKnowledgeConfig
	Files   []OpenFile
	Anchors map[string]string
}

func digestOpen(value any) string {
	b, _ := json.Marshal(value)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func distinctOpenIDs(ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if !validID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func readOpenSnapshot(db *gorm.DB, tenant uint64) (openSnapshot, error) {
	var row OpenKnowledgePolicy
	err := db.Where("tenant_id = ?", tenant).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return openSnapshot{}, nil
	}
	if err != nil {
		return openSnapshot{}, err
	}
	var state openSnapshot
	if row.Revision == "" || json.Unmarshal([]byte(row.Snapshot), &state) != nil || state.Config.Revision != row.Revision {
		return openSnapshot{}, ErrInvalid
	}
	return state, nil
}

func openLibraries(db *gorm.DB, tenant uint64) *gorm.DB {
	return db.Table("knowledge_bases").Where("tenant_id = ? AND deleted_at IS NULL AND is_temporary = ? AND type IN ?", tenant, false, []string{"", "document"})
}

func openSelection(a types.CustomAgentConfig, ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if a.KBSelectionMode == "all" || (a.KBSelectionMode == "selected" && slices.Contains(a.KnowledgeBases, id)) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func openAnchor(db *gorm.DB, tenant uint64, ch OpenChannel, cfg *types.CustomAgentConfig) (string, error) {
	var conn Connection
	if err := db.Where("tenant_id = ? AND account_id = ?", tenant, ch.AccountID).Take(&conn).Error; err != nil {
		return "", err
	}
	identity := conn.trustedIdentity()
	if identity == nil || identity.BotUID != ch.BotUID || !strings.HasPrefix(conn.Token, utils.EncPrefix) {
		return "", ErrIdentityUnverified
	}
	var a types.CustomAgent
	if err := db.Select("id", "tenant_id", "config").Where("tenant_id = ? AND id = ?", tenant, ch.AgentID).Take(&a).Error; err != nil {
		return "", err
	}
	if a.Config.KBSelectionMode != "selected" && a.Config.KBSelectionMode != "all" {
		return "", ErrInvalid
	}
	*cfg = a.Config
	return digestOpen([]any{tenant, ch.ChannelID, ch.AgentID, ch.AccountID, ch.BotUID, conn.UpdatedAt.UTC().UnixMicro(), a.Config.KBSelectionMode, a.Config.KnowledgeBases}), nil
}

// OriginalDeliveryBlocked preserves explicit channel and DM prohibitions.
// An omitted generated-file grant never grants generated files. Only the
// independently saved original policy can enable source distributions.
func OriginalDeliveryBlocked(cfg map[string]any, private bool) bool {
	if raw, ok := cfg["allow_file_delivery"]; ok && raw != true {
		return true
	}
	if private {
		if raw, exists := cfg["dm_tools"]; exists {
			dm, ok := raw.(map[string]any)
			return !ok || dm["allow_file_delivery"] != true
		}
	}
	return false
}

func openOptions(db *gorm.DB, tenant uint64, libraries []openOption, selected OpenKnowledgeConfig) ([]openChannelOption, error) {
	var rows []struct {
		ID, AgentID, Name string
		Credentials       types.JSON
	}
	if err := db.Table("im_channels").Select("id, agent_id, name, credentials").Where("tenant_id = ? AND deleted_at IS NULL AND platform = ? AND enabled = ?", tenant, "octo", true).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	var result []openChannelOption
	for _, r := range rows {
		var ref struct {
			Account string `json:"account_id"`
			Bot     string `json:"bot_uid"`
		}
		if json.Unmarshal(r.Credentials, &ref) != nil {
			continue
		}
		account, err := utils.DecryptStoredSecret(ref.Account)
		if err != nil || !validID(account) {
			continue
		}
		bot, err := utils.DecryptStoredSecret(ref.Bot)
		if err != nil || !validID(bot) {
			continue
		}
		ch := OpenChannel{ChannelID: r.ID, AgentID: r.AgentID, AccountID: account, BotUID: bot}
		var cfg types.CustomAgentConfig
		anchor, err := openAnchor(db, tenant, ch, &cfg)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, ErrIdentityUnverified) || errors.Is(err, ErrInvalid) {
				continue
			}
			return nil, err
		}
		var cfgTools map[string]any
		if json.Unmarshal(r.Credentials, &cfgTools) != nil {
			continue
		}
		opt := openChannelOption{OpenChannel: ch, Name: r.Name, anchor: anchor, OriginalBlocked: OriginalDeliveryBlocked(cfgTools, false), PrivateBlocked: OriginalDeliveryBlocked(cfgTools, true)}
		available := make([]string, 0, len(libraries))
		for _, l := range libraries {
			available = append(available, l.ID)
		}
		opt.Eligible = openSelection(cfg, available)
		opt.Effective = []string{}
		if slices.ContainsFunc(selected.Channels, func(s OpenChannel) bool {
			return s.ChannelID == ch.ChannelID && s.AgentID == ch.AgentID && s.AccountID == ch.AccountID && s.BotUID == ch.BotUID
		}) {
			for _, id := range opt.Eligible {
				if slices.Contains(selected.KnowledgeBaseIDs, id) {
					opt.Effective = append(opt.Effective, id)
				}
			}
		}
		if err := db.Model(&Scope{}).Select("id, display_name AS name").Where("tenant_id = ? AND account_id = ? AND verified_at IS NOT NULL AND name_source = ? AND sync_status = ? AND member_questions_enabled = ?", tenant, account, "octo", "verified", true).Order("id").Scan(&opt.Scopes).Error; err != nil {
			return nil, err
		}
		result = append(result, opt)
	}
	return result, nil
}

func prepareOpen(db *gorm.DB, tenant uint64, in OpenKnowledgeConfig, options []openChannelOption, source openFileSource) (openSnapshot, error) {
	if tenant == 0 || !distinctOpenIDs(in.KnowledgeBaseIDs) || len(in.KnowledgeBaseIDs) > 256 || len(in.Channels) > 128 || (len(in.KnowledgeBaseIDs) > 0 && !in.ConfirmFullFiles) {
		return openSnapshot{}, ErrInvalid
	}
	in.PreviewToken = ""
	state := openSnapshot{Config: in, Anchors: map[string]string{}}
	for _, ch := range in.Channels {
		if len(ch.EmployeeUIDs) == 0 || len(ch.EmployeeUIDs) > 10000 || !distinctOpenIDs(ch.EmployeeUIDs) || slices.Contains(ch.EmployeeUIDs, ch.BotUID) || len(ch.ScopeIDs) > 1024 || !distinctOpenIDs(ch.ScopeIDs) || (!ch.Private && len(ch.ScopeIDs) == 0) || state.Anchors[ch.ChannelID] != "" {
			return openSnapshot{}, ErrInvalid
		}
		i := slices.IndexFunc(options, func(opt openChannelOption) bool {
			return opt.ChannelID == ch.ChannelID && opt.AgentID == ch.AgentID && opt.AccountID == ch.AccountID && opt.BotUID == ch.BotUID
		})
		if i < 0 || len(options[i].Effective) == 0 {
			return openSnapshot{}, ErrInvalid
		}
		for _, id := range ch.ScopeIDs {
			if !slices.ContainsFunc(options[i].Scopes, func(o openOption) bool { return o.ID == id }) {
				return openSnapshot{}, ErrInvalid
			}
		}
		state.Anchors[ch.ChannelID] = options[i].anchor
	}
	var err error
	state.Files, err = openFiles(db, tenant, in.KnowledgeBaseIDs, source, nil)
	return state, err
}

// OpenConfiguration reads, previews or applies the same revision-checked policy.
func (s *Store) OpenConfiguration(ctx context.Context, tenant uint64, in *OpenKnowledgeConfig, save bool, source openFileSource) (OpenKnowledgePreview, error) {
	var out OpenKnowledgePreview
	if tenant == 0 {
		return out, ErrInvalid
	}
	db := s.db.WithContext(ctx)
	err := func() error {
		current, err := readOpenSnapshot(db, tenant)
		if err != nil {
			return err
		}
		out.OpenKnowledgeConfig = current.Config
		if in == nil && current.Config.Revision != "" {
			if err = db.Table("octo_open_knowledge_files").Where("tenant_id = ? AND policy_revision = ?", tenant, current.Config.Revision).Order("knowledge_id").Find(&out.Files).Error; err != nil {
				return err
			}
		}
		if err := openLibraries(db, tenant).Select("id, name").Order("id").Scan(&out.AvailableLibraries).Error; err != nil {
			return err
		}
		requested := current.Config
		if in != nil {
			requested = *in
		}
		out.AvailableChannels, err = openOptions(db, tenant, out.AvailableLibraries, requested)
		if err != nil {
			return err
		}
		if in == nil {
			for i, opt := range out.AvailableChannels {
				// A read must never project newly broadened agent settings as if
				// the administrator had already approved their new effective scope.
				if current.Anchors[opt.ChannelID] != opt.anchor {
					out.AvailableChannels[i].Effective = []string{}
				}
			}
			return nil
		}
		if in.Revision != current.Config.Revision {
			return errStalePreview
		}
		state, err := prepareOpen(db, tenant, *in, out.AvailableChannels, source)
		if err != nil {
			return err
		}
		out.OpenKnowledgeConfig = state.Config
		out.Files = state.Files
		out.PreviewToken = digestOpen([]any{tenant, state})
		if !save {
			return nil
		}
		if in.PreviewToken != out.PreviewToken {
			return errStalePreview
		}
		state.Config.Revision = uuid.NewString()
		state.Files = nil
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		row := OpenKnowledgePolicy{TenantID: tenant, Revision: state.Config.Revision, Snapshot: string(raw)}
		return db.Transaction(func(db *gorm.DB) error {
			if in.Revision == "" {
				if err = db.Create(&row).Error; err != nil {
					return errStalePreview
				}
			} else {
				q := db.Model(&OpenKnowledgePolicy{}).Where("tenant_id = ? AND revision = ?", tenant, in.Revision).Updates(map[string]any{"revision": row.Revision, "snapshot": row.Snapshot})
				if q.Error != nil {
					return q.Error
				}
				if q.RowsAffected != 1 {
					return errStalePreview
				}
			}
			if err := writeOpenFiles(db, tenant, row.Revision, out.Files); err != nil {
				return err
			}
			if err = db.Table("octo_connections").Where("tenant_id = ?", tenant).UpdateColumn("open_knowledge_revision", "").Error; err != nil {
				return err
			}
			for _, ch := range state.Config.Channels {
				q := db.Table("octo_connections").Where("tenant_id = ? AND account_id = ?", tenant, ch.AccountID).UpdateColumn("open_knowledge_revision", row.Revision)
				if q.Error != nil {
					return q.Error
				}
				if q.RowsAffected != 1 {
					return errStalePreview
				}
			}
			out.OpenKnowledgeConfig = state.Config
			return audit(db, ctx, tenant, row.Revision, "octo.open_knowledge.updated", map[string]any{
				"libraries": len(state.Config.KnowledgeBaseIDs), "channels": len(state.Config.Channels), "entries": len(out.Files),
			})
		})
	}()
	return out, err
}
