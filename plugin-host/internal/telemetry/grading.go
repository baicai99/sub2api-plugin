package telemetry

import (
	"math"
	"regexp"
	"strings"
)

const (
	GradeHealthy      = "healthy"
	GradeDegraded     = "degraded"
	GradeUnhealthy    = "unhealthy"
	GradeInsufficient = "insufficient"
	GradeIdle         = "idle"
)

const (
	CategoryTimeout = "timeout"
	Category429     = "429"
	CategoryAuth    = "auth"
	Category5xx     = "5xx"
	Category4xx     = "4xx"
	CategoryOther   = "other"
)

const (
	ExemptReasonBalanceInsufficient = "balance_insufficient"
	ExemptReasonModelUnsupported    = "model_unsupported"
	ExemptReasonContentPolicy       = "content_policy"
	ExemptReasonClientInvalidReq    = "client_invalid_request"
	ExemptReasonClient4xx           = "client_4xx"
)

const (
	// TimeoutMessageSQLPattern matches transport/EOF/connection timeout messages on 0/200/502/503 responses.
	// Shared identically between Go RE2 (timeoutMsgRe) and PostgreSQL POSIX regex (ClassifiedEventsCTE).
	TimeoutMessageSQLPattern = `(timeout|deadline exceeded|unexpected eof|connection reset|connection refused|tls handshake|dial tcp)`

	// Timeout499MessageSQLPattern matches client-canceled 499 messages carrying transport/stream timeout clues.
	// Shared identically between Go RE2 (timeout499MsgRe) and PostgreSQL POSIX regex (ClassifiedEventsCTE).
	Timeout499MessageSQLPattern = `(timeout|deadline exceeded|unexpected eof|connection|dial|stream)`

	// BalanceInsufficientSQLPattern is the PostgreSQL POSIX regex mirroring balanceInsufficientRe
	// for read-only telemetry and scheduled-test balance exemption queries.
	BalanceInsufficientSQLPattern = `(insufficient.*balance|insufficient.*user.*quota|insufficient_user_quota|not enough quota to pre-consume|余额不足|本次请求需预留约)`

	// TransientRelay403SQLPattern mirrors transientRelay403Re for PostgreSQL POSIX regex matching.
	TransientRelay403SQLPattern = `(temporarily unavailable|service unavailable|all lines.*busy|please retry|overloaded|upstream.*busy|try again later)`

	// HardAuthMessageSQLPattern mirrors hardAuthMsgRe for PostgreSQL POSIX regex matching.
	HardAuthMessageSQLPattern = `(invalid[_ ]?api[_ ]?key|unauthorized|permission[_ ]?denied|所属分组已停用|账号已停用|分组已禁用|revoked|account.*suspended|account.*disabled|authentication[_ ]?failed|token.*expired|credential.*invalid)`

	// ModelUnsupportedSQLPattern matches 400/404 model-not-supported / model-not-found messages.
	// Shared identically between Go RE2 (modelUnsupportedRe) and PostgreSQL POSIX regex (ClassifiedEventsCTE).
	ModelUnsupportedSQLPattern = `(is not supported by any configured account|model.*not found|model .* is not available|unknown provider for model|does not exist)`
)

var (
	timeoutMsgRe          = regexp.MustCompile(`(?is)` + TimeoutMessageSQLPattern)
	timeout499MsgRe       = regexp.MustCompile(`(?is)` + Timeout499MessageSQLPattern)
	cfWAF403Re            = regexp.MustCompile(`(?is)(\berror\s*code:\s*(1010|1020)\b|blocked access based on your browser'?s signature)`)
	transientRelay403Re   = regexp.MustCompile(`(?is)` + TransientRelay403SQLPattern)
	hardAuthMsgRe         = regexp.MustCompile(`(?is)` + HardAuthMessageSQLPattern)
	balanceInsufficientRe = regexp.MustCompile(`(?is)` + BalanceInsufficientSQLPattern)
	modelUnsupportedRe    = regexp.MustCompile(`(?is)` + ModelUnsupportedSQLPattern)
	contentPolicyRe       = regexp.MustCompile(`(?is)(usage policy|flagged as potentially violating|内容审计命中风险规则|违反了我们的内容政策|违反了关于潜在欺诈|i'm sorry, i can't help with that request|cyber_policy)`)
	clientInvalidReqRe    = regexp.MustCompile(`(?is)(encrypted (?:function output )?content.*could not be (?:verified|decrypted|decoded)|cannot prove ownership of opaque conversation state|function_call_output requires item_reference|invalid .*signature.*thinking|does not support top-level tool|does not support.*temperature|does not support.*prefill|invalid type for 'input'|one of "input" or "previous_response_id"|string should have at least|invalid json request body|request payload is too large|model is required|image data is invalid|mask/markup 暂不支持|context_length_exceeded|maximum context length|too many tokens|invalid value:)`)
)

