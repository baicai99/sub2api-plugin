package scoring

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func v2IntPtr(v int) *int         { return &v }
func v2Int64Ptr(v int64) *int64   { return &v }
func v2FloatPtr(v float64) *float64 { return &v }

// -----------------------------------------------------------------------------
// 1. Multi-Group Snapshot Replay: Zero Score Inversion
// -----------------------------------------------------------------------------

func TestReplayV2_MultiGroupSnapshot_ZeroScoreInversion(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 8, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.Thresholds{
		TTFTP95GoodMs:    12000,
		TTFTP95WarnMs:    30000,
		ErrorRateGoodPct: 5.0,
		ErrorRateWarnPct: 15.0,
	}

	// Synthetic multi-group telemetry fixtures spanning Group A (fast tier) and Group B/C (standard tier).
	// Shared model peer baselines (reasoning models have naturally higher TTFT P95).
	modelRows := []AccountModelStatsRow{
		// Group A models
		{AccountID: 475, Model: "model-alpha", RequestCount: 1779, TTFTSampleCount: 1779, TTFTP50Ms: v2IntPtr(3701), TTFTP95Ms: v2IntPtr(12646), CacheReadTokens: 93600, CacheEligibleRequests: 1700, CacheEligibleInputTokens: 100000},
		{AccountID: 475, Model: "model-beta", RequestCount: 1418, TTFTSampleCount: 1418, TTFTP50Ms: v2IntPtr(4224), TTFTP95Ms: v2IntPtr(21539), CacheReadTokens: 93700, CacheEligibleRequests: 1400, CacheEligibleInputTokens: 100000},
		{AccountID: 484, Model: "model-alpha", RequestCount: 1236, TTFTSampleCount: 1236, TTFTP50Ms: v2IntPtr(4505), TTFTP95Ms: v2IntPtr(14028), CacheReadTokens: 96100, CacheEligibleRequests: 1200, CacheEligibleInputTokens: 100000},
		{AccountID: 484, Model: "model-beta", RequestCount: 785, TTFTSampleCount: 785, TTFTP50Ms: v2IntPtr(2871), TTFTP95Ms: v2IntPtr(10308), CacheReadTokens: 93700, CacheEligibleRequests: 750, CacheEligibleInputTokens: 100000},
		// Group B/C models
		{AccountID: 399, Model: "model-beta", RequestCount: 468, TTFTSampleCount: 468, TTFTP50Ms: v2IntPtr(3164), TTFTP95Ms: v2IntPtr(11115), CacheReadTokens: 89800, CacheEligibleRequests: 450, CacheEligibleInputTokens: 100000},
		{AccountID: 383, Model: "model-beta", RequestCount: 171, TTFTSampleCount: 171, TTFTP50Ms: v2IntPtr(2098), TTFTP95Ms: v2IntPtr(3848), CacheReadTokens: 82900, CacheEligibleRequests: 170, CacheEligibleInputTokens: 100000},
		{AccountID: 135, Model: "model-beta", RequestCount: 417, TTFTSampleCount: 417, TTFTP50Ms: v2IntPtr(5819), TTFTP95Ms: v2IntPtr(21755), CacheReadTokens: 96200, CacheEligibleRequests: 400, CacheEligibleInputTokens: 100000},
		{AccountID: 143, Model: "model-beta", RequestCount: 1622, TTFTSampleCount: 1622, TTFTP50Ms: v2IntPtr(1823), TTFTP95Ms: v2IntPtr(5800), CacheReadTokens: 73400, CacheEligibleRequests: 1500, CacheEligibleInputTokens: 100000},
	}
	baselines := ComputeModelPeerBaselines(modelRows)

	makeAcc := func(id int64, name string, prio int) telemetry.AccountRuntimeRow {
		return telemetry.AccountRuntimeRow{
			ID: id, Name: name, Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: prio,
		}
	}

	probePassAt := now.Add(-5 * time.Minute)
	probeFailAt := now.Add(-10 * time.Minute)

	type spec struct {
		acc      telemetry.AccountRuntimeRow
		groups   []int64
		short    WindowTelemetry
		med      WindowTelemetry
		long     WindowTelemetry
		lat      LatencySignal
		wantSt   string
		wantTier string
	}

	specs := []spec{
		// 1. Workhorse (#475 profile): 15m=3+1 rec 502, 1h=9+1 rec 502 + 50s outlier TTFT, 6h=234+4 errs, 273 TPS!
		//    v1 buried this at P885 (score 33.9); v2 MUST place it in HEALTHY T1 (P=1)!
		{
			acc:    makeAcc(475, "ch-fast-workhorse-a", 885),
			groups: []int64{115},
			short: WindowTelemetry{
				SuccessCount: 3, ErrorCount: 1, RecoveredFailoverCount: 1, Error5xxCount: 1, Error5xxRecovered: 1,
				TTFTSampleCount: 3, TTFTP50Ms: v2IntPtr(7261), TTFTP95Ms: v2IntPtr(50385),
				TPSSampleCount: 3, TPSP50: v2FloatPtr(273.0), TPSOutputTokens: 2730, TPSDecodeMs: 10000,
			},
			med: WindowTelemetry{
				SuccessCount: 9, ErrorCount: 1, RecoveredFailoverCount: 1, Error5xxCount: 1, Error5xxRecovered: 1,
				TTFTSampleCount: 9, TTFTP50Ms: v2IntPtr(7261), TTFTP95Ms: v2IntPtr(50385),
				TPSSampleCount: 9, TPSP50: v2FloatPtr(273.0), TPSOutputTokens: 8190, TPSDecodeMs: 30000,
			},
			long: WindowTelemetry{
				SuccessCount: 234, ErrorCount: 4, RecoveredFailoverCount: 1, ClientVisibleErrorCount: 3, Error5xxCount: 4, Error5xxRecovered: 1,
				TTFTSampleCount: 234, TTFTP50Ms: v2IntPtr(4000), TTFTP95Ms: v2IntPtr(17100),
				TPSSampleCount: 200, TPSP50: v2FloatPtr(273.0), TPSOutputTokens: 273000, TPSDecodeMs: 1000000,
			},
			wantSt: HealthStateHealthy, wantTier: TierSecondary, // 50s short TTFT P95 fails strict T1 gate -> honest T2 (P10) still leading group over T5/T6
		},
		// 2. Broken zero-success peer: 0 succ, 3 hard errs in 6h.
		//    v1 parked this at P180; v2 MUST lock it in QUARANTINED T5 (P=600)!
		{
			acc:    makeAcc(481, "ch-fast-broken-b", 180),
			groups: []int64{115},
			long: WindowTelemetry{
				SuccessCount: 0, ErrorCount: 3, RecoveredFailoverCount: 1, ClientVisibleErrorCount: 2,
				Error5xxCount: 3, Error5xxRecovered: 1,
			},
			wantSt: HealthStateQuarantined, wantTier: TierQuarantine,
		},
		// 3. Disabled-group dead key (#483 profile): 0 succ, 14 hard-auth 403s in 6h.
		//    MUST stay DEAD T6 (P=950)!
		{
			acc:    makeAcc(483, "ch-fast-revoked-c", 982),
			groups: []int64{115},
			long: WindowTelemetry{
				SuccessCount: 0, ErrorCount: 14, ErrorAuthCount: 14, ErrorHardAuthCount: 14,
			},
			wantSt: HealthStateDead, wantTier: TierDead,
		},
		// 4. Pro leader (#399 profile): 232 reqs/6h, 3 recovered errs, 28.9 TPS, 1 failed synthetic probe.
		//    Online-first probe policy prevents synthetic probe from hurting live healthy channel!
		{
			acc:    makeAcc(399, "pro-leader-a", 6),
			groups: []int64{21, 62},
			med: WindowTelemetry{
				SuccessCount: 40, ErrorCount: 0,
				TTFTSampleCount: 40, TTFTP50Ms: v2IntPtr(3100), TTFTP95Ms: v2IntPtr(10800),
				TPSSampleCount: 35, TPSP50: v2FloatPtr(29.5), TPSOutputTokens: 29500, TPSDecodeMs: 1000000,
			},
			long: WindowTelemetry{
				SuccessCount: 232, ErrorCount: 3, RecoveredFailoverCount: 3, Error5xxCount: 3, Error5xxRecovered: 3,
				TTFTSampleCount: 232, TTFTP50Ms: v2IntPtr(3200), TTFTP95Ms: v2IntPtr(11100),
				TPSSampleCount: 180, TPSP50: v2FloatPtr(28.9), TPSOutputTokens: 144500, TPSDecodeMs: 5000000,
			},
			lat: LatencySignal{
				LatestStatus: "failed", LatestErrorMessage: "Upstream service temporarily unavailable",
				LatestTestedAt: &probeFailAt, Source: LatencySourceScheduledTest,
				RecentSamples: []ScheduledTestSample{
					{Status: "failed", CreatedAt: probeFailAt},
					{Status: "failed", CreatedAt: probeFailAt.Add(-10 * time.Minute)},
				},
			},
			wantSt: HealthStateHealthy, wantTier: TierPrimary,
		},
		// 5. Pro recovered star (#383 profile): 15m=21/0err, 1h=91/2err (97.8% SR!), 6h=209/28err (old outage), 41 TPS.
		//    Adaptive sample pool lets abundant fresh healthy traffic recover cleanly to T1 (P=1) sharing load with #399!
		{
			acc:    makeAcc(383, "pro-recovered-b", 40),
			groups: []int64{21, 62},
			short: WindowTelemetry{
				SuccessCount: 21, ErrorCount: 0,
				TTFTSampleCount: 21, TTFTP50Ms: v2IntPtr(2000), TTFTP95Ms: v2IntPtr(3500),
				TPSSampleCount: 18, TPSP50: v2FloatPtr(45.0), TPSOutputTokens: 18000, TPSDecodeMs: 400000,
			},
			med: WindowTelemetry{
				SuccessCount: 91, ErrorCount: 2, RecoveredFailoverCount: 1, ClientVisibleErrorCount: 1, Error5xxCount: 1, ErrorTimeoutCount: 1, ErrorTimeoutRecovered: 1,
				TTFTSampleCount: 91, TTFTP50Ms: v2IntPtr(2033), TTFTP95Ms: v2IntPtr(3511),
				TPSSampleCount: 80, TPSP50: v2FloatPtr(41.1), TPSOutputTokens: 82200, TPSDecodeMs: 2000000,
			},
			long: WindowTelemetry{
				SuccessCount: 209, ErrorCount: 28, ClientVisibleErrorCount: 27, RecoveredFailoverCount: 1, Error5xxCount: 27, ErrorTimeoutCount: 1, ErrorTimeoutRecovered: 1,
				TTFTSampleCount: 209, TTFTP50Ms: v2IntPtr(2500), TTFTP95Ms: v2IntPtr(12000),
				TPSSampleCount: 180, TPSP50: v2FloatPtr(41.1), TPSOutputTokens: 164400, TPSDecodeMs: 4000000,
			},
			wantSt: HealthStateHealthy, wantTier: TierSecondary, // 28 old 6h errors keep it in T2 behind spotless leader #399 under strict 3.5-pt T1 gate
		},
		// 6. Slow TPS channel (#135 profile): 97% SR, 15.5 TPS! MUST be DEGRADED T4 (P=200), NEVER T1!
		{
			acc:    makeAcc(135, "pro-slow-tps", 134),
			groups: []int64{21, 62},
			long: WindowTelemetry{
				SuccessCount: 375, ErrorCount: 11, RecoveredFailoverCount: 3, ClientVisibleErrorCount: 8, Error5xxCount: 11, Error5xxRecovered: 3,
				TTFTSampleCount: 375, TTFTP50Ms: v2IntPtr(5800), TTFTP95Ms: v2IntPtr(21700),
				TPSSampleCount: 300, TPSP50: v2FloatPtr(15.5), TPSOutputTokens: 46500, TPSDecodeMs: 3000000,
			},
			wantSt: HealthStateDegraded, wantTier: TierDegraded,
		},
		// 7. Real 502 degraded + isolated non-hard 403 (#143 profile): 74 succ + 11 502s + 1 isolated 403 in 1h.
		//    MUST be DEGRADED T4 (P=200) — NOT falsely killed as DEAD T6 (P=950)!
		{
			acc:    makeAcc(143, "pro-busy-403", 817),
			groups: []int64{21, 62},
			med: WindowTelemetry{
				SuccessCount: 74, ErrorCount: 12, ClientVisibleErrorCount: 11, RecoveredFailoverCount: 1,
				Error5xxCount: 10, Error429Count: 1, ErrorAuthCount: 1, // 1/86 = 1.16% non-hard auth blip
				TTFTSampleCount: 74, TTFTP50Ms: v2IntPtr(1716), TTFTP95Ms: v2IntPtr(6213),
				TPSSampleCount: 60, TPSP50: v2FloatPtr(27.7), TPSOutputTokens: 55400, TPSDecodeMs: 2000000,
			},
			long: WindowTelemetry{
				SuccessCount: 264, ErrorCount: 35, ClientVisibleErrorCount: 34, RecoveredFailoverCount: 1,
				Error5xxCount: 33, Error429Count: 1, ErrorAuthCount: 1,
				TTFTSampleCount: 264, TTFTP50Ms: v2IntPtr(1800), TTFTP95Ms: v2IntPtr(6000),
				TPSSampleCount: 220, TPSP50: v2FloatPtr(27.7), TPSOutputTokens: 138500, TPSDecodeMs: 5000000,
			},
			wantSt: HealthStateDegraded, wantTier: TierDegraded,
		},
		// 8. Zero-traffic channel with fresh passing scheduled test (#134 profile): 0 online traffic, 8s scheduled probe.
		//    LatencyMS-first policy immediately proves health without requiring real traffic -> HEALTHY T2 (P=10)!
		{
			acc:    makeAcc(134, "pro-probe-no-traffic", 180),
			groups: []int64{21, 62},
			lat: LatencySignal{
				LatestLatencyMs: v2Int64Ptr(8000), LatestStatus: "success", LatestTestedAt: &probePassAt, Source: LatencySourceScheduledTest,
			},
			wantSt: HealthStateHealthy, wantTier: TierSecondary,
		},
		// 9. Zero-traffic unprobed channel (#139 profile): 0 online traffic AND no scheduled test -> IDLE T3 Standby (P=50).
		{
			acc:    makeAcc(139, "pro-unprobed-idle", 180),
			groups: []int64{21, 62},
			wantSt: HealthStateIdle, wantTier: TierStandby,
		},
	}

	candidates := make([]V2TierCandidate, 0, len(specs))
	evalByID := make(map[int64]V2EvalOutput, len(specs))
	for _, sp := range specs {
		v2Out, _ := EvaluateAccountV2(V2EvalInput{
			Base: AccountEvalInput{
				Account:                  sp.acc,
				OpsMonitoringEnabled:     true,
				IncludeRecoveredFailover: true,
				AuthImmediateUnhealthy:   true,
				Thresholds:               baseTh,
				Short:                    sp.short,
				Medium:                   sp.med,
				Long:                     sp.long,
				Latency:                  sp.lat,
			},
			AccountModelStats:  baselines.ByAccount[sp.acc.ID],
			ModelPeerBaselines: baselines,
		}, AccountScoringState{}, cfg, now)
		evalByID[sp.acc.ID] = v2Out
		candidates = append(candidates, V2TierCandidate{
			Account:  sp.acc,
			GroupIDs: sp.groups,
			Eval:     v2Out,
		})
	}

	assignments := AssignV2GroupTiers(candidates, cfg)

	t.Logf("=== Multi-Group Snapshot Replay (v2) ===")
	for _, sp := range specs {
		ev := evalByID[sp.acc.ID]
		as := assignments[sp.acc.ID]
		t.Logf("  #%-3d %-20s | state=%-11s score=%5.2f | tier=%-2s P=%-3d (v1 was P=%d)",
			sp.acc.ID, sp.acc.Name, ev.Health.State, ev.Eval.DynamicScore, as.Tier, as.TargetPriority, sp.acc.Priority)
		if ev.Health.State != sp.wantSt {
			t.Errorf("#%d %s: got health_state=%q, want %q (score=%.2f, reasons=%v)",
				sp.acc.ID, sp.acc.Name, ev.Health.State, sp.wantSt, ev.Eval.DynamicScore, ev.Eval.Reasons)
		}
		if as.Tier != sp.wantTier {
			t.Errorf("#%d %s: got tier=%q (P=%d), want %q (score=%.2f, leader=%v)",
				sp.acc.ID, sp.acc.Name, as.Tier, as.TargetPriority, sp.wantTier, ev.Eval.DynamicScore, as.GroupLeaderScore)
		}
	}

	// Assert zero score inversion across groups:
	// - Group A healthy workhorse #475 (honest T2 P=10 due to 50s P95 outlier) still strictly leads #481 (P=600) & #483 (P=950);
	// - Group B spotless leader #399 holds T1 (P=1), while recovering #383 holds T2 (P=10) strictly ahead of degraded #135/#143 (P=200)!
	if assignments[475].TargetPriority != 10 {
		t.Fatalf("Group A workhorse #475 (with 50s P95 outlier) expected honest T2 P=10, got P=%d", assignments[475].TargetPriority)
	}
	if assignments[399].TargetPriority != 1 || assignments[383].TargetPriority != 10 {
		t.Fatalf("Group B spotless leader #399 expected P=1 and recovering #383 expected P=10, got #399=P%d #383=P%d",
			assignments[399].TargetPriority, assignments[383].TargetPriority)
	}
	if assignments[481].TargetPriority <= assignments[475].TargetPriority {
		t.Fatalf("SCORE INVERSION: broken #481 (P=%d) beat healthy #475 (P=%d)",
			assignments[481].TargetPriority, assignments[475].TargetPriority)
	}
}

// -----------------------------------------------------------------------------
// 2. 4-Hour (240-Tick) Shadow A/B Backtest: Write Churn >=80% & Flip-Flop >=90% Reduction
// -----------------------------------------------------------------------------

