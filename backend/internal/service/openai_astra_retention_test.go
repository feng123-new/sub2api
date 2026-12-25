package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func newAstraRetentionTestService() *OpenAIGatewayService {
	s, repo := newAstraPolicyService()
	for _, id := range []int64{17, 18} {
		repo.values[astraAffinitySettingKey(id)] = `{"enabled":true,"proxy_ids":[]}`
	}
	return s
}

func astraRetentionTestRoute(t *testing.T, s *OpenAIGatewayService, id, proxyID int64, scope string) *Account {
	t.Helper()
	a := &Account{
		ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		ProxyID: &proxyID, Proxy: &Proxy{ID: proxyID, Status: StatusActive},
	}
	selected, err := s.ApplyAstraAffinity(t.Context(), a, scope, astraPolicyModel)
	require.NoError(t, err)
	require.NotNil(t, selected)
	require.NotNil(t, selected.astraAffinity)
	return selected
}

func retainedAstraItems(t *testing.T, s *OpenAIGatewayService, id int64, want int) []AstraRetainedBinding {
	t.Helper()
	state, err := s.AstraRetention(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, want, len(state.Items))
	require.Equal(t, want, s.AstraBindingCount(id))
	return state.Items
}

func TestAstraRetentionVerifiedReuseRenewsTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newAstraRetentionTestService()
		route := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
		failed := completedAffinityResult()
		failed.astra.Completed = false
		s.RememberAstraAffinity(route, failed)
		retainedAstraItems(t, s, 17, 0)

		time.Sleep(time.Second)
		saved := time.Now()
		first := completedAffinityResult()
		s.RememberAstraAffinity(route, first)
		require.Equal(t, "saved", first.astraAffinity)
		item := retainedAstraItems(t, s, 17, 1)[0]
		require.NotEmpty(t, strings.TrimSpace(item.ID))
		require.False(t, strings.Contains(item.ID, affinityScopeA))
		require.Equal(t, int64(41), item.ProxyID)
		require.True(t, item.SavedAt.Equal(saved))
		require.True(t, item.LastUsedAt.Equal(saved))
		require.Zero(t, item.ReuseCount)
		require.True(t, item.ExpiresAt.Equal(saved.Add(openaiStickySessionTTL)))

		time.Sleep(openaiStickySessionTTL / 2)
		repeat := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
		failed = completedAffinityResult()
		failed.OpenAIWSMode, failed.UpstreamTerminalEvent = true, "response.failed"
		s.RememberAstraAffinity(repeat, failed)
		require.True(t, item == retainedAstraItems(t, s, 17, 1)[0], "a failed turn changed retention")

		// A fixed WebSocket route can span turns without a new lookup.
		for i, account := range []*Account{repeat, route} {
			time.Sleep(time.Second)
			r := completedAffinityResult()
			if account == route {
				r.OpenAIWSMode, r.UpstreamTerminalEvent = true, "response.done"
			}
			s.RememberAstraAffinity(account, r)
			require.Equal(t, "reused", r.astraAffinity)
			got := retainedAstraItems(t, s, 17, 1)[0]
			require.True(t, got.ID == item.ID)
			require.Equal(t, item.ProxyID, got.ProxyID)
			require.True(t, got.SavedAt.Equal(saved))
			require.True(t, got.LastUsedAt.Equal(time.Now()))
			require.Equal(t, i+1, got.ReuseCount)
			require.True(t, got.ExpiresAt.Equal(time.Now().Add(openaiStickySessionTTL)))
		}
		time.Sleep(time.Until(item.ExpiresAt))
		requireAstraCandidate(t, s, affinityScopeA, 17, 41)
		renewed := retainedAstraItems(t, s, 17, 1)[0]
		time.Sleep(time.Until(renewed.ExpiresAt))
		retainedAstraItems(t, s, 17, 0)
		requireAstraCandidate(t, s, affinityScopeA, 0, 0)
	})
}

func TestAstraRetentionExpiredRouteStartsFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newAstraRetentionTestService()
		s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 17, 41, affinityScopeA), completedAffinityResult())
		before := retainedAstraItems(t, s, 17, 1)[0]
		pending := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
		require.True(t, pending.astraAffinity.reused)
		// No intervening lookup to prune the expired entry.
		time.Sleep(time.Until(before.ExpiresAt))
		r := completedAffinityResult()
		s.RememberAstraAffinity(pending, r)
		require.Equal(t, "saved", r.astraAffinity)
		after := retainedAstraItems(t, s, 17, 1)[0]
		require.True(t, after.ID != "" && after.ID != before.ID)
		require.Zero(t, after.ReuseCount)
		require.True(t, after.SavedAt.Equal(time.Now()))
		require.True(t, after.LastUsedAt.Equal(time.Now()))
	})
}

func TestAstraRetentionReplacementDoesNotCountAsReuse(t *testing.T) {
	for _, tc := range []struct {
		name        string
		id, proxyID int64
	}{
		{name: "proxy", id: 17, proxyID: 42},
		{name: "account", id: 18, proxyID: 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newAstraRetentionTestService()
				s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 17, 41, affinityScopeA), completedAffinityResult())
				before := retainedAstraItems(t, s, 17, 1)[0]
				pending := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
				require.True(t, pending.astraAffinity.reused)
				time.Sleep(time.Second)
				s.RememberAstraAffinity(astraRetentionTestRoute(t, s, tc.id, tc.proxyID, affinityScopeA), completedAffinityResult())
				replacement := retainedAstraItems(t, s, tc.id, 1)[0]
				require.True(t, replacement.ID != "" && replacement.ID != before.ID)
				require.Equal(t, tc.proxyID, replacement.ProxyID)
				require.True(t, replacement.SavedAt.Equal(time.Now()))
				require.Zero(t, replacement.ReuseCount)
				if tc.id != 17 {
					retainedAstraItems(t, s, 17, 0)
				}

				// The lookup hit is stale by the time this turn completes.
				r := completedAffinityResult()
				s.RememberAstraAffinity(pending, r)
				require.NotEqual(t, "reused", r.astraAffinity)
				owner, _ := s.astraCandidate(affinityScopeA)
				require.Contains(t, []int64{17, tc.id}, owner)
				require.Zero(t, retainedAstraItems(t, s, owner, 1)[0].ReuseCount)
			})
		})
	}
}

func TestAstraRetentionJSONOnlyExposesMetadata(t *testing.T) {
	s := newAstraRetentionTestService()
	r := completedAffinityResult()
	r.RequestID, r.ResponseID = "private-request", "private-response"
	r.UpstreamHeaders = http.Header{"X-Codex-Turn-State": {"private-turn"}}
	r.wsReplayInput = []json.RawMessage{json.RawMessage(`{"role":"user","content":"private-input"}`)}
	r.wsReplayInputExists = true
	s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 17, 41, affinityScopeA), r)
	state, err := s.AstraRetention(t.Context(), 17)
	require.NoError(t, err)
	require.Equal(t, 1, len(state.Items))
	data, err := json.Marshal(state)
	require.NoError(t, err)
	for _, marker := range []string{affinityScopeA, r.RequestID, r.ResponseID, "private-turn", "private-input"} {
		require.False(t, strings.Contains(string(data), marker), "retention exposed private turn data")
	}
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	for key := range fields {
		require.True(t, slices.Contains([]string{"items", "selected_id", "auto_switch_seconds", "current_id", "next_switch_at"}, key))
	}
	var rows []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(fields["items"], &rows))
	require.Equal(t, 1, len(rows))
	item := state.Items[0]
	want := map[string]any{
		"id": item.ID, "proxy_id": item.ProxyID, "saved_at": item.SavedAt,
		"last_used_at": item.LastUsedAt, "reuse_count": item.ReuseCount, "expires_at": item.ExpiresAt,
	}
	require.Equal(t, len(want), len(rows[0]))
	for key, value := range want {
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		require.True(t, string(rows[0][key]) == string(encoded), "incorrect retention field: %s", key)
	}
}

func TestAstraRetentionBoundedByAffinityCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newAstraRetentionTestService()
		for i := 0; i <= astraBindingCapacity; i++ {
			time.Sleep(time.Millisecond)
			scope := fmt.Sprintf("%032x", i+1)
			s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 17, 41, scope), completedAffinityResult())
		}
		items := retainedAstraItems(t, s, 17, astraBindingCapacity)
		seen := make(map[string]bool)
		for _, item := range items {
			require.True(t, item.ID != "" && !seen[item.ID])
			seen[item.ID] = true
			require.Zero(t, item.ReuseCount)
		}
		requireAstraCandidate(t, s, fmt.Sprintf("%032x", 1), 0, 0)
		requireAstraCandidate(t, s, fmt.Sprintf("%032x", astraBindingCapacity+1), 17, 41)
	})
}

func TestAstraRetentionReleaseIsAccountAndScopeLocal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newAstraRetentionTestService()
		otherScope := fmt.Sprintf("%032x", 3)
		s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 17, 41, affinityScopeA), completedAffinityResult())
		target := retainedAstraItems(t, s, 17, 1)[0]
		time.Sleep(time.Second)
		s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 17, 41, affinityScopeB), completedAffinityResult())
		s.RememberAstraAffinity(astraRetentionTestRoute(t, s, 18, 41, otherScope), completedAffinityResult())
		items := retainedAstraItems(t, s, 17, 2)
		require.True(t, slices.Contains(items, target))
		sibling := items[0]
		if sibling.ID == target.ID {
			sibling = items[1]
		}
		require.True(t, sibling.ID != "" && sibling.ID != target.ID)
		require.True(t, sibling.SavedAt.Equal(time.Now()))
		require.Zero(t, sibling.ReuseCount)
		other := retainedAstraItems(t, s, 18, 1)[0]
		pending := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
		otherPending := astraRetentionTestRoute(t, s, 18, 41, otherScope)
		require.False(t, s.ReleaseAstraBinding(18, target.ID))
		require.False(t, s.ReleaseAstraBinding(17, other.ID))
		require.False(t, s.ReleaseAstraBinding(17, ""))
		require.True(t, s.ReleaseAstraBinding(17, target.ID))
		require.False(t, s.ReleaseAstraBinding(17, target.ID))
		requireAstraCandidate(t, s, affinityScopeA, 0, 0)
		requireAstraCandidate(t, s, affinityScopeB, 17, 41)
		requireAstraCandidate(t, s, otherScope, 18, 41)
		require.True(t, sibling == retainedAstraItems(t, s, 17, 1)[0])
		require.True(t, other == retainedAstraItems(t, s, 18, 1)[0])

		time.Sleep(time.Second)
		s.RememberAstraAffinity(pending, completedAffinityResult())
		requireAstraCandidate(t, s, affinityScopeA, 0, 0)
		require.True(t, sibling == retainedAstraItems(t, s, 17, 1)[0])
		s.RememberAstraAffinity(otherPending, completedAffinityResult())
		updated := retainedAstraItems(t, s, 18, 1)[0]
		require.True(t, updated.ID == other.ID)
		require.Equal(t, 1, updated.ReuseCount)

		fresh := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
		s.RememberAstraAffinity(fresh, completedAffinityResult())
		requireAstraCandidate(t, s, affinityScopeA, 17, 41)
		items = retainedAstraItems(t, s, 17, 2)
		require.True(t, slices.Contains(items, sibling))
		created := items[0]
		if created.ID == sibling.ID {
			created = items[1]
		}
		require.True(t, created.ID != "" && created.ID != target.ID && created.ID != sibling.ID)
		require.True(t, created.SavedAt.Equal(time.Now()))
		require.Zero(t, created.ReuseCount)
		require.False(t, s.ReleaseAstraBinding(17, target.ID))
		require.True(t, updated == retainedAstraItems(t, s, 18, 1)[0])
	})
}

