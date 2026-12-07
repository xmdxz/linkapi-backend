package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	ImageTaskStatusProcessing = "processing"
	ImageTaskStatusCompleted  = "completed"
	ImageTaskStatusFailed     = "failed"

	defaultImageTaskTTL              = 24 * time.Hour
	defaultImageTaskExecutionTimeout = 30 * time.Minute
	canvasImageResultTTL             = 30 * time.Minute
	CanvasImageResultMaxBytes        = 64 << 20
)

var (
	ErrImageTaskNotFound         = infraerrors.New(http.StatusNotFound, "IMAGE_TASK_NOT_FOUND", "image task not found")
	ErrImageTaskForbidden        = infraerrors.New(http.StatusForbidden, "IMAGE_TASK_FORBIDDEN", "image task does not belong to this API key")
	ErrImageTaskUnavailable      = infraerrors.New(http.StatusServiceUnavailable, "IMAGE_TASK_UNAVAILABLE", "image task storage is unavailable")
	ErrCanvasImageResultCapacity = infraerrors.ServiceUnavailable("CANVAS_IMAGE_RESULT_CAPACITY", "画布结果缓存繁忙，请稍后再提交")
	ErrCanvasImageResultExpired  = infraerrors.New(http.StatusGone, "CANVAS_IMAGE_RESULT_EXPIRED", "生图结果已领取或过期")
)

// ImageTaskRecord is the private Redis representation of an asynchronous image
// request. Ownership fields are intentionally omitted from the public view.
type ImageTaskRecord struct {
	ID          string          `json:"id"`
	UserID      int64           `json:"user_id"`
	APIKeyID    int64           `json:"api_key_id"`
	CanvasGroup int64           `json:"canvas_group,omitempty"`
	Fingerprint string          `json:"fingerprint,omitempty"`
	Status      string          `json:"status"`
	HTTPStatus  int             `json:"http_status,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       json.RawMessage `json:"error,omitempty"`
	CreatedAt   int64           `json:"created_at"`
	CompletedAt *int64          `json:"completed_at,omitempty"`
	ExpiresAt   int64           `json:"expires_at"`
}

// ImageTask is the API-safe task representation returned to callers.
type ImageTask struct {
	ID          string          `json:"id"`
	TaskID      string          `json:"task_id"`
	Object      string          `json:"object"`
	Status      string          `json:"status"`
	HTTPStatus  int             `json:"http_status,omitempty"`
	ImageURL    string          `json:"image_url,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       json.RawMessage `json:"error,omitempty"`
	CreatedAt   int64           `json:"created_at"`
	CompletedAt *int64          `json:"completed_at,omitempty"`
	ExpiresAt   int64           `json:"expires_at"`
}

type ImageTaskOwner struct {
	UserID   int64
	APIKeyID int64
}

type ImageTaskStore interface {
	Save(ctx context.Context, task *ImageTaskRecord, ttl time.Duration) error
	Get(ctx context.Context, id string) (*ImageTaskRecord, error)
}

type CanvasImageResultStore interface {
	Create(context.Context, *ImageTaskRecord, time.Time) (*ImageTaskRecord, bool, error)
	State(context.Context, string) (*ImageTaskRecord, error)
	Result(context.Context, string) (json.RawMessage, error)
	Finish(context.Context, *ImageTaskRecord, json.RawMessage) error
	Renew(context.Context, string) error
	Ack(context.Context, string) error
	CleanupExpired(context.Context) error
}

// ImageStorageResolver reports the currently effective object-storage binding.
// It exists so the async image feature can be switched on and off from the admin
// UI without a restart: the wiring below is fixed at startup, but the answer to
// "is object storage configured right now" is re-read (and cached) per call.
type ImageStorageResolver func() (uploader *ImageResultUploader, enabled bool)

type ImageTaskService struct {
	store            ImageTaskStore
	canvasResults    CanvasImageResultStore
	uploader         *ImageResultUploader
	enabled          bool
	resolve          ImageStorageResolver
	ttl              time.Duration
	executionTimeout time.Duration
}

func (s *ImageTaskService) SetCanvasResultStore(store CanvasImageResultStore) {
	s.canvasResults = store
}

func (s *ImageTaskService) CanvasEnabled() bool {
	return s != nil && s.canvasResults != nil
}

func NewImageTaskService(store ImageTaskStore) *ImageTaskService {
	return NewImageTaskServiceWithOptions(store, defaultImageTaskTTL, defaultImageTaskExecutionTimeout)
}

