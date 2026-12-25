package service

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func switchingState(t *testing.T, s *OpenAIGatewayService, id int64) AstraRetentionState {
	t.Helper()
	state, err := s.AstraRetention(t.Context(), id)
	require.NoError(t, err)
	return state
}

func switchingItem(t *testing.T, state AstraRetentionState, id string) AstraRetainedBinding {
	t.Helper()
	require.NotEmpty(t, id)
	for _, item := range state.Items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("binding %q absent from retention state", id)
	return AstraRetainedBinding{}
}

func switchingRoute(t *testing.T, s *OpenAIGatewayService, a *Account, session string) *Account {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("session_id", session)
	key := &APIKey{ID: 7, GroupID: new(int64(3))}
	scope := AstraAffinityScope(c, key, astraPolicyModel)
	got, err := s.ApplyAstraAffinity(t.Context(), a, scope, astraPolicyModel)
	require.NoError(t, err)
	if session == "" {
		require.Same(t, a, got)
		return got
	}
	require.NotEmpty(t, scope)
	require.NotSame(t, a, got)
	require.Equal(t, a.ID, got.ID)
	require.Equal(t, a.Credentials, got.Credentials)
	require.True(t, got.HasAstraProxyOverride())
	require.NotNil(t, got.Proxy)
	require.Equal(t, &got.Proxy.ID, got.ProxyID)
	require.NotNil(t, got.astraAffinity)
	require.Equal(t, scope, got.astraAffinity.scope)
	require.Equal(t, got.Proxy.ID, got.astraAffinity.proxyID)
	return got
}

// Admit two independent turns before either completes. Each sees just one
// active proxy, so the fixture does not depend on hash order or cache internals.
func switchingPair(t *testing.T, s *OpenAIGatewayService, a *Account) (AstraRetainedBinding, AstraRetainedBinding) {
	t.Helper()
	pool := s.settingService.proxyRepo.(*astraPolicyProxies).all
	pool[0].Status = "inactive"
	first := switchingRoute(t, s, a, "first")
	pool[0].Status, pool[1].Status = StatusActive, "inactive"
	second := switchingRoute(t, s, a, "second")
	pool[1].Status = StatusActive
	require.Equal(t, int64(41), first.Proxy.ID)
	require.Equal(t, int64(42), second.Proxy.ID)
	s.RememberAstraAffinity(first, completedAffinityResult())
	s.RememberAstraAffinity(second, completedAffinityResult())
	state := switchingState(t, s, a.ID)
	require.Len(t, state.Items, 2)
	left, right := state.Items[0], state.Items[1]
	if left.ProxyID == 42 {
		left, right = right, left
	}
	require.Equal(t, int64(41), left.ProxyID)
	require.Equal(t, int64(42), right.ProxyID)
	require.NotEmpty(t, left.ID)
	require.NotEmpty(t, right.ID)
	require.NotEqual(t, left.ID, right.ID)
	return left, right
}

