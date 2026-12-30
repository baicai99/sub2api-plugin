package scoring

import (
	"context"
	"fmt"
	"sort"
	"sub2api-plugin-host/internal/telemetry"
	"time"
)

const (
	ConcurrencyCoverageFull    = "full"
	ConcurrencyCoveragePartial = "partial"
	ConcurrencyCoverageUnknown = "unknown"
)

type EffectiveGroupSLAPolicy struct {
	GroupKey                             string   `json:"group_key"`
	Customized                           bool     `json:"customized"`
	SLATier                              string   `json:"sla_tier"` // "vip"|"standard"|"batch"|"custom"|"global"
	Note                                 string   `json:"note,omitempty"`
	TTFTCircuitBreakEnabled              bool     `json:"ttft_circuit_break_enabled"`
	TTFTCircuitBreakAvgMs                int      `json:"ttft_circuit_break_avg_ms"`
	TTFTCircuitBreakDisableSchedulable   bool     `json:"ttft_circuit_break_disable_schedulable"`
	TTFTCircuitBreakMaxGroupDisablePct   int      `json:"ttft_circuit_break_max_group_disable_pct"` // 显式保留 0
	MinAvailableAccountsFloor            int      `json:"min_available_accounts_floor"`
	MinAvailableConcurrencyFloor         int      `json:"min_available_concurrency_floor"`
	MinAvailableConcurrencyRatioPct      float64  `json:"min_available_concurrency_ratio_pct"`
	HasCustomConcurrencyAbsFloor         bool     `json:"has_custom_concurrency_abs_floor"`
	HasCustomConcurrencyRatioFloor       bool     `json:"has_custom_concurrency_ratio_floor"`
	AlertMinAvailableAccounts            *int     `json:"alert_min_available_accounts,omitempty"`
	AlertMinAvailableRatioPct            *float64 `json:"alert_min_available_ratio_pct,omitempty"`
	AlertMinAvailableConcurrency         *int     `json:"alert_min_available_concurrency,omitempty"`
	AlertMinAvailableConcurrencyRatioPct *float64 `json:"alert_min_available_concurrency_ratio_pct,omitempty"`
	HeadMinScore                         float64  `json:"head_min_score"`
	HeadGapPoints                        float64  `json:"head_gap_points"`
	MaxCanariesPerGroup                  int      `json:"max_canaries_per_group"`
}

// ComputeConcurrencyCoverage 精确定义并发覆盖状态（全链路唯一真值源）。
func ComputeConcurrencyCoverage(totalActiveAccounts, concurrencyKnownCount, totalConcurrency int) string {
	if totalActiveAccounts <= 0 || concurrencyKnownCount <= 0 || totalConcurrency <= 0 {
		return ConcurrencyCoverageUnknown
	}
	if concurrencyKnownCount >= totalActiveAccounts {
		return ConcurrencyCoverageFull
	}
	return ConcurrencyCoveragePartial
}

type AccountEffectiveGroupPolicy struct {
	TTFTCircuitBreakEnabled            bool
	TTFTCircuitBreakAvgMs              int
	TTFTCircuitBreakDisableSchedulable bool
	MatchedPolicyGroupKey              string
}

type GroupCapacityState struct {
	GroupKey            string
	TotalActiveAccounts int
	UsableNonDead       int // 熔断占比上限分母（排除 disabled/error/Dead/ManualDrained/非插件!sched）
	RemainingAvailAccs  int // 严格 IsAccountTrulyAvailable 可用账号数
	PluginDisabledCount int // 已由插件熔断禁调数
	ConcurrencyKnownCnt int
	TotalConcurrency    int // 活跃非 disabled 账号已知并发之和
	RemainingAvailConc  int // 严格真可用账号已知并发之和
	ConcurrencyCoverage string
}

type GroupCBGuardResult struct {
	Allowed                    bool
	BlockedByAccountFloor      bool // "group_account_floor_protected"
	BlockedByCBCap             bool // "group_cb_cap_reached"
	BlockedByConcurrencyFloor  bool // "group_concurrency_floor_protected"
	BlockedByConcurrencyRatio  bool // "group_concurrency_ratio_protected"
	EffectiveAccountFloor      int  // max(1, min(policy.MinAvailableAccountsFloor, max(1, st.UsableNonDead)))
	CBMaxAllowed               int  // policy.MaxDisablePct<=0 ? 0 : floor(UsableNonDead * pct / 100)
	AvailAccountsAfter         int
	AvailConcurrencyAfter      int
	AvailConcurrencyRatioAfter float64
	BlockingReasons            []string // 确定性顺序：account_floor -> cb_cap -> conc_floor -> conc_ratio
}

