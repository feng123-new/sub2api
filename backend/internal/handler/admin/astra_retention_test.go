package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type astraRetentionUpstream struct{ service.HTTPUpstream }

func (astraRetentionUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	const stream = `data: {"type":"response.created","top_p":0.75,"safety_buffering":false,"response":{"id":"resp_private"}}

data: {"type":"response.completed","response":{"id":"resp_private","model":"gpt-6.3-astra","output":[],"usage":{"input_tokens":1,"output_tokens":9,"total_tokens":10,"output_tokens_details":{"reasoning_tokens":7}}}}

data: [DONE]

`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":       {"text/event-stream"},
			"X-Codex-Turn-State": {"private-turn-state"},
		},
		Body: io.NopCloser(strings.NewReader(stream)),
	}, nil
}

func newAstraRetentionRequest(t *testing.T, account *service.Account) (*service.OpenAIGatewayService, func(string, string) *httptest.ResponseRecorder) {
	t.Helper()
	account.ID = 42
	cfg := &config.Config{}
	settings := service.NewSettingService(newTestSettingRepo(), cfg)
	settings.SetProxyRepository(astraProbeProxyRepo{})
	gateway := service.NewOpenAIGatewayService(
		nil, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, astraRetentionUpstream{}, nil, nil, nil, nil, nil, nil, settings, nil,
	)
	require.NoError(t, gateway.SetAstraAffinityPolicy(context.Background(), account.ID, service.AstraAffinityPolicy{
		Enabled: true, ProxyIDs: []int64{2},
	}))
	h := &AccountHandler{
		adminService:       &stubAdminService{getAccountResult: account},
		codexTicketGateway: gateway,
	}
	r := gin.New()
	const path = "/api/v1/admin/accounts/:id/astra-affinity/retention"
	r.GET(path, h.GetAstraRetention)
	r.PUT(path, h.UpdateAstraRetention)
	r.DELETE(path+"/:binding_id", h.ReleaseAstraBinding)
	return gateway, func(method, value string) *httptest.ResponseRecorder {
		target := "/api/v1/admin/accounts/42/astra-affinity/retention"
		var body io.Reader
		switch method {
		case http.MethodGet:
			target += "?timezone=Asia%2FShanghai"
		case http.MethodPut:
			body = strings.NewReader(value)
		case http.MethodDelete:
			target += "/" + url.PathEscape(value)
		}
		req := httptest.NewRequest(method, target, body)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
}

func requireIdleAstraRetention(t *testing.T, w *httptest.ResponseRecorder, seconds int) {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	const idle = `{"code":0,"message":"success","data":{"items":[],"selected_id":"","current_id":"","auto_switch_seconds":%d,"next_switch_at":null}}`
	require.JSONEq(t, fmt.Sprintf(idle, seconds), w.Body.String())
}

func TestAstraRetentionIdleAndAutoSwitch(t *testing.T) {
	for _, typ := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		t.Run(typ, func(t *testing.T) {
			_, request := newAstraRetentionRequest(t, &service.Account{Platform: service.PlatformOpenAI, Type: typ})
			requireIdleAstraRetention(t, request(http.MethodGet, ""), 300)
			for _, seconds := range []int{0, 15, 86400, 300} {
				body := fmt.Sprintf(`{"selected_id":"","auto_switch_seconds":%d}`, seconds)
				requireIdleAstraRetention(t, request(http.MethodPut, body), seconds)
				requireIdleAstraRetention(t, request(http.MethodGet, ""), seconds)
			}
		})
	}
}

func TestAstraRetentionRejectsInvalidUpdate(t *testing.T) {
	_, request := newAstraRetentionRequest(t, &service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth})
	for _, body := range []string{
		``, `null`, `[]`, `{}`, `{"selected_id":"","auto_switch_seconds":`,
		`{"selected_id":""}`,
		`{"auto_switch_seconds":15}`,
		`{"selected_id":null,"auto_switch_seconds":15}`,
		`{"selected_id":"","auto_switch_seconds":null}`,
		`{"selected_id":0,"auto_switch_seconds":15}`,
		`{"selected_id":"","auto_switch_seconds":"15"}`,
		`{"selected_id":"","auto_switch_seconds":true}`,
		`{"selected_id":"","auto_switch_seconds":15.5}`,
		`{"selected_id":"","auto_switch_seconds":-1}`,
		`{"selected_id":"","auto_switch_seconds":1}`,
		`{"selected_id":"","auto_switch_seconds":14}`,
		`{"selected_id":"","auto_switch_seconds":86401}`,
		`{"selected_id":"","selected_id":"","auto_switch_seconds":15}`,
		`{"selected_id":"","auto_switch_seconds":15,"auto_switch_seconds":30}`,
		`{"SELECTED_ID":"","auto_switch_seconds":15}`,
		`{"selected_id":"","AUTO_SWITCH_SECONDS":15}`,
		`{"selected_id":"","auto_switch_seconds":15,"extra":1}`,
		`{"selected_id":"","auto_switch_seconds":15} {}`,
	} {
		assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, body).Code, body)
	}
	requireIdleAstraRetention(t, request(http.MethodGet, ""), 300)
}

