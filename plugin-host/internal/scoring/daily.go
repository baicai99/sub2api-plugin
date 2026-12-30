package scoring

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

const (
	dailyReportSchemaVersion = 3
	dailyEvalRuleVersion     = 8

	dailyTPSBlockStrongTopup   = 25.0
	dailyTPSReduceObserve      = 18.0
	dailyTPSMinScoreSamples    = 5
	dailyTPSMinDecisionSamp    = 10
	dailyTTFTPenaltyWarnMs     = 10000
	dailyTTFTPenaltyMax        = 35.0
	dailyTTFTPenaltyMinSamples = 3

	periodNight     = "night_00_06"
	periodMorning   = "morning_06_12"
	periodAfternoon = "afternoon_12_18"
	periodEvening   = "evening_18_24"
)

type dailyPeriodDef struct {
	Key       string
	Label     string
	StartHour int // inclusive
	EndHour   int // exclusive
	IsPeak    bool
}

var dailyPeriods = []dailyPeriodDef{
	{Key: periodNight, Label: "凌晨 (00-06)", StartHour: 0, EndHour: 6, IsPeak: false},
	{Key: periodMorning, Label: "上午 (06-12)", StartHour: 6, EndHour: 12, IsPeak: false},
	{Key: periodAfternoon, Label: "下午高峰 (12-18)", StartHour: 12, EndHour: 18, IsPeak: true},
	{Key: periodEvening, Label: "晚间高峰 (18-24)", StartHour: 18, EndHour: 24, IsPeak: true},
}

type dailyErrorCounts struct {
	Total     int64
	Exempt    int64
	Recovered int64
	Visible   int64
	Auth      int64
	Timeout   int64
	Err5xx    int64
	Err429    int64
	Other4xx  int64
	Other     int64
}

func (e dailyErrorCounts) HardCount() int64 {
	return e.Auth + e.Timeout + e.Err5xx
}

func (e *dailyErrorCounts) add(other dailyErrorCounts) {
	e.Total += other.Total
	e.Exempt += other.Exempt
	e.Recovered += other.Recovered
	e.Visible += other.Visible
	e.Auth += other.Auth
	e.Timeout += other.Timeout
	e.Err5xx += other.Err5xx
	e.Err429 += other.Err429
	e.Other4xx += other.Other4xx
	e.Other += other.Other
}

func resolveReportTimezone(tzStr, defaultTZ string) string {
	tz := strings.TrimSpace(tzStr)
	if tz == "" {
		tz = strings.TrimSpace(defaultTZ)
	}
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	return tz
}

func newEmptyRechargeTierCounts() map[string]int {
	return map[string]int{
		RechargeTierStrongTopup:      0,
		RechargeTierMaintain:         0,
		RechargeTierReduceObserve:    0,
		RechargeTierStopTopup:        0,
		RechargeTierInsufficientData: 0,
		RechargeTierExcludedDisabled: 0,
	}
}

func reportSortGroup(rankOverall *int, tier string) int {
	if rankOverall != nil {
		return 0
	}
	if tier == RechargeTierExcludedDisabled {
		return 2
	}
	return 1
}

func reportSortLess(rankA, rankB *int, tierA, tierB string, reqsA, reqsB, idA, idB int64) bool {
	ga := reportSortGroup(rankA, tierA)
	gb := reportSortGroup(rankB, tierB)
	if ga != gb {
		return ga < gb
	}
	if ga == 0 {
		return *rankA < *rankB
	}
	if ga == 1 && reqsA != reqsB {
		return reqsA > reqsB
	}
	return idA < idB
}

func assignAccountRankings(
	n int,
	scoreAt func(i int) *float64,
	totalReqsAt func(i int) int64,
	accountIDAt func(i int) int64,
	platformAt func(i int) string,
	setOverall func(i, rank int),
	setPlatform func(i, rank int, pct float64),
) {
	eligibleIdx := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if scoreAt(i) != nil {
			eligibleIdx = append(eligibleIdx, i)
		}
	}
	if len(eligibleIdx) == 0 {
		return
	}

	sort.Slice(eligibleIdx, func(a, b int) bool {
		ia, ib := eligibleIdx[a], eligibleIdx[b]
		sa, sb := *scoreAt(ia), *scoreAt(ib)
		if math.Abs(sa-sb) > 1e-9 {
			return sa > sb
		}
		ra, rb := totalReqsAt(ia), totalReqsAt(ib)
		if ra != rb {
			return ra > rb
		}
		return accountIDAt(ia) < accountIDAt(ib)
	})

	byPlatform := make(map[string][]int)
	for rankPos, idx := range eligibleIdx {
		r := rankPos + 1
		setOverall(idx, r)
		plat := strings.ToLower(strings.TrimSpace(platformAt(idx)))
		byPlatform[plat] = append(byPlatform[plat], idx)
	}

	for _, idxs := range byPlatform {
		m := len(idxs)
		for pos, idx := range idxs {
			r := pos + 1
			pct := 100.0
			if m > 1 {
				pct = round2(float64(m-r) / float64(m-1) * 100.0)
			}
			setPlatform(idx, r, pct)
		}
	}
}

func computeReportTPSAndTTFTPenalties(
	tpsSamples int64,
	tpsEff *float64,
	tpsSrc string,
	ttftSamples int64,
	ttftAvg *int,
) (tpsPenalty, ttftPenalty float64) {
	if tpsSamples >= dailyTPSMinScoreSamples && tpsEff != nil && *tpsEff < dailyTPSBlockStrongTopup {
		tpsPenalty = telemetry.ComputeTPSPenalty(*tpsEff, dailyTPSBlockStrongTopup, 25.0, float64(tpsSamples), tpsSrc)
	}
	if ttftSamples >= dailyTTFTPenaltyMinSamples && ttftAvg != nil && *ttftAvg > dailyTTFTPenaltyWarnMs {
		ttftPenalty = telemetry.ComputeTTFTPenalty(float64(*ttftAvg), float64(dailyTTFTPenaltyWarnMs), dailyTTFTPenaltyMax, float64(ttftSamples))
	}
	return tpsPenalty, ttftPenalty
}

func computeReportTTFTScore(
	usage weightedLatencyAgg,
	thresholds telemetry.Thresholds,
	modelRatio float64,
	useModelRatio bool,
	ttftPenalty float64,
) (float64, bool) {
	sTTFTAbs, ok := dailyTTFTScore(usage, thresholds)
	if !ok {
		return 0, false
	}
	sTTFT := sTTFTAbs
	if useModelRatio {
		sTTFT = clampFloat(0.70*v2ModelRatioTTFTScore(modelRatio)+0.30*sTTFTAbs, 0, 100)
		if ttftPenalty > 0 && sTTFT > sTTFTAbs {
			sTTFT = sTTFTAbs
		}
	}
	return sTTFT, true
}

func formatTopErrorCategoriesNote(topCats []errorCatCount) string {
	if len(topCats) == 0 {
		return ""
	}
	parts := make([]string, 0, len(topCats))
	for _, tc := range topCats {
		parts = append(parts, fmt.Sprintf("%s(%d次)", tc.name, tc.count))
	}
	return "主要故障：" + strings.Join(parts, "、")
}

// ComputeDailyPolicyHash computes a deterministic 12-hex-char fingerprint of all configuration
// parameters that affect daily & period evaluation reports (error exemption policy, MECE weights,
// failover/auth flags, latency/error thresholds, and daily decision thresholds).
// Per AGENTS.md §2.3, realtime dimension/weight/curve settings are intentionally EXCLUDED so
// toggling realtime scoring dimensions never invalidates cached daily snapshots.
func ComputeDailyPolicyHash(cfg telemetry.AccountQualityConfig) string {
	sc := cfg.EffectiveScoring()
	exempt := sc.Reliability.EffectiveExemptNonUpstream()
	wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor := sc.Reliability.EffectiveWeights()

	canonical := fmt.Sprintf(
		"v=%d|eval=%d|exempt=%t|w=%.4f,%.4f,%.4f,%.4f,%.4f,%.4f,%.4f|rec=%t|auth_imm=%t|thr=%d,%d,%.4f,%.4f|lat=%d,%d,%d,%d|daily=%d,%d,%d",
		dailyReportSchemaVersion,
		dailyEvalRuleVersion,
		exempt,
		wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor,
		cfg.IncludeRecoveredFailovers,
		cfg.AuthErrorImmediateUnhealthy,
		cfg.Thresholds.TTFTP95GoodMs,
		cfg.Thresholds.TTFTP95WarnMs,
		cfg.Thresholds.ErrorRateGoodPct,
		cfg.Thresholds.ErrorRateWarnPct,
		sc.Latency.GoodMs,
		sc.Latency.WarnMs,
		sc.Latency.DurationGoodMs,
		sc.Latency.DurationWarnMs,
		sc.Daily.MinRequestsForDecision,
		sc.Daily.StrongTopupMinRequests,
		sc.Daily.PeakMinRequests,
	)
	f := cfg.EffectiveFinOps()
	for k, g := range f.Watchdog.GroupOverrides {
		g.DailyBudgetUSD = nil
		if g == (telemetry.FinOpsGroupOverride{}) {
			delete(f.Watchdog.GroupOverrides, k)
		} else {
			f.Watchdog.GroupOverrides[k] = g
		}
	}
	data, _ := json.Marshal([]any{f.Guardrail, f.Watchdog.GroupOverrides})
	canonical += string(data)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])[:12]
}

