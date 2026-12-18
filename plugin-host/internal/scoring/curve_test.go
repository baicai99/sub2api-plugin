package scoring

import (
	"math"
	"testing"

	"sub2api-plugin-host/internal/telemetry"
)

func TestMapScoreToPriority_StrictMonotonicityAllCurvesAndPresets(t *testing.T) {
	curves := []struct {
		name string
		cfg  telemetry.PriorityCurveCfg
	}{
		{"default_tiered", telemetry.DefaultScoringConfig().Curve},
		{
			"default_continuous",
			func() telemetry.PriorityCurveCfg {
				c := telemetry.DefaultScoringConfig().Curve
				c.HeadBucketMode = "continuous"
				return c
			}(),
		},
		{"aggressive", func() telemetry.PriorityCurveCfg { sc, _ := telemetry.PresetScoringConfig("aggressive"); return sc.Curve }()},
		{"conservative", func() telemetry.PriorityCurveCfg { sc, _ := telemetry.PresetScoringConfig("conservative"); return sc.Curve }()},
		{
			"power",
			func() telemetry.PriorityCurveCfg {
				c := telemetry.DefaultScoringConfig().Curve
				c.Type = "power"
				return c
			}(),
		},
		{
			"sigmoid",
			func() telemetry.PriorityCurveCfg {
				c := telemetry.DefaultScoringConfig().Curve
				c.Type = "sigmoid"
				return c
			}(),
		},
	}

	for _, tc := range curves {
		t.Run(tc.name, func(t *testing.T) {
			prevP := tc.cfg.PriorityMax + 1
			for s := 0.0; s <= 100.0; s += 0.5 {
				p := MapScoreToPriority(s, tc.cfg)
				if p < tc.cfg.PriorityMin || p > tc.cfg.PriorityMax {
					t.Fatalf("score=%.1f mapped out of [%d,%d]: got %d", s, tc.cfg.PriorityMin, tc.cfg.PriorityMax, p)
				}
				if p > prevP {
					t.Fatalf("monotonicity violated at score=%.1f: P(%.1f)=%d > P(%.1f)=%d", s, s, p, s-0.5, prevP)
				}
				prevP = p
			}
			// Endpoints check
			if pTop := MapScoreToPriority(100, tc.cfg); pTop != tc.cfg.PriorityMin {
				t.Fatalf("score=100 expected PriorityMin=%d, got %d", tc.cfg.PriorityMin, pTop)
			}
			if pZero := MapScoreToPriority(0, tc.cfg); pZero != tc.cfg.PriorityMax {
				t.Fatalf("score=0 expected PriorityMax=%d, got %d", tc.cfg.PriorityMax, pZero)
			}
		})
	}
}

