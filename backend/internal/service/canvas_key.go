package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
)

const canvasBillingKeyPrefix = "canvas_internal_"

func IsCanvasBillingKey(key string) bool { return strings.HasPrefix(key, canvasBillingKeyPrefix) }

func canvasBillingKey(secret string, userID, groupID int64) string {
	digest := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(digest, "linkapi-canvas-billing:%d:%d", userID, groupID)
	return canvasBillingKeyPrefix + hex.EncodeToString(digest.Sum(nil))
}

func (s *APIKeyService) GetCanvasAccount(ctx context.Context, userID int64) (*User, error) {
	user, err := s.userRepo.GetByID(ctx, userID)
	if err == nil {
		normalizeLoadedUserTokenVersion(user)
	}
	return user, err
}

func IsCanvasGroup(group *Group) bool {
	return group != nil && group.IsActive() && group.Platform == PlatformOpenAI
}

func (s *APIKeyService) CanvasGroup(ctx context.Context, user *User, groupID int64) (*Group, error) {
	group, err := s.groupRepo.GetByID(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if !user.IsActive() || !IsCanvasGroup(group) || !s.canUserBindGroup(ctx, user, group) {
		return nil, ErrGroupNotAllowed
	}
	return group, nil
}

func (s *APIKeyService) FindCanvasBillingKey(ctx context.Context, userID, groupID int64) (*APIKey, error) {
	for page := 1; ; page++ {
		keys, _, err := s.apiKeyRepo.ListByUserID(ctx, userID, pagination.PaginationParams{Page: page, PageSize: 100, SortBy: "id", SortOrder: "asc"}, APIKeyListFilters{GroupID: &groupID, Status: StatusActive})
		if err != nil {
			return nil, err
		}
		for _, entry := range keys {
			if !IsCanvasBillingKey(entry.Key) && entry.IsActive() && !entry.IsExpired() && !entry.IsQuotaExhausted() {
				return s.GetCanvasTaskKey(ctx, userID, groupID, entry.ID)
			}
		}
		if len(keys) < 100 {
			break
		}
	}
	key, err := s.getCanvasInternalKey(ctx, userID, groupID, false)
	if err == nil && (!key.IsActive() || key.IsExpired() || key.IsQuotaExhausted()) {
		return nil, ErrGroupNotAllowed
	}
	return key, err
}

func (s *APIKeyService) EnsureCanvasBillingKey(ctx context.Context, userID, groupID int64) (*APIKey, error) {
	key, err := s.FindCanvasBillingKey(ctx, userID, groupID)
	if !errors.Is(err, ErrAPIKeyNotFound) {
		return key, err
	}
	return s.getCanvasInternalKey(ctx, userID, groupID, true)
}

func (s *APIKeyService) GetCanvasTaskKey(ctx context.Context, userID, groupID, keyID int64) (*APIKey, error) {
	key, err := s.apiKeyRepo.GetByID(ctx, keyID)
	if err != nil {
		return nil, err
	}
	if key == nil || key.UserID != userID || key.GroupID == nil || *key.GroupID != groupID || key.Group == nil || key.Group.Platform != PlatformOpenAI {
		return nil, ErrAPIKeyNotFound
	}
	s.compileAPIKeyIPRules(key)
	return key, nil
}

func (s *APIKeyService) getCanvasInternalKey(ctx context.Context, userID, groupID int64, create bool) (*APIKey, error) {
	if s.cfg.JWT.Secret == "" {
		return nil, ErrServiceUnavailable
	}
	key := canvasBillingKey(s.cfg.JWT.Secret, userID, groupID)
	apiKey, err := s.getByKey(ctx, key)
	if create && errors.Is(err, ErrAPIKeyNotFound) {
		if err := s.checkAPIKeyCreateLimits(ctx, userID); err != nil {
			return nil, err
		}
		entry := &APIKey{UserID: userID, Key: key, Name: "LinkAPI Canvas", GroupID: &groupID, Status: StatusActive}
		if err := s.apiKeyRepo.Create(ctx, entry); err != nil && !errors.Is(err, ErrAPIKeyExists) {
			return nil, err
		}
		s.InvalidateAuthCacheByKey(ctx, key)
		apiKey, err = s.getByKey(ctx, key)
	}
	if err != nil {
		return nil, err
	}
	if apiKey.UserID != userID || apiKey.GroupID == nil || *apiKey.GroupID != groupID || apiKey.Group == nil ||
		apiKey.Group.Platform != PlatformOpenAI {
		return nil, ErrGroupNotAllowed
	}
	return apiKey, nil
}
