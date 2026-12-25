package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

const astraAffinityTargetModel = "gpt-6.3-astra"

var ErrInvalidAstraAffinityPolicy = errors.New("invalid Astra affinity policy")

type AstraAffinityPolicy struct {
	Enabled  bool    `json:"enabled"`
	ProxyIDs []int64 `json:"proxy_ids"`
}

// AstraAffinityScope uses only the original explicit session, never request content.
func AstraAffinityScope(c *gin.Context, key *APIKey, model string) string {
	if model != astraAffinityTargetModel || key == nil || key.ID <= 0 || key.GroupID == nil || *key.GroupID <= 0 || c == nil || c.Request == nil {
		return ""
	}
	session := explicitOpenAIHeaderSessionID(c)
	if session == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s:%s", key.ID, *key.GroupID, model, session)))
	return hex.EncodeToString(sum[:])
}

func astraAffinitySettingKey(id int64) string {
	return "openai_astra_affinity_" + strconv.FormatInt(id, 10)
}

func (p AstraAffinityPolicy) normalized() (AstraAffinityPolicy, error) {
	if len(p.ProxyIDs) > 16 {
		return AstraAffinityPolicy{}, ErrInvalidAstraAffinityPolicy
	}
	p.ProxyIDs = append([]int64{}, p.ProxyIDs...)
	slices.Sort(p.ProxyIDs)
	for i, id := range p.ProxyIDs {
		if id <= 0 || (i > 0 && id == p.ProxyIDs[i-1]) {
			return AstraAffinityPolicy{}, ErrInvalidAstraAffinityPolicy
		}
	}
	return p, nil
}

func (s *OpenAIGatewayService) AstraAffinityPolicy(ctx context.Context, id int64) (AstraAffinityPolicy, error) {
	var p AstraAffinityPolicy
	if id <= 0 {
		return p, ErrInvalidAstraAffinityPolicy
	}
	if s == nil || s.settingService == nil || s.settingService.settingRepo == nil {
		return p, errors.New("Astra affinity settings unavailable")
	}
	value, err := s.settingService.settingRepo.GetValue(ctx, astraAffinitySettingKey(id))
	if errors.Is(err, ErrSettingNotFound) {
		return AstraAffinityPolicy{ProxyIDs: []int64{}}, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(value), &p); err != nil {
		return AstraAffinityPolicy{}, ErrInvalidAstraAffinityPolicy
	}
	return p.normalized()
}

// Iterate the normalized allowlist, not the repository's unspecified row order.
func (s *OpenAIGatewayService) activeAstraAffinityProxies(ctx context.Context, ids []int64) ([]*Proxy, error) {
	repo := s.settingService.proxyRepo
	if repo == nil {
		return nil, errors.New("Astra affinity proxy repository unavailable")
	}
	rows, err := repo.ListByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	active := make(map[int64]*Proxy, len(rows))
	for _, proxy := range rows {
		if proxy.IsActive() && !proxy.IsExpired(now) {
			active[proxy.ID] = &proxy
		}
	}
	pool := make([]*Proxy, 0, len(ids))
	for _, id := range ids {
		if proxy := active[id]; proxy != nil {
			pool = append(pool, proxy)
		}
	}
	return pool, nil
}

func (s *OpenAIGatewayService) SetAstraAffinityPolicy(ctx context.Context, id int64, p AstraAffinityPolicy) error {
	if id <= 0 {
		return ErrInvalidAstraAffinityPolicy
	}
	p, err := p.normalized()
	if err != nil {
		return err
	}
	if s == nil || s.settingService == nil || s.settingService.settingRepo == nil {
		return errors.New("Astra affinity settings unavailable")
	}
	if len(p.ProxyIDs) > 0 {
		pool, err := s.activeAstraAffinityProxies(ctx, p.ProxyIDs)
		if err != nil {
			return err
		}
		if len(pool) != len(p.ProxyIDs) {
			return ErrInvalidAstraAffinityPolicy
		}
	}
	value, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := s.settingService.settingRepo.Set(ctx, astraAffinitySettingKey(id), string(value)); err != nil {
		return err
	}
	s.invalidateAstraPolicy(id)
	return nil
}

