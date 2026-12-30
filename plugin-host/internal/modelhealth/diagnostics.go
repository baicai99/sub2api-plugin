package modelhealth

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"sub2api-plugin-host/internal/redact"
	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

const maxCells = 1000

var urlPattern = regexp.MustCompile(`(?i)https?://[^\s"']+`)

func clean(raw string, limit int) string {
	if raw == "" {
		return ""
	}
	s := urlPattern.ReplaceAllString(redact.SanitizeText(raw), redact.Placeholder)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > limit {
		r := []rune(s)
		if len(r) > limit {
			return string(r[:limit-1]) + "…"
		}
	}
	return s
}

func modelName(s string) string {
	name := clean(s, 128)
	if name == "" {
		return "unknown"
	}
	// Keep distinct long or sanitized model names distinct in joins and alerts.
	// A display name can itself be passed back to the API as an exact filter.
	if name != strings.TrimSpace(s) {
		digest := sha256.Sum256([]byte(s))
		prefix := []rune(name)
		name = string(prefix[:min(119, len(prefix))]) + "~" + hex.EncodeToString(digest[:4])
	}
	return name
}

// Match v1.8.1 v2CacheRate exactly, including the gradual 20–40%
// taper. A cold-only window is still meaningful and gets no discount.
func cacheRate(c *AccountModelCell, read, coldInput, coldRead int64) *float64 {
	if c.CacheEligibleInputTokens <= 0 {
		return nil
	}
	total, hits := float64(c.CacheEligibleInputTokens), float64(read)
	if c.LargeColdStartRequests > 0 && c.LargeColdStartRequests < c.CacheEligibleRequests &&
		coldInput > 0 && coldInput < c.CacheEligibleInputTokens && coldRead >= 0 && coldRead <= read &&
		coldRead <= coldInput && read-coldRead <= c.CacheEligibleInputTokens-coldInput {
		fraction := float64(c.LargeColdStartRequests) / float64(c.CacheEligibleRequests)
		discount := .95 * max(0, min(1, (.4-fraction)/.2))
		total -= discount * float64(coldInput)
		hits -= discount * float64(coldRead)
	}
	rate := math.Round(max(0, min(100, 100*hits/total))*100) / 100
	return &rate
}

func decimal(n float64) *big.Rat {
	r, _ := scoring.ParseDecimalToRat(strconv.FormatFloat(n, 'f', -1, 64))
	return r
}

func rounded(r *big.Rat) *float64 {
	v, _ := strconv.ParseFloat(r.FloatString(2), 64)
	return &v
}

func percent(n, d int64) *float64 {
	if d <= 0 {
		return nil
	}
	return rounded(new(big.Rat).Mul(big.NewRat(n, d), big.NewRat(100, 1)))
}

func margin(actual, cost *scoring.MicroUSD) (*scoring.MicroUSD, *float64, error) {
	if actual == nil || cost == nil {
		return nil, nil, nil
	}
	delta := new(big.Int).Sub(big.NewInt(int64(*actual)), big.NewInt(int64(*cost)))
	if delta.BitLen() >= 64 {
		return nil, nil, scoring.ErrMicroUSDOverflow
	}
	return scoring.ComputeGrossMargin(actual, cost), scoring.ComputeMarginPct(actual, cost), nil
}

func status(c *AccountModelCell, t telemetry.Thresholds, minSamples int64) string {
	if c.TotalRequests < minSamples {
		return "low_sample"
	}
	valid := c.TTFTP95Ms != nil && c.TTFTSampleCount >= minSamples
	switch {
	case c.ErrorRatePct != nil && *c.ErrorRatePct >= t.ErrorRateWarnPct || valid && *c.TTFTP95Ms >= t.TTFTP95WarnMs:
		return "critical"
	case c.ErrorRatePct != nil && *c.ErrorRatePct >= t.ErrorRateGoodPct || valid && *c.TTFTP95Ms >= t.TTFTP95GoodMs:
		return "degraded"
	}
	return "healthy"
}

