package octobusiness

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type workbenchAlerts struct {
	InterruptedCount    int               `json:"interrupted_count"`
	FailedAIReviews     int               `json:"failed_ai_reviews"`
	UncertainDeliveries int               `json:"uncertain_deliveries"`
	PartialSyncKBs      []kbHealthSummary `json:"partial_sync_kbs"`
}

type workbenchKPIs struct {
	AIProcessCount       int     `json:"ai_process_count"`
	AIConvertedCount     int     `json:"ai_converted_count"`
	OpenIssues           int     `json:"open_issues"`
	RepliedIssues        int     `json:"replied_issues"`
	InterruptedCount     int     `json:"interrupted_count"`
	FailedAIReviews      int     `json:"failed_ai_reviews"`
	InterruptedRate      float64 `json:"interrupted_rate"`
	KBCount              int     `json:"kb_count"`
	WikiPages            int     `json:"wiki_pages"`
	PPTXCount            int     `json:"pptx_count"`
	XLSXCount            int     `json:"xlsx_count"`
	TotalQuestions       int     `json:"total_questions"`
	PrevQuestions        int     `json:"prev_questions"`
	QuestionDeltaPct     float64 `json:"question_delta_pct"`
	UniqueUsers          int     `json:"unique_users"`
	AnalyzedCount        int     `json:"analyzed_count"`
	AttentionCount       int     `json:"attention_count"`
	RepeatedCount        int     `json:"repeated_count"`
	UnreadableCount      int     `json:"unreadable_count"`
	WindowOpenedIssues   int     `json:"window_opened_issues"`
	WindowResolvedIssues int     `json:"window_resolved_issues"`
	ActiveBacklogIssues  int     `json:"active_backlog_issues"`
	MineIssues           int     `json:"mine_issues"`
	RetestTotal          int     `json:"retest_total"`
	RetestVerified       int     `json:"retest_verified"`
	RetestPending        int     `json:"retest_pending"`
	UnsentReplyIssues    int     `json:"unsent_reply_issues"`
}

type workbenchDayBucket struct {
	Label     string `json:"label"`
	Count     int    `json:"count"`
	Attention int    `json:"attention"`
	PrevCount int    `json:"prev_count"`
}

type workbenchActionItem struct {
	Kind          string `json:"kind"` // qa | issue | report
	Priority      int    `json:"priority"`
	ID            string `json:"id"`
	Title         string `json:"title"`
	Badge         string `json:"badge"`
	BadgeTone     string `json:"badge_tone"` // err | warn | brand | ok
	SourceType    string `json:"source_type"`
	Place         string `json:"place"`
	ScopeID       string `json:"scope_id"`
	ChannelID     string `json:"channel_id"`
	KBID          string `json:"knowledge_base_id"`
	KBName        string `json:"knowledge_base_name"`
	SuggestedKind string `json:"suggested_kind,omitempty"` // bug | missing | suggestion (R06)
	MetaTop       string `json:"meta_top"`
	MetaSub       string `json:"meta_sub"`
	SubText       string `json:"sub_text"`
	CTA           string `json:"cta"`
	Primary       bool   `json:"primary"`
}

type kbHealthSummary struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Docs              int    `json:"docs"`
	Ready             int    `json:"ready"`
	Disabled          int    `json:"disabled"`
	PPTX              int    `json:"pptx"`
	XLSX              int    `json:"xlsx"`
	WikiPages         int    `json:"wiki_pages"`
	ScopeCount        int    `json:"scope_count"`
	UnreadableSources int    `json:"unreadable_sources"`
	DefaultContact    string `json:"default_contact"`
	SyncStatus        string `json:"sync_status"` // ok | partial | failed | none
	PartialRuns14d    int    `json:"partial_runs_14d"`
	LastSyncAt        string `json:"last_sync_at"`
	Schedule          string `json:"schedule"`
	SyncNote          string `json:"sync_note"`
}

type workbenchHotQuestion struct {
	ID         string `json:"id"`
	Question   string `json:"question"`
	KBName     string `json:"knowledge_base_name"`
	SourceType string `json:"source_type"`
	Count      int    `json:"count"`
	Users      int    `json:"users"`
	Gaps       int    `json:"gaps"`
}

