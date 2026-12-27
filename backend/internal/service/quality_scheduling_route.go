package service

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var ErrQualityContinuationPaused = errors.New("previous response owner is paused by group quality policy")

type qualityOnlyAccountKey struct{}

func qualityOnlyAccount(ctx context.Context) int64 {
	id, _ := ctx.Value(qualityOnlyAccountKey{}).(int64)
	return id
}
func qualityTextCapability(cap OpenAIEndpointCapability, image OpenAIImagesCapability) bool {
	return image == "" && (cap == "" || cap == OpenAIEndpointCapabilityResponses || cap == OpenAIEndpointCapabilityChatCompletions)
}
func (q *qualityScheduling) schedulePlan(group int64) (QualityPolicy, map[int64]struct{}, []int64, uint64) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if !q.master.Enabled {
		return QualityPolicy{}, nil, nil, q.epoch
	}
	p := q.policies[group]
	if p.Mode != "enforce" {
		return p, nil, nil, q.epoch
	}
	blocked := make(map[int64]struct{})
	trial := make([]int64, 0)
	for _, id := range p.Accounts {
		switch q.states[QualityUsageKey{group, id}].Phase {
		case "paused":
			blocked[id] = struct{}{}
		case "trial":
			blocked[id] = struct{}{}
			trial = append(trial, id)
		}
	}
	return p, blocked, trial, q.epoch
}
func qualityCopyExcluded(from map[int64]struct{}) map[int64]struct{} {
	out := make(map[int64]struct{}, len(from))
	for id := range from {
		out[id] = struct{}{}
	}
	return out
}
func (q *qualityScheduling) runtimeEvent(group, id int64, kind string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.master.Enabled {
		return
	}
	if len(q.lastEvent) >= 10000 {
		clear(q.lastEvent)
	}
	key := fmt.Sprintf("%d:%d:%s", group, id, kind)
	now := time.Now()
	if now.Sub(q.lastEvent[key]) < time.Minute {
		return
	}
	q.lastEvent[key] = now
	q.addEventLocked(QualityEvent{GroupID: group, AccountID: id, At: now, Kind: kind})
}
func (q *qualityScheduling) takeTrial(p QualityPolicy, ids []int64, excluded map[int64]struct{}) int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	group := p.GroupID
	if !q.master.Enabled || q.policies[group].Revision != p.Revision || now.Sub(q.trialAt[group]) < time.Duration(p.Rules.TrialSpacingSeconds)*time.Second {
		return 0
	}
	// Round robin among trial candidates, so an unavailable first candidate can't starve the rest.
	last := q.lastTrial[group]
	offset := 0
	for i, id := range ids {
		if id == last {
			offset = i + 1
			break
		}
	}
	for i := range ids {
		id := ids[(offset+i)%len(ids)]
		if _, skip := excluded[id]; skip || q.states[QualityUsageKey{group, id}].Phase != "trial" {
			continue
		}
		q.trialAt[group] = now
		q.lastTrial[group] = id
		return id
	}
	return 0
}

func (s *OpenAIGatewayService) qualityPreviousOwner(ctx context.Context, group int64, previous string) int64 {
	if previous == "" {
		return 0
	}
	id, _ := s.getOpenAIWSStateStore().GetResponseAccount(ctx, group, previous)
	return id
}

// QualityAllowsPinnedTurn rechecks the quality overlay at a new turn on an already-open WS.
// A fallback chosen before a turn remains exempt but cannot take over an established WS connection.
func (s *OpenAIGatewayService) QualityAllowsPinnedTurn(ctx context.Context, group *int64, account int64, previous string, cap OpenAIEndpointCapability) bool {
	q := s.qualityScheduling
	if q == nil || group == nil || !qualityTextCapability(cap, "") {
		return true
	}
	q.mu.RLock()
	enabled := q.master.Enabled
	p := q.policies[*group]
	phase := q.states[QualityUsageKey{*group, account}].Phase
	q.mu.RUnlock()
	if !enabled || p.Mode != "enforce" || (phase != "paused" && phase != "trial") {
		return true
	}
	if p.Continuation == "preserve" && s.qualityPreviousOwner(ctx, *group, previous) == account {
		q.runtimeEvent(*group, account, "continuation")
		return true
	}
	return false
}

