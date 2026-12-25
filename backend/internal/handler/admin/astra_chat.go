package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) astraChatScope(c *gin.Context) (int64, int64, bool) {
	c.Header("Cache-Control", "no-store")
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "Authentication required")
		return 0, 0, false
	}
	role, _ := middleware.GetUserRoleFromContext(c)
	if c.GetString("auth_method") != service.AuditAuthMethodJWT || role != service.RoleAdmin {
		response.Forbidden(c, "Admin JWT session required")
		return 0, 0, false
	}
	if c.Request.Method != http.MethodGet && c.Request.URL.RawQuery != "" {
		response.BadRequest(c, "Astra chat mutations accept no query parameters")
		return 0, 0, false
	}
	id, ok := h.astraAffinityAccountID(c)
	return id, subject.UserID, ok
}

func (h *AccountHandler) respondAstraChats(c *gin.Context, id, adminID int64) {
	items := h.codexTicketGateway.ListAstraChats(id, adminID)
	if items == nil {
		items = []service.AstraChatSummary{}
	}
	response.Success(c, gin.H{"items": items})
}

func (h *AccountHandler) ListAstraChats(c *gin.Context) {
	id, adminID, ok := h.astraChatScope(c)
	if !ok {
		return
	}
	h.respondAstraChats(c, id, adminID)
}

func (h *AccountHandler) GetAstraChat(c *gin.Context) {
	id, adminID, ok := h.astraChatScope(c)
	if !ok {
		return
	}
	chat, found := h.codexTicketGateway.GetAstraChat(id, adminID, c.Param("chat_id"))
	if !found {
		response.NotFound(c, "Astra chat not found")
		return
	}
	response.Success(c, chat)
}

// Decode exact keys once each. An explicit zero selects direct access; missing or null is invalid.
func decodeAstraChatTurn(body io.Reader) (int64, string, bool) {
	raw, err := io.ReadAll(body)
	if err != nil || !utf8.Valid(raw) {
		return 0, "", false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return 0, "", false
	}
	var proxyID *int64
	var message *string
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, "", false
		}
		switch key {
		case "proxy_id":
			if proxyID != nil || dec.Decode(&proxyID) != nil || proxyID == nil || *proxyID < 0 {
				return 0, "", false
			}
		case "message":
			if message != nil || dec.Decode(&message) != nil || message == nil || len(*message) > 2048 || strings.TrimSpace(*message) == "" {
				return 0, "", false
			}
		default:
			return 0, "", false
		}
	}
	if _, err := dec.Token(); err != nil || proxyID == nil || message == nil || dec.Decode(new(any)) != io.EOF {
		return 0, "", false
	}
	return *proxyID, *message, true
}

func (h *AccountHandler) ContinueAstraChat(c *gin.Context) {
	id, adminID, ok := h.astraChatScope(c)
	if !ok {
		return
	}
	// Allow JSON escapes for a full 2048-byte message while bounding chunked bodies.
	proxyID, message, ok := decodeAstraChatTurn(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	if !ok {
		response.BadRequest(c, "Expected only a nonnegative integer proxy_id and a nonempty message of at most 2048 bytes")
		return
	}
	if h.accountTestService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Astra chat service unavailable")
		return
	}
	chat, err := h.codexTicketGateway.ContinueAstraChat(c.Request.Context(), id, adminID, c.Param("chat_id"), proxyID, message, h.accountTestService.ContinueAstraChat)
	switch {
	case err == nil:
		response.Success(c, chat)
	case errors.Is(err, service.ErrAstraChatNotFound):
		response.NotFound(c, "Astra chat not found")
	case errors.Is(err, service.ErrAstraChatBusy), errors.Is(err, service.ErrAstraChatUnavailable):
		response.Error(c, http.StatusConflict, "Astra chat busy or unavailable")
	case errors.Is(err, service.ErrAstraChatFailed):
		response.Error(c, http.StatusBadGateway, "Astra chat upstream request failed")
	default:
		response.InternalError(c, "Failed to continue Astra chat")
	}
}

func (h *AccountHandler) ReleaseAstraChat(c *gin.Context) {
	id, adminID, ok := h.astraChatScope(c)
	if !ok {
		return
	}
	var first [1]byte
	if _, err := io.ReadFull(c.Request.Body, first[:]); err != io.EOF {
		response.BadRequest(c, "Astra chat release accepts no body")
		return
	}
	if !h.codexTicketGateway.ReleaseAstraChat(id, adminID, c.Param("chat_id")) {
		response.NotFound(c, "Astra chat not found")
		return
	}
	h.respondAstraChats(c, id, adminID)
}
