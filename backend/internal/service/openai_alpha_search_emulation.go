package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	CodexAlphaSearchBillingPlatform  = "local_web_search"
	featureKeyCodexAlphaSearchGroups = "codex_alpha_search_groups"
	codexAlphaSearchBillingMarker    = "codex_alpha_search_billing"
	codexAlphaSearchProviderEndpoint = "/internal/web-search"
	codexAlphaSearchMaxQueries       = 5
	codexAlphaSearchMaxQueryBytes    = 1024
	codexAlphaSearchTimeout          = 25 * time.Second
)

var (
	errAlphaSearchUnavailable = errors.New("search unavailable")
	errAlphaSearchModelDenied = errors.New("search model denied")
	errAlphaSearchBadQuery    = errors.New("invalid search query")
	errAlphaSearchUnsupported = errors.New("unsupported web search commands or settings")
	alphaSearchDomainPattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
)

func AlphaSearchEmulationErrorDetails(err error) (int, string, string) {
	switch {
	case errors.Is(err, errAlphaSearchModelDenied):
		return http.StatusNotFound, "not_found_error", "Model is not available for this channel"
	case errors.Is(err, errAlphaSearchBadQuery):
		return http.StatusBadRequest, "invalid_request_error", "Provide one to five valid search queries"
	case errors.Is(err, errAlphaSearchUnsupported):
		return http.StatusBadRequest, "invalid_request_error", "Codex search emulation does not support these commands or settings"
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "upstream_error", "Web search provider timed out"
	default:
		return http.StatusServiceUnavailable, "upstream_error", "Web search provider is unavailable"
	}
}

func (s *OpenAIGatewayService) ShouldEmulateAlphaSearch(ctx context.Context, groupID *int64, model string, body []byte) (bool, error) {
	if s.channelService == nil || groupID == nil || gjson.GetBytes(body, "commands.search_query").Type == gjson.Null {
		return false, nil
	}
	lookup, err := s.channelService.lookupGroupChannel(ctx, *groupID)
	if err != nil {
		return false, errAlphaSearchUnavailable
	}
	if lookup == nil {
		return false, nil
	}
	groups, _ := lookup.channel.FeaturesConfig[featureKeyCodexAlphaSearchGroups].(map[string]any)
	enabled, _ := groups[strconv.FormatInt(*groupID, 10)].(bool)
	if !enabled {
		return false, nil
	}
	mapping := resolveMapping(lookup, *groupID, model)
	billingModel := billingModelForRestriction(mapping.BillingModelSource, model, mapping.MappedModel)
	if mapping.BillingModelSource == BillingModelSourceUpstream {
		billingModel = mapping.MappedModel
	}
	if checkRestricted(lookup, *groupID, billingModel) {
		return false, errAlphaSearchModelDenied
	}
	return true, nil
}

func isCodexAlphaSearchBillingAccount(account *Account) bool {
	return account != nil && account.Platform == CodexAlphaSearchBillingPlatform && account.Type == "internal" &&
		account.Extra[codexAlphaSearchBillingMarker] == true
}

func (s *OpenAIGatewayService) ForwardEmulatedAlphaSearch(ctx context.Context, c *gin.Context, body []byte, model string) (*OpenAIForwardResult, *Account, error) {
	SetActualOpenAIUpstreamEndpoint(c, codexAlphaSearchProviderEndpoint)
	queries, err := parseCodexAlphaSearchQueries(body)
	if err != nil {
		return nil, nil, err
	}
	manager := getWebSearchManager()
	if manager == nil || s.accountRepo == nil {
		return nil, nil, errAlphaSearchUnavailable
	}
	accounts, err := s.accountRepo.FindByExtraField(ctx, codexAlphaSearchBillingMarker, true)
	if err != nil || len(accounts) != 1 || !isCodexAlphaSearchBillingAccount(&accounts[0]) || accounts[0].Schedulable || accounts[0].Status != StatusDisabled {
		return nil, nil, errAlphaSearchUnavailable
	}
	account := &accounts[0]
	start := time.Now()
	searchCtx, cancel := context.WithTimeout(ctx, codexAlphaSearchTimeout)
	defer cancel()
	response, providers, err := runCodexAlphaSearch(searchCtx, queries, manager.SearchWithBestProvider)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(start).Milliseconds())
	if err != nil {
		return nil, nil, err
	}
	endpoint := codexAlphaSearchProviderEndpoint + "/" + strings.Join(providers, "+")
	SetActualOpenAIUpstreamEndpoint(c, endpoint)
	c.JSON(http.StatusOK, response)
	return &OpenAIForwardResult{
		RequestID:        "web_search:" + generateRequestID(),
		Model:            model,
		UpstreamEndpoint: endpoint,
		Duration:         time.Since(start),
		WebSearchCalls:   1,
	}, account, nil
}

