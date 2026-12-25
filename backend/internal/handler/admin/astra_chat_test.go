package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	astraChatMissing = "/chats/0fa42b880bbecce351ed9a52c30da5a6"
	astraChatTurn    = `{"proxy_id":0,"message":"synthetic-question"}`
	astraChatEmpty   = `{"code":0,"message":"success","data":{"items":[]}}`
)

type astraChatUpstream struct {
	service.HTTPUpstream
	calls   atomic.Int32
	started chan struct{}
	resume  chan struct{}
}

func (u *astraChatUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	reply := "synthetic-probe-reply"
	switch u.calls.Add(1) {
	case 1:
		// The authenticated probe seeds the chat.
	case 2:
		close(u.started)
		select {
		case <-u.resume:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		reply = "synthetic-turn-reply"
	default:
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"private-upstream-error"}}`)),
		}, nil
	}
	stream := `data: {"type":"response.created","response":{"model":"gpt-6.3-astra","top_p":1}}

data: {"type":"response.output_text.delta","delta":"` + reply + `","safety_buffering":false}

data: {"type":"response.completed","response":{"status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + reply + `"}]}]}}

`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}, nil
}

type astraChatRequest func(int64, string, string, string) *httptest.ResponseRecorder

func newAstraChatRequest(t *testing.T, account service.Account) (*astraChatUpstream, astraChatRequest) {
	t.Helper()
	upstream, requestAs := newAstraChatFixture(t, account)
	return upstream, requestAs(service.AuditAuthMethodJWT)
}

func newAstraChatFixture(t *testing.T, account service.Account) (*astraChatUpstream, func(string) astraChatRequest) {
	t.Helper()
	account.ID, account.Status, account.Schedulable, account.Concurrency = 42, service.StatusActive, true, 1
	account.Credentials = map[string]any{"api_key": "synthetic-key"}
	accounts := &astraProbeAccountRepo{account: account}
	cfg := &config.Config{}
	settings := service.NewSettingService(newTestSettingRepo(), cfg)
	settings.SetProxyRepository(astraProbeProxyRepo{})
	gateway := service.NewOpenAIGatewayService(
		accounts, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, settings, nil,
	)
	require.NoError(t, gateway.SetAstraAffinityPolicy(t.Context(), account.ID, service.AstraAffinityPolicy{
		Enabled: true, ProxyIDs: []int64{2},
	}))
	upstream := &astraChatUpstream{started: make(chan struct{}), resume: make(chan struct{}, 1)}
	t.Cleanup(func() {
		gateway.StopAstraProbe(account.ID)
		close(upstream.resume)
	})
	checker := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
	checker.SetOpenAIGatewayService(gateway)
	h := &AccountHandler{
		adminService:       &stubAdminService{getAccountResult: &account},
		codexTicketGateway: gateway,
		accountTestService: checker,
	}
	r := gin.New()
	const path = "/api/v1/admin/accounts/:id/astra-affinity"
	type identity struct {
		id         int64
		authMethod string
	}
	r.Use(func(c *gin.Context) {
		if admin, ok := c.Request.Context().Value(middleware.ContextKeyUser).(identity); ok {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: admin.id})
			c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
			c.Set("auth_method", admin.authMethod)
		}
		c.Next()
	})
	r.GET(path+"/probe", h.GetAstraProbe)
	r.POST(path+"/probe", h.StartAstraProbe)
	r.GET(path+"/chats", h.ListAstraChats)
	r.GET(path+"/chats/:chat_id", h.GetAstraChat)
	r.POST(path+"/chats/:chat_id/turns", h.ContinueAstraChat)
	r.DELETE(path+"/chats/:chat_id", h.ReleaseAstraChat)
	return upstream, func(authMethod string) astraChatRequest {
		return func(adminID int64, method, suffix, body string) *httptest.ResponseRecorder {
			ctx := t.Context()
			if adminID >= 0 {
				ctx = context.WithValue(ctx, middleware.ContextKeyUser, identity{adminID, authMethod})
			}
			if method == http.MethodGet {
				suffix += "?timezone=Asia%2FShanghai"
			}
			req := httptest.NewRequestWithContext(ctx, method, "/api/v1/admin/accounts/42/astra-affinity"+suffix, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.ContentLength = -1 // Size limits must also work without Content-Length.
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			return w
		}
	}
}

func TestAstraChatRejectsSharedAdminIdentity(t *testing.T) {
	const owner int64 = 77 // The global admin key inherits the first admin's user ID.
	account := service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}
	probe := func(t *testing.T, request astraChatRequest) {
		t.Helper()
		require.Equal(t, http.StatusOK, request(owner, http.MethodPost, "/probe", "").Code)
		// Success is published after the gateway has processed the reply for chat creation.
		require.Eventually(t, func() bool {
			w := request(owner, http.MethodGet, "/probe", "")
			var status struct {
				Data service.AstraProbeStatus `json:"data"`
			}
			return w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &status) == nil && status.Data.Successes == 1
		}, 3*time.Second, 10*time.Millisecond)
	}

	t.Run("shared key probe does not seed a chat", func(t *testing.T) {
		_, requestAs := newAstraChatFixture(t, account)
		probe(t, requestAs(service.AuditAuthMethodAdminAPIKey))
		jwt := requestAs(service.AuditAuthMethodJWT)
		w := jwt(owner, http.MethodGet, "/chats", "")
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, astraChatEmpty, w.Body.String())
	})

	t.Run("shared key cannot access the JWT owner's chat", func(t *testing.T) {
		upstream, requestAs := newAstraChatFixture(t, account)
		jwt := requestAs(service.AuditAuthMethodJWT)
		key := requestAs(service.AuditAuthMethodAdminAPIKey)
		probe(t, jwt)
		w := jwt(owner, http.MethodGet, "/chats", "")
		require.Equal(t, http.StatusOK, w.Code)
		var list struct {
			Data struct {
				Items []struct{ ID string } `json:"items"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
		require.Len(t, list.Data.Items, 1)
		require.NotEmpty(t, list.Data.Items[0].ID)
		chat := "/chats/" + list.Data.Items[0].ID
		detail := jwt(owner, http.MethodGet, chat, "")
		require.Equal(t, http.StatusOK, detail.Code)
		require.Contains(t, detail.Body.String(), "synthetic-probe-reply")

		// Let an incorrectly admitted turn finish so the RED test cannot block.
		upstream.resume <- struct{}{}
		for _, tc := range []struct{ method, suffix, body string }{
			{http.MethodGet, "/chats", ""},
			{http.MethodGet, chat, ""},
			{http.MethodPost, chat + "/turns", astraChatTurn},
			{http.MethodDelete, chat, ""},
		} {
			t.Run(tc.method+tc.suffix, func(t *testing.T) {
				w := key(owner, tc.method, tc.suffix, tc.body)
				require.Equal(t, http.StatusForbidden, w.Code)
			})
		}
		require.EqualValues(t, 1, upstream.calls.Load())
		w = jwt(owner, http.MethodGet, chat, "")
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, detail.Body.String(), w.Body.String())
	})
}

