package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Use the real monitor for every seed. Stop it before advancing the idle clock.
func seedAstraChat(t *testing.T, s *OpenAIGatewayService, adminID int64) AstraChat {
	t.Helper()
	_, err := s.StartAstraProbeForAdmin(t.Context(), 17, adminID, func(context.Context, *Account) (AstraProbeResult, string) {
		return AstraProbeResult{Outcome: "ok"}, "hello"
	})
	require.NoError(t, err)
	st := astraMonitorAfter(s, 0)
	s.StopAstraProbe(17)
	require.Equal(t, 1, st.Successes)
	list := s.ListAstraChats(17, adminID)
	require.Len(t, list, 1)
	chat, ok := s.GetAstraChat(17, adminID, list[0].ID)
	require.True(t, ok)
	require.Equal(t, list[0], chat.AstraChatSummary)
	require.Len(t, chat.Turns, 1)
	return chat
}

func astraChatNoSend(t *testing.T) func(context.Context, *Account, bool, []AstraChatTurn, string) (AstraProbeResult, string) {
	t.Helper()
	return func(context.Context, *Account, bool, []AstraChatTurn, string) (AstraProbeResult, string) {
		t.Error("unexpected diagnostic upstream request")
		return AstraProbeResult{Outcome: "unavailable"}, ""
	}
}

func astraChatEcho(_ context.Context, _ *Account, _ bool, _ []AstraChatTurn, message string) (AstraProbeResult, string) {
	return AstraProbeResult{Outcome: "ok"}, "reply:" + message
}

func TestAstraChatMonitorSeedsOnceForStartingAdmin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _ := newAstraMonitorFixture()
		defer s.StopAstraProbe(17)
		a.Credentials = map[string]any{"api_key": "private-account-key"}
		s.settingService.proxyRepo.(*astraPolicyProxies).all[1].Password = "private-proxy-password"
		result := AstraProbeResult{Outcome: "ok", TopP: new(0.98), SafetyBuffering: new(true)}
		calls := 0
		_, err := s.StartAstraProbeForAdmin(t.Context(), 17, 7, func(_ context.Context, candidate *Account) (AstraProbeResult, string) {
			calls++
			if candidate.Proxy == nil || candidate.Proxy.ID != 41 || candidate.astraAffinity != nil {
				t.Error("monitor did not use its isolated probe route")
			}
			if calls == 1 {
				return result, "first reply"
			}
			return AstraProbeResult{Outcome: "ok"}, "second reply"
		})
		require.NoError(t, err)
		st := astraMonitorAfter(s, 0)
		require.Equal(t, 1, calls)
		require.Equal(t, 1, st.Successes)
		require.Equal(t, 1, st.TopP098Count)
		require.Equal(t, 1, st.SafetyTrueCount)
		require.Zero(t, st.Matches)
		require.Equal(t, int64(41), st.PreferredProxyID)
		list := s.ListAstraChats(17, 7)
		require.Len(t, list, 1)
		require.NotEmpty(t, list[0].ID)
		now := time.Now()
		want := AstraChat{
			AstraChatSummary: AstraChatSummary{ID: list[0].ID, ProxyID: 41, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), TurnCount: 1},
			Turns:            []AstraChatTurn{{Message: "hi", Reply: "first reply", ProxyID: 41, At: now, TopP: new(0.98), SafetyBuffering: new(true)}},
		}
		require.Equal(t, want.AstraChatSummary, list[0])
		*result.TopP, *result.SafetyBuffering = 1, false
		chat, ok := s.GetAstraChat(17, 7, want.ID)
		require.True(t, ok)
		require.Equal(t, want, chat)
		fields := func(v any, keys ...string) {
			t.Helper()
			data, err := json.Marshal(v)
			require.NoError(t, err)
			require.NotContains(t, string(data), "private-")
			var obj map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data, &obj))
			require.Len(t, obj, len(keys))
			for _, key := range keys {
				require.Contains(t, obj, key)
			}
		}
		keys := []string{"id", "proxy_id", "created_at", "updated_at", "expires_at", "turn_count"}
		fields(list[0], keys...)
		fields(chat, append(keys, "turns")...)
		fields(chat.Turns[0], "message", "reply", "proxy_id", "at", "top_p", "safety_buffering")
		chat.Turns[0].Reply = "changed"
		*chat.Turns[0].TopP, *chat.Turns[0].SafetyBuffering = 0, false
		stored, ok := s.GetAstraChat(17, 7, want.ID)
		require.True(t, ok)
		require.Equal(t, want, stored)
		require.Equal(t, st, s.AstraProbeStatus(17))

		// A duplicate start cannot take ownership of an existing worker.
		_, _ = s.StartAstraProbeForAdmin(t.Context(), 17, 8, func(context.Context, *Account) (AstraProbeResult, string) {
			t.Error("duplicate start launched another probe")
			return AstraProbeResult{Outcome: "rejected"}, ""
		})
		st = astraMonitorAfter(s, 15*time.Second)
		require.Equal(t, 2, calls)
		require.Equal(t, 2, st.Attempts)
		require.Equal(t, 2, st.Successes)
		require.Equal(t, 1, st.SafetyMissingCount)
		require.Len(t, s.ListAstraChats(17, 7), 2)
		require.Empty(t, s.ListAstraChats(17, 8))
		require.Zero(t, s.AstraBindingCount(17))
	})
}

func TestAstraChatRequiresAuthenticatedOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		defer s.StopAstraProbe(17)
		for _, admin := range []int64{0, -1} {
			_, err := s.StartAstraProbeForAdmin(t.Context(), 17, admin, func(context.Context, *Account) (AstraProbeResult, string) {
				t.Error("unauthenticated check")
				return AstraProbeResult{Outcome: "ok"}, "hello"
			})
			require.Error(t, err)
			require.False(t, astraMonitorAfter(s, 0).Running)
		}
		st := startAstraMonitorTest(t, s, func(context.Context, *Account) AstraProbeResult {
			return AstraProbeResult{Outcome: "ok", TopP: new(1.0), SafetyBuffering: new(false)}
		})
		require.Equal(t, 1, st.Matches)
		s.StopAstraProbe(17)
		require.Empty(t, s.ListAstraChats(17, 0))
		require.Empty(t, s.ListAstraChats(17, 7))
		seed := seedAstraChat(t, s, 7)
		for _, pair := range [][2]int64{{17, 8}, {18, 7}, {17, 0}, {17, -1}} {
			id, admin := pair[0], pair[1]
			require.Empty(t, s.ListAstraChats(id, admin))
			got, ok := s.GetAstraChat(id, admin, seed.ID)
			require.False(t, ok)
			require.Zero(t, got)
			got, err := s.ContinueAstraChat(t.Context(), id, admin, seed.ID, 0, "other", astraChatNoSend(t))
			require.Error(t, err)
			if admin > 0 {
				require.ErrorIs(t, err, ErrAstraChatNotFound)
			}
			require.Zero(t, got)
			require.False(t, s.ReleaseAstraChat(id, admin, seed.ID))
		}
		got, ok := s.GetAstraChat(17, 7, seed.ID)
		require.True(t, ok)
		require.Equal(t, seed, got)
	})
}

func TestAstraChatIgnoresFailedEmptyAndLateProbes(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, reply string
	}{
		{"metadata only", "ok", ""}, {"blank", "ok", " \n"}, {"failed", "network", "partial"},
		{"terminal", "rejected", "partial"}, {"deadline", "ok", "late"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, _ := newAstraMonitorFixture()
				defer s.StopAstraProbe(17)
				_, err := s.StartAstraProbeForAdmin(t.Context(), 17, 7, func(ctx context.Context, _ *Account) (AstraProbeResult, string) {
					if tc.name == "deadline" {
						<-ctx.Done()
					}
					return AstraProbeResult{Outcome: tc.outcome, TopP: new(1.0), SafetyBuffering: new(false)}, tc.reply
				})
				require.NoError(t, err)
				st := astraMonitorAfter(s, 0)
				if tc.name == "deadline" {
					st = astraMonitorAfter(s, 30*time.Second)
					require.Equal(t, "network", st.Outcome)
				} else if tc.outcome == "ok" {
					require.Equal(t, 1, st.Matches)
				}
				require.Equal(t, 1, st.Attempts)
				require.Empty(t, s.ListAstraChats(17, 7))
			})
		})
	}
}

func TestAstraChatOldProbeCannotSeedAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		defer s.StopAstraProbe(17)
		gate := make(chan struct{})
		defer func() {
			if gate != nil {
				close(gate)
			}
		}()
		var pending context.Context
		_, err := s.StartAstraProbeForAdmin(t.Context(), 17, 7, func(ctx context.Context, _ *Account) (AstraProbeResult, string) {
			pending = ctx
			<-gate
			return AstraProbeResult{Outcome: "ok"}, "old reply"
		})
		require.NoError(t, err)
		synctest.Wait()
		require.NotNil(t, pending)
		require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{42}}))
		require.ErrorIs(t, pending.Err(), context.Canceled)
		fresh := seedAstraChat(t, s, 8)
		close(gate)
		synctest.Wait()
		gate = nil
		require.Empty(t, s.ListAstraChats(17, 7))
		require.Equal(t, []AstraChatSummary{fresh.AstraChatSummary}, s.ListAstraChats(17, 8))
	})
}

func TestAstraChatExplicitRoutesSurvivePolicyAndProbeChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, original, _ := newAstraMonitorFixture()
		original.Credentials = map[string]any{"api_key": "old-key"}
		seed := seedAstraChat(t, s, 7)
		require.Equal(t, int64(41), seed.ProxyID)
		original.Credentials = map[string]any{"api_key": "fresh-key"}
		pool := s.settingService.proxyRepo.(*astraPolicyProxies).all
		pool[0].Password = "rotated"
		before := s.AstraProbeStatus(17)
		want := seed.Turns
		for i, route := range []int64{42, 0, 41} {
			switch i {
			case 1:
				require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true}))
				_, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 42, "revoked", astraChatNoSend(t))
				require.ErrorIs(t, err, ErrAstraChatUnavailable)
			case 2:
				require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41}}))
				seedAstraChat(t, s, 8)
			}
			if i != 0 {
				before = s.AstraProbeStatus(17)
			}
			time.Sleep(time.Second)
			message := fmt.Sprintf("turn %d", i+2)
			calls := 0
			got, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, route, message, func(_ context.Context, a *Account, direct bool, history []AstraChatTurn, input string) (AstraProbeResult, string) {
				calls++
				require.NotSame(t, original, a)
				require.Equal(t, int64(17), a.ID)
				require.Equal(t, "fresh-key", a.Credentials["api_key"])
				require.Nil(t, a.astraAffinity)
				require.Equal(t, route == 0, direct)
				if route == 0 {
					require.Nil(t, a.ProxyID)
					require.Nil(t, a.Proxy)
				} else {
					require.Equal(t, new(route), a.ProxyID)
					require.NotNil(t, a.Proxy)
					require.Equal(t, route, a.Proxy.ID)
					if route == 42 {
						require.Equal(t, "rotated", a.Proxy.Password)
					}
				}
				require.Equal(t, want, history)
				require.Equal(t, message, input)
				history[0].Reply = "mutated by transport"
				return AstraProbeResult{Outcome: "ok", TopP: new(1.0), SafetyBuffering: new(false)}, "answer"
			})
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			want = append(want, AstraChatTurn{Message: message, Reply: "answer", ProxyID: route, At: time.Now(), TopP: new(1.0), SafetyBuffering: new(false)})
			require.Equal(t, want, got.Turns)
			require.Equal(t, seed.ID, got.ID)
			require.Equal(t, len(want), got.TurnCount)
			require.Equal(t, seed.CreatedAt, got.CreatedAt)
			require.Equal(t, time.Now(), got.UpdatedAt)
			require.Equal(t, time.Now().Add(time.Hour), got.ExpiresAt)
			require.Equal(t, []AstraChatSummary{got.AstraChatSummary}, s.ListAstraChats(17, 7))
			*got.Turns[i+1].TopP = 0
			stored, ok := s.GetAstraChat(17, 7, seed.ID)
			require.True(t, ok)
			require.Equal(t, want, stored.Turns)
			require.Equal(t, before, s.AstraProbeStatus(17))
			require.Zero(t, s.AstraBindingCount(17))
			require.Equal(t, new(int64(90)), original.ProxyID)
			require.Equal(t, int64(90), original.Proxy.ID)
			require.Nil(t, original.astraAffinity)
			require.False(t, original.HasAstraProxyOverride())
		}
	})
}