// IsHardAuthMessage reports whether an error message explicitly confirms credential/key/group
// revocation or invalidation rather than a transient relay/WAF 403 glitch.
func IsHardAuthMessage(msg string) bool {
	return hardAuthMsgRe.MatchString(msg)
}

// IsBalanceInsufficientMessage reports whether an error message indicates wallet/quota exhaustion
// rather than an upstream channel reliability or credential-revocation defect.
func IsBalanceInsufficientMessage(msg string) bool {
	return balanceInsufficientRe.MatchString(msg)
}

// RawErrorEvent captures fields required for MECE 6-bucket error classification
// and production-calibrated non-upstream penalty exemption policy.
// Matches the exact SQL CASE WHEN priority order in repo.go ClassifiedEventsCTE.
type RawErrorEvent struct {
	StatusCode  int
	Kind        string
	Stage       string
	Phase       string
	ErrorType   string
	ErrorOwner  string
	Message     string
	NetErrType  string
	IsRecovered bool
}

// ClassifyErrorPolicy assigns an error event to exactly one of the 6 MECE categories
// (timeout | 429 | auth | 5xx | 4xx | other) AND determines whether the event is
// exempted from channel-quality penalties (with a canonical exemptReason).
//
// This function is the Go single source of truth matching repo.go ClassifiedEventsCTE 1:1.
func ClassifyErrorPolicy(ev RawErrorEvent) (category string, exempt bool, exemptReason string) {
	// Step 1: MECE 6-bucket category classification
	switch {
	// 1. Explicit timeout / transport failure (including Cloudflare 524 origin timeout)
	case ev.StatusCode == 408 || ev.StatusCode == 504 || ev.StatusCode == 524 ||
		ev.Kind == "request_error" || ev.Kind == "first_output_timeout" ||
		ev.NetErrType != "":
		category = CategoryTimeout
	// 2. Rate limit (429)
	case ev.StatusCode == 429 || ev.ErrorType == "rate_limit_error":
		category = Category429
	// 2b. Cloudflare WAF / Browser Integrity edge 403 (error code: 1010 / 1020, browser signature block),
	//     mid-stream downstream relay 403 (stream_failed_after_output / stream_failed after HTTP auth
	//     already succeeded), and transient relay-busy 403 ("Upstream service temporarily unavailable,
	//     please retry" without explicit credential-revocation markers) are upstream/edge faults rather
	//     than revoked credentials; penalize as 5xx.
	case ev.StatusCode == 403 &&
		(cfWAF403Re.MatchString(ev.Message) ||
			ev.Kind == "stream_failed_after_output" ||
			ev.Kind == "stream_failed" ||
			(ev.Stage != "account_auth" &&
				ev.Phase != "account_auth" &&
				ev.Kind != "credential_failover" &&
				ev.ErrorType != "authentication_error" &&
				ev.ErrorType != "permission_error" &&
				ev.ErrorType != "forbidden_error" &&
				transientRelay403Re.MatchString(ev.Message) &&
				!hardAuthMsgRe.MatchString(ev.Message))):
		category = Category5xx
	// 3. Auth / credential / forbidden (checked BEFORE message-based timeout heuristic
	//    so "OAuth token timeout" with 401 or stage=account_auth is never misclassified)
	case ev.StatusCode == 401 || ev.StatusCode == 403 ||
		ev.Stage == "account_auth" ||
		ev.Kind == "credential_failover" ||
		ev.Phase == "account_auth" ||
		ev.ErrorType == "authentication_error" ||
		ev.ErrorType == "permission_error" ||
		ev.ErrorType == "forbidden_error":
		category = CategoryAuth
	// 4. Transport/EOF/connection/stream timeout inferred from message on 0/200(recovered)/499/502/503
	case ((ev.StatusCode == 0 || ev.StatusCode == 200 || ev.StatusCode == 502 || ev.StatusCode == 503) &&
		timeoutMsgRe.MatchString(ev.Message)) ||
		(ev.StatusCode == 499 && timeout499MsgRe.MatchString(ev.Message)):
		category = CategoryTimeout
	// 5. Upstream 5xx / overload
	case (ev.StatusCode >= 500 && ev.StatusCode < 600) ||
		ev.ErrorType == "overloaded_error" ||
		ev.ErrorType == "service_unavailable" ||
		ev.ErrorType == "service_unavailable_error":
		category = Category5xx
	// 6. Other 4xx
	case ev.StatusCode >= 400 && ev.StatusCode < 500:
		category = Category4xx
	// 7. Catch-all
	default:
		category = CategoryOther
	}

	// Step 2: Production-calibrated non-upstream exemption policy (exact 1:1 parity with SQL CTE)
	switch {
	// E1. Balance / quota exhausted (403/429/524 or wrapped statuses)
	case balanceInsufficientRe.MatchString(ev.Message):
		exemptReason = ExemptReasonBalanceInsufficient
	// E2. Unsupported model (400/404)
	case (ev.StatusCode == 400 || ev.StatusCode == 404) && modelUnsupportedRe.MatchString(ev.Message):
		exemptReason = ExemptReasonModelUnsupported
	// E3. Content / usage policy refusal (400/403/502)
	case (ev.StatusCode == 400 || ev.StatusCode == 403 || ev.StatusCode == 502) && contentPolicyRe.MatchString(ev.Message):
		exemptReason = ExemptReasonContentPolicy
	// E4. Client request / protocol / parameter errors (explicit patterns on 400/403/413/422/502,
	//     or error_owner='client' on non-upstream categories so 499 timeout & upstream faults stay penalized)
	case ((ev.StatusCode == 400 || ev.StatusCode == 403 || ev.StatusCode == 413 || ev.StatusCode == 422 || ev.StatusCode == 502) &&
		clientInvalidReqRe.MatchString(ev.Message)) ||
		(strings.EqualFold(strings.TrimSpace(ev.ErrorOwner), "client") &&
			category != CategoryTimeout && category != CategoryAuth && category != Category429 && category != Category5xx):
		exemptReason = ExemptReasonClientInvalidReq
	// E5. Remaining non-timeout 4xx (excluding 401/403/408/429)
	case category == Category4xx &&
		ev.StatusCode >= 400 && ev.StatusCode < 500 &&
		ev.StatusCode != 401 && ev.StatusCode != 403 && ev.StatusCode != 408 && ev.StatusCode != 429:
		exemptReason = ExemptReasonClient4xx
	}

	return category, exemptReason != "", exemptReason
}

