package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const qualityConfigKey = "group_quality_scheduling_v1"
const qualityMasterKey = "group_quality_scheduling_master_v1"
const qualityStateKey = "group_quality_scheduling_state_v1"
const qualityWindow = 5 * time.Minute

var errQualityConfig = infraerrors.BadRequest("INVALID_QUALITY_POLICY", "Invalid quality policy, thresholds, or group account selection")
var errQualityRevision = infraerrors.Conflict("QUALITY_POLICY_CHANGED", "The policy changed; reload it before saving")

type QualityRules struct {
	SlowMS              int   `json:"slow_ms"`
	SlowConsecutive     int   `json:"slow_consecutive"`
	MinimumSamples      int   `json:"minimum_samples"`
	SlowPercent         int   `json:"slow_percent"`
	RecoveryMS          int   `json:"recovery_ms"`
	CacheMinimum        int   `json:"cache_minimum"`
	CacheRecovery       int   `json:"cache_recovery"`
	CacheMinimumInput   int64 `json:"cache_minimum_input"`
	CooldownMinutes     int   `json:"cooldown_minutes"`
	TrialSpacingSeconds int   `json:"trial_spacing_seconds"`
}

func defaultQualityRules() QualityRules {
	return QualityRules{20000, 3, 10, 40, 10000, 75, 85, 20000, 10, 60}
}
func (r QualityRules) valid() bool {
	return r.SlowMS >= 1000 && r.SlowMS <= 180000 && r.RecoveryMS >= 500 && r.RecoveryMS < r.SlowMS && r.SlowConsecutive >= 2 && r.SlowConsecutive <= 50 && r.MinimumSamples >= 3 && r.MinimumSamples <= 100 && r.SlowPercent >= 5 && r.SlowPercent <= 100 && r.CacheMinimum >= 0 && r.CacheRecovery >= r.CacheMinimum && r.CacheRecovery <= 100 && r.CacheMinimumInput >= 1000 && r.CacheMinimumInput <= 100000000 && r.CooldownMinutes >= 2 && r.CooldownMinutes <= 180 && r.TrialSpacingSeconds >= 15 && r.TrialSpacingSeconds <= 300
}

type QualityPolicy struct {
	GroupID      int64        `json:"group_id"`
	Revision     int64        `json:"revision"`
	Mode         string       `json:"mode"`
	Continuation string       `json:"continuation"`
	UseUpstream  *bool        `json:"use_upstream,omitempty"`
	Accounts     []int64      `json:"account_ids"`
	Fallbacks    []int64      `json:"fallback_ids"`
	Rules        QualityRules `json:"rules"`
}

type QualityUsageKey struct{ GroupID, AccountID int64 }
type QualityUsageSample struct {
	GroupID     int64
	Model       string
	FirstMS     int
	Input, Read int64
	At          time.Time
}
type qualityUsageReader interface {
	ReadQualityUsage(context.Context, []QualityUsageKey, time.Time) (map[QualityUsageKey][]QualityUsageSample, error)
}

type QualityState struct {
	GroupID       int64     `json:"group_id"`
	AccountID     int64     `json:"account_id"`
	Revision      int64     `json:"revision"`
	Phase         string    `json:"phase"`
	Reason        string    `json:"reason"`
	Since         time.Time `json:"since"`
	Model         string    `json:"model,omitempty"`
	Samples       int       `json:"samples"`
	Slow          int       `json:"slow"`
	CachePercent  *int      `json:"cache_percent,omitempty"`
	Upstream      string    `json:"upstream"`
	UpstreamAt    time.Time `json:"upstream_at"`
	identity      [32]byte
	healthyWindow time.Time
	healthySince  time.Time
}

type QualityEvent struct {
	GroupID   int64     `json:"group_id"`
	AccountID int64     `json:"account_id"`
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	Reason    string    `json:"reason,omitempty"`
}

type qualityMaster struct {
	Enabled bool      `json:"enabled"`
	Since   time.Time `json:"since"`
}

