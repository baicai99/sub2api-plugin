package scoring

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"sub2api-plugin-host/internal/telemetry"
)

const (
	marginEvent = "finops_negative_margin"
	spikeEvent  = "finops_cost_burn_spike"
	cacheEvent  = "finops_cache_collapse"
)

type FinOpsAnomalyMetrics = map[string]any
type FinOpsAlertSnapshot = telemetry.FinOpsAlertSnapshot
type detector struct {
	cfg      telemetry.FinOpsConfig
	policy   telemetry.FinOpsPolicySnapshot
	snapshot *FinOpsWatchdogSnapshot
}

func decimalRat(v float64) *big.Rat {
	r, _ := ParseDecimalToRat(strconv.FormatFloat(v, 'f', -1, 64))
	return r
}
func moneyJSON(v MicroUSD) json.Number { return json.Number(v.DecimalString()) }
func units(v MicroUSD) *big.Rat        { return big.NewRat(int64(v), 1) }
func ratioValue(r *big.Rat) float64    { v, _ := r.Float64(); return v }
func hitPct(read, total int64) *big.Rat {
	if total <= 0 {
		return new(big.Rat)
	}
	return new(big.Rat).Mul(big.NewRat(min(read, total), total), big.NewRat(100, 1))
}
func safeMargin(c watchdogCost) (MicroUSD, bool) {
	delta := new(big.Int).Sub(big.NewInt(int64(c.Actual)), big.NewInt(int64(c.Account)))
	return MicroUSD(delta.Int64()), delta.IsInt64() && delta.BitLen() < 64
}
func (d detector) signal(r watchdogRow, t string) telemetry.FinOpsSignal {
	return telemetry.FinOpsSignal{EntityKey: r.Key,
		EntityName:   r.Name,
		Platform:     r.Platform,
		GroupKeys:    r.GroupKeys,
		EventType:    t,
		ConfirmTicks: 2,
		ResolveTicks: 2,
		Observation:  telemetry.FinOpsObservation{DayKey: d.snapshot.DayKey},
	}
}
func (d detector) margin(r watchdogRow, recent, today MicroUSD) telemetry.FinOpsSignal {
	s := d.signal(r, marginEvent)
	p := d.policy
	prev := p.Previous[marginEvent+":"+r.Key]
	t := ResolveFinOpsGuardrailThresholds(d.cfg, r.GroupKeys, r.Platform)
	check := func(n int64, c watchdogCost, m MicroUSD) (bool, bool) {
		if n < int64(p.MinRequests) || m >= 0 || max(absMicroUSD(c.Actual), absMicroUSD(c.Account)) < uint64(t.MinCost) {
			return false, false
		}
		deep := -m >= t.DeepLoss && (c.Actual <= 0 || new(big.Rat).Mul(big.NewRat(int64(m), int64(c.Actual)), big.NewRat(100, 1)).Cmp(decimalRat(t.DeepInversionMarginPct)) < 0)
		return deep || -m >= thresholdMoney(p.MinLossUSD), deep
	}
	loss := max(0, -today)
	s.Observation.TodayLoss = int64(loss)
	growing := prev.DayKey == s.Observation.DayKey && int64(loss) > prev.TodayLoss
	a, deep := check(r.Requests, r.Recent, recent)
	b, dayDeep := check(r.TodayRequests, r.Today, today)
	if recent >= 0 && !growing {
		b, dayDeep = false, false
	}
	s.Active = a || b
	s.Resolved = recent >= 0 && !growing
	s.Critical = deep || dayDeep || r.Scope == "pool"
	if s.Critical {
		s.ConfirmTicks = 1
	}
	c, n, m, window := r.Recent, r.Requests, recent, fmt.Sprintf("%dm", d.cfg.Watchdog.WindowMinutes)
	if b && (!a || dayDeep && !deep) {
		c, n, m, window = r.Today, r.TodayRequests, today, "今日"
	}
	var pct any
	label := "N/A"
	if v := ComputeMarginPct(&c.Actual, &c.Account); v != nil {
		pct = *v
		label = fmt.Sprintf("%.2f%%", *v)
	}
	s.Details = map[string]any{"window": window,
		"window_minutes":    d.cfg.Watchdog.WindowMinutes,
		"requests":          n,
		"actual_cost":       moneyJSON(c.Actual),
		"account_cost":      moneyJSON(c.Account),
		"gross_margin":      moneyJSON(m),
		"gross_margin_pct":  pct,
		"today_loss":        moneyJSON(loss),
		"is_deep_inversion": deep || dayDeep,
	}
	s.Summary = fmt.Sprintf("%s 实收 $%s · 成本 $%s · 毛利 $%s (%s) · 今日亏损 $%s，核查定价倍率或前往应急摘流", window, FormatUSD2(c.Actual), FormatUSD2(c.Account), FormatUSD2(m), label, FormatUSD2(loss))
	return s
}
func (d detector) burn(r watchdogRow) telemetry.FinOpsSignal {
	s := d.signal(r, spikeEvent)
	p := d.policy
	prev := p.Previous[spikeEvent+":"+r.Key]
	hour, base, today := r.Hour.Account, r.Baseline.Account, r.Today.Account
	if d.snapshot.CostBasis == "actual_cost" {
		hour, base, today = r.Hour.Actual, r.Baseline.Actual, r.Today.Actual
	}
	m := map[string]any{"cost_basis": d.snapshot.CostBasis,
		"burn_1h_cost":             moneyJSON(hour),
		"today_cost":               moneyJSON(today),
		"baseline_active_hours":    r.Hours,
		"spike_ratio":              nil,
		"baseline_hourly_avg_cost": nil,
	}
	s.Summary = fmt.Sprintf("口径 %s · 1h $%s", d.snapshot.CostBasis, FormatUSD2(hour))
	rate, budget := false, false
	rateOK, budgetOK := true, true
	if base > 0 && r.Hours > 0 {
		avg := big.NewRat(int64(base), int64(r.Hours))
		avgMoney, _ := RatToMicroUSD(new(big.Rat).Quo(avg, bigMicrosPerUSD))
		ratio := new(big.Rat).Quo(units(hour), avg)
		m["baseline_hourly_avg_cost"] = moneyJSON(avgMoney)
		m["spike_ratio"] = ratioValue(ratio)
		s.Summary += fmt.Sprintf(" · 均耗 $%s · %.2f×", FormatUSD2(avgMoney), ratioValue(ratio))
		if r.Hours >= p.MinActiveHours {
			mult := decimalRat(p.SpikeMultiplier)
			floor := new(big.Rat).Mul(avg, mult)
			if minimum := units(thresholdMoney(p.MinSpikeCostUSD)); floor.Cmp(minimum) < 0 {
				floor = minimum
			}
			rate = units(hour).Cmp(floor) >= 0
			rateOK = units(hour).Cmp(new(big.Rat).Mul(floor, big.NewRat(7, 10))) < 0
			s.Critical = rate && ratio.Cmp(new(big.Rat).Mul(mult, big.NewRat(2, 1))) >= 0
		}
	}
	var limit *float64
	if r.Scope == "pool" {
		limit = d.cfg.Watchdog.PoolDailyBudgetUSD
	} else if r.Scope == "group" {
		limit = d.cfg.Watchdog.GroupOverrides[r.GroupKey].DailyBudgetUSD
	}
	if limit != nil {
		cap := thresholdMoney(*limit)
		used := new(big.Rat).Mul(big.NewRat(int64(today), int64(cap)), big.NewRat(100, 1))
		m["daily_budget_usd"] = moneyJSON(cap)
		m["budget_used_pct"] = ratioValue(used)
		warn := decimalRat(p.BudgetWarnPct)
		budget = used.Cmp(warn) >= 0
		reset := prev.DayKey != "" && prev.DayKey != d.snapshot.DayKey && !budget
		budgetOK = reset || used.Cmp(new(big.Rat).Sub(warn, big.NewRat(5, 1))) < 0
		if reset && prev.TriggerBasis == "budget" {
			s.ResolveTicks = 1
		}
		if today >= cap {
			s.Critical = true
			s.ConfirmTicks = 1
		}
		s.Summary += fmt.Sprintf(" · 今日预算 %.2f%% ($%s/$%s)", ratioValue(used), FormatUSD2(today), FormatUSD2(cap))
	}
	switch {
	case rate && budget:
		s.Observation.TriggerBasis = "rate+budget"
	case budget:
		s.Observation.TriggerBasis = "budget"
	case rate:
		s.Observation.TriggerBasis = "rate"
	}
	s.Active = rate || budget
	s.Resolved = rateOK && budgetOK
	m["trigger_basis"] = s.Observation.TriggerBasis
	s.Details = m
	s.Summary += "，核查燃速与预算"
	return s
}

