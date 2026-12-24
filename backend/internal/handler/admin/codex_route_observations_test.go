//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGetCodexRouteObservationsEmpty(t *testing.T) {
	const path = "/api/v1/admin/accounts/codex-route-observations"
	h := &AccountHandler{}
	h.SetCodexTicketGateway(&service.OpenAIGatewayService{})
	router := gin.New()
	router.GET(path, h.GetCodexRouteObservations)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	// Compare the entire envelope to reject extra ticket material and null items.
	require.JSONEq(t, `{"code":0,"message":"success","data":{"capacity":256,"items":[]}}`, rec.Body.String())
}
