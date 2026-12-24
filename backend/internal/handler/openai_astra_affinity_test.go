//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type astraAffinitySettings struct{ service.SettingRepository }

func (astraAffinitySettings) GetValue(_ context.Context, key string) (string, error) {
	if key == "openai_astra_affinity_1" {
		return `{"enabled":true,"proxy_ids":[41]}`, nil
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
	proxy service.Proxy
}

func (r *astraAffinityProxies) ListByIDs(_ context.Context, ids []int64) ([]service.Proxy, error) {
	if len(ids) == 1 && ids[0] == r.proxy.ID {
		return []service.Proxy{r.proxy}, nil
	}
	return nil, nil
}

type astraAffinityUpstream struct {
	*astraProCapturedUpstream
	proxies []string
}

func (u *astraAffinityUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	u.proxies = append(u.proxies, proxy)
	return u.astraProCapturedUpstream.Do(req, proxy, accountID, concurrency)
}

func TestOpenAIGatewayHandlerResponses_AstraAffinity(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	pool := &astraAffinityProxies{proxy: service.Proxy{
		ID: 41, Protocol: "socks5", Host: "astra-proxy.example", Port: 1080, Status: service.StatusActive,
	}}
	settings := service.NewSettingService(astraAffinitySettings{}, cfg)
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
	upstream := &astraAffinityUpstream{astraProCapturedUpstream: newAstraProCapturedUpstream(completed(), completed(), completed())}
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

	const body = `{"model":"gpt-6.3-astra","input":"hello","stream":false}`
	const session = "affinity-test-session"
	id := accounts[0].ID
	require.Zero(t, h.gatewayService.AstraBindingCount(id))
	for i, header := range []string{session, session, ""} {
		c, rec := newAstraProFailoverContext(t, body)
		wantProxy := ""
		if header != "" {
			c.Request.Header.Set("Session-Id", header)
			wantProxy = pool.proxy.URL()
		}
		h.Responses(c)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 1, h.gatewayService.AstraBindingCount(id), "turn %d", i+1)
		require.Equal(t, "completed", gjson.GetBytes(rec.Body.Bytes(), "status").String())
		require.Len(t, upstream.proxies, i+1)
		require.Equal(t, wantProxy, upstream.proxies[i], "turn %d", i+1)
	}

	// A saved binding cannot authorize a proxy that is no longer active.
	pool.proxy.Status = "inactive"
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
