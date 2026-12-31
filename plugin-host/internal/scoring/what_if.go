package scoring

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"sub2api-plugin-host/internal/telemetry"
	"time"
)

const MaxWhatIfAccountDiffs = 500

type WhatIfRequest struct {
	AntiNoiseV2 *telemetry.AntiNoiseV2Config `json:"anti_noise_v2,omitempty"`
	CurvePreviewRequest
	GroupPolicies       *map[string]telemetry.GroupSLAPolicyOverride `json:"group_policies,omitempty"`
	SchedulingMode      string                                       `json:"scheduling_mode,omitempty"`
	GroupKeyFilter      string                                       `json:"group_key_filter,omitempty"`
	OnlyChangedAccounts *bool                                        `json:"only_changed_accounts,omitempty"`
}

type WhatIfResponse struct {
	SnapshotAt                    string             `json:"snapshot_at"`
	CacheHit                      bool               `json:"cache_hit"`
	BaselineConfigVersion         int64              `json:"baseline_config_version"`
	CandidatePolicyHash           string             `json:"candidate_policy_hash"`
	SchedulingMode                string             `json:"scheduling_mode"`
	AlgorithmVersionBefore        string             `json:"algorithm_version_before"`
	AlgorithmVersionAfter         string             `json:"algorithm_version_after"`
	GroupTopologyDegraded         bool               `json:"group_topology_degraded"`
	GroupTopologyWarning          string             `json:"group_topology_warning"`
	CurvePreview                  WhatIfCurve        `json:"curve_preview"`
	AccountDiffSummary            AccountDiffSummary `json:"account_diff_summary"`
	GroupSLADiffs                 []GroupSLADiff     `json:"group_sla_diffs"`
	RiskGate                      telemetry.RiskGate `json:"risk_gate"`
	AccountsTruncated             bool               `json:"accounts_truncated"`
	AccountsTotalBeforeTruncation int                `json:"accounts_total_before_truncation"`
	AccountDiffs                  []AccountDiff      `json:"account_diffs"`
}

type GroupSLADiff struct {
	GroupKey                    string                  `json:"group_key"`
	GroupID                     *int64                  `json:"group_id"`
	DisplayName                 string                  `json:"display_name"`
	Platform                    string                  `json:"platform"`
	SLATierBefore               string                  `json:"sla_tier_before"`
	SLATierAfter                string                  `json:"sla_tier_after"`
	PolicyChanged               bool                    `json:"policy_changed"`
	RiskBefore                  string                  `json:"risk_before"`
	RiskAfter                   string                  `json:"risk_after"`
	RiskReasonsBefore           []string                `json:"risk_reasons_before"`
	RiskReasonsAfter            []string                `json:"risk_reasons_after"`
	RiskWorsened                bool                    `json:"risk_worsened"`
	RiskImproved                bool                    `json:"risk_improved"`
	TotalAccounts               int                     `json:"total_accounts"`
	AvailAccountsBefore         int                     `json:"avail_accounts_before"`
	AvailAccountsAfter          int                     `json:"avail_accounts_after"`
	TotalConcurrency            int                     `json:"total_concurrency"`
	ConcurrencyCoverage         string                  `json:"concurrency_coverage"`
	AvailConcurrencyBefore      int                     `json:"avail_concurrency_before"`
	AvailConcurrencyAfter       int                     `json:"avail_concurrency_after"`
	AvailConcurrencyRatioBefore float64                 `json:"avail_concurrency_ratio_before"`
	AvailConcurrencyRatioAfter  float64                 `json:"avail_concurrency_ratio_after"`
	CBPlannedBefore             int                     `json:"cb_planned_before"`
	CBPlannedAfter              int                     `json:"cb_planned_after"`
	CBRemainingSlotsBefore      int                     `json:"cb_remaining_slots_before"`
	CBRemainingSlotsAfter       int                     `json:"cb_remaining_slots_after"`
	CBBlockedByFloorAfter       int                     `json:"cb_blocked_by_floor_after"`
	T1PrimaryCountBefore        int                     `json:"t1_primary_count_before"`
	T1PrimaryCountAfter         int                     `json:"t1_primary_count_after"`
	NetAccountChangesInGroup    int                     `json:"net_account_changes_in_group"`
	EffectivePolicyBefore       EffectiveGroupSLAPolicy `json:"effective_policy_before"`
	EffectivePolicyAfter        EffectiveGroupSLAPolicy `json:"effective_policy_after"`
	RateMultiplier              *float64                `json:"rate_multiplier"`
}

