package scoring

import (
	"fmt"
	"math"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// ApplyHysteresis stabilizes raw priority projections against micro-flapping while
// guaranteeing fast emergency demotion and bounded anti-starvation recovery for
// demoted tail accounts.
func ApplyHysteresis(
	in HysteresisInput,
	prev AccountScoringState,
	cfg telemetry.ScoringConfig,
	now time.Time,
) (HysteresisOutput, AccountScoringState) {
	nowUTC := now.UTC()
	cCurve := curveSanitize(cfg.Curve)
	pMin, pMax := cCurve.PriorityMin, cCurve.PriorityMax

	targetRaw := clampInt(in.TargetPriorityRaw, pMin, pMax)
	currP := in.CurrentPriority
	if currP <= 0 {
		if prev.LastProjectedPriority > 0 {
			currP = prev.LastProjectedPriority
		} else {
			currP = targetRaw
		}
	}
	currP = clampInt(currP, pMin, pMax)

	next := prev
	next.AccountID = in.AccountID
	reasons := make([]string, 0, 4)

	// 1. Pinned accounts are strictly protected from any automated priority projection changes.
	if in.Schedulable {
		clearDrain(&next)
	}
	if next.ManualDrainedAt != nil && !in.IsPinned {
		next.LastProjectedPriority = currP
		return HysteresisOutput{ProjectedPriority: currP, TargetPriorityRaw: targetRaw, PriorityDirection: "unchanged", PriorityAction: PriorityActionKeep, HysteresisStatus: HysteresisStable, Reasons: []string{"manual_drained"}}, next
	}
	if in.IsPinned {
		next.LastProjectedPriority = currP
		return HysteresisOutput{
			ProjectedPriority: currP,
			TargetPriorityRaw: targetRaw,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionPinned,
			HysteresisStatus:  HysteresisPinned,
			Changed:           false,
			Reasons:           []string{"pinned_account"},
		}, next
	}

	// Resolve thresholds safely.
	minPrioDelta := cfg.Hysteresis.MinPriorityDelta
	if minPrioDelta < 0 {
		minPrioDelta = 0
	}
	minScoreDelta := cfg.Hysteresis.MinScoreDelta
	if minScoreDelta < 0 {
		minScoreDelta = 0
	}
	cooldownSec := cfg.Hysteresis.CooldownSeconds
	if cooldownSec < 0 {
		cooldownSec = 0
	}
	maxStepUp := cfg.Hysteresis.MaxStepUp
	if maxStepUp <= 0 {
		maxStepUp = 150
	}
	emergencyDropDelta := cfg.Hysteresis.EmergencyDropDelta
	if emergencyDropDelta <= 0 {
		emergencyDropDelta = 20.0
	}

	tailThresh := cfg.AntiStarvation.DemotedPriorityThreshold
	if tailThresh <= 0 {
		tailThresh = 500
	}
	probeP := clampInt(cfg.AntiStarvation.ProbePriority, pMin, pMax)
	if cfg.AntiStarvation.ProbePriority <= 0 {
		probeP = clampInt(180, pMin, pMax)
	}
	starvationCooldownMin := cfg.AntiStarvation.CooldownMinutes
	if starvationCooldownMin <= 0 {
		starvationCooldownMin = 30
	}
	probeCooldownHours := cfg.AntiStarvation.ProbeCooldownHours
	if probeCooldownHours <= 0 {
		probeCooldownHours = 6
	}
	authLockMin := cfg.AntiStarvation.AuthLockMinutes
	if authLockMin <= 0 {
		authLockMin = 120
	}

	statusNorm := strings.ToLower(strings.TrimSpace(in.AccountRuntimeStatus))
	authLocked := in.RecentAuthError ||
		(prev.LastAuthErrorAt != nil && nowUTC.Sub(prev.LastAuthErrorAt.UTC()) < time.Duration(authLockMin)*time.Minute)

	runtimeClean := (statusNorm == "" || statusNorm == "active") &&
		in.Schedulable &&
		!in.IsRateLimitedNow &&
		!in.IsOverloadedNow &&
		!in.IsTempUnschedNow &&
		!in.IsFatal &&
		!authLocked &&
		!in.IsBalanceExhausted &&
		!in.ProbeAllFailed

	effectiveTailThresh := tailThresh
	if in.PeerHasHeadTraffic && in.MediumWindowRequests == 0 && probeP+100 < effectiveTailThresh {
		effectiveTailThresh = probeP + 100
	}
	starvationWait := time.Duration(starvationCooldownMin) * time.Minute

	// Resolve whether current live priority matches our previously recorded priority anchor.
	alignedWithPrev := false
	if prev.LastAppliedPriority != nil {
		alignedWithPrev = *prev.LastAppliedPriority == currP
	} else if prev.LastProjectedPriority > 0 {
		alignedWithPrev = prev.LastProjectedPriority == currP
	}

	// Resolve the score anchor from the last committed priority adjustment (eliminates per-tick boiling-frog lock).
	anchorScore := in.LastAppliedScore
	if anchorScore == nil {
		anchorScore = prev.LastAppliedScore
	}

	tickDrop := 0.0
	if in.HasPrevEMA {
		tickDrop = in.PrevEMAScore - in.DynamicScore
	}
	anchorDrop := 0.0
	if anchorScore != nil && alignedWithPrev {
		anchorDrop = *anchorScore - in.DynamicScore
	}
	effectiveDrop := math.Max(tickDrop, anchorDrop)

	// 2. Emergency Fast-Drop Bypass: bypasses deadband, cooldown, and step clamps on severe failures.
	isEmergencySignal := in.IsFatal ||
		statusNorm == "error" ||
		in.RecentAuthError ||
		((in.HasPrevEMA || (anchorScore != nil && alignedWithPrev)) && effectiveDrop >= emergencyDropDelta)

	if cfg.Hysteresis.EmergencyBypass && isEmergencySignal && targetRaw > currP {
		if in.IsFatal || statusNorm == "error" || in.RecentAuthError {
			reasons = append(reasons, "emergency_fatal_bypass")
		} else {
			reasons = append(reasons, "emergency_score_drop_bypass")
		}
		changedAt := nowUTC
		appliedScore := in.DynamicScore
		next.LastProjectedPriority = targetRaw
		next.LastPriorityChangeAt = &changedAt
		next.LastAppliedScore = &appliedScore
		next.ProbeTriggeredAt = nil
		hystUpdateDemotedTracking(&next, targetRaw, tailThresh, nowUTC)

		return HysteresisOutput{
			ProjectedPriority: targetRaw,
			TargetPriorityRaw: targetRaw,
			PriorityDelta:     targetRaw - currP,
			PriorityDirection: "demote",
			PriorityAction:    PriorityActionDemote,
			HysteresisStatus:  HysteresisEmergencyBypass,
			Changed:           true,
			Reasons:           reasons,
		}, next
	}

	// 2.5. Missing active-dimension data hold: hold current priority untouched when enabled
	// dimensions have no fresh evidence (evaluated strictly after Emergency Bypass).
	// Exception: clean idle accounts previously stranded below probeP (e.g. mid/tail deadlock
	// after 6h error window cleanly expired) are allowed to enter bounded anti-starvation recovery.
	if in.SkipPriorityAdjust {
		allowIdleRecovery := cfg.AntiStarvation.Enabled &&
			runtimeClean &&
			in.ShortWindowRequests == 0 &&
			currP > probeP &&
			(currP >= effectiveTailThresh ||
				(prev.LastAppliedPriority != nil && *prev.LastAppliedPriority == currP && currP > targetRaw)) &&
			(prev.LastPriorityChangeAt == nil || nowUTC.Sub(prev.LastPriorityChangeAt.UTC()) >= starvationWait)
		if !allowIdleRecovery {
			next.LastProjectedPriority = currP
			return HysteresisOutput{
				ProjectedPriority: currP,
				TargetPriorityRaw: currP,
				PriorityDelta:     0,
				PriorityDirection: "unchanged",
				PriorityAction:    PriorityActionKeep,
				HysteresisStatus:  HysteresisInsufficientData,
				Changed:           false,
				Reasons:           []string{"insufficient_active_dimension_data_hold"},
			}, next
		}
	}

	// Clear probe trigger once the account returns to head band, loses clean runtime (e.g., balance
	// exhausted / auth locked / persistent probe failure), expires max probe hold duration, or
	// receives traffic whose target has already caught up (or degraded further).
	// If an account in probe recovery just received healthy traffic that improved its EMA,
	// hold it at the probe band instead of immediately re-demoting it back to tail starvation.
	wasProbing := prev.ProbeTriggeredAt != nil
	exitingProbeOverride := false
	maxProbeHold := 3 * starvationWait
	if maxProbeHold < 60*time.Minute {
		maxProbeHold = 60 * time.Minute
	}
	if !cfg.AntiStarvation.Enabled {
		if wasProbing {
			next.ProbeTriggeredAt = nil
			exitingProbeOverride = true
		}
	} else if wasProbing && !runtimeClean {
		// Dead/exhausted/auth-locked account must immediately vacate probe band (180) instead of squatting.
		next.ProbeTriggeredAt = nil
		exitingProbeOverride = true
	} else if currP <= cCurve.HeadPriorityCeil {
		next.ProbeTriggeredAt = nil
	} else if wasProbing && currP < probeP && targetRaw > currP {
		// Operator raised probe_priority below where an older probe was parked; release stale probe band.
		next.ProbeTriggeredAt = nil
		exitingProbeOverride = true
	} else if wasProbing && in.ShortWindowRequests == 0 && currP == probeP && targetRaw > currP &&
		nowUTC.Sub(prev.ProbeTriggeredAt.UTC()) >= maxProbeHold {
		// Bounded max hold at probeP: prevent indefinitely squatting at 180 with zero recovery.
		next.ProbeTriggeredAt = nil
		exitingProbeOverride = true
		reasons = append(reasons, "anti_starvation_probe_expired")
	} else if in.ShortWindowRequests > 0 {
		improvingInProbe := wasProbing && !in.IsFatal && !authLocked && !in.IsBalanceExhausted &&
			in.HasPrevEMA && in.DynamicScore > in.PrevEMAScore && targetRaw > currP
		if !improvingInProbe {
			next.ProbeTriggeredAt = nil
		}
	}

	// Maintain DemotedSince tracking based on current priority and effective starvation threshold.
	// If an account was previously placed here by our scheduler before effectiveTailThresh tightened,
	// anchor DemotedSince to its LastPriorityChangeAt/LastAppliedAt so stranded mid-band accounts recover promptly.
	hystUpdateDemotedTracking(&next, currP, effectiveTailThresh, nowUTC)
	if next.DemotedSince != nil && prev.DemotedSince == nil &&
		prev.LastAppliedPriority != nil && *prev.LastAppliedPriority == currP {
		if prev.LastAppliedAt != nil && prev.LastAppliedAt.Before(nowUTC) {
			t := prev.LastAppliedAt.UTC()
			next.DemotedSince = &t
		} else if prev.LastPriorityChangeAt != nil && prev.LastPriorityChangeAt.Before(nowUTC) {
			t := prev.LastPriorityChangeAt.UTC()
			next.DemotedSince = &t
		}
	}

	// 3. Anti-Starvation Bounded Recovery for demoted tail/mid-band accounts with clean runtime & zero traffic.
	// Hold probe band while healthy probe traffic is actively lifting EMA back toward head.
	if cfg.AntiStarvation.Enabled && wasProbing && !exitingProbeOverride && runtimeClean && in.ShortWindowRequests > 0 &&
		in.HasPrevEMA && in.DynamicScore > in.PrevEMAScore && targetRaw > currP {
		next.LastProjectedPriority = currP
		return HysteresisOutput{
			ProjectedPriority: currP,
			TargetPriorityRaw: targetRaw,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisStarvationProbe,
			Changed:           false,
			Reasons:           []string{"anti_starvation_probe_score_improving"},
		}, next
	}

	// Hold probe band while clean account awaits real probe traffic after landing at probeP (prevents 528<->180 ping-pong),
	// up to maxProbeHold so non-recovering accounts cannot squat at probeP forever.
	if cfg.AntiStarvation.Enabled && wasProbing && !exitingProbeOverride && runtimeClean && in.ShortWindowRequests == 0 &&
		currP == probeP && targetRaw > currP {
		next.LastProjectedPriority = currP
		probeRec := false
		probeReason := ""
		if nowUTC.Sub(prev.ProbeTriggeredAt.UTC()) >= starvationWait {
			probeRec = true
			probeReason = "anti_starvation_idle_at_probe_band"
			reasons = append(reasons, probeReason)
		} else {
			reasons = append(reasons, "anti_starvation_probe_observing")
		}
		return HysteresisOutput{
			ProjectedPriority: currP,
			TargetPriorityRaw: targetRaw,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisStarvationProbe,
			Changed:           false,
			ProbeRecommended:  probeRec,
			ProbeReason:       probeReason,
			Reasons:           reasons,
		}, next
	}

	if cfg.AntiStarvation.Enabled && runtimeClean && in.ShortWindowRequests == 0 {
		newStarvationEligible := (currP >= effectiveTailThresh &&
			next.DemotedSince != nil &&
			nowUTC.Sub(next.DemotedSince.UTC()) >= starvationWait) ||
			(in.SkipPriorityAdjust && prev.LastAppliedPriority != nil && *prev.LastAppliedPriority == currP &&
				currP > probeP && currP > targetRaw &&
				(prev.LastPriorityChangeAt == nil || nowUTC.Sub(prev.LastPriorityChangeAt.UTC()) >= starvationWait))
		continuingRecovery := next.ProbeTriggeredAt != nil &&
			currP > probeP &&
			(next.LastPriorityChangeAt == nil || nowUTC.Sub(next.LastPriorityChangeAt.UTC()) >= time.Duration(cooldownSec)*time.Second)

		if newStarvationEligible || continuingRecovery {
			// Check per-account probe cooldown and hourly probe budget for new recoveries.
			probeCooldownOK := next.LastProbeRecommended == nil ||
				nowUTC.Sub(next.LastProbeRecommended.UTC()) >= time.Duration(probeCooldownHours)*time.Hour
			hasBudget := in.ProbeBudgetRemaining > 0

			if currP > probeP && targetRaw > probeP && (continuingRecovery || (probeCooldownOK && hasBudget)) {
				stepTarget := currP - maxStepUp
				if stepTarget < probeP {
					stepTarget = probeP
				}
				stepTarget = clampInt(stepTarget, pMin, pMax)

				consumedBudget := !continuingRecovery
				ts := nowUTC
				appliedScore := in.DynamicScore
				next.LastProjectedPriority = stepTarget
				next.LastPriorityChangeAt = &ts
				next.LastAppliedScore = &appliedScore
				next.ProbeTriggeredAt = &ts
				if consumedBudget {
					next.LastProbeRecommended = &ts
				}
				hystUpdateDemotedTracking(&next, stepTarget, effectiveTailThresh, nowUTC)

				reasons = append(reasons, "anti_starvation_tail_recovery")
				if currP-probeP > maxStepUp {
					reasons = append(reasons, fmt.Sprintf("step_clamped_max_%d", maxStepUp))
				}

				return HysteresisOutput{
					ProjectedPriority:   stepTarget,
					TargetPriorityRaw:   targetRaw,
					PriorityDelta:       stepTarget - currP,
					PriorityDirection:   "promote",
					PriorityAction:      PriorityActionProbeRecover,
					HysteresisStatus:    HysteresisStarvationProbe,
					Changed:             stepTarget != currP,
					ProbeRecommended:    true,
					ProbeReason:         "anti_starvation_tail_recovery",
					ConsumedProbeBudget: consumedBudget,
					Reasons:             reasons,
				}, next
			}

			// Even if budget is exhausted or already near probeP, surface a probe hint if still starved.
			if newStarvationEligible && !continuingRecovery && !hasBudget && currP > probeP && targetRaw > probeP {
				reasons = append(reasons, "anti_starvation_probe_budget_exhausted")
			}
		}
	}

	// If SkipPriorityAdjust was set and anti-starvation did not trigger a bounded recovery step
	// (e.g. still within wait/cooldown or probe budget exhausted), hold current priority cleanly.
	if in.SkipPriorityAdjust {
		next.LastProjectedPriority = currP
		reasons = append(reasons, "insufficient_active_dimension_data_hold")
		return HysteresisOutput{
			ProjectedPriority: currP,
			TargetPriorityRaw: currP,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisInsufficientData,
			Changed:           false,
			Reasons:           reasons,
		}, next
	}

	// Stage B: If previously stepped toward probe band and still receiving zero traffic after another cooldown,
	// recommend a single low-cost canary probe (off-peak recovery).
	stageBProbeRecommended := false
	stageBProbeReason := ""
	if cfg.AntiStarvation.Enabled && runtimeClean && in.ShortWindowRequests == 0 && next.ProbeTriggeredAt != nil {
		if nowUTC.Sub(next.ProbeTriggeredAt.UTC()) >= time.Duration(starvationCooldownMin)*time.Minute {
			stageBProbeRecommended = true
			stageBProbeReason = "anti_starvation_idle_at_probe_band"
			reasons = append(reasons, stageBProbeReason)
		}
	}

	// 4. Exact stability check.
	rawDelta := targetRaw - currP
	absPrioDelta := absInt(rawDelta)
	if rawDelta == 0 {
		next.LastProjectedPriority = currP
		return HysteresisOutput{
			ProjectedPriority: currP,
			TargetPriorityRaw: targetRaw,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisStable,
			Changed:           false,
			ProbeRecommended:  stageBProbeRecommended,
			ProbeReason:       stageBProbeReason,
			Reasons:           reasons,
		}, next
	}

	// 5. Deadband suppression:
	//    (a) Always suppress tiny priority changes (< MinPriorityDelta).
	//    (b) Suppress tiny score jitter (< MinScoreDelta) relative to LastAppliedScore anchor
	//        (cumulative drift since the last real priority change, preventing boiling-frog lock).
	//        Legacy states with LastAppliedPriority != nil and LastAppliedScore == nil realign once
	//        so their anchor score is populated immediately.
	if absPrioDelta < minPrioDelta {
		reasons = append(reasons, "priority_delta_within_deadband")
		next.LastProjectedPriority = currP
		return HysteresisOutput{
			ProjectedPriority: currP,
			TargetPriorityRaw: targetRaw,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisDeadband,
			Changed:           false,
			ProbeRecommended:  stageBProbeRecommended,
			ProbeReason:       stageBProbeReason,
			Reasons:           reasons,
		}, next
	}
	hasDeadbandRef := false
	deadbandScoreDelta := 0.0
	if anchorScore != nil {
		hasDeadbandRef = true
		deadbandScoreDelta = math.Abs(*anchorScore - in.DynamicScore)
	} else if prev.LastAppliedPriority == nil && in.HasPrevEMA {
		hasDeadbandRef = true
		deadbandScoreDelta = math.Abs(in.PrevEMAScore - in.DynamicScore)
	}
	if !exitingProbeOverride && alignedWithPrev && hasDeadbandRef && minScoreDelta > 0 && deadbandScoreDelta < minScoreDelta {
		reasons = append(reasons, "score_delta_within_deadband")
		next.LastProjectedPriority = currP
		return HysteresisOutput{
			ProjectedPriority: currP,
			TargetPriorityRaw: targetRaw,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisDeadband,
			Changed:           false,
			ProbeRecommended:  stageBProbeRecommended,
			ProbeReason:       stageBProbeReason,
			Reasons:           reasons,
		}, next
	}

	// 6. Minimum Hold Cooldown suppression (unless ForceIgnoreCooldown is set).
	if !in.ForceIgnoreCooldown && cooldownSec > 0 && prev.LastPriorityChangeAt != nil {
		cd := time.Duration(cooldownSec) * time.Second
		elapsed := nowUTC.Sub(prev.LastPriorityChangeAt.UTC())
		if elapsed >= 0 && elapsed < cd {
			remSec := int64(math.Ceil((cd - elapsed).Seconds()))
			if remSec < 1 {
				remSec = 1
			}
			reasons = append(reasons, "cooldown_active")
			next.LastProjectedPriority = currP
			return HysteresisOutput{
				ProjectedPriority:    currP,
				TargetPriorityRaw:    targetRaw,
				PriorityDelta:        0,
				PriorityDirection:    "unchanged",
				PriorityAction:       PriorityActionKeep,
				HysteresisStatus:     HysteresisCooldown,
				CooldownRemainingSec: remSec,
				Changed:              false,
				ProbeRecommended:     stageBProbeRecommended,
				ProbeReason:          stageBProbeReason,
				Reasons:              reasons,
			}, next
		}
	}

	// 7. Asymmetric Step Clamp: unrestricted fast demotion, capped gradual promotion.
	projected := targetRaw
	direction := "demote"
	action := PriorityActionDemote
	if targetRaw < currP {
		direction = "promote"
		action = PriorityActionPromote
		if currP-targetRaw > maxStepUp {
			projected = currP - maxStepUp
			reasons = append(reasons, fmt.Sprintf("step_clamped_max_%d", maxStepUp))
		}
	}
	projected = clampInt(projected, pMin, pMax)

	changedAt := nowUTC
	appliedScore := in.DynamicScore
	next.LastProjectedPriority = projected
	next.LastPriorityChangeAt = &changedAt
	next.LastAppliedScore = &appliedScore
	if projected > currP && projected >= effectiveTailThresh && in.ShortWindowRequests > 0 {
		// Fresh demotion deeper into tail with active traffic resets anti-starvation wait clock from the latest worsening.
		ts := nowUTC
		next.DemotedSince = &ts
	} else {
		hystUpdateDemotedTracking(&next, projected, effectiveTailThresh, nowUTC)
	}

	return HysteresisOutput{
		ProjectedPriority: projected,
		TargetPriorityRaw: targetRaw,
		PriorityDelta:     projected - currP,
		PriorityDirection: direction,
		PriorityAction:    action,
		HysteresisStatus:  HysteresisPendingChange,
		Changed:           projected != currP,
		ProbeRecommended:  stageBProbeRecommended,
		ProbeReason:       stageBProbeReason,
		Reasons:           reasons,
	}, next
}

func hystUpdateDemotedTracking(st *AccountScoringState, priority, tailThresh int, now time.Time) {
	if priority >= tailThresh {
		if st.DemotedSince == nil {
			t := now
			st.DemotedSince = &t
		}
	} else {
		st.DemotedSince = nil
	}
}
