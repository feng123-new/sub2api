package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

const (
	astraChatProxy = "socks5://selected.invalid:1080"
	astraChatEnd   = `data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","status":"completed"}}` + "\n\n"
	astraChatOK    = `data: {"type":"response.output_text.delta","delta":"next"}` + "\n\n" + astraChatEnd
)

func newAstraChatTransport(upstream *httpUpstreamRecorder) *AccountTestService {
	return &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}, openaiGatewayService: &OpenAIGatewayService{}}
}

func requireAstraChatHeaders(t *testing.T, req *http.Request) {
	t.Helper()
	require.Equal(t, http.MethodPost, req.Method)
	require.Equal(t, HTTPUpstreamProfileOpenAI, HTTPUpstreamProfileFromContext(req.Context()))
	for name := range req.Header {
		for _, alias := range explicitOpenAIHeaderSessionNames {
			require.False(t, strings.EqualFold(name, alias), "session header %s", name)
		}
		switch strings.ToLower(name) {
		case "conversation-id", "x-codex-window-id", "x-codex-turn-state", "x-codex-turn-metadata":
			t.Fatalf("unexpected conversation or turn header %s", name)
		}
	}
}

func TestAstraChatTransportProbeAndContinue(t *testing.T) {
	const first = `data: {"type":"response.created","response":{"id":"private-id","model":"gpt-6.3-astra","top_p":0.75}}

data: {"type":"response.reasoning_summary_text.delta","delta":"private-reasoning"}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello","safety_buffering":false}

data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":" world"}

data: {"type":"response.output_text.done","output_index":0,"content_index":0,"text":"hello world"}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","id":"private-item","content":[{"type":"output_text","text":"hello world"}]}}

data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","status":"completed","id":"private-id","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello world"}]}],"output_text":"hello world","usage":{"output_tokens":2}}}

`
	a := newAstraTransportAccount()
	up := &httpUpstreamRecorder{responses: []*http.Response{
		astraTransportResponse(http.StatusOK, first),
		astraTransportResponse(http.StatusOK, astraChatOK),
	}}
	svc := newAstraChatTransport(up)
	result, reply := svc.ProbeAstraWithReply(t.Context(), a)
	require.Len(t, up.requests, 1, "capture the existing hi response without another request")
	require.Equal(t, astraChatProxy, up.lastProxyURL)
	require.Equal(t, AstraProbeResult{Outcome: "ok", TopP: new(0.75), SafetyBuffering: new(false)}, result)
	require.Equal(t, "hello world", reply)

	history := []AstraChatTurn{
		{Message: "hi", Reply: reply, ProxyID: 41, TopP: result.TopP, SafetyBuffering: result.SafetyBuffering, At: time.Unix(123, 0)},
		{Message: "second question", Reply: "second\nanswer", ProxyID: 41, At: time.Unix(456, 0)},
	}
	before, err := json.Marshal(history)
	require.NoError(t, err)
	result, reply = svc.ContinueAstraChat(t.Context(), a, false, history, `third "question"`)
	require.Len(t, up.requests, 2)
	require.Equal(t, astraChatProxy, up.lastProxyURL)
	require.Equal(t, AstraProbeResult{Outcome: "ok"}, result)
	require.Equal(t, "next", reply)
	after, err := json.Marshal(history)
	require.NoError(t, err)
	require.Equal(t, before, after, "transport must not write credentials or response data into caller history")

	// Compare the entire payload, including each content item: no credentials,
	// tools, proxy/observation metadata, frame IDs or previous_response_id.
	instructions, err := json.Marshal(openai.DefaultInstructions)
	require.NoError(t, err)
	prefix := `{"model":"gpt-6.3-astra","stream":true,"store":false,"instructions":` + string(instructions) + `,"input":[`
	const hi = `{"role":"user","content":[{"type":"input_text","text":"hi"}]}`
	require.JSONEq(t, prefix+hi+`]}`, string(up.bodies[0]))
	require.JSONEq(t, prefix+hi+`,
		{"role":"assistant","content":[{"type":"output_text","text":"hello world"}]},
		{"role":"user","content":[{"type":"input_text","text":"second question"}]},
		{"role":"assistant","content":[{"type":"output_text","text":"second\nanswer"}]},
		{"role":"user","content":[{"type":"input_text","text":"third \"question\""}]}
	]}`, string(up.bodies[1]))
	for _, req := range up.requests {
		requireAstraChatHeaders(t, req)
		require.Equal(t, chatgptCodexAPIURL, req.URL.String())
		require.Equal(t, "Bearer synthetic-token", req.Header.Get("Authorization"))
		require.Equal(t, "synthetic-org", req.Header.Get("Chatgpt-Account-Id"))
	}
	require.Zero(t, svc.openaiGatewayService.AstraBindingCount(a.ID))
	require.Empty(t, svc.openaiGatewayService.CodexRouteObservations())
	require.Nil(t, a.astraAffinity)
}

