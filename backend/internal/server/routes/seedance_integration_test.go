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
	"net/url"
	"os"
	"strconv"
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
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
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
	redisDB := 0
	if value := os.Getenv("SUB2API_SEEDANCE_TEST_REDIS_DB"); value != "" {
		var err error
		redisDB, err = strconv.Atoi(value)
		require.NoError(t, err)
		require.GreaterOrEqual(t, redisDB, 0)
	}
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr, DB: redisDB})
	defer rdb.Close()
	require.NoError(t, rdb.Ping(ctx).Err())

	var submits, downloads, transientQueries atomic.Int64
	var final, happyWanFinal atomic.Bool
	var upstreamTasks sync.Map
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer seedance-test-upstream" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/videos" {
			var payload struct {
				Model       string
				Prompt      string
				Seconds     int
				Size        string
				EnableAudio bool            `json:"enable_audio"`
				Estimate    json.RawMessage `json:"reference_video_seconds"`
				Metadata    struct {
					ClientRequestID string `json:"client_request_id"`
				}
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || !payload.EnableAudio || len(payload.Estimate) != 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if payload.Prompt == "ark" && payload.Model != "seedance-2.0-fast-seconds" {
				t.Errorf("unexpected Ark upstream model: %q", payload.Model)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if payload.Prompt == "standard" && (payload.Model != "seedance-2.0-seconds" || payload.Size != "1280x720") {
				t.Errorf("unexpected standard upstream model or size: %q, %q", payload.Model, payload.Size)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if payload.Prompt == "happywan" && (payload.Model != service.HappyWanModel || payload.Seconds != 45 || payload.Size != "1920x1080") {
				t.Errorf("unexpected HappyWan payload: model=%q seconds=%d size=%q", payload.Model, payload.Seconds, payload.Size)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if payload.Prompt == "happywan-per-video" && (payload.Model != service.HappyWanPerVideoModel || payload.Seconds != 27 || payload.Size != "1920x1080") {
				t.Errorf("unexpected per-video HappyWan payload: model=%q seconds=%d size=%q", payload.Model, payload.Seconds, payload.Size)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			n := submits.Add(1)
			upstreamID := fmt.Sprintf("provider_%d", n)
			upstreamTasks.Store(upstreamID, payload.Prompt)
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
		case "happywan":
			if !happyWanFinal.Load() {
				_, _ = io.WriteString(w, `{"status":"completed","usage":{"version":1,"state":"provisional","seconds":45,"reference_video_seconds":0}}`)
				return
			}
			_, _ = io.WriteString(w, `{"status":"completed","usage":{"version":1,"state":"final","seconds":45,"reference_video_seconds":44.75}}`)
		case "happywan-per-video":
			_, _ = io.WriteString(w, `{"status":"completed","usage":{"version":1,"state":"final","seconds":27,"reference_video_seconds":2.5}}`)
		case "standard":
			_, _ = io.WriteString(w, `{"status":"completed","usage":{"version":1,"state":"final","seconds":4,"reference_video_seconds":2.5}}`)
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
	group := client.Group.Create().SetName(marker).SetPlatform(service.PlatformOpenAI).SetRateMultiplier(1.25).
		SetAllowImageGeneration(true).SaveX(ctx)
	account := client.Account.Create().SetName(marker).SetPlatform(service.PlatformOpenAI).SetType(service.AccountTypeAPIKey).
		SetCredentials(map[string]any{"base_url": mock.URL, "api_key": "seedance-test-upstream",
			"openai_capabilities": []string{"seedance_newapi"},
			"model_mapping": map[string]any{
				"seedance-2.5": "seedance-2.5", "managed-ark-model": "seedance-2.0-fast-seconds", "seedance-2.0": "seedance-2.0-seconds",
			}}).
		SetConcurrency(20).SetSchedulable(true).SaveX(ctx)
	client.AccountGroup.Create().SetAccountID(account.ID).SetGroupID(group.ID).SaveX(ctx)
	newKey := func(name string) *ent.APIKey {
		return client.APIKey.Create().SetUserID(user.ID).SetGroupID(group.ID).SetName(name).SetKey("sk-" + uuid.NewString()).SetQuota(26).SaveX(ctx)
	}
	owner, other := newKey("owner"), newKey("other")
	cfg := &config.Config{RunMode: config.RunModeStandard, JWT: config.JWTConfig{Secret: "test-seedance-download-signing-secret"}}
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
	channels := service.NewChannelService(repository.NewChannelRepository(db), groups, nil, nil, nil)
	price480, price720, price1080, arkPrice := 0.32, 0.34, 1.40, 0.30
	modelPrices := []service.ChannelModelPricing{
		{Platform: service.PlatformOpenAI, Models: []string{"seedance-2.5"}, BillingMode: service.BillingModeVideo, Intervals: []service.PricingInterval{
			{TierLabel: "480p", PerRequestPrice: &price480}, {TierLabel: "720p", PerRequestPrice: &price720}, {TierLabel: "1080p", PerRequestPrice: &price1080},
		}},
		{Platform: service.PlatformOpenAI, Models: []string{"seedance-2.0-fast-seconds"}, BillingMode: service.BillingModeVideo, Intervals: []service.PricingInterval{
			{TierLabel: "480p", PerRequestPrice: &arkPrice},
		}},
		{Platform: service.PlatformOpenAI, Models: []string{"seedance-2.0-seconds"}, BillingMode: service.BillingModeVideo, Intervals: []service.PricingInterval{
			{TierLabel: "720p", PerRequestPrice: &price720},
		}},
	}
	cost720 := 0.50
	statsRules := []service.AccountStatsPricingRule{{Name: "supplier", AccountIDs: []int64{account.ID}, Pricing: []service.ChannelModelPricing{
		{Platform: service.PlatformOpenAI, Models: []string{"seedance-2.5"}, BillingMode: service.BillingModeVideo, Intervals: []service.PricingInterval{
			{TierLabel: "720p", PerRequestPrice: &cost720},
		}, PerRequestPrice: &price480},
	}}}
	channel, err := channels.Create(ctx, &service.CreateChannelInput{Name: marker, GroupIDs: []int64{group.ID},
		BillingModelSource: service.BillingModelSourceUpstream, ModelPricing: modelPrices, AccountStatsPricingRules: statsRules})
	require.NoError(t, err)
	gateway := service.NewOpenAIGatewayService(accounts, nil, nil, users, subs, nil, nil, cfg, nil, concurrency,
		nil, nil, billingCache, repository.NewHTTPUpstream(cfg), nil, nil, nil, nil, channels, nil, nil, nil)
	store := &seedanceRestartStore{SeedanceTaskStore: repository.NewSeedanceTaskStore(rdb)}
	store.interrupt.Store(true)
	newRouter := func() (*service.SeedanceService, *gin.Engine) {
		svc := service.NewSeedanceService(gateway, keyService, store, seedanceTestBilling{repository.NewSeedanceBillingRepository(db), t})
		h := handler.ProvideOpenAIGatewayHandler(gateway, nil, concurrency, billingCache, keyService, nil, nil, nil, nil, nil, cfg, nil, nil, svc)
		r := gin.New()
		usageService := service.NewUsageService(repository.NewUsageLogRepository(client, db), nil, nil, nil)
		usage := handler.NewUsageHandler(usageService, keyService, nil, nil, channels, svc)
		r.GET("/test-usage/:id/:owner/video-download", func(c *gin.Context) {
			userID := user.ID
			if c.Param("owner") != "owner" {
				userID++
			}
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID})
			usage.GetVideoDownload(c)
		})
		r.GET("/test-usage/:id/video-cost-details", func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID})
			usage.GetVideoCostDetails(c)
		})
		// The production registration wraps this handler in the admin auth chain.
		r.POST("/test-admin/:request_id/reconcile", h.ReconcileSeedanceVideo)
		adminUsage := admin.NewUsageHandler(usageService, keyService, nil, nil, svc)
		r.GET("/test-admin/usage/:id/video-download", adminUsage.GetVideoDownload)
		r.GET("/test-admin/usage/:id/video-cost-details", adminUsage.GetVideoCostDetails)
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
		req.RemoteAddr = "203.0.113.21:4321"
		if method == http.MethodPost {
			req.RemoteAddr = "203.0.113.20:4321"
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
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
	const reference = `{"model":"seedance-2.5","prompt":"reference","seconds":17,"size":"1280x720","reference_video_seconds":2,"reference_videos":[{"video_url":"https://example.test/reference.mp4"}],"metadata":{"client_request_id":"case-reference"}}`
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
	reserved, err := store.Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, int64(807500000), reserved.ReservedUnits)
	require.Equal(t, id, taskID(call(http.MethodPost, "/v1/videos", owner.Key, reference, false)))
	require.Equal(t, int64(1), submits.Load())
	require.Equal(t, http.StatusConflict, call(http.MethodPost, "/v1/videos", owner.Key, strings.Replace(reference, "17", "18", 1), false).Code)
	require.Equal(t, http.StatusConflict, call(http.MethodPost, "/v1/videos", owner.Key, strings.Replace(reference, `"reference_video_seconds":2`, `"reference_video_seconds":3`, 1), false).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, path, other.Key, "", false).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodHead, path+"/content", other.Key, "", true).Code)
	require.Equal(t, int64(0), downloads.Load())
	require.Equal(t, http.StatusPaymentRequired, call(http.MethodPost, "/v1/videos", other.Key,
		`{"model":"seedance-2.5","prompt":"plain","seconds":30,"size":"1920x1080"}`, false).Code)
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, path, owner.Key, "", false).Body.String(), `"progress":99`)
	}, 18*time.Second, 100*time.Millisecond)
	assertCharges(owner.ID, 26, 0, 0)
	svc.Stop()
	final.Store(true)
	updatedPrice720 := 0.99
	modelPrices[0].Intervals[1].PerRequestPrice = &updatedPrice720
	updatedCost720 := 0.90
	statsRules[0].Pricing[0].Intervals[0].PerRequestPrice = &updatedCost720
	_, err = channels.Update(ctx, channel.ID, &service.UpdateChannelInput{ModelPricing: &modelPrices, AccountStatsPricingRules: &statsRules})
	require.NoError(t, err)
	svc, router = newRouter()
	require.Eventually(t, func() bool {
		record, err := store.Get(ctx, id)
		fresh, dbErr := client.APIKey.Get(ctx, owner.ID)
		return err == nil && dbErr == nil && record.Status == "settling" && fresh.QuotaUsed == 7.8625
	}, 15*time.Second, 100*time.Millisecond)
	assertCharges(owner.ID, 18.1375, 7.8625, 1)
	var supplierCost float64
	var usageIP string
	var durationMs int
	var firstTokenMs sql.NullInt64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT account_stats_cost, ip_address, duration_ms, first_token_ms FROM usage_logs WHERE request_id=$1", id).Scan(&supplierCost, &usageIP, &durationMs, &firstTokenMs))
	require.InDelta(t, 9.25, supplierCost, 1e-9)
	require.Equal(t, "203.0.113.20", usageIP)
	require.Positive(t, durationMs)
	require.False(t, firstTokenMs.Valid)
	svc.Stop()
	store.interrupt.Store(false)
	svc, router = newRouter()
	require.Eventually(t, func() bool {
		body := call(http.MethodGet, path, owner.Key, "", false).Body.String()
		return strings.Contains(body, `"status":"completed"`) && strings.Contains(body, `"reference_video_seconds":2.5`)
	}, 8*time.Second, 100*time.Millisecond)
	require.NotContains(t, call(http.MethodGet, path, owner.Key, "", false).Body.String(), "private.invalid")
	require.NoError(t, db.QueryRowContext(ctx, "SELECT account_stats_cost FROM usage_logs WHERE request_id=$1", id).Scan(&supplierCost))
	require.InDelta(t, 9.25, supplierCost, 1e-9)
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
	require.Equal(t, http.StatusPaymentRequired, call(http.MethodPost, "/v1/videos", owner.Key,
		`{"model":"seedance-2.5","prompt":"plain","seconds":30,"size":"1920x1080"}`, false).Code)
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

	large := strings.TrimSuffix(strings.Replace(plain, "case-plain", "case-large", 1), "}") +
		`,"reference_images":["data:image/png;base64,` + strings.Repeat("YWFh", (32<<20)/4+1) + `"]}`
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
			body := strings.Replace(strings.Replace(plain, `"seconds":4`, `"seconds":30`, 1), "case-plain", fmt.Sprintf("distinct-%d", i), 1)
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
		SetSubscriptionType(service.SubscriptionTypeSubscription).SetRateMultiplier(1).
		SetAllowImageGeneration(true).SaveX(ctx)
	_, err = channels.Update(ctx, channel.ID, &service.UpdateChannelInput{GroupIDs: &[]int64{group.ID, subGroup.ID}})
	require.NoError(t, err)
	client.AccountGroup.Create().SetAccountID(account.ID).SetGroupID(subGroup.ID).SaveX(ctx)
	sub := &service.UserSubscription{UserID: user.ID, GroupID: subGroup.ID, Status: service.SubscriptionStatusActive,
		StartsAt: time.Now().Add(-time.Hour), ExpiresAt: time.Now().Add(48 * time.Hour)}
	require.NoError(t, subs.Create(ctx, sub))
	subKey := client.APIKey.Create().SetUserID(user.ID).SetGroupID(subGroup.ID).SetName("subscriber").
		SetKey("sk-" + uuid.NewString()).SetQuota(26).SaveX(ctx)
	svc, router = newRouter()
	subID := taskID(call(http.MethodPost, "/v1/videos", subKey.Key, plain, false))
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, "/v1/videos/"+subID, subKey.Key, "", false).Body.String(), `"status":"completed"`)
	}, 12*time.Second, 100*time.Millisecond)
	freshSub, err := subs.GetByID(ctx, sub.ID)
	require.NoError(t, err)
	require.InDelta(t, 1.28, freshSub.DailyUsageUSD, 1e-9)
	assertCharges(subKey.ID, 11.7375, 1.28, 1)

	const arkBase = "/api/v3/contents/generations/tasks"
	const arkBody = `{"model":"managed-ark-model","duration":4,"resolution":"480p","ratio":"16:9",
		"content":[{"type":"text","text":"ark"}],"metadata":{"client_request_id":"case-ark"}}`
	before := submits.Load()
	w = call(http.MethodPost, arkBase, owner.Key, strings.Replace(arkBody, `"duration":4`, `"duration":16`, 1), false)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, before, submits.Load())
	arkID := taskID(call(http.MethodPost, arkBase, owner.Key, arkBody, false))
	arkPath := arkBase + "/" + arkID
	require.Equal(t, arkID, taskID(call(http.MethodPost, arkBase, owner.Key, arkBody, false)))
	require.Equal(t, before+1, submits.Load())
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, arkPath, other.Key, "", false).Code)
	require.Equal(t, http.StatusMethodNotAllowed, call(http.MethodDelete, arkPath, owner.Key, "", false).Code)
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, arkPath, owner.Key, "", false).Body.String(), `"status":"succeeded"`)
	}, 12*time.Second, 100*time.Millisecond)
	client.APIKey.UpdateOneID(owner.ID).SetStatus(service.StatusAPIKeyQuotaExhausted).ExecX(ctx)
	keyService.InvalidateAuthCacheByKey(ctx, owner.Key)
	w = call(http.MethodGet, arkPath, owner.Key, "", false)
	require.Equal(t, http.StatusOK, w.Code)
	var arkView struct {
		Model   string
		Content struct {
			VideoURL string `json:"video_url"`
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &arkView))
	require.Equal(t, "managed-ark-model", arkView.Model)
	downloadURL, err := url.Parse(arkView.Content.VideoURL)
	require.NoError(t, err)
	require.Equal(t, "https", downloadURL.Scheme)
	require.Equal(t, "example.com", downloadURL.Host)
	require.Equal(t, service.SeedanceArkDownloadPath+arkID, downloadURL.Path)
	require.NotEmpty(t, downloadURL.Query().Get("token"))
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, downloadURL.Path, "", "", true).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, downloadURL.RequestURI()+"x", "", "", true).Code)
	require.Equal(t, http.StatusPartialContent, call(http.MethodGet, downloadURL.RequestURI(), "", "", true).Code)
	require.Equal(t, http.StatusPartialContent, call(http.MethodHead, downloadURL.RequestURI(), "", "", true).Code)
	protectedPath := "/v1/videos/" + arkID + "/content"
	require.Equal(t, http.StatusUnauthorized, call(http.MethodGet, protectedPath, "", "", true).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, protectedPath, other.Key, "", true).Code)
	require.Equal(t, http.StatusPartialContent, call(http.MethodGet, protectedPath, owner.Key, "", true).Code)
	var arkCount int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE request_id=$1 AND inbound_endpoint=$2 AND upstream_model=$3 AND ip_address=$4", arkID, arkBase, "seedance-2.0-fast-seconds", "203.0.113.20").Scan(&arkCount))
	require.Equal(t, 1, arkCount)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT account_stats_cost FROM usage_logs WHERE request_id=$1", arkID).Scan(&supplierCost))
	require.InDelta(t, 0.24, supplierCost, 1e-9)
	var usageID int64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT id FROM usage_logs WHERE request_id=$1", arkID).Scan(&usageID))
	usagePath := fmt.Sprintf("/test-usage/%d", usageID)
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, usagePath+"/other/video-download", "", "", false).Code)
	w = call(http.MethodGet, usagePath+"/owner/video-download", "", "", false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var usageDownload struct {
		Data struct {
			Path string `json:"download_path"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &usageDownload))
	require.Equal(t, http.StatusPartialContent, call(http.MethodGet, usageDownload.Data.Path, "", "", true).Code)
	w = call(http.MethodGet, fmt.Sprintf("/test-admin/usage/%d/video-download", usageID), "", "", false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &usageDownload))
	require.Equal(t, http.StatusPartialContent, call(http.MethodGet, usageDownload.Data.Path, "", "", true).Code)
	for _, base := range []string{"/test-usage", "/test-admin/usage"} {
		result := call(http.MethodGet, fmt.Sprintf("%s/%d/video-cost-details", base, usageID), "", "", false)
		require.Equal(t, http.StatusOK, result.Code, result.Body.String())
		require.Contains(t, result.Body.String(), `"billable_seconds":"4"`)
		require.Contains(t, result.Body.String(), `"reference_video_seconds":"0"`)
	}

	const standardBody = `{"model":"seedance-2.0","prompt":"standard","size":"1280x720","seconds":4,
		"reference_videos":[{"url":"https://example.test/reference.mp4"}],"metadata":{"client_request_id":"case-standard"}}`
	client.APIKey.UpdateOneID(owner.ID).SetStatus(service.StatusActive).ExecX(ctx)
	keyService.InvalidateAuthCacheByKey(ctx, owner.Key)
	before = submits.Load()
	w = call(http.MethodPost, "/v1/videos", owner.Key, strings.Replace(standardBody, "1280x720", "1920x1080", 1), false)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, before, submits.Load())
	standardID := taskID(call(http.MethodPost, "/v1/videos", owner.Key, standardBody, false))
	standardPath := "/v1/videos/" + standardID
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, standardPath, owner.Key, "", false).Body.String(), `"status":"completed"`)
	}, 12*time.Second, 100*time.Millisecond)
	var actualCost float64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT account_stats_cost, actual_cost FROM usage_logs WHERE request_id=$1", standardID).Scan(&supplierCost, &actualCost))
	require.InDelta(t, 1.69, supplierCost, 1e-9)
	require.InDelta(t, 2.7625, actualCost, 1e-9)

	// HappyWan runs in a separate group, with its own account and price card.
	happyWanGroup := client.Group.Create().SetName("HappyWan-" + marker).SetPlatform(service.PlatformOpenAI).
		SetAllowImageGeneration(true).SetRateMultiplier(1).
		SetModelAllowlist(service.DomainGroupModelAllowlist(service.GroupModelAllowlist{
			Enabled: true, Models: []string{service.HappyWanModel, service.HappyWanPerVideoModel},
		})).SaveX(ctx)
	happyWanAccount := client.Account.Create().SetName("HappyWan-" + marker).SetPlatform(service.PlatformOpenAI).SetType(service.AccountTypeAPIKey).
		SetCredentials(map[string]any{"base_url": mock.URL, "api_key": "seedance-test-upstream",
			"openai_capabilities": []string{"seedance_newapi"}, "model_mapping": map[string]any{service.HappyWanModel: service.HappyWanModel, service.HappyWanPerVideoModel: service.HappyWanPerVideoModel}}).
		SetConcurrency(20).SetSchedulable(true).SaveX(ctx)
	client.AccountGroup.Create().SetAccountID(happyWanAccount.ID).SetGroupID(happyWanGroup.ID).SaveX(ctx)
	happyWanUser := client.User.Create().SetEmail("happywan-" + marker + "@example.test").SetPasswordHash("test").SetBalance(150).SetConcurrency(20).SaveX(ctx)
	happyWanKey := client.APIKey.Create().SetUserID(happyWanUser.ID).SetGroupID(happyWanGroup.ID).SetName("HappyWan owner").SetKey("sk-" + uuid.NewString()).SetQuota(150).SaveX(ctx)
	otherHappyWanKey := client.APIKey.Create().SetUserID(happyWanUser.ID).SetGroupID(happyWanGroup.ID).SetName("another key").SetKey("sk-" + uuid.NewString()).SaveX(ctx)
	happyWanSale, happyWanCost := 0.41, 0.30 // synthetic fixture; not a deployment price
	happyWanPrices := []service.ChannelModelPricing{{
		Platform: service.PlatformOpenAI, Models: []string{service.HappyWanModel}, BillingMode: service.BillingModeVideo,
		Intervals: []service.PricingInterval{{TierLabel: "1080p", PerRequestPrice: &happyWanSale}},
	}}
	happyWanChannel, err := channels.Create(ctx, &service.CreateChannelInput{Name: "HappyWan-" + marker,
		GroupIDs: []int64{happyWanGroup.ID}, BillingModelSource: service.BillingModelSourceUpstream,
		ModelPricing: happyWanPrices, ApplyPricingToAccountStats: true})
	require.NoError(t, err)
	const happyWanBody = `{"model":"happywan-seconds","prompt":"happywan","size":"1920x1080","seconds":45,"reference_video_seconds":45.2,
		"reference_videos":["https://example.test/reference.mp4"],"metadata":{"client_request_id":"case-happywan"}}`
	before = submits.Load()
	w = call(http.MethodPost, "/v1/videos", owner.Key, happyWanBody, false)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = call(http.MethodPost, arkBase, happyWanKey.Key, `{"model":"happywan-seconds","content":[{"type":"text","text":"happywan"}]}`, false)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = call(http.MethodPost, "/v1/videos", happyWanKey.Key, happyWanBody, false)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "account costs")
	require.Equal(t, before, submits.Load())

	happyWanRules := []service.AccountStatsPricingRule{{Name: "HappyWan supplier", AccountIDs: []int64{happyWanAccount.ID}, Pricing: []service.ChannelModelPricing{{
		Platform: service.PlatformOpenAI, Models: []string{service.HappyWanModel}, BillingMode: service.BillingModeVideo,
		Intervals: []service.PricingInterval{{TierLabel: "1080p", PerRequestPrice: &happyWanCost}},
	}}}}
	_, err = channels.Update(ctx, happyWanChannel.ID, &service.UpdateChannelInput{AccountStatsPricingRules: &happyWanRules})
	require.NoError(t, err)
	w = call(http.MethodPost, "/v1/videos", happyWanKey.Key, happyWanBody, false)
	happyWanID := taskID(w)
	require.Contains(t, w.Body.String(), `"model":"happywan-seconds"`)
	require.Equal(t, happyWanID, taskID(call(http.MethodPost, "/v1/videos", happyWanKey.Key, happyWanBody, false)))
	require.Equal(t, before+1, submits.Load())
	happyWanPath := "/v1/videos/" + happyWanID
	storedHappyWan, err := store.Get(ctx, happyWanID)
	require.NoError(t, err)
	require.EqualValues(t, 3698200000, storedHappyWan.ReservedUnits) // (45 + 45.2) × .41
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, happyWanPath, happyWanKey.Key, "", false).Body.String(), `"progress":99`)
	}, 12*time.Second, 100*time.Millisecond)
	var happyWanCount int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE request_id=$1", happyWanID).Scan(&happyWanCount))
	require.Zero(t, happyWanCount)
	require.Equal(t, float64(150), client.User.GetX(ctx, happyWanUser.ID).Balance)
	require.Equal(t, http.StatusConflict, call(http.MethodGet, happyWanPath+"/content", happyWanKey.Key, "", true).Code)

	happyWanFinal.Store(true)
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, happyWanPath, happyWanKey.Key, "", false).Body.String(), `"status":"completed"`)
	}, 12*time.Second, 100*time.Millisecond)
	w = call(http.MethodGet, happyWanPath, happyWanKey.Key, "", false)
	require.Contains(t, w.Body.String(), `"reference_video_seconds":44.75`)
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, happyWanPath, otherHappyWanKey.Key, "", false).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodHead, happyWanPath+"/content", otherHappyWanKey.Key, "", true).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodGet, arkBase+"/"+happyWanID, happyWanKey.Key, "", false).Code)
	w = call(http.MethodGet, happyWanPath+"/content", happyWanKey.Key, "", true)
	require.Equal(t, http.StatusPartialContent, w.Code, w.Body.String())
	require.Equal(t, "mp4!", w.Body.String())
	require.Equal(t, http.StatusPartialContent, call(http.MethodHead, happyWanPath+"/content", happyWanKey.Key, "", true).Code)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*), max(account_stats_cost), max(actual_cost) FROM usage_logs WHERE request_id=$1", happyWanID).
		Scan(&happyWanCount, &supplierCost, &actualCost))
	require.Equal(t, 1, happyWanCount)
	require.InDelta(t, 26.925, supplierCost, 1e-9) // (45 + 44.75) × .30
	require.InDelta(t, 36.7975, actualCost, 1e-9)  // (45 + 44.75) × .41
	require.InDelta(t, 150-36.7975, client.User.GetX(ctx, happyWanUser.ID).Balance, 1e-9)

	// Fixed base plus only reference video seconds; 27 generated seconds do not multiply the base.
	const perVideoBody = `{"model":"happywan","prompt":"happywan-per-video","size":"1920x1080","seconds":27,"reference_video_seconds":3.25,
		"reference_videos":["https://example.test/reference.mp4"],"metadata":{"client_request_id":"case-happywan-per-video"}}`
	before = submits.Load()
	require.Equal(t, http.StatusServiceUnavailable, call(http.MethodPost, "/v1/videos", happyWanKey.Key, perVideoBody, false).Code)
	perVideoSale, perVideoCost, refSale, refCost := 9.0, 5.0, 0.40, 0.20 // synthetic fixture
	denominated := func(base, reference *float64) service.ChannelModelPricing {
		return service.ChannelModelPricing{Platform: service.PlatformOpenAI, Models: []string{service.HappyWanPerVideoModel}, BillingMode: service.BillingModeVideo,
			Intervals: []service.PricingInterval{{TierLabel: "1080p", PerRequestPrice: base, ReferenceVideoPerSecondPrice: reference}}}
	}
	happyWanPrices = append(happyWanPrices, denominated(&perVideoSale, &refSale))
	_, err = channels.Update(ctx, happyWanChannel.ID, &service.UpdateChannelInput{ModelPricing: &happyWanPrices})
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, call(http.MethodPost, "/v1/videos", happyWanKey.Key, perVideoBody, false).Code)
	require.Equal(t, before, submits.Load())
	happyWanRules[0].Pricing = append(happyWanRules[0].Pricing, denominated(&perVideoCost, &refCost))
	_, err = channels.Update(ctx, happyWanChannel.ID, &service.UpdateChannelInput{AccountStatsPricingRules: &happyWanRules})
	require.NoError(t, err)
	perVideoID := taskID(call(http.MethodPost, "/v1/videos", happyWanKey.Key, perVideoBody, false))
	storedPerVideo, err := store.Get(ctx, perVideoID)
	require.NoError(t, err)
	require.EqualValues(t, 1030000000, storedPerVideo.ReservedUnits) // 9 + 3.25 × .40
	require.Equal(t, perVideoID, taskID(call(http.MethodPost, "/v1/videos", happyWanKey.Key, perVideoBody, false)))
	require.Equal(t, before+1, submits.Load())
	perVideoPath := "/v1/videos/" + perVideoID
	require.Eventually(t, func() bool {
		return strings.Contains(call(http.MethodGet, perVideoPath, happyWanKey.Key, "", false).Body.String(), `"status":"completed"`)
	}, 12*time.Second, 100*time.Millisecond)
	require.Equal(t, http.StatusNotFound, call(http.MethodHead, perVideoPath+"/content", otherHappyWanKey.Key, "", true).Code)
	require.Equal(t, http.StatusPartialContent, call(http.MethodHead, perVideoPath+"/content", happyWanKey.Key, "", true).Code)
	var generated, videoCount int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*), max(account_stats_cost), max(actual_cost), max(video_duration_seconds), max(video_count) FROM usage_logs WHERE request_id=$1", perVideoID).
		Scan(&happyWanCount, &supplierCost, &actualCost, &generated, &videoCount))
	require.Equal(t, 1, happyWanCount)
	require.Equal(t, 1, videoCount)
	require.Equal(t, 27, generated)
	require.InDelta(t, 5.5, supplierCost, 1e-9)
	require.InDelta(t, 10, actualCost, 1e-9)
	require.InDelta(t, 150-36.7975-10, client.User.GetX(ctx, happyWanUser.ID).Balance, 1e-9)
	storedPerVideo, err = store.Get(ctx, perVideoID)
	require.NoError(t, err)
	require.Zero(t, storedPerVideo.ReservedUnits)

	require.InDelta(t, 46.7975, client.APIKey.GetX(ctx, happyWanKey.ID).QuotaUsed, 1e-9)
}
