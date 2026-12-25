package service

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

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
	result, _ := s.ProbeAstraWithReply(ctx, account)
	return result
}

// ProbeAstraWithReply captures the reply to the ordinary proxied hi itself.
func (s *AccountTestService) ProbeAstraWithReply(ctx context.Context, a *Account) (AstraProbeResult, string) {
	return s.sendAstraTestRequest(ctx, a, false, nil)
}

// ContinueAstraChat sends only the server's paired text and the new user turn.
func (s *AccountTestService) ContinueAstraChat(ctx context.Context, a *Account, direct bool, history []AstraChatTurn, message string) (AstraProbeResult, string) {
	if strings.TrimSpace(message) == "" || !utf8.ValidString(message) {
		return AstraProbeResult{Outcome: "unavailable"}, ""
	}
	input := make([]map[string]any, 0, 2*len(history)+1)
	add := func(role, kind, text string) {
		input = append(input, map[string]any{
			"role": role, "content": []map[string]string{{"type": kind, "text": text}},
		})
	}
	for _, turn := range history {
		add("user", "input_text", turn.Message)
		add("assistant", "output_text", turn.Reply)
	}
	add("user", "input_text", message)
	return s.sendAstraTestRequest(ctx, a, direct, input)
}

func (s *AccountTestService) sendAstraTestRequest(ctx context.Context, account *Account, direct bool, input []map[string]any) (AstraProbeResult, string) {
	unavailable := AstraProbeResult{Outcome: "unavailable"}
	if s == nil || s.httpUpstream == nil || !account.IsAstraAffinityEligible() || account.ID <= 0 ||
		!account.IsSchedulable() || account.IsOpenAIAgentIdentity() || !account.IsModelSupported(astraAffinityTargetModel) ||
		account.GetMappedModel(astraAffinityTargetModel) != astraAffinityTargetModel {
		return unavailable, ""
	}
	var proxyURL string
	if direct {
		if account.ProxyID != nil || account.Proxy != nil {
			return unavailable, ""
		}
		local := *account
		local.ProxyFallbackOriginID, local.ProxyFallbackOriginName = nil, nil
		local.astraAffinity, local.astraProxyOverride, local.astraGeneration = nil, false, 0
		account = &local
	} else {
		proxy := account.Proxy
		if proxy == nil || account.ProxyID == nil || proxy.ID <= 0 || proxy.ID != *account.ProxyID ||
			!proxy.IsActive() || proxy.IsExpired(time.Now()) || proxy.Port < 1 || proxy.Port > 65535 {
			return unavailable, ""
		}
		proxyURL = proxy.URL()
		if _, parsed, err := proxyurl.Parse(proxyURL); err != nil || parsed == nil {
			return unavailable, ""
		}
	}
	target, err := s.resolveOpenAIAccountTestTarget(account, account, astraAffinityTargetModel)
	if err != nil || target.chatBaseURL != "" || target.model != astraAffinityTargetModel || strings.TrimSpace(target.authToken) == "" {
		return unavailable, ""
	}
	req, err := s.buildOpenAIAccountTestRequest(ctx, account, target, input)
	if err != nil {
		return unavailable, ""
	}
	// Inspect the actual wire names after account overrides, including aliases
	// with noncanonical casing. No plugin or Rust control header may set a route.
	for name := range req.Header {
		key := strings.ReplaceAll(strings.ToLower(name), "_", "-")
		if strings.HasPrefix(key, "x-codex-rust-") || strings.HasPrefix(key, "x-codex-turn-") ||
			key == "conversation-id" || key == "x-codex-window-id" || key == "x-codex-session-id" ||
			key == "x-codex-conversation-id" || key == "x-codex-thread-id" || key == "x-codex-parent-thread-id" {
			delete(req.Header, name)
			continue
		}
		for _, session := range explicitOpenAIHeaderSessionNames {
			if strings.EqualFold(key, session) {
				delete(req.Header, name)
				break
			}
		}
	}
	if ctx.Err() != nil {
		return AstraProbeResult{Outcome: "network"}, ""
	}
	var resp *http.Response
	if !direct {
		resp, err = s.doOpenAIAccountTestUpstream(req, proxyURL, account, true)
	} else {
		// Both built-in clients honor an empty proxy URL. A legacy plugin has
		// no explicit direct guarantee; never let a rollout race select one.
		req = MarkOpenAICodexOAuthRequest(req, account)
		ApplyOpenAIOutboundTimezone(req)
		switch {
		case useOpenAICodexRustTransport(s.httpUpstream, req, account):
			resp, err = s.httpUpstream.Do(req, "", account.ID, account.Concurrency)
		case s.pluginManager.ShouldRouteOpenAIOAuth(account):
			return unavailable, ""
		default:
			resp, err = s.httpUpstream.DoWithTLS(req, "", account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
		}
	}
	if err != nil {
		return AstraProbeResult{Outcome: "network"}, ""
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
		return astraProbeHTTPFailure(resp.StatusCode), ""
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

// Each layer restates the same answer. Replace lower-fidelity text instead of
// concatenating snapshots, but preserve repeated deltas within a layer.
const (
	astraReplyDelta = iota + 1
	astraReplyTextDone
	astraReplyItemDone
	astraReplyTerminalText
	astraReplyTerminalMessage
)

type astraProbeReply struct {
	text  strings.Builder
	layer int
	full  bool
}

func (r *astraProbeReply) add(layer int, text string) {
	if layer < r.layer || text == "" {
		return
	}
	if layer > r.layer {
		r.text.Reset()
		r.layer, r.full = layer, false
	}
	if r.full {
		return
	}
	const limit = 4096
	if remaining := limit - r.text.Len(); len(text) > remaining {
		for remaining > 0 && !utf8.RuneStart(text[remaining]) {
			remaining--
		}
		text = text[:remaining]
		r.full = true
	}
	// WriteString copies the prefix, so the result never pins an SSE frame.
	r.text.WriteString(text)
}

func readAstraProbeStream(ctx context.Context, body io.Reader) (result AstraProbeResult, reply string) {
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
			result, reply = AstraProbeResult{Outcome: "network"}, ""
		}
	}()
	var parser openAICompatSSEFrameParser
	var observation openai.AstraObservation
	var declared bool
	var answer astraProbeReply
	invalid := AstraProbeResult{Outcome: "invalid_response"}
	for {
		more := scanner.Scan()
		if limited.N == 0 {
			return invalid, ""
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
				return invalid, ""
			}
		}
		if !utf8.ValidString(frame.Data) || !gjson.Valid(frame.Data) {
			return invalid, ""
		}
		event := gjson.Parse(frame.Data)
		data := []byte(frame.Data)
		kind := effectiveOpenAISSEEventType(data, frame.EventType)
		if !event.IsObject() || (event.Get("type").Exists() && event.Get("type").Type != gjson.String) || (frame.EventType != "" && frame.EventType != kind) {
			return invalid, ""
		}
		response := event.Get("response")
		if kind == "error" || kind == "response.error" || kind == "response.failed" ||
			event.Get("error").Type != gjson.Null || response.Get("error").Type != gjson.Null {
			return astraProbeStreamFailure(data), ""
		}
		if kind == "" || (response.Exists() && !response.IsObject()) {
			return invalid, ""
		}
		terminal := kind == "response.completed" || kind == "response.done"
		if kind == "response.refusal.delta" || kind == "response.refusal.done" || event.Get("part.type").Str == "refusal" {
			return AstraProbeResult{Outcome: "rejected"}, ""
		}
		if normalizeOpenAIUpstreamPolicyReason(response.Get("incomplete_details.reason").Str) != "" {
			return AstraProbeResult{Outcome: "rejected"}, ""
		}
		if !terminal && isUpstreamResponseModelTerminalEvent(kind) {
			return invalid, ""
		}
		// Inspect both declarations: a nested model must not mask a conflicting
		// envelope, and a later correct declaration cannot repair a wrong one.
		for _, obj := range []gjson.Result{event, response} {
			if model := obj.Get("model"); model.Exists() {
				if strings.TrimSpace(model.Str) != astraAffinityTargetModel {
					return invalid, ""
				}
				declared = true
			}
			if obj.Get("incomplete_details").Type != gjson.Null {
				return invalid, ""
			}
			if status := obj.Get("status"); status.Exists() && status.Str != "completed" &&
				(terminal || (status.Str != "in_progress" && status.Str != "queued")) {
				return invalid, ""
			}
		}
		observation.Observe(data, kind)
		switch kind {
		case "response.output_text.delta", "response.output_text.done":
			field, layer := "delta", astraReplyDelta
			if kind == "response.output_text.done" {
				field, layer = "text", astraReplyTextDone
			}
			text := event.Get(field)
			if text.Type != gjson.String {
				return invalid, ""
			}
			answer.add(layer, text.Str)
		case "response.output_item.added", "response.output_item.done", "response.completed", "response.done":
			var items []gjson.Result
			layer := astraReplyItemDone
			if terminal {
				output := response.Get("output")
				if output.Exists() && !output.IsArray() {
					return invalid, ""
				}
				if text := response.Get("output_text"); text.Exists() {
					if text.Type != gjson.String {
						return invalid, ""
					}
					answer.add(astraReplyTerminalText, text.Str)
				}
				items = output.Array()
				layer = astraReplyTerminalMessage
			} else {
				items = []gjson.Result{event.Get("item")}
			}
			for _, item := range items {
				if !item.IsObject() || item.Get("type").Str == "" {
					return invalid, ""
				}
				if item.Get("type").Str == "refusal" {
					return AstraProbeResult{Outcome: "rejected"}, ""
				}
				if item.Get("type").Str != "message" {
					continue
				}
				if role := item.Get("role"); role.Exists() && role.Str != "assistant" {
					return invalid, ""
				}
				added := kind == "response.output_item.added"
				if status := item.Get("status"); status.Exists() && status.Str != "completed" && !(added && status.Str == "in_progress") {
					return invalid, ""
				}
				content := item.Get("content")
				if added && !content.Exists() {
					continue
				}
				if !content.IsArray() {
					return invalid, ""
				}
				for _, part := range content.Array() {
					switch part.Get("type").Str {
					case "refusal":
						return AstraProbeResult{Outcome: "rejected"}, ""
					case "output_text":
						text := part.Get("text")
						if text.Type != gjson.String {
							return invalid, ""
						}
						if !added {
							answer.add(layer, text.Str)
						}
					case "":
						return invalid, ""
					}
				}
			}
			if terminal {
				text := answer.text.String()
				if !response.IsObject() || !declared || strings.TrimSpace(text) == "" {
					return invalid, ""
				}
				return AstraProbeResult{Outcome: "ok", TopP: observation.TopP, SafetyBuffering: observation.SafetyBuffering}, text
			}
		}
	}
}