type AccountDiff struct {
	BaselineGuardTags     []string `json:"baseline_guard_tags"`
	CandidateGuardTags    []string `json:"candidate_guard_tags"`
	GuardTagsChanged      bool     `json:"guard_tags_changed"`
	AccountID             int64    `json:"account_id"`
	Name                  string   `json:"name"`
	Platform              string   `json:"platform"`
	GroupKeys             []string `json:"group_keys"`
	GroupNames            []string `json:"group_names"`
	Concurrency           int      `json:"concurrency"`
	ConcurrencyKnown      bool     `json:"concurrency_known"`
	Pinned                bool     `json:"pinned"`
	ManualDrained         bool     `json:"manual_drained"`
	CurrentPriority       int      `json:"current_priority"`
	BaselineScore         float64  `json:"baseline_score"`
	BaselineHealth        string   `json:"baseline_health"`
	BaselineTier          string   `json:"baseline_tier"`
	BaselinePriority      int      `json:"baseline_priority"`
	BaselineAction        string   `json:"baseline_action"`
	BaselineCBPlanned     bool     `json:"baseline_cb_planned"`
	CandidateScore        float64  `json:"candidate_score"`
	CandidateHealth       string   `json:"candidate_health"`
	CandidateTier         string   `json:"candidate_tier"`
	CandidatePriority     int      `json:"candidate_priority"`
	CandidateAction       string   `json:"candidate_action"`
	CandidateCBPlanned    bool     `json:"candidate_cb_planned"`
	CBBlockedByFloor      bool     `json:"cb_blocked_by_floor"`
	NetScoreDelta         float64  `json:"net_score_delta"`
	NetPriorityDelta      int      `json:"net_priority_delta"`
	TierChanged           bool     `json:"tier_changed"`
	CBStatusChanged       bool     `json:"cb_status_changed"`
	ChangedFields         []string `json:"changed_fields"`
	MatchedPolicyGroupKey string   `json:"matched_policy_group_key"`
	CandidateReasons      []string `json:"candidate_reasons"`
}

type AccountDiffSummary struct {
	T1TearingBlockedBefore       int     `json:"t1_tearing_blocked_before"`
	T1TearingBlockedAfter        int     `json:"t1_tearing_blocked_after"`
	ZombieDampedBefore           int     `json:"zombie_damped_before"`
	ZombieDampedAfter            int     `json:"zombie_damped_after"`
	TotalAccounts                int     `json:"total_accounts"`
	ActiveNonDisabledCount       int     `json:"active_non_disabled_count"`
	NetChangedCount              int     `json:"net_changed_count"`
	NetPromotedCount             int     `json:"net_promoted_count"`
	NetDemotedCount              int     `json:"net_demoted_count"`
	TierChangedCount             int     `json:"tier_changed_count"`
	NewlyCircuitBrokenCount      int     `json:"newly_circuit_broken_count"`
	CircuitBreakReleasedCount    int     `json:"circuit_break_released_count"`
	CBBlockedByFloorCount        int     `json:"cb_blocked_by_floor_count"`
	PinnedUnaffectedCount        int     `json:"pinned_unaffected_count"`
	ManualDrainedUnaffectedCount int     `json:"manual_drained_unaffected_count"`
	BlastRadiusPct               float64 `json:"blast_radius_pct"`
	MaxAbsNetDelta               int     `json:"max_abs_net_delta"`
	AvgAbsNetDelta               float64 `json:"avg_abs_net_delta"`
}

type WhatIfCurve struct {
	BaselineCurvePoints  []CurvePoint   `json:"baseline_curve_points"`
	CandidateCurvePoints []CurvePoint   `json:"candidate_curve_points"`
	Distribution         []WhatIfBucket `json:"distribution"`
}

