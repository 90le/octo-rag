package octobusiness

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/reports"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Handler exposes Octo operations to authorized workspace administrators.
type Handler struct {
	service  *Service
	sessions interfaces.SessionService
	models   interfaces.ModelService
}

// NewHandler wires the workbench to the existing question-answering service.
func NewHandler(service *Service, sessions interfaces.SessionService, models interfaces.ModelService) *Handler {
	return &Handler{service: service, sessions: sessions, models: models}
}

// ConsoleContext uses only authentication middleware state. The initial UI is
// workspace-administrator only; group maintainers use native scoped IM tools.
func ConsoleContext(c *gin.Context) (context.Context, error) {
	caller := types.CallerFromContext(c.Request.Context())
	if caller.TenantID == 0 || caller.UserID == "" || !caller.Role.HasPermission(types.TenantRoleAdmin) {
		return nil, ErrDenied
	}
	if scope, ok := types.TenantAPIKeyScopeFromContext(c.Request.Context()); ok && !scope.FullAccess {
		return nil, ErrDenied
	}
	p := Principal{TenantID: caller.TenantID, UserID: caller.UserID, UserName: caller.UserID, ChannelID: "console", Console: true, CanManageScope: true}
	return WithPrincipal(c.Request.Context(), p), nil
}

func respond(c *gin.Context, data any, err error) {
	if err == nil {
		c.JSON(http.StatusOK, gin.H{"success": true, "data": data})
		return
	}
	status := http.StatusInternalServerError
	message := "Unable to complete this knowledge operation"
	switch {
	case errors.Is(err, ErrDenied):
		status = http.StatusForbidden
		message = err.Error()
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrClarify):
		status = http.StatusBadRequest
		message = err.Error()
	case errors.Is(err, shared.ErrRetestUnavailable), errors.Is(err, shared.ErrReplySource), errors.Is(err, shared.ErrRemediationChanged):
		status, message = http.StatusConflict, err.Error()
	case errors.Is(err, shared.ErrRetestIncomplete), errors.Is(err, shared.ErrQualityAnalysis):
		status, message = http.StatusBadGateway, err.Error()
	case errors.Is(err, ErrConflict), errors.Is(err, gorm.ErrDuplicatedKey):
		status = http.StatusConflict
		message = "Operation changed; refresh before retrying"
	case errors.Is(err, gorm.ErrRecordNotFound):
		status = http.StatusNotFound
		message = "Record not found in the authorized scope"
	}
	c.JSON(status, gin.H{"success": false, "error": message})
}

