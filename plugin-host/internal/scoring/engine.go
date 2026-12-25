package scoring

import (
	"math"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

const (
	engDefaultTTFTGoodMs  = 8000
	engDefaultTTFTWarnMs  = 20000
	engDefaultErrGoodPct  = 5.0
	engDefaultErrWarnPct  = 15.0
	engJitterTTFTFloorMs  = 100.0
	engJitterDurFloorMs   = 500.0
	engMaxRuntimePenalty  = 35.0
	engPenaltyRateLimited = 18.0
	engPenaltyOverloaded  = 22.0
	engPenaltyTempUnsched = 25.0
)

// EvaluateAccount computes one account's explainable dynamic quality score (0..100),
// fusing multi-timescale online telemetry with sparse scheduled/manual LatencyMS samples,
// Empirical-Bayes sample confidence smoothing, live runtime safety caps, and asymmetric EMA.
func EvaluateAccount(
	in AccountEvalInput,
	prev AccountScoringState,
	cfg telemetry.ScoringConfig,
	now time.Time,
) (AccountEvalOutput, AccountScoringState) {
	nowUTC := now.UTC()
	reasons := make([]string, 0, 6)

	// 1. Resolve sanitized thresholds, active dimensions & parameters (safe defaults if zero-valued).
	ttftGood, ttftWarn := engResolveRangeInt(in.Thresholds.TTFTP95GoodMs, in.Thresholds.TTFTP95WarnMs, engDefaultTTFTGoodMs, engDefaultTTFTWarnMs)
	errGoodPct, errWarnPct := engResolveErrThresholds(in.Thresholds.ErrorRateGoodPct, in.Thresholds.ErrorRateWarnPct)
	latGood, latWarn := engResolveRangeInt(cfg.Latency.GoodMs, cfg.Latency.WarnMs, 5000, 18000)
	durGood, durWarn := engResolveRangeInt(cfg.Latency.DurationGoodMs, cfg.Latency.DurationWarnMs, 20000, 60000)

	dims, wRel0, wTTFT0, wLat0, wStab0, wCache0, activeDims, disabledDims, dimFallbackReasons := engResolveDimensionWeights(cfg)
	reasons = append(reasons, dimFallbackReasons...)
	allowDurFb := cfg.EffectiveAllowDurationFallback()
	winW1, winW2, winW3, dampK := engResolveWindowWeights(cfg.Windows)

	cacheGood := cfg.CacheRate.GoodPct
	cacheGoodDefaulted := false
	if math.IsNaN(cacheGood) || math.IsInf(cacheGood, 0) || cacheGood <= 0 || cacheGood > 100 {
		cacheGood = 90.0
		cacheGoodDefaulted = true
	}
	cacheWarn := cfg.CacheRate.WarnPct
	if math.IsNaN(cacheWarn) || math.IsInf(cacheWarn, 0) || cacheWarn < 0 || cacheWarn >= cacheGood || (cacheGoodDefaulted && cacheWarn == 0) {
		cacheWarn = math.Min(80.0, cacheGood*0.85)
	}
	cacheMinInput := cfg.CacheRate.MinInputTokens
	if cacheMinInput < 0 {
		cacheMinInput = 16384
	}
	cacheMinReqs := cfg.CacheRate.MinRequests
	if cacheMinReqs <= 0 {
		cacheMinReqs = 8
	}

	tpsEnabled := cfg.TPS.EffectiveEnabled()
	tpsWarn := cfg.TPS.WarnTPS
	if math.IsNaN(tpsWarn) || math.IsInf(tpsWarn, 0) || tpsWarn <= 0 {
		tpsWarn = 25.0
	}
	tpsMaxPenalty := cfg.TPS.MaxPenalty
	if math.IsNaN(tpsMaxPenalty) || math.IsInf(tpsMaxPenalty, 0) || tpsMaxPenalty < 0 {
		tpsMaxPenalty = 25.0
	}
	if tpsMaxPenalty > 50.0 {
		tpsMaxPenalty = 50.0
	}
	tpsMinSamples := cfg.TPS.MinSamples
	if tpsMinSamples <= 0 {
		tpsMinSamples = 3
	}

	priorScore := cfg.Reliability.PriorScore
	if priorScore <= 0 && cfg.Reliability.BayesK == 0 {
		priorScore = 72.0
	}
	priorScore = clampFloat(priorScore, 0, 100)
	bayesK := cfg.Reliability.BayesK
	if bayesK < 0 {
		bayesK = 0
	}

	halfLifeH := cfg.Latency.HalfLifeHours
	if halfLifeH <= 0 {
		halfLifeH = 6.0
	}
	maxAgeH := cfg.Latency.MaxAgeHours
	if maxAgeH < halfLifeH {
		maxAgeH = 48.0
	}
	failRecentH := cfg.Latency.FailRecentHours
	if failRecentH <= 0 {
		failRecentH = 2.0
	}
	onlineRecSucc := cfg.Latency.OnlineRecoverySuccesses
	if onlineRecSucc <= 0 {
		onlineRecSucc = 2
	}
	failCapNonAuth := cfg.Latency.FailCapNonAuth
	if failCapNonAuth <= 0 {
		failCapNonAuth = 55.0
	}
	failCapAuth := cfg.Latency.FailCapAuth
	if failCapAuth <= 0 {
		failCapAuth = 15.0
	}

	alphaDown := cfg.EMA.AlphaDown
	if alphaDown <= 0 || alphaDown > 1 {
		alphaDown = 0.55
	}
	alphaUp := cfg.EMA.AlphaUp
	if alphaUp <= 0 || alphaUp > 1 {
		alphaUp = 0.25
	}
	resetGapMin := cfg.EMA.ResetGapMinutes
	if resetGapMin <= 0 {
		resetGapMin = 30
	}

	// 2. Multi-timescale nested window weights & time-decayed effective sample count.
	exemptEnabled := cfg.Reliability.EffectiveExemptNonUpstream()
	windows := [3]WindowTelemetry{
		engApplyExemptPolicyWindow(in.Short, exemptEnabled),
		engApplyExemptPolicyWindow(in.Medium, exemptEnabled),
		engApplyExemptPolicyWindow(in.Long, exemptEnabled),
	}
	nomWinW := [3]float64{winW1, winW2, winW3}

	n1 := windows[0].TotalRequests()
	n2 := windows[1].TotalRequests()
	n3 := windows[2].TotalRequests()
	n2Nest := maxInt64(n1, n2)
	n3Nest := maxInt64(n2Nest, n3)
	nEff := float64(n1) + 0.60*float64(n2Nest-n1) + 0.30*float64(n3Nest-n2Nest)

	t1 := windows[0].TTFTSampleCount
	t2 := windows[1].TTFTSampleCount
	t3 := windows[2].TTFTSampleCount
	t2Nest := maxInt64(t1, t2)
	t3Nest := maxInt64(t2Nest, t3)
	nEffTTFT := float64(t1) + 0.60*float64(t2Nest-t1) + 0.30*float64(t3Nest-t2Nest)

	c1 := windows[0].CacheEligibleRequests
	c2 := windows[1].CacheEligibleRequests
	c3 := windows[2].CacheEligibleRequests
	c2Nest := maxInt64(c1, c2)
	c3Nest := maxInt64(c2Nest, c3)
	nEffCache := float64(c1) + 0.60*float64(c2Nest-c1) + 0.30*float64(c3Nest-c2Nest)

	var reqCounts [3]int64
	reqCounts[0], reqCounts[1], reqCounts[2] = n1, n2, n3
	hatWReq, hasAnyTraffic := engSampleAwareWeights(nomWinW, reqCounts, dampK)

	// 3. Sub-score 1: Reliability / MECE error severity weighted penalty rate.
	relAvail := in.OpsMonitoringEnabled && hasAnyTraffic
	rSev := 0.0
	relScore := priorScore
	staleLongDecay := 1.0
	if relAvail {
		for i := 0; i < 3; i++ {
			if hatWReq[i] > 0 {
				rSev += hatWReq[i] * engWindowSeverityRate(windows[i], cfg.Reliability, in.IncludeRecoveredFailover)
			}
		}
		// P1-5: When short & medium windows are completely empty (zero traffic for >= MediumMinutes)
		// and only stale long-window errors remain, smoothly time-decay old errors (90m half-life)
		// so 1-2 transient errors on a handful of requests do not lock a healthy channel out for 6h.
		if n1 == 0 && n2 == 0 && n3 > 0 && windows[2].LastErrorAt != nil && rSev > 0 {
			medMin := float64(cfg.Windows.MediumMinutes)
			if medMin <= 0 {
				medMin = 60.0
			}
			errAgeMin := nowUTC.Sub(windows[2].LastErrorAt.UTC()).Minutes()
			if errAgeMin > medMin {
				staleLongDecay = math.Exp(-(errAgeMin - medMin) * math.Ln2 / 90.0)
				rSev *= staleLongDecay
			}
		}
		relScore = engReliabilityScore(rSev, errGoodPct/100.0, errWarnPct/100.0)
	} else if !in.OpsMonitoringEnabled && dims.Reliability {
		reasons = append(reasons, "ops_monitoring_disabled")
	}

	// 4. Sub-score 2: TTFT speed (blended P50 + P95, non-streaming safe).
	var ttftP95Counts, ttftP50Counts [3]int64
	var ttftP95Vals, ttftP50Vals [3]float64
	var maxTTFTSamples int64
	for i := 0; i < 3; i++ {
		if windows[i].TTFTSampleCount > maxTTFTSamples {
			maxTTFTSamples = windows[i].TTFTSampleCount
		}
		if windows[i].TTFTSampleCount > 0 {
			if windows[i].TTFTP95Ms != nil && *windows[i].TTFTP95Ms > 0 {
				ttftP95Counts[i] = windows[i].TTFTSampleCount
				ttftP95Vals[i] = float64(*windows[i].TTFTP95Ms)
			}
			if windows[i].TTFTP50Ms != nil && *windows[i].TTFTP50Ms > 0 {
				ttftP50Counts[i] = windows[i].TTFTSampleCount
				ttftP50Vals[i] = float64(*windows[i].TTFTP50Ms)
			}
		}
	}
	hatWP95, hasTTFTP95 := engSampleAwareWeights(nomWinW, ttftP95Counts, dampK)
	hatWP50, hasTTFTP50 := engSampleAwareWeights(nomWinW, ttftP50Counts, dampK)

	ttftP95Blend := engWeightedSum(hatWP95, ttftP95Vals)
	ttftP50Blend := engWeightedSum(hatWP50, ttftP50Vals)

	ttftAvail := hasTTFTP95 || hasTTFTP50
	ttftScore := priorScore
	switch {
	case hasTTFTP95 && hasTTFTP50:
		sP50 := engPhiLatency(ttftP50Blend, 0.55*float64(ttftGood), 0.55*float64(ttftWarn))
		sP95 := engPhiLatency(ttftP95Blend, float64(ttftGood), float64(ttftWarn))
		ttftScore = 0.30*sP50 + 0.70*sP95
	case hasTTFTP95:
		ttftScore = engPhiLatency(ttftP95Blend, float64(ttftGood), float64(ttftWarn))
	case hasTTFTP50:
		ttftScore = engPhiLatency(ttftP50Blend, 0.55*float64(ttftGood), 0.55*float64(ttftWarn))
	}

	// 5. Online Duration fallback (end-to-end duration_p50_ms & duration_p95_ms).
	var durP50Counts, durP95Counts [3]int64
	var durP50Vals, durP95Vals [3]float64
	for i := 0; i < 3; i++ {
		sc := windows[i].SuccessCount
		if sc <= 0 {
			sc = windows[i].TotalRequests()
		}
		if sc > 0 {
			if windows[i].DurationP50Ms != nil && *windows[i].DurationP50Ms > 0 {
				durP50Counts[i] = sc
				durP50Vals[i] = float64(*windows[i].DurationP50Ms)
			}
			if windows[i].DurationP95Ms != nil && *windows[i].DurationP95Ms > 0 {
				durP95Counts[i] = sc
				durP95Vals[i] = float64(*windows[i].DurationP95Ms)
			}
		}
	}
	hatWDur50, hasDurP50 := engSampleAwareWeights(nomWinW, durP50Counts, dampK)
	hatWDur95, hasDurP95 := engSampleAwareWeights(nomWinW, durP95Counts, dampK)
	durP50Blend := engWeightedSum(hatWDur50, durP50Vals)
	durP95Blend := engWeightedSum(hatWDur95, durP95Vals)

	durAvail := hasDurP50 || hasDurP95
	durScore := priorScore
	if hasDurP50 {
		durScore = engPhiLatency(durP50Blend, float64(durGood), float64(durWarn))
	} else if hasDurP95 {
		durScore = engPhiLatency(durP95Blend, float64(durGood)*1.5, float64(durWarn)*1.5)
	}

	// 6. Sub-score 4: Tail stability / jitter ratio (TTFT primary, Duration fallback).
	stabAvail := false
	stabUsedDur := false
	stabScore := priorScore
	var jitterRatioPtr *float64
	if hasTTFTP50 && hasTTFTP95 && maxTTFTSamples >= 3 {
		j := ttftP95Blend / math.Max(ttftP50Blend, engJitterTTFTFloorMs)
		jr := round2(j)
		jitterRatioPtr = &jr
		stabScore = engStabilityScore(j)
		stabAvail = true
	} else if hasDurP50 && hasDurP95 && n3Nest >= 3 {
		j := durP95Blend / math.Max(durP50Blend, engJitterDurFloorMs)
		jr := round2(j)
		jitterRatioPtr = &jr
		stabScore = engStabilityScore(j)
		stabAvail = true
		stabUsedDur = true
	}

	// 7. Sub-score 3: Sparse scheduled/manual LatencyMS fusion with exponential freshness decay.
	// When latency dimension is disabled, strictly isolate probe freshness and probe failure side effects.
	latestLatMs, latestStatus, latestErrMsg, latestTestedAt, resolvedSrc := engResolveLatestLatency(in.Latency)
	var latestAgeSecPtr *int64
	freshness := 0.0
	probeAvail := false
	probeSuccess := false
	probeScore := priorScore
	probeFailedRecent := false
	probeAuthFailedRecent := false

	// Align scheduled_test bounds with end-to-end completion duration thresholds (matching dailyProbeDelayBounds)
	// because scheduled_test_results.latency_ms measures full model completion time (often 15-40s on reasoning models).
	// Manual latency probes keep explicit cfg.Latency.GoodMs / WarnMs bounds.
	probeGood, probeWarn := latGood, latWarn
	if resolvedSrc != LatencySourceManualSample {
		if durGood > probeGood {
			probeGood = durGood
		}
		if durWarn > probeWarn {
			probeWarn = durWarn
		}
		if probeWarn <= probeGood {
			probeWarn = probeGood * 3
		}
	}

	if latestTestedAt != nil {
		ageDur := nowUTC.Sub(latestTestedAt.UTC())
		if ageDur < 0 {
			ageDur = 0
		}
		ageSec := int64(ageDur.Seconds())
		latestAgeSecPtr = &ageSec
		ageHours := ageDur.Hours()

		if dims.Latency {
			if ageHours <= maxAgeH {
				freshness = math.Exp(-ageHours * math.Ln2 / halfLifeH)
				if freshness < 0 {
					freshness = 0
				}
				if freshness > 1 {
					freshness = 1
				}
			}

			if freshness > 0 {
				statusNorm := strings.ToLower(strings.TrimSpace(latestStatus))
				isProbeSuccess := statusNorm == "success" || (statusNorm == "" && latestLatMs != nil && *latestLatMs > 0)
				if isProbeSuccess && latestLatMs != nil && *latestLatMs > 0 {
					latVal := engWeightedProbeLatencyMs(in.Latency.RecentSamples, *latestLatMs, nowUTC, halfLifeH, maxAgeH)
					if resolvedSrc != LatencySourceManualSample && in.Latency.P50LatencyMs != nil && *in.Latency.P50LatencyMs > 0 {
						// Blend recent 3-sample average with 24h probe median (50/50) so a single slow
						// reasoning test run does not collapse an otherwise healthy channel's score.
						latVal = 0.50*latVal + 0.50*float64(*in.Latency.P50LatencyMs)
					}
					probeScore = engPhiLatency(latVal, float64(probeGood), float64(probeWarn))
					probeAvail = true
					probeSuccess = true
				} else if statusNorm != "" && statusNorm != "success" {
					// Failed probe test
					probeScore = 0.0
					probeAvail = true

					if ageHours <= failRecentH {
						postSucc := in.Latency.OnlineSuccessPostTest
						// If the failed probe happened strictly before the short window, short window
						// successes are guaranteed to be post-test recovery evidence.
						shortWinHours := float64(cfg.Windows.ShortMinutes) / 60.0
						if shortWinHours <= 0 {
							shortWinHours = 0.25
						}
						if postSucc == 0 && ageHours >= shortWinHours && in.Short.SuccessCount > 0 {
							postSucc = in.Short.SuccessCount
						}
						if postSucc < int64(onlineRecSucc) {
							if engIsAuthProbeFailure(latestStatus, latestErrMsg) {
								probeFailedRecent = true
								probeAuthFailedRecent = true
							} else {
								// For non-auth transient failures (502/503/429/timeout), avoid slapping a 2-hour
								// hard_cap=55 on a single isolated blip when the immediately preceding probe passed.
								// Require >=2 consecutive failures (or no preceding passing probe).
								consecFails, hasPrecedingPass := engConsecutiveRecentProbeFailures(in.Latency.RecentSamples, nowUTC, failRecentH)
								if consecFails >= 2 || !hasPrecedingPass {
									probeFailedRecent = true
								} else {
									reasons = append(reasons, "probe_single_failure_observed")
								}
							}
						} else {
							// Online recovery overrides the failed probe so probeScore=0 does not
							// penalize an actively recovered channel after its fail cap is lifted.
							probeAvail = false
							probeScore = priorScore
							reasons = append(reasons, "probe_failure_overridden_by_online_recovery")
						}
					}
				}
			}
		}
	}

	// Determine effective latency_source label respecting active dimension toggles.
	latencySource := LatencySourceNone
	if dims.Latency && probeAvail && freshness > 0 {
		if resolvedSrc != "" {
			latencySource = resolvedSrc
		} else {
			latencySource = LatencySourceScheduledTest
		}
	} else if dims.Latency && allowDurFb && durAvail {
		latencySource = LatencySourceDurationProxy
	} else if dims.TTFT && ttftAvail {
		latencySource = LatencySourceTTFTProxy
	}

	// 7b. Sub-score 5: Prompt Cache Hit Rate (multi-window eligible long-context requests with turn-1 cold-start protection).
	cacheDampK := math.Max(dampK, 6.0)
	var cacheCounts [3]int64
	var cacheRateVals [3]float64
	for i := 0; i < 3; i++ {
		if windows[i].CacheEligibleRequests > 0 && windows[i].CacheEligibleInputTokens > 0 {
			cacheCounts[i] = windows[i].CacheEligibleRequests
			cacheRateVals[i] = clampFloat(
				float64(windows[i].CacheReadTokens)*100.0/float64(windows[i].CacheEligibleInputTokens),
				0,
				100,
			)
		}
	}
	hatWCache, hasAnyCacheWindow := engSampleAwareWeights(nomWinW, cacheCounts, cacheDampK)
	var cacheHitRatePctPtr *float64
	if hasAnyCacheWindow {
		r := round2(clampFloat(engWeightedSum(hatWCache, cacheRateVals), 0, 100))
		cacheHitRatePctPtr = &r
	}
	longEligReqs := maxInt64(c3Nest, windows[2].CacheEligibleRequests)
	longEligInput := maxInt64(
		maxInt64(windows[0].CacheEligibleInputTokens, windows[1].CacheEligibleInputTokens),
		windows[2].CacheEligibleInputTokens,
	)
	cacheAvail := hasAnyCacheWindow && longEligReqs >= int64(cacheMinReqs) && longEligInput >= cacheMinInput
	cacheScore := priorScore
	if cacheAvail && cacheHitRatePctPtr != nil {
		cacheScore = engCacheRateScore(*cacheHitRatePctPtr, cacheGood, cacheWarn)
	}

	// 7c. Multi-window Output Throughput (TPS, Tokens/s) detection & penalize-only low-TPS deduction.
	// Prefers streaming post-TTFT decode TPS; gracefully falls back to E2E TPS only when no decode
	// samples exist across all three rolling windows.
	var (
		decodeCounts [3]int64
		decodeEffs   [3]float64
		decodeP50s   [3]float64
		decodeP50Cnt [3]int64
		decodeAvgs   [3]float64
		decodeAvgCnt [3]int64
		hasDecodeAny bool

		e2eCounts [3]int64
		e2eAvgs   [3]float64
		hasE2EAny bool
	)
	for i := 0; i < 3; i++ {
		w := windows[i]
		if w.TPSSampleCount > 0 {
			eff, avg, p50, _, _ := telemetry.ResolveEffectiveTPS(
				w.TPSSampleCount, w.TPSOutputTokens, w.TPSDecodeMs, w.TPSP50,
				0, 0, 0,
			)
			if eff != nil {
				decodeCounts[i] = w.TPSSampleCount
				decodeEffs[i] = *eff
				hasDecodeAny = true
				if p50 != nil {
					decodeP50Cnt[i] = w.TPSSampleCount
					decodeP50s[i] = *p50
				}
				if avg != nil {
					decodeAvgCnt[i] = w.TPSSampleCount
					decodeAvgs[i] = *avg
				}
			}
		}
		if w.E2ETPSSampleCount > 0 {
			avg := telemetry.ComputeWeightedTPS(w.E2ETPSOutputTokens, w.E2ETPSDurationMs)
			if avg != nil {
				e2eCounts[i] = w.E2ETPSSampleCount
				e2eAvgs[i] = *avg
				hasE2EAny = true
			}
		}
	}

	var (
		tpsValPtr    *float64
		tpsP50Ptr    *float64
		tpsAvgPtr    *float64
		tpsSamples   int64
		tpsSource    string
		tpsNEff      float64
		tpsConf      float64
		tpsAvail     bool
		tpsPen       float64
	)
	if hasDecodeAny {
		hatW, ok := engSampleAwareWeights(nomWinW, decodeCounts, dampK)
		if ok {
			v := round2(clampFloat(engWeightedSum(hatW, decodeEffs), 0, telemetry.TPSMaxSanityCap))
			tpsValPtr = &v
			if wP50, okP50 := engSampleAwareWeights(nomWinW, decodeP50Cnt, dampK); okP50 {
				p := round2(clampFloat(engWeightedSum(wP50, decodeP50s), 0, telemetry.TPSMaxSanityCap))
				tpsP50Ptr = &p
			}
			if wAvg, okAvg := engSampleAwareWeights(nomWinW, decodeAvgCnt, dampK); okAvg {
				a := round2(clampFloat(engWeightedSum(wAvg, decodeAvgs), 0, telemetry.TPSMaxSanityCap))
				tpsAvgPtr = &a
			}
			s1, s2, s3 := decodeCounts[0], decodeCounts[1], decodeCounts[2]
			s2Nest := maxInt64(s1, s2)
			s3Nest := maxInt64(s2Nest, s3)
			tpsSamples = s3Nest
			tpsNEff = float64(s1) + 0.60*float64(s2Nest-s1) + 0.30*float64(s3Nest-s2Nest)
			tpsSource = telemetry.TPSSourceDecode
		}
	} else if hasE2EAny {
		hatW, ok := engSampleAwareWeights(nomWinW, e2eCounts, dampK)
		if ok {
			v := round2(clampFloat(engWeightedSum(hatW, e2eAvgs), 0, telemetry.TPSMaxSanityCap))
			tpsValPtr = &v
			avgCopy := v
			tpsAvgPtr = &avgCopy
			s1, s2, s3 := e2eCounts[0], e2eCounts[1], e2eCounts[2]
			s2Nest := maxInt64(s1, s2)
			s3Nest := maxInt64(s2Nest, s3)
			tpsSamples = s3Nest
			tpsNEff = float64(s1) + 0.60*float64(s2Nest-s1) + 0.30*float64(s3Nest-s2Nest)
			tpsSource = telemetry.TPSSourceE2EFallback
		}
	}
	if tpsValPtr != nil && tpsSamples >= int64(tpsMinSamples) {
		tpsAvail = true
		tpsConf = clampFloat(tpsNEff/(tpsNEff+2.0), 0, 1)
		if tpsEnabled && *tpsValPtr < tpsWarn {
			tpsPen = telemetry.ComputeTPSPenalty(*tpsValPtr, tpsWarn, tpsMaxPenalty, tpsNEff, tpsSource)
			if tpsPen > 0 {
				reasons = append(reasons, "low_tps_penalty")
				if *tpsValPtr < 0.60*tpsWarn {
					reasons = append(reasons, "severe_low_tps")
				}
			}
		}
	}

	// 8. Smooth dynamic weight redistribution across enabled dimensions only (zero leakage to disabled dimensions).
	wProbeRaw := 0.0
	if dims.Latency && probeAvail && freshness > 0 {
		wProbeRaw = wLat0 * freshness * freshness
	}
	unusedLatW := 0.0
	if dims.Latency {
		unusedLatW = wLat0 - wProbeRaw
		if unusedLatW < 0 {
			unusedLatW = 0
		}
	}

	rRel := 0.0
	if dims.Reliability && relAvail {
		rRel = 0.30
	}
	rTTFT := 0.0
	if dims.TTFT && ttftAvail {
		rTTFT = 0.40
	}
	rDur := 0.0
	if dims.Latency && allowDurFb && durAvail {
		rDur = 0.30
	}
	rSum := rRel + rTTFT + rDur

	wRelRaw := 0.0
	if dims.Reliability && relAvail {
		wRelRaw = wRel0
		if rSum > 0 && unusedLatW > 0 {
			wRelRaw += unusedLatW * (rRel / rSum)
		}
	}
	wTTFTRaw := 0.0
	if dims.TTFT && ttftAvail {
		wTTFTRaw = wTTFT0
		if rSum > 0 && unusedLatW > 0 {
			wTTFTRaw += unusedLatW * (rTTFT / rSum)
		}
	}
	wDurRaw := 0.0
	if dims.Latency && allowDurFb && durAvail && rSum > 0 && unusedLatW > 0 {
		wDurRaw = unusedLatW * (rDur / rSum)
	}
	wStabRaw := 0.0
	if dims.Stability && stabAvail {
		wStabRaw = wStab0
	}
	wCacheRaw := 0.0
	if dims.CacheRate && cacheAvail {
		wCacheRaw = wCache0
	}

	wSum := wRelRaw + wTTFTRaw + wDurRaw + wProbeRaw + wStabRaw + wCacheRaw
	hasActiveEvidence := wSum > 0
	hasOnlineDims := (wRelRaw + wTTFTRaw + wDurRaw + wStabRaw + wCacheRaw) > 0
	pureProbeMode := dims.Latency && !dims.Reliability && !dims.TTFT && !dims.Stability && !dims.CacheRate && wDurRaw == 0

	// When an idle multi-dimension account has ZERO online traffic and only a PASSING scheduled
	// probe, a passing health check proves liveness and should never crush the account into the
	// 500+ tail purely due to reasoning-model generation variance.
	effProbeScore := probeScore
	if !pureProbeMode && !hasOnlineDims && probeAvail && probeSuccess && resolvedSrc != LatencySourceManualSample {
		if effProbeScore < 50.0 {
			effProbeScore = 50.0
		}
	}

	var wRelEff, wTTFTEff, wDurEff, wProbeEff, wStabEff, wCacheEff float64
	observedScore := priorScore
	if hasActiveEvidence {
		wRelEff = wRelRaw / wSum
		wTTFTEff = wTTFTRaw / wSum
		wDurEff = wDurRaw / wSum
		wProbeEff = wProbeRaw / wSum
		wStabEff = wStabRaw / wSum
		wCacheEff = wCacheRaw / wSum
		observedScore = wRelEff*relScore + wTTFTEff*ttftScore + wDurEff*durScore + wProbeEff*effProbeScore + wStabEff*stabScore + wCacheEff*cacheScore
		observedScore = clampFloat(observedScore, 0, 100)
	} else {
		reasons = append(reasons, "enabled_dimensions_no_data")
	}

	// Combined end-to-end latency display score.
	latCombined := priorScore
	switch {
	case wProbeEff+wDurEff > 0:
		latCombined = (wProbeEff*effProbeScore + wDurEff*durScore) / (wProbeEff + wDurEff)
	case dims.Latency && probeAvail:
		latCombined = effProbeScore
	case dims.Latency && allowDurFb && durAvail:
		latCombined = durScore
	case dims.TTFT && ttftAvail:
		latCombined = ttftScore
	}

	// 9. Dimension-aligned Empirical-Bayes sample confidence smoothing.
	var effSamples, conf float64
	if !hasActiveEvidence {
		effSamples = 0
		conf = 0
	} else if pureProbeMode {
		if probeAvail && freshness > 0 {
			mEff := engEffectiveProbeSamples(in.Latency.RecentSamples, latestTestedAt, freshness, nowUTC, halfLifeH, maxAgeH)
			kProbe := cfg.Latency.ProbeBayesK
			if math.IsNaN(kProbe) || math.IsInf(kProbe, 0) || kProbe <= 0 {
				kProbe = 0.25
			}
			effSamples = mEff
			if mEff+kProbe > 0 {
				conf = freshness * (mEff / (mEff + kProbe))
			}
		} else {
			effSamples = 0
			conf = 0
		}
	} else {
		nOnline := 0.0
		if dims.Reliability || wDurRaw > 0 {
			nOnline = nEff
		} else {
			if dims.TTFT || dims.Stability {
				nOnline = nEffTTFT
				if dims.Stability && stabUsedDur && nOnline == 0 {
					nOnline = nEff
				}
			}
			if dims.CacheRate && cacheAvail && nEffCache > nOnline {
				nOnline = nEffCache
			}
		}
		if n1 == 0 && n2 == 0 && staleLongDecay < 1.0 && nOnline > 0 {
			nOnline *= 0.35 + 0.65*staleLongDecay
		}
		nProbe := 0.0
		if dims.Latency && probeAvail && freshness > 0 {
			if !hasOnlineDims && probeSuccess && resolvedSrc != LatencySourceManualSample {
				nProbe = 1.0 * freshness
			} else {
				nProbe = 2.0 * freshness
			}
		}
		effSamples = nOnline + nProbe
		if effSamples+bayesK > 0 {
			conf = effSamples / (effSamples + bayesK)
		}
	}
	conf = clampFloat(conf, 0, 1)
	bayesScore := clampFloat(conf*observedScore+(1.0-conf)*priorScore, 0, 100)

	// 10. Live runtime penalties & hard safety caps (bypass Bayesian shrinkage!).
	accStatus := strings.ToLower(strings.TrimSpace(in.Account.Status))
	isRateLimited := in.Account.RateLimitResetAt != nil && in.Account.RateLimitResetAt.After(nowUTC)
	isOverloaded := in.Account.OverloadUntil != nil && in.Account.OverloadUntil.After(nowUTC)
	isTempUnsched := in.Account.TempUnschedulableUntil != nil && in.Account.TempUnschedulableUntil.After(nowUTC)

	rtPen := 0.0
	if isRateLimited {
		rtPen += engPenaltyRateLimited
		reasons = append(reasons, "rate_limited_now")
	}
	if isOverloaded {
		rtPen += engPenaltyOverloaded
		reasons = append(reasons, "overloaded_now")
	}
	if isTempUnsched {
		rtPen += engPenaltyTempUnsched
		reasons = append(reasons, "temp_unsched_now")
	}
	if rtPen > engMaxRuntimePenalty {
		rtPen = engMaxRuntimePenalty
	}

	hasHardCap := false
	hardCap := 100.0
	isFatal := false
	applyCap := func(capVal float64, fatal bool, reason string) {
		if !hasHardCap || capVal < hardCap {
			hardCap = capVal
			hasHardCap = true
		}
		if fatal {
			isFatal = true
		}
		if reason != "" {
			reasons = append(reasons, reason)
		}
	}

	if accStatus == "error" || accStatus == "disabled" {
		applyCap(0.0, true, "account_status_"+accStatus)
	}
	longAllAuthFailed := windows[2].ErrorAuthCount > 0 && windows[2].SuccessCount == 0
	if in.AuthImmediateUnhealthy && (windows[0].ErrorAuthCount > 0 || windows[1].ErrorAuthCount > 0 || longAllAuthFailed) {
		applyCap(failCapAuth, true, "auth_error_detected")
	}
	if probeAuthFailedRecent {
		applyCap(failCapAuth, true, "probe_auth_failed")
	} else if probeFailedRecent {
		applyCap(failCapNonAuth, false, "probe_failed_recent")
	}
	// Realtime scheduling avoidance for persistent balance exhaustion (daily/period reports stay exempted).
	isBalanceExhausted := false
	if in.Latency.RecentBalanceFailCount >= 2 && in.Latency.LatestBalanceFailAt != nil {
		balAgeH := nowUTC.Sub(in.Latency.LatestBalanceFailAt.UTC()).Hours()
		if balAgeH < 0 {
			balAgeH = 0
		}
		if balAgeH <= failRecentH && in.Short.SuccessCount < int64(onlineRecSucc) {
			isBalanceExhausted = true
			applyCap(25.0, false, "probe_balance_exhausted")
		}
	}
	nonBalTestTotal := in.Latency.WindowTotalCount - in.Latency.WindowBalanceFailCount
	if nonBalTestTotal < 0 {
		nonBalTestTotal = 0
	}
	probeAllFailed := nonBalTestTotal >= 3 && in.Latency.WindowSuccessCount == 0

	// Absolute high TTFT Avg mandatory deduction (>10s default, penalize-only, dimension-scoped).
	ttftPenAvgMs, _, ttftPen, ttftPenReasons := engEvaluateTTFTPenalty(windows, 0, nil, dims.TTFT, cfg.TTFTPenalty)
	reasons = append(reasons, ttftPenReasons...)

	rawScore := clampFloat(bayesScore-rtPen-tpsPen-ttftPen, 0, 100)
	var hardCapPtr *float64
	if hasHardCap {
		hc := round2(hardCap)
		hardCapPtr = &hc
		if rawScore > hardCap {
			rawScore = hardCap
		}
	}

	// 11. Asymmetric EMA temporal smoothing (fast attack on drops, cautious recovery, alpha=1 on fatal).
	emaScore := rawScore
	alphaUsed := 1.0
	scoreDropFromPrev := 0.0
	hasContinuousPrev := prev.HasEMA && prev.LastEvaluatedAt != nil &&
		nowUTC.Sub(prev.LastEvaluatedAt.UTC()) <= time.Duration(resetGapMin)*time.Minute &&
		nowUTC.Sub(prev.LastEvaluatedAt.UTC()) >= 0

	if hasContinuousPrev {
		if isFatal {
			alphaUsed = 1.0
		} else if rawScore < prev.EMAScore {
			alphaUsed = alphaDown
		} else {
			alphaUsed = alphaUp
		}
		emaScore = clampFloat(alphaUsed*rawScore+(1.0-alphaUsed)*prev.EMAScore, 0, 100)
		scoreDropFromPrev = prev.EMAScore - emaScore
	} else if prev.HasEMA {
		// Stale gap reset: still report drop relative to prior EMA for observability.
		scoreDropFromPrev = prev.EMAScore - rawScore
	}

	// 12. Confidence label, active-evidence hold decision, & low-cost probe recommendation.
	confLabel := ConfidenceInsufficientData
	if hasActiveEvidence {
		if pureProbeMode {
			switch {
			case effSamples >= 2.0 && conf >= 0.80:
				confLabel = ConfidenceHigh
			case conf >= 0.50:
				confLabel = ConfidenceMedium
			case effSamples > 0:
				confLabel = ConfidenceLow
			}
		} else {
			opsReady := in.OpsMonitoringEnabled || !dims.Reliability
			switch {
			case effSamples >= 30 && opsReady:
				confLabel = ConfidenceHigh
			case effSamples >= 10 && opsReady:
				confLabel = ConfidenceMedium
			case effSamples > 0:
				confLabel = ConfidenceLow
			}
		}
	}

	skipPriorityAdjust := !hasActiveEvidence && !hasHardCap && rtPen == 0 && tpsPen == 0 && ttftPen == 0 &&
		cfg.EffectiveMissingActiveDataPolicy() == telemetry.MissingPolicyHoldPriority

	probeRecommended := false
	probeReason := ""
	if !hasActiveEvidence && accStatus != "error" && accStatus != "disabled" {
		if dims.Latency {
			probeRecommended = true
			probeReason = "missing_active_dimension_data"
			reasons = append(reasons, probeReason)
		}
	}

	// 13. Build updated AccountScoringState (preserving priority/hysteresis timestamps).
	nextState := prev
	nextState.AccountID = in.Account.ID
	nextState.EMAScore = round2(emaScore)
	nextState.HasEMA = true
	nextState.LastRawScore = round2(rawScore)
	evalAt := nowUTC
	nextState.LastEvaluatedAt = &evalAt
	if n1 > 0 || (in.Account.LastUsedAt != nil && nowUTC.Sub(in.Account.LastUsedAt.UTC()) <= time.Hour) {
		activeAt := nowUTC
		nextState.LastSeenActiveAt = &activeAt
	}

	breakdown := ScoreBreakdown{
		ReliabilityScore:     round2(relScore),
		ReliabilityAvailable: relAvail,
		ReliabilityEnabled:   dims.Reliability,
		ReliabilityWeightEff: round4(wRelEff),
		TTFTScore:            round2(ttftScore),
		TTFTAvailable:        ttftAvail,
		TTFTEnabled:          dims.TTFT,
		TTFTWeightEff:        round4(wTTFTEff),
		ProbeLatencyScore:    round2(effProbeScore),
		ProbeAvailable:       dims.Latency && probeAvail && freshness > 0,
		ProbeWeightEff:       round4(wProbeEff),
		DurationScore:        round2(durScore),
		DurationAvailable:    durAvail,
		DurationWeightEff:    round4(wDurEff),
		LatencyEnabled:       dims.Latency,
		LatencyCombinedScore: round2(latCombined),
		StabilityScore:       round2(stabScore),
		StabilityAvailable:   stabAvail,
		StabilityEnabled:     dims.Stability,
		StabilityWeightEff:   round4(wStabEff),
		CacheRateScore:       round2(cacheScore),
		CacheRateAvailable:   cacheAvail,
		CacheRateEnabled:     dims.CacheRate,
		CacheRateWeightEff:   round4(wCacheEff),
		CacheHitRatePct:      cacheHitRatePctPtr,
		TPSEnabled:           tpsEnabled,
		TPSAvailable:         tpsAvail,
		TPSValue:             tpsValPtr,
		TPSP50:               tpsP50Ptr,
		TPSAvg:               tpsAvgPtr,
		TPSSampleCount:       tpsSamples,
		TPSSource:            tpsSource,
		TPSConfidence:        round4(tpsConf),
		TPSPenalty:           round2(tpsPen),
		TTFTPenalty:          round2(ttftPen),
		TTFTPenaltyAvgMs:     ttftPenAvgMs,
		HasActiveEvidence:    hasActiveEvidence,
		ActiveDimensions:     activeDims,
		DisabledDimensions:   disabledDims,
		LatencyFreshness:     round4(freshness),
		EffectiveSamples:     round2(effSamples),
		Confidence:           round4(conf),
		ObservedScore:        round2(observedScore),
		BayesScore:           round2(bayesScore),
		RuntimePenalty:       round2(rtPen),
		HardCap:              hardCapPtr,
		SeverityPenaltyRate:  round4(rSev),
		JitterRatio:          jitterRatioPtr,
		RawScore:             round2(rawScore),
		EMAScore:             round2(emaScore),
		EMAAlphaUsed:         round4(alphaUsed),
	}

	out := AccountEvalOutput{
		AccountID:          in.Account.ID,
		DynamicScore:       round2(emaScore),
		RawScore:           round2(rawScore),
		EMAScore:           round2(emaScore),
		IsFatal:            isFatal,
		IsBalanceExhausted: isBalanceExhausted,
		ProbeAllFailed:     probeAllFailed,
		HasActiveEvidence:  hasActiveEvidence,
		SkipPriorityAdjust: skipPriorityAdjust,
		ScoreDropFromPrev:  round2(scoreDropFromPrev),
		ConfidenceLabel:    confLabel,
		LatencyMsLatest:    latestLatMs,
		LatencyMsAgeSec:    latestAgeSecPtr,
		LatencySource:      latencySource,
		ProbeRecommended:   probeRecommended,
		ProbeReason:        probeReason,
		Breakdown:          breakdown,
		Reasons:            reasons,
	}
	return out, nextState
}

// engEvaluateTTFTPenalty resolves the effective TTFT Avg (short-first to prevent 1h/6h
// fast history from diluting a live 5m/15m slowdown, while falling back to medium/long
// when the 15m window is sparse/empty) and computes the mandatory >10s penalize-only deduction.
func engEvaluateTTFTPenalty(
	windows [3]WindowTelemetry,
	burstSamples int64,
	burstAvgMs *int,
	ttftDimEnabled bool,
	penCfg telemetry.ScoringTTFTPenaltyCfg,
) (effAvgMs *int, effSamples float64, penalty float64, reasons []string) {
	if !ttftDimEnabled || !penCfg.EffectiveEnabled() {
		return nil, 0, 0, nil
	}
	warnMs := penCfg.EffectiveWarnMs()
	maxPen := penCfg.EffectiveMaxPenalty()
	minSamp := int64(penCfg.EffectiveMinSamples())
	if maxPen <= 0 || warnMs <= 0 {
		return nil, 0, 0, nil
	}

	var candAvg int
	var candN int64
	hasBurst := burstSamples >= minSamp && burstAvgMs != nil && *burstAvgMs > 0
	hasShort := windows[0].TTFTSampleCount >= minSamp && windows[0].TTFTAvgMs != nil && *windows[0].TTFTAvgMs > 0

	switch {
	case hasShort && hasBurst:
		sAvg := *windows[0].TTFTAvgMs
		bAvg := *burstAvgMs
		sPen := telemetry.ComputeTTFTPenalty(float64(sAvg), float64(warnMs), maxPen, float64(windows[0].TTFTSampleCount))
		bPen := telemetry.ComputeTTFTPenalty(float64(bAvg), float64(warnMs), maxPen, float64(burstSamples))
		if bPen > sPen || (bPen == sPen && bAvg > sAvg) {
			candAvg = bAvg
			candN = burstSamples
			penalty = bPen
		} else {
			candAvg = sAvg
			candN = windows[0].TTFTSampleCount
			penalty = sPen
		}
	case hasShort:
		candAvg = *windows[0].TTFTAvgMs
		candN = windows[0].TTFTSampleCount
		penalty = telemetry.ComputeTTFTPenalty(float64(candAvg), float64(warnMs), maxPen, float64(candN))
	case hasBurst:
		candAvg = *burstAvgMs
		candN = burstSamples
		penalty = telemetry.ComputeTTFTPenalty(float64(candAvg), float64(warnMs), maxPen, float64(candN))
	case windows[1].TTFTSampleCount >= minSamp && windows[1].TTFTAvgMs != nil && *windows[1].TTFTAvgMs > 0:
		candAvg = *windows[1].TTFTAvgMs
		candN = windows[1].TTFTSampleCount
		penalty = telemetry.ComputeTTFTPenalty(float64(candAvg), float64(warnMs), maxPen, float64(candN))
	case windows[2].TTFTSampleCount >= minSamp && windows[2].TTFTAvgMs != nil && *windows[2].TTFTAvgMs > 0:
		candAvg = *windows[2].TTFTAvgMs
		candN = windows[2].TTFTSampleCount
		penalty = telemetry.ComputeTTFTPenalty(float64(candAvg), float64(warnMs), maxPen, float64(candN))
	default:
		return nil, 0, 0, nil
	}

	v := candAvg
	effAvgMs = &v
	effSamples = float64(candN)
	if penalty > 0 {
		reasons = append(reasons, "high_ttft_avg_penalty")
		if penalty >= 15.0 {
			reasons = append(reasons, "severe_high_ttft_avg")
		}
	}
	return effAvgMs, effSamples, penalty, reasons
}

// engPhiLatency implements the unified continuous latency scoring kernel Phi(x; g, w) in [0, 100].
func engPhiLatency(x, good, warn float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) || x <= 0 {
		return 100.0
	}
	if good <= 0 {
		good = 1000.0
	}
	if warn <= good {
		warn = good * 2.5
	}
	switch {
	case x <= good:
		return clampFloat(100.0-15.0*(x/good), 0, 100)
	case x <= warn:
		return clampFloat(85.0-40.0*((x-good)/(warn-good)), 0, 100)
	default:
		denom := math.Max(warn-good, 1000.0)
		return clampFloat(45.0*math.Exp(-1.0*(x-warn)/denom), 0, 100)
	}
}

