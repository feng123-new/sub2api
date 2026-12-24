package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	astraPolicyModel = "gpt-6.3-astra"
	astraPolicyKey   = "openai_astra_affinity_17"
)

type astraPolicySettings struct {
	*codexPolicyMigrationRepoStub
	reads     []string
	afterRead func()
}

func (r *astraPolicySettings) GetValue(ctx context.Context, key string) (string, error) {
	r.reads = append(r.reads, key)
	value, err := r.codexPolicyMigrationRepoStub.GetValue(ctx, key)
	if r.afterRead != nil {
		r.afterRead()
	}
	return value, err
}

type astraPolicyProxies struct{ *codexTicketProxyRepoStub }

func (r *astraPolicyProxies) GetByID(ctx context.Context, id int64) (*Proxy, error) {
	rows, err := r.ListByIDs(ctx, []int64{id})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("missing proxy")
	}
	return &rows[0], nil
}

func newAstraPolicyService(proxies ...Proxy) (*OpenAIGatewayService, *astraPolicySettings) {
	repo := &astraPolicySettings{codexPolicyMigrationRepoStub: &codexPolicyMigrationRepoStub{values: map[string]string{}}}
	pool := &astraPolicyProxies{&codexTicketProxyRepoStub{all: proxies}}
	settings := &SettingService{settingRepo: repo, proxyRepo: pool}
	return &OpenAIGatewayService{settingService: settings}, repo
}

func TestAstraAffinityPolicyScope(t *testing.T) {
	request := func(body string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		return c
	}
	key := &APIKey{ID: 7, GroupID: new(int64(3))}
	c := request(`{"prompt_cache_key":"cache-only","input":"synthetic input"}`)
	require.Empty(t, AstraAffinityScope(c, key, astraPolicyModel))
	c.Request.Header.Set("session_id", "   ")
	require.Empty(t, AstraAffinityScope(c, key, astraPolicyModel))
	c.Request.Header.Set("session_id", " synthetic-session-A ")
	scope := AstraAffinityScope(c, key, astraPolicyModel)
	require.NotEmpty(t, scope)
	require.NotContains(t, scope, "synthetic-session-A")
	other := request(`{"prompt_cache_key":"other","input":"different"}`)
	other.Request.Header.Set("conversation_id", "synthetic-session-A")
	require.Equal(t, scope, AstraAffinityScope(other, key, astraPolicyModel))
	other.Request.Header.Set("conversation_id", "synthetic-session-B")
	for _, different := range []string{
		AstraAffinityScope(other, key, astraPolicyModel),
		AstraAffinityScope(c, &APIKey{ID: 8, GroupID: key.GroupID}, astraPolicyModel),
		AstraAffinityScope(c, &APIKey{ID: 7, GroupID: new(int64(4))}, astraPolicyModel),
	} {
		require.NotEmpty(t, different)
		require.NotEqual(t, scope, different)
	}
	require.Empty(t, AstraAffinityScope(c, key, "gpt-6.2-astra"))
	require.Empty(t, AstraAffinityScope(c, nil, astraPolicyModel))
	require.Empty(t, AstraAffinityScope(nil, key, astraPolicyModel))
}

func TestAstraAffinityPolicySettings(t *testing.T) {
	ctx := t.Context()
	s, repo := newAstraPolicyService(Proxy{ID: 42, Status: StatusActive}, Proxy{ID: 41, Status: StatusActive})
	p, err := s.AstraAffinityPolicy(ctx, 17)
	require.NoError(t, err)
	require.False(t, p.Enabled)
	require.Empty(t, p.ProxyIDs)
	require.Equal(t, []string{astraPolicyKey}, repo.reads)
	require.Empty(t, repo.sets)

	for i, scope := range []string{affinityScopeA, affinityScopeB} {
		a := &Account{ID: int64(17 + i), Platform: PlatformOpenAI, Type: AccountTypeOAuth, astraAffinity: &astraAffinityRoute{scope: scope, proxyID: 41}}
		s.RememberAstraAffinity(a, completedAffinityResult())
	}
	requireAstraCandidate(t, s, affinityScopeA, 17, 41)
	require.NoError(t, s.SetAstraAffinityPolicy(ctx, 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{42, 41}}))
	require.Len(t, repo.sets, 1)
	require.JSONEq(t, `{"enabled":true,"proxy_ids":[41,42]}`, repo.sets[astraPolicyKey])
	requireAstraCandidate(t, s, affinityScopeA, 0, 0)
	requireAstraCandidate(t, s, affinityScopeB, 18, 41)
	p, err = s.AstraAffinityPolicy(ctx, 17)
	require.NoError(t, err)
	require.Equal(t, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41, 42}}, p)
	p, err = s.AstraAffinityPolicy(ctx, 18)
	require.NoError(t, err)
	require.False(t, p.Enabled)
}