func TestAstraRetentionManualSelectionOnlyRoutesNewExplicitSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, settings := newAstraMonitorFixture()
		ctx := t.Context()
		original := a.Proxy
		a.Credentials = map[string]any{"api_key": "first-account"}
		other := *a
		other.ID = 18
		other.Credentials = map[string]any{"api_key": "other-account"}
		s.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{*a, other}}
		settings.values[astraAffinitySettingKey(other.ID)] = settings.values[astraPolicyKey]
		left, right := switchingPair(t, s, a)
		// Select against the ordinary route for the same new scope on account 18.
		baseline := switchingRoute(t, s, &other, "fresh").Proxy.ID
		selected, existing, session := right, left, "first"
		if baseline == 42 {
			selected, existing, session = left, right, "second"
		}
		require.Equal(t, baseline, existing.ProxyID)
		require.NoError(t, s.SetAstraRetention(ctx, a.ID, selected.ID, 0))
		require.ErrorIs(t, s.SetAstraRetention(ctx, other.ID, selected.ID, 37), ErrInvalidAstraRetention)
		require.False(t, s.ReleaseAstraBinding(other.ID, selected.ID))
		require.Equal(t, 300, switchingState(t, s, other.ID).AutoSwitchSeconds)
		require.Equal(t, baseline, switchingRoute(t, s, &other, "fresh").Proxy.ID)
		require.Same(t, original, switchingRoute(t, s, a, "").Proxy)

		time.Sleep(5 * time.Second)
		old := switchingRoute(t, s, a, session)
		require.True(t, old.astraAffinity.reused)
		require.Equal(t, existing.ProxyID, old.Proxy.ID)
		s.RememberAstraAffinity(old, completedAffinityResult())
		state := switchingState(t, s, a.ID)
		require.Equal(t, selected.ID, state.SelectedID)
		require.Equal(t, selected.ID, state.CurrentID)
		require.Nil(t, state.NextSwitchAt)
		updated := switchingItem(t, state, existing.ID)
		require.True(t, updated.SavedAt.Equal(existing.SavedAt))
		require.True(t, updated.LastUsedAt.Equal(time.Now()))
		require.True(t, updated.ExpiresAt.Equal(time.Now().Add(s.openAIWSSessionStickyTTL())))
		require.Equal(t, 1, updated.ReuseCount)

		// Read fresh credentials for the selected proxy and keep the new session independent.
		for i, p := range s.settingService.proxyRepo.(*astraPolicyProxies).all {
			if p.ID == selected.ProxyID {
				s.settingService.proxyRepo.(*astraPolicyProxies).all[i].Username = "updated-user"
			}
		}
		a.Credentials = map[string]any{"api_key": "current-account"}
		fresh := switchingRoute(t, s, a, "fresh")
		require.Equal(t, selected.ProxyID, fresh.Proxy.ID)
		require.Equal(t, "updated-user", fresh.Proxy.Username)
		require.False(t, fresh.astraAffinity.reused)
		requireAstraCandidate(t, s, fresh.astraAffinity.scope, 0, 0)
		s.RememberAstraAffinity(fresh, completedAffinityResult())
		requireAstraCandidate(t, s, fresh.astraAffinity.scope, a.ID, selected.ProxyID)
		state = switchingState(t, s, a.ID)
		require.Len(t, state.Items, 3)
		require.Equal(t, selected, switchingItem(t, state, selected.ID))
		require.True(t, s.ReleaseAstraBinding(a.ID, selected.ID))
		require.False(t, s.ReleaseAstraBinding(a.ID, selected.ID))
		state = switchingState(t, s, a.ID)
		require.Empty(t, state.SelectedID)
		require.NotEqual(t, selected.ID, state.CurrentID)
		require.Len(t, state.Items, 2)
		require.True(t, switchingRoute(t, s, a, "fresh").astraAffinity.reused)
		require.Same(t, original, a.Proxy)
		require.Equal(t, int64(90), a.Proxy.ID)
		require.Equal(t, new(int64(90)), a.ProxyID)
		require.Nil(t, a.astraAffinity)
		require.False(t, a.HasAstraProxyOverride())
	})
}

func TestAstraRetentionPolicyReconcilesLiveConversations(t *testing.T) {
	for _, keep := range []bool{true, false} {
		name := "remove selected"
		if keep {
			name = "keep selected"
		}
		t.Run(name, func(t *testing.T) {
			s, a, _ := newAstraMonitorFixture()
			ctx := t.Context()
			left, right := switchingPair(t, s, a)
			selected := right.ID
			if keep {
				selected = left.ID
			}
			require.NoError(t, s.SetAstraRetention(ctx, a.ID, selected, 0))
			first := switchingRoute(t, s, a, "first").astraAffinity.scope
			second := switchingRoute(t, s, a, "second").astraAffinity.scope
			policy := AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{42, 41}}
			require.NoError(t, s.SetAstraAffinityPolicy(ctx, a.ID, policy))
			state := switchingState(t, s, a.ID)
			require.ElementsMatch(t, []AstraRetainedBinding{left, right}, state.Items)
			require.Equal(t, selected, state.SelectedID)
			requireAstraCandidate(t, s, first, a.ID, 41)
			requireAstraCandidate(t, s, second, a.ID, 42)

			policy.ProxyIDs = []int64{41}
			require.NoError(t, s.SetAstraAffinityPolicy(ctx, a.ID, policy))
			state = switchingState(t, s, a.ID)
			require.Equal(t, []AstraRetainedBinding{left}, state.Items)
			if keep {
				require.Equal(t, left.ID, state.SelectedID)
			} else {
				require.Empty(t, state.SelectedID)
			}
			requireAstraCandidate(t, s, first, a.ID, 41)
			requireAstraCandidate(t, s, second, 0, 0)
			require.ErrorIs(t, s.SetAstraRetention(ctx, a.ID, right.ID, 0), ErrInvalidAstraRetention)
			require.Equal(t, int64(41), switchingRoute(t, s, a, "third").Proxy.ID)

			policy.Enabled = false
			require.NoError(t, s.SetAstraAffinityPolicy(ctx, a.ID, policy))
			state = switchingState(t, s, a.ID)
			require.Empty(t, state.Items)
			require.Empty(t, state.SelectedID)
			require.Empty(t, state.CurrentID)
			require.Nil(t, state.NextSwitchAt)
			requireAstraCandidate(t, s, first, 0, 0)
		})
	}
}

