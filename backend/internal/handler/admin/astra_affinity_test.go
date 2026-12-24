package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type astraAffinityProxyRepo struct{ service.ProxyRepository }

func (astraAffinityProxyRepo) ListByIDs(context.Context, []int64) ([]service.Proxy, error) {
	return []service.Proxy{{ID: 9, Status: service.StatusActive}, {ID: 2, Status: service.StatusActive}}, nil
}

func newAstraAffinityRequest(account service.Account) func(string, string) *httptest.ResponseRecorder {
	account.ID = 42
	cfg := &config.Config{}
	settings := service.NewSettingService(newTestSettingRepo(), cfg)
	settings.SetProxyRepository(astraAffinityProxyRepo{})
	h := &AccountHandler{
		adminService: &stubAdminService{getAccountResult: &account},
		codexTicketGateway: service.NewOpenAIGatewayService(
			nil, nil, nil, nil, nil, nil, nil, nil,
			nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, settings, nil,
		),
	}
	r := gin.New()
	r.GET("/accounts/:id/astra-affinity", h.GetAstraAffinity)
	r.PUT("/accounts/:id/astra-affinity", h.UpdateAstraAffinity)
	return func(method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/accounts/42/astra-affinity", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
}

func TestAstraAffinityHandlerRoundTrip(t *testing.T) {
	const initial = `{"code":0,"message":"success","data":{"enabled":false,"proxy_ids":[],"active_bindings":0}}`
	const saved = `{"code":0,"message":"success","data":{"enabled":true,"proxy_ids":[2,9],"active_bindings":0}}`
	for _, typ := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		t.Run(typ, func(t *testing.T) {
			request := newAstraAffinityRequest(service.Account{Platform: service.PlatformOpenAI, Type: typ})
			check := func(method, body, want string) {
				t.Helper()
				w := request(method, body)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.JSONEq(t, want, w.Body.String(), method)
			}
			check(http.MethodGet, "", initial)
			check(http.MethodPut, `{"enabled":true,"proxy_ids":[9,2]}`, saved)
			check(http.MethodGet, "", saved)
		})
	}
}

func TestAstraAffinityHandlerRejectsIneligibleAccounts(t *testing.T) {
	parent := int64(7)
	for name, account := range map[string]service.Account{
		"OAuth shadow":   {Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, ParentAccountID: &parent},
		"API key shadow": {Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, ParentAccountID: &parent},
		"setup token":    {Platform: service.PlatformOpenAI, Type: service.AccountTypeSetupToken},
		"non-OpenAI":     {Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth},
	} {
		t.Run(name, func(t *testing.T) {
			request := newAstraAffinityRequest(account)
			assert.Equal(t, http.StatusBadRequest, request(http.MethodGet, "").Code, "GET")
			assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, `{"enabled":true,"proxy_ids":[]}`).Code, "PUT")
		})
	}
}

func TestAstraAffinityHandlerRejectsMalformedBody(t *testing.T) {
	request := newAstraAffinityRequest(service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth})
	for _, body := range []string{
		`{"enabled":true,"proxy_ids":[`,
		`{"enabled":true}`,
		`{"proxy_ids":[]}`,
		`{"enabled":true,"proxy_ids":null}`,
		`{"enabled":true,"enabled":false,"proxy_ids":[]}`,
		`{"enabled":true,"proxy_ids":[],"extra":1}`,
		`{"enabled":true,"proxy_ids":[]} {}`,
	} {
		assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, body).Code, body)
	}
}
