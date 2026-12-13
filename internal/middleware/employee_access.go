package middleware

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// This opt-in binding narrows a workspace key before the normal route gate
// and KB checks. Never fall back to the workspace representative.
func attachEmployeeRetrieval(
	c *gin.Context, tenant *types.Tenant, key *types.TenantAPIKey,
	bindings []types.EmployeeRetrievalBinding, users interfaces.UserService, members interfaces.TenantMemberService,
) {
	ctx := c.Request.Context()
	actor := "unknown"
	audit := func(result string) {
		logger.Infof(ctx, "[employee-access] workspace=%d application=%d actor=%s action=%s %s decision=%s",
			tenant.ID, key.ID, actor, c.Request.Method, c.FullPath(), result)
	}
	deny := func(reason string) {
		audit(reason)
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Forbidden: employee access denied"})
	}
	principal, source, err := resolveAPIPrincipal(ctx, tenant, c.Request.Header)
	if err != nil || source != types.AuthSourceAPISignedToken || tenant.ID == 0 || key.ID == 0 || tenant.ID != key.TenantIDValue() {
		deny("invalid_identity")
		return
	}
	digest := sha256.Sum256([]byte(principal.ID))
	actor = fmt.Sprintf("%x", digest[:8])
	// Bulk reads, downloads, writes and conversations need separate grants.
	// Do not let a broad retrieve route capability enable those here.
	discover := c.Request.Method == http.MethodGet && c.FullPath() == "/api/v1/knowledge-bases" && c.Request.URL.RawQuery == ""
	search := c.Request.Method == http.MethodPost && c.FullPath() == "/api/v1/knowledge-search" && c.Request.URL.RawQuery == ""
	scope := types.TenantAPIKeyScope{
		KeyID: key.ID, Name: key.Name, ScopeType: key.ScopeType,
		Capabilities: key.Capabilities, KnowledgeBaseIDs: key.KnowledgeBaseIDs,
	}
	if (!discover && !search) || key.FullAccess || !scope.HasCapability(types.APIKeyCapabilityRetrieve) || !scope.IsKnowledgeBaseRestricted() {
		deny("action_or_application_scope")
		return
	}
	prefix := strconv.FormatUint(tenant.ID, 10) + ":"
	subject, ok := strings.CutPrefix(principal.ID, prefix)
	if !ok || subject == "" || users == nil || members == nil {
		deny("identity_unavailable")
		return
	}
	var grant *types.EmployeeRetrievalBinding
	for i := range bindings {
		if bindings[i].Subject == subject {
			if grant != nil {
				deny("ambiguous_mapping")
				return
			}
			grant = &bindings[i]
		}
	}
	if grant == nil || grant.UserID == "" {
		deny("not_mapped")
		return
	}
	user, err := users.GetUserByID(ctx, grant.UserID)
	if err != nil || user == nil || !user.IsActive || user.DeletedAt.Valid || user.ID != grant.UserID {
		deny("employee_inactive")
		return
	}
	member, err := members.GetMembership(ctx, grant.UserID, tenant.ID)
	if err != nil || member == nil || member.UserID != grant.UserID || member.TenantID != tenant.ID || member.Status != types.TenantMemberStatusActive || !member.Role.IsValid() || member.DeletedAt.Valid {
		deny("membership_inactive")
		return
	}
	// Empty scope means unrestricted for legacy keys, so stop here instead.
	var allowed types.StringArray
	for _, id := range grant.KnowledgeBaseIDs {
		if id != "" && strings.TrimSpace(id) == id && scope.AllowsKnowledgeBase(id) {
			allowed = append(allowed, id)
		}
	}
	if len(allowed) == 0 {
		deny("no_common_knowledge")
		return
	}
	scope.KnowledgeBaseIDs = allowed
	scope.Capabilities = types.StringArray{string(types.APIKeyCapabilityRetrieve)}
	applyAuthSession(c, authSession{
		User:      &types.User{ID: user.ID, TenantID: tenant.ID, IsActive: true},
		Principal: principal, TenantID: tenant.ID, Tenant: tenant, Role: types.TenantRoleViewer,
		APIKeyScope: &scope, AuthSource: source,
	})
	c.Set(employeeAuditKey, audit)
	audit("scope_granted")
}

const employeeAuditKey = "octo.employee.access.audit"

// A signed employee can pass the application gate and still be denied by
// a resource check. ErrorHandler may render the error after Auth returns.
func auditEmployeeRetrievalResult(c *gin.Context) {
	value, ok := c.Get(employeeAuditKey)
	if !ok {
		return
	}
	audit, ok := value.(func(string))
	if !ok {
		return
	}
	status := c.Writer.Status()
	if last := c.Errors.Last(); last != nil {
		status = http.StatusInternalServerError
		if app, ok := apperrors.IsAppError(last.Err); ok {
			status = app.HTTPCode
		}
	}
	audit("http_" + strconv.Itoa(status))
}