// BuildDailyReport builds a full calendar-day account quality evaluation report,
// including 24-hour bucketing, 4-period stability analysis, MECE anomaly attribution,
// dual-dimension ranking, and canonical recharge recommendations.
// Pure Go with zero I/O.
func BuildDailyReport(in DailyBuildInput) *DailyReport {
	sc := in.Config.EffectiveScoring()
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	tz := resolveReportTimezone(in.Timezone, sc.Daily.DefaultTimezone)

	isPartial := now.Before(in.DayEnd)
	isFinalized := !isPartial && !now.Before(in.DayEnd.Add(5*time.Minute))

	completeness := telemetry.DataCompleteness{
		OpsMonitoringEnabled: in.OpsMonitoringEnabled,
	}
	if !in.OpsMonitoringEnabled {
		completeness.Warning = telemetry.OpsDisabledWarning
	}

	modelBaselines := ComputeModelPeerBaselines(in.ModelStats)
	accountReports := make([]DailyAccountReport, 0, len(in.Accounts))

	finopsCap, finopsFormula := resolveDailyFinOpsCapability(in)
	accActualRats := make(map[int64]*big.Rat, len(in.Accounts))
	accAccountRats := make(map[int64]*big.Rat, len(in.Accounts))

	// Index exact SQL quantiles (per-account full day, per-account 4-period, pool 4-period, pool full day).
	accDayExact := make(map[int64]ExactUsageQuantileRow, len(in.Accounts))
	accPeriodExact := make(map[int64]map[int]ExactUsageQuantileRow, len(in.Accounts))
	var poolPeriodExact [4]*ExactUsageQuantileRow
	var poolDayExact *ExactUsageQuantileRow
	for i := range in.ExactQuantiles {
		q := in.ExactQuantiles[i]
		switch {
		case q.AccountID == 0 && q.PeriodIdx == -1:
			cp := q
			poolDayExact = &cp
		case q.AccountID == 0 && q.PeriodIdx >= 0 && q.PeriodIdx < len(dailyPeriods):
			cp := q
			poolPeriodExact[q.PeriodIdx] = &cp
		case q.AccountID > 0 && q.PeriodIdx == -1:
			accDayExact[q.AccountID] = q
		case q.AccountID > 0 && q.PeriodIdx >= 0 && q.PeriodIdx < len(dailyPeriods):
			if accPeriodExact[q.AccountID] == nil {
				accPeriodExact[q.AccountID] = make(map[int]ExactUsageQuantileRow, 4)
			}
			accPeriodExact[q.AccountID][q.PeriodIdx] = q
		}
	}

	// Pool-level period accumulators.
	type poolPeriodAcc struct {
		totalReqs       int64
		successCount    int64
		errorCount      int64
		exemptErrors    int64
		hardErrors      int64
		ttftP95Sum      float64
		ttftWeight      int64
		scoreSum        float64
		scoreWeight     int64
		cacheReadTokens int64
		cacheTotalInput int64
		outputTokens    int64
		tpsSamples      int64
		tpsOutputTokens int64
		tpsDecodeMs     int64
		tpsAvgSum       float64
		tpsAvgW         int64
		tpsP50Sum       float64
		tpsP50W         int64
	}
	poolPeriods := make([]poolPeriodAcc, len(dailyPeriods))

	for _, acc := range in.Accounts {
		var exactDay *ExactUsageQuantileRow
		if q, ok := accDayExact[acc.ID]; ok {
			cp := q
			exactDay = &cp
		}
		rep, pTTFTWeights, pTPSOut, pTPSMs := buildAccountDailyReport(acc, in, sc, modelBaselines, exactDay, accPeriodExact[acc.ID], isPartial, tz, now)
		accActualRat, accAccountRat := sumHourlyAccountCostRats(in.HourlyUsage[acc.ID])
		hasCostActivity := (accActualRat != nil && accActualRat.Sign() != 0) || (accAccountRat != nil && accAccountRat.Sign() != 0)
		// Do not pollute single-day snapshots with soft-deleted accounts that had zero activity on this day
		// (e.g. when GetPeriodReport shares a multi-day account list across daily builders).
		if (acc.IsDeleted || strings.EqualFold(strings.TrimSpace(acc.Status), "deleted")) &&
			rep.Totals.TotalRequests == 0 && rep.Totals.ExemptErrorCount == 0 && !hasCostActivity {
			continue
		}
		accActualRats[acc.ID] = accActualRat
		accAccountRats[acc.ID] = accAccountRat
		accountReports = append(accountReports, rep)

		for i := range dailyPeriods {
			ps := rep.Periods[i]
			poolPeriods[i].totalReqs += ps.TotalRequests
			poolPeriods[i].successCount += ps.SuccessCount
			poolPeriods[i].errorCount += ps.ErrorCount
			poolPeriods[i].exemptErrors += ps.ExemptErrorCount
			poolPeriods[i].cacheReadTokens += ps.CacheReadTokens
			poolPeriods[i].cacheTotalInput += ps.CacheTotalInputTokens
			poolPeriods[i].outputTokens += ps.OutputTokens
			poolPeriods[i].tpsSamples += ps.TPSSampleCount
			poolPeriods[i].tpsOutputTokens += pTPSOut[i]
			poolPeriods[i].tpsDecodeMs += pTPSMs[i]
			if ps.TPSAvg != nil && ps.TPSSampleCount > 0 {
				poolPeriods[i].tpsAvgSum += (*ps.TPSAvg) * float64(ps.TPSSampleCount)
				poolPeriods[i].tpsAvgW += ps.TPSSampleCount
			}
			if ps.TPSP50 != nil && ps.TPSSampleCount > 0 {
				poolPeriods[i].tpsP50Sum += (*ps.TPSP50) * float64(ps.TPSSampleCount)
				poolPeriods[i].tpsP50W += ps.TPSSampleCount
			}
			// Sum hard errors for this period from hourly buckets.
			for h := dailyPeriods[i].StartHour; h < dailyPeriods[i].EndHour; h++ {
				hb := rep.Hourly[h]
				poolPeriods[i].hardErrors += hb.ErrorAuthCount + hb.ErrorTimeoutCount + hb.Error5xxCount
			}
			if ps.TTFTP95Ms != nil && pTTFTWeights[i] > 0 {
				poolPeriods[i].ttftP95Sum += float64(*ps.TTFTP95Ms) * float64(pTTFTWeights[i])
				poolPeriods[i].ttftWeight += pTTFTWeights[i]
			}
			if ps.PeriodScore != nil && ps.TotalRequests > 0 {
				poolPeriods[i].scoreSum += *ps.PeriodScore * float64(ps.TotalRequests)
				poolPeriods[i].scoreWeight += ps.TotalRequests
			}
		}
	}

	// Assign overall & per-platform rankings for evaluated accounts.
	assignDailyRankings(accountReports)

	// Deterministic report ordering:
	// 1. Evaluated accounts by RankOverall ascending
	// 2. Insufficient data accounts by TotalRequests desc, AccountID asc
	// 3. Excluded disabled accounts by AccountID asc
	sort.SliceStable(accountReports, func(i, j int) bool {
		a, b := accountReports[i], accountReports[j]
		return reportSortLess(
			a.RankOverall, b.RankOverall,
			a.RechargeRecommendation.Tier, b.RechargeRecommendation.Tier,
			a.Totals.TotalRequests, b.Totals.TotalRequests,
			a.AccountID, b.AccountID,
		)
	})

	// Build pool summary & quantize FinOps ledgers with zero micro-dollar drift.
	poolSummary := DailyPoolSummary{
		TotalAccounts: len(accountReports),
		TierCounts:    newEmptyRechargeTierCounts(),
	}

	byGroup, byModel, poolActualPtr, poolAccountPtr, quantOverflow := applyDailyFinOpsQuantization(
		finopsCap,
		in.FinOpsBreakdown,
		accountReports,
		accActualRats,
		accAccountRats,
	)
	poolSummary.ActualCost = poolActualPtr
	poolSummary.AccountCost = poolAccountPtr
	poolSummary.GrossMargin = ComputeGrossMargin(poolActualPtr, poolAccountPtr)
	poolSummary.GrossMarginPct = ComputeMarginPct(poolActualPtr, poolAccountPtr)
	poolSummary.ROIPct = ComputeROIPct(poolActualPtr, poolAccountPtr)

	// Apply FinOps margin/ROI recharge guardrails orthogonally after quality scoring & ranking.
	var (
		highROIPriorityCount  int
		finopsDowngradedCount int
		negativeMarginCount   int
		deepInversionCount    int
	)
	fc := in.Config.EffectiveFinOps()
	for i := range accountReports {
		a := accountReports[i]
		rec, outcome := ApplyFinOpsGuardrailWithThresholds(
			accountReports[i].RechargeRecommendation,
			finopsCap,
			accountReports[i].Totals.ActualCost,
			accountReports[i].Totals.AccountCost,
			accountReports[i].Totals.GrossMarginPct, ResolveFinOpsGuardrailThresholds(fc, financeGroupKeys(in.AccountGroupIDs[a.AccountID]), a.Platform),
		)
		accountReports[i].RechargeRecommendation = rec
		if outcome.IsHighROIPriority {
			highROIPriorityCount++
		}
		if outcome.Downgraded {
			finopsDowngradedCount++
		}
		if outcome.IsNegativeMargin {
			negativeMarginCount++
		}
		if outcome.IsDeepInversion {
			deepInversionCount++
		}
	}
	poolSummary.HighROIPriorityAccounts = highROIPriorityCount
	poolSummary.NegativeMarginAccounts = negativeMarginCount
	poolSummary.DeepInversionAccounts = deepInversionCount

	reconciledOK, maxDiffMicros := verifyDailyFinOpsReconciliation(
		finopsCap,
		poolSummary,
		accountReports,
		byGroup,
		byModel,
		in.FinOpsBreakdown != nil,
	)
	finopsWarning := finopsWarningForCapability(finopsCap)
	if quantOverflow {
		reconciledOK = false
		overflowMsg := "FinOps 金额超出 MicroUSD 整数容量上限（int64 溢出），已降级跳过溢出行并标记对账未通过"
		if finopsWarning != "" {
			finopsWarning += "；" + overflowMsg
		} else {
			finopsWarning = overflowMsg
		}
	}
	finopsMeta := FinOpsMetadata{GuardrailThresholds: fc.Guardrail, LowMarginThresholdPct: fc.Guardrail.ThinMarginPct,
		Capability:                  finopsCap,
		Currency:                    "USD",
		PrecisionMicros:             MicrosPerUSD,
		CostFormula:                 finopsFormula,
		ReconciliationOK:            reconciledOK,
		ReconciliationMaxDiffMicros: maxDiffMicros,
		HighROIPriorityCount:        highROIPriorityCount,
		FinOpsDowngradedCount:       finopsDowngradedCount,
		Warning:                     finopsWarning,
	}

	var scoreSum float64
	var scoreCount int
	var poolTPSWeightedSum float64
	var poolTPSWeight int64
	for _, rep := range accountReports {
		if rep.Totals.TotalRequests > 0 {
			poolSummary.ActiveAccountsWithUsage++
		}
		poolSummary.TotalRequests += rep.Totals.TotalRequests
		poolSummary.TotalSuccess += rep.Totals.SuccessCount
		poolSummary.TotalErrors += rep.Totals.ErrorCount
		poolSummary.ExemptErrorCount += rep.Totals.ExemptErrorCount
		poolSummary.TotalCacheReadTokens += rep.Totals.CacheReadTokens
		poolSummary.TotalCacheInputTokens += rep.Totals.CacheTotalInputTokens
		poolSummary.TotalTPSOutputTokens += rep.Totals.TPSOutputTokens
		poolSummary.TotalTPSDecodeMs += rep.Totals.TPSDecodeMs
		if rep.Totals.TPSEffective != nil && rep.Totals.TPSSampleCount > 0 {
			poolTPSWeightedSum += (*rep.Totals.TPSEffective) * float64(rep.Totals.TPSSampleCount)
			poolTPSWeight += rep.Totals.TPSSampleCount
			if rep.Totals.TPSSampleCount >= 3 && *rep.Totals.TPSEffective < 25.0 {
				poolSummary.LowTPSAccounts++
			}
		}
		poolSummary.TierCounts[rep.RechargeRecommendation.Tier]++
		if rep.DailyScore != nil {
			scoreSum += *rep.DailyScore
			scoreCount++
		}
	}
	if poolSummary.TotalRequests > 0 {
		poolSummary.OverallSuccessRatePct = dailyFloatPtr(round2(
			float64(poolSummary.TotalSuccess) / float64(poolSummary.TotalRequests) * 100.0,
		))
	}
	poolSummary.OverallCacheHitRatePct = telemetry.ComputeCacheHitRatePct(
		poolSummary.TotalCacheReadTokens,
		poolSummary.TotalCacheInputTokens,
	)
	if poolSummary.TotalTPSOutputTokens > 0 && poolSummary.TotalTPSDecodeMs > 0 {
		poolSummary.OverallTPSAvg = telemetry.ComputeWeightedTPS(
			poolSummary.TotalTPSOutputTokens,
			poolSummary.TotalTPSDecodeMs,
		)
	} else if poolTPSWeight > 0 {
		poolSummary.OverallTPSAvg = dailyFloatPtr(round2(poolTPSWeightedSum / float64(poolTPSWeight)))
	}
	if poolDayExact != nil {
		poolSummary.TTFTP95Ms = copyIntPtr(poolDayExact.TTFTP95Ms)
		if poolDayExact.TPSP50 != nil {
			poolSummary.TPSP50 = copyFloat64Ptr(poolDayExact.TPSP50)
		}
	}
	if scoreCount > 0 {
		poolSummary.AvgDailyScore = dailyFloatPtr(round2(scoreSum / float64(scoreCount)))
	}

	// Build pool-level period summary.
	periodSummary := make([]PeriodStats, len(dailyPeriods))
	for i, pd := range dailyPeriods {
		acc := poolPeriods[i]
		ps := PeriodStats{
			Period:                pd.Key,
			Label:                 pd.Label,
			TotalRequests:         acc.totalReqs,
			SuccessCount:          acc.successCount,
			ErrorCount:            acc.errorCount,
			ExemptErrorCount:      acc.exemptErrors,
			CacheHitRatePct:       telemetry.ComputeCacheHitRatePct(acc.cacheReadTokens, acc.cacheTotalInput),
			CacheReadTokens:       acc.cacheReadTokens,
			CacheTotalInputTokens: acc.cacheTotalInput,
			OutputTokens:          acc.outputTokens,
			TPSSampleCount:        acc.tpsSamples,
		}
		if eq := poolPeriodExact[i]; eq != nil {
			ps.TTFTP95Ms = copyIntPtr(eq.TTFTP95Ms)
			_, eqAvg, eqP50, eqSamples, _ := telemetry.ResolveEffectiveTPS(
				eq.TPSSampleCount, eq.TPSOutputTokens, eq.TPSDecodeMs, eq.TPSP50,
				eq.E2ETPSSampleCount, eq.E2ETPSOutputTokens, eq.E2ETPSDurationMs,
			)
			// Keep sample count, weighted avg, and P50 strictly on the same exact SQL cohort.
			ps.TPSSampleCount = eqSamples
			ps.TPSAvg = eqAvg
			ps.TPSP50 = eqP50
		} else {
			if acc.tpsOutputTokens > 0 && acc.tpsDecodeMs > 0 {
				ps.TPSAvg = telemetry.ComputeWeightedTPS(acc.tpsOutputTokens, acc.tpsDecodeMs)
			} else if acc.tpsAvgW > 0 {
				ps.TPSAvg = dailyFloatPtr(round2(acc.tpsAvgSum / float64(acc.tpsAvgW)))
			}
			if acc.tpsP50W > 0 {
				ps.TPSP50 = dailyFloatPtr(round2(acc.tpsP50Sum / float64(acc.tpsP50W)))
			}
			if acc.ttftWeight > 0 {
				ps.TTFTP95Ms = dailyIntPtr(int(math.Round(acc.ttftP95Sum / float64(acc.ttftWeight))))
			}
		}
		if poolSummary.TotalRequests > 0 {
			ps.SharePct = round2(float64(acc.totalReqs) / float64(poolSummary.TotalRequests) * 100.0)
		}
		if acc.totalReqs > 0 && in.OpsMonitoringEnabled {
			ps.ErrorRatePct = dailyFloatPtr(round2(float64(acc.errorCount) / float64(acc.totalReqs) * 100.0))
			ps.HardErrorRatePct = dailyFloatPtr(round2(float64(acc.hardErrors) / float64(acc.totalReqs) * 100.0))
		}
		if acc.scoreWeight > 0 {
			ps.PeriodScore = dailyFloatPtr(round2(acc.scoreSum / float64(acc.scoreWeight)))
		}
		periodSummary[i] = ps
	}

	return &DailyReport{
		SchemaVersion:       dailyReportSchemaVersion,
		Date:                in.Date,
		Timezone:            tz,
		DayStartUTC:         in.DayStart.UTC().Format(time.RFC3339),
		DayEndUTC:           in.DayEnd.UTC().Format(time.RFC3339),
		GeneratedAt:         now.Format(time.RFC3339),
		IsPartialDay:        isPartial,
		IsFinalized:         isFinalized,
		CacheHit:            false,
		ScoringScope:        "full_daily_baseline",
		ActiveDimensions:    []string{"reliability", "ttft", "latency", "stability", "period_stability", "tps_guardrail", "model_cache"},
		RealtimeProfileHash: sc.ScoringProfileHash(),
		DailyPolicyHash:     ComputeDailyPolicyHash(in.Config),
		FinOpsCapability:    finopsCap,
		FinOps:              finopsMeta,
		DataCompleteness:    completeness,
		PoolSummary:         poolSummary,
		PeriodSummary:       periodSummary,
		ByGroup:             byGroup,
		ByModel:             byModel,
		Accounts:            accountReports,
	}
}

func finopsCapabilityRank(cap string) int {
	switch cap {
	case FinOpsCapabilityFull:
		return 2
	case FinOpsCapabilityActualOnly:
		return 1
	case FinOpsCapabilityUnavailable:
		return 0
	default:
		return -1
	}
}

func finopsCostFormulaRank(formula string) int {
	switch formula {
	case FinOpsCostFormulaStatsOrTotalXMultiplier:
		return 3
	case FinOpsCostFormulaTotalXMultiplier:
		return 2
	case FinOpsCostFormulaActualOnly:
		return 1
	case FinOpsCostFormulaUnavailable:
		return 0
	default:
		return -1
	}
}

func defaultFinOpsFormulaForCapability(cap string) string {
	switch cap {
	case FinOpsCapabilityFull:
		return FinOpsCostFormulaStatsOrTotalXMultiplier
	case FinOpsCapabilityActualOnly:
		return FinOpsCostFormulaActualOnly
	default:
		return FinOpsCostFormulaUnavailable
	}
}

func finopsWarningForCapability(cap string) string {
	switch cap {
	case FinOpsCapabilityActualOnly:
		return "usage_logs 缺少 account_rate_multiplier/total_cost 列，仅展示实际收入（actual_cost），上游成本与毛利指标暂不可用"
	case FinOpsCapabilityUnavailable:
		return "usage_logs 缺少成本列（actual_cost），FinOps 财务指标暂不可用"
	default:
		return ""
	}
}

func resolveDailyFinOpsCapability(in DailyBuildInput) (capability, formula string) {
	if in.FinOpsBreakdown != nil && in.FinOpsBreakdown.Capability != "" {
		capability = in.FinOpsBreakdown.Capability
		formula = in.FinOpsBreakdown.CostFormula
		if formula == "" {
			formula = defaultFinOpsFormulaForCapability(capability)
		}
		return capability, formula
	}
	if in.FinOpsCapability != "" {
		capability = in.FinOpsCapability
		formula = in.FinOpsFormula
		if formula == "" {
			formula = defaultFinOpsFormulaForCapability(capability)
		}
		return capability, formula
	}
	hasActual := false
	hasAccount := false
	for _, rows := range in.HourlyUsage {
		for _, r := range rows {
			if r.HasAccountCost {
				hasAccount = true
			}
			if r.HasActualCost {
				hasActual = true
			}
		}
	}
	switch {
	case hasAccount:
		return FinOpsCapabilityFull, FinOpsCostFormulaStatsOrTotalXMultiplier
	case hasActual:
		return FinOpsCapabilityActualOnly, FinOpsCostFormulaActualOnly
	default:
		return FinOpsCapabilityUnavailable, FinOpsCostFormulaUnavailable
	}
}

func sumHourlyAccountCostRats(rows []HourlyUsageRow) (actualRat, accountRat *big.Rat) {
	actualRat = new(big.Rat)
	accountRat = new(big.Rat)
	for _, r := range rows {
		if r.HasActualCost && strings.TrimSpace(r.ActualCostDec) != "" {
			if v, err := ParseDecimalToRat(r.ActualCostDec); err == nil {
				actualRat.Add(actualRat, v)
			}
		}
		if r.HasAccountCost && strings.TrimSpace(r.AccountCostDec) != "" {
			if v, err := ParseDecimalToRat(r.AccountCostDec); err == nil {
				accountRat.Add(accountRat, v)
			}
		}
	}
	return actualRat, accountRat
}

func parseRatOrZero(raw string) *big.Rat {
	if strings.TrimSpace(raw) == "" {
		return new(big.Rat)
	}
	r, err := ParseDecimalToRat(raw)
	if err != nil {
		return new(big.Rat)
	}
	return r
}

