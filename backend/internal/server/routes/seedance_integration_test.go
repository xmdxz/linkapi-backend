//go:build integration

package routes

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Fail after the PostgreSQL transaction commits and before Redis acknowledges it.
type seedanceRestartStore struct {
	service.SeedanceTaskStore
	interrupt atomic.Bool
}

type seedanceTestBilling struct {
	service.SeedanceBillingRepository
	t *testing.T
}

func (b seedanceTestBilling) ApplyWithUsageLog(ctx context.Context, cmd *service.UsageBillingCommand, log *service.UsageLog) (*service.UsageBillingApplyResult, error) {
	result, err := b.SeedanceBillingRepository.ApplyWithUsageLog(ctx, cmd, log)
	if err != nil {
		b.t.Logf("isolated billing error: %v", err)
	}
	return result, err
}

func (s *seedanceRestartStore) Update(ctx context.Context, task *service.SeedanceTask, next time.Time) error {
	if task.Status == "completed" && s.interrupt.Load() {
		return fmt.Errorf("simulated interruption after commit")
	}
	return s.SeedanceTaskStore.Update(ctx, task, next)
}

func TestSeedanceVideoIsolation(t *testing.T) {
	dsn, redisAddr := os.Getenv("SUB2API_SEEDANCE_TEST_POSTGRES"), os.Getenv("SUB2API_SEEDANCE_TEST_REDIS")
	if dsn == "" || redisAddr == "" {
		t.Skip("set SUB2API_SEEDANCE_TEST_POSTGRES and SUB2API_SEEDANCE_TEST_REDIS to isolated databases")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	defer rdb.Close()
	require.NoError(t, rdb.Ping(ctx).Err())

	var submits, downloads, transientQueries atomic.Int64
	var final atomic.Bool
	var upstreamTasks sync.Map
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer seedance-test-upstream" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/videos" {
			var payload struct {
				Prompt      string
				Seconds     int
				Size        string
				EnableAudio bool `json:"enable_audio"`
				Metadata    struct {
					ClientRequestID string `json:"client_request_id"`
				}
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || !payload.EnableAudio {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			n := submits.Add(1)
			upstreamID := fmt.Sprintf("provider_%d", n)
			prompt := payload.Prompt
			if len(prompt) > 32<<20 {
				prompt = "large"
			}
			upstreamTasks.Store(upstreamID, prompt)
			if payload.Prompt == "unknown" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"task_id": upstreamID})
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/v1/videos/")
		id, suffix, _ := strings.Cut(path, "/")
		prompt, exists := upstreamTasks.Load(id)
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if suffix == "content" {
			downloads.Add(1)
			if r.URL.Query().Get("proxy") != "1" || r.Header.Get("X-Media-Protocol") != "openai_video" || r.Header.Get("Range") != "bytes=0-3" ||
				(r.Method == http.MethodHead && r.Header.Get("X-Media-Request-Method") != "HEAD") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Range", "bytes 0-3/8")
			w.Header().Set("Content-Length", "4")
			w.WriteHeader(http.StatusPartialContent)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, "mp4!")
			}
			return
		}
		switch prompt {
		case "fail":
			_, _ = io.WriteString(w, `{"status":"failed","url":"https://private.invalid"}`)
		case "reference":
			if transientQueries.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if !final.Load() {
				_, _ = io.WriteString(w, `{"status":"completed","usage":{"version":1,"state":"provisional","seconds":16,"reference_video_seconds":0}}`)
				return
			}
			_, _ = io.WriteString(w, `{"status":"completed","usage":{"version":1,"state":"final","seconds":16,"reference_video_seconds":2.5},"url":"https://private.invalid"}`)
		default:
			_, _ = io.WriteString(w, `{"status":"completed","usage":{"version":1,"state":"final","seconds":4,"reference_video_seconds":0}}`)
		}
	}))
	defer mock.Close()

	marker := uuid.NewString()
	user := client.User.Create().SetEmail(marker + "@example.test").SetPasswordHash("test").SetBalance(26).SetConcurrency(20).SaveX(ctx)
	group := client.Group.Create().SetName(marker).SetPlatform(service.PlatformOpenAI).SetRateMultiplier(1.25).SaveX(ctx)
	account := client.Account.Create().SetName(marker).SetPlatform(service.PlatformOpenAI).SetType(service.AccountTypeAPIKey).
		SetCredentials(map[string]any{"base_url": mock.URL, "api_key": "seedance-test-upstream"}).
		SetConcurrency(20).SetSchedulable(true).SaveX(ctx)
	client.AccountGroup.Create().SetAccountID(account.ID).SetGroupID(group.ID).SaveX(ctx)
	newKey := func(name string) *ent.APIKey {
		return client.APIKey.Create().SetUserID(user.ID).SetGroupID(group.ID).SetName(name).SetKey("sk-" + uuid.NewString()).SetQuota(26).SaveX(ctx)
	}
	owner, other := newKey("owner"), newKey("other")
	cfg := &config.Config{RunMode: config.RunModeStandard, Seedance: config.SeedanceConfig{
		GroupID: group.ID, AccountID: account.ID, Price480P: "0.32", Price720P: "0.34", Price1080P: "1.40",
	}}
	cfg.Gateway.MaxBodySize = 256 << 20
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	users := repository.NewUserRepository(client, db)
	groups := repository.NewGroupRepository(client, db)
	subs := repository.NewUserSubscriptionRepository(client)
	apiKeys := repository.NewAPIKeyRepository(client, db)
	keyService := service.NewAPIKeyService(apiKeys, users, groups, subs, nil, repository.NewAPIKeyCache(rdb), cfg)
	billingCache := service.NewBillingCacheService(repository.NewBillingCache(rdb), users, subs, apiKeys, nil, nil, cfg, nil)
	defer billingCache.Stop()
	concurrency := service.NewConcurrencyService(repository.NewConcurrencyCache(rdb, 20, 30))
	accounts := repository.NewAccountRepository(client, db, nil)
	gateway := service.NewOpenAIGatewayService(accounts, nil, nil, users, subs, nil, nil, cfg, nil, concurrency,
		nil, nil, billingCache, repository.NewHTTPUpstream(cfg), nil, nil, nil, nil, nil, nil, nil, nil)
	store := &seedanceRestartStore{SeedanceTaskStore: repository.NewSeedanceTaskStore(rdb)}
	store.interrupt.Store(true)
	newRouter := func() (*service.SeedanceService, *gin.Engine) {
		svc := service.NewSeedanceService(cfg, gateway, keyService, store, seedanceTestBilling{repository.NewSeedanceBillingRepository(db), t})
		h := handler.ProvideOpenAIGatewayHandler(gateway, nil, concurrency, billingCache, keyService, nil, nil, nil, nil, nil, cfg, nil, nil, svc)
		r := gin.New()
		// The production registration wraps this handler in the admin auth chain.
		r.POST("/test-admin/:request_id/reconcile", h.ReconcileSeedanceVideo)
		subscriptions := service.NewSubscriptionService(groups, subs, billingCache, client, cfg)
		t.Cleanup(subscriptions.Stop)
		RegisterGatewayRoutes(r, &handler.Handlers{OpenAIGateway: h, Gateway: &handler.GatewayHandler{}, AsyncImage: &handler.AsyncImageHandler{}},
			middleware.NewAPIKeyAuthMiddleware(keyService, subscriptions, cfg), keyService, subscriptions, nil, nil, nil, cfg)
		svc.Start()
		return svc, r
	}
	svc, router := newRouter()
	defer func() { svc.Stop() }()
	call := func(method, path, key, body string, ranged bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		if ranged {
			req.Header.Set("Range", "bytes=0-3")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	taskID := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var view struct{ ID string }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
		require.NotEmpty(t, view.ID)
		return view.ID
	}
	assertCharges := func(keyID int64, balance, quota float64, logs int) {
		t.Helper()
		var count int
		freshUser := client.User.GetX(ctx, user.ID)
		freshKey := client.APIKey.GetX(ctx, keyID)
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE api_key_id=$1", keyID).Scan(&count))
		require.InDelta(t, balance, freshUser.Balance, 1e-9)
		require.InDelta(t, quota, freshKey.QuotaUsed, 1e-9)
		require.Equal(t, logs, count)
	}
	const reference = `{"model":"seedance-2.5","prompt":"reference","seconds":17,"size":"1280x720","reference_videos":[{"video_url":"https://example.test/reference.mp4"}],"metadata":{"client_request_id":"case-reference"}}`
	replays := make(chan *httptest.ResponseRecorder, 4)
	var submitters sync.WaitGroup
	for range cap(replays) {
		submitters.Go(func() { replays <- call(http.MethodPost, "/v1/videos", owner.Key, reference, false) })
	}
	submitters.Wait()
	close(replays)
	id := taskID(<-replays)
	for replay := range replays {
		require.Equal(t, id, taskID(replay))
	}
	path := "/v1/videos/" + id
	require.Equal(t, id, taskID(call(http.MethodPost, "/v1/videos", owner.Key, reference, false)))
	require.Equal(t, int64(1), submits.Load())
	require.Equal(t, http.StatusConflict, call(http.MethodPost, "/v1/videos", owner.Key, strings.Replace(reference, "17", "18", 1), false).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, path, other.Key, "", false).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodHead, path+"/content", other.Key, "", true).Code)
	require.Equal(t, int64(0), downloads.Load())
	require.Equal(t, http.StatusPaymentRequired, call(http.MethodPost, "/v1/videos", other.Key,
		`{"model":"seedance-2.5","prompt":"plain","seconds":4,"size":"854x480"}`, false).Code)
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, path, owner.Key, "", false).Body.String(), `"progress":99`)
	}, 18*time.Second, 100*time.Millisecond)
	assertCharges(owner.ID, 26, 0, 0)
	svc.Stop()
	final.Store(true)
	cfg.Seedance.Price720P = "0.99"
	svc, router = newRouter()
	require.Eventually(t, func() bool {
		record, err := store.Get(ctx, id)
		fresh, dbErr := client.APIKey.Get(ctx, owner.ID)
		return err == nil && dbErr == nil && record.Status == "settling" && fresh.QuotaUsed == 7.8625
	}, 15*time.Second, 100*time.Millisecond)
	assertCharges(owner.ID, 18.1375, 7.8625, 1)
	svc.Stop()
	store.interrupt.Store(false)
	svc, router = newRouter()
	require.Eventually(t, func() bool {
		body := call(http.MethodGet, path, owner.Key, "", false).Body.String()
		return strings.Contains(body, `"status":"completed"`) && strings.Contains(body, `"reference_video_seconds":2.5`)
	}, 8*time.Second, 100*time.Millisecond)
	require.NotContains(t, call(http.MethodGet, path, owner.Key, "", false).Body.String(), "private.invalid")
	var cost string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT account_stats_cost::text FROM usage_logs WHERE request_id=$1", id).Scan(&cost))
	require.True(t, strings.HasPrefix(cost, "10.175"), cost)
	for range 5 {
		require.Equal(t, http.StatusOK, call(http.MethodGet, path, owner.Key, "", false).Code)
	}
	assertCharges(owner.ID, 18.1375, 7.8625, 1)
	w := call(http.MethodGet, path+"/content", owner.Key, "", true)
	require.Equal(t, http.StatusPartialContent, w.Code, w.Body.String())
	require.Equal(t, "bytes 0-3/8", w.Header().Get("Content-Range"))
	require.Equal(t, "mp4!", w.Body.String())
	w = call(http.MethodHead, path+"/content", owner.Key, "", true)
	require.Equal(t, http.StatusPartialContent, w.Code)
	require.Empty(t, w.Body.String())
	client.APIKey.UpdateOneID(owner.ID).SetStatus(service.StatusAPIKeyQuotaExhausted).ExecX(ctx)
	keyService.InvalidateAuthCacheByKey(ctx, owner.Key)
	require.Equal(t, http.StatusOK, call(http.MethodGet, path, owner.Key, "", false).Code)
	require.Equal(t, http.StatusPartialContent, call(http.MethodGet, path+"/content", owner.Key, "", true).Code)
	client.APIKey.UpdateOneID(owner.ID).SetStatus(service.StatusActive).ExecX(ctx)
	keyService.InvalidateAuthCacheByKey(ctx, owner.Key)

	plain := `{"model":"seedance-2.5","prompt":"plain","seconds":4,"size":"854x480","metadata":{"client_request_id":"case-plain"}}`
	failed := strings.ReplaceAll(strings.ReplaceAll(plain, "plain", "fail"), "case-fail", "case-failed")
	failedID := taskID(call(http.MethodPost, "/v1/videos", owner.Key, failed, false))
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, "/v1/videos/"+failedID, owner.Key, "", false).Body.String(), `"status":"failed"`)
	}, 12*time.Second, 100*time.Millisecond)
	assertCharges(owner.ID, 18.1375, 7.8625, 1)
	plainID := taskID(call(http.MethodPost, "/v1/videos", owner.Key, plain, false))
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, "/v1/videos/"+plainID, owner.Key, "", false).Body.String(), `"status":"completed"`)
	}, 12*time.Second, 100*time.Millisecond)
	assertCharges(owner.ID, 16.5375, 9.4625, 2)
	unknown := strings.ReplaceAll(plain, "plain", "unknown")
	unknownID := taskID(call(http.MethodPost, "/v1/videos", owner.Key, unknown, false))
	require.Equal(t, unknownID, taskID(call(http.MethodPost, "/v1/videos", owner.Key, unknown, false)))
	require.Contains(t, call(http.MethodGet, "/v1/videos/"+unknownID, owner.Key, "", false).Body.String(), `"status":"submission_unknown"`)
	require.Equal(t, int64(4), submits.Load())
	w = call(http.MethodPost, "/test-admin/"+unknownID+"/reconcile", "", `{"upstream_id":"provider_1"}`, false)
	require.Equal(t, http.StatusConflict, w.Code)
	w = call(http.MethodPost, "/test-admin/"+unknownID+"/reconcile", "", `{"upstream_id":"provider_4"}`, false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, "/v1/videos/"+unknownID, owner.Key, "", false).Body.String(), `"status":"completed"`)
	}, 8*time.Second, 100*time.Millisecond)
	require.Equal(t, int64(4), submits.Load())
	assertCharges(owner.ID, 14.9375, 11.0625, 3)

	large := strings.Replace(plain, `"plain"`, `"`+strings.Repeat("x", (32<<20)+1)+`"`, 1)
	large = strings.Replace(large, "case-plain", "case-large", 1)
	w = call(http.MethodPost, "/v1/videos", owner.Key,
		strings.TrimSuffix(plain, "}")+strings.Repeat(" ", 64<<20)+"}", false)
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code, w.Body.String())
	largeID := taskID(call(http.MethodPost, "/v1/videos", owner.Key, large, false))
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, "/v1/videos/"+largeID, owner.Key, "", false).Body.String(), `"status":"completed"`)
	}, 12*time.Second, 100*time.Millisecond)
	assertCharges(owner.ID, 13.3375, 12.6625, 4)

	// Only one of two distinct tasks fits when both share the user's balance.
	distinct := make(chan int, 2)
	for i := range 2 {
		submitters.Go(func() {
			body := strings.Replace(plain, "case-plain", fmt.Sprintf("distinct-%d", i), 1)
			distinct <- call(http.MethodPost, "/v1/videos", other.Key, body, false).Code
		})
	}
	submitters.Wait()
	require.ElementsMatch(t, []int{http.StatusOK, http.StatusPaymentRequired}, []int{<-distinct, <-distinct})
	require.Eventually(t, func() bool {
		fresh, err := client.APIKey.Get(ctx, other.ID)
		return err == nil && fresh.QuotaUsed == 1.6
	}, 12*time.Second, 100*time.Millisecond)

	svc.Stop()
	subGroup := client.Group.Create().SetName(marker + "-sub").SetPlatform(service.PlatformOpenAI).
		SetSubscriptionType(service.SubscriptionTypeSubscription).SetRateMultiplier(1).SaveX(ctx)
	client.AccountGroup.Create().SetAccountID(account.ID).SetGroupID(subGroup.ID).SaveX(ctx)
	sub := &service.UserSubscription{UserID: user.ID, GroupID: subGroup.ID, Status: service.SubscriptionStatusActive,
		StartsAt: time.Now().Add(-time.Hour), ExpiresAt: time.Now().Add(48 * time.Hour)}
	require.NoError(t, subs.Create(ctx, sub))
	subKey := client.APIKey.Create().SetUserID(user.ID).SetGroupID(subGroup.ID).SetName("subscriber").
		SetKey("sk-" + uuid.NewString()).SetQuota(26).SaveX(ctx)
	cfg.Seedance.GroupID = subGroup.ID
	svc, router = newRouter()
	subID := taskID(call(http.MethodPost, "/v1/videos", subKey.Key, plain, false))
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, "/v1/videos/"+subID, subKey.Key, "", false).Body.String(), `"status":"completed"`)
	}, 12*time.Second, 100*time.Millisecond)
	freshSub, err := subs.GetByID(ctx, sub.ID)
	require.NoError(t, err)
	require.InDelta(t, 1.28, freshSub.DailyUsageUSD, 1e-9)
	assertCharges(subKey.ID, 11.7375, 1.28, 1)
}
