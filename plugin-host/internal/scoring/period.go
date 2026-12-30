package scoring

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

const (
	periodReportSchemaVersion = 3
	maxCustomPeriodDays       = 62
)

// PeriodRange holds the validated calendar date span and timezone for a period query.
type PeriodRange struct {
	Preset               string
	StartDate            string
	EndDate              string
	Dates                []string
	Timezone             string
	Location             *time.Location
	IncludesPartialToday bool
}

// ResolvePeriodRange resolves a preset ("today", "yesterday", "7d", "this_week", "30d",
// "this_month", "custom") and optional start_date/end_date/tz into an ordered list of
// YYYY-MM-DD calendar date keys in the target timezone.
func ResolvePeriodRange(
	preset, startDateStr, endDateStr, tzStr, defaultTZ string,
	now time.Time,
) (PeriodRange, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	tz := resolveReportTimezone(tzStr, defaultTZ)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return PeriodRange{}, fmt.Errorf("%w: invalid timezone %q: %v", telemetry.ErrInvalidArgument, tz, err)
	}

	nowLocal := now.In(loc)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	todayStr := today.Format("2006-01-02")
	maxAllowedEnd := today.AddDate(0, 0, 1)

	p := strings.ToLower(strings.TrimSpace(preset))
	startStr := strings.TrimSpace(startDateStr)
	endStr := strings.TrimSpace(endDateStr)
	if p == "" {
		if startStr != "" || endStr != "" {
			p = PeriodPresetCustom
		} else {
			p = PeriodPreset7D
		}
	}

	var startDay, endDay time.Time
	switch p {
	case PeriodPresetToday:
		startDay = today
		endDay = today
	case PeriodPresetYesterday:
		startDay = today.AddDate(0, 0, -1)
		endDay = startDay
	case PeriodPreset7D:
		startDay = today.AddDate(0, 0, -6)
		endDay = today
	case PeriodPresetThisWeek:
		// ISO week starting Monday (Sunday=0 -> offset 6, Monday=1 -> offset 0, ..., Saturday=6 -> offset 5).
		offsetFromMon := (int(today.Weekday()) + 6) % 7
		startDay = today.AddDate(0, 0, -offsetFromMon)
		endDay = today
	case PeriodPreset30D:
		startDay = today.AddDate(0, 0, -29)
		endDay = today
	case PeriodPresetThisMonth:
		startDay = time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, loc)
		endDay = today
	case PeriodPresetCustom:
		if startStr == "" || endStr == "" {
			return PeriodRange{}, fmt.Errorf("%w: start_date and end_date are required for custom preset", telemetry.ErrInvalidArgument)
		}
		if err := ValidateDateKey(startStr); err != nil {
			return PeriodRange{}, fmt.Errorf("%w: invalid start_date: %v", telemetry.ErrInvalidArgument, err)
		}
		if err := ValidateDateKey(endStr); err != nil {
			return PeriodRange{}, fmt.Errorf("%w: invalid end_date: %v", telemetry.ErrInvalidArgument, err)
		}
		ps, _ := time.Parse("2006-01-02", startStr)
		pe, _ := time.Parse("2006-01-02", endStr)
		startDay = time.Date(ps.Year(), ps.Month(), ps.Day(), 0, 0, 0, 0, loc)
		endDay = time.Date(pe.Year(), pe.Month(), pe.Day(), 0, 0, 0, 0, loc)
		if startDay.After(endDay) {
			return PeriodRange{}, fmt.Errorf("%w: start_date %q must not be after end_date %q", telemetry.ErrInvalidArgument, startStr, endStr)
		}
		if endDay.After(maxAllowedEnd) {
			return PeriodRange{}, fmt.Errorf("%w: end_date %q cannot be more than 1 day in the future", telemetry.ErrInvalidArgument, endStr)
		}
	default:
		return PeriodRange{}, fmt.Errorf("%w: unsupported preset %q (expected today, yesterday, 7d, this_week, 30d, this_month, or custom)", telemetry.ErrInvalidArgument, preset)
	}

	dates := make([]string, 0, 31)
	includesPartialToday := false
	for d := startDay; !d.After(endDay); d = d.AddDate(0, 0, 1) {
		ds := d.Format("2006-01-02")
		dates = append(dates, ds)
		if ds >= todayStr {
			includesPartialToday = true
		}
		if len(dates) > maxCustomPeriodDays {
			return PeriodRange{}, fmt.Errorf("%w: date range cannot exceed %d days", telemetry.ErrInvalidArgument, maxCustomPeriodDays)
		}
	}

	return PeriodRange{
		Preset:               p,
		StartDate:            dates[0],
		EndDate:              dates[len(dates)-1],
		Dates:                dates,
		Timezone:             tz,
		Location:             loc,
		IncludesPartialToday: includesPartialToday,
	}, nil
}