func stableInt64Key(v int64) string {
	return fmt.Sprintf("%+021d", v)
}

func sortFinOpsGroups(groups []FinOpsGroupBreakdown) {
	sort.SliceStable(groups, func(i, j int) bool {
		ai, aj := groups[i].ActualCost, groups[j].ActualCost
		if ai != nil && aj != nil && *ai != *aj {
			return *ai > *aj
		}
		if groups[i].Requests != groups[j].Requests {
			return groups[i].Requests > groups[j].Requests
		}
		return groups[i].GroupID < groups[j].GroupID
	})
}

func sortFinOpsModels(models []FinOpsModelBreakdown) {
	sort.SliceStable(models, func(i, j int) bool {
		ai, aj := models[i].ActualCost, models[j].ActualCost
		if ai != nil && aj != nil && *ai != *aj {
			return *ai > *aj
		}
		if models[i].Requests != models[j].Requests {
			return models[i].Requests > models[j].Requests
		}
		return models[i].Model < models[j].Model
	})
}

func applyDailyFinOpsQuantization(
	finopsCap string,
	bd *DailyFinOpsBreakdown,
	accounts []DailyAccountReport,
	accActualRats map[int64]*big.Rat,
	accAccountRats map[int64]*big.Rat,
) (byGroup []FinOpsGroupBreakdown, byModel []FinOpsModelBreakdown, poolActualPtr, poolAccountPtr *MicroUSD, quantOverflow bool) {
	byGroup = make([]FinOpsGroupBreakdown, 0)
	byModel = make([]FinOpsModelBreakdown, 0)

	if finopsCap != FinOpsCapabilityUnavailable {
		// Determine authoritative unrounded day pool actual_cost.
		dayActualRat := new(big.Rat)
		if bd != nil && bd.HasPoolActualCost && strings.TrimSpace(bd.PoolActualCostDec) != "" {
			dayActualRat = parseRatOrZero(bd.PoolActualCostDec)
		} else {
			for _, a := range accounts {
				if r := accActualRats[a.AccountID]; r != nil {
					dayActualRat.Add(dayActualRat, r)
				}
			}
		}
		if poolActualMicros, err := RatToMicroUSD(dayActualRat); err != nil {
			quantOverflow = true
		} else {
			poolActualPtr = MicroUSDPtr(poolActualMicros)
		}

		if finopsCap == FinOpsCapabilityFull {
			dayAccountRat := new(big.Rat)
			if bd != nil && bd.HasPoolAccountCost && strings.TrimSpace(bd.PoolAccountCostDec) != "" {
				dayAccountRat = parseRatOrZero(bd.PoolAccountCostDec)
			} else {
				for _, a := range accounts {
					if r := accAccountRats[a.AccountID]; r != nil {
						dayAccountRat.Add(dayAccountRat, r)
					}
				}
			}
			if poolAccountMicros, err := RatToMicroUSD(dayAccountRat); err != nil {
				quantOverflow = true
			} else {
				poolAccountPtr = MicroUSDPtr(poolAccountMicros)
			}
		}

		// Quantize per-account buckets via Hamilton largest-remainder method.
		if len(accounts) > 0 {
			var quantActual, quantAccount []MicroUSD
			if poolActualPtr != nil {
				actualBuckets := make([]MicroBucketInput, len(accounts))
				for i, a := range accounts {
					actualBuckets[i] = MicroBucketInput{
						Key: stableInt64Key(a.AccountID),
						Rat: accActualRats[a.AccountID],
					}
				}
				var err error
				quantActual, err = QuantizeBucketsToMicroUSD(*poolActualPtr, actualBuckets)
				if err != nil {
					quantOverflow = true
					quantActual = nil
				}
			}

			if finopsCap == FinOpsCapabilityFull && poolAccountPtr != nil {
				accountBuckets := make([]MicroBucketInput, len(accounts))
				for i, a := range accounts {
					accountBuckets[i] = MicroBucketInput{
						Key: stableInt64Key(a.AccountID),
						Rat: accAccountRats[a.AccountID],
					}
				}
				var err error
				quantAccount, err = QuantizeBucketsToMicroUSD(*poolAccountPtr, accountBuckets)
				if err != nil {
					quantOverflow = true
					quantAccount = nil
				}
			}

			for i := range accounts {
				var act, cost *MicroUSD
				if len(quantActual) == len(accounts) {
					act = MicroUSDPtr(quantActual[i])
				}
				if finopsCap == FinOpsCapabilityFull && len(quantAccount) == len(accounts) {
					cost = MicroUSDPtr(quantAccount[i])
				}
				accounts[i].Totals.ActualCost = act
				accounts[i].Totals.AccountCost = cost
				accounts[i].Totals.GrossMargin = ComputeGrossMargin(act, cost)
				accounts[i].Totals.GrossMarginPct = ComputeMarginPct(act, cost)
				accounts[i].Totals.ROIPct = ComputeROIPct(act, cost)
			}
		}
	}

	// Build by_group breakdown (always non-nil slice; costs quantized when capability allows).
	if bd != nil && len(bd.Groups) > 0 {
		byGroup = make([]FinOpsGroupBreakdown, len(bd.Groups))
		var quantActual, quantAccount []MicroUSD
		if finopsCap != FinOpsCapabilityUnavailable && poolActualPtr != nil {
			actualBuckets := make([]MicroBucketInput, len(bd.Groups))
			for i, g := range bd.Groups {
				actualBuckets[i] = MicroBucketInput{
					Key: stableInt64Key(g.GroupID),
					Rat: parseRatOrZero(g.ActualCostDec),
				}
			}
			var err error
			quantActual, err = QuantizeBucketsToMicroUSD(*poolActualPtr, actualBuckets)
			if err != nil {
				quantOverflow = true
				quantActual = nil
			}
			if finopsCap == FinOpsCapabilityFull && poolAccountPtr != nil {
				accountBuckets := make([]MicroBucketInput, len(bd.Groups))
				for i, g := range bd.Groups {
					accountBuckets[i] = MicroBucketInput{
						Key: stableInt64Key(g.GroupID),
						Rat: parseRatOrZero(g.AccountCostDec),
					}
				}
				quantAccount, err = QuantizeBucketsToMicroUSD(*poolAccountPtr, accountBuckets)
				if err != nil {
					quantOverflow = true
					quantAccount = nil
				}
			}
		}

		for i, g := range bd.Groups {
			var rateMult *float64
			if g.HasRateMultiplier {
				rateMult = ParseRateMultiplierFloat(g.RateMultiplierDec)
			}
			row := FinOpsGroupBreakdown{
				GroupID:             g.GroupID,
				GroupName:           g.GroupName,
				Platform:            g.Platform,
				Status:              g.Status,
				IsDeleted:           g.IsDeleted,
				IsUnassigned:        g.IsUnassigned,
				RateMultiplier:      rateMult,
				Requests:            g.Requests,
				TotalTokens:         g.InputTokens + g.OutputTokens + g.CacheReadTokens + g.CacheCreationTokens,
				InputTokens:         g.InputTokens,
				OutputTokens:        g.OutputTokens,
				CacheReadTokens:     g.CacheReadTokens,
				CacheCreationTokens: g.CacheCreationTokens,
			}
			if finopsCap != FinOpsCapabilityUnavailable && len(quantActual) == len(bd.Groups) {
				act := MicroUSDPtr(quantActual[i])
				row.ActualCost = act
				row.RevenueSharePct = ComputeSharePct(act, poolActualPtr)
				if finopsCap == FinOpsCapabilityFull && len(quantAccount) == len(bd.Groups) {
					cost := MicroUSDPtr(quantAccount[i])
					row.AccountCost = cost
					row.GrossMargin = ComputeGrossMargin(act, cost)
					row.GrossMarginPct = ComputeMarginPct(act, cost)
					row.ROIPct = ComputeROIPct(act, cost)
					row.CostSharePct = ComputeSharePct(cost, poolAccountPtr)
				}
			}
			byGroup[i] = row
		}
		sortFinOpsGroups(byGroup)
	}

	// Build by_model breakdown (always non-nil slice; costs quantized when capability allows).
	if bd != nil && len(bd.Models) > 0 {
		byModel = make([]FinOpsModelBreakdown, len(bd.Models))
		var quantActual, quantAccount []MicroUSD
		if finopsCap != FinOpsCapabilityUnavailable && poolActualPtr != nil {
			actualBuckets := make([]MicroBucketInput, len(bd.Models))
			for i, m := range bd.Models {
				actualBuckets[i] = MicroBucketInput{
					Key: m.Model,
					Rat: parseRatOrZero(m.ActualCostDec),
				}
			}
			var err error
			quantActual, err = QuantizeBucketsToMicroUSD(*poolActualPtr, actualBuckets)
			if err != nil {
				quantOverflow = true
				quantActual = nil
			}
			if finopsCap == FinOpsCapabilityFull && poolAccountPtr != nil {
				accountBuckets := make([]MicroBucketInput, len(bd.Models))
				for i, m := range bd.Models {
					accountBuckets[i] = MicroBucketInput{
						Key: m.Model,
						Rat: parseRatOrZero(m.AccountCostDec),
					}
				}
				quantAccount, err = QuantizeBucketsToMicroUSD(*poolAccountPtr, accountBuckets)
				if err != nil {
					quantOverflow = true
					quantAccount = nil
				}
			}
		}

		for i, m := range bd.Models {
			row := FinOpsModelBreakdown{
				Model:               m.Model,
				Requests:            m.Requests,
				TotalTokens:         m.InputTokens + m.OutputTokens + m.CacheReadTokens + m.CacheCreationTokens,
				InputTokens:         m.InputTokens,
				OutputTokens:        m.OutputTokens,
				CacheReadTokens:     m.CacheReadTokens,
				CacheCreationTokens: m.CacheCreationTokens,
			}
			if finopsCap != FinOpsCapabilityUnavailable && len(quantActual) == len(bd.Models) {
				act := MicroUSDPtr(quantActual[i])
				row.ActualCost = act
				row.RevenueSharePct = ComputeSharePct(act, poolActualPtr)
				if finopsCap == FinOpsCapabilityFull && len(quantAccount) == len(bd.Models) {
					cost := MicroUSDPtr(quantAccount[i])
					row.AccountCost = cost
					row.GrossMargin = ComputeGrossMargin(act, cost)
					row.GrossMarginPct = ComputeMarginPct(act, cost)
					row.ROIPct = ComputeROIPct(act, cost)
					row.CostSharePct = ComputeSharePct(cost, poolAccountPtr)
				}
			}
			byModel[i] = row
		}
		sortFinOpsModels(byModel)
	}

	return byGroup, byModel, poolActualPtr, poolAccountPtr, quantOverflow
}

func absInt64Diff(a, b MicroUSD) int64 {
	d := int64(a) - int64(b)
	if d < 0 {
		return -d
	}
	return d
}

func verifyDailyFinOpsReconciliation(
	finopsCap string,
	pool DailyPoolSummary,
	accounts []DailyAccountReport,
	byGroup []FinOpsGroupBreakdown,
	byModel []FinOpsModelBreakdown,
	hasBreakdown bool,
) (ok bool, maxDiff int64) {
	if finopsCap == FinOpsCapabilityUnavailable || pool.ActualCost == nil {
		return false, 0
	}
	if finopsCap == FinOpsCapabilityFull && (pool.AccountCost == nil || pool.GrossMargin == nil) {
		return false, 0
	}

	var accAct, accCost, accMargin MicroUSD
	for _, a := range accounts {
		if a.Totals.ActualCost != nil {
			accAct += *a.Totals.ActualCost
		}
		if a.Totals.AccountCost != nil {
			accCost += *a.Totals.AccountCost
		}
		if a.Totals.GrossMargin != nil {
			accMargin += *a.Totals.GrossMargin
		}
	}
	if d := absInt64Diff(accAct, *pool.ActualCost); d > maxDiff {
		maxDiff = d
	}
	if finopsCap == FinOpsCapabilityFull && pool.AccountCost != nil && pool.GrossMargin != nil {
		if d := absInt64Diff(accCost, *pool.AccountCost); d > maxDiff {
			maxDiff = d
		}
		if d := absInt64Diff(accMargin, *pool.GrossMargin); d > maxDiff {
			maxDiff = d
		}
	}

	if hasBreakdown {
		var grpAct, grpCost, grpMargin MicroUSD
		for _, g := range byGroup {
			if g.ActualCost != nil {
				grpAct += *g.ActualCost
			}
			if g.AccountCost != nil {
				grpCost += *g.AccountCost
			}
			if g.GrossMargin != nil {
				grpMargin += *g.GrossMargin
			}
		}
		if d := absInt64Diff(grpAct, *pool.ActualCost); d > maxDiff {
			maxDiff = d
		}
		if finopsCap == FinOpsCapabilityFull && pool.AccountCost != nil && pool.GrossMargin != nil {
			if d := absInt64Diff(grpCost, *pool.AccountCost); d > maxDiff {
				maxDiff = d
			}
			if d := absInt64Diff(grpMargin, *pool.GrossMargin); d > maxDiff {
				maxDiff = d
			}
		}

		var mdlAct, mdlCost, mdlMargin MicroUSD
		for _, m := range byModel {
			if m.ActualCost != nil {
				mdlAct += *m.ActualCost
			}
			if m.AccountCost != nil {
				mdlCost += *m.AccountCost
			}
			if m.GrossMargin != nil {
				mdlMargin += *m.GrossMargin
			}
		}
		if d := absInt64Diff(mdlAct, *pool.ActualCost); d > maxDiff {
			maxDiff = d
		}
		if finopsCap == FinOpsCapabilityFull && pool.AccountCost != nil && pool.GrossMargin != nil {
			if d := absInt64Diff(mdlCost, *pool.AccountCost); d > maxDiff {
				maxDiff = d
			}
			if d := absInt64Diff(mdlMargin, *pool.GrossMargin); d > maxDiff {
				maxDiff = d
			}
		}
	}

	return maxDiff == 0, maxDiff
}

type weightedLatencyAgg struct {
	ttftAvgSum          float64
	ttftP50Sum          float64
	ttftP95Sum          float64
	ttftAvgW            int64
	ttftP50W            int64
	ttftP95W            int64
	ttftSamples         int64
	durP50Sum           float64
	durP95Sum           float64
	durP50W             int64
	durP95W             int64
	inputTokens         int64
	cacheReadTokens     int64
	cacheCreationTokens int64
	cacheEligibleReqs   int64
	cacheEligibleInput  int64
	outputTokens        int64
	tpsSamples          int64
	tpsOutputTokens     int64
	tpsDecodeMs         int64
	tpsP50Sum           float64
	tpsP50W             int64
	e2eTPSSamples       int64
	e2eTPSOutputTokens  int64
	e2eTPSDurationMs    int64
}

