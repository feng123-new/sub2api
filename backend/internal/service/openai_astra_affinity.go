package service

import (
	"sync"
	"time"
)

const astraBindingCapacity = 256

type astraAffinityRoute struct {
	scope   string // Prehashed by the request layer.
	proxyID int64
	reused  bool
}

type astraBinding struct {
	accountID int64
	proxyID   int64
	expiresAt time.Time
}

type astraBindingCache struct {
	mu      sync.Mutex
	byScope map[string]astraBinding
	// Only policy clears create entries. Reads of untouched accounts return zero.
	generations map[int64]uint64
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
	if account.astraGeneration != cache.generations[account.ID] {
		return
	}
	if cache.byScope == nil {
		cache.byScope = make(map[string]astraBinding)
	}
	now := time.Now()
	previous, exists := cache.byScope[route.scope]
	reused := route.reused
	if result.OpenAIWSMode {
		// The same account copy spans WS turns; only the live binding describes this turn.
		reused = exists && previous.accountID == account.ID && previous.proxyID == route.proxyID && now.Before(previous.expiresAt)
	}
	if !exists && len(cache.byScope) >= astraBindingCapacity {
		// Evict the earliest expiry, preferring expired entries over live ones.
		var oldest string
		var expiry time.Time
		for scope, binding := range cache.byScope {
			if oldest == "" || binding.expiresAt.Before(expiry) {
				oldest, expiry = scope, binding.expiresAt
			}
		}
		delete(cache.byScope, oldest)
	}
	cache.byScope[route.scope] = astraBinding{
		accountID: account.ID,
		proxyID:   route.proxyID,
		expiresAt: now.Add(s.openAIWSSessionStickyTTL()),
	}
	result.astraProxyID = route.proxyID
	result.astraAffinity = "saved"
	if reused {
		result.astraAffinity = "reused"
	}
}

func (s *OpenAIGatewayService) astraCandidate(scope string) (accountID, proxyID int64) {
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	binding, ok := cache.byScope[scope]
	if !ok {
		return 0, 0
	}
	if !time.Now().Before(binding.expiresAt) {
		delete(cache.byScope, scope)
		return 0, 0
	}
	return binding.accountID, binding.proxyID
}

func (s *OpenAIGatewayService) AstraBindingCount(accountID int64) int {
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	now := time.Now()
	count := 0
	for scope, binding := range cache.byScope {
		if !now.Before(binding.expiresAt) {
			delete(cache.byScope, scope)
		} else if binding.accountID == accountID {
			count++
		}
	}
	return count
}

// Capture before reading policy so a concurrent save invalidates the whole turn.
func (s *OpenAIGatewayService) astraBindingGeneration(accountID int64) uint64 {
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.generations[accountID]
}

// ClearAstraBindings invalidates in-flight saves even when no binding exists yet.
func (s *OpenAIGatewayService) ClearAstraBindings(accountID int64) {
	if accountID <= 0 {
		return
	}
	cache := &s.astraBindings
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.generations == nil {
		cache.generations = make(map[int64]uint64)
	}
	cache.generations[accountID]++
	for scope, binding := range cache.byScope {
		if binding.accountID == accountID {
			delete(cache.byScope, scope)
		}
	}
}
