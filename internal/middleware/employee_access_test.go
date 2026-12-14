package middleware

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/sirupsen/logrus"
)

type employeeWorkspace struct {
	interfaces.TenantService
	tenant *types.Tenant
}

func (w *employeeWorkspace) GetTenantByID(context.Context, uint64) (*types.Tenant, error) {
	return w.tenant, nil
}

type employeeApplications struct {
	interfaces.TenantAPIKeyService
	key *types.TenantAPIKey
}

func (a *employeeApplications) AuthenticateAPIKey(context.Context, string) (*types.TenantAPIKey, error) {
	return a.key, nil
}

type employeeDirectory struct {
	interfaces.UserService
	user *types.User
}

func (d *employeeDirectory) GetUserByID(context.Context, string) (*types.User, error) {
	return d.user, nil
}

type employeeMemberships struct {
	interfaces.TenantMemberService
	member *types.TenantMember
}

func (d *employeeMemberships) GetMembership(context.Context, string, uint64) (*types.TenantMember, error) {
	return d.member, nil
}

func TestEmployeeRetrievalScopeRevalidated(t *testing.T) {
	const (
		search   = "/api/v1/knowledge-search"
		list     = "/api/v1/knowledge-bases"
		download = "/api/v1/knowledge/d/download"
		chat     = "/api/v1/knowledge-chat/s"
		expert   = "/api/v1/employee/experts/ask"
	)
	tenantID := uint64(7)
	cfg := &types.APIPrincipalConfig{
		Mode: types.APIPrincipalModeSignedToken, HMACSecret: "isolated-fixture",
		EmployeeAccess: map[uint64][]types.EmployeeRetrievalBinding{17: {
			{Subject: "alpha", UserID: "local-a", KnowledgeBaseIDs: []string{"a", "b"}},
			{Subject: "beta", UserID: "local-b", KnowledgeBaseIDs: []string{"b"}},
		}},
	}
	workspace := &employeeWorkspace{tenant: &types.Tenant{ID: tenantID, APIPrincipalConfig: cfg}}
	app := &employeeApplications{key: &types.TenantAPIKey{TenantID: &tenantID, ID: 17, KnowledgeBaseIDs: types.StringArray{"a", "c"}, Capabilities: types.StringArray{"retrieve", "chat"}}}
	users := &employeeDirectory{user: &types.User{ID: "local-a", IsActive: true, IsSystemAdmin: true}}
	members := &employeeMemberships{member: &types.TenantMember{TenantID: tenantID, UserID: "local-a", Role: types.TenantRoleOwner, Status: types.TenantMemberStatusActive}}
	gate := NewAPIKeyRouteAuthorizer()
	engine := gin.New()
	engine.Use(ErrorHandler(), Auth(workspace, users, members, app, nil), gate.Middleware())
	for path, method := range map[string]string{list: http.MethodGet, search: http.MethodPost, download: http.MethodGet, chat: http.MethodPost, expert: http.MethodPost} {
		gate.Register(method, path, APIKeyRoutePolicy{RequireFullAccess: true}.WithCapability(types.APIKeyCapabilityRetrieve))
		engine.Handle(method, path, func(c *gin.Context) {
			if path == expert {
				raw, ok := c.Get(types.EmployeeExpertIdentityKey)
				who, valid := raw.(types.EmployeeExpertIdentity)
				if !ok || !valid || who.Subject != "alpha" || !who.Validate(workspace.tenant, app.key) {
					t.Fatal("missing signed employee proof")
				}
				rotated := *cfg
				rotated.HMACSecret = "new signing value"
				if who.Validate(&types.Tenant{ID: tenantID, APIPrincipalConfig: &rotated}, app.key) {
					t.Fatal("rotated signature still accepted")
				}
			}
			ctx := logger.CloneContext(c.Request.Context())
			scope, ok := types.TenantAPIKeyScopeFromContext(ctx)
			caller := types.CallerFromContext(ctx)
			if !ok || scope.KeyID != 17 || len(scope.KnowledgeBaseIDs) != 1 || scope.KnowledgeBaseIDs[0] != "a" || scope.HasCapability(types.APIKeyCapabilityChat) || caller.UserID != "local-a" || caller.Role != types.TenantRoleViewer || types.IsSystemAdminFromContext(ctx) {
				t.Fatal("scope or caller mismatch")
			}
			if types.AuthorizeTenantAPIKeyKnowledgeTargets(ctx, []string{"a"}, nil) != nil || types.AuthorizeTenantAPIKeyKnowledgeTargets(ctx, []string{"c"}, nil) == nil || types.AuthorizeTenantAPIKeyKnowledgeTargets(ctx, nil, []string{"doc"}) == nil {
				t.Fatal("target authorization mismatch")
			}
			if c.Request.Header.Get("Test-Resource") == "denied" {
				_ = c.Error(apperrors.NewForbiddenError("private-resource"))
				return
			}
			c.Status(http.StatusOK)
		})
	}
	token := func(subject string) string {
		return signedExternalUserToken(t, cfg.HMACSecret, jwt.MapClaims{"sub": subject, "tenant_id": tenantID, "aud": "weknora", "exp": time.Now().Add(time.Minute).Unix()})
	}
	alpha := token("alpha")
	check := func(path, identity string, want int) {
		t.Helper()
		method := http.MethodPost
		if path == list || path == download {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-API-Key", "fixture")
		req.Header.Set(defaultExternalUserTokenHeader, identity)
		out := httptest.NewRecorder()
		engine.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s: got %d, want %d", path, out.Code, want)
		}
	}
	for _, tc := range []struct {
		resource string
		status   int
		decision string
	}{
		{"", 200, "decision=http_200"}, {"denied", 403, "decision=http_403"},
	} {
		var log bytes.Buffer
		audit := logrus.New()
		audit.SetOutput(&log)
		ctx := context.WithValue(context.Background(), types.LoggerContextKey, logrus.NewEntry(audit))
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, search, nil)
		req.Header.Set("X-API-Key", "fixture")
		req.Header.Set(defaultExternalUserTokenHeader, alpha)
		req.Header.Set("Test-Resource", tc.resource)
		out := httptest.NewRecorder()
		engine.ServeHTTP(out, req)
		if out.Code != tc.status || strings.Count(log.String(), tc.decision) != 1 || !strings.Contains(log.String(), "decision=scope_granted") {
			t.Fatal("expected separate scope and final outcome audit")
		}
		for _, private := range []string{"private-resource", "alpha", alpha, "local-a", "fixture"} {
			if strings.Contains(log.String(), private) {
				t.Fatal("employee audit must not log identifiers, credentials or error text")
			}
		}
	}
	check(search, alpha, 200)
	check(list, alpha, 200)
	check(search, "", 403)
	check(search, token("local-a"), 403)
	check(download, alpha, 403)
	check(chat, alpha, 403)
	check(expert, alpha, 403)
	app.key.KeyHash = "isolated-digest"
	cfg.EmployeeAccess[17][0].ExpertGrants = []types.EmployeeExpertGrant{
		{Kind: "expert", ID: "example", Revision: 1, Invoke: true, DailyLimit: 2},
	}
	check(expert, alpha, 200)
	check(expert, "", 403)
	check(expert+"?user=other", alpha, 403)
	check(chat, alpha, 403)
	check(download, alpha, 403)
	cfg.EmployeeAccess[17][0].ExpertGrants[0].DailyLimit = 0
	check(expert, alpha, 403)
	cfg.EmployeeAccess[17][0].ExpertGrants = nil
	check(search+"?resource_urls=public", alpha, 403)
	app.key.FullAccess = true
	check(search, alpha, 403)
	app.key.FullAccess = false
	app.key.Capabilities = types.StringArray{"chat"}
	check(search, alpha, 403)
	app.key.Capabilities = types.StringArray{"retrieve"}
	cfg.Mode = types.APIPrincipalModeDirect
	check(search, alpha, 403)
	cfg.Mode = types.APIPrincipalModeSignedToken
	check(search, alpha, 200)
	members.member.Status = types.TenantMemberStatusSuspended
	check(search, alpha, 403)
	members.member.Status = types.TenantMemberStatusActive
	users.user.IsActive = false
	check(search, alpha, 403)
	users.user.IsActive = true
	members.member.TenantID = 8
	check(search, alpha, 403)
	members.member.TenantID = tenantID
	users.user.ID = "local-b"
	members.member.UserID = "local-b"
	check(search, token("beta"), 403)
	users.user.ID = "local-a"
	members.member.UserID = "local-a"
	app.key.KnowledgeBaseIDs = nil
	check(search, alpha, 403)
	app.key.KnowledgeBaseIDs = types.StringArray{"a"}
	check(search, alpha, 200)
	cfg.EmployeeAccess[17] = nil
	check(search, alpha, 403)
	app.key = nil
	check(search, alpha, 401)
}
