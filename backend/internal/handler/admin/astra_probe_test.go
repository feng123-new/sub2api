package admin

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type astraProbeProxyRepo struct{ astraAffinityProxyRepo }

func (r astraProbeProxyRepo) ListByIDs(ctx context.Context, ids []int64) ([]service.Proxy, error) {
	proxies, err := r.astraAffinityProxyRepo.ListByIDs(ctx, ids)
	for i := range proxies {
		proxies[i].Protocol = "socks5"
		proxies[i].Host = "selected.invalid"
		proxies[i].Port = 1080
	}
	return proxies, err
}

type astraProbeUpstream struct {
	service.HTTPUpstream
	started chan struct{}
}

func (u *astraProbeUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	select {
	case u.started <- struct{}{}:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	<-req.Context().Done()
	return nil, req.Context().Err()
}

// Count probe lookups separately from the admin eligibility check.
type astraProbeAccountRepo struct {
	service.AccountRepository
	account service.Account
	reads   atomic.Int64
}

func (r *astraProbeAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.reads.Add(1)
	if id != r.account.ID {
		return nil, service.ErrAccountNotFound
	}
	account := r.account
	return &account, nil
}

func newAstraProbeRequest(t *testing.T, account service.Account, policy *service.AstraAffinityPolicy) func(string, string) *httptest.ResponseRecorder {
	t.Helper()
	account.ID = 42
	account.Status = service.StatusActive
	account.Schedulable = true
	defaultID := int64(71)
	account.ProxyID = &defaultID
	account.Proxy = &service.Proxy{ID: defaultID, Status: service.StatusActive}
	admin := &stubAdminService{getAccountResult: &account}
	cfg := &config.Config{}
	repo := newTestSettingRepo()
	settings := service.NewSettingService(repo, cfg)
	settings.SetProxyRepository(astraProbeProxyRepo{})
	accounts := &astraProbeAccountRepo{account: account}
	gateway := service.NewOpenAIGatewayService(
		accounts, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, settings, nil,
	)
	if policy != nil {
		require.NoError(t, gateway.SetAstraAffinityPolicy(context.Background(), account.ID, *policy))
	}
	saved := maps.Clone(repo.values)
	t.Cleanup(func() {
		gateway.StopAstraProbe(account.ID)
		assert.Equal(t, saved, repo.values)
		assert.Zero(t, admin.updateAccountCalls)
		assert.Nil(t, admin.lastBulkUpdateAccountInput)
		assert.Empty(t, admin.updatedProxyIDs)
		assert.Equal(t, int64(71), *account.ProxyID)
		assert.Equal(t, int64(71), account.Proxy.ID)
	})
	upstream := &astraProbeUpstream{started: make(chan struct{})}
	checker := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
	checker.SetOpenAIGatewayService(gateway)
	h := &AccountHandler{
		adminService:       admin,
		codexTicketGateway: gateway,
		accountTestService: checker,
	}
	r := gin.New()
	const path = "/accounts/:id/astra-affinity/probe"
	r.GET(path, h.GetAstraProbe)
	r.POST(path, h.StartAstraProbe)
	r.DELETE(path, h.StopAstraProbe)
	startRequested := false
	return func(method, body string) *httptest.ResponseRecorder {
		target := "/accounts/42/astra-affinity/probe"
		if method == http.MethodGet {
			target += "?timezone=Asia%2FShanghai"
		}
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if method == http.MethodPost && w.Code == http.StatusOK {
			select {
			case <-upstream.started:
			case <-time.After(3 * time.Second):
				t.Fatal("probe did not reach the fake upstream")
			}
		}
		startRequested = startRequested || method == http.MethodPost
		if !startRequested {
			assert.Zero(t, accounts.reads.Load(), "idle requests must not fetch probe credentials")
		}
		return w
	}
}

func requireAstraProbeStatus(t *testing.T, w *httptest.ResponseRecorder, running bool) map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var response struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Zero(t, response.Code)
	fields := []string{
		"running", "attempts", "successes", "matches", "proxy_id", "preferred_proxy_id",
		"top_p_1_count", "top_p_098_count", "safety_false_count", "safety_true_count", "safety_missing_count",
		"duration_ms", "outcome", "top_p", "safety_buffering", "last_checked_at", "next_check_at",
	}
	require.Len(t, response.Data, len(fields))
	for _, key := range fields {
		require.Contains(t, response.Data, key)
		if strings.HasSuffix(key, "_count") {
			require.IsType(t, float64(0), response.Data[key], key)
		}
	}
	assert.Equal(t, running, response.Data["running"])
	return response.Data
}

