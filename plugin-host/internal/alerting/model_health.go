package alerting

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"sub2api-plugin-host/internal/telemetry"
)

const (
	EventAccountModelDegraded = "account_model_degraded"
	EventProbeZombieStorm     = "probe_zombie_storm"
)

func IsModelHealthDomainEventType(event string) bool {
	return event == EventAccountModelDegraded || event == EventProbeZombieStorm
}

func (e *Engine) SetOnPolicyChanged(fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onPolicyChanged = fn
}

// ModelHealthPolicy avoids copying the FinOps observation history on every cache hit.
func (e *Engine) ModelHealthPolicy() telemetry.FinOpsPolicySnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return telemetry.FinOpsPolicySnapshot{Version: e.policy.PolicyVersion, MinLossUSD: *e.policy.Rules.FinOpsNegativeMargin.MinLossUSD}
}

func validBound[T int | float64](v *T, lo, hi T) bool { return v != nil && *v >= lo && *v <= hi }

// A null rule would otherwise leave the default-enabled struct unchanged.
// Missing rules in pre-1.9.0 files deliberately inherit the defaults.
func validateModelRuleJSON(raw []byte) error {
	var payload struct {
		Rules map[string]map[string]json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ErrInvalidAlertConfig
	}
	for name, rule := range payload.Rules {
		if !IsModelHealthDomainEventType(strings.ToLower(strings.TrimSpace(name))) {
			continue
		}
		if rule == nil {
			return ErrInvalidAlertConfig
		}
		for _, value := range rule {
			if string(value) == "null" {
				return ErrInvalidAlertConfig
			}
		}
	}
	return nil
}

func validateModelHealthRules(p *PolicyConfig) error {
	a, b := p.Rules.AccountModelDegraded, p.Rules.ProbeZombieStorm
	if !IsValidSeverity(strings.ToLower(strings.TrimSpace(a.Severity))) ||
		!IsValidSeverity(strings.ToLower(strings.TrimSpace(b.Severity))) ||
		!validBound(a.MinRequests, 5, 500) || !validBound(a.MinErrors, 2, 100) ||
		!validBound(a.ErrorRatePct, 10, 90) || !validBound(a.TTFTP95Ms, 3000, 120000) ||
		!validBound(a.TTFTPoolP50Ratio, 1.5, 10) || !validBound(b.MinConsecutiveFailures, 3, 100) {
		return fmt.Errorf("%w: model health threshold outside allowed range", ErrInvalidAlertConfig)
	}
	return nil
}

func patchModelHealthRule(r *RulesConfig, dst *RuleConfig, p RulePatchInput) error {
	if dst != &r.AccountModelDegraded && (p.ErrorRatePct != nil || p.MinErrors != nil || p.TTFTP95Ms != nil || p.TTFTPoolP50Ratio != nil) ||
		dst != &r.ProbeZombieStorm && p.MinConsecutiveFailures != nil ||
		(dst == &r.AccountModelDegraded || dst == &r.ProbeZombieStorm) && (p.MinAvailableAccounts != nil || p.MinAvailableRatio != nil || p.MinAvailableConcurrencyRatio != nil || p.MinBurstErrors != nil || p.MinBurstRate != nil) {
		return ErrInvalidAlertConfig
	}
	if p.ErrorRatePct != nil {
		dst.ErrorRatePct = valuePtr(*p.ErrorRatePct)
	}
	if p.MinErrors != nil {
		dst.MinErrors = valuePtr(*p.MinErrors)
	}
	if p.TTFTP95Ms != nil {
		dst.TTFTP95Ms = valuePtr(*p.TTFTP95Ms)
	}
	if p.TTFTPoolP50Ratio != nil {
		dst.TTFTPoolP50Ratio = valuePtr(*p.TTFTPoolP50Ratio)
	}
	if p.MinConsecutiveFailures != nil {
		dst.MinConsecutiveFailures = valuePtr(*p.MinConsecutiveFailures)
	}
	return nil
}

