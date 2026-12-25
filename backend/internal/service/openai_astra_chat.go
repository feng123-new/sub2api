package service

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrAstraChatNotFound    = errors.New("Astra chat not found")
	ErrAstraChatBusy        = errors.New("Astra chat busy")
	ErrAstraChatUnavailable = errors.New("Astra chat unavailable")
	ErrAstraChatFailed      = errors.New("Astra chat request failed")
)

const (
	astraChatOwnerLimit = 32
	astraChatCapacity   = 256
	astraChatTurnLimit  = 8
	astraChatIdleTTL    = time.Hour
)

type AstraChatSummary struct {
	ID        string    `json:"id"`
	ProxyID   int64     `json:"proxy_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ExpiresAt time.Time `json:"expires_at"`
	TurnCount int       `json:"turn_count"`
}

type AstraChat struct {
	AstraChatSummary
	Turns []AstraChatTurn `json:"turns"`
}

type AstraChatTurn struct {
	Message         string    `json:"message"`
	Reply           string    `json:"reply"`
	ProxyID         int64     `json:"proxy_id"`
	At              time.Time `json:"at"`
	TopP            *float64  `json:"top_p"`
	SafetyBuffering *bool     `json:"safety_buffering"`
}

// Protected by astraProbeRegistry.mu. No account, proxy or upstream session
// survives a request. A non-nil cancel reserves the chat until the sender exits.
type astraChatEntry struct {
	AstraChat
	accountID int64
	adminID   int64
	cancel    context.CancelFunc
}

func (c *astraChatEntry) snapshot() AstraChat {
	chat := c.AstraChat
	chat.Turns = slices.Clone(chat.Turns)
	for i := range chat.Turns {
		turn := &chat.Turns[i]
		turn.TopP = cloneAstraScalar(turn.TopP)
		turn.SafetyBuffering = cloneAstraScalar(turn.SafetyBuffering)
	}
	return chat
}

func validAstraChatText(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && strings.TrimSpace(text) != ""
}

func (c *astraChatEntry) appendTurn(proxyID int64, message, reply string, result AstraProbeResult, now time.Time) {
	c.Turns = append(c.Turns, AstraChatTurn{
		Message: strings.Clone(message), Reply: strings.Clone(reply), ProxyID: proxyID, At: now,
		TopP: cloneAstraScalar(result.TopP), SafetyBuffering: cloneAstraScalar(result.SafetyBuffering),
	})
	c.TurnCount, c.ProxyID = len(c.Turns), proxyID
	c.UpdatedAt, c.ExpiresAt = now, now.Add(astraChatIdleTTL)
}

func (r *astraProbeRegistry) removeChatLocked(c *astraChatEntry) {
	delete(r.chats, c.ID)
	if c.cancel != nil {
		c.cancel()
	}
}

func (r *astraProbeRegistry) ownedChatLocked(id, adminID int64, chatID string) *astraChatEntry {
	c := r.chats[chatID]
	if c == nil || c.accountID != id || c.adminID != adminID {
		return nil
	}
	if !time.Now().Before(c.ExpiresAt) {
		r.removeChatLocked(c)
		return nil
	}
	return c
}

// Prefer unused seeds, then least recently updated chats. Never evict a sender.
func (c *astraChatEntry) evictBefore(other *astraChatEntry) bool {
	if c.cancel != nil {
		return false
	}
	if other == nil {
		return true
	}
	if (c.TurnCount == 1) != (other.TurnCount == 1) {
		return c.TurnCount == 1
	}
	return c.UpdatedAt.Before(other.UpdatedAt)
}

// Called only while committing a successful check for the current job.
func (r *astraProbeRegistry) seedChatLocked(id, adminID, proxyID int64, reply string, result AstraProbeResult, now time.Time) {
	if adminID <= 0 || !validAstraChatText(reply, 4096) {
		return
	}
	var local, global *astraChatEntry
	owned := 0
	for _, c := range r.chats {
		if !now.Before(c.ExpiresAt) {
			r.removeChatLocked(c)
			continue
		}
		if c.accountID == id && c.adminID == adminID {
			owned++
			if c.evictBefore(local) {
				local = c
			}
		}
		if c.evictBefore(global) {
			global = c
		}
	}
	if owned >= astraChatOwnerLimit || len(r.chats) >= astraChatCapacity {
		victim := global
		if owned >= astraChatOwnerLimit {
			victim = local
		}
		if victim == nil {
			return
		}
		r.removeChatLocked(victim)
	}
	if r.chats == nil {
		r.chats = make(map[string]*astraChatEntry)
	}
	c := &astraChatEntry{accountID: id, adminID: adminID}
	c.ID, c.CreatedAt = rand.Text(), now
	c.appendTurn(proxyID, "hi", reply, result, now)
	r.chats[c.ID] = c
}

func (s *OpenAIGatewayService) ListAstraChats(id, adminID int64) []AstraChatSummary {
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	list := make([]AstraChatSummary, 0)
	now := time.Now()
	for _, c := range r.chats {
		if !now.Before(c.ExpiresAt) {
			r.removeChatLocked(c)
		} else if c.accountID == id && c.adminID == adminID {
			list = append(list, c.AstraChatSummary)
		}
	}
	slices.SortFunc(list, func(a, b AstraChatSummary) int {
		if order := b.UpdatedAt.Compare(a.UpdatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return list
}

func (s *OpenAIGatewayService) GetAstraChat(id, adminID int64, chatID string) (AstraChat, bool) {
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.ownedChatLocked(id, adminID, chatID)
	if c == nil {
		return AstraChat{}, false
	}
	return c.snapshot(), true
}

func (s *OpenAIGatewayService) ReleaseAstraChat(id, adminID int64, chatID string) bool {
	r := &s.astraProbes
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.ownedChatLocked(id, adminID, chatID)
	if c == nil {
		return false
	}
	r.removeChatLocked(c)
	return true
}

// Resolve exactly the requested route. An enabled empty pool allows direct
// diagnostics, never the account's default proxy or a business binding.
func (s *OpenAIGatewayService) astraChatRoute(ctx context.Context, id, proxyID int64) *Account {
	a := s.astraDiagnosticAccount(ctx, id)
	if a == nil || a.IsOpenAIAgentIdentity() {
		return nil
	}
	policy, err := s.AstraAffinityPolicy(ctx, id)
	if err != nil || !policy.Enabled {
		return nil
	}
	a.astraAffinity, a.astraProxyOverride = nil, true
	a.ProxyID, a.Proxy = nil, nil
	if proxyID == 0 {
		return a
	}
	if !slices.Contains(policy.ProxyIDs, proxyID) {
		return nil
	}
	pool, err := s.activeAstraAffinityProxies(ctx, []int64{proxyID})
	if err != nil || len(pool) != 1 {
		return nil
	}
	a.ProxyID, a.Proxy = &proxyID, pool[0]
	a.Proxy.FallbackMode, a.Proxy.BackupProxyID = FallbackModeNone, nil
	return a
}

func (s *OpenAIGatewayService) ContinueAstraChat(ctx context.Context, id, adminID int64, chatID string, proxyID int64, message string, send func(context.Context, *Account, bool, []AstraChatTurn, string) (AstraProbeResult, string)) (AstraChat, error) {
	r := &s.astraProbes
	r.mu.Lock()
	c := r.ownedChatLocked(id, adminID, chatID)
	if c == nil {
		r.mu.Unlock()
		return AstraChat{}, ErrAstraChatNotFound
	}
	if c.cancel != nil {
		r.mu.Unlock()
		return AstraChat{}, ErrAstraChatBusy
	}
	if c.TurnCount >= astraChatTurnLimit || proxyID < 0 || !validAstraChatText(message, 2048) || send == nil || ctx.Err() != nil {
		r.mu.Unlock()
		return AstraChat{}, ErrAstraChatUnavailable
	}
	deadline := time.Now().Add(30 * time.Second)
	if c.ExpiresAt.Before(deadline) {
		deadline = c.ExpiresAt
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	c.cancel = cancel
	history := c.snapshot().Turns
	r.mu.Unlock()
	defer func() {
		cancel()
		r.mu.Lock()
		c.cancel = nil
		r.mu.Unlock()
	}()

	// Neither repository reads, account slot operations nor transport hold mu.
	a := s.astraDiagnosticAccount(ctx, id)
	if a == nil || ctx.Err() != nil {
		return AstraChat{}, ErrAstraChatUnavailable
	}
	slot, err := s.tryAcquireAccountSlot(ctx, id, a.Concurrency)
	if err != nil {
		return AstraChat{}, ErrAstraChatUnavailable
	}
	if !slot.Acquired {
		return AstraChat{}, ErrAstraChatBusy
	}
	defer slot.ReleaseFunc()
	// The slot acquisition can block. Reload the account and policy afterwards.
	selected := s.astraChatRoute(ctx, id, proxyID)
	if selected == nil || selected.Concurrency != a.Concurrency || ctx.Err() != nil {
		return AstraChat{}, ErrAstraChatUnavailable
	}
	// The callback can mutate its account copy, including the proxy it points to.
	var sentProxy Proxy
	if selected.Proxy != nil {
		sentProxy = *selected.Proxy
	}
	result, reply := send(ctx, selected, proxyID == 0, history, message)
	validReply := result.Outcome == "ok" && validAstraChatText(reply, 4096)
	routeOK := false
	if validReply && ctx.Err() == nil {
		current := s.astraChatRoute(ctx, id, proxyID)
		routeOK = current != nil && current.Concurrency == a.Concurrency &&
			(proxyID == 0 || current.Proxy != nil && current.Proxy.URL() == sentProxy.URL())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ownedChatLocked(id, adminID, chatID) != c {
		return AstraChat{}, ErrAstraChatNotFound
	}
	if ctx.Err() != nil || !validReply {
		return AstraChat{}, ErrAstraChatFailed
	}
	if !routeOK {
		return AstraChat{}, ErrAstraChatUnavailable
	}
	c.appendTurn(proxyID, message, reply, result, time.Now())
	return c.snapshot(), nil
}
