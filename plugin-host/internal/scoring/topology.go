package scoring

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// CanonicalGroupKey returns the unified scheduling group key "group:<id>".
func CanonicalGroupKey(gid int64) string {
	return fmt.Sprintf("group:%d", gid)
}

// CanonicalPlatformGroupKey returns the unified platform fallback key "platform:<plat>".
func CanonicalPlatformGroupKey(platform string) string {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "unknown"
	}
	return "platform:" + plat
}

// resolveAccountGroupKeys returns canonical group keys for an account ("group:<id>" list or ["platform:<plat>"]).
func resolveAccountGroupKeys(groupIDs []int64, platform string) []string {
	if len(groupIDs) > 0 {
		keys := make([]string, 0, len(groupIDs))
		for _, gid := range groupIDs {
			keys = append(keys, CanonicalGroupKey(gid))
		}
		return keys
	}
	return []string{CanonicalPlatformGroupKey(platform)}
}

// resolveAccountGroupNames maps sorted groupIDs to display names aligned 1:1 with groupIDs.
// Returns an empty non-nil slice for ungrouped accounts.
func resolveAccountGroupNames(groupIDs []int64, groupsByID map[int64]GroupMeta) []string {
	if len(groupIDs) == 0 {
		return []string{}
	}
	names := make([]string, 0, len(groupIDs))
	for _, gid := range groupIDs {
		name := fmt.Sprintf("Group #%d", gid)
		if meta, ok := groupsByID[gid]; ok && strings.TrimSpace(meta.Name) != "" {
			name = strings.TrimSpace(meta.Name)
		}
		names = append(names, name)
	}
	return names
}

// NormalizeCBMaxDisablePct normalizes v2Cfg.TTFTCircuitBreakMaxGroupDisablePct (exact v2_pipeline parity).
func NormalizeCBMaxDisablePct(pct int) int {
	if pct <= 0 {
		return 50
	}
	return pct
}

// ClassifyCBUsableMember classifies an account's participation in v2 group blackout & CB blast-radius accounting.
// Exact 1:1 parity with v2_pipeline Pass 3:
//   - INCLUDED: status in {"", "active"} AND rawHealthState != HealthStateDead AND (schedulable || prevCBByPlugin)
//   - EXCLUDED: disabled/error, DEAD (auth/balance/probe_all_failed), or manually unschedulable (!schedulable && !prevCBByPlugin)
//   - Pinned active non-DEAD accounts ARE included (they contribute to routing capacity & blackout safety).
func ClassifyCBUsableMember(status, rawHealthState string, schedulable, prevCBByPlugin bool) (usable, sched, pluginDisabled bool) {
	c := ClassifyGroupMemberCapacity(GroupMemberCapacityInput{Status: status, RawHealthState: rawHealthState, Schedulable: schedulable, PrevCBByPlugin: prevCBByPlugin})
	return c.UsableNonDead, c.TrulyAvailableSched, c.PluginDisabled
}

// IsAccountTrulyAvailable 定义严格真可用口径（单一真值源）。
// 严格排除：disabled/error、!schedulable、插件熔断中、人工 Drain 中、
// HealthStateDead、HealthStateQuarantined、IsTempUnschedNow、IsRateLimitedNow、IsOverloadedNow。
func IsAccountTrulyAvailable(
	status, rawHealthState string,
	schedulable, prevCBByPlugin bool,
	isTempUnschedNow, isRateLimitedNow, isOverloadedNow bool,
	manualDrained bool,
) bool {
	stNorm := strings.ToLower(strings.TrimSpace(status))
	if stNorm != "" && stNorm != "active" {
		return false
	}
	if !schedulable || prevCBByPlugin || manualDrained {
		return false
	}
	if rawHealthState == HealthStateDead || rawHealthState == HealthStateQuarantined {
		return false
	}
	if isTempUnschedNow || isRateLimitedNow || isOverloadedNow {
		return false
	}
	return true
}

type GroupMemberCapacityInput struct {
	Status           string
	RawHealthState   string
	Schedulable      bool
	PrevCBByPlugin   bool
	IsTempUnschedNow bool
	IsRateLimitedNow bool
	IsOverloadedNow  bool
	ManualDrained    bool
}

type GroupMemberCapacityClass struct {
	UsableNonDead       bool // 仅作分组熔断百分比上限 (cb_max_allowed) 分母；排除 disabled/error/Dead/ManualDrained/非插件!sched
	TrulyAvailableSched bool // 严格防全灭真可用同伴数（IsAccountTrulyAvailable）
	PluginDisabled      bool // 当前由插件熔断禁调计数
}

func ClassifyGroupMemberCapacity(in GroupMemberCapacityInput) GroupMemberCapacityClass {
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if (status != "" && status != "active") || in.RawHealthState == HealthStateDead || in.ManualDrained {
		return GroupMemberCapacityClass{}
	}
	return GroupMemberCapacityClass{
		UsableNonDead:       in.Schedulable || in.PrevCBByPlugin,
		PluginDisabled:      !in.Schedulable && in.PrevCBByPlugin,
		TrulyAvailableSched: IsAccountTrulyAvailable(status, in.RawHealthState, in.Schedulable, in.PrevCBByPlugin, in.IsTempUnschedNow, in.IsRateLimitedNow, in.IsOverloadedNow, in.ManualDrained),
	}

}

