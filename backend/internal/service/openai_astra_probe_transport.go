package service

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/tidwall/gjson"
)

// AstraProbeResult is the entire information returned to the monitor. The
// optional observations describe a successful response, never its health.
type AstraProbeResult struct {
	Outcome         string
	TopP            *float64
	SafetyBuffering *bool
}

// ProbeAstra makes one ordinary Responses request on the monitor's selected
// account and proxy. The monitor owns policy selection, deadlines and scheduling.
func (s *AccountTestService) ProbeAstra(ctx context.Context, account *Account) AstraProbeResult {
	unavailable := AstraProbeResult{Outcome: "unavailable"}
	if s == nil || s.httpUpstream == nil || !account.IsAstraAffinityEligible() || account.ID <= 0 ||
		!account.IsSchedulable() || account.IsOpenAIAgentIdentity() || !account.IsModelSupported(astraAffinityTargetModel) ||
		account.GetMappedModel(astraAffinityTargetModel) != astraAffinityTargetModel {
		return unavailable
	}
	proxy := account.Proxy
	if proxy == nil || account.ProxyID == nil || proxy.ID <= 0 || proxy.ID != *account.ProxyID ||
		!proxy.IsActive() || proxy.IsExpired(time.Now()) || proxy.Port < 1 || proxy.Port > 65535 {
		return unavailable
	}
	proxyURL := proxy.URL()
	if _, parsed, err := proxyurl.Parse(proxyURL); err != nil || parsed == nil {
		return unavailable
	}
	target, err := s.resolveOpenAIAccountTestTarget(account, account, astraAffinityTargetModel)
	if err != nil || target.chatBaseURL != "" || target.model != astraAffinityTargetModel || strings.TrimSpace(target.authToken) == "" {
		return unavailable
	}
	req, err := s.buildOpenAIAccountTestRequest(ctx, account, target)
	if err != nil {
		return unavailable
	}
	// Overrides may use noncanonical wire casing. Strip all session aliases
	// after applying them, without changing ordinary admin test headers.
	for name := range req.Header {
		if strings.EqualFold(name, openAICodexTurnStateHeader) || strings.EqualFold(name, "X-Codex-Turn-Metadata") ||
			strings.EqualFold(name, "Conversation-Id") || strings.EqualFold(name, "X-Codex-Window-Id") {
			delete(req.Header, name)
			continue
		}
		for _, session := range explicitOpenAIHeaderSessionNames {
			if strings.EqualFold(name, session) {
				delete(req.Header, name)
				break
			}
		}
	}
	if ctx.Err() != nil {
		return AstraProbeResult{Outcome: "network"}
	}
	resp, err := s.doOpenAIAccountTestUpstream(req, proxyURL, account, true)
	if err != nil {
		return AstraProbeResult{Outcome: "network"}
	}
	// Also interrupt a blocked read on transports that only honor cancellation
	// up to receipt of the response headers. Close the body exactly once.
	closeBody := func() { _ = resp.Body.Close() }
	stop := context.AfterFunc(ctx, closeBody)
	defer func() {
		if stop() {
			closeBody()
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return astraProbeHTTPFailure(resp.StatusCode)
	}
	return readAstraProbeStream(ctx, resp.Body)
}

func astraProbeHTTPFailure(status int) AstraProbeResult {
	switch {
	case status == http.StatusTooManyRequests:
		return AstraProbeResult{Outcome: "rate_limited"}
	case status >= 400 && status < 500:
		return AstraProbeResult{Outcome: "rejected"}
	case status >= 500 && status < 600:
		return AstraProbeResult{Outcome: "upstream"}
	default:
		return AstraProbeResult{Outcome: "invalid_response"}
	}
}

// Only inspect actual error frames. Never classify model-generated text as an
// error, or pass a probe through the gateway's retry or account mutation paths.
func astraProbeStreamFailure(data []byte) AstraProbeResult {
	status := openAIStreamUpstreamErrorStatus(data)
	if status >= 400 && status < 500 {
		return astraProbeHTTPFailure(status)
	}
	code := firstValidTrimmedGJSONString(data, "response.error.code", "error.code", "code")
	kind := firstValidTrimmedGJSONString(data, "response.error.type", "error.type")
	message := firstValidTrimmedGJSONString(data, "response.error.message", "error.message", "message")
	if isOpenAIWSRateLimitError(code, kind, message) {
		return AstraProbeResult{Outcome: "rate_limited"}
	}
	if _, policy := classifyOpenAIUpstreamPolicyRejection(0, message, data); policy ||
		normalizeOpenAIUpstreamPolicyReason(code) != "" || isOpenAIStreamDeterministicClientErrorCode(code) ||
		isOpenAIStreamDeterministicClientErrorCode(kind) || hasOpenAIStreamProviderOrAuthErrorMarker(strings.ToLower(code+" "+kind+" "+message)) {
		return AstraProbeResult{Outcome: "rejected"}
	}
	// A proxy's 5xx can wrap a definitive upstream rejection.
	return astraProbeHTTPFailure(status)
}

func readAstraProbeStream(ctx context.Context, body io.Reader) (result AstraProbeResult) {
	// Bound the entire stream, including comments, unterminated lines and
	// multiline events. The extra byte distinguishes overflow from clean EOF.
	const maxBytes = 1 << 20
	limited := &io.LimitedReader{R: body, N: maxBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), maxBytes+2)
	// Cancellation closes the body, but the scanner may already have buffered
	// a definitive rejection. Classify it before considering the read error.
	defer func() {
		if result.Outcome != "rejected" && result.Outcome != "rate_limited" &&
			(ctx.Err() != nil || scanner.Err() != nil) {
			result = AstraProbeResult{Outcome: "network"}
		}
	}()
	var parser openAICompatSSEFrameParser
	var observation openai.AstraObservation
	var declared, visible bool
	invalid := AstraProbeResult{Outcome: "invalid_response"}
	for {
		more := scanner.Scan()
		if limited.N == 0 {
			return invalid
		}
		var frame openAICompatSSEFrame
		var ready bool
		if more {
			frame, ready = parser.AddLine(scanner.Text())
			if !ready {
				continue
			}
		} else {
			frame, ready = parser.Finish()
			if !ready {
				return invalid
			}
		}
		if !gjson.Valid(frame.Data) {
			return invalid
		}
		event := gjson.Parse(frame.Data)
		data := []byte(frame.Data)
		kind := effectiveOpenAISSEEventType(data, frame.EventType)
		if !event.IsObject() || (frame.EventType != "" && frame.EventType != kind) {
			return invalid
		}
		response := event.Get("response")
		if kind == "error" || kind == "response.error" || kind == "response.failed" ||
			event.Get("error").Type != gjson.Null || response.Get("error").Type != gjson.Null {
			return astraProbeStreamFailure(data)
		}
		if kind == "" {
			return invalid
		}
		terminal := kind == "response.completed" || kind == "response.done"
		if kind == "response.refusal.delta" || kind == "response.refusal.done" || event.Get("part.type").Str == "refusal" {
			return AstraProbeResult{Outcome: "rejected"}
		}
		if normalizeOpenAIUpstreamPolicyReason(response.Get("incomplete_details.reason").Str) != "" {
			return AstraProbeResult{Outcome: "rejected"}
		}
		if !terminal && isUpstreamResponseModelTerminalEvent(kind) {
			return invalid
		}
		// Inspect both declarations: a nested model must not mask a conflicting
		// envelope, and a later correct declaration cannot repair a wrong one.
		for _, obj := range []gjson.Result{event, response} {
			if model := obj.Get("model"); model.Exists() {
				if strings.TrimSpace(model.Str) != astraAffinityTargetModel {
					return invalid
				}
				declared = true
			}
			if obj.Get("incomplete_details").Type != gjson.Null {
				return invalid
			}
			if status := obj.Get("status"); status.Exists() && status.Str != "completed" &&
				(terminal || (status.Str != "in_progress" && status.Str != "queued")) {
				return invalid
			}
		}
		observation.Observe(data, kind)
		switch kind {
		case "response.output_text.delta":
			visible = visible || strings.TrimSpace(event.Get("delta").Str) != ""
		case "response.output_text.done":
			visible = visible || strings.TrimSpace(event.Get("text").Str) != ""
		case "response.output_item.done", "response.completed", "response.done":
			var items []gjson.Result
			if terminal {
				output := response.Get("output")
				if output.Exists() && !output.IsArray() {
					return invalid
				}
				items = output.Array()
			} else {
				items = []gjson.Result{event.Get("item")}
			}
			for _, item := range items {
				if item.Get("type").Str != "message" {
					continue
				}
				content := item.Get("content")
				if !content.IsArray() {
					return invalid
				}
				for _, part := range content.Array() {
					switch part.Get("type").Str {
					case "refusal":
						return AstraProbeResult{Outcome: "rejected"}
					case "output_text":
						visible = visible || strings.TrimSpace(part.Get("text").Str) != ""
					}
				}
			}
			if terminal {
				if !response.IsObject() || !declared || (!visible && strings.TrimSpace(response.Get("output_text").Str) == "") {
					return invalid
				}
				return AstraProbeResult{Outcome: "ok", TopP: observation.TopP, SafetyBuffering: observation.SafetyBuffering}
			}
		}
	}
}
