package scoring

import (
	"fmt"
	"math"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// V2ControlInput supplies inputs to ApplyV2Control for one account.
type V2ControlInput struct {
	ZeroTrafficProbeDamped, ModelTearingBlocked                             bool
	EffectiveTTFTCBEnabled, EffectiveTTFTCBDisableSched, GroupHasCanarySlot *bool
	EffectiveTTFTCBAvgMs                                                    int
	GroupCBBlockingReasons                                                  []string
	AccountID                                                               int64
	CurrentPriority                                                         int
	Assignment                                                              V2TierAssignment
	Eval                                                                    V2EvalOutput
	IsPinned                                                                bool
	AccountRuntimeStatus                                                    string
	Schedulable                                                             bool
	IsRateLimitedNow                                                        bool
	IsOverloadedNow                                                         bool
	IsTempUnschedNow                                                        bool
	ShortWindowRequests                                                     int64
	ShortWindowSuccesses                                                    int64
	ShortWindowHardErrors                                                   int64
	ShortWindowTTFTSamples                                                  int64
	ShortWindowTTFTAvgMs                                                    *int
	ShortWindowTTFTSlowCount                                                int64
	BurstHardErrors                                                         int64
	BurstTTFTSamples                                                        int64
	BurstTTFTAvgMs                                                          *int
	BurstTTFTSlowCount                                                      int64
	LongWindowSuccesses                                                     int64
	LongWindowHardErrors                                                    int64
	TTFTEnabled                                                             bool
	AllowColdStartExplore                                                   bool
	GroupHasOtherSchedulablePeer                                            bool
	GroupCircuitBreakCapExceeded                                            bool
	ForceIgnoreCooldown                                                     bool
	BypassDwell                                                             bool // true on explicit manual operator apply
	GroupCanariesActive                                                     int
	ProbeBudgetRemaining                                                    int
}

// V2ControlOutput extends HysteresisOutput with v2 dwell progress and canary state diagnostics.
type V2ControlOutput struct {
	Hysteresis          HysteresisOutput
	DwellProgress       string
	CanaryState         string
	ConsumedSlot        bool // true when this account occupies/starts a group canary slot
	DisabledSchedulable bool // true when this tick plans schedulable=false (updates remaining group count)
}

type v2ControlCtx struct {
	anti             telemetry.AntiNoiseV2Config
	in               V2ControlInput
	prev             AccountScoringState
	v2               telemetry.ScoringV2Cfg
	tiers            telemetry.V2TierPrioritiesCfg
	nowUTC           time.Time
	currP            int
	targetP          int
	targetTier       string
	statusNorm       string
	runtimeCleanBase bool
	runtimeClean     bool
	canaryEnabled    bool
	canaryDur        time.Duration
	quarantineWait   time.Duration
	backoffBase      time.Duration
	cbHoldBase       time.Duration
	canaryP          int
}

type v2ProbeWindowCheck struct {
	elapsed        time.Duration
	newSucc        int64
	newHardErrs    int64
	shortTTFTAbove bool
	burstTTFTAbove bool
	ttftFailed     bool
}

// ApplyV2Control stabilizes Engine v2 discrete tier transitions with:
//   - Immediate 0-tick isolation for DEAD accounts
//   - Bounded group-relative Canary recovery (never ahead of healthy group primaries, never squatting)
//   - Minimum hold cooldown + asymmetric dwell-time confirmation (fast demote, steady promote)
//   - Direct clean tier transitions (eliminating multi-step staircase write storms)
func ApplyV2Control(
	in V2ControlInput,
	prev AccountScoringState,
	cfg telemetry.ScoringConfig,
	now time.Time,
) (V2ControlOutput, AccountScoringState) {
	c := newV2ControlCtx(in, prev, cfg, now)

	next := prev
	if prev.PendingCacheOnly {
		// Only the matching dwell branch may carry cache confirmation forward.
		next.PendingTargetTier, next.PendingTargetPrio, next.PendingDwellTicks = "", 0, 0
		next.PendingCacheOnly = false
	}
	next.AccountID = in.AccountID
	next.HealthState = in.Eval.Health.State
	reasons := make([]string, 0, 5)

	// 1. Pinned accounts are strictly immutable (also release any active canary/explore slot).
	if in.Schedulable {
		clearDrain(&next)
	}
	if in.IsPinned {
		return c.applyPinned(next)
	}
	if next.ManualDrainedAt != nil {
		return c.applyManualDrained(next)
	}

	// 1b. Respect manual operator overrides on plugin-managed circuit breaks:
	// If the operator manually re-enabled schedulable=true early, or disabled/errored the account,
	// clear CircuitBrokenByPlugin so we never fight manual operator intent or resurrect disabled accounts.
	if prev.CircuitBrokenByPlugin && (in.Schedulable || c.statusNorm == "error" || c.statusNorm == "disabled") {
		clearCircuitBreakFields(&next)
		next.PendingTTFTCircuitBreakTicks = 0
	}

	// 2. Immediate 0-tick isolation for DEAD accounts (bypasses cooldown & dwell!).
	if !in.ZeroTrafficProbeDamped && in.Eval.Health.State == HealthStateDead && c.targetP > c.currP {
		if prev.ExploreStartedAt != nil {
			clearProvenGood(&next)
			next.ExploreExtended = false
			next.ExploreFailCount++
			until := now.Add(cappedExpBackoff(positiveDurationMinutes(c.v2.ExploreCooldownMinutes, 120), next.ExploreFailCount-1, 6*time.Hour))
			next.ExploreCooldownUntil = &until
			next.LastExploredAt = &now
		}
		return c.applyDeadIsolation(next, reasons)
	}

	// Track quarantine/demoted timestamp cleanly.
	syncV2DemotedSince(&next, prev, c.currP, c.tiers.Quarantine, c.nowUTC)

	// 2b. Plugin-managed TTFT Circuit-Break Hold & 1-Hour Gradual Recovery State Machine.
	// Strictly gated on next.CircuitBrokenByPlugin && !in.Schedulable so manually disabled accounts
	// are NEVER auto-enabled by this controller.
	if next.CircuitBrokenByPlugin && !in.Schedulable {
		return c.applyCircuitBreakHoldOrRecovery(next, reasons)
	}

	// 3a. Evaluate active canary window if this account is currently probing.
	if prev.CanaryStartedAt != nil {
		return c.applyActiveCanary(next, reasons)
	}

	// 3a-explore. Evaluate active Cold-Start Exploration window for unprobed accounts.
	if prev.ExploreStartedAt != nil {
		return c.applyActiveExplore(next, reasons)
	}

	// 3a-bis. Confirmed Severe TTFT Avg Circuit Breaker (multi-tick anti-jitter + group blast-radius cap).
	out, next, cbConfirmProgress, cbConfirmCanaryLabel, handled := c.evalTTFTCircuitBreak(next, &reasons)
	if handled {
		return out, next
	}

	// 3b. Check if a clean quarantined/tail idle account should START a bounded Canary window.
	if out, nextAfter, started := c.tryStartCanary(next, reasons); started {
		return out, nextAfter
	}

	// 3c. Bounded Cold-Start Exploration for clean unprobed IDLE accounts starved behind a group primary.
	if out, nextAfter, started := c.tryStartExplore(next, reasons); started {
		return out, nextAfter
	}

	// 4. Missing active-dimension data hold (evaluated strictly after DEAD isolation, Canary, & Exploration).
	if out, nextAfter, held := c.evalMissingDataHold(next, &reasons); held {
		return out, nextAfter
	}

	// 5-8. Stability check, minimum hold cooldown, asymmetric dwell confirmation, and clean tier transition.
	return c.applyDwellAndTransition(next, reasons, cbConfirmProgress, cbConfirmCanaryLabel)
}

func newV2ControlCtx(
	in V2ControlInput,
	prev AccountScoringState,
	cfg telemetry.ScoringConfig,
	now time.Time,
) v2ControlCtx {
	nowUTC := now.UTC()
	v2 := cfg.EffectiveV2()
	if in.EffectiveTTFTCBEnabled != nil {
		v2.TTFTCircuitBreakEnabled = in.EffectiveTTFTCBEnabled
	}
	if in.EffectiveTTFTCBDisableSched != nil {
		v2.TTFTCircuitBreakDisableSchedulable = in.EffectiveTTFTCBDisableSched
	}
	if in.EffectiveTTFTCBAvgMs > 0 {
		v2.TTFTCircuitBreakAvgMs = in.EffectiveTTFTCBAvgMs
	}
	tiers := v2.Tiers

	targetP := clampInt(in.Assignment.TargetPriority, 1, 1000)
	currP := in.CurrentPriority
	if currP <= 0 {
		if prev.LastProjectedPriority > 0 {
			currP = prev.LastProjectedPriority
		} else {
			currP = targetP
		}
	}
	currP = clampInt(currP, 1, 1000)

	statusNorm := strings.ToLower(strings.TrimSpace(in.AccountRuntimeStatus))

	authLockMin := v2.AuthLockMinutes
	if authLockMin < 0 {
		authLockMin = 120
	}
	authLocked := in.Eval.Health.ConfirmedAuthDead ||
		(prev.LastAuthErrorAt != nil && nowUTC.Sub(prev.LastAuthErrorAt.UTC()) < time.Duration(authLockMin)*time.Minute)

	runtimeCleanBase := (statusNorm == "" || statusNorm == "active") &&
		!in.IsRateLimitedNow &&
		!in.IsOverloadedNow &&
		!in.IsTempUnschedNow &&
		!in.Eval.Health.IsFatal &&
		!authLocked &&
		!in.Eval.Health.IsBalanceExhausted &&
		!in.Eval.Health.ProbeAllFailed

	canaryDur := positiveDurationMinutes(v2.CanaryDurationMinutes, 15)
	quarantineWait := positiveDurationMinutes(v2.QuarantineWaitMinutes, 30)
	backoffBase := positiveDurationMinutes(v2.CanaryBackoffBaseMinutes, 30)
	cbHoldBase := positiveDurationMinutes(v2.TTFTCircuitBreakMinutes, 60)

	return v2ControlCtx{anti: cfg.EffectiveAntiNoiseV2(),
		in:               in,
		prev:             prev,
		v2:               v2,
		tiers:            tiers,
		nowUTC:           nowUTC,
		currP:            currP,
		targetP:          targetP,
		targetTier:       in.Assignment.Tier,
		statusNorm:       statusNorm,
		runtimeCleanBase: runtimeCleanBase,
		runtimeClean:     runtimeCleanBase && in.Schedulable,
		canaryEnabled:    v2.EffectiveCanaryEnabled(),
		canaryDur:        canaryDur,
		quarantineWait:   quarantineWait,
		backoffBase:      backoffBase,
		cbHoldBase:       cbHoldBase,
		canaryP:          computeV2CanaryPriority(tiers, in.Assignment.GroupBestHealthyPri),
	}
}

// computeV2CanaryPriority computes a conservative group-relative Canary priority that is ALWAYS
// strictly behind ALL healthy tiers (T1 Primary, T2 Secondary, and T3 Standby).
// Default tiers (50/200) -> canaryP = 150 (strictly inside (50, 200)).
func computeV2CanaryPriority(tiers telemetry.V2TierPrioritiesCfg, groupBestHealthyPri int) int {
	canaryFloor := tiers.Standby + 1
	if groupBestHealthyPri >= canaryFloor {
		canaryFloor = groupBestHealthyPri + 1
	}
	canaryCeil := tiers.Degraded - 1
	canaryP := tiers.Degraded - 50
	if canaryP < canaryFloor {
		canaryP = canaryFloor
	}
	if canaryP > canaryCeil {
		canaryP = canaryCeil
	}
	if canaryCeil < canaryFloor {
		// Degenerate tight custom tiers (e.g. Standby=50, Degraded=51): stay safely at Degraded-1 or Standby.
		canaryP = clampInt(tiers.Standby, tiers.Secondary, tiers.Degraded)
	}
	return canaryP
}

func positiveDurationMinutes(mins, defaultMins int) time.Duration {
	if mins <= 0 {
		mins = defaultMins
	}
	return time.Duration(mins) * time.Minute
}

func cappedExpBackoff(base time.Duration, exp int, maxDur time.Duration) time.Duration {
	mult := 1.0
	if exp > 0 {
		mult = math.Pow(2, float64(exp))
	}
	d := time.Duration(float64(base) * mult)
	if d > maxDur {
		return maxDur
	}
	return d
}

func clearCircuitBreakFields(st *AccountScoringState) {
	st.CircuitBrokenByPlugin = false
	st.CircuitBrokenAt = nil
	st.CircuitBreakResumeAt = nil
	st.CircuitBreakReason = ""
	st.CanaryFromCircuitBreak = false
}

// syncV2DemotedSince updates DemotedSince for priority >= quarantineP and backfills from
// LastAppliedAt / LastPriorityChangeAt when an already-applied quarantined account lacks DemotedSince.
func syncV2DemotedSince(st *AccountScoringState, prev AccountScoringState, priority, quarantineP int, now time.Time) {
	hystUpdateDemotedTracking(st, priority, quarantineP, now)
	if st.DemotedSince != nil && prev.DemotedSince == nil &&
		prev.LastAppliedPriority != nil && *prev.LastAppliedPriority == priority {
		if prev.LastAppliedAt != nil && prev.LastAppliedAt.Before(now) {
			t := prev.LastAppliedAt.UTC()
			st.DemotedSince = &t
		} else if prev.LastPriorityChangeAt != nil && prev.LastPriorityChangeAt.Before(now) {
			t := prev.LastPriorityChangeAt.UTC()
			st.DemotedSince = &t
		}
	}
}

// evalProbeWindow evaluates traffic progress and severe TTFT failure signals shared by both
// active Canary recovery and active Cold-Start Exploration windows.
func (c *v2ControlCtx) evalProbeWindow(startedAt time.Time, baseSucc, baseHardErrs int64) v2ProbeWindowCheck {
	in := c.in
	elapsed := c.nowUTC.Sub(startedAt.UTC())

	newSucc := in.LongWindowSuccesses - baseSucc
	if newSucc < 0 {
		newSucc = in.ShortWindowSuccesses
	}
	if in.ShortWindowSuccesses > newSucc {
		newSucc = in.ShortWindowSuccesses
	}

	newHardErrs := in.LongWindowHardErrors - baseHardErrs
	if newHardErrs < 0 {
		newHardErrs = in.ShortWindowHardErrors
	}
	if in.BurstHardErrors > newHardErrs {
		newHardErrs = in.BurstHardErrors
	}

	ttftCBActive := in.TTFTEnabled && c.v2.EffectiveTTFTCircuitBreakEnabled() && c.v2.TTFTCircuitBreakAvgMs > 0
	ttftThreshMs := c.v2.TTFTCircuitBreakAvgMs
	shortTTFTAbove := ttftCBActive && in.ShortWindowTTFTSamples > 0 && in.ShortWindowTTFTAvgMs != nil && *in.ShortWindowTTFTAvgMs >= ttftThreshMs
	burstTTFTAbove := ttftCBActive && in.BurstTTFTSamples > 0 && in.BurstTTFTAvgMs != nil && *in.BurstTTFTAvgMs >= ttftThreshMs
	// Anti-outlier re-break: require >= 2 individual slow requests (or fallback to >= 2 samples when
	// slow count isn't populated on extreme avg >= 1.5x threshold), or >= 1 extreme >= 2x threshold stall.
	extreme15x := int(math.Round(float64(ttftThreshMs) * 1.5))
	shortMultiSlow := in.ShortWindowTTFTSlowCount >= 2 ||
		(in.ShortWindowTTFTSlowCount == 0 && in.ShortWindowTTFTSamples >= 2 && in.ShortWindowTTFTAvgMs != nil && *in.ShortWindowTTFTAvgMs >= extreme15x)
	burstMultiSlow := in.BurstTTFTSlowCount >= 2 ||
		(in.BurstTTFTSlowCount == 0 && in.BurstTTFTSamples >= 2 && in.BurstTTFTAvgMs != nil && *in.BurstTTFTAvgMs >= extreme15x)
	ttftFailed := in.Eval.Health.SevereTTFTCircuitBreak ||
		(shortTTFTAbove && shortMultiSlow) ||
		(burstTTFTAbove && burstMultiSlow) ||
		(ttftCBActive && in.ShortWindowTTFTSamples >= 1 && in.ShortWindowTTFTAvgMs != nil && *in.ShortWindowTTFTAvgMs >= ttftThreshMs*2) ||
		(ttftCBActive && in.BurstTTFTSamples >= 1 && in.BurstTTFTAvgMs != nil && *in.BurstTTFTAvgMs >= ttftThreshMs*2)

	return v2ProbeWindowCheck{
		elapsed:        elapsed,
		newSucc:        newSucc,
		newHardErrs:    newHardErrs,
		shortTTFTAbove: shortTTFTAbove,
		burstTTFTAbove: burstTTFTAbove,
		ttftFailed:     ttftFailed,
	}
}

func (c *v2ControlCtx) applyManualDrained(next AccountScoringState) (V2ControlOutput, AccountScoringState) {
	out, next := c.applyPinned(next)
	out.Hysteresis.PriorityAction = PriorityActionKeep
	out.Hysteresis.HysteresisStatus = HysteresisStable
	out.Hysteresis.Reasons = []string{"manual_drained"}
	return out, next
}

func (c *v2ControlCtx) applyPinned(next AccountScoringState) (V2ControlOutput, AccountScoringState) {
	clearCircuitBreakFields(&next)
	next.CircuitBreakFailCount = 0
	next.LastProjectedPriority = c.currP
	next.PendingDwellTicks = 0
	next.PendingTTFTCircuitBreakTicks = 0
	next.ExploreStartedAt = nil
	next.ExploreBaselineSucc = 0
	next.ExploreBaselineHardErrs = 0
	next.CanaryStartedAt = nil
	next.CanaryFromCircuitBreak = false
	next.CanaryBaselineSucc = 0
	next.CanaryBaselineHardErrs = 0
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority: c.currP,
			TargetPriorityRaw: c.targetP,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionPinned,
			HysteresisStatus:  HysteresisPinned,
			Changed:           false,
			Reasons:           []string{"pinned_account"},
		},
	}, next
}

