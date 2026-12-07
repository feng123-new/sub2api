package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIForward_HTTPGenerate(t *testing.T) {
	for _, tc := range []struct {
		name        string
		generate    string
		passthrough bool
		apiKey      bool
		wantStatus  int
	}{
		{name: "OAuth removes true", generate: `true`, wantStatus: http.StatusOK},
		{name: "OAuth passthrough removes true", generate: `true`, passthrough: true, wantStatus: http.StatusOK},
		{name: "OAuth rejects prewarm", generate: `false`, wantStatus: http.StatusBadRequest},
		{name: "OAuth rejects invalid value", generate: `"true"`, wantStatus: http.StatusBadRequest},
		{name: "OAuth rejects duplicate", generate: `true,"generate":false`, wantStatus: http.StatusBadRequest},
		{name: "API key passes through provider field", generate: `true`, apiKey: true, wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.5","stream":true,"instructions":"test","generate":` + tc.generate + `,"input":[{"type":"message","role":"user","content":"hello"}]}`)
			response := newOpenAIRejectedFieldTestResponse(http.StatusOK, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\ndata: [DONE]\n\n")
			response.Header.Set("Content-Type", "text/event-stream")
			upstream := &httpUpstreamRecorder{resp: response}
			account := newOpenAIOAuthNamespaceTestAccount()
			if tc.apiKey {
				account = newOpenAIRejectedFieldTestAccount()
			} else if tc.passthrough {
				account.Extra = map[string]any{"openai_passthrough": true}
			}
			c := newOpenAIRejectedFieldTestContext(body)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

			result, err := newOpenAIRejectedFieldTestService(upstream).Forward(context.Background(), c, account, body)

			require.Equal(t, tc.wantStatus, c.Writer.Status())
			if tc.wantStatus == http.StatusBadRequest {
				require.Error(t, err)
				require.Nil(t, result)
				require.Empty(t, upstream.requests)
				if tc.generate == `false` || tc.generate == `"true"` {
					require.True(t, IsResponseCommitted(c))
				}
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.bodies, 1)
			require.Equal(t, tc.apiKey, gjson.GetBytes(upstream.lastBody, "generate").Exists())
			require.Equal(t, "hello", gjson.GetBytes(upstream.lastBody, "input.0.content").String())
		})
	}
}

func TestOpenAIForward_WSGenerateCompatibility(t *testing.T) {
	account := newOpenAIOAuthNamespaceTestAccount()
	body := []byte(`{"type":"response.create","model":"gpt-5.5","generate":false,"input":[]}`)
	forwarded, _, err := normalizeOpenAIResponsesWebSocketCompatibilityBody(body, account, false)
	require.NoError(t, err)
	require.Equal(t, gjson.False, gjson.GetBytes(forwarded, "generate").Type)
}