func severity(c *AccountModelCell) int {
	switch c.CellStatus {
	case "critical":
		return 5
	case "degraded":
		return 4
	}
	if tearing(c) {
		return 3
	}
	if len(c.Flags) > 0 {
		return 2
	}
	if c.CellStatus == "low_sample" {
		return 0
	}
	return 1
}

func tearing(c *AccountModelCell) bool {
	return slices.Contains(c.Flags, "tearing_error") || slices.Contains(c.Flags, "tearing_latency")
}

// Keep two minima per metric, so excluding the current model remains O(1).
type sample struct {
	cell  *AccountModelCell
	value *big.Rat
}

type minima [2]sample

func (m *minima) add(x sample) {
	for i, y := range m {
		if y.cell == nil {
			m[i] = x
			return
		}
		cmp := x.value.Cmp(y.value)
		if cmp < 0 || cmp == 0 && (x.cell.TotalRequests > y.cell.TotalRequests || x.cell.TotalRequests == y.cell.TotalRequests && x.cell.Model < y.cell.Model) {
			m[i], x = x, y
		}
	}
}

func (m minima) other(c *AccountModelCell) sample {
	if m[0].cell == c {
		return m[1]
	}
	return m[0]
}

type siblings struct{ errors, latency minima }

func errorRate(c *AccountModelCell) *big.Rat {
	return new(big.Rat).Mul(big.NewRat(c.TotalRequests-c.SuccessCount, c.TotalRequests), big.NewRat(100, 1))
}

func compareSiblings(cells []AccountModelCell, m telemetry.ModelHealthConfig) {
	groups := map[int64]*siblings{}
	threshold := int64(max(10, m.MinSamples))
	for i := range cells {
		c := &cells[i]
		g := groups[c.AccountID]
		if g == nil {
			g = &siblings{}
			groups[c.AccountID] = g
		}
		if c.ErrorRatePct != nil && c.TotalRequests >= threshold {
			g.errors.add(sample{c, errorRate(c)})
		}
		if c.TTFTSampleCount >= threshold && c.TTFTP95Ms != nil && *c.TTFTP95Ms > 0 {
			g.latency.add(sample{c, big.NewRat(int64(*c.TTFTP95Ms), 1)})
		}
	}
	gapLimit, ratioLimit := decimal(m.TearingErrorGapPP), decimal(m.TearingTTFTRatio)
	for i := range cells {
		c := &cells[i]
		g := groups[c.AccountID]
		if best := g.errors.other(c); best.cell != nil && c.ErrorRatePct != nil && c.TotalRequests >= threshold {
			rate := errorRate(c)
			gap := new(big.Rat).Sub(rate, best.value)
			c.SiblingBestModel = best.cell.Model
			c.SiblingBestErrorRatePct = best.cell.ErrorRatePct
			c.TearingErrorGapPP = rounded(gap)
			if rate.Cmp(big.NewRat(15, 1)) >= 0 && gap.Cmp(gapLimit) >= 0 {
				c.Flags = append(c.Flags, "tearing_error")
			}
		}
		if best := g.latency.other(c); best.cell != nil && c.TTFTSampleCount >= threshold && c.TTFTP95Ms != nil && *c.TTFTP95Ms > 0 {
			c.SiblingBestTTFTP95Ms = best.cell.TTFTP95Ms
			ratio := big.NewRat(int64(*c.TTFTP95Ms), int64(*best.cell.TTFTP95Ms))
			c.TearingTTFTRatio = rounded(ratio)
			if *c.TTFTP95Ms >= m.TearingTTFTFloorMs && ratio.Cmp(ratioLimit) >= 0 {
				if !slices.Contains(c.Flags, "tearing_error") {
					c.SiblingBestModel = best.cell.Model
				}
				c.Flags = append(c.Flags, "tearing_latency")
			}
		}
	}
}