// Use the same continuous discount as Engine v2. Keep exact rational
// arithmetic for threshold comparisons and micro-dollar estimates.
func finopsDampedCacheHitPct(eligReqs, eligInput, readTok, coldReqs, coldInput, coldRead int64) *big.Rat {
	if eligInput <= 0 || coldReqs <= 0 || coldReqs >= eligReqs || coldInput <= 0 || coldInput >= eligInput || coldRead < 0 || coldRead > readTok || coldRead > coldInput || readTok-coldRead > eligInput-coldInput {
		return hitPct(max(0, readTok), eligInput)
	}
	f := big.NewRat(coldReqs, eligReqs)
	d := big.NewRat(19, 20)
	switch {
	case f.Cmp(big.NewRat(13, 20)) > 0:
		d.Mul(new(big.Rat).Sub(big.NewRat(1, 1), f), big.NewRat(10, 7))
	case f.Cmp(big.NewRat(1, 5)) > 0:
		d.Sub(big.NewRat(23, 20), f)
	}
	effective := func(all, cold int64) *big.Rat {
		return new(big.Rat).Sub(big.NewRat(all, 1), new(big.Rat).Mul(d, big.NewRat(cold, 1)))
	}
	hits, input := effective(readTok, coldRead), effective(eligInput, coldInput)
	if hits.Cmp(input) >= 0 {
		return big.NewRat(100, 1)
	}
	return hits.Mul(hits.Quo(hits, input), big.NewRat(100, 1))
}