func TestAstraChatRevalidatesWithoutFallback(t *testing.T) {
	for _, reason := range []string{"outside pool", "negative", "removed", "inactive", "expired", "missing", "disabled", "disabled direct", "unschedulable", "shadow", "mapped away", "deleted"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, a, _ := newAstraMonitorFixture()
				seed := seedAstraChat(t, s, 7)
				route := int64(42)
				pool := s.settingService.proxyRepo.(*astraPolicyProxies)
				pool.all[0].FallbackMode = FallbackModeDirect
				switch reason {
				case "outside pool":
					route = 90
				case "negative":
					route = -1
				case "removed":
					require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41}}))
				case "inactive":
					pool.all[0].Status = "inactive"
				case "expired":
					pool.all[0].ExpiresAt = new(time.Now())
				case "missing":
					pool.all = pool.all[1:]
				case "disabled", "disabled direct":
					require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{ProxyIDs: []int64{42}}))
					if reason == "disabled direct" {
						route = 0
					}
				case "unschedulable":
					a.Schedulable = false
				case "shadow":
					a.ParentAccountID = new(int64(18))
				case "mapped away":
					a.Credentials = map[string]any{"model_mapping": map[string]any{astraPolicyModel: "other"}}
				case "deleted":
					s.accountRepo = schedulerTestOpenAIAccountRepo{}
				}
				_, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, route, "test", astraChatNoSend(t))
				require.ErrorIs(t, err, ErrAstraChatUnavailable)
				stored, ok := s.GetAstraChat(17, 7, seed.ID)
				require.True(t, ok)
				require.Equal(t, seed, stored)
			})
		})
	}
}

func TestAstraChatFailedSendDoesNotAppendOrRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		seed := seedAstraChat(t, s, 7)
		time.Sleep(time.Minute)
		for _, tc := range []struct{ outcome, reply string }{{"network", "partial"}, {"rejected", "private-error"}, {"ok", ""}} {
			calls := 0
			_, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 42, "test", func(_ context.Context, _ *Account, _ bool, history []AstraChatTurn, _ string) (AstraProbeResult, string) {
				calls++
				history[0].Message = "mutated"
				return AstraProbeResult{Outcome: tc.outcome}, tc.reply
			})
			require.ErrorIs(t, err, ErrAstraChatFailed)
			require.NotContains(t, err.Error(), "private-error")
			require.Equal(t, 1, calls)
			stored, ok := s.GetAstraChat(17, 7, seed.ID)
			require.True(t, ok)
			require.Equal(t, seed, stored)
		}
		_, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 42, "retry", astraChatEcho)
		require.NoError(t, err)
	})
}

func TestAstraChatBusyReleaseAndLateCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		seed := seedAstraChat(t, s, 7)
		gate := make(chan struct{})
		defer func() {
			if gate != nil {
				close(gate)
			}
		}()
		started := false
		var result AstraChat
		var sendErr error
		go func() {
			result, sendErr = s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 42, "pending", func(context.Context, *Account, bool, []AstraChatTurn, string) (AstraProbeResult, string) {
				started = true
				<-gate
				return AstraProbeResult{Outcome: "ok"}, "late"
			})
		}()
		synctest.Wait()
		require.True(t, started)
		_, err := s.ContinueAstraChat(t.Context(), 17, 8, seed.ID, 0, "foreign", astraChatNoSend(t))
		require.ErrorIs(t, err, ErrAstraChatNotFound)
		_, err = s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, "overlap", astraChatNoSend(t))
		require.ErrorIs(t, err, ErrAstraChatBusy)
		require.False(t, s.ReleaseAstraChat(17, 8, seed.ID))
		require.True(t, s.ReleaseAstraChat(17, 7, seed.ID))
		require.False(t, s.ReleaseAstraChat(17, 7, seed.ID))
		close(gate)
		synctest.Wait()
		gate = nil
		require.Error(t, sendErr)
		require.Zero(t, result)
		require.Empty(t, s.ListAstraChats(17, 7))
		_, ok := s.GetAstraChat(17, 7, seed.ID)
		require.False(t, ok)
		_, err = s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, "released", astraChatNoSend(t))
		require.ErrorIs(t, err, ErrAstraChatNotFound)
	})
}