// ComputeGroupCBCapacity computes exact Engine v2 circuit-breaker headroom and blackout floor.
func ComputeGroupCBCapacity(usableNonDead, schedulableNonDead, pluginDisabledCount, maxDisablePct int) GroupCBCapacity {
	pct := NormalizeCBMaxDisablePct(maxDisablePct)
	maxAllowed := int(math.Floor(float64(usableNonDead) * float64(pct) / 100.0))
	capRemain := maxAllowed - pluginDisabledCount
	if capRemain < 0 {
		capRemain = 0
	}
	blackoutRemain := schedulableNonDead - 1
	if blackoutRemain < 0 {
		blackoutRemain = 0
	}
	remSlots := capRemain
	if blackoutRemain < remSlots {
		remSlots = blackoutRemain
	}
	floor := 0
	if usableNonDead > 0 {
		floor = 1
	}
	return GroupCBCapacity{
		MaxDisablePct:       pct,
		UsableNonDead:       usableNonDead,
		SchedulableNonDead:  schedulableNonDead,
		PluginDisabledCount: pluginDisabledCount,
		CBMaxAllowed:        maxAllowed,
		CBRemainingSlots:    remSlots,
		BlackoutFloor:       floor,
		BlackoutProtected:   schedulableNonDead <= 1,
		CBCapReached:        usableNonDead > 0 && remSlots == 0,
	}
}

// CanCircuitBreakDisableInGroup evaluates the exact per-group guard inside v2_pipeline Pass 3.
func CanCircuitBreakDisableInGroup(usableNonDead, schedulableNonDead, pluginDisabledCount, maxDisablePct int, accSchedulable bool) (hasOtherSched, capExceeded bool) {
	cap := ComputeGroupCBCapacity(usableNonDead, schedulableNonDead, pluginDisabledCount, maxDisablePct)
	minNeeded := 1
	if accSchedulable {
		minNeeded = 2
	}
	hasOtherSched = schedulableNonDead >= minNeeded
	capExceeded = pluginDisabledCount+1 > cap.CBMaxAllowed
	return hasOtherSched, capExceeded
}

// GroupTopologyAccountInput carries per-account live state required by BuildGroupSLATopology.
type GroupTopologyAccountInput struct {
	IsRateLimitedNow bool
	IsOverloadedNow  bool
	ManualDrained    bool
	Item             AccountScoringOverviewItem
	RuntimeStatus    string
	Schedulable      bool
	RawHealthState   string
	PrevCBByPlugin   bool
	IsCBPlanned      bool
	IsCBConfirming   bool
	IsTempUnschedNow bool
	LiveCBResumeAt   *time.Time
	CanaryActive     bool
	Concurrency      int
	ConcurrencyKnown bool
	GroupIDs         []int64
	GroupKeys        []string
}

