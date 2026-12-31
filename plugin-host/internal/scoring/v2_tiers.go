package scoring

import (
	"math"
	"sort"
	"strings"

	"sub2api-plugin-host/internal/telemetry"
)

// V2TierCandidate holds one account's Stage 2 & Stage 3 results for pool-wide group tiering.
type V2TierCandidate struct {
	Tearing       tearingAssessment
	Account       telemetry.AccountRuntimeRow
	GroupIDs      []int64
	Eval          V2EvalOutput
	PrevTier      string
	IsPinned      bool
	CircuitBroken bool
}

// V2TierAssignment holds the resolved discrete tier slot and group-pool diagnostics for one account.
type V2TierAssignment struct {
	GroupHighestActivePri int
	AccountID             int64
	Tier                  string
	TargetPriority        int
	GroupLeaderScore      *float64
	GroupBestHealthyPri   int      // lowest live priority among healthy peers in the same group(s), 0 if none
	GroupRank             int      // 1-based rank within the winning routing group's active proven pool (0 if outside pool)
	GroupPoolSize         int      // total active proven non-DEAD/non-QUARANTINED peers in that group
	GroupPercentile       float64  // top-down rank percentile in (0..100] (100 = top of pool), 0 if outside pool
	TierReasons           []string // explainable tiering reasons (e.g. t1_shortboard_cache_rate, v2_pool_tail_t5)
	ColdStartEqualize     bool     // true when IDLE+unprobed account sits in a fully cold unprobed group and should equalize to T3 Standby
}

// v2GroupDimMedians stores empirical per-dimension medians across a routing group's active pool.
// Each dimension median is populated only when >= 2 peers have that dimension enabled and available.
type v2GroupDimMedians struct {
	HasRel       bool
	Rel          float64
	HasTTFT      bool
	TTFT         float64
	HasLatency   bool
	Latency      float64
	HasStability bool
	Stability    float64
	HasCache     bool
	Cache        float64
}

type v2GroupPoolInfo struct {
	TearingFallbackID int64
	Members           []V2TierCandidate // sorted DynamicScore DESC, AccountID ASC
	RankByID          map[int64]int     // 1-based rank
	DimMedians        v2GroupDimMedians
	HasOnlineProven   bool
	GroupP50          float64
	LeaderScore       float64
	FallbackID        int64
	T1Cut             float64
	HasT1             bool
	T2Cut             float64
	Shortboard        map[int64][]string // explicit shortboard/speed/unverified reasons blocking T1
}

