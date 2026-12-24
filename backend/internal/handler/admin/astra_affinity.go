package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) astraAffinityAccountID(c *gin.Context) (int64, bool) {
	c.Header("Cache-Control", "no-store")
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return 0, false
	}
	if h.codexTicketGateway == nil {
		response.Error(c, http.StatusServiceUnavailable, "Astra affinity unavailable")
		return 0, false
	}
	account, err := h.adminService.GetAccount(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return 0, false
	}
	if !account.IsAstraAffinityEligible() {
		response.BadRequest(c, "Astra affinity requires a non-shadow OpenAI OAuth or API key account")
		return 0, false
	}
	return id, true
}

func (h *AccountHandler) GetAstraAffinity(c *gin.Context) {
	id, ok := h.astraAffinityAccountID(c)
	if !ok {
		return
	}
	policy, err := h.codexTicketGateway.AstraAffinityPolicy(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.respondAstraAffinity(c, id, policy)
}

func (h *AccountHandler) UpdateAstraAffinity(c *gin.Context) {
	id, ok := h.astraAffinityAccountID(c)
	if !ok {
		return
	}
	policy, ok := decodeAstraAffinityPolicy(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if !ok {
		response.BadRequest(c, "Expected only enabled (boolean) and proxy_ids (integer array)")
		return
	}
	if err := h.codexTicketGateway.SetAstraAffinityPolicy(c.Request.Context(), id, policy); err != nil {
		if errors.Is(err, service.ErrInvalidAstraAffinityPolicy) {
			response.ErrorWithDetails(c, http.StatusBadRequest, "Invalid Astra affinity policy", "INVALID_ASTRA_AFFINITY_POLICY", nil)
		} else {
			response.ErrorFrom(c, err)
		}
		return
	}
	slices.Sort(policy.ProxyIDs)
	h.respondAstraAffinity(c, id, policy)
}

// Read exact keys once each: struct decoding accepts duplicate and case-folded names.
func decodeAstraAffinityPolicy(body io.Reader) (service.AstraAffinityPolicy, bool) {
	var policy service.AstraAffinityPolicy
	dec := json.NewDecoder(body)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return policy, false
	}
	var enabled *bool
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return policy, false
		}
		switch key {
		case "enabled":
			if enabled != nil || dec.Decode(&enabled) != nil || enabled == nil {
				return policy, false
			}
		case "proxy_ids":
			if policy.ProxyIDs != nil || dec.Decode(&policy.ProxyIDs) != nil || policy.ProxyIDs == nil {
				return policy, false
			}
		default:
			return policy, false
		}
	}
	if _, err := dec.Token(); err != nil || enabled == nil || policy.ProxyIDs == nil || dec.Decode(new(any)) != io.EOF {
		return policy, false
	}
	policy.Enabled = *enabled
	return policy, true
}

func (h *AccountHandler) respondAstraAffinity(c *gin.Context, id int64, policy service.AstraAffinityPolicy) {
	if policy.ProxyIDs == nil {
		policy.ProxyIDs = []int64{}
	}
	response.Success(c, gin.H{
		"enabled":         policy.Enabled,
		"proxy_ids":       policy.ProxyIDs,
		"active_bindings": h.codexTicketGateway.AstraBindingCount(id),
	})
}
