package scoring

import (
	"math"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func testIntPtr(v int) *int       { return &v }
func testInt64Ptr(v int64) *int64 { return &v }

func baseEvalInput(id int64) AccountEvalInput {
	defCfg := telemetry.DefaultConfig()
	return AccountEvalInput{
		Account: telemetry.AccountRuntimeRow{
			ID:          id,
			Name:        "acct-test",
			Platform:    "anthropic",
			Type:        "oauth",
			Status:      "active",
			Schedulable: true,
			Priority:    50,
		},
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               defCfg.Thresholds,
	}
}

func TestEvaluateAccount_SparseLatencyZeroPenalty(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	healthyWin := func(n int64) WindowTelemetry {
		return WindowTelemetry{
			SuccessCount:    n,
			TTFTSampleCount: n,
			TTFTP50Ms:       testIntPtr(520),
			TTFTP95Ms:       testIntPtr(1200),
			DurationP50Ms:   testIntPtr(4200),
			DurationP95Ms:   testIntPtr(7800),
		}
	}

	// Case 1: Healthy account WITH fresh good scheduled test (900ms, 1h ago).
	inWithFresh := baseEvalInput(101)
	inWithFresh.Short = healthyWin(30)
	inWithFresh.Medium = healthyWin(80)
	inWithFresh.Long = healthyWin(200)
	tested1h := now.Add(-1 * time.Hour)
	inWithFresh.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(900),
		LatestStatus:    "success",
		LatestTestedAt:  &tested1h,
		Source:          LatencySourceScheduledTest,
	}
	outFresh, _ := EvaluateAccount(inWithFresh, AccountScoringState{}, cfg, now)

	// Case 2: Identical healthy account with ZERO scheduled tests (missing LatencyMS).
	inMissing := baseEvalInput(102)
	inMissing.Short = healthyWin(30)
	inMissing.Medium = healthyWin(80)
	inMissing.Long = healthyWin(200)
	outMissing, _ := EvaluateAccount(inMissing, AccountScoringState{}, cfg, now)

	// Case 3: Identical healthy account with stale (>48h) scheduled test.
	inStale := baseEvalInput(103)
	inStale.Short = healthyWin(30)
	inStale.Medium = healthyWin(80)
	inStale.Long = healthyWin(200)
	tested60h := now.Add(-60 * time.Hour)
	inStale.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(900),
		LatestStatus:    "success",
		LatestTestedAt:  &tested60h,
		Source:          LatencySourceScheduledTest,
	}
	outStale, _ := EvaluateAccount(inStale, AccountScoringState{}, cfg, now)

	if outFresh.DynamicScore < 90 {
		t.Fatalf("expected healthy fresh account >= 90, got %.2f", outFresh.DynamicScore)
	}
	if math.Abs(outFresh.DynamicScore-outMissing.DynamicScore) > 1.5 {
		t.Fatalf("missing LatencyMS must NOT penalize healthy account: fresh=%.2f missing=%.2f",
			outFresh.DynamicScore, outMissing.DynamicScore)
	}
	if math.Abs(outMissing.DynamicScore-outStale.DynamicScore) > 0.05 {
		t.Fatalf("stale (>48h) LatencyMS should match missing cleanly: missing=%.2f stale=%.2f",
			outMissing.DynamicScore, outStale.DynamicScore)
	}
	if outStale.Breakdown.LatencyFreshness != 0 || outStale.Breakdown.ProbeWeightEff != 0 {
		t.Fatalf("expected 0 freshness and 0 probe weight past MaxAgeHours, got fresh=%.4f w=%.4f",
			outStale.Breakdown.LatencyFreshness, outStale.Breakdown.ProbeWeightEff)
	}
	if outMissing.LatencySource != LatencySourceDurationProxy {
		t.Fatalf("expected duration_proxy fallback when LatencyMS missing, got %q", outMissing.LatencySource)
	}
	if outMissing.ProbeRecommended {
		t.Fatalf("healthy traffic account lacking LatencyMS should not trigger cold-start probe")
	}

	// Verify effective weights sum to 1.0 in all cases.
	for name, out := range map[string]AccountEvalOutput{"fresh": outFresh, "missing": outMissing, "stale": outStale} {
		b := out.Breakdown
		sum := b.ReliabilityWeightEff + b.TTFTWeightEff + b.ProbeWeightEff + b.DurationWeightEff + b.StabilityWeightEff
		if math.Abs(sum-1.0) > 0.01 {
			t.Fatalf("%s effective weights must sum to 1.0, got %.4f", name, sum)
		}
	}
}

func TestEvaluateAccount_StaleGoodLatencyDoesNotMaskOnlineDegradation(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	in := baseEvalInput(201)
	degradedWin := func(succ, err5xx, errTimeout int64) WindowTelemetry {
		errTot := err5xx + errTimeout
		return WindowTelemetry{
			SuccessCount:            succ,
			ErrorCount:              errTot,
			ClientVisibleErrorCount: errTot,
			Error5xxCount:           err5xx,
			ErrorTimeoutCount:       errTimeout,
			TTFTSampleCount:         succ,
			TTFTP50Ms:               testIntPtr(6500),
			TTFTP95Ms:               testIntPtr(22000),
			DurationP50Ms:           testIntPtr(32000),
			DurationP95Ms:           testIntPtr(75000),
		}
	}
	in.Short = degradedWin(20, 4, 3)   // ~26% error rate, high severity
	in.Medium = degradedWin(60, 10, 6) // ~21% error rate
	in.Long = degradedWin(120, 16, 10)

	// Stale GOOD test from 12h ago (800ms success).
	tested12h := now.Add(-12 * time.Hour)
	in.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(800),
		LatestStatus:    "success",
		LatestTestedAt:  &tested12h,
		Source:          LatencySourceScheduledTest,
	}

	out, _ := EvaluateAccount(in, AccountScoringState{}, cfg, now)
	if out.DynamicScore >= 50.0 {
		t.Fatalf("stale good LatencyMS must NOT mask severe online degradation: got score=%.2f (probeW=%.4f)",
			out.DynamicScore, out.Breakdown.ProbeWeightEff)
	}
	if math.Abs(out.Breakdown.LatencyFreshness-0.25) > 0.01 {
		t.Fatalf("expected 12h freshness (2 half-lives) ~= 0.25, got %.4f", out.Breakdown.LatencyFreshness)
	}
}

func TestEvaluateAccount_FreshProbeFailureTwoLevelCapAndOnlineRecovery(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	tested30m := now.Add(-30 * time.Minute)

	// 1. Fresh NON-AUTH probe failure (0 online traffic) -> soft cap <= 55, non-fatal.
	inNonAuth := baseEvalInput(301)
	inNonAuth.Latency = LatencySignal{
		LatestStatus:       "timeout",
		LatestErrorMessage: "upstream request timeout",
		LatestTestedAt:     &tested30m,
		Source:             LatencySourceScheduledTest,
	}
	outNonAuth, _ := EvaluateAccount(inNonAuth, AccountScoringState{}, cfg, now)
	if outNonAuth.DynamicScore > cfg.Latency.FailCapNonAuth {
		t.Fatalf("fresh non-auth probe failure must cap score <= %.1f, got %.2f",
			cfg.Latency.FailCapNonAuth, outNonAuth.DynamicScore)
	}
	if outNonAuth.IsFatal {
		t.Fatalf("non-auth single probe failure should not mark IsFatal=true")
	}

	// 2. Fresh AUTH probe failure (401/403) -> hard cap <= 15 and IsFatal=true.
	inAuth := baseEvalInput(302)
	inAuth.Latency = LatencySignal{
		LatestStatus:       "failed",
		LatestErrorMessage: "HTTP 401 unauthorized invalid_api_key",
		LatestTestedAt:     &tested30m,
		Source:             LatencySourceScheduledTest,
	}
	outAuth, _ := EvaluateAccount(inAuth, AccountScoringState{}, cfg, now)
	if outAuth.DynamicScore > cfg.Latency.FailCapAuth {
		t.Fatalf("fresh auth probe failure must cap score <= %.1f, got %.2f",
			cfg.Latency.FailCapAuth, outAuth.DynamicScore)
	}
	if !outAuth.IsFatal {
		t.Fatalf("auth probe failure must set IsFatal=true")
	}

	// 3. Auto-lifted when >= 2 online successes occur after the failed test.
	inRecovered := baseEvalInput(303)
	inRecovered.Short = WindowTelemetry{
		SuccessCount:    10,
		TTFTSampleCount: 10,
		TTFTP50Ms:       testIntPtr(500),
		TTFTP95Ms:       testIntPtr(1100),
		DurationP50Ms:   testIntPtr(3500),
		DurationP95Ms:   testIntPtr(6000),
	}
	inRecovered.Medium = inRecovered.Short
	inRecovered.Long = inRecovered.Short
	inRecovered.Latency = LatencySignal{
		LatestStatus:          "timeout",
		LatestErrorMessage:    "upstream timeout",
		LatestTestedAt:        &tested30m,
		Source:                LatencySourceScheduledTest,
		OnlineSuccessPostTest: 3,
	}
	outRecovered, _ := EvaluateAccount(inRecovered, AccountScoringState{}, cfg, now)
	if outRecovered.Breakdown.HardCap != nil {
		t.Fatalf("probe fail cap should be lifted after >=2 post-test online successes, got cap=%.2f",
			*outRecovered.Breakdown.HardCap)
	}
	if outRecovered.DynamicScore <= 65.0 {
		t.Fatalf("recovered account should score cleanly above 65, got %.2f", outRecovered.DynamicScore)
	}
}

func TestEvaluateAccount_NonStreamingWeightRedistribution(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	in := baseEvalInput(401)
	nonStreamWin := WindowTelemetry{
		SuccessCount:    60,
		TTFTSampleCount: 0, // Pure non-streaming / image account
		DurationP50Ms:   testIntPtr(4500),
		DurationP95Ms:   testIntPtr(7500),
	}
	in.Short = nonStreamWin
	in.Medium = nonStreamWin
	in.Long = nonStreamWin

	out, _ := EvaluateAccount(in, AccountScoringState{}, cfg, now)
	if out.Breakdown.TTFTAvailable {
		t.Fatalf("expected TTFTAvailable=false for pure non-streaming account")
	}
	if out.Breakdown.TTFTWeightEff != 0 {
		t.Fatalf("expected TTFTWeightEff=0, got %.4f", out.Breakdown.TTFTWeightEff)
	}
	if !out.Breakdown.StabilityAvailable {
		t.Fatalf("expected StabilityAvailable=true via duration fallback")
	}
	if out.DynamicScore < 85.0 {
		t.Fatalf("pure non-streaming healthy account must not be penalized, got %.2f", out.DynamicScore)
	}
}

