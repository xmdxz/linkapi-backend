package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type alphaSearchUpstream struct {
	service.HTTPUpstream
	successAccount int64
	calls          []int64
}

const alphaSearchSuccess = `{"output":"search result"}`

func alphaSearchRejection(accountID int64) string {
	return fmt.Sprintf(`{ "error": {"message": "rejected by %d"} }`+"\n", accountID)
}

func (u *alphaSearchUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls = append(u.calls, accountID)
	status, contentType, body := http.StatusBadRequest, "application/problem+json", alphaSearchRejection(accountID)
	if accountID == u.successAccount {
		status, contentType, body = http.StatusOK, "application/json", alphaSearchSuccess
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestAlphaSearchEmulationRejectsUnsupportedRequestsBeforeAccountSelection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{ID: 42, Platform: service.PlatformOpenAI}
	channel := service.NewChannelService(&openAIWSUsageHandlerChannelRepoStub{
		channels: []service.Channel{{
			ID: 1, Status: service.StatusActive, GroupIDs: []int64{group.ID},
			FeaturesConfig: map[string]any{"codex_alpha_search_groups": map[string]any{"42": true}},
		}},
		groupPlatforms: map[int64]string{group.ID: service.PlatformOpenAI},
	}, nil, nil, nil, nil)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	upstream := &alphaSearchUpstream{successAccount: 1}
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
	gateway := service.NewOpenAIGatewayService(nil, usage, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, channel, nil, nil, nil)
	handler := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	const unsupported = "Codex search emulation does not support these commands or settings"
	for _, test := range []struct {
		name    string
		path    string
		body    string
		message string
	}{
		{"literature search", "/v1/alpha/search", `{"model":"gpt-5.6-sol","commands":{"literature_search_query":[{"q":"papers"}]}}`, unsupported},
		{"open", "/alpha/search", `{"model":"gpt-5.6-sol","commands":{"open":[{"ref_id":"turn0search0"}]}}`, unsupported},
		{"find", "/backend-api/codex/alpha/search", `{"model":"gpt-5.6-sol","commands":{"search_query":null,"find":[{"ref_id":"turn0search0","pattern":"example"}]}}`, unsupported},
		{"missing commands", "/v1/alpha/search", `{"model":"gpt-5.6-sol"}`, "Provide one to five valid search queries"},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			requestCtx, _ := gin.CreateTestContext(recorder)
			requestCtx.Request = httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
			requestCtx.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 2}})
			requestCtx.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})

			handler.AlphaSearch(requestCtx)

			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.Contains(t, recorder.Body.String(), test.message)
			require.Equal(t, "/internal/web-search", service.GetActualOpenAIUpstreamEndpoint(requestCtx))
			require.Empty(t, upstream.calls)
			require.Empty(t, usage.created)
		})
	}
}

func TestAlphaSearchQueueTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{RunMode: config.RunModeSimple}
		cfg.Gateway.AlphaSearch = config.AlphaSearchConfig{MaxConcurrentPerUser: 1, WaitTimeoutSeconds: 15}
		h := NewOpenAIGatewayHandler(&service.OpenAIGatewayService{}, service.NewConcurrencyService(nil),
			&service.BillingCacheService{}, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
		release := h.alphaSearchLimiter.acquire(t.Context(), 2)
		require.NotNil(t, release)
		defer release()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/alpha/search", strings.NewReader(`{"model":"gpt-5.6-sol","commands":{}}`))
		group := &service.Group{ID: 42, Platform: service.PlatformOpenAI}
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 7, GroupID: &group.ID, Group: group, User: &service.User{ID: 2}})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})

		start := time.Now()
		h.AlphaSearch(c)
		require.Equal(t, 15*time.Second, time.Since(start))
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, "1", rec.Header().Get("Retry-After"))
		require.Contains(t, rec.Body.String(), "rate_limit_error")
	})
}

func TestAlphaSearchBadRequestFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name           string
		accountCount   int
		successAccount int64
		maxSwitches    int
		firstType      string
		wantCalls      []int64
		wantStatus     int
		wantBody       string
	}{
		{"next account succeeds", 2, 2, 2, service.AccountTypeAPIKey, []int64{1, 2}, http.StatusOK, alphaSearchSuccess},
		{"single account", 1, 0, 2, service.AccountTypeAPIKey, []int64{1}, http.StatusBadRequest, alphaSearchRejection(1)},
		{"all accounts reject", 2, 0, 3, service.AccountTypeAPIKey, []int64{1, 2}, http.StatusBadRequest, alphaSearchRejection(2)},
		{"switch limit", 3, 3, 1, service.AccountTypeAPIKey, []int64{1, 2}, http.StatusBadRequest, alphaSearchRejection(2)},
		{"oauth passes through", 2, 2, 2, service.AccountTypeOAuth, []int64{1}, http.StatusBadRequest, alphaSearchRejection(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &openAIWSFailoverHandlerAccountRepoStub{}
			for i := 1; i <= tc.accountCount; i++ {
				account := newPinnedCodexAccount(int64(i), service.StatusActive, true, false)
				account.Concurrency = 0
				account.Credentials["pool_mode"] = true
				account.Credentials["pool_mode_retry_status_codes"] = []any{400}
				repo.accounts = append(repo.accounts, account)
			}
			if tc.firstType == service.AccountTypeOAuth {
				repo.accounts[0].Type = tc.firstType
				repo.accounts[0].Credentials = map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"}
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			upstream := &alphaSearchUpstream{successAccount: tc.successAccount}
			usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg,
				nil, nil, service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil), billing, upstream,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
			h.maxAccountSwitches = tc.maxSwitches
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/alpha/search", strings.NewReader(`{"model":"gpt-5.6-sol","commands":{"search_query":[{"q":"news"}]}}`))
			group := &service.Group{ID: 42, Platform: service.PlatformOpenAI}
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 2}})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})

			h.AlphaSearch(c)

			require.Equal(t, tc.wantCalls, upstream.calls)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, tc.wantBody, rec.Body.String())
			require.Empty(t, repo.rateLimitedIDs)
			if tc.wantStatus == http.StatusOK {
				require.Len(t, usage.created, 1)
				require.Equal(t, tc.successAccount, (<-usage.created).AccountID)
				require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			} else {
				require.Empty(t, usage.created)
				require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
			}
		})
	}
}
