package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Opaque stand-ins for scopes already derived by the request layer.
const (
	affinityScopeA = "0fa42b880bbecce351ed9a52c30da5a6"
	affinityScopeB = "a33fc79ec97a43848fa3a1b7305bb919"
)

func completedAffinityResult() *OpenAIForwardResult {
	r := &OpenAIForwardResult{Model: "gpt-6.3-astra", UpstreamResponseModel: "gpt-6.3-astra"}
	r.astra.Completed = true
	return r
}

func requireAstraCandidate(t *testing.T, s *OpenAIGatewayService, scope string, accountID, proxyID int64) {
	t.Helper()
	account, proxy := s.astraCandidate(scope)
	require.Equal(t, accountID, account)
	require.Equal(t, proxyID, proxy)
}

func TestAstraAffinityScopedSuccess(t *testing.T) {
	var s OpenAIGatewayService
	a := &Account{ID: 17, astraAffinity: &astraAffinityRoute{scope: affinityScopeA, proxyID: 41}}
	requireAstraCandidate(t, &s, affinityScopeA, 0, 0)
	s.RememberAstraAffinity(a, completedAffinityResult())
	requireAstraCandidate(t, &s, affinityScopeA, 17, 41)
	for name, scope := range map[string]string{
		"caller":       "f744ea2e8ec449d5aaf3e27726c0e3bb",
		"account":      "9754385e16f445feab337ae6530b7ee0",
		"group":        "e4f391ff3aac4eff99b490ae7c4bd624",
		"conversation": affinityScopeB,
	} {
		t.Run(name, func(t *testing.T) {
			requireAstraCandidate(t, &s, scope, 0, 0)
		})
	}
	require.Equal(t, 1, s.AstraBindingCount(17))
	require.Zero(t, s.AstraBindingCount(18))
}

func TestAstraAffinitySavedAndReusedObservation(t *testing.T) {
	var s OpenAIGatewayService
	for _, status := range []string{"saved", "reused"} {
		route := &astraAffinityRoute{scope: affinityScopeA, proxyID: 41, reused: status == "reused"}
		a := &Account{ID: 17, astraAffinity: route}
		r := completedAffinityResult()
		if route.reused {
			r.Model, r.UpstreamModel = "client-alias", "gpt-6.3-astra"
			r.OpenAIWSMode, r.UpstreamTerminalEvent = true, "response.done"
			r.astra.TopP, r.astra.SafetyBuffering = new(0.5), new(true)
			r.UpstreamHeaders = http.Header{"X-Codex-Turn-State": {"private-marker"}}
		}
		s.RememberAstraAffinity(a, r)
		// Usage recording may happen after the request-local route changes.
		route.proxyID, route.reused = 99, !route.reused
		s.recordCodexRouteObservation(a.ID, upstreamSentModel(r.Model, r.UpstreamModel), r)
		requireAstraCandidate(t, &s, affinityScopeA, 17, 41)
		require.Equal(t, 1, s.AstraBindingCount(17))
		rows := s.CodexRouteObservations()
		require.NotEmpty(t, rows)
		data, err := json.Marshal(rows[0])
		require.NoError(t, err)
		var row map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &row))
		require.JSONEq(t, `"`+status+`"`, string(row["affinity"]))
		require.JSONEq(t, `41`, string(row["proxy_id"]))
		require.NotContains(t, string(data), affinityScopeA)
		require.NotContains(t, string(data), "private-marker")
	}
}

