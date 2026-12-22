package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

var (
	ErrSeedanceNotFound         = errors.New("video not found")
	ErrSeedanceUnavailable      = errors.New("Video generation is temporarily unavailable")
	ErrSeedanceForbidden        = errors.New("Video generation is unavailable for this group")
	ErrSeedanceQuota            = errors.New("insufficient available balance or quota for this video")
	ErrSeedanceConflict         = errors.New("request identifier already used with different inputs")
	ErrSeedanceTooLarge         = errors.New("video request exceeds 64 MiB")
	ErrSeedanceNotReady         = errors.New("video content is not ready")
	ErrSeedanceModelUnsupported = errors.New("model is not supported by the configured video upstream account")
	ErrSeedanceInvalidRequest   = errors.New("invalid video request")
	ErrHappyWanCostMissing      = errors.New("configure account costs for this HappyWan model and resolution")
	ErrSeedance26CostMissing    = errors.New("configure account costs for Seedance 2.6 and this resolution")
	ErrSeedancePriceMissing     = errors.New("configure video pricing for this model and resolution in the channel")
)

const (
	seedancePollDelay          = 5 * time.Second
	seedanceSubmissionTimeout  = 60 * time.Second
	seedancePendingMeteringAge = 30 * time.Minute
)

var seedanceCost = map[string]decimal.Decimal{
	"480p": decimal.New(30, -2), "720p": decimal.New(55, -2), "1080p": decimal.New(110, -2),
}

func seedanceDefaultSupplierPrice(model, resolution string) decimal.Decimal {
	if model == Seedance26Model {
		return decimal.Zero // Seedance 2.6 requires explicit account cost rules
	}
	switch seedanceModelFamily(model) {
	case HappyWanModel:
		return decimal.Zero // happywan must use explicit account cost rules
	case seedanceStandard:
		switch resolution {
		case "480p":
			return decimal.New(13, -2)
		case "720p":
			return decimal.New(26, -2)
		}
	case seedanceFast:
		switch resolution {
		case "480p":
			return decimal.New(6, -2)
		case "720p":
			return decimal.New(8, -2)
		}
	default:
		return seedanceCost[resolution]
	}
	return decimal.Zero
}

type SeedanceTask struct {
	ID                          string
	UpstreamID                  string
	BaseURL                     string
	Model                       string
	UpstreamModel               string
	PayloadHash                 string
	ClientRequestID             string
	UserID                      int64
	KeyID                       int64
	GroupID                     int64
	AccountID                   int64
	SubscriptionID              *int64
	QuotaPlatform               string
	HasKeyQuota                 bool
	HasKeyRateLimits            bool
	HasAccountQuota             bool
	Price                       decimal.Decimal
	SupplierPrice               *decimal.Decimal `json:",omitempty"`
	ReferenceVideoPrice         *decimal.Decimal `json:",omitempty"`
	SupplierReferenceVideoPrice *decimal.Decimal `json:",omitempty"`
	Rate                        decimal.Decimal
	AccountRate                 float64
	ReservedUnits               int64
	ReferenceVideos             int
	Resolution                  string
	InboundEndpoint             string
	ClientIP                    string `json:",omitempty"`
	Size                        string
	Seconds                     int
	Status                      string
	Progress                    int
	Usage                       *SeedanceUsage
	CreatedAt                   time.Time
	CompletedAt                 time.Time
	Failure                     *seedanceFailure `json:",omitempty"`
	Revision                    uint64

	SubmissionFailure *seedanceSubmissionFailure `json:",omitempty"`
}

func (t *SeedanceTask) RequestedModel() string {
	if t.Model != "" {
		return t.Model
	}
	return SeedanceModel
}

type SeedanceTaskStore interface {
	Get(context.Context, string) (*SeedanceTask, error)
	Create(context.Context, *SeedanceTask, time.Time, func(context.Context, map[string]int64) error) (*SeedanceTask, error)
	Update(context.Context, *SeedanceTask, time.Time) error
	Due(context.Context, time.Time, int64) ([]string, error)
	Lease(context.Context, string, time.Duration) (func(), error)
}

type SeedanceBillingRepository interface {
	ApplyWithUsageLog(context.Context, *UsageBillingCommand, *UsageLog) (*UsageBillingApplyResult, error)
}