func TestReplayV2_FourHourVolatilityAB_WriteChurnAndFlipFlopReduction(t *testing.T) {
	start := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	v1Cfg := telemetry.DefaultScoringConfig()
	v1Cfg.AlgorithmVersion = telemetry.AlgorithmVersionV1
	v2Cfg := telemetry.DefaultScoringConfig()
	v2Cfg.AlgorithmVersion = telemetry.AlgorithmVersionV2
	baseTh := telemetry.Thresholds{TTFTP95GoodMs: 12000, TTFTP95WarnMs: 30000, ErrorRateGoodPct: 5.0, ErrorRateWarnPct: 15.0}

	// Simulate 6 active accounts over 240 one-minute ticks (4h) with realistic production noise:
	// - mild 15m error jitter (0..2 transient recovered 502s out of 12..30 reqs)
	// - occasional reasoning TTFT spikes (10s..28s)
	// - periodic synthetic probe blips every ~30 ticks
	type simAcc struct {
		id         int64
		name       string
		v1Prio     int
		v2Prio     int
		v1State    AccountScoringState
		v2State    AccountScoringState
		v1Writes   int
		v2Writes   int
		v1LastDir  int
		v2LastDir  int
		v1Flips    int
		v2Flips    int
		baseErrPct float64
		tps        float64
	}

	accs := []*simAcc{
		{id: 1, name: "ch-primary-a", v1Prio: 1, v2Prio: 1, baseErrPct: 0.015, tps: 45},
		{id: 2, name: "ch-primary-b", v1Prio: 6, v2Prio: 1, baseErrPct: 0.025, tps: 38},
		{id: 3, name: "ch-borderline-c", v1Prio: 50, v2Prio: 10, baseErrPct: 0.055, tps: 32},
		{id: 4, name: "ch-noisy-d", v1Prio: 120, v2Prio: 50, baseErrPct: 0.085, tps: 28},
		{id: 5, name: "ch-slow-e", v1Prio: 150, v2Prio: 200, baseErrPct: 0.030, tps: 15},
		{id: 6, name: "ch-flaky-f", v1Prio: 200, v2Prio: 200, baseErrPct: 0.140, tps: 26},
	}

	for tick := 0; tick < 240; tick++ {
		now := start.Add(time.Duration(tick) * time.Minute)
		v2Cands := make([]V2TierCandidate, 0, len(accs))
		v2Evals := make([]V2EvalOutput, len(accs))
		v2After := make([]AccountScoringState, len(accs))
		shorts := make([]WindowTelemetry, len(accs))
		longs := make([]WindowTelemetry, len(accs))

		for i, a := range accs {
			// Deterministic realistic wave + jitter per tick (simulates production traffic).
			wave := (tick + int(a.id)*7) % 19
			sReqs := int64(10 + (wave % 15))
			sErrs := int64(0)
			if wave == 3 || wave == 11 {
				sErrs = int64(1 + int(a.baseErrPct*25))
			} else if wave == 15 && a.baseErrPct >= 0.05 {
				sErrs = int64(2 + int(a.baseErrPct*30))
			}
			if sErrs > sReqs {
				sErrs = sReqs
			}
			mReqs := sReqs*3 + 30
			mErrs := int64(float64(mReqs)*a.baseErrPct) + sErrs
			lReqs := mReqs*4 + 120
			lErrs := int64(float64(lReqs)*a.baseErrPct) + mErrs

			ttftP95 := 9000 + (wave%7)*2600 // swings 9s..24.6s
			ttftP50 := 3200 + (wave%5)*500
			if wave == 7 {
				ttftP95 = 29000 // single reasoning spike
			}

			makeWin := func(tot, err int64, p50, p95 int) WindowTelemetry {
				succ := tot - err
				if succ < 0 {
					succ = 0
				}
				return WindowTelemetry{
					SuccessCount: succ, ErrorCount: err, RecoveredFailoverCount: err / 2, ClientVisibleErrorCount: err - err/2,
					Error5xxCount: err, Error5xxRecovered: err / 2,
					TTFTSampleCount: succ, TTFTP50Ms: v2IntPtr(p50), TTFTP95Ms: v2IntPtr(p95),
					DurationP50Ms: v2IntPtr(p50 * 4), DurationP95Ms: v2IntPtr(p95 * 2),
					TPSSampleCount: succ, TPSP50: v2FloatPtr(a.tps), TPSOutputTokens: int64(a.tps * 100), TPSDecodeMs: 100000,
				}
			}
			sw := makeWin(sReqs, sErrs, ttftP50, ttftP95)
			mw := makeWin(mReqs, mErrs, ttftP50, (ttftP95+11000)/2)
			lw := makeWin(lReqs, lErrs, 3600, 13000)
			shorts[i] = sw
			longs[i] = lw

			// Periodic synthetic probe blip every 25 ticks (simulates scheduled_test noise).
			probeAt := now.Add(-4 * time.Minute)
			latSig := LatencySignal{
				LatestLatencyMs: v2Int64Ptr(6500), LatestStatus: "success", LatestTestedAt: &probeAt, Source: LatencySourceScheduledTest,
				RecentSamples: []ScheduledTestSample{{LatencyMs: 6500, Status: "success", CreatedAt: probeAt}},
			}
			if (tick+int(a.id)*5)%29 == 0 {
				latSig.LatestStatus = "failed"
				latSig.LatestLatencyMs = nil
				latSig.LatestErrorMessage = "Upstream service temporarily unavailable"
				latSig.RecentSamples = []ScheduledTestSample{
					{Status: "failed", CreatedAt: probeAt},
					{Status: "failed", CreatedAt: probeAt.Add(-8 * time.Minute)},
				}
			}

			// --- v1 tick ---
			accV1 := telemetry.AccountRuntimeRow{ID: a.id, Name: a.name, Platform: "openai", Status: "active", Schedulable: true, Priority: a.v1Prio}
			ev1, st1 := EvaluateAccount(AccountEvalInput{
				Account: accV1, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
				Thresholds: baseTh, Short: sw, Medium: mw, Long: lw, Latency: latSig,
			}, a.v1State, v1Cfg, now)
			targetV1 := MapScoreToPriorityWithState(ev1.DynamicScore, a.v1Prio, v1Cfg.Curve)
			h1, next1 := ApplyHysteresis(HysteresisInput{
				AccountID: a.id, CurrentPriority: a.v1Prio, TargetPriorityRaw: targetV1, DynamicScore: ev1.DynamicScore,
				PrevEMAScore: a.v1State.EMAScore, HasPrevEMA: a.v1State.HasEMA, LastAppliedScore: a.v1State.LastAppliedScore,
				IsFatal: ev1.IsFatal, AccountRuntimeStatus: "active", Schedulable: true,
				ShortWindowRequests: sw.TotalRequests(), MediumWindowRequests: mw.TotalRequests(), LongWindowRequests: lw.TotalRequests(),
				ProbeBudgetRemaining: 4,
			}, st1, v1Cfg, now)
			if h1.Changed && h1.ProjectedPriority != a.v1Prio {
				dir := 1
				if h1.ProjectedPriority < a.v1Prio {
					dir = -1
				}
				if a.v1LastDir != 0 && a.v1LastDir != dir {
					a.v1Flips++
				}
				a.v1LastDir = dir
				a.v1Prio = h1.ProjectedPriority
				a.v1Writes++
				ap := a.v1Prio
				as := ev1.DynamicScore
				next1.LastAppliedPriority = &ap
				next1.LastAppliedScore = &as
				next1.LastAppliedAt = &now
				a.v1State = next1
			} else {
				a.v1State = st1
			}

			// --- v2 stage 2 & 3 ---
			accV2 := telemetry.AccountRuntimeRow{ID: a.id, Name: a.name, Platform: "openai", Status: "active", Schedulable: true, Priority: a.v2Prio}
			ev2, st2 := EvaluateAccountV2(V2EvalInput{
				Base: AccountEvalInput{
					Account: accV2, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
					Thresholds: baseTh, Short: sw, Medium: mw, Long: lw, Latency: latSig,
				},
			}, a.v2State, v2Cfg, now)
			v2Evals[i] = ev2
			v2After[i] = st2
			v2Cands = append(v2Cands, V2TierCandidate{
				Account: accV2, GroupIDs: []int64{21}, Eval: ev2, PrevTier: a.v2State.AssignedTier,
			})
		}

		// --- v2 stage 4 (group tiering + dwell control) ---
		assigns := AssignV2GroupTiers(v2Cands, v2Cfg)
		for i, a := range accs {
			ctrl, next2 := ApplyV2Control(V2ControlInput{
				AccountID: a.id, CurrentPriority: a.v2Prio, Assignment: assigns[a.id], Eval: v2Evals[i],
				AccountRuntimeStatus: "active", Schedulable: true,
				ShortWindowRequests: shorts[i].TotalRequests(), ShortWindowSuccesses: shorts[i].SuccessCount,
				ShortWindowHardErrors: shorts[i].Error5xxCount, LongWindowSuccesses: longs[i].SuccessCount,
				ProbeBudgetRemaining: 4,
			}, v2After[i], v2Cfg, now)
			if ctrl.Hysteresis.Changed && ctrl.Hysteresis.ProjectedPriority != a.v2Prio {
				dir := 1
				if ctrl.Hysteresis.ProjectedPriority < a.v2Prio {
					dir = -1
				}
				if a.v2LastDir != 0 && a.v2LastDir != dir {
					a.v2Flips++
				}
				a.v2LastDir = dir
				a.v2Prio = ctrl.Hysteresis.ProjectedPriority
				a.v2Writes++
				ap := a.v2Prio
				as := v2Evals[i].Eval.DynamicScore
				next2.LastAppliedPriority = &ap
				next2.LastAppliedScore = &as
				next2.LastAppliedAt = &now
				a.v2State = next2
			} else {
				// Persist EMA & dwell counter progress just like RunScheduledTick.
				obs := v2After[i]
				obs.PendingTargetTier = next2.PendingTargetTier
				obs.PendingTargetPrio = next2.PendingTargetPrio
				obs.PendingDwellTicks = next2.PendingDwellTicks
				a.v2State = obs
			}
		}
	}

	var totalV1Writes, totalV2Writes, totalV1Flips, totalV2Flips int
	for _, a := range accs {
		totalV1Writes += a.v1Writes
		totalV2Writes += a.v2Writes
		totalV1Flips += a.v1Flips
		totalV2Flips += a.v2Flips
		t.Logf("  %-18s | v1: writes=%2d flips=%2d endP=%3d | v2: writes=%2d flips=%2d endP=%3d",
			a.name, a.v1Writes, a.v1Flips, a.v1Prio, a.v2Writes, a.v2Flips, a.v2Prio)
	}
	writeReductionPct := 100.0 * float64(totalV1Writes-totalV2Writes) / float64(max(totalV1Writes, 1))
	flipReductionPct := 100.0 * float64(totalV1Flips-totalV2Flips) / float64(max(totalV1Flips, 1))
	t.Logf("4h Replay Summary: writes v1=%d -> v2=%d (%.1f%% reduction) | flip-flops v1=%d -> v2=%d (%.1f%% reduction)",
		totalV1Writes, totalV2Writes, writeReductionPct, totalV1Flips, totalV2Flips, flipReductionPct)

	if totalV1Writes < 20 {
		t.Fatalf("expected realistic v1 baseline churn >= 20 writes, got %d", totalV1Writes)
	}
	if writeReductionPct < 80.0 {
		t.Fatalf("KPI FAILED: expected v2 write churn reduction >= 80%%, got %.1f%% (v1=%d, v2=%d)",
			writeReductionPct, totalV1Writes, totalV2Writes)
	}
	if totalV1Flips > 0 && flipReductionPct < 90.0 {
		t.Fatalf("KPI FAILED: expected v2 flip-flop reduction >= 90%%, got %.1f%% (v1=%d, v2=%d)",
			flipReductionPct, totalV1Flips, totalV2Flips)
	}
	// Verify slow-TPS channel (#5) stayed strictly isolated at P=200 and fast primaries stayed at P=1!
	if accs[0].v2Prio != 1 || accs[1].v2Prio != 1 {
		t.Fatalf("expected healthy primaries #1/#2 to remain at P=1, got P%d/P%d", accs[0].v2Prio, accs[1].v2Prio)
	}
	if accs[4].v2Prio < 200 {
		t.Fatalf("expected 15 TPS slow channel #5 isolated at >= P200, got P%d", accs[4].v2Prio)
	}
}

// -----------------------------------------------------------------------------
// 3. Bounded Group-Relative Canary State Machine (Placement, Recovery, Abort, Expiry, Locks)
// -----------------------------------------------------------------------------

func TestReplayV2_CanaryStateMachine_SafePlacementRecoveryAbortAndExpiry(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	demotedOld := now.Add(-45 * time.Minute) // > 30m QuarantineWaitMinutes

	quarAssign := V2TierAssignment{
		AccountID: 484, Tier: TierQuarantine, TargetPriority: 600, GroupBestHealthyPri: 1,
	}
	quarEval := V2EvalOutput{
		Eval:   AccountEvalOutput{AccountID: 484, DynamicScore: 30},
		Health: V2HealthAssessment{State: HealthStateQuarantined},
	}

	// A. Start Canary: priority MUST be strictly behind ALL healthy tiers (T1=1, T2=10, T3=50 -> canaryP=150, NEVER <= 50!)
	ctrlStart, stStart := ApplyV2Control(V2ControlInput{
		AccountID: 484, CurrentPriority: 600, Assignment: quarAssign, Eval: quarEval,
		AccountRuntimeStatus: "active", Schedulable: true,
		ShortWindowRequests: 0, LongWindowHardErrors: 5, GroupCanariesActive: 0, ProbeBudgetRemaining: 4,
	}, AccountScoringState{AccountID: 484, DemotedSince: &demotedOld}, cfg, now)
	if !ctrlStart.Hysteresis.Changed || ctrlStart.Hysteresis.ProjectedPriority <= 50 || ctrlStart.Hysteresis.ProjectedPriority >= 200 {
		t.Fatalf("expected conservative canary priority strictly in (50, 200) behind T3 Standby, got %+v", ctrlStart.Hysteresis)
	}
	if ctrlStart.Hysteresis.ProjectedPriority != 150 {
		t.Fatalf("expected default conservative canary priority P150, got P%d", ctrlStart.Hysteresis.ProjectedPriority)
	}
	if !ctrlStart.ConsumedSlot || stStart.CanaryStartedAt == nil || stStart.CanaryBaselineHardErrs != 5 {
		t.Fatalf("expected canary slot consumed, CanaryStartedAt set, and CanaryBaselineHardErrs=5, got %+v st=%+v", ctrlStart, stStart)
	}

	// B. Group slot cap (MaxCanariesPerGroup=1): second quarantined peer in same group MUST wait!
	ctrlWait, _ := ApplyV2Control(V2ControlInput{
		AccountID: 481, CurrentPriority: 600, Assignment: quarAssign, Eval: quarEval,
		AccountRuntimeStatus: "active", Schedulable: true,
		ShortWindowRequests: 0, GroupCanariesActive: 1, ProbeBudgetRemaining: 3,
	}, AccountScoringState{AccountID: 481, DemotedSince: &demotedOld}, cfg, now)
	if ctrlWait.Hysteresis.Changed {
		t.Fatalf("second quarantined peer must respect MaxCanariesPerGroup=1, got %+v", ctrlWait.Hysteresis)
	}

	// C. Path 1 — Recovery Success: >= 3 healthy requests inside 15m window -> promotes cleanly to Standby (P50)!
	ctrlRec, stRec := ApplyV2Control(V2ControlInput{
		AccountID: 484, CurrentPriority: ctrlStart.Hysteresis.ProjectedPriority, Assignment: quarAssign, Eval: quarEval,
		AccountRuntimeStatus: "active", Schedulable: true,
		ShortWindowRequests: 4, ShortWindowSuccesses: 4, ShortWindowHardErrors: 0,
		LongWindowSuccesses: 4, LongWindowHardErrors: 5,
	}, stStart, cfg, now.Add(5*time.Minute))
	if ctrlRec.CanaryState != "recovered" || ctrlRec.Hysteresis.ProjectedPriority != 50 || stRec.CanaryStartedAt != nil {
		t.Fatalf("expected clean canary recovery to P=50, got state=%q P=%d", ctrlRec.CanaryState, ctrlRec.Hysteresis.ProjectedPriority)
	}

	// D. Path 2 — Instant 1-Error Abort with exponential backoff: ANY single fresh hard error -> aborts immediately back to P=600!
	ctrlAbort, stAbort := ApplyV2Control(V2ControlInput{
		AccountID: 484, CurrentPriority: ctrlStart.Hysteresis.ProjectedPriority, Assignment: quarAssign, Eval: quarEval,
		AccountRuntimeStatus: "active", Schedulable: true,
		ShortWindowRequests: 1, ShortWindowSuccesses: 0, ShortWindowHardErrors: 1, BurstHardErrors: 1,
		LongWindowHardErrors: 6,
	}, stStart, cfg, now.Add(1*time.Minute))
	if ctrlAbort.CanaryState != "aborted_backoff" || ctrlAbort.Hysteresis.ProjectedPriority != 600 || stAbort.CanaryFailCount != 1 || stAbort.CanaryCooldownUntil == nil {
		t.Fatalf("expected instant 1-error canary abort to P=600 with failCount=1 & cooldown, got %+v st=%+v", ctrlAbort, stAbort)
	}

	// E. Path 3 — Bounded Duration Expiry (15m idle): cleanly vacates back to P=600 + ProbeRecommended=true (no P180 limbo!)
	ctrlExp, stExp := ApplyV2Control(V2ControlInput{
		AccountID: 484, CurrentPriority: ctrlStart.Hysteresis.ProjectedPriority, Assignment: quarAssign, Eval: quarEval,
		AccountRuntimeStatus: "active", Schedulable: true, ShortWindowRequests: 0, LongWindowHardErrors: 5,
	}, stStart, cfg, now.Add(16*time.Minute))
	if ctrlExp.CanaryState != "expired_idle" || ctrlExp.Hysteresis.ProjectedPriority != 600 || !ctrlExp.Hysteresis.ProbeRecommended || stExp.CanaryStartedAt != nil {
		t.Fatalf("expected bounded expiry to P=600 with ProbeRecommended, got %+v", ctrlExp)
	}

	// F. Path 4 — Safety Locks: auth-locked or balance-exhausted accounts MUST NEVER start Canary!
	authAt := now.Add(-30 * time.Minute) // inside 120m auth lock
	ctrlAuthLocked, _ := ApplyV2Control(V2ControlInput{
		AccountID: 483, CurrentPriority: 600, Assignment: quarAssign, Eval: quarEval,
		AccountRuntimeStatus: "active", Schedulable: true,
		ShortWindowRequests: 0, GroupCanariesActive: 0, ProbeBudgetRemaining: 4,
	}, AccountScoringState{AccountID: 483, DemotedSince: &demotedOld, LastAuthErrorAt: &authAt}, cfg, now)
	if ctrlAuthLocked.Hysteresis.Changed {
		t.Fatalf("auth-locked account must NEVER start canary, got %+v", ctrlAuthLocked.Hysteresis)
	}
}

// -----------------------------------------------------------------------------
// 4. Legacy Config Zero-Breakage Migration & v1 Instant Rollback Switch
// -----------------------------------------------------------------------------