func (w *weightedLatencyAgg) add(u HourlyUsageRow) {
	w.inputTokens += u.InputTokens
	w.cacheReadTokens += u.CacheReadTokens
	w.cacheCreationTokens += u.CacheCreationTokens
	w.cacheEligibleReqs += u.CacheEligibleRequests
	w.cacheEligibleInput += u.CacheEligibleInputTokens
	w.outputTokens += u.OutputTokens
	w.tpsSamples += u.TPSSampleCount
	w.tpsOutputTokens += u.TPSOutputTokens
	w.tpsDecodeMs += u.TPSDecodeMs
	if u.TPSP50 != nil && u.TPSSampleCount > 0 {
		w.tpsP50Sum += (*u.TPSP50) * float64(u.TPSSampleCount)
		w.tpsP50W += u.TPSSampleCount
	}
	w.e2eTPSSamples += u.E2ETPSSampleCount
	w.e2eTPSOutputTokens += u.E2ETPSOutputTokens
	w.e2eTPSDurationMs += u.E2ETPSDurationMs
	w.ttftSamples += u.TTFTSampleCount
	tw := u.TTFTSampleCount
	if tw <= 0 {
		tw = u.SuccessCount
	}
	if tw > 0 {
		if u.TTFTAvgMs != nil {
			w.ttftAvgSum += float64(*u.TTFTAvgMs) * float64(tw)
			w.ttftAvgW += tw
		}
		if u.TTFTP50Ms != nil {
			w.ttftP50Sum += float64(*u.TTFTP50Ms) * float64(tw)
			w.ttftP50W += tw
		}
		if u.TTFTP95Ms != nil {
			w.ttftP95Sum += float64(*u.TTFTP95Ms) * float64(tw)
			w.ttftP95W += tw
		}
	}
	dw := u.SuccessCount
	if dw > 0 {
		if u.DurationP50Ms != nil {
			w.durP50Sum += float64(*u.DurationP50Ms) * float64(dw)
			w.durP50W += dw
		}
		if u.DurationP95Ms != nil {
			w.durP95Sum += float64(*u.DurationP95Ms) * float64(dw)
			w.durP95W += dw
		}
	}
}

func (w weightedLatencyAgg) ttftAvg() *int {
	if w.ttftAvgW <= 0 {
		return nil
	}
	return dailyIntPtr(int(math.Round(w.ttftAvgSum / float64(w.ttftAvgW))))
}

func (w weightedLatencyAgg) ttftP50() *int {
	if w.ttftP50W <= 0 {
		return nil
	}
	return dailyIntPtr(int(math.Round(w.ttftP50Sum / float64(w.ttftP50W))))
}

func (w weightedLatencyAgg) ttftP95() *int {
	if w.ttftP95W <= 0 {
		return nil
	}
	return dailyIntPtr(int(math.Round(w.ttftP95Sum / float64(w.ttftP95W))))
}

func (w weightedLatencyAgg) durP50() *int {
	if w.durP50W <= 0 {
		return nil
	}
	return dailyIntPtr(int(math.Round(w.durP50Sum / float64(w.durP50W))))
}

func (w weightedLatencyAgg) durP95() *int {
	if w.durP95W <= 0 {
		return nil
	}
	return dailyIntPtr(int(math.Round(w.durP95Sum / float64(w.durP95W))))
}

func (w weightedLatencyAgg) totalCacheInputTokens() int64 {
	return telemetry.ComputeCacheTotalInputTokens(w.inputTokens, w.cacheCreationTokens, w.cacheReadTokens)
}

func (w weightedLatencyAgg) resolveTPS() (eff *float64, avg *float64, p50 *float64, samples int64, source string) {
	var rawP50 *float64
	if w.tpsP50W > 0 {
		v := round2(w.tpsP50Sum / float64(w.tpsP50W))
		rawP50 = &v
	}
	return telemetry.ResolveEffectiveTPS(
		w.tpsSamples, w.tpsOutputTokens, w.tpsDecodeMs, rawP50,
		w.e2eTPSSamples, w.e2eTPSOutputTokens, w.e2eTPSDurationMs,
	)
}

func (w *weightedLatencyAgg) merge(other weightedLatencyAgg) {
	w.ttftAvgSum += other.ttftAvgSum
	w.ttftP50Sum += other.ttftP50Sum
	w.ttftP95Sum += other.ttftP95Sum
	w.ttftAvgW += other.ttftAvgW
	w.ttftP50W += other.ttftP50W
	w.ttftP95W += other.ttftP95W
	w.ttftSamples += other.ttftSamples
	w.durP50Sum += other.durP50Sum
	w.durP95Sum += other.durP95Sum
	w.durP50W += other.durP50W
	w.durP95W += other.durP95W
	w.inputTokens += other.inputTokens
	w.cacheReadTokens += other.cacheReadTokens
	w.cacheCreationTokens += other.cacheCreationTokens
	w.cacheEligibleReqs += other.cacheEligibleReqs
	w.cacheEligibleInput += other.cacheEligibleInput
	w.outputTokens += other.outputTokens
	w.tpsSamples += other.tpsSamples
	w.tpsOutputTokens += other.tpsOutputTokens
	w.tpsDecodeMs += other.tpsDecodeMs
	w.tpsP50Sum += other.tpsP50Sum
	w.tpsP50W += other.tpsP50W
	w.e2eTPSSamples += other.e2eTPSSamples
	w.e2eTPSOutputTokens += other.e2eTPSOutputTokens
	w.e2eTPSDurationMs += other.e2eTPSDurationMs
}

func (w *weightedLatencyAgg) applyExactQuantiles(row ExactUsageQuantileRow) {
	w.ttftSamples = row.TTFTSampleCount
	w.ttftAvgSum, w.ttftAvgW = 0, 0
	w.ttftP50Sum, w.ttftP50W = 0, 0
	w.ttftP95Sum, w.ttftP95W = 0, 0
	tw := row.TTFTSampleCount
	if tw <= 0 {
		tw = row.SuccessCount
	}
	if tw > 0 {
		if row.TTFTAvgMs != nil {
			w.ttftAvgSum = float64(*row.TTFTAvgMs) * float64(tw)
			w.ttftAvgW = tw
		}
		if row.TTFTP50Ms != nil {
			w.ttftP50Sum = float64(*row.TTFTP50Ms) * float64(tw)
			w.ttftP50W = tw
		}
		if row.TTFTP95Ms != nil {
			w.ttftP95Sum = float64(*row.TTFTP95Ms) * float64(tw)
			w.ttftP95W = tw
		}
	}
	w.durP50Sum, w.durP50W = 0, 0
	w.durP95Sum, w.durP95W = 0, 0
	dw := row.SuccessCount
	if dw > 0 {
		if row.DurationP50Ms != nil {
			w.durP50Sum = float64(*row.DurationP50Ms) * float64(dw)
			w.durP50W = dw
		}
		if row.DurationP95Ms != nil {
			w.durP95Sum = float64(*row.DurationP95Ms) * float64(dw)
			w.durP95W = dw
		}
	}
	w.tpsSamples = row.TPSSampleCount
	w.tpsOutputTokens = row.TPSOutputTokens
	w.tpsDecodeMs = row.TPSDecodeMs
	w.tpsP50Sum, w.tpsP50W = 0, 0
	if row.TPSP50 != nil && row.TPSSampleCount > 0 {
		w.tpsP50Sum = (*row.TPSP50) * float64(row.TPSSampleCount)
		w.tpsP50W = row.TPSSampleCount
	}
	w.e2eTPSSamples = row.E2ETPSSampleCount
	w.e2eTPSOutputTokens = row.E2ETPSOutputTokens
	w.e2eTPSDurationMs = row.E2ETPSDurationMs
}

func effectiveNonBalanceTestStats(total, pass, balanceFail int64, exemptEnabled bool) (int64, *float64) {
	effTotal := total
	if exemptEnabled && balanceFail > 0 {
		effTotal -= balanceFail
		if effTotal < 0 {
			effTotal = 0
		}
	}
	if effTotal <= 0 {
		return 0, nil
	}
	effPass := pass
	if effPass > effTotal {
		effPass = effTotal
	}
	v := round2(float64(effPass) * 100.0 / float64(effTotal))
	return effTotal, &v
}

func buildAccountDailyReport(
	acc telemetry.AccountRuntimeRow,
	in DailyBuildInput,
	sc telemetry.ScoringConfig,
	modelBaselines ModelPeerBaselines,
	exactDay *ExactUsageQuantileRow,
	exactPeriods map[int]ExactUsageQuantileRow,
	isPartialDay bool,
	tz string,
	now time.Time,
) (DailyAccountReport, [4]int64, [4]int64, [4]int64) {
	// 1. Build 24 zero-filled hourly buckets.
	hourlyUsageByH := make([]weightedLatencyAgg, 24)
	hourlySuccess := make([]int64, 24)
	for _, row := range in.HourlyUsage[acc.ID] {
		hIdx := row.HourIdx
		if hIdx < 0 {
			continue
		}
		if hIdx >= 24 {
			hIdx = 23
		}
		hourlySuccess[hIdx] += row.SuccessCount
		hourlyUsageByH[hIdx].add(row)
	}

	exemptEnabled := sc.Reliability.EffectiveExemptNonUpstream()
	hourlyErrs := make([]dailyErrorCounts, 24)
	for _, row := range in.HourlyErrors[acc.ID] {
		hIdx := row.HourIdx
		if hIdx < 0 {
			continue
		}
		if hIdx >= 24 {
			hIdx = 23
		}
		e := &hourlyErrs[hIdx]
		e.Total += row.ErrorCount
		e.Recovered += row.RecoveredFailoverCount
		e.Visible += row.ClientVisibleErrorCount
		e.Auth += row.ErrorAuthCount
		e.Timeout += row.ErrorTimeoutCount
		e.Err5xx += row.Error5xxCount
		e.Err429 += row.Error429Count
		e.Other4xx += row.ErrorOther4xxCount
		e.Other += row.ErrorOtherCount
		if exemptEnabled {
			e.Exempt += row.ExemptErrorCount
		} else if row.ExemptErrorCount > 0 {
			e.Total += row.ExemptErrorCount
			e.Visible += row.ExemptErrorCount
			e.Other += row.ExemptErrorCount
		}
	}

	hourly := make([]HourlyAccountBucket, 24)
	var dayUsage weightedLatencyAgg
	var dayErrs dailyErrorCounts
	var daySuccess int64

	for h := 0; h < 24; h++ {
		u := hourlyUsageByH[h]
		e := hourlyErrs[h]
		succ := hourlySuccess[h]
		total := succ + e.Total

		daySuccess += succ
		dayErrs.add(e)
		dayUsage.merge(u)

		hTotalCacheInput := u.totalCacheInputTokens()
		_, hTPSAvg, hTPSP50, hTPSSamples, _ := u.resolveTPS()
		hb := HourlyAccountBucket{
			Hour:                    h,
			TotalRequests:           total,
			SuccessCount:            succ,
			ErrorCount:              e.Total,
			ExemptErrorCount:        e.Exempt,
			RecoveredFailoverCount:  e.Recovered,
			ClientVisibleErrorCount: e.Visible,
			TTFTSampleCount:         u.ttftSamples,
			TTFTAvgMs:               u.ttftAvg(),
			TTFTP50Ms:               u.ttftP50(),
			TTFTP95Ms:               u.ttftP95(),
			DurationP50Ms:           u.durP50(),
			DurationP95Ms:           u.durP95(),
			ErrorAuthCount:          e.Auth,
			ErrorTimeoutCount:       e.Timeout,
			Error5xxCount:           e.Err5xx,
			Error429Count:           e.Err429,
			ErrorOther4xxCount:      e.Other4xx,
			ErrorOtherCount:         e.Other,
			TopErrorCategory:        dailyTopErrorCategory(e),
			CacheHitRatePct:         telemetry.ComputeCacheHitRatePct(u.cacheReadTokens, hTotalCacheInput),
			InputTokens:             u.inputTokens,
			CacheReadTokens:         u.cacheReadTokens,
			CacheCreationTokens:     u.cacheCreationTokens,
			CacheTotalInputTokens:   hTotalCacheInput,
			OutputTokens:            u.outputTokens,
			TPSSampleCount:          hTPSSamples,
			TPSAvg:                  hTPSAvg,
			TPSP50:                  hTPSP50,
		}
		if total > 0 {
			if in.OpsMonitoringEnabled {
				hb.ErrorRatePct = dailyFloatPtr(round2(float64(e.Total) / float64(total) * 100.0))
				hb.HardErrorRatePct = dailyFloatPtr(round2(float64(e.HardCount()) / float64(total) * 100.0))
			}
			if score, ok := dailySingleWindowScore(
				total, e, u,
				in.OpsMonitoringEnabled,
				in.Config.AuthErrorImmediateUnhealthy,
				in.Config.Thresholds,
				sc,
			); ok {
				hb.HourScore = dailyFloatPtr(round2(score))
			}
		}
		hourly[h] = hb
	}

	dayTotalReqs := daySuccess + dayErrs.Total
	if exactDay != nil {
		dayUsage.applyExactQuantiles(*exactDay)
	}

	// 2. Aggregate 4 operational periods.
	periods := make([]PeriodStats, len(dailyPeriods))
	var periodTTFTWeights [4]int64
	var periodTPSOut [4]int64
	var periodTPSMs [4]int64
	for i, pd := range dailyPeriods {
		var pUsage weightedLatencyAgg
		var pErrs dailyErrorCounts
		var pSucc int64
		for h := pd.StartHour; h < pd.EndHour; h++ {
			pSucc += hourlySuccess[h]
			pErrs.add(hourlyErrs[h])
			pUsage.merge(hourlyUsageByH[h])
		}
		if exactPeriods != nil {
			if eq, ok := exactPeriods[i]; ok {
				pUsage.applyExactQuantiles(eq)
			}
		}
		pTotal := pSucc + pErrs.Total
		pTotalCacheInput := pUsage.totalCacheInputTokens()
		_, pTPSAvg, pTPSP50, pTPSSamples, pTPSSrc := pUsage.resolveTPS()
		if pTPSSrc == telemetry.TPSSourceE2EFallback {
			periodTPSOut[i] = pUsage.e2eTPSOutputTokens
			periodTPSMs[i] = pUsage.e2eTPSDurationMs
		} else {
			periodTPSOut[i] = pUsage.tpsOutputTokens
			periodTPSMs[i] = pUsage.tpsDecodeMs
		}
		ps := PeriodStats{
			Period:                pd.Key,
			Label:                 pd.Label,
			TotalRequests:         pTotal,
			SuccessCount:          pSucc,
			ErrorCount:            pErrs.Total,
			ExemptErrorCount:      pErrs.Exempt,
			TTFTP95Ms:             pUsage.ttftP95(),
			CacheHitRatePct:       telemetry.ComputeCacheHitRatePct(pUsage.cacheReadTokens, pTotalCacheInput),
			CacheReadTokens:       pUsage.cacheReadTokens,
			CacheTotalInputTokens: pTotalCacheInput,
			OutputTokens:          pUsage.outputTokens,
			TPSSampleCount:        pTPSSamples,
			TPSAvg:                pTPSAvg,
			TPSP50:                pTPSP50,
		}
		periodTTFTWeights[i] = pUsage.ttftP95W
		if dayTotalReqs > 0 {
			ps.SharePct = round2(float64(pTotal) / float64(dayTotalReqs) * 100.0)
		}
		if pTotal > 0 {
			if in.OpsMonitoringEnabled {
				ps.ErrorRatePct = dailyFloatPtr(round2(float64(pErrs.Total) / float64(pTotal) * 100.0))
				ps.HardErrorRatePct = dailyFloatPtr(round2(float64(pErrs.HardCount()) / float64(pTotal) * 100.0))
			}
			if score, ok := dailySingleWindowScore(
				pTotal, pErrs, pUsage,
				in.OpsMonitoringEnabled,
				in.Config.AuthErrorImmediateUnhealthy,
				in.Config.Thresholds,
				sc,
			); ok {
				ps.PeriodScore = dailyFloatPtr(round2(score))
			}
		}
		periods[i] = ps
	}

	// 3. Merge scheduled_test_results + in-day manual latency samples.
	testTotal, testPass, testFail, testBalanceFail, latAvg, latP95 := mergeDailyLatencyTests(
		in.ScheduledTests[acc.ID],
		in.ManualSamples[acc.ID],
		in.DayStart,
		in.DayEnd,
	)

	dayTotalCacheInput := dayUsage.totalCacheInputTokens()
	dayTPSEff, dayTPSAvg, dayTPSP50, dayTPSSamples, dayTPSSrc := dayUsage.resolveTPS()
	dayTPSOut := dayUsage.tpsOutputTokens
	dayTPSMs := dayUsage.tpsDecodeMs
	if dayTPSSrc == telemetry.TPSSourceE2EFallback {
		dayTPSOut = dayUsage.e2eTPSOutputTokens
		dayTPSMs = dayUsage.e2eTPSDurationMs
	}

	// Model-normalized TTFT & peer cache baselines for this account (v2).
	accModelRows := modelBaselines.ByAccount[acc.ID]
	modelRatio, hasModelRatio := ComputeAccountModelTTFTRatio(accModelRows, modelBaselines)
	peerCacheRef, hasPeerCache := ComputeAccountModelPeerCacheBaseline(accModelRows, modelBaselines)
	var modelRatioPtr *float64
	if hasModelRatio {
		r := round2(modelRatio)
		modelRatioPtr = &r
	}
	dayTTFTAvg := dayUsage.ttftAvg()
	dayTPSPenalty, dayTTFTPenalty := computeReportTPSAndTTFTPenalties(
		dayTPSSamples, dayTPSEff, dayTPSSrc, dayUsage.ttftSamples, dayTTFTAvg,
	)

	totals := DailyAccountTotals{
		TotalRequests:            dayTotalReqs,
		SuccessCount:             daySuccess,
		ErrorCount:               dayErrs.Total,
		ExemptErrorCount:         dayErrs.Exempt,
		ClientVisibleErrorCount:  dayErrs.Visible,
		RecoveredFailoverCount:   dayErrs.Recovered,
		TTFTAvgMs:                dayTTFTAvg,
		TTFTP50Ms:                dayUsage.ttftP50(),
		TTFTP95Ms:                dayUsage.ttftP95(),
		DurationP50Ms:            dayUsage.durP50(),
		DurationP95Ms:            dayUsage.durP95(),
		TestTotalCount:           testTotal,
		TestPassCount:            testPass,
		TestFailCount:            testFail,
		TestBalanceFailCount:     testBalanceFail,
		LatencyMsAvg:             latAvg,
		LatencyMsP95:             latP95,
		CacheHitRatePct:          telemetry.ComputeCacheHitRatePct(dayUsage.cacheReadTokens, dayTotalCacheInput),
		CacheEligibleHitRatePct:  telemetry.ComputeCacheHitRatePct(dayUsage.cacheReadTokens, dayUsage.cacheEligibleInput),
		InputTokens:              dayUsage.inputTokens,
		CacheReadTokens:          dayUsage.cacheReadTokens,
		CacheCreationTokens:      dayUsage.cacheCreationTokens,
		CacheTotalInputTokens:    dayTotalCacheInput,
		CacheEligibleRequests:    dayUsage.cacheEligibleReqs,
		CacheEligibleInputTokens: dayUsage.cacheEligibleInput,
		OutputTokens:             dayUsage.outputTokens,
		TPSSampleCount:           dayTPSSamples,
		TPSAvg:                   dayTPSAvg,
		TPSP50:                   dayTPSP50,
		TPSEffective:             dayTPSEff,
		TPSSource:                dayTPSSrc,
		TPSOutputTokens:          dayTPSOut,
		TPSDecodeMs:              dayTPSMs,
		TPSPenalty:               round2(dayTPSPenalty),
		TTFTPenalty:              round2(dayTTFTPenalty),
		ModelTTFTRatio:           modelRatioPtr,
	}
	if dayTotalReqs > 0 {
		totals.AvailabilityPct = dailyFloatPtr(round2(float64(daySuccess) / float64(dayTotalReqs) * 100.0))
		if in.OpsMonitoringEnabled {
			totals.ErrorRatePct = dailyFloatPtr(round2(float64(dayErrs.Total) / float64(dayTotalReqs) * 100.0))
			totals.HardErrorRatePct = dailyFloatPtr(round2(float64(dayErrs.HardCount()) / float64(dayTotalReqs) * 100.0))
			totals.FailoverBleedRatePct = dailyFloatPtr(round2(float64(dayErrs.Recovered) / float64(dayTotalReqs) * 100.0))
		}
	}
	if testTotal > 0 {
		totals.TestPassRatePct = dailyFloatPtr(round2(float64(testPass) / float64(testTotal) * 100.0))
	}

	// 4. Compute 24h & 4-period stability metrics.
	stability := computeDailyStability(hourly, periods)

	// 5. Compute composite DailyScore v2 (model-normalized TTFT, model-aware cache, EB stability, TPS guardrail).
	persistentErr := isPersistentErrorStatus(acc, totals, hourly, now)
	computedScore, hasScore := computeDailyCompositeScore(
		dayTotalReqs,
		dayErrs,
		dayUsage,
		totals,
		stability,
		in.OpsMonitoringEnabled,
		in.Config.Thresholds,
		sc,
		persistentErr,
		modelRatio,
		hasModelRatio,
		peerCacheRef,
		hasPeerCache,
	)

	// Determine whether peak hours have elapsed yet on partial days so morning snapshots
	// do not unfairly lock out high-volume channels from ConfidenceHigh.
	peakWindowElapsed := true
	if isPartialDay {
		if loc, locErr := time.LoadLocation(tz); locErr == nil {
			localHour := now.In(loc).Hour()
			if localHour < 13 {
				peakWindowElapsed = false
			}
		}
	}

	// 6. Recharge recommendation decision tree (strict C0 -> C5, v2 calibrated).
	rec, keepScore := evaluateRechargeDecision(
		acc,
		totals,
		dayErrs,
		periods,
		stability,
		computedScore,
		hasScore,
		in.OpsMonitoringEnabled,
		in.Config.Thresholds,
		sc,
		persistentErr,
		modelRatio,
		hasModelRatio,
		peakWindowElapsed,
	)

	var dailyScorePtr *float64
	if keepScore && hasScore {
		s := round2(computedScore)
		dailyScorePtr = &s
	}

	grade := dailyGradeFromScore(dailyScorePtr)
	rec.Grade = grade

	// 7. MECE Anomaly Attribution & Chinese operator summary.
	attribution := buildDailyAnomalyAttribution(acc, totals, dayErrs, periods, hourly, stability, rec)

	reportStatus := acc.Status
	if acc.IsDeleted {
		reportStatus = "deleted"
	}

	return DailyAccountReport{
		AccountID:              acc.ID,
		Name:                   acc.Name,
		Platform:               acc.Platform,
		Type:                   acc.Type,
		Status:                 reportStatus,
		IsDeleted:              acc.IsDeleted,
		CurrentPriority:        acc.Priority,
		DailyScore:             dailyScorePtr,
		DailyGrade:             grade,
		RechargeRecommendation: rec,
		Totals:                 totals,
		Stability:              stability,
		Periods:                periods,
		Hourly:                 hourly,
		AnomalyAttribution:     attribution,
	}, periodTTFTWeights, periodTPSOut, periodTPSMs
}