type SeedanceService struct {
	gateway *OpenAIGatewayService
	keys    *APIKeyService
	store   SeedanceTaskStore
	billing SeedanceBillingRepository
	ops     seedanceErrorRecorder
	stop    context.CancelFunc
	done    chan struct{}
}

func NewSeedanceService(gateway *OpenAIGatewayService, keys *APIKeyService, store SeedanceTaskStore, billing SeedanceBillingRepository) *SeedanceService {
	return &SeedanceService{gateway: gateway, keys: keys, store: store, billing: billing}
}

func (s *SeedanceService) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	s.stop, s.done = cancel, make(chan struct{})
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			s.pollDue(ctx)
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
	}()
}

func (s *SeedanceService) Stop() {
	if s != nil && s.stop != nil {
		s.stop()
		<-s.done
	}
}

func IsSeedanceTaskID(id string) bool {
	return strings.HasPrefix(id, SeedanceTaskPrefix)
}

func (s *SeedanceService) Get(ctx context.Context, id string, key *APIKey) (*SeedanceTask, error) {
	if s == nil || !IsSeedanceTaskID(id) || !seedanceProviderID.MatchString(id) {
		return nil, ErrSeedanceNotFound
	}
	task, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if task == nil || task.UserID != key.UserID || task.KeyID != key.ID || valueOrZero(key.GroupID) != task.GroupID {
		return nil, ErrSeedanceNotFound
	}
	return task, nil
}

func (s *SeedanceService) CanvasTaskKeyID(ctx context.Context, id string, userID, groupID int64) (int64, error) {
	if s == nil || !IsSeedanceTaskID(id) || !seedanceProviderID.MatchString(id) {
		return 0, ErrSeedanceNotFound
	}
	task, err := s.store.Get(ctx, id)
	if err != nil {
		return 0, err
	}
	if task == nil || task.UserID != userID || task.GroupID != groupID || task.KeyID <= 0 {
		return 0, ErrSeedanceNotFound
	}
	return task.KeyID, nil
}

// Reconcile attaches the upstream task verified against the original metadata
// request ID, or releases the reservation after a verified rejection.
func (s *SeedanceService) Reconcile(ctx context.Context, id, upstreamID string, rejected bool) (*SeedanceTask, error) {
	if s == nil || !IsSeedanceTaskID(id) || !seedanceProviderID.MatchString(id) {
		return nil, ErrSeedanceNotFound
	}
	task, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, ErrSeedanceNotFound
	}
	if task.Status != "submission_unknown" || task.UpstreamID != "" {
		return nil, ErrSeedanceConflict
	}
	if rejected {
		task.Status = "failed"
		task.CompletedAt = time.Now().UTC()
		return task, s.store.Update(ctx, task, s.nextSubmissionErrorAttempt(task))
	}
	if !seedanceProviderID.MatchString(upstreamID) {
		return nil, ErrSeedanceNotFound
	}
	task.UpstreamID = upstreamID
	task.Status = "queued"
	return task, s.store.Update(ctx, task, time.Now())
}