func TestAstraAffinityRejectsUnverifiedTurns(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*OpenAIForwardResult)
	}{
		{"incomplete", func(r *OpenAIForwardResult) { r.astra.Completed = false }},
		{"disconnected", func(r *OpenAIForwardResult) { r.ClientDisconnect = true }},
		{"failed", func(r *OpenAIForwardResult) { r.OpenAIWSMode, r.UpstreamTerminalEvent = true, "response.failed" }},
		{"missing sent model", func(r *OpenAIForwardResult) { r.Model = "" }},
		{"mapped away", func(r *OpenAIForwardResult) { r.UpstreamModel = "gpt-6.2-astra" }},
		{"missing response model", func(r *OpenAIForwardResult) { r.UpstreamResponseModel = "" }},
		{"wrong response model", func(r *OpenAIForwardResult) { r.UpstreamResponseModel = "gpt-6.2-astra" }},
		{"conflict", func(r *OpenAIForwardResult) { r.UpstreamResponseModelConflict = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s OpenAIGatewayService
			a := &Account{ID: 17, astraAffinity: &astraAffinityRoute{scope: affinityScopeA, proxyID: 41}}
			r := completedAffinityResult()
			r.astra.TopP, r.astra.SafetyBuffering = new(1.0), new(false)
			tc.change(r)
			s.RememberAstraAffinity(a, r)
			requireAstraCandidate(t, &s, affinityScopeA, 0, 0)
			require.Zero(t, s.AstraBindingCount(17))
		})
	}
}

func TestAstraAffinityRequiresScopedRoute(t *testing.T) {
	var s OpenAIGatewayService
	for _, route := range []*astraAffinityRoute{nil, {proxyID: 41}} {
		a := &Account{ID: 17, astraAffinity: route}
		r := completedAffinityResult()
		s.RememberAstraAffinity(a, r)
		require.Zero(t, s.AstraBindingCount(17))
		requireAstraCandidate(t, &s, "", 0, 0)
		s.recordCodexRouteObservation(a.ID, r.Model, r)
		rows := s.CodexRouteObservations()
		require.NotEmpty(t, rows)
		data, err := json.Marshal(rows[0])
		require.NoError(t, err)
		require.NotContains(t, string(data), `"affinity"`)
		require.NotContains(t, string(data), `"proxy_id"`)
	}
}

func TestAstraAffinityClearPerAccount(t *testing.T) {
	var s OpenAIGatewayService
	const other = "de0bb1be59f54227ac87d5a4adb67c3c"
	for _, scope := range []string{affinityScopeA, affinityScopeB} {
		a := &Account{ID: 17, astraAffinity: &astraAffinityRoute{scope: scope, proxyID: 41}}
		s.RememberAstraAffinity(a, completedAffinityResult())
	}
	b := &Account{ID: 18, astraAffinity: &astraAffinityRoute{scope: other, proxyID: 42}}
	s.RememberAstraAffinity(b, completedAffinityResult())
	require.Equal(t, 2, s.AstraBindingCount(17))
	s.ClearAstraBindings(17)
	require.Zero(t, s.AstraBindingCount(17))
	requireAstraCandidate(t, &s, affinityScopeA, 0, 0)
	requireAstraCandidate(t, &s, affinityScopeB, 0, 0)
	require.Equal(t, 1, s.AstraBindingCount(18))
	requireAstraCandidate(t, &s, other, 18, 42)
}

func TestAstraAffinityExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s OpenAIGatewayService
		a := &Account{ID: 17, astraAffinity: &astraAffinityRoute{scope: affinityScopeA, proxyID: 41}}
		s.RememberAstraAffinity(a, completedAffinityResult())
		time.Sleep(openaiStickySessionTTL + time.Nanosecond)
		requireAstraCandidate(t, &s, affinityScopeA, 0, 0)
		require.Zero(t, s.AstraBindingCount(17))
	})
}

func TestAstraAffinityBounded(t *testing.T) {
	var s OpenAIGatewayService
	for i := 0; i <= 1024; i++ {
		route := &astraAffinityRoute{scope: fmt.Sprintf("%032x", i+1), proxyID: 41}
		s.RememberAstraAffinity(&Account{ID: 17, astraAffinity: route}, completedAffinityResult())
	}
	require.Contains(t, []int{256, 1024}, s.AstraBindingCount(17))
	requireAstraCandidate(t, &s, fmt.Sprintf("%032x", 1025), 17, 41)
}
