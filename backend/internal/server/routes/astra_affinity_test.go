//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/gin-gonic/gin"
)

func TestAstraAffinityAdminRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		Account: &adminhandler.AccountHandler{},
		Proxy:   &adminhandler.ProxyHandler{},
	}}
	adminAuth := func(c *gin.Context) {
		c.Header("X-Admin-Route", c.FullPath())
		if c.GetHeader("Authorization") == "" {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.AbortWithStatus(http.StatusForbidden)
	}
	next := func(c *gin.Context) { c.Next() }
	RegisterAdminRoutes(router.Group("/api/v1"), handlers, adminAuth, next, next, nil, nil)

	// Even all scoped permissions together must not grant affinity access.
	rule := adminaccess.Rule{GroupIDs: []int64{1}, Platforms: []string{"openai"}, AccountTypes: []string{"oauth", "apikey"}}
	var scoped adminaccess.Policy
	for _, permission := range adminaccess.PermissionCatalog() {
		if permission.Scope == "global" {
			scoped.GlobalPermissions = append(scoped.GlobalPermissions, permission.ID)
		} else {
			rule.Permissions = append(rule.Permissions, permission.ID)
		}
	}
	scoped.Rules = []adminaccess.Rule{rule}

	for _, tc := range []struct{ method, suffix string }{
		{http.MethodGet, ""},
		{http.MethodPut, ""},
		{http.MethodGet, "/probe"},
		{http.MethodPost, "/probe"},
		{http.MethodDelete, "/probe"},
	} {
		method := tc.method
		path := "/api/v1/admin/accounts/:id/astra-affinity" + tc.suffix
		t.Run(method+tc.suffix, func(t *testing.T) {
			if adminaccess.RouteAllowed(scoped, method, path) {
				t.Error("scoped permissions granted affinity access")
			}
			if !adminaccess.RouteAllowed(adminaccess.Policy{FullAccess: true}, method, path) {
				t.Error("full admin access denied")
			}
			for auth, want := range map[string]int{"": http.StatusUnauthorized, "Bearer user-token": http.StatusForbidden} {
				req := httptest.NewRequest(method, "/api/v1/admin/accounts/1/astra-affinity"+tc.suffix, nil)
				req.Header.Set("Authorization", auth)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				// A wildcard could return the same status without registering this route.
				if got := rec.Header().Get("X-Admin-Route"); got != path || rec.Code != want {
					t.Errorf("%s %s: admin auth matched %q with %d, want %q with %d", method, req.URL.Path, got, rec.Code, path, want)
				}
			}
		})
	}
}
