package service

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUpstreamResponseModelObserver_ObserveOpenAI_AstraScalars(t *testing.T) {
	var observer upstreamResponseModelObserver
	observer.ObserveOpenAI([]byte(`{
		"type":"response.created", "top_p":1, "safety_buffering":false, "response":{}
	}`), "response.created")
	observer.ObserveOpenAI([]byte(`{
		"type":"response.completed",
		"response":{"model":"gpt-6.3-astra","usage":{"output_tokens_details":{"reasoning_tokens":0}}}
	}`), "response.completed")
	require.Equal(t, "gpt-6.3-astra", observer.Model())

	got, err := json.Marshal(observer.astra)
	require.NoError(t, err)
	require.JSONEq(t, `{"top_p":1,"safety_buffering":false,"reasoning_tokens":0,"completed":true}`, string(got))
}

func TestAstraObservation_StreamAndAttemptIsolation(t *testing.T) {
	c := &gin.Context{}
	require.Zero(t, observedAstra(nil))
	require.Zero(t, observedAstra(c))
	observer := beginUpstreamResponseModelObservation(c)
	observeOpenAISSEBody(observer, `data: {"type":"response.created","response":{"model":"gpt-6.3-astra","top_p":0.5}}

data: {"type":"response.in_progress","response":{"status":"in_progress","top_p":0.75}}

data: {"type":"response.output_text.delta","safety_buffering":false,"delta":"text"}

`)
	partial := observedAstra(c)
	require.False(t, partial.Completed)
	require.Equal(t, 0.75, *partial.TopP)
	require.False(t, *partial.SafetyBuffering)
	require.Nil(t, partial.ReasoningTokens)
	observer.ObserveOpenAI([]byte(`{"response":{"top_p":1,"usage":{"output_tokens_details":{"reasoning_tokens":42}}}}`), "response.done")
	got := observedAstra(c)
	require.True(t, got.Completed)
	require.Equal(t, 1.0, *got.TopP)
	require.False(t, *got.SafetyBuffering)
	require.Equal(t, int64(42), *got.ReasoningTokens)
	*got.TopP, *got.SafetyBuffering, *got.ReasoningTokens = 0, true, 0
	require.Equal(t, 1.0, *observer.astra.TopP)
	require.False(t, *observer.astra.SafetyBuffering)
	require.Equal(t, int64(42), *observer.astra.ReasoningTokens)

	next := beginUpstreamResponseModelObservation(c)
	require.Zero(t, observedAstra(c))
	next.ObserveOpenAI([]byte(`{"model":"gpt-6.3-astra","status":"completed","top_p":0,"error":null}`), "")
	body, err := json.Marshal(observedAstra(c))
	require.NoError(t, err)
	require.JSONEq(t, `{"top_p":0,"safety_buffering":null,"reasoning_tokens":null,"completed":true}`, string(body))
}

func TestAstraObservation_ExplicitCompletion(t *testing.T) {
	for _, tc := range []struct{ event, payload string }{
		{"", `{"model":"gpt-6.3-astra","top_p":1}`},
		{"", `{"status":"in_progress"}`},
		{"", `{"status":"completed","error":{"message":"failed"}}`},
		{"response.created", `{"response":{"status":"completed"}}`},
		{"response.failed", `{"response":{"status":"completed"}}`},
		{"response.incomplete", `{}`},
		{"response.cancelled", `{}`},
		{"response.done", `{"response":{"status":"failed"}}`},
		{"response.completed", `{"response":{"status":"incomplete"}}`},
		{"response.completed", `{"type":"response.failed"}`},
		{"response.completed", `{"response":{"error":{"code":"x"}}}`},
		{"response.completed", `{"top_p":1,"safety_buffering":false`},
		{"response.done", `null`},
		{"response.done", `[DONE]`},
	} {
		var a openai.AstraObservation
		a.Observe([]byte(tc.payload), tc.event)
		require.False(t, a.Completed, "%s: %s", tc.event, tc.payload)
	}
	var a openai.AstraObservation
	a.Observe([]byte(`{"type":"response.failed"}`), "")
	a.Observe([]byte(`{"type":"response.done"}`), "")
	require.False(t, a.Completed)
	var scalars openai.AstraObservation
	scalars.Observe([]byte(`{"top_p":"1","safety_buffering":"false","usage":{"output_tokens_details":{"reasoning_tokens":1.5}}}`), "response.created")
	require.Zero(t, scalars)
	scalars.Observe([]byte(`{"type":"response.completed","response":{"safety_buffering":true,"usage":{"output_tokens_details":{"reasoning_tokens":7}}}}`), "")
	require.True(t, scalars.Completed)
	require.True(t, *scalars.SafetyBuffering)
	require.Equal(t, int64(7), *scalars.ReasoningTokens)
}

