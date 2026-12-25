package service

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"time"
)

var ErrInvalidAstraRetention = errors.New("invalid Astra retention")

type AstraRetentionState struct {
	Items             []AstraRetainedBinding `json:"items"`
	Inactive          []AstraRetainedBinding `json:"inactive,omitempty"`
	SelectedID        string                 `json:"selected_id"`
	CurrentID         string                 `json:"current_id"`
	AutoSwitchSeconds int                    `json:"auto_switch_seconds"`
	NextSwitchAt      *time.Time             `json:"next_switch_at"`
}

// No binding, session or proxy credentials are kept in the clock.
type astraSwitchClock struct {
	seconds int
	proxyID int64
	next    time.Time
}

func astraSwitchKey(id int64) string {
	return "openai_astra_switch_seconds_" + strconv.FormatInt(id, 10)
}

func validAstraSwitchSeconds(seconds int) bool {
	return seconds == 0 || (seconds >= 15 && seconds <= 86400)
}

func (s *OpenAIGatewayService) astraSwitchSeconds(ctx context.Context, id int64) (int, error) {
	value, err := s.settingService.settingRepo.GetValue(ctx, astraSwitchKey(id))
	if errors.Is(err, ErrSettingNotFound) {
		return 300, nil
	}
	if err != nil {
		return 0, err
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || !validAstraSwitchSeconds(seconds) {
		return 0, ErrInvalidAstraRetention
	}
	return seconds, nil
}

func (s *OpenAIGatewayService) astraRetentionPool(ctx context.Context, id int64) (bool, []*Proxy, error) {
	p, err := s.AstraAffinityPolicy(ctx, id)
	if err != nil || !p.Enabled || len(p.ProxyIDs) == 0 {
		return p.Enabled, nil, err
	}
	pool, err := s.activeAstraAffinityProxies(ctx, p.ProxyIDs)
	return true, pool, err
}

func astraPoolProxy(pool []*Proxy, id int64) *Proxy {
	for _, p := range pool {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// A recent failed check can exclude a timed alternative, never displace a
// conversation or turn an account-level rejection into a proxy preference.
func (st AstraProbeStatus) failedAstraProxy(now time.Time) int64 {
	if st.LastCheckedAt != nil && now.Before(st.LastCheckedAt.Add(astraProbeTTL)) {
		switch st.Outcome {
		case "network", "upstream", "invalid_response", "unavailable":
			return st.ProxyID
		}
	}
	return 0
}

// Caller holds mu. The pool is already in normalized policy order. One stable
// representative per proxy prevents duplicate conversations weighting a route.
// A nil interval requests a cache-only lookup on the request path.
func (c *astraBindingCache) switchLocked(id int64, pool []*Proxy, probe AstraProbeStatus, seconds *int, state *AstraRetentionState) (int64, bool) {
	now := time.Now()
	c.pruneLocked(now)
	failed := probe.failedAstraProxy(now)
	choices := make(map[int64]AstraRetainedBinding)
	// Pruning and eviction can remove the last route of a different account.
	live := make(map[int64]bool)
	var manual AstraRetainedBinding
	for scope, b := range c.byScope {
		if b.accountID != id {
			if _, timed := c.switches[b.accountID]; timed && b.explicit {
				live[b.accountID] = true
			}
			continue
		}
		eligible := b.explicit && astraPoolProxy(pool, b.ProxyID) != nil
		if state != nil && (eligible || (!b.explicit && pool == nil)) {
			state.Items = append(state.Items, b.AstraRetainedBinding)
		}
		if b.selected {
			if eligible {
				manual = b.AstraRetainedBinding
			} else {
				b.selected = false
				c.byScope[scope] = b
			}
		}
		if !eligible || b.ProxyID == failed {
			continue
		}
		previous, ok := choices[b.ProxyID]
		if !ok || b.SavedAt.Before(previous.SavedAt) || (b.SavedAt.Equal(previous.SavedAt) && b.ID < previous.ID) {
			choices[b.ProxyID] = b.AstraRetainedBinding
		}
	}
	for owner := range c.switches {
		if owner != id && !live[owner] {
			delete(c.switches, owner)
		}
	}
	if manual.ID != "" || len(choices) < 2 {
		delete(c.switches, id)
		if state != nil {
			state.SelectedID, state.CurrentID = manual.ID, manual.ID
		}
		return manual.ProxyID, false
	}

	clock, exists := c.switches[id]
	if !exists && seconds == nil {
		return 0, true
	}
	if c.switches == nil {
		c.switches = make(map[int64]astraSwitchClock)
	}
	if seconds != nil && clock.seconds != *seconds {
		clock = astraSwitchClock{seconds: *seconds}
	}
	if clock.seconds == 0 {
		c.switches[id] = clock
		return 0, false
	}
	ids := make([]int64, 0, len(choices))
	for _, p := range pool {
		if _, ok := choices[p.ID]; ok {
			ids = append(ids, p.ID)
		}
	}
	interval := time.Duration(clock.seconds) * time.Second
	index := slices.Index(ids, clock.proxyID)
	if index < 0 {
		index = 0
		clock.next = now.Add(interval)
	} else if !now.Before(clock.next) {
		steps := 1 + (now.Sub(clock.next) / interval)
		index = (index + int(steps%time.Duration(len(ids)))) % len(ids)
		clock.next = clock.next.Add(steps * interval)
	}
	clock.proxyID = ids[index]
	c.switches[id] = clock
	if state != nil {
		state.CurrentID = choices[clock.proxyID].ID
		state.NextSwitchAt = new(clock.next)
	}
	return clock.proxyID, false
}

// Only the first miss with two distinct retained proxies needs a settings read.
func (s *OpenAIGatewayService) astraNewSessionProxy(ctx context.Context, id int64, generation uint64, pool []*Proxy, probe AstraProbeStatus) (*Proxy, error) {
	c := &s.astraBindings
	choose := func(seconds *int) (int64, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		// A stale pool must not clear a newer selection or restart its clock.
		// Fall back to request-local routing if the journal no longer covers the read.
		if c.generation-generation > uint64(len(c.history)) {
			return 0, false
		}
		for seq := generation; seq < c.generation; seq++ {
			event := c.history[seq%astraBindingCapacity]
			if event.accountID == id && event.scope == "" {
				return 0, false
			}
		}
		return c.switchLocked(id, pool, probe, seconds, nil)
	}
	proxyID, load := choose(nil)
	if load {
		c.settingsMu.Lock()
		defer c.settingsMu.Unlock()
		seconds, err := s.astraSwitchSeconds(ctx, id)
		if err != nil {
			return nil, err
		}
		proxyID, _ = choose(&seconds)
	}
	if proxyID == 0 {
		proxyID = probe.PreferredProxyID
	}
	return astraPoolProxy(pool, proxyID), nil
}

func (s *OpenAIGatewayService) AstraRetention(ctx context.Context, id int64) (AstraRetentionState, error) {
	state := AstraRetentionState{Items: []AstraRetainedBinding{}}
	if s == nil || id <= 0 {
		return state, ErrInvalidAstraRetention
	}
	c := &s.astraBindings
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	enabled, pool, err := s.astraRetentionPool(ctx, id)
	if err != nil {
		return state, err
	}
	state.AutoSwitchSeconds, err = s.astraSwitchSeconds(ctx, id)
	if err != nil {
		return state, err
	}
	if !enabled {
		c.mu.Lock()
		delete(c.switches, id)
		c.mu.Unlock()
		return state, nil
	}
	probe := s.AstraProbeStatus(id)
	c.mu.Lock()
	c.switchLocked(id, pool, probe, &state.AutoSwitchSeconds, &state)
	for _, b := range c.inactive {
		if b.accountID == id {
			state.Inactive = append(state.Inactive, b.AstraRetainedBinding)
		}
	}
	c.mu.Unlock()
	byLastUse := func(a, b AstraRetainedBinding) int {
		if order := b.LastUsedAt.Compare(a.LastUsedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	}
	slices.SortFunc(state.Items, byLastUse)
	slices.SortFunc(state.Inactive, byLastUse)
	return state, nil
}

func (c *astraBindingCache) selectableLocked(id int64, selectedID string, pool []*Proxy, restoreInactive bool) bool {
	now := time.Now()
	c.pruneLocked(now)
	eligible := func(b astraBinding) bool {
		proxy := astraPoolProxy(pool, b.ProxyID)
		return b.accountID == id && b.explicit && proxy != nil && !proxy.IsExpired(now)
	}
	if retired, ok := c.inactive[selectedID]; ok {
		_, occupied := c.byScope[retired.scope]
		return restoreInactive && !occupied && eligible(retired.astraBinding)
	}
	for _, b := range c.byScope {
		if b.ID == selectedID {
			return eligible(b)
		}
	}
	return false
}

// SetAstraRetention treats a nonempty ID from an internal caller as an explicit selection.
func (s *OpenAIGatewayService) SetAstraRetention(ctx context.Context, id int64, selectedID string, seconds int) error {
	return s.UpdateAstraRetention(ctx, id, selectedID, seconds, selectedID != "")
}

// UpdateAstraRetention requires explicit consent to restore an inactive binding.
func (s *OpenAIGatewayService) UpdateAstraRetention(ctx context.Context, id int64, selectedID string, seconds int, restoreInactive bool) error {
	if s == nil || id <= 0 || !validAstraSwitchSeconds(seconds) || (restoreInactive && selectedID == "") {
		return ErrInvalidAstraRetention
	}
	c := &s.astraBindings
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	enabled, pool, err := s.astraRetentionPool(ctx, id)
	if err != nil {
		return err
	}
	if !enabled {
		return ErrInvalidAstraRetention
	}
	previous, err := s.astraSwitchSeconds(ctx, id)
	if err != nil {
		return err
	}
	if previous != seconds {
		if selectedID != "" {
			c.mu.Lock()
			valid := c.selectableLocked(id, selectedID, pool, restoreInactive)
			c.mu.Unlock()
			if !valid {
				return ErrInvalidAstraRetention
			}
		}
		if err := s.settingService.settingRepo.Set(ctx, astraSwitchKey(id), strconv.Itoa(seconds)); err != nil {
			return err
		}
	}
	probe := s.AstraProbeStatus(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	// A completion can claim the scope while settings I/O runs. Check ownership
	// and restore under the same lock, without renewing the original deadline.
	if selectedID != "" {
		if !c.selectableLocked(id, selectedID, pool, restoreInactive) {
			return ErrInvalidAstraRetention
		}
		if retired, ok := c.inactive[selectedID]; ok {
			c.invalidateLocked(astraInvalidation{scope: retired.scope})
			delete(c.inactive, selectedID)
			c.byScope[retired.scope] = retired.astraBinding
		}
	}
	for scope, b := range c.byScope {
		if b.accountID == id && b.selected != (b.ID == selectedID) {
			b.selected = b.ID == selectedID
			c.byScope[scope] = b
		}
	}
	c.switchLocked(id, pool, probe, &seconds, nil)
	return nil
}
