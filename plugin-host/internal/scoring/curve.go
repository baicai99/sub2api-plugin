package scoring

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"sub2api-plugin-host/internal/telemetry"
)

// MapScoreToPriority projects a dynamic quality score S in [0, 100] onto a Sub2API priority integer
// in [PriorityMin, PriorityMax] (lower integer = higher scheduling priority).
// Strictly monotonic non-increasing: S1 > S2 => P(S1) <= P(S2).
func MapScoreToPriority(score float64, curve telemetry.PriorityCurveCfg) int {
	c := curveSanitize(curve)
	s := clampScore(score)

	contP := clampInt(int(math.Round(curveContinuousFloat(s, c))), c.PriorityMin, c.PriorityMax)
	if c.Type == "head_cluster_tail_spread" && c.HeadBucketMode == "tiered" && len(c.HeadTiers) > 0 {
		tiers := curveSortedMonotonicTiers(c)
		if s >= c.HeadScoreThreshold {
			for _, t := range tiers {
				if s >= t.MinScore {
					return t.Priority
				}
			}
			// Score is >= HeadScoreThreshold but below custom tiers' MinScore; stay monotonic with tiers.
			lastP := tiers[len(tiers)-1].Priority
			if contP < lastP {
				return lastP
			}
			return contP
		}
		// Ensure strict monotonicity across the head/tail boundary.
		lastP := tiers[len(tiers)-1].Priority
		if contP < lastP {
			return lastP
		}
	}
	return contP
}

// MapScoreToPriorityWithState maps score to priority while applying ±HeadTierHysteresis
// around tiered head bucket boundaries when HeadBucketMode == "tiered".
func MapScoreToPriorityWithState(score float64, prevPriority int, curve telemetry.PriorityCurveCfg) int {
	c := curveSanitize(curve)
	s := clampScore(score)

	if c.Type != "head_cluster_tail_spread" || c.HeadBucketMode != "tiered" || c.HeadTierHysteresis <= 0 || prevPriority <= 0 || len(c.HeadTiers) == 0 {
		return MapScoreToPriority(s, c)
	}

	tiers := curveSortedMonotonicTiers(c)
	hyst := c.HeadTierHysteresis

	// Check whether prevPriority corresponds to one of the head tiers.
	prevIdx := -1
	for i, t := range tiers {
		if t.Priority == prevPriority {
			prevIdx = i
			break
		}
	}

	if prevIdx >= 0 {
		// Promote out of prevIdx only if score crosses the upper tier's MinScore + hyst.
		if prevIdx > 0 && s >= tiers[prevIdx-1].MinScore+hyst {
			return MapScoreToPriority(s, c)
		}
		// Demote out of prevIdx only if score falls strictly below prevIdx's MinScore - hyst.
		if s < tiers[prevIdx].MinScore-hyst {
			return MapScoreToPriority(s, c)
		}
		// Within hysteresis buffer: stay in previous head tier.
		return tiers[prevIdx].Priority
	}

	// Previously outside head tiers (in tail): require score >= lowestHeadThreshold + hyst to enter head.
	entryMin := math.Max(c.HeadScoreThreshold, tiers[len(tiers)-1].MinScore)
	if s >= entryMin && s < entryMin+hyst {
		return clampInt(c.HeadPriorityCeil, tiers[len(tiers)-1].Priority, c.PriorityMax)
	}
	return MapScoreToPriority(s, c)
}

// headTierIndex returns the index of the sorted head tier matching priority, or -1 if outside head tiers.
func headTierIndex(priority int, curve telemetry.PriorityCurveCfg) int {
	c := curveSanitize(curve)
	if c.Type != "head_cluster_tail_spread" || c.HeadBucketMode != "tiered" || len(c.HeadTiers) == 0 {
		return -1
	}
	tiers := curveSortedMonotonicTiers(c)
	for i, t := range tiers {
		if t.Priority == priority {
			return i
		}
	}
	return -1
}