func (s *OpenAIGatewayService) selectAccountWithScheduler(
	ctx context.Context, groupID *int64, previousResponseID, sessionHash, requestedModel string,
	excludedIDs map[int64]struct{}, requiredTransport OpenAIUpstreamTransport, requiredCapability OpenAIEndpointCapability,
	requiredImageCapability OpenAIImagesCapability, requireCompact bool, platform string, previousResponseCanMove, useUpstreamTokenCost bool,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	pick := func(ctx context.Context, previous, session string, ex map[int64]struct{}) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
		return s.selectAccountWithSchedulerOriginal(ctx, groupID, previous, session, requestedModel, ex, requiredTransport, requiredCapability, requiredImageCapability, requireCompact, platform, previousResponseCanMove, useUpstreamTokenCost)
	}
	q := s.qualityScheduling
	if q == nil || groupID == nil || !qualityTextCapability(requiredCapability, requiredImageCapability) {
		return pick(ctx, previousResponseID, sessionHash, excludedIDs)
	}
	for {
		p, blocked, trial, epoch := q.schedulePlan(*groupID)
		var selection *AccountSelectionResult
		var decision OpenAIAccountScheduleDecision
		var err error
		if p.Mode != "enforce" {
			selection, decision, err = pick(ctx, previousResponseID, sessionHash, excludedIDs)
		} else {
			selection, decision, err = s.selectQualityAccount(ctx, q, p, blocked, trial, excludedIDs, previousResponseID, sessionHash, previousResponseCanMove,
				requiredTransport == OpenAIUpstreamTransportAny || requiredTransport == OpenAIUpstreamTransportHTTPSSE, pick)
		}
		q.mu.RLock()
		changed := q.epoch != epoch
		q.mu.RUnlock()
		if changed && (p.Mode == "enforce" || qualityCapacity(err)) {
			qualityRelease(selection)
			if ctx.Err() != nil {
				return nil, decision, ctx.Err()
			}
			continue
		}
		if selection != nil {
			if selection.qualityAdmission == nil {
				selection.qualityAdmission = &qualityAdmission{}
			}
			selection.qualityAdmission.group = *groupID
			selection.qualityAdmission.epoch = epoch
			selection.qualityAdmission.verifiedPrevious = previousResponseID != "" && decision.StickyPreviousHit
		}
		return selection, decision, err
	}
}

type qualityPicker func(context.Context, string, string, map[int64]struct{}) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error)