func TestAstraRetentionUnavailableBinding(t *testing.T) {
	gateway, request := newAstraRetentionRequest(t, &service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	const missing = "0fa42b880bbecce351ed9a52c30da5a6"
	require.ErrorIs(t, gateway.SetAstraRetention(context.Background(), 42, missing, 15), service.ErrInvalidAstraRetention)
	assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, `{"selected_id":"`+missing+`","auto_switch_seconds":15}`).Code)
	assert.Equal(t, http.StatusNotFound, request(http.MethodDelete, missing).Code)
	requireIdleAstraRetention(t, request(http.MethodGet, ""), 300)
}

func newAstraRetainedBinding(t *testing.T) (*service.OpenAIGatewayService, func(string, string) *httptest.ResponseRecorder, int64, string) {
	t.Helper()
	account := &service.Account{
		Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"access_token": "private-token", "chatgpt_account_id": "private-account"},
	}
	gateway, request := newAstraRetentionRequest(t, account)
	// Exercise the real completion parser and affinity cache without an external request.
	const body = `{"model":"gpt-6.3-astra","stream":true,"instructions":"test","input":"private-input"}`
	ctx := context.Background()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("session_id", "private-session")
	groupID := int64(7)
	scope := service.AstraAffinityScope(c, &service.APIKey{ID: 11, GroupID: &groupID}, "gpt-6.3-astra")
	require.NotEmpty(t, scope)
	routed, err := gateway.ApplyAstraAffinity(ctx, account, scope, "gpt-6.3-astra")
	require.NoError(t, err)
	result, err := gateway.Forward(ctx, c, routed, []byte(body))
	require.NoError(t, err)
	gateway.RememberAstraAffinity(routed, result)
	require.Equal(t, 1, gateway.AstraBindingCount(account.ID))
	return gateway, request, account.ID, scope
}

func TestAstraRetentionSelectAndRelease(t *testing.T) {
	gateway, request, accountID, scope := newAstraRetainedBinding(t)
	check := func(w *httptest.ResponseRecorder, selected string) string {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, private := range []string{scope, "private-", "resp_private"} {
			assert.NotContains(t, w.Body.String(), private)
		}
		var envelope map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		require.Len(t, envelope, 3)
		require.Equal(t, float64(0), envelope["code"])
		require.Equal(t, "success", envelope["message"])
		data, ok := envelope["data"].(map[string]any)
		require.True(t, ok)
		require.ElementsMatch(t, []string{"items", "selected_id", "current_id", "auto_switch_seconds", "next_switch_at"}, slices.Collect(maps.Keys(data)))
		require.Equal(t, selected, data["selected_id"])
		require.Equal(t, float64(300), data["auto_switch_seconds"])
		items, ok := data["items"].([]any)
		require.True(t, ok)
		require.Len(t, items, 1)
		item, ok := items[0].(map[string]any)
		require.True(t, ok)
		require.ElementsMatch(t, []string{"id", "proxy_id", "saved_at", "last_used_at", "reuse_count", "expires_at"}, slices.Collect(maps.Keys(item)))
		id, ok := item["id"].(string)
		require.True(t, ok)
		require.NotEmpty(t, id)
		assert.Equal(t, float64(2), item["proxy_id"])
		assert.Equal(t, float64(0), item["reuse_count"])
		assert.NotEmpty(t, item["saved_at"])
		assert.NotEmpty(t, item["expires_at"])
		if selected != "" {
			assert.Equal(t, selected, id)
			assert.Equal(t, selected, data["current_id"])
		}
		return id
	}
	id := check(request(http.MethodGet, ""), "")
	update, err := json.Marshal(gin.H{"selected_id": id, "auto_switch_seconds": 300})
	require.NoError(t, err)
	check(request(http.MethodPut, string(update)), id)
	check(request(http.MethodGet, ""), id)
	requireIdleAstraRetention(t, request(http.MethodDelete, id), 300)
	require.Zero(t, gateway.AstraBindingCount(accountID))
	assert.Equal(t, http.StatusNotFound, request(http.MethodDelete, id).Code)
	assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, string(update)).Code)
	requireIdleAstraRetention(t, request(http.MethodGet, ""), 300)
}