func TestEvaluateAccount_ColdStartAndFatalBypassOfBayesShrinkage(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	// Cold start: 0 online traffic, 0 tests -> neutral prior 72 + probe recommended.
	inCold := baseEvalInput(501)
	outCold, _ := EvaluateAccount(inCold, AccountScoringState{}, cfg, now)
	if math.Abs(outCold.DynamicScore-72.0) > 0.01 {
		t.Fatalf("cold-start expected prior 72.0, got %.2f", outCold.DynamicScore)
	}
	if !outCold.ProbeRecommended {
		t.Fatalf("cold-start account should recommend low-cost probe")
	}
	if outCold.ConfidenceLabel != ConfidenceInsufficientData {
		t.Fatalf("expected insufficient_data confidence, got %q", outCold.ConfidenceLabel)
	}

	// Low-sample (n=2) with 1 Auth error -> bypasses Bayes shrinkage, hard capped <= 15 & fatal!
	inAuthLow := baseEvalInput(502)
	inAuthLow.Short = WindowTelemetry{
		SuccessCount:            1,
		ErrorCount:              1,
		ClientVisibleErrorCount: 1,
		ErrorAuthCount:          1,
	}
	inAuthLow.Medium = inAuthLow.Short
	inAuthLow.Long = inAuthLow.Short
	outAuthLow, _ := EvaluateAccount(inAuthLow, AccountScoringState{}, cfg, now)
	if outAuthLow.DynamicScore > 15.0 || !outAuthLow.IsFatal {
		t.Fatalf("low-sample auth error must bypass Bayes and cap <=15 (fatal), got score=%.2f fatal=%v",
			outAuthLow.DynamicScore, outAuthLow.IsFatal)
	}

	// Runtime status == "error" -> score 0 & fatal even with zero traffic.
	inErrStatus := baseEvalInput(503)
	inErrStatus.Account.Status = "error"
	outErrStatus, _ := EvaluateAccount(inErrStatus, AccountScoringState{}, cfg, now)
	if outErrStatus.DynamicScore != 0 || !outErrStatus.IsFatal {
		t.Fatalf("status=error must yield score=0 fatal=true, got score=%.2f fatal=%v",
			outErrStatus.DynamicScore, outErrStatus.IsFatal)
	}
}

func TestEvaluateAccount_AsymmetricEMAAttackVsRecovery(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	prevTime := now.Add(-1 * time.Minute)

	// Fast attack: prev=92, raw drops sharply -> uses AlphaDown=0.55.
	prevHigh := AccountScoringState{
		AccountID:       601,
		EMAScore:        92.0,
		HasEMA:          true,
		LastEvaluatedAt: &prevTime,
	}
	inDrop := baseEvalInput(601)
	inDrop.Short = WindowTelemetry{
		SuccessCount:            15,
		ErrorCount:              10,
		ClientVisibleErrorCount: 10,
		Error5xxCount:           6,
		ErrorTimeoutCount:       4,
		TTFTSampleCount:         15,
		TTFTP50Ms:               testIntPtr(2500),
		TTFTP95Ms:               testIntPtr(7000),
	}
	inDrop.Medium = inDrop.Short
	inDrop.Long = inDrop.Short

	outDrop, stateAfterDrop := EvaluateAccount(inDrop, prevHigh, cfg, now)
	if math.Abs(outDrop.Breakdown.EMAAlphaUsed-cfg.EMA.AlphaDown) > 0.001 {
		t.Fatalf("expected AlphaDown=%.2f on drop, got %.4f", cfg.EMA.AlphaDown, outDrop.Breakdown.EMAAlphaUsed)
	}
	expectedDropEMA := round2(cfg.EMA.AlphaDown*outDrop.RawScore + (1-cfg.EMA.AlphaDown)*92.0)
	if math.Abs(outDrop.EMAScore-expectedDropEMA) > 0.05 {
		t.Fatalf("expected drop EMA %.2f, got %.2f", expectedDropEMA, outDrop.EMAScore)
	}
	if outDrop.ScoreDropFromPrev <= 10.0 {
		t.Fatalf("expected sharp positive ScoreDropFromPrev, got %.2f", outDrop.ScoreDropFromPrev)
	}

	// Cautious recovery: from stateAfterDrop back to healthy raw -> uses AlphaUp=0.25.
	inRecover := baseEvalInput(601)
	inRecover.Short = WindowTelemetry{
		SuccessCount:    50,
		TTFTSampleCount: 50,
		TTFTP50Ms:       testIntPtr(450),
		TTFTP95Ms:       testIntPtr(1000),
		DurationP50Ms:   testIntPtr(3500),
	}
	inRecover.Medium = inRecover.Short
	inRecover.Long = inRecover.Short
	outRec, _ := EvaluateAccount(inRecover, stateAfterDrop, cfg, now.Add(1*time.Minute))
	if math.Abs(outRec.Breakdown.EMAAlphaUsed-cfg.EMA.AlphaUp) > 0.001 {
		t.Fatalf("expected AlphaUp=%.2f on recovery, got %.4f", cfg.EMA.AlphaUp, outRec.Breakdown.EMAAlphaUsed)
	}
	if outRec.EMAScore >= outRec.RawScore {
		t.Fatalf("recovery EMA (%.2f) must lag below RawScore (%.2f) to prevent bounce-back", outRec.EMAScore, outRec.RawScore)
	}

	// Fatal error -> alpha=1.0 immediate drop regardless of prev EMA!
	inFatal := baseEvalInput(601)
	inFatal.Account.Status = "error"
	outFatal, _ := EvaluateAccount(inFatal, prevHigh, cfg, now)
	if outFatal.EMAScore != 0 || outFatal.Breakdown.EMAAlphaUsed != 1.0 {
		t.Fatalf("fatal error must use alpha=1.0 and drop immediately to 0, got ema=%.2f alpha=%.2f",
			outFatal.EMAScore, outFatal.Breakdown.EMAAlphaUsed)
	}
}

func TestEvaluateAccount_ErrorSeverityWeightingAndRecoveredFailover(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	// Account A: 10% recovered 429s (soft capacity error, recovered failover).
	in429 := baseEvalInput(701)
	in429.Short = WindowTelemetry{
		SuccessCount:           90,
		ErrorCount:             10,
		RecoveredFailoverCount: 10,
		Error429Count:          10,
		Error429Recovered:      10,
		TTFTSampleCount:        90,
		TTFTP50Ms:              testIntPtr(600),
		TTFTP95Ms:              testIntPtr(1400),
	}
	in429.Medium = in429.Short
	in429.Long = in429.Short

	// Account B: 10% client-visible timeouts (hard error).
	inTimeout := baseEvalInput(702)
	inTimeout.Short = WindowTelemetry{
		SuccessCount:            90,
		ErrorCount:              10,
		ClientVisibleErrorCount: 10,
		ErrorTimeoutCount:       10,
		TTFTSampleCount:         90,
		TTFTP50Ms:               testIntPtr(600),
		TTFTP95Ms:               testIntPtr(1400),
	}
	inTimeout.Medium = inTimeout.Short
	inTimeout.Long = inTimeout.Short

	out429, _ := EvaluateAccount(in429, AccountScoringState{}, cfg, now)
	outTimeout, _ := EvaluateAccount(inTimeout, AccountScoringState{}, cfg, now)

	if out429.DynamicScore <= outTimeout.DynamicScore+15.0 {
		t.Fatalf("recovered 429s (%.2f) must score significantly higher than client-visible timeouts (%.2f)",
			out429.DynamicScore, outTimeout.DynamicScore)
	}
}

func TestEvaluateAccount_ManualSampleFreshestWinsInRecentSamples(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	oldTest := now.Add(-10 * time.Hour)
	freshManual := now.Add(-15 * time.Minute)
	in := baseEvalInput(801)
	in.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(6000),
		LatestStatus:    "success",
		LatestTestedAt:  &oldTest,
		Source:          LatencySourceManualSample,
		RecentSamples: []ScheduledTestSample{
			{LatencyMs: 6000, Status: "success", CreatedAt: oldTest},
			{LatencyMs: 650, Status: "success", CreatedAt: freshManual},
		},
	}

	out, _ := EvaluateAccount(in, AccountScoringState{}, cfg, now)
	if out.LatencyMsLatest == nil || *out.LatencyMsLatest != 650 {
		t.Fatalf("expected freshest sample 650ms to win, got %v", out.LatencyMsLatest)
	}
	if out.Breakdown.LatencyFreshness < 0.95 {
		t.Fatalf("expected high freshness (~0.97) for 15m sample, got %.4f", out.Breakdown.LatencyFreshness)
	}
}

func testHasReason(reasons []string, want string) bool {
	for _, r := range reasons {
		if r == want {
			return true
		}
	}
	return false
}

