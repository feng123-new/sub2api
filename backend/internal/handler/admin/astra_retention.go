package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) GetAstraRetention(c *gin.Context) {
	id, ok := h.astraAffinityAccountID(c)
	if !ok {
		return
	}
	h.respondAstraRetention(c, id)
}

func (h *AccountHandler) UpdateAstraRetention(c *gin.Context) {
	id, ok := h.astraAffinityAccountID(c)
	if !ok {
		return
	}
	selectedID, seconds, restoreInactive, ok := decodeAstraRetention(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if !ok || c.Request.URL.RawQuery != "" {
		response.BadRequest(c, "Expected selected_id (string), auto_switch_seconds (0 or 15 to 86400) and optional restore_inactive (boolean)")
		return
	}
	if err := h.codexTicketGateway.UpdateAstraRetention(c.Request.Context(), id, selectedID, seconds, restoreInactive); err != nil {
		if errors.Is(err, service.ErrInvalidAstraRetention) {
			response.BadRequest(c, "Invalid Astra retention selection or interval")
		} else {
			response.InternalError(c, "Failed to update Astra retention")
		}
		return
	}
	h.respondAstraRetention(c, id)
}

// Decode exact keys once each, distinguishing null and missing values from auto and disabled.
func decodeAstraRetention(body io.Reader) (string, int, bool, bool) {
	dec := json.NewDecoder(body)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", 0, false, false
	}
	var selectedID *string
	var seconds *int
	var restoreInactive *bool
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return "", 0, false, false
		}
		switch key {
		case "selected_id":
			if selectedID != nil || dec.Decode(&selectedID) != nil || selectedID == nil {
				return "", 0, false, false
			}
		case "auto_switch_seconds":
			if seconds != nil || dec.Decode(&seconds) != nil || seconds == nil {
				return "", 0, false, false
			}
		case "restore_inactive":
			if restoreInactive != nil || dec.Decode(&restoreInactive) != nil || restoreInactive == nil {
				return "", 0, false, false
			}
		default:
			return "", 0, false, false
		}
	}
	if _, err := dec.Token(); err != nil || selectedID == nil || seconds == nil || dec.Decode(new(any)) != io.EOF {
		return "", 0, false, false
	}
	if *seconds != 0 && (*seconds < 15 || *seconds > 86400) {
		return "", 0, false, false
	}
	return *selectedID, *seconds, restoreInactive != nil && *restoreInactive, true
}

func (h *AccountHandler) ReleaseAstraBinding(c *gin.Context) {
	id, ok := h.astraAffinityAccountID(c)
	if !ok {
		return
	}
	var first [1]byte
	if _, err := io.ReadFull(c.Request.Body, first[:]); err != io.EOF || c.Request.URL.RawQuery != "" {
		response.BadRequest(c, "Astra binding release accepts only the binding ID in the path")
		return
	}
	if !h.codexTicketGateway.ReleaseAstraBinding(id, c.Param("binding_id")) {
		response.NotFound(c, "Astra binding not found")
		return
	}
	h.respondAstraRetention(c, id)
}

func (h *AccountHandler) respondAstraRetention(c *gin.Context, id int64) {
	state, err := h.codexTicketGateway.AstraRetention(c.Request.Context(), id)
	if err != nil {
		response.InternalError(c, "Failed to read Astra retention")
		return
	}
	response.Success(c, state)
}
