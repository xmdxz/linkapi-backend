package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The quality scheduler knows only this private, provider-independent protocol.
const qualityGatewayEndpoint = "http://pelican-health/internal/v1/channel-health/batch"
const qualityGatewayBatch = 100

type qualitySourceClient struct {
	http      *http.Client
	tokenFile string
}

func newQualitySourceClient(socket, tokenFile string) *qualitySourceClient {
	if !filepath.IsAbs(socket) || !filepath.IsAbs(tokenFile) {
		return nil
	}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return &qualitySourceClient{tokenFile: tokenFile, http: &http.Client{
		Timeout:       12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socket)
			},
			DisableCompression: true, MaxIdleConnsPerHost: 1, IdleConnTimeout: 30 * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
		},
	}}
}

type qualityGatewayAccount struct {
	Ref         string `json:"account_ref"`
	Origin      string `json:"origin"`
	Fingerprint string `json:"key_fingerprint"`
	SuffixHint  string `json:"suffix_hint,omitempty"`
}
type qualityGatewayQuery struct {
	Version  int                     `json:"version"`
	Accounts []qualityGatewayAccount `json:"accounts"`
}
type qualitySourceMetrics struct {
	Samples *int64   `json:"sample_count"`
	TTFT    *float64 `json:"first_token_ms"`
	Success *float64 `json:"success_percent"`
	Cache   *float64 `json:"cache_hit_percent"`
}
type qualityGatewayWindow struct {
	qualitySourceMetrics
	End int64 `json:"as_of"`
}
type qualityGatewayRow struct {
	Ref     string                `json:"account_ref"`
	Status  string                `json:"status"`
	Channel string                `json:"channel_ref"`
	Recent  *qualityGatewayWindow `json:"recent"`
	Hour    *qualityGatewayWindow `json:"hour"`
}
type qualityGatewayReply struct {
	Version  int                 `json:"version"`
	Accounts []qualityGatewayRow `json:"accounts"`
}
type qualitySourceSignal struct {
	status       string
	at           time.Time
	recent, hour qualitySourceMetrics
	identity     [32]byte
}

func qualityGatewayDigest(secret, kind, value string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = io.WriteString(mac, "channel-health-v1\x00"+kind+"\x00"+value)
	return hex.EncodeToString(mac.Sum(nil))
}

func qualityGatewayOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port != "" && port != "443" {
		return "https://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + host
}

func qualityGatewayToken(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0007 != 0 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil || len(data) > 256 {
		return ""
	}
	token := strings.TrimSpace(string(data))
	if len(token) < 32 || strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return ""
	}
	return token
}

func (c *qualitySourceClient) signals(ctx context.Context, accounts []*Account, now time.Time) map[int64]qualitySourceSignal {
	out := make(map[int64]qualitySourceSignal)
	secret := qualityGatewayToken(c.tokenFile)
	if secret == "" {
		return out
	}
	inputs := make([]qualityGatewayAccount, 0, len(accounts))
	for _, a := range accounts {
		if a == nil || a.ID < 1 || a.Type != AccountTypeAPIKey {
			continue
		}
		origin, key := qualityGatewayOrigin(a.GetCredential("base_url")), strings.TrimSpace(a.GetCredential("api_key"))
		if origin == "" || key == "" || len(key) > 4096 {
			continue
		}
		input := qualityGatewayAccount{Ref: strconv.FormatInt(a.ID, 10), Origin: origin, Fingerprint: qualityGatewayDigest(secret, "key", key)}
		if len(key) >= 4 {
			suffix := key[len(key)-4:]
			if strings.IndexFunc(suffix, func(r rune) bool { return r < '!' || r > '~' }) < 0 {
				input.SuffixHint = qualityGatewayDigest(secret, "suffix", suffix)
			}
		}
		inputs = append(inputs, input)
	}
	for start := 0; start < len(inputs) && ctx.Err() == nil; start += qualityGatewayBatch {
		batch := inputs[start:min(len(inputs), start+qualityGatewayBatch)]
		rows := c.lookup(ctx, secret, batch)
		for _, input := range batch {
			id, _ := strconv.ParseInt(input.Ref, 10, 64)
			row := rows[input.Ref]
			signal := row.signal(now)
			if signal.status == "matched" {
				// Reset continuity on a changed origin, full key, or opaque channel identity.
				signal.identity = sha256.Sum256([]byte(input.Origin + "\x00" + input.Fingerprint + "\x00" + row.Channel))
			}
			out[id] = signal
		}
	}
	return out
}

func (c *qualitySourceClient) lookup(ctx context.Context, secret string, inputs []qualityGatewayAccount) map[string]qualityGatewayRow {
	body, err := json.Marshal(qualityGatewayQuery{Version: 1, Accounts: inputs})
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qualityGatewayEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	const limit = 128 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	var output qualityGatewayReply
	if err != nil || len(data) > limit || json.Unmarshal(data, &output) != nil || output.Version != 1 || len(output.Accounts) != len(inputs) {
		return nil
	}
	expected := make(map[string]bool, len(inputs))
	for _, input := range inputs {
		expected[input.Ref] = true
	}
	rows := make(map[string]qualityGatewayRow, len(inputs))
	for _, row := range output.Accounts {
		if !expected[row.Ref] {
			return nil
		}
		delete(expected, row.Ref)
		rows[row.Ref] = row
	}
	return rows
}

func (r qualityGatewayRow) signal(now time.Time) qualitySourceSignal {
	switch r.Status {
	case "unmatched", "ambiguous", "unavailable", "no_window", "unsupported":
		return qualitySourceSignal{status: r.Status}
	case "matched":
		if len(r.Channel) != 64 || r.Recent == nil || r.Hour == nil {
			break
		}
		if _, err := hex.DecodeString(r.Channel); err != nil {
			break
		}
		at, hour := time.Unix(r.Recent.End, 0), time.Unix(r.Hour.End, 0)
		if now.Sub(at) > 3*time.Minute || at.After(now.Add(time.Minute)) || at.Sub(hour) > 4*time.Minute || hour.Sub(at) > time.Minute {
			break
		}
		return qualitySourceSignal{status: "matched", at: at, recent: r.Recent.qualitySourceMetrics, hour: r.Hour.qualitySourceMetrics}
	}
	return qualitySourceSignal{status: "unavailable"}
}

func (s qualitySourceSignal) good(r QualityRules, needCache bool) bool {
	return s.status == "matched" && (s.recent.Samples == nil || *s.recent.Samples > 0) && (s.hour.Samples == nil || *s.hour.Samples > 0) && s.recent.TTFT != nil && *s.recent.TTFT > 0 && *s.recent.TTFT <= float64(r.RecoveryMS) && qualityAtLeast(s.recent.Success, 98) && qualityAtLeast(s.hour.Success, 95) && (!needCache || qualityAtLeast(s.recent.Cache, float64(r.CacheRecovery)))
}
func qualityAtLeast(v *float64, min float64) bool { return v != nil && *v >= min && *v <= 100 }
