package scoring

import (
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestFinOpsGuardrail_FullStateMachineBoundaries(t *testing.T) {
	baseRec := func(tier string) RechargeRecommendation {
		return RechargeRecommendation{
			Tier:       tier,
			Label:      rechargeTierChineseLabel(tier),
			Grade:      "A",
			Confidence: ConfidenceHigh,
			VolumeTier: VolumeTierRegular,
			Reasons:    []string{"quality-baseline-reason"},
		}
	}
	microPtr := func(v MicroUSD) *MicroUSD { return &v }
	pctPtr := func(v float64) *float64 { return &v }

	tests := []struct {
		name           string
		baseTier       string
		capability     string
		actual         *MicroUSD
		cost           *MicroUSD
		pct            *float64
		wantTier       string
		wantGuardrail  string
		wantChanged    bool
		wantROITag     string
		wantReasonSub  string
		wantDeepInv    bool
		wantNegMargin  bool
		wantDowngraded bool
	}{
		{
			name:          "C0 excluded_disabled stays excluded even under deep inversion",
			baseTier:      RechargeTierExcludedDisabled,
			capability:    FinOpsCapabilityFull,
			actual:        microPtr(0),
			cost:          microPtr(10_000_000),
			pct:           nil,
			wantTier:      RechargeTierExcludedDisabled,
			wantGuardrail: FinOpsGuardrailExcludedDisabled,
			wantChanged:   false,
			wantNegMargin: true,
		},
		{
			name:          "degraded actual_only never fires guardrail",
			baseTier:      RechargeTierStrongTopup,
			capability:    FinOpsCapabilityActualOnly,
			actual:        microPtr(10_000_000),
			cost:          nil,
			pct:           nil,
			wantTier:      RechargeTierStrongTopup,
			wantGuardrail: FinOpsGuardrailCapabilityDegraded,
			wantChanged:   false,
		},
		{
			name:          "degraded unavailable never fires guardrail",
			baseTier:      RechargeTierStrongTopup,
			capability:    FinOpsCapabilityUnavailable,
			actual:        nil,
			cost:          nil,
			pct:           nil,
			wantTier:      RechargeTierStrongTopup,
			wantGuardrail: FinOpsGuardrailCapabilityDegraded,
			wantChanged:   false,
		},
		{
			name:          "insufficient_data stays neutral even with large loss",
			baseTier:      RechargeTierInsufficientData,
			capability:    FinOpsCapabilityFull,
			actual:        microPtr(1_000_000),
			cost:          microPtr(10_000_000),
			pct:           pctPtr(-900.0),
			wantTier:      RechargeTierInsufficientData,
			wantGuardrail: FinOpsGuardrailInsufficientRequests,
			wantChanged:   false,
			wantNegMargin: true,
		},
		{
			name:          "below $1.00 materiality threshold ($0.999999) does not trigger",
			baseTier:      RechargeTierStrongTopup,
			capability:    FinOpsCapabilityFull,
			actual:        microPtr(500_000),
			cost:          microPtr(999_999),
			pct:           pctPtr(-99.9998),
			wantTier:      RechargeTierStrongTopup,
			wantGuardrail: FinOpsGuardrailBelowCostThreshold,
			wantChanged:   false,
			wantNegMargin: true,
		},
		{
			name:           "at $1.000000 materiality threshold with -$0.000001 margin triggers F2 on strong_topup",
			baseTier:       RechargeTierStrongTopup,
			capability:     FinOpsCapabilityFull,
			actual:         microPtr(999_999),
			cost:           microPtr(1_000_000),
			pct:            pctPtr(-0.0001),
			wantTier:       RechargeTierReduceObserve,
			wantGuardrail:  FinOpsGuardrailNegativeMarginReduce,
			wantChanged:    true,
			wantReasonSub:  "毛利为负",
			wantNegMargin:  true,
			wantDowngraded: true,
		},
		{
			name:           "at $1.000000 materiality threshold with -$0.000001 margin triggers F2 on maintain",
			baseTier:       RechargeTierMaintain,
			capability:     FinOpsCapabilityFull,
			actual:         microPtr(999_999),
			cost:           microPtr(1_000_000),
			pct:            pctPtr(-0.0001),
			wantTier:       RechargeTierReduceObserve,
			wantGuardrail:  FinOpsGuardrailNegativeMarginReduce,
			wantChanged:    true,
			wantReasonSub:  "毛利为负",
			wantNegMargin:  true,
			wantDowngraded: true,
		},
		{
			name:           "margin -$4.999999 & -20% stays F2 reduce_observe (not F1)",
			baseTier:       RechargeTierStrongTopup,
			capability:     FinOpsCapabilityFull,
			actual:         microPtr(25_000_000),
			cost:           microPtr(29_999_999),
			pct:            pctPtr(-20.0),
			wantTier:       RechargeTierReduceObserve,
			wantGuardrail:  FinOpsGuardrailNegativeMarginReduce,
			wantChanged:    true,
			wantNegMargin:  true,
			wantDowngraded: true,
		},
		{
			name:           "margin -$5.000000 & -10.0000% (strict < -10%) stays F2 reduce_observe",
			baseTier:       RechargeTierStrongTopup,
			capability:     FinOpsCapabilityFull,
			actual:         microPtr(50_000_000),
			cost:           microPtr(55_000_000),
			pct:            pctPtr(-10.0000),
			wantTier:       RechargeTierReduceObserve,
			wantGuardrail:  FinOpsGuardrailNegativeMarginReduce,
			wantChanged:    true,
			wantNegMargin:  true,
			wantDowngraded: true,
		},
		{
			name:           "margin -$5.000000 & -10.0001% triggers F1 stop_topup",
			baseTier:       RechargeTierStrongTopup,
			capability:     FinOpsCapabilityFull,
			actual:         microPtr(49_999_500),
			cost:           microPtr(54_999_500),
			pct:            pctPtr(-10.0001),
			wantTier:       RechargeTierStopTopup,
			wantGuardrail:  FinOpsGuardrailDeepInversionStop,
			wantChanged:    true,
			wantReasonSub:  "毛利深度倒挂",
			wantDeepInv:    true,
			wantNegMargin:  true,
			wantDowngraded: true,
		},
		{
			name:           "zero revenue burning $5.00 upstream cost (pct=nil) MUST trigger F1 stop_topup",
			baseTier:       RechargeTierMaintain,
			capability:     FinOpsCapabilityFull,
			actual:         microPtr(0),
			cost:           microPtr(5_000_000),
			pct:            nil,
			wantTier:       RechargeTierStopTopup,
			wantGuardrail:  FinOpsGuardrailDeepInversionStop,
			wantChanged:    true,
			wantReasonSub:  "毛利深度倒挂",
			wantDeepInv:    true,
			wantNegMargin:  true,
			wantDowngraded: true,
		},
		{
			name:           "thin margin 4.9999% caps strong_topup to maintain",
			baseTier:       RechargeTierStrongTopup,
			capability:     FinOpsCapabilityFull,
			actual:         microPtr(100_000_000),
			cost:           microPtr(95_000_100),
			pct:            pctPtr(4.9999),
			wantTier:       RechargeTierMaintain,
			wantGuardrail:  FinOpsGuardrailThinMarginCap,
			wantChanged:    true,
			wantReasonSub:  "毛利率偏低",
			wantDowngraded: true,
		},
		{
			name:          "thin margin 4.9999% on maintain stays maintain with pass",
			baseTier:      RechargeTierMaintain,
			capability:    FinOpsCapabilityFull,
			actual:        microPtr(100_000_000),
			cost:          microPtr(95_000_100),
			pct:           pctPtr(4.9999),
			wantTier:      RechargeTierMaintain,
			wantGuardrail: FinOpsGuardrailPass,
			wantChanged:   false,
		},
		{
			name:          "margin 5.0000% on strong_topup passes F3 (no downgrade)",
			baseTier:      RechargeTierStrongTopup,
			capability:    FinOpsCapabilityFull,
			actual:        microPtr(100_000_000),
			cost:          microPtr(95_000_000),
			pct:           pctPtr(5.0000),
			wantTier:      RechargeTierStrongTopup,
			wantGuardrail: FinOpsGuardrailPass,
			wantChanged:   false,
		},
		{
			name:          "strong_topup at 14.9999% passes without high_roi_priority tag",
			baseTier:      RechargeTierStrongTopup,
			capability:    FinOpsCapabilityFull,
			actual:        microPtr(100_000_000),
			cost:          microPtr(85_000_100),
			pct:           pctPtr(14.9999),
			wantTier:      RechargeTierStrongTopup,
			wantGuardrail: FinOpsGuardrailPass,
			wantChanged:   false,
			wantROITag:    "",
		},
		{
			name:          "strong_topup at 15.0000% gets F4 high_roi_priority tag",
			baseTier:      RechargeTierStrongTopup,
			capability:    FinOpsCapabilityFull,
			actual:        microPtr(100_000_000),
			cost:          microPtr(85_000_000),
			pct:           pctPtr(15.0000),
			wantTier:      RechargeTierStrongTopup,
			wantGuardrail: FinOpsGuardrailHighROIPriority,
			wantChanged:   false,
			wantROITag:    ROIPriorityTagHighROI,
			wantReasonSub: "高质量高毛利",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, out := ApplyFinOpsGuardrail(baseRec(tc.baseTier), tc.capability, tc.actual, tc.cost, tc.pct)
			if got.Tier != tc.wantTier {
				t.Fatalf("Tier = %q, want %q", got.Tier, tc.wantTier)
			}
			if got.BaseQualityTier != tc.baseTier {
				t.Fatalf("BaseQualityTier = %q, want %q", got.BaseQualityTier, tc.baseTier)
			}
			if got.FinOpsGuardrail != tc.wantGuardrail {
				t.Fatalf("FinOpsGuardrail = %q, want %q", got.FinOpsGuardrail, tc.wantGuardrail)
			}
			if got.TierChangedByFinOps != tc.wantChanged {
				t.Fatalf("TierChangedByFinOps = %v, want %v", got.TierChangedByFinOps, tc.wantChanged)
			}
			if got.ROIPriorityTag != tc.wantROITag {
				t.Fatalf("ROIPriorityTag = %q, want %q", got.ROIPriorityTag, tc.wantROITag)
			}
			if tc.wantReasonSub != "" {
				if len(got.Reasons) == 0 || !strings.Contains(got.Reasons[0], tc.wantReasonSub) {
					t.Fatalf("expected top reason to contain %q, got %v", tc.wantReasonSub, got.Reasons)
				}
			}
			if out.IsDeepInversion != tc.wantDeepInv || out.IsNegativeMargin != tc.wantNegMargin || out.Downgraded != tc.wantDowngraded {
				t.Fatalf("outcome = %+v, want deep=%v neg=%v down=%v", out, tc.wantDeepInv, tc.wantNegMargin, tc.wantDowngraded)
			}
		})
	}
}

