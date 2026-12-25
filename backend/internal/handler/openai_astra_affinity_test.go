//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type astraAffinitySettings struct {
	service.SettingRepository
	policy string
}

func (r astraAffinitySettings) GetValue(_ context.Context, key string) (string, error) {
	switch key {
	case "openai_astra_affinity_1":
		return r.policy, nil
	case "openai_astra_switch_seconds_1":
		return "0", nil
	}
	return "", service.ErrSettingNotFound
}

func (r astraAffinitySettings) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	values := make(map[string]string)
	for _, key := range keys {
		if value, err := r.GetValue(ctx, key); err == nil {
			values[key] = value
		}
	}
	return values, nil
}

type astraAffinityProxies struct {
	service.ProxyRepository
	proxies []service.Proxy
}

func (r *astraAffinityProxies) ListByIDs(_ context.Context, ids []int64) ([]service.Proxy, error) {
	var rows []service.Proxy
	for _, proxy := range r.proxies {
		if slices.Contains(ids, proxy.ID) {
			rows = append(rows, proxy)
		}
	}
	return rows, nil
}

type astraAffinityUpstream struct {
	*astraProCapturedUpstream
	proxies []string
}

func (u *astraAffinityUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	u.proxies = append(u.proxies, proxy)
	return u.astraProCapturedUpstream.Do(req, proxy, accountID, concurrency)
}

func newAstraAffinityHandler(t *testing.T, pool *astraAffinityProxies, policy string, turns int) (*OpenAIGatewayHandler, *astraAffinityUpstream, *service.Account) {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	settings := service.NewSettingService(astraAffinitySettings{policy: policy}, cfg)
	settings.SetProxyRepository(pool)
	accounts := solToolsTestAccounts(true)
	delete(accounts[0].Credentials, "model_mapping")
	accounts[0].GroupIDs = []int64{3132} // newAstraProFailoverContext
	repo := &grokCredentialHandlerRepo{accounts: accounts}
	completed := func() *http.Response {
		const body = `{"id":"resp_affinity","object":"response","model":"gpt-6.3-astra","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(body)),
		}
	}
	answers := make([]*http.Response, turns)
	for i := range answers {
		answers[i] = completed()
	}
	upstream := &astraAffinityUpstream{astraProCapturedUpstream: newAstraProCapturedUpstream(answers...)}
	// A non-nil gateway config would publish a process-wide Codex identity setting.
	gateway := service.NewOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, settings, nil,
	)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(
		gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, nil, cfg,
	)
	return h, upstream, &accounts[0]
}

func TestOpenAIGatewayHandlerResponses_AstraAffinity(t *testing.T) {
	pool := &astraAffinityProxies{proxies: []service.Proxy{{
		ID: 41, Protocol: "socks5", Host: "astra-proxy.example", Port: 1080, Status: service.StatusActive,
	}}}
	h, upstream, account := newAstraAffinityHandler(t, pool, `{"enabled":true,"proxy_ids":[41]}`, 3)

	const body = `{"model":"gpt-6.3-astra","input":"hello","stream":false}`
	const session = "affinity-test-session"
	id := account.ID
	require.Zero(t, h.gatewayService.AstraBindingCount(id))
	for i, header := range []string{session, session, ""} {
		c, rec := newAstraProFailoverContext(t, body)
		wantProxy := ""
		if header != "" {
			c.Request.Header.Set("Session-Id", header)
			wantProxy = pool.proxies[0].URL()
		}
		h.Responses(c)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 1, h.gatewayService.AstraBindingCount(id), "turn %d", i+1)
		require.Equal(t, "completed", gjson.GetBytes(rec.Body.Bytes(), "status").String())
		require.Len(t, upstream.proxies, i+1)
		require.Equal(t, wantProxy, upstream.proxies[i], "turn %d", i+1)
	}

	// A saved binding cannot authorize a proxy that is no longer active.
	pool.proxies[0].Status = "inactive"
	c, rec := newAstraProFailoverContext(t, body)
	c.Request.Header.Set("Session-Id", session)
	h.Responses(c)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	require.Equal(t, "api_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
	urls, ids, bodies := upstream.snapshot()
	require.Equal(t, []int64{id, id, id}, ids, "unavailable pool must reject before forwarding")
	for i, sent := range bodies {
		require.Equal(t, "https://upstream.example/v1/responses", urls[i])
		require.Equal(t, "gpt-6.3-astra", gjson.GetBytes(sent, "model").String())
	}
}

func TestOpenAIGatewayHandlerResponses_AstraRetention(t *testing.T) {
	const body = `{"model":"gpt-6.3-astra","input":"hello","stream":false}`
	a := service.Proxy{ID: 41, Protocol: "socks5", Host: "astra-a.example", Port: 1080, Status: service.StatusActive}
	b := service.Proxy{ID: 42, Protocol: "socks5", Host: "astra-b.example", Port: 1080, Status: service.StatusActive}
	pool := &astraAffinityProxies{proxies: []service.Proxy{a}}
	h, upstream, account := newAstraAffinityHandler(t, pool, `{"enabled":true,"proxy_ids":[41,42]}`, 6)
	gateway, id, ctx := h.gatewayService, account.ID, context.Background()
	send := func(session string, want service.Proxy) {
		t.Helper()
		c, rec := newAstraProFailoverContext(t, body)
		c.Request.Header.Set("Session-Id", session)
		i := len(upstream.proxies)
		h.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "completed", gjson.GetBytes(rec.Body.Bytes(), "status").String())
		require.Len(t, upstream.proxies, i+1)
		require.Equal(t, want.URL(), upstream.proxies[i], "session %s", session)
		require.Nil(t, account.ProxyID)
		require.Nil(t, account.Proxy)
	}

	send("retention-seed-a", a)
	pool.proxies = []service.Proxy{b}
	send("retention-seed-b", b)
	pool.proxies = []service.Proxy{a, b}
	state, err := gateway.AstraRetention(ctx, id)
	require.NoError(t, err)
	require.Len(t, state.Items, 2)
	retained := make(map[int64]string)
	for _, item := range state.Items {
		retained[item.ProxyID] = item.ID
	}
	require.NotEmpty(t, retained[a.ID])
	require.NotEmpty(t, retained[b.ID])

	// Pick the opposite of normal routing so ignoring the selection cannot pass.
	const fresh = "retention-new-1"
	c, _ := newAstraProFailoverContext(t, body)
	c.Request.Header.Set("Session-Id", fresh)
	key, ok := middleware2.GetAPIKeyFromContext(c)
	require.True(t, ok)
	scope := service.AstraAffinityScope(c, key, "gpt-6.3-astra")
	normal, err := gateway.ApplyAstraAffinity(ctx, account, scope, "gpt-6.3-astra")
	require.NoError(t, err)
	require.NotNil(t, normal.ProxyID)
	selected, other, sticky := a, b, "retention-seed-b"
	if *normal.ProxyID == a.ID {
		selected, other, sticky = b, a, "retention-seed-a"
	}
	require.Equal(t, other.ID, *normal.ProxyID)
	require.NoError(t, gateway.SetAstraRetention(ctx, id, retained[selected.ID], 0))
	send(fresh, selected)
	send(sticky, other)
	require.NoError(t, gateway.SetAstraRetention(ctx, id, retained[other.ID], 0))
	send("retention-new-2", other)
	send(fresh, selected)
}