// AssignV2GroupTiers allocates each account to one of the 6 discrete operational priority slots
// (T1 Primary .. T6 Dead) using per-routing-group empirical pool quantiles, a multi-dimension
// T1 short-board gate, and tier hysteresis margins.
//
// Key properties:
//   - T1–T5 cutoffs adapt to each routing group's actual active pool distribution rather than
//     hard-coded universal score thresholds.
//   - Multi-dimension T1 short-board gate prevents channels with fast latency_ms alone from
//     monopolizing T1 when other enabled & available dimensions lag sharply behind group peers
//     (while keeping 0-traffic fast-probed channels T1-eligible since absent online dims are skipped).
//   - Physical safety states (DEAD -> T6, QUARANTINED -> T5, OperationalDegraded -> <= T4, IDLE -> T3)
//     always enforce global hard guardrails regardless of group rank.
//   - Multi-group accounts receive their best (lowest priority int) tier across groups.
func AssignV2GroupTiers(candidates []V2TierCandidate, cfg telemetry.ScoringConfig) map[int64]V2TierAssignment {
	v2 := cfg.EffectiveV2()
	groupCfg := func(k string) telemetry.ScoringV2Cfg {
		p := ResolveEffectiveGroupPolicy(k, cfg)
		v := v2
		v.HeadMinScore = p.HeadMinScore
		v.HeadGapPoints = p.HeadGapPoints
		return v
	}
	tiers := v2.Tiers
	hMargin := v2.TierHysteresisMargin
	if hMargin < 0 {
		hMargin = 0
	}

	// Build group membership keys ("group:<id>" or "platform:<name>" for ungrouped accounts).
	groupKeysFor := func(c V2TierCandidate) []string {
		return resolveAccountGroupKeys(c.GroupIDs, c.Account.Platform)
	}

	dims := cfg.EffectiveDimensions()
	allowDurFb := cfg.EffectiveAllowDurationFallback()
	pureProbeMode := dims.Latency && !dims.Reliability && !dims.TTFT && !dims.Stability && !dims.CacheRate && !allowDurFb
	coldStartAllowed := !pureProbeMode && v2.EffectiveColdStartExploreEnabled()

	// Pass 1: Build per-group active proven pools (excluding DEAD/QUARANTINED/IDLE),
	// live best healthy priority per group, and per-group cold-start coverage flags.
	rawPools := make(map[string][]V2TierCandidate)
	groupActiveP := map[string]int{}
	groupBestHealthyP := make(map[string]int)
	groupHasProvenHealthy := make(map[string]bool)
	groupHasProbeEvidence := make(map[string]bool)

	for _, c := range candidates {
		statusNorm := strings.ToLower(strings.TrimSpace(c.Account.Status))
		if !c.Account.Schedulable || (statusNorm != "" && statusNorm != "active") {
			continue
		}
		keys := groupKeysFor(c)

		// Exclude DEAD/QUARANTINED failed-probe channels from blocking cold-start equalization
		// for healthy unprobed peers in the same group.
		if c.Eval.Eval.Breakdown.ProbeAvailable &&
			c.Eval.Health.State != HealthStateDead &&
			c.Eval.Health.State != HealthStateQuarantined {
			for _, k := range keys {
				groupHasProbeEvidence[k] = true
			}
		}

		inActivePool := (c.Eval.Health.State == HealthStateHealthy && c.Eval.Health.IsProven) ||
			(c.Eval.Health.State == HealthStateDegraded && (c.Eval.Health.IsProven || c.Eval.Eval.HasActiveEvidence))
		if inActivePool {
			for _, k := range keys {
				rawPools[k] = append(rawPools[k], c)
				if p := c.Account.Priority; c.Eval.Health.IsProven && p > 0 && (groupActiveP[k] == 0 || p < groupActiveP[k]) {
					groupActiveP[k] = p
				}
			}
		}

		if c.Eval.Health.State != HealthStateHealthy || !c.Eval.Health.IsProven {
			continue
		}
		for _, k := range keys {
			groupHasProvenHealthy[k] = true
		}
		// Track lowest live priority among healthy peers in each group.
		if c.Account.Priority > 0 {
			for _, k := range keys {
				if cur, exists := groupBestHealthyP[k]; !exists || c.Account.Priority < cur {
					groupBestHealthyP[k] = c.Account.Priority
				}
			}
		}
	}

	// Compute per-group empirical medians, short-board eligibility, and quantile tier cutoffs.
	groupPools := make(map[string]*v2GroupPoolInfo, len(rawPools))
	for k, members := range rawPools {
		groupPools[k] = v2BuildGroupPoolInfo(members, groupCfg(k), pureProbeMode, cfg.EffectiveAntiNoiseV2().OnlineProvenMinSamples)
	}

	// Pass 2: Assign discrete tier slot per account.
	out := make(map[int64]V2TierAssignment, len(candidates))
	for _, c := range candidates {
		keys := groupKeysFor(c)
		bestPeerP, activeP := 0, 0
		var maxLeader float64
		for _, k := range keys {
			if p := groupActiveP[k]; p > 0 && (activeP == 0 || p < activeP) {
				activeP = p
			}
			if bp := groupBestHealthyP[k]; bp > 0 && (bestPeerP == 0 || bp < bestPeerP) {
				bestPeerP = bp
			}
			if gp := groupPools[k]; gp != nil && gp.LeaderScore > maxLeader {
				maxLeader = gp.LeaderScore
			}
		}
		if activeP == 0 {
			activeP = bestPeerP
		}
		var maxLeaderPtr *float64
		if maxLeader > 0 {
			v := round2(maxLeader)
			maxLeaderPtr = &v
		}

		// Global hard safety states always take precedence over group ranking.
		switch c.Eval.Health.State {
		case HealthStateDead:
			out[c.Account.ID] = V2TierAssignment{
				AccountID:           c.Account.ID,
				Tier:                TierDead,
				TargetPriority:      tiers.Dead,
				GroupLeaderScore:    maxLeaderPtr,
				GroupBestHealthyPri: bestPeerP, GroupHighestActivePri: activeP,
			}
			continue
		case HealthStateQuarantined:
			out[c.Account.ID] = V2TierAssignment{
				AccountID:           c.Account.ID,
				Tier:                TierQuarantine,
				TargetPriority:      tiers.Quarantine,
				GroupLeaderScore:    maxLeaderPtr,
				GroupBestHealthyPri: bestPeerP, GroupHighestActivePri: activeP,
			}
			continue
		case HealthStateIdle:
			statusNorm := strings.ToLower(strings.TrimSpace(c.Account.Status))
			coldEq := coldStartAllowed &&
				c.Account.Schedulable &&
				(statusNorm == "" || statusNorm == "active") &&
				!c.Eval.Eval.Breakdown.ProbeAvailable &&
				len(keys) > 0
			if coldEq {
				for _, k := range keys {
					if groupHasProvenHealthy[k] || groupHasProbeEvidence[k] {
						coldEq = false
						break
					}
				}
			}
			out[c.Account.ID] = V2TierAssignment{
				AccountID:           c.Account.ID,
				Tier:                TierStandby,
				TargetPriority:      tiers.Standby,
				GroupLeaderScore:    maxLeaderPtr,
				GroupBestHealthyPri: bestPeerP, GroupHighestActivePri: activeP,
				ColdStartEqualize: coldEq,
			}
			continue
		}

		// HEALTHY or DEGRADED: evaluate across every routing group and select best (lowest priority) tier.
		prevTier := c.PrevTier
		if prevTier == "" {
			prevTier = v2InferTierFromPriority(c.Account.Priority, tiers)
		}

		bestSet := false
		bestTier := TierStandby
		bestPrio := tiers.Standby
		bestRank := 0
		bestPoolSize := 0
		bestLeader := 0.0
		var bestReasons []string

		if c.Eval.Health.State == HealthStateDegraded {
			bestTier = TierDegraded
			bestPrio = tiers.Degraded
		}

		for _, k := range keys {
			gp := groupPools[k]
			if gp == nil {
				continue
			}
			rank, inPool := gp.RankByID[c.Account.ID]
			if !inPool {
				continue
			}
			tierK, prioK, reasonsK := v2ResolvePoolTierInGroup(c, gp, rank, prevTier, groupCfg(k), hMargin)
			poolSizeK := len(gp.Members)

			better := !bestSet ||
				prioK < bestPrio ||
				(prioK == bestPrio && poolSizeK > bestPoolSize) ||
				(prioK == bestPrio && poolSizeK == bestPoolSize && rank < bestRank)
			if better {
				bestSet = true
				bestTier = tierK
				bestPrio = prioK
				bestRank = rank
				bestPoolSize = poolSizeK
				bestLeader = gp.LeaderScore
				bestReasons = reasonsK
			}
		}

		var leaderPtr *float64
		if bestSet && bestLeader > 0 {
			v := round2(bestLeader)
			leaderPtr = &v
		} else {
			leaderPtr = maxLeaderPtr
		}

		pct := 0.0
		if bestRank > 0 && bestPoolSize > 0 {
			pct = round2(100.0 * float64(bestPoolSize-bestRank+1) / float64(bestPoolSize))
		}

		out[c.Account.ID] = V2TierAssignment{
			AccountID:           c.Account.ID,
			Tier:                bestTier,
			TargetPriority:      bestPrio,
			GroupLeaderScore:    leaderPtr,
			GroupBestHealthyPri: bestPeerP, GroupHighestActivePri: activeP,
			GroupRank:       bestRank,
			GroupPoolSize:   bestPoolSize,
			GroupPercentile: pct,
			TierReasons:     bestReasons,
		}
	}

	return out
}