// ClassifyErrorMECE assigns an error event to exactly one of the 6 MECE categories:
// timeout | 429 | auth | 5xx | 4xx | other
func ClassifyErrorMECE(ev RawErrorEvent) string {
	cat, _, _ := ClassifyErrorPolicy(ev)
	return cat
}

// ComputeRates returns (errorRatePct, successRatePct) rounded to 2 decimal places such that
// errorRatePct + successRatePct == 100.00 whenever computable.
// Returns (nil, nil) when totalRequests == 0 or opsMonitoringEnabled == false.
func ComputeRates(totalRequests, errorCount int64, opsMonitoringEnabled bool) (*float64, *float64) {
	if !opsMonitoringEnabled || totalRequests <= 0 {
		return nil, nil
	}
	errPct := round2(float64(errorCount) * 100.0 / float64(totalRequests))
	if errPct < 0 {
		errPct = 0
	}
	if errPct > 100 {
		errPct = 100
	}
	succPct := round2(100.0 - errPct)
	return &errPct, &succPct
}

// ComputeSingleErrorRate returns error_rate_pct for a timeseries or model bucket.
func ComputeSingleErrorRate(totalRequests, errorCount int64, opsMonitoringEnabled bool) *float64 {
	errPct, _ := ComputeRates(totalRequests, errorCount, opsMonitoringEnabled)
	return errPct
}