func (s *SeedanceService) Submit(ctx context.Context, key *APIKey, sub *UserSubscription, req *SeedanceRequest, selected *Account, routingModel string) (*SeedanceTask, error) {
	if key == nil || key.Group == nil || key.GroupID == nil || !GroupAllowsImageGeneration(key.Group) {
		return nil, ErrSeedanceForbidden
	}
	id := SeedanceTaskPrefix + uuid.NewString()
	if req.ClientRequestID != "" {
		sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s", key.ID, req.ClientRequestID))
		// usage_logs.request_id is limited to 64 characters.
		id = SeedanceTaskPrefix + hex.EncodeToString(sum[:24])
	}
	req.fields["metadata"] = seedanceJSON(map[string]string{"client_request_id": id})
	body, err := json.Marshal(req.fields)
	if err != nil {
		return nil, err
	}
	if len(body) > SeedanceBodyLimit {
		return nil, ErrSeedanceTooLarge
	}
	payloadHash := HashUsageRequestPayload(body)
	if !req.ReferenceSecondsEstimate.IsZero() {
		payloadHash = HashUsageRequestPayload([]byte(payloadHash + ":" + req.ReferenceSecondsEstimate.String()))
	}
	if existing, err := s.store.Get(ctx, id); existing != nil || err != nil {
		return seedanceReplay(existing, err, key, payloadHash)
	}

	if !selected.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceNewAPI) {
		return nil, ErrSeedanceUnavailable
	}
	account, base, err := s.account(ctx, selected.ID)
	if err != nil || !account.IsSchedulable() || !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedanceNewAPI) ||
		!s.gateway.openAIAccountMatchesSchedulingGroup(account, key.GroupID) {
		return nil, ErrSeedanceUnavailable
	}
	if !account.IsModelSupported(routingModel) {
		return nil, ErrSeedanceModelUnsupported
	}
	upstreamModel := account.GetMappedModel(routingModel)
	if IsDirectHappyWanModel(upstreamModel) && account.GetModelMapping()[upstreamModel] != upstreamModel {
		return nil, ErrSeedanceModelUnsupported
	}
	if err := req.validateUpstreamModel(upstreamModel); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSeedanceInvalidRequest, err)
	}
	if current, _ := seedanceString(req.fields["model"]); upstreamModel != current {
		req.fields["model"] = seedanceJSON(upstreamModel)
		body, err = json.Marshal(req.fields)
		if err != nil {
			return nil, err
		}
		if len(body) > SeedanceBodyLimit {
			return nil, ErrSeedanceTooLarge
		}
	}
	price, err := s.channelPrice(ctx, *key.GroupID, req.Model, routingModel, upstreamModel, req.Resolution)
	if err != nil {
		return nil, err
	}
	supplierPrice, err := s.supplierPrice(ctx, key.Group.ID, account, upstreamModel, req.Resolution, price.base)
	if err != nil {
		return nil, err
	}
	baseRate := s.gateway.ResolveUserGroupRateMultiplier(ctx, key.UserID, key.Group.ID, key.Group.RateMultiplier)
	rate := resolveVideoRateMultiplier(key, baseRate)
	if rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return nil, ErrSeedanceUnavailable
	}
	task := &SeedanceTask{
		ID: id, BaseURL: base, Model: req.Model, UpstreamModel: upstreamModel, PayloadHash: payloadHash, ClientRequestID: req.ClientRequestID,
		UserID: key.UserID, KeyID: key.ID, GroupID: key.Group.ID, AccountID: account.ID, QuotaPlatform: QuotaPlatform(ctx, key),
		Price: price.base, SupplierPrice: &supplierPrice.base, ReferenceVideoPrice: price.reference,
		SupplierReferenceVideoPrice: supplierPrice.reference, Rate: decimal.NewFromFloat(rate), AccountRate: account.BillingRateMultiplier(),
		HasAccountQuota: account.HasAnyQuotaLimit(), ReferenceVideos: req.ReferenceVideos,
		Resolution: req.Resolution, InboundEndpoint: req.InboundEndpoint, ClientIP: req.ClientIP, Size: req.Size, Seconds: req.Seconds, CreatedAt: time.Now().UTC(), Status: "submitting",
	}
	if key.Group.IsSubscriptionType() {
		if sub == nil {
			return nil, ErrSeedanceQuota
		}
		task.SubscriptionID = &sub.ID
	}
	reservedCost := price.total(req.Seconds, req.ReferenceSecondsEstimate)
	units := reservedCost.Mul(task.Rate).Shift(UsageBillingMonetaryScale).Ceil()
	if units.GreaterThan(decimal.NewFromInt(math.MaxInt64)) {
		return nil, ErrSeedanceUnavailable
	}
	task.ReservedUnits = units.IntPart()
	existing, err := s.store.Create(ctx, task, task.CreatedAt.Add(seedanceSubmissionTimeout+time.Minute),
		func(ctx context.Context, pending map[string]int64) error {
			return s.checkReservation(ctx, task, pending)
		})
	if existing != nil || err != nil {
		return seedanceReplay(existing, err, key, payloadHash)
	}

	// Finish persisting the provider response even if the receiving client
	// disconnects after the POST starts.
	submitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seedanceSubmissionTimeout)
	response, status, err := s.jsonRequest(submitCtx, account, base+"/v1/videos", http.MethodPost, body)
	cancel()
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelSave()
	next := s.applySubmissionResponse(task, response, status, err)
	var saveErr error
	for range 3 {
		saveErr = s.store.Update(saveCtx, task, next)
		if saveErr == nil || errors.Is(saveErr, ErrSeedanceConflict) || saveCtx.Err() != nil {
			break
		}
	}
	if saveErr != nil {
		if errors.Is(saveErr, ErrSeedanceConflict) && task.UpstreamID != "" {
			task.UpstreamID = ""
			next := s.markSubmissionUncertain(task, response, status)
			if err := s.store.Update(saveCtx, task, next); err == nil {
				return task, nil
			}
		}
		slog.Error("Could not persist Seedance submission result", "task_id", task.ID, "account_id", task.AccountID)
		// The durable submitting record already exposes the same local ID and
		// prevents another POST. Preserve that record for reconciliation.
		return s.Get(saveCtx, id, key)
	}
	return task, nil
}