func v2CandidateHasOnlineEvidence(c V2TierCandidate) bool {
	if c.Eval.Health.OnlineProven {
		return true
	}
	b := c.Eval.Eval.Breakdown
	// Compatibility fallback for synthetic V2TierCandidate fixtures that populate online availability
	// directly without going through AssessV2Health (EffectiveSamples == 0).
	if b.EffectiveSamples == 0 && c.Eval.Health.IsProven && (b.ReliabilityAvailable || b.TTFTAvailable || b.CacheRateAvailable) {
		return true
	}
	return false
}

func v2BuildGroupPoolInfo(raw []V2TierCandidate, v2 telemetry.ScoringV2Cfg, pureProbeMode bool, groupMin ...int) *v2GroupPoolInfo {
	minOnline := 5
	if len(groupMin) > 0 {
		minOnline = groupMin[0]
	}
	members := make([]V2TierCandidate, len(raw))
	copy(members, raw)
	sort.SliceStable(members, func(i, j int) bool {
		si, sj := members[i].Eval.Eval.DynamicScore, members[j].Eval.Eval.DynamicScore
		if si != sj {
			return si > sj
		}
		return members[i].Account.ID < members[j].Account.ID
	})

	n := len(members)
	info := &v2GroupPoolInfo{
		Members:    members,
		RankByID:   make(map[int64]int, n),
		Shortboard: make(map[int64][]string),
	}
	if n == 0 {
		info.T2Cut = 60.0
		return info
	}

	scores := make([]float64, 0, n)
	var relVals, ttftVals, latVals, stabVals, cacheVals []float64
	for idx, m := range members {
		info.RankByID[m.Account.ID] = idx + 1
		scores = append(scores, m.Eval.Eval.DynamicScore)
		if m.Eval.Health.State == HealthStateHealthy && v2CandidateHasOnlineEvidence(m) && m.Eval.Eval.Breakdown.EffectiveSamples >= float64(minOnline) {
			info.HasOnlineProven = true
		}
		b := m.Eval.Eval.Breakdown
		if b.ReliabilityEnabled && b.ReliabilityAvailable {
			relVals = append(relVals, b.ReliabilityScore)
		}
		if b.TTFTEnabled && b.TTFTAvailable {
			ttftVals = append(ttftVals, b.TTFTScore)
		}
		if b.LatencyEnabled && (b.ProbeAvailable || b.DurationAvailable) {
			latVals = append(latVals, b.LatencyCombinedScore)
		}
		if b.StabilityEnabled && b.StabilityAvailable {
			stabVals = append(stabVals, b.StabilityScore)
		}
		if b.CacheRateEnabled && b.CacheRateAvailable {
			cacheVals = append(cacheVals, b.CacheRateScore)
		}
	}

	info.GroupP50 = v2MedianFloat64(scores)
	if len(relVals) >= 2 {
		info.DimMedians.HasRel = true
		info.DimMedians.Rel = v2MedianFloat64(relVals)
	}
	if len(ttftVals) >= 2 {
		info.DimMedians.HasTTFT = true
		info.DimMedians.TTFT = v2MedianFloat64(ttftVals)
	}
	if len(latVals) >= 2 {
		info.DimMedians.HasLatency = true
		info.DimMedians.Latency = v2MedianFloat64(latVals)
	}
	if len(stabVals) >= 2 {
		info.DimMedians.HasStability = true
		info.DimMedians.Stability = v2MedianFloat64(stabVals)
	}
	if len(cacheVals) >= 2 {
		info.DimMedians.HasCache = true
		info.DimMedians.Cache = v2MedianFloat64(cacheVals)
	}

	eligibleT1 := make([]V2TierCandidate, 0, n)
	for _, m := range members {
		mPrev := m.PrevTier
		if mPrev == "" {
			mPrev = v2InferTierFromPriority(m.Account.Priority, v2.Tiers)
		}
		blocked, reasons := v2CheckT1Shortboard(m, info.DimMedians, mPrev, v2, info.HasOnlineProven, pureProbeMode)
		if blocked {
			if len(reasons) > 0 {
				info.Shortboard[m.Account.ID] = reasons
			}
			continue
		}
		eligibleT1 = append(eligibleT1, m)
	}

	// Reuse the sorted pool and k2 accounting. Keep the original shortboard
	// intact so only the chosen account can bypass it. Below 40% the cache
	// loss response is active and even a strong EMA cannot justify fallback.
	if len(eligibleT1) == 0 {
		for _, m := range members {
			b := m.Eval.Eval.Breakdown
			reasons := info.Shortboard[m.Account.ID]
			if len(reasons) == 1 && reasons[0] == "t1_shortboard_cache_rate" &&
				m.Account.Schedulable && !m.IsPinned && !m.CircuitBroken && v2CandidateHasOnlineEvidence(m) &&
				m.Eval.Eval.DynamicScore >= v2.HeadMinScore && v2CacheOnlyHealthy(m.Eval) &&
				!m.Eval.RecentCacheLoss && !m.Eval.cacheFallbackUnsafe && b.CacheHitRatePct != nil && *b.CacheHitRatePct >= 40 {
				info.FallbackID = m.Account.ID
				eligibleT1 = append(eligibleT1, m)
				break
			}
		}
	}
	// Members already use score DESC and ID ASC. Retain that order for equal shares.
	if len(eligibleT1) == 0 {
		var best V2TierCandidate
		for _, m := range members {
			reasons := info.Shortboard[m.Account.ID]
			if len(reasons) != 1 || reasons[0] != "t1_shortboard_model_tearing" || m.IsPinned || m.CircuitBroken || !m.Account.Schedulable || m.Eval.Health.State != HealthStateHealthy || m.Eval.Health.OperationalDegraded || m.Eval.Eval.DynamicScore < v2.HeadMinScore || info.HasOnlineProven && !v2CandidateHasOnlineEvidence(m) {
				continue
			}
			if best.Account.ID == 0 || m.Tearing.Share < best.Tearing.Share {
				best = m
			}
		}
		if best.Account.ID != 0 {
			info.TearingFallbackID = best.Account.ID
			eligibleT1 = append(eligibleT1, best)
		}
	}
	t1BaseCount := 0
	if len(eligibleT1) > 0 {
		info.HasT1 = true
		info.LeaderScore = eligibleT1[0].Eval.Eval.DynamicScore
		k1 := int(math.Ceil(float64(n) * 0.25))
		if k1 < 1 {
			k1 = 1
		}
		if k1 > len(eligibleT1) {
			k1 = len(eligibleT1)
		}
		kthScore := eligibleT1[k1-1].Eval.Eval.DynamicScore
		t1Cut := math.Max(kthScore-1.0, info.LeaderScore-v2.HeadGapPoints)
		if t1Cut < v2.HeadMinScore {
			t1Cut = v2.HeadMinScore
		}
		info.T1Cut = t1Cut
		for _, m := range eligibleT1 {
			if m.Eval.Eval.DynamicScore >= t1Cut {
				t1BaseCount++
			}
		}
	}

	if n >= 2 {
		k2 := int(math.Ceil(float64(n) * 0.50))
		if minK2 := t1BaseCount + 1; minK2 > k2 {
			k2 = minK2
		}
		if k2 < 2 {
			k2 = 2
		}
		if k2 > n {
			k2 = n
		}
		info.T2Cut = math.Max(60.0, members[k2-1].Eval.Eval.DynamicScore)
	} else {
		info.T2Cut = 60.0
	}

	return info
}