func TestAstraChatRequiresIdentityAndEligibleAccount(t *testing.T) {
	account := service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}
	_, request := newAstraChatRequest(t, account)
	account.ParentAccountID = new(int64(7))
	_, shadow := newAstraChatRequest(t, account)
	for _, tc := range []struct{ method, suffix, body string }{
		{http.MethodGet, "/chats", ""},
		{http.MethodGet, astraChatMissing, ""},
		{http.MethodPost, astraChatMissing + "/turns", astraChatTurn},
		{http.MethodDelete, astraChatMissing, ""},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) {
			for _, id := range []int64{-1, 0} { // Missing subject and present but invalid subject.
				w := request(id, tc.method, tc.suffix, tc.body)
				require.Equal(t, http.StatusUnauthorized, w.Code)
			}
			w := shadow(77, tc.method, tc.suffix, tc.body)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		})
	}
}

func TestAstraChatStrictTurnBody(t *testing.T) {
	upstream, request := newAstraChatRequest(t, service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	const turns = astraChatMissing + "/turns"
	boundary := strings.Repeat("界", 682) + "ab"
	for name, body := range map[string]string{
		"empty":             "",
		"array":             `[]`,
		"truncated":         `{"proxy_id":0,"message":`,
		"missing proxy":     `{"message":"x"}`,
		"null proxy":        `{"proxy_id":null,"message":"x"}`,
		"negative proxy":    `{"proxy_id":-1,"message":"x"}`,
		"fractional proxy":  `{"proxy_id":2.5,"message":"x"}`,
		"quoted proxy":      `{"proxy_id":"2","message":"x"}`,
		"overflow":          `{"proxy_id":9223372036854775808,"message":"x"}`,
		"missing message":   `{"proxy_id":0}`,
		"null message":      `{"proxy_id":0,"message":null}`,
		"numeric message":   `{"proxy_id":0,"message":7}`,
		"blank message":     `{"proxy_id":0,"message":" \t "}`,
		"extra field":       `{"proxy_id":0,"message":"x","admin_id":77}`,
		"duplicate proxy":   `{"proxy_id":0,"proxy_id":2,"message":"x"}`,
		"duplicate message": `{"proxy_id":0,"message":"x","message":"y"}`,
		"case folded":       `{"proxy_id":0,"Message":"x"}`,
		"trailing value":    astraChatTurn + ` {}`,
		"2049 bytes":        `{"proxy_id":0,"message":"` + boundary + `x"}`,
		"oversized body":    astraChatTurn + strings.Repeat(" ", 64<<10),
	} {
		t.Run(name, func(t *testing.T) {
			w := request(77, http.MethodPost, turns, body)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		})
	}
	require.Equal(t, http.StatusBadRequest, request(77, http.MethodPost, turns+"?timezone=UTC", astraChatTurn).Code)
	// Valid bodies pass validation and reach the missing-chat lookup.
	for _, body := range []string{astraChatTurn, `{"message":"` + boundary + `","proxy_id":2}`} {
		require.Equal(t, http.StatusNotFound, request(77, http.MethodPost, turns, body).Code)
	}
	require.Zero(t, upstream.calls.Load())
}

func TestAstraChatProbeContinueAndRelease(t *testing.T) {
	upstream, request := newAstraChatRequest(t, service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	check := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		require.Equal(t, status, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.False(t, strings.Contains(w.Body.String(), "private-upstream-error"))
		if status != http.StatusOK {
			require.False(t, strings.Contains(w.Body.String(), "synthetic-"))
		}
	}
	check(request(77, http.MethodPost, "/probe", ""), http.StatusOK)
	var list struct {
		Data struct {
			Items []struct{ ID string } `json:"items"`
		} `json:"data"`
	}
	require.Eventually(t, func() bool {
		w := request(77, http.MethodGet, "/chats", "")
		return w.Code == http.StatusOK && w.Header().Get("Cache-Control") == "no-store" &&
			json.Unmarshal(w.Body.Bytes(), &list) == nil && len(list.Data.Items) == 1
	}, 3*time.Second, 10*time.Millisecond)
	require.NotEmpty(t, list.Data.Items[0].ID)
	chat := "/chats/" + list.Data.Items[0].ID
	turns := chat + "/turns"
	w := request(77, http.MethodGet, chat, "")
	check(w, http.StatusOK)
	require.True(t, strings.Contains(w.Body.String(), "synthetic-probe-reply"))

	w = request(88, http.MethodGet, "/chats", "")
	check(w, http.StatusOK)
	require.JSONEq(t, astraChatEmpty, w.Body.String())
	check(request(88, http.MethodGet, chat, ""), http.StatusNotFound)
	check(request(88, http.MethodPost, turns, astraChatTurn), http.StatusNotFound)
	check(request(88, http.MethodDelete, chat, ""), http.StatusNotFound)
	check(request(77, http.MethodPost, turns, `{"proxy_id":99,"message":"synthetic-question"}`), http.StatusConflict)
	require.EqualValues(t, 1, upstream.calls.Load())

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request(77, http.MethodPost, turns, astraChatTurn) }()
	select {
	case <-upstream.started:
	case <-time.After(3 * time.Second):
		t.Fatal("continuation did not reach the synthetic upstream")
	}
	check(request(77, http.MethodPost, turns, astraChatTurn), http.StatusConflict)
	upstream.resume <- struct{}{}
	select {
	case w = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("continuation did not finish")
	}
	check(w, http.StatusOK)
	for _, text := range []string{"synthetic-question", "synthetic-turn-reply"} {
		require.True(t, strings.Contains(w.Body.String(), text))
	}
	detail := request(77, http.MethodGet, chat, "")
	check(detail, http.StatusOK)
	require.True(t, json.Valid(w.Body.Bytes()) && w.Body.String() == detail.Body.String(), "POST must return the updated detail")
	check(request(77, http.MethodPost, turns, `{"proxy_id":2,"message":"synthetic-failure"}`), http.StatusBadGateway)
	require.EqualValues(t, 3, upstream.calls.Load())
	w = request(77, http.MethodDelete, chat, "")
	check(w, http.StatusOK)
	require.JSONEq(t, astraChatEmpty, w.Body.String())
	check(request(77, http.MethodGet, chat, ""), http.StatusNotFound)
	check(request(77, http.MethodDelete, chat, ""), http.StatusNotFound)
}
