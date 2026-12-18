package scoring

import (
	"fmt"
	"math"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func btIntPtr(v int) *int       { return &v }
func btInt64Ptr(v int64) *int64 { return &v }

func btMakeActiveAccount(id int64, name, platform string, prio int) telemetry.AccountRuntimeRow {
	return telemetry.AccountRuntimeRow{
		ID:          id,
		Name:        name,
		Platform:    platform,
		Type:        "apikey",
		Status:      "active",
		Schedulable: true,
		Priority:    prio,
	}
}

func btMakeUniformWindows(shortReq, err429, err5xx, errTimeout, errAuth int64, ttftP50, ttftP95, durP50, durP95 int) (WindowTelemetry, WindowTelemetry, WindowTelemetry) {
	makeWin := func(mult int64) WindowTelemetry {
		tot := shortReq * mult
		e429 := err429 * mult
		e5xx := err5xx * mult
		eTo := errTimeout * mult
		eAuth := errAuth * mult
		eTot := e429 + e5xx + eTo + eAuth
		succ := tot - eTot
		if succ < 0 {
			succ = 0
		}
		var ttftCnt int64
		if ttftP50 > 0 || ttftP95 > 0 {
			ttftCnt = succ
		}
		w := WindowTelemetry{
			SuccessCount:            succ,
			ErrorCount:              eTot,
			ClientVisibleErrorCount: eTot,
			Error429Count:           e429,
			Error5xxCount:           e5xx,
			ErrorTimeoutCount:       eTo,
			ErrorAuthCount:          eAuth,
			TTFTSampleCount:         ttftCnt,
		}
		if ttftP50 > 0 {
			w.TTFTP50Ms = btIntPtr(ttftP50)
			w.TTFTAvgMs = btIntPtr(ttftP50 + (ttftP95-ttftP50)/3)
		}
		if ttftP95 > 0 {
			w.TTFTP95Ms = btIntPtr(ttftP95)
		}
		if durP50 > 0 {
			w.DurationP50Ms = btIntPtr(durP50)
		}
		if durP95 > 0 {
			w.DurationP95Ms = btIntPtr(durP95)
		}
		return w
	}
	return makeWin(1), makeWin(3), makeWin(8)
}

// -----------------------------------------------------------------------------
// Scenario 1: Head Clustering & Steep Tail Separation (12-Account Pool)
// -----------------------------------------------------------------------------

func TestBacktestScenario1_HeadClusteringAndSteepTailSeparation(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.DefaultConfig().Thresholds
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	freshProbeAt := now.Add(-20 * time.Minute)

	type chanSpec struct {
		id         int64
		name       string
		shortReq   int64
		e429       int64
		e5xx       int64
		eTimeout   int64
		eAuth      int64
		ttftP50    int
		ttftP95    int
		durP50     int
		durP95     int
		probeMs    int64
		rateLimNow bool
	}

	specs := []chanSpec{
		// Tier-1 Head Champions (expected S >= 92 -> P1)
		{1, "ch-01-elite-a", 100, 0, 0, 0, 0, 800, 1400, 4000, 7500, 1100, false},
		{2, "ch-02-elite-b", 90, 0, 0, 0, 0, 1100, 2100, 5200, 9600, 1600, false},
		{3, "ch-03-elite-c", 85, 1, 0, 0, 0, 1500, 2900, 6800, 12500, 2200, false},
		// Tier-2 Head Strong (expected 85 <= S < 92 -> P6)
		{4, "ch-04-strong-a", 80, 2, 0, 0, 0, 2600, 5600, 11000, 21000, 3800, false},
		{5, "ch-05-strong-b", 75, 3, 1, 0, 0, 3200, 7200, 14000, 26000, 4800, false},
		// Tier-3 Head Acceptable (expected 80 <= S < 85 -> P15)
		{6, "ch-06-good-border", 70, 5, 1, 0, 0, 4400, 10200, 19000, 38000, 7600, false},
		// Upper-Mid / Borderline Transition (70 <= S < 80)
		{7, "ch-07-mild-warn", 60, 5, 2, 0, 0, 5200, 12800, 24000, 52000, 9500, false},
		// Degraded Tail Accounts (expected S < 70 -> P in [300..1000])
		{8, "ch-08-degraded-slow", 60, 6, 3, 1, 0, 6800, 18500, 32000, 72000, 14500, false},
		{9, "ch-09-degraded-429", 60, 10, 4, 2, 0, 7800, 21500, 38000, 82000, 17500, false},
		{10, "ch-10-severe-5xx", 60, 5, 10, 4, 0, 9200, 25000, 44000, 95000, 21000, false},
		{11, "ch-11-rate-limited", 50, 10, 6, 3, 0, 10500, 28000, 48000, 105000, 24000, true},
		{12, "ch-12-auth-broken", 40, 0, 2, 0, 4, 4500, 12000, 22000, 48000, 10000, false},
	}

	type row struct {
		name  string
		score float64
		prio  int
	}
	results := make([]row, 0, len(specs))

	minHeadP, maxHeadP := 1001, 0
	headCount := 0
	minDegradedP, maxDegradedP := 1001, 0
	degradedCount := 0
	p1Count, p6Count, p15Count := 0, 0, 0

	t.Logf("=== Scenario 1: 12-Account Pool Head Clustering & Tail Separation ===")
	t.Logf("%-20s | %7s | %4s | %-10s", "Account", "Score", "Prio", "Band")

	for _, sp := range specs {
		acc := btMakeActiveAccount(sp.id, sp.name, "openai", 50)
		if sp.rateLimNow {
			rl := now.Add(20 * time.Minute)
			acc.RateLimitResetAt = &rl
		}
		sw, mw, lw := btMakeUniformWindows(sp.shortReq, sp.e429, sp.e5xx, sp.eTimeout, sp.eAuth, sp.ttftP50, sp.ttftP95, sp.durP50, sp.durP95)
		out, _ := EvaluateAccount(AccountEvalInput{
			Account:                  acc,
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    sw,
			Medium:                   mw,
			Long:                     lw,
			Latency: LatencySignal{
				LatestLatencyMs: btInt64Ptr(sp.probeMs),
				LatestStatus:    "success",
				LatestTestedAt:  &freshProbeAt,
				Source:          LatencySourceScheduledTest,
			},
		}, AccountScoringState{}, cfg, now)

		p := MapScoreToPriority(out.DynamicScore, cfg.Curve)
		band := "mid"
		if out.DynamicScore >= 80.0 {
			band = "HEAD"
			headCount++
			if p < minHeadP {
				minHeadP = p
			}
			if p > maxHeadP {
				maxHeadP = p
			}
			switch p {
			case 1:
				p1Count++
			case 6:
				p6Count++
			case 15:
				p15Count++
			}
		} else if out.DynamicScore < 70.0 {
			band = "DEGRADED"
			degradedCount++
			if p < minDegradedP {
				minDegradedP = p
			}
			if p > maxDegradedP {
				maxDegradedP = p
			}
		}

		results = append(results, row{name: sp.name, score: out.DynamicScore, prio: p})
		t.Logf("%-20s | %7.2f | P%-3d | %-10s", sp.name, out.DynamicScore, p, band)
	}

	// Verify pool spans top (~95+) down to broken (<=15).
	if results[0].score < 94.0 {
		t.Fatalf("expected top champion score >= 94, got %.2f", results[0].score)
	}
	if results[len(results)-1].score > 16.0 {
		t.Fatalf("expected auth-broken bottom account score <= 16, got %.2f", results[len(results)-1].score)
	}
	if headCount < 5 {
		t.Fatalf("expected at least 5 head accounts (S>=80), got %d", headCount)
	}
	if degradedCount < 4 {
		t.Fatalf("expected at least 4 degraded accounts (S<70), got %d", degradedCount)
	}

	// Verify all S>=80 accounts cluster tightly in [1..20] with flat-top sharing at P1/P6/P15.
	if minHeadP < 1 || maxHeadP > 20 {
		t.Fatalf("head accounts must lie in [1..20], got [%d..%d]", minHeadP, maxHeadP)
	}
	if p1Count < 2 {
		t.Fatalf("expected >= 2 top channels sharing flat-top P1 for equal load balancing, got %d", p1Count)
	}
	if p6Count < 1 || p15Count < 1 {
		t.Fatalf("expected tiered head buckets P6 and P15 to be populated, got P1=%d P6=%d P15=%d", p1Count, p6Count, p15Count)
	}

	// Verify all degraded accounts (S<70) separate steeply into [300..1000].
	if minDegradedP < 300 || maxDegradedP > 1000 {
		t.Fatalf("degraded accounts (S<70) must separate into [300..1000], got [%d..%d]", minDegradedP, maxDegradedP)
	}

	intraHeadSpread := maxHeadP - minHeadP
	headToDegradedGap := minDegradedP - maxHeadP
	t.Logf("Summary: headCount=%d P=[%d..%d] (intraSpread=%d, P1=%d P6=%d P15=%d) | degradedCount=%d P=[%d..%d] | headToDegradedGap=%d",
		headCount, minHeadP, maxHeadP, intraHeadSpread, p1Count, p6Count, p15Count, degradedCount, minDegradedP, maxDegradedP, headToDegradedGap)

	if intraHeadSpread > 19 {
		t.Fatalf("expected intra-head priority spread <= 19, got %d", intraHeadSpread)
	}
	if headToDegradedGap <= intraHeadSpread*10 {
		t.Fatalf("expected head-to-degraded separation (%d) to be dramatically larger than intra-head spread (%d)",
			headToDegradedGap, intraHeadSpread)
	}

	// Verify strict monotonicity across every pair in the 12-account pool.
	for i := 0; i < len(results); i++ {
		for j := 0; j < len(results); j++ {
			if results[i].score > results[j].score && results[i].prio > results[j].prio {
				t.Fatalf("monotonicity violation: %s (S=%.2f, P=%d) vs %s (S=%.2f, P=%d)",
					results[i].name, results[i].score, results[i].prio,
					results[j].name, results[j].score, results[j].prio)
			}
		}
	}
}

// -----------------------------------------------------------------------------
// Scenario 2: Sparse / Missing / Stale LatencyMS Robustness
// -----------------------------------------------------------------------------

func TestBacktestScenario2_SparseMissingAndStaleLatencyRobustness(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.DefaultConfig().Thresholds
	now := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)

	healthyS, healthyM, healthyL := btMakeUniformWindows(60, 0, 0, 0, 0, 420, 780, 1900, 3200)

	// 2A: Healthy online account with ZERO LatencyMS tests -> head band (S>=85, P<=6), ZERO false-kill.
	outZero, _ := EvaluateAccount(AccountEvalInput{
		Account:                  btMakeActiveAccount(101, "healthy-no-probe", "openai", 50),
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               baseTh,
		Short:                    healthyS,
		Medium:                   healthyM,
		Long:                     healthyL,
		Latency:                  LatencySignal{}, // ZERO LatencyMS
	}, AccountScoringState{}, cfg, now)
	pZero := MapScoreToPriority(outZero.DynamicScore, cfg.Curve)
	t.Logf("2A Zero LatencyMS: S=%.2f P=%d source=%s probeW=%.4f freshness=%.4f",
		outZero.DynamicScore, pZero, outZero.LatencySource, outZero.Breakdown.ProbeWeightEff, outZero.Breakdown.LatencyFreshness)
	if outZero.DynamicScore < 85.0 || pZero > 6 {
		t.Fatalf("2A failed: healthy account with zero LatencyMS must stay in head (S>=85, P<=6), got S=%.2f P=%d", outZero.DynamicScore, pZero)
	}
	if outZero.Breakdown.ProbeWeightEff != 0 {
		t.Fatalf("2A failed: expected ProbeWeightEff=0, got %.4f", outZero.Breakdown.ProbeWeightEff)
	}

	// 2B: Healthy online account with 72h stale slow LatencyMS (9000ms) -> freshness decays to 0, stays in head band!
	stale72h := now.Add(-72 * time.Hour)
	outStale, _ := EvaluateAccount(AccountEvalInput{
		Account:                  btMakeActiveAccount(102, "healthy-stale-72h-slow", "openai", 50),
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               baseTh,
		Short:                    healthyS,
		Medium:                   healthyM,
		Long:                     healthyL,
		Latency: LatencySignal{
			LatestLatencyMs: btInt64Ptr(9000),
			LatestStatus:    "success",
			LatestTestedAt:  &stale72h,
			Source:          LatencySourceScheduledTest,
		},
	}, AccountScoringState{}, cfg, now)
	pStale := MapScoreToPriority(outStale.DynamicScore, cfg.Curve)
	t.Logf("2B 72h Stale 9000ms: S=%.2f P=%d freshness=%.4f probeW=%.4f",
		outStale.DynamicScore, pStale, outStale.Breakdown.LatencyFreshness, outStale.Breakdown.ProbeWeightEff)
	if outStale.Breakdown.LatencyFreshness != 0 {
		t.Fatalf("2B failed: 72h stale LatencyMS (>MaxAgeHours=48h) must have freshness=0, got %.4f", outStale.Breakdown.LatencyFreshness)
	}
	if outStale.DynamicScore < 85.0 || pStale > 6 {
		t.Fatalf("2B failed: 72h stale slow probe must not drag healthy account out of head, got S=%.2f P=%d", outStale.DynamicScore, pStale)
	}
	if math.Abs(outStale.DynamicScore-outZero.DynamicScore) > 0.01 {
		t.Fatalf("2B failed: 72h expired probe score (%.2f) should equal zero-probe score (%.2f)", outStale.DynamicScore, outZero.DynamicScore)
	}

	// 2C: Online-degraded account (~20% error rate, TTFT P95 22000ms) with 10h old good LatencyMS (450ms) -> drops into tail!
	age10h := now.Add(-10 * time.Hour)
	degS, degM, degL := btMakeUniformWindows(50, 3, 5, 2, 0, 6800, 22000, 32000, 75000) // 10/50 = 20% errors
	outDeg, _ := EvaluateAccount(AccountEvalInput{
		Account:                  btMakeActiveAccount(103, "online-degraded-good-old-probe", "openai", 6),
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               baseTh,
		Short:                    degS,
		Medium:                   degM,
		Long:                     degL,
		Latency: LatencySignal{
			LatestLatencyMs: btInt64Ptr(450),
			LatestStatus:    "success",
			LatestTestedAt:  &age10h,
			Source:          LatencySourceScheduledTest,
		},
	}, AccountScoringState{}, cfg, now)
	pDeg := MapScoreToPriority(outDeg.DynamicScore, cfg.Curve)
	t.Logf("2C Online Degraded + 10h Good 450ms: S=%.2f P=%d freshness=%.4f probeW=%.4f relS=%.2f ttftS=%.2f",
		outDeg.DynamicScore, pDeg, outDeg.Breakdown.LatencyFreshness, outDeg.Breakdown.ProbeWeightEff,
		outDeg.Breakdown.ReliabilityScore, outDeg.Breakdown.TTFTScore)
	if outDeg.DynamicScore >= 55.0 || pDeg < 500 {
		t.Fatalf("2C failed: online-degraded account must drop rapidly into tail (S<55, P>=500) despite 10h old good probe, got S=%.2f P=%d",
			outDeg.DynamicScore, pDeg)
	}

	// 2D: Recent failed scheduled tests (401 auth vs 502 non-auth) + automatic recovery once >=2 online successes arrive.
	recentFailAt := now.Add(-10 * time.Minute)
	smallOnlineS, smallOnlineM, smallOnlineL := btMakeUniformWindows(10, 0, 0, 0, 0, 450, 800, 2000, 3400)

	// 2D-1: 401 auth probe failure -> hard cap <= 15, fatal.
	outAuthFail, _ := EvaluateAccount(AccountEvalInput{
		Account:                  btMakeActiveAccount(104, "probe-fail-401", "openai", 4),
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               baseTh,
		Short:                    smallOnlineS,
		Medium:                   smallOnlineM,
		Long:                     smallOnlineL,
		Latency: LatencySignal{
			LatestStatus:          "failed",
			LatestErrorMessage:    "HTTP 401 unauthorized: invalid_api_key",
			LatestTestedAt:        &recentFailAt,
			Source:                LatencySourceScheduledTest,
			OnlineSuccessPostTest: 0,
		},
	}, AccountScoringState{}, cfg, now)
	pAuthFail := MapScoreToPriority(outAuthFail.DynamicScore, cfg.Curve)
	t.Logf("2D-1 Recent 401 Probe Fail: S=%.2f P=%d fatal=%v hardCap=%v reasons=%v",
		outAuthFail.DynamicScore, pAuthFail, outAuthFail.IsFatal, outAuthFail.Breakdown.HardCap, outAuthFail.Reasons)
	if outAuthFail.DynamicScore > 15.0 || !outAuthFail.IsFatal {
		t.Fatalf("2D-1 failed: 401 probe failure must hard-cap <= 15 and IsFatal=true, got S=%.2f fatal=%v",
			outAuthFail.DynamicScore, outAuthFail.IsFatal)
	}

	// 2D-2: 502 non-auth probe failure (0 post-test successes) -> soft cap <= 55, non-fatal.
	out502Fail, _ := EvaluateAccount(AccountEvalInput{
		Account:                  btMakeActiveAccount(105, "probe-fail-502", "openai", 4),
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               baseTh,
		Short:                    smallOnlineS,
		Medium:                   smallOnlineM,
		Long:                     smallOnlineL,
		Latency: LatencySignal{
			LatestStatus:          "failed",
			LatestErrorMessage:    "HTTP 502 bad gateway upstream timeout",
			LatestTestedAt:        &recentFailAt,
			Source:                LatencySourceScheduledTest,
			OnlineSuccessPostTest: 0,
		},
	}, AccountScoringState{}, cfg, now)
	p502Fail := MapScoreToPriority(out502Fail.DynamicScore, cfg.Curve)
	t.Logf("2D-2 Recent 502 Probe Fail (0 post-ok): S=%.2f P=%d fatal=%v hardCap=%v reasons=%v",
		out502Fail.DynamicScore, p502Fail, out502Fail.IsFatal, out502Fail.Breakdown.HardCap, out502Fail.Reasons)
	if out502Fail.DynamicScore > 55.0 || out502Fail.IsFatal {
		t.Fatalf("2D-2 failed: 502 probe failure must soft-cap <= 55 and IsFatal=false, got S=%.2f fatal=%v",
			out502Fail.DynamicScore, out502Fail.IsFatal)
	}

	// 2D-3: Same 502 probe failure AFTER >= 2 online successes arrive -> cap automatically lifts!
	out502Rec, _ := EvaluateAccount(AccountEvalInput{
		Account:                  btMakeActiveAccount(105, "probe-fail-502-recovered", "openai", 50),
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               baseTh,
		Short:                    healthyS,
		Medium:                   healthyM,
		Long:                     healthyL,
		Latency: LatencySignal{
			LatestStatus:          "failed",
			LatestErrorMessage:    "HTTP 502 bad gateway upstream timeout",
			LatestTestedAt:        &recentFailAt,
			Source:                LatencySourceScheduledTest,
			OnlineSuccessPostTest: 2,
		},
	}, AccountScoringState{}, cfg, now)
	p502Rec := MapScoreToPriority(out502Rec.DynamicScore, cfg.Curve)
	t.Logf("2D-3 502 Probe Fail + 2 Post-Test Online Successes: S=%.2f P=%d hardCap=%v reasons=%v",
		out502Rec.DynamicScore, p502Rec, out502Rec.Breakdown.HardCap, out502Rec.Reasons)
	if out502Rec.Breakdown.HardCap != nil {
		t.Fatalf("2D-3 failed: expected soft cap to lift after 2 online successes, still got cap=%v", *out502Rec.Breakdown.HardCap)
	}
	if out502Rec.DynamicScore <= 70.0 {
		t.Fatalf("2D-3 failed: expected score to recover above 70 once cap lifted, got %.2f", out502Rec.DynamicScore)
	}
}