// BuildGroupSLATopology builds the deterministic per-group SLA topology cards and pool summary.
// Engine v1 mode strictly sets all v2-exclusive pointer/map fields to nil so JSON omitempty hides them.
func BuildGroupSLATopology(
	accounts []GroupTopologyAccountInput,
	groupsByID map[int64]GroupMeta,
	scCfg telemetry.ScoringConfig,
	now time.Time,
) ([]GroupSLATopologyItem, GroupTopologySummary) {
	isV2 := scCfg.EffectiveAlgorithmVersion() == telemetry.AlgorithmVersionV2

	type memberEntry struct {
		accID       int64
		priority    int
		score       float64
		unavailable bool
	}

	type groupBucket struct {
		accBlocked, concBlocked bool
		key                     string
		groupID                 *int64
		displayName             string
		platform                string
		isPlatformFallback      bool
		rateMultiplier          *float64

		totalAccounts       int
		disabledAccounts    int
		availableAccounts   int
		healthyAccounts     int
		idleAccounts        int
		degradedAccounts    int
		quarantinedAccounts int
		deadAccounts        int
		tempUnschedAccounts int
		pinnedAccounts      int

		concKnownCount int
		totalConc      int
		availConc      int

		scoreSum     float64
		bestPriority *int

		tierDist          map[string]int
		usableNonDead     int
		schedNonDead      int
		pluginDisabledCnt int
		cbActiveCount     int
		cbPlannedCount    int
		cbConfirmingCount int
		canaryActiveCount int
		earliestCBResume  *time.Time

		members []memberEntry
	}

	buckets := make(map[string]*groupBucket)
	ensureGroupBucket := func(gid int64, fallbackPlatform string) *groupBucket {
		key := CanonicalGroupKey(gid)
		if b, ok := buckets[key]; ok {
			if b.platform == "" && fallbackPlatform != "" {
				b.platform = strings.ToLower(strings.TrimSpace(fallbackPlatform))
			}
			return b
		}
		idCopy := gid
		display := fmt.Sprintf("Group #%d", gid)
		plat := strings.ToLower(strings.TrimSpace(fallbackPlatform))
		var ratePtr *float64
		if meta, ok := groupsByID[gid]; ok {
			if strings.TrimSpace(meta.Name) != "" {
				display = strings.TrimSpace(meta.Name)
			}
			if strings.TrimSpace(meta.Platform) != "" {
				plat = strings.ToLower(strings.TrimSpace(meta.Platform))
			}
			if meta.RateKnown {
				r := round2(meta.RateMultiplier)
				ratePtr = &r
			}
		}
		b := &groupBucket{
			key:            key,
			groupID:        &idCopy,
			displayName:    display,
			platform:       plat,
			rateMultiplier: ratePtr,
		}
		if isV2 {
			b.tierDist = make(map[string]int)
		}
		buckets[key] = b
		return b
	}

	ensurePlatformBucket := func(platform string) *groupBucket {
		plat := strings.ToLower(strings.TrimSpace(platform))
		if plat == "" {
			plat = "unknown"
		}
		key := CanonicalPlatformGroupKey(plat)
		if b, ok := buckets[key]; ok {
			return b
		}
		b := &groupBucket{
			key:                key,
			displayName:        "Platform:" + plat,
			platform:           plat,
			isPlatformFallback: true,
		}
		if isV2 {
			b.tierDist = make(map[string]int)
		}
		buckets[key] = b
		return b
	}

	uniqueLiveCB := make(map[int64]struct{})

	for _, acc := range accounts {
		stNorm := strings.ToLower(strings.TrimSpace(acc.RuntimeStatus))
		if stNorm == "" {
			stNorm = strings.ToLower(strings.TrimSpace(acc.Item.Status))
		}
		isDisabled := stNorm == "disabled"
		isActiveStatus := stNorm == "" || stNorm == "active"

		var targets []*groupBucket
		if len(acc.GroupIDs) > 0 {
			for _, gid := range acc.GroupIDs {
				targets = append(targets, ensureGroupBucket(gid, acc.Item.Platform))
			}
		} else {
			targets = append(targets, ensurePlatformBucket(acc.Item.Platform))
		}

		if isDisabled {
			for _, b := range targets {
				b.disabledAccounts++
			}
			continue
		}

		rawHealth := acc.RawHealthState
		if rawHealth == "" {
			rawHealth = acc.Item.HealthState
		}
		liveCB := isV2 && isActiveStatus && rawHealth != HealthStateDead && !acc.Schedulable && acc.PrevCBByPlugin
		if liveCB {
			uniqueLiveCB[acc.Item.AccountID] = struct{}{}
		}

		effectiveHealth := rawHealth
		if liveCB {
			effectiveHealth = HealthStateQuarantined
		}
		if effectiveHealth == "" {
			effectiveHealth = HealthStateHealthy
		}

		class := ClassifyGroupMemberCapacity(GroupMemberCapacityInput{
			Status: stNorm, RawHealthState: rawHealth, Schedulable: acc.Schedulable, PrevCBByPlugin: liveCB,
			IsTempUnschedNow: acc.IsTempUnschedNow, IsRateLimitedNow: acc.IsRateLimitedNow,
			IsOverloadedNow: acc.IsOverloadedNow, ManualDrained: acc.ManualDrained,
		})
		usable, sched, pluginDis := class.UsableNonDead, class.TrulyAvailableSched, class.PluginDisabled
		isAvail := sched
		for _, b := range targets {
			b.totalAccounts++
			b.scoreSum += acc.Item.DynamicScore
			if acc.Item.Pinned {
				b.pinnedAccounts++
			}
			if acc.IsTempUnschedNow {
				b.tempUnschedAccounts++
			}
			for _, code := range acc.Item.Reasons {
				switch code {
				case "group_account_floor_protected":
					b.accBlocked = true
				case "group_concurrency_floor_protected", "group_concurrency_ratio_protected":
					b.concBlocked = true
				}
			}
			if acc.ConcurrencyKnown && acc.Concurrency > 0 {
				b.concKnownCount++
				b.totalConc += acc.Concurrency
				if isAvail {
					b.availConc += acc.Concurrency
				}
			}

			switch effectiveHealth {
			case HealthStateDead:
				b.deadAccounts++
			case HealthStateQuarantined:
				b.quarantinedAccounts++
			case HealthStateDegraded:
				b.degradedAccounts++
			case HealthStateIdle:
				if isV2 {
					b.idleAccounts++
				} else {
					b.healthyAccounts++
				}
			default:
				b.healthyAccounts++
			}

			if isAvail {
				b.availableAccounts++
				if b.bestPriority == nil || acc.Item.CurrentPriority < *b.bestPriority {
					p := acc.Item.CurrentPriority
					b.bestPriority = &p
				}
			}

			if isV2 {
				if tier := strings.TrimSpace(acc.Item.AssignedTier); tier != "" {
					b.tierDist[tier]++
				}
				if usable {
					b.usableNonDead++
				}
				if sched {
					b.schedNonDead++
				}
				if pluginDis {
					b.pluginDisabledCnt++
				}
				if liveCB {
					b.cbActiveCount++
					if acc.LiveCBResumeAt != nil && acc.LiveCBResumeAt.After(now) {
						t := acc.LiveCBResumeAt.UTC()
						if b.earliestCBResume == nil || t.Before(*b.earliestCBResume) {
							b.earliestCBResume = &t
						}
					}
				} else if acc.IsCBPlanned {
					b.cbPlannedCount++
				} else if acc.IsCBConfirming {
					b.cbConfirmingCount++
				}
				if acc.CanaryActive {
					b.canaryActiveCount++
				}
			}

			b.members = append(b.members, memberEntry{
				accID:       acc.Item.AccountID,
				priority:    acc.Item.CurrentPriority,
				score:       acc.Item.DynamicScore,
				unavailable: !isAvail,
			})
		}
	}

	items := make([]GroupSLATopologyItem, 0, len(buckets))
	for _, b := range buckets {
		availRatio := 0.0
		avgScore := 0.0
		if b.totalAccounts > 0 {
			availRatio = round2(float64(b.availableAccounts) * 100.0 / float64(b.totalAccounts))
			avgScore = round2(b.scoreSum / float64(b.totalAccounts))
		}

		sort.SliceStable(b.members, func(i, j int) bool {
			if b.members[i].priority != b.members[j].priority {
				return b.members[i].priority < b.members[j].priority
			}
			if b.members[i].score != b.members[j].score {
				return b.members[i].score > b.members[j].score
			}
			return b.members[i].accID < b.members[j].accID
		})
		accIDs := make([]int64, 0, len(b.members))
		var unavailIDs []int64
		for _, m := range b.members {
			accIDs = append(accIDs, m.accID)
			if m.unavailable {
				unavailIDs = append(unavailIDs, m.accID)
			}
		}

		item := GroupSLATopologyItem{
			GroupKey:              b.key,
			GroupID:               copyInt64Ptr(b.groupID),
			DisplayName:           b.displayName,
			Platform:              b.platform,
			IsPlatformFallback:    b.isPlatformFallback,
			RateMultiplier:        copyFloat64Ptr(b.rateMultiplier),
			TotalAccounts:         b.totalAccounts,
			DisabledAccounts:      b.disabledAccounts,
			AvailableAccounts:     b.availableAccounts,
			AvailableRatioPct:     availRatio,
			HealthyAccounts:       b.healthyAccounts,
			DegradedAccounts:      b.degradedAccounts,
			QuarantinedAccounts:   b.quarantinedAccounts,
			DeadAccounts:          b.deadAccounts,
			TempUnschedAccounts:   b.tempUnschedAccounts,
			PinnedAccounts:        b.pinnedAccounts,
			ConcurrencyKnownCount: b.concKnownCount,
			AvgDynamicScore:       avgScore,
			BestPriority:          copyIntPtr(b.bestPriority),
			AccountIDs:            accIDs,
			UnavailableIDs:        unavailIDs,
		}
		p := ResolveEffectiveGroupPolicy(b.key, scCfg)
		item.PolicyCustomized = p.Customized
		item.SLATier = p.SLATier
		item.PolicyNote = p.Note
		item.EffectivePolicy = p
		item.ConcurrencyCoverage = ComputeConcurrencyCoverage(b.totalAccounts, b.concKnownCount, b.totalConc)
		if b.totalConc > 0 {
			ratio := round2(float64(b.availConc) * 100 / float64(b.totalConc))
			item.AvailableConcurrencyRatioPct = &ratio
			tc := b.totalConc
			ac := b.availConc
			item.TotalConcurrency = &tc
			item.AvailableConcurrency = &ac
		}

		var cbCap GroupCBCapacity
		if isV2 {
			cbCap = ComputeGroupCBCapacity(b.usableNonDead, b.schedNonDead, b.pluginDisabledCnt, p.TTFTCircuitBreakMaxGroupDisablePct)
			guard := CanCircuitBreakDisableInGroupV2(GroupCapacityState{UsableNonDead: b.usableNonDead, RemainingAvailAccs: b.schedNonDead, PluginDisabledCount: b.pluginDisabledCnt}, p, false, 0, false)
			cbCap.MaxDisablePct = p.TTFTCircuitBreakMaxGroupDisablePct
			cbCap.CBMaxAllowed = guard.CBMaxAllowed
			cbCap.CBRemainingSlots = max(0, min(guard.CBMaxAllowed-b.pluginDisabledCnt, b.schedNonDead-guard.EffectiveAccountFloor))
			cbCap.CBCapReached = b.usableNonDead > 0 && cbCap.CBRemainingSlots == 0
			item.AccountFloorProtected = boolPtr(b.accBlocked)
			item.ConcurrencyFloorProtected = boolPtr(b.concBlocked)
			idle := b.idleAccounts
			cbEn := p.TTFTCircuitBreakEnabled
			cbDis := p.TTFTCircuitBreakDisableSchedulable
			pct := cbCap.MaxDisablePct
			usable := cbCap.UsableNonDead
			sched := cbCap.SchedulableNonDead
			maxAllowed := cbCap.CBMaxAllowed
			cbAct := b.cbActiveCount
			cbPlan := b.cbPlannedCount
			cbConf := b.cbConfirmingCount
			cbRem := cbCap.CBRemainingSlots
			floor := cbCap.BlackoutFloor
			bProt := cbCap.BlackoutProtected
			capHit := cbCap.CBCapReached
			canAct := b.canaryActiveCount
			canMax := p.MaxCanariesPerGroup

			item.IdleAccounts = &idle
			item.TierDistribution = b.tierDist
			item.CBEnabled = &cbEn
			item.CBDisableSchedulable = &cbDis
			item.CBMaxDisablePct = &pct
			item.UsableNonDead = &usable
			item.SchedulableNonDead = &sched
			item.CBMaxAllowed = &maxAllowed
			item.CBActiveCount = &cbAct
			item.CBPlannedCount = &cbPlan
			item.CBConfirmingCount = &cbConf
			item.CBRemainingSlots = &cbRem
			item.BlackoutFloor = &floor
			item.BlackoutProtected = &bProt
			item.CBCapReached = &capHit
			item.CanaryActiveCount = &canAct
			item.CanaryMaxSlots = &canMax
			if b.earliestCBResume != nil {
				ts := b.earliestCBResume.UTC().Format(time.RFC3339)
				sec := int64(math.Ceil(b.earliestCBResume.Sub(now).Seconds()))
				if sec < 1 {
					sec = 1
				}
				item.NextCBResumeAt = &ts
				item.NextCBResumeSec = &sec
			}
		}

		item.RiskLevel, item.RiskReasons = evaluateGroupRiskState(item, isV2, cbCap)
		items = append(items, item)
	}

	sortGroupSLATopologyItems(items)
	summary := computeGroupTopologySummary(items, len(uniqueLiveCB), isV2)
	return items, summary
}