func NewImageTaskServiceWithOptions(store ImageTaskStore, ttl, executionTimeout time.Duration) *ImageTaskService {
	if ttl <= 0 {
		ttl = defaultImageTaskTTL
	}
	if executionTimeout <= 0 {
		executionTimeout = defaultImageTaskExecutionTimeout
	}
	return &ImageTaskService{store: store, ttl: ttl, executionTimeout: executionTimeout}
}

// NewImageTaskServiceWithUploader 构造一个已启用的图片任务服务：结果会先经 uploader
// 转存到对象存储再落 Redis。uploader 为 nil 时不做转存（仅用于测试）。
func NewImageTaskServiceWithUploader(store ImageTaskStore, uploader *ImageResultUploader, ttl, executionTimeout time.Duration) *ImageTaskService {
	s := NewImageTaskServiceWithOptions(store, ttl, executionTimeout)
	s.uploader = uploader
	s.enabled = true
	return s
}

// NewImageTaskServiceWithResolver 构造一个由 resolver 决定启用状态的服务：
// 开关与凭证来自后台设置，保存后立即生效，无需重启。
func NewImageTaskServiceWithResolver(store ImageTaskStore, resolve ImageStorageResolver, ttl, executionTimeout time.Duration) *ImageTaskService {
	s := NewImageTaskServiceWithOptions(store, ttl, executionTimeout)
	s.resolve = resolve
	return s
}

// current 返回当前生效的 uploader 与启用状态。
// 注入了 resolver 时以 resolver 为准（后台设置可热切换），否则回落到构造时固定的值。
func (s *ImageTaskService) current() (*ImageResultUploader, bool) {
	if s == nil {
		return nil, false
	}
	if s.resolve != nil {
		return s.resolve()
	}
	return s.uploader, s.enabled
}

// Enabled 表示异步图片任务功能是否可用（总开关 + 凭证齐全）。
// 关闭时 handler 直接返回 404，不创建任务、不写 Redis。
func (s *ImageTaskService) Enabled() bool {
	if s == nil || s.store == nil {
		return false
	}
	_, enabled := s.current()
	return enabled
}

// Pollable 表示已创建的任务能否被查询。
// 比 Enabled 弱：只要 store 可用即可，从而在功能被关掉后仍能取回进行中的任务结果。
func (s *ImageTaskService) Pollable() bool {
	return s != nil && s.store != nil
}

func (s *ImageTaskService) ExecutionTimeout() time.Duration {
	if s == nil || s.executionTimeout <= 0 {
		return defaultImageTaskExecutionTimeout
	}
	return s.executionTimeout
}

func (s *ImageTaskService) Create(ctx context.Context, owner ImageTaskOwner) (*ImageTask, error) {
	if s == nil || s.store == nil {
		return nil, ErrImageTaskUnavailable
	}
	now := time.Now().UTC()
	task := &ImageTaskRecord{
		ID:        "imgtask_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		UserID:    owner.UserID,
		APIKeyID:  owner.APIKeyID,
		Status:    ImageTaskStatusProcessing,
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(s.ttl).Unix(),
	}
	if err := s.store.Save(ctx, task, s.ttl); err != nil {
		return nil, ErrImageTaskUnavailable.WithCause(err)
	}
	return imageTaskToPublic(task), nil
}

func (s *ImageTaskService) CreateCanvas(ctx context.Context, owner ImageTaskOwner, groupID int64, id, fingerprint string) (*ImageTask, bool, error) {
	if !s.CanvasEnabled() || groupID <= 0 {
		return nil, false, ErrImageTaskUnavailable
	}
	now := time.Now().UTC()
	task := &ImageTaskRecord{
		ID: id, UserID: owner.UserID, APIKeyID: owner.APIKeyID, CanvasGroup: groupID, Fingerprint: fingerprint,
		Status: ImageTaskStatusProcessing, CreatedAt: now.Unix(), ExpiresAt: now.Add(s.executionTimeout + time.Minute).Unix(),
	}
	if s.Pollable() {
		legacy, err := s.store.Get(ctx, id)
		if err == nil && legacy.CanvasGroup != 0 {
			if legacy.UserID != owner.UserID || legacy.CanvasGroup != groupID {
				return nil, false, ErrImageTaskNotFound
			}
			if legacy.Fingerprint != fingerprint {
				return nil, false, ErrIdempotencyKeyConflict
			}
			return imageTaskToPublic(interruptLegacyCanvasTask(legacy)), false, nil
		}
		if err != nil && !errors.Is(err, ErrImageTaskNotFound) {
			return nil, false, ErrImageTaskUnavailable.WithCause(err)
		}
	}
	task, created, err := s.canvasResults.Create(ctx, task, now.Add(s.ttl))
	if err != nil {
		if errors.Is(err, ErrCanvasImageResultCapacity) {
			return nil, false, err
		}
		return nil, false, ErrImageTaskUnavailable.WithCause(err)
	}
	if task.UserID != owner.UserID || task.CanvasGroup != groupID {
		return nil, false, ErrImageTaskNotFound
	}
	if task.Fingerprint != fingerprint {
		return nil, false, ErrIdempotencyKeyConflict
	}
	return imageTaskToPublic(task), created, nil
}