// -----------------------------------------------------------------------------
// Scenario 3: Multi-Tick Anti-Flap Hysteresis & Anti-Starvation Recovery
// -----------------------------------------------------------------------------

func TestBacktestScenario3_MultiTickAntiFlapAndAntiStarvationRecovery(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.DefaultConfig().Thresholds
	t0 := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)

	acc := btMakeActiveAccount(201, "lifecycle-channel", "anthropic", 1)
	state := AccountScoringState{}
	currP := 1

	stepTick := func(label string, at time.Time, sw, mw, lw WindowTelemetry, overloaded bool) (AccountEvalOutput, HysteresisOutput) {
		a := acc
		a.Priority = currP
		if overloaded {
			ov := at.Add(10 * time.Minute)
			a.OverloadUntil = &ov
		}
		prevEMA := state.EMAScore
		hasPrevEMA := state.HasEMA

		evalOut, nextEvalState := EvaluateAccount(AccountEvalInput{
			Account:                  a,
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    sw,
			Medium:                   mw,
			Long:                     lw,
		}, state, cfg, at)

		targetRaw := MapScoreToPriorityWithState(evalOut.DynamicScore, currP, cfg.Curve)
		hystOut, nextState := ApplyHysteresis(HysteresisInput{
			AccountID:            a.ID,
			CurrentPriority:      currP,
			TargetPriorityRaw:    targetRaw,
			DynamicScore:         evalOut.DynamicScore,
			PrevEMAScore:         prevEMA,
			HasPrevEMA:           hasPrevEMA,
			IsFatal:              evalOut.IsFatal,
			AccountRuntimeStatus: a.Status,
			Schedulable:          a.Schedulable,
			IsOverloadedNow:      overloaded,
			ShortWindowRequests:  sw.TotalRequests(),
			ProbeBudgetRemaining: cfg.AntiStarvation.ProbeBudgetPerHour,
		}, nextEvalState, cfg, at)

		state = nextState
		currP = hystOut.ProjectedPriority
		t.Logf("%-28s | t+%3dm | rawS=%5.2f emaS=%5.2f | tgtP=%3d -> projP=%3d | action=%-13s status=%-16s probe=%v",
			label, int(at.Sub(t0).Minutes()), evalOut.RawScore, evalOut.EMAScore,
			targetRaw, hystOut.ProjectedPriority, hystOut.PriorityAction, hystOut.HysteresisStatus, hystOut.ProbeRecommended)
		return evalOut, hystOut
	}

	// Tick 0 (t=0m): Healthy steady state -> P1.
	hS, hM, hL := btMakeUniformWindows(80, 0, 0, 0, 0, 320, 520, 1600, 2600)
	e0, hy0 := stepTick("Tick0: Healthy Baseline", t0, hS, hM, hL, false)
	if e0.DynamicScore < 92.0 || hy0.ProjectedPriority != 1 {
		t.Fatalf("Tick0 expected healthy P1 (S>=92), got S=%.2f P=%d", e0.DynamicScore, hy0.ProjectedPriority)
	}

	// Tick 1 (t=2m): Single transient minor blip (1x 429 out of 80 + slight TTFT bump) -> MUST NOT flap out of P1!
	blipS, blipM, blipL := btMakeUniformWindows(80, 1, 0, 0, 0, 480, 920, 2200, 3800)
	_, hy1 := stepTick("Tick1: Transient Blip", t0.Add(2*time.Minute), blipS, blipM, blipL, false)
	if hy1.Changed || hy1.ProjectedPriority != 1 {
		t.Fatalf("Tick1 anti-flap failed: transient blip should keep P1 unchanged, got P=%d changed=%v status=%s",
			hy1.ProjectedPriority, hy1.Changed, hy1.HysteresisStatus)
	}

	// Tick 2 (t=4m): Severe peak outage (heavy 5xx/timeout + 36000ms TTFT + overloaded) -> emergency bypass isolates to tail >= 750!
	outageS, outageM, outageL := btMakeUniformWindows(50, 4, 18, 12, 0, 12000, 36000, 45000, 110000)
	e2, hy2 := stepTick("Tick2: Severe Peak Outage", t0.Add(4*time.Minute), outageS, outageM, outageL, true)
	if hy2.HysteresisStatus != HysteresisEmergencyBypass {
		t.Fatalf("Tick2 expected emergency_bypass, got %s (drop=%.2f)", hy2.HysteresisStatus, e2.ScoreDropFromPrev)
	}
	if hy2.ProjectedPriority < 750 {
		t.Fatalf("Tick2 expected immediate tail isolation P>=750, got P=%d (S=%.2f)", hy2.ProjectedPriority, e2.DynamicScore)
	}
	tailP := hy2.ProjectedPriority

	// Tick 3 (t=20m): Idle in tail for 16m (< 30m anti-starvation wait), outage cleared -> stays in tail without premature probe.
	emptyW := WindowTelemetry{}
	_, hy3 := stepTick("Tick3: Idle Tail 16m (<30m)", t0.Add(20*time.Minute), emptyW, outageM, outageL, false)
	if hy3.ProbeRecommended || hy3.HysteresisStatus == HysteresisStarvationProbe {
		t.Fatalf("Tick3 failed: should NOT trigger anti-starvation before 30m cooldown, got status=%s probe=%v",
			hy3.HysteresisStatus, hy3.ProbeRecommended)
	}
	if hy3.ProjectedPriority < 500 {
		t.Fatalf("Tick3 failed: account should remain isolated in tail (>=500) while outage history persists, got P=%d", hy3.ProjectedPriority)
	}

	// Tick 4 (t=36m, > 30m idle in tail): Anti-starvation triggers bounded probe recovery (step <= MaxStepUp=150, ProbeRecommended=true)!
	// Keep stale bad long-window history so raw target remains in tail (>180), proving anti-starvation actively breaks starvation!
	prevBeforeProbe := currP
	_, hy4 := stepTick("Tick4: Starvation Trigger", t0.Add(36*time.Minute), emptyW, emptyW, outageL, false)
	if hy4.HysteresisStatus != HysteresisStarvationProbe || hy4.PriorityAction != PriorityActionProbeRecover || !hy4.ProbeRecommended {
		t.Fatalf("Tick4 failed: expected starvation_probe + probe_recover + ProbeRecommended=true, got status=%s action=%s probe=%v",
			hy4.HysteresisStatus, hy4.PriorityAction, hy4.ProbeRecommended)
	}
	if prevBeforeProbe-hy4.ProjectedPriority > cfg.Hysteresis.MaxStepUp || hy4.ProjectedPriority >= prevBeforeProbe {
		t.Fatalf("Tick4 failed: expected bounded step-up by <= %d from P=%d, got P=%d",
			cfg.Hysteresis.MaxStepUp, prevBeforeProbe, hy4.ProjectedPriority)
	}

	// Continue anti-starvation steps until ProbePriority (180) is reached (each step >= CooldownSeconds=300s apart).
	tickTime := t0.Add(36 * time.Minute)
	reachedProbeBand := currP == cfg.AntiStarvation.ProbePriority
	for step := 1; step <= 8 && !reachedProbeBand; step++ {
		tickTime = tickTime.Add(6 * time.Minute)
		prevP := currP
		_, hyStep := stepTick(fmt.Sprintf("Tick4+%d: Probe Step", step), tickTime, emptyW, emptyW, outageL, false)
		if prevP-hyStep.ProjectedPriority > cfg.Hysteresis.MaxStepUp {
			t.Fatalf("probe step exceeded MaxStepUp=%d: %d -> %d", cfg.Hysteresis.MaxStepUp, prevP, hyStep.ProjectedPriority)
		}
		if currP == cfg.AntiStarvation.ProbePriority {
			reachedProbeBand = true
		}
	}
	if !reachedProbeBand {
		t.Fatalf("expected anti-starvation recovery to reach ProbePriority=%d, stuck at P=%d (tail was P=%d)",
			cfg.AntiStarvation.ProbePriority, currP, tailP)
	}

	// Healthy traffic resumes at ProbePriority=180 -> EMA cautiously climbs & MaxStepUp=150 smoothly returns to head band (P<=15)!
	for rStep := 1; rStep <= 7; rStep++ {
		tickTime = tickTime.Add(6 * time.Minute)
		prevP := currP
		_, hyRec := stepTick(fmt.Sprintf("TickRec-%d: Healthy Resume", rStep), tickTime, hS, hM, hL, false)
		if prevP-hyRec.ProjectedPriority > cfg.Hysteresis.MaxStepUp {
			t.Fatalf("recovery promotion exceeded MaxStepUp=%d: %d -> %d", cfg.Hysteresis.MaxStepUp, prevP, hyRec.ProjectedPriority)
		}
	}
	if currP > 15 {
		t.Fatalf("expected smooth recovery back into head band (P<=15) after healthy traffic resumes, got P=%d", currP)
	}
}