func (c *v2ControlCtx) applyDeadIsolation(next AccountScoringState, reasons []string) (V2ControlOutput, AccountScoringState) {
	changedAt := c.nowUTC
	appliedScore := c.in.Eval.Eval.DynamicScore
	next.AssignedTier = TierDead
	next.LastProjectedPriority = c.targetP
	next.LastPriorityChangeAt = &changedAt
	next.LastAppliedScore = &appliedScore
	next.PendingDwellTicks = 0
	next.PendingTTFTCircuitBreakTicks = 0
	next.PendingTargetTier = ""
	next.PendingTargetPrio = 0
	next.ExploreStartedAt = nil
	next.CanaryStartedAt = nil
	next.ProbeTriggeredAt = nil
	clearCircuitBreakFields(&next)
	hystUpdateDemotedTracking(&next, c.targetP, c.tiers.Quarantine, c.nowUTC)

	reasons = append(reasons, "v2_dead_immediate_isolation")
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority: c.targetP,
			TargetPriorityRaw: c.targetP,
			PriorityDelta:     c.targetP - c.currP,
			PriorityDirection: "demote",
			PriorityAction:    PriorityActionDemote,
			HysteresisStatus:  HysteresisEmergencyBypass,
			Changed:           true,
			Reasons:           reasons,
		},
	}, next
}

