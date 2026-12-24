package service

import (
	"context"
	"errors"
	"strings"
)

type astraAffinityScopeContextKey struct{}

// WithAstraAffinityScope carries the prehashed request scope for scheduler fallback.
func WithAstraAffinityScope(ctx context.Context, scope string) context.Context {
	if ctx == nil || strings.TrimSpace(scope) == "" {
		return ctx
	}
	return context.WithValue(ctx, astraAffinityScopeContextKey{}, scope)
}

func preserveOpenAISchedulingBinding(ctx context.Context, sessionHash string) bool {
	return preserveOpenAIGuardianParentBinding(ctx, sessionHash) || openAIImageSizeSpilloverPass(ctx)
}

// Only a cache miss can supply a backup ID. An ordinary binding to the same
// account must keep its normal refresh and admission behavior.
func (s *OpenAIGatewayService) openAISchedulingStickyAccountID(ctx context.Context, groupID *int64, platform, sessionHash, requestedModel string, requireCompact bool) (stickyID, backupID int64) {
	if s.cache == nil || strings.TrimSpace(sessionHash) == "" {
		return 0, 0
	}
	accountID, err := s.getStickySessionAccountID(ctx, groupID, sessionHash)
	if err == nil && accountID > 0 {
		return accountID, 0
	}
	if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
		return 0, 0
	}
	if platform != PlatformOpenAI || requestedModel != astraAffinityTargetModel || ctx == nil {
		return 0, 0
	}
	scope, _ := ctx.Value(astraAffinityScopeContextKey{}).(string)
	if scope == "" || preserveOpenAISchedulingBinding(ctx, sessionHash) {
		return 0, 0
	}
	backupID, _ = s.astraCandidate(scope)
	if backupID == 0 {
		return 0, 0
	}
	account, err := s.getSchedulableAccount(ctx, backupID)
	if err != nil || account == nil || !account.IsAstraAffinityEligible() ||
		resolveOpenAIAccountUpstreamModelForRequest(account, requestedModel, requireCompact) != astraAffinityTargetModel {
		return 0, 0
	}
	return backupID, backupID
}
