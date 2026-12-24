package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClassifyOpenAIUpstreamPolicyRejection(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantReason string
		wantStatus int
		wantHit    bool
	}{
		{
			name:       "invalid prompt wrapped as bad gateway",
			status:     http.StatusBadGateway,
			body:       `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Your prompt was flagged as potentially violating our usage policy."}}`,
			wantReason: "invalid_prompt",
			wantStatus: http.StatusBadRequest,
			wantHit:    true,
		},
		{
			name:       "content policy wrapped as bad gateway",
			status:     http.StatusBadGateway,
			body:       `{"error":{"type":"content_policy_violation","message":"blocked by content policy"}}`,
			wantReason: "content_policy",
			wantStatus: http.StatusForbidden,
			wantHit:    true,
		},
		{
			name:       "safety error preserves forbidden",
			status:     http.StatusForbidden,
			body:       `{"error":{"type":"safety_error","message":"request blocked"}}`,
			wantReason: "safety_error",
			wantStatus: http.StatusForbidden,
			wantHit:    true,
		},
		{
			name:       "cyber policy wrapped as bad gateway",
			status:     http.StatusBadGateway,
			body:       `{"error":{"code":"cyber_policy","message":"blocked by policy"}}`,
			wantReason: "cyber_policy",
			wantStatus: http.StatusForbidden,
			wantHit:    true,
		},
		{
			name:    "generic policy wording is not enough",
			status:  http.StatusForbidden,
			body:    `{"error":{"type":"permission_error","message":"policy configuration denied access"}}`,
			wantHit: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rejection, hit := classifyOpenAIUpstreamPolicyRejection(tt.status, "", []byte(tt.body))
			require.Equal(t, tt.wantHit, hit)
			if !tt.wantHit {
				return
			}
			require.Equal(t, tt.wantReason, rejection.Reason)
			require.Equal(t, tt.wantStatus, rejection.ClientStatus)
			require.Equal(t, OpenAIUpstreamPolicyRejectionErrorType, rejection.ErrorType)
		})
	}
}

func TestOpenAIUpstreamPolicyRejectionDoesNotFailoverOrAffectAccountHealth(t *testing.T) {
	body := []byte(`{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"prompt flagged"}}`)
	account := &Account{ID: 901, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}

	require.False(t, shouldFailoverOpenAIPassthroughResponse(account, http.StatusBadGateway, body))
	require.False(t, (&OpenAIGatewayService{}).shouldFailoverOpenAIUpstreamResponse(account, http.StatusBadGateway, "", body))

	repo := &openAIStream403AccountRepo{}
	rates := NewRateLimitService(repo, nil, nil, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: rates}
	require.False(t, svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, nil, body, "gpt-5.6-sol"))
	require.Zero(t, repo.setErrorCalls)
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

func TestOpenAIContextPreflightUnsupportedShapeIsExplicitlySkipped(t *testing.T) {
	preflight := &openAIContextPreflight{
		mode:           "enforce",
		thresholdBPS:   9000,
		billingService: openAIContextPreflightLimitLookup{"gpt-5.5": {MaxInputTokens: 100}},
	}
	result := preflight.evaluate(openAIContextPreflightInput{
		RequestID:  "req-unsupported-shape",
		Endpoint:   openAIContextPreflightEndpointResponses,
		Body:       []byte(`{"model":"gpt-5.5","input":[{"type":"future_item","text":"hello"}]}`),
		FinalModel: "gpt-5.5",
	})

	require.Equal(t, openAIContextPreflightDecisionSkipped, result.Decision)
	require.Equal(t, openAIContextPreflightSkipUnsupportedShape, result.SkipReason)
	require.False(t, result.Reject)
	require.Nil(t, result.Rejection)
}

func TestEstimateOpenAIInputTokensCompleteResponsesAcceptsNestedToolAndTextShapes(t *testing.T) {
	body := []byte(`{
		"model":"gpt-5.5",
		"instructions":"Follow the tool result.",
		"input":[
			{"type":"input_text","text":"hello"},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"run the tool"}]},
			{"type":"function_call_output","call_id":"call_1","output":[{"type":"input_text","text":"first result"},{"type":"output_text","text":"second result"}]}
		]
	}`)

	estimated, complete, reason := estimateOpenAIInputTokensComplete(
		body,
		openAIContextPreflightEndpointResponses,
		"gpt-5.5",
	)

	require.True(t, complete)
	require.Empty(t, reason)
	require.Positive(t, estimated)
}

func TestOpenAIUpstreamPolicyUsesOfficialSafetyHandling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		status     int
		code       string
		wantClient int
	}{
		{http.StatusBadRequest, "invalid_prompt", http.StatusBadRequest},
		{http.StatusForbidden, "content_policy_violation", 0}, // Only the upstream mark is shared across formats.
		{http.StatusBadRequest, "cyber_policy", http.StatusBadRequest},
		{http.StatusBadGateway, "invalid_prompt", http.StatusBadRequest},
		{http.StatusBadGateway, "content_policy_violation", http.StatusForbidden},
	} {
		for _, path := range []string{"responses", "compat"} {
			t.Run(fmt.Sprintf("%s/%d/%s", path, tt.status, tt.code), func(t *testing.T) {
				repo := &openAIAuthPolicyAccountRepo{}
				cfg := &config.Config{}
				svc := &OpenAIGatewayService{
					cfg:              cfg,
					accountRepo:      repo,
					rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil),
				}
				account := &Account{ID: 901, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
				body := fmt.Sprintf(`{"error":{"type":"invalid_request_error","code":%q,"message":"Request blocked by policy"}}`, tt.code)
				resp := &http.Response{
					StatusCode: tt.status,
					Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"req-policy"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}

				var err error
				if path == "compat" {
					_, err = svc.handleCompatErrorResponse(resp, c, account, writeChatCompletionsError)
				} else {
					_, err = svc.handleErrorResponse(c.Request.Context(), resp, c, account, nil)
				}
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.NotErrorAs(t, err, &failover)
				require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(account, tt.status, "", []byte(body)))
				require.False(t, shouldFailoverOpenAIPassthroughResponse(account, tt.status, []byte(body)))
				require.Zero(t, repo.setErrorCalls)
				require.Zero(t, repo.tempCalls)
				require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
				if tt.wantClient != 0 {
					require.Equal(t, tt.wantClient, rec.Code)
				}

				if tt.code == "cyber_policy" {
					require.Nil(t, GetOpsOpenAISafety(c))
					mark := GetOpsCyberPolicy(c)
					require.NotNil(t, mark)
					require.Equal(t, tt.code, mark.Code)
					require.Equal(t, tt.status, mark.UpstreamStatus)
					return
				}
				require.Nil(t, GetOpsCyberPolicy(c))
				if tt.status != http.StatusBadGateway {
					mark := GetOpsOpenAISafety(c)
					require.NotNil(t, mark)
					require.Equal(t, tt.code, mark.Code)
					require.Equal(t, tt.status, mark.UpstreamStatus)
					require.Equal(t, "req-policy", mark.UpstreamRequestID)
				}
			})
		}
	}
}
