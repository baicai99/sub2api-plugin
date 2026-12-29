package scoring

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestMicroUSD_DivZeroAndHalfUp(t *testing.T) {
	// 1. Half-Away-From-Zero rounding on positive & negative half-micro boundaries.
	cases := []struct {
		in   string
		want MicroUSD
		json string
	}{
		{"0", 0, "0.000000"},
		{"0.0000004", 0, "0.000000"},
		{"0.0000005", 1, "0.000001"},
		{"0.0000015", 2, "0.000002"},
		{"0.0000025", 3, "0.000003"}, // commercial half-away-from-zero (NOT banker's round-to-even!)
		{"-0.0000004", 0, "0.000000"},
		{"-0.0000005", -1, "-0.000001"},
		{"-0.0000025", -3, "-0.000003"},
		{"128.45012", 128_450_120, "128.450120"},
		{"-5", -5_000_000, "-5.000000"},
		{"1e-6", 1, "0.000001"},
	}

	for _, tc := range cases {
		r, err := ParseDecimalToRat(tc.in)
		if err != nil {
			t.Fatalf("ParseDecimalToRat(%q) failed: %v", tc.in, err)
		}
		got, err := RatToMicroUSD(r)
		if err != nil {
			t.Fatalf("RatToMicroUSD(%q) failed: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("RatToMicroUSD(%q) = %d, want %d", tc.in, got, tc.want)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("json.Marshal(%d) failed: %v", got, err)
		}
		if string(raw) != tc.json {
			t.Fatalf("json.Marshal(%d) = %s, want %s", got, string(raw), tc.json)
		}
		if strings.ContainsAny(string(raw), "eE") {
			t.Fatalf("MicroUSD JSON must never emit scientific notation: %s", string(raw))
		}
		var roundtrip MicroUSD
		if err := json.Unmarshal(raw, &roundtrip); err != nil {
			t.Fatalf("json.Unmarshal(%s) failed: %v", string(raw), err)
		}
		if roundtrip != got {
			t.Fatalf("roundtrip mismatch: got %d, want %d", roundtrip, got)
		}
	}

	// 2. Extreme int64 boundaries (math.MinInt64 / math.MaxInt64) format cleanly without overflow.
	minVal := MicroUSD(math.MinInt64)
	if minStr := minVal.DecimalString(); minStr != "-9223372036854.775808" {
		t.Fatalf("MinInt64 DecimalString = %q, want -9223372036854.775808", minStr)
	}
	maxVal := MicroUSD(math.MaxInt64)
	if maxStr := maxVal.DecimalString(); maxStr != "9223372036854.775807" {
		t.Fatalf("MaxInt64 DecimalString = %q, want 9223372036854.775807", maxStr)
	}

	// Overflow detection.
	overRat, _ := ParseDecimalToRat("9999999999999.000000")
	if _, err := RatToMicroUSD(overRat); err == nil {
		t.Fatalf("expected overflow error for value exceeding int64 MicroUSD capacity")
	}

	// Invalid decimal syntax rejected (fractions, NaN, Inf, quoted strings).
	for _, bad := range []string{"", "1/3", "NaN", "Inf", "-Inf", `"12.34"`, "abc"} {
		if _, err := ParseDecimalToRat(bad); err == nil {
			t.Fatalf("expected ParseDecimalToRat(%q) to fail", bad)
		}
	}

	// 3. Division by zero and nil operands strictly return nil (never 0 or 100 or NaN/Inf).
	zero := MicroUSD(0)
	pos := MicroUSD(5_000_000)
	if p := ComputeMarginPct(&zero, &pos); p != nil {
		t.Fatalf("expected nil gross_margin_pct when actual_cost == 0, got %v", *p)
	}
	if p := ComputeROIPct(&pos, &zero); p != nil {
		t.Fatalf("expected nil roi_pct when account_cost == 0, got %v", *p)
	}
	if p := ComputeSharePct(&pos, &zero); p != nil {
		t.Fatalf("expected nil share_pct when total == 0, got %v", *p)
	}
	if p := ComputeMarginPct(nil, &pos); p != nil {
		t.Fatalf("expected nil gross_margin_pct when actual_cost is nil, got %v", *p)
	}
	if p := ComputeROIPct(&pos, nil); p != nil {
		t.Fatalf("expected nil roi_pct when account_cost is nil, got %v", *p)
	}
	if m := ComputeGrossMargin(&pos, nil); m != nil {
		t.Fatalf("expected nil gross_margin when account_cost is nil, got %v", *m)
	}

	// Exact 4dp Half-Away-From-Zero percentage verification:
	// actual = 1245.678900, cost = 912.345600 -> margin = 333.333300
	// margin_pct = 333.333300 / 1245.678900 * 100 = 26.7591672... -> 26.7592
	// roi_pct = 333.333300 / 912.345600 * 100 = 36.5358587... -> 36.5359
	act := MicroUSD(1_245_678_900)
	cost := MicroUSD(912_345_600)
	mp := ComputeMarginPct(&act, &cost)
	rp := ComputeROIPct(&act, &cost)
	if mp == nil || *mp != 26.7592 {
		t.Fatalf("ComputeMarginPct = %v, want 26.7592", mp)
	}
	if rp == nil || *rp != 36.5359 {
		t.Fatalf("ComputeROIPct = %v, want 36.5359", rp)
	}
}

func TestFinOps_FourWayReconciliationZeroDrift_30d(t *testing.T) {
	// AC2 anti-fake-green proof:
	// 50 accounts x 12 models x 8 groups (including unassigned group_id=0, soft-deleted group,
	// hard-deleted group, soft-deleted account, negative-margin accounts) x 30 days with 1e-10 micro-dust.
	const (
		numAccounts = 50
		numModels   = 12
		numGroups   = 8
		numDays     = 30
	)

	cfg := telemetry.DefaultConfig()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	baseDay := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	now := baseDay.AddDate(0, 0, numDays+1).UTC()

	accounts := make([]telemetry.AccountRuntimeRow, numAccounts)
	for i := 0; i < numAccounts; i++ {
		status := "active"
		isDeleted := false
		if i == numAccounts-1 {
			status = "deleted"
			isDeleted = true
		} else if i == numAccounts-2 {
			status = "disabled"
		}
		accounts[i] = telemetry.AccountRuntimeRow{
			ID:          int64(1000 + i),
			Name:        fmt.Sprintf("acct-%02d", i),
			Platform:    "anthropic",
			Type:        "oauth",
			Status:      status,
			Schedulable: status == "active",
			Priority:    10 + i,
			IsDeleted:   isDeleted,
		}
	}

	modelNames := make([]string, numModels)
	for m := 0; m < numModels; m++ {
		modelNames[m] = fmt.Sprintf("claude-model-%02d", m)
	}

	groupIDs := []int64{0, 101, 102, 103, 104, 105, 106, 107}

	// Prove first that naive float64 rounding per bucket across 1e-10 micro-dust drifts!
	var naiveFloatPool, naiveFloatAccounts float64
	dailyReports := make([]*DailyReport, 0, numDays)
	dates := make([]string, 0, numDays)

	for d := 0; d < numDays; d++ {
		dayStartLocal := baseDay.AddDate(0, 0, d)
		dayEndLocal := dayStartLocal.AddDate(0, 0, 1)
		dateStr := dayStartLocal.Format("2006-01-02")
		dates = append(dates, dateStr)

		accActRat := make([]*big.Rat, numAccounts)
		accCostRat := make([]*big.Rat, numAccounts)
		grpActRat := make([]*big.Rat, numGroups)
		grpCostRat := make([]*big.Rat, numGroups)
		grpReqs := make([]int64, numGroups)
		mdlActRat := make([]*big.Rat, numModels)
		mdlCostRat := make([]*big.Rat, numModels)
		mdlReqs := make([]int64, numModels)

		for i := range accActRat {
			accActRat[i] = new(big.Rat)
			accCostRat[i] = new(big.Rat)
		}
		for i := range grpActRat {
			grpActRat[i] = new(big.Rat)
			grpCostRat[i] = new(big.Rat)
		}
		for i := range mdlActRat {
			mdlActRat[i] = new(big.Rat)
			mdlCostRat[i] = new(big.Rat)
		}

		poolActRat := new(big.Rat)
		poolCostRat := new(big.Rat)

		// Generate deterministic micro-transactions with 1e-10 fractional dust that assign to
		// (account, group, model) identically so exact unrounded sums match across all 4 dimensions.
		for i := 0; i < numAccounts; i++ {
			gIdx := (i + d) % numGroups
			mIdx := (i*3 + d) % numModels

			// 1e-10 dust: e.g. 0.0000003333 USD per unit * 7 units -> causes independent 1e-6 rounding drift.
			actVal := big.NewRat(int64(137_000_333+(i*19+d*7)*100_003), 10_000_000_000) // ~0.0137.. + 1e-10 dust
			// Accounts i%7==0 have negative margin (cost > actual).
			var costVal *big.Rat
			if i%7 == 0 {
				costVal = new(big.Rat).Mul(actVal, big.NewRat(125, 100))
			} else {
				costVal = new(big.Rat).Mul(actVal, big.NewRat(73, 100))
			}

			accActRat[i].Add(accActRat[i], actVal)
			accCostRat[i].Add(accCostRat[i], costVal)
			grpActRat[gIdx].Add(grpActRat[gIdx], actVal)
			grpCostRat[gIdx].Add(grpCostRat[gIdx], costVal)
			grpReqs[gIdx] += 10
			mdlActRat[mIdx].Add(mdlActRat[mIdx], actVal)
			mdlCostRat[mIdx].Add(mdlCostRat[mIdx], costVal)
			mdlReqs[mIdx] += 10
			poolActRat.Add(poolActRat, actVal)
			poolCostRat.Add(poolCostRat, costVal)

			fAct, _ := actVal.Float64()
			naiveFloatAccounts += math.Round(fAct*1e6) / 1e6
		}
		fPool, _ := poolActRat.Float64()
		naiveFloatPool += math.Round(fPool*1e6) / 1e6

		hourlyUsage := make(map[int64][]HourlyUsageRow, numAccounts)
		ttft := 800
		for i, acc := range accounts {
			hourlyUsage[acc.ID] = []HourlyUsageRow{
				{
					AccountID:       acc.ID,
					HourIdx:         10,
					SuccessCount:    10,
					TTFTSampleCount: 10,
					TTFTAvgMs:       &ttft,
					TTFTP50Ms:       &ttft,
					TTFTP95Ms:       &ttft,
					ActualCostDec:   accActRat[i].FloatString(12),
					AccountCostDec:  accCostRat[i].FloatString(12),
					HasActualCost:   true,
					HasAccountCost:  true,
				},
			}
		}

		bdGroups := make([]DailyFinOpsGroupRow, 0, numGroups)
		for gIdx, gid := range groupIDs {
			row := DailyFinOpsGroupRow{
				GroupID:        gid,
				Requests:       grpReqs[gIdx],
				InputTokens:    grpReqs[gIdx] * 1000,
				OutputTokens:   grpReqs[gIdx] * 200,
				ActualCostDec:  grpActRat[gIdx].FloatString(12),
				AccountCostDec: grpCostRat[gIdx].FloatString(12),
				HasActualCost:  true,
				HasAccountCost: true,
			}
			switch gid {
			case 0:
				row.GroupName = "未归属分组"
				row.Status = "unassigned"
				row.IsUnassigned = true
			case 106:
				row.GroupName = "Archived Soft Group"
				row.Status = "deleted"
				row.IsDeleted = true
				row.RateMultiplierDec = "1.2000"
				row.HasRateMultiplier = true
			case 107:
				row.GroupName = "Group #107 (已删除)"
				row.Status = "deleted"
				row.IsDeleted = true
			default:
				row.GroupName = fmt.Sprintf("Group-%d", gid)
				row.Platform = "anthropic"
				row.Status = "active"
				row.RateMultiplierDec = "1.1000"
				row.HasRateMultiplier = true
			}
			bdGroups = append(bdGroups, row)
		}

		bdModels := make([]DailyFinOpsModelRow, 0, numModels)
		for mIdx, mName := range modelNames {
			bdModels = append(bdModels, DailyFinOpsModelRow{
				Model:          mName,
				Requests:       mdlReqs[mIdx],
				InputTokens:    mdlReqs[mIdx] * 1000,
				OutputTokens:   mdlReqs[mIdx] * 200,
				ActualCostDec:  mdlActRat[mIdx].FloatString(12),
				AccountCostDec: mdlCostRat[mIdx].FloatString(12),
				HasActualCost:  true,
				HasAccountCost: true,
			})
		}

		dr := BuildDailyReport(DailyBuildInput{
			Date:                 dateStr,
			Timezone:             "Asia/Shanghai",
			DayStart:             dayStartLocal.UTC(),
			DayEnd:               dayEndLocal.UTC(),
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts,
			HourlyUsage:          hourlyUsage,
			FinOpsBreakdown: &DailyFinOpsBreakdown{
				Capability:         FinOpsCapabilityFull,
				CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
				PoolRequests:       numAccounts * 10,
				PoolActualCostDec:  poolActRat.FloatString(12),
				PoolAccountCostDec: poolCostRat.FloatString(12),
				HasPoolActualCost:  true,
				HasPoolAccountCost: true,
				Groups:             bdGroups,
				Models:             bdModels,
			},
		})
		if !dr.FinOps.ReconciliationOK || dr.FinOps.ReconciliationMaxDiffMicros != 0 {
			t.Fatalf("day %s failed daily reconciliation: ok=%v diff=%d", dateStr, dr.FinOps.ReconciliationOK, dr.FinOps.ReconciliationMaxDiffMicros)
		}
		dailyReports = append(dailyReports, dr)
	}

	// Anti-fake-green check: confirm independent float64 rounding WOULD have drifted!
	if math.Abs(naiveFloatPool-naiveFloatAccounts) < 1e-6 {
		t.Fatalf("test fixture did not produce naive float64 rounding drift (pool=%.8f accounts=%.8f); fixture must prove drift!", naiveFloatPool, naiveFloatAccounts)
	}

	// Build 30-day PeriodReport and assert exact 0-micro-dollar 5-way reconciliation in memory AND after JSON roundtrip.
	pr := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPreset30D,
		StartDate:    dates[0],
		EndDate:      dates[len(dates)-1],
		Dates:        dates,
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       cfg,
		Accounts:     accounts,
		DailyReports: dailyReports,
	})

	if !pr.FinOps.ReconciliationOK || pr.FinOps.ReconciliationMaxDiffMicros != 0 {
		t.Fatalf("30d PeriodReport reconciliation failed: ok=%v max_diff=%d", pr.FinOps.ReconciliationOK, pr.FinOps.ReconciliationMaxDiffMicros)
	}

	rawJSON, err := json.Marshal(pr)
	if err != nil {
		t.Fatalf("json.Marshal(PeriodReport) failed: %v", err)
	}
	var decoded PeriodReport
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(PeriodReport) failed: %v", err)
	}

	if decoded.PoolSummary.ActualCost == nil || decoded.PoolSummary.AccountCost == nil || decoded.PoolSummary.GrossMargin == nil {
		t.Fatalf("expected non-nil pool financial totals after JSON roundtrip")
	}
	poolAct := *decoded.PoolSummary.ActualCost
	poolCost := *decoded.PoolSummary.AccountCost
	poolMargin := *decoded.PoolSummary.GrossMargin
	if poolAct-poolCost != poolMargin {
		t.Fatalf("pool gross_margin identity violated: %d - %d != %d", poolAct, poolCost, poolMargin)
	}

	var trendAct, trendCost, trendMargin MicroUSD
	for _, dt := range decoded.DailyTrend {
		trendAct += *dt.ActualCost
		trendCost += *dt.AccountCost
		trendMargin += *dt.GrossMargin
	}
	var mdlAct, mdlCost, mdlMargin MicroUSD
	for _, m := range decoded.ByModel {
		mdlAct += *m.ActualCost
		mdlCost += *m.AccountCost
		mdlMargin += *m.GrossMargin
	}
	var grpAct, grpCost, grpMargin MicroUSD
	var sawUnassigned, sawDeletedGroup bool
	for _, g := range decoded.ByGroup {
		grpAct += *g.ActualCost
		grpCost += *g.AccountCost
		grpMargin += *g.GrossMargin
		if g.GroupID == 0 && g.IsUnassigned && g.GroupName == "未归属分组" {
			sawUnassigned = true
		}
		if g.GroupID == 107 && g.IsDeleted && g.GroupName == "Group #107 (已删除)" {
			sawDeletedGroup = true
		}
	}
	var accAct, accCost, accMargin MicroUSD
	var sawDeletedAccount bool
	for _, a := range decoded.Accounts {
		accAct += *a.Totals.ActualCost
		accCost += *a.Totals.AccountCost
		accMargin += *a.Totals.GrossMargin
		if a.IsDeleted && a.RechargeRecommendation.Tier == RechargeTierExcludedDisabled {
			sawDeletedAccount = true
		}
	}

	if !sawUnassigned || !sawDeletedGroup || !sawDeletedAccount {
		t.Fatalf("expected unassigned group (%v), hard-deleted group (%v), soft-deleted account (%v) preserved in ledger", sawUnassigned, sawDeletedGroup, sawDeletedAccount)
	}

	checkEq := func(name string, a, c, m MicroUSD) {
		t.Helper()
		if a != poolAct || c != poolCost || m != poolMargin {
			t.Fatalf("5-way reconciliation drift on %s: got (act=%d, cost=%d, margin=%d) vs pool (act=%d, cost=%d, margin=%d)",
				name, a, c, m, poolAct, poolCost, poolMargin)
		}
	}
	checkEq("daily_trend", trendAct, trendCost, trendMargin)
	checkEq("by_model", mdlAct, mdlCost, mdlMargin)
	checkEq("by_group", grpAct, grpCost, grpMargin)
	checkEq("accounts", accAct, accCost, accMargin)
}