// engReliabilityScore maps weighted severity error rate rSev (e.g. 0.02 = 2%) to [0, 100].
func engReliabilityScore(rSev, rGood, rWarn float64) float64 {
	if math.IsNaN(rSev) || math.IsInf(rSev, 0) || rSev <= 0 {
		return 100.0
	}
	if rGood < 0 {
		rGood = 0
	}
	if rWarn <= rGood {
		rWarn = math.Max(rGood+0.05, 0.10)
	}
	switch {
	case rGood > 0 && rSev <= rGood:
		return clampFloat(100.0-12.0*(rSev/rGood), 0, 100)
	case rSev <= rWarn:
		return clampFloat(88.0-43.0*((rSev-rGood)/math.Max(rWarn-rGood, 1e-6)), 0, 100)
	default:
		denom := math.Max(rWarn, 0.05)
		return clampFloat(45.0*math.Exp(-1.2*((rSev-rWarn)/denom)), 0, 100)
	}
}

// engStabilityScore maps tail jitter ratio J = P95 / max(P50, floor) to [0, 100].
func engStabilityScore(j float64) float64 {
	if math.IsNaN(j) || math.IsInf(j, 0) || j <= 1.5 {
		return 100.0
	}
	switch {
	case j <= 3.0:
		return clampFloat(100.0-20.0*((j-1.5)/1.5), 0, 100)
	case j <= 6.0:
		return clampFloat(80.0-40.0*((j-3.0)/3.0), 0, 100)
	default:
		return clampFloat(40.0*math.Exp(-0.35*(j-6.0)), 0, 100)
	}
}

