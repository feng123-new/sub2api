package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A refresh or delete on a miss could mutate a concurrent ordinary binding.
type astraSchedulingCache struct {
	schedulerTestGatewayCache
	refreshes int
	deletes   int
}

func (c *astraSchedulingCache) RefreshSessionTTL(ctx context.Context, groupID int64, sessionHash string, ttl time.Duration) error {
	c.refreshes++
	return c.schedulerTestGatewayCache.RefreshSessionTTL(ctx, groupID, sessionHash, ttl)
}

func (c *astraSchedulingCache) DeleteSessionAccountID(ctx context.Context, groupID int64, sessionHash string) error {
	c.deletes++
	return c.schedulerTestGatewayCache.DeleteSessionAccountID(ctx, groupID, sessionHash)
}

func TestAstraAffinitySchedulerBackup(t *testing.T) {
	const (
		priorityID int64 = 16
		verifiedID int64 = 17
		stickyID   int64 = 18
		session          = "astra-scheduler-session"
	)
	groupID := int64(10)
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	for _, mode := range []struct {
		name      string
		loadBatch bool
		advanced  bool
		weighted  bool
	}{
		{name: "legacy_priority_lru"},
		{name: "legacy_load_batch", loadBatch: true},
		{name: "advanced", advanced: true},
		{name: "advanced_weighted", advanced: true, weighted: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				scope      string
				prior      int64
				excluded   map[int64]struct{}
				wrongGroup bool
				setupToken bool
				shadow     bool
				want       int64
				wantBackup bool
			}{
				{name: "other_scope_uses_priority", scope: affinityScopeB, want: priorityID},
				{name: "verified_beats_priority_on_miss", scope: affinityScopeA, want: verifiedID, wantBackup: true},
				{name: "prior_sticky_wins", scope: affinityScopeA, prior: stickyID, want: stickyID},
				{name: "prior_sticky_same_account", scope: affinityScopeA, prior: verifiedID, want: verifiedID},
				{name: "changed_to_setup_token", scope: affinityScopeA, setupToken: true, want: priorityID},
				{name: "changed_to_shadow", scope: affinityScopeA, shadow: true, want: priorityID},
				{name: "excluded_verified", scope: affinityScopeA, excluded: map[int64]struct{}{verifiedID: {}}, want: priorityID},
				{name: "wrong_group_verified", scope: affinityScopeA, wrongGroup: true, want: priorityID},
			} {
				t.Run(tc.name, func(t *testing.T) {
					account := func(id int64, priority int) Account {
						return Account{
							ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
							Status: StatusActive, Schedulable: true, Concurrency: 1,
							Priority: priority, GroupIDs: []int64{groupID},
						}
					}
					verified := account(verifiedID, 5)
					if tc.wrongGroup {
						verified.GroupIDs = []int64{groupID + 1}
					}
					accounts := []Account{account(priorityID, 0), verified, account(stickyID, 10)}
					cache := &astraSchedulingCache{}
					if tc.prior != 0 {
						cache.sessionBindings = map[string]int64{"openai:" + session: tc.prior}
					}
					// TopK=1 keeps the advanced non-sticky choice deterministic.
					cfg := newSchedulerTestSubscriptionPriorityConfig()
					cfg.Gateway.Scheduling.LoadBatchEnabled = mode.loadBatch
					resetOpenAIAdvancedSchedulerSettingCacheForTest()
					s := &OpenAIGatewayService{
						accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
						cache:              cache,
						cfg:                cfg,
						concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
					}
					if mode.weighted {
						cfg.Gateway.OpenAIWS.SchedulerScoreWeights.SessionSticky = 3
						s.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true", "true")
					} else if mode.advanced {
						s.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
					}
					s.RememberAstraAffinity(&Account{ID: verifiedID, astraAffinity: &astraAffinityRoute{scope: affinityScopeA}}, completedAffinityResult())
					// The repository shares this slice. Change the account after verification.
					if tc.setupToken {
						accounts[1].Type = AccountTypeSetupToken
					}
					if tc.shadow {
						accounts[1].ParentAccountID = &accounts[0].ID // Healthy OAuth parent.
					}
					ctx := WithAstraAffinityScope(t.Context(), tc.scope)
					selection, decision, err := s.SelectAccountWithSchedulerForCapability(
						ctx, &groupID, "", session, "gpt-6.3-astra", tc.excluded,
						OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, false,
					)
					require.NoError(t, err)
					require.NotNil(t, selection)
					if selection.ReleaseFunc != nil {
						t.Cleanup(selection.ReleaseFunc)
					}
					require.NotNil(t, selection.Account)
					require.Equal(t, tc.want, selection.Account.ID)
					require.Equal(t, tc.want != priorityID, decision.StickySessionHit)
					require.Equal(t, tc.wantBackup, selection.AstraBackupHit)
					if mode.weighted {
						require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
					}
					if tc.prior != 0 {
						require.Equal(t, tc.prior, cache.sessionBindings["openai:"+session])
					} else {
						require.Zero(t, cache.refreshes, "a candidate must not refresh ordinary sticky state")
						require.Zero(t, cache.deletes, "a rejected candidate must not clear ordinary sticky state")
					}
					if tc.wantBackup {
						require.Empty(t, cache.sessionBindings, "Astra fallback must not seed global sticky state")
					}
				})
			}
		})
	}
}