// ComputeCacheTotalInputTokens returns the non-negative total prompt input token count
// (input_tokens + cache_creation_tokens + cache_read_tokens), clamping negative inputs to 0.
func ComputeCacheTotalInputTokens(inputTokens, cacheCreationTokens, cacheReadTokens int64) int64 {
	if inputTokens < 0 {
		inputTokens = 0
	}
	if cacheCreationTokens < 0 {
		cacheCreationTokens = 0
	}
	if cacheReadTokens < 0 {
		cacheReadTokens = 0
	}
	return inputTokens + cacheCreationTokens + cacheReadTokens
}

// ComputeCacheHitRatePct returns cache hit rate percentage in [0, 100] rounded to 2 decimal places.
// Returns nil when totalInputTokens <= 0.
func ComputeCacheHitRatePct(cacheReadTokens, totalInputTokens int64) *float64 {
	if totalInputTokens <= 0 {
		return nil
	}
	if cacheReadTokens < 0 {
		cacheReadTokens = 0
	}
	pct := clampFloat(round2(float64(cacheReadTokens)*100.0/float64(totalInputTokens)), 0, 100)
	return &pct
}

// ComputeEffectiveTPSMs mirrors TPSEffectiveMsExprSQL 1:1 in pure Go for unit tests and verification.
// For a valid streaming request (outputTokens >= 32, firstTokenMs > 0, durationMs >= 200), returns
// post-TTFT decode_ms when trustworthy, or falls back to end-to-end durationMs when decode_ms
// collapses (reasoning / buffered pseudo-streaming).
func ComputeEffectiveTPSMs(outputTokens, firstTokenMs, durationMs int64) (effectiveMs int64, usedE2EFallback bool) {
	if durationMs <= 0 {
		return 0, true
	}
	if firstTokenMs <= 0 {
		return durationMs, true
	}
	decodeMs := durationMs - firstTokenMs
	minDecodeMs := (durationMs * TPSDecodeMinRatioPct) / 100
	if minDecodeMs < TPSDecodeMinMs {
		minDecodeMs = TPSDecodeMinMs
	}
	if decodeMs >= minDecodeMs {
		anomaly := float64(outputTokens)*1000.0 > TPSDecodeAnomalyCap*float64(decodeMs) && firstTokenMs > 3*decodeMs
		if !anomaly {
			return decodeMs, false
		}
	}
	return durationMs, true
}

// ComputeWeightedTPS returns token-weighted output throughput (Tokens/s) rounded to 2 decimal places
// and clamped to [0, TPSMaxSanityCap]. Returns nil when outputTokens <= 0 or durationMs <= 0.
func ComputeWeightedTPS(outputTokens, durationMs int64) *float64 {
	if outputTokens <= 0 || durationMs <= 0 {
		return nil
	}
	tps := clampFloat(round2(float64(outputTokens)*1000.0/float64(durationMs)), 0, TPSMaxSanityCap)
	return &tps
}

