package service

import (
	"encoding/json"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func setAstraInactiveTestPool(t *testing.T, s *OpenAIGatewayService, id int64, proxies ...int64) {
	t.Helper()
	require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), id, AstraAffinityPolicy{Enabled: true, ProxyIDs: proxies}))
}

func TestAstraInactiveRemovalPreservesOnlyDisplayMetadata(t *testing.T) {
	s, a, _ := newAstraMonitorFixture()
	ctx := t.Context()
	state := switchingState(t, s, a.ID)
	data, err := json.Marshal(state)
	require.NoError(t, err)
	require.JSONEq(t, `{"items":[],"selected_id":"","current_id":"","auto_switch_seconds":300,"next_switch_at":null}`, string(data))

	kept, removed := switchingPair(t, s, a)
	route := switchingRoute(t, s, a, "second")
	s.RememberAstraAffinity(route, completedAffinityResult())
	removed = switchingItem(t, switchingState(t, s, a.ID), removed.ID)
	require.Equal(t, 1, removed.ReuseCount)
	require.NoError(t, s.SetAstraRetention(ctx, a.ID, removed.ID, 37))
	setAstraInactiveTestPool(t, s, a.ID, kept.ProxyID)
	state = switchingState(t, s, a.ID)
	require.Equal(t, []AstraRetainedBinding{kept}, state.Items)
	require.Equal(t, []AstraRetainedBinding{removed}, state.Inactive)
	require.Equal(t, 1, s.AstraBindingCount(a.ID))
	require.Empty(t, state.SelectedID)
	require.Empty(t, state.CurrentID)
	require.Nil(t, state.NextSwitchAt)
	requireAstraCandidate(t, s, route.astraAffinity.scope, 0, 0)
	require.ErrorIs(t, s.ValidateAstraAffinityRoute(ctx, route), errAstraRouteRevoked)
	require.ErrorIs(t, s.SetAstraRetention(ctx, a.ID, removed.ID, 15), ErrInvalidAstraRetention)
	require.Equal(t, state, switchingState(t, s, a.ID))
	miss := switchingRoute(t, s, a, "second")
	require.False(t, miss.astraAffinity.reused)
	require.Equal(t, kept.ProxyID, miss.Proxy.ID)

	data, err = json.Marshal(state)
	require.NoError(t, err)
	require.NotContains(t, string(data), route.astraAffinity.scope)
	want, err := json.Marshal(map[string]any{
		"items": []AstraRetainedBinding{kept}, "selected_id": "", "current_id": "",
		"auto_switch_seconds": 37, "next_switch_at": nil,
		"inactive": []map[string]any{{
			"id": removed.ID, "proxy_id": removed.ProxyID, "saved_at": removed.SavedAt,
			"last_used_at": removed.LastUsedAt, "reuse_count": removed.ReuseCount, "expires_at": removed.ExpiresAt,
		}},
	})
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(data))
}

