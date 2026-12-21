package octobusiness

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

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
	case errors.Is(err, errRetestUnavailable), errors.Is(err, errReplySource), errors.Is(err, errRemediationChanged):
		status, message = http.StatusConflict, err.Error()
	case errors.Is(err, errRetestIncomplete):
		status, message = http.StatusBadGateway, err.Error()
	case errors.Is(err, errQualityAnalysis):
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
	if !contains([]string{"", "active", "open", "done", "mine", "archive", "trash", "all"}, f.Visibility) ||
		!contains([]string{"", "group", "subarea", "dm"}, f.SourceType) ||
		!contains([]string{"", "unassigned", "blocked", "verify", "reply", "ready", "done"}, f.Hint) ||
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
	if err == nil && evidence != nil && len(evidence.referenced) > 0 {
		// Excerpts are resolved at read time against the current channel and library.
		if _, scopeErr := h.service.retestAgent(ctx, row); scopeErr == nil {
			for _, src := range evidence.referenced {
				var item qualityExcerpt
				item, err = h.service.qualitySource(ctx, row.TenantID, src)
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

func (h *Handler) Contacts(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	rows, err := h.service.Contacts(ctx, c.Query("knowledge_base_id"))
	respond(c, rows, err)
}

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

func (h *Handler) DeleteContact(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	err = h.service.DeleteContact(ctx, c.Param("id"))
	respond(c, gin.H{"deleted": err == nil}, err)
}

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

func (h *Handler) ReportSchedules(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	rows, err := h.service.ListReportSchedules(ctx)
	respond(c, rows, err)
}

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

func (h *Handler) DeleteReportSchedule(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	err = h.service.DeleteReportSchedule(ctx, c.Param("id"))
	respond(c, gin.H{"deleted": err == nil}, err)
}