func (s *OpenAIGatewayService) selectQualityAccount(ctx context.Context, q *qualityScheduling, p QualityPolicy, blocked map[int64]struct{}, trial []int64, excludedIDs map[int64]struct{}, previous, session string, canMove, allowTrial bool, pick qualityPicker) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	owner := int64(0)
	if previous != "" {
		owner = s.qualityPreviousOwner(ctx, p.GroupID, previous)
	}
	_, ownerBlocked := blocked[owner]
	_, ownerAlreadyExcluded := excludedIDs[owner]
	ownerFallback := qualityContains(p.Fallbacks, owner)
	if owner > 0 && !ownerAlreadyExcluded && ((ownerBlocked && p.Continuation == "preserve") || ownerFallback) {
		// Keep the original continuation only if the existing owner layer verifies eligibility and ownership.
		ex := qualityCopyExcluded(excludedIDs)
		selection, decision, err := pick(context.WithValue(ctx, qualityOnlyAccountKey{}, owner), previous, session, ex)
		if err == nil && selection != nil && selection.Account != nil && selection.Account.ID == owner && decision.StickyPreviousHit {
			if ownerBlocked {
				q.runtimeEvent(p.GroupID, owner, "continuation")
			}
			return selection, decision, nil
		}
		qualityRelease(selection)
		if !qualityCapacity(err) {
			return nil, decision, err
		}
	}
	if ownerBlocked && !canMove {
		q.runtimeEvent(p.GroupID, owner, "continuation_paused")
		return nil, OpenAIAccountScheduleDecision{}, ErrQualityContinuationPaused
	}
	ordinary := qualityCopyExcluded(excludedIDs)
	for id := range blocked {
		ordinary[id] = struct{}{}
	}
	for _, id := range p.Fallbacks {
		ordinary[id] = struct{}{}
	}
	targetPick := func(id int64, ex map[int64]struct{}) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
		selection, decision, err := pick(context.WithValue(ctx, qualityOnlyAccountKey{}, id), "", "", ex)
		if selection != nil && (err != nil || selection.Account == nil || selection.Account.ID != id) {
			qualityRelease(selection)
			selection = nil
		}
		return selection, decision, err
	}
	if allowTrial && previous == "" && len(trial) > 0 && s.qualitySessionMayTrial(ctx, p, blocked, session) {
		if id := q.takeTrial(p, trial, excludedIDs); id != 0 {
			selection, decision, err := targetPick(id, excludedIDs)
			if err == nil && selection != nil && selection.Acquired {
				selection.qualityAdmission = &qualityAdmission{trial: true}
				q.runtimeEvent(p.GroupID, id, "trial_dispatch")
				return selection, decision, nil
			}
			qualityRelease(selection)
			if !qualityCapacity(err) {
				return nil, decision, err
			}
		}
	}
	selection, decision, err := pick(ctx, previous, session, ordinary)
	if err == nil && selection != nil && selection.Account != nil {
		return selection, decision, nil
	}
	qualityRelease(selection)
	if !qualityCapacity(err) {
		return nil, decision, err
	}
	if previous != "" && !canMove {
		return nil, decision, err
	}
	for _, id := range p.Fallbacks {
		if _, skip := excludedIDs[id]; skip {
			continue
		}
		fallback, result, fe := targetPick(id, excludedIDs)
		if fe == nil && fallback != nil {
			q.runtimeEvent(p.GroupID, id, "fallback")
			return fallback, result, nil
		}
		if !qualityCapacity(fe) {
			return nil, result, fe
		}
	}
	if err == nil {
		err = ErrNoAvailableAccounts
	}
	return nil, decision, err
}
func qualityRelease(selection *AccountSelectionResult) {
	if selection != nil && selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
		selection.ReleaseFunc = nil
	}
}

// A fallback or a quality-blocked affinity is temporary. It can supply a
// rate-limited HTTP sample without displacing an ordinary healthy affinity.
// A real continuation or a pinned WebSocket never enters this trial path.
func (s *OpenAIGatewayService) qualitySessionMayTrial(ctx context.Context, p QualityPolicy, blocked map[int64]struct{}, session string) bool {
	if session == "" {
		return true
	}
	id, err := s.getStickySessionAccountID(ctx, &p.GroupID, session)
	if errors.Is(err, ErrStickySessionNotFound) {
		return true
	}
	if err != nil {
		return false
	}
	_, blockedAffinity := blocked[id]
	return id == 0 || blockedAffinity || qualityContains(p.Fallbacks, id)
}

// QualityTrial reports whether this slot is a one-request recovery sample.
// Such a selection must not replace the ordinary HTTP session's affinity.
func (s *AccountSelectionResult) QualityTrial() bool {
	return s != nil && s.qualityAdmission != nil && s.qualityAdmission.trial
}

type qualityAdmission struct {
	epoch                   uint64
	group                   int64
	verifiedPrevious, trial bool
}

// QualityAllowsSelection revalidates the group gate after the scheduler releases its
// snapshot, notably after an HTTP request acquires an account slot from a wait queue.
func (s *OpenAIGatewayService) QualityAllowsSelection(selection *AccountSelectionResult) bool {
	if s.qualityScheduling == nil || selection == nil || selection.Account == nil || selection.qualityAdmission == nil {
		return true
	}
	q, admission := s.qualityScheduling, selection.qualityAdmission
	q.mu.RLock()
	defer q.mu.RUnlock()
	p := q.policies[admission.group]
	if !q.master.Enabled || p.Mode != "enforce" {
		return true
	}
	phase := q.states[QualityUsageKey{admission.group, selection.Account.ID}].Phase
	return (phase != "paused" && phase != "trial") || (phase == "trial" && admission.trial && admission.epoch == q.epoch) || (p.Continuation == "preserve" && admission.verifiedPrevious)
}
