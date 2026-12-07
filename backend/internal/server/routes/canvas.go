package routes

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	ratelimit "github.com/Wei-Shaw/sub2api/internal/middleware"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/tidwall/gjson"
)

const canvasCookieName = "__Host-linkapi_canvas"

type canvasChannel struct {
	Group      string  `json:"group"`
	Name       string  `json:"name"`
	Kind       string  `json:"kind"`
	Model      string  `json:"model"`
	Multiplier float64 `json:"multiplier"`
	PeakFactor float64 `json:"peak_factor,omitempty"`
	PeakStart  string  `json:"peak_start,omitempty"`
	PeakEnd    string  `json:"peak_end,omitempty"`
}

type canvasIdentity struct {
	UserID       int64  `json:"user_id"`
	TokenVersion int64  `json:"token_version"`
	Binding      string `json:"binding,omitempty"`
	Origin       string `json:"origin"`
}

type canvasSessionStore struct {
	redis *redis.Client
}

func canvasToken() (string, error) {
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(bytes[:]), nil
}

func validCanvasToken(token string) bool {
	if len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return err == nil
}

func canvasDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s canvasSessionStore) issue(ctx context.Context, prefix, challenge string, identity canvasIdentity, ttl time.Duration) (string, error) {
	token, err := canvasToken()
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	return token, s.redis.Set(ctx, prefix+canvasDigest(token)+challenge, payload, ttl).Err()
}

func (s canvasSessionStore) exchange(ctx context.Context, code, verifier string) (canvasIdentity, error) {
	var identity canvasIdentity
	if !validCanvasToken(code) || !validCanvasToken(verifier) {
		return identity, redis.Nil
	}
	payload, err := s.redis.GetDel(ctx, "canvas:code:"+canvasDigest(code)+canvasDigest(verifier)).Bytes()
	if err != nil {
		return identity, err
	}
	err = json.Unmarshal(payload, &identity)
	return identity, err
}

func RegisterCanvasRoutes(v1 *gin.RouterGroup, h *handler.Handlers, jwtAuth middleware.JWTAuthMiddleware,
	keys *service.APIKeyService, subscriptions *service.SubscriptionService, ops *service.OpsService,
	settings *service.SettingService, limiter *middleware.PanelRateLimiter, cfg *config.Config, redisClient *redis.Client,
) {
	registerCanvasRoutes(v1, h, jwtAuth, keys, subscriptions, ops, settings, limiter, cfg, redisClient, h.OpenAIGateway.CanvasModels)
}