// buildMatrix joins the complete account and model population before any
// UI filters or row limits. Pool P50/P95 come from the SQL grouping set,
// never an average of percentiles from individual accounts.
func buildMatrix(d dataset, q query, cfg telemetry.AccountQualityConfig, minLoss float64) (ModelMatrixResponse, ModelProbesResponse, error) {
	m := cfg.EffectiveModelHealth()
	limit, err := scoring.RatToMicroUSD(decimal(minLoss))
	if err != nil {
		return ModelMatrixResponse{}, ModelProbesResponse{}, err
	}
	warnings := []string{}
	if !d.ops {
		warnings = append(warnings, "ops_unavailable")
	}
	if !d.probes {
		warnings = append(warnings, "probes_unavailable")
	}
	if d.capability != scoring.FinOpsCapabilityFull {
		warnings = append(warnings, "schema_cost_degraded")
	}
	result := ModelMatrixResponse{ConfigVersion: cfg.ConfigVersion, IncludeRecovered: q.recovered, Models: []ModelAggregateRow{}, Cells: make([]AccountModelCell, 0, len(d.usage))}
	summary := &result.Summary
	*summary = ModelMatrixSummary{MaxCells: maxCells, OpsAvailable: d.ops, ProbesAvailable: d.probes, FinOpsCapability: d.capability, Warnings: warnings}
	pool := map[string]AccountModelCell{}
	merged := make(map[key]AccountModelCell, len(d.usage))
	for _, c := range d.usage {
		if c.AccountID == 0 {
			pool[c.Model] = c
			continue
		}
		merged[key{c.AccountID, c.Model}] = c
	}
	if d.ops {
		for _, f := range d.faults {
			k := key{f.AccountID, f.Model}
			c := merged[k]
			c.AccountID, c.Model = f.AccountID, f.Model
			c.VisibleErrorCount, c.RecoveredErrorCount, c.ExemptErrorCount = f.VisibleErrorCount, f.RecoveredErrorCount, f.ExemptErrorCount
			c.TopErrorStatus, c.TopErrorType, c.LatestErrorSummary = f.TopErrorStatus, f.TopErrorType, f.LatestErrorSummary
			merged[k] = c
		}
	}
	names := map[string]string{}
	display := func(s string) string {
		if names[s] == "" {
			names[s] = modelName(s)
		}
		return names[s]
	}
	for _, c := range merged {
		a := d.accounts[c.AccountID]
		c.AccountName, c.Platform, c.AccountType, c.Status, c.Priority, c.Schedulable = a.AccountName, a.Platform, a.AccountType, a.Status, a.Priority, a.Schedulable
		c.GroupIDs, c.GroupNames, c.GroupKeys = a.GroupIDs, a.GroupNames, a.GroupKeys
		c.Flags = []string{}
		c.TotalRequests = c.SuccessCount + c.VisibleErrorCount
		if q.recovered {
			c.TotalRequests += c.RecoveredErrorCount
		}
		if d.ops {
			c.ErrorRatePct = telemetry.ComputeSingleErrorRate(c.TotalRequests, c.TotalRequests-c.SuccessCount, true)
			c.VisibleErrorRatePct = telemetry.ComputeSingleErrorRate(c.SuccessCount+c.VisibleErrorCount, c.VisibleErrorCount, true)
			c.SilentFailoverRatePct = percent(c.RecoveredErrorCount, c.SuccessCount+c.RecoveredErrorCount)
			if c.RecoveredErrorCount >= 5 && big.NewRat(c.RecoveredErrorCount, c.SuccessCount+c.RecoveredErrorCount).Cmp(big.NewRat(15, 100)) >= 0 {
				c.Flags = append(c.Flags, "silent_failover_hotspot")
			}
		}
		c.CellStatus = status(&c, cfg.Thresholds, int64(m.MinSamples))
		c.ModelPoolTTFTP50Ms = pool[c.Model].TTFTP50Ms
		c.Model = display(c.Model)
		if d.capability == scoring.FinOpsCapabilityFull {
			c.GrossMargin, c.GrossMarginPct, err = margin(c.ActualCost, c.AccountCost)
			if err != nil {
				return result, ModelProbesResponse{}, err
			}
			if c.GrossMargin != nil && *c.GrossMargin < 0 && -*c.GrossMargin >= limit {
				c.Flags = append(c.Flags, "model_margin_inversion")
			}
		}
		result.Cells = append(result.Cells, c)
	}
	compareSiblings(result.Cells, m)
	sort.Slice(result.Cells, func(i, j int) bool {
		a, b := &result.Cells[i], &result.Cells[j]
		if x, y := severity(a), severity(b); x != y {
			return x > y
		}
		if a.TotalRequests != b.TotalRequests {
			return a.TotalRequests > b.TotalRequests
		}
		if a.AccountID != b.AccountID {
			return a.AccountID < b.AccountID
		}
		return a.Model < b.Model
	})
	models := map[string]*ModelAggregateRow{}
	for raw, c := range pool {
		row := &ModelAggregateRow{
			Model:                  display(raw),
			TTFTSampleCount:        c.TTFTSampleCount,
			TTFTAvgMs:              c.TTFTAvgMs,
			TTFTP50Ms:              c.TTFTP50Ms,
			TTFTP95Ms:              c.TTFTP95Ms,
			TPSEffective:           c.TPSEffective,
			CacheHitRatePct:        c.CacheHitRatePct,
			CacheEligibleRequests:  c.CacheEligibleRequests,
			LargeColdStartRequests: c.LargeColdStartRequests,
			ActualCost:             c.ActualCost,
			AccountCost:            c.AccountCost,
		}
		row.GrossMargin, row.GrossMarginPct, err = margin(row.ActualCost, row.AccountCost)
		if err != nil {
			return result, ModelProbesResponse{}, err
		}
		models[row.Model] = row
	}
	accounts, torn := map[int64]bool{}, map[int64]bool{}
	for i := range result.Cells {
		c := &result.Cells[i]
		a := models[c.Model]
		if a == nil {
			a = &ModelAggregateRow{Model: c.Model}
			models[c.Model] = a
		}
		accounts[c.AccountID] = true
		a.AccountCount++
		if !slices.Contains(a.Platforms, c.Platform) {
			a.Platforms = append(a.Platforms, c.Platform)
		}
		a.SuccessCount += c.SuccessCount
		a.TotalRequests += c.TotalRequests
		a.VisibleErrorCount += c.VisibleErrorCount
		a.RecoveredErrorCount += c.RecoveredErrorCount
		a.ExemptErrorCount += c.ExemptErrorCount
		switch c.CellStatus {
		case "critical":
			a.CriticalAccountCount++
			summary.CriticalCells++
		case "degraded":
			summary.DegradedCells++
		case "low_sample":
			summary.LowSampleCells++
		}
		if severity(c) >= 2 {
			a.AnomalyAccountCount++
		}
		if tearing(c) {
			a.TearingAccountCount++
			summary.TearingCells++
			torn[c.AccountID] = true
		}
		if slices.Contains(c.Flags, "silent_failover_hotspot") {
			summary.SilentFailoverCells++
		}
		if slices.Contains(c.Flags, "model_margin_inversion") {
			summary.MarginInversionCells++
		}
	}
	summary.TotalCells, summary.TotalAccounts, summary.TearingAccounts, summary.TotalModels = len(result.Cells), len(accounts), len(torn), len(models)
	for _, a := range models {
		a.ErrorRatePct = telemetry.ComputeSingleErrorRate(a.TotalRequests, a.TotalRequests-a.SuccessCount, d.ops)
		a.VisibleErrorRatePct = telemetry.ComputeSingleErrorRate(a.SuccessCount+a.VisibleErrorCount, a.VisibleErrorCount, d.ops)
		slices.Sort(a.Platforms)
		result.Models = append(result.Models, *a)
	}
	sort.Slice(result.Models, func(i, j int) bool {
		a, b := &result.Models[i], &result.Models[j]
		if a.TotalRequests != b.TotalRequests {
			return a.TotalRequests > b.TotalRequests
		}
		return a.Model < b.Model
	})
	probes := audit(d, &result, m.ZombieFailStreak)
	return result, probes, nil
}

