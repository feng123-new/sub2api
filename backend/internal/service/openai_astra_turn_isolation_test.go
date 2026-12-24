//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAstraTurnIsolationWSv2(t *testing.T) {
	for _, tc := range []struct {
		name        string
		body        string
		clientState string
	}{
		{
			name: "fresh_turn_with_session_affinity",
			body: `{"model":"gpt-6.3-astra","stream":false,"store":false,"input":[{"role":"user","content":"new question"}]}`,
		},
		{
			name:        "same_turn_preserves_client_state",
			body:        `{"model":"gpt-6.3-astra","stream":false,"store":false,"previous_response_id":"resp_prior","input":[{"type":"function_call_output","call_id":"call_test","output":"done"}]}`,
			clientState: "client-current",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cfg := newOpenAIWSExecutionScopeTestConfig()
			pool := newOpenAIWSConnPool(cfg)
			defer pool.Close()
			store := NewOpenAIWSStateStore(nil)
			svc := &OpenAIGatewayService{
				cfg:                cfg,
				httpUpstream:       &httpUpstreamRecorder{},
				cache:              &stubGatewayCache{},
				openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
				toolCorrector:      NewCodexToolCorrector(),
				openaiWSPool:       pool,
				openaiWSStateStore: store,
			}
			account := &Account{
				ID:          458,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 2,
				Credentials: map[string]any{"api_key": "synthetic", "base_url": "https://example.test"},
				Extra:       map[string]any{"responses_websockets_v2_enabled": true},
			}
			groupID := int64(9)
			const apiKeyID = int64(21)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
			c.Request.Header.Set("session_id", "shared-session")
			c.Set("api_key", &APIKey{ID: apiKeyID, GroupID: &groupID})
			if tc.clientState != "" {
				c.Request.Header.Set(openAIWSTurnStateHeader, tc.clientState)
			}
			body := []byte(tc.body)
			scope, _ := resolveOpenAIWSExecutionScope(c, body, apiKeyID)
			require.NotEmpty(t, scope)

			// Keep the preferred connection valid but busy so a second handshake is observable.
			pool.setClientDialerForTest(&openAIWSFakeDialer{})
			prior, err := pool.Acquire(ctx, openAIWSAcquireRequest{Account: account, WSURL: "wss://example.test/v1/responses"})
			require.NoError(t, err)
			defer prior.Release()
			require.NotEmpty(t, prior.ConnID())
			store.BindSessionConn(groupID, scope, prior.ConnID(), time.Minute)
			store.BindSessionTurnState(groupID, scope, "prior-turn", time.Minute)
			require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_prior", account.ID, time.Minute))
			store.BindResponseConn("resp_prior", prior.ConnID(), time.Minute)

			dialer := &openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: [][]byte{
				[]byte(`{"type":"response.completed","response":{"id":"resp_current","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
			}}}
			pool.setClientDialerForTest(dialer)
			result, err := svc.Forward(ctx, c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, dialer.DialCount())
			dialer.mu.Lock()
			states := dialer.lastHeaders.Values(openAIWSTurnStateHeader)
			dialer.mu.Unlock()
			if tc.clientState == "" {
				require.Zero(t, len(states), "fresh turn inherited session state")
			} else {
				require.True(t, len(states) == 1 && states[0] == tc.clientState, "client turn state changed")
			}
		})
	}
}