// ResolveEffectiveTPS resolves the canonical effective output throughput (Tokens/s), weighted average,
// median P50, sample count, and source ("decode" preferred over "e2e_fallback").
func ResolveEffectiveTPS(
	decodeSamples, decodeOutTokens, decodeMs int64,
	decodeP50 *float64,
	e2eSamples, e2eOutTokens, e2eMs int64,
) (effective *float64, avg *float64, p50 *float64, samples int64, source string) {
	if decodeSamples > 0 {
		avg = ComputeWeightedTPS(decodeOutTokens, decodeMs)
		if decodeP50 != nil && !math.IsNaN(*decodeP50) && !math.IsInf(*decodeP50, 0) && *decodeP50 > 0 {
			v := clampFloat(round2(*decodeP50), 0, TPSMaxSanityCap)
			p50 = &v
		}
		switch {
		case p50 != nil && avg != nil:
			v := clampFloat(round2(0.70*(*p50)+0.30*(*avg)), 0, TPSMaxSanityCap)
			effective = &v
		case p50 != nil:
			v := *p50
			effective = &v
		case avg != nil:
			v := *avg
			effective = &v
		}
		if effective != nil {
			return effective, avg, p50, decodeSamples, TPSSourceDecode
		}
	}
	if e2eSamples > 0 {
		avg = ComputeWeightedTPS(e2eOutTokens, e2eMs)
		if avg != nil {
			v := *avg
			return &v, avg, nil, e2eSamples, TPSSourceE2EFallback
		}
	}
	return nil, nil, nil, 0, TPSSourceNone
}

// ComputeTPSPenalty computes the continuous, confidence-damped low-TPS score deduction in [0, maxPenalty].
// Accounts meeting or exceeding warnTPS always receive 0 penalty (penalize-only semantics).
func ComputeTPSPenalty(tps, warnTPS, maxPenalty, effectiveSamples float64, source string) float64 {
	if math.IsNaN(tps) || math.IsInf(tps, 0) || tps < 0 {
		return 0
	}
	if math.IsNaN(warnTPS) || math.IsInf(warnTPS, 0) || warnTPS <= 0 {
		warnTPS = 25.0
	}
	if math.IsNaN(maxPenalty) || math.IsInf(maxPenalty, 0) || maxPenalty <= 0 {
		return 0
	}
	if tps >= warnTPS || effectiveSamples <= 0 {
		return 0
	}
	deficit := clampFloat((warnTPS-tps)/warnTPS, 0, 1)
	var frac float64
	switch {
	case deficit <= 0.40:
		frac = 1.30 * deficit
	case deficit <= 0.80:
		frac = 0.52 + 1.00*(deficit-0.40)
	default:
		frac = 0.92 + 0.40*(deficit-0.80)
	}
	conf := effectiveSamples / (effectiveSamples + 2.0)
	srcFactor := 1.0
	if source == TPSSourceE2EFallback {
		srcFactor = 0.70
	}
	return clampFloat(round2(maxPenalty*frac*conf*srcFactor), 0, maxPenalty)
}

// ComputeTTFTPenalty computes the absolute penalize-only score deduction in [0, maxPenalty]
// whenever TTFT Avg strictly exceeds warnMs (default 10000ms = 10s).
// Accounts with ttftAvgMs <= warnMs always receive 0 penalty; breaches above warnMs incur an
// immediate meaningful deduction that accelerates smoothly across [warnMs, warnMs+5s] (10s -> 15s)
// so slow channels cannot be masked by peer-relative ratios or 100% reliability/cache scores.
func ComputeTTFTPenalty(ttftAvgMs, warnMs, maxPenalty, effectiveSamples float64) float64 {
	if math.IsNaN(ttftAvgMs) || math.IsInf(ttftAvgMs, 0) || ttftAvgMs <= 0 {
		return 0
	}
	if math.IsNaN(warnMs) || math.IsInf(warnMs, 0) || warnMs <= 0 {
		warnMs = 10000.0
	}
	if math.IsNaN(maxPenalty) || math.IsInf(maxPenalty, 0) || maxPenalty <= 0 {
		return 0
	}
	if ttftAvgMs <= warnMs || effectiveSamples <= 0 {
		return 0
	}
	excess := ttftAvgMs - warnMs
	span := math.Max(warnMs*0.50, 5000.0)
	baseFloor := 0.16 * math.Min(1.0, excess/300.0)
	ramp := 0.84 * math.Min(1.0, excess/span)
	frac := clampFloat(baseFloor+ramp, 0, 1)
	conf := effectiveSamples / (effectiveSamples + 2.0)
	return clampFloat(round2(maxPenalty*frac*conf), 0, maxPenalty)
}