func TestReplayV2_LegacyConfigMigrationAndV1Rollback(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "account-quality.json")
	// Legacy v1-shaped config (missing algorithm_version, v2, tps, exempt_non_upstream).
	legacyJSON := `{
  "default_window": "1h",
  "auto_refresh_seconds": 30,
  "include_recovered_failovers": true,
  "auth_error_immediate_unhealthy": true,
  "min_sample_count": 8,
  "thresholds": {
    "ttft_p95_good_ms": 12000,
    "ttft_p95_warn_ms": 30000,
    "error_rate_good_pct": 5,
    "error_rate_warn_pct": 15
  },
  "scoring": {
    "enabled": true,
    "preset": "balanced",
    "dimensions": { "reliability": true, "ttft": true, "latency": true, "stability": true, "cache_rate": true },
    "weights": { "reliability": 0.45, "ttft": 0.25, "latency": 0.15, "stability": 0.15, "cache_rate": 0.15 },
    "windows": { "short_minutes": 15, "medium_minutes": 60, "long_minutes": 360, "short_weight": 0.5, "medium_weight": 0.3, "long_weight": 0.2, "window_damp_k": 2 },
    "latency": { "good_ms": 5000, "warn_ms": 18000, "half_life_hours": 6, "max_age_hours": 48, "fail_cap_non_auth": 55, "fail_cap_auth": 15, "fail_recent_hours": 2, "online_recovery_successes": 2, "duration_good_ms": 20000, "duration_warn_ms": 60000, "allow_duration_fallback": true, "probe_bayes_k": 0.25 },
    "reliability": { "prior_score": 72, "bayes_k": 8, "weight_auth": 3, "weight_timeout": 2, "weight_5xx": 1.5, "weight_429": 0.75, "weight_4xx": 0.5, "weight_other": 1, "recovered_failover_factor": 0.7 },
    "cache_rate": { "good_pct": 90, "warn_pct": 80, "min_input_tokens": 16384, "min_requests": 8 },
    "ema": { "alpha_up": 0.25, "alpha_down": 0.55, "reset_gap_minutes": 30 },
    "curve": { "type": "head_cluster_tail_spread", "priority_min": 1, "priority_max": 1000, "head_score_threshold": 80, "head_priority_ceil": 20, "head_exponent": 1.6, "tail_steepness": 2.4, "head_bucket_mode": "tiered", "head_tier_hysteresis": 1.5, "head_tiers": [{"min_score": 92, "priority": 1}, {"min_score": 85, "priority": 6}, {"min_score": 80, "priority": 15}] },
    "hysteresis": { "min_score_delta": 3, "min_priority_delta": 5, "cooldown_seconds": 300, "max_step_up": 150, "emergency_drop_delta": 20, "emergency_bypass": true },
    "anti_starvation": { "enabled": false, "demoted_priority_threshold": 500, "cooldown_minutes": 45, "probe_priority": 180, "probe_budget_per_hour": 4, "auth_lock_minutes": 90, "probe_cooldown_hours": 6 },
    "scheduling": { "mode": "auto", "interval_seconds": 60, "max_changes_per_run": 50, "only_schedulable": true, "pinned_account_ids": [475], "missing_active_data_policy": "hold_priority" },
    "daily": { "default_timezone": "Asia/Shanghai", "retention_days": 90, "today_cache_ttl_seconds": 300, "min_requests_for_decision": 20, "strong_topup_min_requests": 80, "peak_min_requests": 15 }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cs, err := telemetry.NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("legacy config migration failed: %v", err)
	}
	loaded := cs.Get()
	sc := loaded.EffectiveScoring()
	if sc.EffectiveAlgorithmVersion() != telemetry.AlgorithmVersionV2 {
		t.Fatalf("expected legacy config to default to v2, got %q", sc.EffectiveAlgorithmVersion())
	}
	if sc.EffectiveV2().EffectiveCanaryEnabled() != false {
		t.Fatal("expected legacy anti_starvation.enabled=false migrated to v2.canary_enabled=false")
	}
	if sc.EffectiveV2().QuarantineWaitMinutes != 45 || sc.EffectiveV2().AuthLockMinutes != 90 {
		t.Fatalf("expected legacy cooldown/auth_lock migrated, got wait=%d authLock=%d",
			sc.EffectiveV2().QuarantineWaitMinutes, sc.EffectiveV2().AuthLockMinutes)
	}
	if len(sc.Scheduling.PinnedAccountIDs) != 1 || sc.Scheduling.PinnedAccountIDs[0] != 475 {
		t.Fatalf("expected pinned_account_ids preserved, got %v", sc.Scheduling.PinnedAccountIDs)
	}

	// Verify switching v2 <-> v1 changes ScoringProfileHash cleanly (safe EMA reset on switch).
	v2Hash := sc.ScoringProfileHash()
	scV1 := sc.Clone()
	scV1.AlgorithmVersion = telemetry.AlgorithmVersionV1
	v1Hash := scV1.ScoringProfileHash()
	if v1Hash == v2Hash {
		t.Fatalf("switching algorithm_version v2<->v1 must change ScoringProfileHash (both %q)", v2Hash)
	}

	// Verify Service executes v1 cleanly when algorithm_version="v1" (instant rollback check).
	svc, _, _, _, cfgStore := newTestServiceHarness(t)
	cfgV1 := cfgStore.Get()
	cfgV1.Scoring.AlgorithmVersion = telemetry.AlgorithmVersionV1
	if err := cfgStore.Save(cfgV1); err != nil {
		t.Fatalf("save v1 rollback config: %v", err)
	}
	ovV1, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview under v1 rollback failed: %v", err)
	}
	if ovV1.AlgorithmVersion != telemetry.AlgorithmVersionV1 {
		t.Fatalf("expected overview algorithm_version=v1, got %q", ovV1.AlgorithmVersion)
	}
}

// -----------------------------------------------------------------------------
// 5. Historical Invariants Matrix (INV-01, INV-04, INV-08, INV-09)
// -----------------------------------------------------------------------------

func TestReplayV2_HistoricalInvariantsMatrix(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.DefaultConfig().Thresholds

	// INV-04: Persistent balance exhaustion MUST trigger DEAD realtime avoidance.
	balAt := now.Add(-15 * time.Minute)
	balOut, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: telemetry.AccountRuntimeRow{ID: 1, Platform: "openai", Status: "active", Schedulable: true, Priority: 1},
			OpsMonitoringEnabled: true, AuthImmediateUnhealthy: true, Thresholds: baseTh,
			Latency: LatencySignal{RecentBalanceFailCount: 2, LatestBalanceFailAt: &balAt},
		},
	}, AccountScoringState{}, cfg, now)
	if balOut.Health.State != HealthStateDead || !balOut.Health.IsBalanceExhausted || balOut.Eval.DynamicScore > 25.0 {
		t.Fatalf("INV-04 violated: persistent balance exhaustion must be DEAD <=25, got state=%q score=%.2f",
			balOut.Health.State, balOut.Eval.DynamicScore)
	}

	// INV-08: Physical safety guardrails stay active even when Reliability dimension is disabled!
	cfgNoRel := cfg.Clone()
	cfgNoRel.Dimensions.Reliability = telemetry.BoolPtr(false)
	authOut, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: telemetry.AccountRuntimeRow{ID: 2, Platform: "openai", Status: "active", Schedulable: true, Priority: 1},
			OpsMonitoringEnabled: true, AuthImmediateUnhealthy: true, Thresholds: baseTh,
			Medium: WindowTelemetry{SuccessCount: 0, ErrorCount: 3, ErrorAuthCount: 3, ErrorHardAuthCount: 3},
			Long:   WindowTelemetry{SuccessCount: 0, ErrorCount: 3, ErrorAuthCount: 3, ErrorHardAuthCount: 3},
		},
	}, AccountScoringState{}, cfgNoRel, now)
	if authOut.Health.State != HealthStateDead || !authOut.Health.IsFatal || authOut.Eval.DynamicScore > 15.0 {
		t.Fatalf("INV-08 violated: confirmed auth failure must remain DEAD even with reliability disabled, got %+v", authOut.Health)
	}

	// INV-09: Pinned account stays immutable even when health is DEAD.
	ctrlPin, _ := ApplyV2Control(V2ControlInput{
		AccountID: 2, CurrentPriority: 1,
		Assignment: V2TierAssignment{AccountID: 2, Tier: TierDead, TargetPriority: 950},
		Eval: authOut, IsPinned: true, AccountRuntimeStatus: "error", Schedulable: false,
	}, AccountScoringState{}, cfg, now)
	if ctrlPin.Hysteresis.Changed || ctrlPin.Hysteresis.ProjectedPriority != 1 || ctrlPin.Hysteresis.HysteresisStatus != HysteresisPinned {
		t.Fatalf("INV-09 violated: pinned account mutated: %+v", ctrlPin.Hysteresis)
	}
}

// -----------------------------------------------------------------------------
// 6. Burst Incident Replay & Zero-False-Positive Guards
// -----------------------------------------------------------------------------

func TestReplayV2_BurstIncidentProtection(t *testing.T) {
	now := time.Date(2026, 12, 9, 11, 1, 0, 0, time.UTC) // 19:01 Asia/Shanghai
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.DefaultConfig().Thresholds
	recentChange := now.Add(-2 * time.Minute) // inside 600s MinHoldSeconds!

	// Incident 1 (ch-burst-502): 30 successes in 1h, then 3 consecutive user-visible 502s in 64s
	// (5m window: 4 succ + 3 visible 502s = 42.9% >= 30%) -> MUST fast-quarantine in 1 tick, bypassing MinHold & dwell!
	ev422, st422 := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:                  telemetry.AccountRuntimeRow{ID: 422, Name: "ch-burst-502", Platform: "openai", Status: "active", Schedulable: true, Priority: 50},
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    WindowTelemetry{SuccessCount: 15, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
			Medium:                   WindowTelemetry{SuccessCount: 30, ErrorCount: 4, ClientVisibleErrorCount: 3, Error5xxCount: 4, Error5xxRecovered: 1},
			Long:                     WindowTelemetry{SuccessCount: 32, ErrorCount: 4, ClientVisibleErrorCount: 3, Error5xxCount: 4, Error5xxRecovered: 1},
		},
		BurstSuccesses:         4,
		BurstHardErrors:        3,
		BurstVisibleHardErrors: 3,
	}, AccountScoringState{AccountID: 422, HasEMA: true, EMAScore: 82.0, LastEvaluatedAt: &recentChange, LastPriorityChangeAt: &recentChange}, cfg, now)

	if ev422.Health.State != HealthStateQuarantined || !ev422.Health.BurstFastDemote {
		t.Fatalf("#422 3 visible 502s in 64s must trigger QUARANTINED + BurstFastDemote, got %+v", ev422.Health)
	}
	ctrl422, _ := ApplyV2Control(V2ControlInput{
		AccountID: 422, CurrentPriority: 50,
		Assignment: V2TierAssignment{AccountID: 422, Tier: TierQuarantine, TargetPriority: 600, GroupBestHealthyPri: 1},
		Eval: ev422, AccountRuntimeStatus: "active", Schedulable: true,
		ShortWindowRequests: 18, ShortWindowSuccesses: 15, ShortWindowHardErrors: 3, BurstHardErrors: 3,
	}, st422, cfg, now)
	if !ctrl422.Hysteresis.Changed || ctrl422.Hysteresis.ProjectedPriority != 600 {
		t.Fatalf("#422 burst outage must bypass 600s MinHold & dwell to quarantine P600 in 1 tick, got %+v", ctrl422.Hysteresis)
	}

	// Incident 1b (moderate 5m burst): 15 succ + 3 visible 502s (16.7% in [8%, 30%)) -> immediate 1-tick DEGRADED (P200)!
	ev422Mod, st422Mod := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:                  telemetry.AccountRuntimeRow{ID: 4220, Name: "ch-burst-502-mod", Platform: "openai", Status: "active", Schedulable: true, Priority: 1},
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    WindowTelemetry{SuccessCount: 30, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
			Medium:                   WindowTelemetry{SuccessCount: 80, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
			Long:                     WindowTelemetry{SuccessCount: 150, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
		},
		BurstSuccesses:         15,
		BurstHardErrors:        3,
		BurstVisibleHardErrors: 3,
	}, AccountScoringState{AccountID: 4220, HasEMA: true, EMAScore: 90.0, LastEvaluatedAt: &recentChange, LastPriorityChangeAt: &recentChange}, cfg, now)

	if ev422Mod.Health.State != HealthStateDegraded || !ev422Mod.Health.BurstFastDemote {
		t.Fatalf("moderate 5m burst (3/18=16.7%%) must trigger DEGRADED + BurstFastDemote, got %+v", ev422Mod.Health)
	}
	ctrl422Mod, _ := ApplyV2Control(V2ControlInput{
		AccountID: 4220, CurrentPriority: 1,
		Assignment: V2TierAssignment{AccountID: 4220, Tier: TierDegraded, TargetPriority: 200, GroupBestHealthyPri: 1},
		Eval: ev422Mod, AccountRuntimeStatus: "active", Schedulable: true,
		ShortWindowRequests: 33, ShortWindowSuccesses: 30, ShortWindowHardErrors: 3, BurstHardErrors: 3,
	}, st422Mod, cfg, now)
	if !ctrl422Mod.Hysteresis.Changed || ctrl422Mod.Hysteresis.ProjectedPriority != 200 {
		t.Fatalf("moderate 5m burst must fast-demote P1->P200 in 1 tick bypassing MinHold, got %+v", ctrl422Mod.Hysteresis)
	}

	// Incident 2 (dripping stream 502s over 12m): 4 visible 502s in 15m (4/10=40%), diluted by 40 1h successes
	// Even with only 2 errors in the last 5m, 15m visible-hard surge catches it immediately!
	ev120, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:                  telemetry.AccountRuntimeRow{ID: 120, Name: "ch-drip-502", Platform: "openai", Status: "active", Schedulable: true, Priority: 50},
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    WindowTelemetry{SuccessCount: 6, ErrorCount: 4, ClientVisibleErrorCount: 4, Error5xxCount: 4},
			Medium:                   WindowTelemetry{SuccessCount: 40, ErrorCount: 5, ClientVisibleErrorCount: 5, Error5xxCount: 5},
			Long:                     WindowTelemetry{SuccessCount: 80, ErrorCount: 5, ClientVisibleErrorCount: 5, Error5xxCount: 5},
		},
		BurstSuccesses:         2,
		BurstHardErrors:        2,
		BurstVisibleHardErrors: 2,
	}, AccountScoringState{AccountID: 120}, cfg, now)
	if ev120.Health.State != HealthStateQuarantined || !ev120.Health.BurstFastDemote {
		t.Fatalf("#120 15m dripping 4/10 visible 502s must quarantine immediately despite 1h successes, got %+v", ev120.Health)
	}

	// Guard 1 (single recovered 502 in 3 reqs): ZERO burst trigger, stays HEALTHY!
	ev475, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:                  telemetry.AccountRuntimeRow{ID: 475, Name: "ch-rec-502-ok", Platform: "openai", Status: "active", Schedulable: true, Priority: 1},
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    WindowTelemetry{SuccessCount: 3, ErrorCount: 1, RecoveredFailoverCount: 1, Error5xxCount: 1, Error5xxRecovered: 1},
			Medium:                   WindowTelemetry{SuccessCount: 40, ErrorCount: 1, RecoveredFailoverCount: 1, Error5xxCount: 1, Error5xxRecovered: 1},
			Long:                     WindowTelemetry{SuccessCount: 234, ErrorCount: 4, RecoveredFailoverCount: 4, Error5xxCount: 4, Error5xxRecovered: 4},
		},
		BurstSuccesses:         2,
		BurstHardErrors:        1,
		BurstVisibleHardErrors: 0,
	}, AccountScoringState{AccountID: 475}, cfg, now)
	if ev475.Health.State != HealthStateHealthy || ev475.Health.BurstFastDemote {
		t.Fatalf("#475 recovered failover must NOT trigger burst demote, got %+v", ev475.Health)
	}

	// Guard 2 (3 recovered 429s in 138 reqs): ZERO burst trigger, stays HEALTHY!
	ev479, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:                  telemetry.AccountRuntimeRow{ID: 479, Name: "ch-rec-429-ok", Platform: "openai", Status: "active", Schedulable: true, Priority: 1},
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    WindowTelemetry{SuccessCount: 40, ErrorCount: 3, RecoveredFailoverCount: 3, Error429Count: 3, Error429Recovered: 3},
			Medium:                   WindowTelemetry{SuccessCount: 138, ErrorCount: 3, RecoveredFailoverCount: 3, Error429Count: 3, Error429Recovered: 3},
			Long:                     WindowTelemetry{SuccessCount: 171, ErrorCount: 3, RecoveredFailoverCount: 3, Error429Count: 3, Error429Recovered: 3},
		},
		BurstSuccesses:         18,
		BurstHardErrors:        0,
		BurstVisibleHardErrors: 0,
	}, AccountScoringState{AccountID: 479}, cfg, now)
	if ev479.Health.State != HealthStateHealthy || ev479.Health.BurstFastDemote {
		t.Fatalf("#479 recovered 429s must NOT trigger burst demote, got %+v", ev479.Health)
	}

	// Guard 3 (High-volume healthy workhorse: 100 succ + 3 visible 502s = 2.9% < 8%): ZERO false demotion!
	evBig, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:                  telemetry.AccountRuntimeRow{ID: 999, Name: "high-vol-ok", Platform: "openai", Status: "active", Schedulable: true, Priority: 1},
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short:                    WindowTelemetry{SuccessCount: 250, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
			Medium:                   WindowTelemetry{SuccessCount: 600, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
			Long:                     WindowTelemetry{SuccessCount: 1200, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3},
		},
		BurstSuccesses:         100,
		BurstHardErrors:        3,
		BurstVisibleHardErrors: 3,
	}, AccountScoringState{AccountID: 999}, cfg, now)
	if evBig.Health.State != HealthStateHealthy || evBig.Health.BurstFastDemote {
		t.Fatalf("high-volume 2.9%% healthy workhorse must NOT false-trigger burst demote, got %+v", evBig.Health)
	}

	// Guard 4 (Default Scheduling Interval = 30s)
	if cfg.Scheduling.IntervalSeconds != 30 {
		t.Fatalf("expected default scheduling interval_seconds=30, got %d", cfg.Scheduling.IntervalSeconds)
	}
}

// -----------------------------------------------------------------------------
// 6. Sustained Severe TTFT Avg Hard Circuit Breaker,
//    1-Hour Hold, Gradual Canary Recovery, Group Blackout & Manual Override Guards
// -----------------------------------------------------------------------------

func TestReplayV2_SevereTTFTCircuitBreak_1hHold_GradualRecovery(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 1, 36, 12, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.Thresholds{TTFTP95GoodMs: 12000, TTFTP95WarnMs: 30000, ErrorRateGoodPct: 5, ErrorRateWarnPct: 15}

	// Verify production-calibrated anti-jitter defaults
	v2Def := cfg.EffectiveV2()
	if !v2Def.EffectiveTTFTCircuitBreakEnabled() ||
		v2Def.TTFTCircuitBreakAvgMs != 15000 ||
		v2Def.TTFTCircuitBreakMinSamples != 5 ||
		v2Def.TTFTCircuitBreakMinSlowCount != 3 ||
		v2Def.TTFTCircuitBreakMinSpanSeconds != 180 ||
		v2Def.TTFTCircuitBreakConfirmTicks != 3 ||
		v2Def.TTFTCircuitBreakMaxGroupDisablePct != 50 ||
		v2Def.TTFTCircuitBreakMinutes != 60 ||
		!v2Def.EffectiveTTFTCircuitBreakDisableSchedulable() {
		t.Fatalf("unexpected TTFT circuit breaker defaults: %+v", v2Def)
	}

	// Sustained stalled channel telemetry: 0 errors, high TPS (238), good cache (82%),
	// fast 6h history (P50=5.7s), but 15m TTFT Avg exploded to 49.7s across 12 samples
	// (11 slow requests spanning 695s, P50=46.8s, fresh 5m avg=59s)!
	acc134 := telemetry.AccountRuntimeRow{ID: 134, Name: "ch-stalled-ttft", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 1}
	eval1, st1 := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:                  acc134,
			OpsMonitoringEnabled:     true,
			IncludeRecoveredFailover: true,
			AuthImmediateUnhealthy:   true,
			Thresholds:               baseTh,
			Short: WindowTelemetry{
				SuccessCount: 12, TTFTSampleCount: 12,
				TTFTAvgMs: v2IntPtr(49731), TTFTP50Ms: v2IntPtr(46782), TTFTP95Ms: v2IntPtr(93895),
				TTFTSlowCount: 11, TTFTSlowSpanSec: 695,
				DurationP50Ms: v2IntPtr(70329), DurationP95Ms: v2IntPtr(114816),
				TPSSampleCount: 12, TPSOutputTokens: 5400, TPSDecodeMs: 22666, TPSP50: v2FloatPtr(238.0),
				CacheReadTokens: 360000, CacheEligibleRequests: 12, CacheEligibleInputTokens: 450000,
			},
			Medium: WindowTelemetry{
				SuccessCount: 34, TTFTSampleCount: 34,
				TTFTAvgMs: v2IntPtr(24390), TTFTP50Ms: v2IntPtr(9100), TTFTP95Ms: v2IntPtr(71824),
				DurationP50Ms: v2IntPtr(18144), DurationP95Ms: v2IntPtr(102906),
			},
			Long: WindowTelemetry{
				SuccessCount: 70, TTFTSampleCount: 70,
				TTFTAvgMs: v2IntPtr(15436), TTFTP50Ms: v2IntPtr(6310), TTFTP95Ms: v2IntPtr(64630),
				DurationP50Ms: v2IntPtr(15944), DurationP95Ms: v2IntPtr(92326),
			},
		},
		BurstSuccesses:       3,
		BurstTTFTSampleCount: 3,
		BurstTTFTAvgMs:       v2IntPtr(59000),
	}, AccountScoringState{AccountID: 134, HasEMA: true, EMAScore: 88.5, LastEvaluatedAt: &t0, LastPriorityChangeAt: &t0}, cfg, t0)

	if eval1.Health.State != HealthStateDegraded || !eval1.Health.SevereTTFTCircuitBreak || !eval1.Health.BurstFastDemote {
		t.Fatalf("ch-stalled-ttft (49.7s sustained TTFT Avg) MUST emit SevereTTFTCircuitBreak + fast DEGRADED observation, got %+v", eval1.Health)
	}
	if !eval1.Health.HasHardCap || eval1.Health.HardCap > 45.0 {
		t.Fatalf("expected HardCap <= 45 during severe TTFT confirmation, got HasHardCap=%v HardCap=%.2f", eval1.Health.HasHardCap, eval1.Health.HardCap)
	}

	// Stage 4a: During confirmation ticks 1..2, ch-stalled-ttft is placed in T4 Degraded (P=200), already behind healthy T3 standby peers (P=50)
	assigns := AssignV2GroupTiers([]V2TierCandidate{
		{Account: acc134, GroupIDs: []int64{21, 62}, Eval: eval1, PrevTier: TierPrimary},
		{Account: telemetry.AccountRuntimeRow{ID: 159, Name: "ch-standby-peer", Platform: "openai", Status: "active", Schedulable: true, Priority: 50}, GroupIDs: []int64{21, 62}, Eval: V2EvalOutput{Health: V2HealthAssessment{State: HealthStateIdle}}},
	}, cfg)
	if assigns[134].Tier != TierDegraded || assigns[134].TargetPriority != 200 {
		t.Fatalf("expected ch-stalled-ttft pre-confirmation tier=T4 P=200, got %+v", assigns[134])
	}

	// Confirmation Tick 1 (T+0s): Fast-demotes to T4 Degraded (P=200) to immediately divert traffic,
	// does NOT set schedulable=false yet (CB 1/3)!
	ctrlTick1, stTick1 := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              1,
		Assignment:                   assigns[134],
		Eval:                         eval1,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		ShortWindowRequests:          12,
		ShortWindowSuccesses:         12,
		ShortWindowTTFTSamples:       12,
		ShortWindowTTFTAvgMs:         v2IntPtr(49731),
		ShortWindowTTFTSlowCount:     11,
		BurstTTFTSamples:             3,
		BurstTTFTAvgMs:               v2IntPtr(59000),
		BurstTTFTSlowCount:           3,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
		ProbeBudgetRemaining:         4,
	}, st1, cfg, t0)
	if !ctrlTick1.Hysteresis.Changed || ctrlTick1.Hysteresis.ProjectedPriority != 200 || ctrlTick1.Hysteresis.TargetSchedulable != nil {
		t.Fatalf("Confirm Tick 1 expected fast T4 demote (P=200, schedulable unchanged), got %+v", ctrlTick1.Hysteresis)
	}
	if stTick1.PendingTTFTCircuitBreakTicks != 1 || stTick1.CircuitBrokenByPlugin || ctrlTick1.DwellProgress != "CB 1/3" {
		t.Fatalf("Confirm Tick 1 expected PendingTTFTCircuitBreakTicks=1 CB 1/3, got st=%+v dwell=%s", stTick1, ctrlTick1.DwellProgress)
	}

	// Confirmation Tick 2 (T+30s): Stays at T4 P=200, advances to CB 2/3 without disabling schedulable yet!
	ctrlTick2, stTick2 := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              200,
		Assignment:                   assigns[134],
		Eval:                         eval1,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		ShortWindowRequests:          12,
		ShortWindowSuccesses:         12,
		ShortWindowTTFTSamples:       12,
		ShortWindowTTFTAvgMs:         v2IntPtr(49731),
		ShortWindowTTFTSlowCount:     11,
		BurstTTFTSamples:             3,
		BurstTTFTAvgMs:               v2IntPtr(59000),
		BurstTTFTSlowCount:           3,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
		ProbeBudgetRemaining:         4,
	}, stTick1, cfg, t0.Add(30*time.Second))
	if ctrlTick2.Hysteresis.Changed || ctrlTick2.Hysteresis.TargetSchedulable != nil || stTick2.PendingTTFTCircuitBreakTicks != 2 || ctrlTick2.DwellProgress != "CB 2/3" {
		t.Fatalf("Confirm Tick 2 expected hold at P=200 with CB 2/3, got hyst=%+v st=%+v dwell=%s", ctrlTick2.Hysteresis, stTick2, ctrlTick2.DwellProgress)
	}

	// Confirmation Tick 3 (T+60s -> CB 3/3): CONFIRMED! Trips BOTH priority -> 600 (T5) AND TargetSchedulable -> false, holding for 60 minutes!
	tConfirm := t0.Add(60 * time.Second)
	ctrl1, stCB := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              200,
		Assignment:                   assigns[134],
		Eval:                         eval1,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		ShortWindowRequests:          12,
		ShortWindowSuccesses:         12,
		ShortWindowTTFTSamples:       12,
		ShortWindowTTFTAvgMs:         v2IntPtr(49731),
		ShortWindowTTFTSlowCount:     11,
		BurstTTFTSamples:             3,
		BurstTTFTAvgMs:               v2IntPtr(59000),
		BurstTTFTSlowCount:           3,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
		ProbeBudgetRemaining:         4,
	}, stTick2, cfg, tConfirm)

	if !ctrl1.Hysteresis.Changed || ctrl1.Hysteresis.ProjectedPriority != 600 {
		t.Fatalf("Confirm Tick 3 expected demote to P=600, got %+v", ctrl1.Hysteresis)
	}
	if ctrl1.Hysteresis.TargetSchedulable == nil || *ctrl1.Hysteresis.TargetSchedulable != false {
		t.Fatalf("Confirm Tick 3 expected TargetSchedulable=false, got %v", ctrl1.Hysteresis.TargetSchedulable)
	}
	if ctrl1.Hysteresis.HysteresisStatus != HysteresisCircuitBroken || ctrl1.Hysteresis.PriorityAction != PriorityActionCircuitBreak {
		t.Fatalf("Confirm Tick 3 expected circuit_broken/circuit_break, got status=%s action=%s", ctrl1.Hysteresis.HysteresisStatus, ctrl1.Hysteresis.PriorityAction)
	}
	if !stCB.CircuitBrokenByPlugin || stCB.PendingTTFTCircuitBreakTicks != 0 || stCB.CircuitBreakResumeAt == nil || !stCB.CircuitBreakResumeAt.Equal(tConfirm.Add(60*time.Minute)) {
		t.Fatalf("expected CircuitBrokenByPlugin=true with 60m resumeAt and reset pending counter, got %+v", stCB)
	}

	// Tick 2 (T+30m after confirm): Mid-hold, 15m/1h windows are now empty (0 traffic because schedulable=false).
	// Account MUST remain held in circuit_broken (TargetSchedulable=nil, Changed=false)!
	t30 := tConfirm.Add(30 * time.Minute)
	idleEval := V2EvalOutput{
		Eval:   AccountEvalOutput{AccountID: 134, DynamicScore: 72, HasActiveEvidence: false, SkipPriorityAdjust: true},
		Health: V2HealthAssessment{State: HealthStateIdle},
	}
	ctrl2, stHold := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              600,
		Assignment:                   V2TierAssignment{AccountID: 134, Tier: TierStandby, TargetPriority: 50, GroupBestHealthyPri: 1},
		Eval:                         idleEval,
		AccountRuntimeStatus:         "active",
		Schedulable:                  false,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
		ProbeBudgetRemaining:         4,
	}, stCB, cfg, t30)

	if ctrl2.Hysteresis.Changed || ctrl2.Hysteresis.TargetSchedulable != nil || ctrl2.Hysteresis.HysteresisStatus != HysteresisCircuitBroken {
		t.Fatalf("Tick 2 (T+30m) must HOLD inside 1h circuit break, got %+v", ctrl2.Hysteresis)
	}
	if ctrl2.Hysteresis.CooldownRemainingSec != 1800 {
		t.Fatalf("Tick 2 expected 1800s remaining, got %d", ctrl2.Hysteresis.CooldownRemainingSec)
	}
	if !stHold.CircuitBrokenByPlugin {
		t.Fatalf("Tick 2 must keep CircuitBrokenByPlugin=true")
	}

	// Tick 3 (T+60m after confirm): 1 hour elapsed -> Stage 1 Gradual Recovery:
	// Automatically re-enables schedulable=true AND places into conservative Canary slot P=150 (behind T3=50)!
	t60 := tConfirm.Add(60 * time.Minute)
	ctrl3, stCanary := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              600,
		Assignment:                   V2TierAssignment{AccountID: 134, Tier: TierStandby, TargetPriority: 50, GroupBestHealthyPri: 1},
		Eval:                         idleEval,
		AccountRuntimeStatus:         "active",
		Schedulable:                  false,
		LongWindowSuccesses:          70,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
		GroupCanariesActive:          0,
		ProbeBudgetRemaining:         4,
	}, stHold, cfg, t60)

	if !ctrl3.Hysteresis.Changed || ctrl3.Hysteresis.ProjectedPriority != 150 {
		t.Fatalf("Tick 3 (T+60m) expected gradual recovery to Canary P=150, got %+v", ctrl3.Hysteresis)
	}
	if ctrl3.Hysteresis.TargetSchedulable == nil || *ctrl3.Hysteresis.TargetSchedulable != true {
		t.Fatalf("Tick 3 (T+60m) expected TargetSchedulable=true, got %v", ctrl3.Hysteresis.TargetSchedulable)
	}
	if stCanary.CircuitBrokenByPlugin || !stCanary.CanaryFromCircuitBreak || stCanary.CanaryStartedAt == nil {
		t.Fatalf("Tick 3 expected transition from CircuitBrokenByPlugin -> CanaryFromCircuitBreak, got %+v", stCanary)
	}

	// Tick 4a (Branch A: T+65m, Canary gets 3 fast requests avg=4.5s, 0 errors, score=92 -> T1 eligible):
	// Gradual recovery MUST cap graduation at ONE step: T3 Standby (P=50), NEVER leapfrog straight to T1 (P=1)!
	t65 := t60.Add(5 * time.Minute)
	healthyEval := V2EvalOutput{
		Eval:   AccountEvalOutput{AccountID: 134, DynamicScore: 92.0, HasActiveEvidence: true},
		Health: V2HealthAssessment{State: HealthStateHealthy, IsProven: true},
	}
	ctrl4a, stGrad := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              150,
		Assignment:                   V2TierAssignment{AccountID: 134, Tier: TierPrimary, TargetPriority: 1, GroupBestHealthyPri: 1},
		Eval:                         healthyEval,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		ShortWindowRequests:          3,
		ShortWindowSuccesses:         3,
		ShortWindowTTFTSamples:       3,
		ShortWindowTTFTAvgMs:         v2IntPtr(4500),
		LongWindowSuccesses:          73,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
	}, stCanary, cfg, t65)

	if !ctrl4a.Hysteresis.Changed || ctrl4a.Hysteresis.ProjectedPriority != 50 || stGrad.AssignedTier != TierStandby {
		t.Fatalf("Branch A expected strict gradual 1-step promotion to T3 Standby P=50 (not T1 P=1), got prio=%d tier=%s", ctrl4a.Hysteresis.ProjectedPriority, stGrad.AssignedTier)
	}
	if stGrad.CanaryFromCircuitBreak || stGrad.CircuitBreakFailCount != 0 {
		t.Fatalf("Branch A expected clean reset of canary/backoff counters, got %+v", stGrad)
	}

	// Tick 4b (Branch B: T+63m, Canary gets 2 real slow requests avg=28s, SlowCount=2, 0 errors):
	// MUST immediately abort Canary and RE-CIRCUIT-BREAK (schedulable=false, P=600) with 2h exponential backoff!
	t63 := t60.Add(3 * time.Minute)
	ctrl4b, stRebreak := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              150,
		Assignment:                   V2TierAssignment{AccountID: 134, Tier: TierStandby, TargetPriority: 50, GroupBestHealthyPri: 1},
		Eval:                         idleEval,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		ShortWindowRequests:          2,
		ShortWindowSuccesses:         2,
		ShortWindowTTFTSamples:       2,
		ShortWindowTTFTAvgMs:         v2IntPtr(28000),
		ShortWindowTTFTSlowCount:     2,
		LongWindowSuccesses:          72,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
	}, stCanary, cfg, t63)

	if !ctrl4b.Hysteresis.Changed || ctrl4b.Hysteresis.ProjectedPriority != 600 || ctrl4b.Hysteresis.TargetSchedulable == nil || *ctrl4b.Hysteresis.TargetSchedulable != false {
		t.Fatalf("Branch B (0-error slow Canary 28s, 2 slow reqs) must immediately re-circuit-break to P=600 + schedulable=false, got %+v", ctrl4b.Hysteresis)
	}
	if !stRebreak.CircuitBrokenByPlugin || stRebreak.CircuitBreakFailCount != 1 || stRebreak.CircuitBreakResumeAt == nil || !stRebreak.CircuitBreakResumeAt.Equal(t63.Add(2*time.Hour)) {
		t.Fatalf("Branch B expected exponential 2h backoff (failCount=1), got %+v", stRebreak)
	}

	// Tick 4b-outlier: Canary gets 1 outlier slow req (26s) + 1 fast req (4s) -> avg=15s but SlowCount=1 < 2:
	// MUST NOT prematurely abort Canary over a single outlier!
	ctrl4bOutlier, stCanaryStay := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              150,
		Assignment:                   V2TierAssignment{AccountID: 134, Tier: TierStandby, TargetPriority: 50, GroupBestHealthyPri: 1},
		Eval:                         idleEval,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		ShortWindowRequests:          2,
		ShortWindowSuccesses:         2,
		ShortWindowTTFTSamples:       2,
		ShortWindowTTFTAvgMs:         v2IntPtr(15000),
		ShortWindowTTFTSlowCount:     1,
		LongWindowSuccesses:          72,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
	}, stCanary, cfg, t63)
	if ctrl4bOutlier.Hysteresis.PriorityAction == PriorityActionCircuitBreak || stCanaryStay.CircuitBrokenByPlugin {
		t.Fatalf("Canary single-outlier (1 slow + 1 fast = avg 15s, SlowCount=1) must NOT re-circuit-break, got hyst=%+v st=%+v", ctrl4bOutlier.Hysteresis, stCanaryStay)
	}

	// Tick 4c (Branch C: T+75m, Canary window expired with 0 traffic because P=1 peer handled all load):
	// Releases Canary slot into T4 Degraded (P=200, schedulable stays true) so it graduates smoothly T4 -> T3!
	t75 := t60.Add(15 * time.Minute)
	ctrl4c, stIdleStep := ApplyV2Control(V2ControlInput{
		AccountID:                    134,
		CurrentPriority:              150,
		Assignment:                   V2TierAssignment{AccountID: 134, Tier: TierStandby, TargetPriority: 50, GroupBestHealthyPri: 1},
		Eval:                         idleEval,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		ShortWindowRequests:          0,
		LongWindowSuccesses:          70,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
	}, stCanary, cfg, t75)

	if !ctrl4c.Hysteresis.Changed || ctrl4c.Hysteresis.ProjectedPriority != 200 || ctrl4c.Hysteresis.TargetSchedulable != nil {
		t.Fatalf("Branch C (idle post-CB Canary) expected gentle step to T4 Degraded P=200 (keep schedulable=true), got %+v", ctrl4c.Hysteresis)
	}
	if stIdleStep.CanaryStartedAt != nil || stIdleStep.CanaryFromCircuitBreak || stIdleStep.AssignedTier != TierDegraded {
		t.Fatalf("Branch C expected cleared canary & AssignedTier=T4, got %+v", stIdleStep)
	}
}

func TestReplayV2_Burst5mTTFT_And_SafetyGuards(t *testing.T) {
	now := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.Thresholds{TTFTP95GoodMs: 12000, TTFTP95WarnMs: 30000, ErrorRateGoodPct: 5, ErrorRateWarnPct: 15}
	acc := telemetry.AccountRuntimeRow{ID: 501, Name: "test-ch", Platform: "openai", Status: "active", Schedulable: true, Priority: 1}

	// 1. Transient 5m blip guard:
	//    5m has 3 slow requests avg=30s while 15m avg is only 7.4s -> MUST NOT hard circuit-break!
	//    Instead, >10s TTFT penalty smoothly degrades it to DEGRADED (T4) without 1h shutdown.
	evBurstOnly, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 23, TTFTSampleCount: 23, TTFTAvgMs: v2IntPtr(7400), TTFTP50Ms: v2IntPtr(4000), TTFTP95Ms: v2IntPtr(30000), TTFTSlowCount: 3, TTFTSlowSpanSec: 60},
			Medium:               WindowTelemetry{SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: v2IntPtr(5000), TTFTP50Ms: v2IntPtr(3800), TTFTP95Ms: v2IntPtr(18000)},
			Long:                 WindowTelemetry{SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: v2IntPtr(4500), TTFTP50Ms: v2IntPtr(3500), TTFTP95Ms: v2IntPtr(14000)},
		},
		BurstSuccesses:       3,
		BurstTTFTSampleCount: 3,
		BurstTTFTAvgMs:       v2IntPtr(30000),
	}, AccountScoringState{AccountID: 501}, cfg, now)
	if evBurstOnly.Health.SevereTTFTCircuitBreak {
		t.Fatalf("transient 5m blip with healthy 15m avg=7.4s must NOT trip hard circuit breaker, got %+v", evBurstOnly.Health)
	}
	if evBurstOnly.Health.State != HealthStateDegraded || evBurstOnly.Eval.Breakdown.TTFTPenalty < 15.0 {
		t.Fatalf("transient 5m slowness should still receive mandatory >10s TTFT penalty -> DEGRADED, got health=%+v pen=%.1f", evBurstOnly.Health, evBurstOnly.Eval.Breakdown.TTFTPenalty)
	}

	// 2. Single-request outlier guard (2s+2s+2s+2s+68s => n=5, avg=15.2s, SlowCount=1 < 3): MUST NOT circuit break!
	evOutlier, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 5, TTFTSampleCount: 5, TTFTAvgMs: v2IntPtr(15200), TTFTP50Ms: v2IntPtr(2000), TTFTP95Ms: v2IntPtr(68000), TTFTSlowCount: 1, TTFTSlowSpanSec: 0},
			Medium:               WindowTelemetry{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: v2IntPtr(6000), TTFTP50Ms: v2IntPtr(3000), TTFTP95Ms: v2IntPtr(15000)},
			Long:                 WindowTelemetry{SuccessCount: 40, TTFTSampleCount: 40, TTFTAvgMs: v2IntPtr(5000), TTFTP50Ms: v2IntPtr(3000), TTFTP95Ms: v2IntPtr(12000)},
		},
		BurstSuccesses:       3,
		BurstTTFTSampleCount: 3,
		BurstTTFTAvgMs:       v2IntPtr(24000),
	}, AccountScoringState{AccountID: 501}, cfg, now)
	if evOutlier.Health.SevereTTFTCircuitBreak {
		t.Fatalf("single-request outlier (SlowCount=1) must NOT trip circuit breaker, got %+v", evOutlier.Health)
	}

	// 3. Fast-median long-tail guard (n=27, avg=38.8s, p50=3.4s, SlowCount=7 = 26%): MUST NOT circuit break!
	evFastP50, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 27, TTFTSampleCount: 27, TTFTAvgMs: v2IntPtr(38764), TTFTP50Ms: v2IntPtr(3428), TTFTP95Ms: v2IntPtr(90000), TTFTSlowCount: 7, TTFTSlowSpanSec: 682},
			Medium:               WindowTelemetry{SuccessCount: 60, TTFTSampleCount: 60, TTFTAvgMs: v2IntPtr(12000), TTFTP50Ms: v2IntPtr(3400)},
			Long:                 WindowTelemetry{SuccessCount: 120, TTFTSampleCount: 120, TTFTAvgMs: v2IntPtr(8000), TTFTP50Ms: v2IntPtr(3200)},
		},
		BurstSuccesses:       8,
		BurstTTFTSampleCount: 8,
		BurstTTFTAvgMs:       v2IntPtr(20000),
	}, AccountScoringState{AccountID: 501}, cfg, now)
	if evFastP50.Health.SevereTTFTCircuitBreak {
		t.Fatalf("fast-median channel (P50=3.4s, 26%% slow tail) must NOT trip hard circuit breaker, got %+v", evFastP50.Health)
	}

	// 4. Short-burst span guard (3 slow reqs packed inside 71s < 180s min span): MUST NOT circuit break!
	evShortSpan, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 6, TTFTSampleCount: 6, TTFTAvgMs: v2IntPtr(18242), TTFTP50Ms: v2IntPtr(19121), TTFTP95Ms: v2IntPtr(26000), TTFTSlowCount: 3, TTFTSlowSpanSec: 71},
			Medium:               WindowTelemetry{SuccessCount: 30, TTFTSampleCount: 30, TTFTAvgMs: v2IntPtr(8000)},
			Long:                 WindowTelemetry{SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: v2IntPtr(7500)},
		},
		BurstSuccesses:       6,
		BurstTTFTSampleCount: 6,
		BurstTTFTAvgMs:       v2IntPtr(18242),
	}, AccountScoringState{AccountID: 501}, cfg, now)
	if evShortSpan.Health.SevereTTFTCircuitBreak {
		t.Fatalf("short 71s transient burst (< 180s min span) must NOT trip circuit breaker, got %+v", evShortSpan.Health)
	}

	// 5. Stale/recovering 5m guard (15m avg=15.2s span=340s, but 5m has 0 reqs OR already recovered to 5.2s): MUST NOT circuit break!
	evRecovering5m, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 10, TTFTSampleCount: 10, TTFTAvgMs: v2IntPtr(16000), TTFTP50Ms: v2IntPtr(15000), TTFTP95Ms: v2IntPtr(32000), TTFTSlowCount: 5, TTFTSlowSpanSec: 400},
			Medium:               WindowTelemetry{SuccessCount: 30, TTFTSampleCount: 30, TTFTAvgMs: v2IntPtr(10000)},
			Long:                 WindowTelemetry{SuccessCount: 60, TTFTSampleCount: 60, TTFTAvgMs: v2IntPtr(8000)},
		},
		BurstSuccesses:       4,
		BurstTTFTSampleCount: 4,
		BurstTTFTAvgMs:       v2IntPtr(5200),
	}, AccountScoringState{AccountID: 501}, cfg, now)
	if evRecovering5m.Health.SevereTTFTCircuitBreak {
		t.Fatalf("already-recovering channel (5m avg=5.2s) must NOT trip circuit breaker, got %+v", evRecovering5m.Health)
	}
	evStale5m, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 7, TTFTSampleCount: 7, TTFTAvgMs: v2IntPtr(15169), TTFTP50Ms: v2IntPtr(14998), TTFTP95Ms: v2IntPtr(25000), TTFTSlowCount: 3, TTFTSlowSpanSec: 340},
			Medium:               WindowTelemetry{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: v2IntPtr(9000)},
			Long:                 WindowTelemetry{SuccessCount: 40, TTFTSampleCount: 40, TTFTAvgMs: v2IntPtr(7000)},
		},
		BurstSuccesses:       0,
		BurstTTFTSampleCount: 0,
	}, AccountScoringState{AccountID: 501}, cfg, now)
	if evStale5m.Health.SevereTTFTCircuitBreak {
		t.Fatalf("stale idle channel (5m n=0) must NOT trip circuit breaker, got %+v", evStale5m.Health)
	}

	// 6. Dimension isolation guard: when TTFT dimension is disabled (reliability_only), TTFT circuit breaker MUST NOT fire!
	cfgNoTTFT := cfg.Clone()
	cfgNoTTFT.Dimensions.TTFT = telemetry.BoolPtr(false)
	evNoTTFT, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 12, TTFTSampleCount: 12, TTFTAvgMs: v2IntPtr(50000), TTFTP50Ms: v2IntPtr(48000), TTFTP95Ms: v2IntPtr(90000), TTFTSlowCount: 11, TTFTSlowSpanSec: 600},
			Medium:               WindowTelemetry{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: v2IntPtr(40000)},
			Long:                 WindowTelemetry{SuccessCount: 30, TTFTSampleCount: 30, TTFTAvgMs: v2IntPtr(35000)},
		},
		BurstSuccesses:       5,
		BurstTTFTSampleCount: 5,
		BurstTTFTAvgMs:       v2IntPtr(50000),
	}, AccountScoringState{AccountID: 501}, cfgNoTTFT, now)
	if evNoTTFT.Health.SevereTTFTCircuitBreak {
		t.Fatalf("TTFT circuit breaker must honor dimension isolation when dims.TTFT=false")
	}

	// 7. Sustained 5-gate breach + mid-confirmation recovery reset + last-in-group & group-cap guards:
	evSustained, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 10, TTFTSampleCount: 10, TTFTAvgMs: v2IntPtr(35000), TTFTP50Ms: v2IntPtr(32000), TTFTP95Ms: v2IntPtr(60000), TTFTSlowCount: 9, TTFTSlowSpanSec: 420},
			Medium:               WindowTelemetry{SuccessCount: 25, TTFTSampleCount: 25, TTFTAvgMs: v2IntPtr(22000)},
			Long:                 WindowTelemetry{SuccessCount: 60, TTFTSampleCount: 60, TTFTAvgMs: v2IntPtr(12000)},
		},
		BurstSuccesses:       4,
		BurstTTFTSampleCount: 4,
		BurstTTFTAvgMs:       v2IntPtr(38000),
	}, AccountScoringState{AccountID: 501}, cfg, now)
	if !evSustained.Health.SevereTTFTCircuitBreak {
		t.Fatalf("sustained 5-gate severe TTFT breach must emit SevereTTFTCircuitBreak=true, got %+v", evSustained.Health)
	}

	// Mid-confirmation recovery resets PendingTTFTCircuitBreakTicks back to 0 without ever tripping!
	_, stC1 := ApplyV2Control(V2ControlInput{AccountID: 501, CurrentPriority: 1, Assignment: V2TierAssignment{AccountID: 501, Tier: TierDegraded, TargetPriority: 200}, Eval: evSustained, AccountRuntimeStatus: "active", Schedulable: true, TTFTEnabled: true, GroupHasOtherSchedulablePeer: true}, AccountScoringState{AccountID: 501}, cfg, now)
	_, stC2 := ApplyV2Control(V2ControlInput{AccountID: 501, CurrentPriority: 200, Assignment: V2TierAssignment{AccountID: 501, Tier: TierDegraded, TargetPriority: 200}, Eval: evSustained, AccountRuntimeStatus: "active", Schedulable: true, TTFTEnabled: true, GroupHasOtherSchedulablePeer: true}, stC1, cfg, now.Add(30*time.Second))
	if stC2.PendingTTFTCircuitBreakTicks != 2 {
		t.Fatalf("expected 2 confirm ticks before recovery, got %d", stC2.PendingTTFTCircuitBreakTicks)
	}
	_, stReset := ApplyV2Control(V2ControlInput{AccountID: 501, CurrentPriority: 200, Assignment: V2TierAssignment{AccountID: 501, Tier: TierDegraded, TargetPriority: 200}, Eval: evRecovering5m, AccountRuntimeStatus: "active", Schedulable: true, TTFTEnabled: true, GroupHasOtherSchedulablePeer: true}, stC2, cfg, now.Add(60*time.Second))
	if stReset.PendingTTFTCircuitBreakTicks != 0 || stReset.CircuitBrokenByPlugin {
		t.Fatalf("recovery during confirmation must reset PendingTTFTCircuitBreakTicks=0 without tripping, got %+v", stReset)
	}

	// Last-in-group blackout protection (on confirmed tick 3/3): demotes to T5 (600) WITHOUT setting TargetSchedulable=false.
	ctrlLast, stLast := ApplyV2Control(V2ControlInput{
		AccountID:                    501,
		CurrentPriority:              200,
		Assignment:                   V2TierAssignment{AccountID: 501, Tier: TierDegraded, TargetPriority: 200},
		Eval:                         evSustained,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: false,
	}, stC2, cfg, now.Add(60*time.Second))
	if ctrlLast.Hysteresis.ProjectedPriority != 600 || ctrlLast.Hysteresis.TargetSchedulable != nil || stLast.CircuitBrokenByPlugin {
		t.Fatalf("last schedulable account in group must keep schedulable=true (T5 only), got hyst=%+v st=%+v", ctrlLast.Hysteresis, stLast)
	}

	// Group blast-radius cap exceeded (on confirmed tick 3/3): demotes to T5 (600) WITHOUT setting TargetSchedulable=false.
	ctrlCap, stCap := ApplyV2Control(V2ControlInput{
		AccountID:                    501,
		CurrentPriority:              200,
		Assignment:                   V2TierAssignment{AccountID: 501, Tier: TierDegraded, TargetPriority: 200},
		Eval:                         evSustained,
		AccountRuntimeStatus:         "active",
		Schedulable:                  true,
		TTFTEnabled:                  true,
		GroupHasOtherSchedulablePeer: true,
		GroupCircuitBreakCapExceeded: true,
	}, stC2, cfg, now.Add(60*time.Second))
	if ctrlCap.Hysteresis.ProjectedPriority != 600 || ctrlCap.Hysteresis.TargetSchedulable != nil || stCap.CircuitBrokenByPlugin {
		t.Fatalf("group-cap-exceeded account must keep schedulable=true (T5 only), got hyst=%+v st=%+v", ctrlCap.Hysteresis, stCap)
	}

	// 8. Manual early re-enable clears CircuitBrokenByPlugin cleanly without fighting operator.
	resumeFuture := now.Add(45 * time.Minute)
	_, stManualRe := ApplyV2Control(V2ControlInput{
		AccountID:            501,
		CurrentPriority:      600,
		Assignment:           V2TierAssignment{AccountID: 501, Tier: TierStandby, TargetPriority: 50},
		Eval:                 V2EvalOutput{Eval: AccountEvalOutput{AccountID: 501, DynamicScore: 72}, Health: V2HealthAssessment{State: HealthStateIdle}},
		AccountRuntimeStatus: "active",
		Schedulable:          true, // operator manually re-enabled!
		TTFTEnabled:          true,
	}, AccountScoringState{
		AccountID:             501,
		CircuitBrokenByPlugin: true,
		CircuitBrokenAt:       &now,
		CircuitBreakResumeAt:  &resumeFuture,
	}, cfg, now)
	if stManualRe.CircuitBrokenByPlugin || stManualRe.CircuitBreakResumeAt != nil {
		t.Fatalf("manual operator re-enable must clear CircuitBrokenByPlugin, got %+v", stManualRe)
	}
}

type groupedMockRepo struct {
	*mockFeatureRepo
	groups map[int64][]int64
}

func (g *groupedMockRepo) QueryAccountGroupsMap(_ context.Context, _ []int64) (map[int64][]int64, error) {
	out := make(map[int64][]int64, len(g.groups))
	for k, v := range g.groups {
		out[k] = append([]int64(nil), v...)
	}
	return out, nil
}

func TestService_ApplyScheduling_TTFTCircuitBreak_FullEndToEndLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "account-quality.json")
	cfgStore, err := telemetry.NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}
	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.Enabled = true
	sc.Scheduling.Mode = "auto"
	sc.Scheduling.OnlySchedulable = true
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	type apiCall struct {
		Method string
		Path   string
		Body   string
	}
	var callsMu sync.Mutex
	var calls []apiCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		callsMu.Lock()
		calls = append(calls, apiCall{Method: r.Method, Path: r.URL.Path, Body: strings.TrimSpace(string(b))})
		callsMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 134, Name: "ch-stalled-ttft", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 1},
			{ID: 159, Name: "ch-standby-peer", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 50},
			{ID: 383, Name: "ch-manual-off", Platform: "openai", Type: "apikey", Status: "active", Schedulable: false, Priority: 200},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			134: {
				AccountID: 134,
				Short: WindowUsageStats{
					SuccessCount: 12, TTFTSampleCount: 12,
					TTFTAvgMs: v2IntPtr(49731), TTFTP50Ms: v2IntPtr(46782), TTFTP95Ms: v2IntPtr(93895),
					TTFTSlowCount: 11, TTFTSlowSpanSec: 695,
				},
				Medium: WindowUsageStats{
					SuccessCount: 34, TTFTSampleCount: 34,
					TTFTAvgMs: v2IntPtr(24390), TTFTP50Ms: v2IntPtr(9100), TTFTP95Ms: v2IntPtr(71824),
				},
				Long: WindowUsageStats{
					SuccessCount: 70, TTFTSampleCount: 70,
					TTFTAvgMs: v2IntPtr(15436), TTFTP50Ms: v2IntPtr(6310), TTFTP95Ms: v2IntPtr(64630),
				},
				BurstSuccessCount:    3,
				BurstTTFTSampleCount: 3,
				BurstTTFTAvgMs:       v2IntPtr(59000),
				BurstTTFTSlowCount:   3,
			},
			159: {
				AccountID: 159,
				Short:     WindowUsageStats{SuccessCount: 10, TTFTSampleCount: 10, TTFTAvgMs: v2IntPtr(4700), TTFTP50Ms: v2IntPtr(4500), TTFTP95Ms: v2IntPtr(6800)},
				Medium:    WindowUsageStats{SuccessCount: 10, TTFTSampleCount: 10, TTFTAvgMs: v2IntPtr(4700), TTFTP50Ms: v2IntPtr(4500), TTFTP95Ms: v2IntPtr(6800)},
				Long:      WindowUsageStats{SuccessCount: 10, TTFTSampleCount: 10, TTFTAvgMs: v2IntPtr(4700), TTFTP50Ms: v2IntPtr(4500), TTFTP95Ms: v2IntPtr(6800)},
			},
		},
		errorsMulti: map[int64]MultiWindowErrorRow{},
		schedTests:  map[int64]ScheduledTestAggRow{},
	}
	repo := &groupedMockRepo{
		mockFeatureRepo: baseRepo,
		groups:          map[int64][]int64{134: {21}, 159: {21}, 383: {21}},
	}

	store, err := NewStore(filepath.Join(tmpDir, "scoring"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	syncClient := NewSub2APIAdminClient(srv.URL, "test-admin-key")
	svc := NewService(repo, store, cfgStore, syncClient, nil)

	t0 := time.Date(2026, 12, 10, 1, 36, 12, 0, time.UTC)
	svc.nowFunc = func() time.Time { return t0 }
	live := false

	// Confirm Tick 1 (T+0s): #134 fast-demotes to T4 Degraded (P=200), schedulable stays true (CB 1/3).
	// Manually disabled account #383 MUST be skipped with reason="not_schedulable".
	rec1a, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil {
		t.Fatalf("Confirm Tick 1 ApplyScheduling: %v", err)
	}
	var ch134, ch383 *PriorityApplyChange
	for i := range rec1a.Changes {
		if rec1a.Changes[i].AccountID == 134 {
			ch134 = &rec1a.Changes[i]
		}
		if rec1a.Changes[i].AccountID == 383 {
			ch383 = &rec1a.Changes[i]
		}
	}
	if ch134 == nil || ch134.Status != "applied" || ch134.NewPriority != 200 || ch134.SchedulableChanged {
		t.Fatalf("Confirm Tick 1 expected #134 fast demote to T4 P=200 (schedulable unchanged), got %+v", ch134)
	}
	if ch383 == nil || ch383.Status != "skipped" || ch383.Reason != "not_schedulable" {
		t.Fatalf("Confirm Tick 1 expected manually disabled #383 skipped as not_schedulable, got %+v", ch383)
	}
	baseRepo.accounts[0].Priority = 200
	callsMu.Lock()
	calls = nil
	callsMu.Unlock()

	// Confirm Tick 2 (T+30s): #134 holds at T4 P=200 while accumulating CB 2/3 in state.json!
	svc.nowFunc = func() time.Time { return t0.Add(30 * time.Second) }
	rec1b, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil {
		t.Fatalf("Confirm Tick 2 ApplyScheduling: %v", err)
	}
	for i := range rec1b.Changes {
		if rec1b.Changes[i].AccountID == 134 && rec1b.Changes[i].Status != "skipped" {
			t.Fatalf("Confirm Tick 2 expected #134 held at T4 P=200 (CB 2/3), got %+v", rec1b.Changes[i])
		}
	}
	callsMu.Lock()
	calls = nil
	callsMu.Unlock()

	// Confirm Tick 3 (T+60s -> CB 3/3): CONFIRMED! #134 trips -> PUT priority=600 then POST schedulable=false!
	tConfirm := t0.Add(60 * time.Second)
	svc.nowFunc = func() time.Time { return tConfirm }
	rec1, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil {
		t.Fatalf("Confirm Tick 3 ApplyScheduling: %v", err)
	}
	ch134 = nil
	for i := range rec1.Changes {
		if rec1.Changes[i].AccountID == 134 {
			ch134 = &rec1.Changes[i]
		}
	}
	if ch134 == nil || ch134.Status != "applied" || ch134.NewPriority != 600 || !ch134.SchedulableChanged || ch134.NewSchedulable == nil || *ch134.NewSchedulable != false {
		t.Fatalf("Confirm Tick 3 expected #134 applied P=600 schedulable=false, got %+v", ch134)
	}
	callsMu.Lock()
	var calls134 []apiCall
	for _, c := range calls {
		if strings.Contains(c.Path, "/134") {
			calls134 = append(calls134, c)
		}
	}
	calls = nil
	callsMu.Unlock()
	if len(calls134) != 2 ||
		calls134[0].Method != http.MethodPut || calls134[0].Path != "/api/v1/admin/accounts/134" || calls134[0].Body != `{"priority":600}` ||
		calls134[1].Method != http.MethodPost || calls134[1].Path != "/api/v1/admin/accounts/134/schedulable" || calls134[1].Body != `{"schedulable":false}` {
		t.Fatalf("Confirm Tick 3 expected PUT priority=600 then POST schedulable=false for #134, got %+v", calls134)
	}

	// Simulate DB reflecting the applied change (#134 is now priority=600, schedulable=false; #159 now P=1 healthy; #134 has 0 recent traffic)
	baseRepo.accounts[0].Priority = 600
	baseRepo.accounts[0].Schedulable = false
	baseRepo.accounts[1].Priority = 1
	delete(baseRepo.usageMulti, 134)

	// Tick 2 (T+30m after confirm): Mid-hold -> ZERO HTTP calls for #134, state remains CircuitBrokenByPlugin=true!
	svc.nowFunc = func() time.Time { return tConfirm.Add(30 * time.Minute) }
	rec2, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil {
		t.Fatalf("Tick 2 ApplyScheduling: %v", err)
	}
	for _, ch := range rec2.Changes {
		if ch.AccountID == 134 && (ch.Status != "skipped" || ch.Reason != HysteresisCircuitBroken) {
			t.Fatalf("Tick 2 expected #134 skipped/circuit_broken, got %+v", ch)
		}
	}
	callsMu.Lock()
	gotCalls2 := len(calls)
	calls = nil
	callsMu.Unlock()
	if gotCalls2 != 0 {
		t.Fatalf("Tick 2 expected 0 HTTP calls during 1h hold, got %d", gotCalls2)
	}

	// Tick 3 (T+60m after confirm): 1 hour elapsed -> #134 auto-recovers despite only_schedulable=true
	// (PUT priority=150 FIRST, then POST schedulable=true), while manually disabled #383 stays untouched!
	svc.nowFunc = func() time.Time { return tConfirm.Add(60 * time.Minute) }
	rec3, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
	if err != nil {
		t.Fatalf("Tick 3 ApplyScheduling: %v", err)
	}
	var ch134Rec, ch383Rec *PriorityApplyChange
	for i := range rec3.Changes {
		if rec3.Changes[i].AccountID == 134 {
			ch134Rec = &rec3.Changes[i]
		}
		if rec3.Changes[i].AccountID == 383 {
			ch383Rec = &rec3.Changes[i]
		}
	}
	if ch134Rec == nil || ch134Rec.Status != "applied" || ch134Rec.NewPriority != 150 || !ch134Rec.SchedulableChanged || ch134Rec.NewSchedulable == nil || *ch134Rec.NewSchedulable != true {
		t.Fatalf("Tick 3 expected #134 gradual recovery applied P=150 schedulable=true, got %+v", ch134Rec)
	}
	if ch383Rec == nil || ch383Rec.Status != "skipped" || ch383Rec.Reason != "not_schedulable" {
		t.Fatalf("Tick 3 manually disabled #383 must NEVER be auto-enabled, got %+v", ch383Rec)
	}

	callsMu.Lock()
	recCalls := append([]apiCall(nil), calls...)
	callsMu.Unlock()
	if len(recCalls) != 2 ||
		recCalls[0].Method != http.MethodPut || recCalls[0].Path != "/api/v1/admin/accounts/134" || recCalls[0].Body != `{"priority":150}` ||
		recCalls[1].Method != http.MethodPost || recCalls[1].Path != "/api/v1/admin/accounts/134/schedulable" || recCalls[1].Body != `{"schedulable":true}` {
		t.Fatalf("Tick 3 expected PUT priority=150 FIRST then POST schedulable=true SECOND, got %+v", recCalls)
	}

	// Verify persisted state.json transitioned cleanly from CircuitBrokenByPlugin -> CanaryFromCircuitBreak
	stFile, err := store.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	st134 := stFile.Accounts["134"]
	if st134.CircuitBrokenByPlugin || !st134.CanaryFromCircuitBreak || st134.CanaryStartedAt == nil {
		t.Fatalf("expected state.json #134 in CanaryFromCircuitBreak, got %+v", st134)
	}
	if _, err := json.Marshal(stFile); err != nil {
		t.Fatalf("state.json marshal check failed: %v", err)
	}
}

// -----------------------------------------------------------------------------
// 7. Mandatory TTFT > 10s Hard Score Deduction (No Peer Inflation, T1 Bar, T4 Degrade)
// -----------------------------------------------------------------------------

func TestReplayV2_TTFTAbove10s_MandatoryDeduction_And_TierGuards(t *testing.T) {
	now := time.Date(2026, 12, 10, 2, 56, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	baseTh := telemetry.Thresholds{TTFTP95GoodMs: 12000, TTFTP95WarnMs: 30000, ErrorRateGoodPct: 5, ErrorRateWarnPct: 15}

	// Slow peer baseline (e.g. peers averaging 50s P95 so #159 gets ratio=0.27 -> previously washed into 93.6 ttft_score!).
	modelRows := []AccountModelStatsRow{
		{AccountID: 159, Model: "model-alpha", RequestCount: 100, TTFTSampleCount: 100, TTFTP50Ms: v2IntPtr(10013), TTFTP95Ms: v2IntPtr(16179)},
		{AccountID: 134, Model: "model-alpha", RequestCount: 70, TTFTSampleCount: 70, TTFTP50Ms: v2IntPtr(46782), TTFTP95Ms: v2IntPtr(93895)},
		{AccountID: 136, Model: "model-alpha", RequestCount: 50, TTFTSampleCount: 50, TTFTP50Ms: v2IntPtr(4000), TTFTP95Ms: v2IntPtr(7000)},
	}
	baselines := ComputeModelPeerBaselines(modelRows)

	// Case 1: Borderline >10s channel (15m TTFT Avg=10315ms, n=21; 1h avg=7266ms; 0 errors; ratio=0.27).
	// MUST receive mandatory TTFT penalty > 5 pts (NOT diluted by 1h 7.3s), MUST NOT have peer ratio inflate ttftScore,
	// and MUST be barred from T1 Primary when a fast (<=10s) peer exists!
	acc159 := telemetry.AccountRuntimeRow{ID: 159, Name: "ch-borderline-10s", Platform: "openai", Status: "active", Schedulable: true, Priority: 1}
	ev159, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc159,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 21, TTFTSampleCount: 21, TTFTAvgMs: v2IntPtr(10315), TTFTP50Ms: v2IntPtr(10013), TTFTP95Ms: v2IntPtr(16179)},
			Medium:               WindowTelemetry{SuccessCount: 101, TTFTSampleCount: 101, TTFTAvgMs: v2IntPtr(7266), TTFTP50Ms: v2IntPtr(6500), TTFTP95Ms: v2IntPtr(14982)},
			Long:                 WindowTelemetry{SuccessCount: 127, TTFTSampleCount: 127, TTFTAvgMs: v2IntPtr(7100), TTFTP50Ms: v2IntPtr(6200), TTFTP95Ms: v2IntPtr(14500)},
		},
		AccountModelStats:  baselines.ByAccount[159],
		ModelPeerBaselines: baselines,
	}, AccountScoringState{AccountID: 159}, cfg, now)

	if ev159.Eval.Breakdown.TTFTPenalty < 5.0 {
		t.Fatalf("#159 (15m TTFT Avg=10.3s, n=21) must incur mandatory TTFTPenalty >= 5.0, got %.2f", ev159.Eval.Breakdown.TTFTPenalty)
	}
	if ev159.Eval.DynamicScore >= 85.0 {
		t.Fatalf("#159 (10.3s TTFT) must no longer get ~91 inflated score, got %.2f (ttft_score=%.2f, pen=%.2f)",
			ev159.Eval.DynamicScore, ev159.Eval.Breakdown.TTFTScore, ev159.Eval.Breakdown.TTFTPenalty)
	}

	// Fast peer #136 (TTFT Avg=5.5s <= 10s) -> 0 penalty, wins T1 (P=1), while #159 is barred from T1 -> T2 (P=10)!
	acc136 := telemetry.AccountRuntimeRow{ID: 136, Name: "ch-fast-5s", Platform: "openai", Status: "active", Schedulable: true, Priority: 50}
	ev136, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc136,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: v2IntPtr(5500), TTFTP50Ms: v2IntPtr(4000), TTFTP95Ms: v2IntPtr(7000)},
			Medium:               WindowTelemetry{SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: v2IntPtr(5200), TTFTP50Ms: v2IntPtr(4000), TTFTP95Ms: v2IntPtr(7000)},
			Long:                 WindowTelemetry{SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: v2IntPtr(5200), TTFTP50Ms: v2IntPtr(4000), TTFTP95Ms: v2IntPtr(7000)},
		},
		AccountModelStats:  baselines.ByAccount[136],
		ModelPeerBaselines: baselines,
	}, AccountScoringState{AccountID: 136}, cfg, now)

	if ev136.Eval.Breakdown.TTFTPenalty != 0 {
		t.Fatalf("fast 5.5s peer must have TTFTPenalty=0, got %.2f", ev136.Eval.Breakdown.TTFTPenalty)
	}
	assigns := AssignV2GroupTiers([]V2TierCandidate{
		{Account: acc159, GroupIDs: []int64{21}, Eval: ev159, PrevTier: TierPrimary},
		{Account: acc136, GroupIDs: []int64{21}, Eval: ev136, PrevTier: TierStandby},
	}, cfg)
	if assigns[136].Tier != TierPrimary || assigns[136].TargetPriority != 1 {
		t.Fatalf("fast 5.5s peer #136 should take T1 Primary (P=1), got %+v", assigns[136])
	}
	if assigns[159].Tier == TierPrimary {
		t.Fatalf("TTFT-penalized #159 (>10s) must be barred from T1 Primary, got %+v", assigns[159])
	}

	// Case 2: 1h fallback slow channel (15m empty, 1h Avg=14440ms, n=68, 0 errors) -> fallback picks 1h 14.4s -> heavy penalty (>=28) + DEGRADED (T4, P=200)!
	acc475 := telemetry.AccountRuntimeRow{ID: 475, Name: "ch-slow-1h-14s", Platform: "openai", Status: "active", Schedulable: true, Priority: 1}
	ev475, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc475,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{},
			Medium:               WindowTelemetry{SuccessCount: 68, TTFTSampleCount: 68, TTFTAvgMs: v2IntPtr(14440), TTFTP50Ms: v2IntPtr(12000), TTFTP95Ms: v2IntPtr(28026)},
			Long:                 WindowTelemetry{SuccessCount: 500, TTFTSampleCount: 500, TTFTAvgMs: v2IntPtr(11000), TTFTP50Ms: v2IntPtr(8000), TTFTP95Ms: v2IntPtr(25000)},
		},
	}, AccountScoringState{AccountID: 475}, cfg, now)
	if ev475.Eval.Breakdown.TTFTPenalty < 28.0 || ev475.Health.State != HealthStateDegraded {
		t.Fatalf("#475 (1h TTFT Avg=14.4s, n=68) must incur heavy TTFTPenalty >= 28 & DEGRADED, got pen=%.2f hs=%s score=%.2f",
			ev475.Eval.Breakdown.TTFTPenalty, ev475.Health.State, ev475.Eval.DynamicScore)
	}
	if ev475.Eval.DynamicScore >= 65.0 {
		t.Fatalf("#475 (14.4s TTFT) must not keep inflated ~89 score, got %.2f", ev475.Eval.DynamicScore)
	}

	// Case 3: Prompt recovery — once 15m window recovers to 5.5s (n=10), stale 6h 13s slowness incurs 0 penalty!
	evRec, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc475,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 10, TTFTSampleCount: 10, TTFTAvgMs: v2IntPtr(5500), TTFTP50Ms: v2IntPtr(4500), TTFTP95Ms: v2IntPtr(8000)},
			Medium:               WindowTelemetry{SuccessCount: 40, TTFTSampleCount: 40, TTFTAvgMs: v2IntPtr(12500), TTFTP50Ms: v2IntPtr(11000), TTFTP95Ms: v2IntPtr(24000)},
			Long:                 WindowTelemetry{SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: v2IntPtr(13000), TTFTP50Ms: v2IntPtr(11500), TTFTP95Ms: v2IntPtr(26000)},
		},
	}, AccountScoringState{AccountID: 475}, cfg, now)
	if evRec.Eval.Breakdown.TTFTPenalty != 0 {
		t.Fatalf("recovered 15m (5.5s, n=10) must immediately clear TTFTPenalty, got %.2f", evRec.Eval.Breakdown.TTFTPenalty)
	}

	// Case 4: Dimension isolation — dims.TTFT=false -> TTFTPenalty MUST be 0!
	cfgNoTTFT := cfg.Clone()
	cfgNoTTFT.Dimensions.TTFT = telemetry.BoolPtr(false)
	evNoTTFT, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account:              acc159,
			OpsMonitoringEnabled: true,
			Thresholds:           baseTh,
			Short:                WindowTelemetry{SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: v2IntPtr(14000), TTFTP50Ms: v2IntPtr(13000), TTFTP95Ms: v2IntPtr(20000)},
			Medium:               WindowTelemetry{SuccessCount: 40, TTFTSampleCount: 40, TTFTAvgMs: v2IntPtr(14000)},
			Long:                 WindowTelemetry{SuccessCount: 60, TTFTSampleCount: 60, TTFTAvgMs: v2IntPtr(14000)},
		},
	}, AccountScoringState{AccountID: 159}, cfgNoTTFT, now)
	if evNoTTFT.Eval.Breakdown.TTFTPenalty != 0 {
		t.Fatalf("dims.TTFT=false must honor dimension isolation (TTFTPenalty=0), got %.2f", evNoTTFT.Eval.Breakdown.TTFTPenalty)
	}
}

func TestService_ApplyScheduling_TTFTCircuitBreak_GroupBlastRadiusCap(t *testing.T) {
	// Validate new anti-jitter V2 config bounds first.
	v2Bad := telemetry.DefaultScoringV2Cfg()
	v2Bad.TTFTCircuitBreakMaxGroupDisablePct = 95
	if err := telemetry.ValidateScoringV2Config(v2Bad); err == nil {
		t.Fatalf("expected error for max_group_disable_pct=95 (>80)")
	}
	v2Bad2 := telemetry.DefaultScoringV2Cfg()
	v2Bad2.TTFTCircuitBreakMinSlowCount = 6 // > MinSamples(5)
	if err := telemetry.ValidateScoringV2Config(v2Bad2); err == nil {
		t.Fatalf("expected error for min_slow_count > min_samples")
	}
	v2Bad3 := telemetry.DefaultScoringV2Cfg()
	v2Bad3.TTFTCircuitBreakMinSpanSeconds = 10 // < 30
	if err := telemetry.ValidateScoringV2Config(v2Bad3); err == nil {
		t.Fatalf("expected error for min_span_seconds=10 (<30)")
	}

	// Group blast-radius cap scenario:
	// 5 active accounts total: #481 healthy (6s), #483 DEAD (auth failed), and 3 sustained-stalled accounts:
	// #479 (165s), #484 (50s), #475 (18s).
	// Usable non-DEAD pool = 4 accounts -> default max_group_disable_pct=50% allows at most floor(4*0.5)=2 disabled!
	// Worst 2 (#479 165s and #484 50s) MUST be disabled (schedulable=false, P=600), while #475 (18s) MUST stay
	// schedulable=true at T5 (P=600) with group-cap protection so 50% (2/4) of the group stays alive!
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}
	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.Enabled = true
	sc.Scheduling.Mode = "auto"
	sc.Scheduling.OnlySchedulable = true
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	makeStalledUsage := func(id int64, avgMs, p50Ms int, n, slowN, spanS int64) MultiWindowUsageRow {
		return MultiWindowUsageRow{
			AccountID: id,
			Short: WindowUsageStats{
				SuccessCount: n, TTFTSampleCount: n,
				TTFTAvgMs: v2IntPtr(avgMs), TTFTP50Ms: v2IntPtr(p50Ms), TTFTP95Ms: v2IntPtr(avgMs + 10000),
				TTFTSlowCount: slowN, TTFTSlowSpanSec: spanS,
			},
			Medium:               WindowUsageStats{SuccessCount: n * 2, TTFTSampleCount: n * 2, TTFTAvgMs: v2IntPtr(avgMs)},
			Long:                 WindowUsageStats{SuccessCount: n * 3, TTFTSampleCount: n * 3, TTFTAvgMs: v2IntPtr(avgMs)},
			BurstSuccessCount:    3,
			BurstTTFTSampleCount: 3,
			BurstTTFTAvgMs:       v2IntPtr(avgMs),
			BurstTTFTSlowCount:   3,
		}
	}

	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 475, Name: "ch-stalled-18s", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 50},
			{ID: 479, Name: "ch-stalled-165s", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 50},
			{ID: 481, Name: "ch-healthy-6s", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 1},
			{ID: 483, Name: "ch-dead-auth", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 950},
			{ID: 484, Name: "ch-stalled-50s", Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Priority: 50},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			475: makeStalledUsage(475, 18000, 17500, 20, 12, 600),
			479: makeStalledUsage(479, 165000, 115000, 5, 5, 352),
			481: {
				AccountID: 481,
				Short:     WindowUsageStats{SuccessCount: 30, TTFTSampleCount: 30, TTFTAvgMs: v2IntPtr(6000), TTFTP50Ms: v2IntPtr(5500), TTFTP95Ms: v2IntPtr(9000)},
				Medium:    WindowUsageStats{SuccessCount: 60, TTFTSampleCount: 60, TTFTAvgMs: v2IntPtr(6000)},
				Long:      WindowUsageStats{SuccessCount: 120, TTFTSampleCount: 120, TTFTAvgMs: v2IntPtr(6000)},
			},
			484: makeStalledUsage(484, 50000, 36000, 11, 11, 680),
		},
		errorsMulti: map[int64]MultiWindowErrorRow{
			483: {
				AccountID: 483,
				Medium:    WindowErrorStats{ErrorCount: 5, ErrorAuthCount: 5, ErrorHardAuthCount: 5},
				Long:      WindowErrorStats{ErrorCount: 5, ErrorAuthCount: 5, ErrorHardAuthCount: 5},
			},
		},
		schedTests: map[int64]ScheduledTestAggRow{},
	}
	repo := &groupedMockRepo{
		mockFeatureRepo: baseRepo,
		groups:          map[int64][]int64{475: {115}, 479: {115}, 481: {115}, 483: {115}, 484: {115}},
	}
	store, err := NewStore(filepath.Join(tmpDir, "scoring"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	svc := NewService(repo, store, cfgStore, NewSub2APIAdminClient(srv.URL, "test-key"), nil)
	t0 := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	live := false

	// Run 3 confirmation ticks (T+0s, T+30s, T+60s), updating in-memory DB priority after each tick.
	var lastChanges []PriorityApplyChange
	for tick := 0; tick < 3; tick++ {
		ts := t0.Add(time.Duration(tick*30) * time.Second)
		svc.nowFunc = func() time.Time { return ts }
		rec, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
		if err != nil {
			t.Fatalf("Tick %d ApplyScheduling: %v", tick+1, err)
		}
		lastChanges = rec.Changes
		for _, ch := range rec.Changes {
			if ch.Status != "applied" {
				continue
			}
			for j := range baseRepo.accounts {
				if baseRepo.accounts[j].ID == ch.AccountID {
					baseRepo.accounts[j].Priority = ch.NewPriority
					if ch.SchedulableChanged && ch.NewSchedulable != nil {
						baseRepo.accounts[j].Schedulable = *ch.NewSchedulable
					}
				}
			}
		}
	}

	byID := make(map[int64]PriorityApplyChange)
	for _, ch := range lastChanges {
		byID[ch.AccountID] = ch
	}

	// Worst 2 (#479 165s & #484 50s) MUST be disabled (P=600 + schedulable=false).
	for _, id := range []int64{479, 484} {
		ch := byID[id]
		if ch.Status != "applied" || ch.NewPriority != 600 || !ch.SchedulableChanged || ch.NewSchedulable == nil || *ch.NewSchedulable != false {
			t.Fatalf("worst stalled #%d expected P=600 + schedulable=false, got %+v", id, ch)
		}
	}
	// 3rd stalled (#475 18s) MUST stay schedulable=true (capped at T5 P=600) to preserve 50% group capacity!
	ch475 := byID[475]
	if ch475.Status != "applied" || ch475.NewPriority != 600 || ch475.SchedulableChanged {
		t.Fatalf("#475 (3rd stalled, exceeds 50%% group cap) must demote to T5 P=600 WITHOUT disabling schedulable, got %+v", ch475)
	}
	// Verify live schedulable non-DEAD accounts left in group == 2 (#481 + #475 = 50% of 4 usable)!
	schedNonDead := 0
	for _, a := range baseRepo.accounts {
		if a.ID != 483 && a.Schedulable {
			schedNonDead++
		}
	}
	if schedNonDead != 2 {
		t.Fatalf("group must retain exactly 2/4 (50%%) schedulable non-DEAD accounts, got %d", schedNonDead)
	}
}

// -----------------------------------------------------------------------------
// 11. LatencyMS-First Weight Hierarchy, Zero-Traffic Promotion & Continuity
// -----------------------------------------------------------------------------

func TestV2_LatencyMSFirst_WeightHierarchyZeroTrafficAndSecondTierGuardrails(t *testing.T) {
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	th := telemetry.DefaultConfig().Thresholds

	// 1. Default weights focus 95.2% on the 4 core pillars (Reliability=0.30, TTFT=0.25, Latency=0.25, CacheRate=0.20, Stability=0.05)
	//    with CacheRate enabled by default.
	if cfg.Weights.Latency != 0.25 || cfg.Weights.TTFT != 0.25 || cfg.Weights.Reliability != 0.30 || cfg.Weights.Stability != 0.05 || cfg.Weights.CacheRate != 0.20 {
		t.Fatalf("unexpected four-pillar default weights: %+v", cfg.Weights)
	}
	if !cfg.EffectiveDimensions().CacheRate {
		t.Fatalf("expected CacheRate enabled by default in DefaultScoringConfig")
	}
	if cfg.EffectiveV2().MinProvenSamples != 2.0 {
		t.Fatalf("expected MinProvenSamples default == 2.0, got %.1f", cfg.EffectiveV2().MinProvenSamples)
	}

	probeAt := now.Add(-3 * time.Minute)
	makeProbe := func(ms int64) LatencySignal {
		return LatencySignal{
			LatestLatencyMs: v2Int64Ptr(ms),
			LatestStatus:    "success",
			LatestTestedAt:  &probeAt,
			Source:          LatencySourceScheduledTest,
			P50LatencyMs:    v2Int64Ptr(ms),
			RecentSamples: []ScheduledTestSample{
				{LatencyMs: ms, Status: "success", CreatedAt: probeAt},
				{LatencyMs: ms, Status: "success", CreatedAt: probeAt.Add(-10 * time.Minute)},
				{LatencyMs: ms, Status: "success", CreatedAt: probeAt.Add(-20 * time.Minute)},
			},
		}
	}

	// 2. Zero-traffic fast probed account (2.5s) -> immediately proven HEALTHY >= 85 -> T1 Primary (P=1)!
	fastAcc := telemetry.AccountRuntimeRow{ID: 701, Name: "fast-zero-traffic", Platform: "openai", Status: "active", Schedulable: true, Priority: 50}
	outFast0, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: fastAcc, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Latency: makeProbe(2500),
		},
	}, AccountScoringState{}, cfg, now)
	if !outFast0.Health.IsProven || outFast0.Health.State != HealthStateHealthy || outFast0.Eval.DynamicScore < 85.0 {
		t.Fatalf("zero-traffic fast probed account must be proven HEALTHY >=85, got proven=%v state=%s score=%.2f",
			outFast0.Health.IsProven, outFast0.Health.State, outFast0.Eval.DynamicScore)
	}
	if outFast0.Eval.Breakdown.ProbeWeightEff != 1.0 || outFast0.Eval.ConfidenceLabel != ConfidenceHigh {
		t.Fatalf("expected ProbeWeightEff=1.0 and Confidence=high, got w=%.4f conf=%s",
			outFast0.Eval.Breakdown.ProbeWeightEff, outFast0.Eval.ConfidenceLabel)
	}

	// 3. Zero-traffic slow probed account (35s) -> immediately DEGRADED (< 45, no artificial 50 floor!) -> T4 (P=200)!
	slowAcc := telemetry.AccountRuntimeRow{ID: 702, Name: "slow-zero-traffic", Platform: "openai", Status: "active", Schedulable: true, Priority: 50}
	outSlow0, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: slowAcc, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Latency: makeProbe(35000),
		},
	}, AccountScoringState{}, cfg, now)
	if !outSlow0.Health.IsProven || outSlow0.Health.State != HealthStateDegraded || outSlow0.Eval.DynamicScore >= 45.0 {
		t.Fatalf("zero-traffic 35s slow probed account must be proven DEGRADED <45, got proven=%v state=%s score=%.2f",
			outSlow0.Health.IsProven, outSlow0.Health.State, outSlow0.Eval.DynamicScore)
	}

	assigns := AssignV2GroupTiers([]V2TierCandidate{
		{Account: fastAcc, GroupIDs: []int64{21}, Eval: outFast0},
		{Account: slowAcc, GroupIDs: []int64{21}, Eval: outSlow0},
	}, cfg)
	if assigns[701].Tier != TierPrimary || assigns[701].TargetPriority != 1 {
		t.Fatalf("zero-traffic fast probed account must immediately reach T1 (P=1), got %+v", assigns[701])
	}
	if assigns[702].Tier != TierDegraded || assigns[702].TargetPriority != 200 {
		t.Fatalf("zero-traffic slow probed account must immediately drop to T4 (P=200), got %+v", assigns[702])
	}

	// 4. Continuity at nOnline = 0 -> 1 -> 200:
	//    - Adding 1 healthy real request must NOT drop score (zero cliff);
	//    - Even at 200 real requests, latency_ms NEVER drops to 0 (ProbeWeightEff stays ~24-30% while online dims lead)!
	oneReqWin := WindowTelemetry{
		SuccessCount: 1, TTFTSampleCount: 1, TTFTAvgMs: v2IntPtr(2000), TTFTP50Ms: v2IntPtr(2000), TTFTP95Ms: v2IntPtr(2000),
		DurationP50Ms: v2IntPtr(5000), DurationP95Ms: v2IntPtr(5000),
	}
	outFast1, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: fastAcc, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Short: oneReqWin, Medium: oneReqWin, Long: oneReqWin, Latency: makeProbe(2500),
		},
	}, AccountScoringState{}, cfg, now)
	if outFast1.Eval.DynamicScore < outFast0.Eval.DynamicScore-1.0 {
		t.Fatalf("score cliff on 1st healthy request: 0-req=%.2f -> 1-req=%.2f", outFast0.Eval.DynamicScore, outFast1.Eval.DynamicScore)
	}

	heavyWin := WindowTelemetry{
		SuccessCount: 200, TTFTSampleCount: 200, TTFTAvgMs: v2IntPtr(2200), TTFTP50Ms: v2IntPtr(2000), TTFTP95Ms: v2IntPtr(3500),
		DurationP50Ms: v2IntPtr(6000), DurationP95Ms: v2IntPtr(9000),
	}
	outFast200, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: fastAcc, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Short: heavyWin, Medium: heavyWin, Long: heavyWin, Latency: makeProbe(2500),
		},
	}, AccountScoringState{}, cfg, now)
	if !outFast200.Eval.Breakdown.ProbeAvailable || outFast200.Eval.Breakdown.ProbeWeightEff < 0.20 || outFast200.Eval.Breakdown.ProbeWeightEff > 0.35 || outFast200.Eval.LatencySource != LatencySourceScheduledTest {
		t.Fatalf("abundant online traffic must keep balanced latency_ms weight (0.20..0.35): avail=%v probeW=%.4f src=%q",
			outFast200.Eval.Breakdown.ProbeAvailable, outFast200.Eval.Breakdown.ProbeWeightEff, outFast200.Eval.LatencySource)
	}

	// 5. Second-tier guardrails ALWAYS protect users even when latency_ms is fast (2.5s):
	//    5a) Real TTFT Avg = 14s (n=5) -> mandatory TTFTPenalty >= 15 -> DEGRADED!
	slowTTFTWin := WindowTelemetry{
		SuccessCount: 10, TTFTSampleCount: 10, TTFTAvgMs: v2IntPtr(14500), TTFTP50Ms: v2IntPtr(14000), TTFTP95Ms: v2IntPtr(19000),
		DurationP50Ms: v2IntPtr(22000), DurationP95Ms: v2IntPtr(28000),
	}
	outFastProbeSlowTTFT, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: fastAcc, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Short: slowTTFTWin, Medium: slowTTFTWin, Long: slowTTFTWin, Latency: makeProbe(2500),
		},
	}, AccountScoringState{}, cfg, now)
	if outFastProbeSlowTTFT.Eval.Breakdown.TTFTPenalty < 15.0 || outFastProbeSlowTTFT.Health.State != HealthStateDegraded {
		t.Fatalf("fast 2.5s probe must STILL degrade when live TTFT Avg=14.5s: pen=%.2f state=%s",
			outFastProbeSlowTTFT.Eval.Breakdown.TTFTPenalty, outFastProbeSlowTTFT.Health.State)
	}

	//    5b) 5m visible hard error burst (4x 502) -> QUARANTINED even with fast 2.5s probe!
	outFastProbeBurstErr, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: fastAcc, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th,
			Short:      WindowTelemetry{SuccessCount: 2, ErrorCount: 4, ClientVisibleErrorCount: 4, Error5xxCount: 4},
			Medium:     WindowTelemetry{SuccessCount: 2, ErrorCount: 4, ClientVisibleErrorCount: 4, Error5xxCount: 4},
			Long:       WindowTelemetry{SuccessCount: 2, ErrorCount: 4, ClientVisibleErrorCount: 4, Error5xxCount: 4},
			Latency:    makeProbe(2500),
		},
		BurstSuccesses:         2,
		BurstHardErrors:        4,
		BurstVisibleHardErrors: 4,
	}, AccountScoringState{}, cfg, now)
	if outFastProbeBurstErr.Health.State != HealthStateQuarantined {
		t.Fatalf("fast 2.5s probe must STILL quarantine on 5m visible 5xx burst, got state=%s", outFastProbeBurstErr.Health.State)
	}
}

func TestV2_LatencyMSFirst_DeepSeekGroupPeerNormalization(t *testing.T) {
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	th := telemetry.DefaultConfig().Thresholds
	probeAt := now.Add(-4 * time.Minute)

	// Replay zero-traffic probed group (0 online traffic, 6 scheduled-test accounts: 8.3s..94s).
	latencies := []struct {
		id int64
		ms int64
	}{
		{501, 8300},
		{502, 10500},
		{503, 12000},
		{504, 25000},
		{505, 45000},
		{506, 94000},
	}
	vals := make([]float64, 0, len(latencies))
	for _, l := range latencies {
		vals = append(vals, float64(l.ms))
	}
	groupMed := v2MedianFloat64(vals) // (12000 + 25000)/2 = 18500ms

	cands := make([]V2TierCandidate, 0, len(latencies))
	evalByID := make(map[int64]V2EvalOutput, len(latencies))
	for _, l := range latencies {
		acc := telemetry.AccountRuntimeRow{ID: l.id, Name: fmt.Sprintf("ds-%d", l.id), Platform: "deepseek", Status: "active", Schedulable: true, Priority: 50}
		sig := LatencySignal{
			LatestLatencyMs: v2Int64Ptr(l.ms), LatestStatus: "success", LatestTestedAt: &probeAt,
			Source: LatencySourceScheduledTest, P50LatencyMs: v2Int64Ptr(l.ms),
			RecentSamples: []ScheduledTestSample{
				{LatencyMs: l.ms, Status: "success", CreatedAt: probeAt},
				{LatencyMs: l.ms, Status: "success", CreatedAt: probeAt.Add(-10 * time.Minute)},
				{LatencyMs: l.ms, Status: "success", CreatedAt: probeAt.Add(-20 * time.Minute)},
			},
		}
		ev, _ := EvaluateAccountV2(V2EvalInput{
			Base: AccountEvalInput{
				Account: acc, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
				Thresholds: th, Latency: sig,
			},
			GroupProbeMedianMs: &groupMed,
		}, AccountScoringState{}, cfg, now)
		evalByID[l.id] = ev
		cands = append(cands, V2TierCandidate{Account: acc, GroupIDs: []int64{50}, Eval: ev})
	}
	assigns := AssignV2GroupTiers(cands, cfg)

	// Fastest 8.3s channel MUST reach T1 (P=1) even with 0 real traffic!
	if assigns[501].Tier != TierPrimary || assigns[501].TargetPriority != 1 {
		t.Fatalf("DeepSeek fastest 8.3s channel must reach T1 (P=1), got %+v (score=%.2f)", assigns[501], evalByID[501].Eval.DynamicScore)
	}
	if evalByID[501].Eval.Breakdown.GroupProbeRatio == nil || *evalByID[501].Eval.Breakdown.GroupProbeRatio >= 0.8 {
		t.Fatalf("expected GroupProbeRatio < 0.8 for fastest DeepSeek channel, got %v", evalByID[501].Eval.Breakdown.GroupProbeRatio)
	}
	// Slow 25s/45s channels MUST drop to T4 Degraded, while extreme 94s pool-tail outlier (#506, rank 6/6, score<20)
	// cleanly separates into T5 Quarantine/Tail (P=600) with reason v2_pool_tail_t5!
	for _, slowID := range []int64{504, 505} {
		if assigns[slowID].Tier != TierDegraded || assigns[slowID].TargetPriority != 200 {
			t.Fatalf("DeepSeek slow channel #%d must drop to T4 Degraded (P=200), got %+v (score=%.2f)",
				slowID, assigns[slowID], evalByID[slowID].Eval.DynamicScore)
		}
	}
	if assigns[506].Tier != TierQuarantine || assigns[506].TargetPriority != 600 {
		t.Fatalf("DeepSeek extreme 94s tail outlier #506 must drop to T5 (P=600), got %+v (score=%.2f)",
			assigns[506], evalByID[506].Eval.DynamicScore)
	}
	hasTailReason := false
	for _, r := range assigns[506].TierReasons {
		if r == "v2_pool_tail_t5" {
			hasTailReason = true
		}
	}
	if !hasTailReason {
		t.Fatalf("DeepSeek #506 expected v2_pool_tail_t5 reason, got %v", assigns[506].TierReasons)
	}
}

// -----------------------------------------------------------------------------
// 12. Option A: No-Probe Adaptive Dynamic Scheduling (Light Traffic + Cold Equalize + Single-Slot Explore)
// -----------------------------------------------------------------------------

func TestService_ApplyScheduling_NoProbe_OptionA_ThreeLayerAdaptive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{}}`))
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "configs", "account-quality.json"))
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}
	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.Scheduling.Mode = "auto"
	sc.Scheduling.PinnedAccountIDs = []int64{904}
	sc.V2.DemoteConfirmTicks = 1
	sc.V2.PromoteConfirmTicks = 1
	sc.V2.MinHoldSeconds = 0
	sc.V2.ExploreDurationMinutes = 10
	sc.V2.ExploreCooldownMinutes = 120
	sc.V2.ExploreMinSamples = 2
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	// Cold unprobed group (72): #901(P=1), #902(P=200), #903(error/DEAD P=50), #904(pinned P=10).
	// Active unprobed group (115): #911(2 fast requests -> T1 P=1!), #912(idle P=50), #913(idle P=50).
	baseRepo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 901, Name: "cold-a", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
			{ID: 902, Name: "cold-b", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 200},
			{ID: 903, Name: "cold-dead", Platform: "anthropic", Status: "error", Schedulable: true, Priority: 50},
			{ID: 904, Name: "cold-pinned", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 10},
			{ID: 911, Name: "active-light-traffic", Platform: "openai", Status: "active", Schedulable: true, Priority: 1},
			{ID: 912, Name: "active-idle-1", Platform: "openai", Status: "active", Schedulable: true, Priority: 50},
			{ID: 913, Name: "active-idle-2", Platform: "openai", Status: "active", Schedulable: true, Priority: 50},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			911: {
				AccountID: 911,
				Short: WindowUsageStats{
					SuccessCount: 2, TTFTSampleCount: 2, TTFTAvgMs: v2IntPtr(1800), TTFTP50Ms: v2IntPtr(1800), TTFTP95Ms: v2IntPtr(2200),
					DurationP50Ms: v2IntPtr(5000), DurationP95Ms: v2IntPtr(6000),
				},
				Medium: WindowUsageStats{
					SuccessCount: 2, TTFTSampleCount: 2, TTFTAvgMs: v2IntPtr(1800), TTFTP50Ms: v2IntPtr(1800), TTFTP95Ms: v2IntPtr(2200),
					DurationP50Ms: v2IntPtr(5000), DurationP95Ms: v2IntPtr(6000),
				},
				Long: WindowUsageStats{
					SuccessCount: 2, TTFTSampleCount: 2, TTFTAvgMs: v2IntPtr(1800), TTFTP50Ms: v2IntPtr(1800), TTFTP95Ms: v2IntPtr(2200),
					DurationP50Ms: v2IntPtr(5000), DurationP95Ms: v2IntPtr(6000),
				},
			},
		},
		errorsMulti: map[int64]MultiWindowErrorRow{},
		schedTests: map[int64]ScheduledTestAggRow{},
	}
	repo := &groupedMockRepo{
		mockFeatureRepo: baseRepo,
		groups: map[int64][]int64{
			901: {72}, 902: {72}, 903: {72}, 904: {72},
			911: {115}, 912: {115}, 913: {115},
		},
	}
	store, err := NewStore(filepath.Join(tmpDir, "scoring"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	svc := NewService(repo, store, cfgStore, NewSub2APIAdminClient(srv.URL, "test-key"), nil)
	t0 := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	live := false

	applyAndSync := func(ts time.Time) map[int64]PriorityApplyChange {
		svc.nowFunc = func() time.Time { return ts }
		rec, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "scheduler"}, "auto")
		if err != nil {
			t.Fatalf("ApplyScheduling(%s): %v", ts.Format(time.RFC3339), err)
		}
		m := make(map[int64]PriorityApplyChange, len(rec.Changes))
		for _, ch := range rec.Changes {
			m[ch.AccountID] = ch
			if ch.Status == "applied" {
				for j := range baseRepo.accounts {
					if baseRepo.accounts[j].ID == ch.AccountID {
						baseRepo.accounts[j].Priority = ch.NewPriority
					}
				}
			}
		}
		return m
	}

	// --- Tick 1 (T0): Verify all 3 layers simultaneously ---
	ch1 := applyAndSync(t0)
	// Layer A2 (Cold Group 72): #901 (P=1->50) & #902 (P=200->50) equalize to T3 Standby (P=50); #903 DEAD -> P=950; #904 Pinned untouched!
	if ch1[901].Status != "applied" || ch1[901].NewPriority != 50 {
		t.Fatalf("cold group #901 expected equalize P=1->50, got %+v", ch1[901])
	}
	if ch1[902].Status != "applied" || ch1[902].NewPriority != 50 {
		t.Fatalf("cold group #902 expected equalize P=200->50, got %+v", ch1[902])
	}
	if ch1[903].Status != "applied" || ch1[903].NewPriority != 950 {
		t.Fatalf("DEAD #903 expected T6 P=950, got %+v", ch1[903])
	}
	if ch1[904].Status != "skipped" || ch1[904].Reason != "pinned" {
		t.Fatalf("pinned #904 must stay untouched, got %+v", ch1[904])
	}
	// Layer A1 (#911 has 2 fast requests, MinProvenSamples=2) stays proven T1 (P=1) without needing scheduled tests!
	if ch1[911].Status != "skipped" || ch1[911].OldPriority != 1 || ch1[911].NewPriority != 1 {
		t.Fatalf("light-traffic no-probe #911 expected stable T1 P=1, got %+v", ch1[911])
	}
	// Layer A3 (Active Group 115): EXACTLY 1 idle unprobed account (#912) starts Cold-Start Exploration at P=1, while #913 waits at P=50!
	if ch1[912].Status != "applied" || ch1[912].NewPriority != 1 {
		t.Fatalf("first unprobed idle #912 expected Cold-Start Exploration start -> P=1, got %+v", ch1[912])
	}
	stAfterT1, _ := store.LoadState()
	if stAfterT1.Accounts["912"].ExploreStartedAt == nil {
		t.Fatalf("#912 must persist ExploreStartedAt in state.json upon exploration start")
	}
	if ch1[913].Status == "applied" {
		t.Fatalf("sibling unprobed idle #913 must wait while #912 holds the single group exploration slot, got %+v", ch1[913])
	}

	// --- Tick 2 (T0 + 3m): #912 receives 2 clean fast requests -> graduates directly to T1 (P=1) & releases exploration slot! ---
	baseRepo.usageMulti[912] = MultiWindowUsageRow{
		AccountID: 912,
		Short: WindowUsageStats{
			SuccessCount: 2, TTFTSampleCount: 2, TTFTAvgMs: v2IntPtr(1600), TTFTP50Ms: v2IntPtr(1600), TTFTP95Ms: v2IntPtr(1900),
			DurationP50Ms: v2IntPtr(4500), DurationP95Ms: v2IntPtr(5500),
		},
		Medium: WindowUsageStats{
			SuccessCount: 2, TTFTSampleCount: 2, TTFTAvgMs: v2IntPtr(1600), TTFTP50Ms: v2IntPtr(1600), TTFTP95Ms: v2IntPtr(1900),
			DurationP50Ms: v2IntPtr(4500), DurationP95Ms: v2IntPtr(5500),
		},
		Long: WindowUsageStats{
			SuccessCount: 2, TTFTSampleCount: 2, TTFTAvgMs: v2IntPtr(1600), TTFTP50Ms: v2IntPtr(1600), TTFTP95Ms: v2IntPtr(1900),
			DurationP50Ms: v2IntPtr(4500), DurationP95Ms: v2IntPtr(5500),
		},
	}
	_ = applyAndSync(t0.Add(3 * time.Minute))
	stAfterGrad, _ := store.LoadState()
	if stAfterGrad.Accounts["912"].ExploreStartedAt != nil {
		t.Fatalf("#912 graduated directly at P=1 (Changed=false), ExploreStartedAt must be cleared in state.json!")
	}

	// --- Tick 3 (T0 + 4m): Slot is now free -> next fair-LRU idle candidate #913 starts exploration at P=1! ---
	ch3 := applyAndSync(t0.Add(4 * time.Minute))
	if ch3[913].Status != "applied" || ch3[913].NewPriority != 1 {
		t.Fatalf("after #912 graduated, #913 must take the freed exploration slot -> P=1, got %+v", ch3[913])
	}

	// --- Tick 4 (T0 + 15m, > 10m explore window expired idle with 0 requests): #913 releases slot cleanly back to T3 (P=50)! ---
	ch4 := applyAndSync(t0.Add(15 * time.Minute))
	if ch4[913].Status != "applied" || ch4[913].NewPriority != 50 {
		t.Fatalf("idle expired explorer #913 must vacate P=1 back to T3 (P=50), got %+v", ch4[913])
	}
	stAfterExp, _ := store.LoadState()
	if stAfterExp.Accounts["913"].ExploreStartedAt != nil || stAfterExp.Accounts["913"].ExploreCooldownUntil == nil {
		t.Fatalf("expired explorer #913 must clear ExploreStartedAt and set 2h cooldown, got %+v", stAfterExp.Accounts["913"])
	}

	// --- Tick 5 (T0 + 150m, cooldown elapsed -> #913 explores again, hits 1 hard 502 error -> immediate abort to T4 P=200!) ---
	ch5 := applyAndSync(t0.Add(150 * time.Minute))
	if ch5[913].Status != "applied" || ch5[913].NewPriority != 1 {
		t.Fatalf("after 2h cooldown, #913 should be eligible to explore again, got %+v", ch5[913])
	}
	baseRepo.errorsMulti[913] = MultiWindowErrorRow{
		AccountID:                  913,
		Short:                      WindowErrorStats{ErrorCount: 1, ClientVisibleErrorCount: 1, Error5xxCount: 1},
		Medium:                     WindowErrorStats{ErrorCount: 1, ClientVisibleErrorCount: 1, Error5xxCount: 1},
		Long:                       WindowErrorStats{ErrorCount: 1, ClientVisibleErrorCount: 1, Error5xxCount: 1},
		BurstHardErrorCount:        1,
		BurstVisibleHardErrorCount: 1,
	}
	ch6 := applyAndSync(t0.Add(152 * time.Minute))
	if ch6[913].Status != "applied" || ch6[913].NewPriority < 200 {
		t.Fatalf("explorer #913 hitting hard 502 must abort immediately to >= T4 (P=200), got %+v", ch6[913])
	}

	// --- Pure-probe mode isolation check: latency_only with missing probes MUST honor hold_priority ---
	scPure := cfgStore.Get().EffectiveScoring()
	scPure.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(false),
	}
	scPure.Latency.AllowDurationFallback = telemetry.BoolPtr(false)
	cfgPure := cfgStore.Get()
	cfgPure.Scoring = &scPure
	if err := cfgStore.Save(cfgPure); err != nil {
		t.Fatalf("Save pure-probe config: %v", err)
	}
	baseRepo.accounts[0].Priority = 123 // cold-a in Group 72
	svc.nowFunc = func() time.Time { return t0.Add(160 * time.Minute) }
	ovPure, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview pure-probe: %v", err)
	}
	for _, it := range ovPure.Accounts {
		if it.AccountID == 901 {
			if it.HysteresisStatus != HysteresisInsufficientData || it.ProjectedPriority != 123 {
				t.Fatalf("pure latency_only mode must keep hold_priority without cold-start equalize, got status=%s proj=%d",
					it.HysteresisStatus, it.ProjectedPriority)
			}
		}
	}
}