var (
	unsupported = regexp.MustCompile(`(?is)(\b404\b|model[_ ]?not[_ ]?found|unknown[_ ]?model|invalid[_ ]?model|does\s+not\s+(?:allow|exist|support)|not\s+supported|unsupported\s+(?:model|endpoint|path)|no\s+available\s+channel)`)
	blocked     = regexp.MustCompile(`(?is)(\b(?:403|502)\b|cloudflare|bad\s+gateway|forbidden)`)
)

func classify(p ProbePlanAuditItem, streak int) (string, string, string) {
	if !p.Enabled {
		return "disabled", "plan_disabled", "计划已停用"
	}
	if p.ConsecutiveFailures > 0 && telemetry.IsBalanceInsufficientMessage(p.LatestErrorSummary) {
		return "failing", telemetry.ExemptReasonBalanceInsufficient, "余额或配额不足"
	}
	if p.ConsecutiveFailures >= streak && p.Success24h == 0 && p.Fail24h > 0 {
		if p.Traffic7dSuccess == 0 {
			if unsupported.MatchString(p.LatestErrorSummary) {
				return "zombie", "model_not_supported_zero_traffic", "模型或接口不支持 · 7d 零真流量"
			}
			if blocked.MatchString(p.LatestErrorSummary) {
				return "zombie", "auth_or_waf_blocked_zero_traffic", "鉴权或网关拦截 · 7d 零真流量"
			}
		}
		if p.ConsecutiveFailures >= max(10, streak) {
			return "zombie", "persistent_100pct_failure", "持续连败 · 24h 无成功"
		}
	}
	if p.ConsecutiveFailures > 0 || p.LatestStatus != "" && p.LatestStatus != "success" {
		return "failing", "intermittent_failure", "近期探针失败"
	}
	if p.Total24h == 0 {
		return "ok", "no_runs_24h", "24h 暂无运行"
	}
	return "ok", "healthy", "探针正常"
}