type QualityView struct {
	Enabled            bool            `json:"enabled"`
	Policies           []QualityPolicy `json:"policies"`
	States             []QualityState  `json:"states"`
	Events             []QualityEvent  `json:"events"`
	Defaults           QualityRules    `json:"defaults"`
	UpstreamConfigured bool            `json:"upstream_configured"`
	LastEvaluation     time.Time       `json:"last_evaluation"`
	UsageUnavailable   bool            `json:"usage_unavailable"`
}

type qualityScheduling struct {
	mu               sync.RWMutex
	editMu           sync.Mutex
	repo             SettingRepository
	accounts         AccountRepository
	usage            qualityUsageReader
	source           *qualitySourceClient
	master           qualityMaster
	epoch            uint64
	enabledContext   context.Context
	disable          context.CancelFunc
	wake             chan struct{}
	policies         map[int64]QualityPolicy
	states           map[QualityUsageKey]QualityState
	events           []QualityEvent
	trialAt          map[int64]time.Time
	lastTrial        map[int64]int64
	lastEvent        map[string]time.Time
	lastRun          time.Time
	usageUnavailable bool
	savedSnapshot    string
	ready            bool
	stop             context.CancelFunc
	done             chan struct{}
}

func newQualityScheduling(settings *SettingService, accounts AccountRepository, usage UsageLogRepository) *qualityScheduling {
	if settings == nil || settings.settingRepo == nil {
		return nil
	}
	reader, _ := usage.(qualityUsageReader)
	return &qualityScheduling{repo: settings.settingRepo, accounts: accounts, usage: reader, source: newQualitySourceClient(os.Getenv("QUALITY_SCHEDULING_GATEWAY_SOCKET"), os.Getenv("QUALITY_SCHEDULING_GATEWAY_TOKEN_FILE")), wake: make(chan struct{}, 1), policies: make(map[int64]QualityPolicy), states: make(map[QualityUsageKey]QualityState), trialAt: make(map[int64]time.Time), lastEvent: make(map[string]time.Time), lastTrial: make(map[int64]int64)}
}

func (s *OpenAIGatewayService) StartQualityScheduling() {
	if q := s.qualityScheduling; q != nil {
		q.start()
	}
}

func (q *qualityScheduling) start() {
	q.mu.Lock()
	if q.stop != nil {
		q.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	q.stop = cancel
	q.done = make(chan struct{})
	done := q.done
	q.mu.Unlock()
	// Load the persisted gate before the HTTP server can accept requests.
	ready := q.load(ctx) == nil
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		loaded := ready
		for {
			if !loaded {
				loaded = q.load(ctx) == nil
			}
			if loaded {
				q.evaluate(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-q.wake:
			}
		}
	}()
}

func (q *qualityScheduling) close() {
	q.mu.RLock()
	cancel, done := q.stop, q.done
	q.mu.RUnlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (q *qualityScheduling) load(ctx context.Context) error {
	q.editMu.Lock()
	defer q.editMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stored, err := q.repo.GetMultiple(ctx, []string{qualityConfigKey, qualityStateKey, qualityMasterKey})
	if err != nil {
		return err
	}
	var policies map[int64]QualityPolicy
	if raw := stored[qualityConfigKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &policies); err != nil {
			return err
		}
	}
	var master qualityMaster
	if raw := stored[qualityMasterKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &master); err != nil {
			return err
		}
	}
	var states []QualityState
	if raw := stored[qualityStateKey]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &states)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.savedSnapshot = stored[qualityStateKey]
	q.master = master
	if master.Enabled {
		q.enabledContext, q.disable = context.WithCancel(context.Background())
	}
	for id, p := range policies {
		if p.GroupID == id && p.Rules.valid() {
			q.policies[id] = p
		}
	}
	for _, s := range states {
		p, ok := q.policies[s.GroupID]
		if master.Enabled && ok && p.Revision == s.Revision && (s.Phase == "paused" || s.Phase == "trial") {
			// Re-check the recovery signal after a restart; never immediately serve trial traffic.
			s.Phase = "paused"
			q.states[QualityUsageKey{s.GroupID, s.AccountID}] = s
		}
	}
	q.ready = true
	return nil
}