func TestAstraChatIdleExpiryOnlySuccessfulTurnRenews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		seed := seedAstraChat(t, s, 7)
		untouched := seedAstraChat(t, s, 8)
		time.Sleep(59 * time.Minute)
		_, ok := s.GetAstraChat(17, 8, untouched.ID)
		require.True(t, ok)
		updated, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, "extend", astraChatEcho)
		require.NoError(t, err)
		require.Equal(t, time.Now().Add(time.Hour), updated.ExpiresAt)
		time.Sleep(time.Minute)
		require.Empty(t, s.ListAstraChats(17, 8))
		require.False(t, s.ReleaseAstraChat(17, 8, untouched.ID))
		time.Sleep(59*time.Minute - time.Nanosecond)
		got, ok := s.GetAstraChat(17, 7, seed.ID)
		require.True(t, ok)
		require.Equal(t, updated, got)
		time.Sleep(time.Nanosecond)
		_, err = s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, "expired", astraChatNoSend(t))
		require.ErrorIs(t, err, ErrAstraChatNotFound)
		_, ok = s.GetAstraChat(17, 7, seed.ID)
		require.False(t, ok)
		require.Empty(t, s.ListAstraChats(17, 7))
	})
}

func TestAstraChatByteAndTurnLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		seed := seedAstraChat(t, s, 7)
		input := strings.Repeat("\u00e9", 1024)
		reply := strings.Repeat("\u00e9", 2048)
		for _, invalid := range []string{"", " \t", input + "x"} {
			_, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, invalid, astraChatNoSend(t))
			require.Error(t, err)
		}
		_, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, "too long", func(context.Context, *Account, bool, []AstraChatTurn, string) (AstraProbeResult, string) {
			return AstraProbeResult{Outcome: "ok"}, reply + "x"
		})
		require.Error(t, err)
		got, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, input, func(context.Context, *Account, bool, []AstraChatTurn, string) (AstraProbeResult, string) {
			return AstraProbeResult{Outcome: "ok"}, reply
		})
		require.NoError(t, err)
		require.Len(t, got.Turns, 2)
		require.Equal(t, input, got.Turns[1].Message)
		require.Equal(t, reply, got.Turns[1].Reply)
		for i := 3; i <= 8; i++ {
			got, err = s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, fmt.Sprint(i), astraChatEcho)
			require.NoError(t, err)
			require.Len(t, got.Turns, i)
			require.Equal(t, i, got.TurnCount)
			require.Equal(t, fmt.Sprintf("reply:%d", i), got.Turns[i-1].Reply)
		}
		_, err = s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 0, "ninth", astraChatNoSend(t))
		require.Error(t, err)
		stored, ok := s.GetAstraChat(17, 7, seed.ID)
		require.True(t, ok)
		require.Equal(t, got, stored)
	})
}

func TestAstraChatCapacityPrefersUntouchedSeeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		defer s.StopAstraProbe(17)
		seed := seedAstraChat(t, s, 1)
		kept, err := s.ContinueAstraChat(t.Context(), 17, 1, seed.ID, 0, "keep", astraChatEcho)
		require.NoError(t, err)
		// Run one monitor at a time. Restart in small batches to stay inside the idle TTL.
		add := func(admin int64, n int) {
			t.Helper()
			time.Sleep(time.Second)
			_, err := s.StartAstraProbeForAdmin(t.Context(), 17, admin, func(context.Context, *Account) (AstraProbeResult, string) {
				return AstraProbeResult{Outcome: "ok"}, "hello"
			})
			require.NoError(t, err)
			synctest.Wait()
			for i := 1; i < n; i++ {
				astraMonitorAfter(s, 15*time.Second)
			}
			require.Equal(t, n, s.StopAstraProbe(17).Successes)
		}
		for range 4 {
			add(1, 8)
		}
		require.Len(t, s.ListAstraChats(17, 1), 32)
		got, ok := s.GetAstraChat(17, 1, seed.ID)
		require.True(t, ok)
		require.Equal(t, kept, got)
		for admin := int64(2); admin <= 8; admin++ {
			for range 4 {
				add(admin, 8)
			}
			require.Len(t, s.ListAstraChats(17, admin), 32)
		}
		add(9, 1)
		require.Len(t, s.ListAstraChats(17, 9), 1)
		total := 0
		for admin := int64(1); admin <= 9; admin++ {
			total += len(s.ListAstraChats(17, admin))
		}
		require.Equal(t, 256, total)
		got, ok = s.GetAstraChat(17, 1, seed.ID)
		require.True(t, ok)
		require.Equal(t, kept, got)
	})
}

