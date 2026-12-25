package service

import (
	"crypto/rand"
	"slices"
	"sync"
	"time"
)

const astraBindingCapacity = 256

type astraAffinityRoute struct {
	scope   string // Prehashed by the request layer.
	proxyID int64
	reused  bool
}

type AstraRetainedBinding struct {
	ID         string    `json:"id"`
	ProxyID    int64     `json:"proxy_id"`
	SavedAt    time.Time `json:"saved_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	ReuseCount int       `json:"reuse_count"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type astraBinding struct {
	AstraRetainedBinding
	accountID int64
	explicit  bool
	selected  bool
}

// The original prehashed scope is private and may now have a different owner.
type astraInactiveBinding struct {
	astraBinding
	scope string
}

type astraBindingCache struct {
	settingsMu sync.Mutex // Admin writers take this before probe and cache locks.
	mu         sync.Mutex
	byScope    map[string]astraBinding
	inactive   map[string]astraInactiveBinding // Opaque binding ID, never a routing index.
	switches   map[int64]astraSwitchClock
	generation uint64
	history    []astraInvalidation
}

// A scope revokes pending turns for one account on release, or for all prior
// owners on restoration (accountID zero). Otherwise apply the account policy.
type astraInvalidation struct {
	accountID int64
	scope     string
	policy    AstraAffinityPolicy
}

func (p AstraAffinityPolicy) allowsBinding(explicit bool, proxyID int64) bool {
	if !p.Enabled || explicit != (len(p.ProxyIDs) != 0) {
		return false
	}
	return !explicit || slices.Contains(p.ProxyIDs, proxyID)
}

// The sequence number is implicit in the ring position. Retain no account
// objects, credentials or request bodies, even for long-lived WS routes.
func (c *astraBindingCache) invalidateLocked(event astraInvalidation) {
	if len(c.history) < astraBindingCapacity {
		c.history = append(c.history, event)
	} else {
		c.history[c.generation%astraBindingCapacity] = event
	}
	c.generation++
}

func (c *astraBindingCache) routeValidLocked(a *Account) bool {
	if a == nil || a.astraAffinity == nil || c.generation-a.astraGeneration > uint64(len(c.history)) {
		return false // Cannot prove validity once intervening events have been discarded.
	}
	route := a.astraAffinity
	for seq := a.astraGeneration; seq < c.generation; seq++ {
		event := c.history[seq%astraBindingCapacity]
		if event.scope != "" {
			if event.scope == route.scope && (event.accountID == 0 || event.accountID == a.ID) {
				return false
			}
		} else if event.accountID == a.ID && !event.policy.allowsBinding(a.HasAstraProxyOverride(), route.proxyID) {
			return false
		}
	}
	return true
}

// Capture the journal position before reading policy. Account and scope are
// checked against the intervening events once the route is known.
func (s *OpenAIGatewayService) astraBindingGeneration(_ int64) uint64 {
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.generation
}

func (s *OpenAIGatewayService) astraRouteValid(a *Account) bool {
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.routeValidLocked(a)
}

// RememberAstraAffinity runs before handing the completed turn to usage recording.
func (s *OpenAIGatewayService) RememberAstraAffinity(account *Account, result *OpenAIForwardResult) {
	if account == nil || account.ID <= 0 || account.astraAffinity == nil || result == nil || result.ClientDisconnect {
		return
	}
	route := account.astraAffinity
	if route.scope == "" || !verifiedAstraTurn(upstreamSentModel(result.Model, result.UpstreamModel), result) {
		return
	}

	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if !cache.routeValidLocked(account) {
		return
	}
	if cache.byScope == nil {
		cache.byScope = make(map[string]astraBinding)
	}
	now := time.Now()
	binding, exists := cache.byScope[route.scope]
	// A lookup hit can expire or be replaced before completion. Conversely,
	// multiple WS turns can complete on the same original account copy.
	reused := exists && binding.accountID == account.ID && binding.ProxyID == route.proxyID && now.Before(binding.ExpiresAt)
	if !exists && len(cache.byScope)+len(cache.inactive) >= astraBindingCapacity {
		// Share the expiry budget, evicting inactive metadata first on ties.
		var oldestScope, oldestID string
		var expiry time.Time
		for scope, candidate := range cache.byScope {
			if oldestScope == "" || candidate.ExpiresAt.Before(expiry) {
				oldestScope, expiry = scope, candidate.ExpiresAt
			}
		}
		for id, candidate := range cache.inactive {
			if expiry.IsZero() || !candidate.ExpiresAt.After(expiry) {
				oldestID, expiry = id, candidate.ExpiresAt
			}
		}
		if oldestID != "" {
			delete(cache.inactive, oldestID)
		} else {
			delete(cache.byScope, oldestScope)
		}
	}
	if reused {
		binding.ReuseCount++
		result.astraAffinity = "reused"
	} else {
		binding = astraBinding{
			AstraRetainedBinding: AstraRetainedBinding{ID: rand.Text(), ProxyID: route.proxyID, SavedAt: now},
			accountID:            account.ID,
		}
		result.astraAffinity = "saved"
	}
	binding.explicit = account.HasAstraProxyOverride()
	binding.LastUsedAt = now
	binding.ExpiresAt = now.Add(s.openAIWSSessionStickyTTL())
	cache.byScope[route.scope] = binding
	result.astraProxyID = route.proxyID
}

func (s *OpenAIGatewayService) astraCandidate(scope string) (accountID, proxyID int64) {
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	binding, ok := cache.byScope[scope]
	if !ok {
		return 0, 0
	}
	if !time.Now().Before(binding.ExpiresAt) {
		delete(cache.byScope, scope)
		return 0, 0
	}
	return binding.accountID, binding.ProxyID
}

func (c *astraBindingCache) pruneLocked(now time.Time) {
	for id, binding := range c.inactive {
		if !now.Before(binding.ExpiresAt) {
			delete(c.inactive, id)
		}
	}
	for scope, binding := range c.byScope {
		if !now.Before(binding.ExpiresAt) {
			delete(c.byScope, scope)
		}
	}
}

func (s *OpenAIGatewayService) AstraBindingCount(accountID int64) int {
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.pruneLocked(time.Now())
	count := 0
	for _, binding := range cache.byScope {
		if binding.accountID == accountID {
			count++
		}
	}
	return count
}

func (s *OpenAIGatewayService) ReleaseAstraBinding(id int64, bindingID string) bool {
	if id <= 0 || bindingID == "" {
		return false
	}
	cache := &s.astraBindings
	cache.settingsMu.Lock()
	defer cache.settingsMu.Unlock()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.pruneLocked(time.Now())
	if b, ok := cache.inactive[bindingID]; ok && b.accountID == id {
		// Removal already revoked the old route. Do not revoke its replacement.
		delete(cache.inactive, bindingID)
		return true
	}
	for scope, binding := range cache.byScope {
		if binding.accountID == id && binding.ID == bindingID {
			delete(cache.byScope, scope)
			cache.invalidateLocked(astraInvalidation{accountID: id, scope: scope})
			return true
		}
	}
	return false
}

// Policy writers already hold settingsMu and the probe lock. Record even a
// change with no live bindings: an earlier turn may still be in flight.
func (s *OpenAIGatewayService) reconcileAstraBindings(id int64, policy AstraAffinityPolicy) {
	if id <= 0 {
		return
	}
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	policy.ProxyIDs = slices.Clone(policy.ProxyIDs)
	cache.invalidateLocked(astraInvalidation{accountID: id, policy: policy})
	cache.pruneLocked(time.Now())
	if !policy.Enabled {
		delete(cache.switches, id)
		for key, binding := range cache.inactive {
			if binding.accountID == id {
				delete(cache.inactive, key)
			}
		}
	}
	for scope, binding := range cache.byScope {
		if binding.accountID != id || policy.allowsBinding(binding.explicit, binding.ProxyID) {
			continue
		}
		delete(cache.byScope, scope)
		if policy.Enabled {
			if cache.inactive == nil {
				cache.inactive = make(map[string]astraInactiveBinding)
			}
			binding.selected = false
			cache.inactive[binding.ID] = astraInactiveBinding{astraBinding: binding, scope: scope}
		}
	}
}

// ClearAstraBindings invalidates in-flight saves even when no binding exists yet.
func (s *OpenAIGatewayService) ClearAstraBindings(accountID int64) {
	s.reconcileAstraBindings(accountID, AstraAffinityPolicy{})
}