func (d detector) cache(r watchdogRow) telemetry.FinOpsSignal {
	s := d.signal(r, cacheEvent)
	p := d.policy
	baseline := finopsDampedCacheHitPct(r.BaseEligible, r.BaseTokens, r.BaseReads, r.BaseColdReqs, r.BaseColdInput, r.BaseColdRead)
	recent := finopsDampedCacheHitPct(r.Eligible, r.Tokens, r.Reads, r.ColdReqs, r.ColdInput, r.ColdRead)
	s.StaleExpireHours = p.StaleExpireHours
	if s.StaleExpireHours <= 0 {
		s.StaleExpireHours = 6
	}
	if r.Eligible < 5 {
		s.Stale = true
		s.Details = map[string]any{"recent_eligible_reqs": r.Eligible, "recent_eligible_input_tokens": r.Tokens}
		s.Summary = "缓存有效样本不足，持续观望"
		return s
	}
	drop := new(big.Rat).Sub(baseline, recent)
	s.Active = r.BaseEligible >= 20 && r.BaseTokens > 0 && baseline.Cmp(decimalRat(p.MinBaselineHitPct)) >= 0 && r.Eligible >= int64(p.MinEligibleReqs) && r.Tokens >= int64(p.MinEligibleTokens) && recent.Cmp(decimalRat(p.CollapseHitPct)) <= 0 && drop.Cmp(decimalRat(p.MinDropPP)) >= 0
	s.Resolved = recent.Cmp(new(big.Rat).Add(decimalRat(p.CollapseHitPct), big.NewRat(10, 1))) >= 0
	s.Critical = recent.Cmp(big.NewRat(5, 1)) < 0 && r.Tokens >= 500000
	expected := new(big.Rat).Mul(baseline, big.NewRat(r.Tokens, 100))
	extra := max(0, new(big.Int).Quo(expected.Num(), expected.Denom()).Int64()-r.Reads)
	var waste any
	label := "成本不可用"
	if d.snapshot.Capability == "full" && extra > 0 && r.Recent.Account > 0 {
		denom := new(big.Int).Lsh(big.NewInt(r.Output), 2)
		for _, n := range []int64{r.Input, r.Creation, r.Reads} {
			denom.Add(denom, big.NewInt(n))
		}
		if denom.Sign() > 0 {
			share := new(big.Rat).SetFrac(big.NewInt(extra), denom)
			if share.Cmp(big.NewRat(1, 1)) > 0 {
				share.SetInt64(1)
			}
			estimate := new(big.Rat).Mul(share, big.NewRat(int64(r.Recent.Account), 2_000_000))
			amount, _ := RatToMicroUSD(estimate)
			waste = moneyJSON(amount)
			label = "估算值 $" + FormatUSD2(amount)
			if estimate.Mul(estimate, big.NewRat(60, int64(d.cfg.Watchdog.WindowMinutes))).Cmp(big.NewRat(10, 1)) >= 0 {
				s.Critical = true
			}
		}
	}
	s.Details = map[string]any{"baseline_hit_pct": ratioValue(baseline),
		"recent_hit_pct":               ratioValue(recent),
		"drop_pp":                      ratioValue(drop),
		"recent_eligible_reqs":         r.Eligible,
		"recent_eligible_input_tokens": r.Tokens,
		"extra_uncached_tokens":        extra,
		"estimated_waste_usd":          waste,
		"estimated_waste_is_estimate":  waste != nil,
	}
	s.Summary = fmt.Sprintf("缓存命中 %.2f%% → %.2f%% · 跌幅 %.2fpp · 多耗 %d tokens · %s，检查缓存策略", ratioValue(baseline), ratioValue(recent), ratioValue(drop), extra, label)
	return s
}
func anomalyAmount(v telemetry.FinOpsSignal) MicroUSD {
	key := "gross_margin"
	if v.EventType == spikeEvent {
		key = "burn_1h_cost"
		if v.Observation.TriggerBasis == "budget" {
			key = "today_cost"
		}
	}
	if v.EventType == cacheEvent {
		key = "estimated_waste_usd"
	}
	if n, ok := v.Details[key].(json.Number); ok {
		r, _ := ParseDecimalToRat(n.String())
		m, _ := RatToMicroUSD(r)
		if key == "gross_margin" {
			return -m
		}
		return m
	}
	return 0
}