func TestAstraRetentionAutomaticSwitchUsesDistinctProxies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _ := newAstraMonitorFixture()
		left, right := switchingPair(t, s, a)
		require.NoError(t, s.SetAstraRetention(t.Context(), a.ID, "", 37))
		state := switchingState(t, s, a.ID)
		require.Empty(t, state.SelectedID)
		require.Equal(t, 37, state.AutoSwitchSeconds)
		require.NotNil(t, state.NextSwitchAt)
		require.True(t, state.NextSwitchAt.Equal(time.Now().Add(37*time.Second)))
		initial := switchingItem(t, state, state.CurrentID)
		require.Equal(t, initial.ProxyID, switchingRoute(t, s, a, "before").Proxy.ID)
		time.Sleep(37*time.Second - time.Nanosecond)
		require.Equal(t, initial.ID, switchingState(t, s, a.ID).CurrentID)
		time.Sleep(time.Nanosecond)
		// Routing must switch even if no admin polls the state at the deadline.
		after := switchingRoute(t, s, a, "after")
		state = switchingState(t, s, a.ID)
		next := switchingItem(t, state, state.CurrentID)
		require.NotEqual(t, initial.ProxyID, next.ProxyID)
		require.Equal(t, next.ProxyID, after.Proxy.ID)
		require.False(t, after.astraAffinity.reused)
		require.Equal(t, left.ProxyID, switchingRoute(t, s, a, "first").Proxy.ID)
		require.Equal(t, right.ProxyID, switchingRoute(t, s, a, "second").Proxy.ID)
		require.NotNil(t, state.NextSwitchAt)
		require.True(t, state.NextSwitchAt.Equal(time.Now().Add(37*time.Second)))
		time.Sleep(37 * time.Second)
		require.Equal(t, initial.ID, switchingState(t, s, a.ID).CurrentID)
		require.NoError(t, s.SetAstraRetention(t.Context(), a.ID, "", 0))
		state = switchingState(t, s, a.ID)
		require.Nil(t, state.NextSwitchAt)
		time.Sleep(6 * time.Minute)
		require.Equal(t, state.CurrentID, switchingState(t, s, a.ID).CurrentID)
	})
}

func TestAstraRetentionSingleProxyKeepsHealthPreference(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _ := newAstraMonitorFixture()
		left, right := switchingPair(t, s, a)
		require.True(t, s.ReleaseAstraBinding(a.ID, left.ID))
		st := startAstraMonitorTest(t, s, func(context.Context, *Account) AstraProbeResult {
			return AstraProbeResult{Outcome: "ok"}
		})
		require.Equal(t, left.ProxyID, st.PreferredProxyID)
		s.StopAstraProbe(a.ID)
		for _, count := range []int{1, 2} {
			require.NoError(t, s.SetAstraRetention(t.Context(), a.ID, "", 15))
			state := switchingState(t, s, a.ID)
			require.Len(t, state.Items, count)
			require.Nil(t, state.NextSwitchAt)
			time.Sleep(15 * time.Second)
			require.Equal(t, state.CurrentID, switchingState(t, s, a.ID).CurrentID)
			require.Equal(t, left.ProxyID, switchingRoute(t, s, a, "health").Proxy.ID)
			require.Equal(t, right.ProxyID, switchingRoute(t, s, a, "second").Proxy.ID)
			if count == 1 {
				require.NoError(t, s.SetAstraRetention(t.Context(), a.ID, right.ID, 0))
				duplicate := switchingRoute(t, s, a, "duplicate")
				require.Equal(t, right.ProxyID, duplicate.Proxy.ID)
				s.RememberAstraAffinity(duplicate, completedAffinityResult())
			}
		}
	})
}

func TestAstraRetentionSelectionExpiresWithBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _ := newAstraMonitorFixture()
		left, _ := switchingPair(t, s, a)
		require.True(t, left.SavedAt.Equal(time.Now()))
		require.True(t, left.ExpiresAt.Equal(time.Now().Add(s.openAIWSSessionStickyTTL())))
		require.NoError(t, s.SetAstraRetention(t.Context(), a.ID, left.ID, 0))
		time.Sleep(time.Until(left.ExpiresAt) - time.Nanosecond)
		require.Equal(t, left.ID, switchingState(t, s, a.ID).SelectedID)
		time.Sleep(time.Nanosecond)
		state := switchingState(t, s, a.ID)
		require.Empty(t, state.Items)
		require.Empty(t, state.SelectedID)
		require.Empty(t, state.CurrentID)
		require.ErrorIs(t, s.SetAstraRetention(t.Context(), a.ID, left.ID, 0), ErrInvalidAstraRetention)
	})
}