type workbenchSummary struct {
	Since        time.Time              `json:"since"`
	Until        time.Time              `json:"until"`
	SampleSize   int                    `json:"sample_size"`
	Truncated    bool                   `json:"truncated"`
	Alerts       workbenchAlerts        `json:"alerts"`
	KPIs         workbenchKPIs          `json:"kpis"`
	IssueBuckets map[string]int         `json:"issue_buckets"`
	Days         []workbenchDayBucket   `json:"days"`
	ActionStream []workbenchActionItem  `json:"action_stream"`
	KBHealth     []kbHealthSummary      `json:"kb_health"`
	HotQuestions []workbenchHotQuestion `json:"hot_questions"`
	Topics       []qualityBucket        `json:"topics"`
	Similar      []qualityPair          `json:"similar"`
	PendingQA    int                    `json:"pending_qa"`
	OpenIssues   int                    `json:"open_issues"`
}

// WorkbenchSummary aggregates multi-signal alerts, equal-window KPIs, daily
// trend, closed-loop buckets, unified action stream, KB sync/Wiki health
// matrix, and top asks/topics/similar candidates across all matching records.
func (h *Handler) WorkbenchSummary(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	filter := qualityFilterV3{
		qualityFilter: qualityFilter{
			LibraryID: c.Query("knowledge_base_id"),
			Keyword:   c.Query("keyword"),
		},
		SourceType: c.Query("source_type"),
		ChannelID:  c.Query("channel_id"),
		IncludeDM:  true,
	}
	for key, dst := range map[string]*time.Time{"from": &filter.From, "to": &filter.To} {
		if raw := c.Query(key); raw != "" {
			if *dst, err = time.Parse(time.RFC3339, raw); err != nil {
				respond(c, nil, ErrInvalid)
				return
			}
		}
	}
	out, err := h.service.workbenchSummary(ctx, c.Query("scope_id"), filter)
	respond(c, out, err)
}