func TestFinOpsMoney_DecimalLiteralBoundsAndFormatUSD2(t *testing.T) {
	// P2-2: Length bound (<= 128) and scientific exponent bound (|exp| <= 300).
	exact128 := strings.Repeat("1", 128)
	if !isValidDecimalLiteral(exact128) {
		t.Fatalf("expected 128-char decimal literal to be accepted")
	}
	if _, err := ParseDecimalToRat(exact128); err != nil {
		t.Fatalf("ParseDecimalToRat(128 chars) unexpected error: %v", err)
	}
	over128 := strings.Repeat("1", 129)
	if isValidDecimalLiteral(over128) {
		t.Fatalf("expected 129-char decimal literal to be rejected")
	}
	if _, err := ParseDecimalToRat(over128); err == nil {
		t.Fatalf("expected ParseDecimalToRat(129 chars) to fail")
	}

	for _, okExp := range []string{"1e300", "1E-300", "1.5e+300", "1e00000300", "-2.5e-299"} {
		if !isValidDecimalLiteral(okExp) {
			t.Fatalf("expected %q to pass isValidDecimalLiteral", okExp)
		}
		if _, err := ParseDecimalToRat(okExp); err != nil {
			t.Fatalf("expected ParseDecimalToRat(%q) to succeed, got %v", okExp, err)
		}
	}
	for _, badExp := range []string{"1e301", "1e-301", "1e500", "1E+500", "1e9999999", "-1e-9999999", "1e"} {
		if isValidDecimalLiteral(badExp) {
			t.Fatalf("expected extreme/invalid exponent %q to be rejected", badExp)
		}
		if _, err := ParseDecimalToRat(badExp); err == nil {
			t.Fatalf("expected ParseDecimalToRat(%q) to fail", badExp)
		}
	}

	// P2-2: FormatUSD2 must never emit "-0.00" for sub-half-cent negatives.
	formatCases := []struct {
		in   MicroUSD
		want string
	}{
		{MicroUSD(-1), "0.00"},
		{MicroUSD(-4_999), "0.00"},
		{MicroUSD(-5_000), "-0.01"},
		{MicroUSD(0), "0.00"},
		{MicroUSD(4_999), "0.00"},
		{MicroUSD(5_000), "0.01"},
		{MicroUSD(-5_000_000), "-5.00"},
		{MicroUSD(12_345_000), "12.35"},
	}
	for _, tc := range formatCases {
		if got := FormatUSD2(tc.in); got != tc.want {
			t.Fatalf("FormatUSD2(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDailyFinOpsQuantization_OverflowGuardAndReconciliationFalse(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(2 * time.Hour)
	ttft := 500

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
		{ID: 2, Name: "a2", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 2},
	}

	// 1. Account bucket overflow with net-zero pool total (pool=0 fits int64, per-account +/-9999999999999 overflows):
	//    MUST NOT panic on quantActual[i] and MUST report reconciliation_ok=false with warning!
	t.Run("accounts_bucket_overflow_no_panic_and_reconcile_false", func(t *testing.T) {
		dr := BuildDailyReport(DailyBuildInput{
			Date:                 "2026-12-20",
			Timezone:             "Asia/Shanghai",
			DayStart:             dayStart,
			DayEnd:               dayEnd,
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts,
			HourlyUsage: map[int64][]HourlyUsageRow{
				1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "9999999999999.000000", AccountCostDec: "10.000000", HasActualCost: true, HasAccountCost: true}},
				2: {{AccountID: 2, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "-9999999999999.000000", AccountCostDec: "10.000000", HasActualCost: true, HasAccountCost: true}},
			},
			FinOpsBreakdown: &DailyFinOpsBreakdown{
				Capability:         FinOpsCapabilityFull,
				CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
				PoolRequests:       100,
				PoolActualCostDec:  "0.000000",
				PoolAccountCostDec: "20.000000",
				HasPoolActualCost:  true,
				HasPoolAccountCost: true,
				Groups: []DailyFinOpsGroupRow{
					{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 100, ActualCostDec: "0.000000", AccountCostDec: "20.000000", HasActualCost: true, HasAccountCost: true},
				},
				Models: []DailyFinOpsModelRow{
					{Model: "claude-sonnet-4-5", Requests: 100, ActualCostDec: "0.000000", AccountCostDec: "20.000000", HasActualCost: true, HasAccountCost: true},
				},
			},
		})
		if dr.FinOps.ReconciliationOK {
			t.Fatalf("expected ReconciliationOK=false after accounts quantization overflow")
		}
		if dr.FinOps.Warning == "" {
			t.Fatalf("expected non-empty FinOps.Warning on quantization overflow")
		}
		for _, a := range dr.Accounts {
			if a.Totals.ActualCost != nil {
				t.Fatalf("expected overflowed account %d ActualCost=nil, got %v", a.AccountID, *a.Totals.ActualCost)
			}
		}
	})

	// 2. Pool total overflow (exceeds int64 MicroUSD): must not panic and must mark reconciliation_ok=false.
	t.Run("pool_total_overflow_reconcile_false", func(t *testing.T) {
		dr := BuildDailyReport(DailyBuildInput{
			Date:                 "2026-12-20",
			Timezone:             "Asia/Shanghai",
			DayStart:             dayStart,
			DayEnd:               dayEnd,
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts[:1],
			HourlyUsage: map[int64][]HourlyUsageRow{
				1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "99999999999999.000000", AccountCostDec: "10.000000", HasActualCost: true, HasAccountCost: true}},
			},
			FinOpsCapability: FinOpsCapabilityFull,
		})
		if dr.FinOps.ReconciliationOK {
			t.Fatalf("expected ReconciliationOK=false when pool total overflows")
		}
		if dr.PoolSummary.ActualCost != nil {
			t.Fatalf("expected PoolSummary.ActualCost=nil on overflow, got %v", *dr.PoolSummary.ActualCost)
		}
		if dr.FinOps.Warning == "" {
			t.Fatalf("expected non-empty FinOps.Warning on pool overflow")
		}
	})

	// 3. by_group bucket overflow while pool actual_cost is 0: must still mark reconciliation_ok=false!
	t.Run("by_group_overflow_reconcile_false", func(t *testing.T) {
		dr := BuildDailyReport(DailyBuildInput{
			Date:                 "2026-12-20",
			Timezone:             "Asia/Shanghai",
			DayStart:             dayStart,
			DayEnd:               dayEnd,
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts[:1],
			HourlyUsage: map[int64][]HourlyUsageRow{
				1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "0.000000", AccountCostDec: "0.000000", HasActualCost: true, HasAccountCost: true}},
			},
			FinOpsBreakdown: &DailyFinOpsBreakdown{
				Capability:         FinOpsCapabilityFull,
				CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
				PoolRequests:       50,
				PoolActualCostDec:  "0.000000",
				PoolAccountCostDec: "0.000000",
				HasPoolActualCost:  true,
				HasPoolAccountCost: true,
				Groups: []DailyFinOpsGroupRow{
					{GroupID: 1, GroupName: "G1", Status: "active", Requests: 25, ActualCostDec: "9999999999999.000000", AccountCostDec: "0.000000", HasActualCost: true, HasAccountCost: true},
					{GroupID: 2, GroupName: "G2", Status: "active", Requests: 25, ActualCostDec: "-9999999999999.000000", AccountCostDec: "0.000000", HasActualCost: true, HasAccountCost: true},
				},
				Models: []DailyFinOpsModelRow{
					{Model: "claude-sonnet-4-5", Requests: 50, ActualCostDec: "0.000000", AccountCostDec: "0.000000", HasActualCost: true, HasAccountCost: true},
				},
			},
		})
		if dr.FinOps.ReconciliationOK {
			t.Fatalf("expected ReconciliationOK=false when by_group bucket overflows even with zero pool")
		}
		if dr.FinOps.Warning == "" {
			t.Fatalf("expected non-empty FinOps.Warning on by_group overflow")
		}
	})
}