func mergeDailyLatencyTests(
	st ScheduledTestAggRow,
	manual []ManualLatencySample,
	dayStart, dayEnd time.Time,
) (total, pass, fail, balanceFail int64, avgMs, p95Ms *int64) {
	total = st.WindowTotalCount
	pass = st.WindowSuccessCount
	fail = st.WindowFailCount
	balanceFail = st.WindowBalanceFailCount

	var manualSuccessLatencies []int64
	for _, s := range manual {
		if !s.TestedAt.IsZero() && (s.TestedAt.Before(dayStart) || !s.TestedAt.Before(dayEnd)) {
			continue
		}
		isSucc := strings.EqualFold(strings.TrimSpace(s.Status), "success")
		total++
		if isSucc {
			pass++
			if s.LatencyMs > 0 {
				manualSuccessLatencies = append(manualSuccessLatencies, s.LatencyMs)
			}
		} else {
			fail++
			if telemetry.IsBalanceInsufficientMessage(s.ErrorMessage) {
				balanceFail++
			}
		}
	}

	if len(manualSuccessLatencies) == 0 {
		return total, pass, fail, balanceFail, st.AvgLatencyMs, st.P95LatencyMs
	}

	// Compute manual latency stats.
	var mSum int64
	for _, v := range manualSuccessLatencies {
		mSum += v
	}
	mAvg := int64(math.Round(float64(mSum) / float64(len(manualSuccessLatencies))))
	mP95 := percentileInt64Unsorted(manualSuccessLatencies, 0.95)

	if st.AvgLatencyMs == nil || st.WindowSuccessCount <= 0 {
		return total, pass, fail, balanceFail, dailyInt64Ptr(mAvg), dailyInt64Ptr(mP95)
	}

	// Blend scheduled-test and manual latency stats.
	totalSuccW := st.WindowSuccessCount + int64(len(manualSuccessLatencies))
	blendedAvg := int64(math.Round(
		(float64(*st.AvgLatencyMs)*float64(st.WindowSuccessCount) + float64(mSum)) / float64(totalSuccW),
	))

	// For P95, collect scheduled recent samples if available, else conservative max of P95s.
	var combined []int64
	for _, rs := range st.RecentSamples {
		if strings.EqualFold(strings.TrimSpace(rs.Status), "success") && rs.LatencyMs > 0 {
			combined = append(combined, rs.LatencyMs)
		}
	}
	var blendedP95 int64
	if int64(len(combined)) == st.WindowSuccessCount && len(combined) > 0 {
		combined = append(combined, manualSuccessLatencies...)
		blendedP95 = percentileInt64Unsorted(combined, 0.95)
	} else if st.P95LatencyMs != nil {
		blendedP95 = *st.P95LatencyMs
		if mP95 > blendedP95 {
			blendedP95 = mP95
		}
	} else {
		blendedP95 = mP95
	}

	return total, pass, fail, balanceFail, dailyInt64Ptr(blendedAvg), dailyInt64Ptr(blendedP95)
}

func computeDailyStability(hourly []HourlyAccountBucket, periods []PeriodStats) DailyStabilityMetrics {
	var st DailyStabilityMetrics

	var qualifiedHours int
	var qualifiedHealthy int
	var qualifiedWeightSum float64
	var qualifiedSmoothPassSum float64
	var activeWeightSum float64
	var activeSmoothPassSum float64

	var worstHourIdx = -1
	var worstHourScore = 101.0
	var worstHourErrRate = -1.0
	var worstHourErrCnt int64 = -1

	// Prefer hours with >= 3 requests for worst-hour selection; fall back to >= 1 if none.
	hasQualified := false
	for _, hb := range hourly {
		if hb.TotalRequests >= 3 {
			hasQualified = true
			break
		}
	}

	for _, hb := range hourly {
		if hb.TotalRequests <= 0 {
			continue
		}
		st.ActiveHours++
		score := 100.0
		if hb.HourScore != nil {
			score = *hb.HourScore
		}
		switch {
		case score >= 75.0:
			st.HealthyHours++
		case score >= 50.0:
			st.DegradedHours++
		default:
			st.UnhealthyHours++
		}

		hourW := math.Sqrt(float64(hb.TotalRequests))
		var smoothCredit float64
		switch {
		case score >= 75.0:
			smoothCredit = 1.0
		case score >= 40.0:
			// Continuous smooth credit over [40..75] eliminates cliff drops on sparse noisy hours.
			smoothCredit = (score - 40.0) / 35.0
		default:
			smoothCredit = 0.0
		}
		activeWeightSum += hourW
		activeSmoothPassSum += hourW * smoothCredit

		if hb.TotalRequests >= 3 {
			qualifiedHours++
			qualifiedWeightSum += hourW
			qualifiedSmoothPassSum += hourW * smoothCredit
			if score >= 75.0 {
				qualifiedHealthy++
			}
		}

		eligibleWorst := (!hasQualified && hb.TotalRequests > 0) || hb.TotalRequests >= 3
		if eligibleWorst {
			errRate := 0.0
			if hb.ErrorRatePct != nil {
				errRate = *hb.ErrorRatePct
			}
			if worstHourIdx == -1 ||
				score < worstHourScore-1e-6 ||
				(math.Abs(score-worstHourScore) <= 1e-6 && errRate > worstHourErrRate) ||
				(math.Abs(score-worstHourScore) <= 1e-6 && math.Abs(errRate-worstHourErrRate) <= 1e-6 && hb.ErrorCount > worstHourErrCnt) {
				worstHourIdx = hb.Hour
				worstHourScore = score
				worstHourErrRate = errRate
				worstHourErrCnt = hb.ErrorCount
			}
		}
	}

	if qualifiedHours > 0 {
		st.HourlyPassRatio = round4(float64(qualifiedHealthy) / float64(qualifiedHours))
	} else if st.ActiveHours > 0 {
		st.HourlyPassRatio = round4(float64(st.HealthyHours) / float64(st.ActiveHours))
	}

	if worstHourIdx >= 0 {
		h := worstHourIdx
		st.WorstHour = &h
		st.WorstHourErrorRatePct = hourly[worstHourIdx].ErrorRatePct
	}

	// 4-period stability analysis (valid period: TotalRequests >= 5).
	var validScores []float64
	var offpeakScoreSum float64
	var offpeakWeight int64
	var hasPeak bool
	var minPeakScore = 101.0
	var anyPeakBelow65 bool

	var worstPeriod string
	var worstPeriodScore = 101.0
	var fallbackWorstPeriod string
	var fallbackWorstScore = 101.0

	for i, ps := range periods {
		if ps.PeriodScore == nil || ps.TotalRequests <= 0 {
			continue
		}
		score := *ps.PeriodScore
		if fallbackWorstPeriod == "" || score < fallbackWorstScore {
			fallbackWorstPeriod = ps.Period
			fallbackWorstScore = score
		}
		if ps.TotalRequests < 5 {
			continue
		}
		validScores = append(validScores, score)
		if worstPeriod == "" || score < worstPeriodScore {
			worstPeriod = ps.Period
			worstPeriodScore = score
		}
		if dailyPeriods[i].IsPeak {
			if !hasPeak || score < minPeakScore {
				minPeakScore = score
				hasPeak = true
			}
			if score < 65.0 {
				anyPeakBelow65 = true
			}
		} else {
			offpeakScoreSum += score * float64(ps.TotalRequests)
			offpeakWeight += ps.TotalRequests
		}
	}

	if worstPeriod != "" {
		st.WorstPeriod = worstPeriod
	} else {
		st.WorstPeriod = fallbackWorstPeriod
	}

	if offpeakWeight > 0 && hasPeak {
		offpeakAvg := offpeakScoreSum / float64(offpeakWeight)
		st.PeakDropScore = round2(math.Max(0, offpeakAvg-minPeakScore))
	}
	st.PeakHourDegradation = st.PeakDropScore >= 15.0 || anyPeakBelow65

	if len(validScores) >= 2 {
		mean := 0.0
		for _, v := range validScores {
			mean += v
		}
		mean /= float64(len(validScores))
		varSq := 0.0
		for _, v := range validScores {
			d := v - mean
			varSq += d * d
		}
		std := math.Sqrt(varSq / float64(len(validScores)))
		st.PeriodCV = round4(std / math.Max(mean, 1.0))
	}

	if st.ActiveHours > 0 {
		smoothPassRatio := st.HourlyPassRatio
		if qualifiedWeightSum > 0 {
			smoothPassRatio = qualifiedSmoothPassSum / qualifiedWeightSum
		} else if activeWeightSum > 0 {
			smoothPassRatio = activeSmoothPassSum / activeWeightSum
		}
		sTod := clampFloat(100.0*smoothPassRatio-0.60*st.PeakDropScore-50.0*st.PeriodCV, 0, 100)
		st.StabilityScore = round2(sTod)
	}

	return st
}

