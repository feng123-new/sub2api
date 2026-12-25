package service

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/stretchr/testify/require"
)

// The monitor has already selected the allowed proxy. No session is needed to use it.
func newAstraTransportAccount() *Account {
	proxy := &Proxy{ID: 41, Protocol: "socks5", Host: "selected.invalid", Port: 1080,
		Status: StatusActive, FallbackMode: FallbackModeDirect}
	return &Account{
		ID: 17, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Schedulable: true, Concurrency: 2, ProxyID: new(int64(41)), Proxy: proxy,
		Credentials: map[string]any{"access_token": "synthetic-token", "chatgpt_account_id": "synthetic-org"},
	}
}

func astraTransportResponse(status int, body string) *http.Response {
	contentType := "text/event-stream"
	if status != http.StatusOK {
		contentType = "application/json"
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {contentType}, "X-Request-Id": {"private-request-id"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func checkAstraTransport(t *testing.T, account *Account, upstream *httpUpstreamRecorder, want AstraProbeResult) {
	t.Helper()
	gateway := &OpenAIGatewayService{}
	svc := &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}, openaiGatewayService: gateway}
	got := svc.ProbeAstra(t.Context(), account)
	if want.Outcome == "unavailable" {
		require.Len(t, upstream.requests, 0)
	} else {
		require.Len(t, upstream.requests, 1, "exactly one attempt, including on proxy and auth failures")
		require.Equal(t, "socks5://selected.invalid:1080", upstream.lastProxyURL)
	}
	// Compare the entire result: no upstream text, IDs, credentials or error details.
	require.Equal(t, want, got)
	require.Empty(t, gateway.CodexRouteObservations())
	require.Zero(t, gateway.AstraBindingCount(account.ID))
	require.Nil(t, account.astraAffinity)
}

func TestProbeAstraAccountRequest(t *testing.T) {
	const body = `data: {"type":"response.created","response":{"model":"gpt-6.3-astra","top_p":1}}

data: {"type":"response.output_text.delta","delta":"private-answer","safety_buffering":false}

data: {"type":"response.completed","response":{"id":"private-response-id","status":"completed","model":"gpt-6.3-astra","usage":{"output_tokens":3}}}

`
	for _, tc := range []struct {
		name, baseURL, endpoint string
		isOAuth                 bool
	}{
		{"OAuth", "", chatgptCodexAPIURL, true},
		{"platform API key", "", openaiPlatformAPIURL, false},
		{"compatible API key", "https://provider.invalid/v1", "https://provider.invalid/v1/responses", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAstraTransportAccount()
			if !tc.isOAuth {
				account.Type = AccountTypeAPIKey
				account.Credentials = map[string]any{
					"api_key": "synthetic-key", "base_url": tc.baseURL,
					credKeyHeaderOverrideEnabled: true,
					credKeyHeaderOverrides:       map[string]any{"X-Probe-Fixture": "configured"},
				}
			}
			upstream := &httpUpstreamRecorder{resp: astraTransportResponse(http.StatusOK, body)}
			checkAstraTransport(t, account, upstream, AstraProbeResult{Outcome: "ok", TopP: new(1.0), SafetyBuffering: new(false)})
			req := upstream.lastReq
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, tc.endpoint, req.URL.String())
			require.Equal(t, HTTPUpstreamProfileOpenAI, HTTPUpstreamProfileFromContext(req.Context()))
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))
			for name := range req.Header {
				for _, session := range explicitOpenAIHeaderSessionNames {
					require.False(t, strings.EqualFold(name, session), "unexpected session header %s", name)
				}
				require.False(t, strings.EqualFold(name, openAICodexTurnStateHeader))
			}
			payload := map[string]any{
				"model": "gpt-6.3-astra", "stream": true,
				"input": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "hi"}}}},
			}
			if tc.isOAuth || tc.baseURL != "" {
				payload["instructions"] = openai.DefaultInstructions
			}
			if tc.isOAuth {
				payload["store"] = false
				require.Equal(t, "Bearer synthetic-token", req.Header.Get("Authorization"))
				require.Equal(t, "synthetic-org", req.Header.Get("Chatgpt-Account-Id"))
				require.Equal(t, "text/event-stream", req.Header.Get("Accept"))
				require.Equal(t, "responses=experimental", req.Header.Get("OpenAI-Beta"))
			} else {
				require.Equal(t, "Bearer synthetic-key", req.Header.Get("Authorization"))
				require.Equal(t, []string{"configured"}, req.Header["x-probe-fixture"])
				if tc.baseURL == "" {
					require.Empty(t, req.Header.Get("Originator"))
					require.Empty(t, req.Header.Get("OpenAI-Beta"))
				}
			}
			want, err := json.Marshal(payload)
			require.NoError(t, err)
			require.JSONEq(t, string(want), string(upstream.lastBody))
		})
	}
}

