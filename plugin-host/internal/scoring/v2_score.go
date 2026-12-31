package scoring

import (
	"math"
	"sort"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// ModelPeerRef holds pool-wide peer reference medians for a single model.
type ModelPeerRef struct {
	PoolTTFTSamples    int64
	Model              string
	AccountCount       int
	RefTTFTP50Ms       float64
	RefTTFTP95Ms       float64
	CacheAccountCount  int
	RefCacheHitRatePct float64
	RefCacheP75Pct     float64
}

// ModelPeerBaselines maps model -> ModelPeerRef and accountID -> per-model stats.
type ModelPeerBaselines struct {
	ByModel   map[string]ModelPeerRef
	ByAccount map[int64][]AccountModelStatsRow
}

// ComputeModelPeerBaselines computes pool-wide per-model TTFT & Cache peer medians in O(N log N).
// Models served by fewer than 2 distinct accounts with sufficient samples are excluded from peer
// reference so single-account models cleanly fall back to absolute thresholds.
func ComputeModelPeerBaselines(rows []AccountModelStatsRow, options ...telemetry.AntiNoiseV2Config) ModelPeerBaselines {
	smooth := len(options) == 0 || options[0].EffectiveCacheSmoothDampingEnabled()
	res := ModelPeerBaselines{
		ByModel:   make(map[string]ModelPeerRef),
		ByAccount: make(map[int64][]AccountModelStatsRow),
	}
	if len(rows) == 0 {
		return res
	}

	type modelAccum struct {
		samples    int64
		p50s       []float64
		p95s       []float64
		cacheRates []float64
	}
	byModel := make(map[string]*modelAccum)

	for _, r := range rows {
		m := strings.TrimSpace(r.Model)
		if m == "" {
			m = "unknown"
		}
		r.Model = m
		res.ByAccount[r.AccountID] = append(res.ByAccount[r.AccountID], r)

		acc := byModel[m]
		if acc == nil {
			acc = &modelAccum{}
			byModel[m] = acc
		}
		if r.TTFTSampleCount >= 3 {
			acc.samples += r.TTFTSampleCount
			if r.TTFTP95Ms != nil && *r.TTFTP95Ms > 0 {
				acc.p95s = append(acc.p95s, float64(*r.TTFTP95Ms))
			}
			if r.TTFTP50Ms != nil && *r.TTFTP50Ms > 0 {
				acc.p50s = append(acc.p50s, float64(*r.TTFTP50Ms))
			}
		}
		if r.CacheEligibleRequests >= 5 && r.CacheEligibleInputTokens >= 8192 {
			pct, _, _ := r.damped(smooth)
			acc.cacheRates = append(acc.cacheRates, pct)
		}
	}

	for m, acc := range byModel {
		ref := ModelPeerRef{PoolTTFTSamples: acc.samples,
			Model:             m,
			AccountCount:      len(acc.p95s),
			CacheAccountCount: len(acc.cacheRates),
		}
		if len(acc.p95s) >= 2 && acc.samples >= 5 {
			ref.RefTTFTP95Ms = v2MedianFloat64(acc.p95s)
		}
		if len(acc.p50s) >= 2 {
			ref.RefTTFTP50Ms = v2MedianFloat64(acc.p50s)
		}
		if len(acc.cacheRates) >= 2 {
			ref.RefCacheHitRatePct = v2MedianFloat64(acc.cacheRates)
			ref.RefCacheP75Pct = v2PercentileFloat64(acc.cacheRates, 0.75)
		}
		if ref.RefTTFTP95Ms > 0 || ref.CacheAccountCount >= 2 {
			res.ByModel[m] = ref
		}
	}
	return res
}

// ComputeAccountModelTTFTRatio computes the request-weighted ratio of an account's per-model
// TTFT P95 against pool peer medians. Returns (ratio, true) when >= 1 model has peer coverage.
func ComputeAccountModelTTFTRatio(accountRows []AccountModelStatsRow, baselines ModelPeerBaselines, mins ...int) (float64, bool) {
	minSamples := 3
	if len(mins) > 0 {
		minSamples = mins[0]
	}
	if len(accountRows) == 0 || len(baselines.ByModel) == 0 {
		return 0, false
	}
	var weightedSum, weightTotal float64
	for _, r := range accountRows {
		if r.TTFTSampleCount < int64(minSamples) || r.TTFTP95Ms == nil || *r.TTFTP95Ms <= 0 {
			continue
		}
		ref, ok := baselines.ByModel[r.Model]
		if !ok || ref.RefTTFTP95Ms <= 0 || ref.AccountCount < 2 {
			continue
		}
		denom := math.Max(ref.RefTTFTP95Ms, 1000.0)
		ratio := float64(*r.TTFTP95Ms) / denom
		w := float64(r.TTFTSampleCount)
		weightedSum += ratio * w
		weightTotal += w
	}
	if weightTotal <= 0 {
		return 0, false
	}
	return weightedSum / weightTotal, true
}

// ComputeAccountModelPeerCacheBaseline returns the request-weighted expected pool median cache hit rate
// for the models served by an account, and whether peers actually exhibit caching on those models.
func ComputeAccountModelPeerCacheBaseline(accountRows []AccountModelStatsRow, baselines ModelPeerBaselines) (float64, bool) {
	med, _, ok := ComputeAccountModelPeerCacheBaselines(accountRows, baselines)
	return med, ok
}

// ComputeAccountModelPeerCacheBaselines returns both request-weighted peer median and peer P75
// cache hit rates across the models served by an account. Median detects truly non-caching models
// (<25%), while P75 benchmarks caching models against top-quartile peers so mediocre medians never
// flatten 90%+ cache leaders.
func ComputeAccountModelPeerCacheBaselines(accountRows []AccountModelStatsRow, baselines ModelPeerBaselines, options ...telemetry.AntiNoiseV2Config) (medianRef float64, p75Ref float64, ok bool) {
	if len(accountRows) == 0 || len(baselines.ByModel) == 0 {
		return 0, 0, false
	}
	var medSum, p75Sum, weightTotal float64
	for _, r := range accountRows {
		if r.CacheEligibleRequests <= 0 || r.CacheEligibleInputTokens <= 0 {
			continue
		}
		ref, found := baselines.ByModel[r.Model]
		if !found || ref.CacheAccountCount < 2 {
			continue
		}
		w := float64(r.CacheEligibleRequests)
		if len(options) == 0 || options[0].EffectiveCacheTokenWeightedBaselineEnabled() {
			_, _, w = r.damped(len(options) == 0 || options[0].EffectiveCacheSmoothDampingEnabled())
			if w <= 0 {
				w = float64(r.CacheEligibleInputTokens)
			}
		}
		medSum += ref.RefCacheHitRatePct * w
		p75 := ref.RefCacheP75Pct
		if p75 <= 0 {
			p75 = ref.RefCacheHitRatePct
		}
		p75Sum += p75 * w
		weightTotal += w
	}
	if weightTotal <= 0 {
		return 0, 0, false
	}
	return medSum / weightTotal, p75Sum / weightTotal, true
}

// V2EvalInput extends AccountEvalInput with optional model peer baseline, group probe latency
// peer baseline, and 5m burst context for Engine v2.
type V2EvalInput struct {
	Base                   AccountEvalInput
	AccountModelStats      []AccountModelStatsRow
	ModelPeerBaselines     ModelPeerBaselines
	GroupProbeMedianMs     *float64
	BurstSuccesses         int64
	BurstTTFTSampleCount   int64
	BurstTTFTAvgMs         *int
	BurstHardErrors        int64
	BurstVisibleHardErrors int64
}

// ComputeV2ProbeLatencyValue extracts the smoothed effective latency_ms and freshness
// for a passing scheduled/manual probe within maxAgeH. Used identically by Pass 0 group
// peer baseline aggregation and EvaluateAccountV2.
func ComputeV2ProbeLatencyValue(sig LatencySignal, now time.Time, halfLifeH, maxAgeH float64) (latVal float64, freshness float64, resolvedSrc string, ok bool) {
	if halfLifeH <= 0 {
		halfLifeH = 6.0
	}
	if maxAgeH < halfLifeH {
		maxAgeH = 48.0
	}
	latestLatMs, latestStatus, _, latestTestedAt, src := engResolveLatestLatency(sig)
	if latestTestedAt == nil {
		return 0, 0, src, false
	}
	nowUTC := now.UTC()
	ageDur := nowUTC.Sub(latestTestedAt.UTC())
	if ageDur < 0 {
		ageDur = 0
	}
	ageHours := ageDur.Hours()
	if ageHours > maxAgeH {
		return 0, 0, src, false
	}
	freshness = clampFloat(math.Exp(-ageHours*math.Ln2/halfLifeH), 0, 1)
	if freshness <= 0 {
		return 0, 0, src, false
	}
	statusNorm := strings.ToLower(strings.TrimSpace(latestStatus))
	isProbeSuccess := statusNorm == "success" || (statusNorm == "" && latestLatMs != nil && *latestLatMs > 0)
	if !isProbeSuccess || latestLatMs == nil || *latestLatMs <= 0 {
		return 0, freshness, src, false
	}
	latVal = engWeightedProbeLatencyMs(sig.RecentSamples, *latestLatMs, nowUTC, halfLifeH, maxAgeH)
	if src != LatencySourceManualSample && sig.P50LatencyMs != nil && *sig.P50LatencyMs > 0 {
		latVal = 0.65*latVal + 0.35*float64(*sig.P50LatencyMs)
	}
	return latVal, freshness, src, true
}

// V2EvalOutput pairs AccountEvalOutput with Stage 2 orthogonal health assessment.
type V2EvalOutput struct {
	cacheFallbackUnsafe bool
	// RecentCacheLoss prevents warm history from undoing a recent cache veto via T1 fallback.
	RecentCacheLoss bool
	Eval            AccountEvalOutput
	Health          V2HealthAssessment
}

type v2AdaptivePool struct {
	effTotal      float64
	effSuccess    float64
	effRawErrors  float64
	effSevErrors  float64
	winWeights    [3]float64
	staleDecay    float64
	hasAnyTraffic bool
}

// v2BuildAdaptivePool implements Recent-First Adaptive Sample Pooling (target budget N_target=50)
// across non-overlapping incremental buckets [0..15m], (15m..1h], (1h..6h].
//
// Why this eliminates BOTH v1 pathologies with one clean law:
//   - Low recent traffic (e.g. 15m=3+1err, 6h=234+4err): recent buckets don't fill budget 50,
//     so 1h..6h stabilizes the denominator -> 1 recovered 502 cannot crash a 99.8% channel!
//   - Abundant recent recovery (e.g. 15m=21+0err, 1h=91+2err, 6h=209+28err): 15m+1h already fill
//     budget 50, so stale 1h..6h errors drop to 0.08 surplus weight -> prompt recovery!
func v2BuildAdaptivePool(
	windows [3]WindowTelemetry,
	relCfg telemetry.ScoringReliabilityCfg,
	includeRecovered bool,
	medMinutes int,
	now time.Time,
) v2AdaptivePool {
	const targetBudget = 50.0

	// Non-overlapping incremental counts (defensive clamp against non-monotonic test fixtures).
	sSucc := windows[0].SuccessCount
	mSucc := maxInt64(0, windows[1].SuccessCount-windows[0].SuccessCount)
	lSucc := maxInt64(0, windows[2].SuccessCount-maxInt64(windows[0].SuccessCount, windows[1].SuccessCount))

	sErr := windows[0].ErrorCount
	mErr := maxInt64(0, windows[1].ErrorCount-windows[0].ErrorCount)
	lErr := maxInt64(0, windows[2].ErrorCount-maxInt64(windows[0].ErrorCount, windows[1].ErrorCount))

	sSev := v2WindowSeverityNumerator(windows[0], relCfg, includeRecovered)
	mSevTotal := v2WindowSeverityNumerator(windows[1], relCfg, includeRecovered)
	lSevTotal := v2WindowSeverityNumerator(windows[2], relCfg, includeRecovered)
	mSev := math.Max(0, mSevTotal-sSev)
	lSev := math.Max(0, lSevTotal-math.Max(sSev, mSevTotal))

	n1 := float64(sSucc + sErr)
	n2 := float64(mSucc + mErr)
	n3 := float64(lSucc + lErr)

	// Stale long-window error decay (90m half-life) when short & medium windows are completely empty.
	staleDecay := 1.0
	if n1 == 0 && n2 == 0 && n3 > 0 && windows[2].LastErrorAt != nil && lSev > 0 {
		medMin := float64(medMinutes)
		if medMin <= 0 {
			medMin = 60.0
		}
		errAgeMin := now.UTC().Sub(windows[2].LastErrorAt.UTC()).Minutes()
		if errAgeMin > medMin {
			staleDecay = math.Exp(-(errAgeMin - medMin) * math.Ln2 / 90.0)
			lSev *= staleDecay
			lErr = int64(math.Round(float64(lErr) * staleDecay))
		}
	}

	// Recent-first budget allocation.
	w1 := 1.0
	c1 := n1 * w1

	w2 := 0.0
	if n2 > 0 {
		gap2 := math.Max(0, targetBudget-c1)
		fill2 := math.Min(n2, gap2)
		surplus2 := math.Max(0, n2-fill2)
		w2 = (fill2*0.70 + surplus2*0.25) / n2
	}
	c2 := n2 * w2

	w3 := 0.0
	if n3 > 0 {
		gap3 := math.Max(0, targetBudget-c1-c2)
		fill3 := math.Min(n3, gap3)
		surplus3 := math.Max(0, n3-fill3)
		w3 = (fill3*0.40 + surplus3*0.08) / n3
	}
	c3 := n3 * w3

	effTotal := c1 + c2 + c3
	effSucc := float64(sSucc)*w1 + float64(mSucc)*w2 + float64(lSucc)*w3
	effRawErr := float64(sErr)*w1 + float64(mErr)*w2 + float64(lErr)*w3
	effSevErr := sSev*w1 + mSev*w2 + lSev*w3

	var normW [3]float64
	if effTotal > 0 {
		normW = [3]float64{c1 / effTotal, c2 / effTotal, c3 / effTotal}
	}

	return v2AdaptivePool{
		effTotal:      effTotal,
		effSuccess:    effSucc,
		effRawErrors:  effRawErr,
		effSevErrors:  effSevErr,
		winWeights:    normW,
		staleDecay:    staleDecay,
		hasAnyTraffic: (n1 + n2 + n3) > 0,
	}
}

func v2WindowSeverityNumerator(w WindowTelemetry, rel telemetry.ScoringReliabilityCfg, includeRecovered bool) float64 {
	w = engApplyExemptPolicyWindow(w, rel.EffectiveExemptNonUpstream())
	if w.ErrorCount <= 0 {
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

	if bucketRecSum > 0 || w.RecoveredFailoverCount == 0 {
		sev := weightedBucket(w.ErrorAuthCount, w.ErrorAuthRecovered, wAuth) +
			weightedBucket(w.ErrorTimeoutCount, w.ErrorTimeoutRecovered, wTimeout) +
			weightedBucket(w.Error5xxCount, w.Error5xxRecovered, w5xx) +
			weightedBucket(w.Error429Count, w.Error429Recovered, w429) +
			weightedBucket(w.ErrorOther4xxCount, w.ErrorOther4xxRecovered, w4xx) +
			weightedBucket(w.ErrorOtherCount, w.ErrorOtherRecovered, wOther)
		if rem := w.ErrorCount - bucketTotalSum; rem > 0 {
			sev += float64(rem) * wOther
		}
		return sev
	}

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
	return rawSev * aggFactor
}

// EvaluateAccountV2 computes one account's Engine v2 score, breakdown, orthogonal health state,
// and updated EMA state. Pure Go with zero I/O.
func EvaluateAccountV2(
	in V2EvalInput,
	prev AccountScoringState,
	cfg telemetry.ScoringConfig,
	now time.Time,
) (V2EvalOutput, AccountScoringState) {
	nowUTC := now.UTC()
	base := in.Base
	v2Cfg := cfg.EffectiveV2()
	reasons := make([]string, 0, 8)

	// 1. Resolve thresholds, active dimensions & parameters.
	ttftGood, ttftWarn := engResolveRangeInt(base.Thresholds.TTFTP95GoodMs, base.Thresholds.TTFTP95WarnMs, engDefaultTTFTGoodMs, engDefaultTTFTWarnMs)
	errGoodPct, errWarnPct := engResolveErrThresholds(base.Thresholds.ErrorRateGoodPct, base.Thresholds.ErrorRateWarnPct)
	latGood, latWarn := engResolveRangeInt(cfg.Latency.GoodMs, cfg.Latency.WarnMs, 3000, 15000)
	durGood, durWarn := engResolveRangeInt(cfg.Latency.DurationGoodMs, cfg.Latency.DurationWarnMs, 20000, 60000)

	dims, wRel0, wTTFT0, wLat0, wStab0, wCache0, activeDims, disabledDims, dimFallbackReasons := engResolveDimensionWeights(cfg)
	reasons = append(reasons, dimFallbackReasons...)
	allowDurFb := cfg.EffectiveAllowDurationFallback()
	winW1, winW2, winW3, dampK := engResolveWindowWeights(cfg.Windows)
	nomWinW := [3]float64{winW1, winW2, winW3}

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
	anti := cfg.EffectiveAntiNoiseV2()
	resetGapMin := anti.EMAResetGapMinutes
	if resetGapMin <= 0 {
		resetGapMin = 30
	}

	// 2. Apply exemption policy and build Recent-First Adaptive Sample Pool.
	exemptEnabled := cfg.Reliability.EffectiveExemptNonUpstream()
	windows := [3]WindowTelemetry{
		engApplyExemptPolicyWindow(base.Short, exemptEnabled),
		engApplyExemptPolicyWindow(base.Medium, exemptEnabled),
		engApplyExemptPolicyWindow(base.Long, exemptEnabled),
	}

	pool := v2BuildAdaptivePool(windows, cfg.Reliability, base.IncludeRecoveredFailover, cfg.Windows.MediumMinutes, nowUTC)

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

	// 3. Sub-score 1: Reliability via Adaptive Pool + High-Resolution V2 Head Knee.
	// Uses a sharper 0..3% severity-weighted head knee (~0..2% raw 5xx) and K=6 smoothing inside
	// Engine v2 so 0%-error channels cleanly outscore 2%-5% channels without altering table badges.
	relAvail := base.OpsMonitoringEnabled && pool.hasAnyTraffic && pool.effTotal > 0
	rSev := 0.0
	relScore := priorScore
	if relAvail {
		const relSmoothK = 6.0
		if pool.effSevErrors > 0 {
			rSev = pool.effSevErrors / (pool.effTotal + relSmoothK)
		}
		v2ErrGood := math.Min(errGoodPct/100.0, 0.03)
		v2ErrWarn := math.Min(errWarnPct/100.0, 0.12)
		if v2ErrWarn <= v2ErrGood {
			v2ErrWarn = math.Max(v2ErrGood+0.05, 0.08)
		}
		relScore = engReliabilityScore(rSev, v2ErrGood, v2ErrWarn)
	} else if !base.OpsMonitoringEnabled && dims.Reliability {
		reasons = append(reasons, "ops_monitoring_disabled")
	}

	// 4. Sub-score 2: Model-Normalized TTFT using Adaptive Sample Pooling (consistent with Reliability!).
	// Prevents 3..9 low-peak requests with one reasoning outlier from hijacking >50% weight over 200+ 6h samples.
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
	hatWP95, hasTTFTP95 := v2AdaptiveWindowWeights(ttftP95Counts, 50.0)
	hatWP50, hasTTFTP50 := v2AdaptiveWindowWeights(ttftP50Counts, 50.0)
	ttftP95Blend := engWeightedSum(hatWP95, ttftP95Vals)
	ttftP50Blend := engWeightedSum(hatWP50, ttftP50Vals)

	ttftAvail := hasTTFTP95 || hasTTFTP50
	ttftScore := priorScore
	var absTTFTScore float64
	switch {
	case hasTTFTP95 && hasTTFTP50:
		sP50 := engPhiLatency(ttftP50Blend, 0.55*float64(ttftGood), 0.55*float64(ttftWarn))
		sP95 := engPhiLatency(ttftP95Blend, float64(ttftGood), float64(ttftWarn))
		absTTFTScore = 0.35*sP50 + 0.65*sP95
	case hasTTFTP95:
		absTTFTScore = engPhiLatency(ttftP95Blend, float64(ttftGood), float64(ttftWarn))
	case hasTTFTP50:
		absTTFTScore = engPhiLatency(ttftP50Blend, 0.55*float64(ttftGood), 0.55*float64(ttftWarn))
	}

	// 4b. Absolute High-TTFT Avg Mandatory Deduction (>10s default):
	// Short-first evaluation prevents 1h/6h fast history from masking live slowdowns, and prevents
	// peer-relative model ratios from inflating slow (>10s) channels into 90+ scores.
	ttftPenAvgMs, _, ttftPen, ttftPenReasons := engEvaluateTTFTPenalty(
		windows, in.BurstTTFTSampleCount, in.BurstTTFTAvgMs, dims.TTFT, cfg.TTFTPenalty,
	)
	reasons = append(reasons, ttftPenReasons...)

	var modelTTFTRatioPtr *float64
	if ttftAvail {
		if ratio, ok := ComputeAccountModelTTFTRatio(in.AccountModelStats, in.ModelPeerBaselines, anti.RelativeTTFTMinSamples); ok {
			r2 := round2(ratio)
			modelTTFTRatioPtr = &r2
			relTTFTScore := v2ModelRatioTTFTScore(ratio)
			ttftScore = clampFloat(0.70*relTTFTScore+0.30*absTTFTScore, 0, 100)
			if ttftPen > 0 && ttftScore > absTTFTScore {
				// Absolute guardrail: once TTFT Avg breaches >10s, slow peers must NOT inflate TTFT score.
				ttftScore = absTTFTScore
			}
		} else {
			ttftScore = absTTFTScore
		}
	}

	// 5. Duration fallback (for non-streaming or latency dimension fallback).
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
	hatWDur50, hasDurP50 := v2AdaptiveWindowWeights(durP50Counts, 50.0)
	hatWDur95, hasDurP95 := v2AdaptiveWindowWeights(durP95Counts, 50.0)
	durP50Blend := engWeightedSum(hatWDur50, durP50Vals)
	durP95Blend := engWeightedSum(hatWDur95, durP95Vals)

	durAvail := hasDurP50 || hasDurP95
	durScore := priorScore
	if hasDurP50 {
		durScore = engPhiLatency(durP50Blend, float64(durGood), float64(durWarn))
	} else if hasDurP95 {
		durScore = engPhiLatency(durP95Blend, float64(durGood)*1.5, float64(durWarn)*1.5)
	}

	// 6. Sub-score 4: Tail stability / jitter ratio.
	stabAvail := false
	stabUsedDur := false
	stabScore := priorScore
	var jitterRatioPtr *float64
	n3Nest := maxInt64(maxInt64(windows[0].TotalRequests(), windows[1].TotalRequests()), windows[2].TotalRequests())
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

	// 7. Sub-score 3: Scheduled/manual LatencyMS (Primary First-Class Signal — NEVER discarded by online traffic!).
	latestLatMs, latestStatus, latestErrMsg, latestTestedAt, resolvedSrc := engResolveLatestLatency(base.Latency)
	var latestAgeSecPtr *int64
	var groupProbeRatioPtr *float64
	freshness := 0.0
	probeAvail := false
	probeSuccess := false
	probeScore := priorScore
	probeFailedRecent := false
	probeAuthFailedRecent := false

	// Honor configured Latency.GoodMs / Latency.WarnMs directly (default 5s / 18s) so fast
	// scheduled_test channels (2-5s) cleanly separate from slow channels (20-100s+), while
	// blending with optional group-peer median so naturally slower model groups (e.g. DeepSeek)
	// still identify their fastest leader without inflating >WarnMs channels.
	probeGood, probeWarn := latGood, latWarn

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
				freshness = clampFloat(math.Exp(-ageHours*math.Ln2/halfLifeH), 0, 1)
			}
			if freshness > 0 {
				statusNorm := strings.ToLower(strings.TrimSpace(latestStatus))
				isProbeSuccess := statusNorm == "success" || (statusNorm == "" && latestLatMs != nil && *latestLatMs > 0)
				if isProbeSuccess && latestLatMs != nil && *latestLatMs > 0 {
					latVal := engWeightedProbeLatencyMs(base.Latency.RecentSamples, *latestLatMs, nowUTC, halfLifeH, maxAgeH)
					if resolvedSrc != LatencySourceManualSample && base.Latency.P50LatencyMs != nil && *base.Latency.P50LatencyMs > 0 {
						latVal = 0.65*latVal + 0.35*float64(*base.Latency.P50LatencyMs)
					}
					absProbeScore := engPhiLatency(latVal, float64(probeGood), float64(probeWarn))
					if in.GroupProbeMedianMs != nil && *in.GroupProbeMedianMs > 0 {
						denom := math.Max(*in.GroupProbeMedianMs, float64(probeGood))
						ratio := latVal / denom
						r2 := round2(ratio)
						groupProbeRatioPtr = &r2
						relProbeScore := v2ModelRatioTTFTScore(ratio)
						blended := clampFloat(0.65*absProbeScore+0.35*relProbeScore, 0, 100)
						// Absolute guardrails: slow (>=WarnMs) channels cannot be inflated by slower peers;
						// fast (<=GoodMs) channels are never dragged down by slightly faster peers.
						if latVal >= float64(probeWarn) && blended > absProbeScore {
							blended = absProbeScore
						} else if latVal <= float64(probeGood) && blended < absProbeScore {
							blended = absProbeScore
						}
						probeScore = blended
					} else {
						probeScore = absProbeScore
					}
					probeAvail = true
					probeSuccess = true
				} else if statusNorm != "" && statusNorm != "success" {
					probeScore = 0.0
					probeAvail = true
					if ageHours <= failRecentH {
						postSucc := base.Latency.OnlineSuccessPostTest
						shortWinHours := float64(cfg.Windows.ShortMinutes) / 60.0
						if shortWinHours <= 0 {
							shortWinHours = 0.25
						}
						if postSucc == 0 && ageHours >= shortWinHours && base.Short.SuccessCount > 0 {
							postSucc = base.Short.SuccessCount
						}
						if postSucc < int64(onlineRecSucc) {
							if engIsAuthProbeFailure(latestStatus, latestErrMsg) && !telemetry.IsBalanceInsufficientMessage(latestErrMsg) {
								probeFailedRecent = true
								probeAuthFailedRecent = true
							} else {
								consecFails, hasPrecedingPass := engConsecutiveRecentProbeFailures(base.Latency.RecentSamples, nowUTC, failRecentH)
								if consecFails >= 2 || !hasPrecedingPass {
									probeFailedRecent = true
								} else {
									reasons = append(reasons, "probe_single_failure_observed")
								}
							}
						} else {
							// Online recovery (>= onlineRecSucc) overrides the failed probe completely so
							// stale failed probeScore=0 does not drag down a recovered healthy channel.
							probeAvail = false
							probeScore = priorScore
							reasons = append(reasons, "probe_failure_overridden_by_online_recovery")
						}
					}
				}
			}
		}
	}

	// 7b. Sub-score 5: Model-Aware Prompt Cache Hit Rate (protects non-caching models like gemini-neon/deepseek).
	var cacheCounts [3]int64
	var cacheRateVals [3]float64
	for i := 0; i < 3; i++ {
		if windows[i].CacheEligibleRequests > 0 && windows[i].CacheEligibleInputTokens > 0 {
			cacheCounts[i] = windows[i].CacheEligibleRequests
			w := windows[i]
			rate, discount, _ := v2DampedCacheRate(w.CacheEligibleRequests, w.CacheEligibleInputTokens, w.CacheReadTokens, w.LargeCold.Requests, w.LargeCold.Input, w.LargeCold.Read, anti.EffectiveCacheSmoothDampingEnabled())
			cacheRateVals[i] = rate
			if discount > 0 && rate-100*float64(w.CacheReadTokens)/float64(w.CacheEligibleInputTokens) >= 1 && !sliceContainsString(reasons, GuardTagCacheColdStartDamped) {
				reasons = append(reasons, GuardTagCacheColdStartDamped)
			}
		}
	}
	hatWCache, hasAnyCacheWindow := v2AdaptiveWindowWeights(cacheCounts, 50.0)
	// Nested windows: bound short-window dominance only for cache. A sustained
	// short-window failure must still be visible even against warm history.
	if hatWCache[0] > .2 && (cacheCounts[1] > 0 || cacheCounts[2] > 0) {
		extra := hatWCache[0] - .2
		hatWCache[0] = .2
		switch {
		case cacheCounts[1] == 0:
			hatWCache[2] += extra
		case cacheCounts[2] == 0:
			hatWCache[1] += extra
		default:
			hatWCache[1] += .65 * extra
			hatWCache[2] += .35 * extra
		}
	}
	// Fade back to the recent rate for a widespread loss, without a rate cliff.
	if cacheCounts[0] > 0 {
		loss := clampFloat((40-cacheRateVals[0])/20, 0, 1) * clampFloat(float64(cacheCounts[0])/float64(max(cacheMinReqs, 8)), 0, 1)
		hatWCache[1] *= 1 - loss
		hatWCache[2] *= 1 - loss
		hatWCache[0] = 1 - hatWCache[1] - hatWCache[2]
	}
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
	cacheModelSupportsCaching := true
	effCacheGood, effCacheWarn := cacheGood, cacheWarn
	if peerCacheMed, peerCacheP75, ok := ComputeAccountModelPeerCacheBaselines(in.AccountModelStats, in.ModelPeerBaselines, anti); ok {
		if peerCacheMed < 25.0 {
			// Models whose peers exhibit <25% caching (e.g. non-caching / flash / deepseek) are exempted.
			cacheModelSupportsCaching = false
			reasons = append(reasons, GuardTagCacheModelExempted)
		} else {
			// Benchmark against top-quartile peers (P75, floor 75%) rather than mediocre median so
			// 90%+ cache leaders preserve a clear score separation over 65% peers.
			p75Bench := peerCacheP75
			if p75Bench <= 0 {
				p75Bench = peerCacheMed
			}
			effCacheGood, effCacheWarn = v2CacheThresholds(cacheGood, cacheWarn, p75Bench)
		}
	}
	cacheAvail := cacheModelSupportsCaching && hasAnyCacheWindow && longEligReqs >= int64(cacheMinReqs) && longEligInput >= cacheMinInput
	cacheScore := priorScore
	if cacheAvail && cacheHitRatePctPtr != nil {
		cacheScore = engCacheRateScore(*cacheHitRatePctPtr, effCacheGood, effCacheWarn)
	}

	// 7c. Multi-window Output Throughput (TPS, Tokens/s) penalize-only deduction (<25 TPS deducts, >=30 healthy).
	tpsValPtr, tpsP50Ptr, tpsAvgPtr, tpsSamples, tpsSource, _, tpsConf, tpsAvail, tpsPen, tpsReasons := v2EvaluateTPS(
		windows, nomWinW, dampK, tpsEnabled, tpsWarn, tpsMaxPenalty, tpsMinSamples,
	)
	reasons = append(reasons, tpsReasons...)

	// 8. Dynamic Weight Redistribution across enabled dimensions (LatencyMS-First!).
	// Passing fresh scheduled/manual latency_ms ALWAYS participates at full configured priority
	// regardless of online request volume. Non-auth synthetic probe failures do not drag down
	// demonstrably healthy high-traffic online workhorses. When latency_ms is absent/stale,
	// its weight redistributes seamlessly to online TTFT + Reliability + Duration fallback.
	pureProbeMode := dims.Latency && !dims.Reliability && !dims.TTFT && !dims.Stability && !dims.CacheRate && !allowDurFb
	onlineHealthyProtectsProbeFail := !pureProbeMode &&
		!probeAuthFailedRecent &&
		pool.effTotal >= 8.0 &&
		rSev < 0.20 &&
		in.BurstVisibleHardErrors == 0
	probeActive := dims.Latency && probeAvail && freshness > 0 && (probeSuccess || !onlineHealthyProtectsProbeFail)

	wProbeRaw := 0.0
	if probeActive {
		// Quadratic freshness weighting retains ~98% of full LatencyMS weight on fresh 4-10m
		// scheduled tests while preventing 6h-12h stale probes from masking live online outages.
		wProbeRaw = wLat0 * freshness * freshness
	}
	unusedLatW := 0.0
	if dims.Latency {
		unusedLatW = math.Max(0, wLat0-wProbeRaw)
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

	// Compute dimension-aligned online sample count early so sparse initial traffic smoothly ramps
	// in alongside a fresh probe (eliminating any score cliff at nOnline = 0 -> 1).
	nOnline := 0.0
	if dims.Reliability || wDurRaw > 0 {
		nOnline = pool.effTotal
	} else {
		if dims.TTFT || dims.Stability {
			nOnline = nEffTTFT
			if dims.Stability && stabUsedDur && nOnline == 0 {
				nOnline = pool.effTotal
			}
		}
		if dims.CacheRate && cacheAvail && nEffCache > nOnline {
			nOnline = nEffCache
		}
	}
	if windows[0].TotalRequests() == 0 && windows[1].TotalRequests() == 0 && pool.staleDecay < 1.0 && nOnline > 0 {
		nOnline *= 0.35 + 0.65*pool.staleDecay
	}
	if wProbeRaw > 0 && (wRelRaw+wTTFTRaw+wDurRaw+wStabRaw+wCacheRaw) > 0 {
		const onlineRampK = 1.5
		onlineMaturity := clampFloat(nOnline/(nOnline+onlineRampK), 0, 1)
		wRelRaw *= onlineMaturity
		wTTFTRaw *= onlineMaturity
		wDurRaw *= onlineMaturity
		wStabRaw *= onlineMaturity
		wCacheRaw *= onlineMaturity
	}

	wSum := wRelRaw + wTTFTRaw + wDurRaw + wProbeRaw + wStabRaw + wCacheRaw
	hasActiveEvidence := wSum > 0

	effProbeScore := probeScore

	var wRelEff, wTTFTEff, wDurEff, wProbeEff, wStabEff, wCacheEff float64
	var arithScore, imbalance float64
	observedScore := priorScore
	if hasActiveEvidence {
		wRelEff = wRelRaw / wSum
		wTTFTEff = wTTFTRaw / wSum
		wDurEff = wDurRaw / wSum
		wProbeEff = wProbeRaw / wSum
		wStabEff = wStabRaw / wSum
		wCacheEff = wCacheRaw / wSum
		arithScore = wRelEff*relScore + wTTFTEff*ttftScore + wDurEff*durScore + wProbeEff*effProbeScore + wStabEff*stabScore + wCacheEff*cacheScore
		// Non-compensatory arithmetic-geometric blend (75% AM + 25% weighted GM across active dims):
		// strictly monotonic in every dimension with zero cliffs, while Jensen's inequality (GM <= AM)
		// rewards balanced four-pillar all-rounders and dampens single-dimension lopsided channels.
		activeDimCount := 0
		logGeoSum := 0.0
		addGeo := func(w, s float64) {
			if w > 0 {
				activeDimCount++
				logGeoSum += w * math.Log(math.Max(clampFloat(s, 0, 100), 1.0))
			}
		}
		addGeo(wRelEff, relScore)
		addGeo(wTTFTEff, ttftScore)
		addGeo(wDurEff, durScore)
		addGeo(wProbeEff, effProbeScore)
		addGeo(wStabEff, stabScore)
		addGeo(wCacheEff, cacheScore)
		if activeDimCount >= 2 && arithScore > 0 {
			geoScore := math.Exp(logGeoSum)
			observedScore = clampFloat(0.75*arithScore+0.25*geoScore, 0, 100)
		} else {
			observedScore = clampFloat(arithScore, 0, 100)
		}
	} else {
		reasons = append(reasons, "enabled_dimensions_no_data")
	}

	latencySource := LatencySourceNone
	if probeActive {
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

	latCombined := priorScore
	switch {
	case wProbeEff+wDurEff > 0:
		latCombined = (wProbeEff*effProbeScore + wDurEff*durScore) / (wProbeEff + wDurEff)
	case probeActive:
		latCombined = effProbeScore
	case dims.Latency && allowDurFb && durAvail:
		latCombined = durScore
	case dims.TTFT && ttftAvail:
		latCombined = ttftScore
	}

	// 9. Dimension-aligned Empirical-Bayes confidence smoothing (zero probe dilution!).
	var effSamples, conf, probeConf, mEff float64
	if probeActive {
		mEff = engEffectiveProbeSamples(base.Latency.RecentSamples, latestTestedAt, freshness, nowUTC, halfLifeH, maxAgeH)
		if mEff <= 0 && freshness > 0 {
			mEff = freshness
		}
		kProbe := cfg.Latency.ProbeBayesK
		if math.IsNaN(kProbe) || math.IsInf(kProbe, 0) || kProbe <= 0 {
			kProbe = 0.25
		}
		if mEff+kProbe > 0 {
			probeConf = clampFloat(freshness*(mEff/(mEff+kProbe)), 0, 1)
		}
	}
	onlineConf := 0.0
	if nOnline > 0 && nOnline+bayesK > 0 {
		onlineConf = clampFloat(nOnline/(nOnline+bayesK), 0, 1)
	}

	if !hasActiveEvidence {
		effSamples = 0
		conf = 0
	} else if pureProbeMode || (probeActive && nOnline <= 0) {
		effSamples = mEff
		conf = probeConf
	} else if probeActive && nOnline > 0 {
		effSamples = nOnline + mEff
		// Independent evidence fusion guarantees smooth monotonic confidence across nOnline = 0 -> 1 -> N.
		conf = 1.0 - (1.0-probeConf)*(1.0-onlineConf)
	} else {
		effSamples = nOnline
		conf = onlineConf
	}
	conf = clampFloat(conf, 0, 1)
	bayesScore := clampFloat(conf*observedScore+(1.0-conf)*priorScore, 0, 100)

	// 10. Stage 2 Orthogonal Health State Machine (Physical Safety Guardrails ALWAYS active!).
	health := AssessV2Health(V2HealthInput{
		Account:                        base.Account,
		OpsMonitoringEnabled:           base.OpsMonitoringEnabled,
		ReliabilityEnabled:             dims.Reliability,
		TTFTEnabled:                    dims.TTFT,
		LatencyEnabled:                 dims.Latency,
		AuthImmediateUnhealthy:         base.AuthImmediateUnhealthy,
		Short:                          windows[0],
		Medium:                         windows[1],
		Long:                           windows[2],
		BurstSuccesses:                 in.BurstSuccesses,
		BurstTTFTSampleCount:           in.BurstTTFTSampleCount,
		BurstTTFTAvgMs:                 in.BurstTTFTAvgMs,
		BurstHardErrors:                in.BurstHardErrors,
		BurstVisibleHardErrors:         in.BurstVisibleHardErrors,
		TTFTCircuitBreakEnabled:        v2Cfg.EffectiveTTFTCircuitBreakEnabled(),
		TTFTCircuitBreakAvgMs:          v2Cfg.TTFTCircuitBreakAvgMs,
		TTFTCircuitBreakMinSamples:     v2Cfg.TTFTCircuitBreakMinSamples,
		TTFTCircuitBreakMinSlowCount:   v2Cfg.TTFTCircuitBreakMinSlowCount,
		TTFTCircuitBreakMinSpanSeconds: v2Cfg.TTFTCircuitBreakMinSpanSeconds,
		Latency:                        base.Latency,
		EffectiveOnlineSamples:         pool.effTotal,
		EffectiveRawErrors:             pool.effRawErrors,
		EffectiveSeverityRate:          rSev,
		ProbeAvail:                     probeAvail,
		ProbeSuccess:                   probeSuccess,
		ProbeFailedRecent:              probeFailedRecent,
		ProbeAuthFailedRecent:          probeAuthFailedRecent,
		LatencyFreshness:               freshness,
		TPSEnabled:                     tpsEnabled,
		TPSAvail:                       tpsAvail,
		TPSValue:                       tpsValPtr,
		TPSPenalty:                     tpsPen,
		TTFTPenalty:                    ttftPen,
		HasActiveEvidence:              hasActiveEvidence,
		PureProbeMode:                  pureProbeMode,
		PreCapScore:                    bayesScore,
		FailCapAuth:                    failCapAuth,
		FailCapNonAuth:                 failCapNonAuth,
		FailRecentHours:                failRecentH,
		OnlineRecoverySucc:             onlineRecSucc,
		MinProvenSamples:               v2Cfg.MinProvenSamples,
	}, nowUTC)
	reasons = append(reasons, health.Reasons...)

	rawScore := clampFloat(bayesScore-health.RuntimePenalty-tpsPen-ttftPen, 0, 100)
	var hardCapPtr *float64
	if health.HasHardCap {
		hc := round2(health.HardCap)
		hardCapPtr = &hc
		if rawScore > health.HardCap {
			rawScore = health.HardCap
		}
	}

	// 11. Asymmetric EMA temporal smoothing (alpha=1.0 on fatal or profile change).
	emaScore := rawScore
	alphaUsed := 1.0
	scoreDropFromPrev := 0.0
	hasContinuousPrev := prev.HasEMA && prev.LastEvaluatedAt != nil &&
		nowUTC.Sub(prev.LastEvaluatedAt.UTC()) <= time.Duration(resetGapMin)*time.Minute &&
		nowUTC.Sub(prev.LastEvaluatedAt.UTC()) >= 0

	if hasContinuousPrev {
		if health.IsFatal {
			alphaUsed = 1.0
		} else if rawScore < prev.EMAScore {
			alphaUsed = alphaDown
			if health.BurstFastDemote && alphaUsed < 0.80 {
				alphaUsed = 0.80
			}
		} else {
			alphaUsed = alphaUp
		}
		if gap := nowUTC.Sub(*prev.LastEvaluatedAt).Minutes(); gap > 30 && !health.IsFatal {
			alphaUsed = clampFloat(1-(1-alphaUsed)*math.Exp(-gap/90), alphaUsed, 1)
		}
		emaScore = clampFloat(alphaUsed*rawScore+(1.0-alphaUsed)*prev.EMAScore, 0, 100)
		scoreDropFromPrev = prev.EMAScore - emaScore
	} else if prev.HasEMA {
		scoreDropFromPrev = prev.EMAScore - rawScore
	}

	// Re-sync DEGRADED boundary against smoothed EMA score (avoids 1-tick raw dip overriding EMA).
	if health.State == HealthStateHealthy && hasActiveEvidence && emaScore < 60.0 {
		health.State = HealthStateDegraded
	}

	// 12. Confidence label, missing-data hold policy, and low-cost probe recommendation.
	confLabel := ConfidenceInsufficientData
	if hasActiveEvidence {
		if pureProbeMode || (probeActive && nOnline <= 0) {
			switch {
			case mEff >= 2.0 && conf >= 0.80:
				confLabel = ConfidenceHigh
			case conf >= 0.50:
				confLabel = ConfidenceMedium
			case effSamples > 0:
				confLabel = ConfidenceLow
			}
		} else {
			opsReady := base.OpsMonitoringEnabled || !dims.Reliability
			switch {
			case (effSamples >= 30 && opsReady) || (probeActive && mEff >= 2.0 && probeConf >= 0.80):
				confLabel = ConfidenceHigh
			case (effSamples >= 10 && opsReady) || (probeActive && probeConf >= 0.50):
				confLabel = ConfidenceMedium
			case effSamples > 0:
				confLabel = ConfidenceLow
			}
		}
	}

	skipPriorityAdjust := !hasActiveEvidence && !health.HasHardCap && health.RuntimePenalty == 0 && tpsPen == 0 && ttftPen == 0 &&
		health.State != HealthStateDead && health.State != HealthStateQuarantined &&
		cfg.EffectiveMissingActiveDataPolicy() == telemetry.MissingPolicyHoldPriority

	probeRecommended := false
	probeReason := ""
	accStatus := strings.ToLower(strings.TrimSpace(base.Account.Status))
	if !hasActiveEvidence && accStatus != "error" && accStatus != "disabled" && dims.Latency {
		probeRecommended = true
		probeReason = "missing_active_dimension_data"
		reasons = append(reasons, probeReason)
	}

	nextState := prev
	nextState.AccountID = base.Account.ID
	nextState.EMAScore = round2(emaScore)
	nextState.HasEMA = true
	nextState.LastRawScore = round2(rawScore)
	nextState.HealthState = health.State
	evalAt := nowUTC
	nextState.LastEvaluatedAt = &evalAt
	if windows[0].TotalRequests() > 0 || (base.Account.LastUsedAt != nil && nowUTC.Sub(base.Account.LastUsedAt.UTC()) <= time.Hour) {
		activeAt := nowUTC
		nextState.LastSeenActiveAt = &activeAt
	}

	if hasActiveEvidence {
		imbalance = observedScore - arithScore
	}
	breakdown := ScoreBreakdown{ArithScore: round2(arithScore), ImbalanceDelta: round2(imbalance), PriorScore: round2(priorScore), PrevEMAScore: round2(prev.EMAScore),
		ReliabilityScore:     round2(relScore),
		ReliabilityAvailable: relAvail,
		ReliabilityEnabled:   dims.Reliability,
		ReliabilityWeightEff: round4(wRelEff),
		TTFTScore:            round2(ttftScore),
		TTFTAvailable:        ttftAvail,
		TTFTEnabled:          dims.TTFT,
		TTFTWeightEff:        round4(wTTFTEff),
		ProbeLatencyScore:    round2(effProbeScore),
		ProbeAvailable:       probeActive,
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
		RuntimePenalty:       round2(health.RuntimePenalty),
		HardCap:              hardCapPtr,
		SeverityPenaltyRate:  round4(rSev),
		JitterRatio:          jitterRatioPtr,
		ModelTTFTRatio:       modelTTFTRatioPtr,
		GroupProbeRatio:      groupProbeRatioPtr,
		HealthState:          health.State,
		RawScore:             round2(rawScore),
		EMAScore:             round2(emaScore),
		EMAAlphaUsed:         round4(alphaUsed),
	}

	evalOut := AccountEvalOutput{
		AccountID:          base.Account.ID,
		DynamicScore:       round2(emaScore),
		RawScore:           round2(rawScore),
		EMAScore:           round2(emaScore),
		IsFatal:            health.IsFatal,
		IsBalanceExhausted: health.IsBalanceExhausted,
		ProbeAllFailed:     health.ProbeAllFailed,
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

	return V2EvalOutput{
		RecentCacheLoss:     recentCacheLoss(windows[0]),
		cacheFallbackUnsafe: windows[0].LargeCold.Requests == 0 && cacheCounts[0] >= int64(max(cacheMinReqs, 8)) && cacheRateVals[0] < 40,
		Eval:                evalOut,
		Health:              health,
	}, nextState
}

// v2ModelRatioTTFTScore maps account_ttft_p95 / peer_median_ttft_p95 into [0, 100].
// v2ModelRatioTTFTScore maps account_ttft_p95 / model_peer_median_p95 onto [0, 100].
// Preserves continuous head differentiation down to 0.5x peer median:
// ratio <= 0.5 => 100, ratio == 0.8 => 94, ratio == 1.0 => 86, ratio == 1.5 => 68, ratio == 2.0 => 50, >2.0 decays smoothly.
func v2ModelRatioTTFTScore(ratio float64) float64 {
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio <= 0 {
		return 100.0
	}
	switch {
	case ratio <= 0.5:
		return 100.0
	case ratio <= 0.8:
		return clampFloat(100.0-6.0*((ratio-0.5)/0.3), 0, 100)
	case ratio <= 1.0:
		return clampFloat(94.0-8.0*((ratio-0.8)/0.2), 0, 100)
	case ratio <= 2.0:
		return clampFloat(86.0-36.0*(ratio-1.0), 0, 100)
	default:
		return clampFloat(50.0*math.Exp(-0.60*(ratio-2.0)), 0, 100)
	}
}

func v2EvaluateTPS(
	windows [3]WindowTelemetry,
	nomWinW [3]float64,
	dampK float64,
	tpsEnabled bool,
	tpsWarn, tpsMaxPenalty float64,
	tpsMinSamples int,
) (
	tpsValPtr, tpsP50Ptr, tpsAvgPtr *float64,
	tpsSamples int64,
	tpsSource string,
	tpsNEff, tpsConf float64,
	tpsAvail bool,
	tpsPen float64,
	reasons []string,
) {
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

	if hasDecodeAny {
		if hatW, ok := v2AdaptiveWindowWeights(decodeCounts, 50.0); ok {
			v := round2(clampFloat(engWeightedSum(hatW, decodeEffs), 0, telemetry.TPSMaxSanityCap))
			tpsValPtr = &v
			if wP50, okP50 := v2AdaptiveWindowWeights(decodeP50Cnt, 50.0); okP50 {
				p := round2(clampFloat(engWeightedSum(wP50, decodeP50s), 0, telemetry.TPSMaxSanityCap))
				tpsP50Ptr = &p
			}
			if wAvg, okAvg := v2AdaptiveWindowWeights(decodeAvgCnt, 50.0); okAvg {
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
		if hatW, ok := v2AdaptiveWindowWeights(e2eCounts, 50.0); ok {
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
	return
}

func v2MedianFloat64(vals []float64) float64 {
	return v2PercentileFloat64(vals, 0.50)
}

func v2PercentileFloat64(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	n := len(cp)
	if n == 1 || p <= 0 {
		return cp[0]
	}
	if p >= 1 {
		return cp[n-1]
	}
	idx := p * float64(n-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return cp[lo]
	}
	frac := idx - float64(lo)
	return cp[lo]*(1.0-frac) + cp[hi]*frac
}

// v2AdaptiveWindowWeights computes Recent-First Adaptive Sample Pool normalized weights across
// nested [short, medium, long] sample counts so sparse short windows cannot hijack quantile metrics
// while abundant recent traffic dominates promptly.
func v2AdaptiveWindowWeights(counts [3]int64, targetBudget float64) ([3]float64, bool) {
	if targetBudget <= 0 {
		targetBudget = 50.0
	}
	n1 := float64(maxInt64(0, counts[0]))
	n2 := float64(maxInt64(0, counts[1]-counts[0]))
	n3 := float64(maxInt64(0, counts[2]-maxInt64(counts[0], counts[1])))

	// Handle degenerate non-nested fixtures cleanly (e.g. caller filled medium only or long only).
	if counts[0] > 0 && counts[1] == 0 && counts[2] == 0 {
		return [3]float64{1, 0, 0}, true
	}
	if counts[0] == 0 && counts[1] > 0 && counts[2] == 0 {
		return [3]float64{0, 1, 0}, true
	}
	if counts[0] == 0 && counts[1] == 0 && counts[2] > 0 {
		return [3]float64{0, 0, 1}, true
	}

	c1 := n1
	c2 := 0.0
	if n2 > 0 {
		gap2 := math.Max(0, targetBudget-c1)
		fill2 := math.Min(n2, gap2)
		surplus2 := math.Max(0, n2-fill2)
		c2 = fill2*0.70 + surplus2*0.25
	}
	c3 := 0.0
	if n3 > 0 {
		gap3 := math.Max(0, targetBudget-c1-c2)
		fill3 := math.Min(n3, gap3)
		surplus3 := math.Max(0, n3-fill3)
		c3 = fill3*0.40 + surplus3*0.08
	}
	tot := c1 + c2 + c3
	if tot <= 0 {
		return [3]float64{}, false
	}
	return [3]float64{c1 / tot, c2 / tot, c3 / tot}, true
}

// Inputs have already been validated by EvaluateAccountV2. Scaling both
// endpoints keeps the configured ratio even as P75 crosses the old warning.
func v2CacheThresholds(good, warn, p75 float64) (float64, float64) {
	if !(good > 0 && good <= 100) {
		good = 90
	}
	if !(warn >= 0 && warn < good) {
		warn = good * .85
	}
	if !(p75 > 0 && p75 <= 100) {
		p75 = good
	}
	effective := math.Min(good, math.Max(75, p75))
	return effective, warn * (effective / good)
}

func v2CacheRate(w WindowTelemetry) float64 {
	rate, _, _ := v2DampedCacheRate(w.CacheEligibleRequests, w.CacheEligibleInputTokens, w.CacheReadTokens, w.LargeCold.Requests, w.LargeCold.Input, w.LargeCold.Read, true)
	return rate
}

func v2DampedCacheRate(n, input, read, coldN, coldInput, coldRead int64, smooth bool) (rate, discount, effInput float64) {
	if input <= 0 {
		return 0, 0, 0
	}
	if coldN > 0 && coldN < n && coldInput > 0 && coldInput < input && coldRead >= 0 && coldRead <= read && coldRead <= coldInput && read-coldRead <= input-coldInput {
		f := float64(coldN) / float64(n)
		switch {
		case !smooth:
			discount = .95 * clampFloat((.4-f)/.2, 0, 1)
		case f <= .2:
			discount = .95
		case f <= .65:
			discount = 1.15 - f
		default:
			discount = .5 * (1 - f) / .35
		}
	}
	effInput = float64(input) - discount*float64(coldInput)
	return clampFloat(100*(float64(read)-discount*float64(coldRead))/effInput, 0, 100), discount, effInput
}
func (r AccountModelStatsRow) damped(smooth bool) (float64, float64, float64) {
	return v2DampedCacheRate(r.CacheEligibleRequests, r.CacheEligibleInputTokens, r.CacheReadTokens, r.LargeColdStartRequests, r.LargeColdStartInputTokens, r.LargeColdStartReadTokens, smooth)
}
func recentCacheLoss(w WindowTelemetry) bool {
	n, input, read := w.CacheEligibleRequests-w.LargeCold.Requests, w.CacheEligibleInputTokens-w.LargeCold.Input, w.CacheReadTokens-w.LargeCold.Read
	return n >= 6 && input > 0 && read >= 0 && 100*float64(read)/float64(input) < 35
}