// BuildPeriodReport aggregates chronological DailyReports into a unified multi-day
// period quality evaluation report with pool daily trend, per-account re-aggregated totals,
// cross-day stability & trend, rankings, and long-term recharge recommendations.
// Pure Go with zero I/O.
func BuildPeriodReport(in PeriodBuildInput) *PeriodReport {
	sc := in.Config.EffectiveScoring()
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	tz := resolveReportTimezone(in.Timezone, sc.Daily.DefaultTimezone)

	preset := strings.TrimSpace(in.Preset)
	if preset == "" {
		preset = PeriodPreset7D
	}

	// Index daily reports by calendar date.
	dayByDate := make(map[string]*DailyReport, len(in.DailyReports))
	for _, dr := range in.DailyReports {
		if dr == nil || dr.Date == "" {
			continue
		}
		dayByDate[dr.Date] = dr
	}

	// Determine canonical ordered date list.
	dates := append([]string(nil), in.Dates...)
	if len(dates) == 0 {
		for d := range dayByDate {
			dates = append(dates, d)
		}
		sort.Strings(dates)
	}

	startDate := in.StartDate
	endDate := in.EndDate
	if len(dates) > 0 {
		if startDate == "" {
			startDate = dates[0]
		}
		if endDate == "" {
			endDate = dates[len(dates)-1]
		}
	}

	// Determine ops monitoring completeness, partial-today flag, and conservative FinOps capability across loaded days.
	opsEnabled := true
	includesPartialToday := false
	finopsCap, finopsFormula, anyDayHasBreakdown := resolvePeriodFinOpsCapability(dates, dayByDate)
	for _, d := range dates {
		dr := dayByDate[d]
		if dr == nil {
			continue
		}
		if !dr.DataCompleteness.OpsMonitoringEnabled {
			opsEnabled = false
		}
		if dr.IsPartialDay {
			includesPartialToday = true
		}
	}

	completeness := telemetry.DataCompleteness{
		OpsMonitoringEnabled: opsEnabled,
	}
	if !opsEnabled {
		completeness.Warning = telemetry.OpsDisabledWarning
	}

	// Build Pool Daily Trend strip (one entry per calendar day, zero-filled if missing).
	dailyTrend := make([]PeriodPoolDayBucket, 0, len(dates))
	for _, d := range dates {
		dailyTrend = append(dailyTrend, buildPeriodPoolDayBucket(d, dayByDate[d], finopsCap))
	}

	// Build account index: start from in.Accounts and merge any historical (e.g. soft-deleted)
	// accounts present in loaded DailyReports so pool totals always reconcile 100%.
	accounts := append([]telemetry.AccountRuntimeRow(nil), in.Accounts...)
	seen := make(map[int64]bool, len(accounts))
	for _, a := range accounts {
		seen[a.ID] = true
	}
	var extraAccounts []telemetry.AccountRuntimeRow
	for _, d := range dates {
		dr := dayByDate[d]
		if dr == nil {
			continue
		}
		for _, da := range dr.Accounts {
			if seen[da.AccountID] {
				continue
			}
			seen[da.AccountID] = true
			extraAccounts = append(extraAccounts, telemetry.AccountRuntimeRow{
				ID:        da.AccountID,
				Name:      da.Name,
				Platform:  da.Platform,
				Type:      da.Type,
				Status:    da.Status,
				Priority:  da.CurrentPriority,
				IsDeleted: da.IsDeleted || strings.EqualFold(strings.TrimSpace(da.Status), "deleted"),
			})
		}
	}
	if len(extraAccounts) > 0 {
		sort.Slice(extraAccounts, func(i, j int) bool {
			return extraAccounts[i].ID < extraAccounts[j].ID
		})
		accounts = append(accounts, extraAccounts...)
	}

	// Index exact period SQL quantiles by account_id (0 = pool-wide rollup).
	accExact := make(map[int64]ExactUsageQuantileRow, len(accounts))
	var poolExact *ExactUsageQuantileRow
	for i := range in.ExactQuantiles {
		q := in.ExactQuantiles[i]
		if q.AccountID == 0 {
			cp := q
			poolExact = &cp
		} else {
			accExact[q.AccountID] = q
		}
	}

	// Pre-index per-day DailyAccountReport by (date -> accountID -> *DailyAccountReport).
	accDayMap := make(map[string]map[int64]*DailyAccountReport, len(dates))
	for _, d := range dates {
		dr := dayByDate[d]
		if dr == nil {
			continue
		}
		m := make(map[int64]*DailyAccountReport, len(dr.Accounts))
		for i := range dr.Accounts {
			m[dr.Accounts[i].AccountID] = &dr.Accounts[i]
		}
		accDayMap[d] = m
	}

	// Build per-account PeriodAccountReport.
	accountReports := make([]PeriodAccountReport, 0, len(accounts))
	for _, acc := range accounts {
		var exactRow *ExactUsageQuantileRow
		if q, ok := accExact[acc.ID]; ok {
			cp := q
			exactRow = &cp
		}
		rep := buildAccountPeriodReport(acc, dates, dayByDate, accDayMap, exactRow, opsEnabled, finopsCap, in.Config, sc, now)
		hasCostActivity := (rep.Totals.ActualCost != nil && *rep.Totals.ActualCost != 0) ||
			(rep.Totals.AccountCost != nil && *rep.Totals.AccountCost != 0)
		if (acc.IsDeleted || strings.EqualFold(strings.TrimSpace(acc.Status), "deleted")) &&
			rep.Totals.TotalRequests == 0 && rep.Totals.ExemptErrorCount == 0 && !hasCostActivity {
			continue
		}
		accountReports = append(accountReports, rep)
	}

	// Assign overall & per-platform rankings.
	assignPeriodRankings(accountReports)

	// Deterministic ordering: evaluated by RankOverall ASC, insufficient_data by TotalRequests DESC, disabled last.
	sort.SliceStable(accountReports, func(i, j int) bool {
		a, b := accountReports[i], accountReports[j]
		return reportSortLess(
			a.RankOverall, b.RankOverall,
			a.RechargeRecommendation.Tier, b.RechargeRecommendation.Tier,
			a.Totals.TotalRequests, b.Totals.TotalRequests,
			a.AccountID, b.AccountID,
		)
	})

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

	// Build PeriodPoolSummary.
	poolSummary := PeriodPoolSummary{
		TotalAccounts:           len(accountReports),
		TierCounts:              newEmptyRechargeTierCounts(),
		HighROIPriorityAccounts: highROIPriorityCount,
		NegativeMarginAccounts:  negativeMarginCount,
		DeepInversionAccounts:   deepInversionCount,
	}

	// Pure int64 MicroUSD summation across daily_trend for exact pool totals.
	if finopsCap != FinOpsCapabilityUnavailable {
		var poolAct, poolCost MicroUSD
		for _, dt := range dailyTrend {
			if dt.ActualCost != nil {
				poolAct += *dt.ActualCost
			}
			if dt.AccountCost != nil {
				poolCost += *dt.AccountCost
			}
		}
		poolSummary.ActualCost = MicroUSDPtr(poolAct)
		if finopsCap == FinOpsCapabilityFull {
			poolSummary.AccountCost = MicroUSDPtr(poolCost)
			poolSummary.GrossMargin = ComputeGrossMargin(poolSummary.ActualCost, poolSummary.AccountCost)
			poolSummary.GrossMarginPct = ComputeMarginPct(poolSummary.ActualCost, poolSummary.AccountCost)
			poolSummary.ROIPct = ComputeROIPct(poolSummary.ActualCost, poolSummary.AccountCost)
		}
	}

	byGroup, byModel := aggregatePeriodFinOpsBreakdowns(dates, dayByDate, finopsCap, poolSummary.ActualCost, poolSummary.AccountCost)

	var scoreSum float64
	var scoreCount int
	var poolTPSSum float64
	var poolTPSW int64
	for _, rep := range accountReports {
		if rep.Totals.TotalRequests > 0 {
			poolSummary.ActiveAccountsWithUsage++
		}
		poolSummary.TotalRequests += rep.Totals.TotalRequests
		poolSummary.TotalSuccess += rep.Totals.SuccessCount
		poolSummary.TotalErrors += rep.Totals.ErrorCount
		poolSummary.TotalExemptErrors += rep.Totals.ExemptErrorCount
		poolSummary.TotalCacheReadTokens += rep.Totals.CacheReadTokens
		poolSummary.TotalCacheInputTokens += rep.Totals.CacheTotalInputTokens
		poolSummary.TotalTPSOutputTokens += rep.Totals.TPSOutputTokens
		poolSummary.TotalTPSDecodeMs += rep.Totals.TPSDecodeMs
		if rep.Totals.TPSEffective != nil && rep.Totals.TPSSampleCount > 0 {
			poolTPSSum += (*rep.Totals.TPSEffective) * float64(rep.Totals.TPSSampleCount)
			poolTPSW += rep.Totals.TPSSampleCount
			if rep.Totals.TPSSampleCount >= 3 && *rep.Totals.TPSEffective < 25.0 {
				poolSummary.LowTPSAccounts++
			}
		}
		poolSummary.TierCounts[rep.RechargeRecommendation.Tier]++
		if rep.PeriodScore != nil {
			scoreSum += *rep.PeriodScore
			scoreCount++
		}
	}
	if poolSummary.TotalRequests > 0 {
		if opsEnabled {
			errPct, succPct := telemetry.ComputeRates(poolSummary.TotalRequests, poolSummary.TotalErrors, true)
			poolSummary.OverallErrorRatePct = errPct
			poolSummary.OverallSuccessRatePct = succPct
		} else {
			poolSummary.OverallSuccessRatePct = dailyFloatPtr(round2(
				float64(poolSummary.TotalSuccess) / float64(poolSummary.TotalRequests) * 100.0,
			))
		}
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
	} else if poolTPSW > 0 {
		poolSummary.OverallTPSAvg = dailyFloatPtr(round2(poolTPSSum / float64(poolTPSW)))
	}
	if poolExact != nil {
		poolSummary.TTFTP95Ms = copyIntPtr(poolExact.TTFTP95Ms)
		if poolExact.TPSP50 != nil {
			poolSummary.TPSP50 = copyFloat64Ptr(poolExact.TPSP50)
		}
	} else if len(dates) == 1 {
		// Single-day period reuses exact pool quantiles already computed on the daily report.
		if dr := dayByDate[dates[0]]; dr != nil {
			poolSummary.TTFTP95Ms = copyIntPtr(dr.PoolSummary.TTFTP95Ms)
			poolSummary.TPSP50 = copyFloat64Ptr(dr.PoolSummary.TPSP50)
		}
	}
	if scoreCount > 0 {
		poolSummary.AvgPeriodScore = dailyFloatPtr(round2(scoreSum / float64(scoreCount)))
	}

	reconciledOK, maxDiffMicros := verifyPeriodFinOpsReconciliation(
		finopsCap,
		poolSummary,
		dailyTrend,
		accountReports,
		byGroup,
		byModel,
		anyDayHasBreakdown,
	)
	finopsMeta := FinOpsMetadata{GuardrailThresholds: fc.Guardrail, LowMarginThresholdPct: fc.Guardrail.ThinMarginPct,
		Capability:                  finopsCap,
		Currency:                    "USD",
		PrecisionMicros:             MicrosPerUSD,
		CostFormula:                 finopsFormula,
		ReconciliationOK:            reconciledOK,
		ReconciliationMaxDiffMicros: maxDiffMicros,
		HighROIPriorityCount:        highROIPriorityCount,
		FinOpsDowngradedCount:       finopsDowngradedCount,
		Warning:                     finopsWarningForCapability(finopsCap),
	}

	return &PeriodReport{
		SchemaVersion:        periodReportSchemaVersion,
		Preset:               preset,
		StartDate:            startDate,
		EndDate:              endDate,
		DaysCount:            len(dates),
		Timezone:             tz,
		GeneratedAt:          now.Format(time.RFC3339),
		IncludesPartialToday: includesPartialToday,
		CacheHit:             false,
		ScoringScope:         "full_period_baseline",
		ActiveDimensions:     []string{"reliability", "ttft", "latency", "stability", "cross_day_stability", "tps_guardrail"},
		FinOpsCapability:     finopsCap,
		FinOps:               finopsMeta,
		DataCompleteness:     completeness,
		PoolSummary:          poolSummary,
		DailyTrend:           dailyTrend,
		ByGroup:              byGroup,
		ByModel:              byModel,
		Accounts:             accountReports,
	}
}

func resolvePeriodFinOpsCapability(dates []string, dayByDate map[string]*DailyReport) (cap string, formula string, anyBreakdown bool) {
	lowestRank := 99
	for _, d := range dates {
		dr := dayByDate[d]
		if dr == nil {
			continue
		}
		if len(dr.ByGroup) > 0 || len(dr.ByModel) > 0 {
			anyBreakdown = true
		}
		dayCap := dr.FinOpsCapability
		if dayCap == "" {
			dayCap = dr.FinOps.Capability
		}
		if dayCap == "" {
			if dr.PoolSummary.AccountCost != nil {
				dayCap = FinOpsCapabilityFull
			} else if dr.PoolSummary.ActualCost != nil {
				dayCap = FinOpsCapabilityActualOnly
			} else {
				dayCap = FinOpsCapabilityUnavailable
			}
		}
		r := finopsCapabilityRank(dayCap)
		if r < lowestRank {
			lowestRank = r
			cap = dayCap
		}
		if formula == "" && dr.FinOps.CostFormula != "" {
			formula = dr.FinOps.CostFormula
		}
	}
	if lowestRank == 99 || cap == "" {
		cap = FinOpsCapabilityUnavailable
	}
	if cap != FinOpsCapabilityFull {
		formula = defaultFinOpsFormulaForCapability(cap)
	} else if formula == "" {
		formula = FinOpsCostFormulaStatsOrTotalXMultiplier
	}
	return cap, formula, anyBreakdown
}