func TestAstraRetentionReleaseInvalidatesOnlyMatchingRoute(t *testing.T) {
	s := newAstraRetentionTestService()
	first := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
	sibling := astraRetentionTestRoute(t, s, 17, 41, affinityScopeB)
	s.RememberAstraAffinity(first, completedAffinityResult())
	item := retainedAstraItems(t, s, 17, 1)[0]
	require.True(t, s.ReleaseAstraBinding(17, item.ID))
	require.False(t, s.astraRouteValid(first))
	require.True(t, s.astraRouteValid(sibling))
	s.RememberAstraAffinity(sibling, completedAffinityResult())
	requireAstraCandidate(t, s, affinityScopeB, 17, 41)

	fresh := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
	s.RememberAstraAffinity(fresh, completedAffinityResult())
	late := completedAffinityResult()
	late.OpenAIWSMode, late.UpstreamTerminalEvent = true, "response.done"
	s.RememberAstraAffinity(first, late)
	require.Empty(t, late.astraAffinity)
	for _, got := range retainedAstraItems(t, s, 17, 2) {
		require.Zero(t, got.ReuseCount)
	}
}

func TestAstraRetentionReapprovalDoesNotReviveStaleRoute(t *testing.T) {
	s := newAstraRetentionTestService()
	kept := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
	removed := astraRetentionTestRoute(t, s, 17, 42, affinityScopeB)
	kept.astraProxyOverride, removed.astraProxyOverride = true, true
	s.RememberAstraAffinity(kept, completedAffinityResult())
	s.RememberAstraAffinity(removed, completedAffinityResult())
	ids := []int64{41}
	s.reconcileAstraBindings(17, AstraAffinityPolicy{Enabled: true, ProxyIDs: ids})
	requireAstraCandidate(t, s, affinityScopeA, 17, 41)
	requireAstraCandidate(t, s, affinityScopeB, 0, 0)
	// Reusing the caller slice must not rewrite the earlier authorization decision.
	ids[0] = 42
	s.reconcileAstraBindings(17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41, 42}})
	require.True(t, s.astraRouteValid(kept))
	require.False(t, s.astraRouteValid(removed))
	s.RememberAstraAffinity(removed, completedAffinityResult())
	requireAstraCandidate(t, s, affinityScopeB, 0, 0)
	s.reconcileAstraBindings(17, AstraAffinityPolicy{Enabled: true})
	require.False(t, s.astraRouteValid(kept))
	require.Zero(t, s.AstraBindingCount(17))

	implicit := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
	s.RememberAstraAffinity(implicit, completedAffinityResult())
	s.reconcileAstraBindings(17, AstraAffinityPolicy{Enabled: true})
	require.True(t, s.astraRouteValid(implicit))
	requireAstraCandidate(t, s, affinityScopeA, 17, 41)
	s.reconcileAstraBindings(17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41}})
	require.False(t, s.astraRouteValid(implicit))
	require.Zero(t, s.AstraBindingCount(17))
}

func TestAstraRetentionDiscardedInvalidationFailsClosed(t *testing.T) {
	s := newAstraRetentionTestService()
	stale := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
	s.ClearAstraBindings(17)
	current := astraRetentionTestRoute(t, s, 17, 41, affinityScopeA)
	for range astraBindingCapacity {
		s.ClearAstraBindings(18)
	}
	require.False(t, s.astraRouteValid(stale))
	require.True(t, s.astraRouteValid(current))
	s.RememberAstraAffinity(stale, completedAffinityResult())
	requireAstraCandidate(t, s, affinityScopeA, 0, 0)
	s.RememberAstraAffinity(current, completedAffinityResult())
	requireAstraCandidate(t, s, affinityScopeA, 17, 41)
}