func TestEvaluateAccount_LatencyOnlyMode_PureProbeAndOnlineIsolation(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	cfg.Latency.AllowDurationFallback = telemetry.BoolPtr(false)

	fresh5m := now.Add(-5 * time.Minute)
	aged6h := now.Add(-6 * time.Hour)

	// 1. New account with ZERO online traffic + fresh 500ms probe -> head score (>=90), ProbeWeightEff=1.0.
	inFast := baseEvalInput(901)
	inFast.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(500),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh5m,
		Source:          LatencySourceScheduledTest,
	}
	outFast, _ := EvaluateAccount(inFast, AccountScoringState{}, cfg, now)
	if outFast.DynamicScore < 90.0 {
		t.Fatalf("latency_only fresh 500ms probe expected head score >= 90, got %.2f (conf=%.4f)", outFast.DynamicScore, outFast.Breakdown.Confidence)
	}
	if MapScoreToPriority(outFast.DynamicScore, cfg.Curve) > cfg.Curve.HeadPriorityCeil {
		t.Fatalf("latency_only fresh 500ms probe expected head priority <= %d, got %d",
			cfg.Curve.HeadPriorityCeil, MapScoreToPriority(outFast.DynamicScore, cfg.Curve))
	}
	if math.Abs(outFast.Breakdown.ProbeWeightEff-1.0) > 1e-4 ||
		outFast.Breakdown.ReliabilityWeightEff != 0 ||
		outFast.Breakdown.TTFTWeightEff != 0 ||
		outFast.Breakdown.DurationWeightEff != 0 ||
		outFast.Breakdown.StabilityWeightEff != 0 {
		t.Fatalf("latency_only expected pure ProbeWeightEff=1.0, got %+v", outFast.Breakdown)
	}
	if !outFast.HasActiveEvidence || outFast.SkipPriorityAdjust {
		t.Fatalf("latency_only fresh probe must have active evidence and allow priority adjust, got has=%v skip=%v",
			outFast.HasActiveEvidence, outFast.SkipPriorityAdjust)
	}

	// 2. Fresh slow probe -> drops cleanly into tail:
	//    - scheduled_test aligns with DurationGoodMs(20s)/DurationWarnMs(60s), so 70000ms drops into tail
	//      while 20000ms (normal reasoning-model completion) stays healthy (>=80).
	//    - manual_sample retains GoodMs(5s)/WarnMs(18s), so 20000ms drops into tail.
	inSlowSched := baseEvalInput(902)
	inSlowSched.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(70000),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh5m,
		Source:          LatencySourceScheduledTest,
	}
	outSlow, _ := EvaluateAccount(inSlowSched, AccountScoringState{}, cfg, now)
	pSlow := MapScoreToPriority(outSlow.DynamicScore, cfg.Curve)
	if outSlow.DynamicScore >= 55.0 || pSlow < 500 {
		t.Fatalf("latency_only fresh 70000ms scheduled_test expected tail (S<55, P>=500), got S=%.2f P=%d", outSlow.DynamicScore, pSlow)
	}

	inReasoningSched := baseEvalInput(902)
	inReasoningSched.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(20000),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh5m,
		Source:          LatencySourceScheduledTest,
	}
	outReasoning, _ := EvaluateAccount(inReasoningSched, AccountScoringState{}, cfg, now)
	if outReasoning.DynamicScore < 80.0 {
		t.Fatalf("latency_only fresh 20000ms scheduled_test (reasoning completion) expected healthy >=80, got %.2f", outReasoning.DynamicScore)
	}

	inSlowManual := baseEvalInput(902)
	inSlowManual.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(20000),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh5m,
		Source:          LatencySourceManualSample,
	}
	outSlowManual, _ := EvaluateAccount(inSlowManual, AccountScoringState{}, cfg, now)
	pSlowManual := MapScoreToPriority(outSlowManual.DynamicScore, cfg.Curve)
	if outSlowManual.DynamicScore >= 55.0 || pSlowManual < 500 {
		t.Fatalf("latency_only fresh 20000ms manual_sample expected tail (S<55, P>=500), got S=%.2f P=%d", outSlowManual.DynamicScore, pSlowManual)
	}

	// 3. Aging 6h (1 half-life) smoothly decays freshness (~0.5) and confidence.
	inAged := baseEvalInput(903)
	inAged.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(500),
		LatestStatus:    "success",
		LatestTestedAt:  &aged6h,
		Source:          LatencySourceScheduledTest,
	}
	outAged, _ := EvaluateAccount(inAged, AccountScoringState{}, cfg, now)
	if math.Abs(outAged.Breakdown.LatencyFreshness-0.50) > 0.01 {
		t.Fatalf("expected 6h aged freshness ~= 0.50, got %.4f", outAged.Breakdown.LatencyFreshness)
	}
	if outAged.Breakdown.Confidence >= outFast.Breakdown.Confidence {
		t.Fatalf("expected aged confidence (%.4f) < fresh confidence (%.4f)", outAged.Breakdown.Confidence, outFast.Breakdown.Confidence)
	}
	if outAged.DynamicScore >= outFast.DynamicScore || outAged.DynamicScore <= cfg.Reliability.PriorScore {
		t.Fatalf("expected aged score (%.2f) smoothly between prior (%.2f) and fresh (%.2f)",
			outAged.DynamicScore, cfg.Reliability.PriorScore, outFast.DynamicScore)
	}

	// 4. Massive online traffic nEff MUST NOT pollute pure probe EffectiveSamples, Confidence, or DynamicScore!
	inHeavyTraffic := inFast
	inHeavyTraffic.Account.ID = 904
	heavyWin := WindowTelemetry{
		SuccessCount:            400,
		ErrorCount:              100,
		ClientVisibleErrorCount: 100,
		Error5xxCount:           60,
		ErrorTimeoutCount:       40,
		TTFTSampleCount:         400,
		TTFTP50Ms:               testIntPtr(3500),
		TTFTP95Ms:               testIntPtr(9000),
		DurationP50Ms:           testIntPtr(20000),
		DurationP95Ms:           testIntPtr(45000),
	}
	inHeavyTraffic.Short = heavyWin
	inHeavyTraffic.Medium = heavyWin
	inHeavyTraffic.Long = heavyWin
	outHeavy, _ := EvaluateAccount(inHeavyTraffic, AccountScoringState{}, cfg, now)
	if math.Abs(outHeavy.Breakdown.EffectiveSamples-outFast.Breakdown.EffectiveSamples) > 1e-4 {
		t.Fatalf("online traffic polluted pure probe EffectiveSamples: zeroTraffic=%.4f heavyTraffic=%.4f",
			outFast.Breakdown.EffectiveSamples, outHeavy.Breakdown.EffectiveSamples)
	}
	if math.Abs(outHeavy.Breakdown.Confidence-outFast.Breakdown.Confidence) > 1e-4 ||
		math.Abs(outHeavy.DynamicScore-outFast.DynamicScore) > 1e-4 {
		t.Fatalf("online traffic polluted pure probe score/conf: zero=(%.2f,%.4f) heavy=(%.2f,%.4f)",
			outFast.DynamicScore, outFast.Breakdown.Confidence, outHeavy.DynamicScore, outHeavy.Breakdown.Confidence)
	}
}

func TestEvaluateAccount_TwoDimensionCombos_ZeroLeakageAndWeightNormalization(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	win := WindowTelemetry{
		SuccessCount:    80,
		TTFTSampleCount: 80,
		TTFTP50Ms:       testIntPtr(500),
		TTFTP95Ms:       testIntPtr(1200),
		DurationP50Ms:   testIntPtr(4000),
		DurationP95Ms:   testIntPtr(7500),
	}

	// Combo A: LatencyMS + Reliability (TTFT=false, Stability=false) with 6h partially decayed probe (unusedLatW > 0).
	cfgLatRel := telemetry.DefaultScoringConfig()
	cfgLatRel.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(true),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	age6h := now.Add(-6 * time.Hour)
	inLatRel := baseEvalInput(910)
	inLatRel.Short, inLatRel.Medium, inLatRel.Long = win, win, win
	inLatRel.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(900),
		LatestStatus:    "success",
		LatestTestedAt:  &age6h,
		Source:          LatencySourceScheduledTest,
	}
	outLatRel, _ := EvaluateAccount(inLatRel, AccountScoringState{}, cfgLatRel, now)
	bA := outLatRel.Breakdown
	if bA.TTFTWeightEff != 0 || bA.StabilityWeightEff != 0 {
		t.Fatalf("unusedLatW leaked to disabled dimensions in Latency+Reliability: ttftW=%.4f stabW=%.4f",
			bA.TTFTWeightEff, bA.StabilityWeightEff)
	}
	sumA := bA.ReliabilityWeightEff + bA.TTFTWeightEff + bA.ProbeWeightEff + bA.DurationWeightEff + bA.StabilityWeightEff
	if math.Abs(sumA-1.0) > 0.005 {
		t.Fatalf("Latency+Reliability effective weights must sum to 1.0, got %.4f (%+v)", sumA, bA)
	}
	if bA.ReliabilityWeightEff <= 0 || bA.ProbeWeightEff <= 0 {
		t.Fatalf("expected positive Reliability and Probe weights, got rel=%.4f probe=%.4f",
			bA.ReliabilityWeightEff, bA.ProbeWeightEff)
	}

	// Also verify with missing probe (100% unusedLatW) and allow_duration_fallback=false -> all weight goes to Reliability, 0 to TTFT/Duration/Stability.
	cfgLatRelNoFb := cfgLatRel.Clone()
	cfgLatRelNoFb.Latency.AllowDurationFallback = telemetry.BoolPtr(false)
	inLatRelMissing := baseEvalInput(911)
	inLatRelMissing.Short, inLatRelMissing.Medium, inLatRelMissing.Long = win, win, win
	outLatRelMissing, _ := EvaluateAccount(inLatRelMissing, AccountScoringState{}, cfgLatRelNoFb, now)
	bA2 := outLatRelMissing.Breakdown
	if bA2.TTFTWeightEff != 0 || bA2.DurationWeightEff != 0 || bA2.ProbeWeightEff != 0 || bA2.StabilityWeightEff != 0 ||
		math.Abs(bA2.ReliabilityWeightEff-1.0) > 1e-4 {
		t.Fatalf("missing probe with allow_duration_fallback=false must put 1.0 on Reliability with 0 leakage, got %+v", bA2)
	}

	// Combo B: TTFT + Reliability (Latency=false, Stability=false) even when fresh probe & duration exist.
	cfgTTFTRel := telemetry.DefaultScoringConfig()
	cfgTTFTRel.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(true),
		TTFT:        telemetry.BoolPtr(true),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
	}
	fresh10m := now.Add(-10 * time.Minute)
	inTTFTRel := baseEvalInput(912)
	inTTFTRel.Short, inTTFTRel.Medium, inTTFTRel.Long = win, win, win
	inTTFTRel.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(900),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh10m,
		Source:          LatencySourceScheduledTest,
	}
	outTTFTRel, _ := EvaluateAccount(inTTFTRel, AccountScoringState{}, cfgTTFTRel, now)
	bB := outTTFTRel.Breakdown
	if bB.ProbeWeightEff != 0 || bB.DurationWeightEff != 0 || bB.StabilityWeightEff != 0 {
		t.Fatalf("TTFT+Reliability must zero out disabled Latency/Duration/Stability weights, got %+v", bB)
	}
	sumB := bB.ReliabilityWeightEff + bB.TTFTWeightEff
	if math.Abs(sumB-1.0) > 0.005 || bB.ReliabilityWeightEff <= 0 || bB.TTFTWeightEff <= 0 {
		t.Fatalf("TTFT+Reliability effective weights must sum to 1.0, got rel=%.4f ttft=%.4f",
			bB.ReliabilityWeightEff, bB.TTFTWeightEff)
	}
}