// dailyProbeDelayBounds resolves end-to-end latency thresholds for scheduled/manual
// probe tests in daily & period evaluation. Because scheduled tests measure full
// completion duration (including reasoning models that routinely take 15-30s), we align
// the bounds with the higher of configured latency and end-to-end duration thresholds.
func dailyProbeDelayBounds(lat telemetry.ScoringLatencyCfg) (float64, float64) {
	good := positiveIntOrDefault(lat.GoodMs, 5000)
	durGood := positiveIntOrDefault(lat.DurationGoodMs, 20000)
	if durGood > good {
		good = durGood
	}
	warn := positiveIntOrDefault(lat.WarnMs, 18000)
	durWarn := positiveIntOrDefault(lat.DurationWarnMs, 60000)
	if durWarn > warn {
		warn = durWarn
	}
	if warn <= good {
		warn = good * 3
	}
	return float64(good), float64(warn)
}

func computeDailyCompositeScore(
	totalReqs int64,
	errs dailyErrorCounts,
	usage weightedLatencyAgg,
	totals DailyAccountTotals,
	stability DailyStabilityMetrics,
	opsEnabled bool,
	thresholds telemetry.Thresholds,
	sc telemetry.ScoringConfig,
	persistentErr bool,
	modelTTFTRatio float64,
	hasModelRatio bool,
	peerCacheRef float64,
	hasPeerCache bool,
) (float64, bool) {
	// Online-first scheduled test coverage factor:
	// - When online traffic >= 50, synthetic tests taper to 0% weight (eliminates cross-group test bias).
	// - Below 50 requests, tapers smoothly so cold-start channels still benefit from probe liveness.
	fCov := 0.0
	probeAvail := false
	probeScore := 0.0
	effTestTotal, effTestPassRate := effectiveNonBalanceTestStats(
		totals.TestTotalCount, totals.TestPassCount, totals.TestBalanceFailCount,
		sc.Reliability.EffectiveExemptNonUpstream(),
	)
	if effTestTotal > 0 {
		probeAvail = true
		onlineTaper := 1.0
		if totalReqs >= 50 {
			onlineTaper = 0.0
		} else if totalReqs > 0 {
			onlineTaper = 1.0 - float64(totalReqs)/50.0
		}
		fCov = math.Min(1.0, float64(effTestTotal)/4.0) * onlineTaper
		passRatio := float64(totals.TestPassCount) / float64(effTestTotal)
		if passRatio > 1.0 {
			passRatio = 1.0
		}
		if totals.LatencyMsAvg != nil && *totals.LatencyMsAvg > 0 {
			probeGood, probeWarn := dailyProbeDelayBounds(sc.Latency)
			latScore := dailyDelayKernel(
				float64(*totals.LatencyMsAvg),
				probeGood,
				probeWarn,
			)
			probeScore = latScore * passRatio
		} else {
			probeScore = 0.0
		}
	}

	// Base 5-pillar weights: rel 0.40, ttft 0.20, latency/probe 0.10, jitter 0.10, period-stability 0.20,
	// plus optional model-aware cache efficiency (0.10) when peer models actually exhibit caching (>=30%).
	wProbeBase := 0.10 * fCov
	deltaW := 0.10 - wProbeBase

	var wSum, scoreSum float64

	// 1. Reliability
	if opsEnabled && totalReqs > 0 {
		rSev := dailySeverityPenaltyRate(totalReqs, errs, sc.Reliability)
		sRel := dailyReliabilityScore(rSev, thresholds.ErrorRateGoodPct/100.0, thresholds.ErrorRateWarnPct/100.0)
		wRel := 0.40 + 0.25*deltaW
		scoreSum += wRel * sRel
		wSum += wRel
	}

	// 2. Model-Normalized TTFT (70% peer-relative + 30% absolute guard when peer baseline exists;
	//    never allows slow peers to inflate TTFT score once daily TTFT Avg exceeds 10s).
	if sTTFT, ok := computeReportTTFTScore(usage, thresholds, modelTTFTRatio, hasModelRatio, totals.TTFTPenalty); ok {
		wTTFT := 0.20 + 0.35*deltaW
		scoreSum += wTTFT * sTTFT
		wSum += wTTFT
	}

	// 3a. Cold-start scheduled test LatencyMS
	if probeAvail && wProbeBase > 0 {
		scoreSum += wProbeBase * probeScore
		wSum += wProbeBase
	}

	// 3b. Duration fallback
	if sDur, ok := dailyDurationScore(usage, sc.Latency); ok && deltaW > 0 {
		wDur := 0.40 * deltaW
		scoreSum += wDur * sDur
		wSum += wDur
	}

	// 4. Jitter / Tail Stability
	if sJitter, ok := dailyJitterScore(usage); ok {
		wJitter := 0.10
		scoreSum += wJitter * sJitter
		wSum += wJitter
	}

	// 5. 4-Period Traffic-Weighted Stability S_tod
	if stability.ActiveHours > 0 {
		wTod := 0.20
		scoreSum += wTod * stability.StabilityScore
		wSum += wTod
	}

	// 6. Model-Aware Prompt Cache Efficiency (10%, strictly decoupled from realtime dimension toggles;
	//    activates ONLY when model peers demonstrate caching >= 30% and account has eligible volume).
	if hasPeerCache && peerCacheRef >= 30.0 &&
		totals.CacheEligibleRequests >= 10 && totals.CacheEligibleInputTokens >= 50000 {
		effRate := totals.CacheEligibleHitRatePct
		if effRate == nil {
			effRate = totals.CacheHitRatePct
		}
		if effRate != nil {
			cGood := math.Min(90.0, math.Max(peerCacheRef, 40.0))
			cWarn := math.Min(cGood*0.80, math.Max(cGood-15.0, 20.0))
			sCache := engCacheRateScore(*effRate, cGood, cWarn)
			scoreSum += 0.10 * sCache
			wSum += 0.10
		}
	}

	if wSum <= 0 {
		if persistentErr {
			return 0.0, true
		}
		return 0.0, false
	}

	dayScore := clampFloat(scoreSum/wSum-totals.TPSPenalty-totals.TTFTPenalty, 0, 100)

	// Daily severe hard-cap guardrails.
	availPct := 100.0
	if totals.AvailabilityPct != nil {
		availPct = *totals.AvailabilityPct
	}
	if isSevereAuthFailure(errs.Auth, totalReqs, availPct) {
		dayScore = math.Min(dayScore, 35.0)
	}
	if persistentErr {
		dayScore = math.Min(dayScore, 25.0)
	}
	if totalReqs > 0 && effTestTotal >= 2 && effTestPassRate != nil && *effTestPassRate < 50.0 && totals.SuccessCount < 20 {
		dayScore = math.Min(dayScore, 45.0)
	}

	return clampFloat(dayScore, 0, 100), true
}

func evaluateRechargeDecision(
	acc telemetry.AccountRuntimeRow,
	totals DailyAccountTotals,
	errs dailyErrorCounts,
	periods []PeriodStats,
	stability DailyStabilityMetrics,
	dayScore float64,
	hasScore bool,
	opsEnabled bool,
	thresholds telemetry.Thresholds,
	sc telemetry.ScoringConfig,
	persistentErr bool,
	modelTTFTRatio float64,
	hasModelRatio bool,
	peakWindowElapsed bool,
) (RechargeRecommendation, bool) {
	minDecisionReqs := sc.Daily.MinRequestsForDecision
	if minDecisionReqs <= 0 {
		minDecisionReqs = 20
	}
	strongTopupMinReqs := sc.Daily.StrongTopupMinRequests
	if strongTopupMinReqs <= 0 {
		strongTopupMinReqs = 80
	}
	peakMinReqs := sc.Daily.PeakMinRequests
	if peakMinReqs <= 0 {
		peakMinReqs = 15
	}

	volumeTier := dailyVolumeTier(totals.TotalRequests, minDecisionReqs, strongTopupMinReqs)

	// C0: Soft-deleted and manually disabled accounts are strictly excluded from recharge decisions.
	if acc.IsDeleted || strings.EqualFold(strings.TrimSpace(acc.Status), "deleted") {
		return RechargeRecommendation{
			Tier:       RechargeTierExcludedDisabled,
			Label:      "已删除不参评",
			Grade:      "NA",
			Confidence: "excluded",
			VolumeTier: volumeTier,
			Reasons:    []string{"账号已软删除，历史流量计入全池对账，但不参与日级充值评估"},
		}, false
	}
	if strings.EqualFold(strings.TrimSpace(acc.Status), "disabled") {
		return RechargeRecommendation{
			Tier:       RechargeTierExcludedDisabled,
			Label:      "已停用不参评",
			Grade:      "NA",
			Confidence: "excluded",
			VolumeTier: volumeTier,
			Reasons:    []string{"账号处于手动停用状态，不参与日级充值评估"},
		}, false
	}

	afternoon := periods[2]
	evening := periods[3]
	// High-volume channels (>=300 reqs across >=3 active hours) or morning partial-day snapshots
	// before peak hours start qualify for ConfidenceHigh without false medium-confidence blocking.
	hasPeakCoverage := afternoon.TotalRequests >= int64(peakMinReqs) ||
		evening.TotalRequests >= int64(peakMinReqs) ||
		!peakWindowElapsed ||
		(totals.TotalRequests >= 300 && stability.ActiveHours >= 3)

	confidence := computeDailyConfidence(
		totals.TotalRequests,
		totals.TestTotalCount,
		opsEnabled,
		minDecisionReqs,
		strongTopupMinReqs,
		hasPeakCoverage,
	)

	availPct := 100.0
	if totals.AvailabilityPct != nil {
		availPct = *totals.AvailabilityPct
	}
	errRatePct := 0.0
	if totals.ErrorRatePct != nil {
		errRatePct = *totals.ErrorRatePct
	}
	hardErrRatePct := 0.0
	if totals.HardErrorRatePct != nil {
		hardErrRatePct = *totals.HardErrorRatePct
	}
	bleedRatePct := 0.0
	if totals.FailoverBleedRatePct != nil {
		bleedRatePct = *totals.FailoverBleedRatePct
	}

	// TPS recharge redlines (v2: <25 blocks strong_topup, <18 triggers reduce_observe).
	tpsBlocksStrong := totals.TPSSampleCount >= dailyTPSMinDecisionSamp &&
		totals.TPSEffective != nil && *totals.TPSEffective < dailyTPSBlockStrongTopup
	tpsSevereReduce := totals.TPSSampleCount >= dailyTPSMinDecisionSamp &&
		totals.TPSEffective != nil && *totals.TPSEffective < dailyTPSReduceObserve

	// C1: Stop Top-up red lines (Section 5.4).
	stopReasons := make([]string, 0, 4)
	if persistentErr {
		stopReasons = append(stopReasons, "账号持续处于异常状态（status=error）且未恢复")
	}
	if isSevereAuthFailure(errs.Auth, totals.TotalRequests, availPct) {
		stopReasons = append(stopReasons, fmt.Sprintf("当日触发 %d 次鉴权失败（401/403），存在凭证失效或封号风险", errs.Auth))
	}
	if confidence != ConfidenceInsufficientData {
		eveningSevereCollapse := (evening.TotalRequests >= int64(peakMinReqs) || (evening.TotalRequests >= 5 && evening.SharePct >= 20.0)) &&
			evening.PeriodScore != nil && *evening.PeriodScore < 45.0 &&
			evening.HardErrorRatePct != nil && *evening.HardErrorRatePct >= 15.0
		if eveningSevereCollapse {
			stopReasons = append(stopReasons, fmt.Sprintf("晚间高峰 (18-24) 严重崩盘（得分 %.1f，硬错率 %.1f%%）", *evening.PeriodScore, *evening.HardErrorRatePct))
		}
		if hasScore && dayScore < 50.0 {
			stopReasons = append(stopReasons, fmt.Sprintf("日级综合得分过低（%.1f < 50）", dayScore))
		}
		if opsEnabled && errRatePct >= 15.0 {
			stopReasons = append(stopReasons, fmt.Sprintf("真实上游错误率过高（%.1f%% >= 15%%）", errRatePct))
		}
		if totals.TotalRequests > 0 && availPct < 85.0 {
			stopReasons = append(stopReasons, fmt.Sprintf("当日可用率过低（%.1f%% < 85%%）", availPct))
		}
		effTestTotal, effTestPassRate := effectiveNonBalanceTestStats(
			totals.TestTotalCount, totals.TestPassCount, totals.TestBalanceFailCount,
			sc.Reliability.EffectiveExemptNonUpstream(),
		)
		if effTestTotal >= 2 && effTestPassRate != nil && *effTestPassRate < 50.0 && totals.SuccessCount < 20 {
			stopReasons = append(stopReasons, fmt.Sprintf("定时测速通过率过低（%.0f%%，%d/%d）且在线成功数不足", *effTestPassRate, totals.TestPassCount, effTestTotal))
		}
	}

	if len(stopReasons) > 0 {
		if totals.FailoverBleedRatePct != nil && bleedRatePct >= 3.0 {
			stopReasons = append(stopReasons, fmt.Sprintf("真实上游错误率 %.1f%%，其中 %.1f%% 被 Failover 切流掩盖", errRatePct, bleedRatePct))
		}
		return RechargeRecommendation{
			Tier:       RechargeTierStopTopup,
			Label:      "建议停充",
			Confidence: confidence,
			VolumeTier: volumeTier,
			Reasons:    stopReasons,
		}, hasScore
	}

	// C2: Insufficient Data (independent neutral tier to protect unused/low-traffic backup channels).
	if confidence == ConfidenceInsufficientData {
		insuffReasons := make([]string, 0, 2)
		balNote := formatBalanceFailSuffix(totals.TestBalanceFailCount)
		if totals.TestTotalCount > 0 && totals.TestPassRatePct != nil && *totals.TestPassRatePct < 50.0 {
			insuffReasons = append(insuffReasons, fmt.Sprintf(
				"当日在线流量不足（仅 %d 次，低于评估门槛 %d 次），保持中性不参评；另检测到定时测速通过率偏低（%.0f%%，%d/%d%s），请核查测速模型配置或通道状态",
				totals.TotalRequests, minDecisionReqs, *totals.TestPassRatePct, totals.TestPassCount, totals.TestTotalCount, balNote,
			))
		} else if totals.TestTotalCount > 0 {
			insuffReasons = append(insuffReasons, fmt.Sprintf(
				"当日在线流量不足（仅 %d 次，低于评估门槛 %d 次），保持中性不参评（定时测速通过 %d/%d%s 仅供参考）",
				totals.TotalRequests, minDecisionReqs, totals.TestPassCount, totals.TestTotalCount, balNote,
			))
		} else {
			insuffReasons = append(insuffReasons, fmt.Sprintf(
				"当日请求仅 %d 次（低于评估门槛 %d 次），保持中性不误判",
				totals.TotalRequests, minDecisionReqs,
			))
		}
		return RechargeRecommendation{
			Tier:       RechargeTierInsufficientData,
			Label:      "样本不足暂不评估",
			Grade:      "NA",
			Confidence: ConfidenceInsufficientData,
			VolumeTier: volumeTier,
			Reasons:    insuffReasons,
		}, false
	}

	eveningPeakVeto := evening.TotalRequests >= 5 && evening.PeriodScore != nil && *evening.PeriodScore < 60.0

	// C3: Strong Top-up (v2: model-relative TTFT gate + absolute TTFT Avg <= 10s + TPS >= 25 guardrail).
	strongTopupTTFTMs := dailyStrongTopupTTFTMs(thresholds)
	ttftOK := totals.TTFTP95Ms == nil || *totals.TTFTP95Ms <= strongTopupTTFTMs
	if hasModelRatio {
		ttftOK = modelTTFTRatio <= 1.35
	}
	ttftAvgBlocksStrong := totals.TTFTPenalty > 0
	if confidence == ConfidenceHigh &&
		hasScore && dayScore >= 85.0 &&
		hardErrRatePct <= 1.5 &&
		errRatePct <= 3.0 &&
		errs.Auth == 0 &&
		ttftOK &&
		!ttftAvgBlocksStrong &&
		!tpsBlocksStrong &&
		!stability.PeakHourDegradation &&
		stability.StabilityScore >= 80.0 &&
		!eveningPeakVeto {
		reasons := []string{
			fmt.Sprintf("日级综合得分 %.1f，全天及高峰时段表现优异（时段稳定分 %.1f）", dayScore, stability.StabilityScore),
			fmt.Sprintf("吞吐充分（%d 次请求），真实错率 %.2f%% / 硬错率 %.2f%%", totals.TotalRequests, errRatePct, hardErrRatePct),
		}
		if totals.TTFTP95Ms != nil {
			if hasModelRatio {
				reasons = append(reasons, fmt.Sprintf("首字响应 P95 %dms（同模型比值 %.2fx），体感流畅", *totals.TTFTP95Ms, modelTTFTRatio))
			} else {
				reasons = append(reasons, fmt.Sprintf("首字响应 P95 %dms，体感流畅", *totals.TTFTP95Ms))
			}
		}
		return RechargeRecommendation{
			Tier:       RechargeTierStrongTopup,
			Label:      "强烈推荐加仓",
			Confidence: confidence,
			VolumeTier: volumeTier,
			Reasons:    reasons,
		}, true
	}

	// C4: Maintain (eliminates false stability cliff on >=80 high-score channels; enforces TPS >= 18).
	isolatedAuthOK := errs.Auth == 0 || (totals.TotalRequests >= 50 && float64(errs.Auth)*100.0/float64(totals.TotalRequests) < 0.5 && availPct >= 98.0)
	stabilityOKForMaintain := stability.StabilityScore >= 65.0 || (dayScore >= 80.0 && errRatePct <= 4.0)
	if (confidence == ConfidenceHigh || confidence == ConfidenceMedium) &&
		hasScore && dayScore >= 70.0 &&
		errRatePct <= 6.0 &&
		bleedRatePct < 5.0 &&
		isolatedAuthOK &&
		!tpsSevereReduce &&
		stabilityOKForMaintain &&
		!eveningPeakVeto {
		reasons := []string{
			fmt.Sprintf("日级综合得分 %.1f，整体运行稳定（错误率 %.2f%%）", dayScore, errRatePct),
		}
		if ttftAvgBlocksStrong && totals.TTFTAvgMs != nil {
			reasons = append(reasons, fmt.Sprintf("当日首字 TTFT 均值 %.1fs 超过 10s 红线（已强制扣分 -%.1f），暂不建议加仓", float64(*totals.TTFTAvgMs)/1000.0, totals.TTFTPenalty))
		} else if tpsBlocksStrong && totals.TPSEffective != nil {
			reasons = append(reasons, fmt.Sprintf("输出吞吐偏低（%.1f TPS < 25），暂不建议加仓，维持观察", *totals.TPSEffective))
		} else if errs.Auth > 0 {
			reasons = append(reasons, fmt.Sprintf("当日存在 %d 次偶发 401/403（占比 %.2f%%，整体可用率 %.2f%%），建议顺手核查", errs.Auth, float64(errs.Auth)*100.0/float64(totals.TotalRequests), availPct))
		} else if confidence == ConfidenceMedium {
			reasons = append(reasons, fmt.Sprintf("当前样本置信度为中等（请求 %d 次，需达到 %d 次且覆盖高峰方可进入强烈加仓）", totals.TotalRequests, strongTopupMinReqs))
		} else if !ttftOK && totals.TTFTP95Ms != nil {
			reasons = append(reasons, fmt.Sprintf("首字 P95 为 %dms（略高于 %dms 推荐加仓线），建议维持当前配额", *totals.TTFTP95Ms, strongTopupTTFTMs))
		} else if stability.PeakHourDegradation {
			reasons = append(reasons, fmt.Sprintf("高峰期存在一定波动（跌落 %.1f 分），暂维持观察", stability.PeakDropScore))
		}
		return RechargeRecommendation{
			Tier:       RechargeTierMaintain,
			Label:      "正常维持",
			Confidence: confidence,
			VolumeTier: volumeTier,
			Reasons:    reasons,
		}, true
	}

	// C5: Reduce & Observe.
	obsReasons := make([]string, 0, 6)
	if eveningPeakVeto {
		obsReasons = append(obsReasons, fmt.Sprintf("晚间高峰 (18-24) 得分 %.1f（< 60），触发一票降档", *evening.PeriodScore))
	}
	if totals.TTFTPenalty > 0 && totals.TTFTAvgMs != nil {
		obsReasons = append(obsReasons, fmt.Sprintf("当日首字 TTFT 均值 %.1fs 超过 10s 红线（已强制扣分 -%.1f），建议降额观察", float64(*totals.TTFTAvgMs)/1000.0, totals.TTFTPenalty))
	}
	if tpsSevereReduce && totals.TPSEffective != nil {
		obsReasons = append(obsReasons, fmt.Sprintf("输出吞吐严重偏低（%.1f TPS < 18），建议降额观察", *totals.TPSEffective))
	}
	if hasScore && dayScore < 70.0 {
		obsReasons = append(obsReasons, fmt.Sprintf("日级综合得分偏低（%.1f），建议降额观察", dayScore))
	}
	if errs.Auth > 0 {
		obsReasons = append(obsReasons, fmt.Sprintf("当日存在 %d 次鉴权错误（401/403），需核查凭证状态", errs.Auth))
	}
	if opsEnabled && errRatePct > 6.0 {
		obsReasons = append(obsReasons, fmt.Sprintf("真实上游错误率偏高（%.1f%%）", errRatePct))
	}
	if opsEnabled && bleedRatePct >= 3.0 {
		obsReasons = append(obsReasons, fmt.Sprintf("存在 Failover 隐性失血：真实错率 %.1f%% 中 %.1f%% 被切流掩盖", errRatePct, bleedRatePct))
	}
	if stability.PeakHourDegradation && !eveningPeakVeto {
		obsReasons = append(obsReasons, fmt.Sprintf("高峰时段出现明显劣化（跌落 %.1f 分，时段稳定分 %.1f）", stability.PeakDropScore, stability.StabilityScore))
	}
	if !opsEnabled {
		obsReasons = append(obsReasons, "Sub2API Ops 监控未开启，错误率数据缺失，仅作观察参考")
	}
	if len(obsReasons) == 0 {
		obsReasons = append(obsReasons, fmt.Sprintf("综合稳定性或样本置信度（%s）未达正常维持门槛，建议降额观察", confidence))
	}

	return RechargeRecommendation{
		Tier:       RechargeTierReduceObserve,
		Label:      "降额观察",
		Confidence: confidence,
		VolumeTier: volumeTier,
		Reasons:    obsReasons,
	}, hasScore
}