func (s *Service) workbenchSummary(
	ctx context.Context, scopeID string, f qualityFilterV3,
) (*workbenchSummary, error) {
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	if f.To.IsZero() {
		f.To = time.Now().UTC()
	}
	if f.From.IsZero() {
		f.From = f.To.AddDate(0, 0, -14)
	}
	f.Outcome = "all"

	allRows, libraries, truncated, fromAt, toAt, err := s.loadQualityRowsV3(ctx, scopeID, f)
	if err != nil {
		return nil, err
	}
	f.From, f.To = fromAt, toAt

	// Apply keyword filter consistently on full row set (not truncated to 100!).
	keyword := strings.ToLower(strings.TrimSpace(f.Keyword))
	rows := allRows
	if keyword != "" {
		rows = make([]qualityRow, 0, len(allRows))
		for _, r := range allRows {
			if strings.Contains(
				strings.ToLower(r.Question+"\n"+r.Answer+"\n"+r.ScopeName+"\n"+r.AskerName+"\n"+r.userID),
				keyword,
			) {
				rows = append(rows, r)
			}
		}
	}
	qStats := qualityStats(rows)

	// Equal-length previous window for fair period-over-period trend & delta.
	span := f.To.Sub(f.From)
	prevFilter := f
	prevFilter.From = f.From.Add(-span)
	prevFilter.To = f.From
	prevRows, _, prevTruncated, _, _, err := s.loadQualityRowsV3(ctx, scopeID, prevFilter)
	if err != nil {
		return nil, err
	}
	truncated = truncated || prevTruncated
	if keyword != "" && len(prevRows) > 0 {
		matched := make([]qualityRow, 0, len(prevRows))
		for _, r := range prevRows {
			if strings.Contains(
				strings.ToLower(r.Question+"\n"+r.Answer+"\n"+r.ScopeName+"\n"+r.AskerName+"\n"+r.userID),
				keyword,
			) {
				matched = append(matched, r)
			}
		}
		prevRows = matched
	}

	// Load active + window issues (enriched with remediation/retest/reply hints).
	issueFilter := IssueFilter{
		ScopeID:         scopeID,
		KnowledgeBaseID: f.LibraryID,
		Keyword:         f.Keyword,
		SourceType:      f.SourceType,
		ChannelID:       f.ChannelID,
		Visibility:      "active",
		Page:            1,
		PageSize:        200,
	}
	issueQuery := s.issueQuery(ctx, p, issueFilter).Select("id,knowledge_base_id,channel_id,scope_id,scope_name,is_direct,subarea_id,title,status,kind,message_id,owner_uid,archive_state,created_at,updated_at")

	kbNames := map[string]string{}
	for _, lib := range libraries {
		kbNames[lib.ID] = lib.Name
	}
	unreadableByKB := map[string]int{}
	for _, r := range rows {
		if r.UnavailableSources > 0 {
			for _, lib := range r.libraries {
				unreadableByKB[lib]++
			}
		}
	}
	kbHealth, err := s.collectKBHealth(ctx, p.TenantID, f.LibraryID, unreadableByKB)
	if err != nil {
		return nil, err
	}
	for _, kb := range kbHealth {
		kbNames[kb.ID] = kb.Name
	}

	scopeNames, err := s.scopeDisplayMap(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)

	summary := &workbenchSummary{
		Since:      f.From,
		Until:      f.To,
		SampleSize: qStats.Questions,
		Truncated:  truncated,
		Alerts: workbenchAlerts{
			PartialSyncKBs: []kbHealthSummary{},
		},
		IssueBuckets: map[string]int{
			"unassigned": 0,
			"blocked":    0,
			"verify":     0,
			"reply":      0,
			"ready":      0,
		},
		Days:         buildWorkbenchDays(f.From, f.To, rows, prevRows, shanghai),
		ActionStream: []workbenchActionItem{},
		KBHealth:     kbHealth,
		HotQuestions: []workbenchHotQuestion{},
		Topics:       qStats.Topics,
		Similar:      qStats.Similar,
	}
	if summary.Topics == nil {
		summary.Topics = []qualityBucket{}
	}
	if summary.Similar == nil {
		summary.Similar = []qualityPair{}
	}

	for _, kb := range kbHealth {
		summary.KPIs.KBCount++
		summary.KPIs.WikiPages += kb.WikiPages
		summary.KPIs.PPTXCount += kb.PPTX
		summary.KPIs.XLSXCount += kb.XLSX
		if kb.SyncStatus == "partial" || kb.SyncStatus == "failed" {
			summary.Alerts.PartialSyncKBs = append(summary.Alerts.PartialSyncKBs, kb)
		}
	}

	var totalTurns, pendingQA, aiProc, aiConv, interrupted, failedAI, analyzed, repeated, unreadable int
	for _, row := range rows {
		if isQualityDeleted(row) || isQualityTrashed(row) || isQualityArchived(row) {
			continue
		}
		totalTurns++
		if row.Review != nil && row.Review.State == "done" {
			analyzed++
		}
		if isQualityLinked(row) {
			aiConv++
		}
		// Only active (un-triaged) rows count toward actionable alerts, backlog KPIs,
		// and the priority action stream; dismissed / seen / watched / linked / archived /
		// trashed rows never leak back into pending counters or alerts.
		if !isQualityActive(row) {
			continue
		}
		if row.Review != nil && row.Review.State == "failed" {
			failedAI++
		}
		if row.Interrupted || row.Outcome == "failed" {
			interrupted++
		}
		if row.Outcome == "suspected_gap" && row.Repeats >= 2 {
			repeated++
		}
		if row.UnavailableSources > 0 || row.Outcome == "retrieval_warning" {
			unreadable++
		}
		if qualityMatches(row, "attention") {
			pendingQA++
		}
		if row.Interrupted || row.Outcome == "failed" || row.Outcome == "retrieval_warning" ||
			(row.Review != nil && row.Review.Suggestion == "process") {
			aiProc++
			badge, tone, prio := "AI·建议处理", "warn", 2
			// R06: technical/parse/retrieval failures must default to "bug", never "missing".
			suggestedKind := row.suggestedIssueKind()
			if suggestedKind == "bug" {
				badge, tone, prio = "故障/不可读", "err", 1
				if row.Interrupted || row.Outcome == "failed" {
					badge = "对话中断"
				}
			}
			kbID := ""
			if row.Review != nil && row.Review.LibraryID != "" {
				kbID = row.Review.LibraryID
			} else if len(row.libraries) > 0 {
				kbID = row.libraries[0]
			}
			kbName := firstNonEmpty(kbNames[kbID], kbID)
			cta := "一键转问题"
			if suggestedKind == "bug" {
				cta = "按故障排查"
			}
			summary.ActionStream = append(summary.ActionStream, workbenchActionItem{
				Kind:          "qa",
				Priority:      prio,
				ID:            row.ID,
				Title:         limitQualityText(row.Question, 72),
				Badge:         badge,
				BadgeTone:     tone,
				SourceType:    sourceTypeLabel(row.SourceType),
				Place:         row.ScopeName,
				ScopeID:       row.ScopeID,
				ChannelID:     row.ChannelID,
				KBID:          kbID,
				KBName:        kbName,
				SuggestedKind: suggestedKind,
				MetaTop:       "AI 建议处理",
				MetaSub:       row.CreatedAt.In(shanghai).Format("01/02 15:04"),
				SubText:       joinNonEmpty(" · ", sourceTypeLabel(row.SourceType), row.ScopeName, kbName),
				CTA:           cta,
				Primary:       true,
			})
		}
	}

	repliedCount, windowOpened, windowResolved, mineCount := 0, 0, 0, 0
	retestTotal, retestVerified, retestPending, unsentReply, uncertainDeliv := 0, 0, 0, 0, 0
	for offset := 0; ; offset += issueFilter.PageSize {
		var batch []Issue
		if err := issueQuery.Session(&gorm.Session{}).Order("created_at DESC, id").Offset(offset).Limit(issueFilter.PageSize).Find(&batch).Error; err != nil {
			return nil, err
		}
		if err := s.enrichIssuesOps(ctx, p.TenantID, batch); err != nil {
			return nil, err
		}
		for _, iss := range batch {
			if iss.ArchiveState != "" {
				continue
			}
			if !iss.CreatedAt.Before(f.From) && iss.CreatedAt.Before(f.To) {
				windowOpened++
			}
			if iss.Status == "resolved" && !iss.UpdatedAt.Before(f.From) && iss.UpdatedAt.Before(f.To) {
				windowResolved++
			}
			retestTotal += iss.RetestTotal
			retestVerified += iss.RetestVerified
			retestPending += iss.RetestPending
			uncertainDeliv += iss.ReplyUncertain

			if iss.Status == "resolved" || iss.Status == "closed" {
				continue
			}
			summary.OpenIssues++
			if iss.CoordinatorUID == p.UserID {
				mineCount++
			}
			if iss.ReplySent > 0 {
				repliedCount++
			}
			if _, ok := summary.IssueBuckets[iss.DerivedHint]; ok {
				summary.IssueBuckets[iss.DerivedHint]++
			}
			if iss.DerivedHint == "reply" {
				unsentReply++
			}
			stType := "主群"
			if iss.IsDirect {
				stType = "私聊"
			} else if iss.SubareaID != "" {
				stType = "子区"
			}
			place := firstNonEmpty(iss.ScopeName, scopeNames[iss.ScopeID])
			kbName := firstNonEmpty(kbNames[iss.KnowledgeBaseID], iss.KnowledgeBaseID)
			metaTop, cta, prio := firstNonEmpty(iss.DerivedHintLabel, "待处理"), "进入处理", 3
			badgeTone := "brand"
			switch iss.DerivedHint {
			case "blocked":
				prio, badgeTone, cta = 1, "err", "排查阻塞"
			case "reply":
				prio, badgeTone, cta = 1, "err", "去原渠道回告"
			case "verify":
				prio, badgeTone, cta = 2, "brand", "复测 / 核验"
			case "ready":
				prio, badgeTone, cta = 2, "ok", "核对办结"
			}
			summary.ActionStream = append(summary.ActionStream, workbenchActionItem{
				Kind:       "issue",
				Priority:   prio,
				ID:         iss.ID,
				Title:      iss.Title,
				Badge:      firstNonEmpty(kbName, "工单"),
				BadgeTone:  badgeTone,
				SourceType: stType,
				Place:      place,
				ScopeID:    iss.ScopeID,
				ChannelID:  iss.ChannelID,
				KBID:       iss.KnowledgeBaseID,
				KBName:     kbName,
				MetaTop:    metaTop,
				MetaSub:    iss.CreatedAt.In(shanghai).Format("01/02 15:04"),
				SubText:    joinNonEmpty(" · ", stType, place, kbName),
				CTA:        cta,
				Primary:    prio <= 2,
			})
		}

		trimWorkbenchStream(summary)
		if len(batch) < issueFilter.PageSize {
			break
		}
	}
	// Count unconfirmed and expired claims even before the scheduler sweeps.
	var reportUncertain int64
	if err := s.db.WithContext(ctx).Table("octo_report_run_deliveries").
		Where("tenant_id = ? AND (status = 'uncertain' OR (status='sending' AND updated_at < ?))", p.TenantID, time.Now().UTC().Add(-reportTaskTimeout-reportRecoveryGrace)).
		Count(&reportUncertain).Error; err != nil {
		return nil, err
	}
	uncertainDeliv += int(reportUncertain)
	if reportUncertain > 0 {
		summary.ActionStream = append([]workbenchActionItem{{
			Kind:      "report",
			Priority:  1,
			ID:        "report-uncertain",
			Title:     fmt.Sprintf("有 %d 条运营报告投递处于「送达未确认」状态", reportUncertain),
			Badge:     "运营报告",
			BadgeTone: "err",
			MetaTop:   "严禁自动重发",
			MetaSub:   "请先核对原会话",
			SubText:   "核对原会话实际是否收到后再补录送达或解锁单目标重发",
			CTA:       "核对回执",
			Primary:   true,
		}}, summary.ActionStream...)
	}
	trimWorkbenchStream(summary)
	for i, g := range qStats.Groups {
		if i >= 8 {
			break
		}
		kbName := ""
		if len(g.libraries) > 0 {
			kbName = kbNames[g.libraries[0]]
		}
		st := "群聊"
		if strings.HasPrefix(g.ID, "dm:") {
			st = "私聊"
		}
		summary.HotQuestions = append(summary.HotQuestions, workbenchHotQuestion{
			ID:         g.Example,
			Question:   g.Question,
			KBName:     kbName,
			SourceType: st,
			Count:      g.Count,
			Users:      g.Users,
			Gaps:       g.Gaps,
		})
	}

	prevCount := 0
	for _, r := range prevRows {
		if !isQualityDeleted(r) && !isQualityTrashed(r) && !isQualityArchived(r) {
			prevCount++
		}
	}
	deltaPct := 0.0
	if prevCount > 0 {
		deltaPct = math.Round((float64(totalTurns-prevCount)/float64(prevCount))*1000) / 10
	}

	summary.PendingQA = pendingQA
	summary.Alerts.InterruptedCount = interrupted
	summary.Alerts.FailedAIReviews = failedAI
	summary.Alerts.UncertainDeliveries = uncertainDeliv
	summary.KPIs.AIProcessCount = aiProc
	summary.KPIs.AIConvertedCount = aiConv
	summary.KPIs.OpenIssues = summary.OpenIssues
	summary.KPIs.RepliedIssues = repliedCount
	summary.KPIs.InterruptedCount = interrupted
	summary.KPIs.FailedAIReviews = failedAI
	summary.KPIs.TotalQuestions = totalTurns
	summary.KPIs.PrevQuestions = prevCount
	summary.KPIs.QuestionDeltaPct = deltaPct
	summary.KPIs.UniqueUsers = qStats.Users
	summary.KPIs.AnalyzedCount = analyzed
	summary.KPIs.AttentionCount = pendingQA
	summary.KPIs.RepeatedCount = repeated
	summary.KPIs.UnreadableCount = unreadable
	summary.KPIs.WindowOpenedIssues = windowOpened
	summary.KPIs.WindowResolvedIssues = windowResolved
	summary.KPIs.ActiveBacklogIssues = summary.OpenIssues
	summary.KPIs.MineIssues = mineCount
	summary.KPIs.RetestTotal = retestTotal
	summary.KPIs.RetestVerified = retestVerified
	summary.KPIs.RetestPending = retestPending
	summary.KPIs.UnsentReplyIssues = unsentReply
	if totalTurns > 0 {
		summary.KPIs.InterruptedRate = math.Round(float64(interrupted)*1000/float64(totalTurns)) / 10
	}
	return summary, nil
}