func TestAstraRetentionNeedsExplicitRestore(t *testing.T) {
	gateway, request, accountID, _ := newAstraRetainedBinding(t)
	state := func(w *httptest.ResponseRecorder) service.AstraRetentionState {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var envelope struct {
			Data service.AstraRetentionState `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		return envelope.Data
	}
	initial := state(request(http.MethodGet, ""))
	require.Len(t, initial.Items, 1)
	binding := initial.Items[0]
	require.NotEmpty(t, binding.ID)
	selectBody := fmt.Sprintf(`{"selected_id":%q,"auto_switch_seconds":37}`, binding.ID)
	saved := state(request(http.MethodPut, selectBody))
	require.Equal(t, binding.ID, saved.SelectedID)
	require.Equal(t, 37, saved.AutoSwitchSeconds)

	for _, body := range []string{
		fmt.Sprintf(`{"selected_id":%q,"auto_switch_seconds":60,"restore_inactive":null}`, saved.SelectedID),
		fmt.Sprintf(`{"selected_id":%q,"auto_switch_seconds":60,"restore_inactive":"true"}`, saved.SelectedID),
		fmt.Sprintf(`{"selected_id":%q,"auto_switch_seconds":60,"restore_inactive":false,"restore_inactive":false}`, saved.SelectedID),
		`{"selected_id":"","auto_switch_seconds":60,"restore_inactive":true}`,
		`{"auto_switch_seconds":60,"restore_inactive":true}`,
	} {
		assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, body).Code, body)
	}
	require.NoError(t, gateway.SetAstraAffinityPolicy(t.Context(), accountID, service.AstraAffinityPolicy{Enabled: true}))
	require.NoError(t, gateway.SetAstraAffinityPolicy(t.Context(), accountID, service.AstraAffinityPolicy{
		Enabled: true, ProxyIDs: []int64{binding.ProxyID},
	}))
	inactive := state(request(http.MethodGet, ""))
	require.Empty(t, inactive.Items)
	require.Len(t, inactive.Inactive, 1)
	require.Equal(t, saved.SelectedID, inactive.Inactive[0].ID)
	require.Empty(t, inactive.SelectedID)
	require.Empty(t, inactive.CurrentID)
	require.Equal(t, saved.AutoSwitchSeconds, inactive.AutoSwitchSeconds)

	// A stale panel still sends its saved selection when only the interval changes.
	stale := fmt.Sprintf(`{"selected_id":%q,"auto_switch_seconds":60}`, saved.SelectedID)
	assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, stale).Code)
	assert.Equal(t, inactive, state(request(http.MethodGet, "")))

	restore := fmt.Sprintf(`{"selected_id":%q,"auto_switch_seconds":60,"restore_inactive":true}`, saved.SelectedID)
	restored := state(request(http.MethodPut, restore))
	require.Empty(t, restored.Inactive)
	require.Len(t, restored.Items, 1)
	assert.Equal(t, saved.SelectedID, restored.Items[0].ID)
	assert.Equal(t, saved.SelectedID, restored.SelectedID)
	assert.Equal(t, saved.SelectedID, restored.CurrentID)
	assert.Equal(t, 60, restored.AutoSwitchSeconds)
	assert.Equal(t, restored, state(request(http.MethodGet, "")))
}

func TestAstraRetentionRejectsIneligibleAccounts(t *testing.T) {
	parent := int64(7)
	for name, account := range map[string]service.Account{
		"OAuth shadow":   {Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, ParentAccountID: &parent},
		"API key shadow": {Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, ParentAccountID: &parent},
		"setup token":    {Platform: service.PlatformOpenAI, Type: service.AccountTypeSetupToken},
		"non-OpenAI":     {Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth},
	} {
		t.Run(name, func(t *testing.T) {
			_, request := newAstraRetentionRequest(t, &account)
			assert.Equal(t, http.StatusBadRequest, request(http.MethodGet, "").Code)
			assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, `{"selected_id":"","auto_switch_seconds":15}`).Code)
			assert.Equal(t, http.StatusBadRequest, request(http.MethodDelete, "missing").Code)
		})
	}
}