func TestFinOpsGuardrail_OrthogonalScoreRankingAndTierCountsConsistency(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(2 * time.Hour)

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "top-quality-high-roi", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 1},
		{ID: 2, Name: "top-quality-deep-loss", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true, Priority: 2},
		{ID: 3, Name: "disabled-with-history", Platform: "anthropic", Type: "oauth", Status: "disabled", Schedulable: false, Priority: 3},
	}

	ttft := 500
	makeHourly := func(id int64, act, cost string) []HourlyUsageRow {
		return []HourlyUsageRow{
			{AccountID: id, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: act, AccountCostDec: cost, HasActualCost: true, HasAccountCost: true},
			{AccountID: id, HourIdx: 14, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "0", AccountCostDec: "0", HasActualCost: true, HasAccountCost: true},
			{AccountID: id, HourIdx: 20, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "0", AccountCostDec: "0", HasActualCost: true, HasAccountCost: true},
		}
	}

	dr := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-20",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               cfg,
		Accounts:             accounts,
		HourlyUsage: map[int64][]HourlyUsageRow{
			1: makeHourly(1, "100.00", "70.00"),  // +30% margin -> F4 high_roi_priority
			2: makeHourly(2, "20.00", "30.00"),   // -$10, -50% -> F1 stop_topup
			3: makeHourly(3, "5.00", "25.00"),    // disabled -> C0 excluded_disabled, still in pool ledger
		},
		FinOpsCapability: FinOpsCapabilityFull,
	})

	byID := map[int64]DailyAccountReport{}
	for _, a := range dr.Accounts {
		byID[a.AccountID] = a
	}

	// Quality score & rank are strictly orthogonal: Account 1 and Account 2 have identical quality!
	if byID[1].DailyScore == nil || byID[2].DailyScore == nil || *byID[1].DailyScore != *byID[2].DailyScore {
		t.Fatalf("FinOps guardrail must not mutate DailyScore: a1=%v a2=%v", byID[1].DailyScore, byID[2].DailyScore)
	}
	if byID[1].RankOverall == nil || byID[2].RankOverall == nil || *byID[1].RankOverall != 1 || *byID[2].RankOverall != 2 {
		t.Fatalf("FinOps guardrail must preserve quality ranking: a1=%v a2=%v", byID[1].RankOverall, byID[2].RankOverall)
	}
	if byID[1].RechargeRecommendation.Tier != RechargeTierStrongTopup || byID[1].RechargeRecommendation.ROIPriorityTag != ROIPriorityTagHighROI {
		t.Fatalf("account 1 expected strong_topup + high_roi_priority, got %+v", byID[1].RechargeRecommendation)
	}
	if byID[2].RechargeRecommendation.BaseQualityTier != RechargeTierStrongTopup ||
		byID[2].RechargeRecommendation.Tier != RechargeTierStopTopup ||
		!byID[2].RechargeRecommendation.TierChangedByFinOps {
		t.Fatalf("account 2 expected strong_topup -> stop_topup via F1, got %+v", byID[2].RechargeRecommendation)
	}
	if byID[3].RechargeRecommendation.Tier != RechargeTierExcludedDisabled || byID[3].DailyScore != nil || byID[3].RankOverall != nil {
		t.Fatalf("account 3 must remain excluded_disabled with nil score/rank, got %+v", byID[3])
	}

	// Pool ledger includes disabled account 3: actual = 100+20+5 = 125, cost = 70+30+25 = 125.
	if *dr.PoolSummary.ActualCost != 125_000_000 || *dr.PoolSummary.AccountCost != 125_000_000 {
		t.Fatalf("pool ledger must include disabled account history: act=%v cost=%v", dr.PoolSummary.ActualCost, dr.PoolSummary.AccountCost)
	}

	// tier_counts must match post-guardrail final tiers 1:1.
	counted := newEmptyRechargeTierCounts()
	for _, a := range dr.Accounts {
		counted[a.RechargeRecommendation.Tier]++
	}
	for tier, want := range counted {
		if dr.PoolSummary.TierCounts[tier] != want {
			t.Fatalf("tier_counts[%q] = %d, want %d", tier, dr.PoolSummary.TierCounts[tier], want)
		}
	}
	if dr.FinOps.HighROIPriorityCount != 1 || dr.FinOps.FinOpsDowngradedCount != 1 ||
		dr.PoolSummary.HighROIPriorityAccounts != 1 || dr.PoolSummary.DeepInversionAccounts != 1 {
		t.Fatalf("unexpected FinOps guardrail summary counters: meta=%+v pool=%+v", dr.FinOps, dr.PoolSummary)
	}
}
