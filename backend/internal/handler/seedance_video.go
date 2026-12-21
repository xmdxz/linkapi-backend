package handler

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// SeedanceVideoDispatch leaves video requests without a NewAPI candidate on the normal route.
func (h *OpenAIGatewayHandler) SeedanceVideoDispatch(c *gin.Context) {
	if h == nil || h.seedance == nil || h.gatewayService == nil {
		return
	}
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey.GroupID == nil || apiKey.Group == nil ||
		(apiKey.Group.Platform != service.PlatformOpenAI && apiKey.Group.Platform != service.PlatformComposite) {
		return
	}
	contentType := c.GetHeader("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType != "application/json" {
		return
	}
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		c.Abort()
		reqLog := requestLogger(c, "handler.openai_gateway.seedance_video")
		if !handleRequestBodyReadError(c, reqLog, err) {
			status, message := requestBodyReadFailure(reqLog, c.Request, err)
			h.errorResponse(c, status, "invalid_request_error", message)
		}
		return
	}
	c.Request.Body = pkghttputil.NewPrereadBody(body)
	model := gjson.GetBytes(body, "model").String()
	if model == "" {
		return
	}
	publicModel := model
	if public, ok := service.RequestedPublicModelFromContext(c.Request.Context()); ok {
		publicModel = public
	}
	happyWan := service.IsHappyWanModel(publicModel) || service.IsHappyWanModel(model)
	if happyWan && (!service.IsDirectHappyWanModel(publicModel) || model != publicModel) {
		c.Abort()
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "use happywan or happywan-seconds directly with POST /v1/videos")
		return
	}
	ctx := service.WithOpenAIProfitControlSuppressed(c.Request.Context())
	selection, _, err := h.gatewayService.SelectAccountWithSchedulerForCapability(ctx, apiKey.GroupID, "", "", model, nil,
		service.OpenAIUpstreamTransportHTTPSSE, service.OpenAIEndpointCapabilitySeedanceNewAPI, false, false, false)
	if selection != nil && selection.Acquired && selection.ReleaseFunc != nil {
		selection.ReleaseFunc = wrapReleaseOnDone(ctx, selection.ReleaseFunc)
		defer selection.ReleaseFunc()
	}
	if errors.Is(err, service.ErrNoAvailableAccounts) || (err == nil && (selection == nil || selection.Account == nil)) {
		if happyWan {
			// Never fall through to another video upstream for an unconfigured HappyWan model.
			c.Abort()
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "HappyWan is not available for this group")
		}
		return
	}
	c.Abort()
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	if !service.GroupAllowsImageGeneration(apiKey.Group) {
		h.errorResponse(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
		return
	}
	if len(body) > service.SeedanceBodyLimit {
		h.seedanceError(c, service.ErrSeedanceTooLarge)
		return
	}
	request, err := service.ParseNewAPISeedanceRequest(contentType, body)
	if err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	request.Model = publicModel
	setOpsRequestContext(c, request.Model, false)

	subject, hasSubject := middleware.GetAuthSubjectFromContext(c)
	if !hasSubject {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	reqLog := requestLogger(c, "handler.openai_gateway.seedance_video")
	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIImages, request.Model, body); decision != nil && !decision.AllowNextStage {
		h.openAISecurityAuditError(c, decision)
		return
	}
	streamStarted := false
	release, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &streamStarted, reqLog)
	if !acquired {
		return
	}
	if release != nil {
		defer release()
	}
	subscription, _ := middleware.GetSubscriptionFromContext(c)
	if err := h.billingCacheService.CheckBillingEligibility(ctx, apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(ctx, apiKey)); err != nil {
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	accountRelease, outcome := h.acquireResponsesAccountSlot(c, apiKey.GroupID, "", selection, false, &streamStarted, reqLog)
	if outcome != openAISlotAcquireOK {
		return
	}
	if accountRelease != nil {
		defer accountRelease()
	}
	setOpsSelectedAccount(c, selection.Account.ID, selection.Account.Platform)
	request.ClientIP = ip.GetClientIP(c)
	task, err := h.seedance.Submit(ctx, apiKey, subscription, request, selection.Account, model)
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, seedanceVideoView(task))
}