func computeDailyConfidence(
	totalReqs int64,
	_ int64,
	opsEnabled bool,
	minDecisionReqs int,
	strongTopupMinReqs int,
	hasPeakCoverage bool,
) string {
	// Scheduled probe tests are auxiliary signals and must NEVER bypass the online traffic
	// threshold to grade an idle/low-traffic account D or trigger stop_topup.
	if totalReqs < int64(minDecisionReqs) {
		return ConfidenceInsufficientData
	}
	if !opsEnabled {
		return ConfidenceLow
	}
	if totalReqs >= int64(strongTopupMinReqs) && hasPeakCoverage {
		return ConfidenceHigh
	}
	return ConfidenceMedium
}

func dailyVolumeTier(totalReqs int64, minDecisionReqs, strongTopupMinReqs int) string {
	switch {
	case totalReqs >= 1000:
		return VolumeTierCoreHigh
	case totalReqs >= int64(strongTopupMinReqs):
		return VolumeTierRegular
	case totalReqs >= int64(minDecisionReqs):
		return VolumeTierPilot
	default:
		return VolumeTierMinimal
	}
}

func isPersistentErrorStatus(
	acc telemetry.AccountRuntimeRow,
	totals DailyAccountTotals,
	hourly []HourlyAccountBucket,
	now time.Time,
) bool {
	if !strings.EqualFold(strings.TrimSpace(acc.Status), "error") {
		return false
	}
	if totals.SuccessCount == 0 {
		return true
	}
	if acc.LastUsedAt == nil || now.Sub(*acc.LastUsedAt) >= 2*time.Hour {
		return true
	}
	// Check if the latest non-empty hour has only errors and zero recovery.
	for h := len(hourly) - 1; h >= 0; h-- {
		if hourly[h].TotalRequests > 0 {
			return hourly[h].SuccessCount == 0 && hourly[h].ErrorCount > 0
		}
	}
	return true
}

func buildDailyAnomalyAttribution(
	acc telemetry.AccountRuntimeRow,
	totals DailyAccountTotals,
	errs dailyErrorCounts,
	periods []PeriodStats,
	hourly []HourlyAccountBucket,
	stability DailyStabilityMetrics,
	rec RechargeRecommendation,
) DailyAnomalyAttribution {
	primary := dailyTopErrorCategory(errs)
	burstHours := detectBurstHours(hourly, errs.Total)
	bleedMasked := totals.FailoverBleedRatePct != nil && *totals.FailoverBleedRatePct >= 3.0

	notes := make([]string, 0, 5)
	if bleedMasked && totals.ErrorRatePct != nil {
		notes = append(notes, fmt.Sprintf(
			"真实上游错误率 %.1f%%，其中 %.1f%% 被 Failover 切流掩盖（%d 次）",
			*totals.ErrorRatePct, *totals.FailoverBleedRatePct, totals.RecoveredFailoverCount,
		))
	}

	// Peak degradation attribution note.
	if stability.PeakHourDegradation || (periods[3].TotalRequests >= 5 && periods[3].PeriodScore != nil && *periods[3].PeriodScore < 60.0) {
		worstPeak := periods[3]
		if periods[2].PeriodScore != nil && (worstPeak.PeriodScore == nil || *periods[2].PeriodScore < *worstPeak.PeriodScore) {
			worstPeak = periods[2]
		}
		if worstPeak.PeriodScore != nil {
			vetoTag := ""
			if worstPeak.Period == periodEvening && *worstPeak.PeriodScore < 60.0 {
				vetoTag = "（触发一票降档）"
			}
			notes = append(notes, fmt.Sprintf(
				"%s 得分 %.1f，较非高峰跌落 %.1f 分%s",
				worstPeak.Label, *worstPeak.PeriodScore, stability.PeakDropScore, vetoTag,
			))
		}
	}

	// Top-2 error buckets note.
	topCats := topErrorCategories(errs, 2)
	if note := formatTopErrorCategoriesNote(topCats); note != "" {
		notes = append(notes, note)
	}

	// Scheduled test anomaly note.
	if totals.TestTotalCount > 0 && totals.TestPassRatePct != nil && *totals.TestPassRatePct < 80.0 {
		notes = append(notes, fmt.Sprintf(
			"定时测速通过率 %.0f%% (%d/%d)%s",
			*totals.TestPassRatePct, totals.TestPassCount, totals.TestTotalCount, formatBalanceFailSuffix(totals.TestBalanceFailCount),
		))
	}

	if len(burstHours) > 0 {
		notes = append(notes, "突发异常时段："+formatHourRanges(burstHours))
	}

	// Read-only low prompt cache hit rate informational note (strictly decoupled from DailyScore and RechargeRecommendation).
	if totals.CacheEligibleRequests >= 10 && totals.CacheEligibleInputTokens >= 50000 {
		effRate := totals.CacheEligibleHitRatePct
		if effRate == nil {
			effRate = totals.CacheHitRatePct
		}
		if effRate != nil {
			switch {
			case *effRate < 50.0:
				notes = append(notes, fmt.Sprintf(
					"当日可缓存长上下文请求命中率严重偏低（%.1f%% < 50%%），疑似上游未透传 Prompt Cache 或异常破缓存",
					*effRate,
				))
			case *effRate < 75.0:
				notes = append(notes, fmt.Sprintf(
					"当日可缓存长上下文请求命中率偏低观察（%.1f%% < 75%%），建议排查粘性会话与前缀稳定性",
					*effRate,
				))
			}
		}
	}

	// Read-only low output throughput (TPS) informational note (strictly decoupled from DailyScore and RechargeRecommendation).
	if totals.TPSSampleCount >= 3 && totals.TPSEffective != nil {
		tpsVal := *totals.TPSEffective
		switch {
		case tpsVal < 15.0:
			notes = append(notes, fmt.Sprintf(
				"当日输出吞吐速度严重偏低（%.1f TPS < 15，样本 %d 条），建议排查渠道限速或模型负载",
				tpsVal, totals.TPSSampleCount,
			))
		case tpsVal < 25.0:
			notes = append(notes, fmt.Sprintf(
				"当日输出吞吐速度偏低（%.1f TPS < 25，低于 30+ 正常基线，样本 %d 条）",
				tpsVal, totals.TPSSampleCount,
			))
		}
	}

	if errs.Exempt > 0 {
		notes = append(notes, fmt.Sprintf(
			"已自动豁免 %d 条非上游错误（余额不足/模型不支持/客户端参数错/内容策略拦截），不计入扣分",
			errs.Exempt,
		))
	}

	summary := buildChineseAnomalySummary(acc, totals, errs, periods, stability, burstHours, bleedMasked, rec, topCats)

	return DailyAnomalyAttribution{
		PrimaryCategory:     primary,
		ErrorAuthCount:      errs.Auth,
		ErrorTimeoutCount:   errs.Timeout,
		Error5xxCount:       errs.Err5xx,
		Error429Count:       errs.Err429,
		ErrorOther4xxCount:  errs.Other4xx,
		ErrorOtherCount:     errs.Other,
		ExemptErrorCount:    errs.Exempt,
		BurstHours:          burstHours,
		FailoverBleedMasked: bleedMasked,
		Summary:             summary,
		AttributionNotes:    notes,
	}
}

type errorCatCount struct {
	name     string
	count    int64
	priority int // lower = higher severity for deterministic tie-breaking
}

