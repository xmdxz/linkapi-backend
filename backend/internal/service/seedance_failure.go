package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

const (
	OpsErrorSourceUpstreamTask       = "upstream_task"
	OpsErrorSourceUpstreamTaskSubmit = "upstream_task_submit"
)

type seedanceErrorRecorder interface {
	RecordError(context.Context, *OpsInsertErrorLogInput) error
}

type seedanceFailure struct {
	Code       string
	Message    string `json:",omitempty"`
	HTTPStatus int
}

type seedanceSubmissionFailure struct {
	seedanceFailure
	Status   string
	At       time.Time
	Recorded bool
}

func (r seedanceResponse) submissionRejected(status int) bool {
	code := r.errorCode
	if code == "" {
		code = r.failureCode()
	}
	switch code {
	case "request_already_accepted", "submission_pending":
		return false
	case "model_not_found", "video_entry_rejected":
		return true
	}
	switch status {
	case 400, 401, 403, 404, 413, 415, 422, 429:
		return true
	default:
		return false
	}
}

func (r seedanceResponse) upstreamFailure(httpStatus int) seedanceFailure {
	code := r.errorCode
	// A specific provider diagnostic can refine a generic task error.
	if diagnostic := r.failureCode(); code == "" || (r.errorMessage == "" && diagnostic != "" && seedanceDiagnosticPriority(diagnostic) < seedanceDiagnosticPriority(code)) {
		code = diagnostic
	}
	return seedanceFailure{Code: code, Message: r.errorMessage, HTTPStatus: httpStatus}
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
	switch task.Status {
	case "submission_unknown", "needs_review", "query_blocked", "failed", "cancelled":
		if task.Failure != nil {
			return task.Failure.public(fallback, task.Status)
		}
		if failure := task.SubmissionFailure; failure != nil && (failure.Status == task.Status || task.Status == "failed") {
			return failure.public(fallback, task.Status)
		}
	}
	return (seedanceFailure{}).public(fallback, task.Status)
}

func (f seedanceFailure) public(fallback, status string) (string, string) {
	code := f.Code
	if code == "" {
		code = fallback
	}
	if f.Message != "" {
		return code, f.Message
	}
	if message := seedancePublicDiagnostics[f.Code]; message != "" {
		return code, message
	}
	switch status {
	case "submission_unknown", "needs_review", "query_blocked":
		return code, ""
	case "cancelled":
		return code, "视频任务已取消。"
	}
	if f.HTTPStatus >= 400 && f.HTTPStatus < 600 {
		return code, "视频请求未被上游接受，上游未提供可公开的具体原因。"
	}
	return code, "视频任务失败，上游未提供可公开的具体原因。"
}

func (s *SeedanceService) markSubmissionUncertain(task *SeedanceTask, response seedanceResponse, status int) time.Time {
	slog.Warn("Seedance submission requires reconciliation", "task_id", task.ID, "account_id", task.AccountID)
	return s.markSubmissionFailure(task, response, "submission_unknown", status, time.Time{})
}

func (s *SeedanceService) markSubmissionFailure(task *SeedanceTask, response seedanceResponse, status string, httpStatus int, next time.Time) time.Time {
	task.Status = status
	task.Failure = nil
	task.CompletedAt = time.Time{}
	now := time.Now().UTC()
	if status == "failed" || status == "cancelled" {
		task.CompletedAt = now
	}
	failure := response.upstreamFailure(httpStatus)
	// Keep the submission error code verbatim when the provider sent one.
	if response.errorCode != "" {
		failure.Code = response.errorCode
	}
	task.SubmissionFailure = &seedanceSubmissionFailure{seedanceFailure: failure, Status: status, At: now}
	if s.hasPendingSubmissionError(task) {
		return now
	}
	return next
}

func (s *SeedanceService) hasPendingSubmissionError(task *SeedanceTask) bool {
	return s.ops != nil && task.SubmissionFailure != nil && !task.SubmissionFailure.Recorded
}