func aggregatePeriodFinOpsBreakdowns(
	dates []string,
	dayByDate map[string]*DailyReport,
	finopsCap string,
	poolActual, poolAccount *MicroUSD,
) ([]FinOpsGroupBreakdown, []FinOpsModelBreakdown) {
	type groupAcc struct {
		item       FinOpsGroupBreakdown
		actualSum  MicroUSD
		accountSum MicroUSD
	}
	type modelAcc struct {
		item       FinOpsModelBreakdown
		actualSum  MicroUSD
		accountSum MicroUSD
	}

	groupsByID := make(map[int64]*groupAcc)
	modelsByName := make(map[string]*modelAcc)

	for _, d := range dates {
		dr := dayByDate[d]
		if dr == nil {
			continue
		}
		for _, g := range dr.ByGroup {
			acc, ok := groupsByID[g.GroupID]
			if !ok {
				acc = &groupAcc{
					item: FinOpsGroupBreakdown{
						GroupID:        g.GroupID,
						GroupName:      g.GroupName,
						Platform:       g.Platform,
						Status:         g.Status,
						IsDeleted:      g.IsDeleted,
						IsUnassigned:   g.IsUnassigned,
						RateMultiplier: copyFloat64Ptr(g.RateMultiplier),
					},
				}
				groupsByID[g.GroupID] = acc
			} else {
				// Chronological order: latest day's group metadata wins.
				if g.GroupName != "" {
					acc.item.GroupName = g.GroupName
				}
				if g.Platform != "" {
					acc.item.Platform = g.Platform
				}
				if g.Status != "" {
					acc.item.Status = g.Status
				}
				acc.item.IsDeleted = g.IsDeleted
				acc.item.IsUnassigned = g.IsUnassigned
				if g.RateMultiplier != nil {
					acc.item.RateMultiplier = copyFloat64Ptr(g.RateMultiplier)
				}
			}
			acc.item.Requests += g.Requests
			acc.item.InputTokens += g.InputTokens
			acc.item.OutputTokens += g.OutputTokens
			acc.item.CacheReadTokens += g.CacheReadTokens
			acc.item.CacheCreationTokens += g.CacheCreationTokens
			if g.ActualCost != nil {
				acc.actualSum += *g.ActualCost
			}
			if g.AccountCost != nil {
				acc.accountSum += *g.AccountCost
			}
		}

		for _, m := range dr.ByModel {
			acc, ok := modelsByName[m.Model]
			if !ok {
				acc = &modelAcc{
					item: FinOpsModelBreakdown{
						Model: m.Model,
					},
				}
				modelsByName[m.Model] = acc
			}
			acc.item.Requests += m.Requests
			acc.item.InputTokens += m.InputTokens
			acc.item.OutputTokens += m.OutputTokens
			acc.item.CacheReadTokens += m.CacheReadTokens
			acc.item.CacheCreationTokens += m.CacheCreationTokens
			if m.ActualCost != nil {
				acc.actualSum += *m.ActualCost
			}
			if m.AccountCost != nil {
				acc.accountSum += *m.AccountCost
			}
		}
	}

	byGroup := make([]FinOpsGroupBreakdown, 0, len(groupsByID))
	for _, acc := range groupsByID {
		row := acc.item
		row.TotalTokens = row.InputTokens + row.OutputTokens + row.CacheReadTokens + row.CacheCreationTokens
		if finopsCap != FinOpsCapabilityUnavailable {
			act := MicroUSDPtr(acc.actualSum)
			row.ActualCost = act
			row.RevenueSharePct = ComputeSharePct(act, poolActual)
			if finopsCap == FinOpsCapabilityFull {
				cost := MicroUSDPtr(acc.accountSum)
				row.AccountCost = cost
				row.GrossMargin = ComputeGrossMargin(act, cost)
				row.GrossMarginPct = ComputeMarginPct(act, cost)
				row.ROIPct = ComputeROIPct(act, cost)
				row.CostSharePct = ComputeSharePct(cost, poolAccount)
			}
		}
		byGroup = append(byGroup, row)
	}
	sortFinOpsGroups(byGroup)

	byModel := make([]FinOpsModelBreakdown, 0, len(modelsByName))
	for _, acc := range modelsByName {
		row := acc.item
		row.TotalTokens = row.InputTokens + row.OutputTokens + row.CacheReadTokens + row.CacheCreationTokens
		if finopsCap != FinOpsCapabilityUnavailable {
			act := MicroUSDPtr(acc.actualSum)
			row.ActualCost = act
			row.RevenueSharePct = ComputeSharePct(act, poolActual)
			if finopsCap == FinOpsCapabilityFull {
				cost := MicroUSDPtr(acc.accountSum)
				row.AccountCost = cost
				row.GrossMargin = ComputeGrossMargin(act, cost)
				row.GrossMarginPct = ComputeMarginPct(act, cost)
				row.ROIPct = ComputeROIPct(act, cost)
				row.CostSharePct = ComputeSharePct(cost, poolAccount)
			}
		}
		byModel = append(byModel, row)
	}
	sortFinOpsModels(byModel)

	return byGroup, byModel
}

func verifyPeriodFinOpsReconciliation(
	finopsCap string,
	pool PeriodPoolSummary,
	dailyTrend []PeriodPoolDayBucket,
	accounts []PeriodAccountReport,
	byGroup []FinOpsGroupBreakdown,
	byModel []FinOpsModelBreakdown,
	hasBreakdown bool,
) (ok bool, maxDiff int64) {
	if finopsCap == FinOpsCapabilityUnavailable || pool.ActualCost == nil {
		return false, 0
	}

	checkSum := func(act, cost, margin MicroUSD) {
		if d := absInt64Diff(act, *pool.ActualCost); d > maxDiff {
			maxDiff = d
		}
		if finopsCap == FinOpsCapabilityFull && pool.AccountCost != nil && pool.GrossMargin != nil {
			if d := absInt64Diff(cost, *pool.AccountCost); d > maxDiff {
				maxDiff = d
			}
			if d := absInt64Diff(margin, *pool.GrossMargin); d > maxDiff {
				maxDiff = d
			}
		}
	}

	var dtAct, dtCost, dtMargin MicroUSD
	for _, dt := range dailyTrend {
		if dt.ActualCost != nil {
			dtAct += *dt.ActualCost
		}
		if dt.AccountCost != nil {
			dtCost += *dt.AccountCost
		}
		if dt.GrossMargin != nil {
			dtMargin += *dt.GrossMargin
		}
	}
	checkSum(dtAct, dtCost, dtMargin)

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
	checkSum(accAct, accCost, accMargin)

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
		checkSum(grpAct, grpCost, grpMargin)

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
		checkSum(mdlAct, mdlCost, mdlMargin)
	}

	return maxDiff == 0, maxDiff
}

func buildPeriodPoolDayBucket(date string, dr *DailyReport, finopsCap string) PeriodPoolDayBucket {
	b := PeriodPoolDayBucket{
		Date: date,
	}
	if dr == nil {
		if finopsCap != FinOpsCapabilityUnavailable {
			b.ActualCost = MicroUSDPtr(0)
			if finopsCap == FinOpsCapabilityFull {
				b.AccountCost = MicroUSDPtr(0)
				b.GrossMargin = MicroUSDPtr(0)
			}
		}
		return b
	}

	b.IsPartialDay = dr.IsPartialDay
	b.IsFinalized = dr.IsFinalized
	b.TotalRequests = dr.PoolSummary.TotalRequests
	b.SuccessCount = dr.PoolSummary.TotalSuccess
	b.ErrorCount = dr.PoolSummary.TotalErrors
	b.ExemptErrorCount = dr.PoolSummary.ExemptErrorCount
	b.CacheHitRatePct = copyFloat64Ptr(dr.PoolSummary.OverallCacheHitRatePct)
	b.TPSAvg = copyFloat64Ptr(dr.PoolSummary.OverallTPSAvg)
	b.AvgDailyScore = copyFloat64Ptr(dr.PoolSummary.AvgDailyScore)
	if finopsCap != FinOpsCapabilityUnavailable {
		if dr.PoolSummary.ActualCost != nil {
			b.ActualCost = CopyMicroUSDPtr(dr.PoolSummary.ActualCost)
		} else {
			b.ActualCost = MicroUSDPtr(0)
		}
		if finopsCap == FinOpsCapabilityFull {
			if dr.PoolSummary.AccountCost != nil {
				b.AccountCost = CopyMicroUSDPtr(dr.PoolSummary.AccountCost)
			} else {
				b.AccountCost = MicroUSDPtr(0)
			}
			b.GrossMargin = ComputeGrossMargin(b.ActualCost, b.AccountCost)
			b.GrossMarginPct = ComputeMarginPct(b.ActualCost, b.AccountCost)
			b.ROIPct = ComputeROIPct(b.ActualCost, b.AccountCost)
		}
	}

	var (
		exemptSum  int64
		ttftP95Sum float64
		ttftP95W   int64
		cacheRead  int64
		cacheInput int64
	)

	for _, a := range dr.Accounts {
		exemptSum += a.Totals.ExemptErrorCount
		cacheRead += a.Totals.CacheReadTokens
		cacheInput += a.Totals.CacheTotalInputTokens

		if a.Totals.TotalRequests > 0 {
			b.ActiveAccounts++
		}
		if a.DailyScore != nil {
			switch {
			case *a.DailyScore >= 75.0:
				b.HealthyAccounts++
			case *a.DailyScore >= 50.0:
				b.DegradedAccounts++
			default:
				b.UnhealthyAccounts++
			}
		}
		if a.Totals.TTFTP95Ms != nil {
			_, w := dailyAccountTTFTSamples(a)
			if w > 0 {
				ttftP95Sum += float64(*a.Totals.TTFTP95Ms) * float64(w)
				ttftP95W += w
			}
		}
	}

	if b.ExemptErrorCount == 0 && exemptSum > 0 {
		b.ExemptErrorCount = exemptSum
	}
	if b.TotalRequests > 0 {
		if dr.DataCompleteness.OpsMonitoringEnabled {
			errPct, availPct := telemetry.ComputeRates(b.TotalRequests, b.ErrorCount, true)
			b.ErrorRatePct = errPct
			b.AvailabilityPct = availPct
		} else {
			b.AvailabilityPct = dailyFloatPtr(round2(float64(b.SuccessCount) / float64(b.TotalRequests) * 100.0))
		}
	}
	if dr.PoolSummary.TTFTP95Ms != nil {
		b.TTFTP95Ms = copyIntPtr(dr.PoolSummary.TTFTP95Ms)
	} else if ttftP95W > 0 {
		b.TTFTP95Ms = dailyIntPtr(int(math.Round(ttftP95Sum / float64(ttftP95W))))
	}
	if b.CacheHitRatePct == nil && cacheInput > 0 {
		b.CacheHitRatePct = telemetry.ComputeCacheHitRatePct(cacheRead, cacheInput)
	}

	return b
}

// dailyAccountTTFTSamples returns (ttftSampleCount, weight) ONLY when the day actually
// observed TTFT measurements. Non-streaming days with nil TTFT fields return (0, 0) so
// they never inflate usage.ttftSamples for cross-day jitter calculations.
func dailyAccountTTFTSamples(a DailyAccountReport) (int64, int64) {
	if a.Totals.TTFTAvgMs == nil && a.Totals.TTFTP50Ms == nil && a.Totals.TTFTP95Ms == nil {
		return 0, 0
	}
	var sum int64
	for _, hb := range a.Hourly {
		sum += hb.TTFTSampleCount
	}
	if sum > 0 {
		return sum, sum
	}
	if a.Totals.SuccessCount > 0 {
		return a.Totals.SuccessCount, a.Totals.SuccessCount
	}
	return a.Totals.TotalRequests, a.Totals.TotalRequests
}

type scoredDayEntry struct {
	date    string
	score   float64
	errRate float64
	reqs    int64
}