func (s *OpenAIGatewayService) QualitySchedulingView() QualityView {
	v := QualityView{Defaults: defaultQualityRules(), Policies: []QualityPolicy{}, States: []QualityState{}, Events: []QualityEvent{}}
	q := s.qualityScheduling
	if q == nil {
		return v
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	v.Enabled = q.master.Enabled
	v.UpstreamConfigured = q.source != nil
	v.LastEvaluation = q.lastRun
	v.UsageUnavailable = q.usageUnavailable
	for _, p := range q.policies {
		v.Policies = append(v.Policies, p)
	}
	for _, state := range q.states {
		v.States = append(v.States, state)
	}
	v.Events = append(v.Events, q.events...)
	sort.Slice(v.Policies, func(i, j int) bool { return v.Policies[i].GroupID < v.Policies[j].GroupID })
	sort.Slice(v.States, func(i, j int) bool {
		a, b := v.States[i], v.States[j]
		if a.GroupID != b.GroupID {
			return a.GroupID < b.GroupID
		}
		return a.AccountID < b.AccountID
	})
	return v
}

// SaveQualityMaster stops routing and collection together without changing any group policy.
func (s *OpenAIGatewayService) SaveQualityMaster(ctx context.Context, enabled bool) error {
	q := s.qualityScheduling
	if q == nil {
		return infraerrors.ServiceUnavailable("QUALITY_NOT_READY", "Quality settings are still loading")
	}
	q.editMu.Lock()
	defer q.editMu.Unlock()
	q.mu.RLock()
	ready, current := q.ready, q.master.Enabled
	q.mu.RUnlock()
	if !ready {
		return infraerrors.ServiceUnavailable("QUALITY_NOT_READY", "Quality settings are still loading")
	}
	if enabled == current {
		return nil
	}
	master := qualityMaster{Enabled: enabled, Since: time.Now()}
	raw, err := json.Marshal(master)
	if err != nil {
		return err
	}
	const empty = "[]"
	if err = q.repo.SetMultiple(ctx, map[string]string{qualityMasterKey: string(raw), qualityStateKey: empty}); err != nil {
		return err
	}
	q.mu.Lock()
	if q.disable != nil {
		q.disable()
	}
	q.enabledContext, q.disable = nil, nil
	q.master = master
	q.epoch++
	clear(q.states)
	clear(q.trialAt)
	clear(q.lastTrial)
	clear(q.lastEvent)
	q.savedSnapshot, q.lastRun, q.usageUnavailable = empty, time.Time{}, false
	reason := "off"
	if enabled {
		reason = "on"
		q.enabledContext, q.disable = context.WithCancel(context.Background())
	}
	q.addEventLocked(QualityEvent{At: master.Since, Kind: "master", Reason: reason})
	q.mu.Unlock()
	if enabled {
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *OpenAIGatewayService) SaveQualityPolicy(ctx context.Context, groupID int64, p QualityPolicy) (QualityPolicy, error) {
	q := s.qualityScheduling
	if q == nil || q.accounts == nil || groupID <= 0 || !p.Rules.valid() || len(p.Accounts) > 100 || len(p.Fallbacks) > 20 || (p.Mode != "off" && p.Mode != "observe" && p.Mode != "enforce") || (p.Continuation != "preserve" && p.Continuation != "strict") {
		return p, errQualityConfig
	}
	// Observation does not reroute traffic, so it only requires monitored accounts.
	if (p.Mode != "off" && len(p.Accounts) == 0) || (p.Mode == "enforce" && len(p.Fallbacks) == 0) {
		return p, errQualityConfig
	}
	ids := append(append([]int64{}, p.Accounts...), p.Fallbacks...)
	wanted := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || wanted[id] {
			return p, errQualityConfig
		}
		wanted[id] = true
	}
	if len(ids) > 0 {
		accounts, err := q.accounts.GetByIDs(ctx, ids)
		if err != nil {
			return p, err
		}
		for _, a := range accounts {
			if a != nil && a.IsOpenAICompatible() && a.matchesSchedulingGroup(&groupID) {
				delete(wanted, a.ID)
			}
		}
		if len(wanted) != 0 {
			return p, errQualityConfig
		}
	}
	q.editMu.Lock()
	defer q.editMu.Unlock()
	q.mu.RLock()
	if !q.ready {
		q.mu.RUnlock()
		return p, infraerrors.ServiceUnavailable("QUALITY_NOT_READY", "Quality settings are still loading")
	}
	current := q.policies[groupID]
	if p.Revision != current.Revision {
		q.mu.RUnlock()
		return p, errQualityRevision
	}
	policies := make(map[int64]QualityPolicy, len(q.policies)+1)
	for id, other := range q.policies {
		policies[id] = other
	}
	q.mu.RUnlock()
	if len(policies) >= 300 && current.Revision == 0 {
		return p, errQualityConfig
	}
	p.GroupID = groupID
	p.Revision++
	policies[groupID] = p
	raw, err := json.Marshal(policies)
	if err != nil {
		return p, err
	}
	q.mu.RLock()
	states := make(map[QualityUsageKey]QualityState, len(q.states))
	for k, state := range q.states {
		if k.GroupID != groupID {
			states[k] = state
			continue
		}
		if p.Mode == "off" || !qualityContains(p.Accounts, k.AccountID) {
			continue
		}
		// Changing a threshold or switching Observe → Enforce must not silently unpause.
		state.Revision = p.Revision
		state.healthySince = time.Time{}
		state.healthyWindow = time.Time{}
		if state.Phase == "trial" {
			state.Phase = "paused"
		}
		states[k] = state
	}
	q.mu.RUnlock()
	snapshot := qualitySnapshot(states)
	if err = q.repo.SetMultiple(ctx, map[string]string{qualityConfigKey: string(raw), qualityStateKey: snapshot}); err != nil {
		return p, err
	}
	q.savedSnapshot = snapshot
	q.mu.Lock()
	q.policies, q.states = policies, states
	q.addEventLocked(QualityEvent{GroupID: groupID, At: time.Now(), Kind: "config", Reason: p.Mode})
	q.mu.Unlock()
	return p, nil
}

func qualityContains(ids []int64, id int64) bool {
	for _, i := range ids {
		if i == id {
			return true
		}
	}
	return false
}

func (q *qualityScheduling) addEventLocked(e QualityEvent) {
	q.events = append(q.events, e)
	if len(q.events) > 250 {
		q.events = q.events[len(q.events)-250:]
	}
}

func qualityCapacity(err error) bool {
	return err == nil || errors.Is(err, ErrNoAvailableAccounts) || errors.Is(err, ErrNoAvailableCompactAccounts)
}

// QualityAccountOption only exposes metadata needed by the rule editor.
type QualityAccountOption struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Platform    string  `json:"platform"`
	Multiplier  float64 `json:"multiplier"`
	Schedulable bool    `json:"schedulable"`
}

func (s *OpenAIGatewayService) QualityAccountOptions(ctx context.Context, groupID int64) ([]QualityAccountOption, error) {
	out := []QualityAccountOption{}
	q := s.qualityScheduling
	if q == nil || q.accounts == nil {
		return out, nil
	}
	accounts, err := q.accounts.ListByGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	for i := range accounts {
		a := &accounts[i]
		if a.IsOpenAICompatible() {
			out = append(out, QualityAccountOption{a.ID, a.Name, a.Platform, a.BillingRateMultiplier(), a.IsSchedulable()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