// -----------------------------------------------------------------------------
// 13. Group-Pool Quantile T1-T5 Tiering, Multi-Dim Short-Board Gate & Dead-Probe Cold-Start Fix
// -----------------------------------------------------------------------------

func TestV2_GroupPoolQuantileTiering_MultiGroupAndShortboardGate(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	if cfg.EffectiveV2().HeadMinScore != 75.0 {
		t.Fatalf("expected default HeadMinScore=75.0 strict T1 floor, got %.1f", cfg.EffectiveV2().HeadMinScore)
	}

	hasReason := func(reasons []string, want string) bool {
		for _, r := range reasons {
			if r == want {
				return true
			}
		}
		return false
	}

	makeCand := func(
		id int64, groups []int64, prio int, prevTier, state string, opDeg bool,
		score, relS, ttftS, latS, stabS, cacheS float64,
		probeAvail, cacheAvail, onlineAvail bool,
	) V2TierCandidate {
		var samples float64
		if onlineAvail {
			samples = 5
		}
		return V2TierCandidate{
			Account: telemetry.AccountRuntimeRow{
				ID: id, Name: fmt.Sprintf("acc-%d", id), Platform: "openai", Status: "active", Schedulable: true, Priority: prio,
			},
			GroupIDs: groups,
			PrevTier: prevTier,
			Eval: V2EvalOutput{
				Eval: AccountEvalOutput{
					AccountID:         id,
					DynamicScore:      score,
					HasActiveEvidence: state != HealthStateIdle,
					Breakdown: ScoreBreakdown{
						EffectiveSamples:     samples,
						ReliabilityEnabled:   true,
						ReliabilityAvailable: onlineAvail,
						ReliabilityScore:     relS,
						TTFTEnabled:          true,
						TTFTAvailable:        onlineAvail,
						TTFTScore:            ttftS,
						LatencyEnabled:       true,
						ProbeAvailable:       probeAvail,
						DurationAvailable:    onlineAvail,
						LatencyCombinedScore: latS,
						StabilityEnabled:     true,
						StabilityAvailable:   onlineAvail,
						StabilityScore:       stabS,
						CacheRateEnabled:     true,
						CacheRateAvailable:   cacheAvail,
						CacheRateScore:       cacheS,
					},
				},
				Health: V2HealthAssessment{
					OnlineProven:        onlineAvail,
					State:               state,
					IsProven:            state == HealthStateHealthy || state == HealthStateDegraded,
					OperationalDegraded: opDeg,
				},
			},
		}
	}

	// --- Case A: 15-account active group ---
	// Previously lopsided: T1=6 (including cache/reliability shortboard channels!), T2=0, T3=2, T4=6, T5=0, T6=1.
	// With group-pool quantiles + short-board gate: T1=3 all-rounders, T2=4, T3=1, T4=5, T5=1 (#136), T6=1 (#165).
	g21 := []V2TierCandidate{
		makeCand(135, []int64{21}, 1, TierPrimary, HealthStateHealthy, false, 90.0, 99.4, 88.0, 94.0, 86.0, 94.0, true, true, true),
		makeCand(159, []int64{21}, 1, TierPrimary, HealthStateHealthy, false, 89.8, 98.9, 86.0, 95.0, 84.0, 92.0, true, true, true),
		makeCand(121, []int64{21}, 1, TierPrimary, HealthStateHealthy, false, 89.8, 88.5, 89.0, 97.0, 88.0, 90.0, true, true, true), // rel shortboard (88.5 vs med 98.7)
		makeCand(143, []int64{21}, 1, TierPrimary, HealthStateHealthy, false, 89.6, 99.0, 90.0, 96.0, 87.0, 57.5, true, true, true), // cache shortboard (57.5 vs med 88.4)
		makeCand(399, []int64{21}, 1, TierPrimary, HealthStateHealthy, false, 89.2, 98.6, 85.0, 93.0, 83.0, 91.0, true, true, true),
		makeCand(127, []int64{21}, 1, TierPrimary, HealthStateHealthy, false, 87.5, 98.8, 84.0, 94.0, 85.0, 54.6, true, true, true), // cache shortboard (54.6 vs med 88.4)
		makeCand(120, []int64{21}, 50, TierStandby, HealthStateHealthy, false, 74.6, 98.5, 76.0, 74.0, 80.0, 88.4, true, true, true),
		makeCand(424, []int64{21}, 50, TierStandby, HealthStateHealthy, false, 73.6, 98.7, 74.0, 73.0, 79.0, 88.4, true, true, true),
		makeCand(124, []int64{21}, 200, TierDegraded, HealthStateDegraded, true, 36.8, 96.0, 42.0, 40.0, 60.0, 86.0, true, true, true),
		makeCand(422, []int64{21}, 200, TierDegraded, HealthStateDegraded, true, 34.0, 95.0, 38.0, 36.0, 55.0, 85.0, true, true, true),
		makeCand(383, []int64{21}, 200, TierDegraded, HealthStateDegraded, true, 27.5, 94.0, 35.0, 30.0, 50.0, 84.0, true, true, true),
		makeCand(122, []int64{21}, 200, TierDegraded, HealthStateDegraded, true, 27.4, 98.0, 50.0, 45.0, 70.0, 89.0, true, true, true),
		makeCand(134, []int64{21}, 200, TierDegraded, HealthStateDegraded, true, 26.7, 99.0, 22.0, 40.0, 60.0, 88.0, true, true, true),
		makeCand(136, []int64{21}, 200, TierDegraded, HealthStateDegraded, true, 7.4, 80.0, 10.0, 10.0, 30.0, 70.0, true, true, true), // extreme pool tail -> T5
		makeCand(165, []int64{21}, 950, TierDead, HealthStateDead, false, 25.0, 0, 0, 0, 0, 0, true, false, false),                      // DEAD -> T6
	}
	a21 := AssignV2GroupTiers(g21, cfg)

	for _, id := range []int64{135, 159, 399} {
		if a21[id].Tier != TierPrimary || a21[id].TargetPriority != 1 {
			t.Fatalf("G21 all-rounder #%d expected T1 (P=1), got %+v", id, a21[id])
		}
		if a21[id].GroupPoolSize != 14 || a21[id].GroupRank < 1 || a21[id].GroupRank > 5 {
			t.Fatalf("G21 #%d expected GroupPoolSize=14 & top rank, got rank=%d/%d", id, a21[id].GroupRank, a21[id].GroupPoolSize)
		}
	}
	if a21[121].Tier != TierSecondary || !hasReason(a21[121].TierReasons, "t1_shortboard_reliability") {
		t.Fatalf("G21 reliability-shortboard #121 must cap at T2 with t1_shortboard_reliability, got %+v", a21[121])
	}
	for _, id := range []int64{143, 127} {
		if a21[id].Tier != TierSecondary || !hasReason(a21[id].TierReasons, "t1_shortboard_cache_rate") {
			t.Fatalf("G21 cache-shortboard #%d must cap at T2 with t1_shortboard_cache_rate, got %+v", id, a21[id])
		}
	}
	if a21[120].Tier != TierSecondary || a21[424].Tier != TierStandby {
		t.Fatalf("G21 expected #120=T2 & #424=T3, got #120=%s #424=%s", a21[120].Tier, a21[424].Tier)
	}
	for _, id := range []int64{124, 422, 383, 122, 134} {
		if a21[id].Tier != TierDegraded || a21[id].TargetPriority != 200 {
			t.Fatalf("G21 degraded #%d expected T4 (P=200), got %+v", id, a21[id])
		}
	}
	if a21[136].Tier != TierQuarantine || a21[136].TargetPriority != 600 || !hasReason(a21[136].TierReasons, "v2_pool_tail_t5") {
		t.Fatalf("G21 extreme tail #136 (7.4) expected T5 (P=600) with v2_pool_tail_t5, got %+v", a21[136])
	}
	if a21[165].Tier != TierDead || a21[165].TargetPriority != 950 {
		t.Fatalf("G21 DEAD #165 expected T6 (P=950), got %+v", a21[165])
	}

	// --- Case B: Mediocre survivor group (#479 at 74.2, TTFT=39.4 -> honest T2 P=10 still leading over T4/T5/T6, never faking T1!) ---
	g115 := []V2TierCandidate{
		makeCand(479, []int64{115}, 10, TierSecondary, HealthStateHealthy, false, 74.2, 95.8, 39.4, 72.0, 82.0, 92.1, false, true, true),
		makeCand(481, []int64{115}, 200, TierDegraded, HealthStateDegraded, true, 42.0, 86.0, 46.4, 40.0, 60.0, 88.0, false, true, true),
		makeCand(475, []int64{115}, 600, TierQuarantine, HealthStateQuarantined, false, 20.0, 0, 0, 0, 0, 0, false, false, false),
		makeCand(484, []int64{115}, 600, TierQuarantine, HealthStateQuarantined, false, 20.0, 0, 0, 0, 0, 0, false, false, false),
		makeCand(483, []int64{115}, 950, TierDead, HealthStateDead, false, 15.0, 0, 0, 0, 0, 0, false, false, false),
	}
	a115 := AssignV2GroupTiers(g115, cfg)
	if a115[479].Tier != TierSecondary || a115[479].TargetPriority != 10 || a115[479].GroupRank != 1 || a115[479].GroupPoolSize != 2 {
		t.Fatalf("G115 mediocre survivor #479 (74.2, TTFT=39.4) must get honest T2 (P=10) rank 1/2, got %+v", a115[479])
	}
	if !hasReason(a115[479].TierReasons, "t1_below_floor") || !hasReason(a115[479].TierReasons, "t1_shortboard_ttft") {
		t.Fatalf("G115 #479 expected t1_below_floor + t1_shortboard_ttft reasons, got %v", a115[479].TierReasons)
	}
	if a115[479].TargetPriority >= a115[481].TargetPriority {
		t.Fatalf("G115 #479 (P=%d) must still strictly outrank degraded #481 (P=%d)", a115[479].TargetPriority, a115[481].TargetPriority)
	}

	// --- Case C: All-awesome 4-peer group (no false T4/T5, no empty T2) ---
	gAwesome := []V2TierCandidate{
		makeCand(801, []int64{80}, 1, TierPrimary, HealthStateHealthy, false, 92.0, 99.0, 92.0, 94.0, 90.0, 95.0, true, true, true),
		makeCand(802, []int64{80}, 1, TierPrimary, HealthStateHealthy, false, 91.5, 99.0, 91.0, 93.0, 90.0, 94.0, true, true, true),
		makeCand(803, []int64{80}, 1, TierPrimary, HealthStateHealthy, false, 91.0, 98.5, 90.0, 92.0, 89.0, 93.0, true, true, true),
		makeCand(804, []int64{80}, 10, TierSecondary, HealthStateHealthy, false, 90.0, 98.0, 89.0, 91.0, 88.0, 92.0, true, true, true),
	}
	aAw := AssignV2GroupTiers(gAwesome, cfg)
	for _, id := range []int64{801, 802, 803, 804} {
		if aAw[id].Tier == TierDegraded || aAw[id].Tier == TierQuarantine || aAw[id].Tier == TierDead {
			t.Fatalf("all-awesome 4-peer group must NEVER put healthy #%d into %s", id, aAw[id].Tier)
		}
	}
	if aAw[801].Tier != TierPrimary || aAw[804].Tier != TierSecondary {
		t.Fatalf("all-awesome group expected #801=T1 & #804=T2, got #801=%s #804=%s", aAw[801].Tier, aAw[804].Tier)
	}

	// --- Case D: Zero-traffic fast-probed newcomer in an ACTIVE online-proven group caps at T2 (t1_unverified_online) ---
	gZeroTraffic := []V2TierCandidate{
		makeCand(811, []int64{81}, 50, TierStandby, HealthStateHealthy, false, 93.0, 0, 0, 93.0, 0, 0, true, false, false),
		makeCand(812, []int64{81}, 1, TierPrimary, HealthStateHealthy, false, 91.0, 99.0, 88.0, 92.0, 85.0, 95.0, true, true, true),
		makeCand(813, []int64{81}, 10, TierSecondary, HealthStateHealthy, false, 84.0, 98.0, 82.0, 84.0, 84.0, 92.0, true, true, true),
	}
	aZT := AssignV2GroupTiers(gZeroTraffic, cfg)
	if aZT[811].Tier != TierSecondary || aZT[811].TargetPriority != 10 || !hasReason(aZT[811].TierReasons, "t1_unverified_online") {
		t.Fatalf("zero-traffic probe-only #811 in active group must cap at T2 with t1_unverified_online, got %+v", aZT[811])
	}
	if aZT[812].Tier != TierPrimary || aZT[812].TargetPriority != 1 {
		t.Fatalf("online-proven all-rounder #812 must hold T1 (P=1), got %+v", aZT[812])
	}

	// --- Case E: Cold group where DEAD failed-probe account must NOT block cold-start equalize ---
	g63 := []V2TierCandidate{
		makeCand(374, []int64{63}, 950, TierDead, HealthStateDead, false, 20.0, 0, 0, 0, 0, 0, true, false, false),
		makeCand(370, []int64{63}, 1, "", HealthStateIdle, false, 72.0, 0, 0, 0, 0, 0, false, false, false),
		makeCand(371, []int64{63}, 200, "", HealthStateIdle, false, 72.0, 0, 0, 0, 0, 0, false, false, false),
	}
	a63 := AssignV2GroupTiers(g63, cfg)
	if a63[374].Tier != TierDead {
		t.Fatalf("G63 DEAD #374 expected T6, got %+v", a63[374])
	}
	if !a63[370].ColdStartEqualize || !a63[371].ColdStartEqualize {
		t.Fatalf("G63 DEAD probe #374 must NOT block ColdStartEqualize on healthy idle peers: #370=%v #371=%v",
			a63[370].ColdStartEqualize, a63[371].ColdStartEqualize)
	}

	// --- Case F: Dimension isolation — disabling CacheRate clears t1_shortboard_cache_rate ---
	g21NoCache := make([]V2TierCandidate, len(g21))
	copy(g21NoCache, g21)
	for i := range g21NoCache {
		g21NoCache[i].Eval.Eval.Breakdown.CacheRateEnabled = false
	}
	a21NC := AssignV2GroupTiers(g21NoCache, cfg)
	if a21NC[143].Tier != TierPrimary {
		t.Fatalf("with CacheRateEnabled=false, #143 (89.6) must NOT trigger cache short-board, got %+v", a21NC[143])
	}
}