// v2CheckT1Shortboard enforces strict four-pillar all-rounder eligibility for T1 Primary.
//   - Online verification gate: when the group already has online-proven healthy primaries
//     (and not in pureProbeMode), zero-traffic probe-only channels cap at T2 (`t1_unverified_online`)
//     until live traffic proves their TTFT, Reliability, and CacheRate; completely cold probed
//     groups (poolHasOnlineProven == false) still allow their fastest probe to lead T1.
//   - Strict multi-dimension balance: blocks T1 if any enabled & available core pillar falls below
//     its high absolute floor OR lags noticeably behind group peers (unless above the high-safe ceiling).
//   - Incumbent T1 channels receive a hysteresis stayMargin to avoid transient T1<->T2 flapping.
func v2CheckT1Shortboard(
	c V2TierCandidate,
	med v2GroupDimMedians,
	prevTier string,
	v2 telemetry.ScoringV2Cfg,
	poolHasOnlineProven bool,
	pureProbeMode bool,
) (bool, []string) {
	if c.Eval.Health.State != HealthStateHealthy || c.Eval.Health.OperationalDegraded {
		return true, nil
	}
	b := c.Eval.Eval.Breakdown
	stayMargin := 0.0
	if prevTier == TierPrimary {
		stayMargin = v2.TierHysteresisMargin
		if stayMargin < 0 {
			stayMargin = 0
		}
	}
	var reasons []string
	if len(c.Tearing.Evidence) > 0 {
		reasons = append(reasons, "t1_shortboard_model_tearing")
	}
	if !pureProbeMode && poolHasOnlineProven && !v2CandidateHasOnlineEvidence(c) {
		reasons = append(reasons, "t1_unverified_online")
	}
	if b.TPSPenalty > 0 || b.TTFTPenalty > 0 {
		reasons = append(reasons, "t1_speed_penalty")
	}
	if c.Eval.Eval.DynamicScore < v2.HeadMinScore {
		reasons = append(reasons, "t1_below_floor")
	}
	if b.ReliabilityEnabled && b.ReliabilityAvailable {
		relAbsFloor := 90.0 - stayMargin*0.5
		relSafeCeil := 95.0 - stayMargin*0.25
		relPeerGap := 5.0 + stayMargin*0.25
		if b.ReliabilityScore < relAbsFloor || (med.HasRel && med.Rel >= 94.0 && b.ReliabilityScore < relSafeCeil && b.ReliabilityScore < med.Rel-relPeerGap) {
			reasons = append(reasons, "t1_shortboard_reliability")
		}
	}
	if b.CacheRateEnabled && b.CacheRateAvailable {
		cacheAbsFloor := 78.0 - stayMargin
		cacheSafeCeil := 88.0 - stayMargin*0.5
		cachePeerGap := 8.0 + stayMargin
		if b.CacheRateScore < cacheAbsFloor || (med.HasCache && b.CacheRateScore < cacheSafeCeil && b.CacheRateScore < med.Cache-cachePeerGap) {
			reasons = append(reasons, "t1_shortboard_cache_rate")
		}
	}
	if b.TTFTEnabled && b.TTFTAvailable {
		ttftAbsFloor := 76.0 - stayMargin
		ttftSafeCeil := 88.0 - stayMargin*0.5
		ttftPeerGap := 10.0 + stayMargin
		if b.TTFTScore < ttftAbsFloor || (med.HasTTFT && b.TTFTScore < ttftSafeCeil && b.TTFTScore < med.TTFT-ttftPeerGap) {
			reasons = append(reasons, "t1_shortboard_ttft")
		}
	}
	if b.LatencyEnabled && (b.ProbeAvailable || b.DurationAvailable) {
		latAbsFloor := 74.0 - stayMargin
		latSafeCeil := 88.0 - stayMargin*0.5
		latPeerGap := 10.0 + stayMargin
		if b.LatencyCombinedScore < latAbsFloor || (med.HasLatency && b.LatencyCombinedScore < latSafeCeil && b.LatencyCombinedScore < med.Latency-latPeerGap) {
			reasons = append(reasons, "t1_shortboard_latency")
		}
	}
	if b.StabilityEnabled && b.StabilityAvailable {
		// Stability uses P95/P50 jitter which naturally swings on reasoning bursts;
		// only block T1 on severe sustained collapse far behind group peers.
		stabAbsFloor := 35.0 - stayMargin
		stabPeerGap := 28.0 + stayMargin
		if b.StabilityScore < stabAbsFloor && med.HasStability && b.StabilityScore < med.Stability-stabPeerGap {
			reasons = append(reasons, "t1_shortboard_stability")
		}
	}
	return len(reasons) > 0, reasons
}