func TestEvaluateAccount_DisabledLatency_IsolatesProbeSamplesFailuresAndRecommendations(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(true),
		TTFT:        telemetry.BoolPtr(true),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
	}

	win := WindowTelemetry{
		SuccessCount:    20,
		TTFTSampleCount: 20,
		TTFTP50Ms:       testIntPtr(450),
		TTFTP95Ms:       testIntPtr(1000),
	}
	recent10m := now.Add(-10 * time.Minute)

	// 1. Compare EffectiveSamples with vs without fresh probe -> nProbe MUST be 0 when latency disabled!
	inNoProbe := baseEvalInput(920)
	inNoProbe.Short, inNoProbe.Medium, inNoProbe.Long = win, win, win
	outNoProbe, _ := EvaluateAccount(inNoProbe, AccountScoringState{}, cfg, now)

	inWithProbe := inNoProbe
	inWithProbe.Account.ID = 921
	inWithProbe.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(500),
		LatestStatus:    "success",
		LatestTestedAt:  &recent10m,
		Source:          LatencySourceScheduledTest,
	}
	outWithProbe, _ := EvaluateAccount(inWithProbe, AccountScoringState{}, cfg, now)
	if outWithProbe.Breakdown.EffectiveSamples != outNoProbe.Breakdown.EffectiveSamples {
		t.Fatalf("disabled latency leaked nProbe into EffectiveSamples: noProbe=%.2f withProbe=%.2f",
			outNoProbe.Breakdown.EffectiveSamples, outWithProbe.Breakdown.EffectiveSamples)
	}
	if outWithProbe.Breakdown.LatencyFreshness != 0 || outWithProbe.Breakdown.ProbeAvailable {
		t.Fatalf("disabled latency must zero freshness and ProbeAvailable, got fresh=%.4f avail=%v",
			outWithProbe.Breakdown.LatencyFreshness, outWithProbe.Breakdown.ProbeAvailable)
	}

	// 2. Recent failed probe (even non-auth/auth failure) MUST NOT trigger probeFailedRecent cap when latency is disabled.
	inFailedProbe := inNoProbe
	inFailedProbe.Account.ID = 922
	inFailedProbe.Latency = LatencySignal{
		LatestStatus:       "failed",
		LatestErrorMessage: "HTTP 502 bad gateway upstream timeout",
		LatestTestedAt:     &recent10m,
		Source:             LatencySourceScheduledTest,
	}
	outFailedProbe, _ := EvaluateAccount(inFailedProbe, AccountScoringState{}, cfg, now)
	if outFailedProbe.Breakdown.HardCap != nil || testHasReason(outFailedProbe.Reasons, "probe_failed_recent") {
		t.Fatalf("disabled latency must NOT trigger probeFailedRecent cap, got cap=%v reasons=%v",
			outFailedProbe.Breakdown.HardCap, outFailedProbe.Reasons)
	}
	if outFailedProbe.DynamicScore < 85.0 {
		t.Fatalf("expected healthy score unaffected by ignored failed probe, got %.2f", outFailedProbe.DynamicScore)
	}

	// 3. Zero-data account with latency disabled MUST NOT trigger ProbeRecommended.
	inCold := baseEvalInput(923)
	outCold, _ := EvaluateAccount(inCold, AccountScoringState{}, cfg, now)
	if outCold.ProbeRecommended {
		t.Fatalf("disabled latency must NOT recommend probe on cold-start account, got probeReason=%q", outCold.ProbeReason)
	}
}

func TestEvaluateAccount_DisabledReliability_SafetyGuardrailsAlwaysActive(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	cfg.Latency.AllowDurationFallback = telemetry.BoolPtr(false)
	fresh5m := now.Add(-5 * time.Minute)
	fastProbe := LatencySignal{
		LatestLatencyMs: testInt64Ptr(400),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh5m,
		Source:          LatencySourceScheduledTest,
	}

	// Baseline healthy latency_only score (~92).
	inBase := baseEvalInput(930)
	inBase.Latency = fastProbe
	outBase, _ := EvaluateAccount(inBase, AccountScoringState{}, cfg, now)
	if outBase.DynamicScore < 90.0 {
		t.Fatalf("expected baseline fast probe >= 90, got %.2f", outBase.DynamicScore)
	}

	// 1. status="error" -> hard cap 0 & IsFatal=true even with reliability disabled!
	inErr := baseEvalInput(931)
	inErr.Account.Status = "error"
	inErr.Latency = fastProbe
	outErr, _ := EvaluateAccount(inErr, AccountScoringState{}, cfg, now)
	if outErr.DynamicScore != 0 || !outErr.IsFatal || outErr.Breakdown.HardCap == nil || *outErr.Breakdown.HardCap != 0 {
		t.Fatalf("status=error must hard cap to 0 (fatal) with reliability disabled, got S=%.2f fatal=%v cap=%v",
			outErr.DynamicScore, outErr.IsFatal, outErr.Breakdown.HardCap)
	}

	// 2. 401 auth error in short window -> hard cap <= 15 & IsFatal=true even with reliability disabled!
	inAuth := baseEvalInput(932)
	inAuth.Latency = fastProbe
	inAuth.Short = WindowTelemetry{
		SuccessCount:            5,
		ErrorCount:              1,
		ClientVisibleErrorCount: 1,
		ErrorAuthCount:          1,
	}
	outAuth, _ := EvaluateAccount(inAuth, AccountScoringState{}, cfg, now)
	if outAuth.DynamicScore > 15.0 || !outAuth.IsFatal || outAuth.Breakdown.HardCap == nil || *outAuth.Breakdown.HardCap > 15.0 {
		t.Fatalf("401 auth error must hard cap <= 15 (fatal) with reliability disabled, got S=%.2f fatal=%v cap=%v",
			outAuth.DynamicScore, outAuth.IsFatal, outAuth.Breakdown.HardCap)
	}

	// 3. Live rate-limited + overloaded penalties always apply even with reliability disabled!
	inRT := baseEvalInput(933)
	inRT.Latency = fastProbe
	rlUntil := now.Add(15 * time.Minute)
	ovUntil := now.Add(15 * time.Minute)
	inRT.Account.RateLimitResetAt = &rlUntil
	inRT.Account.OverloadUntil = &ovUntil
	outRT, _ := EvaluateAccount(inRT, AccountScoringState{}, cfg, now)
	if outRT.Breakdown.RuntimePenalty != engMaxRuntimePenalty {
		t.Fatalf("expected capped runtime penalty %.1f for rate_limited+overloaded, got %.2f",
			engMaxRuntimePenalty, outRT.Breakdown.RuntimePenalty)
	}
	if math.Abs((outBase.DynamicScore-outRT.DynamicScore)-engMaxRuntimePenalty) > 0.05 {
		t.Fatalf("expected score reduced by runtime penalty %.1f: base=%.2f penalized=%.2f",
			engMaxRuntimePenalty, outBase.DynamicScore, outRT.DynamicScore)
	}
}

func TestEvaluateAccount_MissingActiveDataPolicies_AndMalformedL2L3Defense(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)

	// 1. Active dimensions have zero data (wSum == 0): default hold_priority vs fallback_prior.
	cfgHold := telemetry.DefaultScoringConfig()
	cfgHold.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	cfgHold.Latency.AllowDurationFallback = telemetry.BoolPtr(false)
	cfgHold.Scheduling.MissingActiveDataPolicy = telemetry.MissingPolicyHoldPriority

	inNoProbe := baseEvalInput(940)
	inNoProbe.Short = WindowTelemetry{SuccessCount: 50, TTFTSampleCount: 50, TTFTP50Ms: testIntPtr(400), TTFTP95Ms: testIntPtr(800)}
	outHold, _ := EvaluateAccount(inNoProbe, AccountScoringState{}, cfgHold, now)
	if outHold.HasActiveEvidence || !outHold.SkipPriorityAdjust {
		t.Fatalf("hold_priority with wSum==0 expected HasActiveEvidence=false & SkipPriorityAdjust=true, got has=%v skip=%v",
			outHold.HasActiveEvidence, outHold.SkipPriorityAdjust)
	}

	cfgFallback := cfgHold.Clone()
	cfgFallback.Scheduling.MissingActiveDataPolicy = telemetry.MissingPolicyFallbackPrior
	outFallback, _ := EvaluateAccount(inNoProbe, AccountScoringState{}, cfgFallback, now)
	if outFallback.HasActiveEvidence || outFallback.SkipPriorityAdjust {
		t.Fatalf("fallback_prior with wSum==0 expected HasActiveEvidence=false & SkipPriorityAdjust=false, got has=%v skip=%v",
			outFallback.HasActiveEvidence, outFallback.SkipPriorityAdjust)
	}
	if math.Abs(outFallback.DynamicScore-cfgFallback.Reliability.PriorScore) > 0.01 {
		t.Fatalf("fallback_prior expected prior score %.2f, got %.2f", cfgFallback.Reliability.PriorScore, outFallback.DynamicScore)
	}

	// 2. L2 defense: enabled dimension has 0 / NaN / negative weight -> graceful fallback, no NaN/panic.
	cfgL2 := telemetry.DefaultScoringConfig()
	cfgL2.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	cfgL2.Latency.AllowDurationFallback = telemetry.BoolPtr(false)
	cfgL2.Weights = telemetry.ScoringWeightsCfg{
		Reliability: math.NaN(),
		TTFT:        -5.0,
		Latency:     0.0,
		Stability:   math.Inf(1),
	}
	fresh5m := now.Add(-5 * time.Minute)
	inL2 := baseEvalInput(941)
	inL2.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(600),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh5m,
		Source:          LatencySourceScheduledTest,
	}
	outL2, _ := EvaluateAccount(inL2, AccountScoringState{}, cfgL2, now)
	if math.IsNaN(outL2.DynamicScore) || math.IsInf(outL2.DynamicScore, 0) {
		t.Fatalf("L2 fallback produced invalid score: %v", outL2.DynamicScore)
	}
	if !testHasReason(outL2.Reasons, "fallback_enabled_weights_zero") {
		t.Fatalf("expected L2 reason fallback_enabled_weights_zero, got %v", outL2.Reasons)
	}
	if math.Abs(outL2.Breakdown.ProbeWeightEff-1.0) > 1e-4 {
		t.Fatalf("L2 fallback expected ProbeWeightEff=1.0, got %.4f", outL2.Breakdown.ProbeWeightEff)
	}

	// 3. L3 defense: all 4 dimensions disabled (hand-tampered config bypassing validation) -> falls back to all 4 enabled, no NaN/panic.
	cfgL3 := telemetry.DefaultScoringConfig()
	cfgL3.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
	}
	inL3 := baseEvalInput(942)
	inL3.Short = WindowTelemetry{SuccessCount: 40, TTFTSampleCount: 40, TTFTP50Ms: testIntPtr(500), TTFTP95Ms: testIntPtr(1000)}
	inL3.Medium, inL3.Long = inL3.Short, inL3.Short
	outL3, _ := EvaluateAccount(inL3, AccountScoringState{}, cfgL3, now)
	if math.IsNaN(outL3.DynamicScore) || math.IsInf(outL3.DynamicScore, 0) {
		t.Fatalf("L3 fallback produced invalid score: %v", outL3.DynamicScore)
	}
	if !testHasReason(outL3.Reasons, "fallback_all_dimensions_disabled") {
		t.Fatalf("expected L3 reason fallback_all_dimensions_disabled, got %v", outL3.Reasons)
	}
	b3 := outL3.Breakdown
	sum3 := b3.ReliabilityWeightEff + b3.TTFTWeightEff + b3.ProbeWeightEff + b3.DurationWeightEff + b3.StabilityWeightEff
	if math.Abs(sum3-1.0) > 0.01 {
		t.Fatalf("L3 fallback expected normalized weights summing to 1.0, got %.4f", sum3)
	}
}