func TestAstraAffinityPolicyInvalidSettings(t *testing.T) {
	proxies := make([]Proxy, 17)
	ids := make([]int64, len(proxies))
	for i := range proxies {
		ids[i] = int64(i + 1)
		proxies[i] = Proxy{ID: ids[i], Status: StatusActive}
	}
	proxies = append(proxies, Proxy{ID: 18, Status: "inactive"}, Proxy{ID: 19, Status: StatusActive, ExpiresAt: new(time.Now().Add(-time.Hour))})
	for name, invalid := range map[string][]int64{
		"zero":      {0},
		"negative":  {-1},
		"duplicate": {1, 1},
		"too many":  ids,
		"inactive":  {1, 18},
		"expired":   {1, 19},
		"missing":   {1, 20},
	} {
		t.Run(name, func(t *testing.T) {
			s, repo := newAstraPolicyService(proxies...)
			require.Error(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: invalid}))
			require.Empty(t, repo.sets)
		})
	}
	s, repo := newAstraPolicyService(proxies...)
	repo.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":`
	_, err := s.AstraAffinityPolicy(t.Context(), 17)
	require.Error(t, err)
	require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: ids[:16]}))
}

func TestAstraAffinityPolicyBypass(t *testing.T) {
	s, repo := newAstraPolicyService()
	a := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	repo.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[41]}`
	setup := &Account{ID: a.ID, Platform: PlatformOpenAI, Type: AccountTypeSetupToken}
	shadow := &Account{ID: a.ID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: new(int64(23))}
	other := &Account{ID: 18, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	for _, tc := range []struct {
		svc          *OpenAIGatewayService
		account      *Account
		scope, model string
	}{
		{&OpenAIGatewayService{}, a, affinityScopeA, astraPolicyModel},
		{s, a, "", astraPolicyModel},
		{s, a, affinityScopeA, "gpt-6.2-astra"},
		{s, other, affinityScopeA, astraPolicyModel},
		{s, setup, affinityScopeA, astraPolicyModel},
		{s, shadow, affinityScopeA, astraPolicyModel},
	} {
		got, err := tc.svc.ApplyAstraAffinity(t.Context(), tc.account, tc.scope, tc.model)
		require.NoError(t, err)
		require.Same(t, tc.account, got)
		require.Nil(t, got.astraAffinity)
		require.NoError(t, tc.svc.ValidateAstraAffinityRoute(t.Context(), got))
		require.False(t, got.HasAstraProxyOverride())
	}
	require.Empty(t, repo.reads)
	repo.values[astraPolicyKey] = `{"enabled":false,"proxy_ids":[41]}`
	got, err := s.ApplyAstraAffinity(t.Context(), a, affinityScopeA, astraPolicyModel)
	require.NoError(t, err)
	require.Same(t, a, got)
	require.False(t, got.HasAstraProxyOverride())
	require.Nil(t, a.astraAffinity)
	require.Equal(t, []string{astraPolicyKey}, repo.reads)
}

func TestAstraAffinityPolicyDefaultRoute(t *testing.T) {
	for _, id := range []int64{0, 41} {
		a := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		if id != 0 {
			a.Proxy = &Proxy{ID: id, Status: StatusActive}
			a.ProxyID = &a.Proxy.ID
		}
		s, _ := newAstraPolicyService()
		require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), a.ID, AstraAffinityPolicy{Enabled: true}))
		for _, reused := range []bool{false, true} {
			got, err := s.ApplyAstraAffinity(t.Context(), a, affinityScopeA, astraPolicyModel)
			require.NoError(t, err)
			require.NotNil(t, got)
			require.NotSame(t, a, got)
			require.NoError(t, s.ValidateAstraAffinityRoute(t.Context(), got))
			require.Same(t, a.Proxy, got.Proxy)
			require.False(t, got.HasAstraProxyOverride())
			require.Equal(t, a.ProxyID, got.ProxyID)
			require.Equal(t, &astraAffinityRoute{scope: affinityScopeA, proxyID: id, reused: reused}, got.astraAffinity)
			require.Nil(t, a.astraAffinity)
			if !reused {
				s.RememberAstraAffinity(got, completedAffinityResult())
			}
		}
	}
}

func TestAstraAffinityPolicyExplicitPool(t *testing.T) {
	ctx := t.Context()
	pool := []Proxy{{ID: 42, Status: StatusActive}, {ID: 41, Status: StatusActive}}
	s, repo := newAstraPolicyService(pool...)
	repo.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[41,42]}`
	original := &Proxy{ID: 90, Status: StatusActive}
	a := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, ProxyID: new(int64(90)), Proxy: original}
	apply := func() *Account {
		t.Helper()
		got, err := s.ApplyAstraAffinity(ctx, a, affinityScopeA, astraPolicyModel)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.NotSame(t, a, got)
		require.Equal(t, a.ID, got.ID)
		require.True(t, got.HasAstraProxyOverride())
		require.False(t, a.HasAstraProxyOverride())
		require.NotNil(t, got.Proxy)
		require.Contains(t, []int64{41, 42}, got.Proxy.ID)
		require.Equal(t, &got.Proxy.ID, got.ProxyID)
		require.NotNil(t, got.astraAffinity)
		require.Equal(t, affinityScopeA, got.astraAffinity.scope)
		require.Equal(t, got.Proxy.ID, got.astraAffinity.proxyID)
		require.Nil(t, a.astraAffinity)
		require.Same(t, original, a.Proxy)
		require.Equal(t, int64(90), a.Proxy.ID)
		require.Equal(t, new(int64(90)), a.ProxyID)
		return got
	}
	first := apply()
	require.False(t, first.astraAffinity.reused)
	pool[0], pool[1] = pool[1], pool[0]
	require.Equal(t, first.Proxy.ID, apply().Proxy.ID)

	// Seed the other authorized route so reuse cannot pass by simply hashing again.
	bound := int64(41)
	if first.Proxy.ID == bound {
		bound = 42
	}
	route := &astraAffinityRoute{scope: affinityScopeA, proxyID: bound}
	s.RememberAstraAffinity(&Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeOAuth, astraAffinity: route}, completedAffinityResult())
	got := apply()
	require.True(t, got.astraAffinity.reused)
	require.Equal(t, bound, got.Proxy.ID)
	for i := range pool {
		if pool[i].ID == bound {
			pool[i].ExpiresAt = new(time.Now().Add(-time.Hour))
		}
	}
	got = apply()
	require.False(t, got.astraAffinity.reused)
	require.Equal(t, first.Proxy.ID, got.Proxy.ID)
}