// GradeInput contains all inputs needed to compute health_grade, health_reasons, and health_score.
type GradeInput struct {
	OpsMonitoringEnabled bool
	AccountRuntimeStatus string
	IsRateLimitedNow     bool
	IsOverloadedNow      bool
	IsTempUnschedNow     bool
	TotalRequests        int64
	ErrorAuthCount       int64
	ErrorRatePct         *float64
	TTFTSampleCount      int64
	TTFTAvgMs            *int
	TTFTP50Ms            *int
	TTFTP95Ms            *int
	TPSSampleCount       int64
	TPSEffective         *float64
	TPSSource            string
	Config               AccountQualityConfig
}

// isSevereAuthForHealth determines whether auth errors represent a genuine credential outage
// rather than isolated transient 403s on a high-volume healthy channel (e.g., 1-2 out of 5,000+ reqs).
func isSevereAuthForHealth(authCount, totalReqs int64, errRatePct *float64) bool {
	if authCount <= 0 {
		return false
	}
	if totalReqs < 20 {
		return true
	}
	availPct := 100.0
	if errRatePct != nil {
		availPct = 100.0 - *errRatePct
	}
	if availPct < 95.0 {
		return true
	}
	authRatePct := float64(authCount) * 100.0 / float64(totalReqs)
	if authRatePct >= 2.0 {
		return true
	}
	if authCount >= 5 && authRatePct >= 0.5 {
		return true
	}
	return false
}

// isExtremeTTFTStall determines whether high TTFT P95 represents an unusable stall warranting
// GradeUnhealthy, vs. normal reasoning-model tail latency on a high-availability channel (GradeDegraded).
func isExtremeTTFTStall(in GradeInput) bool {
	cfg := in.Config
	minSample := int64(cfg.MinSampleCount)
	if in.TTFTSampleCount < minSample || in.TTFTP95Ms == nil {
		return false
	}
	p95 := *in.TTFTP95Ms
	warn := cfg.Thresholds.TTFTP95WarnMs
	if warn <= 0 {
		warn = 20000
	}
	if p95 < warn {
		return false
	}
	// High TTFT P95 combined with elevated error rate is genuinely unhealthy.
	if in.OpsMonitoringEnabled && in.TotalRequests >= minSample &&
		in.ErrorRatePct != nil && *in.ErrorRatePct >= cfg.Thresholds.ErrorRateGoodPct {
		return true
	}
	// Pure latency stall is only unhealthy when tail latency is extreme (>= max(2*warn, 45s))
	// and median TTFT (when present) is also severely stalled (>= max(2*good, 15s)).
	extremeP95 := maxInt(warn*2, 45000)
	if p95 >= extremeP95 {
		if in.TTFTP50Ms == nil {
			return true
		}
		good := cfg.Thresholds.TTFTP95GoodMs
		if good <= 0 {
			good = 8000
		}
		extremeP50 := maxInt(good*2, 15000)
		if *in.TTFTP50Ms >= extremeP50 {
			return true
		}
	}
	return false
}

