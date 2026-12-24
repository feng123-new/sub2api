package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestProvideOpenAIGatewayService_CodexTicketHistoryOnly(t *testing.T) {
	const model = "gpt-6-astra"
	ctx := context.Background()
	account := ticketTestAccount(41)
	account.Status = StatusActive
	repo := &codexTicketQuotaRepo{account: *account}
	history := &codexTicketAttemptMemoryRepo{}
	cfg := &config.Config{}
	cfg.Gateway.OpenAICodexTicket = config.OpenAICodexTicketConfig{
		Enabled: true, FailClosed: true, Models: []string{model},
	}
	defer SetCodexIdentityEnforcementEnabled(codexIdentityEnforcement.Load())
	svc := ProvideOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, history, nil,
	)
	require.Nil(t, svc.openaiCodexTicketDone)
	require.False(t, svc.openAICodexTicketEnabledContext(ctx))
	require.False(t, svc.openAICodexTicketBlocksAccount(account, model))
	_, _, status, err := svc.CodexTicketHistory(ctx, account.ID, model, false, 1, 10)
	require.NoError(t, err)
	require.Equal(t, model, status.Model)
	require.False(t, status.HarvestEnabled)
	require.False(t, status.Blocked)

	account.Extra[openAICodexTicketExtraKey(model)] = &openAICodexTicket{
		State: fakeCodexTicketState(292), Length: 292, ExpiresAt: time.Now().Add(time.Hour),
	}
	headers := http.Header{}
	headers.Set(openAICodexTurnStateHeader, "client-state")
	require.NoError(t, svc.applyOpenAICodexTicket(ctx, account, model, headers))
	require.Equal(t, "client-state", headers.Get(openAICodexTurnStateHeader))
}

func TestOpenAIGatewayService_ForwardDeliversAstraObservation(t *testing.T) {
	body := []byte(`{"model":"gpt-6.3-astra","stream":true,"instructions":"test","input":"hello"}`)
	resp := newOpenAIRejectedFieldTestResponse(http.StatusOK, `data: {"type":"response.created","top_p":0.75,"safety_buffering":false,"response":{"id":"resp_astra"}}

data: {"type":"response.completed","response":{"id":"resp_astra","model":"gpt-6.3-astra","output":[],"usage":{"input_tokens":1,"output_tokens":9,"total_tokens":10,"output_tokens_details":{"reasoning_tokens":7}}}}

data: [DONE]

`)
	resp.Header.Set("Content-Type", "text/event-stream")
	upstream := &httpUpstreamRecorder{resp: resp}
	svc := newOpenAIRejectedFieldTestService(upstream)
	c, _ := newOpenAIAstraProRetryContext(body)
	result, err := svc.Forward(context.Background(), c, newOpenAIOAuthNamespaceTestAccount(), body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "gpt-6.3-astra", result.UpstreamResponseModel)
	got, err := json.Marshal(result.astra)
	require.NoError(t, err)
	require.JSONEq(t, `{"top_p":0.75,"safety_buffering":false,"reasoning_tokens":7,"completed":true}`, string(got))
}
