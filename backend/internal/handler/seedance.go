package handler

import (
	"context"
	"mime"
	"net/http"
	"time"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// SeedanceTasks exposes Ark's native asynchronous video task protocol.
func (h *OpenAIGatewayHandler) SeedanceTasks(c *gin.Context) {
	if c.Request.Method == http.MethodPost && c.GetHeader("Content-Type") != "" {
		mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
		if err != nil || mediaType != "application/json" {
			h.errorResponse(c, http.StatusUnsupportedMediaType, "invalid_request_error", "Seedance requires application/json")
			return
		}
	}
	key, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || key.Group == nil || (key.Group.Platform != service.PlatformOpenAI && key.Group.Platform != service.PlatformComposite) {
		h.errorResponse(c, http.StatusForbidden, "permission_error", "Seedance requires an OpenAI or composite group")
		return
	}
	if c.Request.Method != http.MethodPost && service.IsSeedanceTaskID(c.Param("task_id")) {
		h.seedanceArkTask(c, key)
		return
	}
	endpoint := service.SeedanceEndpointCreate
	setActualUpstreamEndpoint(c, EndpointSeedanceTasks)
	taskID := ""
	if c.Request.Method != http.MethodPost {
		taskID = service.SeedanceTaskKey(c.Param("task_id"))
		endpoint = service.SeedanceEndpointStatus
		if c.Request.Method == http.MethodDelete {
			endpoint = service.SeedanceEndpointDelete
		}
	}
	h.handleGrokMedia(c, endpoint, taskID)
}

func (h *OpenAIGatewayHandler) seedanceArkTask(c *gin.Context, key *service.APIKey) {
	task, err := h.seedance.Get(c.Request.Context(), c.Param("task_id"), key)
	if err != nil {
		h.seedanceError(c, err)
		return
	}
	if service.IsHappyWanModel(task.UpstreamModel) {
		h.seedanceError(c, service.ErrSeedanceNotFound)
		return
	}
	if c.Request.Method == http.MethodDelete {
		c.Header("Allow", "GET")
		h.errorResponse(c, http.StatusMethodNotAllowed, "unsupported_operation", "This upstream does not support task cancellation or deletion")
		return
	}
	var downloadURL string
	if task.Status == "completed" {
		downloadURL, err = h.seedance.ArkDownloadURL(c.Request.Context(), task, c.Request.Host)
		if err != nil {
			h.seedanceError(c, err)
			return
		}
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, seedanceArkView(task, downloadURL))
}

func seedanceArkView(task *service.SeedanceTask, downloadURL string) gin.H {
	status := "running"
	switch task.Status {
	case "submitting", "queued":
		status = "queued"
	case "completed":
		status = "succeeded"
	case "failed", "cancelled":
		status = task.Status
	}
	view := gin.H{
		"id": task.ID, "model": task.RequestedModel(), "status": status,
		"created_at": task.CreatedAt.Unix(), "updated_at": task.CreatedAt.Unix(), "resolution": task.Resolution,
		"duration": task.Seconds, "generate_audio": true,
	}
	if ratio := task.AspectRatio(); ratio != "" {
		view["ratio"] = ratio
	}
	if !task.CompletedAt.IsZero() && (status == "succeeded" || status == "failed" || status == "cancelled") {
		view["updated_at"] = task.CompletedAt.Unix()
	}
	if status == "succeeded" {
		if task.Usage != nil {
			view["duration"] = task.Usage.Seconds
		}
		view["content"] = gin.H{"video_url": downloadURL}
	}
	if status == "failed" || status == "cancelled" {
		code, message := task.PublicFailure("VideoGenerationFailed")
		view["error"] = gin.H{"code": code, "message": message}
	}
	return view
}

// Ark reports actual completion tokens. Never infer tokens from duration or use
// Grok's per-second video tariff. Repeated polls share the durable task dedup key.
func prepareSeedanceCompletionBilling(ctx context.Context, h *OpenAIGatewayHandler, key *service.APIKey, subject middleware.AuthSubject, taskID string, result *service.OpenAIForwardResult) *service.OpenAIForwardResult {
	if result == nil || result.Usage.OutputTokens <= 0 {
		return nil
	}
	pending, err := h.gatewayService.LoadGrokVideoPendingBilling(ctx, taskID, subject.UserID, key.ID)
	if err != nil || pending == nil {
		return nil
	}
	claimed, err := h.gatewayService.ClaimGrokVideoBilling(ctx, taskID, subject.UserID, key.ID)
	if err != nil || !claimed {
		return nil
	}
	merged := *result
	merged.Model = pending.Model
	merged.BillingModel = firstNonEmptyString(pending.BillingModel, pending.Model)
	merged.UpstreamModel = firstNonEmptyString(pending.UpstreamModel, result.UpstreamModel)
	merged.RequestID = service.StableGrokVideoBillingRequestID(taskID)
	merged.ResponseID = taskID
	merged.Duration = service.GrokVideoE2EDuration(pending.CreatedAt, time.Now())
	return &merged
}