func topErrorCategories(e dailyErrorCounts, limit int) []errorCatCount {
	all := []errorCatCount{
		{name: "auth", count: e.Auth, priority: 1},
		{name: "timeout", count: e.Timeout, priority: 2},
		{name: "5xx", count: e.Err5xx, priority: 3},
		{name: "429", count: e.Err429, priority: 4},
		{name: "other", count: e.Other, priority: 5},
		{name: "4xx", count: e.Other4xx, priority: 6},
	}
	nonZero := make([]errorCatCount, 0, len(all))
	for _, item := range all {
		if item.count > 0 {
			nonZero = append(nonZero, item)
		}
	}
	sort.Slice(nonZero, func(i, j int) bool {
		if nonZero[i].count != nonZero[j].count {
			return nonZero[i].count > nonZero[j].count
		}
		return nonZero[i].priority < nonZero[j].priority
	})
	if len(nonZero) > limit {
		return nonZero[:limit]
	}
	return nonZero
}

func dailyTopErrorCategory(e dailyErrorCounts) string {
	top := topErrorCategories(e, 1)
	if len(top) == 0 {
		return ""
	}
	return top[0].name
}

func detectBurstHours(hourly []HourlyAccountBucket, totalErrors int64) []int {
	bursts := make([]int, 0)
	if totalErrors <= 0 {
		return bursts
	}
	var errorActiveHours int
	for _, hb := range hourly {
		if hb.ErrorCount > 0 {
			errorActiveHours++
		}
	}
	avgErr := float64(totalErrors) / math.Max(float64(errorActiveHours), 1.0)
	for _, hb := range hourly {
		if hb.ErrorCount < 3 {
			continue
		}
		highRate := hb.ErrorRatePct != nil && *hb.ErrorRatePct >= 10.0
		spikeVol := hb.ErrorCount >= 5 && float64(hb.ErrorCount) >= 2.0*avgErr
		if highRate || spikeVol {
			bursts = append(bursts, hb.Hour)
		}
	}
	return bursts
}

func formatHourRanges(hours []int) string {
	if len(hours) == 0 {
		return ""
	}
	parts := make([]string, 0)
	start := hours[0]
	prev := hours[0]
	for i := 1; i < len(hours); i++ {
		if hours[i] == prev+1 {
			prev = hours[i]
			continue
		}
		parts = append(parts, fmt.Sprintf("%02d:00-%02d:00", start, prev+1))
		start = hours[i]
		prev = hours[i]
	}
	parts = append(parts, fmt.Sprintf("%02d:00-%02d:00", start, prev+1))
	return strings.Join(parts, "、")
}

func formatBalanceFailSuffix(balFail int64) string {
	if balFail <= 0 {
		return ""
	}
	return fmt.Sprintf("（含余额不足 %d 次）", balFail)
}

func buildChineseAnomalySummary(
	acc telemetry.AccountRuntimeRow,
	totals DailyAccountTotals,
	errs dailyErrorCounts,
	periods []PeriodStats,
	stability DailyStabilityMetrics,
	burstHours []int,
	bleedMasked bool,
	rec RechargeRecommendation,
	topCats []errorCatCount,
) string {
	if acc.IsDeleted || strings.EqualFold(strings.TrimSpace(acc.Status), "deleted") {
		return "账号已软删除，历史流量计入全池对账，不参与评估"
	}
	if rec.Tier == RechargeTierExcludedDisabled {
		return "账号已手动停用，当日不参与质量评估"
	}
	if rec.Tier == RechargeTierInsufficientData {
		if totals.TestTotalCount > 0 && totals.TestPassRatePct != nil && *totals.TestPassRatePct < 50.0 {
			return fmt.Sprintf("当日请求仅 %d 次暂不评估；定时测速通过率 %.0f%% (%d/%d)%s，请核查测速配置", totals.TotalRequests, *totals.TestPassRatePct, totals.TestPassCount, totals.TestTotalCount, formatBalanceFailSuffix(totals.TestBalanceFailCount))
		}
		return fmt.Sprintf("当日请求仅 %d 次，样本不足暂不评估", totals.TotalRequests)
	}
	if strings.EqualFold(acc.Status, "error") && totals.SuccessCount == 0 {
		return "账号全天处于异常状态（status=error），无成功请求"
	}
	if errs.Total == 0 && !stability.PeakHourDegradation {
		if totals.TTFTP95Ms != nil {
			return fmt.Sprintf("全天零报错运行平稳，TTFT P95 %dms", *totals.TTFTP95Ms)
		}
		return "全天零报错，各时段运行平稳"
	}

	var b strings.Builder
	if len(burstHours) > 0 {
		b.WriteString(formatHourRanges(burstHours))
		b.WriteString(" 出现 ")
	} else if stability.WorstPeriod != "" {
		b.WriteString(periodLabelByKey(periods, stability.WorstPeriod))
		b.WriteString(" 出现 ")
	} else {
		b.WriteString("当日出现 ")
	}

	if len(topCats) > 0 {
		names := make([]string, 0, len(topCats))
		for _, c := range topCats {
			names = append(names, c.name)
		}
		b.WriteString(strings.Join(names, "/"))
		if len(burstHours) > 0 {
			b.WriteString(" 突发报错")
		} else {
			b.WriteString(" 异常")
		}
		b.WriteString(fmt.Sprintf("（共 %d 次）", errs.Total))
	} else {
		b.WriteString("延迟波动或高峰劣化")
	}

	if bleedMasked && totals.FailoverBleedRatePct != nil {
		b.WriteString(fmt.Sprintf("，其中 %.1f%% 被 Failover 切流掩盖", *totals.FailoverBleedRatePct))
	} else if stability.PeakHourDegradation {
		b.WriteString(fmt.Sprintf("，高峰较非高峰跌落 %.1f 分", stability.PeakDropScore))
	} else if rec.Tier == RechargeTierStrongTopup || rec.Tier == RechargeTierMaintain {
		b.WriteString("，整体表现稳健")
	}

	return b.String()
}

func periodLabelByKey(periods []PeriodStats, key string) string {
	for _, p := range periods {
		if p.Period == key {
			return p.Label
		}
	}
	return key
}

func assignDailyRankings(accounts []DailyAccountReport) {
	assignAccountRankings(
		len(accounts),
		func(i int) *float64 { return accounts[i].DailyScore },
		func(i int) int64 { return accounts[i].Totals.TotalRequests },
		func(i int) int64 { return accounts[i].AccountID },
		func(i int) string { return accounts[i].Platform },
		func(i, r int) { accounts[i].RankOverall = &r },
		func(i, r int, pct float64) {
			accounts[i].RankInPlatform = &r
			accounts[i].PlatformPercentile = &pct
		},
	)
}

func dailySingleWindowScore(
	totalReqs int64,
	errs dailyErrorCounts,
	usage weightedLatencyAgg,
	opsEnabled bool,
	authImmediateUnhealthy bool,
	thresholds telemetry.Thresholds,
	sc telemetry.ScoringConfig,
) (float64, bool) {
	if totalReqs <= 0 {
		return 0, false
	}
	var wSum, sSum float64
	if opsEnabled {
		rSev := dailySeverityPenaltyRate(totalReqs, errs, sc.Reliability)
		// Empirical-Bayes small-sample smoothing for sparse hours (<20 reqs) prevents 1 stray error
		// in a 3-request hour from creating a false <50 cliff.
		if totalReqs < 20 && errs.Total > 0 {
			rSev = rSev * float64(totalReqs) / (float64(totalReqs) + 8.0)
		}
		sRel := dailyReliabilityScore(rSev, thresholds.ErrorRateGoodPct/100.0, thresholds.ErrorRateWarnPct/100.0)
		sSum += 0.50 * sRel
		wSum += 0.50
	}
	if sTTFT, ok := dailyTTFTScore(usage, thresholds); ok {
		sSum += 0.30 * sTTFT
		wSum += 0.30
	}
	if sDur, ok := dailyDurationScore(usage, sc.Latency); ok {
		sSum += 0.10 * sDur
		wSum += 0.10
	}
	if sJit, ok := dailyJitterScore(usage); ok {
		sSum += 0.10 * sJit
		wSum += 0.10
	}
	if wSum <= 0 {
		return 0, false
	}
	score := clampFloat(sSum/wSum, 0, 100)
	if authImmediateUnhealthy && errs.Auth >= 1 {
		availPct := float64(totalReqs-errs.Total) * 100.0 / float64(totalReqs)
		authRatePct := float64(errs.Auth) * 100.0 / float64(totalReqs)
		if isSevereAuthFailure(errs.Auth, totalReqs, availPct) || availPct < 80.0 {
			score = math.Min(score, 15.0)
		} else if totalReqs < 50 || authRatePct >= 1.0 || availPct < 98.0 {
			score = math.Min(score, 35.0)
		}
	}
	return clampFloat(score, 0, 100), true
}

// isSevereAuthFailure guards daily/period auth hard-caps and stop_topup red lines against
// isolated transient 403s on high-volume healthy channels while preserving immediate protection
// on real credential revocations or small-sample auth failures.
func isSevereAuthFailure(authCount, totalReqs int64, availPct float64) bool {
	if authCount <= 0 {
		return false
	}
	if totalReqs <= 0 {
		return authCount >= 2
	}
	if availPct < 90.0 {
		return true
	}
	authRatePct := float64(authCount) * 100.0 / float64(totalReqs)
	if authCount >= 3 && (totalReqs < 100 || authRatePct >= 1.0 || availPct < 95.0) {
		return true
	}
	if authCount >= 2 && (totalReqs < 50 || authRatePct >= 2.0) {
		return true
	}
	return false
}

func dailySeverityPenaltyRate(totalReqs int64, errs dailyErrorCounts, rel telemetry.ScoringReliabilityCfg) float64 {
	if totalReqs <= 0 || errs.Total <= 0 {
		return 0
	}
	wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor := rel.EffectiveWeights()

	rawSev := float64(errs.Auth)*wAuth +
		float64(errs.Timeout)*wTimeout +
		float64(errs.Err5xx)*w5xx +
		float64(errs.Err429)*w429 +
		float64(errs.Other4xx)*w4xx +
		float64(errs.Other)*wOther

	// Daily evaluation ALWAYS includes recovered failovers with recFactor (default 0.70)
	// so silent failover bleeders cannot masquerade as healthy channels.
	recShare := clampFloat(float64(errs.Recovered)/float64(errs.Total), 0, 1)
	impactMult := (1.0-recShare)*1.0 + recShare*recFactor
	return (rawSev * impactMult) / float64(totalReqs)
}

func dailyReliabilityScore(rSev, rGood, rWarn float64) float64 {
	if rSev <= 0 {
		return 100.0
	}
	if rGood < 0 {
		rGood = 0.02
	}
	if rWarn <= rGood {
		rWarn = math.Max(rGood+0.05, 0.10)
	}
	if rGood > 0 && rSev <= rGood {
		return clampFloat(100.0-12.0*(rSev/rGood), 0, 100)
	}
	if rSev <= rWarn {
		return clampFloat(88.0-43.0*((rSev-rGood)/math.Max(rWarn-rGood, 1e-6)), 0, 100)
	}
	return clampFloat(45.0*math.Exp(-1.2*(rSev-rWarn)/math.Max(rWarn, 0.05)), 0, 100)
}

func dailyDelayKernel(x, goodMs, warnMs float64) float64 {
	if x < 0 {
		x = 0
	}
	g := math.Max(goodMs, 1.0)
	w := math.Max(warnMs, g+1.0)
	if x <= g {
		return clampFloat(100.0-15.0*(x/g), 0, 100)
	}
	if x <= w {
		return clampFloat(85.0-40.0*((x-g)/(w-g)), 0, 100)
	}
	return clampFloat(45.0*math.Exp(-1.0*(x-w)/math.Max(w-g, 1000.0)), 0, 100)
}

// dailyStrongTopupTTFTMs resolves the TTFT P95 guardrail for strong_topup decisions.
// Calibrated to 0.75 * warn_ms (clamped to [1.5 * good_ms, warn_ms]): with defaults
// good=8000ms / warn=20000ms this yields 15000ms, matching production mixed-model
// long-context/reasoning fleets while still gating genuinely slow (>15s) channels.
func dailyStrongTopupTTFTMs(thresholds telemetry.Thresholds) int {
	good := float64(positiveIntOrDefault(thresholds.TTFTP95GoodMs, 8000))
	warn := float64(positiveIntOrDefault(thresholds.TTFTP95WarnMs, 20000))
	if warn <= good {
		warn = good * 2.5
	}
	target := math.Round(0.75 * warn)
	floor := math.Round(1.50 * good)
	if target < floor {
		target = floor
	}
	if target > warn {
		target = warn
	}
	return int(target)
}

func dailyTTFTScore(usage weightedLatencyAgg, thresholds telemetry.Thresholds) (float64, bool) {
	g := float64(positiveIntOrDefault(thresholds.TTFTP95GoodMs, 8000))
	w := float64(positiveIntOrDefault(thresholds.TTFTP95WarnMs, 20000))
	p50 := usage.ttftP50()
	p95 := usage.ttftP95()
	avg := usage.ttftAvg()

	switch {
	case p50 != nil && p95 != nil:
		s50 := dailyDelayKernel(float64(*p50), 0.55*g, 0.55*w)
		s95 := dailyDelayKernel(float64(*p95), g, w)
		return clampFloat(0.40*s50+0.60*s95, 0, 100), true
	case p95 != nil:
		return dailyDelayKernel(float64(*p95), g, w), true
	case p50 != nil:
		return dailyDelayKernel(float64(*p50), 0.55*g, 0.55*w), true
	case avg != nil:
		return dailyDelayKernel(float64(*avg), 0.70*g, 0.70*w), true
	default:
		return 0, false
	}
}

func dailyDurationScore(usage weightedLatencyAgg, lat telemetry.ScoringLatencyCfg) (float64, bool) {
	g := float64(positiveIntOrDefault(lat.DurationGoodMs, 20000))
	w := float64(positiveIntOrDefault(lat.DurationWarnMs, 60000))
	if p50 := usage.durP50(); p50 != nil {
		return dailyDelayKernel(float64(*p50), g, w), true
	}
	if p95 := usage.durP95(); p95 != nil {
		return dailyDelayKernel(float64(*p95), g*1.5, w*1.5), true
	}
	return 0, false
}

func dailyJitterScore(usage weightedLatencyAgg) (float64, bool) {
	var j float64
	p50 := usage.ttftP50()
	p95 := usage.ttftP95()
	if usage.ttftSamples >= 3 && p50 != nil && p95 != nil {
		j = float64(*p95) / math.Max(float64(*p50), 100.0)
	} else if dp50, dp95 := usage.durP50(), usage.durP95(); dp50 != nil && dp95 != nil {
		j = float64(*dp95) / math.Max(float64(*dp50), 500.0)
	} else {
		return 0, false
	}

	switch {
	case j <= 2.0:
		return 100.0, true
	case j <= 4.0:
		return clampFloat(100.0-20.0*(j-2.0)/2.0, 0, 100), true
	case j <= 8.0:
		return clampFloat(80.0-40.0*(j-4.0)/4.0, 0, 100), true
	default:
		return clampFloat(40.0*math.Exp(-0.25*(j-8.0)), 0, 100), true
	}
}

func dailyGradeFromScore(score *float64) string {
	if score == nil {
		return "NA"
	}
	s := *score
	switch {
	case s >= 90.0:
		return "S"
	case s >= 80.0:
		return "A"
	case s >= 70.0:
		return "B"
	case s >= 50.0:
		return "C"
	default:
		return "D"
	}
}

func dailyFloatPtr(v float64) *float64 {
	return &v
}

func dailyIntPtr(v int) *int {
	return &v
}

func dailyInt64Ptr(v int64) *int64 {
	return &v
}