// evaluateGroupRiskState applies the deterministic risk state machine:
// critical > spof > warning > healthy, collecting all matching RiskReasons in deterministic order.
func evaluateGroupRiskState(item GroupSLATopologyItem, isV2 bool, cbCap GroupCBCapacity) (string, []string) {
	reasons := make([]string, 0, 4)
	level := GroupRiskHealthy
	elevate := func(candidate string) {
		if groupRiskRank(candidate) > groupRiskRank(level) {
			level = candidate
		}
	}

	if item.TotalAccounts == 0 {
		reasons = append(reasons, "no_active_accounts")
		return GroupRiskCritical, reasons
	}

	p := item.EffectivePolicy
	if item.TotalConcurrency != nil && *item.TotalConcurrency > 0 && item.AvailableConcurrency != nil {
		n := *item.AvailableConcurrency
		r := 100 * float64(n) / float64(*item.TotalConcurrency)
		if n == 0 {
			elevate(GroupRiskCritical)
			reasons = append(reasons, "zero_available_concurrency")
		}
		if n < p.MinAvailableConcurrencyFloor {
			if p.HasCustomConcurrencyAbsFloor {
				elevate(GroupRiskCritical)
			} else {
				elevate(GroupRiskWarning)
			}
			reasons = append(reasons, "concurrency_floor_breached")
		}
		if r+1e-9 < p.MinAvailableConcurrencyRatioPct {
			if p.HasCustomConcurrencyRatioFloor {
				elevate(GroupRiskCritical)
				reasons = append(reasons, "concurrency_ratio_critical")
			} else {
				elevate(GroupRiskWarning)
				reasons = append(reasons, "concurrency_ratio_below_default_floor")
			}
		}
		if n < inherited(p.AlertMinAvailableConcurrency, 0) {
			elevate(GroupRiskWarning)
			reasons = append(reasons, "concurrency_alert_threshold_breached")
		}
		if (p.AlertMinAvailableConcurrencyRatioPct != nil || p.MinAvailableConcurrencyRatioPct > 0) && r+1e-9 < inherited(p.AlertMinAvailableConcurrencyRatioPct, 25) {
			elevate(GroupRiskWarning)
			reasons = append(reasons, "concurrency_ratio_warning")
		}
	}
	if inherited(item.ConcurrencyFloorProtected, false) || inherited(item.AccountFloorProtected, false) {
		elevate(GroupRiskWarning)
		reasons = append(reasons, "concurrency_floor_protected")
	}
	if p.MinAvailableAccountsFloor >= 2 && item.AvailableAccounts <= p.MinAvailableAccountsFloor {
		elevate(GroupRiskSPOF)
		reasons = append(reasons, "account_floor_reached")
	}
	// 1. Critical conditions
	if item.AvailableAccounts == 0 {
		reasons = append(reasons, "zero_available_accounts")
		elevate(GroupRiskCritical)
	} else if item.TotalAccounts >= 2 && item.AvailableRatioPct < inherited(p.AlertMinAvailableRatioPct, 50) {
		reasons = append(reasons, "available_ratio_below_50pct")
		elevate(GroupRiskCritical)
	}

	// 2. SPOF conditions
	if item.AvailableAccounts == 1 {
		reasons = append(reasons, "single_point_of_failure")
		if item.TotalAccounts == 1 {
			reasons = append(reasons, "single_account_group")
		}
		elevate(GroupRiskSPOF)
	}

	// 3. Engine v2 blackout floor & CB headroom / activity conditions
	if isV2 {
		if cbCap.UsableNonDead > 0 && cbCap.BlackoutProtected {
			reasons = append(reasons, "blackout_floor_reached")
		}
		if cbCap.CBCapReached {
			reasons = append(reasons, "cb_headroom_exhausted")
			elevate(GroupRiskWarning)
		}
		if (item.CBActiveCount != nil && *item.CBActiveCount > 0) ||
			(item.CBPlannedCount != nil && *item.CBPlannedCount > 0) ||
			(item.CBConfirmingCount != nil && *item.CBConfirmingCount > 0) {
			reasons = append(reasons, "circuit_break_active_or_confirming")
			elevate(GroupRiskWarning)
		}
	}

	// 4. General warning conditions
	if item.DeadAccounts > 0 || item.QuarantinedAccounts > 0 || item.TempUnschedAccounts > 0 {
		reasons = append(reasons, "unavailable_accounts_present")
		elevate(GroupRiskWarning)
	}
	if item.DegradedAccounts > 0 {
		reasons = append(reasons, "degraded_accounts_present")
		elevate(GroupRiskWarning)
	}
	if item.AvailableAccounts > 0 && item.AvailableRatioPct < 75.0 && !(item.TotalAccounts >= 2 && item.AvailableRatioPct < 50.0) {
		reasons = append(reasons, "available_ratio_below_75pct")
		elevate(GroupRiskWarning)
	}

	return level, reasons
}

