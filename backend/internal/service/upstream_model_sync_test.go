package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func upstreamSyncTestAccount() *Account {
	return &Account{ID: 1, GroupIDs: []int64{12}, Status: StatusActive, Schedulable: true, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://upstream.invalid", "api_key": "fixture-key"}, Extra: map[string]any{UpstreamModelSyncEnabledKey: true}}
}

func storeFixtureModelCatalog(t *testing.T, a *Account, now time.Time, models ...string) syncedModelCatalog {
	t.Helper()
	catalog, valid := nextSyncedModelCatalog(a, models, now)
	require.True(t, valid)
	body, err := json.Marshal(catalog)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(body, &raw))
	a.Extra[UpstreamModelSyncCatalogKey] = raw
	return catalog
}

func TestUpstreamModelSyncCatalogLifecycle(t *testing.T) {
	a := upstreamSyncTestAccount()
	now := time.Now()
	_, ok := nextSyncedModelCatalog(a, nil, now)
	require.False(t, ok)
	storeFixtureModelCatalog(t, a, now, "gpt-old", "gpt-stays")
	first := storeFixtureModelCatalog(t, a, now.Add(10*time.Minute), "gpt-new", "gpt-stays")
	require.True(t, first.Missing["gpt-old"])
	require.True(t, a.IsModelSupported("gpt-old"))
	require.True(t, a.IsModelSupported("gpt-new"))
	_, err := parseAuthoritativeOpenAIModelList([]byte(`{"success":false,"object":"list","data":[]}`))
	require.Error(t, err)
	require.True(t, a.IsModelSupported("gpt-old"))
	storeFixtureModelCatalog(t, a, now.Add(30*time.Minute), "gpt-new", "gpt-stays")
	require.False(t, a.IsModelSupported("gpt-old"))
	require.True(t, openAIModelRetiredForAccounts([]Account{*a}, "gpt-old"))
	storeFixtureModelCatalog(t, a, now.Add(40*time.Minute), "gpt-new", "gpt-old")
	require.True(t, a.IsModelSupported("gpt-old"))
	storeFixtureModelCatalog(t, a, now.Add(50*time.Minute))
	require.True(t, a.IsModelSupported("gpt-new"))
	storeFixtureModelCatalog(t, a, now.Add(60*time.Minute))
	models, authoritative := syncedOpenAIVisibleModels(a)
	require.True(t, authoritative)
	require.NotNil(t, models)
	require.Empty(t, models)
	groupID := a.GroupIDs[0]
	repo := codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{groupID: {*a}}}
	gateway := &GatewayService{accountRepo: repo}
	visible := gateway.GetAvailableModels(context.Background(), &groupID, PlatformOpenAI)
	require.NotNil(t, visible)
	require.Empty(t, visible)
	other := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	repo.byGroup[groupID] = []Account{*a, other}
	require.Contains(t, gateway.GetAvailableModels(context.Background(), &groupID, PlatformOpenAI), "gpt-5.5")
	a.Credentials["api_key"] = "new-fixture-key"
	_, authoritative = syncedOpenAIVisibleModels(a)
	require.False(t, authoritative, "a prior key’s snapshot must never restrict a new key")
}

func TestUpstreamModelSyncAliasesAndAlternates(t *testing.T) {
	a := upstreamSyncTestAccount()
	a.Credentials["model_mapping"] = map[string]any{"team-model": "gpt-live", "team-retired": "gpt-retired"}
	storeFixtureModelCatalog(t, a, time.Now(), "gpt-live", "gpt-extra")
	require.True(t, a.IsModelSupported("team-model"))
	require.False(t, a.IsModelSupported("team-retired"))
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(a, "team-retired"))
	require.False(t, a.IsModelSupported("gpt-extra"), "manual allowlist is not rewritten")
	models, _ := syncedOpenAIVisibleModels(a)
	require.Equal(t, []string{"team-model"}, models)
	other := upstreamSyncTestAccount()
	delete(other.Extra, UpstreamModelSyncEnabledKey)
	require.False(t, openAIModelRetiredForAccounts([]Account{*a, *other}, "team-retired"))
}

func TestUpstreamModelSyncStrictListFormat(t *testing.T) {
	for _, body := range []string{
		`{"object":"list","data":null}`, `{"object":"list","data":[] , "has_more":true}`,
		`{"object":"list","data":[null]}`, `{"object":"list","data":[],"error":{"message":"bad key"}}`,
		`{"data":[{"id":"gpt-x"}]}`, `<!doctype html>`,
	} {
		_, err := parseAuthoritativeOpenAIModelList([]byte(body))
		require.Error(t, err, body)
	}
	models, err := parseAuthoritativeOpenAIModelList([]byte(`{"success":true,"object":"list","data":[{"id":"gpt-x"}]}`))
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-x"}, models)
}

type upstreamPricingTestRepo struct {
	ChannelRepository
	channels  []Channel
	prices    []ChannelModelPricing
	recipient string
}

func (*upstreamPricingTestRepo) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return map[int64]string{12: PlatformOpenAI}, nil
}