func (c *v2ControlCtx) applyCircuitBreakHoldOrRecovery(next AccountScoringState, reasons []string) (V2ControlOutput, AccountScoringState) {
	resumeAt := c.nowUTC
	if c.prev.CircuitBreakResumeAt != nil {
		resumeAt = c.prev.CircuitBreakResumeAt.UTC()
	} else if c.prev.CircuitBrokenAt != nil {
		resumeAt = c.prev.CircuitBrokenAt.UTC().Add(c.cbHoldBase)
	}

	next.HealthState = HealthStateQuarantined
	next.AssignedTier = TierQuarantine
	next.PendingDwellTicks = 0
	next.PendingTTFTCircuitBreakTicks = 0
	next.PendingTargetTier = ""
	next.PendingTargetPrio = 0
	next.ExploreStartedAt = nil

	if !c.runtimeCleanBase {
		next.LastProjectedPriority = c.currP
		reasons = append(reasons, "ttft_circuit_break_recovery_blocked_runtime")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.currP,
				TargetPriorityRaw: c.tiers.Quarantine,
				PriorityDelta:     0,
				PriorityDirection: "unchanged",
				PriorityAction:    PriorityActionKeep,
				HysteresisStatus:  HysteresisCircuitBroken,
				Changed:           false,
				Reasons:           reasons,
			},
			CanaryState: "circuit_break_blocked",
		}, next
	}

	// Hold inside isolation window (default 60 minutes).
	if c.nowUTC.Before(resumeAt) {
		remDur := resumeAt.Sub(c.nowUTC)
		remSec := maxInt64(1, int64(math.Ceil(remDur.Seconds())))
		remMin := maxInt(1, int(math.Ceil(remDur.Minutes())))
		// Keep priority anchored at >= T5 Quarantine during hold.
		projP := c.currP
		changed := false
		action := PriorityActionKeep
		dir := "unchanged"
		if c.currP < c.tiers.Quarantine {
			projP = c.tiers.Quarantine
			changed = true
			action = PriorityActionCircuitBreak
			dir = "demote"
		}
		next.LastProjectedPriority = projP
		reasons = append(reasons, "ttft_circuit_break_holding")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority:    projP,
				TargetPriorityRaw:    c.tiers.Quarantine,
				PriorityDelta:        projP - c.currP,
				PriorityDirection:    dir,
				PriorityAction:       action,
				HysteresisStatus:     HysteresisCircuitBroken,
				CooldownRemainingSec: remSec,
				Changed:              changed,
				Reasons:              reasons,
			},
			CanaryState: fmt.Sprintf("circuit_break (%dm left)", remMin),
		}, next
	}

	// Hold period elapsed -> Stage 1 of gradual recovery!
	if !c.canaryEnabled {
		// When canary probing is disabled, re-enable smoothly at T4 Degraded so it climbs via dwell + MinHold.
		reEnable := true
		ts := c.nowUTC
		appliedScore := c.in.Eval.Eval.DynamicScore
		clearCircuitBreakFields(&next)
		next.AssignedTier = TierDegraded
		next.HealthState = HealthStateDegraded
		next.LastProjectedPriority = c.tiers.Degraded
		next.LastPriorityChangeAt = &ts
		next.LastAppliedScore = &appliedScore
		reasons = append(reasons, "v2_circuit_break_gradual_recovery_degraded")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.tiers.Degraded,
				TargetPriorityRaw: c.tiers.Degraded,
				PriorityDelta:     c.tiers.Degraded - c.currP,
				PriorityDirection: v2Direction(c.tiers.Degraded - c.currP),
				PriorityAction:    PriorityActionProbeRecover,
				HysteresisStatus:  HysteresisStarvationProbe,
				Changed:           true,
				TargetSchedulable: &reEnable,
				Reasons:           reasons,
			},
			CanaryState: "recovering_degraded",
		}, next
	}

	groupHasSlot := inherited(c.in.GroupHasCanarySlot, c.in.GroupCanariesActive < c.v2.MaxCanariesPerGroup)
	hasBudget := c.in.ProbeBudgetRemaining > 0
	if groupHasSlot && hasBudget {
		reEnable := true
		ts := c.nowUTC
		appliedScore := c.in.Eval.Eval.DynamicScore
		clearCircuitBreakFields(&next)
		next.CanaryFromCircuitBreak = true
		next.CanaryStartedAt = &ts
		next.ProbeTriggeredAt = &ts
		next.LastProbeRecommended = &ts
		next.CanaryBaselineSucc = c.in.LongWindowSuccesses
		next.CanaryBaselineHardErrs = c.in.LongWindowHardErrors
		next.LastPriorityChangeAt = &ts
		next.LastAppliedScore = &appliedScore
		next.LastProjectedPriority = c.canaryP
		next.AssignedTier = TierDegraded
		next.PendingDwellTicks = 0
		reasons = append(reasons, "v2_circuit_break_gradual_recovery_canary")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority:   c.canaryP,
				TargetPriorityRaw:   c.canaryP,
				PriorityDelta:       c.canaryP - c.currP,
				PriorityDirection:   v2Direction(c.canaryP - c.currP),
				PriorityAction:      PriorityActionProbeRecover,
				HysteresisStatus:    HysteresisStarvationProbe,
				Changed:             true,
				TargetSchedulable:   &reEnable,
				ProbeRecommended:    true,
				ProbeReason:         "v2_circuit_break_gradual_recovery_canary",
				ConsumedProbeBudget: true,
				Reasons:             reasons,
			},
			CanaryState:  "recovering_from_cb",
			ConsumedSlot: true,
		}, next
	}

	// Wait cleanly for group canary slot / probe budget to open up.
	next.LastProjectedPriority = c.currP
	reasons = append(reasons, "ttft_circuit_break_waiting_canary_slot")
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority: c.currP,
			TargetPriorityRaw: c.tiers.Quarantine,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisCircuitBroken,
			Changed:           false,
			Reasons:           reasons,
		},
		CanaryState: "circuit_break (waiting slot)",
	}, next
}