func groupRiskRank(level string) int {
	switch level {
	case GroupRiskCritical:
		return 3
	case GroupRiskSPOF:
		return 2
	case GroupRiskWarning:
		return 1
	default:
		return 0
	}
}

func sortGroupSLATopologyItems(items []GroupSLATopologyItem) {
	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := groupRiskRank(items[i].RiskLevel), groupRiskRank(items[j].RiskLevel)
		if ri != rj {
			return ri > rj
		}
		if items[i].IsPlatformFallback != items[j].IsPlatformFallback {
			return !items[i].IsPlatformFallback
		}
		if items[i].AvailableRatioPct != items[j].AvailableRatioPct {
			return items[i].AvailableRatioPct < items[j].AvailableRatioPct
		}
		return items[i].GroupKey < items[j].GroupKey
	})
}

func computeGroupTopologySummary(items []GroupSLATopologyItem, uniqueLiveCB int, isV2 bool) GroupTopologySummary {
	sum := GroupTopologySummary{
		TotalGroups: len(items),
	}
	if isV2 {
		sum.TotalCBActive = uniqueLiveCB
	}
	for _, g := range items {
		switch g.RiskLevel {
		case GroupRiskCritical:
			sum.CriticalGroups++
		case GroupRiskSPOF:
			sum.SPOFGroups++
		case GroupRiskWarning:
			sum.WarningGroups++
		default:
			sum.HealthyGroups++
		}
		if g.IsPlatformFallback {
			sum.PlatformFallbackGroups++
		}
		if isV2 {
			if g.CBCapReached != nil && *g.CBCapReached {
				sum.GroupsAtCBCap++
			}
			if g.BlackoutProtected != nil && *g.BlackoutProtected && g.UsableNonDead != nil && *g.UsableNonDead > 0 {
				sum.GroupsBlackoutGuard++
			}
		}
	}
	return sum
}