func buildAccountPeriodReport(
	acc telemetry.AccountRuntimeRow,
	dates []string,
	dayByDate map[string]*DailyReport,
	accDayMap map[string]map[int64]*DailyAccountReport,
	exactRow *ExactUsageQuantileRow,
	opsEnabled bool,
	finopsCap string,
	aqCfg telemetry.AccountQualityConfig,
	sc telemetry.ScoringConfig,
	now time.Time,
) PeriodAccountReport {
	var (
		errs             dailyErrorCounts
		succCount        int64
		usage            weightedLatencyAgg
		testTotal        int64
		testPass         int64
		testFail         int64
		testBalanceFail  int64
		latAvgSum        float64
		latAvgW          int64
		latP95Sum        float64
		latP95W          int64
		modelRatioSum    float64
		modelRatioW      int64
		activeDays       int
		lastDailyStab    float64
		hasLastDailyStab bool
		scoredDays       []scoredDayEntry
		fallbackDays     []scoredDayEntry
		accActualSum     MicroUSD
		accAccountSum    MicroUSD
	)

	dailyMinReqs := int64(sc.Daily.MinRequestsForDecision)
	if dailyMinReqs <= 0 {
		dailyMinReqs = 20
	}

	dailySeries := make([]PeriodAccountDayPoint, 0, len(dates))
	var latestActiveDay *DailyAccountReport

	for _, d := range dates {
		var da *DailyAccountReport
		if m := accDayMap[d]; m != nil {
			da = m[acc.ID]
		}
		if da == nil {
			pt := PeriodAccountDayPoint{
				Date:       d,
				DailyGrade: "NA",
				Tier:       RechargeTierInsufficientData,
			}
			if finopsCap != FinOpsCapabilityUnavailable {
				pt.ActualCost = MicroUSDPtr(0)
				if finopsCap == FinOpsCapabilityFull {
					pt.AccountCost = MicroUSDPtr(0)
					pt.GrossMargin = MicroUSDPtr(0)
				}
			}
			dailySeries = append(dailySeries, pt)
			continue
		}

		t := da.Totals
		att := da.AnomalyAttribution

		succCount += t.SuccessCount
		errs.Total += t.ErrorCount
		errs.Exempt += t.ExemptErrorCount
		errs.Recovered += t.RecoveredFailoverCount
		errs.Visible += t.ClientVisibleErrorCount
		errs.Auth += att.ErrorAuthCount
		errs.Timeout += att.ErrorTimeoutCount
		errs.Err5xx += att.Error5xxCount
		errs.Err429 += att.Error429Count
		errs.Other4xx += att.ErrorOther4xxCount
		errs.Other += att.ErrorOtherCount

		// Re-aggregate latency metrics weighted by TTFT samples / successes across days.
		ttftSamples, tw := dailyAccountTTFTSamples(*da)
		usage.ttftSamples += ttftSamples
		if tw > 0 {
			if t.TTFTAvgMs != nil {
				usage.ttftAvgSum += float64(*t.TTFTAvgMs) * float64(tw)
				usage.ttftAvgW += tw
			}
			if t.TTFTP50Ms != nil {
				usage.ttftP50Sum += float64(*t.TTFTP50Ms) * float64(tw)
				usage.ttftP50W += tw
			}
			if t.TTFTP95Ms != nil {
				usage.ttftP95Sum += float64(*t.TTFTP95Ms) * float64(tw)
				usage.ttftP95W += tw
			}
			if t.ModelTTFTRatio != nil && *t.ModelTTFTRatio > 0 {
				modelRatioSum += (*t.ModelTTFTRatio) * float64(tw)
				modelRatioW += tw
			}
		}
		dw := t.SuccessCount
		if dw > 0 {
			if t.DurationP50Ms != nil {
				usage.durP50Sum += float64(*t.DurationP50Ms) * float64(dw)
				usage.durP50W += dw
			}
			if t.DurationP95Ms != nil {
				usage.durP95Sum += float64(*t.DurationP95Ms) * float64(dw)
				usage.durP95W += dw
			}
		}

		usage.inputTokens += t.InputTokens
		usage.cacheReadTokens += t.CacheReadTokens
		usage.cacheCreationTokens += t.CacheCreationTokens
		usage.cacheEligibleReqs += t.CacheEligibleRequests
		usage.cacheEligibleInput += t.CacheEligibleInputTokens
		usage.outputTokens += t.OutputTokens
		if t.TPSSampleCount > 0 {
			if t.TPSOutputTokens > 0 && t.TPSDecodeMs > 0 {
				if t.TPSSource == telemetry.TPSSourceE2EFallback {
					usage.e2eTPSSamples += t.TPSSampleCount
					usage.e2eTPSOutputTokens += t.TPSOutputTokens
					usage.e2eTPSDurationMs += t.TPSDecodeMs
				} else {
					usage.tpsSamples += t.TPSSampleCount
					usage.tpsOutputTokens += t.TPSOutputTokens
					usage.tpsDecodeMs += t.TPSDecodeMs
					if t.TPSP50 != nil {
						usage.tpsP50Sum += (*t.TPSP50) * float64(t.TPSSampleCount)
						usage.tpsP50W += t.TPSSampleCount
					}
				}
			} else if t.TPSEffective != nil || t.TPSAvg != nil || t.TPSP50 != nil {
				usage.tpsSamples += t.TPSSampleCount
				pVal := t.TPSP50
				if pVal == nil {
					pVal = t.TPSEffective
				}
				if pVal == nil {
					pVal = t.TPSAvg
				}
				if pVal != nil {
					usage.tpsP50Sum += (*pVal) * float64(t.TPSSampleCount)
					usage.tpsP50W += t.TPSSampleCount
				}
			}
		}

		// Re-aggregate probe / scheduled tests.
		testTotal += t.TestTotalCount
		testPass += t.TestPassCount
		testFail += t.TestFailCount
		testBalanceFail += t.TestBalanceFailCount
		pw := t.TestPassCount
		if pw <= 0 {
			pw = t.TestTotalCount
		}
		if pw > 0 {
			if t.LatencyMsAvg != nil && *t.LatencyMsAvg > 0 {
				latAvgSum += float64(*t.LatencyMsAvg) * float64(pw)
				latAvgW += pw
			}
			if t.LatencyMsP95 != nil && *t.LatencyMsP95 > 0 {
				latP95Sum += float64(*t.LatencyMsP95) * float64(pw)
				latP95W += pw
			}
		}

		if t.TotalRequests > 0 {
			activeDays++
			latestActiveDay = da
			if da.Stability.ActiveHours > 0 {
				lastDailyStab = da.Stability.StabilityScore
				hasLastDailyStab = true
			}
		}

		// Determine effective day score for cross-day stability ONLY on days with real online traffic.
		// Separate full-qualified days (>= minDecisionReqs, or explicit severe auth/error red-line days)
		// from small pilot fallback days (5..minDecisionReqs-1) so a stray 2-to-19 request day never
		// distorts a high-volume account's cross-day stability.
		dayOps := opsEnabled
		if dr := dayByDate[d]; dr != nil {
			dayOps = dr.DataCompleteness.OpsMonitoringEnabled
		}
		if t.TotalRequests > 0 {
			if effScore, ok := resolveEffectiveDayScore(*da, dayOps, aqCfg, sc); ok {
				er := 0.0
				if t.ErrorRatePct != nil {
					er = *t.ErrorRatePct
				}
				entry := scoredDayEntry{
					date:    d,
					score:   effScore,
					errRate: er,
					reqs:    t.TotalRequests,
				}
				dayAvail := 100.0
				if t.AvailabilityPct != nil {
					dayAvail = *t.AvailabilityPct
				}
				severeAuthRedLine := isSevereAuthFailure(att.ErrorAuthCount, t.TotalRequests, dayAvail)
				if t.TotalRequests >= dailyMinReqs || severeAuthRedLine {
					scoredDays = append(scoredDays, entry)
				} else if t.TotalRequests >= 5 {
					fallbackDays = append(fallbackDays, entry)
				}
			}
		}

		var dayActPtr, dayCostPtr, dayMarginPtr *MicroUSD
		var dayMarginPct, dayROIPct *float64
		if finopsCap != FinOpsCapabilityUnavailable {
			var dayAct MicroUSD
			if t.ActualCost != nil {
				dayAct = *t.ActualCost
			}
			accActualSum += dayAct
			dayActPtr = MicroUSDPtr(dayAct)
			if finopsCap == FinOpsCapabilityFull {
				var dayCost MicroUSD
				if t.AccountCost != nil {
					dayCost = *t.AccountCost
				}
				accAccountSum += dayCost
				dayCostPtr = MicroUSDPtr(dayCost)
				dayMarginPtr = ComputeGrossMargin(dayActPtr, dayCostPtr)
				dayMarginPct = ComputeMarginPct(dayActPtr, dayCostPtr)
				dayROIPct = ComputeROIPct(dayActPtr, dayCostPtr)
			}
		}

		dailySeries = append(dailySeries, PeriodAccountDayPoint{
			Date:             d,
			TotalRequests:    t.TotalRequests,
			SuccessCount:     t.SuccessCount,
			ErrorCount:       t.ErrorCount,
			ExemptErrorCount: t.ExemptErrorCount,
			ErrorRatePct:     copyFloat64Ptr(t.ErrorRatePct),
			HardErrorRatePct: copyFloat64Ptr(t.HardErrorRatePct),
			Error429Count:    att.Error429Count,
			AvailabilityPct:  copyFloat64Ptr(t.AvailabilityPct),
			TTFTP95Ms:        copyIntPtr(t.TTFTP95Ms),
			CacheHitRatePct:  copyFloat64Ptr(t.CacheHitRatePct),
			TPSAvg:           copyFloat64Ptr(t.TPSEffective),
			DailyScore:       copyFloat64Ptr(da.DailyScore),
			DailyGrade:       da.DailyGrade,
			Tier:             da.RechargeRecommendation.Tier,
			TopErrorCategory: att.PrimaryCategory,
			ActualCost:       dayActPtr,
			AccountCost:      dayCostPtr,
			GrossMargin:      dayMarginPtr,
			GrossMarginPct:   dayMarginPct,
			ROIPct:           dayROIPct,
		})
	}

	totalReqs := succCount + errs.Total
	totalCacheInput := usage.totalCacheInputTokens()
	if exactRow != nil {
		clamped := *exactRow
		// Guard against slight TTL-cache skew between cached partial-today daily snapshots and live exact SQL:
		// never report sample counts exceeding the aggregated success_count.
		if succCount >= 0 {
			if clamped.TTFTSampleCount > succCount {
				clamped.TTFTSampleCount = succCount
			}
			if clamped.TPSSampleCount > succCount {
				clamped.TPSSampleCount = succCount
			}
			if clamped.E2ETPSSampleCount > succCount {
				clamped.E2ETPSSampleCount = succCount
			}
		}
		usage.applyExactQuantiles(clamped)
	}

	var latAvgPtr, latP95Ptr *int64
	if latAvgW > 0 {
		latAvgPtr = dailyInt64Ptr(int64(math.Round(latAvgSum / float64(latAvgW))))
	}
	if latP95W > 0 {
		latP95Ptr = dailyInt64Ptr(int64(math.Round(latP95Sum / float64(latP95W))))
	}

	pTPSEff, pTPSAvg, pTPSP50, pTPSSamples, pTPSSrc := usage.resolveTPS()
	pTPSOut := usage.tpsOutputTokens
	pTPSMs := usage.tpsDecodeMs
	if pTPSSrc == telemetry.TPSSourceE2EFallback {
		pTPSOut = usage.e2eTPSOutputTokens
		pTPSMs = usage.e2eTPSDurationMs
	}
	var pModelRatioPtr *float64
	if modelRatioW > 0 {
		r := round2(modelRatioSum / float64(modelRatioW))
		pModelRatioPtr = &r
	}
	pTTFTAvg := usage.ttftAvg()
	pTPSPenalty, pTTFTPenalty := computeReportTPSAndTTFTPenalties(
		pTPSSamples, pTPSEff, pTPSSrc, usage.ttftSamples, pTTFTAvg,
	)
	totals := PeriodAccountTotals{
		TotalRequests:            totalReqs,
		SuccessCount:             succCount,
		ErrorCount:               errs.Total,
		ExemptErrorCount:         errs.Exempt,
		ClientVisibleErrorCount:  errs.Visible,
		RecoveredFailoverCount:   errs.Recovered,
		TTFTAvgMs:                pTTFTAvg,
		TTFTP50Ms:                usage.ttftP50(),
		TTFTP95Ms:                usage.ttftP95(),
		DurationP50Ms:            usage.durP50(),
		DurationP95Ms:            usage.durP95(),
		TestTotalCount:           testTotal,
		TestPassCount:            testPass,
		TestFailCount:            testFail,
		TestBalanceFailCount:     testBalanceFail,
		LatencyMsAvg:             latAvgPtr,
		LatencyMsP95:             latP95Ptr,
		CacheHitRatePct:          telemetry.ComputeCacheHitRatePct(usage.cacheReadTokens, totalCacheInput),
		CacheEligibleHitRatePct:  telemetry.ComputeCacheHitRatePct(usage.cacheReadTokens, usage.cacheEligibleInput),
		InputTokens:              usage.inputTokens,
		CacheReadTokens:          usage.cacheReadTokens,
		CacheCreationTokens:      usage.cacheCreationTokens,
		CacheTotalInputTokens:    totalCacheInput,
		CacheEligibleRequests:    usage.cacheEligibleReqs,
		CacheEligibleInputTokens: usage.cacheEligibleInput,
		OutputTokens:             usage.outputTokens,
		TPSSampleCount:           pTPSSamples,
		TPSAvg:                   pTPSAvg,
		TPSP50:                   pTPSP50,
		TPSEffective:             pTPSEff,
		TPSSource:                pTPSSrc,
		TPSOutputTokens:          pTPSOut,
		TPSDecodeMs:              pTPSMs,
		TPSPenalty:               round2(pTPSPenalty),
		TTFTPenalty:              round2(pTTFTPenalty),
		ModelTTFTRatio:           pModelRatioPtr,
	}
	if totalReqs > 0 {
		if opsEnabled {
			errPct, availPct := telemetry.ComputeRates(totalReqs, errs.Total, true)
			totals.ErrorRatePct = errPct
			totals.AvailabilityPct = availPct
			totals.HardErrorRatePct = dailyFloatPtr(round2(float64(errs.HardCount()) / float64(totalReqs) * 100.0))
			totals.Rate429Pct = dailyFloatPtr(round2(float64(errs.Err429) / float64(totalReqs) * 100.0))
			totals.FailoverBleedRatePct = dailyFloatPtr(round2(float64(errs.Recovered) / float64(totalReqs) * 100.0))
		} else {
			totals.AvailabilityPct = dailyFloatPtr(round2(float64(succCount) / float64(totalReqs) * 100.0))
		}
	}
	if testTotal > 0 {
		totals.TestPassRatePct = dailyFloatPtr(round2(float64(testPass) / float64(testTotal) * 100.0))
	}
	if finopsCap != FinOpsCapabilityUnavailable {
		totals.ActualCost = MicroUSDPtr(accActualSum)
		if finopsCap == FinOpsCapabilityFull {
			totals.AccountCost = MicroUSDPtr(accAccountSum)
			totals.GrossMargin = ComputeGrossMargin(totals.ActualCost, totals.AccountCost)
			totals.GrossMarginPct = ComputeMarginPct(totals.ActualCost, totals.AccountCost)
			totals.ROIPct = ComputeROIPct(totals.ActualCost, totals.AccountCost)
		}
	}

	if len(scoredDays) < 2 && len(fallbackDays) > 0 {
		scoredDays = append(scoredDays, fallbackDays...)
		sort.Slice(scoredDays, func(i, j int) bool {
			return scoredDays[i].date < scoredDays[j].date
		})
	}
	crossDay := computeCrossDayStability(len(dates), activeDays, scoredDays)

	persistentErr := isPeriodPersistentErrorStatus(acc, totals, latestActiveDay, now)

	computedScore, hasScore := computePeriodCompositeScore(
		totalReqs,
		errs,
		usage,
		totals,
		crossDay,
		lastDailyStab,
		hasLastDailyStab,
		len(dates),
		opsEnabled,
		aqCfg.Thresholds,
		sc,
		persistentErr,
	)

	rec, keepScore := evaluatePeriodRechargeDecision(
		acc,
		totals,
		errs,
		crossDay,
		len(dates),
		computedScore,
		hasScore,
		opsEnabled,
		aqCfg.Thresholds,
		sc,
		persistentErr,
	)

	var periodScorePtr *float64
	if keepScore && hasScore {
		s := round2(computedScore)
		periodScorePtr = &s
	}

	grade := dailyGradeFromScore(periodScorePtr)
	rec.Grade = grade

	attribution := buildPeriodAnomalyAttribution(acc, totals, errs, crossDay, rec)

	reportStatus := acc.Status
	if acc.IsDeleted {
		reportStatus = "deleted"
	}

	return PeriodAccountReport{
		AccountID:              acc.ID,
		Name:                   acc.Name,
		Platform:               acc.Platform,
		Type:                   acc.Type,
		Status:                 reportStatus,
		IsDeleted:              acc.IsDeleted,
		CurrentPriority:        acc.Priority,
		PeriodScore:            periodScorePtr,
		PeriodGrade:            grade,
		RechargeRecommendation: rec,
		Totals:                 totals,
		CrossDayStability:      crossDay,
		DailySeries:            dailySeries,
		AnomalyAttribution:     attribution,
	}
}