func (c *v2ControlCtx) applyActiveCanary(next AccountScoringState, reasons []string) (V2ControlOutput, AccountScoringState) {
	in := c.in
	chk := c.evalProbeWindow(*c.prev.CanaryStartedAt, c.prev.CanaryBaselineSucc, c.prev.CanaryBaselineHardErrs)
	next.PendingTTFTCircuitBreakTicks = 0

	switch {
	case !c.canaryEnabled || !c.runtimeClean || chk.newHardErrs >= 1 || in.ShortWindowHardErrors >= 1 || in.BurstHardErrors >= 1 || chk.ttftFailed:
		// Instant Canary abort on ANY fresh hard error or severe TTFT breach.
		// When recovering from a TTFT circuit break (or failing due to TTFT), immediately
		// re-trip schedulable=false + T5 Quarantine with exponential hold backoff (1h -> 2h -> 4h -> max 6h),
		// strictly obeying both last-in-group and max-group-disable-pct blast-radius caps.
		if (c.prev.CanaryFromCircuitBreak || chk.ttftFailed) &&
			c.v2.EffectiveTTFTCircuitBreakDisableSchedulable() &&
			in.GroupHasOtherSchedulablePeer &&
			!in.GroupCircuitBreakCapExceeded &&
			in.Schedulable &&
			(c.statusNorm == "" || c.statusNorm == "active") {
			cbFails := c.prev.CircuitBreakFailCount + 1
			holdDur := cappedExpBackoff(c.cbHoldBase, cbFails, 6*time.Hour)
			resumeAt := c.nowUTC.Add(holdDur)
			disable := false
			ts := c.nowUTC
			next.CanaryStartedAt = nil
			next.CanaryFromCircuitBreak = false
			next.ProbeTriggeredAt = nil
			next.CanaryFailCount = c.prev.CanaryFailCount + 1
			next.CanaryCooldownUntil = &resumeAt
			next.CircuitBrokenByPlugin = true
			next.CircuitBrokenAt = &ts
			next.CircuitBreakResumeAt = &resumeAt
			next.CircuitBreakFailCount = cbFails
			if chk.ttftFailed {
				next.CircuitBreakReason = "canary_rebreak_severe_ttft"
			} else {
				next.CircuitBreakReason = "canary_rebreak_hard_error"
			}
			next.PendingDwellTicks = 0
			next.AssignedTier = TierQuarantine
			next.HealthState = HealthStateQuarantined
			next.LastProjectedPriority = c.tiers.Quarantine
			next.LastPriorityChangeAt = &ts
			next.DemotedSince = &ts
			reasons = append(reasons, "canary_aborted_circuit_rebreak")
			return V2ControlOutput{
				Hysteresis: HysteresisOutput{
					ProjectedPriority:    c.tiers.Quarantine,
					TargetPriorityRaw:    c.tiers.Quarantine,
					PriorityDelta:        c.tiers.Quarantine - c.currP,
					PriorityDirection:    v2Direction(c.tiers.Quarantine - c.currP),
					PriorityAction:       PriorityActionCircuitBreak,
					HysteresisStatus:     HysteresisCircuitBroken,
					CooldownRemainingSec: int64(holdDur.Seconds()),
					Changed:              true,
					TargetSchedulable:    &disable,
					Reasons:              reasons,
				},
				CanaryState:         "aborted_rebreak",
				DisabledSchedulable: true,
			}, next
		}

		fails := c.prev.CanaryFailCount + 1
		backoff := cappedExpBackoff(c.backoffBase, fails-1, 6*time.Hour)
		cdUntil := c.nowUTC.Add(backoff)
		next.CanaryStartedAt = nil
		next.CanaryFromCircuitBreak = false
		next.ProbeTriggeredAt = nil
		next.CanaryFailCount = fails
		next.CanaryCooldownUntil = &cdUntil
		next.PendingDwellTicks = 0
		next.AssignedTier = TierQuarantine
		next.LastProjectedPriority = c.tiers.Quarantine
		ts := c.nowUTC
		next.LastPriorityChangeAt = &ts
		if chk.ttftFailed {
			reasons = append(reasons, "canary_aborted_ttft_backoff")
		} else {
			reasons = append(reasons, "canary_aborted_backoff")
		}
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.tiers.Quarantine,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     c.tiers.Quarantine - c.currP,
				PriorityDirection: v2Direction(c.tiers.Quarantine - c.currP),
				PriorityAction:    PriorityActionDemote,
				HysteresisStatus:  HysteresisPendingChange,
				Changed:           c.tiers.Quarantine != c.currP,
				Reasons:           reasons,
			},
			CanaryState: "aborted_backoff",
		}, next

	case chk.newSucc >= 3 && in.ShortWindowHardErrors == 0 && !chk.shortTTFTAbove && !chk.burstTTFTAbove:
		// Canary SUCCEEDED with clean errors AND healthy TTFT!
		// Circuit-break recovery strictly graduates ONE step to T3 Standby (P=50) so it climbs
		// gradually through T3 -> T2 -> T1 under dwell confirmation and MinHoldSeconds.
		promoteP := c.tiers.Standby
		promoteTier := TierStandby
		if !c.prev.CanaryFromCircuitBreak && c.targetP < promoteP {
			promoteP = c.targetP
			promoteTier = c.targetTier
		}
		next.CanaryStartedAt = nil
		next.CanaryFromCircuitBreak = false
		next.ProbeTriggeredAt = nil
		next.CanaryFailCount = 0
		next.CircuitBreakFailCount = 0
		next.CanaryCooldownUntil = nil
		next.DemotedSince = nil
		next.PendingDwellTicks = 0
		next.AssignedTier = promoteTier
		next.LastProjectedPriority = promoteP
		ts := c.nowUTC
		appliedScore := in.Eval.Eval.DynamicScore
		next.LastPriorityChangeAt = &ts
		next.LastAppliedScore = &appliedScore
		reasons = append(reasons, "canary_recovery_succeeded")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: promoteP,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     promoteP - c.currP,
				PriorityDirection: v2Direction(promoteP - c.currP),
				PriorityAction:    PriorityActionPromote,
				HysteresisStatus:  HysteresisPendingChange,
				Changed:           promoteP != c.currP,
				Reasons:           reasons,
			},
			CanaryState: "recovered",
		}, next

	case chk.elapsed >= c.canaryDur:
		if c.prev.CanaryFromCircuitBreak {
			// Clean 15m post-circuit-break Canary with 0 errors and 0 TTFT breaches:
			// release Canary slot and step gently to T4 Degraded so it graduates via MinHold + dwell.
			// Preserve CircuitBreakFailCount until real healthy traffic proves recovery.
			next.CanaryStartedAt = nil
			next.CanaryFromCircuitBreak = false
			next.ProbeTriggeredAt = nil
			next.PendingDwellTicks = 0
			next.AssignedTier = TierDegraded
			next.LastProjectedPriority = c.tiers.Degraded
			ts := c.nowUTC
			next.LastPriorityChangeAt = &ts
			reasons = append(reasons, "canary_cb_idle_step_to_degraded")
			return V2ControlOutput{
				Hysteresis: HysteresisOutput{
					ProjectedPriority: c.tiers.Degraded,
					TargetPriorityRaw: c.tiers.Degraded,
					PriorityDelta:     c.tiers.Degraded - c.currP,
					PriorityDirection: v2Direction(c.tiers.Degraded - c.currP),
					PriorityAction:    v2ActionForDelta(c.tiers.Degraded - c.currP),
					HysteresisStatus:  HysteresisPendingChange,
					Changed:           c.tiers.Degraded != c.currP,
					Reasons:           reasons,
				},
				CanaryState: "graduated_degraded_idle",
			}, next
		}
		// Bounded canary window expired without enough traffic -> cleanly vacate canary slot, never squat!
		cdUntil := c.nowUTC.Add(2 * time.Hour)
		next.CanaryStartedAt = nil
		next.ProbeTriggeredAt = nil
		next.CanaryCooldownUntil = &cdUntil
		next.PendingDwellTicks = 0
		next.AssignedTier = TierQuarantine
		next.LastProjectedPriority = c.tiers.Quarantine
		ts := c.nowUTC
		next.LastPriorityChangeAt = &ts
		reasons = append(reasons, "canary_window_expired_idle")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.tiers.Quarantine,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     c.tiers.Quarantine - c.currP,
				PriorityDirection: v2Direction(c.tiers.Quarantine - c.currP),
				PriorityAction:    PriorityActionDemote,
				HysteresisStatus:  HysteresisPendingChange,
				Changed:           c.tiers.Quarantine != c.currP,
				ProbeRecommended:  true,
				ProbeReason:       "canary_window_idle_probe_needed",
				Reasons:           reasons,
			},
			CanaryState: "expired_idle",
		}, next

	default:
		// Hold canary slot while observing traffic (within bounded canaryDur).
		next.LastProjectedPriority = c.currP
		remMin := maxInt(1, int(math.Ceil((c.canaryDur - chk.elapsed).Minutes())))
		reasons = append(reasons, "canary_probing_active")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.currP,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     0,
				PriorityDirection: "unchanged",
				PriorityAction:    PriorityActionKeep,
				HysteresisStatus:  HysteresisCanaryProbing,
				Changed:           false,
				Reasons:           reasons,
			},
			CanaryState:  fmt.Sprintf("active (%dm left)", remMin),
			ConsumedSlot: true,
		}, next
	}
}