func registerCanvasRoutes(v1 *gin.RouterGroup, h *handler.Handlers, jwtAuth middleware.JWTAuthMiddleware,
	keys *service.APIKeyService, subscriptions *service.SubscriptionService, ops *service.OpsService,
	settings *service.SettingService, limiter *middleware.PanelRateLimiter, cfg *config.Config, redisClient *redis.Client,
	listModels func(context.Context, *service.Group, string) ([]service.CanvasModel, error),
) {
	if redisClient == nil {
		return
	}
	available := func(ctx context.Context, user *service.User) ([]canvasChannel, error) {
		channels := make([]canvasChannel, 0)
		groups, err := keys.GetAvailableGroups(ctx, user.ID)
		if err != nil {
			return nil, err
		}
		rates, err := keys.GetUserGroupRates(ctx, user.ID)
		if err != nil {
			return nil, err
		}
		for index := range groups {
			group := &groups[index]
			if !service.IsCanvasGroup(group) {
				continue
			}
			models, err := listModels(ctx, group, "")
			if err != nil {
				return nil, err
			}
			for _, model := range models {
				channel := canvasChannel{Group: strconv.FormatInt(group.ID, 10), Name: group.Name, Kind: model.Kind, Model: model.Model, Multiplier: group.RateMultiplier}
				if rate, ok := rates[group.ID]; ok {
					channel.Multiplier = rate
				}
				if model.Kind == "image" && group.ImageRateIndependent {
					channel.Multiplier = group.ImageRateMultiplier
				}
				if model.Kind == "video" && group.VideoRateIndependent {
					channel.Multiplier = group.VideoRateMultiplier
				}
				if model.Kind != "video" && group.IsSubscriptionType() && group.PeakRateEnabled {
					channel.PeakFactor, channel.PeakStart, channel.PeakEnd = group.PeakRateMultiplier, group.PeakStart, group.PeakEnd
				}
				channels = append(channels, channel)
			}
		}
		return channels, nil
	}
	store := canvasSessionStore{redis: redisClient}
	canvas := v1.Group("/canvas", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	guard := middleware.BackendModeUserGuard(settings)
	readConfig := func(c *gin.Context) (service.CanvasSettings, bool) {
		config, err := settings.GetCanvasSettings(c.Request.Context())
		if err != nil {
			middleware.AbortWithError(c, http.StatusServiceUnavailable, "CANVAS_UNAVAILABLE", "Canvas is temporarily unavailable")
		}
		return config, err == nil
	}
	enabledConfig := func(c *gin.Context) (service.CanvasSettings, bool) {
		config, ok := readConfig(c)
		if ok && !config.Enabled {
			middleware.AbortWithError(c, http.StatusForbidden, "CANVAS_DISABLED", "Canvas is disabled")
		}
		return config, ok && config.Enabled
	}
	canvas.POST("/authorize", gin.HandlerFunc(jwtAuth), guard, limiter.Global(), func(c *gin.Context) {
		var body struct {
			Challenge string `json:"challenge"`
		}
		if !bindCanvasJSON(c, &body) || !validCanvasToken(body.Challenge) {
			response.BadRequest(c, "Invalid canvas challenge")
			return
		}
		subject, _ := middleware.GetAuthSubjectFromContext(c)
		ctx := c.Request.Context()
		config, ok := enabledConfig(c)
		if !ok {
			return
		}
		if config.Origin == "" {
			middleware.AbortWithError(c, http.StatusForbidden, "CANVAS_ORIGIN", "Standalone Canvas is not configured")
			return
		}
		user, err := keys.GetCanvasAccount(ctx, subject.UserID)
		if response.ErrorFrom(c, err) {
			return
		}
		identity := canvasIdentity{UserID: user.ID, TokenVersion: user.TokenVersion, Origin: config.Origin}
		if settings.IsSessionBindingEnabled(ctx) {
			identity.Binding = service.SessionBindingFromContext(ctx).Hash()
		}
		code, err := store.issue(ctx, "canvas:code:", body.Challenge, identity, service.MCPOAuthCodeLifetime)
		if err != nil {
			response.InternalError(c, "Canvas authorization is temporarily unavailable")
			return
		}
		response.Success(c, gin.H{"url": config.Origin + "/#code=" + code})
	})
	checkOrigin := func(c *gin.Context, origin string) bool {
		if origin == "" || c.GetHeader("Origin") != origin {
			middleware.AbortWithError(c, http.StatusForbidden, "CANVAS_ORIGIN", "Invalid canvas origin")
			return false
		}
		return true
	}
	validateIdentity := func(c *gin.Context, identity canvasIdentity) bool {
		ctx := c.Request.Context()
		user, err := keys.GetCanvasAccount(ctx, identity.UserID)
		if err != nil && !errors.Is(err, service.ErrUserNotFound) {
			middleware.AbortWithError(c, http.StatusServiceUnavailable, "CANVAS_UNAVAILABLE", "Canvas authorization is temporarily unavailable")
			return false
		}
		if user == nil || !user.IsActive() || user.TokenVersion != identity.TokenVersion ||
			(identity.Binding != "" && identity.Binding != service.SessionBindingFromContext(ctx).Hash()) {
			middleware.AbortWithError(c, http.StatusUnauthorized, "CANVAS_SESSION_INVALID", "Canvas session is invalid; sign in again")
			return false
		}
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: user.Concurrency})
		c.Set(string(middleware.ContextKeyUserRole), user.Role)
		c.Set("canvas.account", user)
		c.Set("canvas.origin", identity.Origin)
		return true
	}
	canvas.POST("/exchange", ratelimit.NewRateLimiter(redisClient).LimitWithOptions("canvas-exchange", 60, time.Minute, mcpRateLimitOptions), func(c *gin.Context) {
		config, ok := enabledConfig(c)
		if !ok || !checkOrigin(c, config.Origin) {
			return
		}
		var body struct {
			Code     string `json:"code"`
			Verifier string `json:"verifier"`
		}
		if !bindCanvasJSON(c, &body) {
			response.BadRequest(c, "Invalid canvas authorization")
			return
		}
		ctx := c.Request.Context()
		identity, err := store.exchange(ctx, body.Code, body.Verifier)
		if !canvasSessionError(c, err) || !checkOrigin(c, identity.Origin) || !validateIdentity(c, identity) {
			return
		}
		guard(c)
		if c.IsAborted() {
			return
		}
		ttl := time.Duration(cfg.JWT.ExpireHour) * time.Hour
		if cfg.JWT.AccessTokenExpireMinutes > 0 {
			ttl = time.Duration(cfg.JWT.AccessTokenExpireMinutes) * time.Minute
		}
		token, err := store.issue(ctx, "canvas:session:", "", identity, ttl)
		if !canvasSessionError(c, err) {
			return
		}
		if previous, err := c.Cookie(canvasCookieName); err == nil && validCanvasToken(previous) {
			if !canvasSessionError(c, redisClient.Del(ctx, "canvas:session:"+canvasDigest(previous)).Err()) {
				return
			}
		}
		setCanvasCookie(c, token, int(ttl.Seconds()))
		response.Success(c, nil)
	})
	cookieAuth := func(c *gin.Context) {
		token, err := c.Cookie(canvasCookieName)
		if err != nil || !validCanvasToken(token) {
			canvasSessionError(c, redis.Nil)
			return
		}
		payload, err := redisClient.Get(c.Request.Context(), "canvas:session:"+canvasDigest(token)).Bytes()
		if !canvasSessionError(c, err) {
			return
		}
		var identity canvasIdentity
		if !canvasSessionError(c, json.Unmarshal(payload, &identity)) || !validateIdentity(c, identity) {
			return
		}
		c.Next()
	}
	standalone := canvas.Group("", cookieAuth, guard, limiter.Global())
	standalone.POST("/logout", func(c *gin.Context) {
		if !checkOrigin(c, c.GetString("canvas.origin")) {
			return
		}
		token, _ := c.Cookie(canvasCookieName)
		if canvasSessionError(c, redisClient.Del(c.Request.Context(), "canvas:session:"+canvasDigest(token)).Err()) {
			setCanvasCookie(c, "", -1)
			response.Success(c, nil)
		}
	})
	workbench := canvas.Group("/workbench", gin.HandlerFunc(jwtAuth), guard, limiter.Global(), func(c *gin.Context) {
		subject, _ := middleware.GetAuthSubjectFromContext(c)
		user, err := keys.GetCanvasAccount(c.Request.Context(), subject.UserID)
		if response.ErrorFrom(c, err) {
			c.Abort()
			return
		}
		c.Set("canvas.account", user)
		c.Next()
	})
	for _, authenticated := range []*gin.RouterGroup{standalone, workbench} {
		registerCanvasWorkspace(authenticated, h, keys, subscriptions, ops, settings, cfg, available, listModels, readConfig, enabledConfig, checkOrigin, authenticated == workbench)
	}
}