func TestAstraAffinityPolicyUnavailablePool(t *testing.T) {
	pool := []Proxy{{ID: 41, Status: StatusActive}, {ID: 42, Status: StatusActive}, {ID: 90, Status: StatusActive}}
	s, _ := newAstraPolicyService(pool...)
	ctx := t.Context()
	require.NoError(t, s.SetAstraAffinityPolicy(ctx, 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41, 42}}))
	pool[0].Status = "inactive"
	pool[1].ExpiresAt = new(time.Now().Add(-time.Hour))
	a := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, ProxyID: new(int64(90)), Proxy: &pool[2]}
	got, err := s.ApplyAstraAffinity(ctx, a, affinityScopeA, astraPolicyModel)
	require.Error(t, err)
	require.Nil(t, got)
	require.Nil(t, a.astraAffinity)
	require.Same(t, &pool[2], a.Proxy)
	require.Equal(t, new(int64(90)), a.ProxyID)
}

func TestAstraAffinityPolicyFixedWSTurns(t *testing.T) {
	for _, change := range []string{
		"expired proxy", "inactive proxy", "deleted proxy", "removed from pool",
		"empty pool", "disabled policy", "deleted policy", "new generation",
	} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			// Only 41 can be selected at connection time. A later turn has a live alternative.
			pool := []Proxy{{ID: 41, Status: StatusActive}, {ID: 42, Status: "inactive"}}
			s, repo := newAstraPolicyService(pool...)
			repo.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[41,42]}`
			a := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			ws, err := s.ApplyAstraAffinity(ctx, a, affinityScopeA, astraPolicyModel)
			require.NoError(t, err)
			require.NotSame(t, a, ws)
			require.True(t, ws.HasAstraProxyOverride())
			require.NotNil(t, ws.Proxy)
			fixed := ws.Proxy
			require.Equal(t, int64(41), fixed.ID)

			finishTurn := func(want string) {
				t.Helper()
				r := completedAffinityResult()
				r.OpenAIWSMode, r.UpstreamTerminalEvent = true, "response.done"
				s.RememberAstraAffinity(ws, r)
				requireAstraCandidate(t, s, affinityScopeA, a.ID, 41)
				s.recordCodexRouteObservation(ws.ID, r.Model, r)
				rows := s.CodexRouteObservations()
				require.NotEmpty(t, rows)
				require.Equal(t, want, rows[0].Affinity)
			}
			finishTurn("saved")
			pool[1].Status = StatusActive
			s.ClearAstraBindings(18)
			require.NoError(t, s.ValidateAstraAffinityRoute(ctx, ws))
			require.Same(t, fixed, ws.Proxy)
			finishTurn("reused")

			// Change the backing data independently of local invalidation so a
			// generation check alone cannot stand in for checking the live route.
			switch change {
			case "expired proxy":
				pool[0].ExpiresAt = new(time.Now().Add(-time.Hour))
			case "inactive proxy":
				pool[0].Status = "inactive"
			case "deleted proxy":
				pool[0] = Proxy{}
			case "removed from pool":
				repo.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[42]}`
			case "empty pool":
				repo.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[]}`
			case "disabled policy":
				repo.values[astraPolicyKey] = `{"enabled":false,"proxy_ids":[41,42]}`
			case "deleted policy":
				delete(repo.values, astraPolicyKey)
			case "new generation":
				s.ClearAstraBindings(a.ID)
			}
			require.Error(t, s.ValidateAstraAffinityRoute(ctx, ws))
			require.Same(t, fixed, ws.Proxy)
			require.Equal(t, int64(41), ws.Proxy.ID)
			require.Equal(t, new(int64(41)), ws.ProxyID)
			require.Equal(t, int64(41), ws.astraAffinity.proxyID)
			require.Nil(t, a.Proxy)
			require.Nil(t, a.ProxyID)
			if change == "new generation" {
				requireAstraCandidate(t, s, affinityScopeA, 0, 0)
				s.RememberAstraAffinity(ws, completedAffinityResult())
				requireAstraCandidate(t, s, affinityScopeA, 0, 0)
			}
		})
	}
}

func TestAstraAffinityPolicyGenerationBeforeRead(t *testing.T) {
	ctx := t.Context()
	s, repo := newAstraPolicyService(Proxy{ID: 41, Status: StatusActive})
	a := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.NoError(t, s.SetAstraAffinityPolicy(ctx, a.ID, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41}}))
	before := s.astraBindingGeneration(a.ID)
	require.NotZero(t, before)
	// Simulate a clear after fetching the policy but before returning it to Apply.
	repo.afterRead = func() { s.ClearAstraBindings(a.ID) }
	ws, err := s.ApplyAstraAffinity(ctx, a, affinityScopeA, astraPolicyModel)
	repo.afterRead = nil
	require.NoError(t, err)
	require.True(t, ws.HasAstraProxyOverride())
	require.Equal(t, before, ws.astraGeneration)
	require.NotEqual(t, before, s.astraBindingGeneration(a.ID))
	s.RememberAstraAffinity(ws, completedAffinityResult())
	requireAstraCandidate(t, s, affinityScopeA, 0, 0)
	require.Error(t, s.ValidateAstraAffinityRoute(ctx, ws))
}
