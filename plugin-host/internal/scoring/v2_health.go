package scoring

import (
	"math"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// V2HealthInput holds all telemetry & runtime inputs needed to classify an account's
// orthogonal operational health state (Stage 2).
type V2HealthInput struct {
	Account                        telemetry.AccountRuntimeRow
	OpsMonitoringEnabled           bool
	ReliabilityEnabled             bool
	TTFTEnabled                    bool
	LatencyEnabled                 bool
	AuthImmediateUnhealthy         bool
	Short                          WindowTelemetry
	Medium                         WindowTelemetry
	Long                           WindowTelemetry
	BurstSuccesses                 int64
	BurstTTFTSampleCount           int64
	BurstTTFTAvgMs                 *int
	BurstHardErrors                int64
	BurstVisibleHardErrors         int64
	TTFTCircuitBreakEnabled        bool
	TTFTCircuitBreakAvgMs          int
	TTFTCircuitBreakMinSamples     int
	TTFTCircuitBreakMinSlowCount   int
	TTFTCircuitBreakMinSpanSeconds int
	Latency                        LatencySignal
	EffectiveOnlineSamples         float64
	EffectiveRawErrors             float64
	EffectiveSeverityRate          float64
	ProbeAvail                     bool
	ProbeSuccess                   bool
	ProbeFailedRecent              bool
	ProbeAuthFailedRecent          bool
	LatencyFreshness               float64
	TPSEnabled                     bool
	TPSAvail                       bool
	TPSValue                       *float64
	TPSPenalty                     float64
	TTFTPenalty                    float64
	HasActiveEvidence              bool
	PureProbeMode                  bool
	PreCapScore                    float64
	FailCapAuth                    float64
	FailCapNonAuth                 float64
	FailRecentHours                float64
	OnlineRecoverySucc             int
	MinProvenSamples               float64
}

// V2HealthAssessment is the output of the Stage 2 orthogonal health state machine.
// Physical safety guardrails (DEAD / QUARANTINED / runtime penalties) ALWAYS apply
// regardless of which scoring dimensions are enabled (AGENTS.md §2.3).
type V2HealthAssessment struct {
	State                  string
	IsFatal                bool
	ConfirmedAuthDead      bool
	IsBalanceExhausted     bool
	ProbeAllFailed         bool
	BurstFastDemote        bool // true when 5m/15m hard-error burst or severe TTFT Avg demands 1-tick fast demotion
	SevereTTFTCircuitBreak bool // true when 5m/15m TTFT Avg breaches hard circuit-breaker threshold
	OperationalDegraded    bool // true when physical/SLA fault (rate-limit, overload, burst/elevated errors, TPS<18, TTFTPenalty>=15) caps tier <= T4
	HasHardCap             bool
	HardCap                float64
	RuntimePenalty         float64
	IsProven               bool
	OnlineProven           bool
	Reasons                []string
}

// AssessV2Health classifies an account into one of five orthogonal health states:
// DEAD -> QUARANTINED -> DEGRADED -> IDLE -> HEALTHY.
// Pure Go with zero I/O.
func AssessV2Health(in V2HealthInput, now time.Time) V2HealthAssessment {
	nowUTC := now.UTC()
	out := V2HealthAssessment{
		State:   HealthStateHealthy,
		HardCap: 100.0,
		Reasons: make([]string, 0, 6),
	}

	failCapAuth := in.FailCapAuth
	if failCapAuth <= 0 {
		failCapAuth = 15.0
	}
	failCapNonAuth := in.FailCapNonAuth
	if failCapNonAuth <= 0 {
		failCapNonAuth = 55.0
	}
	failRecentH := in.FailRecentHours
	if failRecentH <= 0 {
		failRecentH = 2.0
	}
	onlineRecSucc := in.OnlineRecoverySucc
	if onlineRecSucc <= 0 {
		onlineRecSucc = 2
	}
	minProven := in.MinProvenSamples
	if minProven <= 0 {
		minProven = 2.0
	}

	applyCap := func(capVal float64, fatal bool, reason string) {
		if !out.HasHardCap || capVal < out.HardCap {
			out.HardCap = capVal
			out.HasHardCap = true
		}
		if fatal {
			out.IsFatal = true
		}
		if reason != "" {
			out.Reasons = append(out.Reasons, reason)
		}
	}

	accStatus := strings.ToLower(strings.TrimSpace(in.Account.Status))
	isRateLimited := in.Account.RateLimitResetAt != nil && in.Account.RateLimitResetAt.After(nowUTC)
	isOverloaded := in.Account.OverloadUntil != nil && in.Account.OverloadUntil.After(nowUTC)
	isTempUnsched := in.Account.TempUnschedulableUntil != nil && in.Account.TempUnschedulableUntil.After(nowUTC)

	if isRateLimited {
		out.RuntimePenalty += engPenaltyRateLimited
		out.Reasons = append(out.Reasons, "rate_limited_now")
	}
	if isOverloaded {
		out.RuntimePenalty += engPenaltyOverloaded
		out.Reasons = append(out.Reasons, "overloaded_now")
	}
	if isTempUnsched {
		out.RuntimePenalty += engPenaltyTempUnsched
		out.Reasons = append(out.Reasons, "temp_unsched_now")
	}
	if out.RuntimePenalty > engMaxRuntimePenalty {
		out.RuntimePenalty = engMaxRuntimePenalty
	}

	// --- 1. DEAD (Fatal / Unrecoverable without external fix) ---
	isDead := false
	if accStatus == "error" || accStatus == "disabled" {
		isDead = true
		applyCap(0.0, true, "account_status_"+accStatus)
	}

	// Confirmed Auth Failure (eliminates 1/74 transient-403 false kills while immediately
	// isolating genuinely revoked keys & disabled groups).
	if in.AuthImmediateUnhealthy {
		medTotal := in.Medium.TotalRequests()
		medAuth := in.Medium.ErrorAuthCount
		medHardAuth := in.Medium.ErrorHardAuthCount
		longAllAuthFailed := in.Long.ErrorAuthCount > 0 && in.Long.SuccessCount == 0

		authRate := 0.0
		hardAuthRate := 0.0
		if medTotal > 0 {
			authRate = float64(medAuth) / float64(medTotal)
			hardAuthRate = float64(medHardAuth) / float64(medTotal)
		}

		confirmedOnlineAuth := longAllAuthFailed ||
			(medHardAuth >= 1 && (in.Medium.SuccessCount == 0 || hardAuthRate >= 0.05)) ||
			(medAuth >= 2 && (in.Medium.SuccessCount == 0 || authRate >= 0.10))

		if confirmedOnlineAuth {
			isDead = true
			out.ConfirmedAuthDead = true
			applyCap(failCapAuth, true, "confirmed_auth_error")
		} else if in.Short.ErrorAuthCount > 0 || medAuth > 0 {
			out.Reasons = append(out.Reasons, "isolated_auth_error_observed")
		}
	}

	if in.ProbeAuthFailedRecent {
		isDead = true
		out.ConfirmedAuthDead = true
		applyCap(failCapAuth, true, "probe_auth_failed")
	}

	// Persistent balance exhaustion (exempted in daily/period reports, avoided in realtime routing).
	if in.Latency.RecentBalanceFailCount >= 2 && in.Latency.LatestBalanceFailAt != nil {
		balAgeH := nowUTC.Sub(in.Latency.LatestBalanceFailAt.UTC()).Hours()
		if balAgeH < 0 {
			balAgeH = 0
		}
		if balAgeH <= failRecentH && in.Short.SuccessCount < int64(onlineRecSucc) {
			isDead = true
			out.IsBalanceExhausted = true
			applyCap(25.0, false, "probe_balance_exhausted")
		}
	}

	// 100% failed non-balance scheduled probes with zero online successes in long window.
	// Balance-insufficient failures remain visible in WindowTotalCount / scheduled_test_pass_rate_pct
	// while handled separately by probe_balance_exhausted above.
	nonBalTestTotal := in.Latency.WindowTotalCount - in.Latency.WindowBalanceFailCount
	if nonBalTestTotal < 0 {
		nonBalTestTotal = 0
	}
	out.ProbeAllFailed = nonBalTestTotal >= 3 && in.Latency.WindowSuccessCount == 0
	if out.ProbeAllFailed && in.Long.SuccessCount == 0 && (in.PureProbeMode || in.Long.TotalRequests() == 0) {
		isDead = true
		applyCap(20.0, false, "probe_all_failed")
	}

	if isDead {
		out.State = HealthStateDead
		return out
	}

	// --- 2. QUARANTINED (Confirmed outage / severe non-fatal isolation; recoverable via bounded canary) ---
	isQuarantined := false
	if isTempUnsched {
		isQuarantined = true
		applyCap(35.0, false, "temp_unsched_quarantine")
	}

	// Zero successes + repeated hard upstream errors in long window.
	// Scoped to ReliabilityEnabled so pure latency_only / non-reliability modes honor zero dimension leakage.
	longHardErrs := in.Long.ErrorAuthCount + in.Long.ErrorTimeoutCount + in.Long.Error5xxCount
	if in.ReliabilityEnabled && in.OpsMonitoringEnabled && in.Long.SuccessCount == 0 && longHardErrs >= 2 {
		isQuarantined = true
		applyCap(30.0, false, "zero_success_hard_errors")
	}

	// Statistically confirmed sustained outage via 95% one-sided Wilson lower bound >= 20%
	// (prevents 1/4 small-sample blips from ever triggering quarantine).
	if in.ReliabilityEnabled && in.OpsMonitoringEnabled && in.EffectiveOnlineSamples >= 5.0 && in.EffectiveRawErrors >= 3.0 {
		wilsonLB := v2WilsonLowerBound(in.EffectiveRawErrors, in.EffectiveOnlineSamples, 1.645)
		if wilsonLB >= 0.20 {
			isQuarantined = true
			applyCap(35.0, false, "confirmed_high_error_rate")
		}
	}

	// Fast 5m & 15m user-visible hard-error burst circuit breaker:
	// Prevents a sudden ongoing 502/503/timeout outage (e.g. 3x visible 502 in 64s,
	// 503 storm, or repeated stream drops) from being diluted by stale 1h/6h historical successes,
	// while ignoring single blips and recovered failovers.
	shortVisHard := maxInt64(0, in.Short.ErrorAuthCount-in.Short.ErrorAuthRecovered) +
		maxInt64(0, in.Short.ErrorTimeoutCount-in.Short.ErrorTimeoutRecovered) +
		maxInt64(0, in.Short.Error5xxCount-in.Short.Error5xxRecovered)
	shortTotal := in.Short.TotalRequests()
	burstVisHard := in.BurstVisibleHardErrors
	burstTotal := in.BurstSuccesses + in.BurstHardErrors
	if burstTotal < burstVisHard {
		burstTotal = burstVisHard
	}

	burstDegradeTriggered := false
	if in.ReliabilityEnabled && in.OpsMonitoringEnabled {
		// B1a. Severe 5m user-visible hard-error burst -> immediate Quarantine (1-tick bypass)
		if burstVisHard >= 3 {
			burstRate := 1.0
			if burstTotal > 0 {
				burstRate = float64(burstVisHard) / float64(burstTotal)
			}
			if in.BurstSuccesses == 0 || burstRate >= 0.30 || (burstVisHard >= 5 && burstRate >= 0.15) {
				isQuarantined = true
				out.BurstFastDemote = true
				applyCap(35.0, false, "burst_5m_visible_hard_errors_quarantine")
			} else if burstRate >= 0.08 {
				burstDegradeTriggered = true
				out.BurstFastDemote = true
				applyCap(55.0, false, "burst_5m_visible_hard_errors_degraded")
			}
		}
		// B2a. Sustained 15m short-window user-visible hard-error surge -> Quarantine / Fast-Degrade
		if !isQuarantined && shortVisHard >= 4 && shortTotal > 0 {
			shortVisRate := float64(shortVisHard) / float64(shortTotal)
			if shortVisRate >= 0.20 {
				isQuarantined = true
				out.BurstFastDemote = true
				applyCap(35.0, false, "short_15m_visible_hard_errors_quarantine")
			}
		}
		if !isQuarantined && !burstDegradeTriggered && shortVisHard >= 3 && shortTotal > 0 {
			shortVisRate := float64(shortVisHard) / float64(shortTotal)
			if shortVisRate >= 0.12 {
				burstDegradeTriggered = true
				out.BurstFastDemote = true
				applyCap(55.0, false, "short_15m_visible_hard_errors_degraded")
			}
		}
	}

	// Sustained 15m severe TTFT Avg circuit-breaker signal (5-gate anti-jitter & anti-outlier guard):
	// Prevents "zero-error but stalled" channels (e.g. sustained 45s-160s TTFT Avg) from being masked by
	// 100% reliability / cache / TPS sub-scores while refusing to kill healthy channels over single-request
	// outliers (e.g. 2s+2s+45s), <3m bursts, fast-median tails (P50=3s), or already-recovering windows.
	// Note: This emits a sustained-breach vote + fast T4 Degraded cap (45); ApplyV2Control confirms
	// across TTFTCircuitBreakConfirmTicks (default 3 ticks) before escalating to T5 + schedulable=false.
	if in.TTFTEnabled && in.TTFTCircuitBreakEnabled && in.TTFTCircuitBreakAvgMs > 0 {
		threshMs := in.TTFTCircuitBreakAvgMs
		minSamp := int64(in.TTFTCircuitBreakMinSamples)
		if minSamp <= 0 {
			minSamp = 5
		}
		minSlow := int64(in.TTFTCircuitBreakMinSlowCount)
		if minSlow <= 0 {
			minSlow = 3
		}
		if minSlow > minSamp {
			minSlow = minSamp
		}
		minSpanSec := int64(in.TTFTCircuitBreakMinSpanSeconds)
		if minSpanSec <= 0 {
			minSpanSec = 180
		}

		shortN := in.Short.TTFTSampleCount
		avgBreach := shortN >= minSamp && in.Short.TTFTAvgMs != nil && *in.Short.TTFTAvgMs >= threshMs
		if avgBreach {
			slowCountOK := in.Short.TTFTSlowCount >= minSlow
			spanOK := in.Short.TTFTSlowSpanSec >= minSpanSec
			p50Floor := int(math.Round(float64(threshMs) * 2.0 / 3.0))
			p50Slow := in.Short.TTFTP50Ms != nil && *in.Short.TTFTP50Ms >= p50Floor
			slowRatio := float64(in.Short.TTFTSlowCount) / float64(shortN)
			majoritySlowOK := p50Slow || slowRatio >= 0.50
			burstFloor := int(math.Round(float64(threshMs) * 0.80))
			fresh5mOK := in.BurstTTFTAvgMs != nil && *in.BurstTTFTAvgMs >= burstFloor && (in.BurstTTFTSampleCount >= 2 || in.BurstTTFTSampleCount == 1 && *in.BurstTTFTAvgMs >= 2*threshMs)

			if slowCountOK && spanOK && majoritySlowOK && fresh5mOK {
				out.SevereTTFTCircuitBreak = true
				out.BurstFastDemote = true
				applyCap(45.0, false, "short_15m_severe_ttft_avg_sustained")
			} else if !slowCountOK || !majoritySlowOK {
				out.Reasons = append(out.Reasons, "ttft_circuit_break_guarded_outlier")
			} else if !spanOK {
				out.Reasons = append(out.Reasons, "ttft_circuit_break_guarded_short_burst")
			} else {
				out.Reasons = append(out.Reasons, "ttft_circuit_break_guarded_recovering_or_stale")
			}
		}
	}

	// Non-auth repeated probe failure ONLY quarantines when online evidence is absent/insufficient
	// (never lets a synthetic probe override an actively healthy online workhorse!).
	if in.ProbeFailedRecent && !in.ProbeAuthFailedRecent {
		if in.PureProbeMode || in.EffectiveOnlineSamples < 8.0 {
			isQuarantined = true
			capV := math.Min(failCapNonAuth, 45.0)
			applyCap(capV, false, "probe_failed_no_online_traffic")
		} else {
			out.Reasons = append(out.Reasons, "probe_failure_ignored_online_healthy")
		}
	}

	if isQuarantined {
		out.State = HealthStateQuarantined
		return out
	}

	// --- 3. Proven evidence check ---
	// A fresh, passing Sub2API scheduled/manual latency_ms probe IMMEDIATELY proves channel
	// health without waiting for real online traffic (LatencyMS-first scheduling).
	// Accounts without probes become proven once they accumulate >= minProven real online requests.
	probeProven := in.LatencyEnabled && in.ProbeAvail && in.ProbeSuccess && in.LatencyFreshness > 0
	onlineProven := in.EffectiveOnlineSamples >= minProven
	out.OnlineProven = onlineProven
	if in.PureProbeMode {
		out.IsProven = probeProven
	} else {
		out.IsProven = probeProven || onlineProven
	}

	// --- 4. DEGRADED (Physical/SLA operational faults vs pure low-score degradation) ---
	effectivePostScore := clampFloat(in.PreCapScore-out.RuntimePenalty-in.TPSPenalty-in.TTFTPenalty, 0, 100)
	isOpDegraded := burstDegradeTriggered
	if isRateLimited || isOverloaded {
		isOpDegraded = true
	}
	if in.ReliabilityEnabled && in.OpsMonitoringEnabled && in.EffectiveOnlineSamples >= 5.0 && in.EffectiveSeverityRate >= 0.10 {
		isOpDegraded = true
		out.Reasons = append(out.Reasons, "elevated_error_rate")
	}
	if in.TPSEnabled && in.TPSAvail && in.TPSValue != nil && *in.TPSValue < 18.0 {
		isOpDegraded = true
		out.Reasons = append(out.Reasons, "severe_low_tps_degraded")
	}
	if in.TTFTEnabled && (in.TTFTPenalty >= 15.0 || out.SevereTTFTCircuitBreak) {
		isOpDegraded = true
		if in.TTFTPenalty >= 15.0 {
			out.Reasons = append(out.Reasons, "high_ttft_avg_degraded")
		}
	}
	out.OperationalDegraded = isOpDegraded
	isDegraded := isOpDegraded
	if in.HasActiveEvidence && effectivePostScore < 60.0 {
		isDegraded = true
		out.Reasons = append(out.Reasons, "low_quality_score")
	}

	if isDegraded {
		out.State = HealthStateDegraded
		return out
	}

	// --- 5. IDLE vs HEALTHY ---
	if !in.HasActiveEvidence || !out.IsProven {
		out.State = HealthStateIdle
		return out
	}

	out.State = HealthStateHealthy
	return out
}

// v2WilsonLowerBound computes the lower bound of the Wilson score binomial confidence interval
// (z=1.645 corresponds to 95% one-sided / 90% two-sided confidence).
func v2WilsonLowerBound(failures, total, z float64) float64 {
	if total <= 0 || failures <= 0 {
		return 0
	}
	p := failures / total
	if p > 1 {
		p = 1
	}
	z2 := z * z
	denom := 1.0 + z2/total
	center := p + z2/(2.0*total)
	rad := z * math.Sqrt((p*(1.0-p)+z2/(4.0*total))/total)
	lb := (center - rad) / denom
	if lb < 0 {
		return 0
	}
	return lb
}