type WhatIfBucket struct {
	Range          string `json:"range"`
	MinPriority    int    `json:"min_priority"`
	MaxPriority    int    `json:"max_priority"`
	CurrentCount   int    `json:"current_count"`
	BaselineCount  int    `json:"baseline_count"`
	CandidateCount int    `json:"candidate_count"`
}

func (s *Service) RunWhatIf(ctx context.Context, q WhatIfRequest) (*WhatIfResponse, error) {
	return s.runWhatIf(ctx, q, s.cfgStore.Get())
}

func (s *Service) runWhatIf(ctx context.Context, q WhatIfRequest, base telemetry.AccountQualityConfig) (*WhatIfResponse, error) {
	cand := base.Clone()
	sc := cand.Scoring
	if q.AntiNoiseV2 != nil {
		sc.AntiNoiseV2 = q.AntiNoiseV2
		anti := sc.EffectiveAntiNoiseV2()
		sc.AntiNoiseV2 = &anti
	}
	if q.Step < 0 || q.Step > 10 || q.GroupKeyFilter != "" && !telemetry.ReCanonicalGroupKey.MatchString(q.GroupKeyFilter) {
		return nil, telemetry.ErrInvalidArgument
	}
	if q.AlgorithmVersion != "" {
		sc.AlgorithmVersion = q.AlgorithmVersion
	}
	if q.SchedulingMode != "" {
		sc.Scheduling.Mode = q.SchedulingMode
	}
	if q.V2 != nil {
		sc.V2 = q.V2
	}
	if !reflect.DeepEqual(q.Curve, telemetry.PriorityCurveCfg{}) {
		sc.Curve = q.Curve
	}
	if q.GroupPolicies != nil {
		sc.GroupPolicies = maps.Clone(*q.GroupPolicies)
		telemetry.NormalizeGroupPolicies(sc)
	}
	if q.Dimensions != nil {
		b, _ := json.Marshal(q.Dimensions)
		if err := json.Unmarshal(b, &sc.Dimensions); err != nil {
			return nil, err
		}
	}
	if q.Weights != nil {
		sc.Weights = *q.Weights
	}
	if q.CacheRate != nil {
		sc.CacheRate = *q.CacheRate
	}
	if q.TPS != nil {
		sc.TPS = *q.TPS
	}
	if q.TTFTPenalty != nil {
		sc.TTFTPenalty = *q.TTFTPenalty
	}
	if q.AllowDurationFallback != nil {
		sc.Latency.AllowDurationFallback = q.AllowDurationFallback
	}
	if q.MissingActiveDataPolicy != "" {
		sc.Scheduling.MissingActiveDataPolicy = q.MissingActiveDataPolicy
	}
	if err := telemetry.ValidateScoringConfig(*sc); err != nil {
		return nil, fmt.Errorf("%w: %v", telemetry.ErrInvalidArgument, err)
	}
	return s.whatIf(ctx, base, cand, q)
}

func (s *Service) EvaluateConfigRiskGate(ctx context.Context, b, c telemetry.AccountQualityConfig) (telemetry.RiskGate, error) {
	r, e := s.whatIf(ctx, b, c, WhatIfRequest{CurvePreviewRequest: CurvePreviewRequest{IncludeAccounts: boolPtr(false)}})
	if e != nil {
		return telemetry.RiskGate{}, e
	}
	return r.RiskGate, nil
}

