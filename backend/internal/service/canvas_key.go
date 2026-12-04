package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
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

func isCanvasMediaGroup(group *Group) bool {
	return group != nil && group.IsActive() && group.Platform == PlatformOpenAI && group.AllowImageGeneration
}

func (s *APIKeyService) CanvasGroup(ctx context.Context, user *User, groupID int64) (*Group, error) {
	group, err := s.groupRepo.GetByID(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if !user.IsActive() || !isCanvasMediaGroup(group) || !s.canUserBindGroup(ctx, user, group) {
		return nil, ErrGroupNotAllowed
	}
	return group, nil
}

func (s *APIKeyService) GetCanvasBillingKey(ctx context.Context, userID, groupID int64, create bool) (*APIKey, error) {
	if s.cfg.JWT.Secret == "" {
		return nil, ErrServiceUnavailable
	}
	key := canvasBillingKey(s.cfg.JWT.Secret, userID, groupID)
	apiKey, err := s.getByKey(ctx, key)
	if create && errors.Is(err, ErrAPIKeyNotFound) {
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
		apiKey.Group.Platform != PlatformOpenAI || !apiKey.Group.AllowImageGeneration {
		return nil, ErrGroupNotAllowed
	}
	return apiKey, nil
}
