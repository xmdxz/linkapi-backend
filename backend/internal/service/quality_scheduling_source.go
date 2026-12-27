package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var errQualitySource = errors.New("quality status source unavailable")

type qualitySourceClient struct{ http *http.Client }

func newQualitySourceClient() qualitySourceClient {
	return qualitySourceClient{&http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type qualitySourceConfig struct {
	Source  string `json:"source"`
	Dynamic struct {
		ConsoleOrigin  string   `json:"consoleOrigin"`
		AccountOrigins []string `json:"accountOrigins"`
		SecretsFile    string   `json:"secretsFile"`
	} `json:"dynamic"`
}

func qualityReadJSON(path string, value any) error {
	f, err := os.Open(path)
	if err != nil {
		return errQualitySource
	}
	defer f.Close()
	return qualityDecode(f, 32768, value)
}
func qualityDecode(r io.Reader, limit int64, value any) error {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(raw)) > limit || json.Unmarshal(raw, value) != nil {
		return errQualitySource
	}
	return nil
}
func qualityHTTPS(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil
	}
	return u
}
func qualityOrigin(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return host + "\x00" + port
}
func (c qualitySourceClient) request(ctx context.Context, u, token string, body any, value any) error {
	method := http.MethodGet
	var data io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return errQualitySource
		}
		data = bytes.NewReader(b)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, u, data)
	if err != nil {
		return errQualitySource
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errQualitySource
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errQualitySource
	}
	return qualityDecode(resp.Body, 2<<20, value)
}
func (c qualitySourceClient) console(ctx context.Context, u, token string, body, value any) error {
	var env struct {
		Success bool
		Data    json.RawMessage
	}
	if c.request(ctx, u, token, body, &env) != nil || !env.Success || json.Unmarshal(env.Data, value) != nil {
		return errQualitySource
	}
	return nil
}
func qualityCanonical(s string) string { return strings.TrimPrefix(strings.TrimSpace(s), "sk-") }
func qualityMask(k string) string {
	if len(k) <= 4 {
		return strings.Repeat("*", len(k))
	}
	if len(k) <= 8 {
		return k[:2] + "****" + k[len(k)-2:]
	}
	return k[:4] + "**********" + k[len(k)-4:]
}

type qualityToken struct {
	ID         int64
	Key, Group string
	Status     int
}
type qualitySourceMetrics struct {
	Name    string   `json:"name"`
	TTFT    *float64 `json:"avg_ttft_ms"`
	Success *float64 `json:"success_rate"`
	Cache   *float64 `json:"cache_rate"`
}
type qualitySourceWindow struct {
	End     int64                  `json:"window_end"`
	Seconds int                    `json:"window_seconds"`
	Groups  []qualitySourceMetrics `json:"groups"`
}
type qualitySourceData struct {
	qualitySourceWindow
	Version int                 `json:"schema_version"`
	Hour    qualitySourceWindow `json:"hour"`
}
type qualitySourceSignal struct {
	status       string
	at           time.Time
	recent, hour qualitySourceMetrics
	identity     [32]byte
}

func (w qualitySourceWindow) group(name string) (qualitySourceMetrics, bool) {
	var v qualitySourceMetrics
	found := false
	for _, m := range w.Groups {
		if m.Name == name {
			if found {
				return v, false
			}
			v = m
			found = true
		}
	}
	return v, found
}

