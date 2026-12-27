package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func qualityTestRows(now time.Time, n, first int, read int64) []QualityUsageSample {
	rows := make([]QualityUsageSample, 0, n)
	for i := range n {
		rows = append(rows, QualityUsageSample{GroupID: 1, Model: "test-model", FirstMS: first, Input: 5000, Read: read, At: now.Add(-time.Duration(i+1) * time.Second)})
	}
	return rows
}

func TestQualityLocalAndCrossGroupRecovery(t *testing.T) {
	now := time.Now()
	p := QualityPolicy{Rules: defaultQualityRules()}
	a := qualityTestRows(now, 3, 20000, 4800)
	state, event := advanceQualityState(now, p, QualityState{}, a, nil, qualitySourceSignal{}, false)
	require.Equal(t, "paused", event)
	require.Equal(t, "slow", state.Reason)
	other := qualityTestRows(now.Add(time.Minute), 10, 1000, 4700)
	state, event = advanceQualityState(now.Add(time.Minute), p, state, nil, other, qualitySourceSignal{}, false)
	require.Empty(t, event)
	require.Equal(t, "paused", state.Phase)
	later := now.Add(11 * time.Minute)
	other = qualityTestRows(later, 10, 1000, 4700)
	state, event = advanceQualityState(later, p, state, nil, other, qualitySourceSignal{}, false)
	require.Equal(t, "trial_local", event)
	require.Equal(t, "trial", state.Phase)
	state, event = advanceQualityState(later.Add(time.Minute), p, state, other, other, qualitySourceSignal{}, false)
	require.Empty(t, event, "pre-trial samples must not restore routing")
	later = later.Add(11 * time.Minute)
	rows := qualityTestRows(later, 10, 1000, 4800)
	for i := range rows {
		rows[i].At = later.Add(-time.Duration(i+1) * time.Minute)
	}
	state, event = advanceQualityState(later, p, state, rows, nil, qualitySourceSignal{}, false)
	require.Equal(t, "restored", event)
	require.Equal(t, "healthy", state.Phase)
}

func TestQualityCacheAndUpstreamHysteresis(t *testing.T) {
	now := time.Now()
	p := QualityPolicy{Rules: defaultQualityRules()}
	slow := qualityTestRows(now, 10, 1500, 3000)
	state, event := advanceQualityState(now, p, QualityState{}, slow, nil, qualitySourceSignal{}, true)
	require.Equal(t, "paused", event)
	require.Equal(t, "cache", state.Reason)
	high := 99.
	okLatency := 1000.
	good := qualitySourceSignal{status: "matched", identity: [32]byte{1}, recent: qualitySourceMetrics{TTFT: &okLatency, Cache: &high, Success: &high}, hour: qualitySourceMetrics{Success: &high}}
	now = now.Add(11 * time.Minute)
	good.at = now
	state, event = advanceQualityState(now, p, state, nil, nil, good, true)
	require.Empty(t, event)
	// Re-reading one unchanged public window can never create a recovery streak.
	state, event = advanceQualityState(now.Add(6*time.Minute), p, state, nil, nil, good, true)
	require.Empty(t, event)
	for i := 1; i <= 5; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		good.at = at
		state, event = advanceQualityState(at, p, state, nil, nil, good, true)
	}
	require.Equal(t, "trial_upstream", event)
	require.Equal(t, "trial", state.Phase)
	// Healthy upstream alone cannot restore. A poor group-local cache returns to pause.
	at := now.Add(6 * time.Minute)
	slow = qualityTestRows(at, 10, 1500, 3000)
	state, event = advanceQualityState(at, p, state, slow, nil, good, true)
	require.Equal(t, "paused", event)
	require.Equal(t, "cache", state.Reason)
	for i := 0; i <= 6; i++ {
		at = now.Add(time.Duration(17+i) * time.Minute)
		good.at = at
		slow = qualityTestRows(at, 10, 1500, 3000)
		state, event = advanceQualityState(at, p, state, nil, slow, good, true)
		require.Empty(t, event, "local degradation vetoes good upstream data")
	}
}

