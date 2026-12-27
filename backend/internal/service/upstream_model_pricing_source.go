package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const upstreamModelPricingEndpoint = "http://pelican-health/internal/v1/model-pricing"

type modelPricingQuote struct {
	Currency      string   `json:"currency"`
	Unit          string   `json:"unit"`
	Basis         string   `json:"basis"`
	Input         *float64 `json:"input"`
	Output        *float64 `json:"output"`
	CacheRead     *float64 `json:"cache_read"`
	CacheWrite    *float64 `json:"cache_write"`
	CacheWrite1h  *float64 `json:"cache_write_1h"`
	CacheWrite12h *float64 `json:"cache_write_12h"`
}

func (q modelPricingQuote) channelPrice(model string) (ChannelModelPricing, bool) {
	if q.Currency != "USD" || q.Unit != "token" || q.Basis != "public_base" || !upstreamSyncValidPrice(q.Input, true) || !upstreamSyncValidPrice(q.Output, false) {
		return ChannelModelPricing{}, false
	}
	for _, optional := range []*float64{q.CacheRead, q.CacheWrite, q.CacheWrite1h, q.CacheWrite12h} {
		if optional != nil && !upstreamSyncValidPrice(optional, false) {
			return ChannelModelPricing{}, false
		}
	}
	return ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeToken, InputPrice: q.Input, OutputPrice: q.Output, CacheReadPrice: q.CacheRead, CacheWritePrice: q.CacheWrite, CacheWrite1hPrice: q.CacheWrite1h, CacheWrite12hPrice: q.CacheWrite12h}, true
}

func (c *qualitySourceClient) modelPricing(ctx context.Context, origin string) map[string]modelPricingQuote {
	secret := qualityGatewayToken(c.tokenFile)
	if secret == "" {
		return nil
	}
	body, _ := json.Marshal(map[string]any{"version": 1, "origin": origin})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamModelPricingEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	const limit = 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil
	}
	var reply struct {
		Version int                          `json:"version"`
		AsOf    int64                        `json:"as_of"`
		Origin  string                       `json:"origin"`
		Quotes  map[string]modelPricingQuote `json:"quotes"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.Version != 1 || reply.Origin != origin || len(reply.Quotes) > upstreamModelSyncMaxModels {
		return nil
	}
	age := time.Since(time.Unix(reply.AsOf, 0))
	if age < -time.Minute || age > upstreamModelSyncInterval {
		return nil
	}
	for id := range reply.Quotes {
		if len(id) == 0 || len(id) > 256 || strings.ContainsAny(id, "*\x00\r\n\t") {
			return nil
		}
	}
	return reply.Quotes
}