func TestAstraChatPendingTurnInvalidation(t *testing.T) {
	for _, reason := range []string{"caller canceled", "idle expiry", "proxy removed and restored"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, _ := newAstraMonitorFixture()
				seed := seedAstraChat(t, s, 7)
				if reason == "idle expiry" {
					time.Sleep(time.Hour - 5*time.Second)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				gate := make(chan struct{})
				defer func() {
					if gate != nil {
						close(gate)
					}
				}()
				started := false
				var sendErr error
				go func() {
					_, sendErr = s.ContinueAstraChat(ctx, 17, 7, seed.ID, 42, "pending", func(context.Context, *Account, bool, []AstraChatTurn, string) (AstraProbeResult, string) {
						started = true
						<-gate
						return AstraProbeResult{Outcome: "ok"}, "late"
					})
				}()
				synctest.Wait()
				require.True(t, started)
				time.Sleep(time.Second)
				switch reason {
				case "caller canceled":
					cancel()
				case "idle expiry":
					time.Sleep(5 * time.Second)
				case "proxy removed and restored":
					require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41}}))
					require.NoError(t, s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41, 42}}))
				}
				close(gate)
				synctest.Wait()
				gate = nil
				require.Error(t, sendErr)
				stored, ok := s.GetAstraChat(17, 7, seed.ID)
				if reason == "idle expiry" {
					require.False(t, ok)
					require.Empty(t, s.ListAstraChats(17, 7))
					return
				}
				require.True(t, ok)
				require.Equal(t, seed, stored)
				require.Equal(t, []AstraChatSummary{seed.AstraChatSummary}, s.ListAstraChats(17, 7))
			})
		})
	}
}

func TestAstraChatRechecksRouteAfterSend(t *testing.T) {
	for _, reason := range []string{"proxy disabled", "proxy expired", "proxy host changed", "account disabled"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, account, settings := newAstraMonitorFixture()
				pool := s.settingService.proxyRepo.(*astraPolicyProxies)
				proxy := &pool.all[0]
				require.Equal(t, int64(42), proxy.ID)
				proxy.Protocol, proxy.Host, proxy.Port = "socks5", "192.0.2.1", 1080
				settings.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[42]}`
				seed := seedAstraChat(t, s, 7)
				require.Equal(t, int64(42), seed.ProxyID)
				time.Sleep(time.Minute)

				calls := 0
				_, err := s.ContinueAstraChat(t.Context(), 17, 7, seed.ID, 42, "pending", func(_ context.Context, selected *Account, direct bool, _ []AstraChatTurn, _ string) (AstraProbeResult, string) {
					calls++
					require.False(t, direct)
					require.NotNil(t, selected.Proxy)
					require.Equal(t, int64(42), selected.Proxy.ID)
					require.Equal(t, "socks5://192.0.2.1:1080", selected.Proxy.URL())
					switch reason {
					case "proxy disabled":
						proxy.Status = "inactive"
					case "proxy expired":
						proxy.ExpiresAt = new(time.Now())
					case "proxy host changed":
						proxy.Host = "192.0.2.2"
						require.NotEqual(t, selected.Proxy.URL(), proxy.URL())
					case "account disabled":
						account.Status = "inactive"
					}
					return AstraProbeResult{Outcome: "ok"}, "late reply"
				})
				require.Equal(t, 1, calls)
				require.Error(t, err)
				stored, ok := s.GetAstraChat(17, 7, seed.ID)
				require.True(t, ok)
				require.Equal(t, seed, stored)
			})
		})
	}
}