var modelURL = regexp.MustCompile(`(?i)https?://[^\s"']+`)

func modelLabel(raw string) string {
	return modelURL.ReplaceAllString(SanitizeText(raw), "***REDACTED***")
}

func SanitizeModelName(raw string) string {
	s := strings.TrimSpace(modelLabel(raw))
	if s == "" {
		return "unknown"
	}
	if r := []rune(s); len(r) > 128 {
		return string(r[:128])
	}
	return s
}

func SanitizeModelKeySegment(raw string) string {
	clean := SanitizeModelName(raw)
	seg := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, clean)
	if seg != clean || len(seg) > 64 || strings.TrimSpace(raw) == "" {
		sum := sha256.Sum256([]byte(clean))
		return fmt.Sprintf("%s~%x", seg[:min(55, len(seg))], sum[:4])
	}
	return seg
}

func modelAccountKey(id int64) string { return "model_health:account:" + strconv.FormatInt(id, 10) }
func (e *Engine) isAccountAuthDeadFiringLocked(id int64) bool {
	return e.state.Entities[EventAccountAuthDead+":account:"+strconv.FormatInt(id, 10)].State == EntityStateFiring
}

type modelHealthTick struct {
	version     int64
	ops, probes bool
	cells       map[string]evaluatedCandidate
	plans       map[string]telemetry.ModelProbeSignal
	incidents   map[int64]modelIncident
	unresolved  map[int64]bool
}

type modelIncident struct {
	hasNonLatency bool
	worst         evaluatedCandidate
	active        []evaluatedCandidate
}

// EvaluateModelHealth computes all percentiles and thresholds outside Engine.mu.
// The state transition rechecks the version and reads runtime incidents under the lock.
func (e *Engine) EvaluateModelHealth(s telemetry.ModelHealthEvaluation) {
	if e == nil {
		return
	}
	e.mu.Lock()
	p := e.policy.Clone()
	e.mu.Unlock()
	if !p.Enabled || s.PolicyVersion != 0 && s.PolicyVersion != p.PolicyVersion {
		return
	}
	t := modelHealthTick{
		version: p.PolicyVersion, ops: s.OpsAvailable, probes: s.ProbesAvailable,
		cells: make(map[string]evaluatedCandidate, len(s.Cells)),
		plans: map[string]telemetry.ModelProbeSignal{}, incidents: map[int64]modelIncident{}, unresolved: map[int64]bool{},
	}
	rule := p.Rules.AccountModelDegraded
	if rule.Enabled {
		pool := make(map[string][]int)
		for _, v := range s.Cells {
			if v.TTFTSampleCount >= int64(*rule.MinRequests) && v.TTFTP50Ms != nil && *v.TTFTP50Ms > 0 {
				pool[v.Model] = append(pool[v.Model], *v.TTFTP50Ms)
			}
		}
		for _, values := range pool {
			slices.Sort(values)
		}
		for _, v := range s.Cells {
			cand := modelCandidate(v, pool[v.Model], rule, s.OpsAvailable, s.MinSamples)
			t.cells[cand.entityKey] = cand
			if !cand.resolvedOK {
				t.unresolved[v.AccountID] = true
			}
			if cand.active {
				inc := t.incidents[v.AccountID]
				inc.hasNonLatency = inc.hasNonLatency || cand.observation.TriggerBasis != "latency"

				inc.active = append(inc.active, cand)
				if len(inc.active) == 1 || cand.confirmTicksRequired < inc.worst.confirmTicksRequired {
					inc.worst = cand
				}
				t.incidents[v.AccountID] = inc
			}
		}
	}
	if s.ProbesAvailable && p.Rules.ProbeZombieStorm.Enabled {
		for _, v := range s.Plans {
			key := fmt.Sprintf("probe_zombie:account:%d:plan:%d", v.AccountID, v.PlanID)
			t.plans[key] = v
		}
	}
	e.applyCandidatesAndDispatch(HealthSnapshot{ObservedAt: s.Now}, nil, DomainModelHealth, nil, nil, &t)
}