// engCacheRateScore maps prompt cache hit rate percentage (0..100) to [0, 100]
// using the Anchored Log-Cost Kernel:
//
//	u(r) = -ln(1 - 0.9*r) / ln(10), normalized log-cost-saving coordinate in [0, 1]
//	Anchored at S_good = 88.0 (r = goodPct/100) and S_warn = 60.0 (r = warnPct/100):
//	  - r >= rGood:        88 + 12 * (u(r) - u(rGood)) / (1 - u(rGood))
//	  - rWarn <= r < rGood: 60 + 28 * (u(r) - u(rWarn)) / (u(rGood) - u(rWarn))
//	  - r < rWarn:         60 * (u(r) / u(rWarn))^1.35
func engCacheRateScore(ratePct, goodPct, warnPct float64) float64 {
	if math.IsNaN(ratePct) || math.IsInf(ratePct, 0) {
		return 0.0
	}
	ratePct = clampFloat(ratePct, 0, 100)
	logCostU := func(pct float64) float64 {
		r := clampFloat(pct, 0, 100) / 100.0
		return -math.Log(1.0-0.9*r) / math.Ln10
	}
	u := logCostU(ratePct)
	if ratePct >= goodPct {
		if goodPct >= 100 {
			return 100.0
		}
		uGood := logCostU(goodPct)
		denom := 1.0 - uGood
		if denom <= 1e-12 {
			return 100.0
		}
		return clampFloat(88.0+12.0*((u-uGood)/denom), 0, 100)
	}
	if ratePct >= warnPct {
		if goodPct <= warnPct {
			return 88.0
		}
		uGood := logCostU(goodPct)
		uWarn := logCostU(warnPct)
		denom := uGood - uWarn
		if denom <= 1e-12 {
			return 88.0
		}
		return clampFloat(60.0+28.0*((u-uWarn)/denom), 0, 100)
	}
	if warnPct <= 0 {
		return 60.0
	}
	uWarn := logCostU(warnPct)
	if uWarn <= 1e-12 {
		return 60.0
	}
	return clampFloat(60.0*math.Pow(u/uWarn, 1.35), 0, 100)
}

