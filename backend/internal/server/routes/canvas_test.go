package routes

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestCanvasCodeIsBoundAndOnlyConsumedOnce(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := canvasSessionStore{redis: client}
	identity := canvasIdentity{UserID: 42, TokenVersion: 98, Binding: "test-binding"}
	verifier, err := canvasToken()
	require.NoError(t, err)
	code, err := store.issue(t.Context(), "canvas:code:", canvasDigest(verifier), identity, time.Minute)
	require.NoError(t, err)
	wrong, err := canvasToken()
	require.NoError(t, err)
	_, err = store.exchange(t.Context(), code, wrong)
	require.ErrorIs(t, err, redis.Nil)

	var attempts sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		attempts.Go(func() {
			actual, err := store.exchange(t.Context(), code, verifier)
			if err == nil {
				if actual != identity {
					t.Errorf("unexpected identity: %+v", actual)
				}
			}
			results <- err
		})
	}
	attempts.Wait()
	close(results)
	var successful int
	for err := range results {
		if err == nil {
			successful++
		} else {
			require.ErrorIs(t, err, redis.Nil)
		}
	}
	require.Equal(t, 1, successful)
	code, err = store.issue(t.Context(), "canvas:code:", canvasDigest(verifier), identity, time.Minute)
	require.NoError(t, err)
	server.FastForward(time.Minute)
	_, err = store.exchange(t.Context(), code, verifier)
	require.ErrorIs(t, err, redis.Nil)
}

func TestCanvasCookieIsHostOnlyAndHTTPOnly(t *testing.T) {
	writer := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(writer)
	setCanvasCookie(ctx, "test-token", 600)
	setCanvasCookie(ctx, "", -1)
	cookies := writer.Result().Cookies()
	require.Len(t, cookies, 2)
	for _, cookie := range cookies {
		require.Equal(t, canvasCookieName, cookie.Name)
		require.Empty(t, cookie.Domain)
		require.Equal(t, "/", cookie.Path)
		require.True(t, cookie.Secure)
		require.True(t, cookie.HttpOnly)
		require.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
	}
	require.Equal(t, 600, cookies[0].MaxAge)
	require.Equal(t, -1, cookies[1].MaxAge)
}

type canvasTestUserRepo struct {
	service.UserRepository
	user service.User
}

func (r *canvasTestUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	if id != r.user.ID {
		return nil, service.ErrUserNotFound
	}
	user := r.user
	return &user, nil
}

type canvasTestGroupRepo struct {
	service.GroupRepository
	groups map[int64]*service.Group
}

func (r canvasTestGroupRepo) ListActive(context.Context) ([]service.Group, error) {
	groups := make([]service.Group, 0, len(r.groups))
	for _, group := range r.groups {
		if group.IsActive() {
			groups = append(groups, *group)
		}
	}
	return groups, nil
}

type canvasTestSubscriptionRepo struct {
	service.UserSubscriptionRepository
}

func (canvasTestSubscriptionRepo) ListActiveByUserID(context.Context, int64) ([]service.UserSubscription, error) {
	return nil, nil
}

type canvasTestKeyRepo struct {
	keyBillingRouteAPIKeyRepo
	groupRepo canvasTestGroupRepo
	user      *service.User
	created   map[int64]*service.APIKey
	existing  *service.APIKey
}

func (r *canvasTestKeyRepo) ListByUserID(_ context.Context, userID int64, _ pagination.PaginationParams, filters service.APIKeyListFilters) ([]service.APIKey, *pagination.PaginationResult, error) {
	if entry := r.existing; entry != nil && entry.UserID == userID && filters.GroupID != nil && *filters.GroupID == *entry.GroupID {
		return []service.APIKey{*entry}, nil, nil
	}
	return nil, nil, nil
}

func (r *canvasTestKeyRepo) GetByID(_ context.Context, id int64) (*service.APIKey, error) {
	if entry := r.existing; entry != nil && entry.ID == id {
		return entry, nil
	}
	return nil, service.ErrAPIKeyNotFound
}

func (r *canvasTestKeyRepo) GetByKeyForAuth(ctx context.Context, key string) (*service.APIKey, error) {
	for _, entry := range r.created {
		if entry.Key == key {
			copy := *entry
			return &copy, nil
		}
	}
	return r.keyBillingRouteAPIKeyRepo.GetByKeyForAuth(ctx, key)
}

func (r *canvasTestKeyRepo) Create(ctx context.Context, key *service.APIKey) error {
	group, err := r.groupRepo.GetByID(ctx, *key.GroupID)
	if err != nil {
		return err
	}
	key.Group, key.User = group, r.user
	r.created[group.ID] = key
	return nil
}

type canvasTestSettingsRepo struct {
	mcpRouteSettingsRepo
}

