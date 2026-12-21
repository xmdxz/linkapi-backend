package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"
)

func (s *SeedanceService) pollDue(ctx context.Context) {
	ids, err := s.store.Due(ctx, time.Now(), 16)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("Could not read Seedance polling queue")
		}
		return
	}
	var workers sync.WaitGroup
	for _, id := range ids {
		workers.Go(func() {
			if err := s.poll(ctx, id); err != nil && ctx.Err() == nil {
				var dbErr interface{ SQLState() string }
				code := ""
				if errors.As(err, &dbErr) {
					code = dbErr.SQLState()
				}
				slog.Warn("Could not advance Seedance task", "task_id", id, "sql_state", code)
			}
		})
	}
	workers.Wait()
}

func (s *SeedanceService) poll(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	release, err := s.store.Lease(ctx, id, 40*time.Second)
	if err != nil || release == nil {
		return err
	}
	defer release()
	task, err := s.store.Get(ctx, id)
	if err != nil || task == nil {
		return err
	}

	submissionError := s.hasPendingSubmissionError(task)
	if submissionError && s.ops.RecordError(ctx, task.upstreamSubmissionErrorLog()) == nil {
		task.SubmissionFailure.Recorded = true
	}
	next := time.Now().Add(seedancePollDelay)
	switch task.Status {
	case "submitting":
		if time.Since(task.CreatedAt) < seedanceSubmissionTimeout+time.Minute {
			return nil
		}
		response := seedanceResponse{errorMessage: "提交响应未保存，需核对上游是否已受理。"}
		return s.store.Update(ctx, task, s.markSubmissionUncertain(task, response, 0))
	case "settling":
		return s.settle(ctx, task)
	case "failed", "cancelled":
		return s.recordUpstreamFailure(ctx, task)
	case "queued", "in_progress", "metering_pending", "needs_review", "query_blocked", "submission_unknown":
		if task.UpstreamID == "" {
			return s.store.Update(ctx, task, s.nextSubmissionErrorAttempt(task))
		}
	default:
		if submissionError {
			return s.store.Update(ctx, task, s.nextSubmissionErrorAttempt(task))
		}
		return nil
	}

	queryCtx, cancelQuery := context.WithTimeout(ctx, 15*time.Second)
	account, err := s.boundAccount(queryCtx, task)
	if err != nil {
		cancelQuery()
		return s.store.Update(ctx, task, next)
	}
	response, code, err := s.jsonRequest(queryCtx, account, task.BaseURL+"/v1/videos/"+task.UpstreamID, http.MethodGet, nil)
	cancelQuery()
	if err != nil || code < 200 || code >= 300 ||
		((response.ID != "" || response.TaskID != "") && response.ID != task.UpstreamID && response.TaskID != task.UpstreamID) {
		return s.store.Update(ctx, task, next)
	}
	status := response.taskStatus()
	switch status {
	case "queued", "pending":
		task.Status = "queued"
		task.Failure = nil
	case "processing", "in_progress":
		task.Status = "in_progress"
		task.Failure = nil
	case "submission_unknown", "needs_review", "query_blocked":
		task.Status = status
		failure := response.upstreamFailure(code)
		task.Failure = nil
		if failure.Message != "" || failure.Code != "" {
			task.Failure = &failure
		}
	case "failed", "cancelled":
		next = s.markUpstreamFailure(task, response, status, code)
		return s.store.Update(ctx, task, next)
	case "completed":
		if usage := response.finalUsage(task.ReferenceVideos, task.UpstreamModel); usage != nil {
			for _, size := range seedanceSizes[task.Resolution] {
				if response.Size == size {
					task.Size = size
					break
				}
			}
			task.Usage = usage
			task.Status = "settling"
			task.Progress = 99
			task.CompletedAt = time.Now().UTC()
			return s.store.Update(ctx, task, time.Now())
		}
		task.Status = "metering_pending"
		task.Failure = nil
		task.Progress = 99
		if time.Since(task.CreatedAt) > seedancePendingMeteringAge {
			task.Status = "needs_review"
			next = time.Now().Add(time.Minute)
		}
		return s.store.Update(ctx, task, next)
	default:
		return s.store.Update(ctx, task, next)
	}

	raw := string(response.Progress)
	if value, ok := seedanceString(response.Progress); ok {
		raw = strings.TrimSuffix(value, "%")
	}
	if progress, err := strconv.ParseFloat(raw, 64); err == nil && progress >= 0 && progress < 100 && int(progress) > task.Progress {
		task.Progress = int(progress)
	}
	return s.store.Update(ctx, task, next)
}