func TestEngCacheRateScore_AnchorPointsAndMonotonicity(t *testing.T) {
	// 1. Default coding-agent thresholds (90, 80) under the Anchored Log-Cost Kernel:
	// u(r) = -ln(1 - 0.9*r) / ln(10), anchored at S_good = 88.0 and S_warn = 60.0.
	good, warn := 90.0, 80.0
	anchors := []struct {
		rate float64
		want float64
		tol  float64
	}{
		{0.0, 0.0, 1e-9},
		{20.0, 4.91, 0.05},
		{50.0, 21.60, 0.05},
		{70.0, 43.00, 0.05},
		{80.0, 60.0, 1e-9},
		{85.0, 72.65, 0.05},
		{90.0, 88.0, 1e-9},
		{95.0, 93.05, 0.05},
		{98.0, 96.91, 0.05},
		{100.0, 100.0, 1e-9},
	}
	for _, a := range anchors {
		got := engCacheRateScore(a.rate, good, warn)
		if math.Abs(got-a.want) > a.tol {
			t.Fatalf("engCacheRateScore(%.1f, %.1f, %.1f) = %.4f, want %.4f (±%.4f)",
				a.rate, good, warn, got, a.want, a.tol)
		}
	}

	// Verify strict monotonicity over 0..100 in 1% steps for default (90, 80).
	prev := -1.0
	for r := 0.0; r <= 100.0; r += 1.0 {
		s := engCacheRateScore(r, good, warn)
		if s <= prev {
			t.Fatalf("engCacheRateScore not strictly monotonic at %.1f%%: prev=%.4f cur=%.4f", r, prev, s)
		}
		prev = s
	}

	// 2. Custom mixed-chat preset (50, 20): exact anchors & strict monotonicity.
	customAnchors := []struct {
		rate float64
		want float64
		tol  float64
	}{
		{0.0, 0.0, 1e-9},
		{20.0, 60.0, 1e-9},
		{50.0, 88.0, 1e-9},
		{100.0, 100.0, 1e-9},
	}
	for _, a := range customAnchors {
		got := engCacheRateScore(a.rate, 50.0, 20.0)
		if math.Abs(got-a.want) > a.tol {
			t.Fatalf("engCacheRateScore(%.1f, 50, 20) = %.4f, want %.4f", a.rate, got, a.want)
		}
	}
	prev = -1.0
	for r := 0.0; r <= 100.0; r += 1.0 {
		s := engCacheRateScore(r, 50.0, 20.0)
		if s <= prev {
			t.Fatalf("engCacheRateScore(50, 20) not strictly monotonic at %.1f%%: prev=%.4f cur=%.4f", r, prev, s)
		}
		prev = s
	}

	// 3. Edge cases: NaN/Inf -> 0, clamping, good>=100, good<=warn, warn<=0.
	if got := engCacheRateScore(math.NaN(), 90, 80); got != 0.0 {
		t.Fatalf("NaN expected 0, got %.4f", got)
	}
	if got := engCacheRateScore(math.Inf(1), 90, 80); got != 0.0 {
		t.Fatalf("+Inf expected 0, got %.4f", got)
	}
	if got := engCacheRateScore(105.0, 100, 80); got != 100.0 {
		t.Fatalf("good=100 expected 100, got %.4f", got)
	}
	if got := engCacheRateScore(80.0, 80, 80); got != 88.0 {
		t.Fatalf("good==warn at threshold expected 88, got %.4f", got)
	}
	if got := engCacheRateScore(85.0, 80, 80); got <= 88.0 || got >= 100.0 {
		t.Fatalf("good==warn above threshold expected in (88, 100), got %.4f", got)
	}
	if got := engCacheRateScore(-5.0, 90, 0); got != 60.0 {
		t.Fatalf("warn<=0 below warn expected 60, got %.4f", got)
	}
}

func TestEvaluateAccount_CacheRateDisabled_ZeroImpact(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions.CacheRate = telemetry.BoolPtr(false) // explicitly test disabled cache_rate path

	makeWin := func(n int64, cacheRead, input int64) WindowTelemetry {
		return WindowTelemetry{
			SuccessCount:             n,
			TTFTSampleCount:          n,
			TTFTP50Ms:                testIntPtr(500),
			TTFTP95Ms:                testIntPtr(1200),
			DurationP50Ms:            testIntPtr(4000),
			DurationP95Ms:            testIntPtr(7500),
			InputTokens:              input,
			CacheReadTokens:          cacheRead,
			CacheEligibleRequests:    n,
			CacheEligibleInputTokens: input + cacheRead,
		}
	}

	inZeroCache := baseEvalInput(1001)
	inZeroCache.Short = makeWin(30, 0, 300000)
	inZeroCache.Medium = makeWin(80, 0, 800000)
	inZeroCache.Long = makeWin(200, 0, 2000000)

	inHighCache := baseEvalInput(1002)
	inHighCache.Short = makeWin(30, 285000, 15000)   // 95%
	inHighCache.Medium = makeWin(80, 760000, 40000)  // 95%
	inHighCache.Long = makeWin(200, 1900000, 100000) // 95%

	outZero, _ := EvaluateAccount(inZeroCache, AccountScoringState{}, cfg, now)
	outHigh, _ := EvaluateAccount(inHighCache, AccountScoringState{}, cfg, now)

	if outZero.DynamicScore != outHigh.DynamicScore {
		t.Fatalf("disabled cache_rate must yield identical DynamicScore for 0%% vs 95%% cache: zero=%.2f high=%.2f",
			outZero.DynamicScore, outHigh.DynamicScore)
	}
	if outZero.Breakdown.CacheRateEnabled || outHigh.Breakdown.CacheRateEnabled {
		t.Fatalf("expected CacheRateEnabled=false by default")
	}
	if outZero.Breakdown.CacheRateWeightEff != 0 || outHigh.Breakdown.CacheRateWeightEff != 0 {
		t.Fatalf("expected CacheRateWeightEff=0 when disabled, got %.4f / %.4f",
			outZero.Breakdown.CacheRateWeightEff, outHigh.Breakdown.CacheRateWeightEff)
	}
}

