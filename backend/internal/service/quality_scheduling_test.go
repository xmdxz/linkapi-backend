package service

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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

func TestQualityGatewayUsesUnixSocketAndOnlyFingerprints(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	socketDir, err := os.MkdirTemp("", "quality-v1-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "g.sock")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	const secret = "test-gateway-secret-adequate-length"
	const key = "sk-test-complete-secret-1496"
	secretFile := filepath.Join(socketDir, "token")
	require.NoError(t, os.WriteFile(secretFile, []byte(secret), 0600))
	latency, high := 1200., 99.
	mode := atomic.Int32{}
	testServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/internal/v1/channel-health/batch", r.URL.Path)
		assert.Equal(t, "Bearer "+secret, r.Header.Get("Authorization"))
		b, e := io.ReadAll(r.Body)
		assert.NoError(t, e)
		assert.NotContains(t, string(b), key)
		var req qualityGatewayQuery
		if !assert.NoError(t, json.Unmarshal(b, &req)) || !assert.Len(t, req.Accounts, 2) {
			w.WriteHeader(400)
			return
		}
		assert.Equal(t, 1, req.Version)
		assert.Equal(t, qualityGatewayAccount{Ref: "11", Origin: "https://fixture.invalid", Fingerprint: qualityGatewayDigest(secret, "key", key), SuffixHint: qualityGatewayDigest(secret, "suffix", "1496")}, req.Accounts[0])
		if mode.Load() == 2 {
			http.Redirect(w, r, "https://example.invalid/never-follow", http.StatusTemporaryRedirect)
			return
		}
		matched := qualityGatewayRow{Ref: "11", Status: "matched", Channel: strings.Repeat("a", 64), Recent: &qualityGatewayWindow{End: now.Unix(), qualitySourceMetrics: qualitySourceMetrics{TTFT: &latency, Success: &high, Cache: &high}}, Hour: &qualityGatewayWindow{End: now.Unix(), qualitySourceMetrics: qualitySourceMetrics{Success: &high}}}
		second := qualityGatewayRow{Ref: "12", Status: "ambiguous"}
		if mode.Load() == 1 {
			second.Ref = matched.Ref
		}
		_ = json.NewEncoder(w).Encode(qualityGatewayReply{Version: 1, Accounts: []qualityGatewayRow{second, matched}})
	})}
	t.Cleanup(func() { _ = testServer.Close() })
	go func() { _ = testServer.Serve(listener) }()
	accts := []*Account{
		{ID: 11, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": key, "base_url": "https://Fixture.Invalid:443/private/v1"}},
		{ID: 12, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "different-1496", "base_url": "https://fixture.invalid"}},
		{ID: 13, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": key, "base_url": "https://user:pass@fixture.invalid/v1"}},
	}
	qc := newQualitySourceClient(socket, secretFile)
	got := qc.signals(context.Background(), accts, now)
	require.True(t, got[11].good(defaultQualityRules(), true))
	require.Equal(t, "ambiguous", got[12].status)
	require.NotContains(t, got, int64(13))
	require.Equal(t, "unavailable", qc.signals(context.Background(), accts, now.Add(4*time.Minute))[11].status)
	mode.Store(1)
	require.Equal(t, "unavailable", qc.signals(context.Background(), accts, now)[11].status, "duplicate references invalidate the entire reply")
	mode.Store(2)
	require.Equal(t, "unavailable", qc.signals(context.Background(), accts, now)[11].status)
}

type qualityMemorySettings struct{ adminComplianceRepoStub }

func (r *qualityMemorySettings) SetMultiple(ctx context.Context, values map[string]string) error {
	for k, v := range values {
		if e := r.Set(ctx, k, v); e != nil {
			return e
		}
	}
	return nil
}
func (r *qualityMemorySettings) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	m := make(map[string]string)
	for _, k := range keys {
		m[k] = r.values[k]
	}
	return m, nil
}

type qualityReaderFunc func(context.Context, []QualityUsageKey, time.Time) (map[QualityUsageKey][]QualityUsageSample, error)

func (f qualityReaderFunc) ReadQualityUsage(ctx context.Context, k []QualityUsageKey, since time.Time) (map[QualityUsageKey][]QualityUsageSample, error) {
	return f(ctx, k, since)
}