func resolveEffectiveDayScore(
	da DailyAccountReport,
	opsEnabled bool,
	aqCfg telemetry.AccountQualityConfig,
	sc telemetry.ScoringConfig,
) (float64, bool) {
	if da.Totals.TotalRequests <= 0 {
		return 0, false
	}
	if da.DailyScore != nil {
		return *da.DailyScore, true
	}
	if da.Totals.TotalRequests < 5 {
		return 0, false
	}
	// Prefer request-weighted hourly scores if available.
	var sSum float64
	var wSum int64
	for _, hb := range da.Hourly {
		if hb.HourScore != nil && hb.TotalRequests > 0 {
			sSum += *hb.HourScore * float64(hb.TotalRequests)
			wSum += hb.TotalRequests
		}
	}
	if wSum > 0 {
		return round2(clampFloat(sSum/float64(wSum), 0, 100)), true
	}
	// Fallback: compute single-window score from day totals & attribution.
	dayErrs := dailyErrorCounts{
		Total:     da.Totals.ErrorCount,
		Exempt:    da.Totals.ExemptErrorCount,
		Recovered: da.Totals.RecoveredFailoverCount,
		Visible:   da.Totals.ClientVisibleErrorCount,
		Auth:      da.AnomalyAttribution.ErrorAuthCount,
		Timeout:   da.AnomalyAttribution.ErrorTimeoutCount,
		Err5xx:    da.AnomalyAttribution.Error5xxCount,
		Err429:    da.AnomalyAttribution.Error429Count,
		Other4xx:  da.AnomalyAttribution.ErrorOther4xxCount,
		Other:     da.AnomalyAttribution.ErrorOtherCount,
	}
	var dayUsage weightedLatencyAgg
	ttftSamples, tw := dailyAccountTTFTSamples(da)
	dayUsage.ttftSamples = ttftSamples
	if tw > 0 {
		if da.Totals.TTFTAvgMs != nil {
			dayUsage.ttftAvgSum = float64(*da.Totals.TTFTAvgMs) * float64(tw)
			dayUsage.ttftAvgW = tw
		}
		if da.Totals.TTFTP50Ms != nil {
			dayUsage.ttftP50Sum = float64(*da.Totals.TTFTP50Ms) * float64(tw)
			dayUsage.ttftP50W = tw
		}
		if da.Totals.TTFTP95Ms != nil {
			dayUsage.ttftP95Sum = float64(*da.Totals.TTFTP95Ms) * float64(tw)
			dayUsage.ttftP95W = tw
		}
	}
	if da.Totals.SuccessCount > 0 {
		if da.Totals.DurationP50Ms != nil {
			dayUsage.durP50Sum = float64(*da.Totals.DurationP50Ms) * float64(da.Totals.SuccessCount)
			dayUsage.durP50W = da.Totals.SuccessCount
		}
		if da.Totals.DurationP95Ms != nil {
			dayUsage.durP95Sum = float64(*da.Totals.DurationP95Ms) * float64(da.Totals.SuccessCount)
			dayUsage.durP95W = da.Totals.SuccessCount
		}
	}
	s, ok := dailySingleWindowScore(
		da.Totals.TotalRequests,
		dayErrs,
		dayUsage,
		opsEnabled,
		aqCfg.AuthErrorImmediateUnhealthy,
		aqCfg.Thresholds,
		sc,
	)
	if !ok {
		return 0, false
	}
	return round2(s), true
}