func (r *canvasTestSettingsRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		values[key] = r.values[key]
	}
	return values, nil
}

func (r canvasTestGroupRepo) GetByID(_ context.Context, id int64) (*service.Group, error) {
	group := r.groups[id]
	if group == nil {
		return nil, service.ErrGroupNotFound
	}
	return group, nil
}

func TestCanvasSessionRejectsWrongAccountOriginAndInsufficientBalance(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	const origin = "https://canvas.example.test"
	cfg := &config.Config{}
	cfg.Gateway.MaxBodySize = 1 << 20
	cfg.JWT.AccessTokenExpireMinutes = 10
	cfg.JWT.Secret = "test-secret"
	account := &canvasTestUserRepo{user: service.User{ID: 42, Status: service.StatusActive, Role: service.RoleUser}}
	group := &service.Group{ID: 5, Name: "Images One", Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true}
	second := &service.Group{ID: 6, Name: "Images Two", Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true, IsExclusive: true}
	video := &service.Group{ID: 7, Name: "Seedance", Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true, IsExclusive: true}
	digest := hmac.New(sha256.New, []byte(cfg.JWT.Secret))
	_, _ = digest.Write([]byte("linkapi-canvas-billing:42:5"))
	key := &service.APIKey{UserID: account.user.ID, Key: "canvas_internal_" + hex.EncodeToString(digest.Sum(nil)), Group: group, GroupID: &group.ID, User: &account.user, Status: service.StatusActive}
	groups := canvasTestGroupRepo{groups: map[int64]*service.Group{5: group, 6: second, 7: video}}
	keyRepo := &canvasTestKeyRepo{keyBillingRouteAPIKeyRepo: keyBillingRouteAPIKeyRepo{apiKey: key}, groupRepo: groups, user: &account.user, created: map[int64]*service.APIKey{}}
	keys := service.NewAPIKeyService(keyRepo, account, groups, canvasTestSubscriptionRepo{}, nil, nil, cfg)
	settingsRepo := &canvasTestSettingsRepo{mcpRouteSettingsRepo{values: map[string]string{service.SettingPaymentEnabled: "true"}}}
	settings := service.NewSettingService(settingsRepo, cfg)
	settings.SetDefaultSubscriptionGroupReader(groups)
	config := service.CanvasSettings{Enabled: true, Origin: origin}
	router := gin.New()
	registerCanvasRoutes(router.Group("/api/v1"), &handler.Handlers{OpenAIGateway: &handler.OpenAIGatewayHandler{}},
		middleware.JWTAuthMiddleware(func(c *gin.Context) {
			if c.GetHeader("Authorization") != "Bearer console-token" {
				c.AbortWithStatus(http.StatusUnauthorized)
				return
			}
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: account.user.ID})
			c.Next()
		}), keys, nil, nil, settings, nil, cfg, client, func(_ context.Context, group *service.Group, model string) ([]service.CanvasModel, error) {
			models := []service.CanvasModel{{Kind: "image", Model: "gpt-image-2"}, {Kind: "image", Model: "gpt-image-2.6-flare"}}
			if group.ID == 7 {
				models = []service.CanvasModel{{Kind: "video", Model: service.SeedanceModel}}
			}
			if group.ID == 6 {
				models = append(models, service.CanvasModel{Kind: "text", Model: "gpt-6"})
			}
			if model == "" {
				return models, nil
			}
			for _, available := range models {
				if available.Model == model {
					return []service.CanvasModel{available}, nil
				}
			}
			return nil, nil
		})
	request := func(method, path, origin, body string, cookie *http.Cookie, bearer ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/canvas"+path, strings.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if path == "/authorize" {
			req.Header.Set("Authorization", "Bearer console-token")
		} else if len(bearer) != 0 {
			req.Header.Set("Authorization", "Bearer "+bearer[0])
		}
		writer := httptest.NewRecorder()
		router.ServeHTTP(writer, req)
		return writer
	}
	verifier, err := canvasToken()
	require.NoError(t, err)
	challenge := `{"challenge":"` + canvasDigest(verifier) + `"}`
	require.Contains(t, request(http.MethodPost, "/authorize", "", challenge, nil).Body.String(), "CANVAS_DISABLED")
	_, err = settings.UpdateCanvasSettings(t.Context(), config)
	require.NoError(t, err)
	authorize := request(http.MethodPost, "/authorize", "", challenge, nil)
	require.Equal(t, http.StatusOK, authorize.Code, authorize.Body.String())
	var result struct{ Data struct{ URL string } }
	require.NoError(t, json.Unmarshal(authorize.Body.Bytes(), &result))
	require.True(t, strings.HasPrefix(result.Data.URL, origin+"/#code="))
	code := strings.TrimPrefix(result.Data.URL, origin+"/#code=")
	exchangeBody := `{"code":"` + code + `","verifier":"` + verifier + `"}`
	require.Equal(t, http.StatusForbidden, request(http.MethodPost, "/exchange", "https://foreign.example.test", exchangeBody, nil).Code)
	exchange := request(http.MethodPost, "/exchange", origin, exchangeBody, nil)
	require.Equal(t, http.StatusOK, exchange.Code, exchange.Body.String())
	cookie := exchange.Result().Cookies()[0]
	require.Equal(t, http.StatusUnauthorized, request(http.MethodGet, "/workbench/session", "", "", cookie).Code)
	require.Equal(t, http.StatusUnauthorized, request(http.MethodGet, "/workbench/session", "", "", cookie, "invalid").Code)
	require.Equal(t, http.StatusUnauthorized, request(http.MethodGet, "/session", "", "", nil, "console-token").Code)
	workbench := request(http.MethodGet, "/workbench/session?catalog=2", "", "", nil, "console-token")
	require.Equal(t, http.StatusOK, workbench.Code, workbench.Body.String())
	require.Contains(t, workbench.Body.String(), `"account":"42"`)
	require.Contains(t, workbench.Body.String(), "gpt-image-2")
	require.Empty(t, workbench.Result().Cookies())
	wrongAccount := request(http.MethodPost, "/workbench/accounts/43/groups/5/model-key", "https://portal.example.test", `{}`, nil, "console-token")
	require.Contains(t, wrongAccount.Body.String(), "CANVAS_ACCOUNT_CHANGED")
	modelKey := request(http.MethodPost, "/workbench/accounts/42/groups/5/model-key", "https://portal.example.test", `{"kind":"image","model":"gpt-image-2"}`, nil, "console-token")
	require.Equal(t, http.StatusOK, modelKey.Code, modelKey.Body.String())
	require.Equal(t, http.StatusUnauthorized, request(http.MethodGet, "/balance", "", "", nil).Code)
	account.user.Balance = 12.34
	balance := request(http.MethodGet, "/balance", "", "", cookie)
	require.Equal(t, http.StatusOK, balance.Code)
	require.Contains(t, balance.Body.String(), `"balance":12.34`)
	require.Contains(t, balance.Body.String(), `"recharge_enabled":true`)
	settingsRepo.values[service.SettingBalancePayDisabled] = "true"
	account.user.Balance = 0
	balance = request(http.MethodGet, "/balance", "", "", cookie)
	require.Contains(t, balance.Body.String(), `"balance":0`)
	require.Contains(t, balance.Body.String(), `"recharge_enabled":false`)
	session := request(http.MethodGet, "/session", "", "", cookie)
	require.Equal(t, http.StatusOK, session.Code)
	require.Contains(t, session.Body.String(), "Images One")
	require.Contains(t, session.Body.String(), "gpt-image-2.6-flare")
	require.NotContains(t, session.Body.String(), "Images Two")
	require.NotContains(t, session.Body.String(), "Seedance")
	account.user.AllowedGroups = []int64{6, 7}
	require.Contains(t, request(http.MethodGet, "/workbench/session?catalog=2", "", "", nil, "console-token").Body.String(), `"kind":"text"`)
	session = request(http.MethodGet, "/session", "", "", cookie)
	require.Contains(t, session.Body.String(), "Images Two")
	require.Contains(t, session.Body.String(), "Seedance")
	require.NotContains(t, session.Body.String(), `"kind":"text"`)
	require.Contains(t, request(http.MethodGet, "/session?catalog=2", "", "", cookie).Body.String(), `"kind":"text"`)
	modelKeyPath := "/accounts/42/groups/6/model-key"
	choice := `{"kind":"image","model":"gpt-image-2"}`
	create := `{"kind":"image","model":"gpt-image-2","create":true}`
	require.Contains(t, request(http.MethodPost, modelKeyPath, origin, choice, cookie).Body.String(), `"ready":false`)
	require.Contains(t, request(http.MethodPost, "/accounts/42/groups/6/v1/images/generations", origin, `{"model":"gpt-image-2"}`, cookie).Body.String(), "CANVAS_KEY_REQUIRED")
	require.Empty(t, keyRepo.created)
	require.Equal(t, http.StatusForbidden, request(http.MethodPost, modelKeyPath, "https://foreign.example.test", create, cookie).Code)
	require.Contains(t, request(http.MethodPost, modelKeyPath, origin, create, cookie).Body.String(), `"ready":true`)
	require.Contains(t, request(http.MethodPost, modelKeyPath, origin, choice, cookie).Body.String(), `"ready":true`)
	require.Len(t, keyRepo.created, 1)
	keyRepo.existing = &service.APIKey{ID: 100, UserID: account.user.ID, Key: "ordinary-key-not-in-response", GroupID: &video.ID, Group: video, User: &account.user, Status: service.StatusActive}
	videoKey := request(http.MethodPost, "/accounts/42/groups/7/model-key", origin, `{"kind":"video","model":"seedance-2.5","create":true}`, cookie)
	require.Contains(t, videoKey.Body.String(), `"ready":true`)
	require.NotContains(t, videoKey.Body.String(), keyRepo.existing.Key)
	require.Len(t, keyRepo.created, 1)
	textPath := "/accounts/42/groups/6/v1/chat/completions"
	require.Contains(t, request(http.MethodPost, textPath, origin, `{"model":"gpt-image-2","messages":[]}`, cookie).Body.String(), "GROUP_NOT_ALLOWED")
	require.Contains(t, request(http.MethodPost, textPath, origin, `{"model":"gpt-6","messages":[]}`, cookie).Body.String(), "INSUFFICIENT_BALANCE")
	imagePath := "/groups/5/v1/images/generations"
	require.Equal(t, http.StatusUnauthorized, request(http.MethodPost, "/accounts/43"+imagePath, origin, "{}", cookie).Code)
	imageBody := `{"model":"gpt-image-2","prompt":"fixture"}`
	wrongModel := request(http.MethodPost, "/accounts/42"+imagePath, origin, `{"model":"gpt-image-1","prompt":"fixture"}`, cookie)
	require.Contains(t, wrongModel.Body.String(), "GROUP_NOT_ALLOWED")
	require.Equal(t, http.StatusForbidden, request(http.MethodPost, "/accounts/42/groups/99/v1/images/generations", origin, imageBody, cookie).Code)
	require.Equal(t, http.StatusForbidden, request(http.MethodPost, "/accounts/42/groups/5/v1/videos", origin, `{"model":"seedance-2.5"}`, cookie).Code)
	require.Equal(t, http.StatusNotFound, request(http.MethodGet, "/accounts/42/groups/7/v1/videos/not-seedance", "", "", cookie).Code)
	billing := request(http.MethodPost, "/accounts/42"+imagePath, origin, imageBody, cookie)
	require.Equal(t, http.StatusForbidden, billing.Code, billing.Body.String())
	require.Contains(t, billing.Body.String(), "INSUFFICIENT_BALANCE")
	billing = request(http.MethodPost, "/accounts/42"+imagePath, origin, `{"model":"gpt-image-2.6-flare","prompt":"fixture"}`, cookie)
	require.Contains(t, billing.Body.String(), "INSUFFICIENT_BALANCE")
	_, err = keys.GetByKey(t.Context(), key.Key)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	require.Equal(t, http.StatusNotFound, request(http.MethodPost, "/accounts/42/groups/5/v1/responses", origin, "{}", cookie).Code)
	group.IsExclusive = true
	require.NotContains(t, request(http.MethodGet, "/session", "", "", cookie).Body.String(), "Images One")
	require.Contains(t, request(http.MethodPost, "/accounts/42"+imagePath, origin, imageBody, cookie).Body.String(), "GROUP_NOT_ALLOWED")
	config.Enabled = false
	_, err = settings.UpdateCanvasSettings(t.Context(), config)
	require.NoError(t, err)
	require.Contains(t, request(http.MethodGet, "/session", "", "", cookie).Body.String(), `"channels":[]`)
	require.Contains(t, request(http.MethodPost, "/accounts/42"+imagePath, origin, imageBody, cookie).Body.String(), "CANVAS_DISABLED")
	read := request(http.MethodGet, "/accounts/42/groups/7/v1/videos/"+service.SeedanceTaskPrefix+"missing", "", "", cookie)
	require.Equal(t, http.StatusNotFound, read.Code)
	require.Contains(t, read.Body.String(), "CANVAS_RESOURCE_NOT_FOUND")
	config.Enabled = true
	_, err = settings.UpdateCanvasSettings(t.Context(), config)
	require.NoError(t, err)
	authorize = request(http.MethodPost, "/authorize", "", challenge, nil)
	require.Equal(t, http.StatusOK, authorize.Code)
	require.NoError(t, json.Unmarshal(authorize.Body.Bytes(), &result))
	code = strings.TrimPrefix(result.Data.URL, origin+"/#code=")
	exchangeBody = `{"code":"` + code + `","verifier":"` + verifier + `"}`
	config.Origin = "https://replacement.example.test"
	_, err = settings.UpdateCanvasSettings(t.Context(), config)
	require.NoError(t, err)
	require.Contains(t, request(http.MethodPost, "/exchange", config.Origin, exchangeBody, nil).Body.String(), "CANVAS_ORIGIN")
	require.Contains(t, request(http.MethodGet, "/session", "", "", cookie).Body.String(), `"channels":[]`)
	account.user.TokenVersion++
	require.Equal(t, http.StatusUnauthorized, request(http.MethodGet, "/session", "", "", cookie).Code)
}
