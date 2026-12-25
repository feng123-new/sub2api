package service

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const CodexRouteObservationCapacity = 256

// CodexRouteObservation contains no request identifiers or header values.
// Matched describes the two observed fields, not the quality of a response.
type CodexRouteObservation struct {
	ObservedAt       time.Time `json:"observed_at"`
	AccountID        int64     `json:"account_id"`
	Affinity         string    `json:"affinity,omitempty"`
	ProxyID          int64     `json:"proxy_id,omitempty"`
	Model            string    `json:"model"`
	Transport        string    `json:"transport"`
	TopP             *float64  `json:"top_p"`
	SafetyBuffering  *bool     `json:"safety_buffering"`
	ReasoningTokens  *int64    `json:"reasoning_tokens"`
	TurnStatePresent bool      `json:"turn_state_present"`
	Matched          bool      `json:"matched"`
}

type codexRouteObservationRing struct {
	mu   sync.Mutex
	rows []CodexRouteObservation
	next int
}

func cloneAstraScalar[T float64 | bool | int64](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func astraMetadataMatched(topP *float64, safetyBuffering *bool) bool {
	return topP != nil && *topP == 1 && safetyBuffering != nil && !*safetyBuffering
}

func hasCodexTurnStateHeader(headers http.Header) bool {
	for key := range headers {
		if strings.EqualFold(key, openAICodexTurnStateHeader) {
			return true
		}
	}
	return false
}

func verifiedAstraTurn(sentModel string, result *OpenAIForwardResult) bool {
	if result == nil || !result.astra.Completed || result.UpstreamResponseModelConflict ||
		sentModel != astraAffinityTargetModel || strings.TrimSpace(result.UpstreamResponseModel) != astraAffinityTargetModel {
		return false
	}
	switch result.UpstreamTerminalEvent {
	case "", "response.completed", "response.done":
		return true
	default:
		return false
	}
}

func (s *OpenAIGatewayService) recordCodexRouteObservation(accountID int64, sentModel string, result *OpenAIForwardResult) {
	if !verifiedAstraTurn(sentModel, result) {
		return
	}
	// Usage may be retried. Keep the admission bit on the result, never an ID in the ring.
	if !atomic.CompareAndSwapUint32(&result.astraRecorded, 0, 1) {
		return
	}
	a := result.astra
	row := CodexRouteObservation{
		AccountID:        accountID,
		Affinity:         result.astraAffinity,
		ProxyID:          result.astraProxyID,
		Model:            sentModel,
		Transport:        "http",
		TopP:             cloneAstraScalar(a.TopP),
		SafetyBuffering:  cloneAstraScalar(a.SafetyBuffering),
		ReasoningTokens:  cloneAstraScalar(a.ReasoningTokens),
		TurnStatePresent: hasCodexTurnStateHeader(result.UpstreamHeaders) || hasCodexTurnStateHeader(result.ResponseHeaders),
		Matched:          astraMetadataMatched(a.TopP, a.SafetyBuffering),
	}
	if result.OpenAIWSMode {
		row.Transport = "ws"
	}
	ring := &s.codexRouteObservations
	ring.mu.Lock()
	defer ring.mu.Unlock()
	row.ObservedAt = time.Now().UTC()
	if ring.rows == nil {
		ring.rows = make([]CodexRouteObservation, 0, CodexRouteObservationCapacity)
	}
	if len(ring.rows) < CodexRouteObservationCapacity {
		ring.rows = append(ring.rows, row)
	} else {
		ring.rows[ring.next] = row
	}
	ring.next = (ring.next + 1) % CodexRouteObservationCapacity
}

// CodexRouteObservations returns a detached snapshot, newest first.
func (s *OpenAIGatewayService) CodexRouteObservations() []CodexRouteObservation {
	ring := &s.codexRouteObservations
	ring.mu.Lock()
	rows := make([]CodexRouteObservation, len(ring.rows))
	for i := range rows {
		rows[i] = ring.rows[(ring.next-1-i+CodexRouteObservationCapacity)%CodexRouteObservationCapacity]
	}
	ring.mu.Unlock()
	// Entries are immutable once admitted. Copy their scalars outside the lock.
	for i := range rows {
		row := &rows[i]
		row.TopP = cloneAstraScalar(row.TopP)
		row.SafetyBuffering = cloneAstraScalar(row.SafetyBuffering)
		row.ReasoningTokens = cloneAstraScalar(row.ReasoningTokens)
	}
	return rows
}