// IsAstraAffinityEligible limits affinity to non-shadow OpenAI OAuth and API key accounts.
func (a *Account) IsAstraAffinityEligible() bool {
	return a != nil && a.IsOpenAI() && !a.IsShadow() && (a.Type == AccountTypeOAuth || a.Type == AccountTypeAPIKey)
}

func (s *OpenAIGatewayService) ApplyAstraAffinity(ctx context.Context, account *Account, scope string, model string) (*Account, error) {
	if scope == "" || model != astraAffinityTargetModel || !account.IsAstraAffinityEligible() || s == nil || s.settingService == nil {
		return account, nil
	}
	// A concurrent save must invalidate even a turn still reading the old policy.
	generation := s.astraBindingGeneration(account.ID)
	policy, err := s.AstraAffinityPolicy(ctx, account.ID)
	if err != nil {
		return nil, err
	}
	if !policy.Enabled {
		return account, nil
	}

	selected := *account
	selected.astraGeneration = generation
	selected.astraProxyOverride = len(policy.ProxyIDs) > 0
	boundAccount, boundProxy := s.astraCandidate(scope)
	if selected.astraProxyOverride {
		pool, err := s.activeAstraAffinityProxies(ctx, policy.ProxyIDs)
		if err != nil {
			return nil, err
		}
		if len(pool) == 0 {
			return nil, errors.New("no active proxy in Astra affinity pool")
		}
		var chosen *Proxy
		if boundAccount == account.ID {
			for _, proxy := range pool {
				if proxy.ID == boundProxy {
					chosen = proxy
					break
				}
			}
		}
		// A health preference can only fill a miss in the live, authorized pool.
		if chosen == nil {
			preferred := s.AstraProbeStatus(account.ID).PreferredProxyID
			for _, proxy := range pool {
				if proxy.ID == preferred {
					chosen = proxy
					break
				}
			}
		}
		if chosen == nil {
			sum := sha256.Sum256([]byte(scope))
			chosen = pool[binary.BigEndian.Uint64(sum[:8])%uint64(len(pool))]
		}
		selected.ProxyID, selected.Proxy = &chosen.ID, chosen
	}
	var proxyID int64
	if selected.ProxyID != nil {
		proxyID = *selected.ProxyID
	}
	selected.astraAffinity = &astraAffinityRoute{
		scope:   scope,
		proxyID: proxyID,
		reused:  boundAccount == account.ID && boundProxy == proxyID,
	}
	return &selected, nil
}

// HasAstraProxyOverride reports whether this request uses an explicit Astra pool.
func (a *Account) HasAstraProxyOverride() bool {
	return a != nil && a.astraProxyOverride
}

var errAstraRouteRevoked = errors.New("Astra affinity route no longer valid; reconnect required")

// ValidateAstraAffinityRoute checks a fixed WS route without selecting a replacement.
func (s *OpenAIGatewayService) ValidateAstraAffinityRoute(ctx context.Context, account *Account) error {
	if !account.HasAstraProxyOverride() {
		return nil
	}
	route := account.astraAffinity
	if s == nil || !account.IsAstraAffinityEligible() || route == nil || account.ProxyID == nil || account.Proxy == nil ||
		*account.ProxyID != route.proxyID || account.Proxy.ID != route.proxyID || account.astraGeneration != s.astraBindingGeneration(account.ID) {
		return errAstraRouteRevoked
	}
	policy, err := s.AstraAffinityPolicy(ctx, account.ID)
	if err != nil || !policy.Enabled || !slices.Contains(policy.ProxyIDs, route.proxyID) {
		return errAstraRouteRevoked
	}
	// A proxy can change in place. Compare the effective URL without exposing credentials.
	active, err := s.activeAstraAffinityProxies(ctx, []int64{route.proxyID})
	if err != nil || len(active) != 1 || active[0].URL() != account.Proxy.URL() {
		return errAstraRouteRevoked
	}
	// A policy save during either repository read also invalidates this turn.
	if account.astraGeneration != s.astraBindingGeneration(account.ID) {
		return errAstraRouteRevoked
	}
	return nil
}