func TestAstraProbeIdleAndIdempotentStop(t *testing.T) {
	for _, typ := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		t.Run(typ, func(t *testing.T) {
			account := service.Account{Platform: service.PlatformOpenAI, Type: typ}
			request := newAstraProbeRequest(t, account, &service.AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{9, 2}})
			idle := requireAstraProbeStatus(t, request(http.MethodGet, ""), false)
			for _, key := range []string{
				"attempts", "successes", "matches", "duration_ms",
				"top_p_1_count", "top_p_098_count", "safety_false_count", "safety_true_count", "safety_missing_count",
			} {
				assert.Equal(t, float64(0), idle[key], key)
			}
			for _, key := range []string{"proxy_id", "preferred_proxy_id"} {
				assert.Empty(t, idle[key], key)
			}
			for _, method := range []string{http.MethodDelete, http.MethodDelete, http.MethodGet} {
				assert.Equal(t, idle, requireAstraProbeStatus(t, request(method, ""), false), method)
			}
		})
	}
}

func TestAstraProbeRejectsIneligibleAccounts(t *testing.T) {
	parent := int64(7)
	for name, account := range map[string]service.Account{
		"OAuth shadow":   {Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, ParentAccountID: &parent},
		"API key shadow": {Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, ParentAccountID: &parent},
		"setup token":    {Platform: service.PlatformOpenAI, Type: service.AccountTypeSetupToken},
		"non-OpenAI":     {Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth},
	} {
		t.Run(name, func(t *testing.T) {
			request := newAstraProbeRequest(t, account, nil)
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
				assert.Equal(t, http.StatusBadRequest, request(method, "").Code, method)
			}
		})
	}
}

func TestAstraProbeStartRequiresSavedEnabledPool(t *testing.T) {
	account := service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}
	for name, policy := range map[string]*service.AstraAffinityPolicy{
		"unsaved":  nil,
		"disabled": {Enabled: false, ProxyIDs: []int64{2}},
		"empty":    {Enabled: true, ProxyIDs: []int64{}},
	} {
		t.Run(name, func(t *testing.T) {
			request := newAstraProbeRequest(t, account, policy)
			w := request(http.MethodPost, "")
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			// Reject or ignore client overrides; they cannot supply the missing policy.
			w = request(http.MethodPost, `{"enabled":true,"proxy_ids":[9],"proxy_id":9,"credentials":{}}`)
			assert.Contains(t, []int{http.StatusBadRequest, http.StatusConflict}, w.Code)
			requireAstraProbeStatus(t, request(http.MethodGet, ""), false)
		})
	}
}

func TestAstraProbeExplicitStartAndStop(t *testing.T) {
	account := service.Account{
		Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic-key"},
	}
	request := newAstraProbeRequest(t, account, &service.AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{2}})
	requireAstraProbeStatus(t, request(http.MethodPost, ""), true)
	requireAstraProbeStatus(t, request(http.MethodGet, ""), true)
	requireAstraProbeStatus(t, request(http.MethodDelete, ""), false)
	requireAstraProbeStatus(t, request(http.MethodDelete, ""), false)
	requireAstraProbeStatus(t, request(http.MethodGet, ""), false)
}
