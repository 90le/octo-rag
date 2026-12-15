package octointegration

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// This storage-only envelope keeps historical capabilities out of HTTP rule
// input, grant hashes, model context and audit log details. Existing readers
// continue to see the same top-level rule.
type storedRelayRule struct {
	RelayRule
	History map[int64]string `json:"_approved_history,omitempty"`
}

func (s *storedRelayRule) remember(t RelayTarget, rev int64, rule RelayRule) error {
	if _, ok := s.History[rev]; ok {
		return nil
	}
	if s.History == nil {
		s.History = map[int64]string{}
	}
	rule.ScopeIDs = nil
	rule.Roles = nil
	rule.Strategy = ""
	rule.ReusePolicy = ""
	raw, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	key := relayHistoryKey(t, rev)
	if len(key) == 0 {
		return ErrInvalid
	}
	cipher, err := utils.EncryptAESGCMAlways(string(raw), key)
	if err != nil {
		return err
	}
	s.History[rev] = cipher
	return nil
}

func relayHistoryKey(t RelayTarget, rev int64) []byte {
	key := utils.GetAESKey()
	if len(key) != 32 {
		return nil
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(relayDigest("relay-capability/v1", strconv.FormatUint(t.TenantID, 10), t.ID, t.AccountID, t.GroupID, t.BotUID, strconv.FormatInt(rev, 10))))
	return mac.Sum(nil)
}

// Called under the target row lock. Only a successful approval adds a new
// version. An existing live target from before this feature is captured once.
func encodeRelayRule(tx *gorm.DB, t RelayTarget, candidate *RelayRule, approve bool) (string, error) {
	var row relayRuleRow
	if err := tx.Model(&RelayTarget{}).Select("*").Where("tenant_id=? AND id=? AND revision=?", t.TenantID, t.ID, t.Revision).Take(&row).Error; err != nil {
		return "", err
	}
	var stored storedRelayRule
	if row.RuleJSON != nil {
		if err := json.Unmarshal([]byte(*row.RuleJSON), &stored); err != nil {
			return "", ErrInvalid
		}
		if t.Enabled && stored.valid() && len(utils.GetAESKey()) == 32 {
			if err := stored.remember(t, t.Revision, stored.RelayRule); err != nil {
				return "", err
			}
		}
	}
	if candidate != nil {
		stored.RelayRule = *candidate
	}
	if approve {
		if err := stored.remember(t, t.Revision+1, stored.RelayRule); err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(stored)
	return string(data), err
}

func (row relayRuleRow) adminView(c *gin.Context) (relayRuleView, error) {
	selected, request := c.GetQuery("history_revision")
	if relayAdmin(c.Request.Context(), row.TenantID) == "" {
		if request {
			return relayRuleView{}, access.ErrForbidden
		}
		return row.view()
	}
	view, err := row.view()
	if err != nil {
		return relayRuleView{}, err
	}
	var saved storedRelayRule
	if row.RuleJSON != nil && json.Unmarshal([]byte(*row.RuleJSON), &saved) != nil {
		return relayRuleView{}, ErrInvalid
	}
	for rev := range saved.History {
		if rev > 0 && rev < row.Revision {
			view.HistoryRevisions = append(view.HistoryRevisions, rev)
		}
	}
	slices.Sort(view.HistoryRevisions)
	slices.Reverse(view.HistoryRevisions)
	if !request {
		return view, nil
	}
	rev, err := strconv.ParseInt(selected, 10, 64)
	if err != nil || !slices.Contains(view.HistoryRevisions, rev) || view.Rule == nil {
		return relayRuleView{}, ErrInvalid
	}
	key := relayHistoryKey(row.RelayTarget, rev)
	encrypted := saved.History[rev]
	if len(key) == 0 || !strings.HasPrefix(encrypted, utils.EncPrefix) {
		return relayRuleView{}, ErrInvalid
	}
	data, err := utils.DecryptAESGCM(encrypted, key)
	var draft RelayRule
	if err != nil || json.Unmarshal([]byte(data), &draft) != nil {
		return relayRuleView{}, ErrInvalid
	}
	// Never reinstate prior grants or switches. All prior data is a suggestion.
	draft.ScopeIDs = view.Rule.ScopeIDs
	draft.Roles = view.Rule.Roles
	draft.Strategy = view.Rule.Strategy
	draft.ReusePolicy = view.Rule.ReusePolicy
	if !draft.valid() {
		return relayRuleView{}, ErrInvalid
	}
	view.HistoricalRule = &draft
	return view, nil
}
