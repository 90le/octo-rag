package octobusiness

import (
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/quality"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/gin-gonic/gin"
)

// QualityReview reads retained group or subarea question-answer evidence.
func (h *Handler) QualityReview(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	filter := shared.QualityFilterV3{
		QualityFilter: shared.QualityFilter{
			LibraryID: c.Query("library_id"), Keyword: c.Query("keyword"), Outcome: c.Query("filter"),
			Topic: c.Query("topic"), Group: c.Query("group"),
		},
		SourceType: c.Query("source_type"),
		ChannelID:  c.Query("channel_id"),
		IncludeDM:  c.Query("include_dm") == "true" || c.Query("scope_id") == "" || c.Query("source_type") == "dm",
	}
	if filter.Page, err = strconv.Atoi(c.DefaultQuery("page", "1")); err != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	if filter.PageSize, err = strconv.Atoi(c.DefaultQuery("page_size", "20")); err != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	for key, dst := range map[string]*time.Time{"from": &filter.From, "to": &filter.To} {
		if raw := c.Query(key); raw != "" {
			if *dst, err = time.Parse(time.RFC3339, raw); err != nil {
				respond(c, nil, ErrInvalid)
				return
			}
		}
	}
	h.service.ensureInit()
	page, err := h.service.qualitySvc.QueryQualityV3(ctx, c.Query("scope_id"), filter)
	respond(c, page, err)
}

// QualityStatus returns real-time AI quality review worker status and daily quota usage.
func (h *Handler) QualityStatus(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		respond(c, nil, ErrDenied)
		return
	}
	h.service.ensureInit()
	out, err := h.service.qualitySvc.ReadQualityStatus(ctx, p.TenantID)
	respond(c, out, err)
}

// RunQualityNow immediately triggers one guarded AI review pass for the tenant.
func (h *Handler) RunQualityNow(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		respond(c, nil, ErrDenied)
		return
	}
	var in struct {
		RetryFailed bool `json:"retry_failed"`
	}
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		_ = c.ShouldBindJSON(&in)
	}
	h.service.ensureInit()
	retried := int64(0)
	if in.RetryFailed {
		retried, err = h.service.qualitySvc.RetryFailedQualityReviews(ctx, "", "")
		if err != nil {
			respond(c, nil, err)
			return
		}
	}
	started := h.service.qualitySvc.TriggerTenantQualityRunAsync(p.TenantID, h.models)
	status, err := h.service.qualitySvc.ReadQualityStatus(ctx, p.TenantID)
	if err != nil {
		respond(c, nil, err)
		return
	}
	respond(c, gin.H{"started": started, "retried": retried, "status": status}, nil)
}

// PreviewAgentTriage inspects the active unhandled QA window and produces an
// auditable, operator-reviewable Agent triage plan.
func (h *Handler) PreviewAgentTriage(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in shared.AgentTriageFilterInput
	if c.Request.Body != nil && c.Request.ContentLength != 0 && c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	out, err := h.service.previewAgentTriage(ctx, in)
	respond(c, out, err)
}

// ApplyAgentTriage executes operator-confirmed Agent triage actions atomically.
func (h *Handler) ApplyAgentTriage(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in shared.AgentTriageApplyInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	out, err := h.service.applyAgentTriage(ctx, h.models, in)
	respond(c, out, err)
}

// BatchQuality applies maintenance actions to checked retained turns.
func (h *Handler) BatchQuality(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in shared.QualityBatchInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	out, err := h.service.qualitySvc.QualityBatch(ctx, in)
	respond(c, out, err)
}

// RetryFailedQuality requeues failed AI background quality reviews for the tenant.
func (h *Handler) RetryFailedQuality(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in struct {
		ScopeID   string `json:"scope_id"`
		MessageID string `json:"message_id"`
	}
	if c.Request.Body != nil && c.Request.ContentLength != 0 && c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	count, err := h.service.qualitySvc.RetryFailedQualityReviews(ctx, in.ScopeID, in.MessageID)
	respond(c, gin.H{"retried": count}, err)
}

// QualitySettings returns the workspace's background review configuration.
func (h *Handler) QualitySettings(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		respond(c, nil, err)
		return
	}
	h.service.ensureInit()
	out, err := h.service.qualitySvc.ReadQualitySettings(ctx, p.TenantID)
	respond(c, out, err)
}

// PutQualitySettings updates the workspace's analysis configuration.
func (h *Handler) PutQualitySettings(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in shared.QualitySettings
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	out, err := h.service.qualitySvc.WriteQualitySettings(ctx, h.models, in)
	respond(c, out, err)
}

// AnalyzeQuality creates a private draft for the current administrator.
func (h *Handler) AnalyzeQuality(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	input := shared.QualityAnalysisInput{}
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	draft, err := h.service.qualitySvc.AnalyzeQuality(ctx, h.models, input)
	respond(c, draft, err)
}

// ConfirmQuality saves a reviewed issue and a selected owner in one operation.
func (h *Handler) ConfirmQuality(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	input := quality.QualityConfirmation{}
	if c.ShouldBindJSON(&input) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	h.service.ensureInit()
	issue, err := h.service.qualitySvc.ConfirmQuality(ctx, c.Param("id"), input)
	respond(c, issue, err)
}

// ConvertQualityToIssue converts a reviewed or abnormal Octo QA turn directly
// into a tracked Issue without requiring a redundant AI re-analysis step.
func (h *Handler) ConvertQualityToIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in shared.ConvertQualityInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	issue, err := h.service.convertQualityToIssue(ctx, c.Param("id"), in)
	respond(c, issue, err)
}