func TestCodexRouteObservations_Admission(t *testing.T) {
	const model = "gpt-6.3-astra"
	var s OpenAIGatewayService
	empty, err := json.Marshal(s.CodexRouteObservations())
	require.NoError(t, err)
	require.Equal(t, "[]", string(empty))
	for _, tc := range []struct {
		sent, response, terminal string
		completed, conflict      bool
	}{
		{"", model, "", true, false},
		{model, "", "", true, false},
		{"gpt-6.2-astra", model, "", true, false},
		{model, "gpt-6.2-astra", "", true, false},
		{"gpt-6.2-astra", "gpt-6.2-astra", "", true, false},
		{model, model, "", false, false},
		{model, model, "", true, true},
		{model, model, "response.failed", true, false},
	} {
		s.recordCodexRouteObservation(1, tc.sent, &OpenAIForwardResult{
			UpstreamResponseModel: tc.response, UpstreamResponseModelConflict: tc.conflict,
			OpenAIWSMode: true, UpstreamTerminalEvent: tc.terminal,
			astra: openai.AstraObservation{Completed: tc.completed},
		})
	}
	require.Empty(t, s.CodexRouteObservations())
	for _, tc := range []struct {
		payload string
		matched bool
	}{
		{`{"status":"completed","top_p":1}`, false},
		{`{"status":"completed","safety_buffering":false}`, false},
		{`{"status":"completed","top_p":1,"safety_buffering":true}`, false},
		{`{"status":"completed","top_p":0,"safety_buffering":false}`, false},
		{`{"status":"completed","top_p":1,"safety_buffering":false}`, true},
	} {
		r := &OpenAIForwardResult{UpstreamResponseModel: model, ResponseHeaders: http.Header{"x-codex-turn-state": {"opaque"}}}
		r.astra.Observe([]byte(tc.payload), "")
		s.recordCodexRouteObservation(1, model, r)
		row := s.CodexRouteObservations()[0]
		require.Equal(t, tc.matched, row.Matched)
		require.True(t, row.TurnStatePresent)
		require.Equal(t, "http", row.Transport)
	}
}

func TestCodexRouteObservations_OnceAndScalarOnly(t *testing.T) {
	var s OpenAIGatewayService
	r := &OpenAIForwardResult{
		RequestID: "request-private", ResponseID: "response-private",
		UpstreamResponseModel: "gpt-6.3-astra", OpenAIWSMode: true, UpstreamTerminalEvent: "response.done",
		UpstreamHeaders: http.Header{"X-Codex-Turn-State": {"opaque"}, "X-Other": {"private"}},
	}
	r.astra.Observe([]byte(`{"response":{"id":"private","output":["private"],"top_p":1,"safety_buffering":false,"usage":{"output_tokens_details":{"reasoning_tokens":0}}}}`), "response.done")
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			s.recordCodexRouteObservation(17, "gpt-6.3-astra", r)
			_ = s.CodexRouteObservations()
		})
	}
	wg.Wait()
	*r.astra.TopP, *r.astra.SafetyBuffering, *r.astra.ReasoningTokens = 0, true, 1
	rows := s.CodexRouteObservations()
	require.Len(t, rows, 1)
	require.False(t, rows[0].ObservedAt.IsZero())
	data, err := json.Marshal(rows[0])
	require.NoError(t, err)
	require.JSONEq(t, `{"observed_at":"`+rows[0].ObservedAt.Format(time.RFC3339Nano)+`","account_id":17,"model":"gpt-6.3-astra","transport":"ws","top_p":1,"safety_buffering":false,"reasoning_tokens":0,"turn_state_present":true,"matched":true}`, string(data))
	*rows[0].TopP, *rows[0].SafetyBuffering, *rows[0].ReasoningTokens = 0, true, 1
	again, err := json.Marshal(s.CodexRouteObservations()[0])
	require.NoError(t, err)
	require.JSONEq(t, string(data), string(again))
}

func TestCodexRouteObservations_BoundedNewestFirst(t *testing.T) {
	var s OpenAIGatewayService
	require.Equal(t, 256, CodexRouteObservationCapacity)
	var first *OpenAIForwardResult
	for id := int64(1); id <= 513; id++ {
		r := &OpenAIForwardResult{UpstreamResponseModel: "gpt-6.3-astra", astra: openai.AstraObservation{Completed: true}}
		if id == 1 {
			first = r
		}
		s.recordCodexRouteObservation(id, "gpt-6.3-astra", r)
	}
	s.recordCodexRouteObservation(1, "gpt-6.3-astra", first)
	rows := s.CodexRouteObservations()
	require.Len(t, rows, 256)
	for i, row := range rows {
		require.Equal(t, int64(513-i), row.AccountID)
		require.False(t, row.TurnStatePresent)
		require.False(t, row.Matched)
		require.Nil(t, row.TopP)
		require.Nil(t, row.SafetyBuffering)
		require.Nil(t, row.ReasoningTokens)
	}
}