func TestAstraChatTransportExplicitDirect(t *testing.T) {
	a := newAstraTransportAccount()
	a.Type = AccountTypeAPIKey
	a.Credentials = map[string]any{
		"api_key": "synthetic-key", credKeyHeaderOverrideEnabled: true,
		credKeyHeaderOverrides: map[string]any{
			"SeSsIoN-Id": "private-session", "Conversation-Id": "private-conversation",
			"X-Codex-Window-Id": "private-window", "X-Codex-Turn-State": "private-state",
			"X-Codex-Turn-Metadata": "private-metadata", "X-Probe-Fixture": "configured",
		},
	}
	up := &httpUpstreamRecorder{responses: []*http.Response{
		astraTransportResponse(http.StatusOK, astraChatOK),
		astraTransportResponse(http.StatusOK, astraChatOK),
	}}
	svc := newAstraChatTransport(up)
	got, reply := svc.ProbeAstraWithReply(t.Context(), a)
	require.Equal(t, AstraProbeResult{Outcome: "ok"}, got)
	require.Equal(t, "next", reply)
	require.Len(t, up.requests, 1)
	require.Equal(t, astraChatProxy, up.lastProxyURL)

	a.ProxyID, a.Proxy = nil, nil
	history := []AstraChatTurn{{Message: "hi", Reply: reply, ProxyID: 41}}
	got, reply = svc.ContinueAstraChat(t.Context(), a, true, history, "again")
	require.Equal(t, AstraProbeResult{Outcome: "ok"}, got)
	require.Equal(t, "next", reply)
	require.Len(t, up.requests, 2)
	require.Empty(t, up.lastProxyURL, "a prior turn cannot select the current route")
	for _, req := range up.requests {
		requireAstraChatHeaders(t, req)
		require.Equal(t, openaiPlatformAPIURL, req.URL.String())
		require.Equal(t, "Bearer synthetic-key", req.Header.Get("Authorization"))
		require.Equal(t, []string{"configured"}, req.Header["x-probe-fixture"])
	}
	require.JSONEq(t, `{"model":"gpt-6.3-astra","stream":true,"input":[
		{"role":"user","content":[{"type":"input_text","text":"hi"}]},
		{"role":"assistant","content":[{"type":"output_text","text":"next"}]},
		{"role":"user","content":[{"type":"input_text","text":"again"}]}
	]}`, string(up.lastBody))
}

func TestAstraChatTransportRejectsInvalidRoutes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		direct bool
		change func(*Account)
	}{
		{"direct with proxy", true, func(*Account) {}},
		{"direct with ID only", true, func(a *Account) { a.Proxy = nil }},
		{"direct with proxy only", true, func(a *Account) { a.ProxyID = nil }},
		{"implicit direct", false, func(a *Account) { a.ProxyID, a.Proxy = nil, nil }},
		{"unresolved", false, func(a *Account) { a.Proxy = nil }},
		{"missing ID", false, func(a *Account) { a.ProxyID = nil }},
		{"mismatch", false, func(a *Account) { a.Proxy.ID++ }},
		{"inactive", false, func(a *Account) { a.Proxy.Status = "inactive" }},
		{"expired", false, func(a *Account) { a.Proxy.ExpiresAt = new(time.Unix(1, 0)) }},
		{"invalid port", false, func(a *Account) { a.Proxy.Port = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAstraTransportAccount()
			tc.change(a)
			up := &httpUpstreamRecorder{err: errors.New("unexpected request")}
			svc := newAstraChatTransport(up)
			history := []AstraChatTurn{{Message: "hi", Reply: "hello", ProxyID: 41}}
			got, reply := svc.ContinueAstraChat(t.Context(), a, tc.direct, history, "again")
			require.Equal(t, AstraProbeResult{Outcome: "unavailable"}, got)
			require.Empty(t, reply)
			if !tc.direct {
				got, reply = svc.ProbeAstraWithReply(t.Context(), a)
				require.Equal(t, AstraProbeResult{Outcome: "unavailable"}, got)
				require.Empty(t, reply)
			}
			require.Empty(t, up.requests)
		})
	}
}