func httpFilter(c *gin.Context) (IssueFilter, error) {
	f := IssueFilter{
		ScopeID: c.Query("scope_id"), KnowledgeBaseID: c.Query("knowledge_base_id"),
		Kind: c.Query("kind"), Status: c.Query("status"), Keyword: c.Query("keyword"),
		SourceType: c.Query("source_type"), ChannelID: c.Query("channel_id"), Hint: c.Query("hint"),
	}
	f.OwnerUID, f.Visibility = c.Query("owner_uid"), c.Query("visibility")
	if !shared.Contains([]string{"", "active", "open", "done", "mine", "archive", "trash", "all"}, f.Visibility) ||
		!shared.Contains([]string{"", "group", "subarea", "dm"}, f.SourceType) ||
		!shared.Contains([]string{"", "unassigned", "blocked", "verify", "reply", "ready", "done"}, f.Hint) ||
		len(f.OwnerUID) > 128 || len(f.ChannelID) > 128 {
		return f, ErrInvalid
	}
	var err error
	if f.Page, err = strconv.Atoi(c.DefaultQuery("page", "1")); err != nil {
		return f, ErrInvalid
	}
	if f.PageSize, err = strconv.Atoi(c.DefaultQuery("page_size", "30")); err != nil {
		return f, ErrInvalid
	}
	if raw := c.Query("from"); raw != "" {
		v, e := time.Parse(time.RFC3339, raw)
		if e != nil {
			return f, ErrInvalid
		}
		f.From = &v
	}
	if raw := c.Query("to"); raw != "" {
		v, e := time.Parse(time.RFC3339, raw)
		if e != nil {
			return f, ErrInvalid
		}
		f.To = &v
	}
	return f, nil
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
	filter := shared.QualityFilterV3{
		QualityFilter: shared.QualityFilter{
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

// ListIssues returns one page of issues for workspace administrators.
//
// @Summary      分页读取工作区运营问题
// @Description  限当前工作区管理员。先按当前权限和筛选条件统计、排序，再分页。page_size 超过 200 时按 200 返回。
// @Tags         知识运营
// @Produce      json
// @Param        page query int false "页码" minimum(1) maximum(100000) default(1)
// @Param        page_size query int false "页大小" minimum(1) maximum(200) default(30)
// @Param        visibility query string false "处理队列" Enums(active,open,done,mine,archive,trash,all)
// @Param        hint query string false "派生的跟进提示" Enums(unassigned,blocked,verify,reply,ready,done)
// @Param        source_type query string false "来源类型" Enums(group,subarea,dm)
// @Param        scope_id query string false "业务范围 ID"
// @Param        channel_id query string false "渠道 ID"
// @Param        knowledge_base_id query string false "知识库 ID"
// @Param        owner_uid query string false "负责人 ID"
// @Param        kind query string false "问题类别"
// @Param        status query string false "处理状态"
// @Param        keyword query string false "关键词"
// @Param        from query string false "起始时间，RFC3339"
// @Param        to query string false "结束时间，RFC3339，须晚于起始时间"
// @Success      200 {object} object{success=boolean,data=IssuePage} "问题、总数与队列计数"
// @Failure      400 {object} object{success=boolean,error=string} "筛选或分页参数无效"
// @Failure      403 {object} object{success=boolean,error=string} "需要工作区管理权限"
// @Failure      500 {object} object{success=boolean,error=string} "读取失败"
// @Security     Bearer
// @Router       /octo/business/issues [get]
func (h *Handler) ListIssues(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	f, err := httpFilter(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	rows, err := h.service.ListIssues(ctx, f)
	respond(c, rows, err)
}

// CreateConsoleIssue allows a workspace administrator to manually register an
// issue directly from the knowledge operations console.
func (h *Handler) CreateConsoleIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in shared.ConsoleIssueInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	row, err := h.service.issuesSvc.CreateConsoleIssue(ctx, in)
	respond(c, row, err)
}

// BatchIssues applies checked operations to the selected issue versions.
func (h *Handler) BatchIssues(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in shared.IssueBatchInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	result, err := h.service.issuesSvc.BatchIssues(ctx, in)
	respond(c, result, err)
}

// GetIssue executes the GetIssue operation on Handler.
func (h *Handler) GetIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	row, events, err := h.service.GetIssue(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	evidence, err := h.service.issueEvidence(ctx, row)
	if err == nil && evidence != nil && len(evidence.Referenced) > 0 {
		if _, scopeErr := h.service.issuesSvc.RetestAgent(ctx, row); scopeErr == nil {
			for _, src := range evidence.Referenced {
				var item shared.QualityExcerpt
				item, err = h.service.qualitySvc.QualitySourceExcerpt(ctx, row.TenantID, src)
				if err != nil {
					break
				}
				evidence.Materials = append(evidence.Materials, item)
			}
		}
	}
	respond(c, gin.H{"issue": row, "events": events, "evidence": evidence}, ignoreMissingEvidence(err))
}

// RetestIssue runs the original question in a separate read-only turn.
func (h *Handler) RetestIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var input struct {
		Scenario string `json:"scenario"`
		Revision int    `json:"revision"`
	}
	if c.Request.Body != nil && c.Request.ContentLength != 0 && c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	result, err := h.service.retestIssue(ctx, h.sessions, c.Param("id"), input.Scenario, input.Revision)
	respond(c, result, err)
}

// UpdateIssue executes the UpdateIssue operation on Handler.
func (h *Handler) UpdateIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var input IssueUpdate
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	row, err := h.service.UpdateIssue(ctx, c.Param("id"), input)
	respond(c, row, err)
}

// DeleteTrashedIssue permanently deletes a single issue that is already in trash.
func (h *Handler) DeleteTrashedIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	err = h.service.issuesSvc.DeleteTrashedIssue(ctx, c.Param("id"))
	respond(c, gin.H{"deleted": err == nil}, err)
}

// ClaimIssue assigns the current console administrator as the issue coordinator.
func (h *Handler) ClaimIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	p, issue, err := h.service.issuesSvc.RetestAdminIssue(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	if err := h.service.issuesSvc.ClaimIssueCoordinator(ctx, p, issue); err != nil {
		respond(c, nil, err)
		return
	}
	view, err := h.service.issuesSvc.Remediation(ctx, issue)
	respond(c, view, err)
}

