package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/shopspring/decimal"
)

const SeedanceArkTasksPath = "/contents/generations/tasks"
const SeedanceArkDownloadPath = "/v1/seedance/download/"
const seedanceArkDownloadLifetime = 24 * time.Hour

func (s *SeedanceService) ArkDownloadURL(ctx context.Context, task *SeedanceTask, requestHost string) (string, error) {
	secret := s.arkDownloadSecret()
	if secret == "" || task.Status != "completed" || task.CompletedAt.IsZero() {
		return "", ErrSeedanceUnavailable
	}
	var base string
	if s.gateway.settingService != nil && s.gateway.settingService.settingRepo != nil {
		value, err := s.gateway.settingService.settingRepo.GetValue(ctx, SettingKeyAPIBaseURL)
		if err == nil {
			base = strings.TrimSpace(value)
		}
	}
	if base == "" {
		base = (&url.URL{Scheme: "https", Host: requestHost}).String()
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "https" || config.ValidateAbsoluteHTTPURL(base) != nil || parsed.User != nil || parsed.ForceQuery || parsed.RawQuery != "" {
		return "", ErrSeedanceUnavailable
	}
	return strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1") + arkDownloadPath(secret, task.ID, task.CompletedAt.Add(seedanceArkDownloadLifetime)), nil
}

func IsSeedanceVideoUsage(record *UsageLog) bool {
	return record != nil && record.VideoCount > 0 && record.BillingMode != nil &&
		*record.BillingMode == string(BillingModeVideo) && IsSeedanceTaskID(record.RequestID)
}

func (s *SeedanceService) UsageVideoDownloadPath(ctx context.Context, record *UsageLog) (string, error) {
	secret := s.arkDownloadSecret()
	if secret == "" {
		return "", ErrSeedanceNotFound
	}
	task, err := s.settledUsageVideoTask(ctx, record)
	if err != nil {
		return "", err
	}
	return arkDownloadPath(secret, task.ID, time.Now().Add(5*time.Minute)), nil
}

type SeedanceUsageCostDetails struct {
	PricePerSecond        string `json:"price_per_second"`
	PricePerVideo         string `json:"price_per_video,omitempty"`
	ReferenceVideoSeconds string `json:"reference_video_seconds"`
	BillableSeconds       string `json:"billable_seconds"`
}

func (s *SeedanceService) UsageVideoCostDetails(ctx context.Context, record *UsageLog) (*SeedanceUsageCostDetails, error) {
	task, err := s.settledUsageVideoTask(ctx, record)
	if err != nil {
		return nil, err
	}
	if task.Usage == nil {
		return nil, ErrSeedanceNotFound
	}
	reference, err := decimal.NewFromString(task.Usage.ReferenceSeconds.String())
	if err != nil {
		return nil, err
	}
	if task.ReferenceVideoPrice != nil {
		return &SeedanceUsageCostDetails{
			PricePerVideo: task.Price.String(), PricePerSecond: task.ReferenceVideoPrice.String(),
			ReferenceVideoSeconds: reference.String(), BillableSeconds: reference.String(),
		}, nil
	}
	return &SeedanceUsageCostDetails{
		PricePerSecond:        task.Price.String(),
		ReferenceVideoSeconds: reference.String(),
		BillableSeconds:       decimal.NewFromInt(int64(task.Usage.Seconds)).Add(reference).String(),
	}, nil
}

func (s *SeedanceService) settledUsageVideoTask(ctx context.Context, record *UsageLog) (*SeedanceTask, error) {
	if s == nil || s.store == nil || !IsSeedanceVideoUsage(record) || !seedanceProviderID.MatchString(record.RequestID) {
		return nil, ErrSeedanceNotFound
	}
	task, err := s.store.Get(ctx, record.RequestID)
	if err != nil {
		return nil, err
	}
	if task == nil || task.ID != record.RequestID || task.UserID != record.UserID || task.KeyID != record.APIKeyID ||
		task.AccountID != record.AccountID || task.Status != "completed" || task.CompletedAt.IsZero() {
		return nil, ErrSeedanceNotFound
	}
	return task, nil
}

func arkDownloadPath(secret, id string, expiry time.Time) string {
	expires := expiry.Unix()
	query := url.Values{"expires": {strconv.FormatInt(expires, 10)}, "token": {arkDownloadSignature(secret, id, expires)}}
	return SeedanceArkDownloadPath + id + "?" + query.Encode()
}

func (s *SeedanceService) GetArkDownload(ctx context.Context, id, expiry, signature string) (*SeedanceTask, error) {
	secret := s.arkDownloadSecret()
	expires, err := strconv.ParseInt(expiry, 10, 64)
	if secret == "" || err != nil || expires <= time.Now().Unix() || len(signature) != 43 ||
		!IsSeedanceTaskID(id) || !seedanceProviderID.MatchString(id) ||
		!hmac.Equal([]byte(signature), []byte(arkDownloadSignature(secret, id, expires))) {
		return nil, ErrSeedanceNotFound
	}
	task, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if task == nil || task.Status != "completed" || task.CompletedAt.IsZero() {
		return nil, ErrSeedanceNotFound
	}
	return task, nil
}

func (s *SeedanceService) arkDownloadSecret() string {
	if s == nil || s.gateway == nil || s.gateway.cfg == nil {
		return ""
	}
	return s.gateway.cfg.JWT.Secret
}

func arkDownloadSignature(secret, id string, expires int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "seedance-ark-download/v1\n%s\n%d", id, expires)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func translateSeedanceArkRequest(body []byte, idempotencyKey string) ([]byte, error) {
	var input map[string]json.RawMessage
	if err := json.Unmarshal(body, &input); err != nil || input == nil {
		return nil, errors.New("expected a JSON object")
	}
	model, ok := seedanceString(input["model"])
	model = strings.TrimSpace(model)
	if !ok || model == "" {
		return nil, errors.New("model is required")
	}
	output := map[string]json.RawMessage{
		"model": seedanceJSON(model), "duration": seedanceJSON(5),
		"resolution": seedanceJSON("720p"), "aspect_ratio": seedanceJSON("adaptive"),
	}
	for field, value := range input {
		switch field {
		case "model", "content":
		case "duration", "resolution", "reference_video_seconds":
			output[field] = value
		case "ratio":
			output["aspect_ratio"] = value
		case "generate_audio":
			output["enable_audio"] = value
		case "output_format":
			if format, ok := seedanceString(value); !ok || format != "mp4" {
				return nil, errors.New("only output_format=mp4 is supported for this model")
			}
		case "omni_reference_task_type":
			if taskType, ok := seedanceString(value); !ok || taskType != "auto" {
				return nil, errors.New("only omni_reference_task_type=auto is supported for this model")
			}
		case "return_last_frame", "draft":
			if string(value) != "false" {
				return nil, fmt.Errorf("%s must be false for this model", field)
			}
		case "metadata":
			output[field] = value
		default:
			return nil, fmt.Errorf("unsupported Ark option %q for this model", field)
		}
	}
	if idempotencyKey != "" {
		if raw := output["metadata"]; raw != nil {
			var metadata map[string]json.RawMessage
			if json.Unmarshal(raw, &metadata) != nil || metadata == nil || len(metadata) > 1 {
				return nil, errors.New("invalid metadata")
			}
			if len(metadata) == 1 {
				value, ok := seedanceString(metadata["client_request_id"])
				if !ok || value != idempotencyKey {
					return nil, errors.New("Idempotency-Key and metadata.client_request_id must agree")
				}
			}
		}
		output["metadata"] = seedanceJSON(map[string]string{"client_request_id": idempotencyKey})
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(input["content"], &items) != nil || len(items) == 0 {
		return nil, errors.New("content must be a non-empty array")
	}
	var texts []string
	references := map[string][]map[string]string{}
	for _, item := range items {
		kind, _ := seedanceString(item["type"])
		if kind == "text" {
			text, ok := seedanceString(item["text"])
			if !ok || len(item) != 2 {
				return nil, errors.New("invalid Ark text content")
			}
			texts = append(texts, text)
			continue
		}
		media, ok := strings.CutSuffix(kind, "_url")
		if !ok || (media != "image" && media != "video" && media != "audio") {
			return nil, errors.New("unsupported Ark content type")
		}
		var source map[string]json.RawMessage
		if json.Unmarshal(item[kind], &source) != nil || len(source) != 1 {
			return nil, errors.New("invalid Ark media content")
		}
		value, ok := seedanceString(source["url"])
		if !ok || value == "" {
			return nil, errors.New("Ark media URL is required")
		}
		role := "reference_" + media
		if raw := item["role"]; raw != nil {
			role, ok = seedanceString(raw)
			if !ok || len(item) != 3 {
				return nil, errors.New("invalid Ark media role")
			}
		} else if len(item) != 2 {
			return nil, errors.New("unsupported Ark media content field")
		} else if media == "image" {
			role = "first_frame"
		}
		ref := map[string]string{kind: value}
		if strings.HasPrefix(value, "asset://") {
			return nil, errors.New("NewAPI requires an HTTP(S) URL or inline media instead of asset://")
		}
		switch {
		case role == "reference_"+media:
			field := role + "s"
			references[field] = append(references[field], ref)
		case media == "image" && (role == "first_frame" || role == "last_frame"):
			if output[role] != nil {
				return nil, fmt.Errorf("only one %s is supported", role)
			}
			output[role] = seedanceJSON(ref)
		default:
			return nil, errors.New("unsupported Ark media role")
		}
	}
	if (output["first_frame"] != nil || output["last_frame"] != nil) && len(references) > 0 {
		return nil, errors.New("frame inputs cannot be mixed with reference media")
	}
	for field, refs := range references {
		output[field] = seedanceJSON(refs)
	}
	output["prompt"] = seedanceJSON(strings.Join(texts, "\n"))
	return json.Marshal(output)
}

func (t *SeedanceTask) AspectRatio() string {
	for index, size := range seedanceSizes[t.Resolution] {
		if size == t.Size {
			return seedanceRatios[index]
		}
	}
	return ""
}
