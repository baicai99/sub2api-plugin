package scoring

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sub2api-plugin-host/internal/telemetry"
)

// FinOps guardrail thresholds and reason/status enumerations (Blueprint §4.1–§4.2).
const (
	FinOpsGuardrailMinCostMicros  MicroUSD = 1_000_000 // $1.00
	FinOpsDeepInversionLossMicros MicroUSD = 5_000_000 // $5.00
	FinOpsDeepInversionPct        float64  = -10.0     // -10%
	FinOpsThinMarginPct           float64  = 5.0       // 5%
	FinOpsHighROIMarginPct        float64  = 15.0      // 15%

	FinOpsGuardrailExcludedDisabled     = "excluded_disabled"
	FinOpsGuardrailCapabilityDegraded   = "capability_degraded"
	FinOpsGuardrailInsufficientRequests = "insufficient_requests"
	FinOpsGuardrailBelowCostThreshold   = "below_cost_threshold"
	FinOpsGuardrailDeepInversionStop    = "deep_inversion_stop"
	FinOpsGuardrailNegativeMarginReduce = "negative_margin_reduce"
	FinOpsGuardrailThinMarginCap        = "thin_margin_cap_maintain"
	FinOpsGuardrailHighROIPriority      = "high_roi_priority"
	FinOpsGuardrailPass                 = "pass"

	ROIPriorityTagHighROI = "high_roi_priority"
)

// FinOpsGuardrailOutcome summarizes aggregate counters produced by ApplyFinOpsGuardrail.
type FinOpsGuardrailOutcome struct {
	IsHighROIPriority bool
	IsNegativeMargin  bool
	IsDeepInversion   bool
	Downgraded        bool
}

func rechargeTierChineseLabel(tier string) string {
	switch tier {
	case RechargeTierStrongTopup:
		return "强烈推荐加仓"
	case RechargeTierMaintain:
		return "正常维持"
	case RechargeTierReduceObserve:
		return "降额观察"
	case RechargeTierStopTopup:
		return "建议停充"
	case RechargeTierInsufficientData:
		return "样本不足暂不评估"
	case RechargeTierExcludedDisabled:
		return "已停用不参评"
	default:
		return tier
	}
}

func prependReason(existing []string, reason string) []string {
	out := make([]string, 0, len(existing)+1)
	out = append(out, reason)
	out = append(out, existing...)
	return out
}

func absMicroUSD(v MicroUSD) uint64 {
	if v < 0 {
		// Safe for math.MinInt64 without signed overflow.
		return uint64(-(v + 1)) + 1
	}
	return uint64(v)
}

// ApplyFinOpsGuardrail applies the margin/ROI recharge decision guardrail state machine (F1–F5)
// on top of the quality-only base recommendation without mutating quality scores or rankings.
// Shared identically by both daily (BuildDailyReport) and period (BuildPeriodReport) evaluators.
func ApplyFinOpsGuardrail(
	rec RechargeRecommendation,
	capability string,
	actualCost, accountCost *MicroUSD,
	grossMarginPct *float64,
) (RechargeRecommendation, FinOpsGuardrailOutcome) {
	return ApplyFinOpsGuardrailWithThresholds(rec, capability, actualCost, accountCost, grossMarginPct, ResolveFinOpsGuardrailThresholds(telemetry.DefaultFinOpsConfig(), nil, ""))
}

type FinOpsGuardrailThresholds struct {
	telemetry.FinOpsGuardrailCfg
	MinCost, DeepLoss MicroUSD
	GroupOverride     bool
}