func v2ResolvePoolTierInGroup(
	c V2TierCandidate,
	info *v2GroupPoolInfo,
	rank int,
	prevTier string,
	v2 telemetry.ScoringV2Cfg,
	hMargin float64,
) (string, int, []string) {
	tiers := v2.Tiers
	n := len(info.Members)
	score := c.Eval.Eval.DynamicScore

	// 1. Extreme pool-tail T5 (bottom 15% of pool with score < 20, unless actively inside
	//    the 3-tick SevereTTFTCircuitBreak T4->T5 confirmation machine).
	t5ScoreCeil := 20.0
	if prevTier == TierQuarantine {
		t5ScoreCeil += hMargin
	}
	if n >= 5 && rank > int(math.Floor(float64(n)*0.85)) && score < t5ScoreCeil && !c.Eval.Health.SevereTTFTCircuitBreak {
		return TierQuarantine, tiers.Quarantine, []string{"v2_pool_tail_t5"}
	}

	// 2. OperationalDegraded / Low-Score Degraded hard ceiling <= T4.
	if c.Eval.Health.OperationalDegraded || c.Eval.Health.State == HealthStateDegraded {
		return TierDegraded, tiers.Degraded, nil
	}

	if info.TearingFallbackID != 0 && info.TearingFallbackID == c.Account.ID {
		return TierPrimary, tiers.Primary, []string{GuardTagT1TearingFallbackLeader}
	}
	if info.FallbackID != 0 && info.FallbackID == c.Account.ID {
		return TierPrimary, tiers.Primary, []string{"t1_fallback_group_best"}
	}
	shortboardReasons := info.Shortboard[c.Account.ID]

	// 3. T1 Primary (top ~25% quantile of pool, passing multi-dimension short-board gate).
	if len(shortboardReasons) == 0 && info.HasT1 {
		stayBonus1 := 0.0
		if prevTier == TierPrimary {
			stayBonus1 = hMargin
		}
		t1Floor := math.Max(v2.HeadMinScore, info.T1Cut-stayBonus1)
		if score >= t1Floor {
			return TierPrimary, tiers.Primary, []string{"v2_pool_rank_t1"}
		}
	}

	// 4. T2 Secondary (top ~50% quantile of pool, or short-boarded high-score peers capped at T2).
	stayBonus2 := 0.0
	if prevTier == TierPrimary || prevTier == TierSecondary {
		stayBonus2 = hMargin
	}
	t2Floor := math.Max(60.0, info.T2Cut-stayBonus2)
	if score >= t2Floor {
		if c.Tearing.Severe {
			return TierStandby, tiers.Standby, append(append([]string{}, shortboardReasons...), "t2_cap_severe_model_tearing")
		}
		reasons := append([]string(nil), shortboardReasons...)
		if len(reasons) == 1 && reasons[0] == "t1_shortboard_cache_rate" && info.HasT1 && score < info.T1Cut-stayBonus2 {
			reasons = append(reasons, "t1_below_group_cut")
		}
		reasons = append(reasons, "v2_pool_rank_t2")
		return TierSecondary, tiers.Secondary, reasons
	}

	// 5. Relative pool laggard T4 (bottom 25% of pool AND >15 pts below group median).
	relT4Ceil := info.GroupP50 - 15.0
	if prevTier == TierDegraded {
		relT4Ceil += hMargin
	}
	if n >= 4 && rank > int(math.Ceil(float64(n)*0.75)) && score < relT4Ceil {
		reasons := append([]string(nil), shortboardReasons...)
		reasons = append(reasons, "v2_pool_rank_t4")
		return TierDegraded, tiers.Degraded, reasons
	}

	// 6. T3 Standby (healthy mid-pool backup).
	reasons := append([]string(nil), shortboardReasons...)
	reasons = append(reasons, "v2_pool_rank_t3")
	return TierStandby, tiers.Standby, reasons
}

