package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

var ErrAstraProbeUnavailable = errors.New("Astra probe unavailable")

const (
	astraProbeMaxJobs  = 16
	astraProbeHistory  = 256
	astraProbeRetry    = 15 * time.Second
	astraProbeInterval = 15 * time.Second
	astraProbeTTL      = 3 * time.Minute
)

type AstraProbeStatus struct {
	Running            bool       `json:"running"`
	Attempts           int        `json:"attempts"`
	Successes          int        `json:"successes"`
	Matches            int        `json:"matches"`
	TopP1Count         int        `json:"top_p_1_count"`
	TopP098Count       int        `json:"top_p_098_count"`
	SafetyFalseCount   int        `json:"safety_false_count"`
	SafetyTrueCount    int        `json:"safety_true_count"`
	SafetyMissingCount int        `json:"safety_missing_count"`
	ProxyID            int64      `json:"proxy_id"`
	PreferredProxyID   int64      `json:"preferred_proxy_id"`
	DurationMS         int64      `json:"duration_ms"`
	Outcome            string     `json:"outcome"`
	TopP               *float64   `json:"top_p"`
	SafetyBuffering    *bool      `json:"safety_buffering"`
	LastCheckedAt      *time.Time `json:"last_checked_at"`
	NextCheckAt        *time.Time `json:"next_check_at"`
}

type astraProbeRegistry struct {
	mu     sync.Mutex
	jobs   map[int64]*astraProbeJob
	chats  map[string]*astraChatEntry
	closed bool
}

// Each start allocates a new job. The pointer identifies its generation.
type astraProbeJob struct {
	adminID        int64
	status         AstraProbeStatus
	cancel         context.CancelFunc
	preferredUntil time.Time
	updatedAt      time.Time
}

// Registry lock held. Callers never receive pointers into the stored status.
func (j *astraProbeJob) snapshot() AstraProbeStatus {
	if j == nil {
		return AstraProbeStatus{}
	}
	st := j.status
	if !time.Now().Before(j.preferredUntil) {
		st.PreferredProxyID = 0
	}
	st.TopP = cloneAstraScalar(st.TopP)
	st.SafetyBuffering = cloneAstraScalar(st.SafetyBuffering)
	if st.LastCheckedAt != nil {
		st.LastCheckedAt = new(*st.LastCheckedAt)
	}
	if st.NextCheckAt != nil {
		st.NextCheckAt = new(*st.NextCheckAt)
	}
	return st
}

func (j *astraProbeJob) stop() {
	if j != nil && j.status.Running {
		j.status.Running = false
		j.status.NextCheckAt = nil
		j.updatedAt = time.Now()
		j.cancel()
		j.cancel = nil
	}
}

func (s *OpenAIGatewayService) AstraProbeStatus(id int64) AstraProbeStatus {
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.jobs[id].snapshot()
}

func (s *OpenAIGatewayService) StopAstraProbe(id int64) AstraProbeStatus {
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.jobs[id]
	j.stop()
	return j.snapshot()
}

func (s *OpenAIGatewayService) closeAstraProbes() {
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for _, j := range r.jobs {
		j.stop()
	}
	for _, c := range r.chats {
		r.removeChatLocked(c)
	}
}

// Serialize policy invalidation with admission, including starts still reading settings.
func (s *OpenAIGatewayService) invalidateAstraPolicy(id int64, p AstraAffinityPolicy) {
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	s.reconcileAstraBindings(id, p)
	r.jobs[id].stop()
	delete(r.jobs, id)
	// Keep completed history, but revoke work admitted under the old policy.
	// The sender owns the reservation until its callback has returned.
	for _, c := range r.chats {
		if c.accountID == id && c.cancel != nil {
			c.cancel()
		}
	}
}