func trimWorkbenchStream(summary *workbenchSummary) {
	sort.SliceStable(summary.ActionStream, func(i, j int) bool {
		return summary.ActionStream[i].Priority < summary.ActionStream[j].Priority
	})
	if len(summary.ActionStream) > 30 {
		summary.ActionStream = summary.ActionStream[:30]
	}
}

func buildWorkbenchDays(from, to time.Time, curRows, prevRows []qualityRow, loc *time.Location) []workbenchDayBucket {
	spanDays := int(math.Ceil(to.Sub(from).Hours() / 24))
	if spanDays < 1 {
		spanDays = 1
	}
	if spanDays > 31 {
		spanDays = 31
	}
	endDay := to.In(loc)
	endStart := time.Date(endDay.Year(), endDay.Month(), endDay.Day(), 0, 0, 0, 0, loc)
	startDay := endStart.AddDate(0, 0, -(spanDays - 1))

	buckets := make([]workbenchDayBucket, spanDays)
	indexByKey := map[string]int{}
	for i := 0; i < spanDays; i++ {
		d := startDay.AddDate(0, 0, i)
		key := d.Format("2006-01-02")
		indexByKey[key] = i
		buckets[i] = workbenchDayBucket{Label: d.Format("01/02")}
	}
	for _, r := range curRows {
		if isQualityDeleted(r) || isQualityTrashed(r) || isQualityArchived(r) {
			continue
		}
		key := r.CreatedAt.In(loc).Format("2006-01-02")
		if idx, ok := indexByKey[key]; ok {
			buckets[idx].Count++
			if qualityMatches(r, "attention") {
				buckets[idx].Attention++
			}
		}
	}
	span := to.Sub(from)
	for _, r := range prevRows {
		if isQualityDeleted(r) || isQualityTrashed(r) || isQualityArchived(r) {
			continue
		}
		shifted := r.CreatedAt.Add(span).In(loc).Format("2006-01-02")
		if idx, ok := indexByKey[shifted]; ok {
			buckets[idx].PrevCount++
		}
	}
	return buckets
}

