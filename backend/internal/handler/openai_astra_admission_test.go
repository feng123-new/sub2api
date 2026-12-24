//go:build unit

package handler

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestOpenAIResponsesAstraScopeExcludesCompaction(t *testing.T) {
	const model = "gpt-6.3-astra"
	const ordinary = `{"model":"gpt-6.3-astra","stream":true,"input":"hello"}`
	for _, tc := range []struct {
		name    string
		path    string
		body    string
		compact bool
	}{
		{name: "ordinary", path: "/v1/responses", body: ordinary},
		{name: "legacy compact path", path: "/v1/responses/compact", body: ordinary, compact: true},
		{
			name: "native HTTP trigger", path: "/v1/responses", compact: true,
			body: `{"model":"gpt-6.3-astra","stream":true,"input":[{"type":"compaction_trigger"}]}`,
		},
		{
			name: "native WS trigger without stream flag", path: "/v1/responses", compact: true,
			body: `{"type":"response.create","model":"gpt-6.3-astra","input":[{"type":"compaction_trigger"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newAstraProFailoverContext(t, tc.body)
			c.Request.URL.Path = tc.path
			c.Request.Header.Set("Session-Id", "astra-admission-session")
			key, ok := middleware.GetAPIKeyFromContext(c)
			require.True(t, ok)
			scope := service.AstraAffinityScope(c, key, model)
			require.NotEmpty(t, scope, "explicit session must qualify before handler exclusions")

			got := openAIResponsesAstraScope(c, key, service.PlatformOpenAI, model, model, false, []byte(tc.body))
			if tc.compact {
				require.Empty(t, got)
			} else {
				require.Equal(t, scope, got)
			}
		})
	}
}

func TestAcquireResponsesAccountSlotAstraBackupStickyBinding(t *testing.T) {
	for _, tc := range []struct {
		name      string
		backupHit bool
	}{
		{name: "ordinary selection binds session"},
		{name: "Astra backup hit leaves session unbound", backupHit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &stickyWritebackCache{finished: true}
			gw := service.NewOpenAIGatewayService(
				nil, nil, nil, nil, nil, nil, cache, nil,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
			)
			h := &OpenAIGatewayHandler{
				gatewayService:    gw,
				concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
			}
			c, _ := newAstraProFailoverContext(t, `{"model":"gpt-6.3-astra","input":"hello"}`)
			key, ok := middleware.GetAPIKeyFromContext(c)
			require.True(t, ok)
			account := profitSlotTestAccount(1, 0.3)
			// A wait plan makes the handler acquire the slot and perform the normal post-admission bind.
			selection := &service.AccountSelectionResult{
				Account:        account,
				AstraBackupHit: tc.backupHit,
				WaitPlan:       &service.AccountWaitPlan{AccountID: account.ID, MaxConcurrency: account.Concurrency, Timeout: time.Second, MaxWaiting: 2},
			}
			streamStarted := false
			release, result := h.acquireResponsesAccountSlot(c, key.GroupID, "session-hash", selection, false, &streamStarted, zap.NewNop())
			require.Equal(t, openAISlotAcquireOK, result)
			require.NotNil(t, release)
			release()

			if tc.backupHit {
				require.Empty(t, cache.calls)
				return
			}
			require.Len(t, cache.calls, 1)
			require.Equal(t, *key.GroupID, cache.calls[0].groupID)
			require.Equal(t, "openai:session-hash", cache.calls[0].session)
			require.Equal(t, account.ID, cache.calls[0].account)
		})
	}
}
