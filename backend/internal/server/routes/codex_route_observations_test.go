//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/gin-gonic/gin"
)

func TestCodexRouteObservationAdminRoutes(t *testing.T) {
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

	const history = "/api/v1/admin/accounts/:id/codex-ticket-history"
	const observations = "/api/v1/admin/accounts/codex-route-observations"
	const pool = "/api/v1/admin/proxies/codex-ticket-pool" // Read by ops/probe.py.
	reads := []string{history, observations}
	for _, route := range router.Routes() {
		if !strings.Contains(route.Path, "/codex-ticket-") && !strings.Contains(route.Path, "/codex-route-observation") {
			continue
		}
		if route.Method != http.MethodGet || (route.Path != history && route.Path != observations && route.Path != pool) {
			t.Errorf("unexpected Codex route: %s %s", route.Method, route.Path)
		} else if route.Path == pool {
			reads = append(reads, pool)
		}
	}

	for _, path := range reads {
		for auth, want := range map[string]int{"": http.StatusUnauthorized, "Bearer user-token": http.StatusForbidden} {
			req := httptest.NewRequest(http.MethodGet, strings.Replace(path, ":id", "1", 1), nil)
			req.Header.Set("Authorization", auth)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			// A missing static route can still hit /accounts/:id and return the same status.
			if got := rec.Header().Get("X-Admin-Route"); got != path || rec.Code != want {
				t.Errorf("GET %s: admin auth matched %q with %d, want %q with %d", req.URL.Path, got, rec.Code, path, want)
			}
		}
	}
}