func (s *SeedanceService) nextSubmissionErrorAttempt(task *SeedanceTask) time.Time {
	if s.hasPendingSubmissionError(task) {
		return time.Now().Add(seedancePollDelay)
	}
	return time.Time{}
}

func (s *SeedanceService) markUpstreamFailure(task *SeedanceTask, response seedanceResponse, status string, httpStatus int) time.Time {
	task.Status = status
	task.CompletedAt = time.Now().UTC()
	failure := response.upstreamFailure(httpStatus)
	task.Failure = &failure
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
	return s.store.Update(ctx, task, s.nextSubmissionErrorAttempt(task))
}

func (task *SeedanceTask) upstreamFailureLog() *OpsInsertErrorLogInput {
	return task.upstreamErrorLog(*task.Failure, task.Status, "query", task.CompletedAt, OpsErrorSourceUpstreamTask)
}

func (task *SeedanceTask) upstreamSubmissionErrorLog() *OpsInsertErrorLogInput {
	f := task.SubmissionFailure
	return task.upstreamErrorLog(f.seedanceFailure, f.Status, "submit", f.At, OpsErrorSourceUpstreamTaskSubmit)
}

func (task *SeedanceTask) upstreamErrorLog(failure seedanceFailure, taskStatus, phase string, at time.Time, source string) *OpsInsertErrorLogInput {
	fallback := "video_generation_failed"
	if phase == "submit" {
		fallback = "video_submission_error"
	}
	code, message := failure.public(fallback, taskStatus)
	if message == "" {
		message = "视频提交结果待核实，上游未提供可公开的具体原因。"
	}
	endpoint := task.InboundEndpoint
	if endpoint == "" {
		endpoint = "/v1/videos"
	}
	upstreamStatus := failure.HTTPStatus
	status, severity := http.StatusBadGateway, "P2"
	business := taskStatus == "cancelled" || strings.HasPrefix(code, "input_") || strings.HasPrefix(code, "video_invalid_") ||
		strings.HasPrefix(code, "invalid_media_") || code == "content_rejected" || code == "output_content_rejected" ||
		code == "output_audio_sensitive" || code == "output_video_copyright" || code == "output_audio_copyright"
	if business {
		status, severity = http.StatusUnprocessableEntity, "P3"
	}
	if upstreamStatus >= 400 {
		status = upstreamStatus
	}
	var upstreamErrorStatus *int
	if upstreamStatus >= 300 {
		upstreamErrorStatus = &upstreamStatus
	}
	details := map[string]any{"task_id": task.ID, "phase": phase, "status": taskStatus, "error": map[string]string{"code": code, "message": message}}
	if upstreamStatus >= 200 && upstreamStatus < 300 {
		details["task_response_http_status"] = upstreamStatus
	}
	body, _ := json.Marshal(details)
	entry := &OpsInsertErrorLogInput{
		RequestID: task.ID, UserID: &task.UserID, APIKeyID: &task.KeyID, AccountID: &task.AccountID, GroupID: &task.GroupID,
		Platform: PlatformOpenAI, Model: task.RequestedModel(), RequestedModel: task.RequestedModel(), UpstreamModel: task.UpstreamModel,
		RequestPath: endpoint, InboundEndpoint: endpoint, UpstreamEndpoint: "/v1/videos", CreatedAt: at,
		ErrorPhase: "upstream", ErrorType: "upstream_error", ErrorSource: source, ErrorOwner: "provider",
		Severity: severity, StatusCode: status, IsBusinessLimited: business, ErrorMessage: message, ErrorBody: string(body),
		UpstreamStatusCode: upstreamErrorStatus, UpstreamErrorMessage: &message, UpstreamErrorDetail: &code,
	}
	if address, err := netip.ParseAddr(task.ClientIP); err == nil && address.Zone() == "" {
		clientIP := address.String()
		entry.ClientIP = &clientIP
	}
	return entry
}