func TestEvaluateAccount_FiveDimEnabled_HighCacheVsCacheStealing(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)

	makeWin := func(n int64, ratePct float64) WindowTelemetry {
		totalTok := n * 10000
		readTok := int64(math.Round(float64(totalTok) * ratePct / 100.0))
		inputTok := totalTok - readTok
		return WindowTelemetry{
			SuccessCount:             n,
			TTFTSampleCount:          n,
			TTFTP50Ms:                testIntPtr(500),
			TTFTP95Ms:                testIntPtr(1200),
			DurationP50Ms:            testIntPtr(4000),
			DurationP95Ms:            testIntPtr(7500),
			InputTokens:              inputTok,
			CacheReadTokens:          readTok,
			CacheEligibleRequests:    n,
			CacheEligibleInputTokens: totalTok,
		}
	}

	inGoodCache := baseEvalInput(1011)
	inGoodCache.Short = makeWin(30, 95.0)
	inGoodCache.Medium = makeWin(80, 95.0)
	inGoodCache.Long = makeWin(200, 95.0)

	inStealCache := baseEvalInput(1012)
	inStealCache.Short = makeWin(30, 5.0)
	inStealCache.Medium = makeWin(80, 5.0)
	inStealCache.Long = makeWin(200, 5.0)

	// 1. Default 5-dim weights (cache_rate=0.15): clear separation and weights sum to 1.0.
	cfgDefault5 := telemetry.DefaultScoringConfig()
	cfgDefault5.Dimensions.CacheRate = telemetry.BoolPtr(true)
	outGoodDef, _ := EvaluateAccount(inGoodCache, AccountScoringState{}, cfgDefault5, now)
	outStealDef, _ := EvaluateAccount(inStealCache, AccountScoringState{}, cfgDefault5, now)

	if !outGoodDef.Breakdown.CacheRateEnabled || !outGoodDef.Breakdown.CacheRateAvailable || outGoodDef.Breakdown.CacheRateWeightEff <= 0 {
		t.Fatalf("expected active cache_rate breakdown, got %+v", outGoodDef.Breakdown)
	}
	b := outGoodDef.Breakdown
	sumW := b.ReliabilityWeightEff + b.TTFTWeightEff + b.ProbeWeightEff + b.DurationWeightEff + b.StabilityWeightEff + b.CacheRateWeightEff
	if math.Abs(sumW-1.0) > 0.005 {
		t.Fatalf("5-dim effective weights must sum to 1.0, got %.4f", sumW)
	}
	if outGoodDef.DynamicScore < 92.0 {
		t.Fatalf("high-cache healthy account expected top tier >= 92, got %.2f", outGoodDef.DynamicScore)
	}
	if outGoodDef.DynamicScore-outStealDef.DynamicScore < 10.0 {
		t.Fatalf("expected >10pt drop for cache-stealing account under 5-dim default: good=%.2f steal=%.2f",
			outGoodDef.DynamicScore, outStealDef.DynamicScore)
	}

	// 2. Cost-weighted 5-dim (cache_rate=0.35): cache-stealing account drops below head threshold 80
	// and is demoted out of top head priorities while high-cache stays top tier!
	cfgCost5 := cfgDefault5.Clone()
	cfgCost5.Weights.CacheRate = 0.35
	outGoodCost, _ := EvaluateAccount(inGoodCache, AccountScoringState{}, cfgCost5, now)
	outStealCost, _ := EvaluateAccount(inStealCache, AccountScoringState{}, cfgCost5, now)

	pGood := MapScoreToPriority(outGoodCost.DynamicScore, cfgCost5.Curve)
	pSteal := MapScoreToPriority(outStealCost.DynamicScore, cfgCost5.Curve)
	if outGoodCost.DynamicScore < 92.0 || pGood != 1 {
		t.Fatalf("high-cache account expected top tier (>=92, P=1), got S=%.2f P=%d", outGoodCost.DynamicScore, pGood)
	}
	if outStealCost.DynamicScore >= cfgCost5.Curve.HeadScoreThreshold || pSteal <= cfgCost5.Curve.HeadPriorityCeil {
		t.Fatalf("cache-stealing account expected drop below head threshold %.1f and demoted out of top priorities (>%d), got S=%.2f P=%d",
			cfgCost5.Curve.HeadScoreThreshold, cfgCost5.Curve.HeadPriorityCeil, outStealCost.DynamicScore, pSteal)
	}
}

func TestEvaluateAccount_CacheRateOnlyMode_SufficientVsTinyPrompts(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(true),
	}

	// 1. Sufficient eligible requests & tokens -> HasActiveEvidence, nOnline==nEffCache, high vs low cache clear separation.
	inHigh := baseEvalInput(1021)
	inHigh.Short = WindowTelemetry{SuccessCount: 10, InputTokens: 5000, CacheReadTokens: 95000, CacheEligibleRequests: 10, CacheEligibleInputTokens: 100000}
	inHigh.Medium = WindowTelemetry{SuccessCount: 30, InputTokens: 15000, CacheReadTokens: 285000, CacheEligibleRequests: 30, CacheEligibleInputTokens: 300000}
	inHigh.Long = WindowTelemetry{SuccessCount: 80, InputTokens: 40000, CacheReadTokens: 760000, CacheEligibleRequests: 80, CacheEligibleInputTokens: 800000}

	expectedNEffCache := 10.0 + 0.60*(30.0-10.0) + 0.30*(80.0-30.0) // 10 + 12 + 15 = 37.0
	outHigh, _ := EvaluateAccount(inHigh, AccountScoringState{}, cfg, now)
	if !outHigh.HasActiveEvidence || outHigh.SkipPriorityAdjust {
		t.Fatalf("cache_rate_only with sufficient data expected HasActiveEvidence=true SkipPriorityAdjust=false, got has=%v skip=%v",
			outHigh.HasActiveEvidence, outHigh.SkipPriorityAdjust)
	}
	if math.Abs(outHigh.Breakdown.CacheRateWeightEff-1.0) > 1e-4 {
		t.Fatalf("cache_rate_only expected CacheRateWeightEff=1.0, got %.4f", outHigh.Breakdown.CacheRateWeightEff)
	}
	if math.Abs(outHigh.Breakdown.EffectiveSamples-expectedNEffCache) > 0.05 {
		t.Fatalf("cache_rate_only expected EffectiveSamples=%.2f (nEffCache), got %.2f",
			expectedNEffCache, outHigh.Breakdown.EffectiveSamples)
	}
	if outHigh.Breakdown.Confidence <= 0 || outHigh.DynamicScore < 88.0 {
		t.Fatalf("cache_rate_only high-cache expected conf>0 and high score >=88, got conf=%.4f S=%.2f",
			outHigh.Breakdown.Confidence, outHigh.DynamicScore)
	}

	inLow := baseEvalInput(1022)
	inLow.Short = WindowTelemetry{SuccessCount: 10, InputTokens: 95000, CacheReadTokens: 5000, CacheEligibleRequests: 10, CacheEligibleInputTokens: 100000}
	inLow.Medium = WindowTelemetry{SuccessCount: 30, InputTokens: 285000, CacheReadTokens: 15000, CacheEligibleRequests: 30, CacheEligibleInputTokens: 300000}
	inLow.Long = WindowTelemetry{SuccessCount: 80, InputTokens: 760000, CacheReadTokens: 40000, CacheEligibleRequests: 80, CacheEligibleInputTokens: 800000}

	outLow, _ := EvaluateAccount(inLow, AccountScoringState{}, cfg, now)
	if !outLow.HasActiveEvidence || outLow.SkipPriorityAdjust {
		t.Fatalf("cache_rate_only low-cache expected active evidence, got has=%v skip=%v",
			outLow.HasActiveEvidence, outLow.SkipPriorityAdjust)
	}
	if outLow.DynamicScore >= 30.0 {
		t.Fatalf("cache_rate_only 5%% cache expected low score < 30, got %.2f", outLow.DynamicScore)
	}

	// 2. Tiny short-prompt traffic (eligible=0, or below MinRequests=8, or below MinInputTokens=16384)
	// MUST hold priority with zero false penalty!
	tinyCases := []struct {
		name string
		win  WindowTelemetry
	}{
		{
			name: "zero eligible requests (short chats)",
			win: WindowTelemetry{
				SuccessCount:             50,
				InputTokens:              15000,
				CacheReadTokens:          0,
				CacheEligibleRequests:    0,
				CacheEligibleInputTokens: 0,
			},
		},
		{
			name: "below MinRequests (7 < 8)",
			win: WindowTelemetry{
				SuccessCount:             20,
				InputTokens:              30000,
				CacheReadTokens:          0,
				CacheEligibleRequests:    7,
				CacheEligibleInputTokens: 30000,
			},
		},
		{
			name: "below MinInputTokens (15000 < 16384)",
			win: WindowTelemetry{
				SuccessCount:             10,
				InputTokens:              15000,
				CacheReadTokens:          0,
				CacheEligibleRequests:    8,
				CacheEligibleInputTokens: 15000,
			},
		},
	}
	for _, tc := range tinyCases {
		t.Run(tc.name, func(t *testing.T) {
			inTiny := baseEvalInput(1025)
			inTiny.Short, inTiny.Medium, inTiny.Long = tc.win, tc.win, tc.win
			outTiny, _ := EvaluateAccount(inTiny, AccountScoringState{}, cfg, now)
			if outTiny.Breakdown.CacheRateAvailable {
				t.Fatalf("expected CacheRateAvailable=false for %s", tc.name)
			}
			if outTiny.HasActiveEvidence || !outTiny.SkipPriorityAdjust {
				t.Fatalf("%s must hold priority (HasActiveEvidence=false, SkipPriorityAdjust=true), got has=%v skip=%v",
					tc.name, outTiny.HasActiveEvidence, outTiny.SkipPriorityAdjust)
			}
		})
	}
}

func TestEvaluateAccount_LatencyPlusCacheRate_NotPureProbeMode(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(true),
	}
	cfg.Latency.AllowDurationFallback = telemetry.BoolPtr(false)

	fresh5m := now.Add(-5 * time.Minute)
	in := baseEvalInput(1031)
	in.Short = WindowTelemetry{SuccessCount: 10, InputTokens: 20000, CacheReadTokens: 80000, CacheEligibleRequests: 10, CacheEligibleInputTokens: 100000}
	in.Medium = WindowTelemetry{SuccessCount: 20, InputTokens: 40000, CacheReadTokens: 160000, CacheEligibleRequests: 20, CacheEligibleInputTokens: 200000}
	in.Long = WindowTelemetry{SuccessCount: 40, InputTokens: 80000, CacheReadTokens: 320000, CacheEligibleRequests: 40, CacheEligibleInputTokens: 400000}
	in.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(600),
		LatestStatus:    "success",
		LatestTestedAt:  &fresh5m,
		Source:          LatencySourceScheduledTest,
	}

	out, _ := EvaluateAccount(in, AccountScoringState{}, cfg, now)
	// Must NOT enter pureProbeMode (where EffectiveSamples would be ~1.0 from single probe).
	// Instead nOnline = nEffCache = 10 + 0.6*(20-10) + 0.3*(40-20) = 22.0, plus nProbe = 2.0*freshness (~1.98).
	expectedNEffCache := 22.0
	if out.Breakdown.EffectiveSamples < expectedNEffCache+1.5 {
		t.Fatalf("latency+cache_rate must not enter pureProbeMode; expected EffectiveSamples ~= %.1f + ~2.0, got %.2f",
			expectedNEffCache, out.Breakdown.EffectiveSamples)
	}
	expectedConf := out.Breakdown.EffectiveSamples / (out.Breakdown.EffectiveSamples + cfg.Reliability.BayesK)
	if math.Abs(out.Breakdown.Confidence-expectedConf) > 0.01 {
		t.Fatalf("latency+cache_rate expected BayesK confidence ~= %.4f, got %.4f", expectedConf, out.Breakdown.Confidence)
	}
	if out.Breakdown.ProbeWeightEff <= 0 || out.Breakdown.CacheRateWeightEff <= 0 {
		t.Fatalf("expected both ProbeWeightEff and CacheRateWeightEff > 0, got probe=%.4f cache=%.4f",
			out.Breakdown.ProbeWeightEff, out.Breakdown.CacheRateWeightEff)
	}
	if math.Abs((out.Breakdown.ProbeWeightEff+out.Breakdown.CacheRateWeightEff)-1.0) > 0.005 {
		t.Fatalf("expected Probe+CacheRate weights to sum to 1.0, got %.4f",
			out.Breakdown.ProbeWeightEff+out.Breakdown.CacheRateWeightEff)
	}
}