func (s *SeedanceService) applySubmissionResponse(task *SeedanceTask, response seedanceResponse, status int, err error) time.Time {
	if err == nil && status >= 200 && status < 300 {
		for _, id := range []string{response.ID, response.TaskID} {
			if seedanceProviderID.MatchString(id) {
				task.UpstreamID = id
				break
			}
		}
		taskStatus := response.taskStatus()
		switch taskStatus {
		case "failed", "cancelled":
			return s.markSubmissionFailure(task, response, taskStatus, status, time.Time{})
		case "submission_unknown", "needs_review", "query_blocked":
			if task.UpstreamID != "" {
				return s.markSubmissionFailure(task, response, taskStatus, status, time.Now().Add(seedancePollDelay))
			}
		}
		if task.UpstreamID != "" {
			task.Status = "queued"
			return time.Now().Add(seedancePollDelay)
		}
	}
	if response.submissionRejected(status) {
		return s.markSubmissionFailure(task, response, "failed", status, time.Time{})
	}
	if status == 0 && err != nil {
		response.errorMessage = sanitizeStreamError(err)
	}
	return s.markSubmissionUncertain(task, response, status)
}

type seedanceVideoPrice struct {
	base      decimal.Decimal  // per generation second, or per video when reference is set
	reference *decimal.Decimal // optional separate price for each reference video second
}

func (p seedanceVideoPrice) total(generationSeconds int, referenceSeconds decimal.Decimal) decimal.Decimal {
	if p.reference != nil {
		return p.base.Add(referenceSeconds.Mul(*p.reference))
	}
	return decimal.NewFromInt(int64(generationSeconds)).Add(referenceSeconds).Mul(p.base)
}

func (s *SeedanceService) channelPrice(ctx context.Context, groupID int64, requested, mapped, upstream, resolution string) (seedanceVideoPrice, error) {
	channels := s.gateway.channelService
	if channels == nil {
		return seedanceVideoPrice{}, ErrSeedancePriceMissing
	}
	billingModel := upstream
	switch channels.ResolveChannelMapping(ctx, groupID, requested).BillingModelSource {
	case BillingModelSourceRequested:
		billingModel = requested
	case BillingModelSourceChannelMapped:
		if mapped != "" && mapped != requested {
			billingModel = mapped
		}
	}
	return seedanceVideoPricing(channels.GetChannelModelPricing(ctx, groupID, billingModel), upstream, resolution)
}

func positiveSeedancePrice(price *float64) bool {
	return price != nil && *price > 0 && !math.IsInf(*price, 0)
}

func seedanceVideoTierPrice(pricing *ChannelModelPricing, resolution string, requireTier bool) (decimal.Decimal, error) {
	if pricing == nil || pricing.BillingMode != BillingModeVideo {
		return decimal.Zero, ErrSeedancePriceMissing
	}
	price := pricing.PerRequestPrice
	if tier := pricing.GetTierByLabel(resolution); tier != nil && tier.PerRequestPrice != nil {
		price = tier.PerRequestPrice
	} else if requireTier {
		return decimal.Zero, ErrSeedancePriceMissing
	}
	if !positiveSeedancePrice(price) {
		return decimal.Zero, ErrSeedancePriceMissing
	}
	return decimal.NewFromFloat(*price), nil
}

func seedanceVideoPricing(pricing *ChannelModelPricing, model, resolution string) (seedanceVideoPrice, error) {
	base, err := seedanceVideoTierPrice(pricing, resolution, IsDirectHappyWanModel(model) || model == Seedance26Model)
	if err != nil {
		return seedanceVideoPrice{}, err
	}
	price := seedanceVideoPrice{base: base}
	if model == HappyWanPerVideoModel {
		tier := pricing.GetTierByLabel(resolution) // guaranteed present by seedanceVideoTierPrice
		if !positiveSeedancePrice(tier.ReferenceVideoPerSecondPrice) {
			return seedanceVideoPrice{}, ErrSeedancePriceMissing
		}
		value := decimal.NewFromFloat(*tier.ReferenceVideoPerSecondPrice)
		price.reference = &value
	}
	return price, nil
}