func (s *ImageTaskService) Get(ctx context.Context, owner ImageTaskOwner, id string) (*ImageTask, error) {
	return s.getOwned(ctx, owner, 0, id)
}

func (s *ImageTaskService) GetCanvas(ctx context.Context, owner ImageTaskOwner, groupID int64, id string) (*ImageTask, error) {
	record, err := s.ownedCanvasTask(ctx, owner, groupID, id)
	if err != nil {
		return nil, err
	}
	task := imageTaskToPublic(record)
	if task.Status != ImageTaskStatusCompleted {
		return task, nil
	}
	result, err := s.canvasResults.Result(ctx, id)
	if errors.Is(err, ErrCanvasImageResultExpired) {
		return nil, err
	}
	if err != nil {
		return nil, ErrImageTaskUnavailable.WithCause(err)
	}
	task.Result = result
	return task, nil
}

func (s *ImageTaskService) AckCanvas(ctx context.Context, owner ImageTaskOwner, groupID int64, id string) error {
	task, err := s.ownedCanvasTask(ctx, owner, groupID, id)
	if err != nil {
		return err
	}
	if task.Status != ImageTaskStatusCompleted || s.canvasResults == nil {
		return ErrImageTaskNotFound
	}
	if err := s.canvasResults.Ack(ctx, id); err != nil {
		return ErrImageTaskUnavailable.WithCause(err)
	}
	return nil
}

func (s *ImageTaskService) CanvasKeyID(ctx context.Context, userID, groupID int64, id string) (int64, error) {
	task, err := s.canvasTask(ctx, userID, groupID, id)
	if err != nil {
		return 0, err
	}
	return task.APIKeyID, nil
}

func (s *ImageTaskService) canvasTask(ctx context.Context, userID, groupID int64, id string) (*ImageTaskRecord, error) {
	if !s.CanvasEnabled() {
		return nil, ErrImageTaskUnavailable
	}
	task, err := s.canvasResults.State(ctx, id)
	if errors.Is(err, ErrImageTaskNotFound) && s.Pollable() {
		task, err = s.load(ctx, id)
		if err == nil {
			task = interruptLegacyCanvasTask(task)
		}
	}
	if err != nil {
		if errors.Is(err, ErrImageTaskNotFound) {
			return nil, ErrImageTaskNotFound
		}
		return nil, ErrImageTaskUnavailable.WithCause(err)
	}
	if groupID <= 0 || task.CanvasGroup != groupID || task.UserID != userID {
		return nil, ErrImageTaskNotFound
	}
	return task, nil
}

func (s *ImageTaskService) ownedCanvasTask(ctx context.Context, owner ImageTaskOwner, groupID int64, id string) (*ImageTaskRecord, error) {
	task, err := s.canvasTask(ctx, owner.UserID, groupID, id)
	if err == nil && task.APIKeyID != owner.APIKeyID {
		return nil, ErrImageTaskNotFound
	}
	return task, err
}

func interruptLegacyCanvasTask(task *ImageTaskRecord) *ImageTaskRecord {
	if task.Status != ImageTaskStatusProcessing {
		return task
	}
	copy := *task
	copy.Status, copy.HTTPStatus = ImageTaskStatusFailed, http.StatusConflict
	copy.Error = imageTaskErrorJSON("canvas_image_interrupted", "生成任务已中断，可能已提交给上游。请先检查用量记录，再决定是否重新生成。")
	return &copy
}

func (s *ImageTaskService) getOwned(ctx context.Context, owner ImageTaskOwner, groupID int64, id string) (*ImageTask, error) {
	task, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	if task.UserID != owner.UserID || task.APIKeyID != owner.APIKeyID || task.CanvasGroup != groupID {
		return nil, ErrImageTaskNotFound
	}
	return imageTaskToPublic(task), nil
}

func (s *ImageTaskService) load(ctx context.Context, id string) (*ImageTaskRecord, error) {
	if s == nil || s.store == nil {
		return nil, ErrImageTaskUnavailable
	}
	task, err := s.store.Get(ctx, strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, ErrImageTaskNotFound) {
			return nil, ErrImageTaskNotFound
		}
		return nil, ErrImageTaskUnavailable.WithCause(err)
	}
	return task, nil
}