// GenerateCurvePoints samples score -> priority coordinates across [0, 100] at the given step.
func GenerateCurvePoints(curve telemetry.PriorityCurveCfg, step int) []CurvePoint {
	c := curveSanitize(curve)
	if step <= 0 {
		step = 2
	}
	if step > 25 {
		step = 25
	}

	points := make([]CurvePoint, 0, 100/step+2)
	for s := 0; s <= 100; s += step {
		sf := float64(s)
		points = append(points, CurvePoint{
			Score:              sf,
			Priority:           MapScoreToPriority(sf, c),
			ContinuousPriority: clampInt(int(math.Round(curveContinuousFloat(sf, c))), c.PriorityMin, c.PriorityMax),
		})
	}
	if len(points) == 0 || points[len(points)-1].Score < 100 {
		points = append(points, CurvePoint{
			Score:              100,
			Priority:           MapScoreToPriority(100, c),
			ContinuousPriority: clampInt(int(math.Round(curveContinuousFloat(100, c))), c.PriorityMin, c.PriorityMax),
		})
	}
	return points
}

// SimulateCurveImpact evaluates a candidate PriorityCurveCfg across the current account pool,
// returning sampled curve points, 5 priority distribution buckets, aggregate impact summary,
// and optional per-account simulated deltas.
func SimulateCurveImpact(
	accounts []AccountScoringOverviewItem,
	curve telemetry.PriorityCurveCfg,
	pinnedSet map[int64]bool,
	step int,
	includeAccounts bool,
) CurvePreviewResponse {
	return SimulateCurveImpactWithHold(accounts, curve, pinnedSet, nil, step, includeAccounts)
}

// SimulateCurveImpactWithHold evaluates a candidate PriorityCurveCfg across the account pool
// while skipping accounts in holdSet (or already held due to missing active-dimension signals).
func SimulateCurveImpactWithHold(
	accounts []AccountScoringOverviewItem,
	curve telemetry.PriorityCurveCfg,
	pinnedSet map[int64]bool,
	holdSet map[int64]bool,
	step int,
	includeAccounts bool,
) CurvePreviewResponse {
	c := curveSanitize(curve)
	curvePoints := GenerateCurvePoints(c, step)
	buckets := curveBuildDistributionBuckets(c)

	var (
		summary   CurvePreviewImpactSummary
		absSum    int
		nonPinned int
		simItems  []SimulatedAccountItem
	)
	if includeAccounts {
		simItems = make([]SimulatedAccountItem, 0, len(accounts))
	}

	for _, acc := range accounts {
		summary.TotalAccounts++
		isPinned := acc.Pinned || (pinnedSet != nil && pinnedSet[acc.AccountID])
		isHeld := !isPinned && ((holdSet != nil && holdSet[acc.AccountID]) || acc.HysteresisStatus == HysteresisInsufficientData)

		currP := acc.CurrentPriority
		simP := currP
		if isPinned {
			summary.PinnedSkippedCount++
		} else if isHeld {
			summary.MissingSignalSkippedCount++
		} else {
			simP = MapScoreToPriority(acc.DynamicScore, c)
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
			})
		}
	}

	if nonPinned > 0 {
		summary.AvgAbsDelta = math.Round((float64(absSum)/float64(nonPinned))*100.0) / 100.0
	}

	return CurvePreviewResponse{
		Curve:             c,
		CurvePoints:       curvePoints,
		Distribution:      buckets,
		ImpactSummary:     summary,
		SimulatedAccounts: simItems,
	}
}

