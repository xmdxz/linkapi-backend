package service

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"time"
)

type qualityLocal struct {
	samples, slow, consecutive, cacheSamples int
	input, read                              int64
	latest                                   time.Time
}

func (a qualityLocal) cache(r QualityRules) *int {
	if a.input < r.CacheMinimumInput || a.cacheSamples < r.MinimumSamples {
		return nil
	}
	v := int(100 * a.read / a.input)
	return &v
}
func (a qualityLocal) bad(r QualityRules) string {
	if a.consecutive >= r.SlowConsecutive || (a.samples >= r.MinimumSamples && a.slow*100 >= a.samples*r.SlowPercent) {
		return "slow"
	}
	if v := a.cache(r); v != nil && *v < r.CacheMinimum {
		return "cache"
	}
	return ""
}
func qualityLocalStats(rows []QualityUsageSample, after time.Time, r QualityRules, model string, recovery bool) map[string]qualityLocal {
	out := make(map[string]qualityLocal)
	ended := make(map[string]bool)
	for _, s := range rows {
		if !s.At.After(after) || (model != "" && s.Model != model) {
			continue
		}
		a := out[s.Model]
		if a.latest.IsZero() {
			a.latest = s.At
		}
		if s.FirstMS > 0 {
			a.samples++
			if (!recovery && s.FirstMS >= r.SlowMS) || (recovery && s.FirstMS > r.RecoveryMS) {
				a.slow++
				if !ended[s.Model] {
					a.consecutive++
				}
			} else {
				ended[s.Model] = true
			}
		}
		if s.Input >= 1024 && s.Read >= 0 && s.Read <= s.Input {
			a.cacheSamples++
			a.input += s.Input
			a.read += s.Read
		}
		out[s.Model] = a
	}
	return out
}
func qualityPickBad(all map[string]qualityLocal, r QualityRules) (string, string, qualityLocal) {
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var model, reason string
	var chosen qualityLocal
	for _, k := range keys {
		a := all[k]
		why := a.bad(r)
		if (why != "" && reason == "") || ((why == "") == (reason == "") && a.latest.After(chosen.latest)) {
			model, reason, chosen = k, why, a
		}
	}
	return model, reason, chosen
}
func qualityGood(all map[string]qualityLocal, r QualityRules, needCache bool) bool {
	for _, a := range all {
		if a.samples < r.MinimumSamples || a.slow*100 > a.samples*10 {
			continue
		}
		v := a.cache(r)
		if !needCache || (v != nil && *v >= r.CacheRecovery) {
			return true
		}
	}
	return false
}

// Iterate a pair independently. A public status window cannot cause a pause or go straight to healthy.
func advanceQualityState(now time.Time, p QualityPolicy, s QualityState, inGroup, other []QualityUsageSample, up qualitySourceSignal, sourceConfigured bool) (QualityState, string) {
	r := p.Rules
	if s.Phase == "" {
		s.Phase = "healthy"
		s.Since = now
	}
	s.Upstream = up.status
	if s.Upstream == "" {
		s.Upstream = "not_configured"
		if sourceConfigured {
			s.Upstream = "unavailable"
		}
	}
	s.UpstreamAt = up.at
	after := now.Add(-qualityWindow)
	if s.Phase == "trial" {
		after = s.Since
	}
	model, bad, stats := qualityPickBad(qualityLocalStats(inGroup, after, r, "", false), r)
	s.Samples, s.Slow, s.CachePercent = stats.samples, stats.slow, stats.cache(r)
	if s.Phase == "healthy" || s.Phase == "trial" {
		if bad != "" {
			s.Phase, s.Reason, s.Since, s.Model = "paused", bad, now, model
			s.healthySince = time.Time{}
			s.healthyWindow = time.Time{}
			return s, "paused"
		}
		if s.Phase == "healthy" {
			return s, ""
		}
		if qualityGood(qualityLocalStats(inGroup, after, r, s.Model, true), r, s.Reason == "cache") {
			s.Phase, s.Reason, s.Since, s.Model = "healthy", "", now, ""
			return s, "restored"
		}
		if now.Sub(s.Since) >= time.Duration(min(30*60, max(5*60, r.TrialSpacingSeconds*(r.MinimumSamples+2))))*time.Second {
			s.Phase, s.Since = "paused", now
			s.healthySince = time.Time{}
			s.healthyWindow = time.Time{}
			return s, "trial_timeout"
		}
		return s, ""
	}
	if now.Sub(s.Since) < time.Duration(r.CooldownMinutes)*time.Minute {
		return s, ""
	}
	needCache := s.Reason == "cache"
	// Take cross-group recovery samples only from after the pause. Recent local degradation always vetoes upstream.
	since := now.Add(-qualityWindow)
	if s.Since.After(since) {
		since = s.Since
	}
	cross := qualityLocalStats(other, since, r, s.Model, false)
	_, otherBad, _ := qualityPickBad(cross, r)
	_, groupBad, _ := qualityPickBad(qualityLocalStats(inGroup, since, r, "", false), r)
	localVeto := otherBad != "" || groupBad != ""
	good := qualityGood(qualityLocalStats(other, since, r, s.Model, true), r, needCache)
	if !localVeto && (p.UseUpstream == nil || *p.UseUpstream) && up.good(r, needCache) {
		if up.identity != s.identity || s.healthyWindow.IsZero() || up.at.Sub(s.healthyWindow) > 3*time.Minute || up.at.Before(s.healthyWindow) {
			s.healthySince = up.at
		}
		s.healthyWindow = up.at
		s.identity = up.identity
	} else {
		s.healthySince = time.Time{}
		s.healthyWindow = time.Time{}
	}
	if !localVeto && (good || (!s.healthySince.IsZero() && s.healthyWindow.Sub(s.healthySince) >= 5*time.Minute)) {
		s.Phase, s.Since = "trial", now
		if good {
			return s, "trial_local"
		}
		return s, "trial_upstream"
	}
	return s, ""
}