func TestAstraInactiveReapprovalRequiresExplicitReselection(t *testing.T) {
	s, a, _ := newAstraMonitorFixture()
	ctx := t.Context()
	kept, removed := switchingPair(t, s, a)
	old := switchingRoute(t, s, a, "second")
	scope := old.astraAffinity.scope
	require.NoError(t, s.SetAstraRetention(ctx, a.ID, removed.ID, 37))
	setAstraInactiveTestPool(t, s, a.ID, kept.ProxyID)
	// This turn used the replacement proxy before the original scope was restored.
	pending := switchingRoute(t, s, a, "second")
	require.Equal(t, kept.ProxyID, pending.Proxy.ID)
	setAstraInactiveTestPool(t, s, a.ID, kept.ProxyID, removed.ProxyID)
	s.RememberAstraAffinity(old, completedAffinityResult())
	requireAstraCandidate(t, s, scope, 0, 0)
	require.False(t, switchingRoute(t, s, a, "second").astraAffinity.reused)
	state := switchingState(t, s, a.ID)
	require.Equal(t, []AstraRetainedBinding{removed}, state.Inactive)
	require.Equal(t, []AstraRetainedBinding{kept}, state.Items)
	require.Equal(t, 1, s.AstraBindingCount(a.ID))
	require.Empty(t, state.SelectedID)
	require.Empty(t, state.CurrentID)
	require.Nil(t, state.NextSwitchAt)

	setAstraInactiveTestPool(t, s, 18, removed.ProxyID)
	require.Empty(t, switchingState(t, s, 18).Inactive)
	require.ErrorIs(t, s.SetAstraRetention(ctx, 18, removed.ID, 37), ErrInvalidAstraRetention)
	proxy := &s.settingService.proxyRepo.(*astraPolicyProxies).all[0]
	require.Equal(t, removed.ProxyID, proxy.ID)
	proxy.Status = "inactive"
	require.ErrorIs(t, s.SetAstraRetention(ctx, a.ID, removed.ID, 37), ErrInvalidAstraRetention)
	requireAstraCandidate(t, s, scope, 0, 0)
	proxy.Status = StatusActive
	require.NoError(t, s.SetAstraRetention(ctx, a.ID, removed.ID, 37))
	state = switchingState(t, s, a.ID)
	require.Empty(t, state.Inactive)
	require.ElementsMatch(t, []AstraRetainedBinding{kept, removed}, state.Items)
	require.Equal(t, 2, s.AstraBindingCount(a.ID))
	require.Equal(t, removed.ID, state.SelectedID)
	require.Equal(t, removed.ID, state.CurrentID)
	requireAstraCandidate(t, s, scope, a.ID, removed.ProxyID)
	require.True(t, switchingRoute(t, s, a, "second").astraAffinity.reused)
	require.Equal(t, kept.ProxyID, switchingRoute(t, s, a, "first").Proxy.ID)
	fresh := switchingRoute(t, s, a, "fresh")
	require.Equal(t, removed.ProxyID, fresh.Proxy.ID)
	requireAstraCandidate(t, s, fresh.astraAffinity.scope, 0, 0)

	for _, stale := range []*Account{old, pending} {
		late := completedAffinityResult()
		s.RememberAstraAffinity(stale, late)
		require.Empty(t, late.astraAffinity)
		requireAstraCandidate(t, s, scope, a.ID, removed.ProxyID)
		require.Equal(t, state, switchingState(t, s, a.ID))
	}
}

func TestAstraInactiveReselectionCannotReplaceNewerBinding(t *testing.T) {
	for _, owner := range []int64{17, 18} {
		t.Run(fmt.Sprintf("owner-%d", owner), func(t *testing.T) {
			s, a, _ := newAstraMonitorFixture()
			setAstraInactiveTestPool(t, s, a.ID, 42)
			old := switchingRoute(t, s, a, "shared-scope")
			s.RememberAstraAffinity(old, completedAffinityResult())
			removed := retainedAstraItems(t, s, a.ID, 1)[0]
			setAstraInactiveTestPool(t, s, a.ID, 41)
			current := *a
			current.ID = owner
			if owner != a.ID {
				setAstraInactiveTestPool(t, s, owner, 41)
			}
			s.RememberAstraAffinity(switchingRoute(t, s, &current, "shared-scope"), completedAffinityResult())
			newer := retainedAstraItems(t, s, owner, 1)[0]
			setAstraInactiveTestPool(t, s, a.ID, 41, 42)
			require.Equal(t, []AstraRetainedBinding{removed}, switchingState(t, s, a.ID).Inactive)
			requireAstraCandidate(t, s, old.astraAffinity.scope, owner, 41)
			if err := s.SetAstraRetention(t.Context(), a.ID, removed.ID, 0); err != nil {
				require.ErrorIs(t, err, ErrInvalidAstraRetention)
			}
			requireAstraCandidate(t, s, old.astraAffinity.scope, owner, 41)
			require.Equal(t, newer, retainedAstraItems(t, s, owner, 1)[0])
			s.RememberAstraAffinity(old, completedAffinityResult())
			require.True(t, s.ReleaseAstraBinding(a.ID, removed.ID))
			requireAstraCandidate(t, s, old.astraAffinity.scope, owner, 41)
			require.Equal(t, newer, retainedAstraItems(t, s, owner, 1)[0])
		})
	}
}

func TestAstraInactiveDirectPoolAndReleaseByOriginalID(t *testing.T) {
	s, a, _ := newAstraMonitorFixture()
	left, right := switchingPair(t, s, a)
	first := switchingRoute(t, s, a, "first")
	second := switchingRoute(t, s, a, "second")
	setAstraInactiveTestPool(t, s, a.ID, left.ProxyID)
	setAstraInactiveTestPool(t, s, a.ID)
	state := switchingState(t, s, a.ID)
	require.ElementsMatch(t, []AstraRetainedBinding{left, right}, state.Inactive)
	require.Empty(t, state.Items)
	require.Zero(t, s.AstraBindingCount(a.ID))
	requireAstraCandidate(t, s, first.astraAffinity.scope, 0, 0)
	requireAstraCandidate(t, s, second.astraAffinity.scope, 0, 0)
	require.ErrorIs(t, s.SetAstraRetention(t.Context(), a.ID, left.ID, 0), ErrInvalidAstraRetention)
	require.False(t, s.ReleaseAstraBinding(18, right.ID))
	require.True(t, s.ReleaseAstraBinding(a.ID, right.ID))
	require.False(t, s.ReleaseAstraBinding(a.ID, right.ID))
	setAstraInactiveTestPool(t, s, a.ID, 41, 42)
	s.RememberAstraAffinity(second, completedAffinityResult())
	require.ErrorIs(t, s.SetAstraRetention(t.Context(), a.ID, right.ID, 0), ErrInvalidAstraRetention)
	require.Equal(t, []AstraRetainedBinding{left}, switchingState(t, s, a.ID).Inactive)
	requireAstraCandidate(t, s, second.astraAffinity.scope, 0, 0)
}

func TestAstraInactiveExpiresAtOriginalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _ := newAstraMonitorFixture()
		left, right := switchingPair(t, s, a)
		time.Sleep(s.openAIWSSessionStickyTTL() / 2)
		setAstraInactiveTestPool(t, s, a.ID)
		setAstraInactiveTestPool(t, s, a.ID, 41, 42)
		time.Sleep(time.Until(left.ExpiresAt) - time.Nanosecond)
		require.ElementsMatch(t, []AstraRetainedBinding{left, right}, switchingState(t, s, a.ID).Inactive)
		time.Sleep(time.Nanosecond)
		require.False(t, s.ReleaseAstraBinding(a.ID, left.ID))
		require.ErrorIs(t, s.SetAstraRetention(t.Context(), a.ID, right.ID, 0), ErrInvalidAstraRetention)
		state := switchingState(t, s, a.ID)
		require.Empty(t, state.Inactive)
		require.Empty(t, state.Items)
		data, err := json.Marshal(state)
		require.NoError(t, err)
		require.NotContains(t, string(data), `"inactive"`)
	})
}

func TestAstraInactiveClearAndDisableAreAccountLocal(t *testing.T) {
	for _, action := range []string{"clear", "disable"} {
		t.Run(action, func(t *testing.T) {
			s, a, _ := newAstraMonitorFixture()
			left, right := switchingPair(t, s, a)
			setAstraInactiveTestPool(t, s, a.ID, left.ProxyID)
			require.Equal(t, []AstraRetainedBinding{right}, switchingState(t, s, a.ID).Inactive)
			setAstraInactiveTestPool(t, s, 18, 42)
			s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 18, 42, affinityScopeA), completedAffinityResult())
			other := retainedAstraItems(t, s, 18, 1)[0]
			setAstraInactiveTestPool(t, s, 18, 41)
			if action == "clear" {
				s.ClearAstraBindings(a.ID)
			} else {
				require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), a.ID, AstraAffinityPolicy{}))
			}
			setAstraInactiveTestPool(t, s, a.ID, 41, 42)
			state := switchingState(t, s, a.ID)
			require.Empty(t, state.Items)
			require.Empty(t, state.Inactive)
			require.Zero(t, s.AstraBindingCount(a.ID))
			require.ErrorIs(t, s.SetAstraRetention(t.Context(), a.ID, right.ID, 0), ErrInvalidAstraRetention)
			require.Equal(t, []AstraRetainedBinding{other}, switchingState(t, s, 18).Inactive)
		})
	}
}

func TestAstraInactiveSharesGlobalCapacityWithActiveBindings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _ := newAstraMonitorFixture()
		setAstraInactiveTestPool(t, s, a.ID, 42)
		for i := range astraBindingCapacity {
			time.Sleep(time.Millisecond)
			route := switchingRoute(t, s, a, fmt.Sprintf("old-%d", i))
			s.RememberAstraAffinity(route, completedAffinityResult())
		}
		setAstraInactiveTestPool(t, s, a.ID, 41)
		require.Len(t, switchingState(t, s, a.ID).Inactive, astraBindingCapacity)
		require.Zero(t, s.AstraBindingCount(a.ID))
		setAstraInactiveTestPool(t, s, 18, 41)
		time.Sleep(time.Millisecond)
		s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 18, 41, affinityScopeA), completedAffinityResult())
		requireAstraCandidate(t, s, affinityScopeA, 18, 41)
		active := retainedAstraItems(t, s, 18, 1)
		inactive := switchingState(t, s, a.ID).Inactive
		require.Equal(t, astraBindingCapacity, len(active)+len(inactive))
		setAstraInactiveTestPool(t, s, 18)
		require.Equal(t, active, switchingState(t, s, 18).Inactive)
		require.Equal(t, astraBindingCapacity, len(switchingState(t, s, a.ID).Inactive)+len(active))
	})
}