func (h *OpenAIGatewayHandler) submitSeedanceArk(c *gin.Context, key *service.APIKey, subscription *service.UserSubscription, account *service.Account, requestModel, routingModel string, body []byte) {
	if h.seedance == nil {
		h.seedanceError(c, service.ErrSeedanceUnavailable)
		return
	}
	if len(body) > service.SeedanceBodyLimit {
		h.seedanceError(c, service.ErrSeedanceTooLarge)
		return
	}
	request, _, err := service.ParseSeedanceArkBridgeRequest(body, c.GetHeader("Idempotency-Key"))
	if err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	request.Model = requestModel
	if public, ok := service.RequestedPublicModelFromContext(c.Request.Context()); ok {
		request.Model = public
	}
	request.InboundEndpoint = c.FullPath()
	request.ClientIP = ip.GetClientIP(c)
	setActualUpstreamEndpoint(c, "/v1/videos")
	task, err := h.seedance.Submit(c.Request.Context(), key, subscription, request, account, routingModel)
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": task.ID})
}

func (h *OpenAIGatewayHandler) SeedanceVideoStatus(c *gin.Context) {
	task, err := h.seedanceVideoTask(c)
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, seedanceVideoView(task))
}

func (h *OpenAIGatewayHandler) BindCanvasSeedanceTaskKey(c *gin.Context) {
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	groupID, _ := strconv.ParseInt(c.Param("group"), 10, 64)
	keyID, err := h.seedance.CanvasTaskKeyID(c.Request.Context(), c.Param("request_id"), subject.UserID, groupID)
	if err != nil {
		if errors.Is(err, service.ErrSeedanceNotFound) {
			middleware.AbortWithError(c, http.StatusNotFound, "CANVAS_RESOURCE_NOT_FOUND", "Canvas resource not found")
		} else {
			h.seedanceError(c, err)
			c.Abort()
		}
		return
	}
	c.Set(middleware.CanvasTaskKeyContext, keyID)
	c.Next()
}

