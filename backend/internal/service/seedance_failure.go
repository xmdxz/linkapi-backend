package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

const OpsErrorSourceUpstreamTask = "upstream_task"

type seedanceErrorRecorder interface {
	RecordError(context.Context, *OpsInsertErrorLogInput) error
}

type seedanceFailure struct {
	Code       string
	HTTPStatus int
}

func (r seedanceResponse) failureCode() string {
	var best string
	for _, raw := range []json.RawMessage{r.Error, r.Diagnostic} {
		var diagnostic struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(raw, &diagnostic) != nil || seedancePublicDiagnostics[diagnostic.Code] == "" {
			continue
		}
		if best == "" || seedanceDiagnosticPriority(diagnostic.Code) < seedanceDiagnosticPriority(best) {
			best = diagnostic.Code
		}
	}
	return best
}

func seedanceDiagnosticPriority(code string) int {
	switch code {
	case "video_generation_failed", "task_failed":
		return 3
	case "generation_failed", "video_preflight_failed", "video_preparation_failed":
		return 2
	case "reference_preparation_failed", "generation_unavailable", "service_unavailable", "video_input_invalid":
		return 1
	default:
		return 0
	}
}

func (task *SeedanceTask) PublicFailure(fallback string) (string, string) {
	if task.Failure != nil {
		if message := seedancePublicDiagnostics[task.Failure.Code]; message != "" {
			return task.Failure.Code, message
		}
		if task.Failure.HTTPStatus >= 400 && task.Failure.HTTPStatus < 600 {
			return fallback, "视频请求未被上游接受，上游未提供可公开的具体原因。"
		}
	}
	if task.Status == "cancelled" {
		return fallback, "视频任务已取消。"
	}
	return fallback, "视频任务失败，上游未提供可公开的具体原因。"
}

func (s *SeedanceService) markUpstreamFailure(task *SeedanceTask, response seedanceResponse, status string, httpStatus int) time.Time {
	task.Status = status
	task.CompletedAt = time.Now().UTC()
	task.Failure = &seedanceFailure{Code: response.failureCode(), HTTPStatus: httpStatus}
	if s.ops == nil {
		return time.Time{}
	}
	return task.CompletedAt
}

func (s *SeedanceService) recordUpstreamFailure(ctx context.Context, task *SeedanceTask) error {
	if task.Failure != nil && s.ops != nil {
		if err := s.ops.RecordError(ctx, task.upstreamFailureLog()); err != nil {
			return s.store.Update(ctx, task, time.Now().Add(seedancePollDelay))
		}
	}
	return s.store.Update(ctx, task, time.Time{})
}

func (task *SeedanceTask) upstreamFailureLog() *OpsInsertErrorLogInput {
	code, message := task.PublicFailure("video_generation_failed")
	endpoint := task.InboundEndpoint
	if endpoint == "" {
		endpoint = "/v1/videos"
	}
	upstreamStatus := task.Failure.HTTPStatus
	status, severity := http.StatusBadGateway, "P2"
	business := task.Status == "cancelled" || strings.HasPrefix(code, "input_") || strings.HasPrefix(code, "video_invalid_") ||
		strings.HasPrefix(code, "invalid_media_") || code == "content_rejected" || code == "output_content_rejected" ||
		code == "output_audio_sensitive" || code == "output_video_copyright" || code == "output_audio_copyright"
	if business {
		status, severity = http.StatusUnprocessableEntity, "P3"
	}
	if upstreamStatus >= 400 && upstreamStatus < 600 {
		status = upstreamStatus
	}
	var upstreamErrorStatus *int
	if upstreamStatus >= 400 && upstreamStatus < 600 {
		upstreamErrorStatus = &upstreamStatus
	}
	details := map[string]any{"task_id": task.ID, "status": task.Status, "error": map[string]string{"code": code, "message": message}}
	if upstreamStatus >= 200 && upstreamStatus < 300 {
		details["task_response_http_status"] = upstreamStatus
	}
	body, _ := json.Marshal(details)
	entry := &OpsInsertErrorLogInput{
		RequestID: task.ID, UserID: &task.UserID, APIKeyID: &task.KeyID, AccountID: &task.AccountID, GroupID: &task.GroupID,
		Platform: PlatformOpenAI, Model: task.RequestedModel(), RequestedModel: task.RequestedModel(), UpstreamModel: task.UpstreamModel,
		RequestPath: endpoint, InboundEndpoint: endpoint, UpstreamEndpoint: "/v1/videos", CreatedAt: task.CompletedAt,
		ErrorPhase: "upstream", ErrorType: "upstream_error", ErrorSource: OpsErrorSourceUpstreamTask, ErrorOwner: "provider",
		Severity: severity, StatusCode: status, IsBusinessLimited: business, ErrorMessage: message, ErrorBody: string(body),
		UpstreamStatusCode: upstreamErrorStatus, UpstreamErrorMessage: &message, UpstreamErrorDetail: &code,
	}
	if address, err := netip.ParseAddr(task.ClientIP); err == nil && address.Zone() == "" {
		clientIP := address.String()
		entry.ClientIP = &clientIP
	}
	return entry
}