func (s *SeedanceService) supplierPrice(ctx context.Context, groupID int64, account *Account, model, resolution string, salePrice decimal.Decimal) (seedanceVideoPrice, error) {
	channel, err := s.gateway.channelService.GetChannelForGroup(ctx, groupID)
	if err != nil {
		return seedanceVideoPrice{}, err
	}
	var missingCost error
	switch {
	case IsDirectHappyWanModel(model):
		missingCost = ErrHappyWanCostMissing
	case model == Seedance26Model:
		missingCost = ErrSeedance26CostMissing
	}
	if channel != nil {
		for _, rule := range channel.AccountStatsPricingRules {
			if !matchAccountStatsRule(&rule, account.ID, groupID) {
				continue
			}
			if pricing := findPricingForModel(rule.Pricing, account.Platform, strings.ToLower(model)); pricing != nil {
				price, err := seedanceVideoPricing(pricing, model, resolution)
				if missingCost != nil && err != nil {
					return seedanceVideoPrice{}, missingCost
				}
				return price, err
			}
		}
		if channel.ApplyPricingToAccountStats && missingCost == nil {
			return seedanceVideoPrice{base: salePrice}, nil
		}
	}
	if missingCost != nil {
		return seedanceVideoPrice{}, missingCost
	}
	return seedanceVideoPrice{base: seedanceDefaultSupplierPrice(model, resolution)}, nil
}

func seedanceReplay(task *SeedanceTask, err error, key *APIKey, payloadHash string) (*SeedanceTask, error) {
	if err != nil {
		return nil, err
	}
	if task.UserID != key.UserID || task.KeyID != key.ID || task.GroupID != valueOrZero(key.GroupID) || task.PayloadHash != payloadHash {
		return nil, ErrSeedanceConflict
	}
	return task, nil
}

func (t *SeedanceTask) FundingField() string {
	if t.SubscriptionID != nil {
		return "sub:" + strconv.FormatInt(*t.SubscriptionID, 10)
	}
	return "balance"
}

func (t *SeedanceTask) KeyField() string {
	return "key:" + strconv.FormatInt(t.KeyID, 10)
}

func (s *SeedanceService) checkReservation(ctx context.Context, task *SeedanceTask, pending map[string]int64) error {
	key, err := s.keys.GetByID(ctx, task.KeyID)
	if err != nil {
		return err
	}
	if key.User == nil || key.User.ID != task.UserID || !key.User.IsActive() ||
		!key.IsActive() || key.IsExpired() || key.Group == nil || key.Group.ID != task.GroupID {
		return ErrSeedanceForbidden
	}
	task.HasKeyQuota, task.HasKeyRateLimits = key.Quota > 0, key.HasRateLimits()
	fits := func(limit, used float64, field string) bool {
		available := decimal.NewFromFloat(limit).Sub(decimal.NewFromFloat(used))
		needed := decimal.NewFromInt(pending[field]).Add(decimal.NewFromInt(task.ReservedUnits)).Shift(-UsageBillingMonetaryScale)
		return available.GreaterThanOrEqual(needed)
	}
	for _, limit := range [][2]float64{
		{key.Quota, key.QuotaUsed}, {key.RateLimit5h, key.EffectiveUsage5h()},
		{key.RateLimit1d, key.EffectiveUsage1d()}, {key.RateLimit7d, key.EffectiveUsage7d()},
	} {
		if limit[0] > 0 && !fits(limit[0], limit[1], task.KeyField()) {
			return ErrSeedanceQuota
		}
	}
	if task.SubscriptionID == nil {
		if !fits(key.User.Balance, 0, task.FundingField()) {
			return ErrSeedanceQuota
		}
		return nil
	}
	sub, err := s.gateway.userSubRepo.GetByID(ctx, *task.SubscriptionID)
	if err != nil {
		return err
	}
	if !sub.IsActive() || sub.UserID != task.UserID || sub.GroupID != task.GroupID {
		return ErrSeedanceQuota
	}
	for _, limit := range []struct {
		max  *float64
		used float64
	}{
		{key.Group.DailyLimitUSD, sub.DailyUsageUSD}, {key.Group.WeeklyLimitUSD, sub.WeeklyUsageUSD}, {key.Group.MonthlyLimitUSD, sub.MonthlyUsageUSD},
	} {
		if limit.max != nil && *limit.max > 0 && !fits(*limit.max, limit.used, task.FundingField()) {
			return ErrSeedanceQuota
		}
	}
	return nil
}

