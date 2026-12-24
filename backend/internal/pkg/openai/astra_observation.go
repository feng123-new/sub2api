package openai

import (
	"bytes"
	"encoding/json"
	"strings"
)

// AstraObservation accumulates only scalar declarations for one attempt or WS turn.
// Missing fields stay nil; a later declaration replaces the previous value.
type AstraObservation struct {
	TopP            *float64 `json:"top_p"`
	SafetyBuffering *bool    `json:"safety_buffering"`
	ReasoningTokens *int64   `json:"reasoning_tokens"`
	Completed       bool     `json:"completed"`
	failed          bool
}

type astraResponseFields struct {
	Status          string    `json:"status"`
	Error           *struct{} `json:"error"`
	Incomplete      *struct{} `json:"incomplete_details"`
	TopP            *float64  `json:"top_p"`
	SafetyBuffering *bool     `json:"safety_buffering"`
	Usage           struct {
		OutputTokensDetails struct {
			ReasoningTokens *int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
}

// Observe consumes a raw Responses event or a non-streaming response body.
func (o *AstraObservation) Observe(payload []byte, eventType string) {
	if o == nil || o.failed {
		return
	}
	eventType = strings.TrimSpace(eventType)
	// Deltas can carry safety_buffering even without a model declaration.
	// Avoid decoding ordinary text/audio deltas on the streaming hot path.
	delta := strings.HasSuffix(eventType, ".delta") || (eventType == "" && !bytes.Contains(payload, []byte(`"type"`)) && !bytes.Contains(payload, []byte(`"status"`)))
	if delta && !bytes.Contains(payload, []byte(`"safety_buffering"`)) &&
		!bytes.Contains(payload, []byte(`"top_p"`)) && !bytes.Contains(payload, []byte(`"reasoning_tokens"`)) {
		return
	}
	var frame *struct {
		astraResponseFields
		Type     string               `json:"type"`
		Response *astraResponseFields `json:"response"`
	}
	if err := json.Unmarshal(payload, &frame); err != nil || frame == nil {
		return
	}
	if eventType == "" {
		eventType = frame.Type
	}
	// Failure is final even if a generic response.done follows it.
	for _, kind := range []string{eventType, frame.Type} {
		switch kind {
		case "error", "response.error", "response.failed", "response.incomplete", "response.canceled", "response.cancelled":
			o.failed, o.Completed = true, false
			return
		}
	}
	terminal := eventType == "response.completed" || eventType == "response.done"
	if terminal && frame.Type != "" && frame.Type != "response.completed" && frame.Type != "response.done" {
		return
	}
	if eventType == "" {
		terminal = frame.Status == "completed" || (frame.Response != nil && frame.Response.Status == "completed")
	}
	// Process the envelope first so nested response values take precedence.
	for _, fields := range []*astraResponseFields{&frame.astraResponseFields, frame.Response} {
		if fields == nil {
			continue
		}
		pending := fields.Status == "in_progress" || fields.Status == "queued"
		validStatus := fields.Status == "" || fields.Status == "completed" || (!terminal && pending)
		if fields.Error != nil || fields.Incomplete != nil || !validStatus {
			o.failed, o.Completed = true, false
			return
		}
		if fields.TopP != nil {
			o.TopP = fields.TopP
		}
		if fields.SafetyBuffering != nil {
			o.SafetyBuffering = fields.SafetyBuffering
		}
		if tokens := fields.Usage.OutputTokensDetails.ReasoningTokens; tokens != nil && *tokens >= 0 {
			o.ReasoningTokens = tokens
		}
	}
	if terminal {
		o.Completed = true
	}
}
