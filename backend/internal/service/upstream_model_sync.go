package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"math"
	"net/mail"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"golang.org/x/sync/errgroup"
)

const (
	UpstreamModelSyncEnabledKey   = "upstream_model_sync_enabled"
	UpstreamModelSyncCatalogKey   = "upstream_model_sync_catalog"
	UpstreamModelPricingConfigKey = "upstream_model_pricing_sync"
	upstreamModelSyncInterval     = 10 * time.Minute
	upstreamModelSyncMaxModels    = 2048
)

// Keep the last confirmed effective catalog on failures. A missing model must
// be absent from two successive valid snapshots before removal.
type syncedModelCatalog struct {
	Binding    string          `json:"binding"`
	ObservedAt time.Time       `json:"observed_at"`
	Models     map[string]bool `json:"models"`
	Missing    map[string]bool `json:"missing,omitempty"`
}

func upstreamModelSyncEnabled(a *Account) bool {
	return a != nil && a.IsOpenAIApiKey() && a.Extra[UpstreamModelSyncEnabledKey] == true
}

func upstreamModelCatalogBinding(a *Account) string {
	if !upstreamModelSyncEnabled(a) {
		return ""
	}
	key := strings.TrimSpace(a.GetCredential("api_key"))
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(a.GetOpenAIBaseURL() + "\x00" + key))
	return hex.EncodeToString(sum[:])
}

// The hot path reads the JSONB-decoded map directly; it does not fetch models,
// hold a global lock, or decode a snapshot per request.
func syncedModelIndex(a *Account) (map[string]any, bool) {
	if !upstreamModelSyncEnabled(a) {
		return nil, false
	}
	raw, ok := a.Extra[UpstreamModelSyncCatalogKey].(map[string]any)
	if !ok {
		return nil, false
	}
	binding, _ := raw["binding"].(string)
	if binding == "" || binding != upstreamModelCatalogBinding(a) {
		return nil, false
	}
	models, ok := raw["models"].(map[string]any)
	return models, ok && models != nil
}

// UpstreamModelCatalogMembershipChanged excludes observation-only metadata from scheduler invalidations.
func UpstreamModelCatalogMembershipChanged(old, next map[string]any) bool {
	if old["binding"] != next["binding"] {
		return true
	}
	before, beforeOK := old["models"].(map[string]any)
	after, afterOK := next["models"].(map[string]any)
	if beforeOK != afterOK || len(before) != len(after) {
		return true
	}
	for id := range before {
		if after[id] != true {
			return true
		}
	}
	return false
}

func modelAllowedBySyncedCatalog(a *Account, target string) bool {
	models, authoritative := syncedModelIndex(a)
	return !authoritative || models[target] == true
}

func syncedOpenAIVisibleModels(a *Account) ([]string, bool) {
	models, authoritative := syncedModelIndex(a)
	if !authoritative {
		return nil, false
	}
	filtered := make(map[string]struct{}, len(models))
	add := func(id string) {
		if !strings.Contains(id, "*") && a.IsModelSupported(id) {
			filtered[id] = struct{}{}
		}
	}
	for id := range models {
		add(id)
	}
	if !a.IsOpenAIPassthroughEnabled() || a.IsOpenAIPassthroughModelFilterEnabled() {
		for id := range a.GetModelMapping() {
			add(id)
		}
	}
	out := make([]string, 0, len(filtered))
	for id := range filtered {
		out = append(out, id)
	}
	slices.Sort(out)
	return out, true
}

func nextSyncedModelCatalog(a *Account, names []string, now time.Time) (syncedModelCatalog, bool) {
	out := syncedModelCatalog{Binding: upstreamModelCatalogBinding(a), ObservedAt: now, Models: make(map[string]bool), Missing: make(map[string]bool)}
	if out.Binding == "" || len(names) > upstreamModelSyncMaxModels {
		return out, false
	}
	for _, name := range names {
		id := strings.TrimSpace(name)
		if id == "" || len(id) > 256 || strings.ContainsAny(id, "*\x00\r\n\t") {
			return out, false
		}
		out.Models[id] = true
	}
	previous, ok := syncedModelIndex(a)
	if !ok {
		return out, len(out.Models) > 0
	}
	raw, _ := a.Extra[UpstreamModelSyncCatalogKey].(map[string]any)
	missing, _ := raw["missing"].(map[string]any)
	for id := range previous {
		if !out.Models[id] && missing[id] != true {
			out.Models[id] = true
			out.Missing[id] = true
		}
	}
	return out, true
}