// engApplyExemptPolicyWindow folds ExemptErrorCount back into ErrorCount / ErrorOtherCount
// when non-upstream exemption is disabled (idempotent: clears ExemptErrorCount after folding).
func engApplyExemptPolicyWindow(w WindowTelemetry, exemptEnabled bool) WindowTelemetry {
	if !exemptEnabled && w.ExemptErrorCount > 0 {
		w.ErrorCount += w.ExemptErrorCount
		w.ClientVisibleErrorCount += w.ExemptErrorCount
		w.ErrorOtherCount += w.ExemptErrorCount
		w.ExemptErrorCount = 0
	}
	return w
}

// engWindowSeverityRate calculates MECE severity-weighted error rate for a single rolling window.
func engWindowSeverityRate(w WindowTelemetry, rel telemetry.ScoringReliabilityCfg, includeRecovered bool) float64 {
	w = engApplyExemptPolicyWindow(w, rel.EffectiveExemptNonUpstream())
	total := w.TotalRequests()
	if total <= 0 || w.ErrorCount <= 0 {
		return 0.0
	}
	wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactorCfg := rel.EffectiveWeights()

	recFactor := 0.0
	if includeRecovered {
		recFactor = clampFloat(recFactorCfg, 0, 1)
	}

	bucketTotalSum := w.ErrorAuthCount + w.ErrorTimeoutCount + w.Error5xxCount + w.Error429Count + w.ErrorOther4xxCount + w.ErrorOtherCount
	bucketRecSum := w.ErrorAuthRecovered + w.ErrorTimeoutRecovered + w.Error5xxRecovered + w.Error429Recovered + w.ErrorOther4xxRecovered + w.ErrorOtherRecovered

	weightedBucket := func(cnt, rec int64, weight float64) float64 {
		if cnt <= 0 {
			return 0
		}
		if rec > cnt {
			rec = cnt
		}
		if rec < 0 {
			rec = 0
		}
		vis := cnt - rec
		return weight * (float64(vis) + float64(rec)*recFactor)
	}

	var sevNumerator float64
	if bucketRecSum > 0 || w.RecoveredFailoverCount == 0 {
		sevNumerator = weightedBucket(w.ErrorAuthCount, w.ErrorAuthRecovered, wAuth) +
			weightedBucket(w.ErrorTimeoutCount, w.ErrorTimeoutRecovered, wTimeout) +
			weightedBucket(w.Error5xxCount, w.Error5xxRecovered, w5xx) +
			weightedBucket(w.Error429Count, w.Error429Recovered, w429) +
			weightedBucket(w.ErrorOther4xxCount, w.ErrorOther4xxRecovered, w4xx) +
			weightedBucket(w.ErrorOtherCount, w.ErrorOtherRecovered, wOther)
		if rem := w.ErrorCount - bucketTotalSum; rem > 0 {
			sevNumerator += float64(rem) * wOther
		}
	} else {
		// Fallback when caller provides only aggregate RecoveredFailoverCount without per-bucket split.
		rawSev := float64(w.ErrorAuthCount)*wAuth +
			float64(w.ErrorTimeoutCount)*wTimeout +
			float64(w.Error5xxCount)*w5xx +
			float64(w.Error429Count)*w429 +
			float64(w.ErrorOther4xxCount)*w4xx +
			float64(w.ErrorOtherCount)*wOther
		if rem := w.ErrorCount - bucketTotalSum; rem > 0 {
			rawSev += float64(rem) * wOther
		}
		rec := clampInt64(w.RecoveredFailoverCount, 0, w.ErrorCount)
		vis := w.ErrorCount - rec
		if w.ClientVisibleErrorCount > 0 && w.ClientVisibleErrorCount+rec == w.ErrorCount {
			vis = w.ClientVisibleErrorCount
		}
		aggFactor := (float64(vis) + float64(rec)*recFactor) / float64(w.ErrorCount)
		sevNumerator = rawSev * aggFactor
	}

	return sevNumerator / float64(total)
}