func TestProbeAstraResponsesStream(t *testing.T) {
	const created = `data: {"type":"response.created","response":{"model":"gpt-6.3-astra","status":"in_progress"}}` + "\n\n"
	const delta = `data: {"type":"response.output_text.delta","delta":"private-answer"}` + "\n\n"
	const completed = `data: {"type":"response.completed","response":{"status":"completed","model":"gpt-6.3-astra"}}` + "\n\n"
	const done = `data: {"type":"response.done","response":{"status":"completed"}}` + "\n\n"
	ok := AstraProbeResult{Outcome: "ok"}
	invalid := AstraProbeResult{Outcome: "invalid_response"}
	for _, tc := range []struct {
		name, body string
		want       AstraProbeResult
	}{
		{"terminal text without scalars", `data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"private-answer"}]}]}}`, ok},
		{"declared on creation", created + delta + done, ok},
		{"passive scalars do not gate success", created + delta + `data: {"type":"response.completed","response":{"status":"completed","top_p":0.75,"safety_buffering":true}}` + "\n\n", AstraProbeResult{Outcome: "ok", TopP: new(0.75), SafetyBuffering: new(true)}},
		{"zero is present", `data: {"type":"response.output_text.delta","delta":"text","top_p":0}` + "\n\n" + completed, AstraProbeResult{Outcome: "ok", TopP: new(0.0)}},
		{"missing declaration", delta + done, invalid},
		{"wrong model", delta + strings.ReplaceAll(completed, "gpt-6.3-astra", "gpt-6.2-astra"), invalid},
		{"conflict before correct terminal", strings.ReplaceAll(created, "gpt-6.3-astra", "other") + delta + completed, invalid},
		{"conflict in terminal", created + delta + strings.ReplaceAll(completed, "gpt-6.3-astra", "other"), invalid},
		{"conflict within frame", delta + `data: {"type":"response.completed","model":"other","response":{"model":"gpt-6.3-astra","status":"completed"}}` + "\n\n", invalid},
		{"EOF before terminal", created + delta, invalid},
		{"DONE is not completion", created + delta + "data: [DONE]\n\n", invalid},
		{"incomplete terminal", created + delta + `data: {"type":"response.completed","response":{"status":"incomplete"}}` + "\n\n", invalid},
		{"incomplete details", created + delta + `data: {"type":"response.done","response":{"status":"completed","incomplete_details":{"reason":"max_output_tokens"}}}` + "\n\n", invalid},
		{"failure before done", created + delta + `data: {"type":"response.failed","response":{"error":{"message":"private-error"}}}` + "\n\n" + done, invalid},
		{"malformed frame", created + delta + "data: {broken\n\n" + completed, invalid},
		{"no output", completed, invalid},
		{"blank output", `data: {"type":"response.output_text.delta","delta":"  "}` + "\n\n" + completed, invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: astraTransportResponse(http.StatusOK, tc.body)}
			checkAstraTransport(t, newAstraTransportAccount(), upstream, tc.want)
		})
	}
}