func (s *SeedanceService) settle(ctx context.Context, task *SeedanceTask) error {
	if task.Usage == nil {
		return ErrSeedanceUnavailable
	}
	reference, err := decimal.NewFromString(task.Usage.ReferenceSeconds.String())
	if err != nil {
		return err
	}
	if task.UpstreamModel == HappyWanPerVideoModel &&
		(task.ReferenceVideoPrice == nil || task.SupplierPrice == nil || task.SupplierReferenceVideoPrice == nil) {
		return ErrSeedanceUnavailable
	}
	if task.UpstreamModel == Seedance26Model && task.SupplierPrice == nil {
		return ErrSeedance26CostMissing
	}
	sale := (seedanceVideoPrice{task.Price, task.ReferenceVideoPrice}).total(task.Usage.Seconds, reference)
	supplierPrice := seedanceCost[task.Resolution]
	if task.SupplierPrice != nil {
		supplierPrice = *task.SupplierPrice
	}
	supplierCost := (seedanceVideoPrice{supplierPrice, task.SupplierReferenceVideoPrice}).total(task.Usage.Seconds, reference)
	total := seedanceMoney(sale)
	actual := seedanceMoney(sale.Mul(task.Rate))
	accountCost := seedanceMoney(supplierCost)
	accountQuota := seedanceMoney(supplierCost.Mul(decimal.NewFromFloat(task.AccountRate)))
	model := task.RequestedModel()

	cmd := &UsageBillingCommand{
		RequestID: task.ID, APIKeyID: task.KeyID, UserID: task.UserID, AccountID: task.AccountID,
		RequestPayloadHash: task.PayloadHash, AccountType: AccountTypeAPIKey, Model: model,
		MediaType: "video", BillingType: BillingTypeBalance, BalanceCost: actual,
	}
	if task.SubscriptionID != nil {
		cmd.BillingType, cmd.SubscriptionID = BillingTypeSubscription, task.SubscriptionID
		cmd.SubscriptionCost, cmd.BalanceCost = actual, 0
	}
	if task.HasKeyQuota {
		cmd.APIKeyQuotaCost = actual
	}
	if task.HasKeyRateLimits {
		cmd.APIKeyRateLimitCost = actual
	}
	if task.HasAccountQuota {
		cmd.AccountQuotaCost = accountQuota
	}
	route, mode := "/v1/videos", string(BillingModeVideo)
	inbound := task.InboundEndpoint
	if inbound == "" {
		inbound = route
	}
	multiplier, _ := task.Rate.Float64()
	log := &UsageLog{
		RequestID: task.ID, APIKeyID: task.KeyID, UserID: task.UserID, AccountID: task.AccountID,
		Model: model, RequestedModel: model, GroupID: &task.GroupID, SubscriptionID: task.SubscriptionID,
		TotalCost: total, ActualCost: actual, RateMultiplier: multiplier, AccountRateMultiplier: &task.AccountRate,
		AccountStatsCost: &accountCost, BillingType: cmd.BillingType, BillingMode: &mode, RequestType: RequestTypeSync,
		VideoCount: 1, VideoResolution: &task.Resolution, VideoDurationSeconds: &task.Usage.Seconds,
		InboundEndpoint: &inbound, UpstreamEndpoint: &route, IPAddress: optionalTrimmedStringPtr(task.ClientIP), CreatedAt: task.CompletedAt,
	}
	if task.UpstreamModel != "" && task.UpstreamModel != model {
		log.UpstreamModel = &task.UpstreamModel
	}
	if !task.CreatedAt.IsZero() && task.CompletedAt.After(task.CreatedAt) {
		durationMs := int(task.CompletedAt.Sub(task.CreatedAt).Milliseconds())
		log.DurationMs = &durationMs
	}
	result, err := s.billing.ApplyWithUsageLog(ctx, cmd, log)
	if err != nil {
		_ = s.store.Update(ctx, task, time.Now().Add(10*time.Second))
		return err
	}

	if result.Applied {
		recordUserPlatformQuotaUsage(ctx, &postUsageBillingParams{
			User: &User{ID: task.UserID}, Cost: &CostBreakdown{ActualCost: actual},
			IsSubscriptionBill: task.SubscriptionID != nil, Platform: task.QuotaPlatform,
		}, s.gateway.billingDeps())
		if s.gateway.deferredService != nil {
			s.gateway.deferredService.ScheduleLastUsedUpdate(task.AccountID)
		}
	}

	// Invalidations are safe to repeat after a restart between the database
	// commit and the final Redis transition.
	cache := s.gateway.billingCacheService
	if cache != nil {
		if task.SubscriptionID != nil {
			err = cache.InvalidateSubscription(ctx, task.UserID, task.GroupID)
		} else {
			err = cache.InvalidateUserBalance(ctx, task.UserID)
		}
		if err != nil {
			return err
		}
		if task.HasKeyRateLimits {
			if err := cache.InvalidateAPIKeyRateLimit(ctx, task.KeyID); err != nil {
				return err
			}
		}
	}
	s.keys.InvalidateAuthCacheByUserID(ctx, task.UserID)
	task.Status, task.Progress = "completed", 100
	return s.store.Update(ctx, task, s.nextSubmissionErrorAttempt(task))
}

func seedanceMoney(amount decimal.Decimal) float64 {
	value, _ := amount.Round(UsageBillingMonetaryScale).Float64()
	return value
}
