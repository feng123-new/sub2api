package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func newAstraMonitorFixture() (*OpenAIGatewayService, *Account, *astraPolicySettings) {
	s, settings := newAstraPolicyService(
		Proxy{ID: 42, Status: StatusActive}, Proxy{ID: 41, Status: StatusActive},
		Proxy{ID: 90, Status: StatusActive}, // Account default, outside the saved pool.
	)
	settings.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[41,42]}`
	accounts := []Account{{
		ID: 17, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		ProxyID: new(int64(90)), Proxy: &Proxy{ID: 90, Status: StatusActive},
	}}
	s.accountRepo = schedulerTestOpenAIAccountRepo{accounts: accounts}
	return s, &accounts[0], settings
}

// Only called inside synctest.Test. Drain runnable work before reading the snapshot.
func astraMonitorAfter(s *OpenAIGatewayService, d time.Duration) AstraProbeStatus {
	if d > 0 {
		<-time.After(d)
	}
	synctest.Wait()
	return s.AstraProbeStatus(17)
}

func startAstraMonitorTest(t *testing.T, s *OpenAIGatewayService, check func(context.Context, *Account) AstraProbeResult) AstraProbeStatus {
	t.Helper()
	if _, err := s.StartAstraProbe(t.Context(), 17, check); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.StopAstraProbe(17) })
	return astraMonitorAfter(s, 0)
}

func TestAstraProbeRequiresSavedPoolAndEligibleAccount(t *testing.T) {
	for _, reason := range []string{"missing", "disabled", "empty", "no active proxy", "inactive", "unschedulable", "shadow", "unsupported type", "wrong platform", "unsupported model", "mapped away"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, a, settings := newAstraMonitorFixture()
				switch reason {
				case "missing":
					delete(settings.values, astraPolicyKey)
				case "disabled":
					settings.values[astraPolicyKey] = `{"enabled":false,"proxy_ids":[41]}`
				case "empty":
					settings.values[astraPolicyKey] = `{"enabled":true,"proxy_ids":[]}`
				case "no active proxy":
					pool := s.settingService.proxyRepo.(*astraPolicyProxies).all
					pool[0].Status = "inactive"
					pool[1].ExpiresAt = new(time.Now().Add(-time.Minute))
				case "inactive":
					a.Status = "inactive"
				case "unschedulable":
					a.Schedulable = false
				case "shadow":
					a.ParentAccountID = new(int64(18))
				case "unsupported type":
					a.Type = AccountTypeSetupToken
				case "wrong platform":
					a.Platform = PlatformAnthropic
				case "unsupported model":
					a.Credentials = map[string]any{"model_mapping": map[string]any{"other": "other"}}
				case "mapped away":
					a.Credentials = map[string]any{"model_mapping": map[string]any{astraPolicyModel: "gpt-6.2-astra"}}
				}
				defer s.StopAstraProbe(17)
				st, err := s.StartAstraProbe(t.Context(), 17, func(context.Context, *Account) AstraProbeResult {
					t.Error("ineligible start reached the checker")
					return AstraProbeResult{Outcome: "unavailable"}
				})
				if !errors.Is(err, ErrAstraProbeUnavailable) || st.Running || astraMonitorAfter(s, 0).Running {
					t.Fatalf("start = %+v, %v; want unavailable and stopped", st, err)
				}
			})
		})
	}
}

func TestAstraProbeDuplicateStartStopAndLateResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		release := make(chan struct{})
		defer func() {
			if release != nil {
				close(release)
			}
		}()
		var inFlight context.Context
		first := startAstraMonitorTest(t, s, func(ctx context.Context, _ *Account) AstraProbeResult {
			inFlight = ctx
			<-release // A transport may return success even after cancellation.
			return AstraProbeResult{Outcome: "ok"}
		})
		if !first.Running || inFlight == nil || inFlight.Err() != nil {
			t.Fatal("first check was not in flight")
		}
		duplicate, err := s.StartAstraProbe(t.Context(), 17, func(context.Context, *Account) AstraProbeResult {
			t.Error("duplicate start ran a second checker")
			return AstraProbeResult{Outcome: "rejected"}
		})
		if err != nil || !duplicate.Running || !reflect.DeepEqual(first, astraMonitorAfter(s, 0)) || inFlight.Err() != nil {
			t.Fatalf("duplicate changed the active job: %+v, %v", duplicate, err)
		}
		stopped := s.StopAstraProbe(17)
		synctest.Wait()
		if stopped.Running || stopped.NextCheckAt != nil || !errors.Is(inFlight.Err(), context.Canceled) {
			t.Fatalf("stop did not cancel the check: %+v, %v", stopped, inFlight.Err())
		}
		restarted := startAstraMonitorTest(t, s, func(context.Context, *Account) AstraProbeResult {
			return AstraProbeResult{Outcome: "network"}
		})
		if !restarted.Running || restarted.Outcome != "network" || restarted.PreferredProxyID != 0 {
			t.Fatalf("new generation = %+v", restarted)
		}
		close(release)
		if got := astraMonitorAfter(s, 0); !reflect.DeepEqual(got, restarted) {
			t.Errorf("canceled completion changed the new generation: %+v", got)
		}
		release = nil
	})
}

func TestAstraProbeTransientFailuresRotateAfter15Seconds(t *testing.T) {
	for _, outcome := range []string{"network", "upstream", "invalid_response"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, _ := newAstraMonitorFixture()
				var ids []int64
				st := startAstraMonitorTest(t, s, func(_ context.Context, a *Account) AstraProbeResult {
					ids = append(ids, *a.ProxyID)
					if len(ids) == 1 {
						return AstraProbeResult{Outcome: outcome}
					}
					return AstraProbeResult{Outcome: "ok"}
				})
				if !st.Running || st.Attempts != 1 || st.Successes != 0 || st.Outcome != outcome || st.PreferredProxyID != 0 ||
					st.NextCheckAt == nil || !st.NextCheckAt.Equal(time.Now().Add(15*time.Second)) {
					t.Fatalf("failure = %+v", st)
				}
				astraMonitorAfter(s, 15*time.Second-time.Nanosecond)
				if len(ids) != 1 {
					t.Fatalf("early retry: %v", ids)
				}
				st = astraMonitorAfter(s, time.Nanosecond)
				if len(ids) != 2 || ids[0] == ids[1] || !slices.Contains(ids, int64(41)) || !slices.Contains(ids, int64(42)) ||
					st.Attempts != 2 || st.Successes != 1 || st.PreferredProxyID != ids[1] || st.Outcome != "ok" {
					t.Fatalf("retry = %v, %+v", ids, st)
				}
			})
		})
	}
}

func TestAstraProbeTerminalOutcomesStop(t *testing.T) {
	for _, outcome := range []string{"rate_limited", "rejected", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, _ := newAstraMonitorFixture()
				calls := 0
				st := startAstraMonitorTest(t, s, func(context.Context, *Account) AstraProbeResult {
					calls++
					return AstraProbeResult{Outcome: outcome}
				})
				if st.Running || st.NextCheckAt != nil || st.Outcome != outcome || st.Attempts != 1 || st.Successes != 0 || st.PreferredProxyID != 0 {
					t.Fatalf("terminal result = %+v", st)
				}
				astraMonitorAfter(s, 2*time.Minute)
				if calls != 1 {
					t.Fatalf("terminal outcome made %d calls", calls)
				}
			})
		})
	}
}

func TestAstraProbeDeadlineKeepsRejection(t *testing.T) {
	for _, outcome := range []string{"rate_limited", "rejected", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, _ := newAstraMonitorFixture()
				calls := 0
				startAstraMonitorTest(t, s, func(ctx context.Context, _ *Account) AstraProbeResult {
					calls++
					<-ctx.Done() // The deadline fires before the checker returns its definitive result.
					return AstraProbeResult{Outcome: outcome}
				})
				st := astraMonitorAfter(s, 30*time.Second)
				if st.Running || st.NextCheckAt != nil || st.Outcome != outcome || st.Attempts != 1 || st.Successes != 0 || st.PreferredProxyID != 0 {
					t.Fatalf("terminal result at deadline = %+v", st)
				}
				if got := astraMonitorAfter(s, astraProbeRetry); calls != 1 || !reflect.DeepEqual(got, st) {
					t.Fatalf("retried after rejection: %+v, calls=%d", got, calls)
				}
			})
		})
	}
}

func TestAstraProbeDeadlineWithoutTimelyResult(t *testing.T) {
	for _, outcome := range []string{"ok", ""} {
		synctest.Test(t, func(t *testing.T) {
			s, _, _ := newAstraMonitorFixture()
			startAstraMonitorTest(t, s, func(ctx context.Context, _ *Account) AstraProbeResult {
				<-ctx.Done()
				return AstraProbeResult{Outcome: outcome}
			})
			st := astraMonitorAfter(s, 30*time.Second)
			if !st.Running || st.NextCheckAt == nil || st.Outcome != "network" || st.Successes != 0 || st.PreferredProxyID != 0 {
				t.Fatalf("late result %q = %+v", outcome, st)
			}
		})
	}
}

func TestAstraProbeBreakdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		type counts struct {
			attempts, successes, matches           int
			topP1, topP098                         int
			safetyFalse, safetyTrue, safetyMissing int
		}
		check := func(st AstraProbeStatus, want counts) {
			t.Helper()
			got := counts{st.Attempts, st.Successes, st.Matches, st.TopP1Count, st.TopP098Count,
				st.SafetyFalseCount, st.SafetyTrueCount, st.SafetyMissingCount}
			if got != want {
				t.Fatalf("probe counts = %+v, want %+v", got, want)
			}
		}
		steps := []struct {
			result AstraProbeResult
			want   counts
		}{
			{AstraProbeResult{Outcome: "ok", TopP: new(1.0)}, counts{1, 1, 0, 1, 0, 0, 0, 1}},
			{AstraProbeResult{Outcome: "ok", TopP: new(0.98), SafetyBuffering: new(false)}, counts{2, 2, 0, 1, 1, 1, 0, 1}},
			{AstraProbeResult{Outcome: "ok", TopP: new(1.0), SafetyBuffering: new(true)}, counts{3, 3, 0, 2, 1, 1, 1, 1}},
			{AstraProbeResult{Outcome: "ok", TopP: new(1.0), SafetyBuffering: new(false)}, counts{4, 4, 1, 3, 1, 2, 1, 1}},
			{AstraProbeResult{Outcome: "ok"}, counts{5, 5, 1, 3, 1, 2, 1, 2}},
			{AstraProbeResult{Outcome: "network", TopP: new(1.0), SafetyBuffering: new(false)}, counts{6, 5, 1, 3, 1, 2, 1, 2}},
		}
		next := 0
		st := startAstraMonitorTest(t, s, func(context.Context, *Account) AstraProbeResult {
			result := steps[next].result
			next++
			return result
		})
		check(st, steps[0].want)
		for _, step := range steps[1:] {
			check(astraMonitorAfter(s, 15*time.Second), step.want)
		}
		check(s.StopAstraProbe(17), steps[len(steps)-1].want)
		check(astraMonitorAfter(s, 0), steps[len(steps)-1].want)
		restarted := startAstraMonitorTest(t, s, func(ctx context.Context, _ *Account) AstraProbeResult {
			<-ctx.Done()
			return AstraProbeResult{Outcome: "network"}
		})
		check(restarted, counts{})
	})
}

func TestAstraProbeHealthyProxyIgnoresMetadata(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, original, _ := newAstraMonitorFixture()
		original.Type = AccountTypeOAuth
		originalProxy := original.Proxy
		var ids []int64
		startAstraMonitorTest(t, s, func(_ context.Context, a *Account) AstraProbeResult {
			if a == original || a.ID != original.ID || a.Proxy == nil || a.ProxyID == nil || *a.ProxyID != a.Proxy.ID ||
				(a.Proxy.ID != 41 && a.Proxy.ID != 42) || a.astraAffinity != nil {
				t.Error("expected a private account copy with an allowed proxy and no conversation")
				return AstraProbeResult{Outcome: "unavailable"}
			}
			ids = append(ids, a.Proxy.ID)
			if len(ids) == 1 {
				<-time.After(25 * time.Millisecond)
				return AstraProbeResult{Outcome: "ok", TopP: new(0.5), SafetyBuffering: new(true)}
			}
			if len(ids) == 2 {
				return AstraProbeResult{Outcome: "ok", TopP: new(1.0), SafetyBuffering: new(false)}
			}
			return AstraProbeResult{Outcome: "ok"}
		})
		st := astraMonitorAfter(s, 25*time.Millisecond)
		if len(ids) != 1 || !st.Running || st.Outcome != "ok" || st.Attempts != 1 || st.Successes != 1 || st.Matches != 0 ||
			st.ProxyID != ids[0] || st.PreferredProxyID != ids[0] || st.DurationMS != 25 || st.TopP == nil || *st.TopP != 0.5 ||
			st.SafetyBuffering == nil || !*st.SafetyBuffering || st.LastCheckedAt == nil || !st.LastCheckedAt.Equal(time.Now()) ||
			st.NextCheckAt == nil || !st.NextCheckAt.Equal(st.LastCheckedAt.Add(15*time.Second)) {
			t.Fatalf("nonmatching success = %v, %+v", ids, st)
		}
		data, err := json.Marshal(st)
		var fields map[string]json.RawMessage
		if err != nil || json.Unmarshal(data, &fields) != nil {
			t.Fatal("cannot encode probe status")
		}
		keys := []string{"running", "attempts", "successes", "matches", "proxy_id", "preferred_proxy_id",
			"top_p_1_count", "top_p_098_count", "safety_false_count", "safety_true_count", "safety_missing_count",
			"duration_ms", "outcome", "top_p", "safety_buffering", "last_checked_at", "next_check_at"}
		for _, key := range keys {
			if fields[key] == nil {
				t.Errorf("missing status field %q", key)
			}
		}
		if len(fields) != len(keys) {
			t.Error("status must expose only the public monitor fields")
		}
		astraMonitorAfter(s, 15*time.Second-time.Nanosecond)
		if len(ids) != 1 {
			t.Fatalf("early recheck after healthy response: %v", ids)
		}
		st = astraMonitorAfter(s, time.Nanosecond)
		if len(ids) != 2 || ids[1] != ids[0] || st.Matches != 1 || st.Successes != 2 || !st.Running {
			t.Fatalf("passive count = %v, %+v", ids, st)
		}
		st = astraMonitorAfter(s, 15*time.Second)
		if len(ids) != 3 || ids[2] != ids[0] || st.Matches != 1 || st.Successes != 3 || st.TopP != nil || st.SafetyBuffering != nil || st.PreferredProxyID != ids[0] {
			t.Fatalf("missing metadata = %v, %+v", ids, st)
		}
		if original.Proxy != originalProxy || original.Proxy.ID != 90 || original.ProxyID == nil || *original.ProxyID != 90 ||
			original.HasAstraProxyOverride() || original.astraAffinity != nil || s.AstraBindingCount(17) != 0 {
			t.Fatal("monitor altered the original route or created a conversation binding")
		}
	})
}

func TestAstraProbePreferenceExpiresBehindLiveBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _ := newAstraMonitorFixture()
		route := func(scope string) int64 {
			t.Helper()
			got, err := s.ApplyAstraAffinity(t.Context(), a, scope, astraPolicyModel)
			if err != nil || got == nil || got.ProxyID == nil {
				t.Fatalf("apply affinity: %v", err)
			}
			return *got.ProxyID
		}
		// Make the healthy proxy different from both the ordinary hash and the live binding.
		baseline := route(affinityScopeB)
		bound := *a
		bound.astraAffinity = &astraAffinityRoute{scope: affinityScopeA, proxyID: baseline}
		s.RememberAstraAffinity(&bound, completedAffinityResult())
		st := startAstraMonitorTest(t, s, func(_ context.Context, candidate *Account) AstraProbeResult {
			if *candidate.ProxyID == baseline {
				return AstraProbeResult{Outcome: "network"}
			}
			return AstraProbeResult{Outcome: "ok"}
		})
		if st.Outcome == "network" {
			st = astraMonitorAfter(s, 15*time.Second)
		}
		preferred := st.PreferredProxyID
		if preferred == 0 || preferred == baseline || route(affinityScopeA) != baseline || route(affinityScopeB) != preferred {
			t.Fatalf("want live binding before preference before hash: %+v", st)
		}
		st = s.StopAstraProbe(17)
		if st.Running || st.Outcome != "ok" || st.NextCheckAt != nil || st.PreferredProxyID != preferred {
			t.Fatalf("stop discarded healthy result: %+v", st)
		}
		astraMonitorAfter(s, 3*time.Minute-time.Nanosecond)
		if route(affinityScopeB) != preferred || route(affinityScopeA) != baseline {
			t.Fatal("stopped preference expired early or displaced a live binding")
		}
		st = astraMonitorAfter(s, time.Nanosecond)
		if st.PreferredProxyID != 0 || route(affinityScopeB) != baseline || s.AstraBindingCount(17) != 1 {
			t.Fatalf("preference did not expire independently of bindings: %+v", st)
		}
		requireAstraCandidate(t, s, affinityScopeA, 17, baseline)
		requireAstraCandidate(t, s, affinityScopeB, 0, 0)
	})
}

func TestAstraProbePolicySaveInvalidatesInFlightCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newAstraMonitorFixture()
		var pending context.Context
		release := make(chan struct{})
		calls := 0
		st := startAstraMonitorTest(t, s, func(ctx context.Context, _ *Account) AstraProbeResult {
			calls++
			if calls == 2 {
				pending = ctx
				<-release
			}
			return AstraProbeResult{Outcome: "ok"}
		})
		astraMonitorAfter(s, 15*time.Second)
		if st.PreferredProxyID == 0 || pending == nil || pending.Err() != nil {
			close(release)
			t.Fatal("expected a healthy preference and an in-flight recheck")
		}
		// Even saving the same enabled pool must invalidate the old generation.
		err := s.SetAstraAffinityPolicy(t.Context(), 17, AstraAffinityPolicy{Enabled: true, ProxyIDs: []int64{41, 42}})
		st = astraMonitorAfter(s, 0)
		if err != nil || st.Running || st.PreferredProxyID != 0 || st.NextCheckAt != nil || !errors.Is(pending.Err(), context.Canceled) {
			t.Errorf("save did not invalidate job: %+v, %v", st, err)
		}
		close(release)
		if got := astraMonitorAfter(s, time.Minute); !reflect.DeepEqual(got, st) || calls != 2 {
			t.Fatalf("old check revived after save: %+v, calls=%d", got, calls)
		}
	})
}

func TestAstraProbeRevalidatesBeforeRecheck(t *testing.T) {
	for _, change := range []string{"inactive", "unschedulable", "mapped away", "deleted", "policy removed"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, a, settings := newAstraMonitorFixture()
				calls := 0
				startAstraMonitorTest(t, s, func(context.Context, *Account) AstraProbeResult {
					calls++
					return AstraProbeResult{Outcome: "ok"}
				})
				switch change {
				case "inactive":
					a.Status = "inactive"
				case "unschedulable":
					a.Schedulable = false
				case "mapped away":
					a.Credentials = map[string]any{"model_mapping": map[string]any{astraPolicyModel: "gpt-6.2-astra"}}
				case "deleted":
					s.accountRepo = schedulerTestOpenAIAccountRepo{}
				case "policy removed":
					delete(settings.values, astraPolicyKey)
				}
				if st := astraMonitorAfter(s, 15*time.Second); st.Running || st.NextCheckAt != nil || st.Outcome != "unavailable" || st.PreferredProxyID != 0 || calls != 1 {
					t.Fatalf("ineligible recheck: %+v, calls=%d", st, calls)
				}
			})
		})
	}
}

func TestAstraProbeBoundedConcurrencyAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, settings := newAstraMonitorFixture()
		// A burst should reach a bound; allow either queuing or refusing excess jobs.
		accounts := make([]Account, 64)
		for i := range accounts {
			accounts[i] = *a
			accounts[i].ID = int64(17 + i)
			settings.values[astraAffinitySettingKey(accounts[i].ID)] = settings.values[astraPolicyKey]
		}
		s.accountRepo = schedulerTestOpenAIAccountRepo{accounts: accounts}
		started := make(chan int64, len(accounts))
		for _, account := range accounts {
			_, err := s.StartAstraProbe(t.Context(), account.ID, func(ctx context.Context, candidate *Account) AstraProbeResult {
				started <- candidate.ID
				<-ctx.Done()
				return AstraProbeResult{Outcome: "unavailable"}
			})
			if err != nil && !errors.Is(err, ErrAstraProbeUnavailable) {
				t.Errorf("unexpected start error: %v", err)
			}
			synctest.Wait() // Serialize reads on the shared settings fake.
		}
		n := len(started)
		if n == 0 || n == len(accounts) {
			t.Errorf("expected bounded in-flight checks, got %d of %d", n, len(accounts))
		}
		s.CloseOpenAIWSPool()
		synctest.Wait()
		for _, account := range accounts {
			if st := s.AstraProbeStatus(account.ID); st.Running || st.NextCheckAt != nil {
				t.Errorf("account %d still running after shutdown", account.ID)
				s.StopAstraProbe(account.ID)
			}
		}
	})
}