func parseCodexAlphaSearchQueries(body []byte) ([]websearch.SearchRequest, error) {
	if gjson.GetBytes(body, "settings.external_web_access").Type == gjson.False {
		return nil, errAlphaSearchUnsupported
	}
	commands := gjson.GetBytes(body, "commands")
	for key, value := range commands.Map() {
		if key != "search_query" && value.Type != gjson.Null && !(value.IsArray() && len(value.Array()) == 0) {
			return nil, errAlphaSearchUnsupported
		}
	}
	queries := commands.Get("search_query")
	entries := queries.Array()
	if !queries.IsArray() || len(entries) == 0 || len(entries) > codexAlphaSearchMaxQueries {
		return nil, errAlphaSearchBadQuery
	}
	requests := make([]websearch.SearchRequest, 0, len(entries))
	for _, entry := range entries {
		text := entry.Get("q")
		query := strings.TrimSpace(text.String())
		if !entry.IsObject() || text.Type != gjson.String || query == "" || len(query) > codexAlphaSearchMaxQueryBytes {
			return nil, errAlphaSearchBadQuery
		}
		request := websearch.SearchRequest{Query: query, MaxResults: webSearchDefaultMaxResults, AttemptTimeout: 6 * time.Second}
		for key, value := range entry.Map() {
			if value.Type == gjson.Null {
				continue
			}
			switch key {
			case "q":
			case "recency":
				days, err := strconv.Atoi(value.Raw)
				if err != nil || days < 0 || days > 3650 {
					return nil, errAlphaSearchBadQuery
				}
				request.RecencyDays = days
			case "domains":
				domains := value.Array()
				if !value.IsArray() || len(domains) > 10 {
					return nil, errAlphaSearchBadQuery
				}
				for _, item := range domains {
					domain := strings.ToLower(strings.TrimSpace(item.String()))
					if item.Type != gjson.String || len(domain) > 253 || !alphaSearchDomainPattern.MatchString(domain) {
						return nil, errAlphaSearchBadQuery
					}
					request.Domains = append(request.Domains, domain)
				}
			default:
				return nil, errAlphaSearchUnsupported
			}
		}
		requests = append(requests, request)
	}
	return requests, nil
}

type codexAlphaSearchResult struct {
	Type  string `json:"type"`
	RefID string `json:"ref_id"`
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

type codexAlphaSearchResponse struct {
	Output  string                   `json:"output"`
	Results []codexAlphaSearchResult `json:"results"`
}

func runCodexAlphaSearch(ctx context.Context, queries []websearch.SearchRequest, search func(context.Context, websearch.SearchRequest) (*websearch.SearchResponse, string, error)) (codexAlphaSearchResponse, []string, error) {
	response := codexAlphaSearchResponse{Results: make([]codexAlphaSearchResult, 0)}
	seen := make(map[string]struct{})
	var providers []string
	var output strings.Builder
	for _, query := range queries {
		results, provider, err := search(ctx, query)
		if err != nil || results == nil {
			if ctx.Err() != nil {
				return codexAlphaSearchResponse{}, nil, ctx.Err()
			}
			return codexAlphaSearchResponse{}, nil, errAlphaSearchUnavailable
		}
		if !slices.Contains(providers, provider) {
			providers = append(providers, provider)
		}
		for _, result := range results.Results[:min(len(results.Results), query.MaxResults)] {
			urlValue := strings.TrimSpace(result.URL)
			if len(urlValue) > 4096 {
				continue
			}
			parsed, err := url.Parse(urlValue)
			if err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
				continue
			}
			if len(query.Domains) > 0 && !slices.ContainsFunc(query.Domains, func(domain string) bool {
				host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
				return host == domain || strings.HasSuffix(host, "."+domain)
			}) {
				continue
			}
			if _, duplicate := seen[urlValue]; duplicate {
				continue
			}
			seen[urlValue] = struct{}{}
			ref := fmt.Sprintf("turn0search%d", len(response.Results))
			title := limitAlphaSearchText(result.Title, 300)
			response.Results = append(response.Results, codexAlphaSearchResult{Type: "text_result", RefID: ref, URL: urlValue, Title: title})
			fmt.Fprintf(&output, "[%s] %s\n%s\n%s\n\n", ref, title, urlValue, limitAlphaSearchText(result.Snippet, 1000))
		}
	}
	response.Output = strings.TrimSpace(output.String())
	if response.Output == "" {
		response.Output = "No web search results found."
	}
	slices.Sort(providers)
	return response, providers, nil
}

func limitAlphaSearchText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	for !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
