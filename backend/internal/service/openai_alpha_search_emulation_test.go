//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCodexAlphaSearchGroupOptIn(t *testing.T) {
	channel := Channel{
		ID: 1, Status: StatusActive, GroupIDs: []int64{10, 20, 30}, RestrictModels: true,
		FeaturesConfig: map[string]any{featureKeyCodexAlphaSearchGroups: map[string]any{"10": true, "30": true}},
		ModelPricing:   []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"allowed"}}},
	}
	svc := &OpenAIGatewayService{channelService: newTestChannelService(makeStandardRepo(channel, map[int64]string{10: PlatformOpenAI, 20: PlatformOpenAI, 30: PlatformComposite}))}
	for _, test := range []struct {
		groupID int64
		model   string
		body    string
		want    bool
		wantErr error
	}{
		{10, "allowed", `{"commands":{"search_query":[{"q":"x"}]}}`, true, nil},
		{20, "allowed", `{"commands":{"search_query":[{"q":"x"}]}}`, false, nil},
		{30, "allowed", `{"commands":{"search_query":[{"q":"x"}]}}`, true, nil},
		{10, "denied", `{"commands":{"search_query":[{"q":"x"}]}}`, false, errAlphaSearchModelDenied},
		{10, "allowed", `{"commands":{"literature_search_query":[{"q":"x"}]}}`, false, nil},
	} {
		ctx := context.WithValue(context.Background(), ctxkey.ForcePlatform, PlatformOpenAI)
		enabled, err := svc.ShouldEmulateAlphaSearch(ctx, &test.groupID, test.model, []byte(test.body))
		require.Equal(t, test.want, enabled)
		require.ErrorIs(t, err, test.wantErr)
	}
}

func TestCodexAlphaSearchQueries(t *testing.T) {
	queries, err := parseCodexAlphaSearchQueries([]byte(`{"input":"private context","settings":{"external_web_access":true},"commands":{"search_query":[{"q":" news ","recency":2,"domains":["EXAMPLE.com"]},{"q":"another"}],"open":null}}`))
	require.NoError(t, err)
	require.Len(t, queries, 2)
	require.Equal(t, "news", queries[0].Query)
	require.Equal(t, 2, queries[0].RecencyDays)
	require.Equal(t, []string{"example.com"}, queries[0].Domains)
	for _, body := range []string{
		`{"commands":{"search_query":[{"q":""}]}}`,
		`{"commands":{"search_query":[{"q":"good","domains":["example.com OR *"]}]}}`,
		`{"commands":{"search_query":[{"q":"good","recency":-1}]}}`,
	} {
		_, err := parseCodexAlphaSearchQueries([]byte(body))
		require.ErrorIs(t, err, errAlphaSearchBadQuery)
	}
	for _, body := range []string{
		`{"settings":{"external_web_access":false},"commands":{"search_query":[{"q":"good"}]}}`,
		`{"commands":{"search_query":[{"q":"good"}],"open":[{"ref_id":"turn0search0"}]}}`,
	} {
		_, err := parseCodexAlphaSearchQueries([]byte(body))
		require.ErrorIs(t, err, errAlphaSearchUnsupported)
	}
}