func TestUpstreamModelSyncPriceSafety(t *testing.T) {
	one, zero := .000002, 0.
	q := modelPricingQuote{Currency: "USD", Unit: "token", Basis: "public_base", Input: &one, Output: &one, CacheRead: &zero}
	price, ok := q.channelPrice("gpt-new")
	require.True(t, ok)
	require.Equal(t, []string{"gpt-new"}, price.Models)
	require.Equal(t, &one, price.InputPrice)
	require.Equal(t, &zero, price.CacheReadPrice)
	rounded := 0.0000000000015
	q.Output = &rounded
	_, ok = q.channelPrice("gpt-new")
	require.False(t, ok)
	q.Output = &one
	q.Unit = "request"
	_, ok = q.channelPrice("gpt-new")
	require.False(t, ok)
	q.Unit, q.Basis = "token", "account_effective"
	_, ok = q.channelPrice("gpt-new")
	require.False(t, ok)

	a := upstreamSyncTestAccount()
	storeFixtureModelCatalog(t, a, time.Now(), "gpt-priced", "gpt-wildcard", "gpt-missing")
	repo := &upstreamPricingTestRepo{}
	s := &UpstreamModelSyncService{channels: &ChannelService{repo: repo}}
	ch := &Channel{GroupIDs: []int64{12}, ModelPricing: []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{"GPT-PRICED", "gpt-wild*"}},
		{Platform: PlatformAnthropic, Models: []string{"gpt-missing"}},
	}}
	gaps, err := s.gaps(context.Background(), ch, a)
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-missing"}, gaps.Models)
	require.Equal(t, "checked", gaps.Status)
	ch.BillingModelSource = BillingModelSourceResponse
	gaps, err = s.gaps(context.Background(), ch, a)
	require.NoError(t, err)
	require.Equal(t, "response_billing", gaps.Status)
}

// Exercise the provider-independent pricing request through the worker, not just
// quote decoding in isolation. A quote from the gateway cannot add a model.
func TestUpstreamModelSyncImportsOnlyConfirmedMissingPrices(t *testing.T) {
	a := upstreamSyncTestAccount()
	stamp := time.Now()
	storeFixtureModelCatalog(t, a, stamp.Add(-10*time.Minute), "recently-missing", "unpriced", "already-priced")
	storeFixtureModelCatalog(t, a, stamp, "unpriced", "already-priced")
	features := map[string]any{UpstreamModelPricingConfigKey: map[string]any{
		"account_id": a.ID, "auto_import": true, "email": "billing@example.invalid",
	}}
	repo := &upstreamPricingTestRepo{channels: []Channel{{ID: 88, Status: StatusActive, GroupIDs: []int64{12}, FeaturesConfig: features, ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"already-priced"}}}}}}
	tokenPath := filepath.Join(t.TempDir(), "gateway-token")
	const testToken = "fixture-gateway-token-for-model-sync-0001"
	require.NoError(t, os.WriteFile(tokenPath, []byte(testToken), 0600))
	client := &qualitySourceClient{tokenFile: tokenPath, http: &http.Client{Transport: upstreamModelTestTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, upstreamModelPricingEndpoint, req.URL.String())
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, "Bearer "+testToken, req.Header.Get("Authorization"))
		request, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.JSONEq(t, `{"version":1,"origin":"https://upstream.invalid"}`, string(request))
		quote := `{"currency":"USD","unit":"token","basis":"public_base","input":0.000002,"output":0.000008}`
		body := fmt.Sprintf(`{"version":1,"origin":"https://upstream.invalid","as_of":%d,"quotes":{"unpriced":%s,"already-priced":%s,"not-in-key-catalog":%s,"recently-missing":%s}}`, stamp.Unix(), quote, quote, quote, quote)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	s := &UpstreamModelSyncService{channels: &ChannelService{repo: repo}, source: client}
	require.NoError(t, s.syncPrices(context.Background(), map[int64]*Account{a.ID: a}))
	require.Len(t, repo.prices, 1)
	require.Equal(t, []string{"unpriced"}, repo.prices[0].Models)
	require.InDelta(t, 0.000008, *repo.prices[0].OutputPrice, 1e-15)
	require.Equal(t, "billing@example.invalid", repo.recipient)
}

type upstreamModelTestTransport func(*http.Request) (*http.Response, error)

func (fn upstreamModelTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func (r *upstreamPricingTestRepo) ListAll(context.Context) ([]Channel, error) { return r.channels, nil }
func (r *upstreamPricingTestRepo) AppendUpstreamModelPricing(_ context.Context, _ *Channel, _ *Account, prices []ChannelModelPricing, recipient string) (bool, error) {
	r.prices, r.recipient = prices, recipient
	return false, nil
}
func (*upstreamPricingTestRepo) PendingModelPricingNotices(context.Context) ([]ModelPricingSyncNotice, error) {
	return nil, nil
}
func (*upstreamPricingTestRepo) MarkModelPricingNoticeSent(context.Context, int64) error { return nil }
func (*upstreamPricingTestRepo) MarkModelPricingNoticeAttemptFailed(context.Context, int64) error {
	return nil
}