// A masked value only narrows the reveal request. No mask, label, model, or rate ever maps a local account.
func (c qualitySourceClient) match(ctx context.Context, console, token string, local map[int64]string) (map[int64]qualityToken, error) {
	aliases := make(map[string]bool, len(local)*2)
	for _, k := range local {
		aliases[k] = true
		aliases[qualityMask(k)] = true
	}
	var found []qualityToken
	seen := make(map[int64]bool)
	total := -1
	for p := 1; p <= 100; p++ {
		var page struct {
			Items []qualityToken
			Total *int
		}
		if c.console(ctx, fmt.Sprintf("%s/api/token/?p=%d&page_size=100", console, p), token, nil, &page) != nil || page.Total == nil || *page.Total < 0 || *page.Total > 10000 || page.Items == nil || len(page.Items) > 100 || (total >= 0 && total != *page.Total) {
			return nil, errQualitySource
		}
		total = *page.Total
		for _, t := range page.Items {
			if t.ID <= 0 || seen[t.ID] {
				return nil, errQualitySource
			}
			seen[t.ID] = true
			if aliases[qualityCanonical(t.Key)] {
				found = append(found, t)
			}
		}
		if len(seen) == total {
			break
		}
		if len(seen) > total || len(page.Items) == 0 {
			return nil, errQualitySource
		}
	}
	if len(seen) != total {
		return nil, errQualitySource
	}
	byKey := make(map[string][]qualityToken)
	for start := 0; start < len(found); start += 100 {
		batch := found[start:min(start+100, len(found))]
		ids := make([]int64, 0, len(batch))
		for _, t := range batch {
			ids = append(ids, t.ID)
		}
		var result struct{ Keys map[string]string }
		if c.console(ctx, console+"/api/token/batch/keys", token, map[string][]int64{"ids": ids}, &result) != nil || result.Keys == nil {
			return nil, errQualitySource
		}
		for _, t := range batch {
			k := qualityCanonical(result.Keys[strconv.FormatInt(t.ID, 10)])
			if k == "" {
				return nil, errQualitySource
			}
			if aliases[k] {
				t.Key = ""
				byKey[k] = append(byKey[k], t)
			}
		}
	}
	matches := make(map[int64]qualityToken)
	for id, k := range local {
		a := byKey[k]
		if len(a) == 1 && a[0].Status == 1 && a[0].Group != "" && !strings.EqualFold(a[0].Group, "auto") && !strings.EqualFold(a[0].Group, "default") {
			matches[id] = a[0]
		}
	}
	return matches, nil
}
func (c qualitySourceClient) signals(ctx context.Context, file string, accounts []*Account, now time.Time) map[int64]qualitySourceSignal {
	out := make(map[int64]qualitySourceSignal)
	if file == "" {
		return out
	}
	var cfg qualitySourceConfig
	if qualityReadJSON(file, &cfg) != nil {
		return out
	}
	origin := qualityHTTPS(cfg.Dynamic.ConsoleOrigin)
	src := qualityHTTPS(cfg.Source)
	if origin == nil || src == nil || (origin.Path != "" && origin.Path != "/") || !strings.HasSuffix(src.Path, "/iq/") {
		return out
	}
	allow := make(map[string]bool)
	for _, str := range cfg.Dynamic.AccountOrigins {
		if u := qualityHTTPS(str); u != nil && (u.Path == "" || u.Path == "/") {
			allow[qualityOrigin(u)] = true
		}
	}
	local := make(map[int64]string)
	for _, a := range accounts {
		if a == nil || a.Type != AccountTypeAPIKey {
			continue
		}
		u := qualityHTTPS(a.GetCredential("base_url"))
		key := qualityCanonical(a.GetCredential("api_key"))
		if u != nil && allow[qualityOrigin(u)] && key != "" {
			local[a.ID] = key
			out[a.ID] = qualitySourceSignal{status: "unavailable"}
		}
	}
	if len(local) == 0 || cfg.Dynamic.SecretsFile == "" {
		return out
	}
	filePath := cfg.Dynamic.SecretsFile
	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(filepath.Dir(file), filePath)
	}
	var secrets struct {
		ConsoleToken string `json:"consoleToken"`
	}
	if qualityReadJSON(filePath, &secrets) != nil || strings.TrimSpace(secrets.ConsoleToken) == "" {
		return out
	}
	matches, err := c.match(ctx, strings.TrimSuffix(origin.String(), "/"), strings.TrimSpace(secrets.ConsoleToken), local)
	if err != nil {
		return out
	}
	for id := range local {
		if _, ok := matches[id]; !ok {
			out[id] = qualitySourceSignal{status: "unmatched"}
		}
	}
	if len(matches) == 0 {
		return out
	}
	var data qualitySourceData
	if c.request(ctx, src.ResolveReference(&url.URL{Path: "../data.json"}).String(), "", nil, &data) != nil || data.Version != 3 {
		return out
	}
	at := time.Unix(data.End, 0)
	hat := time.Unix(data.Hour.End, 0)
	if data.Seconds != 300 || data.Hour.Seconds != 3600 || now.Sub(at) > 3*time.Minute || at.After(now.Add(time.Minute)) || at.Sub(hat) > 4*time.Minute || hat.Sub(at) > time.Minute {
		return out
	}
	for id, t := range matches {
		r, ok := data.group(t.Group)
		h, hok := data.Hour.group(t.Group)
		if ok && hok {
			out[id] = qualitySourceSignal{status: "matched", at: at, recent: r, hour: h, identity: sha256.Sum256([]byte(local[id] + "\x00" + t.Group))}
		} else {
			out[id] = qualitySourceSignal{status: "no_window"}
		}
	}
	return out
}
func (s qualitySourceSignal) good(r QualityRules, needCache bool) bool {
	return s.status == "matched" && s.recent.TTFT != nil && *s.recent.TTFT > 0 && *s.recent.TTFT <= float64(r.RecoveryMS) && qualityAtLeast(s.recent.Success, 98) && qualityAtLeast(s.hour.Success, 95) && (!needCache || qualityAtLeast(s.recent.Cache, float64(r.CacheRecovery)))
}
func qualityAtLeast(v *float64, min float64) bool { return v != nil && *v >= min && *v <= 100 }