func (s *OpenAIGatewayService) astraDiagnosticAccount(ctx context.Context, id int64) *Account {
	a, err := s.accountRepo.GetByID(ctx, id)
	if err != nil || !a.IsAstraAffinityEligible() || a.ID != id {
		return nil
	}
	selected := *a
	if !selected.IsSchedulable() || !selected.IsModelSupported(astraAffinityTargetModel) ||
		resolveOpenAIAccountUpstreamModelForRequest(&selected, astraAffinityTargetModel, false) != astraAffinityTargetModel {
		return nil
	}
	return &selected
}

func (s *OpenAIGatewayService) astraProbeInputs(ctx context.Context, id int64) (*Account, []int64, []*Proxy) {
	selected := s.astraDiagnosticAccount(ctx, id)
	if selected == nil {
		return nil, nil, nil
	}
	policy, err := s.AstraAffinityPolicy(ctx, id)
	if err != nil || !policy.Enabled || len(policy.ProxyIDs) == 0 {
		return nil, nil, nil
	}
	pool, err := s.activeAstraAffinityProxies(ctx, policy.ProxyIDs)
	if err != nil || len(pool) == 0 {
		return nil, nil, nil
	}
	return selected, policy.ProxyIDs, pool
}

func (s *OpenAIGatewayService) StartAstraProbe(ctx context.Context, id int64, check func(context.Context, *Account) AstraProbeResult) (AstraProbeStatus, error) {
	if check == nil {
		return AstraProbeStatus{}, ErrAstraProbeUnavailable
	}
	return s.startAstraProbe(ctx, id, 0, func(ctx context.Context, a *Account) (AstraProbeResult, string) {
		return check(ctx, a), ""
	})
}

// StartAstraProbeForAdmin binds new seeds to the authenticated starter. A
// duplicate start returns the existing status without replacing its owner.
func (s *OpenAIGatewayService) StartAstraProbeForAdmin(ctx context.Context, id, adminID int64, check func(context.Context, *Account) (AstraProbeResult, string)) (AstraProbeStatus, error) {
	if adminID <= 0 {
		return AstraProbeStatus{}, ErrAstraProbeUnavailable
	}
	return s.startAstraProbe(ctx, id, adminID, check)
}

func (s *OpenAIGatewayService) startAstraProbe(ctx context.Context, id, adminID int64, check func(context.Context, *Account) (AstraProbeResult, string)) (AstraProbeStatus, error) {
	if s == nil || id <= 0 || s.accountRepo == nil || check == nil {
		return AstraProbeStatus{}, ErrAstraProbeUnavailable
	}
	if st := s.AstraProbeStatus(id); st.Running {
		return st, nil
	}
	generation := s.astraBindingGeneration(id)
	_, ids, pool := s.astraProbeInputs(ctx, id)
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := r.jobs[id]
	if previous != nil && previous.status.Running {
		return previous.snapshot(), nil
	}
	if r.closed || len(pool) == 0 || ctx.Err() != nil || generation != s.astraBindingGeneration(id) {
		return AstraProbeStatus{}, ErrAstraProbeUnavailable
	}
	active := 0
	var oldest int64
	for key, job := range r.jobs {
		if job.status.Running {
			active++
		} else if oldest == 0 || job.updatedAt.Before(r.jobs[oldest].updatedAt) {
			oldest = key
		}
	}
	if active >= astraProbeMaxJobs {
		return AstraProbeStatus{}, ErrAstraProbeUnavailable
	}
	if r.jobs == nil {
		r.jobs = make(map[int64]*astraProbeJob)
	} else if previous == nil && len(r.jobs) >= astraProbeHistory {
		delete(r.jobs, oldest)
	}
	// The initiating request owns admission only, never the background worker.
	worker, cancel := context.WithCancel(context.Background())
	j := &astraProbeJob{adminID: adminID, cancel: cancel, status: AstraProbeStatus{Running: true}}
	if previous != nil {
		preferred := previous.snapshot().PreferredProxyID
		for _, p := range pool {
			if p.ID == preferred {
				j.status.PreferredProxyID, j.preferredUntil = preferred, previous.preferredUntil
			}
		}
	}
	r.jobs[id] = j
	go s.runAstraProbe(worker, id, ids, j, check)
	return j.snapshot(), nil
}