func curveContinuousFloat(score float64, c telemetry.PriorityCurveCfg) float64 {
	pMin := float64(c.PriorityMin)
	pMax := float64(c.PriorityMax)
	pHead := float64(c.HeadPriorityCeil)
	sHead := c.HeadScoreThreshold

	switch c.Type {
	case "power":
		// Single-regime monotonic non-increasing power projection over [0, 100].
		frac := 1.0 - math.Pow(score/100.0, c.TailSteepness)
		return pMin + (pMax-pMin)*frac

	case "sigmoid":
		// Normalized logistic S-curve anchored at exact endpoints (100 -> pMin, 0 -> pMax).
		mid := sHead * 0.75
		steep := 0.06 * c.TailSteepness
		sig := func(x float64) float64 {
			return 1.0 / (1.0 + math.Exp(-steep*(x-mid)))
		}
		s0 := sig(0.0)
		s100 := sig(100.0)
		denom := s100 - s0
		if denom <= 1e-9 {
			return pMax - (pMax-pMin)*(score/100.0)
		}
		norm := (sig(score) - s0) / denom
		return pMax - (pMax-pMin)*norm

	default: // "head_cluster_tail_spread"
		if score >= sHead {
			span := 100.0 - sHead
			ratio := (100.0 - score) / span
			return pMin + (pHead-pMin)*math.Pow(ratio, c.HeadExponent)
		}
		ratio := score / sHead
		return pHead + (pMax-pHead)*(1.0-math.Pow(ratio, c.TailSteepness))
	}
}

func curveSanitize(curve telemetry.PriorityCurveCfg) telemetry.PriorityCurveCfg {
	c := curve
	c.Type = strings.ToLower(strings.TrimSpace(c.Type))
	switch c.Type {
	case "head_cluster_tail_spread", "power", "sigmoid":
	default:
		c.Type = "head_cluster_tail_spread"
	}
	if c.PriorityMin < 1 {
		c.PriorityMin = 1
	}
	if c.PriorityMax <= c.PriorityMin {
		c.PriorityMax = c.PriorityMin + 999
	}
	if math.IsNaN(c.HeadScoreThreshold) || math.IsInf(c.HeadScoreThreshold, 0) || c.HeadScoreThreshold <= 0 || c.HeadScoreThreshold >= 100 {
		c.HeadScoreThreshold = 80.0
	}
	if c.HeadPriorityCeil <= c.PriorityMin || c.HeadPriorityCeil >= c.PriorityMax {
		span := c.PriorityMax - c.PriorityMin
		offset := span / 50
		if offset < 1 {
			offset = 1
		}
		if c.PriorityMin+offset >= c.PriorityMax {
			offset = span - 1
		}
		if offset < 0 {
			offset = 0
		}
		c.HeadPriorityCeil = c.PriorityMin + offset
	}
	if math.IsNaN(c.HeadExponent) || math.IsInf(c.HeadExponent, 0) || c.HeadExponent <= 0 {
		c.HeadExponent = 1.6
	}
	if math.IsNaN(c.TailSteepness) || math.IsInf(c.TailSteepness, 0) || c.TailSteepness <= 0 {
		c.TailSteepness = 2.4
	}
	c.HeadBucketMode = strings.ToLower(strings.TrimSpace(c.HeadBucketMode))
	switch c.HeadBucketMode {
	case "tiered", "continuous":
	default:
		c.HeadBucketMode = "tiered"
	}
	if math.IsNaN(c.HeadTierHysteresis) || math.IsInf(c.HeadTierHysteresis, 0) || c.HeadTierHysteresis < 0 {
		c.HeadTierHysteresis = 0
	}
	if c.HeadTiers != nil {
		c.HeadTiers = append([]telemetry.PriorityTier(nil), c.HeadTiers...)
	}
	return c
}

// curveSortedMonotonicTiers returns HeadTiers sorted by MinScore descending with
// enforced non-decreasing Priority integers (higher score => lower or equal priority number).
func curveSortedMonotonicTiers(c telemetry.PriorityCurveCfg) []telemetry.PriorityTier {
	tiers := make([]telemetry.PriorityTier, 0, len(c.HeadTiers))
	for _, t := range c.HeadTiers {
		tiers = append(tiers, telemetry.PriorityTier{
			MinScore: clampScore(t.MinScore),
			Priority: clampInt(t.Priority, c.PriorityMin, c.PriorityMax),
		})
	}
	sort.Slice(tiers, func(i, j int) bool {
		if tiers[i].MinScore != tiers[j].MinScore {
			return tiers[i].MinScore > tiers[j].MinScore
		}
		return tiers[i].Priority < tiers[j].Priority
	})
	for i := 1; i < len(tiers); i++ {
		if tiers[i].Priority < tiers[i-1].Priority {
			tiers[i].Priority = tiers[i-1].Priority
		}
	}
	return tiers
}