func cloneGroupSLATopologyItem(g GroupSLATopologyItem) GroupSLATopologyItem {
	cp := g
	cp.GroupID = copyInt64Ptr(g.GroupID)
	cp.RateMultiplier = copyFloat64Ptr(g.RateMultiplier)
	if g.RiskReasons != nil {
		cp.RiskReasons = append([]string(nil), g.RiskReasons...)
	} else {
		cp.RiskReasons = []string{}
	}
	cp.IdleAccounts = copyIntPtr(g.IdleAccounts)
	cp.AvailableConcurrencyRatioPct = copyFloat64Ptr(g.AvailableConcurrencyRatioPct)
	cp.ConcurrencyFloorProtected = copyBoolPtr(g.ConcurrencyFloorProtected)
	cp.AccountFloorProtected = copyBoolPtr(g.AccountFloorProtected)
	cp.EffectivePolicy.AlertMinAvailableAccounts = copyIntPtr(g.EffectivePolicy.AlertMinAvailableAccounts)
	cp.EffectivePolicy.AlertMinAvailableRatioPct = copyFloat64Ptr(g.EffectivePolicy.AlertMinAvailableRatioPct)
	cp.EffectivePolicy.AlertMinAvailableConcurrency = copyIntPtr(g.EffectivePolicy.AlertMinAvailableConcurrency)
	cp.EffectivePolicy.AlertMinAvailableConcurrencyRatioPct = copyFloat64Ptr(g.EffectivePolicy.AlertMinAvailableConcurrencyRatioPct)
	cp.TotalConcurrency = copyIntPtr(g.TotalConcurrency)
	cp.AvailableConcurrency = copyIntPtr(g.AvailableConcurrency)
	cp.BestPriority = copyIntPtr(g.BestPriority)
	if g.TierDistribution != nil {
		td := make(map[string]int, len(g.TierDistribution))
		for k, v := range g.TierDistribution {
			td[k] = v
		}
		cp.TierDistribution = td
	}
	cp.CBEnabled = copyBoolPtr(g.CBEnabled)
	cp.CBDisableSchedulable = copyBoolPtr(g.CBDisableSchedulable)
	cp.CBMaxDisablePct = copyIntPtr(g.CBMaxDisablePct)
	cp.UsableNonDead = copyIntPtr(g.UsableNonDead)
	cp.SchedulableNonDead = copyIntPtr(g.SchedulableNonDead)
	cp.CBMaxAllowed = copyIntPtr(g.CBMaxAllowed)
	cp.CBActiveCount = copyIntPtr(g.CBActiveCount)
	cp.CBPlannedCount = copyIntPtr(g.CBPlannedCount)
	cp.CBConfirmingCount = copyIntPtr(g.CBConfirmingCount)
	cp.CBRemainingSlots = copyIntPtr(g.CBRemainingSlots)
	cp.BlackoutFloor = copyIntPtr(g.BlackoutFloor)
	cp.BlackoutProtected = copyBoolPtr(g.BlackoutProtected)
	cp.CBCapReached = copyBoolPtr(g.CBCapReached)
	cp.CanaryActiveCount = copyIntPtr(g.CanaryActiveCount)
	cp.CanaryMaxSlots = copyIntPtr(g.CanaryMaxSlots)
	if g.NextCBResumeAt != nil {
		s := *g.NextCBResumeAt
		cp.NextCBResumeAt = &s
	}
	cp.NextCBResumeSec = copyInt64Ptr(g.NextCBResumeSec)
	if g.AccountIDs != nil {
		cp.AccountIDs = append([]int64(nil), g.AccountIDs...)
	} else {
		cp.AccountIDs = []int64{}
	}
	if g.UnavailableIDs != nil {
		cp.UnavailableIDs = append([]int64(nil), g.UnavailableIDs...)
	}
	return cp
}

func copyStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	s := *p
	return &s
}

func cloneScoreBreakdown(b ScoreBreakdown) ScoreBreakdown {
	cp := b
	cp.CacheHitRatePct = copyFloat64Ptr(b.CacheHitRatePct)
	cp.TPSValue = copyFloat64Ptr(b.TPSValue)
	cp.TPSP50 = copyFloat64Ptr(b.TPSP50)
	cp.TPSAvg = copyFloat64Ptr(b.TPSAvg)
	cp.TTFTPenaltyAvgMs = copyIntPtr(b.TTFTPenaltyAvgMs)
	if b.ActiveDimensions != nil {
		cp.ActiveDimensions = append([]string(nil), b.ActiveDimensions...)
	}
	if b.DisabledDimensions != nil {
		cp.DisabledDimensions = append([]string(nil), b.DisabledDimensions...)
	}
	cp.HardCap = copyFloat64Ptr(b.HardCap)
	cp.JitterRatio = copyFloat64Ptr(b.JitterRatio)
	cp.ModelTTFTRatio = copyFloat64Ptr(b.ModelTTFTRatio)
	cp.GroupProbeRatio = copyFloat64Ptr(b.GroupProbeRatio)
	return cp
}

func cloneCausalPoint(p CausalPoint) CausalPoint {
	p.GroupLeaderScore = copyFloat64Ptr(p.GroupLeaderScore)
	p.CacheHitRatePct = copyFloat64Ptr(p.CacheHitRatePct)
	p.TTFTP95Ms = copyIntPtr(p.TTFTP95Ms)
	p.ErrorRatePct = copyFloat64Ptr(p.ErrorRatePct)
	return p
}

func cloneTearingEvidence(items []ModelTearingEvidenceItem) []ModelTearingEvidenceItem {
	out := slices.Clone(items)
	for i := range out {
		m := &out[i]
		m.TTFTP95Ms = copyIntPtr(m.TTFTP95Ms)
		m.ErrorRatePct = copyFloat64Ptr(m.ErrorRatePct)
		m.Flags = slices.Clone(m.Flags)
	}
	return out
}