func (h *OpenAIGatewayHandler) ReconcileSeedanceVideo(c *gin.Context) {
	var input struct {
		UpstreamID string `json:"upstream_id"`
		Rejected   bool   `json:"rejected"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if err := c.ShouldBindJSON(&input); err != nil || (input.UpstreamID != "") == input.Rejected {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Provide upstream_id or rejected=true")
		return
	}
	task, err := h.seedance.Reconcile(c.Request.Context(), c.Param("request_id"), input.UpstreamID, input.Rejected)
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, seedanceVideoView(task))
}

func (h *OpenAIGatewayHandler) SeedanceVideoContent(c *gin.Context) {
	task, err := h.seedanceVideoTask(c)
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	h.streamSeedanceVideo(c, task)
}

func (h *OpenAIGatewayHandler) SeedanceArkDownload(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("Referrer-Policy", "no-referrer")
	task, err := h.seedance.GetArkDownload(c.Request.Context(), c.Param("task_id"), c.Query("expires"), c.Query("token"))
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	h.streamSeedanceVideo(c, task)
}

func (h *OpenAIGatewayHandler) streamSeedanceVideo(c *gin.Context, task *service.SeedanceTask) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		c.Header("Allow", "GET, HEAD")
		c.AbortWithStatus(http.StatusMethodNotAllowed)
		return
	}
	response, err := h.seedance.Content(c.Request.Context(), c.Request, task)
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	defer response.Body.Close()

	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	switch response.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusNotModified, http.StatusRequestedRangeNotSatisfiable, http.StatusPreconditionFailed:
		for _, name := range []string{"Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
			if value := response.Header.Get(name); value != "" {
				c.Header(name, value)
			}
		}
	case http.StatusNotFound, http.StatusGone:
		h.seedanceError(c, service.ErrSeedanceNotFound)
		return
	default:
		h.seedanceError(c, service.ErrSeedanceUnavailable)
		return
	}
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusPartialContent {
		mediaType, params, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
		switch {
		case mediaType == "multipart/byteranges":
			c.Header("Content-Type", mime.FormatMediaType(mediaType, params))
		case mediaType == "video/mp4", mediaType == "application/octet-stream", mediaType == "":
			c.Header("Content-Type", "video/mp4")
		default:
			h.seedanceError(c, service.ErrSeedanceUnavailable)
			return
		}
		c.Header("Content-Disposition", `attachment; filename="video.mp4"`)
		if response.ContentLength >= 0 {
			c.Header("Content-Length", strconv.FormatInt(response.ContentLength, 10))
		}
	}
	c.Status(response.StatusCode)
	c.Writer.WriteHeaderNow()
	if c.Request.Method == http.MethodGet && (response.StatusCode == http.StatusOK || response.StatusCode == http.StatusPartialContent) {
		_, _ = io.Copy(c.Writer, response.Body)
	}
}

func (h *OpenAIGatewayHandler) seedanceVideoTask(c *gin.Context) (*service.SeedanceTask, error) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok {
		return nil, service.ErrSeedanceNotFound
	}
	return h.seedance.Get(c.Request.Context(), c.Param("request_id"), apiKey)
}

func seedanceVideoView(task *service.SeedanceTask) gin.H {
	status := task.Status
	switch status {
	case "submitting":
		status = "queued"
	case "metering_pending", "settling":
		status = "in_progress"
	}
	view := gin.H{"id": task.ID, "object": "video", "model": task.RequestedModel(),
		"status": status, "progress": task.Progress, "size": task.Size, "seconds": task.Seconds,
		"enable_audio": true, "created_at": task.CreatedAt.Unix()}
	if task.ClientRequestID != "" {
		view["client_request_id"] = task.ClientRequestID
	}
	if status == "completed" {
		view["usage"] = task.Usage
		view["seconds"] = task.Usage.Seconds
	}
	if status == "completed" || status == "failed" || status == "cancelled" {
		view["completed_at"] = task.CompletedAt.Unix()
	}
	if status == "failed" || status == "cancelled" {
		code, message := task.PublicFailure("video_generation_failed")
		view["error"] = gin.H{"code": code, "message": message}
	}
	if status == "submission_unknown" || status == "needs_review" || status == "query_blocked" {
		code, message := task.PublicFailure("video_status_unavailable")
		if message != "" {
			view["diagnostic"] = gin.H{"code": code, "message": message}
		}
	}
	return view
}

func (h *OpenAIGatewayHandler) seedanceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrSeedanceNotFound):
		h.errorResponse(c, http.StatusNotFound, "not_found_error", err.Error())
	case errors.Is(err, service.ErrSeedanceForbidden):
		h.errorResponse(c, http.StatusForbidden, "permission_error", err.Error())
	case errors.Is(err, service.ErrSeedanceQuota):
		h.errorResponse(c, http.StatusPaymentRequired, "insufficient_quota", err.Error())
	case errors.Is(err, service.ErrSeedancePriceMissing), errors.Is(err, service.ErrHappyWanCostMissing), errors.Is(err, service.ErrSeedance26CostMissing):
		h.errorResponse(c, http.StatusServiceUnavailable, "video_price_not_configured", err.Error())
	case errors.Is(err, service.ErrSeedanceConflict), errors.Is(err, service.ErrSeedanceNotReady):
		h.errorResponse(c, http.StatusConflict, "invalid_request_error", err.Error())
	case errors.Is(err, service.ErrSeedanceTooLarge):
		h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", err.Error())
	case errors.Is(err, service.ErrSeedanceModelUnsupported), errors.Is(err, service.ErrSeedanceInvalidRequest):
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
	default:
		h.errorResponse(c, http.StatusServiceUnavailable, "api_error", service.ErrSeedanceUnavailable.Error())
	}
}