func TestQualityMasterDefaultsOffAndRestoresStandardEligibility(t *testing.T) {
	ctx := context.Background()
	group := int64(100)
	key := QualityUsageKey{GroupID: group, AccountID: 1}
	repo := &qualityMemorySettings{}
	accounts := stubOpenAIAccountRepo{accounts: []Account{compositePoolTestAccount(1, PlatformOpenAI, group, 0, nil), compositePoolTestAccount(2, PlatformOpenAI, group, 1, nil)}}
	reset := func() *OpenAIGatewayService {
		svc := &OpenAIGatewayService{qualityScheduling: newQualityScheduling(&SettingService{settingRepo: repo}, accounts, nil)}
		require.NoError(t, svc.qualityScheduling.load(ctx))
		return svc
	}
	svc := reset()
	p := QualityPolicy{Mode: "enforce", Continuation: "strict", Accounts: []int64{1}, Fallbacks: []int64{2}, Rules: defaultQualityRules()}
	p, err := svc.SaveQualityPolicy(ctx, group, p)
	require.NoError(t, err)
	require.NoError(t, repo.Set(ctx, qualityStateKey, qualitySnapshot(map[QualityUsageKey]QualityState{key: {GroupID: group, AccountID: 1, Revision: p.Revision, Phase: "paused"}})))
	svc = reset()
	q := svc.qualityScheduling
	selected := &AccountSelectionResult{Account: &Account{ID: 1}, qualityAdmission: &qualityAdmission{group: group}}
	require.False(t, svc.QualitySchedulingView().Enabled)
	require.Empty(t, svc.QualitySchedulingView().States, "upgrading from a build without a master switch must not enable an old policy")
	plan, _, _, _ := q.schedulePlan(group)
	require.Empty(t, plan.Fallbacks)
	q.usage = qualityReaderFunc(func(context.Context, []QualityUsageKey, time.Time) (map[QualityUsageKey][]QualityUsageSample, error) {
		t.Error("read usage while disabled")
		return nil, nil
	})
	q.evaluate(ctx)
	require.NoError(t, svc.SaveQualityMaster(ctx, true))
	q.states[key] = QualityState{GroupID: group, AccountID: 1, Revision: p.Revision, Phase: "paused"}
	require.False(t, svc.QualityAllowsPinnedTurn(ctx, &group, 1, "resp_old", OpenAIEndpointCapabilityResponses))
	require.False(t, svc.QualityAllowsSelection(selected))
	require.NoError(t, svc.SaveQualityMaster(ctx, false))
	require.True(t, svc.QualityAllowsPinnedTurn(ctx, &group, 1, "resp_old", OpenAIEndpointCapabilityResponses))
	require.True(t, svc.QualityAllowsSelection(selected))
	v := reset().QualitySchedulingView()
	require.False(t, v.Enabled)
	require.Empty(t, v.States)
	require.Equal(t, p, v.Policies[0])
	require.NoError(t, svc.SaveQualityMaster(ctx, true))
	require.True(t, reset().QualitySchedulingView().Enabled)
	require.Empty(t, q.states, "no stale pause on re-enable")
}

func TestQualityMasterCancelsAndDiscardsOldEvaluation(t *testing.T) {
	ctx := context.Background()
	repo := &qualityMemorySettings{}
	svc := &OpenAIGatewayService{qualityScheduling: newQualityScheduling(&SettingService{settingRepo: repo}, nil, nil)}
	q := svc.qualityScheduling
	require.NoError(t, q.load(ctx))
	q.policies[1] = QualityPolicy{GroupID: 1, Mode: "enforce", Revision: 1, Accounts: []int64{4}, Rules: defaultQualityRules()}
	entered := make(chan time.Time, 1)
	cancelled := make(chan struct{})
	release, done := make(chan struct{}), make(chan struct{})
	q.usage = qualityReaderFunc(func(call context.Context, _ []QualityUsageKey, since time.Time) (map[QualityUsageKey][]QualityUsageSample, error) {
		entered <- since
		<-call.Done()
		close(cancelled)
		<-release
		return map[QualityUsageKey][]QualityUsageSample{{1, 4}: qualityTestRows(time.Now(), 10, 45000, 4500)}, nil
	})
	require.NoError(t, svc.SaveQualityMaster(ctx, true))
	go func() { defer close(done); q.evaluate(ctx) }()
	select {
	case since := <-entered:
		require.WithinDuration(t, time.Now(), since, time.Second)
	case <-time.After(5 * time.Second):
		t.Fatal("evaluation did not start")
	}
	require.NoError(t, svc.SaveQualityMaster(ctx, false))
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("evaluation did not stop")
	}
	require.NoError(t, svc.SaveQualityMaster(ctx, true))
	close(release)
	<-done
	require.Empty(t, svc.QualitySchedulingView().States)
	require.Equal(t, "[]", repo.values[qualityStateKey])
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
			q := &qualityScheduling{master: qualityMaster{Enabled: true}, policies: map[int64]QualityPolicy{}, states: map[QualityUsageKey]QualityState{}, lastEvent: map[string]time.Time{}}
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