func (s *Service) collectKBHealth(
	ctx context.Context,
	tenant uint64,
	filterKB string,
	unreadableByKB map[string]int,
) ([]kbHealthSummary, error) {
	db := s.db.WithContext(ctx)
	var kbs []struct{ ID, Name string }
	q := db.Table("knowledge_bases").Select("id,name").Where("tenant_id = ? AND deleted_at IS NULL", tenant)
	if filterKB != "" {
		q = q.Where("id = ?", filterKB)
	}
	if err := q.Order("name,id").Find(&kbs).Error; err != nil {
		return nil, err
	}
	if len(kbs) == 0 {
		return []kbHealthSummary{}, nil
	}
	byKB := func(table string) *gorm.DB {
		items := db.Table(table).Where("tenant_id = ?", tenant)
		if filterKB != "" {
			items = items.Where("knowledge_base_id = ?", filterKB)
		}
		return items
	}
	type docCounts struct {
		KnowledgeBaseID                    string
		Total, Ready, Disabled, PPTX, XLSX int
	}
	var docs []docCounts
	if err := byKB("knowledges").Select(`knowledge_base_id, COUNT(*) AS total,
		COUNT(CASE WHEN enable_status='disabled' THEN 1 END) AS disabled,
		COUNT(CASE WHEN enable_status<>'disabled' AND parse_status='completed' THEN 1 END) AS ready,
		COUNT(CASE WHEN LOWER(TRIM(file_type)) IN ('ppt','pptx') THEN 1 END) AS pptx,
		COUNT(CASE WHEN LOWER(TRIM(file_type)) IN ('xls','xlsx','csv') THEN 1 END) AS xlsx`).
		Where("deleted_at IS NULL").Group("knowledge_base_id").Scan(&docs).Error; err != nil {
		return nil, err
	}
	docStats := map[string]docCounts{}
	for _, d := range docs {
		docStats[d.KnowledgeBaseID] = d
	}
	type kbCount struct {
		KnowledgeBaseID string
		Cnt             int
	}
	var wikis, bindings []kbCount
	if err := byKB("wiki_pages").Select("knowledge_base_id, COUNT(*) AS cnt").
		Where("status = 'published' AND deleted_at IS NULL").Group("knowledge_base_id").Scan(&wikis).Error; err != nil {
		return nil, err
	}
	wikiCounts := map[string]int{}
	for _, w := range wikis {
		wikiCounts[w.KnowledgeBaseID] = w.Cnt
	}
	if err := byKB("octo_scope_bindings").Select("knowledge_base_id, COUNT(DISTINCT scope_id) AS cnt").
		Group("knowledge_base_id").Scan(&bindings).Error; err != nil {
		return nil, err
	}
	scopeCounts := map[string]int{}
	for _, b := range bindings {
		scopeCounts[b.KnowledgeBaseID] = b.Cnt
	}
	defaultContact := map[string]string{}
	var contacts []Contact
	if err := byKB(Contact{}.TableName()).Select("knowledge_base_id,name").Order("is_default DESC,id").Find(&contacts).Error; err != nil {
		return nil, err
	}
	for _, c := range contacts {
		if defaultContact[c.KnowledgeBaseID] == "" {
			defaultContact[c.KnowledgeBaseID] = c.Name
		}
	}
	syncStats := map[string]struct {
		status, schedule, lastAt string
		partial14d               int
	}{}
	var sources []struct {
		KnowledgeBaseID, SyncSchedule string
		LastSyncAt                    *time.Time
		Failures, Partials            int
	}
	logs := db.Table("sync_logs").Select("data_source_id,COUNT(*) AS failures,COUNT(CASE WHEN status='partial' THEN 1 END) AS partials").
		Where("tenant_id=? AND created_at >= ? AND status IN ('partial','failed')", tenant, time.Now().UTC().AddDate(0, 0, -14)).Group("data_source_id")
	if err := byKB("data_sources").Select("knowledge_base_id,sync_schedule,last_sync_at,COALESCE(l.failures,0) AS failures,COALESCE(l.partials,0) AS partials").
		Joins("LEFT JOIN (?) AS l ON l.data_source_id=data_sources.id", logs).Where("deleted_at IS NULL").
		Order("last_sync_at ASC,id").Scan(&sources).Error; err != nil {
		return nil, err
	}
	for _, src := range sources {
		st := syncStats[src.KnowledgeBaseID]
		if src.SyncSchedule != "" {
			st.schedule = src.SyncSchedule
		}
		if src.LastSyncAt != nil {
			st.lastAt = src.LastSyncAt.In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("01/02 15:04")
		}
		st.partial14d += src.Failures
		if src.Partials > 0 {
			st.status = "partial"
		} else if src.Failures > 0 && st.status != "partial" {
			st.status = "failed"
		}
		syncStats[src.KnowledgeBaseID] = st
	}

	out := make([]kbHealthSummary, 0, len(kbs))
	for _, kb := range kbs {
		if strings.HasPrefix(kb.Name, "__") {
			continue
		}
		ds := docStats[kb.ID]
		ss := syncStats[kb.ID]
		status := ss.status
		if status == "" {
			status = "ok"
		}
		note := "同步正常"
		if ss.partial14d > 0 {
			note = "近 14 天存在部分同步失败"
		}
		if ds.Disabled > 0 {
			note += "（含 disabled 文档）"
		}
		out = append(out, kbHealthSummary{
			ID:                kb.ID,
			Name:              kb.Name,
			Docs:              ds.Total,
			Ready:             ds.Ready,
			Disabled:          ds.Disabled,
			PPTX:              ds.PPTX,
			XLSX:              ds.XLSX,
			WikiPages:         wikiCounts[kb.ID],
			ScopeCount:        scopeCounts[kb.ID],
			UnreadableSources: unreadableByKB[kb.ID],
			DefaultContact:    defaultContact[kb.ID],
			SyncStatus:        status,
			PartialRuns14d:    ss.partial14d,
			LastSyncAt:        ss.lastAt,
			Schedule:          ss.schedule,
			SyncNote:          note,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Docs > out[j].Docs
	})
	return out, nil
}

func (s *Service) scopeDisplayMap(ctx context.Context, tenant uint64) (map[string]string, error) {
	out := map[string]string{}
	var scopes []octointegration.Scope
	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	if err := quiet.Select("id,display_name").Where("tenant_id = ?", tenant).Find(&scopes).Error; err != nil {
		return nil, err
	}
	for _, sc := range scopes {
		out[sc.ID] = sc.DisplayName
	}
	return out, nil
}

func sourceTypeLabel(st string) string {
	switch st {
	case "dm":
		return "私聊"
	case "subarea":
		return "子区"
	default:
		return "主群"
	}
}

func joinNonEmpty(sep string, parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, sep)
}

func parseAgentTraceSummary(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var steps []struct {
		ToolCalls []struct {
			Name string `json:"name"`
		} `json:"tool_calls"`
		Thought string `json:"thought"`
	}
	if json.Unmarshal([]byte(raw), &steps) != nil {
		return nil
	}
	out := []string{}
	for _, st := range steps {
		for _, tc := range st.ToolCalls {
			if tc.Name != "" && len(out) < 8 {
				out = append(out, tc.Name)
			}
		}
	}
	return out
}