func (c *v2ControlCtx) applyActiveExplore(next AccountScoringState, reasons []string) (V2ControlOutput, AccountScoringState) {
	in := c.in
	exploreEnabled := !in.ZeroTrafficProbeDamped && !in.ModelTearingBlocked && in.AllowColdStartExplore && c.v2.EffectiveColdStartExploreEnabled()
	exploreDur := positiveDurationMinutes(c.v2.ExploreDurationMinutes, 10)
	exploreCooldown := positiveDurationMinutes(c.v2.ExploreCooldownMinutes, 120)
	exploreMinSamp := int64(positiveIntOrDefault(c.v2.ExploreMinSamples, 2))

	chk := c.evalProbeWindow(*c.prev.ExploreStartedAt, c.prev.ExploreBaselineSucc, c.prev.ExploreBaselineHardErrs)
	next.PendingTTFTCircuitBreakTicks = 0
	good := hasValidProvenGoodMemory(c.prev, c.anti, c.nowUTC)
	next.ExploreExtended = false
	if good && c.anti.EffectiveExploreIdleExtensionEnabled() && chk.elapsed >= exploreDur && chk.elapsed < min(20*time.Minute, exploreDur+10*time.Minute) {
		exploreDur = min(20*time.Minute, exploreDur+10*time.Minute)
		next.ExploreExtended = true
	}

	switch {
	case !exploreEnabled || !c.runtimeClean || chk.newHardErrs >= 1 || in.ShortWindowHardErrors >= 1 || in.BurstHardErrors >= 1 || chk.ttftFailed:
		clearProvenGood(&next)
		next.ExploreExtended = false
		fails := c.prev.ExploreFailCount + 1
		backoff := cappedExpBackoff(exploreCooldown, fails-1, 6*time.Hour)
		ts := c.nowUTC
		cdUntil := c.nowUTC.Add(backoff)
		abortP := c.tiers.Degraded
		abortTier := TierDegraded
		if c.targetP > abortP {
			abortP = c.targetP
			abortTier = c.targetTier
		}
		next.ExploreStartedAt = nil
		next.ExploreCooldownUntil = &cdUntil
		next.LastExploredAt = &ts
		next.ExploreFailCount = fails
		next.ExploreBaselineSucc = 0
		next.ExploreBaselineHardErrs = 0
		next.ProbeTriggeredAt = nil
		next.PendingDwellTicks = 0
		next.AssignedTier = abortTier
		next.LastProjectedPriority = abortP
		if abortP != c.currP {
			next.LastPriorityChangeAt = &ts
		}
		if chk.ttftFailed {
			reasons = append(reasons, "v2_cold_start_explore_aborted_ttft")
		} else {
			reasons = append(reasons, "v2_cold_start_explore_aborted_backoff")
		}
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: abortP,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     abortP - c.currP,
				PriorityDirection: v2Direction(abortP - c.currP),
				PriorityAction:    v2ActionForDelta(abortP - c.currP),
				HysteresisStatus:  HysteresisPendingChange,
				Changed:           abortP != c.currP,
				Reasons:           reasons,
			},
			CanaryState: "explore_aborted",
		}, next

	case (chk.newSucc >= exploreMinSamp || in.Eval.Health.IsProven) && in.ShortWindowHardErrors == 0 && !chk.ttftFailed:
		next.ExploreExtended = false
		// Exploration succeeded: graduate immediately into freshly evaluated real tier!
		ts := c.nowUTC
		appliedScore := in.Eval.Eval.DynamicScore
		gradP := c.targetP
		gradTier := c.targetTier
		next.ExploreStartedAt = nil
		next.ExploreCooldownUntil = nil
		next.LastExploredAt = &ts
		next.ExploreFailCount = 0
		next.ExploreBaselineSucc = 0
		next.ExploreBaselineHardErrs = 0
		next.ProbeTriggeredAt = nil
		next.PendingDwellTicks = 0
		next.AssignedTier = gradTier
		next.LastProjectedPriority = gradP
		next.LastAppliedScore = &appliedScore
		changed := gradP != c.currP
		hStatus := HysteresisStable
		if changed {
			next.LastPriorityChangeAt = &ts
			hStatus = HysteresisPendingChange
		}
		reasons = append(reasons, "v2_cold_start_explore_graduated")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: gradP,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     gradP - c.currP,
				PriorityDirection: v2Direction(gradP - c.currP),
				PriorityAction:    v2ActionForDelta(gradP - c.currP),
				HysteresisStatus:  hStatus,
				Changed:           changed,
				Reasons:           reasons,
			},
			CanaryState: "explore_graduated",
		}, next

	case chk.elapsed >= exploreDur:
		// Bounded window expired without enough traffic -> release slot cleanly to T3 Standby.
		ts := c.nowUTC
		if good {
			exploreCooldown = positiveDurationMinutes(c.anti.ExploreIdleCooldownMinutes, 45)
		}
		cdUntil := c.nowUTC.Add(exploreCooldown)
		next.ExploreStartedAt = nil
		next.ExploreCooldownUntil = &cdUntil
		next.LastExploredAt = &ts
		next.ExploreBaselineSucc = 0
		next.ExploreBaselineHardErrs = 0
		next.ProbeTriggeredAt = nil
		next.PendingDwellTicks = 0
		next.AssignedTier = TierStandby
		next.LastProjectedPriority = c.tiers.Standby
		if c.tiers.Standby != c.currP {
			next.LastPriorityChangeAt = &ts
		}
		reasons = append(reasons, "v2_cold_start_explore_expired_idle")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.tiers.Standby,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     c.tiers.Standby - c.currP,
				PriorityDirection: v2Direction(c.tiers.Standby - c.currP),
				PriorityAction:    v2ActionForDelta(c.tiers.Standby - c.currP),
				HysteresisStatus:  HysteresisPendingChange,
				Changed:           c.tiers.Standby != c.currP,
				Reasons:           reasons,
			},
			CanaryState: "explore_expired_idle",
		}, next

	default:
		next.LastProjectedPriority = c.currP
		remMin := maxInt(1, int(math.Ceil((exploreDur - chk.elapsed).Minutes())))
		if next.ExploreExtended {
			reasons = append(reasons, GuardTagProvenGoodExploreExtend)
		}
		reasons = append(reasons, "v2_cold_start_explore_active")
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.currP,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     0,
				PriorityDirection: "unchanged",
				PriorityAction:    PriorityActionKeep,
				HysteresisStatus:  HysteresisCanaryProbing,
				Changed:           false,
				Reasons:           reasons,
			},
			CanaryState:  fmt.Sprintf("exploring (%dm left)", remMin),
			ConsumedSlot: true,
		}, next
	}
}

