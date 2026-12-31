package alerting

import (
	"fmt"

	"sub2api-plugin-host/internal/telemetry"
)

type EvaluationDomain uint8

const (
	DomainRuntime EvaluationDomain = iota + 1
	DomainFinOps
	DomainModelHealth
)

const (
	EventFinOpsNegativeMargin = "finops_negative_margin"
	EventFinOpsCostBurnSpike  = "finops_cost_burn_spike"
	EventFinOpsCacheCollapse  = "finops_cache_collapse"
)

type PolicyVersionConflictError struct {
	Expected int64 `json:"expected_policy_version"`
	Current  int64 `json:"current_policy_version"`
}

func (e *PolicyVersionConflictError) Error() string { return "alert policy version conflict" }
func valuePtr[T any](v T) *T                        { return &v }
func IsFinOpsDomainEventType(v string) bool {
	return v == EventFinOpsNegativeMargin || v == EventFinOpsCostBurnSpike || v == EventFinOpsCacheCollapse
}
func DomainOfEventType(v string) EvaluationDomain {
	if IsModelHealthDomainEventType(v) {
		return DomainModelHealth
	}
	if IsFinOpsDomainEventType(v) {
		return DomainFinOps
	}
	if IsRuntimeDomainEventType(v) {
		return DomainRuntime
	}
	return 0
}

type FinOpsAlertSnapshot = telemetry.FinOpsAlertSnapshot

func (e *Engine) FinOpsPolicy() telemetry.FinOpsPolicySnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.policy.Rules
	a, b, c := r.FinOpsNegativeMargin, r.FinOpsCostBurnSpike, r.FinOpsCacheCollapse
	p := telemetry.FinOpsPolicySnapshot{Version: e.policy.PolicyVersion,
		MinRequests:       *a.MinRequests,
		StaleExpireHours:  *c.StaleExpireHours,
		MinLossUSD:        *a.MinLossUSD,
		SpikeMultiplier:   *b.SpikeMultiplier,
		MinActiveHours:    *b.MinActiveHours,
		MinSpikeCostUSD:   *b.MinSpikeCostUSD,
		BudgetWarnPct:     *b.BudgetWarnPct,
		MinBaselineHitPct: *c.MinBaselineHitPct,
		CollapseHitPct:    *c.CollapseHitPct,
		MinDropPP:         *c.MinDropPP,
		MinEligibleReqs:   *c.MinEligibleReqs,
		MinEligibleTokens: *c.MinEligibleTokens,
		Previous:          map[string]telemetry.FinOpsObservation{}}
	for k, s := range e.state.Entities {
		if IsFinOpsDomainEventType(s.EventType) {
			v := telemetry.FinOpsObservation{DayKey: s.LastObservedDayKey, TriggerBasis: s.TriggerBasis}
			if s.LastObservedMetricInt64 != nil {
				v.TodayLoss = *s.LastObservedMetricInt64
			}
			p.Previous[k] = v
		}
	}
	return p
}
func (e *Engine) EvaluateFinOpsSnapshot(s FinOpsAlertSnapshot) map[string]telemetry.FinOpsState {
	if s.Skipped {
		return nil
	}
	states := map[string]telemetry.FinOpsState{}
	e.applyCandidatesAndDispatch(HealthSnapshot{ObservedAt: s.ObservedAt}, nil, DomainFinOps, &s, states, nil)
	return states
}
func finOpsCandidates(s *FinOpsAlertSnapshot, p PolicyConfig) ([]evaluatedCandidate, map[string]bool) {
	evaluated := map[string]bool{EventFinOpsNegativeMargin: s.Capability == "full",
		EventFinOpsCostBurnSpike: s.Capability == "full" || s.Capability == "actual_only",
		EventFinOpsCacheCollapse: true,
	}
	for t, suspended := range s.SuspendedEventTypes {
		if suspended {
			delete(evaluated, t)
		}
	}
	out := make([]evaluatedCandidate, 0, len(s.Signals))
	for _, v := range s.Signals {
		if !evaluated[v.EventType] || s.Preserve[v.EntityKey] {
			continue
		}
		rule, _ := p.RuleByType(v.EventType)
		sev := rule.Severity
		if v.Critical {
			sev = SeverityCritical
		}
		// Restrict outbound payloads to the same numeric metrics as history plus known labels.
		details := historyMetrics(AlertEventItem{EventType: v.EventType, Details: v.Details})
		if basis, ok := v.Details["cost_basis"].(string); ok && (basis == "actual_cost" || basis == "account_cost") {
			details["cost_basis"] = basis
		}
		switch basis := v.Observation.TriggerBasis; basis {
		case "rate", "budget", "rate+budget":
			details["trigger_basis"] = basis
		}
		if v.Details["window"] == "今日" {
			details["window"] = "今日"
		} else if n, ok := details["window_minutes"].(int); ok {
			details["window"] = fmt.Sprintf("%dm", n)
		}
		out = append(out, evaluatedCandidate{eventType: v.EventType,
			entityKey:  v.EntityKey,
			entityName: v.EntityName,
			platform:   v.Platform,
			groupKeys:  v.GroupKeys,
			active:     v.Active,
			stale:      v.Stale, staleExpireHours: v.StaleExpireHours,
			resolvedOK:           v.Resolved,
			severity:             sev,
			summary:              v.Summary,
			details:              details,
			confirmTicksRequired: v.ConfirmTicks,
			resolveTicksRequired: v.ResolveTicks,
			observation:          v.Observation})
	}
	return out, evaluated
}
