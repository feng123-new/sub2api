package admin

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) GetCodexRouteObservations(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if h.codexTicketGateway == nil {
		response.Error(c, http.StatusServiceUnavailable, "Route observations unavailable")
		return
	}
	response.Success(c, gin.H{
		"capacity": service.CodexRouteObservationCapacity,
		"items":    h.codexTicketGateway.CodexRouteObservations(),
	})
}

type codexTicketHistoryItem struct {
	ID         int64     `json:"id"`
	AccountID  int64     `json:"account_id"`
	Model      string    `json:"model"`
	OccurredAt time.Time `json:"occurred_at"`
	Outcome    string    `json:"outcome"`
	HTTPStatus *int      `json:"http_status"`
	DurationMS int       `json:"duration_ms"`
}

func (h *AccountHandler) GetCodexTicketHistory(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	model := c.Query("model")
	filter := c.DefaultQuery("filter", "all")
	if filter != "all" && filter != "success" {
		response.BadRequest(c, "filter must be all or success")
		return
	}
	page, size := response.ParsePagination(c)
	if size > 100 {
		size = 100
	}
	if h.codexTicketGateway == nil {
		response.ErrorWithDetails(c, http.StatusUnprocessableEntity, "Ticket history unavailable", "CODEX_TICKET_UNAVAILABLE", nil)
		return
	}
	rows, total, _, err := h.codexTicketGateway.CodexTicketHistory(c.Request.Context(), id, model, filter == "success", page, size)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrCodexTicketModel):
			response.ErrorWithDetails(c, http.StatusBadRequest, "Unsupported ticket model", "CODEX_TICKET_MODEL", nil)
		case errors.Is(err, service.ErrCodexTicketUnavailable):
			response.ErrorWithDetails(c, http.StatusUnprocessableEntity, "Ticket history unavailable", "CODEX_TICKET_UNAVAILABLE", nil)
		default:
			response.ErrorFrom(c, err)
		}
		return
	}
	items := make([]codexTicketHistoryItem, len(rows))
	for i, row := range rows {
		items[i] = codexTicketHistoryItem{
			ID: row.ID, AccountID: row.AccountID, Model: row.Model, OccurredAt: row.OccurredAt,
			Outcome: row.Outcome, HTTPStatus: row.HTTPStatus, DurationMS: row.DurationMS,
		}
	}
	response.Success(c, gin.H{"items": items, "total": total, "page": page, "page_size": size})
}

func (h *ProxyHandler) GetCodexTicketPool(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if h.codexTicketSettings == nil {
		response.ErrorWithDetails(c, http.StatusUnprocessableEntity, "Ticket pool unavailable", "CODEX_TICKET_UNAVAILABLE", nil)
		return
	}
	pool, err := h.codexTicketSettings.GetCodexTicketPool(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, pool)
}