// EvaluateHealth implements the deterministic 5-level grading decision tree and 0..100
// health_score formula with level guardrails from docs/metrics-product-spec.md Section 3.2-3.3.
func EvaluateHealth(in GradeInput) (grade string, score *int, reasons []string) {
	cfg := in.Config
	minSample := int64(cfg.MinSampleCount)

	severeAuth := cfg.AuthErrorImmediateUnhealthy && isSevereAuthForHealth(in.ErrorAuthCount, in.TotalRequests, in.ErrorRatePct)
	extremeTTFT := isExtremeTTFTStall(in)

	// 1. Unhealthy checks (highest priority — collects all triggered reasons)
	var unhealthyReasons []string
	if in.AccountRuntimeStatus == "error" {
		unhealthyReasons = append(unhealthyReasons, "account_status_error")
	}
	if severeAuth {
		unhealthyReasons = append(unhealthyReasons, "auth_error_detected")
	}
	if in.OpsMonitoringEnabled && in.TotalRequests >= minSample &&
		in.ErrorRatePct != nil && *in.ErrorRatePct >= cfg.Thresholds.ErrorRateWarnPct {
		unhealthyReasons = append(unhealthyReasons, "high_error_rate")
	}
	if extremeTTFT {
		unhealthyReasons = append(unhealthyReasons, "high_ttft_p95")
	}
	if len(unhealthyReasons) > 0 {
		s := computeHealthScore(GradeUnhealthy, unhealthyReasons, in)
		return GradeUnhealthy, &s, unhealthyReasons
	}

	// 2. Degraded checks
	var degradedReasons []string
	if in.IsRateLimitedNow {
		degradedReasons = append(degradedReasons, "rate_limited_now")
	}
	if in.IsOverloadedNow {
		degradedReasons = append(degradedReasons, "overloaded_now")
	}
	if in.IsTempUnschedNow {
		degradedReasons = append(degradedReasons, "temp_unsched_now")
	}
	if cfg.AuthErrorImmediateUnhealthy && in.ErrorAuthCount >= 1 && !severeAuth {
		degradedReasons = append(degradedReasons, "isolated_auth_error")
	}
	if in.OpsMonitoringEnabled && in.TotalRequests >= minSample &&
		in.ErrorRatePct != nil && *in.ErrorRatePct >= cfg.Thresholds.ErrorRateGoodPct {
		degradedReasons = append(degradedReasons, "elevated_error_rate")
	}
	if in.TTFTSampleCount >= minSample && in.TTFTP95Ms != nil {
		if *in.TTFTP95Ms >= cfg.Thresholds.TTFTP95WarnMs {
			degradedReasons = append(degradedReasons, "high_ttft_p95")
		} else if *in.TTFTP95Ms >= cfg.Thresholds.TTFTP95GoodMs {
			degradedReasons = append(degradedReasons, "elevated_ttft_p95")
		}
	}
	tpsCfg := cfg.EffectiveScoring().TPS
	tpsWarn := tpsCfg.WarnTPS
	if tpsWarn <= 0 {
		tpsWarn = 25.0
	}
	tpsMinSamples := int64(tpsCfg.MinSamples)
	if tpsMinSamples <= 0 {
		tpsMinSamples = 3
	}
	if tpsCfg.EffectiveEnabled() && in.TPSEffective != nil && in.TPSSampleCount >= tpsMinSamples && *in.TPSEffective < tpsWarn {
		degradedReasons = append(degradedReasons, "low_tps")
	}
	ttftPenCfg := cfg.EffectiveScoring().TTFTPenalty
	if ttftPenCfg.EffectiveEnabled() && in.TTFTAvgMs != nil && in.TTFTSampleCount >= int64(ttftPenCfg.EffectiveMinSamples()) && *in.TTFTAvgMs > ttftPenCfg.EffectiveWarnMs() {
		degradedReasons = append(degradedReasons, "high_ttft_avg")
	}
	if len(degradedReasons) > 0 {
		s := computeHealthScore(GradeDegraded, degradedReasons, in)
		return GradeDegraded, &s, degradedReasons
	}

	// 3. Idle (zero traffic and not unhealthy/degraded)
	if in.TotalRequests == 0 {
		return GradeIdle, nil, []string{"no_traffic"}
	}

	// 4. Insufficient (ops monitoring disabled OR below min_sample_count)
	var insuffReasons []string
	if !in.OpsMonitoringEnabled {
		insuffReasons = append(insuffReasons, "ops_monitoring_disabled")
	}
	if in.TotalRequests < minSample {
		insuffReasons = append(insuffReasons, "low_sample_count")
	}
	if len(insuffReasons) > 0 {
		return GradeInsufficient, nil, insuffReasons
	}

	// 5. Healthy
	s := computeHealthScore(GradeHealthy, nil, in)
	return GradeHealthy, &s, make([]string, 0)
}