func registerCanvasWorkspace(authenticated *gin.RouterGroup, h *handler.Handlers, keys *service.APIKeyService,
	subscriptions *service.SubscriptionService, ops *service.OpsService, settings *service.SettingService, cfg *config.Config,
	available func(context.Context, *service.User) ([]canvasChannel, error),
	listModels func(context.Context, *service.Group, string) ([]service.CanvasModel, error),
	readConfig, enabledConfig func(*gin.Context) (service.CanvasSettings, bool),
	checkOrigin func(*gin.Context, string) bool, workbench bool,
) {
	authenticated.GET("/balance", func(c *gin.Context) {
		user := c.MustGet("canvas.account").(*service.User)
		response.Success(c, gin.H{
			"account":          strconv.FormatInt(user.ID, 10),
			"balance":          user.Balance,
			"recharge_enabled": settings.IsCanvasRechargeEnabled(c.Request.Context()),
		})
	})
	authenticated.GET("/session", func(c *gin.Context) {
		subject, _ := middleware.GetAuthSubjectFromContext(c)
		config, ok := readConfig(c)
		if !ok {
			return
		}
		channels := []canvasChannel{}
		if workbench && !config.Enabled {
			middleware.AbortWithError(c, http.StatusForbidden, "CANVAS_DISABLED", "Canvas is disabled")
			return
		}
		if config.Enabled && (workbench || config.Origin == c.GetString("canvas.origin")) {
			var err error
			channels, err = available(c.Request.Context(), c.MustGet("canvas.account").(*service.User))
			if response.ErrorFrom(c, err) {
				return
			}
			if c.Query("catalog") != "2" {
				media := channels[:0]
				for _, channel := range channels {
					if channel.Kind != "text" {
						media = append(media, channel)
					}
				}
				channels = media
			}
		}
		response.Success(c, gin.H{"account": strconv.FormatInt(subject.UserID, 10), "channels": channels})
	})
	accountGroup := authenticated.Group("/accounts/:account/groups/:group", func(c *gin.Context) {
		subject, _ := middleware.GetAuthSubjectFromContext(c)
		if c.Param("account") != strconv.FormatInt(subject.UserID, 10) {
			middleware.AbortWithError(c, http.StatusUnauthorized, "CANVAS_ACCOUNT_CHANGED", "Canvas account changed; reopen the workspace")
			return
		}
		c.Next()
	})
	validateModel := func(c *gin.Context, kind, model string) (int64, bool) {
		config, ok := enabledConfig(c)
		if !ok || (!workbench && (!checkOrigin(c, config.Origin) || !checkOrigin(c, c.GetString("canvas.origin")))) {
			return 0, false
		}
		groupID, err := strconv.ParseInt(c.Param("group"), 10, 64)
		if err == nil && groupID > 0 && strconv.FormatInt(groupID, 10) == c.Param("group") && model != "" && len(model) <= 256 {
			ctx := c.Request.Context()
			group, err := keys.CanvasGroup(ctx, c.MustGet("canvas.account").(*service.User), groupID)
			if err != nil && !errors.Is(err, service.ErrGroupNotFound) && !errors.Is(err, service.ErrGroupNotAllowed) {
				response.ErrorFrom(c, err)
				c.Abort()
				return 0, false
			}
			if err == nil {
				models, err := listModels(ctx, group, model)
				if response.ErrorFrom(c, err) {
					c.Abort()
					return 0, false
				}
				for _, candidate := range models {
					if candidate.Kind == kind && candidate.Model == model {
						return groupID, true
					}
				}
			}
		}
		middleware.AbortWithError(c, http.StatusForbidden, "GROUP_NOT_ALLOWED", "Canvas group or model is unavailable")
		return 0, false
	}
	accountGroup.POST("/model-key", func(c *gin.Context) {
		var body struct {
			Kind   string `json:"kind"`
			Model  string `json:"model"`
			Create bool   `json:"create"`
		}
		if !bindCanvasJSON(c, &body) {
			response.BadRequest(c, "Invalid Canvas model selection")
			return
		}
		groupID, ok := validateModel(c, body.Kind, body.Model)
		if !ok {
			return
		}
		subject, _ := middleware.GetAuthSubjectFromContext(c)
		lookup := keys.FindCanvasBillingKey
		if body.Create {
			lookup = keys.EnsureCanvasBillingKey
		}
		key, err := lookup(c.Request.Context(), subject.UserID, groupID)
		if errors.Is(err, service.ErrAPIKeyNotFound) && !body.Create {
			response.Success(c, gin.H{"ready": false})
			return
		}
		if response.ErrorFrom(c, err) {
			return
		}
		if len(key.IPWhitelist) > 0 || len(key.IPBlacklist) > 0 {
			clientIP := ip.GetSecurityClientIP(c, cfg.TrustForwardedIPForAPIKeyACL())
			if allowed, _ := ip.CheckIPRestrictionWithCompiledRules(clientIP, key.CompiledIPWhitelist, key.CompiledIPBlacklist); !allowed {
				middleware.AbortWithError(c, http.StatusForbidden, "ACCESS_DENIED", "This key is not available from the current connection")
				return
			}
		}
		response.Success(c, gin.H{"ready": true})
	})
	media := accountGroup.Group("/v1",
		middleware.RequestBodyLimit(cfg.Gateway.MaxBodySize, pkghttputil.NewBodyMemoryBudget(cfg.Gateway.RequestBodyMemoryBudgetBytes)),
		middleware.ClientRequestID(), handler.OpsErrorLoggerMiddleware(ops), handler.InboundEndpointMiddleware())
	billing := middleware.CanvasBillingAuth(keys, subscriptions, cfg)
	selectTarget := func(kind string) gin.HandlerFunc {
		return func(c *gin.Context) {
			body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
			if err != nil {
				if !middleware.RejectRequestBodyReadError(c, "canvas.media", err) {
					middleware.AbortWithRequestBodyReadFailure(c, "canvas.media", err)
				}
				return
			}
			requestmodel.ResetRequestBody(c.Request, body)
			models := requestmodel.FromBodyCandidates(c.FullPath(), c.GetHeader("Content-Type"), body)
			if len(models) != 1 || (kind != "image" && gjson.GetBytes(body, "model").String() != models[0]) {
				middleware.AbortWithError(c, http.StatusBadRequest, "CANVAS_MODEL_REQUIRED", "Select a canvas model")
				return
			}
			if kind == "text" && (gjson.GetBytes(body, "audio").Exists() || gjson.GetBytes(body, "modalities").Exists()) {
				middleware.AbortWithError(c, http.StatusBadRequest, "CANVAS_TEXT_ONLY", "Canvas chat only supports text output")
				return
			}
			if _, ok := validateModel(c, kind, models[0]); ok {
				c.Set("canvas.model", models[0])
				c.Next()
			}
		}
	}
	images := media.Group("/images", middleware.RejectConflictingRequestFields(), selectTarget("image"), billing, middleware.GroupModelAllowlist())
	generateImage := func(c *gin.Context) { h.OpenAIGateway.CanvasImages(c.GetString("canvas.model"))(c) }
	images.POST("/generations", generateImage)
	images.POST("/edits", generateImage)
	submitImage := func(c *gin.Context) { h.AsyncImage.SubmitCanvas(c, c.GetString("canvas.model")) }
	images.POST("/generations/async", submitImage)
	images.POST("/edits/async", submitImage)
	media.GET("/images/tasks/:task_id", h.AsyncImage.BindCanvasTaskKey, billing, h.AsyncImage.GetCanvas)
	media.POST("/images/tasks/:task_id/ack", func(c *gin.Context) {
		if !workbench && !checkOrigin(c, c.GetString("canvas.origin")) {
			return
		}
		c.Next()
	}, h.AsyncImage.BindCanvasTaskKey, billing, h.AsyncImage.AckCanvas)
	media.POST("/chat/completions", middleware.RejectConflictingRequestFields(), selectTarget("text"), billing, middleware.GroupModelAllowlist(), h.OpenAIGateway.ChatCompletions)
	media.POST("/videos", middleware.RejectConflictingRequestFields(), selectTarget("video"), billing, middleware.GroupModelAllowlist(), func(c *gin.Context) {
		h.OpenAIGateway.SeedanceVideoDispatch(c)
		if !c.IsAborted() {
			middleware.AbortWithError(c, http.StatusServiceUnavailable, "CANVAS_VIDEO_UNAVAILABLE", "Canvas Seedance video is unavailable")
		}
	})
	validateTask := func(c *gin.Context) {
		groupID, err := strconv.ParseInt(c.Param("group"), 10, 64)
		if err != nil || groupID <= 0 || strconv.FormatInt(groupID, 10) != c.Param("group") || !service.IsSeedanceTaskID(c.Param("request_id")) {
			middleware.AbortWithError(c, http.StatusNotFound, "CANVAS_RESOURCE_NOT_FOUND", "Canvas resource not found")
			return
		}
		c.Next()
	}
	media.GET("/videos/:request_id", validateTask, h.OpenAIGateway.BindCanvasSeedanceTaskKey, billing, h.OpenAIGateway.SeedanceVideoStatus)
	media.GET("/videos/:request_id/content", validateTask, h.OpenAIGateway.BindCanvasSeedanceTaskKey, billing, h.OpenAIGateway.SeedanceVideoContent)
}

func bindCanvasJSON(c *gin.Context, body any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	return c.ShouldBindJSON(body) == nil
}

func setCanvasCookie(c *gin.Context, value string, maxAge int) {
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(canvasCookieName, value, maxAge, "/", "", true, true)
}

func canvasSessionError(c *gin.Context, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, redis.Nil):
		middleware.AbortWithError(c, http.StatusUnauthorized, "CANVAS_SESSION_INVALID", "Canvas authorization expired or is invalid; sign in again")
	default:
		middleware.AbortWithError(c, http.StatusServiceUnavailable, "CANVAS_UNAVAILABLE", "Canvas authorization is temporarily unavailable")
	}
	return false
}