func engResolveLatestLatency(sig LatencySignal) (latMs *int64, status string, errMsg string, testedAt *time.Time, source string) {
	latMs = sig.LatestLatencyMs
	status = sig.LatestStatus
	errMsg = sig.LatestErrorMessage
	testedAt = sig.LatestTestedAt
	source = sig.Source

	// If RecentSamples contains an even fresher timestamp (e.g., merged manual sample), prefer it.
	for i := range sig.RecentSamples {
		s := sig.RecentSamples[i]
		if s.CreatedAt.IsZero() {
			continue
		}
		if testedAt == nil || s.CreatedAt.After(*testedAt) {
			t := s.CreatedAt.UTC()
			testedAt = &t
			status = s.Status
			errMsg = s.ErrorMessage
			if s.LatencyMs > 0 {
				v := s.LatencyMs
				latMs = &v
			} else {
				latMs = nil
			}
		}
	}
	return latMs, status, errMsg, testedAt, source
}

// engWeightedProbeLatencyMs computes a freshness-weighted average latency across up to 3 most recent
// successful samples within maxAgeH, falling back cleanly to latestMs.
func engWeightedProbeLatencyMs(samples []ScheduledTestSample, latestMs int64, now time.Time, halfLifeH, maxAgeH float64) float64 {
	if len(samples) == 0 {
		return float64(latestMs)
	}
	// Collect up to 3 freshest successful samples within maxAgeH.
	type entry struct {
		ms  float64
		at  time.Time
		w   float64
	}
	top := make([]entry, 0, 3)
	for _, s := range samples {
		st := strings.ToLower(strings.TrimSpace(s.Status))
		if (st != "" && st != "success") || s.LatencyMs <= 0 || s.CreatedAt.IsZero() {
			continue
		}
		ageH := now.Sub(s.CreatedAt.UTC()).Hours()
		if ageH < 0 {
			ageH = 0
		}
		if ageH > maxAgeH {
			continue
		}
		w := math.Exp(-ageH * math.Ln2 / halfLifeH)
		e := entry{ms: float64(s.LatencyMs), at: s.CreatedAt.UTC(), w: w}
		// Keep top 3 by CreatedAt descending.
		inserted := false
		for i := range top {
			if e.at.After(top[i].at) {
				top = append(top, entry{})
				copy(top[i+1:], top[i:])
				top[i] = e
				inserted = true
				break
			}
		}
		if !inserted && len(top) < 3 {
			top = append(top, e)
		}
		if len(top) > 3 {
			top = top[:3]
		}
	}
	if len(top) == 0 {
		return float64(latestMs)
	}
	var num, den float64
	for _, e := range top {
		num += e.w * e.ms
		den += e.w
	}
	if den <= 0 {
		return float64(latestMs)
	}
	return num / den
}