func TestMapScoreToPriority_HeadClusteringAndSteepTailSeparation(t *testing.T) {
	// Test continuous flagship curve values on the 1..1000 Sub2API priority scale.
	contCurve := telemetry.DefaultScoringConfig().Curve
	contCurve.HeadBucketMode = "continuous"

	for _, s := range []float64{100, 95, 92, 90, 85, 80} {
		p := MapScoreToPriority(s, contCurve)
		if p < 1 || p > 20 {
			t.Fatalf("head clustering violated at S=%.0f: expected P in [1,20], got %d", s, p)
		}
	}

	// Steep separation immediately below S_head=80 across 1..1000.
	p80 := MapScoreToPriority(80, contCurve)
	p75 := MapScoreToPriority(75, contCurve)
	p72 := MapScoreToPriority(72, contCurve)
	p60 := MapScoreToPriority(60, contCurve)
	p50 := MapScoreToPriority(50, contCurve)
	p0 := MapScoreToPriority(0, contCurve)

	if p80 != 20 {
		t.Fatalf("expected P(80)=20, got %d", p80)
	}
	if p75 < 150 || p75 > 175 {
		t.Fatalf("expected rapid tail separation at S=75 (P in [150,175]), got %d", p75)
	}
	if p72 < 225 || p72 > 255 {
		t.Fatalf("cold-start prior S=72 expected warm standby band ~239, got %d", p72)
	}
	if p60 < 480 || p50 < 650 || p0 != 1000 {
		t.Fatalf("unexpected tail separation curve: P(60)=%d P(50)=%d P(0)=%d", p60, p50, p0)
	}
	if p75-p80 < 120 || p60-p80 < 450 {
		t.Fatalf("expected wide 1..1000 separation below head: P(80)=%d P(75)=%d P(60)=%d", p80, p75, p60)
	}

	// Verify tiered flat-top head mode prevents single-account hammering: [92..100]->1, [85..92)->6, [80..85)->15.
	tieredCurve := telemetry.DefaultScoringConfig().Curve
	if got := MapScoreToPriority(98, tieredCurve); got != 1 {
		t.Fatalf("tiered S=98 expected P1, got %d", got)
	}
	if got := MapScoreToPriority(92, tieredCurve); got != 1 {
		t.Fatalf("tiered S=92 expected P1, got %d", got)
	}
	if got := MapScoreToPriority(88, tieredCurve); got != 6 {
		t.Fatalf("tiered S=88 expected P6, got %d", got)
	}
	if got := MapScoreToPriority(82, tieredCurve); got != 15 {
		t.Fatalf("tiered S=82 expected P15, got %d", got)
	}
	if got := MapScoreToPriority(75, tieredCurve); got != 161 {
		t.Fatalf("tiered S=75 expected tail P161, got %d", got)
	}

	// Custom 1..100 legacy range compatibility check.
	legacy100 := telemetry.PriorityCurveCfg{
		Type:               "head_cluster_tail_spread",
		PriorityMin:        1,
		PriorityMax:        100,
		HeadScoreThreshold: 80.0,
		HeadPriorityCeil:   10,
		HeadExponent:       1.6,
		TailSteepness:      2.2,
		HeadBucketMode:     "tiered",
		HeadTierHysteresis: 1.5,
		HeadTiers: []telemetry.PriorityTier{
			{MinScore: 92.0, Priority: 1},
			{MinScore: 85.0, Priority: 4},
			{MinScore: 80.0, Priority: 8},
		},
	}
	if got := MapScoreToPriority(95, legacy100); got != 1 {
		t.Fatalf("custom 1..100 S=95 expected P1, got %d", got)
	}
	if got := MapScoreToPriority(88, legacy100); got != 4 {
		t.Fatalf("custom 1..100 S=88 expected P4, got %d", got)
	}
	if got := MapScoreToPriority(82, legacy100); got != 8 {
		t.Fatalf("custom 1..100 S=82 expected P8, got %d", got)
	}
	if got := MapScoreToPriority(75, legacy100); got != 22 {
		t.Fatalf("custom 1..100 S=75 expected P22, got %d", got)
	}
	if got := MapScoreToPriority(0, legacy100); got != 100 {
		t.Fatalf("custom 1..100 S=0 expected P100, got %d", got)
	}
	legacySim := SimulateCurveImpact(nil, legacy100, nil, 10, false)
	wantLegacyRanges := []string{"1-10", "11-25", "26-50", "51-75", "76-100"}
	if len(legacySim.Distribution) != len(wantLegacyRanges) {
		t.Fatalf("custom 1..100 expected 5 legacy buckets, got %d", len(legacySim.Distribution))
	}
	for i, want := range wantLegacyRanges {
		if legacySim.Distribution[i].Range != want {
			t.Fatalf("custom 1..100 bucket[%d] expected %q, got %q", i, want, legacySim.Distribution[i].Range)
		}
	}
}

func TestMapScoreToPriorityWithState_TierBoundaryHysteresis(t *testing.T) {
	curve := telemetry.DefaultScoringConfig().Curve // HeadTierHysteresis=1.5, HeadPriorityCeil=20, tiers: 92->1, 85->6, 80->15

	// Currently in Tier 1 (P=1, min=92): slight dip to 91.0 is within 92-1.5=90.5 -> stays P1.
	if got := MapScoreToPriorityWithState(91.0, 1, curve); got != 1 {
		t.Fatalf("expected Tier 1 hysteresis hold at S=91.0, got P=%d", got)
	}
	// Deeper drop to 90.0 (< 90.5) -> demotes to Tier 2 (P=6).
	if got := MapScoreToPriorityWithState(90.0, 1, curve); got != 6 {
		t.Fatalf("expected demotion to P6 at S=90.0, got P=%d", got)
	}

	// Currently in Tier 2 (P=6, upper min=92): slight rise to 92.8 (< 92+1.5=93.5) -> stays P6.
	if got := MapScoreToPriorityWithState(92.8, 6, curve); got != 6 {
		t.Fatalf("expected Tier 2 hysteresis hold at S=92.8, got P=%d", got)
	}
	// Clear rise to 94.0 (>= 93.5) -> promotes to Tier 1 (P=1).
	if got := MapScoreToPriorityWithState(94.0, 6, curve); got != 1 {
		t.Fatalf("expected promotion to P1 at S=94.0, got P=%d", got)
	}

	// Currently in tail (P=161): tiny crossing to 80.5 (< 80+1.5=81.5) stays at boundary HeadPriorityCeil=20.
	if got := MapScoreToPriorityWithState(80.5, 161, curve); got != 20 {
		t.Fatalf("expected tail-to-head hysteresis hold at P20 for S=80.5, got P=%d", got)
	}
	// Strong recovery to 82.0 (>= 81.5) enters Tier 3 (P=15).
	if got := MapScoreToPriorityWithState(82.0, 161, curve); got != 15 {
		t.Fatalf("expected head entry to P15 at S=82.0, got P=%d", got)
	}
}