type UpstreamModelPricingConfig struct {
	AccountID  int64  `json:"account_id"`
	AutoImport bool   `json:"auto_import"`
	Email      string `json:"email"`
}

func (c *Channel) upstreamModelPricingConfig() UpstreamModelPricingConfig {
	var cfg UpstreamModelPricingConfig
	if c != nil {
		raw, _ := json.Marshal(c.FeaturesConfig[UpstreamModelPricingConfigKey])
		_ = json.Unmarshal(raw, &cfg)
	}
	return cfg
}

func validateUpstreamModelPricingConfig(features map[string]any) error {
	input := features[UpstreamModelPricingConfigKey]
	if input == nil {
		return nil
	}
	var cfg UpstreamModelPricingConfig
	raw, err := json.Marshal(input)
	if err == nil {
		err = json.Unmarshal(raw, &cfg)
	}
	if err != nil || cfg.AccountID < 1 {
		return infraerrors.BadRequest("INVALID_MODEL_PRICING_SYNC", "Select an upstream catalog source account")
	}
	if cfg.AutoImport {
		address, err := mail.ParseAddress(cfg.Email)
		if err != nil || address.Address != cfg.Email || len(cfg.Email) > 254 {
			return infraerrors.BadRequest("INVALID_MODEL_PRICING_SYNC_EMAIL", "Enter a valid recipient before enabling automatic price imports")
		}
	}
	return nil
}

type UpstreamPricingGapResult struct {
	Status     string   `json:"status"`
	Models     []string `json:"models"`
	ObservedAt string   `json:"observed_at,omitempty"`
}

type ModelPricingSyncNotice struct {
	ID      int64
	Email   string
	Channel string
	Pricing []ChannelModelPricing
}

type channelModelSyncStore interface {
	AppendUpstreamModelPricing(context.Context, *Channel, *Account, []ChannelModelPricing, string) (bool, error)
	PendingModelPricingNotices(context.Context) ([]ModelPricingSyncNotice, error)
	MarkModelPricingNoticeSent(context.Context, int64) error
	MarkModelPricingNoticeAttemptFailed(context.Context, int64) error
}

type catalogModelSyncStore interface {
	SaveUpstreamModelCatalog(context.Context, *Account, map[string]any) (bool, error)
}

type UpstreamModelSyncService struct {
	accounts    AccountRepository
	channels    *ChannelService
	db          *sql.DB
	email       *EmailService
	fetchModels func(context.Context, *Account) ([]string, error)
	gateway     *GatewayService
	source      *qualitySourceClient
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

func ProvideUpstreamModelSyncService(accounts AccountRepository, channels *ChannelService, db *sql.DB, email *EmailService, fetcher *AccountTestService, gateway *GatewayService) *UpstreamModelSyncService {
	socket, token := os.Getenv("UPSTREAM_MODEL_PRICING_GATEWAY_SOCKET"), os.Getenv("UPSTREAM_MODEL_PRICING_GATEWAY_TOKEN_FILE")
	if socket == "" && token == "" {
		socket, token = os.Getenv("QUALITY_SCHEDULING_GATEWAY_SOCKET"), os.Getenv("QUALITY_SCHEDULING_GATEWAY_TOKEN_FILE")
	}
	s := &UpstreamModelSyncService{accounts: accounts, channels: channels, db: db, email: email, gateway: gateway, fetchModels: fetcher.fetchAuthoritativeOpenAIModelList, source: newQualitySourceClient(socket, token)}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		// Wall clock cadence aligns HA instances instead of probing ten minutes after each restart.
		for ctx.Err() == nil {
			now := time.Now()
			timer := time.NewTimer(time.Until(now.Truncate(upstreamModelSyncInterval).Add(upstreamModelSyncInterval)))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if err := s.run(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("upstream_model_sync_cycle_failed", "error", err)
			}
		}
	}()
	return s
}

func (s *UpstreamModelSyncService) Stop() {
	if s != nil && s.cancel != nil {
		s.cancel()
		s.wg.Wait()
	}
}