func engIsAuthProbeFailure(status, errMsg string) bool {
	haystack := strings.ToLower(status + " " + errMsg)
	for _, kw := range []string{
		"401", "403", "unauthorized", "forbidden",
		"invalid_api_key", "invalid api key", "authentication",
		"permission_error", "permission denied", "account_auth",
		"token expired", "oauth", "revoked", "credential",
	} {
		if strings.Contains(haystack, kw) {
			return true
		}
	}
	return false
}

// engConsecutiveRecentProbeFailures counts consecutive non-success probe samples from newest
// backwards within failRecentH, and reports whether a passing sample immediately preceded them.
func engConsecutiveRecentProbeFailures(samples []ScheduledTestSample, now time.Time, failRecentH float64) (consecFails int, hasPrecedingPass bool) {
	if len(samples) == 0 {
		return 1, false
	}
	// Copy and sort newest-first defensively (caller usually passes newest-first).
	ordered := make([]ScheduledTestSample, 0, len(samples))
	for _, s := range samples {
		if s.CreatedAt.IsZero() {
			continue
		}
		ordered = append(ordered, s)
	}
	if len(ordered) == 0 {
		return 1, false
	}
	for i := 1; i < len(ordered); i++ {
		for j := i; j > 0 && ordered[j].CreatedAt.After(ordered[j-1].CreatedAt); j-- {
			ordered[j], ordered[j-1] = ordered[j-1], ordered[j]
		}
	}
	passWindowH := math.Max(failRecentH*2.0, 2.0)
	for _, s := range ordered {
		ageH := now.Sub(s.CreatedAt.UTC()).Hours()
		if ageH < 0 {
			ageH = 0
		}
		st := strings.ToLower(strings.TrimSpace(s.Status))
		isPass := st == "success" || (st == "" && s.LatencyMs > 0)
		if isPass {
			if ageH <= passWindowH {
				hasPrecedingPass = true
			}
			break
		}
		if ageH <= failRecentH {
			consecFails++
		} else {
			break
		}
	}
	if consecFails == 0 {
		consecFails = 1
	}
	return consecFails, hasPrecedingPass
}