func TestProbeAstraStreamRejectionStops(t *testing.T) {
	const completed = `data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","status":"completed","output_text":"ok"}}` + "\n\n"
	for _, tc := range []struct {
		name, frame, outcome string
	}{
		{"untyped rate limit", `data: {"error":{"status":429,"code":"rate_limit_exceeded"}}`, "rate_limited"},
		{"nested untyped forbidden", `data: {"response":{"error":{"status":403}}}`, "rejected"},
		{"typed rate limit", `data: {"type":"error","status":429}`, "rate_limited"},
		{"wrapped rate limit", `data: {"type":"response.failed","status":503,"response":{"error":{"code":"rate_limit_exceeded"}}}`, "rate_limited"},
		{"wrapped auth failure", `data: {"type":"error","status":502,"error":{"code":"invalid_api_key"}}`, "rejected"},
		{"policy refusal", `data: {"type":"response.refusal.delta","delta":"refused"}`, "rejected"},
		{"ordinary delta", `data: {"type":"response.output_text.delta","delta":"invalid_api_key rate_limit_exceeded"}`, "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.frame + "\n\n" + completed
			upstream := &httpUpstreamRecorder{resp: astraTransportResponse(http.StatusOK, body)}
			checkAstraTransport(t, newAstraTransportAccount(), upstream, AstraProbeResult{Outcome: tc.outcome})
		})
	}
}

func TestProbeAstraFailuresDoNotRetry(t *testing.T) {
	for _, tc := range []struct {
		status  int
		outcome string
	}{
		{http.StatusTooManyRequests, "rate_limited"},
		{http.StatusUnauthorized, "rejected"},
		{http.StatusForbidden, "rejected"},
		{http.StatusBadRequest, "rejected"},
		{http.StatusInternalServerError, "upstream"},
		{http.StatusServiceUnavailable, "upstream"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			resp := astraTransportResponse(tc.status, `{"error":{"message":"private-error synthetic-token"}}`)
			resp.Header.Set("Retry-After", "1")
			checkAstraTransport(t, newAstraTransportAccount(), &httpUpstreamRecorder{resp: resp}, AstraProbeResult{Outcome: tc.outcome})
		})
	}
	t.Run("proxy failure never falls back to direct", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{err: errors.New("dial proxy selected.invalid:1080: private-network-detail")}
		checkAstraTransport(t, newAstraTransportAccount(), upstream, AstraProbeResult{Outcome: "network"})
	})
}

func TestProbeAstraUnavailableBeforeTransport(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Account)
	}{
		{"unresolved proxy", func(a *Account) { a.Proxy = nil }},
		{"missing proxy ID", func(a *Account) { a.ProxyID = nil }},
		{"different proxy", func(a *Account) { a.Proxy.ID++ }},
		{"inactive proxy", func(a *Account) { a.Proxy.Status = "inactive" }},
		{"expired proxy", func(a *Account) { a.Proxy.ExpiresAt = new(time.Unix(1, 0)) }},
		{"shadow", func(a *Account) { a.ParentAccountID = new(int64(9)) }},
		{"other platform", func(a *Account) { a.Platform = PlatformAnthropic }},
		{"missing OAuth token", func(a *Account) { delete(a.Credentials, "access_token") }},
		{"missing API key", func(a *Account) { a.Type = AccountTypeAPIKey; a.Credentials = nil }},
		{"mapped away", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"gpt-6.3-astra": "gpt-5.4"} }},
		{"model not allowed", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "gpt-5.4"} }},
		{"chat only", func(a *Account) {
			a.Type = AccountTypeAPIKey
			a.Credentials = map[string]any{"api_key": "synthetic-key", "base_url": "https://provider.invalid/v1"}
			a.Extra = map[string]any{openai_compat.ExtraKeyResponsesSupported: false}
		}},
		{"invalid base URL", func(a *Account) {
			a.Type = AccountTypeAPIKey
			a.Credentials = map[string]any{"api_key": "synthetic-key", "base_url": "file:///invalid"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAstraTransportAccount()
			tc.change(account)
			upstream := &httpUpstreamRecorder{err: errors.New("unexpected transport call")}
			checkAstraTransport(t, account, upstream, AstraProbeResult{Outcome: "unavailable"})
		})
	}
}