func cloneAccountOverviewItem(a AccountScoringOverviewItem) AccountScoringOverviewItem {
	cp := a
	cp.GuardTags = slices.Clone(a.GuardTags)
	cp.ModelTearingEvidence = cloneTearingEvidence(a.ModelTearingEvidence)
	if a.ProvenGoodMemory != nil {
		m := *a.ProvenGoodMemory
		m.LastProvenGoodAt = copyStringPtr(m.LastProvenGoodAt)
		cp.ProvenGoodMemory = &m
	}
	if a.Causal != nil {
		c := *a.Causal
		if c.Before != nil {
			p := cloneCausalPoint(*c.Before)
			c.Before = &p
		}
		c.After = cloneCausalPoint(c.After)
		c.GuardTags = slices.Clone(c.GuardTags)
		c.Reasons = slices.Clone(c.Reasons)
		c.ModelTearingEvidence = cloneTearingEvidence(c.ModelTearingEvidence)
		c.Contributions = slices.Clone(c.Contributions)
		for i := range c.Contributions {
			c.Contributions[i].DeltaVsPrev = copyFloat64Ptr(c.Contributions[i].DeltaVsPrev)
		}
		cp.Causal = &c
	}
	cp.AuthLockUntil = copyStringPtr(a.AuthLockUntil)
	cp.LastAuthErrorAt = copyStringPtr(a.LastAuthErrorAt)
	cp.AuthResetAt = copyStringPtr(a.AuthResetAt)
	cp.TTFTCBResetAt = copyStringPtr(a.TTFTCBResetAt)
	cp.ManualDrainedAt = copyStringPtr(a.ManualDrainedAt)
	cp.PreDrainPriority = copyIntPtr(a.PreDrainPriority)
	cp.LastInterventionAt = copyStringPtr(a.LastInterventionAt)
	if a.GroupIDs != nil {
		cp.GroupIDs = append([]int64(nil), a.GroupIDs...)
	} else {
		cp.GroupIDs = []int64{}
	}
	if a.GroupKeys != nil {
		cp.GroupKeys = append([]string(nil), a.GroupKeys...)
	} else {
		cp.GroupKeys = []string{}
	}
	if a.GroupNames != nil {
		cp.GroupNames = append([]string(nil), a.GroupNames...)
	} else {
		cp.GroupNames = []string{}
	}
	cp.EffectiveTTFTCircuitBreakAvgMs = copyIntPtr(a.EffectiveTTFTCircuitBreakAvgMs)
	cp.Concurrency = copyIntPtr(a.Concurrency)
	cp.ScoreBreakdown = cloneScoreBreakdown(a.ScoreBreakdown)
	cp.LatencyMsLatest = copyInt64Ptr(a.LatencyMsLatest)
	cp.LatencyMsAvg = copyInt64Ptr(a.LatencyMsAvg)
	cp.LatencyMsP50 = copyInt64Ptr(a.LatencyMsP50)
	cp.LatencyMsP95 = copyInt64Ptr(a.LatencyMsP95)
	cp.LatencyMsAgeSec = copyInt64Ptr(a.LatencyMsAgeSec)
	cp.ScheduledTestPassRatePct = copyFloat64Ptr(a.ScheduledTestPassRatePct)
	cp.CacheHitRatePct = copyFloat64Ptr(a.CacheHitRatePct)
	cp.ScoringCacheHitRatePct = copyFloat64Ptr(a.ScoringCacheHitRatePct)
	cp.TPSAvg = copyFloat64Ptr(a.TPSAvg)
	cp.TPSP50 = copyFloat64Ptr(a.TPSP50)
	cp.TPSEffective = copyFloat64Ptr(a.TPSEffective)
	cp.DemotedSince = copyStringPtr(a.DemotedSince)
	cp.LastAppliedAt = copyStringPtr(a.LastAppliedAt)
	cp.LastAppliedPriority = copyIntPtr(a.LastAppliedPriority)
	cp.GroupLeaderScore = copyFloat64Ptr(a.GroupLeaderScore)
	cp.ModelTTFTRatio = copyFloat64Ptr(a.ModelTTFTRatio)
	cp.CircuitBreakResumeAt = copyStringPtr(a.CircuitBreakResumeAt)
	cp.TargetSchedulable = copyBoolPtr(a.TargetSchedulable)
	cp.ShortTTFTAvgMs = copyIntPtr(a.ShortTTFTAvgMs)
	if a.Reasons != nil {
		cp.Reasons = append([]string(nil), a.Reasons...)
	}
	return cp
}

func filterAndCloneGroupTopology(
	fullGroups []GroupSLATopologyItem,
	fullAccounts []AccountScoringOverviewItem,
	filteredAccounts []AccountScoringOverviewItem,
	filter OverviewFilter,
	isV2 bool,
) ([]GroupSLATopologyItem, GroupTopologySummary) {
	platform := strings.ToLower(strings.TrimSpace(filter.Platform))
	status := strings.ToLower(strings.TrimSpace(filter.Status))

	visibleKeys := make(map[string]bool)
	if platform != "" || status != "" {
		for _, acc := range filteredAccounts {
			for _, gk := range acc.GroupKeys {
				visibleKeys[gk] = true
			}
		}
	}

	out := make([]GroupSLATopologyItem, 0, len(fullGroups))
	keptKeySet := make(map[string]bool, len(fullGroups))
	for _, g := range fullGroups {
		if platform == "" && status == "" {
			if g.TotalAccounts == 0 && !filter.IncludeDisabled {
				continue
			}
			out = append(out, cloneGroupSLATopologyItem(g))
			keptKeySet[g.GroupKey] = true
			continue
		}
		if g.TotalAccounts == 0 && !filter.IncludeDisabled && status == "" {
			continue
		}
		matched := visibleKeys[g.GroupKey]
		if !matched && platform != "" && status == "" && strings.EqualFold(g.Platform, platform) {
			matched = true
		}
		if matched {
			out = append(out, cloneGroupSLATopologyItem(g))
			keptKeySet[g.GroupKey] = true
		}
	}

	// Recompute unique live CB accounts across kept groups.
	uniqueLiveCB := 0
	if isV2 && len(keptKeySet) > 0 {
		seen := make(map[int64]struct{})
		for _, acc := range fullAccounts {
			stNorm := strings.ToLower(strings.TrimSpace(acc.Status))
			if (stNorm == "" || stNorm == "active") && !acc.Schedulable && acc.CircuitBrokenByPlugin {
				for _, gk := range acc.GroupKeys {
					if keptKeySet[gk] {
						seen[acc.AccountID] = struct{}{}
						break
					}
				}
			}
		}
		uniqueLiveCB = len(seen)
	}

	return out, computeGroupTopologySummary(out, uniqueLiveCB, isV2)
}