func engSampleAwareWeights(nom [3]float64, counts [3]int64, dampK float64) ([3]float64, bool) {
	var eff [3]float64
	sum := 0.0
	for i := 0; i < 3; i++ {
		if counts[i] <= 0 || nom[i] <= 0 {
			continue
		}
		n := float64(counts[i])
		eff[i] = nom[i] * (n / (n + dampK))
		sum += eff[i]
	}
	if sum <= 0 {
		return [3]float64{}, false
	}
	return [3]float64{eff[0] / sum, eff[1] / sum, eff[2] / sum}, true
}

func engWeightedSum(w [3]float64, v [3]float64) float64 {
	return w[0]*v[0] + w[1]*v[1] + w[2]*v[2]
}

// engEffectiveProbeSamples computes time-decayed effective probe sample count m_eff
// across up to 3 freshest successful samples within maxAgeH. Falls back to freshness
// when RecentSamples has no eligible successful samples and latestTestedAt is set.
func engEffectiveProbeSamples(
	samples []ScheduledTestSample,
	latestTestedAt *time.Time,
	freshness float64,
	now time.Time,
	halfLifeH, maxAgeH float64,
) float64 {
	type entry struct {
		at time.Time
		w  float64
	}
	top := make([]entry, 0, 3)
	for _, s := range samples {
		st := strings.ToLower(strings.TrimSpace(s.Status))
		if (st != "" && st != "success") || s.LatencyMs <= 0 || s.CreatedAt.IsZero() {
			continue
		}
		ageH := now.Sub(s.CreatedAt.UTC()).Hours()
		if ageH < 0 {
			ageH = 0
		}
		if ageH > maxAgeH {
			continue
		}
		w := math.Exp(-ageH * math.Ln2 / halfLifeH)
		if w <= 0 {
			continue
		}
		e := entry{at: s.CreatedAt.UTC(), w: w}
		inserted := false
		for i := range top {
			if e.at.After(top[i].at) {
				top = append(top, entry{})
				copy(top[i+1:], top[i:])
				top[i] = e
				inserted = true
				break
			}
		}
		if !inserted && len(top) < 3 {
			top = append(top, e)
		}
		if len(top) > 3 {
			top = top[:3]
		}
	}
	if len(top) == 0 {
		if latestTestedAt != nil && freshness > 0 {
			return freshness
		}
		return 0
	}
	mEff := 0.0
	for _, e := range top {
		mEff += e.w
	}
	return mEff
}

