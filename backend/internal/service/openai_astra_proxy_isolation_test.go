package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAstraProxyIsolationWSConnectionReuse(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
	pool := newOpenAIWSConnPool(cfg)
	defer pool.Close()
	dialer := &openAIWSCountingDialer{}
	pool.setClientDialerForTest(dialer)

	routeA := openAIWSAcquireRequest{
		Account:  &Account{ID: 128, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		WSURL:    "wss://upstream.invalid/v1/responses",
		Headers:  http.Header{"X-Codex-Beta-Features": {"responses_websockets_v2"}},
		ProxyURL: "socks5://proxy-a.invalid:1080",
	}
	routeB := routeA
	routeB.ProxyURL = "socks5://proxy-b.invalid:1080"

	acquire := func(req openAIWSAcquireRequest) (string, bool) {
		t.Helper()
		lease, err := pool.Acquire(context.Background(), req)
		require.NoError(t, err)
		defer lease.Release()
		return lease.ConnID(), lease.Reused()
	}

	idA, _ := acquire(routeA)
	idB, reused := acquire(routeB)
	require.NotEqual(t, idA, idB, "different fixed proxies must not share a WebSocket")
	require.False(t, reused)

	routeA.PreferredConnID = idB
	again, reused := acquire(routeA)
	require.True(t, reused)
	require.Equal(t, idA, again, "a preference for another route must not override proxy isolation")
	require.Equal(t, 2, dialer.DialCount())
}