func TestEvaluateAccount_CacheRateTurn1ColdStartProtection(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(true),
	}

	// Short window has 1 Turn-1 cold-start request (0% cache hit), while Medium (20 reqs) & Long (60 reqs)
	// have strong 95% cache hit rate. Because cacheDampK = max(dampK, 6.0) = 6.0, the 1 short request
	// is strongly damped (1/(1+6) = 1/7) and MUST NOT crash the account's blended hit rate below warn (80%).
	in := baseEvalInput(1041)
	in.Short = WindowTelemetry{
		SuccessCount:             1,
		InputTokens:              10000,
		CacheReadTokens:          0,
		CacheEligibleRequests:    1,
		CacheEligibleInputTokens: 10000,
	}
	in.Medium = WindowTelemetry{
		SuccessCount:             20,
		InputTokens:              10000,
		CacheReadTokens:          190000,
		CacheEligibleRequests:    20,
		CacheEligibleInputTokens: 200000, // 95%
	}
	in.Long = WindowTelemetry{
		SuccessCount:             60,
		InputTokens:              30000,
		CacheReadTokens:          570000,
		CacheEligibleRequests:    60,
		CacheEligibleInputTokens: 600000, // 95%
	}

	out, _ := EvaluateAccount(in, AccountScoringState{}, cfg, now)
	if out.Breakdown.CacheHitRatePct == nil || *out.Breakdown.CacheHitRatePct < 80.0 {
		t.Fatalf("Turn-1 cold-start protection failed: expected damped blended CacheHitRatePct >= 80%%, got %v",
			out.Breakdown.CacheHitRatePct)
	}
	if out.DynamicScore < 60.0 {
		t.Fatalf("1 cold-start 0%% request in short window must not crash account with 60 high-cache requests: got score=%.2f",
			out.DynamicScore)
	}
}

func TestEvaluateAccount_CacheRateOnly_SafetyGuardrailsAlwaysOverride(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	cfg.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(true),
	}

	highCacheWin := func(n int64) WindowTelemetry {
		tot := n * 10000
		return WindowTelemetry{
			SuccessCount:             n,
			InputTokens:              tot / 25,
			CacheReadTokens:          tot - tot/25, // 96% cache hit
			CacheEligibleRequests:    n,
			CacheEligibleInputTokens: tot,
		}
	}

	// Baseline healthy cache_rate_only score (>= 90).
	inBase := baseEvalInput(1050)
	inBase.Short = highCacheWin(20)
	inBase.Medium = highCacheWin(40)
	inBase.Long = highCacheWin(80)
	outBase, _ := EvaluateAccount(inBase, AccountScoringState{}, cfg, now)
	if outBase.DynamicScore < 90.0 {
		t.Fatalf("expected baseline 96%% cache_rate_only >= 90, got %.2f", outBase.DynamicScore)
	}

	// 1. status="error" -> hard cap 0 & IsFatal=true.
	inErr := inBase
	inErr.Account.ID = 1051
	inErr.Account.Status = "error"
	outErr, _ := EvaluateAccount(inErr, AccountScoringState{}, cfg, now)
	if outErr.DynamicScore != 0 || !outErr.IsFatal || outErr.Breakdown.HardCap == nil || *outErr.Breakdown.HardCap != 0 {
		t.Fatalf("status=error must hard cap to 0 (fatal) in cache_rate_only, got S=%.2f fatal=%v cap=%v",
			outErr.DynamicScore, outErr.IsFatal, outErr.Breakdown.HardCap)
	}

	// 2. 401/403 auth error -> hard cap <= 15 & IsFatal=true.
	inAuth := inBase
	inAuth.Account.ID = 1052
	inAuth.Short.ErrorCount = 1
	inAuth.Short.ClientVisibleErrorCount = 1
	inAuth.Short.ErrorAuthCount = 1
	outAuth, _ := EvaluateAccount(inAuth, AccountScoringState{}, cfg, now)
	if outAuth.DynamicScore > 15.0 || !outAuth.IsFatal || outAuth.Breakdown.HardCap == nil || *outAuth.Breakdown.HardCap > 15.0 {
		t.Fatalf("401/403 auth error must hard cap <= 15 (fatal) in cache_rate_only, got S=%.2f fatal=%v cap=%v",
			outAuth.DynamicScore, outAuth.IsFatal, outAuth.Breakdown.HardCap)
	}

	// 3. Live rate-limit penalty -> RuntimePenalty == 18.0 and score reduced accordingly.
	inRL := inBase
	inRL.Account.ID = 1053
	rlUntil := now.Add(10 * time.Minute)
	inRL.Account.RateLimitResetAt = &rlUntil
	outRL, _ := EvaluateAccount(inRL, AccountScoringState{}, cfg, now)
	if outRL.Breakdown.RuntimePenalty != engPenaltyRateLimited {
		t.Fatalf("expected live rate-limit penalty %.1f in cache_rate_only, got %.2f",
			engPenaltyRateLimited, outRL.Breakdown.RuntimePenalty)
	}
	if math.Abs((outBase.DynamicScore-outRL.DynamicScore)-engPenaltyRateLimited) > 0.05 {
		t.Fatalf("expected score reduced by %.1f under live rate limit: base=%.2f rl=%.2f",
			engPenaltyRateLimited, outBase.DynamicScore, outRL.DynamicScore)
	}
}