func (q *qualityScheduling) evaluate(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 50*time.Second)
	defer cancel()
	now := time.Now()
	q.mu.RLock()
	if !q.master.Enabled {
		q.mu.RUnlock()
		return
	}
	epoch, active, since := q.epoch, q.enabledContext, q.master.Since
	policies := make([]QualityPolicy, 0, len(q.policies))
	for _, p := range q.policies {
		if p.Mode != "off" {
			policies = append(policies, p)
		}
	}
	q.mu.RUnlock()
	if active != nil {
		if active.Err() != nil {
			return
		}
		stop := context.AfterFunc(active, cancel)
		defer stop()
	}
	if len(policies) == 0 {
		return
	}
	keys := make([]QualityUsageKey, 0)
	seen := make(map[int64]bool)
	upstream := make(map[int64]bool)
	for _, p := range policies {
		for _, id := range p.Accounts {
			if p.UseUpstream == nil || *p.UseUpstream {
				upstream[id] = true
			}
			keys = append(keys, QualityUsageKey{p.GroupID, id})
			if !seen[id] {
				seen[id] = true
				keys = append(keys, QualityUsageKey{0, id})
			}
		}
	}
	var usage map[QualityUsageKey][]QualityUsageSample
	var err error
	if q.usage != nil {
		oldest := now.Add(-30 * time.Minute)
		if since.After(oldest) {
			oldest = since
		}
		usage, err = q.usage.ReadQualityUsage(ctx, keys, oldest)
	}
	if q.usage == nil || err != nil {
		q.mu.Lock()
		if q.master.Enabled && q.epoch == epoch {
			q.lastRun = now
			q.usageUnavailable = true
		}
		q.mu.Unlock()
		return
	}
	var signals map[int64]qualitySourceSignal
	if q.source != nil && q.accounts != nil && len(upstream) > 0 && ctx.Err() == nil {
		ids := make([]int64, 0, len(upstream))
		for id := range upstream {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		sourceCtx, stop := context.WithTimeout(ctx, 25*time.Second)
		if accounts, e := q.accounts.GetByIDs(sourceCtx, ids); e == nil {
			signals = q.source.signals(sourceCtx, accounts, now)
		}
		stop()
	}
	// Admin edits and persisted state writes are ordered. Discard evaluations for older revisions.
	q.editMu.Lock()
	defer q.editMu.Unlock()
	q.mu.Lock()
	if !q.master.Enabled || q.epoch != epoch || parent.Err() != nil {
		q.mu.Unlock()
		return
	}
	q.lastRun = now
	q.usageUnavailable = false
	for _, p := range policies {
		if q.policies[p.GroupID].Revision != p.Revision {
			continue
		}
		for _, id := range p.Accounts {
			key := QualityUsageKey{p.GroupID, id}
			s := q.states[key]
			s.GroupID, s.AccountID, s.Revision = p.GroupID, id, p.Revision
			configured := q.source != nil && (p.UseUpstream == nil || *p.UseUpstream)
			var signal qualitySourceSignal
			if configured {
				signal = signals[id]
			}
			s, kind := advanceQualityState(now, p, s, usage[key], usage[QualityUsageKey{0, id}], signal, configured)
			q.states[key] = s
			if kind != "" {
				q.addEventLocked(QualityEvent{GroupID: p.GroupID, AccountID: id, At: now, Kind: kind, Reason: s.Reason})
			}
		}
	}
	snapshot := qualitySnapshot(q.states)
	q.mu.Unlock()
	// A slow upstream lookup may consume the evaluation deadline but must not
	// discard already-read local usage or prevent its pause from being saved.
	storeCtx, done := context.WithTimeout(parent, 5*time.Second)
	defer done()
	q.persistQualitySnapshot(storeCtx, snapshot)
}

func qualitySnapshot(all map[QualityUsageKey]QualityState) string {
	states := make([]QualityState, 0)
	for _, s := range all {
		if s.Phase != "healthy" {
			states = append(states, s)
		}
	}
	sort.Slice(states, func(i, j int) bool {
		a, b := states[i], states[j]
		if a.GroupID != b.GroupID {
			return a.GroupID < b.GroupID
		}
		return a.AccountID < b.AccountID
	})
	// Display-only statistics are sampled runtime values, not durable state.
	for i := range states {
		states[i].Samples, states[i].Slow, states[i].CachePercent = 0, 0, nil
		states[i].Upstream = ""
		states[i].UpstreamAt = time.Time{}
	}
	raw, _ := json.Marshal(states)
	return string(raw)
}
func (q *qualityScheduling) persistQualitySnapshot(ctx context.Context, snapshot string) {
	if snapshot != q.savedSnapshot && q.repo.Set(ctx, qualityStateKey, snapshot) == nil {
		q.savedSnapshot = snapshot
	}
}