// IssueRemediation returns an issue's remediation plan and saves PUT updates.
func (h *Handler) IssueRemediation(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	p, issue, err := h.service.issuesSvc.RetestAdminIssue(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	if c.Request.Method == "PUT" {
		var in shared.RemediationInput
		if c.ShouldBindJSON(&in) != nil {
			respond(c, nil, ErrInvalid)
			return
		}
		if err = h.service.issuesSvc.SaveRemediation(ctx, p, issue, in); err != nil {
			respond(c, nil, err)
			return
		}
	}
	view, err := h.service.issuesSvc.Remediation(ctx, issue)
	respond(c, view, err)
}

// SetRemediationMode toggles an issue bi-directionally between lightweight and strict.
func (h *Handler) SetRemediationMode(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	p, issue, err := h.service.issuesSvc.RetestAdminIssue(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in struct {
		Mode   string `json:"mode"`
		Reason string `json:"reason"`
	}
	if c.ShouldBindJSON(&in) != nil || !shared.Contains([]string{"lightweight", "strict"}, in.Mode) || len(in.Reason) > 1000 {
		respond(c, nil, ErrInvalid)
		return
	}
	if err = h.service.issuesSvc.SetRemediationMode(ctx, p, issue, in.Mode, strings.TrimSpace(in.Reason)); err != nil {
		respond(c, nil, err)
		return
	}
	view, err := h.service.issuesSvc.Remediation(ctx, issue)
	respond(c, view, err)
}

// IssueRetests lists previous attempts for the authorized issue.
func (h *Handler) IssueRetests(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	_, issue, err := h.service.issuesSvc.RetestAdminIssue(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	rows, err := h.service.issuesSvc.ListIssueRetests(ctx, issue)
	respond(c, rows, err)
}

// ReviewIssueRetest saves the maintainer's conclusion without changing issue status.
func (h *Handler) ReviewIssueRetest(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	p, issue, err := h.service.issuesSvc.RetestAdminIssue(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	var input shared.RetestReview
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	run, err := h.service.issuesSvc.ReviewIssueRetest(ctx, p, issue, c.Param("run"), input)
	respond(c, run, err)
}

// IssueReplies lists recorded delivery attempts for a visible issue.
func (h *Handler) IssueReplies(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	rows, err := h.service.issuesSvc.IssueReplies(ctx, c.Param("id"))
	respond(c, rows, err)
}

// PreviewIssueReply resolves the recipient and stores a short-lived unsent reply.
func (h *Handler) PreviewIssueReply(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var input struct {
		Target string `json:"target"`
		Body   string `json:"body"`
	}
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	reply, err := h.service.issuesSvc.PreviewIssueReply(ctx, c.Param("id"), input.Target, input.Body)
	respond(c, reply, err)
}

// SendIssueReply claims a prepared reply and submits it to the Octo adapter.
func (h *Handler) SendIssueReply(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	reply, err := h.service.issuesSvc.SendIssueReply(ctx, c.Param("id"), c.Param("reply"))
	respond(c, reply, err)
}

// ResolveUncertainReply lets an operator record the live-chat check outcome.
func (h *Handler) ResolveUncertainReply(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in struct {
		Resolution string `json:"resolution"`
		Note       string `json:"note"`
	}
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	reply, err := h.service.issuesSvc.ResolveUncertainReply(
		ctx,
		c.Param("id"),
		c.Param("reply"),
		in.Resolution,
		strings.TrimSpace(in.Note),
	)
	respond(c, reply, err)
}

// Contacts executes the Contacts operation on Handler.
func (h *Handler) Contacts(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	rows, err := h.service.Contacts(ctx, c.Query("knowledge_base_id"))
	respond(c, rows, err)
}

// PutContact executes the PutContact operation on Handler.
func (h *Handler) PutContact(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var input Contact
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	row, err := h.service.PutContact(ctx, input)
	respond(c, row, err)
}

// DeleteContact executes the DeleteContact operation on Handler.
func (h *Handler) DeleteContact(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	err = h.service.DeleteContact(ctx, c.Param("id"))
	respond(c, gin.H{"deleted": err == nil}, err)
}

// BotDeliveryTargets returns all groups/subareas joined by the selected Octo Bot.
func (h *Handler) BotDeliveryTargets(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := shared.CurrentPrincipal(ctx)
	h.service.ensureInit()
	out, err := h.service.reportsSvc.BotDeliveryTargets(ctx, p.TenantID, c.Param("channelId"))
	respond(c, out, err)
}

// VerifyBotFriend checks live via Octo CheckDMFriend whether UID is a friend.
func (h *Handler) VerifyBotFriend(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := shared.CurrentPrincipal(ctx)
	var in struct {
		UID string `json:"uid"`
	}
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	res, err := h.service.reportsSvc.VerifyBotFriend(ctx, p.TenantID, c.Param("channelId"), in.UID)
	respond(c, res, err)
}

// Report executes the Report operation on Handler.
func (h *Handler) Report(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	f, err := httpFilter(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	report, err := h.service.Report(ctx, f)
	respond(c, report, err)
}

// CreateAdhocReportRun queues an on-demand report snapshot with multi-target recipients.
func (h *Handler) CreateAdhocReportRun(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in reports.AdhocReportInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	out, err := h.service.reportsSvc.CreateAdhocReportRun(ctx, in)
	respond(c, out, err)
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
	h.service.ensureInit()
	out, total, attention, err := h.service.reportsSvc.ListAllReportRuns(ctx, status, scheduleID, offset, limit)
	if err != nil {
		respond(c, nil, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success":         true,
		"data":            out,
		"total":           total,
		"attention_total": attention,
		"offset":          offset,
		"limit":           limit,
	})
}

// GetReportRunV3 fetches full Markdown summary + per-target delivery receipts.
func (h *Handler) GetReportRunV3(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	out, err := h.service.reportsSvc.GetReportRunV3(ctx, c.Param("run"))
	respond(c, out, err)
}

// SendReportRunV3 approves and delivers a pending ad-hoc or multi-target run.
func (h *Handler) SendReportRunV3(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := shared.CurrentPrincipal(ctx)
	h.service.ensureInit()
	out, err := h.service.reportsSvc.DeliverMultiTargetRun(ctx, p, c.Param("run"), "")
	respond(c, out, err)
}

// RetryReportDelivery strictly retries ONE failed target delivery in a run.
func (h *Handler) RetryReportDelivery(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := shared.CurrentPrincipal(ctx)
	h.service.ensureInit()
	out, err := h.service.reportsSvc.DeliverMultiTargetRun(ctx, p, c.Param("run"), c.Param("deliveryId"))
	respond(c, out, err)
}

// ResolveUncertainReportDelivery records an operator's live-chat confirmation.
func (h *Handler) ResolveUncertainReportDelivery(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := shared.CurrentPrincipal(ctx)
	var in struct {
		Resolution string `json:"resolution"`
		Note       string `json:"note"`
	}
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	out, err := h.service.reportsSvc.ResolveUncertainReportDelivery(
		ctx,
		p,
		c.Param("run"),
		c.Param("deliveryId"),
		in.Resolution,
		strings.TrimSpace(in.Note),
	)
	respond(c, out, err)
}

// ReportSchedules executes the ReportSchedules operation on Handler.
func (h *Handler) ReportSchedules(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	rows, err := h.service.ListReportSchedules(ctx)
	respond(c, rows, err)
}

// PreviewReportSchedule checks the source, output target and time window.
func (h *Handler) PreviewReportSchedule(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var request struct {
		ReportSchedule
		shared.ReportDates
	}
	if c.ShouldBindJSON(&request) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	next, from, to, err := h.service.reportsSvc.PreviewReportSchedule(ctx, request.ReportSchedule, request.ReportDates)
	if errors.Is(err, ErrInvalid) && next.IsZero() && from.IsZero() {
		respond(c, nil, err)
		return
	}
	if err != nil && next.IsZero() {
		respond(c, nil, err)
		return
	}
	respond(c, gin.H{"next": next, "from": from, "to": to, "authorized": err == nil, "code": shared.ReportErrorCode(err)}, nil)
}

// PutReportSchedule executes the PutReportSchedule operation on Handler.
func (h *Handler) PutReportSchedule(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var input ReportSchedule
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	input.ID = c.Param("id")
	row, err := h.service.PutReportSchedule(ctx, input)
	respond(c, row, err)
}

// DeleteReportSchedule executes the DeleteReportSchedule operation on Handler.
func (h *Handler) DeleteReportSchedule(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	err = h.service.DeleteReportSchedule(ctx, c.Param("id"))
	respond(c, gin.H{"deleted": err == nil}, err)
}

// ReportHistory returns statuses and time windows of the retained runs.
func (h *Handler) ReportHistory(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	plan, err := h.service.reportsSvc.ConsolePlan(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	rows, err := h.service.reportsSvc.ReportHistory(ctx, plan)
	respond(c, rows, err)
}

// GenerateReport creates a report snapshot without sending it.
func (h *Handler) GenerateReport(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	plan, err := h.service.reportsSvc.ConsolePlan(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	var input shared.ReportDates
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	run, err := h.service.reportsSvc.GenerateConsoleReport(ctx, plan, input)
	respond(c, run, err)
}

// ReportRunDetail shows the snapshot after rechecking current authorization.
func (h *Handler) ReportRunDetail(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	plan, err := h.service.reportsSvc.ConsolePlan(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	run, _, err := h.service.reportsSvc.LoadReportRun(ctx, plan, c.Param("run"))
	respond(c, run, err)
}

// SendReportRun approves delivery of the retained snapshot to its verified destination.
func (h *Handler) SendReportRun(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	plan, err := h.service.reportsSvc.ConsolePlan(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	out, err := h.service.reportsSvc.SendReportRun(ctx, plan, c.Param("run"))
	respond(c, out, err)
}