func computeCandidatePolicyHash(c telemetry.ScoringConfig) string {
	c.Daily = telemetry.DailyReportCfg{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return fmt.Sprintf("%x", h[:8])
}

func (s *Service) whatIf(ctx context.Context, b, c telemetry.AccountQualityConfig, q WhatIfRequest) (*WhatIfResponse, error) {
	hash := computeCandidatePolicyHash(c.EffectiveScoring())
	key := fmt.Sprintf("v%d:%s", b.ConfigVersion, hash)
	cache := s.whatIfCache
	gen := cache.Gen()
	if r, ok := cache.Get(key); ok {
		return projectWhatIfView(r, q, true), nil
	}
	ch := s.whatIfSFGroup.DoChan(fmt.Sprintf("%d:%s", gen, key), func() (any, error) {
		if r, ok := cache.Get(key); ok && cache.Gen() == gen {
			return r, nil
		}
		ctx, cancel := context.WithTimeout(telemetry.WithPGClass(context.WithoutCancel(ctx), telemetry.PGClassOLAP), 15*time.Second)
		defer cancel()
		snap, e := s.fetchPoolSnapshot(ctx, b, &c, s.nowFunc().UTC())
		if e != nil {
			return nil, e
		}
		opts := poolEvalOpts{ForceIgnoreCooldown: true, BypassDwell: true, WhatIfSteadyState: true}
		base, e := evaluatePoolFromSnapshot(snap, snap.UsageMap, b, opts)
		if e != nil {
			return nil, e
		}
		usage := snap.CandUsageMap
		if usage == nil {
			usage = snap.UsageMap
		}
		candidate, e := evaluatePoolFromSnapshot(snap, usage, c, opts)
		if e != nil {
			return nil, e
		}
		r := ComputeWhatIfDiff(base, candidate, snap.Now)
		r.CandidatePolicyHash = hash
		cache.SetIfGen(key, r, 10*time.Second, gen)
		return r, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case v := <-ch:
		if v.Err != nil {
			return nil, v.Err
		}
		return projectWhatIfView(v.Val.(*WhatIfResponse), q, false), nil
	}
}

func projectWhatIfView(full *WhatIfResponse, q WhatIfRequest, hit bool) *WhatIfResponse {
	r := *full
	r.CacheHit = hit
	r.AccountDiffs = []AccountDiff{}
	if q.GroupKeyFilter != "" {
		r.GroupSLADiffs = []GroupSLADiff{}
		for _, g := range full.GroupSLADiffs {
			if g.GroupKey == q.GroupKeyFilter {
				r.GroupSLADiffs = append(r.GroupSLADiffs, g)
			}
		}
	}
	if inherited(q.IncludeAccounts, true) {
		for _, d := range full.AccountDiffs {
			if inherited(q.OnlyChangedAccounts, false) && len(d.ChangedFields) == 0 || q.GroupKeyFilter != "" && !slices.Contains(d.GroupKeys, q.GroupKeyFilter) {
				continue
			}
			r.AccountsTotalBeforeTruncation++
			if len(r.AccountDiffs) < MaxWhatIfAccountDiffs {
				r.AccountDiffs = append(r.AccountDiffs, d)
			} else {
				r.AccountsTruncated = true
			}
		}
	}
	step := q.Step
	if step == 0 {
		step = defaultCurveStep
	}
	sample := func(points []CurvePoint) []CurvePoint {
		var v []CurvePoint
		for _, p := range points {
			if int(p.Score)%step == 0 || p.Score == 100 {
				v = append(v, p)
			}
		}
		return v
	}
	r.CurvePreview.BaselineCurvePoints = sample(full.CurvePreview.BaselineCurvePoints)
	r.CurvePreview.CandidateCurvePoints = sample(full.CurvePreview.CandidateCurvePoints)
	return &r
}

func steady(a AccountScoringOverviewItem) (int, bool) {
	if a.Pinned || a.ManualDrained || a.Status == "disabled" || a.HysteresisStatus == HysteresisInsufficientData {
		return a.CurrentPriority, false
	}
	p := a.TargetPriorityRaw
	if p <= 0 {
		p = a.CurrentPriority
	}
	return p, a.Schedulable && a.TargetSchedulable != nil && !*a.TargetSchedulable
}

func projectedGroups(r *poolEvalResult, now time.Time) map[string]GroupSLATopologyItem {
	inputs := slices.Clone(r.topoInputs)
	for i := range inputs {
		a := &inputs[i]
		_, cb := steady(a.Item)
		a.IsCBPlanned = cb
		if cb {
			a.Schedulable = false
			a.PrevCBByPlugin = true
		}
	}
	groups, _ := BuildGroupSLATopology(inputs, r.groupsByID, r.scCfg, now)
	m := map[string]GroupSLATopologyItem{}
	for _, g := range groups {
		m[g.GroupKey] = g
	}
	return m
}

func whatIfPoints(sc telemetry.ScoringConfig) []CurvePoint {
	if sc.EffectiveAlgorithmVersion() == "v2" {
		return GenerateV2TierCurvePoints(sc, 1)
	}
	return GenerateCurvePoints(sc.Curve, 1)
}

func ComputeWhatIfDiff(b, c *poolEvalResult, now time.Time) *WhatIfResponse {
	r := &WhatIfResponse{SnapshotAt: now.Format(time.RFC3339), BaselineConfigVersion: b.aqCfg.ConfigVersion, SchedulingMode: c.scCfg.Scheduling.Mode, AlgorithmVersionBefore: b.scCfg.EffectiveAlgorithmVersion(), AlgorithmVersionAfter: c.scCfg.EffectiveAlgorithmVersion(), GroupTopologyDegraded: b.groupTopologyDegraded, GroupTopologyWarning: b.groupTopologyWarning, GroupSLADiffs: []GroupSLADiff{}, AccountDiffs: []AccountDiff{}}
	r.CurvePreview = WhatIfCurve{BaselineCurvePoints: whatIfPoints(b.scCfg), CandidateCurvePoints: whatIfPoints(c.scCfg)}
	for _, d := range curveBuildDistributionBuckets(c.scCfg.Curve) {
		r.CurvePreview.Distribution = append(r.CurvePreview.Distribution, WhatIfBucket{Range: d.Range, MinPriority: d.MinPriority, MaxPriority: d.MaxPriority})
	}
	before, after := projectedGroups(b, now), projectedGroups(c, now)
	groups := map[string]*GroupSLADiff{}
	for k, x := range before {
		y := after[k]
		groups[k] = &GroupSLADiff{
			GroupKey:                    k,
			GroupID:                     x.GroupID,
			Platform:                    x.Platform,
			RateMultiplier:              x.RateMultiplier,
			DisplayName:                 x.DisplayName,
			SLATierBefore:               x.SLATier,
			SLATierAfter:                y.SLATier,
			PolicyChanged:               !reflect.DeepEqual(x.EffectivePolicy, y.EffectivePolicy),
			EffectivePolicyBefore:       x.EffectivePolicy,
			EffectivePolicyAfter:        y.EffectivePolicy,
			RiskBefore:                  x.RiskLevel,
			RiskAfter:                   y.RiskLevel,
			RiskWorsened:                groupRiskRank(y.RiskLevel) > groupRiskRank(x.RiskLevel),
			RiskImproved:                groupRiskRank(y.RiskLevel) < groupRiskRank(x.RiskLevel),
			RiskReasonsBefore:           x.RiskReasons,
			RiskReasonsAfter:            y.RiskReasons,
			TotalAccounts:               x.TotalAccounts,
			AvailAccountsBefore:         x.AvailableAccounts,
			AvailAccountsAfter:          y.AvailableAccounts,
			TotalConcurrency:            inherited(x.TotalConcurrency, 0),
			ConcurrencyCoverage:         x.ConcurrencyCoverage,
			AvailConcurrencyBefore:      inherited(x.AvailableConcurrency, 0),
			AvailConcurrencyAfter:       inherited(y.AvailableConcurrency, 0),
			AvailConcurrencyRatioBefore: inherited(x.AvailableConcurrencyRatioPct, 0),
			AvailConcurrencyRatioAfter:  inherited(y.AvailableConcurrencyRatioPct, 0),
			CBRemainingSlotsBefore:      inherited(x.CBRemainingSlots, 0),
			CBRemainingSlotsAfter:       inherited(y.CBRemainingSlots, 0),
		}
	}
	s := &r.AccountDiffSummary
	s.TotalAccounts = len(c.items)
	for i, y := range c.items {
		x := b.items[i]
		bp, bc := steady(x)
		cp, cc := steady(y)
		d := AccountDiff{AccountID: y.AccountID, Name: y.Name, Platform: y.Platform, GroupKeys: y.GroupKeys, GroupNames: y.GroupNames, Concurrency: inherited(y.Concurrency, 0), ConcurrencyKnown: y.ConcurrencyKnown, Pinned: y.Pinned, ManualDrained: y.ManualDrained, CurrentPriority: y.CurrentPriority, BaselineScore: x.DynamicScore, BaselineHealth: x.HealthState, BaselineTier: x.AssignedTier, BaselinePriority: bp, BaselineAction: x.PriorityAction, BaselineCBPlanned: bc, CandidateScore: y.DynamicScore, CandidateHealth: y.HealthState, CandidateTier: y.AssignedTier, CandidatePriority: cp, CandidateAction: y.PriorityAction, CandidateCBPlanned: cc, NetScoreDelta: round2(y.DynamicScore - x.DynamicScore), NetPriorityDelta: cp - bp, TierChanged: x.AssignedTier != y.AssignedTier, CBStatusChanged: bc != cc, MatchedPolicyGroupKey: y.MatchedPolicyGroupKey, CandidateReasons: y.Reasons, ChangedFields: []string{}}
		d.BaselineGuardTags = append([]string{}, x.GuardTags...)
		d.CandidateGuardTags = append([]string{}, y.GuardTags...)
		d.GuardTagsChanged = !slices.Equal(x.GuardTags, y.GuardTags)
		if slices.Contains(x.GuardTags, GuardTagModelTearingBlockedT1) {
			s.T1TearingBlockedBefore++
		}
		if slices.Contains(y.GuardTags, GuardTagModelTearingBlockedT1) {
			s.T1TearingBlockedAfter++
		}
		if slices.Contains(x.GuardTags, GuardTagZeroTrafficProbeDamped) {
			s.ZombieDampedBefore++
		}
		if slices.Contains(y.GuardTags, GuardTagZeroTrafficProbeDamped) {
			s.ZombieDampedAfter++
		}
		for _, code := range y.Reasons {
			if code == "group_account_floor_protected" || code == "group_concurrency_floor_protected" || code == "group_concurrency_ratio_protected" {
				d.CBBlockedByFloor = true
			}
		}
		for j := range r.CurvePreview.Distribution {
			v := &r.CurvePreview.Distribution[j]
			in := func(p int) bool { return p >= v.MinPriority && p <= v.MaxPriority }
			if in(bp) {
				v.BaselineCount++
			}
			if in(cp) {
				v.CandidateCount++
			}
			if in(y.CurrentPriority) {
				v.CurrentCount++
			}
		}
		if y.Status != "disabled" {
			s.ActiveNonDisabledCount++
		}
		switch {
		case y.Pinned:
			s.PinnedUnaffectedCount++
		case y.ManualDrained:
			s.ManualDrainedUnaffectedCount++
		case y.Status != "disabled":
			change := func(ok bool, name string) {
				if ok {
					d.ChangedFields = append(d.ChangedFields, name)
				}
			}
			change(d.GuardTagsChanged, "guard_tags")
			change(d.NetScoreDelta != 0, "score")
			change(d.BaselineHealth != d.CandidateHealth, "health")
			change(d.TierChanged, "tier")
			change(bp != cp, "priority")
			change(d.BaselineAction != d.CandidateAction, "action")
			change(bc != cc, "cb_planned")
			if d.CBBlockedByFloor {
				s.CBBlockedByFloorCount++
			}
			if d.TierChanged {
				s.TierChangedCount++
			}
			if cc && !bc {
				s.NewlyCircuitBrokenCount++
			}
			if bc && !cc {
				s.CircuitBreakReleasedCount++
			}
			if cp < bp {
				s.NetPromotedCount++
			} else if cp > bp {
				s.NetDemotedCount++
			}
			if len(d.ChangedFields) > 0 {
				s.NetChangedCount++
				s.MaxAbsNetDelta = max(s.MaxAbsNetDelta, absInt(cp-bp))
				s.AvgAbsNetDelta += float64(absInt(cp - bp))
			}
		}
		for _, k := range y.GroupKeys {
			g := groups[k]
			if g == nil || y.Status == "disabled" {
				continue
			}
			if bc {
				g.CBPlannedBefore++
			}
			if cc {
				g.CBPlannedAfter++
			}
			if d.CBBlockedByFloor {
				g.CBBlockedByFloorAfter++
			}
			if x.AssignedTier == TierPrimary {
				g.T1PrimaryCountBefore++
			}
			if y.AssignedTier == TierPrimary {
				g.T1PrimaryCountAfter++
			}
			if len(d.ChangedFields) > 0 {
				g.NetAccountChangesInGroup++
			}
		}
		r.AccountDiffs = append(r.AccountDiffs, d)
	}
	s.BlastRadiusPct = round2(100 * float64(s.NetChangedCount) / float64(max(1, s.ActiveNonDisabledCount)))
	s.AvgAbsNetDelta = round2(s.AvgAbsNetDelta / float64(max(1, s.NetChangedCount)))
	for _, g := range groups {
		r.GroupSLADiffs = append(r.GroupSLADiffs, *g)
	}
	sort.Slice(r.GroupSLADiffs, func(i, j int) bool {
		x, y := r.GroupSLADiffs[i], r.GroupSLADiffs[j]
		if x.RiskWorsened != y.RiskWorsened {
			return x.RiskWorsened
		}
		if x.RiskAfter != y.RiskAfter {
			return groupRiskRank(x.RiskAfter) > groupRiskRank(y.RiskAfter)
		}
		if x.PolicyChanged != y.PolicyChanged {
			return x.PolicyChanged
		}
		if x.NetAccountChangesInGroup != y.NetAccountChangesInGroup {
			return x.NetAccountChangesInGroup > y.NetAccountChangesInGroup
		}
		return x.GroupKey < y.GroupKey
	})
	sort.Slice(r.AccountDiffs, func(i, j int) bool {
		x, y := r.AccountDiffs[i], r.AccountDiffs[j]
		if x.CBStatusChanged != y.CBStatusChanged {
			return x.CBStatusChanged
		}
		if x.CBStatusChanged && x.CandidateCBPlanned != y.CandidateCBPlanned {
			return x.CandidateCBPlanned
		}
		if x.TierChanged != y.TierChanged {
			return x.TierChanged
		}
		if absInt(x.NetPriorityDelta) != absInt(y.NetPriorityDelta) {
			return absInt(x.NetPriorityDelta) > absInt(y.NetPriorityDelta)
		}
		if math.Abs(x.NetScoreDelta) != math.Abs(y.NetScoreDelta) {
			return math.Abs(x.NetScoreDelta) > math.Abs(y.NetScoreDelta)
		}
		if x.Concurrency != y.Concurrency {
			return x.Concurrency > y.Concurrency
		}
		return x.AccountID < y.AccountID
	})
	r.RiskGate = riskGate(r)
	return r
}

func riskGate(r *WhatIfResponse) telemetry.RiskGate {
	g := telemetry.RiskGate{Level: "low", Reasons: []string{}}
	s := r.AccountDiffSummary
	if s.NetChangedCount > 0 {
		g.Level = "medium"
	}
	add := func(reason string) {
		if !slices.Contains(g.Reasons, reason) {
			g.Reasons = append(g.Reasons, reason)
		}
		g.RequiresConfirmation = true
		if g.Level != "critical" {
			g.Level = "high"
		}
	}
	if s.BlastRadiusPct >= 30 && s.NetChangedCount >= 3 {
		add("blast_radius_high")
	}
	for _, v := range r.GroupSLADiffs {
		if v.RiskWorsened && (v.RiskAfter == GroupRiskCritical || v.RiskAfter == GroupRiskSPOF) {
			add("group_risk_worsened_" + v.RiskAfter)
			if v.RiskAfter == GroupRiskCritical || v.CBPlannedAfter > v.CBPlannedBefore {
				g.Level = "critical"
			}
		}
		for _, code := range []string{"concurrency_floor_breached", "concurrency_ratio_critical", "concurrency_ratio_below_default_floor"} {
			if slices.Contains(v.RiskReasonsAfter, code) && !slices.Contains(v.RiskReasonsBefore, code) {
				add("concurrency_floor_tightened_breach")
			}
		}
	}
	if s.NewlyCircuitBrokenCount > 0 {
		add("newly_circuit_break_planned")
	}
	if r.AlgorithmVersionAfter != r.AlgorithmVersionBefore {
		add("algorithm_version_changed")
	}
	if r.SchedulingMode == "auto" && s.BlastRadiusPct >= 15 {
		add("auto_mode_blast_radius_elevated")
	}
	g.Summary = fmt.Sprintf("草稿影响 %d 个账号（%.2f%%），新增熔断 %d 个，护底拦截 %d 个。", s.NetChangedCount, s.BlastRadiusPct, s.NewlyCircuitBrokenCount, s.CBBlockedByFloorCount)
	return g
}