func financeGroupKeys(ids []int64) []string {
	var keys []string
	for _, id := range ids {
		if id > 0 {
			keys = append(keys, fmt.Sprintf("group:%d", id))
		}
	}
	return keys
}
func thresholdMoney(n float64) MicroUSD {
	r, _ := ParseDecimalToRat(strconv.FormatFloat(n, 'f', -1, 64))
	v, _ := RatToMicroUSD(r)
	return v
}
func ResolveFinOpsGuardrailThresholds(fc telemetry.FinOpsConfig, keys []string, platform string) FinOpsGuardrailThresholds {
	m := fc.Watchdog.GroupOverrides
	if platform == "" {
		for _, key := range keys {
			if strings.HasPrefix(key, "platform:") {
				platform = strings.TrimPrefix(key, "platform:")
				break
			}
		}
	}
	r := m["platform:"+strings.ToLower(platform)].Apply(fc.Guardrail)
	// Only explicitly supplied group values participate in the strict merge.
	var merged telemetry.FinOpsGroupOverride
	for _, k := range keys {
		if !strings.HasPrefix(k, "group:") {
			continue
		}
		g := m[k]
		if g.MinCostUSD != nil && (merged.MinCostUSD == nil || *g.MinCostUSD < *merged.MinCostUSD) {
			merged.MinCostUSD = g.MinCostUSD
		}
		if g.DeepInversionLossUSD != nil && (merged.DeepInversionLossUSD == nil || *g.DeepInversionLossUSD < *merged.DeepInversionLossUSD) {
			merged.DeepInversionLossUSD = g.DeepInversionLossUSD
		}
		if g.DeepInversionMarginPct != nil && (merged.DeepInversionMarginPct == nil || *g.DeepInversionMarginPct > *merged.DeepInversionMarginPct) {
			merged.DeepInversionMarginPct = g.DeepInversionMarginPct
		}
		if g.ThinMarginPct != nil && (merged.ThinMarginPct == nil || *g.ThinMarginPct > *merged.ThinMarginPct) {
			merged.ThinMarginPct = g.ThinMarginPct
		}
		if g.HighROIMarginPct != nil && (merged.HighROIMarginPct == nil || *g.HighROIMarginPct > *merged.HighROIMarginPct) {
			merged.HighROIMarginPct = g.HighROIMarginPct
		}

	}
	r = merged.Apply(r)
	if r.HighROIMarginPct <= r.ThinMarginPct {
		r.HighROIMarginPct = max(fc.Guardrail.HighROIMarginPct, r.ThinMarginPct+1)
	}
	return FinOpsGuardrailThresholds{r, thresholdMoney(r.MinCostUSD), thresholdMoney(r.DeepInversionLossUSD), r != fc.Guardrail}
}
func ApplyFinOpsGuardrailWithThresholds(rec RechargeRecommendation, capability string, actualCost, accountCost *MicroUSD, grossMarginPct *float64, t FinOpsGuardrailThresholds) (RechargeRecommendation, FinOpsGuardrailOutcome) {
	thin := strconv.FormatFloat(t.ThinMarginPct, 'f', -1, 64) + "%"
	high := strconv.FormatFloat(t.HighROIMarginPct, 'f', -1, 64) + "%"
	if t.GroupOverride {
		thin += "，分组红线"
		high += "，分组红线"
	}
	baseTier := rec.Tier
	out := rec
	out.BaseQualityTier = baseTier
	out.TierChangedByFinOps = false
	out.ROIPriorityTag = ""
	if len(rec.Reasons) > 0 {
		out.Reasons = append([]string(nil), rec.Reasons...)
	} else {
		out.Reasons = []string{}
	}

	var stats FinOpsGuardrailOutcome

	// Track pool-level negative margin flag whenever full financial data is available.
	if capability == FinOpsCapabilityFull && actualCost != nil && accountCost != nil {
		if *actualCost < *accountCost {
			stats.IsNegativeMargin = true
		}
	}

	// Pre-check 1: C0 excluded/disabled/soft-deleted accounts never enter recharge evaluation.
	if baseTier == RechargeTierExcludedDisabled {
		out.FinOpsGuardrail = FinOpsGuardrailExcludedDisabled
		return out, stats
	}

	// Pre-check 2: Financial capability must be full with both actual & account costs present.
	if capability != FinOpsCapabilityFull || actualCost == nil || accountCost == nil {
		out.FinOpsGuardrail = FinOpsGuardrailCapabilityDegraded
		return out, stats
	}

	// Pre-check 3: Request sample threshold (insufficient_data stays neutral).
	if baseTier == RechargeTierInsufficientData {
		out.FinOpsGuardrail = FinOpsGuardrailInsufficientRequests
		return out, stats
	}

	actual := *actualCost
	cost := *accountCost
	delta := new(big.Int).Sub(big.NewInt(int64(actual)), big.NewInt(int64(cost)))
	margin := MicroUSD(delta.Int64())
	if !delta.IsInt64() {
		margin = MicroUSD(delta.Sign()) * math.MaxInt64
	}
	loss := -margin
	if margin < 0 && loss < 0 {
		// Guard against -math.MinInt64 signed overflow when formatting loss magnitude.
		loss = math.MaxInt64
	}

	// Pre-check 4: Monetary materiality threshold ($1.00 on |actual_cost| or |account_cost|).
	// Using unsigned magnitude handles negative actual_cost (chargebacks/adjustments) and math.MinInt64 safely.
	if absMicroUSD(actual) < uint64(t.MinCost) && absMicroUSD(cost) < uint64(t.MinCost) {
		out.FinOpsGuardrail = FinOpsGuardrailBelowCostThreshold
		return out, stats
	}

	pct := grossMarginPct
	if pct == nil && actual > 0 {
		pct = ComputeMarginPct(actualCost, accountCost)
	}

	// F1: Deep margin inversion -> mandatory stop_topup (including <= $0 revenue losing >= $5).
	if margin <= -t.DeepLoss && ((actual > 0 && pct != nil && *pct < t.DeepInversionMarginPct) || actual <= 0) {
		out.Tier = RechargeTierStopTopup
		out.Label = rechargeTierChineseLabel(RechargeTierStopTopup)
		out.FinOpsGuardrail = FinOpsGuardrailDeepInversionStop
		out.TierChangedByFinOps = baseTier != RechargeTierStopTopup
		var reason string
		if actual > 0 && pct != nil {
			reason = fmt.Sprintf("毛利深度倒挂（亏损 $%s，毛利率 %.2f%%），触发财务红线建议停充", FormatUSD2(loss), *pct)
		} else {
			reason = fmt.Sprintf("毛利深度倒挂（亏损 $%s，毛利率 N/A），触发财务红线建议停充", FormatUSD2(loss))
		}
		out.Reasons = prependReason(out.Reasons, reason)
		stats.IsDeepInversion = true
		stats.IsNegativeMargin = true
		stats.Downgraded = out.TierChangedByFinOps
		return out, stats
	}

	// F2: Negative margin -> cap strong_topup & maintain to reduce_observe (preserve monotonicity).
	if margin < 0 {
		out.FinOpsGuardrail = FinOpsGuardrailNegativeMarginReduce
		var reason string
		if baseTier == RechargeTierStrongTopup || baseTier == RechargeTierMaintain {
			out.Tier = RechargeTierReduceObserve
			out.Label = rechargeTierChineseLabel(RechargeTierReduceObserve)
			out.TierChangedByFinOps = true
			reason = fmt.Sprintf("毛利为负（亏损 $%s），禁止强加仓/维持，降为降额观察", FormatUSD2(loss))
		} else if baseTier == RechargeTierStopTopup {
			reason = fmt.Sprintf("毛利为负（亏损 $%s），维持建议停充", FormatUSD2(loss))
		} else {
			reason = fmt.Sprintf("毛利为负（亏损 $%s），维持降额观察", FormatUSD2(loss))
		}
		out.Reasons = prependReason(out.Reasons, reason)
		stats.IsNegativeMargin = true
		stats.Downgraded = out.TierChangedByFinOps
		return out, stats
	}

	// F3: Thin margin (margin >= 0 and pct < 5% or nil) -> cap strong_topup to maintain; others pass.
	if pct == nil || *pct < t.ThinMarginPct {
		if baseTier == RechargeTierStrongTopup {
			out.Tier = RechargeTierMaintain
			out.Label = rechargeTierChineseLabel(RechargeTierMaintain)
			out.FinOpsGuardrail = FinOpsGuardrailThinMarginCap
			out.TierChangedByFinOps = true
			var reason string
			if pct != nil {
				reason = fmt.Sprintf("毛利率偏低（%.2f%% < %s），封顶正常维持，暂不建议强加仓", *pct, thin)
			} else {
				reason = "毛利率偏低（< " + thin + "），封顶正常维持，暂不建议强加仓"
			}
			out.Reasons = prependReason(out.Reasons, reason)
			stats.Downgraded = true
			return out, stats
		}
		out.FinOpsGuardrail = FinOpsGuardrailPass
		return out, stats
	}

	// F4: High quality + high ROI priority tag.
	if baseTier == RechargeTierStrongTopup && margin > 0 && pct != nil && *pct >= t.HighROIMarginPct {
		out.Tier = RechargeTierStrongTopup
		out.FinOpsGuardrail = FinOpsGuardrailHighROIPriority
		out.ROIPriorityTag = ROIPriorityTagHighROI
		reason := fmt.Sprintf("高质量高毛利（毛利率 %.2f%% ≥ %s，净毛利 +$%s），优先加仓", *pct, high, FormatUSD2(margin))
		out.Reasons = prependReason(out.Reasons, reason)
		stats.IsHighROIPriority = true
		return out, stats
	}

	// F5: Normal pass.
	out.FinOpsGuardrail = FinOpsGuardrailPass
	return out, stats
}