func (s *OpenAIGatewayService) runAstraProbe(ctx context.Context, id int64, ids []int64, j *astraProbeJob, check func(context.Context, *Account) (AstraProbeResult, string)) {
	r := &s.astraProbes
	proxyID := j.status.PreferredProxyID
	rotate := false
	// Keep the account, proxy credentials and slot local to a single attempt.
	attempt := func() time.Duration {
		attemptCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		a, current, pool := s.astraProbeInputs(attemptCtx, id)
		if a == nil || !slices.Equal(current, ids) {
			return 0
		}
		// The active pool follows the sorted allowlist. Wrap after the last ID.
		chosen := pool[0]
		for _, p := range pool {
			if p.ID > proxyID || (p.ID == proxyID && !rotate) {
				chosen = p
				break
			}
		}
		proxyID, rotate = chosen.ID, false
		r.mu.Lock()
		if r.jobs[id] != j || !j.status.Running {
			r.mu.Unlock()
			return 0
		}
		j.status.NextCheckAt = nil
		// A previously healthy proxy may have left the active pool even if the slot is busy.
		if j.status.PreferredProxyID != proxyID {
			j.status.PreferredProxyID = 0
		}
		r.mu.Unlock()
		a.ProxyID, a.Proxy = &chosen.ID, chosen
		a.astraAffinity, a.astraProxyOverride = nil, true
		slot, err := s.tryAcquireAccountSlot(attemptCtx, id, a.Concurrency)
		if err != nil {
			return 0
		}
		if !slot.Acquired {
			return astraProbeRetry
		}
		defer slot.ReleaseFunc()
		if attemptCtx.Err() != nil {
			return 0
		}
		started := time.Now()
		result, reply := check(attemptCtx, a)
		finished := time.Now()
		// Keep explicit failures terminal or retryable as classified; never prefer a late success.
		if attemptCtx.Err() == context.DeadlineExceeded && (result.Outcome == "ok" || result.Outcome == "") {
			result = AstraProbeResult{Outcome: "network"}
		}
		cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.jobs[id] != j || !j.status.Running {
			return 0
		}
		st := &j.status
		st.Attempts++
		st.ProxyID, st.Outcome = proxyID, result.Outcome
		st.LastCheckedAt, st.DurationMS = &finished, finished.Sub(started).Milliseconds()
		st.TopP, st.SafetyBuffering = cloneAstraScalar(result.TopP), cloneAstraScalar(result.SafetyBuffering)
		switch result.Outcome {
		case "ok":
			r.seedChatLocked(id, j.adminID, proxyID, reply, result, finished)
			st.Successes++
			if st.TopP != nil {
				switch *st.TopP {
				case 1:
					st.TopP1Count++
				case 0.98:
					st.TopP098Count++
				}
			}
			switch {
			case st.SafetyBuffering == nil:
				st.SafetyMissingCount++
			case *st.SafetyBuffering:
				st.SafetyTrueCount++
			default:
				st.SafetyFalseCount++
			}
			if astraMetadataMatched(st.TopP, st.SafetyBuffering) {
				st.Matches++
			}
			st.PreferredProxyID, j.preferredUntil = proxyID, finished.Add(astraProbeTTL)
			return astraProbeInterval
		case "network", "upstream", "invalid_response":
			st.PreferredProxyID = 0
			rotate = true
			return astraProbeRetry
		case "rejected", "rate_limited", "unavailable":
		default:
			st.Outcome = "unavailable"
		}
		st.PreferredProxyID = 0
		j.stop()
		return 0
	}
	for ctx.Err() == nil {
		delay := attempt()
		r.mu.Lock()
		if r.jobs[id] != j || !j.status.Running {
			r.mu.Unlock()
			return
		}
		if delay == 0 {
			// Terminal checker results already stopped the job. This attempt could not run.
			j.status.Outcome = "unavailable"
			j.status.PreferredProxyID = 0
			j.stop()
			r.mu.Unlock()
			return
		}
		j.status.NextCheckAt = new(time.Now().Add(delay))
		r.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
