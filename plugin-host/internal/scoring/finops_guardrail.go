package scoring

import (
	"fmt"
	"math"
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
		if (*actualCost - *accountCost) < 0 {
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
	margin := actual - cost
	loss := -margin
	if margin < 0 && loss < 0 {
		// Guard against -math.MinInt64 signed overflow when formatting loss magnitude.
		loss = math.MaxInt64
	}

	// Pre-check 4: Monetary materiality threshold ($1.00 on |actual_cost| or |account_cost|).
	// Using unsigned magnitude handles negative actual_cost (chargebacks/adjustments) and math.MinInt64 safely.
	if absMicroUSD(actual) < uint64(FinOpsGuardrailMinCostMicros) && absMicroUSD(cost) < uint64(FinOpsGuardrailMinCostMicros) {
		out.FinOpsGuardrail = FinOpsGuardrailBelowCostThreshold
		return out, stats
	}

	pct := grossMarginPct
	if pct == nil && actual > 0 {
		pct = ComputeMarginPct(actualCost, accountCost)
	}

	// F1: Deep margin inversion -> mandatory stop_topup (including <= $0 revenue losing >= $5).
	if margin <= -FinOpsDeepInversionLossMicros && ((actual > 0 && pct != nil && *pct < FinOpsDeepInversionPct) || actual <= 0) {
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
	if pct == nil || *pct < FinOpsThinMarginPct {
		if baseTier == RechargeTierStrongTopup {
			out.Tier = RechargeTierMaintain
			out.Label = rechargeTierChineseLabel(RechargeTierMaintain)
			out.FinOpsGuardrail = FinOpsGuardrailThinMarginCap
			out.TierChangedByFinOps = true
			var reason string
			if pct != nil {
				reason = fmt.Sprintf("毛利率偏低（%.2f%% < 5%%），封顶正常维持，暂不建议强加仓", *pct)
			} else {
				reason = "毛利率偏低（< 5%），封顶正常维持，暂不建议强加仓"
			}
			out.Reasons = prependReason(out.Reasons, reason)
			stats.Downgraded = true
			return out, stats
		}
		out.FinOpsGuardrail = FinOpsGuardrailPass
		return out, stats
	}

	// F4: High quality + high ROI priority tag.
	if baseTier == RechargeTierStrongTopup && margin > 0 && pct != nil && *pct >= FinOpsHighROIMarginPct {
		out.Tier = RechargeTierStrongTopup
		out.FinOpsGuardrail = FinOpsGuardrailHighROIPriority
		out.ROIPriorityTag = ROIPriorityTagHighROI
		reason := fmt.Sprintf("高质量高毛利（毛利率 %.2f%% ≥ 15%%，净毛利 +$%s），优先加仓", *pct, FormatUSD2(margin))
		out.Reasons = prependReason(out.Reasons, reason)
		stats.IsHighROIPriority = true
		return out, stats
	}

	// F5: Normal pass.
	out.FinOpsGuardrail = FinOpsGuardrailPass
	return out, stats
}