func TestAstraChatTransportVisibleReply(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"ha"}` + "\n\n"
	const done = `data: {"type":"response.output_text.done","text":"haha"}` + "\n\n"
	const item = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"haha"}]}`
	const terminal = `data: {"type":"response.completed","response":{"status":"completed","model":"gpt-6.3-astra","output":[{"type":"reasoning","summary":[{"text":"private"}]},{"type":"function_call","arguments":"private"},` + item + `]}}`
	for _, tc := range []struct{ name, body string }{
		{"repeated deltas are real text", delta + delta + astraChatEnd},
		{"text done only", done + astraChatEnd},
		{"item done only", `data: {"type":"response.output_item.done","item":` + item + `}` + "\n\n" + astraChatEnd},
		{"terminal message only", terminal},
		{"terminal text only", `data: {"type":"response.done","response":{"model":"gpt-6.3-astra","status":"completed","output_text":"haha"}}`},
		{"delta and done", delta + delta + done + astraChatEnd},
		{"delta and terminal", delta + delta + terminal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := &httpUpstreamRecorder{resp: astraTransportResponse(http.StatusOK, tc.body)}
			a := newAstraTransportAccount()
			a.ProxyID, a.Proxy = nil, nil
			history := []AstraChatTurn{{Message: "hi", Reply: "hello", ProxyID: 41}}
			got, reply := newAstraChatTransport(up).ContinueAstraChat(t.Context(), a, true, history, "again")
			require.Equal(t, AstraProbeResult{Outcome: "ok"}, got)
			require.Equal(t, "haha", reply)
			require.Len(t, up.requests, 1)
			require.Empty(t, up.lastProxyURL)
		})
	}
}

func TestAstraChatTransportReplyLimit(t *testing.T) {
	for _, n := range []int{4093, 4094, 4096} {
		prefix := strings.Repeat("a", n)
		body := `data: {"type":"response.output_text.delta","delta":"` + prefix + `"}` + "\n\n" +
			`data: {"type":"response.output_text.delta","delta":"\u754cend"}` + "\n\n" + astraChatEnd
		up := &httpUpstreamRecorder{resp: astraTransportResponse(http.StatusOK, body)}
		got, reply := newAstraChatTransport(up).ProbeAstraWithReply(t.Context(), newAstraTransportAccount())
		require.Equal(t, AstraProbeResult{Outcome: "ok"}, got)
		require.True(t, utf8.ValidString(reply))
		require.LessOrEqual(t, len(reply), 4096)
		if n == 4093 {
			prefix += "\u754c"
		}
		require.Equal(t, prefix, reply)
	}
}

func TestAstraChatTransportDiscardsUnverifiedReply(t *testing.T) {
	const partial = `data: {"type":"response.output_text.delta","delta":"private-partial","top_p":0.75,"safety_buffering":true}` + "\n\n"
	const refused = `data: {"type":"response.refusal.done","refusal":"private-refusal"}` + "\n\n"
	for _, tc := range []struct {
		name          string
		status        int
		body, outcome string
	}{
		{"network failure", 0, "", "network"},
		{"HTTP failure", 503, astraChatOK, "upstream"},
		{"missing terminal", 200, partial, "invalid_response"},
		{"malformed", 200, partial + "data: {broken\n\n" + astraChatEnd, "invalid_response"},
		{"missing model", 200, partial + `data: {"type":"response.done","response":{"status":"completed"}}`, "invalid_response"},
		{"wrong model", 200, partial + strings.ReplaceAll(astraChatEnd, "gpt-6.3-astra", "other"), "invalid_response"},
		{"incomplete", 200, partial + `data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","status":"incomplete"}}`, "invalid_response"},
		{"failed", 200, partial + `data: {"type":"response.failed","response":{"error":{"message":"private-error"}}}` + "\n\n" + astraChatEnd, "invalid_response"},
		{"rate limited", 200, partial + `data: {"type":"error","status":429}`, "rate_limited"},
		{"refused", 200, partial + refused + astraChatEnd, "rejected"},
		{"refusal after reply limit", 200, strings.Replace(partial, "private-partial", strings.Repeat("x", 5000), 1) + refused + astraChatEnd, "rejected"},
		{"terminal refusal", 200, partial + `data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"private"}]}]}}`, "rejected"},
		{"reasoning only", 200, `data: {"type":"response.reasoning_summary_text.delta","delta":"private"}` + "\n\n" + astraChatEnd, "invalid_response"},
	} {
		for _, method := range []string{"probe", "continue"} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				up := &httpUpstreamRecorder{}
				if tc.status == 0 {
					up.err = errors.New("synthetic proxy failure")
				} else {
					up.resp = astraTransportResponse(tc.status, tc.body)
				}
				svc := newAstraChatTransport(up)
				a := newAstraTransportAccount()
				var got AstraProbeResult
				var reply string
				if method == "probe" {
					got, reply = svc.ProbeAstraWithReply(t.Context(), a)
				} else {
					history := []AstraChatTurn{{Message: "hi", Reply: "hello", ProxyID: 41}}
					got, reply = svc.ContinueAstraChat(t.Context(), a, false, history, "again")
				}
				require.Empty(t, reply)
				require.Equal(t, AstraProbeResult{Outcome: tc.outcome}, got)
				require.Len(t, up.requests, 1, "no retry or direct fallback")
				require.Equal(t, astraChatProxy, up.lastProxyURL)
			})
		}
	}
}