type GroupAwareUsageRepository interface {
	// QueryUsageMultiWindowBatchDualThresholds 在单次 usage_logs 索引扫描内，
	// 按每账号独立 TTFT 慢阈值计算 Baseline（以及可选 Candidate）的 s_ttft_slow_n / s_ttft_slow_span_s / b_ttft_slow_n。
	// 当 candThresholds == nil 时仅返回 baseMap（实时调度路径）；
	// 当 candThresholds != nil 时单次扫描同时返回 baseMap 与 candMap（What-If 路径，0 双倍 DB 扫描）。
	QueryUsageMultiWindowBatchDualThresholds(
		ctx context.Context,
		accountIDs []int64,
		longStart, medStart, shortStart, end time.Time,
		defaultBaseThreshMs int,
		baseThresholds map[int64]int,
		candThresholds map[int64]int,
		ttftWatermarks map[int64]time.Time,
	) (baseMap map[int64]MultiWindowUsageRow, candMap map[int64]MultiWindowUsageRow, err error)
}

func inherited[T any](x *T, d T) T {
	if x != nil {
		return *x
	}
	return d
}

func ResolveEffectiveGroupPolicy(k string, sc telemetry.ScoringConfig) EffectiveGroupSLAPolicy {
	v := sc.EffectiveV2()
	p, ok := sc.GroupPolicies[k]
	tier := "global"
	if ok {
		tier = p.SLATier
		if tier == "" {
			tier = "custom"
		}
	}
	return EffectiveGroupSLAPolicy{GroupKey: k, Customized: ok, SLATier: tier, Note: p.Note,
		HasCustomConcurrencyAbsFloor:         inherited(p.MinAvailableConcurrencyFloor, 0) > 0,
		HasCustomConcurrencyRatioFloor:       inherited(p.MinAvailableConcurrencyRatioPct, 0) > 0,
		TTFTCircuitBreakEnabled:              inherited(p.TTFTCircuitBreakEnabled, v.EffectiveTTFTCircuitBreakEnabled()),
		TTFTCircuitBreakAvgMs:                inherited(p.TTFTCircuitBreakAvgMs, v.TTFTCircuitBreakAvgMs),
		TTFTCircuitBreakDisableSchedulable:   inherited(p.TTFTCircuitBreakDisableSchedulable, v.EffectiveTTFTCircuitBreakDisableSchedulable()),
		TTFTCircuitBreakMaxGroupDisablePct:   inherited(p.TTFTCircuitBreakMaxGroupDisablePct, v.TTFTCircuitBreakMaxGroupDisablePct),
		MinAvailableAccountsFloor:            inherited(p.MinAvailableAccountsFloor, *v.DefaultMinAvailableAccountsFloor),
		MinAvailableConcurrencyFloor:         inherited(p.MinAvailableConcurrencyFloor, *v.DefaultMinAvailableConcurrencyFloor),
		MinAvailableConcurrencyRatioPct:      inherited(p.MinAvailableConcurrencyRatioPct, *v.DefaultMinAvailableConcurrencyRatioPct),
		AlertMinAvailableAccounts:            p.AlertMinAvailableAccounts,
		AlertMinAvailableRatioPct:            p.AlertMinAvailableRatioPct,
		AlertMinAvailableConcurrency:         p.AlertMinAvailableConcurrency,
		AlertMinAvailableConcurrencyRatioPct: p.AlertMinAvailableConcurrencyRatioPct,
		HeadMinScore:                         inherited(p.HeadMinScore, v.HeadMinScore),
		HeadGapPoints:                        inherited(p.HeadGapPoints, v.HeadGapPoints),
		MaxCanariesPerGroup:                  inherited(p.MaxCanariesPerGroup, v.MaxCanariesPerGroup),
	}
}

func ResolveAccountEffectivePolicy(keys []string, sc telemetry.ScoringConfig) AccountEffectiveGroupPolicy {
	if len(keys) == 0 {
		keys = []string{""}
	}
	out := AccountEffectiveGroupPolicy{TTFTCircuitBreakDisableSchedulable: true, TTFTCircuitBreakAvgMs: sc.EffectiveV2().TTFTCircuitBreakAvgMs}
	custom := false
	for _, k := range keys {
		p := ResolveEffectiveGroupPolicy(k, sc)
		out.TTFTCircuitBreakDisableSchedulable = out.TTFTCircuitBreakDisableSchedulable && p.TTFTCircuitBreakDisableSchedulable
		if !p.TTFTCircuitBreakEnabled {
			continue
		}
		tie := p.Customized && !custom || p.Customized == custom && k < out.MatchedPolicyGroupKey
		if !out.TTFTCircuitBreakEnabled || p.TTFTCircuitBreakAvgMs < out.TTFTCircuitBreakAvgMs || p.TTFTCircuitBreakAvgMs == out.TTFTCircuitBreakAvgMs && tie {
			out.TTFTCircuitBreakEnabled = true
			out.TTFTCircuitBreakAvgMs = p.TTFTCircuitBreakAvgMs
			out.MatchedPolicyGroupKey = k
			custom = p.Customized
		}
	}
	return out
}

