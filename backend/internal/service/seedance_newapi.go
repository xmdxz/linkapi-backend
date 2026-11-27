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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

var (
	ErrSeedanceNotFound    = errors.New("video not found")
	ErrSeedanceUnavailable = errors.New("Seedance is temporarily unavailable")
	ErrSeedanceForbidden   = errors.New("Seedance is unavailable for this group")
	ErrSeedanceQuota       = errors.New("insufficient available balance or quota for this video")
	ErrSeedanceConflict    = errors.New("request identifier already used with different inputs")
	ErrSeedanceTooLarge    = errors.New("video request exceeds 64 MiB")
	ErrSeedanceNotReady    = errors.New("video content is not ready")
	ErrSeedanceBusy        = errors.New("Seedance upstream is at its concurrency limit")
)

const (
	seedancePollDelay          = 5 * time.Second
	seedanceSubmissionTimeout  = 60 * time.Second
	seedancePendingMeteringAge = 30 * time.Minute
)

var seedanceCost = map[string]decimal.Decimal{
	"480p": decimal.New(30, -2), "720p": decimal.New(55, -2), "1080p": decimal.New(110, -2),
}

type SeedanceTask struct {
	ID               string
	UpstreamID       string
	BaseURL          string
	PayloadHash      string
	ClientRequestID  string
	UserID           int64
	KeyID            int64
	GroupID          int64
	AccountID        int64
	SubscriptionID   *int64
	QuotaPlatform    string
	HasKeyQuota      bool
	HasKeyRateLimits bool
	HasAccountQuota  bool
	Price            decimal.Decimal
	Rate             decimal.Decimal
	AccountRate      float64
	ReservedUnits    int64
	ReferenceVideos  int
	Resolution       string
	Size             string
	Seconds          int
	Status           string
	Progress         int
	Usage            *SeedanceUsage
	CreatedAt        time.Time
	CompletedAt      time.Time
	Revision         uint64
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
	cfg     config.SeedanceConfig
	gateway *OpenAIGatewayService
	keys    *APIKeyService
	store   SeedanceTaskStore
	billing SeedanceBillingRepository
	stop    context.CancelFunc
	done    chan struct{}
}

func NewSeedanceService(cfg *config.Config, gateway *OpenAIGatewayService, keys *APIKeyService, store SeedanceTaskStore, billing SeedanceBillingRepository) *SeedanceService {
	return &SeedanceService{cfg: cfg.Seedance, gateway: gateway, keys: keys, store: store, billing: billing}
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

func (s *SeedanceService) AccountID(key *APIKey) (int64, error) {
	if s == nil || !s.cfg.Enabled() {
		return 0, ErrSeedanceUnavailable
	}
	if key.Group == nil || key.Group.ID != s.cfg.GroupID {
		return 0, ErrSeedanceForbidden
	}
	return s.cfg.AccountID, nil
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
		return task, s.store.Update(ctx, task, time.Time{})
	}
	if !seedanceProviderID.MatchString(upstreamID) {
		return nil, ErrSeedanceNotFound
	}
	task.UpstreamID = upstreamID
	task.Status = "queued"
	return task, s.store.Update(ctx, task, time.Now())
}

func (s *SeedanceService) Submit(ctx context.Context, key *APIKey, sub *UserSubscription, req *SeedanceRequest) (*SeedanceTask, error) {
	accountID, err := s.AccountID(key)
	if err != nil {
		return nil, err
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
	if existing, err := s.store.Get(ctx, id); existing != nil || err != nil {
		return seedanceReplay(existing, err, key, payloadHash)
	}

	account, base, err := s.account(ctx, accountID)
	if err != nil || !account.IsSchedulable() || !slices.Contains(account.GroupIDs, s.cfg.GroupID) {
		return nil, ErrSeedanceUnavailable
	}
	slot, err := s.gateway.concurrencyService.AcquireAccountSlot(ctx, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	if !slot.Acquired {
		return nil, ErrSeedanceBusy
	}
	defer slot.ReleaseFunc()
	price, err := decimal.NewFromString(s.cfg.Prices()[req.Resolution])
	baseRate := s.gateway.ResolveUserGroupRateMultiplier(ctx, key.UserID, key.Group.ID, key.Group.RateMultiplier)
	rate := resolveVideoRateMultiplier(key, baseRate)
	if err != nil || !price.IsPositive() || rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return nil, ErrSeedanceUnavailable
	}
	task := &SeedanceTask{
		ID: id, BaseURL: base, PayloadHash: payloadHash, ClientRequestID: req.ClientRequestID,
		UserID: key.UserID, KeyID: key.ID, GroupID: key.Group.ID, AccountID: accountID, QuotaPlatform: QuotaPlatform(ctx, key),
		Price: price, Rate: decimal.NewFromFloat(rate), AccountRate: account.BillingRateMultiplier(),
		HasAccountQuota: account.HasAnyQuotaLimit(), ReferenceVideos: req.ReferenceVideos,
		Resolution: req.Resolution, Size: req.Size, Seconds: req.Seconds, CreatedAt: time.Now().UTC(), Status: "submitting",
	}
	if key.Group.IsSubscriptionType() {
		if sub == nil {
			return nil, ErrSeedanceQuota
		}
		task.SubscriptionID = &sub.ID
	}
	// The final output can differ from the requested duration. Reserve the
	// maximum allowed metering amount while the async task is outstanding.
	maxSeconds := decimal.NewFromInt(30)
	if req.ReferenceVideos > 0 {
		maxSeconds = maxSeconds.Add(decimal.New(302, -1))
	}
	units := maxSeconds.Mul(task.Price).Mul(task.Rate).Shift(UsageBillingMonetaryScale).Ceil()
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
	next := time.Now().Add(seedancePollDelay)
	switch {
	case err == nil && status >= 200 && status < 300:
		task.UpstreamID = response.ID
		if task.UpstreamID == "" {
			task.UpstreamID = response.TaskID
		}
		if seedanceProviderID.MatchString(task.UpstreamID) {
			task.Status = "queued"
			break
		}
		task.UpstreamID = ""
		fallthrough
	default:
		task.Status = "submission_unknown"
		next = time.Time{}
		slog.Warn("Seedance submission requires reconciliation", "task_id", task.ID, "account_id", task.AccountID)
	case status == 400 || status == 401 || status == 403 || status == 404 || status == 413 || status == 415 || status == 422 || status == 429:
		task.Status = "failed"
		task.CompletedAt = time.Now().UTC()
		next = time.Time{}
	}
	var saveErr error
	for range 3 {
		saveErr = s.store.Update(saveCtx, task, next)
		if saveErr == nil || errors.Is(saveErr, ErrSeedanceConflict) || saveCtx.Err() != nil {
			break
		}
	}
	if saveErr != nil {
		if errors.Is(saveErr, ErrSeedanceConflict) && task.UpstreamID != "" {
			task.UpstreamID, task.Status = "", "submission_unknown"
			slog.Warn("Seedance submission requires reconciliation", "task_id", task.ID, "account_id", task.AccountID)
			if err := s.store.Update(saveCtx, task, time.Time{}); err == nil {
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
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return result, res.StatusCode, nil
	}
	const maxResponse = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse || json.Unmarshal(raw, &result) != nil {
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