func (c *v2ControlCtx) evalTTFTCircuitBreak(
	next AccountScoringState,
	reasons *[]string,
) (out V2ControlOutput, updated AccountScoringState, cbConfirmProgress, cbConfirmCanaryLabel string, handled bool) {
	in := c.in
	if !in.Eval.Health.SevereTTFTCircuitBreak || (c.statusNorm != "" && c.statusNorm != "active") {
		next.PendingTTFTCircuitBreakTicks = 0
		return V2ControlOutput{}, next, "", "", false
	}

	cbConfirm := positiveIntOrDefault(c.v2.TTFTCircuitBreakConfirmTicks, 3)
	cbTicks := c.prev.PendingTTFTCircuitBreakTicks + 1
	if cbTicks < cbConfirm {
		next.PendingTTFTCircuitBreakTicks = cbTicks
		cbConfirmProgress = fmt.Sprintf("CB %d/%d", cbTicks, cbConfirm)
		cbConfirmCanaryLabel = fmt.Sprintf("confirming_cb (%d/%d)", cbTicks, cbConfirm)
		*reasons = append(*reasons, fmt.Sprintf("ttft_circuit_break_confirming_%d_of_%d", cbTicks, cbConfirm))
		return V2ControlOutput{}, next, cbConfirmProgress, cbConfirmCanaryLabel, false
	}

	holdDur := cappedExpBackoff(c.cbHoldBase, c.prev.CircuitBreakFailCount, 6*time.Hour)
	resumeAt := c.nowUTC.Add(holdDur)
	ts := c.nowUTC
	appliedScore := in.Eval.Eval.DynamicScore

	wantDisable := c.v2.EffectiveTTFTCircuitBreakDisableSchedulable() && in.Schedulable
	disableSched := wantDisable && in.GroupHasOtherSchedulablePeer && !in.GroupCircuitBreakCapExceeded

	var targetSchedPtr *bool
	if disableSched {
		f := false
		targetSchedPtr = &f
		next.CircuitBrokenByPlugin = true
		next.CircuitBrokenAt = &ts
		next.CircuitBreakResumeAt = &resumeAt
		next.CircuitBreakReason = "severe_ttft_avg_circuit_break"
		*reasons = append(*reasons, "v2_ttft_circuit_break_disable_and_t5")
	} else {
		if wantDisable {
			*reasons = append(*reasons, in.GroupCBBlockingReasons...)
		}
		if wantDisable && !in.GroupHasOtherSchedulablePeer {
			*reasons = append(*reasons, "v2_ttft_circuit_break_keep_schedulable_last_in_group")
		} else if wantDisable && in.GroupCircuitBreakCapExceeded {
			*reasons = append(*reasons, "v2_ttft_circuit_break_keep_schedulable_group_cap")
		} else {
			*reasons = append(*reasons, "v2_ttft_circuit_break_t5_only")
		}
		next.CanaryCooldownUntil = &resumeAt
	}

	cbPrio := c.tiers.Quarantine
	next.AssignedTier = TierQuarantine
	next.HealthState = HealthStateQuarantined
	next.LastProjectedPriority = cbPrio
	next.LastPriorityChangeAt = &ts
	next.LastAppliedScore = &appliedScore
	next.PendingDwellTicks = 0
	next.PendingTTFTCircuitBreakTicks = 0
	next.PendingTargetTier = ""
	next.PendingTargetPrio = 0
	next.CanaryStartedAt = nil
	next.CanaryFromCircuitBreak = false
	next.ProbeTriggeredAt = nil
	next.DemotedSince = &ts

	changed := (cbPrio != c.currP) || (targetSchedPtr != nil && *targetSchedPtr != in.Schedulable)
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority:    cbPrio,
			TargetPriorityRaw:    cbPrio,
			PriorityDelta:        cbPrio - c.currP,
			PriorityDirection:    v2Direction(cbPrio - c.currP),
			PriorityAction:       PriorityActionCircuitBreak,
			HysteresisStatus:     HysteresisCircuitBroken,
			CooldownRemainingSec: int64(holdDur.Seconds()),
			Changed:              changed,
			TargetSchedulable:    targetSchedPtr,
			Reasons:              *reasons,
		},
		DwellProgress:       fmt.Sprintf("CB %d/%d", cbConfirm, cbConfirm),
		CanaryState:         fmt.Sprintf("circuit_break (%dm)", int(math.Ceil(holdDur.Minutes()))),
		DisabledSchedulable: disableSched,
	}, next, "", "", true
}