func TestEvaluateAccount_ProductionCalibrations_ProbeBoundsBalanceAvoidanceAndStaleLongDecay(t *testing.T) {
	now := time.Date(2026, 12, 9, 3, 53, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	// 1. Idle reasoning probe scenario: 0 online traffic + 3 PASSING reasoning scheduled tests (154s/94s/33s, 24h P50=7.4s)
	//    must NOT collapse into 500+ tail (probe_latency_score >= 50, dynamic_score >= 68).
	t1, t2, t3 := now.Add(-1*time.Minute), now.Add(-11*time.Minute), now.Add(-21*time.Minute)
	inIdleProbe := baseEvalInput(121)
	inIdleProbe.Latency = LatencySignal{
		LatestLatencyMs: testInt64Ptr(154437),
		LatestStatus:    "success",
		LatestTestedAt:  &t1,
		Source:          LatencySourceScheduledTest,
		P50LatencyMs:    testInt64Ptr(7457),
		RecentSamples: []ScheduledTestSample{
			{LatencyMs: 154437, Status: "success", CreatedAt: t1},
			{LatencyMs: 94157, Status: "success", CreatedAt: t2},
			{LatencyMs: 33785, Status: "success", CreatedAt: t3},
		},
	}
	outIdleProbe, _ := EvaluateAccount(inIdleProbe, AccountScoringState{}, cfg, now)
	if outIdleProbe.Breakdown.ProbeLatencyScore < 50.0 || outIdleProbe.DynamicScore < 68.0 {
		t.Fatalf("passing reasoning scheduled_test on idle account must stay near neutral (>=68), got probe=%.2f dyn=%.2f",
			outIdleProbe.Breakdown.ProbeLatencyScore, outIdleProbe.DynamicScore)
	}

	// 2. Single transient non-auth probe failure (preceding probe passed) -> NO hard_cap=55;
	//    2 consecutive non-auth failures -> triggers hard_cap=55.
	inSingleBlip := baseEvalInput(424)
	inSingleBlip.Short = WindowTelemetry{SuccessCount: 20, TTFTSampleCount: 20, TTFTP50Ms: testIntPtr(3000), TTFTP95Ms: testIntPtr(7000)}
	inSingleBlip.Medium = inSingleBlip.Short
	inSingleBlip.Long = inSingleBlip.Short
	inSingleBlip.Latency = LatencySignal{
		LatestStatus:       "failed",
		LatestErrorMessage: "Upstream service temporarily unavailable",
		LatestTestedAt:     &t1,
		Source:             LatencySourceScheduledTest,
		RecentSamples: []ScheduledTestSample{
			{LatencyMs: 2000, Status: "failed", ErrorMessage: "Upstream service temporarily unavailable", CreatedAt: t1},
			{LatencyMs: 4000, Status: "success", CreatedAt: t2},
		},
	}
	outSingleBlip, _ := EvaluateAccount(inSingleBlip, AccountScoringState{}, cfg, now)
	if outSingleBlip.Breakdown.HardCap != nil || !testHasReason(outSingleBlip.Reasons, "probe_single_failure_observed") {
		t.Fatalf("single transient non-auth probe failure after pass should not hard-cap 55, got cap=%v reasons=%v",
			outSingleBlip.Breakdown.HardCap, outSingleBlip.Reasons)
	}

	inConsecFail := inSingleBlip
	inConsecFail.Latency.RecentSamples = []ScheduledTestSample{
		{LatencyMs: 2000, Status: "failed", ErrorMessage: "503", CreatedAt: t1},
		{LatencyMs: 3000, Status: "failed", ErrorMessage: "503", CreatedAt: t2},
	}
	outConsecFail, _ := EvaluateAccount(inConsecFail, AccountScoringState{}, cfg, now)
	if outConsecFail.Breakdown.HardCap == nil || *outConsecFail.Breakdown.HardCap != 55.0 {
		t.Fatalf("2 consecutive non-auth probe failures must apply hard_cap=55, got cap=%v", outConsecFail.Breakdown.HardCap)
	}

	// 3. Persistent balance-exhausted scheduled tests -> realtime avoidance cap=25 & IsBalanceExhausted=true.
	inBalExhausted := baseEvalInput(165)
	inBalExhausted.Latency = LatencySignal{
		RecentBalanceFailCount: 6,
		LatestBalanceFailAt:    &t1,
	}
	outBalExhausted, _ := EvaluateAccount(inBalExhausted, AccountScoringState{}, cfg, now)
	if !outBalExhausted.IsBalanceExhausted || outBalExhausted.DynamicScore > 25.0 || outBalExhausted.SkipPriorityAdjust || !testHasReason(outBalExhausted.Reasons, "probe_balance_exhausted") {
		t.Fatalf("persistent balance exhaustion must cap realtime <=25 and disable hold, got %+v", outBalExhausted)
	}

	// 4. Long-window 100% auth failure: 6h window has 100% auth failures (0 successes) even when short/med are empty -> fatal cap=15.
	inDeadKey := baseEvalInput(418)
	inDeadKey.Long = WindowTelemetry{ErrorCount: 2, ClientVisibleErrorCount: 2, ErrorAuthCount: 2}
	outDeadKey, _ := EvaluateAccount(inDeadKey, AccountScoringState{}, cfg, now)
	if !outDeadKey.IsFatal || outDeadKey.DynamicScore > 15.0 || !testHasReason(outDeadKey.Reasons, "auth_error_detected") {
		t.Fatalf("6h 100%% auth failure must remain fatal cap<=15, got S=%.2f fatal=%v reasons=%v",
			outDeadKey.DynamicScore, outDeadKey.IsFatal, outDeadKey.Reasons)
	}

	// 5. Stale long-only error decay: 2/8 errors (160m old) decay significantly vs fresh errors.
	freshErrAt := now.Add(-10 * time.Minute)
	staleErrAt := now.Add(-160 * time.Minute)
	inLongFresh := baseEvalInput(136)
	inLongFresh.Long = WindowTelemetry{
		SuccessCount: 6, ErrorCount: 2, ClientVisibleErrorCount: 2, Error5xxCount: 2,
		TTFTSampleCount: 6, TTFTP50Ms: testIntPtr(2100), TTFTP95Ms: testIntPtr(2500),
		LastErrorAt: &freshErrAt,
	}
	inLongStale := inLongFresh
	inLongStale.Long.LastErrorAt = &staleErrAt
	outFresh, _ := EvaluateAccount(inLongFresh, AccountScoringState{}, cfg, now)
	outStale, _ := EvaluateAccount(inLongStale, AccountScoringState{}, cfg, now)
	if outStale.Breakdown.ReliabilityScore <= outFresh.Breakdown.ReliabilityScore+20.0 || outStale.DynamicScore <= outFresh.DynamicScore+2.5 {
		t.Fatalf("stale 160m long-only errors must decay meaningfully: fresh(rel=%.2f,dyn=%.2f) vs stale(rel=%.2f,dyn=%.2f)",
			outFresh.Breakdown.ReliabilityScore, outFresh.DynamicScore, outStale.Breakdown.ReliabilityScore, outStale.DynamicScore)
	}
}

func TestEvaluateAccount_LowTPSPenaltySemantics(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	makeWin := func(n int64, tps float64) WindowTelemetry {
		outTok := n * 500
		decMs := int64(math.Round(float64(outTok) * 1000.0 / tps))
		p50 := tps
		return WindowTelemetry{
			SuccessCount:    n,
			TTFTSampleCount: n,
			TTFTP50Ms:       testIntPtr(1200),
			TTFTP95Ms:       testIntPtr(2500),
			DurationP50Ms:   testIntPtr(10000),
			DurationP95Ms:   testIntPtr(15000),
			OutputTokens:    outTok,
			TPSSampleCount:  n,
			TPSP50:          &p50,
			TPSOutputTokens: outTok,
			TPSDecodeMs:     decMs,
		}
	}

	evalAtTPS := func(n int64, tps float64, c telemetry.ScoringConfig) AccountEvalOutput {
		in := baseEvalInput(2001)
		in.Short = makeWin(n, tps)
		in.Medium = makeWin(n, tps)
		in.Long = makeWin(n, tps)
		out, _ := EvaluateAccount(in, AccountScoringState{}, c, now)
		return out
	}

	// 1. Healthy (>30 TPS) and observation band (25..30 TPS) incur ZERO penalty and identical score.
	out45 := evalAtTPS(20, 45.0, cfg)
	out27 := evalAtTPS(20, 27.0, cfg)
	out25 := evalAtTPS(20, 25.0, cfg)
	if out45.Breakdown.TPSPenalty != 0 || out27.Breakdown.TPSPenalty != 0 || out25.Breakdown.TPSPenalty != 0 {
		t.Fatalf("expected 0 TPS penalty for >=25 TPS: p45=%.2f p27=%.2f p25=%.2f",
			out45.Breakdown.TPSPenalty, out27.Breakdown.TPSPenalty, out25.Breakdown.TPSPenalty)
	}
	if out45.DynamicScore != out27.DynamicScore || out27.DynamicScore != out25.DynamicScore {
		t.Fatalf("penalize-only TPS must not alter scores >=25 TPS: s45=%.2f s27=%.2f s25=%.2f",
			out45.DynamicScore, out27.DynamicScore, out25.DynamicScore)
	}
	if out45.Breakdown.TPSValue == nil || *out45.Breakdown.TPSValue != 45.0 || out45.Breakdown.TPSSource != telemetry.TPSSourceDecode {
		t.Fatalf("expected TPSValue=45.0 source=decode, got val=%v src=%q", out45.Breakdown.TPSValue, out45.Breakdown.TPSSource)
	}

	// 2. Below 25 TPS incurs strictly increasing penalty and reduces DynamicScore.
	out20 := evalAtTPS(20, 20.0, cfg)
	out14 := evalAtTPS(20, 14.0, cfg)
	out6 := evalAtTPS(20, 6.0, cfg)
	if !(out20.Breakdown.TPSPenalty > 0 && out20.Breakdown.TPSPenalty < out14.Breakdown.TPSPenalty && out14.Breakdown.TPSPenalty < out6.Breakdown.TPSPenalty) {
		t.Fatalf("expected monotonic TPS penalty below 25: p20=%.2f p14=%.2f p6=%.2f",
			out20.Breakdown.TPSPenalty, out14.Breakdown.TPSPenalty, out6.Breakdown.TPSPenalty)
	}
	if !(out25.DynamicScore > out20.DynamicScore && out20.DynamicScore > out14.DynamicScore && out14.DynamicScore > out6.DynamicScore) {
		t.Fatalf("expected DynamicScore to drop as TPS worsens: s25=%.2f s20=%.2f s14=%.2f s6=%.2f",
			out25.DynamicScore, out20.DynamicScore, out14.DynamicScore, out6.DynamicScore)
	}
	if !testHasReason(out20.Reasons, "low_tps_penalty") || testHasReason(out20.Reasons, "severe_low_tps") {
		t.Fatalf("expected low_tps_penalty (not severe) at 20 TPS, got %v", out20.Reasons)
	}
	if !testHasReason(out14.Reasons, "low_tps_penalty") || !testHasReason(out14.Reasons, "severe_low_tps") {
		t.Fatalf("expected low_tps_penalty + severe_low_tps at 14 TPS (<15), got %v", out14.Reasons)
	}
	lite := out14.Breakdown.ToLite()
	if lite.TPSPenalty != out14.Breakdown.TPSPenalty || lite.TPSValue == nil || *lite.TPSValue != 14.0 {
		t.Fatalf("ToLite must carry TPSValue and TPSPenalty: got %+v", lite)
	}

	// 3. Below min_samples (2 < 3) records TPSValue for visibility but applies 0 penalty.
	outLowN := evalAtTPS(2, 10.0, cfg)
	if outLowN.Breakdown.TPSValue == nil || *outLowN.Breakdown.TPSValue != 10.0 {
		t.Fatalf("expected TPSValue visible even at n=2, got %v", outLowN.Breakdown.TPSValue)
	}
	if outLowN.Breakdown.TPSAvailable || outLowN.Breakdown.TPSPenalty != 0 {
		t.Fatalf("expected n=2 (< min_samples=3) to skip penalty, got avail=%v pen=%.2f",
			outLowN.Breakdown.TPSAvailable, outLowN.Breakdown.TPSPenalty)
	}

	// 4. Disabling TPS in config zeroes penalty while keeping observed TPSValue.
	cfgOff := cfg.Clone()
	cfgOff.TPS.Enabled = telemetry.BoolPtr(false)
	outOff := evalAtTPS(20, 10.0, cfgOff)
	if outOff.Breakdown.TPSEnabled || outOff.Breakdown.TPSPenalty != 0 || outOff.DynamicScore != out25.DynamicScore {
		t.Fatalf("disabled TPS must apply 0 penalty: enabled=%v pen=%.2f score=%.2f vs base=%.2f",
			outOff.Breakdown.TPSEnabled, outOff.Breakdown.TPSPenalty, outOff.DynamicScore, out25.DynamicScore)
	}

	// 5. E2E fallback when decode samples == 0 uses 0.7x gentler penalty.
	inE2E := baseEvalInput(2002)
	e2eWin := WindowTelemetry{
		SuccessCount:       20,
		DurationP50Ms:      testIntPtr(10000),
		DurationP95Ms:      testIntPtr(15000),
		OutputTokens:       20 * 280,
		E2ETPSSampleCount:  20,
		E2ETPSOutputTokens: 20 * 280,
		E2ETPSDurationMs:   20 * 20000, // 14 TPS E2E
	}
	inE2E.Short, inE2E.Medium, inE2E.Long = e2eWin, e2eWin, e2eWin
	outE2E, _ := EvaluateAccount(inE2E, AccountScoringState{}, cfg, now)
	if outE2E.Breakdown.TPSSource != telemetry.TPSSourceE2EFallback || !(outE2E.Breakdown.TPSPenalty > 0 && outE2E.Breakdown.TPSPenalty < out14.Breakdown.TPSPenalty) {
		t.Fatalf("expected E2E fallback gentler penalty than decode at 14 TPS: src=%q pen=%.2f decodePen=%.2f",
			outE2E.Breakdown.TPSSource, outE2E.Breakdown.TPSPenalty, out14.Breakdown.TPSPenalty)
	}
}