// -----------------------------------------------------------------------------
// Scenario 4: Full-Day Multi-Period Evaluation & Boss Recharge Decisions (7 Channels)
// -----------------------------------------------------------------------------

func TestBacktestScenario4_FullDayMultiPeriodAndRechargeDecisions(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	dayStart := time.Date(2026, 11, 23, 0, 0, 0, 0, loc)
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(30 * time.Minute) // Finalized full calendar day

	cfg := telemetry.DefaultConfig()

	accounts := []telemetry.AccountRuntimeRow{
		btMakeActiveAccount(1, "1-all-day-champion", "openai", 1),
		btMakeActiveAccount(2, "2-solid-maintainer", "openai", 4),
		btMakeActiveAccount(3, "3-night-good-evening-collapse", "openai", 8),
		btMakeActiveAccount(4, "4-silent-failover-bleeder", "openai", 4),
		{ID: 5, Name: "5-auth-broken-dying", Platform: "openai", Type: "apikey", Status: "error", Schedulable: false, Priority: 90},
		btMakeActiveAccount(6, "6-healthy-unused-backup", "openai", 10),
		{ID: 7, Name: "7-manually-disabled", Platform: "openai", Type: "apikey", Status: "disabled", Schedulable: false, Priority: 50},
	}

	hourlyUsage := make(map[int64][]HourlyUsageRow)
	hourlyErrors := make(map[int64][]HourlyErrorRow)

	addHour := func(aid int64, h int, ok int64, ttftP50, ttftP95 int, vis5xx, rec5xx, vis429, rec429, visAuth int64) {
		if ok > 0 {
			hourlyUsage[aid] = append(hourlyUsage[aid], HourlyUsageRow{
				AccountID:       aid,
				HourIdx:         h,
				SuccessCount:    ok,
				TTFTSampleCount: ok,
				TTFTAvgMs:       btIntPtr(ttftP50 + (ttftP95-ttftP50)/3),
				TTFTP50Ms:       btIntPtr(ttftP50),
				TTFTP95Ms:       btIntPtr(ttftP95),
				DurationP50Ms:   btIntPtr(ttftP50 * 4),
				DurationP95Ms:   btIntPtr(ttftP95 * 4),
			})
		}
		errTot := vis5xx + rec5xx + vis429 + rec429 + visAuth
		if errTot > 0 {
			hourlyErrors[aid] = append(hourlyErrors[aid], HourlyErrorRow{
				AccountID:               aid,
				HourIdx:                 h,
				ErrorCount:              errTot,
				RecoveredFailoverCount:  rec5xx + rec429,
				ClientVisibleErrorCount: vis5xx + vis429 + visAuth,
				Error5xxCount:           vis5xx + rec5xx,
				Error429Count:           vis429 + rec429,
				ErrorAuthCount:          visAuth,
			})
		}
	}

	for h := 0; h < 24; h++ {
		// 1. All-Day Champion: 25 req/h across all 24h (600 total), fast 360/620ms TTFT, 0 errors.
		addHour(1, h, 25, 360, 620, 0, 0, 0, 0, 0)

		// 2. Solid Maintainer: 20 req/h across all 24h (480 total), ~1.7% 429 + moderate 6200/16500ms TTFT (>15s strong_topup gate) -> Grade A maintain.
		var m429 int64
		if h%3 == 0 {
			m429 = 1
		}
		addHour(2, h, 20-m429, 6200, 16500, 0, 0, m429, 0, 0)

		// 3. Night-Good / Evening-Peak Collapse: spotless 00-17, collapses 18-23 (high 5xx + 429 + 5800ms TTFT).
		if h < 18 {
			addHour(3, h, 15, 380, 680, 0, 0, 0, 0, 0)
		} else {
			addHour(3, h, 10, 2400, 5800, 4, 0, 4, 0, 0) // 8/18 = 44% error in evening peak!
		}

		// 4. Silent Failover Bleeder: 0 client-visible errors, but 4 recovered failover 5xx/429 per hour out of 20 (~20% bleed).
		addHour(4, h, 16, 650, 1300, 0, 2, 0, 2, 0)

		// 5. Auth-Broken Dying: auth 401 errors across peak hours + status=error.
		if h >= 10 && h < 18 {
			addHour(5, h, 2, 900, 2100, 1, 0, 0, 0, 3)
		}
	}

	// 6. Healthy Unused Backup: only 5 requests total, 0% errors, super fast TTFT.
	addHour(6, 14, 5, 300, 480, 0, 0, 0, 0, 0)

	// 7. Manually Disabled: 0 requests, status="disabled".

	report := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-23",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               cfg,
		Accounts:             accounts,
		HourlyUsage:          hourlyUsage,
		HourlyErrors:         hourlyErrors,
	})

	byID := make(map[int64]DailyAccountReport, len(report.Accounts))
	t.Logf("=== Scenario 4: Full-Day 7-Channel Boss Recharge Decisions ===")
	t.Logf("%-30s | %-4s | %-6s | %-18s | %-14s | peakDeg | bleedMask",
		"Account", "Rank", "Score", "Tier", "Label")
	for _, rep := range report.Accounts {
		byID[rep.AccountID] = rep
		rankStr := "-"
		if rep.RankOverall != nil {
			rankStr = fmt.Sprintf("#%d", *rep.RankOverall)
		}
		scoreStr := "-"
		if rep.DailyScore != nil {
			scoreStr = fmt.Sprintf("%.2f", *rep.DailyScore)
		}
		t.Logf("%-30s | %-4s | %-6s | %-18s | %-14s | %-7v | %-9v | reasons=%v",
			rep.Name, rankStr, scoreStr, rep.RechargeRecommendation.Tier, rep.RechargeRecommendation.Label,
			rep.Stability.PeakHourDegradation, rep.AnomalyAttribution.FailoverBleedMasked, rep.RechargeRecommendation.Reasons)
	}

	// 1. All-Day Champion -> strong_topup (强烈推荐加仓), Rank #1.
	r1 := byID[1]
	if r1.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("Channel 1 expected strong_topup, got %s (score=%v reasons=%v)", r1.RechargeRecommendation.Tier, r1.DailyScore, r1.RechargeRecommendation.Reasons)
	}
	if r1.RankOverall == nil || *r1.RankOverall != 1 {
		t.Fatalf("Channel 1 expected RankOverall=1, got %v", r1.RankOverall)
	}

	// 2. Solid Maintainer -> maintain (正常维持).
	r2 := byID[2]
	if r2.RechargeRecommendation.Tier != RechargeTierMaintain {
		t.Fatalf("Channel 2 expected maintain, got %s (score=%v reasons=%v)", r2.RechargeRecommendation.Tier, r2.DailyScore, r2.RechargeRecommendation.Reasons)
	}

	// 3. Night-Good / Evening-Peak Collapse -> evening peak veto prevents strong_topup / maintain.
	r3 := byID[3]
	if !r3.Stability.PeakHourDegradation {
		t.Fatalf("Channel 3 expected PeakHourDegradation=true (peakDrop=%.2f)", r3.Stability.PeakDropScore)
	}
	if r3.RechargeRecommendation.Tier != RechargeTierReduceObserve && r3.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Fatalf("Channel 3 evening peak veto failed: expected reduce_observe or stop_topup, got %s (reasons=%v)",
			r3.RechargeRecommendation.Tier, r3.RechargeRecommendation.Reasons)
	}

	// 4. Silent Failover Bleeder -> flagged & penalized cleanly (0 visible errors, high recovered failover rate).
	r4 := byID[4]
	if r4.Totals.ClientVisibleErrorCount != 0 || r4.Totals.RecoveredFailoverCount <= 0 {
		t.Fatalf("Channel 4 setup mismatch: visible=%d recovered=%d", r4.Totals.ClientVisibleErrorCount, r4.Totals.RecoveredFailoverCount)
	}
	if !r4.AnomalyAttribution.FailoverBleedMasked {
		t.Fatalf("Channel 4 expected FailoverBleedMasked=true, got false (bleedRate=%v)", r4.Totals.FailoverBleedRatePct)
	}
	if r4.RechargeRecommendation.Tier == RechargeTierStrongTopup {
		t.Fatalf("Channel 4 silent failover bleeder must NEVER receive strong_topup, got %s", r4.RechargeRecommendation.Tier)
	}

	// 5. Auth-Broken Dying -> stop_topup (建议停充).
	r5 := byID[5]
	if r5.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Fatalf("Channel 5 expected stop_topup, got %s (reasons=%v)", r5.RechargeRecommendation.Tier, r5.RechargeRecommendation.Reasons)
	}

	// 6. Healthy Unused Backup (5 reqs, 0% err) -> insufficient_data (NEVER stop_topup!).
	r6 := byID[6]
	if r6.RechargeRecommendation.Tier != RechargeTierInsufficientData {
		t.Fatalf("Channel 6 expected insufficient_data (NEVER stop_topup), got %s", r6.RechargeRecommendation.Tier)
	}

	// 7. Manually Disabled -> excluded_disabled.
	r7 := byID[7]
	if r7.RechargeRecommendation.Tier != RechargeTierExcludedDisabled {
		t.Fatalf("Channel 7 expected excluded_disabled, got %s", r7.RechargeRecommendation.Tier)
	}

	// Verify report structure invariants.
	if len(report.PeriodSummary) != 4 {
		t.Fatalf("expected 4 operational periods, got %d", len(report.PeriodSummary))
	}
	if !report.IsFinalized || report.IsPartialDay {
		t.Fatalf("expected finalized full-day report, got finalized=%v partial=%v", report.IsFinalized, report.IsPartialDay)
	}
}