// peerMedian removes exactly one occurrence of the caller's P50 without
// copying the sorted slice. A singleton uses its own tail ratio instead.
func peerMedian(values []int, self int) *big.Rat {
	if len(values) <= 1 {
		return big.NewRat(int64(self), 1)
	}
	skip, _ := slices.BinarySearch(values, self)
	at := func(i int) *big.Rat {
		if i >= skip {
			i++
		}
		return big.NewRat(int64(values[i]), 1)
	}
	n := len(values) - 1
	sum := new(big.Rat).Add(at((n-1)/2), at(n/2))
	return sum.Quo(sum, big.NewRat(2, 1))
}

func decimalThreshold(v float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'f', -1, 64))
	return r
}

func modelCandidate(v telemetry.ModelHealthSignal, peers []int, rule RuleConfig, ops bool, minSamples int) evaluatedCandidate {
	model := SanitizeModelName(v.Model)
	key := modelAccountKey(v.AccountID) + ":" + SanitizeModelKeySegment(v.Model)
	details := map[string]any{"account_id": v.AccountID, "model": model, "total_requests": v.TotalRequests}
	c := evaluatedCandidate{
		eventType: EventAccountModelDegraded, entityKey: key, entityName: modelLabel(v.AccountName),
		groupKeys: v.GroupKeys, platform: v.Platform, severity: rule.Severity,
		confirmTicksRequired: 2, resolveTicksRequired: 2, details: details,
	}
	enough := v.TotalRequests >= int64(max(minSamples, *rule.MinRequests))
	clean := true
	var evidence []string
	if ops && v.TotalRequests > 0 {
		errors := v.VisibleErrorCount + v.RecoveredErrorCount
		rate := new(big.Rat).Mul(big.NewRat(errors, v.TotalRequests), big.NewRat(100, 1))
		silent := new(big.Rat).Mul(big.NewRat(v.RecoveredErrorCount, max(1, v.SuccessCount+v.RecoveredErrorCount)), big.NewRat(100, 1))
		threshold := decimalThreshold(*rule.ErrorRatePct)
		errorHit := errors >= int64(*rule.MinErrors) && rate.Cmp(threshold) >= 0
		tear := slices.Contains(v.Flags, "tearing_error") && rate.Cmp(big.NewRat(20, 1)) >= 0
		hidden := v.RecoveredErrorCount >= 10 && silent.Cmp(big.NewRat(25, 1)) >= 0
		p0 := errors >= 15 && rate.Cmp(big.NewRat(60, 1)) >= 0
		c.active = enough && (errorHit || tear || hidden || p0)
		if enough && p0 {
			c.severity = SeverityCritical
			c.confirmTicksRequired = 1
		}
		clean = rate.Cmp(new(big.Rat).Mul(threshold, big.NewRat(3, 5))) < 0 && silent.Cmp(big.NewRat(15, 1)) < 0
		details["error_rate_pct"], _ = rate.Float64()
		details["silent_failover_rate_pct"], _ = silent.Float64()
		details["visible_error_count"] = v.VisibleErrorCount
		details["recovered_error_count"] = v.RecoveredErrorCount
		evidence = append(evidence, fmt.Sprintf("错误率 %.1f%%，静默切流 %d 次", details["error_rate_pct"], v.RecoveredErrorCount))
		if v.TearingErrorGapPP != nil {
			details["tearing_error_gap_pp"] = *v.TearingErrorGapPP
			if tear {
				evidence = append(evidence, fmt.Sprintf("撕裂 +%.1fpp", *v.TearingErrorGapPP))
			}
		}
	}
	if v.TTFTP95Ms != nil && v.TTFTSampleCount >= int64(*rule.MinRequests) {
		p95 := *v.TTFTP95Ms
		details["ttft_p95_ms"] = p95
		evidence = append(evidence, fmt.Sprintf("TTFT P95 %dms", p95))
		if v.TearingTTFTRatio != nil {
			details["tearing_ttft_ratio"] = *v.TearingTTFTRatio
		}
		if v.TTFTP50Ms != nil && *v.TTFTP50Ms > 0 && p95 >= (*rule.TTFTP95Ms*4+4)/5 {
			baseline := peerMedian(peers, *v.TTFTP50Ms)
			details["pool_p50_ms"], _ = baseline.Float64()
			bound := new(big.Rat).Mul(baseline, decimalThreshold(*rule.TTFTPoolP50Ratio))
			limit := max(45000, *rule.TTFTP95Ms*2)
			// Apply the same absolute and relative gates at 80% for recovery.
			observed := big.NewRat(int64(p95), 1)
			solo := len(peers) == 1 && min(p95, *v.TTFTP50Ms) >= limit
			if observed.Cmp(new(big.Rat).Mul(bound, big.NewRat(4, 5))) >= 0 ||
				len(peers) == 1 && min(p95, *v.TTFTP50Ms) >= (limit*4+4)/5 {
				clean = false
			}
			if enough && p95 >= *rule.TTFTP95Ms && (observed.Cmp(bound) >= 0 || solo) {
				if !c.active {
					c.observation.TriggerBasis = "latency"
				}
				c.active = true
			}
		}
	}
	c.resolvedOK = v.TotalRequests == 0 || clean
	c.summary = fmt.Sprintf("#%d · %s · %d 次请求 · %s", v.AccountID, model, v.TotalRequests, strings.Join(evidence, "，"))
	return c
}