func (c *v2ControlCtx) tryStartCanary(next AccountScoringState, reasons []string) (V2ControlOutput, AccountScoringState, bool) {
	if c.in.ZeroTrafficProbeDamped {
		return V2ControlOutput{}, next, false
	}
	in := c.in
	if !c.canaryEnabled || !c.runtimeClean ||
		in.ShortWindowRequests != 0 || in.ShortWindowHardErrors != 0 || in.BurstHardErrors != 0 ||
		c.currP < c.tiers.Quarantine || c.targetP < c.tiers.Quarantine {
		return V2ControlOutput{}, next, false
	}

	waitedEnough := next.DemotedSince != nil && c.nowUTC.Sub(next.DemotedSince.UTC()) >= c.quarantineWait
	cooldownDone := c.prev.CanaryCooldownUntil == nil || !c.nowUTC.Before(c.prev.CanaryCooldownUntil.UTC())
	groupHasSlot := inherited(in.GroupHasCanarySlot, in.GroupCanariesActive < c.v2.MaxCanariesPerGroup)
	hasBudget := in.ProbeBudgetRemaining > 0

	if !waitedEnough || !cooldownDone || !groupHasSlot || !hasBudget || c.canaryP >= c.currP {
		return V2ControlOutput{}, next, false
	}

	ts := c.nowUTC
	appliedScore := in.Eval.Eval.DynamicScore
	next.CanaryStartedAt = &ts
	next.ProbeTriggeredAt = &ts
	next.LastProbeRecommended = &ts
	next.CanaryBaselineSucc = in.LongWindowSuccesses
	next.CanaryBaselineHardErrs = in.LongWindowHardErrors
	next.LastPriorityChangeAt = &ts
	next.LastAppliedScore = &appliedScore
	next.LastProjectedPriority = c.canaryP
	next.PendingDwellTicks = 0
	reasons = append(reasons, "v2_canary_probe_started")
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority:   c.canaryP,
			TargetPriorityRaw:   c.targetP,
			PriorityDelta:       c.canaryP - c.currP,
			PriorityDirection:   "promote",
			PriorityAction:      PriorityActionProbeRecover,
			HysteresisStatus:    HysteresisStarvationProbe,
			Changed:             true,
			ProbeRecommended:    true,
			ProbeReason:         "v2_canary_probe_started",
			ConsumedProbeBudget: true,
			Reasons:             reasons,
		},
		CanaryState:  "starting",
		ConsumedSlot: true,
	}, next, true
}

func (c *v2ControlCtx) tryStartExplore(next AccountScoringState, reasons []string) (V2ControlOutput, AccountScoringState, bool) {
	in := c.in
	good := hasValidProvenGoodMemory(c.prev, c.anti, c.nowUTC)
	peerP := in.Assignment.GroupBestHealthyPri
	if good {
		peerP = in.Assignment.GroupHighestActivePri
	}
	if in.ModelTearingBlocked || in.ZeroTrafficProbeDamped || !in.AllowColdStartExplore || !c.v2.EffectiveColdStartExploreEnabled() ||
		!c.runtimeClean ||
		in.Eval.Health.State != HealthStateIdle ||
		in.Eval.Health.IsProven ||
		in.Eval.Eval.Breakdown.ProbeAvailable ||
		in.ShortWindowRequests != 0 ||
		in.ShortWindowHardErrors != 0 ||
		in.BurstHardErrors != 0 {
		return V2ControlOutput{}, next, false
	}
	if peerP <= 0 || c.currP <= peerP || c.currP <= c.tiers.Primary {
		// An idle former leader with no faster peer has no evidence for a
		// demotion either. Route it through the existing missing-data hold.
		if good {
			c.in.Eval.Eval.SkipPriorityAdjust = true
		}
		return V2ControlOutput{}, next, false
	}

	cooldownDone := c.prev.ExploreCooldownUntil == nil || !c.nowUTC.Before(c.prev.ExploreCooldownUntil.UTC())
	groupHasSlot := inherited(in.GroupHasCanarySlot, in.GroupCanariesActive < c.v2.MaxCanariesPerGroup)
	hasBudget := in.ProbeBudgetRemaining > 0
	exploreP := clampInt(peerP, c.tiers.Primary, 1000)
	if good {
		reasons = append(reasons, GuardTagProvenGoodExploreAligned)
	}

	if !cooldownDone || !groupHasSlot || !hasBudget || exploreP >= c.currP {
		return V2ControlOutput{}, next, false
	}

	ts := c.nowUTC
	appliedScore := in.Eval.Eval.DynamicScore
	next.ExploreExtended = false
	next.ExploreStartedAt = &ts
	next.LastExploredAt = &ts
	next.ProbeTriggeredAt = &ts
	next.LastProbeRecommended = &ts
	next.ExploreBaselineSucc = in.LongWindowSuccesses
	next.ExploreBaselineHardErrs = in.LongWindowHardErrors
	next.LastPriorityChangeAt = &ts
	next.LastAppliedScore = &appliedScore
	next.LastProjectedPriority = exploreP
	next.PendingDwellTicks = 0
	reasons = append(reasons, "v2_cold_start_explore_started")
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority:   exploreP,
			TargetPriorityRaw:   exploreP,
			PriorityDelta:       exploreP - c.currP,
			PriorityDirection:   "promote",
			PriorityAction:      PriorityActionProbeRecover,
			HysteresisStatus:    HysteresisStarvationProbe,
			Changed:             true,
			ProbeRecommended:    true,
			ProbeReason:         "v2_cold_start_explore_started",
			ConsumedProbeBudget: true,
			Reasons:             reasons,
		},
		CanaryState:  "explore_starting",
		ConsumedSlot: true,
	}, next, true
}

func (c *v2ControlCtx) evalMissingDataHold(next AccountScoringState, reasons *[]string) (V2ControlOutput, AccountScoringState, bool) {
	if !c.in.Eval.Eval.SkipPriorityAdjust {
		return V2ControlOutput{}, next, false
	}
	if c.in.Assignment.ColdStartEqualize && c.runtimeClean {
		if c.currP == c.tiers.Standby {
			next.AssignedTier = TierStandby
			next.LastProjectedPriority = c.currP
			next.PendingDwellTicks = 0
			next.PendingTargetTier = ""
			next.PendingTargetPrio = 0
			return V2ControlOutput{
				Hysteresis: HysteresisOutput{
					ProjectedPriority: c.currP,
					TargetPriorityRaw: c.tiers.Standby,
					PriorityDelta:     0,
					PriorityDirection: "unchanged",
					PriorityAction:    PriorityActionKeep,
					HysteresisStatus:  HysteresisStable,
					Changed:           false,
					Reasons:           []string{"v2_cold_start_equalized"},
				},
			}, next, true
		}
		// Fall through to dwell-stabilized transition into T3 Standby (P=50).
		c.targetP = c.tiers.Standby
		c.targetTier = TierStandby
		*reasons = append(*reasons, "v2_cold_start_equalize")
		return V2ControlOutput{}, next, false
	}

	next.LastProjectedPriority = c.currP
	next.PendingDwellTicks = 0
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority: c.currP,
			TargetPriorityRaw: c.currP,
			PriorityDelta:     0,
			PriorityDirection: "unchanged",
			PriorityAction:    PriorityActionKeep,
			HysteresisStatus:  HysteresisInsufficientData,
			Changed:           false,
			Reasons:           []string{"insufficient_active_dimension_data_hold"},
		},
	}, next, true
}