func CanCircuitBreakDisableInGroupV2(st GroupCapacityState, p EffectiveGroupSLAPolicy, available bool, conc int, known bool) GroupCBGuardResult {
	r := GroupCBGuardResult{
		EffectiveAccountFloor: max(1, min(p.MinAvailableAccountsFloor, st.UsableNonDead)),
		CBMaxAllowed:          st.UsableNonDead * max(0, p.TTFTCircuitBreakMaxGroupDisablePct) / 100,
		AvailAccountsAfter:    st.RemainingAvailAccs,
		AvailConcurrencyAfter: st.RemainingAvailConc,
	}
	if available {
		r.AvailAccountsAfter--
	}
	if r.AvailAccountsAfter < r.EffectiveAccountFloor {
		r.BlockedByAccountFloor = true
		r.BlockingReasons = append(r.BlockingReasons, "group_account_floor_protected")
	}
	if st.PluginDisabledCount >= r.CBMaxAllowed {
		r.BlockedByCBCap = true
		r.BlockingReasons = append(r.BlockingReasons, "group_cb_cap_reached")
	}
	if available && known && conc > 0 && st.ConcurrencyCoverage != ConcurrencyCoverageUnknown && st.TotalConcurrency > 0 {
		r.AvailConcurrencyAfter = max(0, r.AvailConcurrencyAfter-conc)
		r.AvailConcurrencyRatioAfter = float64(r.AvailConcurrencyAfter) * 100 / float64(st.TotalConcurrency)
		if r.AvailConcurrencyAfter < p.MinAvailableConcurrencyFloor {
			r.BlockedByConcurrencyFloor = true
			r.BlockingReasons = append(r.BlockingReasons, "group_concurrency_floor_protected")
		}
		if r.AvailConcurrencyRatioAfter+1e-9 < p.MinAvailableConcurrencyRatioPct {
			r.BlockedByConcurrencyRatio = true
			r.BlockingReasons = append(r.BlockingReasons, "group_concurrency_ratio_protected")
		}
	}
	r.Allowed = len(r.BlockingReasons) == 0
	return r
}

func topologySignals(groups []GroupSLATopologyItem, inputs []GroupTopologyAccountInput) []GroupCapacitySignal {
	byID := map[int64]GroupTopologyAccountInput{}
	for _, a := range inputs {
		byID[a.Item.AccountID] = a
	}
	out := make([]GroupCapacitySignal, 0, len(groups))
	ratio := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		v := *p / 100
		return &v
	}
	for _, g := range groups {
		if g.TotalAccounts == 0 {
			continue
		}
		p := g.EffectivePolicy
		sig := GroupCapacitySignal{Platform: g.Platform,
			GroupKey:                          g.GroupKey,
			GroupID:                           g.GroupID,
			DisplayName:                       g.DisplayName,
			TotalActiveAccounts:               g.TotalAccounts,
			AvailableAccounts:                 g.AvailableAccounts,
			DeadAccounts:                      g.DeadAccounts,
			QuarantinedAccounts:               g.QuarantinedAccounts,
			CircuitBrokenAccounts:             inherited(g.CBActiveCount, 0),
			UnavailableAccountIDs:             g.UnavailableIDs,
			TotalConcurrency:                  inherited(g.TotalConcurrency, 0),
			AvailableConcurrency:              inherited(g.AvailableConcurrency, 0),
			ConcurrencyKnownCount:             g.ConcurrencyKnownCount,
			ConcurrencyCoverage:               g.ConcurrencyCoverage,
			SLATier:                           p.SLATier,
			PolicyCustomized:                  p.Customized,
			HasCustomConcurrencyAbsFloor:      p.HasCustomConcurrencyAbsFloor,
			HasCustomConcurrencyRatioFloor:    p.HasCustomConcurrencyRatioFloor,
			HardConcurrencyFloor:              p.MinAvailableConcurrencyFloor,
			HardConcurrencyRatioPct:           p.MinAvailableConcurrencyRatioPct,
			EffectiveMinAvailAccounts:         p.AlertMinAvailableAccounts,
			EffectiveMinAvailRatio:            ratio(p.AlertMinAvailableRatioPct),
			EffectiveMinAvailConcurrency:      inherited(p.AlertMinAvailableConcurrency, p.MinAvailableConcurrencyFloor),
			EffectiveMinAvailConcurrencyRatio: ratio(p.AlertMinAvailableConcurrencyRatioPct),
		}
		ids := append([]int64(nil), g.UnavailableIDs...)
		sort.Slice(ids, func(i, j int) bool {
			x, y := byID[ids[i]], byID[ids[j]]
			if x.Concurrency != y.Concurrency {
				return x.Concurrency > y.Concurrency
			}
			return ids[i] < ids[j]
		})
		for _, id := range ids {
			a := byID[id]
			if !a.ConcurrencyKnown || a.Concurrency <= 0 {
				continue
			}
			cause := a.RawHealthState
			if a.ManualDrained {
				cause = "人工摘流"
			} else if a.PrevCBByPlugin {
				cause = "TTFT 熔断"
			} else if a.IsRateLimitedNow {
				cause = "限流"
			}
			sig.TopUnavailableConcurrencyAccounts = append(sig.TopUnavailableConcurrencyAccounts, fmt.Sprintf("%s(并发%d, %s)", a.Item.Name, a.Concurrency, cause))
			if len(sig.TopUnavailableConcurrencyAccounts) == 3 {
				break
			}
		}
		out = append(out, sig)
	}
	return out
}