// engResolveDimensionWeights resolves effective dimension toggles and normalized weights
// with 3-tier runtime defense (L1 normal, L2 enabled-weights-zero fallback, L3 all-disabled fallback).
func engResolveDimensionWeights(cfg telemetry.ScoringConfig) (
	dims telemetry.ResolvedDimensions,
	wRel, wTTFT, wLat, wStab, wCache float64,
	activeDims, disabledDims []string,
	fallbackReasons []string,
) {
	dims = cfg.EffectiveDimensions()
	defW := telemetry.DefaultScoringConfig().Weights

	if !dims.Reliability && !dims.TTFT && !dims.Latency && !dims.Stability && !dims.CacheRate {
		// L3: All 5 dimensions disabled (defensive fallback against hand-tampered JSON).
		dims = telemetry.ResolvedDimensions{
			Reliability: true,
			TTFT:        true,
			Latency:     true,
			Stability:   true,
			CacheRate:   false,
		}
		dSum := defW.Reliability + defW.TTFT + defW.Latency + defW.Stability
		if dSum > 0 {
			wRel = defW.Reliability / dSum
			wTTFT = defW.TTFT / dSum
			wLat = defW.Latency / dSum
			wStab = defW.Stability / dSum
			wCache = 0
		} else {
			wRel, wTTFT, wLat, wStab, wCache = 0.45, 0.25, 0.15, 0.15, 0
		}
		fallbackReasons = append(fallbackReasons, "fallback_all_dimensions_disabled")
	} else {
		safePos := func(v float64) float64 {
			if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				return 0
			}
			return v
		}
		var rawRel, rawTTFT, rawLat, rawStab, rawCache float64
		if dims.Reliability {
			rawRel = safePos(cfg.Weights.Reliability)
		}
		if dims.TTFT {
			rawTTFT = safePos(cfg.Weights.TTFT)
		}
		if dims.Latency {
			rawLat = safePos(cfg.Weights.Latency)
		}
		if dims.Stability {
			rawStab = safePos(cfg.Weights.Stability)
		}
		if dims.CacheRate {
			rawCache = safePos(cfg.Weights.CacheRate)
		}
		sum := rawRel + rawTTFT + rawLat + rawStab + rawCache
		if sum > 0 {
			// L1: Normal path - normalize enabled dimensions only, disabled dimensions forced to 0.
			wRel = rawRel / sum
			wTTFT = rawTTFT / sum
			wLat = rawLat / sum
			wStab = rawStab / sum
			wCache = rawCache / sum
		} else {
			// L2: Enabled weights sum to 0 - fallback proportionally to default weights among enabled dimensions.
			var dRel, dTTFT, dLat, dStab, dCache float64
			if dims.Reliability {
				dRel = defW.Reliability
			}
			if dims.TTFT {
				dTTFT = defW.TTFT
			}
			if dims.Latency {
				dLat = defW.Latency
			}
			if dims.Stability {
				dStab = defW.Stability
			}
			if dims.CacheRate {
				dCache = defW.CacheRate
				if dCache <= 0 {
					dCache = 0.15
				}
			}
			dSum := dRel + dTTFT + dLat + dStab + dCache
			if dSum > 0 {
				wRel = dRel / dSum
				wTTFT = dTTFT / dSum
				wLat = dLat / dSum
				wStab = dStab / dSum
				wCache = dCache / dSum
			}
			fallbackReasons = append(fallbackReasons, "fallback_enabled_weights_zero")
		}
	}

	activeDims = make([]string, 0, 5)
	disabledDims = make([]string, 0, 5)
	if dims.Reliability {
		activeDims = append(activeDims, telemetry.DimReliability)
	} else {
		disabledDims = append(disabledDims, telemetry.DimReliability)
	}
	if dims.TTFT {
		activeDims = append(activeDims, telemetry.DimTTFT)
	} else {
		disabledDims = append(disabledDims, telemetry.DimTTFT)
	}
	if dims.Latency {
		activeDims = append(activeDims, telemetry.DimLatency)
	} else {
		disabledDims = append(disabledDims, telemetry.DimLatency)
	}
	if dims.Stability {
		activeDims = append(activeDims, telemetry.DimStability)
	} else {
		disabledDims = append(disabledDims, telemetry.DimStability)
	}
	if dims.CacheRate {
		activeDims = append(activeDims, telemetry.DimCacheRate)
	} else {
		disabledDims = append(disabledDims, telemetry.DimCacheRate)
	}
	return dims, wRel, wTTFT, wLat, wStab, wCache, activeDims, disabledDims, fallbackReasons
}

func engResolveWindowWeights(w telemetry.ScoringWindowsCfg) (float64, float64, float64, float64) {
	sum := w.ShortWeight + w.MediumWeight + w.LongWeight
	dampK := w.WindowDampK
	if dampK < 0 {
		dampK = 0
	}
	if sum <= 0 {
		return 0.50, 0.30, 0.20, 2.0
	}
	return w.ShortWeight / sum, w.MediumWeight / sum, w.LongWeight / sum, dampK
}

func engResolveRangeInt(good, warn, defGood, defWarn int) (int, int) {
	if good <= 0 {
		good = defGood
	}
	if warn <= good {
		if defWarn > good {
			warn = defWarn
		} else {
			warn = good * 2
		}
	}
	return good, warn
}

func engResolveErrThresholds(goodPct, warnPct float64) (float64, float64) {
	if goodPct <= 0 && warnPct <= 0 {
		return engDefaultErrGoodPct, engDefaultErrWarnPct
	}
	if goodPct < 0 {
		goodPct = 0
	}
	if warnPct <= goodPct {
		warnPct = math.Max(goodPct+5.0, engDefaultErrWarnPct)
	}
	return goodPct, warnPct
}