func (s *SeedanceService) account(ctx context.Context, id int64) (*Account, string, error) {
	account, err := s.gateway.accountRepo.GetByID(ctx, id)
	if err != nil || account == nil || account.Platform != PlatformOpenAI || account.Type != AccountTypeAPIKey ||
		account.GetOpenAIApiKey() == "" || account.GetCredential("base_url") == "" {
		return nil, "", ErrSeedanceUnavailable
	}
	base, err := s.gateway.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return nil, "", ErrSeedanceUnavailable
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, "", ErrSeedanceUnavailable
	}
	return account, strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1"), nil
}

func (s *SeedanceService) boundAccount(ctx context.Context, task *SeedanceTask) (*Account, error) {
	account, base, err := s.account(ctx, task.AccountID)
	if err != nil || base != task.BaseURL {
		return nil, ErrSeedanceUnavailable
	}
	return account, nil
}

func (s *SeedanceService) jsonRequest(ctx context.Context, account *Account, target, method string, body []byte) (result seedanceResponse, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return result, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+account.GetOpenAIApiKey())
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		// An opaque reader with no GetBody prevents automatic request replay.
		req.GetBody = nil
	}
	res, err := s.do(account, req)
	if err != nil {
		return result, 0, err
	}
	defer res.Body.Close()
	const maxResponse = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err == nil && len(raw) <= maxResponse {
		decodeErr := json.Unmarshal(raw, &result)
		if decodeErr != nil {
			result = seedanceResponse{}
		}
		if decodeErr == nil || json.Valid(raw) {
			result.errorCode = openAIPassthroughClientErrorCode(account, raw)
			message := sanitizeOpenAIPassthroughClientErrorText(account, extractUpstreamErrorMessage(raw))
			message = contentModerationURLSpanPattern.ReplaceAllString(message, "[upstream URL redacted]")
			if !strings.HasPrefix(message, "{") && !strings.HasPrefix(message, "[") {
				result.errorMessage = truncateString(redactContentModerationSecrets(message), 2048)
			}
		}
		if decodeErr == nil {
			return result, res.StatusCode, nil
		}
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return result, res.StatusCode, ErrSeedanceUnavailable
	}
	return result, res.StatusCode, nil
}

func (s *SeedanceService) Content(ctx context.Context, request *http.Request, task *SeedanceTask) (*http.Response, error) {
	if task.Status != "completed" {
		return nil, ErrSeedanceNotReady
	}
	account, err := s.boundAccount(ctx, task)
	if err != nil {
		return nil, err
	}
	upstream, err := http.NewRequestWithContext(ctx, request.Method, task.BaseURL+"/v1/videos/"+task.UpstreamID+"/content?proxy=1", nil)
	if err != nil {
		return nil, ErrSeedanceUnavailable
	}
	upstream.Header.Set("Authorization", "Bearer "+account.GetOpenAIApiKey())
	upstream.Header.Set("X-Media-Protocol", "openai_video")
	upstream.Header.Set("Cache-Control", "no-cache, no-store, max-age=0")
	upstream.Header.Set("Pragma", "no-cache")
	if request.Method == http.MethodHead || request.Header.Get("X-Media-Request-Method") == "HEAD" {
		upstream.Header.Set("X-Media-Request-Method", "HEAD")
	}
	for _, name := range []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
		if value := request.Header.Get(name); value != "" {
			upstream.Header.Set(name, value)
		}
	}
	return s.do(account, upstream)
}

func (s *SeedanceService) do(account *Account, request *http.Request) (*http.Response, error) {
	proxyURL := ""
	if account.ProxyID != nil {
		if account.Proxy == nil {
			return nil, ErrSeedanceUnavailable
		}
		proxyURL = account.Proxy.URL()
	}
	request = request.WithContext(WithHTTPUpstreamRedirectsDisabled(request.Context()))
	return s.gateway.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
}
