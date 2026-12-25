package admin

import (
	"errors"
	"io"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) astraProbeAccountID(c *gin.Context) (int64, bool) {
	id, ok := h.astraAffinityAccountID(c)
	if !ok {
		return 0, false
	}
	// The path is the only input. Check even chunked bodies without buffering them.
	var first [1]byte
	if _, err := io.ReadFull(c.Request.Body, first[:]); err != io.EOF || c.Request.URL.RawQuery != "" {
		response.BadRequest(c, "Astra probe accepts no body or query parameters")
		return 0, false
	}
	return id, true
}

func (h *AccountHandler) GetAstraProbe(c *gin.Context) {
	id, ok := h.astraAffinityAccountID(c)
	if !ok {
		return
	}
	response.Success(c, h.codexTicketGateway.AstraProbeStatus(id))
}

func (h *AccountHandler) StartAstraProbe(c *gin.Context) {
	id, ok := h.astraProbeAccountID(c)
	if !ok {
		return
	}
	if h.accountTestService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Astra probe service unavailable")
		return
	}
	var status service.AstraProbeStatus
	var err error
	if c.GetString("auth_method") == service.AuditAuthMethodJWT {
		subject, ok := middleware.GetAuthSubjectFromContext(c)
		if !ok || subject.UserID <= 0 {
			response.Unauthorized(c, "Authentication required")
			return
		}
		if role, _ := middleware.GetUserRoleFromContext(c); role != service.RoleAdmin {
			response.Forbidden(c, "Admin access required")
			return
		}
		status, err = h.codexTicketGateway.StartAstraProbeForAdmin(c.Request.Context(), id, subject.UserID, h.accountTestService.ProbeAstraWithReply)
	} else {
		// Shared keys can inherit an admin ID. Only individual JWT sessions own replies.
		status, err = h.codexTicketGateway.StartAstraProbe(c.Request.Context(), id, h.accountTestService.ProbeAstra)
	}
	if errors.Is(err, service.ErrAstraProbeUnavailable) {
		response.Error(c, http.StatusConflict, "Astra probe unavailable for this account or saved proxy pool")
		return
	}
	if err != nil {
		response.Error(c, http.StatusInternalServerError, "Failed to start Astra probe")
		return
	}
	response.Success(c, status)
}

func (h *AccountHandler) StopAstraProbe(c *gin.Context) {
	id, ok := h.astraProbeAccountID(c)
	if !ok {
		return
	}
	response.Success(c, h.codexTicketGateway.StopAstraProbe(id))
}