// audit selects the most severe plan for each cell. Track model-level
// coverage separately: another healthy plan can still cover that model.
func audit(d dataset, result *ModelMatrixResponse, streak int) ModelProbesResponse {
	out := ModelProbesResponse{ProbesAvailable: d.probes, FinOpsCapability: d.capability, Warnings: result.Summary.Warnings, UncoveredModels: []UncoveredModelItem{}, Plans: append([]ProbePlanAuditItem{}, d.plans...)}
	s := &out.CoverageSummary
	s.CoverageBasis = "none"
	s.TotalPlans = len(out.Plans)
	byAccount := map[int64]bool{}
	covered := map[string]map[int64]bool{}
	zombies := map[string]int{}
	for i := range out.Plans {
		p := &out.Plans[i]
		p.ModelID = modelName(p.ModelID)
		a := d.accounts[p.AccountID]
		p.AccountName, p.Platform, p.AccountStatus, p.GroupKeys, p.GroupNames = a.AccountName, a.Platform, a.Status, a.GroupKeys, a.GroupNames
		p.Status, p.DiagnosisCode, p.DiagnosisReason = classify(*p, streak)
		s.Fail24hTotal += p.Fail24h
		if !p.Enabled {
			s.DisabledPlans++
			continue
		}
		s.EnabledPlans++
		byAccount[p.AccountID] = true
		if p.Status == "zombie" {
			s.ZombiePlans++
			s.ZombieFail24hTotal += p.Fail24h
			zombies[p.ModelID]++
			continue
		}
		if p.Status == "failing" {
			s.FailingPlans++
		} else {
			s.OKPlans++
		}
		if covered[p.ModelID] == nil {
			covered[p.ModelID] = map[int64]bool{}
		}
		covered[p.ModelID][p.AccountID] = true
	}
	rank := map[string]int{"zombie": 3, "failing": 2, "ok": 1}
	sort.Slice(out.Plans, func(i, j int) bool {
		a, b := &out.Plans[i], &out.Plans[j]
		if a.Status != b.Status {
			return rank[a.Status] > rank[b.Status]
		}
		if a.ConsecutiveFailures != b.ConsecutiveFailures {
			return a.ConsecutiveFailures > b.ConsecutiveFailures
		}
		if a.Fail24h != b.Fail24h {
			return a.Fail24h > b.Fail24h
		}
		return a.PlanID < b.PlanID
	})
	top := map[key]*ProbePlanAuditItem{}
	best := map[string]*ProbePlanAuditItem{}
	for i := range out.Plans {
		p := &out.Plans[i]
		k := key{p.AccountID, p.ModelID}
		if top[k] == nil {
			top[k] = p
		}
		if p.Enabled && best[p.ModelID] == nil {
			best[p.ModelID] = p
		}
	}
	choices := map[string][]RecommendedAccountRef{}
	for i := range result.Cells {
		c := &result.Cells[i]
		c.Probe.Status = "uncovered"
		if !d.probes {
			c.Probe.Status = "unavailable"
			continue
		}
		if p := top[key{c.AccountID, c.Model}]; p != nil {
			status := p.Status
			if status == "ok" || status == "failing" {
				status = "covered_" + status
			}
			c.Probe = CellProbeSummary{
				Status:              status,
				PlanID:              &p.PlanID,
				Enabled:             &p.Enabled,
				CronExpression:      p.CronExpression,
				ConsecutiveFailures: p.ConsecutiveFailures,
				Total24h:            p.Total24h,
				Success24h:          p.Success24h,
				Fail24h:             p.Fail24h,
				LatestStatus:        p.LatestStatus,
				LatestLatencyMs:     p.LatestLatencyMs,
				LastRunAt:           p.LastRunAt,
				LatestErrorSummary:  p.LatestErrorSummary,
			}
		}
		if len(covered[c.Model]) == 0 && c.SuccessCount > 0 {
			choices[c.Model] = append(choices[c.Model], RecommendedAccountRef{
				AccountID:    c.AccountID,
				AccountName:  c.AccountName,
				Platform:     c.Platform,
				GroupKeys:    c.GroupKeys,
				GroupNames:   c.GroupNames,
				Priority:     c.Priority,
				Schedulable:  c.Schedulable,
				SuccessCount: c.SuccessCount,
				HasOtherPlan: byAccount[c.AccountID],
			})
		}
	}
	coverage(result, &out, covered, zombies, best, choices)
	return out
}