// The generic missing-entity sweep is intentionally disabled for this domain.
// A vanished cell needs two clean ticks, a missing plan needs one, and a
// suspended data source must preserve the entire episode (including counters).
func (e *Engine) modelHealthCandidatesLocked(t *modelHealthTick) []evaluatedCandidate {
	var out []evaluatedCandidate
	// Index of the receiving whole-account candidate. A suspended whole
	// incident has no candidate and must not be split on partial data.
	folded := map[int64]int{}
	rules := e.policy.Rules
	for id, inc := range t.incidents {
		key := modelAccountKey(id)
		prev := e.state.Entities[EventAccountModelDegraded+":"+key]
		if e.isAccountAuthDeadFiringLocked(id) {
			continue
		}
		wasFolded := prev.State == EntityStateFiring || prev.PendingConfirmTicks > 0
		if wasFolded && !t.ops && prev.TriggerBasis != "latency" {
			folded[id] = -1
			continue
		}
		if len(inc.active) < 5 && !(len(inc.active) >= 3 && wasFolded) {
			if prev.State == EntityStateFiring {
				for i := range inc.active {
					inc.active[i].confirmTicksRequired = 1
				}
			}
			out = append(out, inc.active...)
			continue
		}
		folded[id] = len(out)
		cand := inc.worst
		if inc.hasNonLatency {
			cand.observation.TriggerBasis = ""
		}
		cand.entityKey = key
		cand.summary = fmt.Sprintf("#%d · %d 个模型同时异常，已折叠为整号告警", id, len(inc.active))
		cand.details = map[string]any{"account_id": id, "affected_models": len(inc.active)}
		out = append(out, cand)
	}
	// Only visit non-active cells that already have state.
	for _, st := range e.state.Entities {
		if !IsModelHealthDomainEventType(st.EventType) || st.State != EntityStateFiring && st.PendingConfirmTicks == 0 {
			continue
		}
		id, _, _, plan := parseHistoryIdentity(st.EntityKey)
		if st.EventType == EventProbeZombieStorm {
			if !t.probes {
				continue
			}
			if _, ok := t.plans[st.EntityKey]; ok {
				continue
			}
			out = append(out, evaluatedCandidate{
				eventType: st.EventType, entityKey: st.EntityKey, entityName: st.EntityName,
				platform: st.Platform, groupKeys: st.GroupKeys, resolvedOK: true,
				silentClose: !rules.ProbeZombieStorm.Enabled, summary: fmt.Sprintf("探针 #%d 已删除", plan),
				details: map[string]any{"model": st.Model, "plan_id": plan},
			})
			continue
		}
		whole := st.EntityKey == modelAccountKey(id)
		idx, isFolded := folded[id]
		if isFolded {
			if whole {
				continue
			}
			// Transfer an existing confirmed incident without losing a tick.
			if idx >= 0 && st.State == EntityStateFiring {
				out[idx].confirmTicksRequired = 1
			}
		}
		suppress := !rules.AccountModelDegraded.Enabled || e.isAccountAuthDeadFiringLocked(id) || isFolded || whole && len(t.incidents[id].active) > 0
		if !suppress {
			if t.cells[st.EntityKey].active {
				continue
			}
			if !t.ops && st.TriggerBasis != "latency" {
				continue
			}
		}
		c, ok := t.cells[st.EntityKey]
		if !ok {
			c = evaluatedCandidate{
				eventType: st.EventType, entityKey: st.EntityKey, entityName: st.EntityName,
				platform: st.Platform, groupKeys: st.GroupKeys, resolvedOK: !whole || !t.unresolved[id], resolveTicksRequired: 2,
				summary: fmt.Sprintf("#%d · %s · 窗口内无持续异常", id, nonEmpty(st.Model, "整号")),
				details: map[string]any{"model": st.Model, "total_requests": 0},
			}
		}
		c.silentClose = suppress
		out = append(out, c)
	}
	rule := rules.ProbeZombieStorm
	for key, v := range t.plans {
		resolved := !v.Enabled || v.Success24h > 0 || (v.ConsecutiveFailures == 0 && v.Fail24h == 0)
		if !resolved {
			if v.BalanceInsufficient || v.DiagnosisCode == "balance_insufficient" {
				continue
			}
			hardMismatch := v.DiagnosisCode == "model_not_supported_zero_traffic" || v.DiagnosisCode == "auth_or_waf_blocked_zero_traffic"
			if !hardMismatch && (e.isAccountAuthDeadFiringLocked(v.AccountID) ||
				e.state.Entities[EventAccountBalanceExhausted+":account:"+strconv.FormatInt(v.AccountID, 10)].State == EntityStateFiring) {
				continue
			}
		}
		active := !resolved && v.Fail24h > 0 && v.ConsecutiveFailures >= *rule.MinConsecutiveFailures
		if !active && e.state.Entities[EventProbeZombieStorm+":"+key].State != EntityStateFiring {
			continue
		}
		model := SanitizeModelName(v.Model)
		summary := fmt.Sprintf("#%d · 探针 #%d · %s · 连败 %d 次，7d 真流量 %d 次", v.AccountID, v.PlanID, model, v.ConsecutiveFailures, v.Traffic7dSuccess)
		if !v.Enabled {
			summary = fmt.Sprintf("探针 #%d · %s 已停用", v.PlanID, model)
		}
		out = append(out, evaluatedCandidate{
			eventType: EventProbeZombieStorm, entityKey: key, entityName: modelLabel(v.AccountName),
			platform: v.Platform, groupKeys: v.GroupKeys, severity: rule.Severity,
			active: active, resolvedOK: resolved, summary: summary,
			details: map[string]any{
				"model": model, "account_id": v.AccountID, "plan_id": v.PlanID,
				"consecutive_failures": v.ConsecutiveFailures, "success_24h": v.Success24h,
				"fail_24h": v.Fail24h, "traffic_7d_success": v.Traffic7dSuccess,
			},
		})
	}
	return out
}