func (c *v2ControlCtx) applyDwellAndTransition(
	next AccountScoringState,
	reasons []string,
	cbConfirmProgress, cbConfirmCanaryLabel string,
) (V2ControlOutput, AccountScoringState) {
	in := c.in

	// 5. Exact stability check.
	if c.targetP == c.currP {
		next.AssignedTier = c.targetTier
		next.LastProjectedPriority = c.currP
		next.PendingDwellTicks = 0
		next.PendingTargetTier = ""
		next.PendingTargetPrio = 0
		next.ExploreStartedAt = nil
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.currP,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     0,
				PriorityDirection: "unchanged",
				PriorityAction:    PriorityActionKeep,
				HysteresisStatus:  HysteresisStable,
				Changed:           false,
				Reasons:           reasons,
			},
			DwellProgress: cbConfirmProgress,
			CanaryState:   cbConfirmCanaryLabel,
		}, next
	}

	isDemote := c.targetP > c.currP
	isQuarantineDemote := isDemote && c.targetTier == TierQuarantine
	isFastOutageDemote := !in.ZeroTrafficProbeDamped && (isQuarantineDemote || (isDemote && in.Eval.Health.BurstFastDemote))
	if in.ZeroTrafficProbeDamped {
		c.v2.MinHoldSeconds = max(c.v2.MinHoldSeconds, c.anti.ZeroTrafficProbeMinHoldMinutes*60)
	}

	// 6. Minimum Hold Cooldown (fast quarantine & burst outage demotions bypass long hold; normal moves respect MinHoldSeconds).
	if !in.ForceIgnoreCooldown && !isFastOutageDemote && c.v2.MinHoldSeconds > 0 && c.prev.LastPriorityChangeAt != nil {
		cd := time.Duration(c.v2.MinHoldSeconds) * time.Second
		elapsed := c.nowUTC.Sub(c.prev.LastPriorityChangeAt.UTC())
		if elapsed >= 0 && elapsed < cd {
			remSec := maxInt64(1, int64(math.Ceil((cd - elapsed).Seconds())))
			next.PendingTargetTier, next.PendingTargetPrio, next.PendingDwellTicks = "", 0, 0
			reasons = append(reasons, "cooldown_active")
			next.LastProjectedPriority = c.currP
			return V2ControlOutput{
				Hysteresis: HysteresisOutput{
					ProjectedPriority:    c.currP,
					TargetPriorityRaw:    c.targetP,
					PriorityDelta:        0,
					PriorityDirection:    "unchanged",
					PriorityAction:       PriorityActionKeep,
					HysteresisStatus:     HysteresisCooldown,
					CooldownRemainingSec: remSec,
					Changed:              false,
					Reasons:              reasons,
				},
			}, next
		}
	}

	// 7. Asymmetric Dwell-Time Confirmation (prevents transient jitter & single-tick ping-pong;
	// fast quarantine and active user-visible hard-error bursts bypass dwell to stop user errors in 1 tick).
	reqTicks := c.v2.PromoteConfirmTicks
	if isDemote {
		reqTicks = c.v2.DemoteConfirmTicks
	}
	cacheOnly := c.currP == c.tiers.Primary && c.targetTier == TierSecondary && c.targetP == c.tiers.Secondary &&
		c.runtimeClean && !c.prev.CircuitBrokenByPlugin && in.ShortWindowHardErrors == 0 && in.BurstHardErrors == 0 &&
		v2CacheOnlyHealthy(in.Eval) && cacheOnlyDemotion(in.Assignment.TierReasons)
	if cacheOnly {
		reqTicks = max(6, reqTicks)
	}
	if isFastOutageDemote {
		reqTicks = 1
	}
	if in.ZeroTrafficProbeDamped {
		reqTicks = max(reqTicks, c.anti.ZeroTrafficProbeConfirmTicks)
	}
	if reqTicks < 1 {
		reqTicks = 1
	}

	dwell := 1
	if c.prev.PendingCacheOnly == cacheOnly && c.prev.PendingTargetTier == c.targetTier && c.prev.PendingTargetPrio == c.targetP {
		dwell = c.prev.PendingDwellTicks + 1
	}

	if !in.BypassDwell && dwell < reqTicks {
		next.LastProjectedPriority = c.currP
		next.PendingTargetTier = c.targetTier
		next.PendingTargetPrio = c.targetP
		next.PendingDwellTicks = dwell
		next.PendingCacheOnly = cacheOnly
		progress := fmt.Sprintf("%d/%d", dwell, reqTicks)
		if isDemote {
			reasons = append(reasons, "dwell_confirming_demote_"+progress)
		} else {
			reasons = append(reasons, "dwell_confirming_promote_"+progress)
		}
		return V2ControlOutput{
			Hysteresis: HysteresisOutput{
				ProjectedPriority: c.currP,
				TargetPriorityRaw: c.targetP,
				PriorityDelta:     0,
				PriorityDirection: "unchanged",
				PriorityAction:    PriorityActionKeep,
				HysteresisStatus:  HysteresisDwellConfirming,
				Changed:           false,
				Reasons:           reasons,
			},
			DwellProgress: progress,
		}, next
	}

	if !in.BypassDwell && reqTicks > 1 {
		reasons = append(reasons, GuardTagDwellConfirmed)
	}
	// 8. Direct Clean Discrete Tier Transition!
	direction := "promote"
	action := PriorityActionPromote
	if isDemote {
		direction = "demote"
		action = PriorityActionDemote
	}

	changedAt := c.nowUTC
	appliedScore := in.Eval.Eval.DynamicScore
	next.AssignedTier = c.targetTier
	next.LastProjectedPriority = c.targetP
	next.LastPriorityChangeAt = &changedAt
	next.LastAppliedScore = &appliedScore
	next.PendingDwellTicks = 0
	next.PendingTargetTier = ""
	next.PendingTargetPrio = 0
	if isDemote && c.targetP >= c.tiers.Quarantine && in.ShortWindowRequests > 0 {
		ts := c.nowUTC
		next.DemotedSince = &ts
	} else {
		hystUpdateDemotedTracking(&next, c.targetP, c.tiers.Quarantine, c.nowUTC)
	}

	reasons = append(reasons, fmt.Sprintf("v2_tier_%s", strings.ToLower(c.targetTier)))
	dwellOut := fmt.Sprintf("%d/%d", reqTicks, reqTicks)
	if cbConfirmProgress != "" {
		dwellOut = cbConfirmProgress
	}
	return V2ControlOutput{
		Hysteresis: HysteresisOutput{
			ProjectedPriority: c.targetP,
			TargetPriorityRaw: c.targetP,
			PriorityDelta:     c.targetP - c.currP,
			PriorityDirection: direction,
			PriorityAction:    action,
			HysteresisStatus:  HysteresisPendingChange,
			Changed:           c.targetP != c.currP,
			Reasons:           reasons,
		},
		DwellProgress: dwellOut,
		CanaryState:   cbConfirmCanaryLabel,
	}, next
}

func v2Direction(delta int) string {
	if delta < 0 {
		return "promote"
	}
	if delta > 0 {
		return "demote"
	}
	return "unchanged"
}

func v2ActionForDelta(delta int) string {
	if delta < 0 {
		return PriorityActionPromote
	}
	if delta > 0 {
		return PriorityActionDemote
	}
	return PriorityActionKeep
}

func cacheOnlyDemotion(reasons []string) bool {
	found := false
	for _, r := range reasons {
		switch r {
		case "t1_shortboard_cache_rate":
			found = true
		case "v2_pool_rank_t2":
		default:
			return false
		}
	}
	return found
}