func amount(m *scoring.MicroUSD) int64 {
	if m == nil {
		return 0
	}
	return max(0, int64(*m))
}

func fraction(n, d *big.Int) *float64 {
	if d.Sign() == 0 {
		return nil
	}
	return rounded(new(big.Rat).Mul(new(big.Rat).SetFrac(n, d), big.NewRat(100, 1)))
}

func complement(p *float64) *float64 {
	if p == nil {
		return nil
	}
	return rounded(new(big.Rat).Sub(big.NewRat(100, 1), decimal(*p)))
}

// Coverage uses whole-pool weights. Only models with at least ten
// requests qualify for the actionable list of missing probes.
func coverage(result *ModelMatrixResponse, out *ModelProbesResponse, covered map[string]map[int64]bool, zombies map[string]int, best map[string]*ProbePlanAuditItem, choices map[string][]RecommendedAccountRef) {
	s := &out.CoverageSummary
	total, monitored := new(big.Int), new(big.Int)
	var requests, monitoredRequests int64
	for i := range result.Models {
		a := &result.Models[i]
		a.ProbeCoveredAccounts = len(covered[a.Model])
		a.ProbeZombiePlans = zombies[a.Model]
		a.ProbeCoverageStatus = "uncovered"
		if !out.ProbesAvailable {
			a.ProbeCoverageStatus = "unavailable"
		} else if p := best[a.Model]; p != nil {
			if p.Status == "zombie" {
				a.ProbeCoverageStatus = "has_zombie"
			} else {
				a.ProbeCoverageStatus = "covered_" + p.Status
			}
		}
		requests += a.TotalRequests
		revenue := big.NewInt(amount(a.ActualCost))
		total.Add(total, revenue)
		if a.TotalRequests >= 10 {
			s.ActiveModelsCount++
		}
		if a.ProbeCoveredAccounts > 0 {
			monitored.Add(monitored, revenue)
			monitoredRequests += a.TotalRequests
			if a.TotalRequests >= 10 {
				s.CoveredModelsCount++
			}
		}
	}
	if out.ProbesAvailable && requests > 0 {
		s.CoverageBasis = "requests"
		s.RequestCoveragePct = percent(monitoredRequests, requests)
		s.UncoveredRequestPct = complement(s.RequestCoveragePct)
		if total.Sign() > 0 && out.FinOpsCapability != scoring.FinOpsCapabilityUnavailable {
			s.CoverageBasis = "revenue"
			s.RevenueCoveragePct = fraction(monitored, total)
			s.UncoveredRevenuePct = complement(s.RevenueCoveragePct)
		}
	}
	summary := &result.Summary
	summary.CoverageBasis = s.CoverageBasis
	summary.ProbeCoveragePct = s.RequestCoveragePct
	if s.CoverageBasis == "revenue" {
		summary.ProbeCoveragePct = s.RevenueCoveragePct
	}
	summary.UncoveredRequestPct, summary.UncoveredRevenuePct = s.UncoveredRequestPct, s.UncoveredRevenuePct
	summary.ZombiePlanCount, summary.ZombieFail24hTotal = s.ZombiePlans, s.ZombieFail24hTotal
	for i := range result.Models {
		a := &result.Models[i]
		a.RequestSharePct = percent(a.TotalRequests, requests)
		a.RevenueSharePct = fraction(big.NewInt(amount(a.ActualCost)), total)
		if !out.ProbesAvailable || a.TotalRequests < 10 || a.ProbeCoveredAccounts > 0 {
			continue
		}
		options := choices[a.Model]
		sort.Slice(options, func(i, j int) bool {
			x, y := options[i], options[j]
			if x.Schedulable != y.Schedulable {
				return x.Schedulable
			}
			if x.SuccessCount != y.SuccessCount {
				return x.SuccessCount > y.SuccessCount
			}
			if x.Priority != y.Priority {
				return x.Priority < y.Priority
			}
			return x.AccountID < y.AccountID
		})
		out.UncoveredModels = append(out.UncoveredModels, UncoveredModelItem{
			Model:               a.Model,
			Platforms:           a.Platforms,
			TotalRequests:       a.TotalRequests,
			RequestSharePct:     a.RequestSharePct,
			ActualCost:          a.ActualCost,
			RevenueSharePct:     a.RevenueSharePct,
			ActiveAccountCount:  len(options),
			RecommendedAccounts: append([]RecommendedAccountRef{}, options[:min(3, len(options))]...),
		})
	}
	if s.CoverageBasis == "revenue" {
		sort.SliceStable(out.UncoveredModels, func(i, j int) bool {
			return amount(out.UncoveredModels[i].ActualCost) > amount(out.UncoveredModels[j].ActualCost)
		})
	}
}
