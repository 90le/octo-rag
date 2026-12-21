package octobusiness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// DeliveryTarget represents one Octo destination (a joined group/subarea,
// bound or unbound, or a verified friend DM) for multi-target report delivery.
type DeliveryTarget struct {
	Key          string `json:"key"`          // group:<group_id>[:<subarea_id>] | dm:<uid>
	Kind         string `json:"kind"`         // group | dm
	GroupID      string `json:"group_id"`     // populated for kind=group
	SubareaID    string `json:"subarea_id"`   // optional subarea
	UID          string `json:"uid"`          // populated for kind=dm
	Label        string `json:"label"`        // human display name
	ChannelKind  string `json:"channel_kind"` // 主群 | 子区 | 私聊
	BoundKBCount int    `json:"bound_kb_count"`
	Inherited    bool   `json:"inherited"`
}

// ReportRunDelivery records per-target delivery receipts and failure/uncertain
// isolation for a ReportRun so already-sent or uncertain targets are never resent.
type ReportRunDelivery struct {
	ID             string     `json:"id" gorm:"primaryKey"`
	TenantID       uint64     `json:"-"`
	RunID          string     `json:"run_id"`
	ScheduleID     string     `json:"schedule_id"`
	SenderChannel  string     `json:"sender_channel"`
	TargetKey      string     `json:"target_key"`
	TargetKind     string     `json:"target_kind"`
	TargetLabel    string     `json:"target_label"`
	Status         string     `json:"status"` // pending | sending | sent | failed | uncertain
	Receipt        string     `json:"receipt"`
	ErrorCode      string     `json:"error_code"`
	ErrorMessage   string     `json:"error_message"`
	IdempotencyKey string     `json:"-" gorm:"uniqueIndex"`
	AttemptCount   int        `json:"attempt_count"`
	SentAt         *time.Time `json:"sent_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// TableName returns the table that stores report run deliveries.
func (ReportRunDelivery) TableName() string { return "octo_report_run_deliveries" }

// BotDeliveryGroup is one group or subarea that the Bot can deliver reports to.
type BotDeliveryGroup struct {
	Key          string `json:"key"`
	GroupID      string `json:"group_id"`
	SubareaID    string `json:"subarea_id"`
	Kind         string `json:"kind"` // 主群 | 子区
	Label        string `json:"label"`
	BoundKBCount int    `json:"bound_kb_count"`
	Inherited    bool   `json:"inherited"`
}

// BotDMCandidate is a user the Bot can address through a direct message.
type BotDMCandidate struct {
	UID    string `json:"uid"`
	Name   string `json:"name"`
	Source string `json:"source"` // recent_dm | contact | creator
}

// BotDeliveryTargetsResponse lists the delivery targets available to a Bot: the
// groups it belongs to and the users it can message directly.
type BotDeliveryTargetsResponse struct {
	ChannelID    string             `json:"channel_id"`
	AccountID    string             `json:"account_id"`
	BotName      string             `json:"bot_name"`
	Groups       []BotDeliveryGroup `json:"groups"`
	DMCandidates []BotDMCandidate   `json:"dm_candidates"`
}

// BotFriendVerifyResult reports whether the Bot may message a user directly,
// and the reason when it may not.
type BotFriendVerifyResult struct {
	OK            bool     `json:"ok"`
	UID           string   `json:"uid"`
	Name          string   `json:"name"`
	IsCreator     bool     `json:"is_creator"`
	ReasonCode    string   `json:"reason_code,omitempty"`
	ReasonMessage string   `json:"reason_message,omitempty"`
	SuggestedBots []string `json:"suggested_bots,omitempty"`
}

// ReportRunViewV3 is the detailed view of a report run shown in the operations console.
type ReportRunViewV3 struct {
	ReportRun
	SenderChannelID string              `json:"sender_channel_id"`
	ScheduleName    string              `json:"schedule_name"`
	Template        string              `json:"template"`
	Deliveries      []ReportRunDelivery `json:"deliveries"`
}

func hydrateScheduleTargets(s *ReportSchedule) {
	if s == nil {
		return
	}
	if s.SenderChannelID == "" {
		s.SenderChannelID = s.ChannelID
	}
	if strings.TrimSpace(s.DeliveryTargetsJSON) != "" && s.DeliveryTargetsJSON != "[]" {
		var parsed []DeliveryTarget
		if json.Unmarshal([]byte(s.DeliveryTargetsJSON), &parsed) == nil {
			s.DeliveryTargets = parsed
			return
		}
	}
	s.DeliveryTargets = []DeliveryTarget{}
}

func serializeScheduleTargets(s *ReportSchedule) error {
	if s == nil {
		return nil
	}
	if s.SenderChannelID == "" {
		s.SenderChannelID = s.ChannelID
	}
	if s.ChannelID == "" {
		s.ChannelID = s.SenderChannelID
	}
	if len(s.DeliveryTargets) == 0 {
		if strings.TrimSpace(s.DeliveryTargetsJSON) == "" {
			s.DeliveryTargetsJSON = "[]"
		}
		return nil
	}
	if len(s.DeliveryTargets) > 30 {
		return ErrInvalid
	}
	seen := map[string]bool{}
	clean := make([]DeliveryTarget, 0, len(s.DeliveryTargets))
	for _, t := range s.DeliveryTargets {
		if t.Kind != "group" && t.Kind != "dm" {
			return ErrInvalid
		}
		if t.Kind == "group" && !validText(t.GroupID, 128) {
			return ErrInvalid
		}
		if t.Kind == "dm" && !validText(t.UID, 128) {
			return ErrInvalid
		}
		if t.Key == "" {
			if t.Kind == "dm" {
				t.Key = "dm:" + t.UID
			} else if t.SubareaID != "" {
				t.Key = "group:" + t.GroupID + ":" + t.SubareaID
			} else {
				t.Key = "group:" + t.GroupID
			}
		}
		if seen[t.Key] {
			continue
		}
		seen[t.Key] = true
		clean = append(clean, t)
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	s.DeliveryTargets = clean
	s.DeliveryTargetsJSON = string(raw)
	return nil
}

// BotDeliveryTargets returns all groups/subareas joined by the selected Octo
// Bot (including unbound management groups) plus system-known DM candidates.
func (h *Handler) BotDeliveryTargets(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	channelID := c.Param("channelId")
	if !validText(channelID, 128) {
		respond(c, nil, ErrInvalid)
		return
	}
	var out *BotDeliveryTargetsResponse
	if h.service.BotDeliveryTargets != nil {
		out, err = h.service.BotDeliveryTargets(ctx, p.TenantID, channelID)
	} else {
		out, err = h.service.fallbackBotDeliveryTargets(ctx, p.TenantID, channelID)
	}
	if err == nil && out != nil {
		out.DMCandidates, err = h.service.collectDMCandidates(ctx, p.TenantID, channelID, out.DMCandidates)
	}
	respond(c, out, err)
}

// VerifyBotFriend checks live via Octo CheckDMFriend whether the given UID is
// a friend (or creator) of the selected Bot, and suggests another Bot if found.
func (h *Handler) VerifyBotFriend(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	channelID := c.Param("channelId")
	var in struct {
		UID string `json:"uid"`
	}
	if !validText(channelID, 128) || c.ShouldBindJSON(&in) != nil || !validText(in.UID, 128) {
		respond(c, nil, ErrInvalid)
		return
	}
	if h.service.BotVerifyFriend == nil {
		respond(c, &BotFriendVerifyResult{
			OK:            false,
			UID:           strings.TrimSpace(in.UID),
			ReasonCode:    "adapter_unavailable",
			ReasonMessage: "当前未连接实时 Octo 适配器，无法校验好友关系",
		}, nil)
		return
	}
	res, err := h.service.BotVerifyFriend(ctx, p.TenantID, channelID, strings.TrimSpace(in.UID))
	respond(c, res, err)
}

func (s *Service) fallbackBotDeliveryTargets(
	ctx context.Context,
	tenant uint64,
	channelID string,
) (*BotDeliveryTargetsResponse, error) {
	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	var ch struct {
		ID, Name, Credentials string
	}
	if err := quiet.Table("im_channels").Select("id, name, credentials").
		Where("tenant_id = ? AND id = ? AND platform = 'octo' AND deleted_at IS NULL", tenant, channelID).
		Take(&ch).Error; err != nil {
		return nil, err
	}
	// This read bypasses the read-side decryption, so the stored value is
	// ciphertext when the deployment encrypts channel credentials. Reuse the
	// one reader that handles both forms.
	accountID := octoChannelAccountID(ch.Credentials)

	if accountID == "" {
		return nil, ErrDenied
	}
	// Count only live read bindings in the same workspace. A child may inherit
	// its own group's reads, never its management grants or another bot's scopes.
	var scopes []struct {
		octointegration.Scope
		KBCount int
	}
	if err := quiet.Table("octo_scopes AS sc").
		Select("sc.id, sc.group_id, sc.subarea_id, sc.display_name, sc.inherit_parent, COUNT(DISTINCT kb.id) AS kb_count").
		Joins("LEFT JOIN octo_scopes AS parent ON sc.inherit_parent AND sc.subarea_id <> '' AND parent.tenant_id = sc.tenant_id AND parent.account_id = sc.account_id AND parent.group_id = sc.group_id AND parent.subarea_id = ''").
		Joins("LEFT JOIN octo_scope_bindings AS b ON b.tenant_id = sc.tenant_id AND (b.scope_id = sc.id OR b.scope_id = parent.id)").
		Joins("LEFT JOIN knowledge_bases AS kb ON kb.id = b.knowledge_base_id AND kb.tenant_id = sc.tenant_id AND kb.deleted_at IS NULL").
		Where("sc.tenant_id = ? AND sc.account_id = ?", tenant, accountID).
		Group("sc.id, sc.group_id, sc.subarea_id, sc.display_name, sc.inherit_parent").
		Order("sc.group_id, sc.subarea_id").Scan(&scopes).Error; err != nil {
		return nil, err
	}
	groups := make([]BotDeliveryGroup, 0, len(scopes))
	for _, sc := range scopes {
		kind := "主群"
		key := "group:" + sc.GroupID
		if sc.SubareaID != "" {
			kind = "子区"
			key += ":" + sc.SubareaID
		}
		groups = append(groups, BotDeliveryGroup{
			Key:          key,
			GroupID:      sc.GroupID,
			SubareaID:    sc.SubareaID,
			Kind:         kind,
			Label:        sc.DisplayName,
			BoundKBCount: sc.KBCount,
			Inherited:    sc.InheritParent && sc.SubareaID != "",
		})
	}
	return &BotDeliveryTargetsResponse{
		ChannelID:    ch.ID,
		AccountID:    accountID,
		BotName:      ch.Name,
		Groups:       groups,
		DMCandidates: []BotDMCandidate{},
	}, nil
}

func (s *Service) collectDMCandidates(
	ctx context.Context,
	tenant uint64,
	channelID string,
	existing []BotDMCandidate,
) ([]BotDMCandidate, error) {
	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	seen := map[string]bool{}
	out := make([]BotDMCandidate, 0, len(existing)+12)
	for _, c := range existing {
		if c.UID != "" && !seen[c.UID] {
			seen[c.UID] = true
			out = append(out, c)
		}
	}
	// 1. Recent private DM senders seen by this Bot channel (capped at 15 so contacts are never starved)
	var inbox []struct{ Input string }
	recentAdded := 0
	if err := quiet.Table("octo_message_inbox").Select("input").
		Where("tenant_id = ? AND channel_id = ?", tenant, channelID).
		Order("created_at DESC").Limit(120).Find(&inbox).Error; err != nil {
		return nil, err
	}
	for _, row := range inbox {
		var in struct {
			UserID, UserName, ChatType string
		}
		if json.Unmarshal([]byte(row.Input), &in) == nil && in.ChatType == "direct" && in.UserID != "" &&
			!seen[in.UserID] {
			seen[in.UserID] = true
			out = append(out, BotDMCandidate{
				UID:    in.UserID,
				Name:   firstNonEmpty(in.UserName, in.UserID),
				Source: "recent_dm",
			})
			recentAdded++
			if recentAdded >= 15 {
				break
			}
		}
	}
	// 2. Configured KB contacts in this tenant
	var contacts []Contact
	if err := quiet.Where("tenant_id = ?", tenant).Order("is_default DESC, name").Limit(50).Find(&contacts).Error; err != nil {
		return nil, err
	}
	for _, c := range contacts {
		if c.UID != "" {
			if seen[c.UID] {
				// Upgrade existing raw-UID name with configured contact name when available.
				for i := range out {
					if out[i].UID == c.UID && (out[i].Name == "" || out[i].Name == out[i].UID) &&
						strings.TrimSpace(c.Name) != "" {
						out[i].Name = strings.TrimSpace(c.Name)
					}
				}
				continue
			}
			seen[c.UID] = true
			out = append(out, BotDMCandidate{
				UID:    c.UID,
				Name:   firstNonEmpty(c.Name, c.UID),
				Source: "contact",
			})
			if len(out) >= 40 {
				break
			}
		}
	}
	// 3. Batch-resolve Octo nicknames for any candidate whose Name is still empty or raw UID
	missing := make([]string, 0, len(out))
	for _, c := range out {
		if c.UID != "" && (strings.TrimSpace(c.Name) == "" || c.Name == c.UID) {
			missing = append(missing, c.UID)
		}
	}
	if len(missing) > 0 {
		resolved := s.resolveOctoNicknames(ctx, tenant, channelID, missing)
		for i := range out {
			if nick := resolved[out[i].UID]; nick != "" &&
				(strings.TrimSpace(out[i].Name) == "" || out[i].Name == out[i].UID) {
				out[i].Name = nick
			}
		}
	}
	return out, nil
}

// CreateAdhocReportRun queues an on-demand report snapshot with multi-target
// Octo Bot recipients for manual approval without creating a schedule.
func (h *Handler) CreateAdhocReportRun(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	var in struct {
		Title           string           `json:"title"`
		SenderChannelID string           `json:"sender_channel_id"`
		DeliveryTargets []DeliveryTarget `json:"delivery_targets"`
		Format          string           `json:"format"`
		CustomNote      string           `json:"custom_note"`
		ScopeID         string           `json:"scope_id"`
		KnowledgeBaseID string           `json:"knowledge_base_id"`
		From            *time.Time       `json:"from"`
		To              *time.Time       `json:"to"`
	}
	if c.ShouldBindJSON(&in) != nil || !validText(in.SenderChannelID, 128) || len(in.DeliveryTargets) == 0 ||
		len(in.CustomNote) > 2000 {
		respond(c, nil, ErrInvalid)
		return
	}
	tmp := ReportSchedule{SenderChannelID: in.SenderChannelID, DeliveryTargets: in.DeliveryTargets}
	if err := serializeScheduleTargets(&tmp); err != nil {
		respond(c, nil, err)
		return
	}
	now := time.Now().UTC()
	to := now
	from := now.AddDate(0, 0, -14)
	if in.From != nil {
		from = in.From.UTC()
	}
	if in.To != nil {
		to = in.To.UTC()
	}
	issueF := IssueFilter{
		ScopeID:         in.ScopeID,
		KnowledgeBaseID: in.KnowledgeBaseID,
		From:            &from,
		To:              &to,
	}
	report, err := h.service.Report(ctx, issueF)
	if err != nil {
		respond(c, nil, err)
		return
	}
	if strings.TrimSpace(in.CustomNote) != "" {
		report.Notice = strings.TrimSpace(in.CustomNote)
	}
	richMD := h.service.buildRichReportMarkdown(ctx, p, report, issueF, in.CustomNote)
	snap, _ := json.Marshal(report)
	labels := make([]string, 0, len(tmp.DeliveryTargets))
	for _, t := range tmp.DeliveryTargets {
		labels = append(labels, firstNonEmpty(t.Label, t.Key))
	}
	runID := uuid.NewString()
	run := ReportRun{
		ID:         runID,
		TenantID:   p.TenantID,
		ScheduleID: "adhoc",
		DueAt:      now,
		Status:     "pending",
		FromAt:     &from,
		ToAt:       &to,
		Target:     limitQualityText(strings.Join(labels, "、"), 240),
		Snapshot:   string(snap),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	deliveries := make([]ReportRunDelivery, 0, len(tmp.DeliveryTargets))
	for _, t := range tmp.DeliveryTargets {
		deliveries = append(deliveries, ReportRunDelivery{
			ID:             uuid.NewString(),
			TenantID:       p.TenantID,
			RunID:          runID,
			ScheduleID:     "adhoc",
			SenderChannel:  in.SenderChannelID,
			TargetKey:      t.Key,
			TargetKind:     t.Kind,
			TargetLabel:    firstNonEmpty(t.Label, t.Key),
			Status:         "pending",
			IdempotencyKey: digest("report_delivery", fmtTenant(p.TenantID), runID, t.Key, "0"),
			CreatedAt:      now,
			UpdatedAt:      now,
		})
	}
	err = h.service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&run).Error; err != nil {
			return err
		}
		for i := range deliveries {
			if err := tx.Create(&deliveries[i]).Error; err != nil {
				return err
			}
		}
		return audit(tx, p, "octo.report.adhoc_queued", runID, map[string]any{
			"sender_channel_id": in.SenderChannelID,
			"target_count":      len(deliveries),
		})
	})
	if err != nil {
		respond(c, nil, err)
		return
	}
	if richMD != "" {
		run.Summary = richMD
	} else if file, fErr := ReportFile(report, "markdown"); fErr == nil {
		run.Summary = file.Content
	}
	respond(c, ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: in.SenderChannelID,
		ScheduleName:    firstNonEmpty(strings.TrimSpace(in.Title), "按需汇总报告"),
		Template:        "quality",
		Deliveries:      deliveries,
	}, nil)
}

// ListAllReportRuns lists tenant-wide report runs (scheduled + ad-hoc) with
// per-target delivery receipts attached.
// @Summary      分页读取工作区运营报告与投递回执
// @Description  限当前工作区管理员。按 due_at 和 id 倒序。total 为筛选后的总数，attention_total 为整个工作区处于 pending、failed、uncertain 的总数。失活的投递在对账前显示为 uncertain，不可自动重发。
// @Tags         知识运营
// @Produce      json
// @Param        status query string false "按实际投递状态过滤"
// @Param        schedule_id query string false "订阅 ID，adhoc 表示按需报告"
// @Param        page query int false "页码，从 1 开始" minimum(1) maximum(100000) default(1)
// @Param        page_size query int false "未提供 limit 时采用的页大小" minimum(1) maximum(200)
// @Param        limit query int false "优先于 page_size，两者均省略时返回最多 100 条" minimum(1) maximum(200) default(100)
// @Param        offset query int false "优先于页码，省略时按页码和页大小计算" minimum(0) maximum(20000000)
// @Success      200 {object} object{success=boolean,data=[]ReportRunViewV3,total=integer,attention_total=integer,offset=integer,limit=integer} "同一读取快照中的分页结果"
// @Failure      400 {object} object{success=boolean,error=string} "分页参数无效"
// @Failure      403 {object} object{success=boolean,error=string} "需要工作区管理权限"
// @Failure      500 {object} object{success=boolean,error=string} "读取失败"
// @Security     Bearer
// @Router       /octo/business/report-runs [get]
func (h *Handler) ListAllReportRuns(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	status := c.Query("status")
	scheduleID := c.Query("schedule_id")
	limit, err := strconv.Atoi(c.DefaultQuery("limit", c.DefaultQuery("page_size", "100")))
	if err != nil || limit < 1 || limit > 200 {
		respond(c, nil, ErrInvalid)
		return
	}
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 || page > 100000 {
		respond(c, nil, ErrInvalid)
		return
	}
	offset, err := strconv.Atoi(c.DefaultQuery("offset", strconv.Itoa((page-1)*limit)))
	if err != nil || offset < 0 || offset > 20000000 {
		respond(c, nil, ErrInvalid)
		return
	}
	// Use one read snapshot and cutoff for counts, page selection and receipts.
	db := h.service.db.WithContext(ctx)
	options := &sql.TxOptions{ReadOnly: true}
	if db.Name() == "postgres" {
		options.Isolation = sql.LevelRepeatableRead
	}
	now := time.Now().UTC()
	var totals struct{ Total, Attention int64 }
	var out []ReportRunViewV3
	err = db.Transaction(func(tx *gorm.DB) error {
		stale := tx.Model(&ReportRunDelivery{}).Select("run_id").
			Where("tenant_id=? AND status='sending'", p.TenantID)
		cutoff := now.Add(-reportTaskTimeout - reportRecoveryGrace)
		if tx.Name() == "sqlite" {
			stale = stale.Where("julianday(updated_at)<julianday(?)", cutoff)
		} else {
			stale = stale.Where("updated_at < ?", cutoff)
		}
		effective := gorm.Expr("CASE WHEN id IN (?) THEN 'uncertain' ELSE status END", stale)
		runs := tx.Model(&ReportRun{}).Where("tenant_id = ?", p.TenantID)
		statuses := runs.Session(&gorm.Session{}).Select("? AS effective_status, schedule_id", effective)
		if err := tx.Table("(?) AS summary", statuses).Select(
			"COUNT(CASE WHEN (?='' OR effective_status=?) AND (?='' OR schedule_id=?) THEN 1 END) AS total, "+
				"COUNT(CASE WHEN effective_status IN ('pending','failed','uncertain') THEN 1 END) AS attention",
			status, status, scheduleID, scheduleID).Scan(&totals).Error; err != nil {
			return err
		}
		if status != "" {
			runs = runs.Where("? = ?", effective, status)
		}
		if scheduleID != "" {
			runs = runs.Where("schedule_id = ?", scheduleID)
		}
		var pageRows []ReportRun
		if err := runs.Omit("snapshot").Order("due_at DESC, id DESC").Offset(offset).Limit(limit).Find(&pageRows).Error; err != nil {
			return err
		}
		var viewErr error
		out, viewErr = reportRunViews(tx, p, pageRows, now)
		return viewErr
	}, options)
	if err != nil {
		respond(c, nil, err)
		return
	}
	c.JSON(200, gin.H{"success": true, "data": out, "total": totals.Total, "attention_total": totals.Attention, "offset": offset, "limit": limit})
}

func reportRunViews(db *gorm.DB, p Principal, runs []ReportRun, now time.Time) ([]ReportRunViewV3, error) {
	schedMap := map[string]ReportSchedule{}
	runIDs := make([]string, 0, len(runs))
	scheduleIDs := make([]string, 0, len(runs))
	for _, r := range runs {
		runIDs = append(runIDs, r.ID)
		scheduleIDs = append(scheduleIDs, r.ScheduleID)
	}
	delivByRun := map[string][]ReportRunDelivery{}
	if len(runIDs) > 0 {
		var scheds []ReportSchedule
		if err := db.Select("id,name,sender_channel_id,channel_id,template").
			Where("tenant_id = ? AND id IN ?", p.TenantID, scheduleIDs).Find(&scheds).Error; err != nil {
			return nil, err
		}
		for _, sc := range scheds {
			hydrateScheduleTargets(&sc)
			schedMap[sc.ID] = sc
		}
		var rows []ReportRunDelivery
		if err := db.
			Where("tenant_id = ? AND run_id IN ?", p.TenantID, runIDs).
			Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, d := range rows {
			delivByRun[d.RunID] = append(delivByRun[d.RunID], d)
		}
	}
	out := make([]ReportRunViewV3, 0, len(runs))
	for _, r := range runs {
		sc := schedMap[r.ScheduleID]
		name := sc.Name
		if name == "" {
			if r.ScheduleID == "adhoc" {
				name = "按需汇总报告"
			} else {
				name = "历史报告"
			}
		}
		sender := sc.SenderChannelID
		ds := delivByRun[r.ID]
		projectInterruptedReportDeliveries(&r, ds, now)
		if sender == "" && len(ds) > 0 {
			sender = ds[0].SenderChannel
		}
		if ds == nil {
			ds = []ReportRunDelivery{}
		}
		out = append(out, ReportRunViewV3{
			ReportRun:       r,
			SenderChannelID: sender,
			ScheduleName:    name,
			Template:        sc.Template,
			Deliveries:      ds,
		})
	}
	return out, nil
}

// SendReportRunV3 approves and delivers a pending ad-hoc or multi-target run
// target-by-target, isolating sent / failed / uncertain outcomes per target.
func (h *Handler) SendReportRunV3(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	runID := c.Param("run")
	out, err := h.service.deliverMultiTargetRun(ctx, p, runID, "")
	respond(c, out, err)
}

// RetryReportDelivery strictly retries ONE failed target delivery in a run,
// refusing to resend already-sent or uncertain deliveries.
func (h *Handler) RetryReportDelivery(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	out, err := h.service.deliverMultiTargetRun(ctx, p, c.Param("run"), c.Param("deliveryId"))
	respond(c, out, err)
}

func (s *Service) deliverMultiTargetRun(
	ctx context.Context,
	p Principal,
	runID, onlyDeliveryID string,
) (*ReportRunViewV3, error) {
	var run ReportRun
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, runID).Take(&run).Error; err != nil {
		return nil, err
	}
	var deliveries []ReportRunDelivery
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND run_id = ?", p.TenantID, runID).
		Order("created_at ASC, id ASC").Find(&deliveries).Error; err != nil {
		return nil, err
	}
	if len(deliveries) == 0 {
		return nil, ErrConflict
	}
	var report Report
	if run.Snapshot == "" || json.Unmarshal([]byte(run.Snapshot), &report) != nil {
		return nil, ErrConflict
	}
	if s.MultiTargetDelivery == nil {
		return nil, ReportAccessError("channel")
	}

	foundTarget := onlyDeliveryID == ""
	latest := deliveries
	for i := range deliveries {
		d := &deliveries[i]
		if onlyDeliveryID != "" {
			if d.ID != onlyDeliveryID {
				continue
			}
			foundTarget = true
			if d.Status != "failed" {
				// Never resend already-sent or uncertain deliveries!
				return nil, ErrConflict
			}
		} else if d.Status != "pending" {
			continue
		}

		previous := d.Status
		d.Status, d.AttemptCount = "sending", d.AttemptCount+1
		d.Receipt, d.ErrorCode, d.ErrorMessage, d.SentAt = "", "", "", nil
		// Start the send deadline before claiming. Recovery waits an additional
		// grace period to cover both detached receipt writes.
		sendCtx, stopSend := context.WithTimeout(ctx, reportTaskTimeout)
		if _, err := s.saveReportDelivery(sendCtx, p, &run, *d, previous, d.AttemptCount-1, nil); err != nil {
			stopSend()
			return nil, err
		}
		runKey := digest("multi_report", fmtTenant(p.TenantID), run.ID, d.TargetKey, strconv.Itoa(d.AttemptCount))
		receipt, sendErr := s.MultiTargetDelivery(sendCtx, p.TenantID, d.SenderChannel, deliveryTargetFromRow(*d), runKey, &report, nil)
		stopSend()
		now := time.Now().UTC()
		switch code := reportErrorCode(sendErr); {
		case sendErr == nil && strings.TrimSpace(receipt) != "":
			d.Status, d.Receipt, d.SentAt = "sent", receipt, &now
		case receipt == "" && code != "" && code != "delivery_unconfirmed":
			d.Status, d.ErrorCode, d.ErrorMessage = "failed", code, "投递失败，请核对渠道和目标权限"
		default:
			d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", unconfirmedReportMessage
		}
		// Even after client cancellation, a platform receipt must be recorded.
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		rows, err := s.saveReportDelivery(write, p, &run, *d, "sending", d.AttemptCount, nil)
		cancel()
		if err != nil {
			// If the commit outcome is unknown, never overwrite a recorded result.
			// If storage stays down, the durable sending claim still blocks retries.
			d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", unconfirmedReportMessage
			d.Receipt, d.SentAt = "", nil
			recovery, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_, recoveryErr := s.saveReportDelivery(recovery, p, &run, *d, "sending", d.AttemptCount, nil)
			stop()
			return nil, errors.Join(err, recoveryErr)
		}
		latest = rows
	}
	if !foundTarget {
		return nil, gorm.ErrRecordNotFound
	}

	if file, fErr := ReportFile(&report, "markdown"); fErr == nil {
		run.Summary = file.Content
	}
	return &ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: deliveries[0].SenderChannel,
		ScheduleName:    "多目标报告发送",
		Deliveries:      latest,
	}, nil
}

func deliveryTargetFromRow(d ReportRunDelivery) DeliveryTarget {
	t := DeliveryTarget{
		Key:   d.TargetKey,
		Kind:  d.TargetKind,
		Label: d.TargetLabel,
	}
	if d.TargetKind == "dm" {
		t.UID = strings.TrimPrefix(d.TargetKey, "dm:")
		t.ChannelKind = "私聊"
		return t
	}
	rest := strings.TrimPrefix(d.TargetKey, "group:")
	if g, sub, ok := strings.Cut(rest, ":"); ok {
		t.GroupID, t.SubareaID, t.ChannelKind = g, sub, "子区"
	} else {
		t.GroupID, t.ChannelKind = rest, "主群"
	}
	return t
}

const unconfirmedReportMessage = "平台送达未获确认，严禁自动重发，请先核对原会话"

// Serialize each short state transition on the parent, never the external send.
// The attempt fence also protects against failed → sending → failed races.
func (s *Service) saveReportDelivery(
	ctx context.Context, p Principal, run *ReportRun, d ReportRunDelivery, previous string, attempt int, staleAt *time.Time,
) ([]ReportRunDelivery, error) {
	var rows []ReportRunDelivery
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
			Where("tenant_id = ? AND id = ?", p.TenantID, run.ID).Take(&ReportRun{}).Error; err != nil {
			return err
		}
		now := time.Now().UTC()
		match := tx.Model(&ReportRunDelivery{}).
			Where("tenant_id = ? AND run_id = ? AND id = ? AND status = ? AND attempt_count = ?",
				p.TenantID, run.ID, d.ID, previous, attempt)
		if staleAt != nil {
			match = match.Where("updated_at = ?", *staleAt)
		}
		update := match.Updates(map[string]any{
			"status": d.Status, "receipt": d.Receipt, "error_code": d.ErrorCode,
			"error_message": d.ErrorMessage, "attempt_count": d.AttemptCount,
			"sent_at": d.SentAt, "updated_at": now,
		})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return ErrConflict
		}
		if err := tx.Where("tenant_id = ? AND run_id = ?", p.TenantID, run.ID).
			Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
			return err
		}
		run.Status, run.UpdatedAt = reportDeliveryStatus(rows), now
		parent := tx.Model(&ReportRun{}).Where("tenant_id = ? AND id = ?", p.TenantID, run.ID).
			Updates(map[string]any{"status": run.Status, "updated_at": now})
		if parent.Error != nil {
			return parent.Error
		}
		if parent.RowsAffected != 1 {
			return ErrConflict
		}
		details := map[string]string{"delivery_id": d.ID, "status": d.Status, "attempt": strconv.Itoa(d.AttemptCount)}
		switch {
		case staleAt != nil:
			return audit(tx, p, "octo.report.delivery_interrupted", run.ID, details)
		case previous == "uncertain":
			details["resolution"] = d.Status
			return audit(tx, p, "octo.report.delivery_resolved", run.ID, details)
		case d.Status == "sending":
			return audit(tx, p, "octo.report.delivery_claimed", run.ID, details)
		default:
			return audit(tx, p, "octo.report.multi_target_delivered", run.ID, details)
		}
	})
	return rows, err
}

// A read must not mutate the ledger. Surface an expired claim for manual
// reconciliation even when no scheduler is running. The write path rechecks it.
func projectInterruptedReportDeliveries(run *ReportRun, rows []ReportRunDelivery, now time.Time) {
	cutoff := now.Add(-reportTaskTimeout - reportRecoveryGrace)
	for i := range rows {
		d := &rows[i]
		if d.Status == "sending" && d.UpdatedAt.Before(cutoff) {
			d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", unconfirmedReportMessage
			run.Status = "uncertain"
		}
	}
}

// A process can disappear after the durable claim or lose both receipt writes.
// A refreshed claim, a late receipt and another recovery worker all fence this
// transition. Only a separate operator confirmation can unblock a retry.
func (s *Service) recoverReportDelivery(
	ctx context.Context, p Principal, run *ReportRun, d ReportRunDelivery, cutoff time.Time,
) ([]ReportRunDelivery, error) {
	if d.Status != "sending" || !d.UpdatedAt.Before(cutoff) || d.TenantID != p.TenantID || d.RunID != run.ID {
		return nil, ErrConflict
	}
	d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", unconfirmedReportMessage
	return s.saveReportDelivery(ctx, p, run, d, "sending", d.AttemptCount, &d.UpdatedAt)
}

func (s *Service) recoverInterruptedReportDeliveries(ctx context.Context, cutoff time.Time) error {
	var stale []ReportRunDelivery
	if err := s.db.WithContext(ctx).Where("status = ? AND updated_at < ?", "sending", cutoff).
		Order("updated_at ASC, id ASC").Limit(100).Find(&stale).Error; err != nil {
		return err
	}
	for _, d := range stale {
		p := Principal{TenantID: d.TenantID, UserID: "system"}
		run := ReportRun{TenantID: d.TenantID, ID: d.RunID}
		if _, err := s.recoverReportDelivery(ctx, p, &run, d, cutoff); err != nil &&
			!errors.Is(err, ErrConflict) && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	return nil
}

func reportDeliveryStatus(rows []ReportRunDelivery) string {
	status := "sent"
	for _, d := range rows {
		switch d.Status {
		case "uncertain":
			return "uncertain"
		case "failed":
			status = "failed"
		case "pending", "sending":
			if status == "sent" {
				status = "pending"
			}
		}
	}
	return status
}