func TestGenerateCurvePoints_AndSimulateCurveImpact(t *testing.T) {
	curve := telemetry.DefaultScoringConfig().Curve
	pts := GenerateCurvePoints(curve, 5)
	if len(pts) != 21 {
		t.Fatalf("expected 21 curve points for step=5, got %d", len(pts))
	}
	if pts[0].Score != 0 || pts[len(pts)-1].Score != 100 {
		t.Fatalf("expected curve points spanning [0..100], got [%.0f..%.0f]", pts[0].Score, pts[len(pts)-1].Score)
	}

	accounts := []AccountScoringOverviewItem{
		{AccountID: 1, Name: "star", Platform: "anthropic", DynamicScore: 95, CurrentPriority: 500},
		{AccountID: 2, Name: "ok", Platform: "openai", DynamicScore: 86, CurrentPriority: 6},
		{AccountID: 3, Name: "bad", Platform: "anthropic", DynamicScore: 45, CurrentPriority: 15},
		{AccountID: 4, Name: "vip", Platform: "anthropic", DynamicScore: 30, CurrentPriority: 5, Pinned: true},
	}
	pinned := map[int64]bool{4: true}

	resp := SimulateCurveImpact(accounts, curve, pinned, 2, true)
	if len(resp.CurvePoints) != 51 {
		t.Fatalf("expected 51 curve points for step=2, got %d", len(resp.CurvePoints))
	}
	wantRanges := []string{"1-20", "21-200", "201-500", "501-800", "801-1000"}
	if len(resp.Distribution) != len(wantRanges) {
		t.Fatalf("expected 5 distribution buckets, got %d", len(resp.Distribution))
	}
	for i, want := range wantRanges {
		if resp.Distribution[i].Range != want {
			t.Fatalf("bucket[%d] expected %q, got %q", i, want, resp.Distribution[i].Range)
		}
	}
	if resp.ImpactSummary.TotalAccounts != 4 {
		t.Fatalf("expected TotalAccounts=4, got %d", resp.ImpactSummary.TotalAccounts)
	}
	if resp.ImpactSummary.PinnedSkippedCount != 1 {
		t.Fatalf("expected PinnedSkippedCount=1, got %d", resp.ImpactSummary.PinnedSkippedCount)
	}
	if resp.ImpactSummary.PromotedCount != 1 || resp.ImpactSummary.DemotedCount != 1 {
		t.Fatalf("expected 1 promoted + 1 demoted, got prom=%d dem=%d",
			resp.ImpactSummary.PromotedCount, resp.ImpactSummary.DemotedCount)
	}
	if len(resp.SimulatedAccounts) != 4 {
		t.Fatalf("expected 4 simulated account items, got %d", len(resp.SimulatedAccounts))
	}
	// Verify star promoted to P1, ok kept at P6, bad demoted steeply into tail (>700).
	if resp.SimulatedAccounts[0].SimulatedPriority != 1 {
		t.Fatalf("star account expected P1, got %+v", resp.SimulatedAccounts[0])
	}
	if resp.SimulatedAccounts[1].SimulatedPriority != 6 || resp.SimulatedAccounts[1].PriorityDelta != 0 {
		t.Fatalf("ok account expected unchanged P6, got %+v", resp.SimulatedAccounts[1])
	}
	if resp.SimulatedAccounts[2].SimulatedPriority < 700 {
		t.Fatalf("bad account (S=45) expected steep tail P>=700, got %+v", resp.SimulatedAccounts[2])
	}
	// Verify VIP pinned account was not altered.
	if resp.SimulatedAccounts[3].SimulatedPriority != 5 || resp.SimulatedAccounts[3].PriorityDelta != 0 {
		t.Fatalf("pinned account must keep priority 5, got %+v", resp.SimulatedAccounts[3])
	}
	// Verify bucket counts sum to TotalAccounts.
	currSum, simSum := 0, 0
	for _, b := range resp.Distribution {
		currSum += b.CurrentCount
		simSum += b.SimulatedCount
	}
	if currSum != 4 || simSum != 4 {
		t.Fatalf("bucket sums must equal 4, got curr=%d sim=%d", currSum, simSum)
	}
	// NaN safety check on MapScoreToPriority.
	if p := MapScoreToPriority(math.NaN(), curve); p != curve.PriorityMax {
		t.Fatalf("NaN score should safely map to PriorityMax=%d, got %d", curve.PriorityMax, p)
	}
}