func computeCrossDayStability(totalDays, activeDays int, scored []scoredDayEntry) CrossDayStability {
	st := CrossDayStability{
		TotalDays:      totalDays,
		ActiveDays:     activeDays,
		QualifiedDays:  len(scored),
		TrendDirection: TrendDirectionStable,
	}
	if len(scored) == 0 {
		return st
	}

	var (
		sum      float64
		worstIdx = 0
		bestIdx  = 0
	)
	for i, entry := range scored {
		sum += entry.score
		switch {
		case entry.score >= 75.0:
			st.HealthyDays++
		case entry.score >= 50.0:
			st.DegradedDays++
		default:
			st.UnhealthyDays++
		}
		if entry.score < scored[worstIdx].score-1e-6 ||
			(math.Abs(entry.score-scored[worstIdx].score) <= 1e-6 && entry.errRate > scored[worstIdx].errRate) {
			worstIdx = i
		}
		if entry.score > scored[bestIdx].score+1e-6 {
			bestIdx = i
		}
	}

	n := float64(len(scored))
	var (
		wSum             float64
		wScoreSum        float64
		wQualityCredit   float64
		wUnhealthyWeight float64
	)
	for idx, entry := range scored {
		r := entry.reqs
		if r < 1 {
			r = 1
		}
		// Gentle chronological recency weighting (0.80 oldest -> 1.20 most recent when >=3 days)
		// rewards recovered channels and flags recent degradations earlier.
		recency := 1.0
		if len(scored) >= 3 {
			recency = 0.80 + 0.40*float64(idx)/float64(len(scored)-1)
		}
		w := math.Sqrt(float64(r)) * recency
		wSum += w
		wScoreSum += entry.score * w
		switch {
		case entry.score >= 75.0:
			wQualityCredit += 1.0 * w
		case entry.score >= 50.0:
			// Continuous linear transition from 0.55 (at 50) to 1.00 (at 75) to avoid a cliff drop at 74.9.
			wQualityCredit += (0.55 + 0.45*(entry.score-50.0)/25.0) * w
		default:
			wUnhealthyWeight += w
		}
	}

	mean := sum / n
	wMean := wScoreSum / math.Max(wSum, 1e-9)
	var varSq, wVarSq float64
	for idx, entry := range scored {
		d := entry.score - mean
		varSq += d * d
		r := entry.reqs
		if r < 1 {
			r = 1
		}
		recency := 1.0
		if len(scored) >= 3 {
			recency = 0.80 + 0.40*float64(idx)/float64(len(scored)-1)
		}
		w := math.Sqrt(float64(r)) * recency
		wd := entry.score - wMean
		wVarSq += wd * wd * w
	}
	stddev := math.Sqrt(varSq / n)
	cv := stddev / math.Max(mean, 1.0)
	wStddev := math.Sqrt(wVarSq / math.Max(wSum, 1e-9))
	wCV := wStddev / math.Max(wMean, 1.0)

	st.HealthyDayRatio = round4(float64(st.HealthyDays) / n)
	st.ScoreMean = dailyFloatPtr(round2(mean))
	st.ScoreStddev = round2(stddev)
	st.ScoreCV = round4(cv)
	st.WorstDay = scored[worstIdx].date
	st.WorstDayScore = dailyFloatPtr(round2(scored[worstIdx].score))
	st.BestDay = scored[bestIdx].date
	st.BestDayScore = dailyFloatPtr(round2(scored[bestIdx].score))

	// Chronological trend: average of second half minus average of first half.
	if len(scored) >= 2 {
		mid := len(scored) / 2
		var firstSum, secondSum float64
		for _, e := range scored[:mid] {
			firstSum += e.score
		}
		for _, e := range scored[mid:] {
			secondSum += e.score
		}
		firstAvg := firstSum / float64(mid)
		secondAvg := secondSum / float64(len(scored)-mid)
		delta := round2(secondAvg - firstAvg)
		st.TrendDelta = delta
		switch {
		case delta >= 3.0:
			st.TrendDirection = TrendDirectionImproving
		case delta <= -3.0:
			st.TrendDirection = TrendDirectionDeclining
		default:
			st.TrendDirection = TrendDirectionStable
		}
	}

	// Stability score (0..100): sqrt(reqs)-weighted smooth quality credit minus weighted CV and unhealthy ratio.
	weightedQuality := wQualityCredit / math.Max(wSum, 1e-9)
	unhealthyRatio := wUnhealthyWeight / math.Max(wSum, 1e-9)
	stab := clampFloat(100.0*weightedQuality-50.0*wCV-40.0*unhealthyRatio, 0, 100)
	st.StabilityScore = round2(stab)

	return st
}

func isPeriodPersistentErrorStatus(
	acc telemetry.AccountRuntimeRow,
	totals PeriodAccountTotals,
	latestActiveDay *DailyAccountReport,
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
	if latestActiveDay != nil {
		for h := len(latestActiveDay.Hourly) - 1; h >= 0; h-- {
			if latestActiveDay.Hourly[h].TotalRequests > 0 {
				return latestActiveDay.Hourly[h].SuccessCount == 0 && latestActiveDay.Hourly[h].ErrorCount > 0
			}
		}
	}
	return true
}