func TestCodexAlphaSearchResults(t *testing.T) {
	ctx := context.Background()
	queries, err := parseCodexAlphaSearchQueries([]byte(`{"commands":{"search_query":[{"q":"first","domains":["example.com"]},{"q":"second"}]}}`))
	require.NoError(t, err)
	response, providers, err := runCodexAlphaSearch(ctx, queries, func(_ context.Context, req websearch.SearchRequest) (*websearch.SearchResponse, string, error) {
		if req.Query == "first" {
			return &websearch.SearchResponse{Results: []websearch.SearchResult{
				{URL: "https://example.com/article", Title: "Title", Snippet: "Excerpt"},
				{URL: "https://notexample.com/article"},
				{URL: "javascript:alert(1)"},
			}}, "tavily", nil
		}
		return &websearch.SearchResponse{Results: []websearch.SearchResult{
			{URL: "https://example.com/article"}, {URL: "https://example.org/article", Title: "Second"},
		}}, "brave", nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"brave", "tavily"}, providers)
	require.Equal(t, []codexAlphaSearchResult{
		{Type: "text_result", RefID: "turn0search0", URL: "https://example.com/article", Title: "Title"},
		{Type: "text_result", RefID: "turn0search1", URL: "https://example.org/article", Title: "Second"},
	}, response.Results)
	require.Contains(t, response.Output, "Excerpt")
	response, _, err = runCodexAlphaSearch(ctx, queries, func(context.Context, websearch.SearchRequest) (*websearch.SearchResponse, string, error) {
		return &websearch.SearchResponse{}, "brave", nil
	})
	require.NoError(t, err)
	require.Empty(t, response.Results)
	require.NotEmpty(t, response.Output)
	_, _, err = runCodexAlphaSearch(ctx, queries, func(context.Context, websearch.SearchRequest) (*websearch.SearchResponse, string, error) {
		return nil, "", errors.New("provider detail")
	})
	require.ErrorIs(t, err, errAlphaSearchUnavailable)
}

func TestCodexAlphaSearchUnavailableDoesNotWriteBillableResponse(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	svc := &OpenAIGatewayService{}
	result, account, err := svc.ForwardEmulatedAlphaSearch(context.Background(), ctx, []byte(`{"commands":{"search_query":[{"q":"test"}]}}`), "test-model")
	require.Nil(t, result)
	require.Nil(t, account)
	require.ErrorIs(t, err, errAlphaSearchUnavailable)
	status, _, _ := AlphaSearchEmulationErrorDetails(err)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.False(t, ctx.Writer.Written())
}

func TestCodexAlphaSearchBillingUsesDedicatedAccount(t *testing.T) {
	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	users := &openAIRecordUsageUserRepoStub{}
	svc := newOpenAIRecordUsageServiceForTest(usage, users, &openAIRecordUsageSubRepoStub{}, nil)
	account := &Account{ID: 42, Platform: "local_web_search", Type: "internal", Status: StatusDisabled,
		Extra: map[string]any{codexAlphaSearchBillingMarker: true}}
	group := &Group{ID: 10, Platform: PlatformOpenAI, RateMultiplier: 2, WebSearchPricePerCall: float64Ptr(0.012)}
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "reused-client-id")
	err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{RequestID: "web_search:unique", Model: "test-model", WebSearchCalls: 1},
		APIKey: &APIKey{ID: 1, GroupID: &group.ID, Group: group}, User: &User{ID: 2}, Account: account,
		InboundEndpoint: "/v1/alpha/search", UpstreamEndpoint: "/internal/web-search/brave+tavily",
	})
	require.NoError(t, err)
	require.Equal(t, 1, users.deductCalls)
	require.InDelta(t, 0.024, users.lastAmount, 1e-12)
	require.Equal(t, 1, usage.calls)
	require.Equal(t, account.ID, usage.lastLog.AccountID)
	require.Equal(t, "web_search:unique", usage.lastLog.RequestID)
	require.Equal(t, "/internal/web-search/brave+tavily", *usage.lastLog.UpstreamEndpoint)
	require.NotNil(t, usage.lastLog.AccountStatsCost)
	require.Zero(t, *usage.lastLog.AccountStatsCost)
}

func TestCodexAlphaSearchAuditIncludesAllQueries(t *testing.T) {
	body := []byte(`{"commands":{"search_query":[{"q":"first query"},{"q":"second query"}]}}`)
	for _, query := range []string{"first query", "second query"} {
		require.Contains(t, ExtractContentModerationText(ContentModerationProtocolOpenAIAlphaSearch, body), query)
	}
}