// -----------------------------------------------------------------------------
// 14. Strict Four-Pillar T1 All-Rounder Upgrade (Non-Compensatory + P75 Cache + Head Gradients + Online Gate)
// -----------------------------------------------------------------------------

func TestV2_StrictFourPillarT1_AllRounderBeatsLopsidedAndZeroTraffic(t *testing.T) {
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	th := telemetry.DefaultConfig().Thresholds
	probeAt := now.Add(-3 * time.Minute)

	hasReason := func(reasons []string, want string) bool {
		for _, r := range reasons {
			if r == want {
				return true
			}
		}
		return false
	}

	makeProbe := func(ms int64) LatencySignal {
		return LatencySignal{
			LatestLatencyMs: v2Int64Ptr(ms), LatestStatus: "success", LatestTestedAt: &probeAt,
			Source: LatencySourceScheduledTest, P50LatencyMs: v2Int64Ptr(ms),
			RecentSamples: []ScheduledTestSample{
				{LatencyMs: ms, Status: "success", CreatedAt: probeAt},
				{LatencyMs: ms, Status: "success", CreatedAt: probeAt.Add(-10 * time.Minute)},
			},
		}
	}

	// 1. Model peer baselines: caching model with mediocre median (68%) but strong P75 (92%),
	//    plus a non-caching model (<25% peer median) that must auto-exempt.
	modelRows := []AccountModelStatsRow{
		{AccountID: 901, Model: "claude-sonnet", RequestCount: 100, TTFTSampleCount: 100, TTFTP50Ms: v2IntPtr(1200), TTFTP95Ms: v2IntPtr(1800), CacheEligibleRequests: 80, CacheEligibleInputTokens: 200000, CacheReadTokens: 192000}, // 96%
		{AccountID: 908, Model: "claude-sonnet", RequestCount: 100, TTFTSampleCount: 100, TTFTP50Ms: v2IntPtr(1400), TTFTP95Ms: v2IntPtr(2100), CacheEligibleRequests: 80, CacheEligibleInputTokens: 200000, CacheReadTokens: 184000}, // 92%
		{AccountID: 902, Model: "claude-sonnet", RequestCount: 100, TTFTSampleCount: 100, TTFTP50Ms: v2IntPtr(3200), TTFTP95Ms: v2IntPtr(6500), CacheEligibleRequests: 80, CacheEligibleInputTokens: 200000, CacheReadTokens: 136000}, // 68%
		{AccountID: 904, Model: "claude-sonnet", RequestCount: 100, TTFTSampleCount: 100, TTFTP50Ms: v2IntPtr(2500), TTFTP95Ms: v2IntPtr(4000), CacheEligibleRequests: 80, CacheEligibleInputTokens: 200000, CacheReadTokens: 134000}, // 67%
		{AccountID: 905, Model: "claude-sonnet", RequestCount: 100, TTFTSampleCount: 100, TTFTP50Ms: v2IntPtr(2800), TTFTP95Ms: v2IntPtr(4500), CacheEligibleRequests: 80, CacheEligibleInputTokens: 200000, CacheReadTokens: 110000}, // 55%
		// Non-caching model (<25% peers)
		{AccountID: 906, Model: "gemini-flash", RequestCount: 80, TTFTSampleCount: 80, TTFTP50Ms: v2IntPtr(900), TTFTP95Ms: v2IntPtr(1400), CacheEligibleRequests: 60, CacheEligibleInputTokens: 150000, CacheReadTokens: 12000}, // 8%
		{AccountID: 907, Model: "gemini-flash", RequestCount: 80, TTFTSampleCount: 80, TTFTP50Ms: v2IntPtr(1500), TTFTP95Ms: v2IntPtr(2400), CacheEligibleRequests: 60, CacheEligibleInputTokens: 150000, CacheReadTokens: 15000}, // 10%
	}
	baselines := ComputeModelPeerBaselines(modelRows)
	claudeRef := baselines.ByModel["claude-sonnet"]
	if claudeRef.RefCacheP75Pct <= claudeRef.RefCacheHitRatePct+10.0 {
		t.Fatalf("expected claude-sonnet P75 (%.2f) significantly above mediocre median (%.2f)", claudeRef.RefCacheP75Pct, claudeRef.RefCacheHitRatePct)
	}

	// Account A (#901): Four-pillar all-rounder (Lat=1800ms, TTFT=1800ms, 0% err, Cache=96%)
	accA := telemetry.AccountRuntimeRow{ID: 901, Name: "allrounder-a", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1}
	winA := WindowTelemetry{
		SuccessCount: 100, ErrorCount: 0,
		TTFTSampleCount: 100, TTFTAvgMs: v2IntPtr(1300), TTFTP50Ms: v2IntPtr(1200), TTFTP95Ms: v2IntPtr(1800),
		DurationP50Ms: v2IntPtr(4500), DurationP95Ms: v2IntPtr(6500),
		CacheEligibleRequests: 80, CacheEligibleInputTokens: 200000, CacheReadTokens: 192000, // 96%
	}
	evalA, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: accA, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Short: winA, Medium: winA, Long: winA, Latency: makeProbe(1800),
		},
		AccountModelStats: baselines.ByAccount[901], ModelPeerBaselines: baselines,
	}, AccountScoringState{}, cfg, now)

	// Account B (#902): Lopsided fast-probe (Lat=800ms) but 3% 5xx, slow TTFT 6500ms, weak cache 68%
	accB := telemetry.AccountRuntimeRow{ID: 902, Name: "lopsided-b", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1}
	winB := WindowTelemetry{
		SuccessCount: 97, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 3,
		TTFTSampleCount: 97, TTFTAvgMs: v2IntPtr(3600), TTFTP50Ms: v2IntPtr(3200), TTFTP95Ms: v2IntPtr(6500),
		DurationP50Ms: v2IntPtr(9000), DurationP95Ms: v2IntPtr(15000),
		CacheEligibleRequests: 80, CacheEligibleInputTokens: 200000, CacheReadTokens: 136000, // 68%
	}
	evalB, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: accB, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Short: winB, Medium: winB, Long: winB, Latency: makeProbe(800),
		},
		AccountModelStats: baselines.ByAccount[902], ModelPeerBaselines: baselines,
	}, AccountScoringState{}, cfg, now)

	// Account C (#903): Zero-traffic fast probe (700ms) in an active online-proven group
	accC := telemetry.AccountRuntimeRow{ID: 903, Name: "zero-traffic-c", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 50}
	evalC, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: accC, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Latency: makeProbe(700),
		},
		ModelPeerBaselines: baselines,
	}, AccountScoringState{}, cfg, now)

	if evalA.Eval.Breakdown.CacheRateScore-evalB.Eval.Breakdown.CacheRateScore < 25.0 {
		t.Fatalf("P75 cache benchmark must keep wide separation between 96%% and 68%% cache: A=%.2f B=%.2f",
			evalA.Eval.Breakdown.CacheRateScore, evalB.Eval.Breakdown.CacheRateScore)
	}
	if evalA.Eval.DynamicScore <= evalB.Eval.DynamicScore+10.0 {
		t.Fatalf("four-pillar all-rounder A must decisively outscore lopsided B: A=%.2f B=%.2f",
			evalA.Eval.DynamicScore, evalB.Eval.DynamicScore)
	}
	if !evalA.Health.OnlineProven || evalC.Health.OnlineProven {
		t.Fatalf("expected OnlineProven A=true C=false, got A=%v C=%v", evalA.Health.OnlineProven, evalC.Health.OnlineProven)
	}

	assigns := AssignV2GroupTiers([]V2TierCandidate{
		{Account: accA, GroupIDs: []int64{99}, Eval: evalA, PrevTier: TierPrimary},
		{Account: accB, GroupIDs: []int64{99}, Eval: evalB, PrevTier: TierPrimary},
		{Account: accC, GroupIDs: []int64{99}, Eval: evalC, PrevTier: TierStandby},
	}, cfg)

	if assigns[901].Tier != TierPrimary || assigns[901].TargetPriority != 1 {
		t.Fatalf("all-rounder A (#901) must win T1 (P=1), got %+v", assigns[901])
	}
	if assigns[902].Tier == TierPrimary || !hasReason(assigns[902].TierReasons, "t1_shortboard_cache_rate") || !hasReason(assigns[902].TierReasons, "t1_shortboard_reliability") {
		t.Fatalf("lopsided B (#902) must be blocked from T1 with reliability+cache shortboard reasons, got %+v", assigns[902])
	}
	if assigns[903].Tier != TierSecondary || assigns[903].TargetPriority != 10 || !hasReason(assigns[903].TierReasons, "t1_unverified_online") {
		t.Fatalf("zero-traffic probe-only C (#903) must cap at T2 with t1_unverified_online, got %+v", assigns[903])
	}

	// 2. Verify TTFT head gradient has zero flat ceiling above 0.5x peer ratio.
	s05 := v2ModelRatioTTFTScore(0.5)
	s08 := v2ModelRatioTTFTScore(0.8)
	s10 := v2ModelRatioTTFTScore(1.0)
	if !(s05 > s08 && s08 > s10) {
		t.Fatalf("expected strict TTFT head monotonicity s(0.5)>s(0.8)>s(1.0), got %.2f / %.2f / %.2f", s05, s08, s10)
	}

	// 3. Non-caching model (<25% peer median) auto-exempts cache dimension and stays T1-eligible.
	accNC := telemetry.AccountRuntimeRow{ID: 906, Name: "non-caching-fast", Platform: "google", Status: "active", Schedulable: true, Priority: 1}
	winNC := WindowTelemetry{
		SuccessCount: 80, ErrorCount: 0,
		TTFTSampleCount: 80, TTFTAvgMs: v2IntPtr(950), TTFTP50Ms: v2IntPtr(900), TTFTP95Ms: v2IntPtr(1400),
		DurationP50Ms: v2IntPtr(3000), DurationP95Ms: v2IntPtr(4500),
		CacheEligibleRequests: 60, CacheEligibleInputTokens: 150000, CacheReadTokens: 12000, // 8%
	}
	evalNC, _ := EvaluateAccountV2(V2EvalInput{
		Base: AccountEvalInput{
			Account: accNC, OpsMonitoringEnabled: true, IncludeRecoveredFailover: true, AuthImmediateUnhealthy: true,
			Thresholds: th, Short: winNC, Medium: winNC, Long: winNC, Latency: makeProbe(1200),
		},
		AccountModelStats: baselines.ByAccount[906], ModelPeerBaselines: baselines,
	}, AccountScoringState{}, cfg, now)
	if evalNC.Eval.Breakdown.CacheRateAvailable {
		t.Fatalf("non-caching model (<25%% peer median) must auto-exempt CacheRateAvailable, got true")
	}
	assignNC := AssignV2GroupTiers([]V2TierCandidate{
		{Account: accNC, GroupIDs: []int64{100}, Eval: evalNC},
	}, cfg)
	if assignNC[906].Tier != TierPrimary || assignNC[906].TargetPriority != 1 {
		t.Fatalf("non-caching fast zero-error account must still win T1 (P=1), got %+v", assignNC[906])
	}
}