func (s *UpstreamModelSyncService) run(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	key := hashAdvisoryLockID(fmt.Sprintf("upstream-model-sync:%d", time.Now().Unix()/600))
	release, acquired, err := tryAcquireDBAdvisoryLockWithError(ctx, s.db, key)
	if err != nil || !acquired {
		return err
	}
	// Hold the slot while doing work; a rolling restart is also guarded by each
	// account's last successful observation and the atomic channel revision check.
	defer release()
	accounts, err := s.accounts.FindByExtraField(ctx, UpstreamModelSyncEnabledKey, true)
	if err != nil {
		return err
	}
	store, ok := s.accounts.(catalogModelSyncStore)
	if !ok {
		return fmt.Errorf("catalog model sync store not configured")
	}
	fresh := make(map[int64]*Account)
	var mu sync.Mutex
	group, batch := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i := range accounts {
		a := &accounts[i]
		if ctx.Err() != nil {
			break
		}
		if !upstreamModelSyncEnabled(a) || a.Status != StatusActive || !a.Schedulable {
			continue
		}
		group.Go(func() error {
			at := time.Now().UTC()
			raw, _ := a.Extra[UpstreamModelSyncCatalogKey].(map[string]any)
			stamp, _ := raw["observed_at"].(string)
			if t, err := time.Parse(time.RFC3339Nano, stamp); err == nil && at.Sub(t) < 9*time.Minute && raw["binding"] == upstreamModelCatalogBinding(a) {
				return nil
			}
			probe, stop := context.WithTimeout(batch, 12*time.Second)
			ids, err := s.fetchModels(probe, a)
			stop()
			if err != nil {
				// Upstream errors can include credentials/body snippets. Never log them.
				slog.Info("upstream_model_catalog_unavailable", "account_id", a.ID)
				return nil
			}
			catalog, valid := nextSyncedModelCatalog(a, ids, at)
			if !valid {
				return nil
			}
			encoded, err := json.Marshal(catalog)
			if err != nil {
				return err
			}
			var snapshot map[string]any
			if err := json.Unmarshal(encoded, &snapshot); err != nil {
				return err
			}
			saved, err := store.SaveUpstreamModelCatalog(batch, a, snapshot)
			if err != nil {
				slog.Warn("upstream_model_catalog_save_failed", "account_id", a.ID)
				return nil
			}
			if saved {
				if UpstreamModelCatalogMembershipChanged(raw, snapshot) {
					if len(a.GroupIDs) == 0 {
						s.gateway.InvalidateAvailableModelsCache(nil, PlatformOpenAI)
					}
					for _, id := range a.GroupIDs {
						s.gateway.InvalidateAvailableModelsCache(&id, "")
					}
				}
				a.Extra[UpstreamModelSyncCatalogKey] = snapshot
				mu.Lock()
				fresh[a.ID] = a
				mu.Unlock()
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	if len(fresh) > 0 {
		if err := s.syncPrices(ctx, fresh); err != nil {
			slog.Warn("upstream_model_price_sync_failed", "error", err)
		}
	}
	s.sendNotices(ctx)
	return nil
}

// Return only catalog entries applicable to this channel's chosen OpenAI source.
// A source must have at least one group in common with the channel.
func (s *UpstreamModelSyncService) gaps(ctx context.Context, ch *Channel, a *Account) (UpstreamPricingGapResult, error) {
	result := UpstreamPricingGapResult{Status: "waiting_for_catalog", Models: []string{}}
	if ch == nil || !upstreamModelSyncEnabled(a) || a.Status != StatusActive || !a.Schedulable {
		result.Status = "source_ineligible"
		return result, nil
	}
	platforms, err := s.channels.repo.GetGroupPlatforms(ctx, ch.GroupIDs)
	if err != nil {
		return result, err
	}
	common := false
	for _, group := range a.GroupIDs {
		if isPlatformPricingMatch(platforms[group], PlatformOpenAI) {
			common = true
			break
		}
	}
	if !common {
		result.Status = "source_not_bound"
		return result, nil
	}
	models, ok := syncedOpenAIVisibleModels(a)
	if !ok {
		return result, nil
	}
	raw, _ := a.Extra[UpstreamModelSyncCatalogKey].(map[string]any)
	result.ObservedAt, _ = raw["observed_at"].(string)
	result.Status = "checked"
	if ch.BillingModelSource == BillingModelSourceResponse {
		result.Status = "response_billing"
	}
	seen := make(map[string]struct{}, len(models))
	// Channel mappings are resolved for the OpenAI pricing domain, not other platforms.
	for _, model := range models {
		billName, _ := resolveRequestedModelInMapping(ch.ModelMapping[PlatformOpenAI], model)
		if billName == "" {
			billName = model
		}
		if ch.BillingModelSource == BillingModelSourceRequested {
			billName = model
		}
		if ch.BillingModelSource == BillingModelSourceUpstream || ch.BillingModelSource == BillingModelSourceResponse {
			wire, _ := resolveRequestedModelInMapping(ch.ModelMapping[PlatformOpenAI], model)
			if wire == "" {
				wire = model
			}
			billName = resolveOpenAIAccountUpstreamModelForRequest(a, wire, false)
		}
		if billName != "" && !HasOpenAIChannelPricing(ch.ModelPricing, billName) {
			if _, exists := seen[billName]; !exists {
				result.Models = append(result.Models, billName)
			}
			seen[billName] = struct{}{}
		}
	}
	slices.Sort(result.Models)
	return result, nil
}

func HasOpenAIChannelPricing(pricing []ChannelModelPricing, model string) bool {
	for i := range pricing {
		if pricing[i].Platform != PlatformOpenAI {
			continue
		}
		for _, pattern := range pricing[i].Models {
			pattern, modelKey := normalizeChannelPricingModelName(pattern), normalizeChannelPricingModelName(model)
			// Channel pricing wildcards are trailing prefixes (not account-map patterns).
			if pattern == modelKey || (strings.HasSuffix(pattern, "*") && strings.HasPrefix(modelKey, strings.TrimSuffix(pattern, "*"))) {
				return true
			}
		}
	}
	return false
}

func (s *UpstreamModelSyncService) Gaps(ctx context.Context, channelID int64) (UpstreamPricingGapResult, error) {
	ch, err := s.channels.GetByID(ctx, channelID)
	if err != nil {
		return UpstreamPricingGapResult{}, err
	}
	cfg := ch.upstreamModelPricingConfig()
	if cfg.AccountID == 0 {
		return UpstreamPricingGapResult{Status: "disabled", Models: []string{}}, nil
	}
	a, err := s.accounts.GetByID(ctx, cfg.AccountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return UpstreamPricingGapResult{Status: "source_ineligible", Models: []string{}}, nil
		}
		return UpstreamPricingGapResult{}, err
	}
	return s.gaps(ctx, ch, a)
}

func (s *UpstreamModelSyncService) syncPrices(ctx context.Context, fresh map[int64]*Account) error {
	if s.source == nil {
		return nil
	}
	store, ok := s.channels.repo.(channelModelSyncStore)
	if !ok {
		return fmt.Errorf("channel model sync store not configured")
	}
	channels, err := s.channels.repo.ListAll(ctx)
	if err != nil {
		return err
	}
	loaded := make(map[string]map[string]modelPricingQuote)
	for i := range channels {
		ch := &channels[i]
		cfg := ch.upstreamModelPricingConfig()
		a := fresh[cfg.AccountID]
		if ch.Status != StatusActive || ch.BillingModelSource == BillingModelSourceResponse || a == nil || !cfg.AutoImport || validateUpstreamModelPricingConfig(ch.FeaturesConfig) != nil {
			continue
		}
		gaps, err := s.gaps(ctx, ch, a)
		if err != nil || len(gaps.Models) == 0 {
			continue
		}
		origin := qualityGatewayOrigin(a.GetOpenAIBaseURL())
		if origin == "" {
			continue
		}
		quotes, fetched := loaded[origin]
		if !fetched {
			quotes = s.source.modelPricing(ctx, origin)
			loaded[origin] = quotes
		}
		candidates := make([]ChannelModelPricing, 0)
		raw, _ := a.Extra[UpstreamModelSyncCatalogKey].(map[string]any)
		missing, _ := raw["missing"].(map[string]any)
		for _, model := range gaps.Models {
			// Only exact, currently listed IDs: never invent a price for an alias,
			// billing overlay, a first-miss entry or a non-visible upstream model.
			if missing[model] == true || !modelAllowedBySyncedCatalog(a, model) || !a.IsModelSupported(model) || resolveOpenAIAccountUpstreamModelForRequest(a, model, false) != model {
				continue
			}
			if mapped, ok := resolveRequestedModelInMapping(ch.ModelMapping[PlatformOpenAI], model); ok && mapped != model {
				continue
			}
			if price, ok := quotes[model].channelPrice(model); ok {
				candidates = append(candidates, price)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		changed, err := store.AppendUpstreamModelPricing(ctx, ch, a, candidates, cfg.Email)
		if err != nil {
			slog.Warn("upstream_channel_price_import_failed", "channel_id", ch.ID)
			continue
		}
		if changed {
			s.channels.invalidateCache()
			s.channels.invalidateAuthCacheForGroups(ctx, ch.GroupIDs)
		}
	}
	return nil
}

func (s *UpstreamModelSyncService) sendNotices(ctx context.Context) {
	store, ok := s.channels.repo.(channelModelSyncStore)
	if !ok || s.email == nil {
		return
	}
	notices, err := store.PendingModelPricingNotices(ctx)
	if err != nil || len(notices) == 0 {
		return
	}
	config, err := s.email.GetSMTPConfig(ctx)
	if err != nil {
		slog.Warn("upstream_model_pricing_email_smtp_unavailable")
		return
	}
	for _, notice := range notices {
		if ctx.Err() != nil {
			return
		}
		var body strings.Builder
		fmt.Fprintf(&body, "<p>渠道 %s 已按上游公开基础价自动补齐以下缺失定价（USD / 百万 token）。已有售价未修改。</p><ul>", html.EscapeString(notice.Channel))
		for _, price := range notice.Pricing {
			if len(price.Models) == 0 || price.InputPrice == nil || price.OutputPrice == nil {
				continue
			}
			fmt.Fprintf(&body, "<li>%s：输入 %.8g，输出 %.8g", html.EscapeString(price.Models[0]), *price.InputPrice*1e6, *price.OutputPrice*1e6)
			if price.CacheReadPrice != nil {
				fmt.Fprintf(&body, "，缓存读取 %.8g", *price.CacheReadPrice*1e6)
			}
			if price.CacheWritePrice != nil {
				fmt.Fprintf(&body, "，缓存写入 %.8g", *price.CacheWritePrice*1e6)
			}
			body.WriteString("</li>")
		}
		body.WriteString("</ul>")
		if err := s.email.SendEmailWithConfig(config, notice.Email, "Sub2API：渠道模型定价已补齐", body.String()); err != nil {
			slog.Warn("upstream_model_pricing_email_pending", "notice_id", notice.ID)
			if err := store.MarkModelPricingNoticeAttemptFailed(ctx, notice.ID); err != nil {
				slog.Warn("upstream_model_pricing_email_state_write_failed", "notice_id", notice.ID)
			}
			continue
		}
		if err := store.MarkModelPricingNoticeSent(ctx, notice.ID); err != nil {
			slog.Warn("upstream_model_pricing_email_state_write_failed", "notice_id", notice.ID)
		}
	}
}

func (s *AccountTestService) fetchAuthoritativeOpenAIModelList(ctx context.Context, a *Account) ([]string, error) {
	if s == nil || s.httpUpstream == nil || !upstreamModelSyncEnabled(a) {
		return nil, fmt.Errorf("catalog source not configured")
	}
	req, err := s.buildUpstreamModelsRequest(ctx, a)
	if err != nil {
		return nil, err
	}
	body, err := s.readUpstreamModelsResponse(req, a)
	if err != nil {
		return nil, err
	}
	return parseAuthoritativeOpenAIModelList(body)
}

func parseAuthoritativeOpenAIModelList(body []byte) ([]string, error) {
	var doc struct {
		Object  string          `json:"object"`
		HasMore bool            `json:"has_more"`
		Error   json.RawMessage `json:"error"`
		Success *bool           `json:"success"`
		Data    []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Object != "list" || doc.HasMore || (len(doc.Error) > 0 && string(doc.Error) != "null") || (doc.Success != nil && !*doc.Success) || doc.Data == nil || len(doc.Data) > upstreamModelSyncMaxModels {
		return nil, fmt.Errorf("invalid or incomplete model listing")
	}
	ids := make([]string, 0, len(doc.Data))
	for _, row := range doc.Data {
		if row.ID == "" {
			return nil, fmt.Errorf("invalid model entry")
		}
		ids = append(ids, row.ID)
	}
	return ids, nil
}

func upstreamSyncValidPrice(v *float64, positive bool) bool {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 0.1 || (positive && *v == 0) {
		return false
	}
	// channel_model_pricing has 12 decimal places per token. Allow only binary
	// floating-point noise, not a rounding that changes the upstream price.
	scaled := *v * 1e12
	return math.Abs(scaled-math.Round(scaled)) <= scaled*1e-14
}