func computeHealthScore(grade string, reasons []string, in GradeInput) int {
	cfg := in.Config
	minSample := int64(cfg.MinSampleCount)

	// Error rate penalty (0..60)
	penaltyErr := 0.0
	if in.OpsMonitoringEnabled && in.ErrorRatePct != nil {
		errPct := *in.ErrorRatePct
		good := cfg.Thresholds.ErrorRateGoodPct
		warn := cfg.Thresholds.ErrorRateWarnPct
		switch {
		case errPct <= good:
			if good > 0 {
				penaltyErr = (errPct / good) * 10.0
			}
		case errPct <= warn:
			penaltyErr = 10.0 + ((errPct-good)/(warn-good))*30.0
		default:
			denom := math.Max(warn, 10.0)
			penaltyErr = math.Min(60.0, 40.0+((errPct-warn)/denom)*20.0)
		}
	}

	// TTFT P95 penalty (0..30)
	penaltyTTFT := 0.0
	if in.TTFTSampleCount >= minSample && in.TTFTP95Ms != nil {
		p95 := float64(*in.TTFTP95Ms)
		good := float64(cfg.Thresholds.TTFTP95GoodMs)
		warn := float64(cfg.Thresholds.TTFTP95WarnMs)
		switch {
		case p95 <= good:
			if good > 0 {
				penaltyTTFT = (p95 / good) * 8.0
			}
		case p95 <= warn:
			penaltyTTFT = 8.0 + ((p95-good)/(warn-good))*14.0
		default:
			denom := math.Max(warn, 5000.0)
			penaltyTTFT = math.Min(30.0, 22.0+((p95-warn)/denom)*8.0)
		}
	}

	// Live runtime restriction penalty (15)
	penaltyRT := 0.0
	if in.IsRateLimitedNow || in.IsOverloadedNow || in.IsTempUnschedNow {
		penaltyRT = 15.0
	}

	// Low output throughput (TPS) penalty (penalize-only below warn_tps)
	penaltyTPS := 0.0
	tpsCfg := cfg.EffectiveScoring().TPS
	tpsWarn := tpsCfg.WarnTPS
	if tpsWarn <= 0 {
		tpsWarn = 25.0
	}
	tpsMaxPen := tpsCfg.MaxPenalty
	if tpsMaxPen < 0 {
		tpsMaxPen = 25.0
	}
	tpsMinSamples := int64(tpsCfg.MinSamples)
	if tpsMinSamples <= 0 {
		tpsMinSamples = 3
	}
	if tpsCfg.EffectiveEnabled() && in.TPSEffective != nil && in.TPSSampleCount >= tpsMinSamples && *in.TPSEffective < tpsWarn {
		penaltyTPS = ComputeTPSPenalty(*in.TPSEffective, tpsWarn, tpsMaxPen, float64(in.TPSSampleCount), in.TPSSource)
	}

	// Absolute high TTFT Avg mandatory deduction (>10s default)
	penaltyTTFTAvg := 0.0
	ttftPenCfg := cfg.EffectiveScoring().TTFTPenalty
	if ttftPenCfg.EffectiveEnabled() && in.TTFTAvgMs != nil && in.TTFTSampleCount >= int64(ttftPenCfg.EffectiveMinSamples()) && *in.TTFTAvgMs > ttftPenCfg.EffectiveWarnMs() {
		penaltyTTFTAvg = ComputeTTFTPenalty(float64(*in.TTFTAvgMs), float64(ttftPenCfg.EffectiveWarnMs()), ttftPenCfg.EffectiveMaxPenalty(), float64(in.TTFTSampleCount))
	}

	raw := int(math.Round(clampFloat(100.0-penaltyErr-penaltyTTFT-penaltyRT-penaltyTPS-penaltyTTFTAvg, 0, 100)))

	// Level guardrails (strict alignment with red/yellow/green bands)
	if containsReason(reasons, "account_status_error") {
		return 0
	}
	if containsReason(reasons, "auth_error_detected") {
		return minInt(raw, 25)
	}
	switch grade {
	case GradeUnhealthy:
		return minInt(raw, 49)
	case GradeDegraded:
		return clampInt(raw, 50, 79)
	case GradeHealthy:
		return clampInt(raw, 80, 100)
	default:
		return raw
	}
}

// SanitizeAndTruncate collapses whitespace/newlines and truncates to maxRunes runes.
func SanitizeAndTruncate(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func containsReason(reasons []string, target string) bool {
	for _, r := range reasons {
		if r == target {
			return true
		}
	}
	return false
}

func round2(v float64) float64 {
	return math.Round(v*100.0) / 100.0
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