func TestAstraRetentionRejectsUnavailableProxy(t *testing.T) {
	for _, change := range []string{"inactive", "expired", "deleted"} {
		t.Run(change, func(t *testing.T) {
			s, a, _ := newAstraMonitorFixture()
			left, right := switchingPair(t, s, a)
			require.NoError(t, s.SetAstraRetention(t.Context(), a.ID, right.ID, 0))
			p := &s.settingService.proxyRepo.(*astraPolicyProxies).all[0]
			require.Equal(t, right.ProxyID, p.ID)
			switch change {
			case "inactive":
				p.Status = "inactive"
			case "expired":
				p.ExpiresAt = new(time.Now().Add(-time.Minute))
			case "deleted":
				*p = Proxy{}
			}
			require.Equal(t, left.ProxyID, switchingRoute(t, s, a, "fresh").Proxy.ID)
			state := switchingState(t, s, a.ID)
			require.Empty(t, state.SelectedID)
			require.NotEqual(t, right.ID, state.CurrentID)
			require.ErrorIs(t, s.SetAstraRetention(t.Context(), a.ID, right.ID, 0), ErrInvalidAstraRetention)
		})
	}
}

func TestAstraRetentionPersistsOnlySwitchInterval(t *testing.T) {
	s, a, settings := newAstraMonitorFixture()
	ctx := t.Context()
	require.Equal(t, 300, switchingState(t, s, a.ID).AutoSwitchSeconds)
	left, _ := switchingPair(t, s, a)
	policy := settings.values[astraPolicyKey]
	for _, seconds := range []int{15, 86400, 0, 37} {
		require.NoError(t, s.SetAstraRetention(ctx, a.ID, left.ID, seconds))
		require.Equal(t, seconds, switchingState(t, s, a.ID).AutoSwitchSeconds)
	}
	for _, seconds := range []int{-1, 1, 14, 86401} {
		require.ErrorIs(t, s.SetAstraRetention(ctx, a.ID, "", seconds), ErrInvalidAstraRetention)
	}
	require.ErrorIs(t, s.SetAstraRetention(ctx, a.ID, "unknown", 15), ErrInvalidAstraRetention)
	require.ErrorIs(t, s.SetAstraRetention(ctx, 0, "", 15), ErrInvalidAstraRetention)
	require.Equal(t, left.ID, switchingState(t, s, a.ID).SelectedID)
	require.Equal(t, map[string]string{astraPolicyKey: policy, "openai_astra_switch_seconds_17": "37"}, settings.values)

	reloaded, account, repo := newAstraMonitorFixture()
	repo.values = maps.Clone(settings.values)
	state := switchingState(t, reloaded, account.ID)
	require.Equal(t, 37, state.AutoSwitchSeconds)
	require.Empty(t, state.SelectedID)
	require.Empty(t, state.CurrentID)
	require.Empty(t, state.Items)
	require.Nil(t, state.NextSwitchAt)
}

func TestAstraRetentionStalePoolCannotUndoNewChoice(t *testing.T) {
	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, a, settings := newAstraMonitorFixture()
				ctx := t.Context()
				require.NoError(t, s.SetAstraAffinityPolicy(ctx, a.ID, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41}}))
				var left, right AstraRetainedBinding
				var deadline *time.Time
				settings.afterRead = func() {
					settings.afterRead = nil
					require.NoError(t, s.SetAstraAffinityPolicy(ctx, a.ID, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41, 42}}))
					left, right = switchingPair(t, s, a)
					if mode == "manual" {
						require.NoError(t, s.SetAstraRetention(ctx, a.ID, right.ID, 0))
						return
					}
					require.NoError(t, s.SetAstraRetention(ctx, a.ID, "", 37))
					deadline = switchingState(t, s, a.ID).NextSwitchAt
					require.NotNil(t, deadline)
					<-time.After(5 * time.Second)
				}

				// Only the effect on the newer bindings and choice matters, not the stale route.
				_, _ = s.ApplyAstraAffinity(ctx, a, affinityScopeA, astraPolicyModel)
				state := switchingState(t, s, a.ID)
				require.ElementsMatch(t, []AstraRetainedBinding{left, right}, state.Items)
				if mode == "manual" {
					require.Equal(t, right.ID, state.SelectedID)
					require.Equal(t, int64(42), switchingRoute(t, s, a, "fresh").Proxy.ID)
				} else {
					require.Equal(t, deadline, state.NextSwitchAt)
				}
			})
		})
	}
}