func curveBuildDistributionBuckets(c telemetry.PriorityCurveCfg) []DistributionBucket {
	// Default [1, 1000] with head_priority_ceil=20 uses crisp 5-tier operator-friendly bands.
	if c.PriorityMin == 1 && c.PriorityMax == 1000 && c.HeadPriorityCeil == 20 {
		return []DistributionBucket{
			{Range: "1-20", MinPriority: 1, MaxPriority: 20},
			{Range: "21-200", MinPriority: 21, MaxPriority: 200},
			{Range: "201-500", MinPriority: 201, MaxPriority: 500},
			{Range: "501-800", MinPriority: 501, MaxPriority: 800},
			{Range: "801-1000", MinPriority: 801, MaxPriority: 1000},
		}
	}

	// Legacy [1, 100] with head_priority_ceil=10 compatibility bands.
	if c.PriorityMin == 1 && c.PriorityMax == 100 && c.HeadPriorityCeil == 10 {
		return []DistributionBucket{
			{Range: "1-10", MinPriority: 1, MaxPriority: 10},
			{Range: "11-25", MinPriority: 11, MaxPriority: 25},
			{Range: "26-50", MinPriority: 26, MaxPriority: 50},
			{Range: "51-75", MinPriority: 51, MaxPriority: 75},
			{Range: "76-100", MinPriority: 76, MaxPriority: 100},
		}
	}

	// General 5-bucket partitioning across arbitrary [PriorityMin, PriorityMax].
	b0Max := c.HeadPriorityCeil
	if b0Max >= c.PriorityMax {
		b0Max = c.PriorityMin
	}
	tailStart := b0Max + 1
	tailSpan := c.PriorityMax - tailStart + 1
	if tailSpan <= 0 {
		return []DistributionBucket{
			{Range: fmt.Sprintf("%d-%d", c.PriorityMin, c.PriorityMax), MinPriority: c.PriorityMin, MaxPriority: c.PriorityMax},
		}
	}

	buckets := make([]DistributionBucket, 0, 5)
	buckets = append(buckets, DistributionBucket{
		Range:       fmt.Sprintf("%d-%d", c.PriorityMin, b0Max),
		MinPriority: c.PriorityMin,
		MaxPriority: b0Max,
	})

	lo := tailStart
	for i := 0; i < 4 && lo <= c.PriorityMax; i++ {
		var hi int
		if i == 3 {
			hi = c.PriorityMax
		} else {
			hi = tailStart + ((i+1)*tailSpan)/4 - 1
			if hi < lo {
				hi = lo
			}
			if hi > c.PriorityMax {
				hi = c.PriorityMax
			}
		}
		buckets = append(buckets, DistributionBucket{
			Range:       fmt.Sprintf("%d-%d", lo, hi),
			MinPriority: lo,
			MaxPriority: hi,
		})
		lo = hi + 1
	}
	return buckets
}

func curveIncrementBucket(buckets []DistributionBucket, priority int, isCurrent bool) {
	if len(buckets) == 0 {
		return
	}
	idx := len(buckets) - 1
	if priority < buckets[0].MinPriority {
		idx = 0
	} else {
		for i := range buckets {
			if priority >= buckets[i].MinPriority && priority <= buckets[i].MaxPriority {
				idx = i
				break
			}
		}
	}
	if isCurrent {
		buckets[idx].CurrentCount++
	} else {
		buckets[idx].SimulatedCount++
	}
}