// v2InferTierFromPriority maps an existing Sub2API priority integer onto the nearest discrete v2 tier.
func v2InferTierFromPriority(prio int, tiers telemetry.V2TierPrioritiesCfg) string {
	switch {
	case prio <= tiers.Primary:
		return TierPrimary
	case prio <= tiers.Secondary:
		return TierSecondary
	case prio <= tiers.Standby:
		return TierStandby
	case prio <= tiers.Degraded:
		return TierDegraded
	case prio <= tiers.Quarantine:
		return TierQuarantine
	default:
		return TierDead
	}
}

// GenerateV2TierCurvePoints produces synthetic score->priority step coordinates for UI curve
// visualization when Engine v2 is active (preserving /scoring/overview curve_preview contract).
func GenerateV2TierCurvePoints(cfg telemetry.ScoringConfig, step int) []CurvePoint {
	v2 := cfg.EffectiveV2()
	t := v2.Tiers
	if step <= 0 {
		step = 2
	}
	if step > 25 {
		step = 25
	}
	t3Ref := v2.HeadMinScore
	if t3Ref < 40.0 {
		t3Ref = 40.0
	}
	t1Ref := math.Min(95.0, math.Max(t3Ref+20.0, 80.0))
	t2Ref := math.Min(t1Ref-5.0, math.Max(t3Ref+10.0, 70.0))
	mapScore := func(s float64) int {
		switch {
		case s >= t1Ref:
			return t.Primary
		case s >= t2Ref:
			return t.Secondary
		case s >= t3Ref:
			return t.Standby
		case s >= 20.0:
			return t.Degraded
		case s >= 10.0:
			return t.Quarantine
		default:
			return t.Dead
		}
	}
	points := make([]CurvePoint, 0, 100/step+2)
	for s := 0; s <= 100; s += step {
		sf := float64(s)
		p := mapScore(sf)
		points = append(points, CurvePoint{
			Score:              sf,
			Priority:           p,
			ContinuousPriority: p,
		})
	}
	if len(points) == 0 || points[len(points)-1].Score < 100 {
		p := mapScore(100)
		points = append(points, CurvePoint{
			Score:              100,
			Priority:           p,
			ContinuousPriority: p,
		})
	}
	return points
}