func TestQualitySourceOnlyExactUniqueKeyAndFreshWindows(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	keys := map[string]string{"1": "abcd-1111-zzzz", "2": "abcd-2222-zzzz", "3": "abcd-3333-zzzz", "4": "abcd-3333-zzzz", "5": "efgh-4444-rrrr"}
	groups := map[string]string{"1": "shared-alpha", "2": "shared-beta", "3": "ambiguous", "4": "another", "5": "auto"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/token/":
			if r.Header.Get("Authorization") != "Bearer fixture-token" {
				w.WriteHeader(401)
				return
			}
			items := []qualityToken{}
			for _, id := range []string{"1", "2", "3", "4", "5"} {
				n := int64(id[0] - '0')
				items = append(items, qualityToken{ID: n, Key: qualityMask(keys[id]), Group: groups[id], Status: 1})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"total": len(items), "items": items}})
		case "/api/token/batch/keys":
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-token" {
				w.WriteHeader(401)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"keys": keys}})
		case "/status/data.json":
			if r.Header.Get("Authorization") != "" {
				w.WriteHeader(400)
				return
			}
			val := 99.
			ttft := 1200.
			ms := []qualitySourceMetrics{{Name: "shared-alpha", TTFT: &ttft, Cache: &val, Success: &val}}
			_ = json.NewEncoder(w).Encode(qualitySourceData{Version: 3, qualitySourceWindow: qualitySourceWindow{End: now.Unix(), Seconds: 300, Groups: ms}, Hour: qualitySourceWindow{End: now.Unix(), Seconds: 3600, Groups: ms}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	qc := qualitySourceClient{http: server.Client()}
	cfile := filepath.Join(t.TempDir(), "config.json")
	secret := filepath.Join(filepath.Dir(cfile), "secret.json")
	var cfg qualitySourceConfig
	cfg.Source = server.URL + "/status/iq/"
	cfg.Dynamic.ConsoleOrigin = server.URL
	cfg.Dynamic.AccountOrigins = []string{server.URL}
	cfg.Dynamic.SecretsFile = "secret.json"
	b, _ := json.Marshal(cfg)
	require.NoError(t, os.WriteFile(cfile, b, 0600))
	require.NoError(t, os.WriteFile(secret, []byte(`{"consoleToken":"fixture-token"}`), 0600))
	makeAccount := func(id int64, key, base string) *Account {
		return &Account{ID: id, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": key, "base_url": base}}
	}
	accts := []*Account{makeAccount(11, " sk-"+keys["1"]+" ", server.URL+"/v1"), makeAccount(12, keys["2"], server.URL), makeAccount(13, keys["3"], server.URL), makeAccount(14, keys["5"], server.URL), makeAccount(15, keys["1"], "https://unrelated.example/v1"), makeAccount(16, "abcd-9999-zzzz", server.URL)}
	got := qc.signals(context.Background(), cfile, accts, now)
	require.True(t, got[11].good(defaultQualityRules(), true))
	require.Equal(t, "no_window", got[12].status)
	require.Equal(t, "unmatched", got[13].status)
	require.Equal(t, "unmatched", got[14].status)
	require.NotContains(t, got, int64(15))
	require.Equal(t, "unmatched", got[16].status)
	got = qc.signals(context.Background(), cfile, accts, now.Add(4*time.Minute))
	require.Equal(t, "unavailable", got[11].status)
}

func TestQualityObserveDoesNotRequireFallback(t *testing.T) {
	ctx := context.Background()
	const group = int64(100)
	repo := stubOpenAIAccountRepo{accounts: []Account{compositePoolTestAccount(1, PlatformOpenAI, group, 0, nil)}}
	svc := &OpenAIGatewayService{qualityScheduling: newQualityScheduling(&SettingService{settingRepo: &adminComplianceRepoStub{}}, repo, nil)}
	svc.qualityScheduling.ready = true
	p := QualityPolicy{Mode: "observe", Continuation: "strict", Accounts: []int64{1}, Rules: defaultQualityRules()}
	saved, err := svc.SaveQualityPolicy(ctx, group, p)
	require.NoError(t, err)
	require.Empty(t, saved.Fallbacks)
	saved.Mode = "enforce"
	_, err = svc.SaveQualityPolicy(ctx, group, saved)
	require.ErrorIs(t, err, errQualityConfig)
	saved.Mode, saved.Accounts = "observe", nil
	_, err = svc.SaveQualityPolicy(ctx, group, saved)
	require.ErrorIs(t, err, errQualityConfig)
}

func TestQualitySchedulerOverridesStickyAndKeepsOrderedFallbacks(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	ctx := context.Background()
	group := int64(100)
	other := int64(101)
	a := compositePoolTestAccount(1, PlatformOpenAI, group, 0, nil)
	a.GroupIDs = append(a.GroupIDs, other)
	b := compositePoolTestAccount(2, PlatformOpenAI, group, 100, nil)
	f1 := compositePoolTestAccount(3, PlatformOpenAI, group, 50, nil)
	f2 := compositePoolTestAccount(4, PlatformOpenAI, group, 1, nil)
	for _, advanced := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "advanced"}[advanced], func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			cache := &compositePoolTestCache{}
			accounts := []Account{a, b, f1, f2}
			svc := newCompositePoolTestService(accounts, cache)
			if advanced {
				svc = newCompositePoolAdvancedTestService(t, accounts, cache)
			}
			q := &qualityScheduling{policies: map[int64]QualityPolicy{}, states: map[QualityUsageKey]QualityState{}, lastEvent: map[string]time.Time{}}
			svc.qualityScheduling = q
			p := QualityPolicy{GroupID: group, Mode: "observe", Continuation: "strict", Accounts: []int64{1}, Fallbacks: []int64{3, 4}, Rules: defaultQualityRules()}
			q.policies[group] = p
			q.states[QualityUsageKey{group, 1}] = QualityState{Phase: "paused"}
			require.NoError(t, svc.setStickySessionAccountID(ctx, &group, "sticky-test", 1, time.Hour))
			pick := func(g *int64, ex map[int64]struct{}) int64 {
				sel, _, err := svc.SelectAccountWithScheduler(ctx, g, "", "sticky-test", "gpt-4o", ex, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, sel)
				require.True(t, svc.QualityAllowsSelection(sel))
				defer qualityRelease(sel)
				return sel.Account.ID
			}
			require.EqualValues(t, 1, pick(&group, nil), "observation does not alter routing")
			p.Mode = "enforce"
			q.policies[group] = p
			require.EqualValues(t, 2, pick(&group, nil), "old sticky blocked and fallbacks not allowed to race the regular pool")
			require.EqualValues(t, 1, pick(&other, nil), "same account stays eligible in the other group")
			require.EqualValues(t, 3, pick(&group, map[int64]struct{}{2: {}}), "fallback order beats scheduler priority")
			require.EqualValues(t, 4, pick(&group, map[int64]struct{}{2: {}, 3: {}}))
			q.states[QualityUsageKey{group, 1}] = QualityState{Phase: "trial"}
			q.trialAt, q.lastTrial = make(map[int64]time.Time), make(map[int64]int64)
			trial, _, err := svc.SelectAccountWithScheduler(ctx, &group, "", "brand-new-session", "gpt-4o", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.EqualValues(t, 1, trial.Account.ID, "Redis cache miss is eligible for a canary")
			require.True(t, svc.QualityAllowsSelection(trial))
			require.True(t, trial.QualityTrial())
			qualityRelease(trial)

			delete(q.trialAt, group)
			require.NoError(t, svc.setStickySessionAccountID(ctx, &group, "sticky-test", 2, time.Hour))
			require.EqualValues(t, 2, pick(&group, nil), "trial does not move an ordinary sticky request")
			require.Empty(t, q.trialAt, "ordinary sticky traffic does not consume a trial slot")
			for _, owner := range []int64{3, 1} {
				delete(q.trialAt, group)
				require.NoError(t, svc.setStickySessionAccountID(ctx, &group, "sticky-test", owner, time.Hour))
				trial, _, err := svc.SelectAccountWithScheduler(ctx, &group, "", "sticky-test", "gpt-4o", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.EqualValues(t, 1, trial.Account.ID, "fallback or blocked affinity can supply a canary")
				require.True(t, trial.QualityTrial())
				id, err := svc.getStickySessionAccountID(ctx, &group, "sticky-test")
				require.NoError(t, err)
				require.Equal(t, owner, id, "trial selection does not rewrite affinity")
				qualityRelease(trial)
			}
			q.states[QualityUsageKey{group, 1}] = QualityState{Phase: "paused"}
			if advanced {
				r := "resp_quality_test"
				require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, group, r, 1, time.Hour))
				_, _, err := svc.SelectAccountWithScheduler(ctx, &group, r, "", "gpt-4o", nil, OpenAIUpstreamTransportAny, false)
				require.ErrorIs(t, err, ErrQualityContinuationPaused)
				p.Continuation = "preserve"
				q.policies[group] = p
				sel, decision, err := svc.SelectAccountWithScheduler(ctx, &group, r, "", "gpt-4o", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.True(t, decision.StickyPreviousHit)
				require.EqualValues(t, 1, sel.Account.ID)
				require.True(t, svc.QualityAllowsPinnedTurn(ctx, &group, 1, r, OpenAIEndpointCapabilityResponses))
				require.False(t, svc.QualityAllowsPinnedTurn(ctx, &group, 1, "", OpenAIEndpointCapabilityResponses))
				qualityRelease(sel)
			}
		})
	}
}

func TestQualityCanonicalKeyKeepsMaskedCollisionDistinct(t *testing.T) {
	a, b := "abcd-1234-qrst", "abcd-5678-qrst"
	require.Equal(t, qualityMask(a), qualityMask(b))
	require.NotEqual(t, qualityCanonical(a), qualityCanonical(b))
	require.Equal(t, a, qualityCanonical(" sk-"+a+" "))
	require.True(t, strings.Contains(qualityMask(a), "*"))
}