func computePeriodCompositeScore(
	totalReqs int64,
	errs dailyErrorCounts,
	usage weightedLatencyAgg,
	totals PeriodAccountTotals,
	crossDay CrossDayStability,
	lastDailyStab float64,
	hasLastDailyStab bool,
	daysCount int,
	opsEnabled bool,
	thresholds telemetry.Thresholds,
	sc telemetry.ScoringConfig,
	persistentErr bool,
) (float64, bool) {
	// Online-first scheduled test coverage factor: taper synthetic tests to 0 when online traffic is abundant.
	fCov := 0.0
	probeAvail := false
	probeScore := 0.0
	effTestTotal, effTestPassRate := effectiveNonBalanceTestStats(
		totals.TestTotalCount, totals.TestPassCount, totals.TestBalanceFailCount,
		sc.Reliability.EffectiveExemptNonUpstream(),
	)
	if effTestTotal > 0 {
		probeAvail = true
		activeScale := crossDay.ActiveDays
		if activeScale < 1 {
			activeScale = 1
		}
		onlineThresh := int64(50 * activeScale)
		onlineTaper := 1.0
		if totalReqs >= onlineThresh {
			onlineTaper = 0.0
		} else if totalReqs > 0 {
			onlineTaper = 1.0 - float64(totalReqs)/float64(onlineThresh)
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

	useCrossDay := crossDay.ActiveDays >= 2 && crossDay.QualifiedDays >= 2
	wRelBase, wTTFTBase, wLatBase, wJitBase, wStabBase := 0.40, 0.20, 0.10, 0.10, 0.20
	if useCrossDay {
		wRelBase, wTTFTBase, wLatBase, wJitBase, wStabBase = 0.38, 0.18, 0.10, 0.10, 0.24
	}

	wProbeBase := wLatBase * fCov
	deltaW := wLatBase - wProbeBase

	var wSum, scoreSum float64

	// 1. Reliability (using EffectiveWeights honoring explicit 0.0 weights)
	if opsEnabled && totalReqs > 0 {
		rSev := dailySeverityPenaltyRate(totalReqs, errs, sc.Reliability)
		sRel := dailyReliabilityScore(rSev, thresholds.ErrorRateGoodPct/100.0, thresholds.ErrorRateWarnPct/100.0)
		wRel := wRelBase + 0.25*deltaW
		scoreSum += wRel * sRel
		wSum += wRel
	}

	// 2. Model-Normalized TTFT (70% peer-relative + 30% absolute guard; never inflates >10s channels)
	var modelRatioVal float64
	useModelRatio := totals.ModelTTFTRatio != nil && *totals.ModelTTFTRatio > 0
	if useModelRatio {
		modelRatioVal = *totals.ModelTTFTRatio
	}
	if sTTFT, ok := computeReportTTFTScore(usage, thresholds, modelRatioVal, useModelRatio, totals.TTFTPenalty); ok {
		wTTFT := wTTFTBase + 0.35*deltaW
		scoreSum += wTTFT * sTTFT
		wSum += wTTFT
	}

	// 3a. Scheduled/manual probe LatencyMS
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

	// 4. Jitter / Tail stability
	if sJitter, ok := dailyJitterScore(usage); ok {
		scoreSum += wJitBase * sJitter
		wSum += wJitBase
	}

	// 5. Cross-day stability (weight 0.20 when active_days >= 2) else single-day stability (0.15, only when active_days >= 1)
	if useCrossDay {
		scoreSum += wStabBase * crossDay.StabilityScore
		wSum += wStabBase
	} else if crossDay.ActiveDays >= 1 && hasLastDailyStab {
		scoreSum += wStabBase * lastDailyStab
		wSum += wStabBase
	}

	if wSum <= 0 {
		if persistentErr {
			return 0.0, true
		}
		return 0.0, false
	}

	score := clampFloat(scoreSum/wSum-totals.TPSPenalty-totals.TTFTPenalty, 0, 100)

	// Period severe hard-cap guardrails.
	availPct := 100.0
	if totals.AvailabilityPct != nil {
		availPct = *totals.AvailabilityPct
	}
	if isSevereAuthFailure(errs.Auth, totalReqs, availPct) {
		score = math.Min(score, 35.0)
	}
	if persistentErr {
		score = math.Min(score, 25.0)
	}
	if crossDay.ActiveDays >= 2 && crossDay.QualifiedDays >= 2 && float64(crossDay.UnhealthyDays)/float64(crossDay.QualifiedDays) >= 0.50 {
		score = math.Min(score, 45.0)
	}
	if totalReqs > 0 && effTestTotal >= 2 && effTestPassRate != nil && *effTestPassRate < 50.0 && totals.SuccessCount < 20 {
		score = math.Min(score, 45.0)
	}

	return clampFloat(score, 0, 100), true
}

func evaluatePeriodRechargeDecision(
	acc telemetry.AccountRuntimeRow,
	totals PeriodAccountTotals,
	errs dailyErrorCounts,
	crossDay CrossDayStability,
	daysCount int,
	periodScore float64,
	hasScore bool,
	opsEnabled bool,
	thresholds telemetry.Thresholds,
	sc telemetry.ScoringConfig,
	persistentErr bool,
) (RechargeRecommendation, bool) {
	dailyMin := sc.Daily.MinRequestsForDecision
	if dailyMin <= 0 {
		dailyMin = 20
	}
	dailyStrong := sc.Daily.StrongTopupMinRequests
	if dailyStrong <= 0 {
		dailyStrong = 80
	}

	activeScale := crossDay.ActiveDays
	if activeScale < 1 {
		activeScale = 1
	}
	if activeScale > 3 {
		activeScale = 3
	}
	minDecisionReqs := dailyMin * activeScale
	strongTopupMinReqs := dailyStrong * activeScale

	volumeTier := periodVolumeTier(totals.TotalRequests, minDecisionReqs, strongTopupMinReqs, activeScale)

	// C0: Soft-deleted and manually disabled accounts are strictly excluded from recharge decisions.
	if acc.IsDeleted || strings.EqualFold(strings.TrimSpace(acc.Status), "deleted") {
		return RechargeRecommendation{
			Tier:       RechargeTierExcludedDisabled,
			Label:      "已删除不参评",
			Grade:      "NA",
			Confidence: "excluded",
			VolumeTier: volumeTier,
			Reasons:    []string{"账号已软删除，历史流量计入全池对账，但不参与周期充值评估"},
		}, false
	}
	if strings.EqualFold(strings.TrimSpace(acc.Status), "disabled") {
		return RechargeRecommendation{
			Tier:       RechargeTierExcludedDisabled,
			Label:      "已停用不参评",
			Grade:      "NA",
			Confidence: "excluded",
			VolumeTier: volumeTier,
			Reasons:    []string{"账号处于手动停用状态，不参与周期充值评估"},
		}, false
	}

	confidence := computePeriodConfidence(
		totals.TotalRequests,
		totals.TestTotalCount,
		opsEnabled,
		minDecisionReqs,
		strongTopupMinReqs,
		daysCount,
		crossDay.ActiveDays,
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
	unhealthyRatio := 0.0
	if crossDay.QualifiedDays > 0 {
		unhealthyRatio = float64(crossDay.UnhealthyDays) / float64(crossDay.QualifiedDays)
	}

	// C1: Stop Top-up red lines.
	stopReasons := make([]string, 0, 5)
	if persistentErr {
		stopReasons = append(stopReasons, "账号持续处于异常状态（status=error）且未恢复")
	}
	if isSevereAuthFailure(errs.Auth, totals.TotalRequests, availPct) {
		stopReasons = append(stopReasons, fmt.Sprintf("周期内触发 %d 次真实鉴权失败（401/403），存在凭证失效或封号风险", errs.Auth))
	}
	if confidence != ConfidenceInsufficientData {
		if crossDay.ActiveDays >= 2 && crossDay.QualifiedDays >= 2 && unhealthyRatio >= 0.50 {
			stopReasons = append(stopReasons, fmt.Sprintf("跨天稳定性严重不达标：%d/%d 个评估日低于 50 分", crossDay.UnhealthyDays, crossDay.QualifiedDays))
		}
		if hasScore && periodScore < 50.0 {
			stopReasons = append(stopReasons, fmt.Sprintf("周期综合得分过低（%.1f < 50）", periodScore))
		}
		if opsEnabled && errRatePct >= 15.0 {
			stopReasons = append(stopReasons, fmt.Sprintf("周期真实上游错误率过高（%.1f%% >= 15%%）", errRatePct))
		}
		if totals.TotalRequests > 0 && availPct < 85.0 {
			stopReasons = append(stopReasons, fmt.Sprintf("周期可用率过低（%.1f%% < 85%%）", availPct))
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
			stopReasons = append(stopReasons, fmt.Sprintf("周期真实上游错误率 %.1f%%，其中 %.1f%% 被 Failover 切流掩盖", errRatePct, bleedRatePct))
		}
		return RechargeRecommendation{
			Tier:       RechargeTierStopTopup,
			Label:      "建议停充",
			Confidence: confidence,
			VolumeTier: volumeTier,
			Reasons:    stopReasons,
		}, hasScore
	}

	// C2: Insufficient Data.
	if confidence == ConfidenceInsufficientData {
		insuffReasons := make([]string, 0, 2)
		balNote := formatBalanceFailSuffix(totals.TestBalanceFailCount)
		if totals.TestTotalCount > 0 && totals.TestPassRatePct != nil && *totals.TestPassRatePct < 50.0 {
			insuffReasons = append(insuffReasons, fmt.Sprintf(
				"周期内在线流量不足（仅 %d 次，低于评估门槛 %d 次，活跃 %d/%d 天），保持中性不参评；另检测到定时测速通过率偏低（%.0f%%，%d/%d%s），请核查测速模型配置或通道状态",
				totals.TotalRequests, minDecisionReqs, crossDay.ActiveDays, daysCount, *totals.TestPassRatePct, totals.TestPassCount, totals.TestTotalCount, balNote,
			))
		} else if totals.TestTotalCount > 0 {
			insuffReasons = append(insuffReasons, fmt.Sprintf(
				"周期内在线流量不足（仅 %d 次，低于评估门槛 %d 次，活跃 %d/%d 天），保持中性不参评（定时测速通过 %d/%d%s 仅供参考）",
				totals.TotalRequests, minDecisionReqs, crossDay.ActiveDays, daysCount, totals.TestPassCount, totals.TestTotalCount, balNote,
			))
		} else {
			insuffReasons = append(insuffReasons, fmt.Sprintf(
				"周期内请求仅 %d 次（低于评估门槛 %d 次，活跃 %d/%d 天），保持中性不误判",
				totals.TotalRequests, minDecisionReqs, crossDay.ActiveDays, daysCount,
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

	// C3: Strong Top-up (v2: model-relative TTFT gate + TPS >= 25 guardrail).
	strongTopupTTFTMs := dailyStrongTopupTTFTMs(thresholds)
	ttftOK := totals.TTFTP95Ms == nil || *totals.TTFTP95Ms <= strongTopupTTFTMs
	if totals.ModelTTFTRatio != nil && *totals.ModelTTFTRatio > 0 {
		ttftOK = *totals.ModelTTFTRatio <= 1.35
	}
	ttftAvgBlocksStrong := totals.TTFTPenalty > 0
	tpsBlocksStrong := totals.TPSSampleCount >= dailyTPSMinDecisionSamp &&
		totals.TPSEffective != nil && *totals.TPSEffective < dailyTPSBlockStrongTopup
	tpsSevereReduce := totals.TPSSampleCount >= dailyTPSMinDecisionSamp &&
		totals.TPSEffective != nil && *totals.TPSEffective < dailyTPSReduceObserve
	crossDayOKForStrong := crossDay.QualifiedDays == 0 || (crossDay.HealthyDayRatio >= 0.80 && crossDay.UnhealthyDays == 0)

	if confidence == ConfidenceHigh &&
		hasScore && periodScore >= 85.0 &&
		errRatePct <= 3.0 &&
		hardErrRatePct <= 1.5 &&
		errs.Auth == 0 &&
		ttftOK &&
		!ttftAvgBlocksStrong &&
		!tpsBlocksStrong &&
		crossDayOKForStrong {
		reasons := []string{
			fmt.Sprintf("周期综合得分 %.1f，跨天稳定优异（活跃 %d/%d 天，达标率 %.0f%%，无异常日）", periodScore, crossDay.ActiveDays, daysCount, crossDay.HealthyDayRatio*100.0),
			fmt.Sprintf("吞吐充分（%d 次请求），扣分错率 %.2f%% / 硬错率 %.2f%%", totals.TotalRequests, errRatePct, hardErrRatePct),
		}
		if totals.TTFTP95Ms != nil {
			reasons = append(reasons, fmt.Sprintf("首字响应 P95 %dms，长期体感流畅", *totals.TTFTP95Ms))
		}
		return RechargeRecommendation{
			Tier:       RechargeTierStrongTopup,
			Label:      "强烈推荐加仓",
			Confidence: confidence,
			VolumeTier: volumeTier,
			Reasons:    reasons,
		}, true
	}

	// C4: Maintain (v2: blocks <18 TPS severe slow channels from Maintain).
	crossDayOKForMaintain := crossDay.QualifiedDays == 0 || (crossDay.HealthyDayRatio >= 0.60 && unhealthyRatio < 0.30)
	isolatedAuthOK := errs.Auth == 0 || (totals.TotalRequests >= 100 && float64(errs.Auth)*100.0/float64(totals.TotalRequests) < 0.5 && availPct >= 98.0)
	if (confidence == ConfidenceHigh || confidence == ConfidenceMedium) &&
		hasScore && periodScore >= 70.0 &&
		errRatePct <= 6.0 &&
		bleedRatePct < 5.0 &&
		isolatedAuthOK &&
		!tpsSevereReduce &&
		crossDayOKForMaintain {
		reasons := []string{
			fmt.Sprintf("周期综合得分 %.1f，整体运行稳健（扣分错率 %.2f%%，活跃 %d/%d 天，达标率 %.0f%%）", periodScore, errRatePct, crossDay.ActiveDays, daysCount, crossDay.HealthyDayRatio*100.0),
		}
		if ttftAvgBlocksStrong && totals.TTFTAvgMs != nil {
			reasons = append(reasons, fmt.Sprintf("周期首字 TTFT 均值 %.1fs 超过 10s 红线（已强制扣分 -%.1f），暂不建议加仓", float64(*totals.TTFTAvgMs)/1000.0, totals.TTFTPenalty))
		} else if tpsBlocksStrong && totals.TPSEffective != nil {
			reasons = append(reasons, fmt.Sprintf("周期输出吞吐偏低（%.1f TPS < 25），暂不建议加仓，维持观察", *totals.TPSEffective))
		} else if errs.Auth > 0 {
			reasons = append(reasons, fmt.Sprintf("周期内存在 %d 次偶发 401/403（占比 %.2f%%，整体可用率 %.2f%%），建议顺手核查", errs.Auth, float64(errs.Auth)*100.0/float64(totals.TotalRequests), availPct))
		} else if confidence == ConfidenceMedium {
			reasons = append(reasons, fmt.Sprintf("当前样本置信度为中等（请求 %d 次，需达到 %d 次方可进入强烈加仓）", totals.TotalRequests, strongTopupMinReqs))
		} else if !crossDayOKForStrong {
			reasons = append(reasons, fmt.Sprintf("跨天达标率 %.0f%%（异常日 %d 天），建议维持配额持续观察", crossDay.HealthyDayRatio*100.0, crossDay.UnhealthyDays))
		} else if !ttftOK && totals.TTFTP95Ms != nil {
			reasons = append(reasons, fmt.Sprintf("首字 P95 为 %dms（略高于 %dms 推荐加仓线），建议维持当前配额", *totals.TTFTP95Ms, strongTopupTTFTMs))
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
	obsReasons := make([]string, 0, 7)
	if totals.TTFTPenalty > 0 && totals.TTFTAvgMs != nil {
		obsReasons = append(obsReasons, fmt.Sprintf("周期首字 TTFT 均值 %.1fs 超过 10s 红线（已强制扣分 -%.1f），建议降额观察", float64(*totals.TTFTAvgMs)/1000.0, totals.TTFTPenalty))
	}
	if tpsSevereReduce && totals.TPSEffective != nil {
		obsReasons = append(obsReasons, fmt.Sprintf("周期输出吞吐严重偏低（%.1f TPS < 18），建议降额观察", *totals.TPSEffective))
	}
	if hasScore && periodScore < 70.0 {
		obsReasons = append(obsReasons, fmt.Sprintf("周期综合得分偏低（%.1f），建议降额观察", periodScore))
	}
	if crossDay.UnhealthyDays > 0 {
		obsReasons = append(obsReasons, fmt.Sprintf("周期内出现 %d 个异常日（最差日 %s，得分 %.1f）", crossDay.UnhealthyDays, crossDay.WorstDay, derefFloat(crossDay.WorstDayScore)))
	} else if crossDay.QualifiedDays > 0 && crossDay.HealthyDayRatio < 0.60 {
		obsReasons = append(obsReasons, fmt.Sprintf("跨天达标率偏低（%.0f%%，%d/%d 天达标）", crossDay.HealthyDayRatio*100.0, crossDay.HealthyDays, crossDay.QualifiedDays))
	}
	if crossDay.TrendDirection == TrendDirectionDeclining {
		obsReasons = append(obsReasons, fmt.Sprintf("周期后半段质量呈下滑趋势（趋势差 %.1f 分）", crossDay.TrendDelta))
	}
	if errs.Auth > 0 {
		obsReasons = append(obsReasons, fmt.Sprintf("周期内存在 %d 次真实鉴权错误（401/403），需核查凭证状态", errs.Auth))
	}
	if opsEnabled && errRatePct > 6.0 {
		obsReasons = append(obsReasons, fmt.Sprintf("周期真实上游错误率偏高（%.1f%%）", errRatePct))
	}
	if opsEnabled && bleedRatePct >= 3.0 {
		obsReasons = append(obsReasons, fmt.Sprintf("存在 Failover 隐性失血：真实错率 %.1f%% 中 %.1f%% 被切流掩盖", errRatePct, bleedRatePct))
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

func computePeriodConfidence(
	totalReqs, _ int64,
	opsEnabled bool,
	minDecisionReqs, strongTopupMinReqs int,
	daysCount, activeDays int,
) string {
	// Scheduled probe tests are auxiliary signals and must NEVER bypass the online traffic
	// threshold to grade an idle/low-traffic account D or trigger stop_topup.
	if totalReqs < int64(minDecisionReqs) {
		return ConfidenceInsufficientData
	}
	if !opsEnabled {
		return ConfidenceLow
	}
	if totalReqs >= int64(strongTopupMinReqs) && (daysCount <= 1 || activeDays >= 2) {
		return ConfidenceHigh
	}
	return ConfidenceMedium
}

func periodVolumeTier(totalReqs int64, minDecisionReqs, strongTopupMinReqs, activeScale int) string {
	switch {
	case totalReqs >= int64(1000*activeScale):
		return VolumeTierCoreHigh
	case totalReqs >= int64(strongTopupMinReqs):
		return VolumeTierRegular
	case totalReqs >= int64(minDecisionReqs):
		return VolumeTierPilot
	default:
		return VolumeTierMinimal
	}
}

func buildPeriodAnomalyAttribution(
	acc telemetry.AccountRuntimeRow,
	totals PeriodAccountTotals,
	errs dailyErrorCounts,
	crossDay CrossDayStability,
	rec RechargeRecommendation,
) DailyAnomalyAttribution {
	primary := dailyTopErrorCategory(errs)
	bleedMasked := totals.FailoverBleedRatePct != nil && *totals.FailoverBleedRatePct >= 3.0
	topCats := topErrorCategories(errs, 2)

	notes := make([]string, 0, 6)
	if bleedMasked && totals.ErrorRatePct != nil {
		notes = append(notes, fmt.Sprintf(
			"周期真实上游错误率 %.1f%%，其中 %.1f%% 被 Failover 切流掩盖（%d 次）",
			*totals.ErrorRatePct, *totals.FailoverBleedRatePct, totals.RecoveredFailoverCount,
		))
	}
	if note := formatTopErrorCategoriesNote(topCats); note != "" {
		notes = append(notes, note)
	}
	if crossDay.WorstDay != "" && crossDay.WorstDayScore != nil && *crossDay.WorstDayScore < 75.0 {
		notes = append(notes, fmt.Sprintf("最差表现日：%s（日分 %.1f）", crossDay.WorstDay, *crossDay.WorstDayScore))
	}
	if crossDay.TrendDirection == TrendDirectionDeclining {
		notes = append(notes, fmt.Sprintf("周期趋势走弱（后半段较前半段 %.1f 分）", crossDay.TrendDelta))
	} else if crossDay.TrendDirection == TrendDirectionImproving {
		notes = append(notes, fmt.Sprintf("周期趋势向好（后半段较前半段 +%.1f 分）", crossDay.TrendDelta))
	}
	if totals.TestTotalCount > 0 && totals.TestPassRatePct != nil && *totals.TestPassRatePct < 80.0 {
		notes = append(notes, fmt.Sprintf(
			"定时测速通过率 %.0f%% (%d/%d)%s",
			*totals.TestPassRatePct, totals.TestPassCount, totals.TestTotalCount, formatBalanceFailSuffix(totals.TestBalanceFailCount),
		))
	}
	if totals.TPSSampleCount >= 3 && totals.TPSEffective != nil {
		tpsVal := *totals.TPSEffective
		switch {
		case tpsVal < 15.0:
			notes = append(notes, fmt.Sprintf(
				"周期输出吞吐速度严重偏低（%.1f TPS < 15，样本 %d 条），建议排查渠道限速或负载",
				tpsVal, totals.TPSSampleCount,
			))
		case tpsVal < 25.0:
			notes = append(notes, fmt.Sprintf(
				"周期输出吞吐速度偏低（%.1f TPS < 25，低于 30+ 正常基线，样本 %d 条）",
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

	summary := buildChinesePeriodSummary(acc, totals, errs, crossDay, bleedMasked, rec, topCats)

	return DailyAnomalyAttribution{
		PrimaryCategory:     primary,
		ErrorAuthCount:      errs.Auth,
		ErrorTimeoutCount:   errs.Timeout,
		Error5xxCount:       errs.Err5xx,
		Error429Count:       errs.Err429,
		ErrorOther4xxCount:  errs.Other4xx,
		ErrorOtherCount:     errs.Other,
		ExemptErrorCount:    errs.Exempt,
		BurstHours:          []int{},
		FailoverBleedMasked: bleedMasked,
		Summary:             summary,
		AttributionNotes:    notes,
	}
}

func buildChinesePeriodSummary(
	acc telemetry.AccountRuntimeRow,
	totals PeriodAccountTotals,
	errs dailyErrorCounts,
	crossDay CrossDayStability,
	bleedMasked bool,
	rec RechargeRecommendation,
	topCats []errorCatCount,
) string {
	if acc.IsDeleted || strings.EqualFold(strings.TrimSpace(acc.Status), "deleted") {
		return "账号已软删除，历史流量计入全池对账，不参与评估"
	}
	if rec.Tier == RechargeTierExcludedDisabled {
		return "账号已手动停用，周期内不参与质量评估"
	}
	if rec.Tier == RechargeTierInsufficientData {
		if totals.TestTotalCount > 0 && totals.TestPassRatePct != nil && *totals.TestPassRatePct < 50.0 {
			return fmt.Sprintf("周期内请求仅 %d 次（活跃 %d/%d 天）暂不评估；定时测速通过率 %.0f%% (%d/%d)%s，请核查测速配置", totals.TotalRequests, crossDay.ActiveDays, crossDay.TotalDays, *totals.TestPassRatePct, totals.TestPassCount, totals.TestTotalCount, formatBalanceFailSuffix(totals.TestBalanceFailCount))
		}
		return fmt.Sprintf("周期内请求仅 %d 次（活跃 %d/%d 天），样本不足暂不评估", totals.TotalRequests, crossDay.ActiveDays, crossDay.TotalDays)
	}
	if strings.EqualFold(acc.Status, "error") && totals.SuccessCount == 0 {
		return "账号周期内持续异常（status=error），无成功请求"
	}
	if errs.Total == 0 && crossDay.UnhealthyDays == 0 {
		if totals.TTFTP95Ms != nil {
			return fmt.Sprintf("周期零扣分报错，活跃 %d/%d 天运行平稳，TTFT P95 %dms", crossDay.ActiveDays, crossDay.TotalDays, *totals.TTFTP95Ms)
		}
		return fmt.Sprintf("周期零扣分报错，活跃 %d/%d 天运行平稳", crossDay.ActiveDays, crossDay.TotalDays)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("活跃 %d/%d 天", crossDay.ActiveDays, crossDay.TotalDays))
	if len(topCats) > 0 {
		names := make([]string, 0, len(topCats))
		for _, c := range topCats {
			names = append(names, c.name)
		}
		b.WriteString(fmt.Sprintf("，主要异常 %s（共 %d 次）", strings.Join(names, "/"), errs.Total))
	} else {
		b.WriteString("，存在延迟或跨天波动")
	}

	if bleedMasked && totals.FailoverBleedRatePct != nil {
		b.WriteString(fmt.Sprintf("，其中 %.1f%% 被 Failover 切流掩盖", *totals.FailoverBleedRatePct))
	} else if crossDay.UnhealthyDays > 0 && crossDay.WorstDay != "" {
		b.WriteString(fmt.Sprintf("，%d 天低于50分（最差 %s）", crossDay.UnhealthyDays, crossDay.WorstDay))
	} else if crossDay.TrendDirection == TrendDirectionDeclining {
		b.WriteString(fmt.Sprintf("，后半段趋势下滑 %.1f 分", crossDay.TrendDelta))
	} else if rec.Tier == RechargeTierStrongTopup || rec.Tier == RechargeTierMaintain {
		b.WriteString("，整体表现稳健")
	}

	return b.String()
}

func assignPeriodRankings(accounts []PeriodAccountReport) {
	assignAccountRankings(
		len(accounts),
		func(i int) *float64 { return accounts[i].PeriodScore },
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

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}