// SimulateV2TierImpact produces a CurvePreviewResponse for Engine v2 discrete tier allocation,
// using the actual group-relative v2 TargetPriorityRaw computed per account and 6-tier step coordinates.
func SimulateV2TierImpact(
	items []AccountScoringOverviewItem,
	sc telemetry.ScoringConfig,
	curve telemetry.PriorityCurveCfg,
	pinnedSet map[int64]bool,
	holdSet map[int64]bool,
	step int,
	includeAccounts bool,
) CurvePreviewResponse {
	c := curveSanitize(curve)
	curvePoints := GenerateV2TierCurvePoints(sc, step)
	buckets := curveBuildDistributionBuckets(c)

	summary := CurvePreviewImpactSummary{
		TotalAccounts: len(items),
	}
	var simItems []SimulatedAccountItem
	if includeAccounts {
		simItems = make([]SimulatedAccountItem, 0, len(items))
	}

	var absSum int
	var nonPinned int
	for _, acc := range items {
		isPinned := acc.Pinned || (pinnedSet != nil && pinnedSet[acc.AccountID])
		isHeld := !isPinned && ((holdSet != nil && holdSet[acc.AccountID]) || acc.HysteresisStatus == HysteresisInsufficientData)

		currP := acc.CurrentPriority
		simP := currP
		if isPinned {
			summary.PinnedSkippedCount++
		} else if isHeld {
			summary.MissingSignalSkippedCount++
		} else {
			simP = acc.TargetPriorityRaw
			if simP < 1 {
				simP = currP
			}
			nonPinned++
			delta := simP - currP
			if delta != 0 {
				summary.WouldChangeCount++
			}
			if delta < 0 {
				summary.PromotedCount++
			} else if delta > 0 {
				summary.DemotedCount++
			}
			absD := absInt(delta)
			absSum += absD
			if absD > summary.MaxAbsDelta {
				summary.MaxAbsDelta = absD
			}
		}

		curveIncrementBucket(buckets, currP, true)
		curveIncrementBucket(buckets, simP, false)

		if includeAccounts {
			simItems = append(simItems, SimulatedAccountItem{
				AccountID:         acc.AccountID,
				Name:              acc.Name,
				Platform:          acc.Platform,
				DynamicScore:      acc.DynamicScore,
				CurrentPriority:   currP,
				SimulatedPriority: simP,
				PriorityDelta:     simP - currP,
				Pinned:            isPinned,
				CacheHitRatePct:   copyFloat64Ptr(acc.CacheHitRatePct),
				TPSEffective:      copyFloat64Ptr(acc.TPSEffective),
				TPSPenalty:        acc.TPSPenalty,
				TTFTPenalty:       acc.TTFTPenalty,
				HealthState:       acc.HealthState,
				AssignedTier:      acc.AssignedTier,
			})
		}
	}

	if nonPinned > 0 {
		summary.AvgAbsDelta = math.Round((float64(absSum)/float64(nonPinned))*100.0) / 100.0
	}

	return CurvePreviewResponse{
		AlgorithmVersion:  telemetry.AlgorithmVersionV2,
		Curve:             c,
		CurvePoints:       curvePoints,
		Distribution:      buckets,
		ImpactSummary:     summary,
		SimulatedAccounts: simItems,
	}
}

// A cache exception must never mask a physical or non-cache failure.
func v2CacheOnlyHealthy(e V2EvalOutput) bool {
	h, b := e.Health, e.Eval.Breakdown
	return h.State == HealthStateHealthy && h.IsProven && !h.IsFatal && !h.ConfirmedAuthDead &&
		!h.IsBalanceExhausted && !h.ProbeAllFailed && !h.BurstFastDemote && !h.SevereTTFTCircuitBreak &&
		!h.OperationalDegraded && !h.HasHardCap && h.RuntimePenalty == 0 &&
		b.CacheRateEnabled && b.CacheRateAvailable && b.TPSPenalty == 0 && b.TTFTPenalty == 0 &&
		b.ReliabilityAvailable && b.ReliabilityScore >= 90 && b.TTFTAvailable && b.TTFTScore >= 76 &&
		(!b.StabilityAvailable || b.StabilityScore >= 35) &&
		(!(b.ProbeAvailable || b.DurationAvailable) || b.LatencyCombinedScore >= 74)
}