func (s *ImageTaskService) Complete(ctx context.Context, id string, statusCode int, result json.RawMessage) error {
	uploader, _ := s.current()
	return s.complete(ctx, id, statusCode, result, uploader)
}

func (s *ImageTaskService) CompleteCanvas(ctx context.Context, id string, status int, result json.RawMessage) error {
	if len(result) > CanvasImageResultMaxBytes {
		return s.FailCanvas(ctx, id, http.StatusBadGateway, imageTaskErrorJSON("api_error", "生成结果超过画布交付大小限制"))
	}
	return s.finishCanvas(ctx, id, ImageTaskStatusCompleted, status, result, nil)
}

func (s *ImageTaskService) FailCanvas(ctx context.Context, id string, status int, taskErr json.RawMessage) error {
	return s.finishCanvas(ctx, id, ImageTaskStatusFailed, status, nil, taskErr)
}

func (s *ImageTaskService) RenewCanvas(ctx context.Context, id string) error {
	return s.canvasResults.Renew(ctx, id)
}

func (s *ImageTaskService) finishCanvas(ctx context.Context, id, state string, status int, result, taskErr json.RawMessage) error {
	task, err := s.canvasResults.State(ctx, id)
	if err != nil {
		return err
	}
	now := time.Now()
	completed := now.Unix()
	task.Status, task.HTTPStatus, task.Error, task.CompletedAt = state, status, taskErr, &completed
	task.ExpiresAt = now.Add(canvasImageResultTTL).Unix()
	return s.canvasResults.Finish(ctx, task, result)
}

func (s *ImageTaskService) complete(ctx context.Context, id string, statusCode int, result json.RawMessage, uploader *ImageResultUploader) error {
	if !json.Valid(result) {
		return s.Fail(ctx, id, http.StatusBadGateway, imageTaskErrorJSON("api_error", "upstream returned a non-JSON image response"))
	}
	if uploader != nil {
		rewritten, err := uploader.Rewrite(ctx, id, result)
		if err != nil {
			// 转存失败不回退存 base64，避免大 blob 撑爆 Redis：直接把任务标记为失败。
			logger.L().Error("image_task.offload_failed", zap.String("task_id", id), zap.Error(err))
			return s.Fail(ctx, id, http.StatusBadGateway, imageTaskErrorJSON("api_error", "failed to store generated image to object storage"))
		}
		result = rewritten
	}
	return s.finish(ctx, id, ImageTaskStatusCompleted, statusCode, result, nil)
}

func (s *ImageTaskService) Fail(ctx context.Context, id string, statusCode int, taskErr json.RawMessage) error {
	if !json.Valid(taskErr) {
		taskErr = imageTaskErrorJSON("api_error", "image generation failed")
	}
	return s.finish(ctx, id, ImageTaskStatusFailed, statusCode, nil, taskErr)
}

func (s *ImageTaskService) finish(ctx context.Context, id, status string, statusCode int, result, taskErr json.RawMessage) error {
	if s == nil || s.store == nil {
		return ErrImageTaskUnavailable
	}
	task, err := s.store.Get(ctx, id)
	if err != nil {
		if errors.Is(err, ErrImageTaskNotFound) {
			return ErrImageTaskNotFound
		}
		return ErrImageTaskUnavailable.WithCause(err)
	}
	now := time.Now().UTC()
	completedAt := now.Unix()
	task.Status = status
	task.HTTPStatus = statusCode
	task.Result = result
	task.Error = taskErr
	task.CompletedAt = &completedAt
	task.ExpiresAt = now.Add(s.ttl).Unix()
	if err := s.store.Save(ctx, task, s.ttl); err != nil {
		return ErrImageTaskUnavailable.WithCause(err)
	}
	return nil
}

func imageTaskToPublic(task *ImageTaskRecord) *ImageTask {
	if task == nil {
		return nil
	}
	return &ImageTask{
		ID:          task.ID,
		TaskID:      task.ID,
		Object:      "image.generation.task",
		Status:      task.Status,
		HTTPStatus:  task.HTTPStatus,
		ImageURL:    firstImageTaskURL(task.Result),
		Result:      task.Result,
		Error:       task.Error,
		CreatedAt:   task.CreatedAt,
		CompletedAt: task.CompletedAt,
		ExpiresAt:   task.ExpiresAt,
	}
}

func firstImageTaskURL(result json.RawMessage) string {
	if len(result) == 0 || !json.Valid(result) {
		return ""
	}
	var response struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if json.Unmarshal(result, &response) != nil || len(response.Data) == 0 {
		return ""
	}
	return strings.TrimSpace(response.Data[0].URL)
}

func imageTaskErrorJSON(errorType, message string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"type": errorType, "message": message})
	return data
}
