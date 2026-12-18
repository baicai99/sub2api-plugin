package scoring

import (
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestApplyHysteresis_PinnedDeadbandCooldownAndAsymmetricStepClamp(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	// 1. Pinned account is completely untouched even on severe drop.
	outPinned, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            1,
		CurrentPriority:      5,
		TargetPriorityRaw:    1000,
		DynamicScore:         0,
		IsFatal:              true,
		IsPinned:             true,
		AccountRuntimeStatus: "error",
	}, AccountScoringState{}, cfg, now)
	if outPinned.ProjectedPriority != 5 || outPinned.Changed || outPinned.HysteresisStatus != HysteresisPinned || outPinned.PriorityAction != PriorityActionPinned {
		t.Fatalf("pinned account must not change, got %+v", outPinned)
	}

	// 2. Deadband suppresses priority delta < MinPriorityDelta (5).
	outDeadbandP, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            2,
		CurrentPriority:      15,
		TargetPriorityRaw:    19, // delta 4 < 5
		DynamicScore:         79.0,
		PrevEMAScore:         85.0,
		HasPrevEMA:           true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{LastProjectedPriority: 15}, cfg, now)
	if outDeadbandP.Changed || outDeadbandP.HysteresisStatus != HysteresisDeadband {
		t.Fatalf("delta=4 (<5) should be suppressed by deadband, got %+v", outDeadbandP)
	}

	// 3. Deadband suppresses tiny score jitter (< MinScoreDelta=3.0) when already aligned.
	outDeadbandS, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            3,
		CurrentPriority:      15,
		TargetPriorityRaw:    120,
		DynamicScore:         79.0,
		PrevEMAScore:         80.5, // delta 1.5 < 3.0
		HasPrevEMA:           true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{LastProjectedPriority: 15}, cfg, now)
	if outDeadbandS.Changed || outDeadbandS.HysteresisStatus != HysteresisDeadband {
		t.Fatalf("small score jitter (1.5 < 3.0) should be suppressed by deadband, got %+v", outDeadbandS)
	}

	// 4. Cooldown suppresses regular change within 300s.
	recentChange := now.Add(-2 * time.Minute)
	outCool, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            4,
		CurrentPriority:      300,
		TargetPriorityRaw:    15,
		DynamicScore:         80.0,
		PrevEMAScore:         72.0,
		HasPrevEMA:           true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{
		LastProjectedPriority: 300,
		LastPriorityChangeAt:  &recentChange,
	}, cfg, now)
	if outCool.Changed || outCool.HysteresisStatus != HysteresisCooldown || outCool.CooldownRemainingSec < 170 {
		t.Fatalf("expected cooldown suppression with ~180s remaining, got %+v", outCool)
	}

	// 5. Promotion step clamp: 500 -> 1 clamped to max -150 => 350.
	oldChange := now.Add(-10 * time.Minute)
	outProm, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            5,
		CurrentPriority:      500,
		TargetPriorityRaw:    1,
		DynamicScore:         95.0,
		PrevEMAScore:         70.0,
		HasPrevEMA:           true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{
		LastProjectedPriority: 500,
		LastPriorityChangeAt:  &oldChange,
	}, cfg, now)
	if !outProm.Changed || outProm.ProjectedPriority != 350 || outProm.PriorityDelta != -150 || outProm.PriorityAction != PriorityActionPromote {
		t.Fatalf("expected promotion clamped 500->350 (-150), got %+v", outProm)
	}

	// 6. Regular demotion is UNRESTRICTED (fast isolation): 15 -> 680 in one step!
	outDem, stDem := ApplyHysteresis(HysteresisInput{
		AccountID:            6,
		CurrentPriority:      15,
		TargetPriorityRaw:    680,
		DynamicScore:         50.0,
		PrevEMAScore:         65.0, // drop 15 (< 20 emergency, regular demote)
		HasPrevEMA:           true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{
		LastProjectedPriority: 15,
		LastPriorityChangeAt:  &oldChange,
	}, cfg, now)
	if !outDem.Changed || outDem.ProjectedPriority != 680 || outDem.PriorityAction != PriorityActionDemote {
		t.Fatalf("expected unrestricted fast demotion 15->680, got %+v", outDem)
	}
	if stDem.DemotedSince == nil {
		t.Fatalf("demotion to tail (>=500) must record DemotedSince timestamp")
	}
}

func TestApplyHysteresis_EmergencyBypassIgnoresCooldownAndDeadband(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	justChanged := now.Add(-10 * time.Second) // well inside 300s cooldown!

	// Case A: Auth error / fatal bypasses cooldown immediately.
	outFatal, stFatal := ApplyHysteresis(HysteresisInput{
		AccountID:            10,
		CurrentPriority:      6,
		TargetPriorityRaw:    982,
		DynamicScore:         15.0,
		PrevEMAScore:         90.0,
		HasPrevEMA:           true,
		IsFatal:              true,
		RecentAuthError:      true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{
		LastProjectedPriority: 6,
		LastPriorityChangeAt:  &justChanged,
	}, cfg, now)
	if !outFatal.Changed || outFatal.ProjectedPriority != 982 || outFatal.HysteresisStatus != HysteresisEmergencyBypass {
		t.Fatalf("fatal error must bypass cooldown immediately to P982, got %+v", outFatal)
	}
	if stFatal.DemotedSince == nil {
		t.Fatalf("expected DemotedSince set after emergency demotion to tail (>=500)")
	}

	// Case B: Sharp score drop >= 20 bypasses cooldown immediately.
	outDrop, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            11,
		CurrentPriority:      6,
		TargetPriorityRaw:    550,
		DynamicScore:         58.0,
		PrevEMAScore:         85.0, // drop = 27 >= 20
		HasPrevEMA:           true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{
		LastProjectedPriority: 6,
		LastPriorityChangeAt:  &justChanged,
	}, cfg, now)
	if !outDrop.Changed || outDrop.ProjectedPriority != 550 || outDrop.HysteresisStatus != HysteresisEmergencyBypass {
		t.Fatalf("score drop >= 20 must trigger emergency bypass, got %+v", outDrop)
	}
}

func TestAntiStarvation_BoundedRecoveryAndSafetyGuards(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig() // DemotedPriorityThreshold=500, ProbePriority=180, MaxStepUp=150
	demoted40m := now.Add(-40 * time.Minute)
	lastChange40m := now.Add(-40 * time.Minute)

	// 1. Blocked if active rate-limit or recent auth error exists.
	outBlockedAuth, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            20,
		CurrentPriority:      700,
		TargetPriorityRaw:    700,
		DynamicScore:         48.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		RecentAuthError:      true,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 4,
	}, AccountScoringState{
		LastProjectedPriority: 700,
		LastPriorityChangeAt:  &lastChange40m,
		DemotedSince:          &demoted40m,
	}, cfg, now)
	if outBlockedAuth.PriorityAction == PriorityActionProbeRecover || outBlockedAuth.ProbeRecommended {
		t.Fatalf("anti-starvation must NOT trigger when RecentAuthError=true, got %+v", outBlockedAuth)
	}

	outBlockedRL, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            21,
		CurrentPriority:      700,
		TargetPriorityRaw:    700,
		DynamicScore:         48.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		IsRateLimitedNow:     true,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 4,
	}, AccountScoringState{
		LastProjectedPriority: 700,
		LastPriorityChangeAt:  &lastChange40m,
		DemotedSince:          &demoted40m,
	}, cfg, now)
	if outBlockedRL.PriorityAction == PriorityActionProbeRecover {
		t.Fatalf("anti-starvation must NOT trigger when IsRateLimitedNow=true, got %+v", outBlockedRL)
	}

	// 2. Blocked when probe budget is 0.
	outNoBudget, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            22,
		CurrentPriority:      700,
		TargetPriorityRaw:    700,
		DynamicScore:         48.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 0,
	}, AccountScoringState{
		LastProjectedPriority: 700,
		LastPriorityChangeAt:  &lastChange40m,
		DemotedSince:          &demoted40m,
	}, cfg, now)
	if outNoBudget.Changed || outNoBudget.ConsumedProbeBudget {
		t.Fatalf("anti-starvation must respect ProbeBudgetRemaining=0, got %+v", outNoBudget)
	}

	// 3. Clean runtime + >=30m in tail (>=500) + 0 traffic + budget>0 -> steps smoothly toward ProbePriority=180!
	outRec1, st1 := ApplyHysteresis(HysteresisInput{
		AccountID:            23,
		CurrentPriority:      550,
		TargetPriorityRaw:    550,
		DynamicScore:         55.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 3,
	}, AccountScoringState{
		LastProjectedPriority: 550,
		LastPriorityChangeAt:  &lastChange40m,
		DemotedSince:          &demoted40m,
	}, cfg, now)
	if !outRec1.Changed || outRec1.ProjectedPriority != 400 || outRec1.HysteresisStatus != HysteresisStarvationProbe ||
		outRec1.PriorityAction != PriorityActionProbeRecover || !outRec1.ProbeRecommended || !outRec1.ConsumedProbeBudget {
		t.Fatalf("expected bounded anti-starvation step 550->400 consuming 1 budget, got %+v", outRec1)
	}
	if st1.ProbeTriggeredAt == nil {
		t.Fatalf("expected ProbeTriggeredAt preserved on step-back into warm band")
	}

	// 4. Continuing recovery steps smoothly all the way down to ProbePriority=180 (400->250->180),
	//    then Stage B recommends a low-cost canary probe if still idle 35m at the probe band.
	outRec2, st2 := ApplyHysteresis(HysteresisInput{
		AccountID:            23,
		CurrentPriority:      400,
		TargetPriorityRaw:    550,
		DynamicScore:         55.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 0, // continuing recovery must not re-consume hourly budget
	}, st1, cfg, now.Add(6*time.Minute))
	if !outRec2.Changed || outRec2.ProjectedPriority != 250 || outRec2.ConsumedProbeBudget {
		t.Fatalf("expected continuing recovery step 400->250 without consuming budget, got %+v", outRec2)
	}
	outRec3, st3 := ApplyHysteresis(HysteresisInput{
		AccountID:            23,
		CurrentPriority:      250,
		TargetPriorityRaw:    550,
		DynamicScore:         55.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 0,
	}, st2, cfg, now.Add(12*time.Minute))
	if !outRec3.Changed || outRec3.ProjectedPriority != 180 || outRec3.ConsumedProbeBudget {
		t.Fatalf("expected continuing recovery to land cleanly at ProbePriority=180, got %+v", outRec3)
	}

	outStageB, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            23,
		CurrentPriority:      180,
		TargetPriorityRaw:    180,
		DynamicScore:         74.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 3,
	}, st3, cfg, now.Add(47*time.Minute))
	if !outStageB.ProbeRecommended || outStageB.ProbeReason != "anti_starvation_idle_at_probe_band" {
		t.Fatalf("expected Stage B off-peak canary probe recommendation at P=180, got %+v", outStageB)
	}
}

func TestApplyHysteresis_SkipPriorityAdjustHoldAndFatalOverride(t *testing.T) {
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()

	// 1. Missing active-dimension data (SkipPriorityAdjust=true) holds current priority untouched.
	outHold, stHold := ApplyHysteresis(HysteresisInput{
		AccountID:            30,
		CurrentPriority:      120,
		TargetPriorityRaw:    239,
		DynamicScore:         72.0,
		SkipPriorityAdjust:   true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{LastProjectedPriority: 120}, cfg, now)
	if outHold.Changed || outHold.ProjectedPriority != 120 || outHold.PriorityDelta != 0 ||
		outHold.PriorityAction != PriorityActionKeep || outHold.HysteresisStatus != HysteresisInsufficientData {
		t.Fatalf("SkipPriorityAdjust=true must hold priority 120 with insufficient_data, got %+v", outHold)
	}
	if stHold.LastProjectedPriority != 120 {
		t.Fatalf("expected LastProjectedPriority=120 preserved, got %d", stHold.LastProjectedPriority)
	}

	// 2. Fatal error (IsFatal=true / status=error) STILL takes precedence over SkipPriorityAdjust=true.
	outFatalOverride, stFatal := ApplyHysteresis(HysteresisInput{
		AccountID:            31,
		CurrentPriority:      120,
		TargetPriorityRaw:    1000,
		DynamicScore:         0.0,
		IsFatal:              true,
		SkipPriorityAdjust:   true,
		AccountRuntimeStatus: "error",
		Schedulable:          false,
	}, AccountScoringState{LastProjectedPriority: 120}, cfg, now)
	if !outFatalOverride.Changed || outFatalOverride.ProjectedPriority != 1000 ||
		outFatalOverride.HysteresisStatus != HysteresisEmergencyBypass || outFatalOverride.PriorityAction != PriorityActionDemote {
		t.Fatalf("Emergency Bypass must override SkipPriorityAdjust=true on fatal error, got %+v", outFatalOverride)
	}
	if stFatal.DemotedSince == nil {
		t.Fatalf("expected DemotedSince recorded after emergency fatal demotion to P1000")
	}

	// 3. Even if IsFatal=false, status="error" alone triggers Emergency Bypass over SkipPriorityAdjust=true.
	outErrStatus, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            32,
		CurrentPriority:      15,
		TargetPriorityRaw:    1000,
		DynamicScore:         0.0,
		IsFatal:              false,
		SkipPriorityAdjust:   true,
		AccountRuntimeStatus: "error",
		Schedulable:          false,
	}, AccountScoringState{LastProjectedPriority: 15}, cfg, now)
	if !outErrStatus.Changed || outErrStatus.ProjectedPriority != 1000 || outErrStatus.HysteresisStatus != HysteresisEmergencyBypass {
		t.Fatalf("status=error must override SkipPriorityAdjust=true via Emergency Bypass, got %+v", outErrStatus)
	}
}

func TestApplyHysteresis_AnchorDeadbandPreventsBoilingFrogLock(t *testing.T) {
	now := time.Date(2026, 11, 25, 4, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig() // MinScoreDelta=3.0, MinPriorityDelta=5, CooldownSeconds=300
	oldApply := now.Add(-15 * time.Minute)

	// 1. Gradual downward drift (0.5 pts/tick) from anchor 74.06 -> 71.56 (delta 2.5 < 3.0) stays in deadband,
	//    then at 70.96 (cumulative delta 3.10 >= 3.0, even though single-tick delta is only 0.60!) MUST demote!
	appliedP := 186
	anchorScore := 74.06
	st := AccountScoringState{
		AccountID:             424,
		LastProjectedPriority: 186,
		LastAppliedPriority:   &appliedP,
		LastAppliedScore:      &anchorScore,
		LastPriorityChangeAt:  &oldApply,
	}

	outSmallDrift, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            424,
		CurrentPriority:      186,
		TargetPriorityRaw:    250,
		DynamicScore:         71.56, // cumulative -2.50 < 3.0
		PrevEMAScore:         72.06, // tick -0.50
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorScore,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, st, cfg, now)
	if outSmallDrift.Changed || outSmallDrift.HysteresisStatus != HysteresisDeadband {
		t.Fatalf("expected deadband while cumulative drift 2.50 < 3.0, got %+v", outSmallDrift)
	}

	outCrossed, stAfterDemote := ApplyHysteresis(HysteresisInput{
		AccountID:            424,
		CurrentPriority:      186,
		TargetPriorityRaw:    346,
		DynamicScore:         67.61, // cumulative -6.45 >= 3.0, tick only -0.05!
		PrevEMAScore:         67.66,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorScore,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, st, cfg, now)
	if !outCrossed.Changed || outCrossed.ProjectedPriority != 346 || outCrossed.PriorityAction != PriorityActionDemote {
		t.Fatalf("cumulative drift (-6.45) must break deadband and demote 186->346, got %+v", outCrossed)
	}
	if stAfterDemote.LastAppliedScore == nil || *stAfterDemote.LastAppliedScore != 67.61 {
		t.Fatalf("expected updated LastAppliedScore=67.61, got %v", stAfterDemote.LastAppliedScore)
	}

	// 2. Gradual upward recovery (anchor 73.54 -> 76.64, tick +0.05) MUST promote 199->125!
	appliedP2 := 199
	anchor2 := 73.54
	st2 := AccountScoringState{
		AccountID:             134,
		LastProjectedPriority: 199,
		LastAppliedPriority:   &appliedP2,
		LastAppliedScore:      &anchor2,
		LastPriorityChangeAt:  &oldApply,
	}
	outPromote, stAfterProm := ApplyHysteresis(HysteresisInput{
		AccountID:            134,
		CurrentPriority:      199,
		TargetPriorityRaw:    125,
		DynamicScore:         76.64, // cumulative +3.10 >= 3.0, tick +0.05
		PrevEMAScore:         76.59,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchor2,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, st2, cfg, now)
	if !outPromote.Changed || outPromote.ProjectedPriority != 125 || outPromote.PriorityAction != PriorityActionPromote {
		t.Fatalf("cumulative gain (+3.10) must break deadband and promote 199->125, got %+v", outPromote)
	}
	if stAfterProm.LastAppliedScore == nil || *stAfterProm.LastAppliedScore != 76.64 {
		t.Fatalf("expected updated LastAppliedScore=76.64, got %v", stAfterProm.LastAppliedScore)
	}

	// 3. Legacy state.json upgrade (LastAppliedPriority != nil, LastAppliedScore == nil) realigns once immediately.
	legacyP := 186
	outLegacy, stLegacy := ApplyHysteresis(HysteresisInput{
		AccountID:            424,
		CurrentPriority:      186,
		TargetPriorityRaw:    346,
		DynamicScore:         67.61,
		PrevEMAScore:         67.56, // tiny 0.05 tick delta must NOT block legacy realignment!
		HasPrevEMA:           true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{
		AccountID:             424,
		LastProjectedPriority: 186,
		LastAppliedPriority:   &legacyP,
		LastPriorityChangeAt:  &oldApply,
	}, cfg, now)
	if !outLegacy.Changed || outLegacy.ProjectedPriority != 346 {
		t.Fatalf("legacy state without LastAppliedScore must realign 186->346, got %+v", outLegacy)
	}
	if stLegacy.LastAppliedScore == nil || *stLegacy.LastAppliedScore != 67.61 {
		t.Fatalf("legacy realignment must populate LastAppliedScore=67.61, got %v", stLegacy.LastAppliedScore)
	}

	// 4. Cumulative drop >= EmergencyDropDelta (20) from anchor bypasses cooldown even if single-tick drop is small.
	justApplied := now.Add(-30 * time.Second)
	anchorHigh := 88.0
	pHead := 6
	outEmerg, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            425,
		CurrentPriority:      6,
		TargetPriorityRaw:    550,
		DynamicScore:         65.0, // cumulative -23 >= 20 from anchor 88, tick drop only -4
		PrevEMAScore:         69.0,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorHigh,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
	}, AccountScoringState{
		AccountID:             425,
		LastProjectedPriority: 6,
		LastAppliedPriority:   &pHead,
		LastAppliedScore:      &anchorHigh,
		LastPriorityChangeAt:  &justApplied,
	}, cfg, now)
	if !outEmerg.Changed || outEmerg.ProjectedPriority != 550 || outEmerg.HysteresisStatus != HysteresisEmergencyBypass {
		t.Fatalf("cumulative drop >=20 from anchor must trigger emergency bypass, got %+v", outEmerg)
	}
}

func TestAntiStarvation_ProbeObservationWindowPreventsPingPong(t *testing.T) {
	now := time.Date(2026, 11, 25, 4, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig() // ProbePriority=180, CooldownMinutes=30
	probeAt := now.Add(-10 * time.Minute)   // past 5m priority cooldown, still awaiting probe traffic
	probeP := 180
	anchorScore := 58.6
	stProbing := AccountScoringState{
		AccountID:             425,
		LastProjectedPriority: 180,
		LastAppliedPriority:   &probeP,
		LastAppliedScore:      &anchorScore,
		LastPriorityChangeAt:  &probeAt,
		ProbeTriggeredAt:      &probeAt,
	}

	// 1. Clean account at P=180 with 0 short-window traffic MUST stay parked at 180 (no 528<->180 ping-pong!).
	outObs, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            425,
		CurrentPriority:      180,
		TargetPriorityRaw:    528,
		DynamicScore:         59.0,
		PrevEMAScore:         58.9,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorScore,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
	}, stProbing, cfg, now)
	if outObs.Changed || outObs.ProjectedPriority != 180 || outObs.HysteresisStatus != HysteresisStarvationProbe {
		t.Fatalf("clean account awaiting probe traffic must stay parked at P=180, got %+v", outObs)
	}

	// 2. After 35m still idle at probe band -> stays parked at P=180 with Stage B canary probe hint.
	outStageB, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            425,
		CurrentPriority:      180,
		TargetPriorityRaw:    528,
		DynamicScore:         59.0,
		PrevEMAScore:         59.0,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorScore,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
	}, stProbing, cfg, probeAt.Add(35*time.Minute))
	if outStageB.Changed || outStageB.ProjectedPriority != 180 || !outStageB.ProbeRecommended || outStageB.ProbeReason != "anti_starvation_idle_at_probe_band" {
		t.Fatalf("expected Stage B probe hold + recommendation at P=180, got %+v", outStageB)
	}

	// 3. Once traffic arrives and score drops further (not improving) -> exits probe hold and demotes to 528.
	outTrafficFail, stAfterFail := ApplyHysteresis(HysteresisInput{
		AccountID:            425,
		CurrentPriority:      180,
		TargetPriorityRaw:    528,
		DynamicScore:         54.0, // cumulative -4.6 >= 3.0
		PrevEMAScore:         59.0,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorScore,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  3,
	}, stProbing, cfg, now)
	if !outTrafficFail.Changed || outTrafficFail.ProjectedPriority != 528 || outTrafficFail.PriorityAction != PriorityActionDemote {
		t.Fatalf("failed probe traffic must exit probe band and demote to 528, got %+v", outTrafficFail)
	}
	if stAfterFail.ProbeTriggeredAt != nil {
		t.Fatalf("expected ProbeTriggeredAt cleared after probe traffic arrived, got %v", stAfterFail.ProbeTriggeredAt)
	}
}

func TestAntiStarvation_DisableToggleAndDeeperDemoteReset(t *testing.T) {
	now := time.Date(2026, 11, 25, 8, 15, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig()
	probeAt := now.Add(-10 * time.Minute)
	probeP := 180
	anchorScore := 59.69
	stParked := AccountScoringState{
		AccountID:             356,
		LastProjectedPriority: 180,
		LastAppliedPriority:   &probeP,
		LastAppliedScore:      &anchorScore,
		LastPriorityChangeAt:  &probeAt,
		ProbeTriggeredAt:      &probeAt,
	}

	// 1. Turning anti_starvation.enabled = false immediately releases parked P=180 accounts even if score delta < 3.0!
	cfgDisabled := cfg.Clone()
	cfgDisabled.AntiStarvation.Enabled = false
	outReleased, stReleased := ApplyHysteresis(HysteresisInput{
		AccountID:            356,
		CurrentPriority:      180,
		TargetPriorityRaw:    545,
		DynamicScore:         58.74, // delta 0.95 < 3.0, must NOT remain trapped at P=180
		PrevEMAScore:         58.74,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorScore,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
	}, stParked, cfgDisabled, now)
	if !outReleased.Changed || outReleased.ProjectedPriority != 545 || outReleased.PriorityAction != PriorityActionDemote {
		t.Fatalf("disabling anti_starvation must release parked probe account 180->545, got %+v", outReleased)
	}
	if stReleased.ProbeTriggeredAt != nil {
		t.Fatalf("expected ProbeTriggeredAt cleared when anti_starvation disabled, got %v", stReleased.ProbeTriggeredAt)
	}

	// 2. Raising probe_priority from 180 -> 450 while enabled also releases stale P=180 account.
	cfgRaised := cfg.Clone()
	cfgRaised.AntiStarvation.ProbePriority = 450
	outRaised, stRaised := ApplyHysteresis(HysteresisInput{
		AccountID:            356,
		CurrentPriority:      180,
		TargetPriorityRaw:    545,
		DynamicScore:         58.74,
		PrevEMAScore:         58.74,
		HasPrevEMA:           true,
		LastAppliedScore:     &anchorScore,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
	}, stParked, cfgRaised, now)
	if !outRaised.Changed || outRaised.ProjectedPriority != 545 {
		t.Fatalf("raising probe_priority to 450 must release stale P=180 probe account, got %+v", outRaised)
	}
	if stRaised.ProbeTriggeredAt != nil {
		t.Fatalf("expected stale ProbeTriggeredAt cleared, got %v", stRaised.ProbeTriggeredAt)
	}

	// 3. Deeper tail demotion (731 -> 874) resets DemotedSince to now so anti-starvation waits a fresh cooldown.
	oldDemote := now.Add(-40 * time.Minute)
	oldApply := now.Add(-10 * time.Minute)
	p731 := 731
	s46 := 46.65
	outDeeper, stDeeper := ApplyHysteresis(HysteresisInput{
		AccountID:            136,
		CurrentPriority:      731,
		TargetPriorityRaw:    874,
		DynamicScore:         34.02,
		PrevEMAScore:         40.0,
		HasPrevEMA:           true,
		LastAppliedScore:     &s46,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  5,
	}, AccountScoringState{
		AccountID:             136,
		LastProjectedPriority: 731,
		LastAppliedPriority:   &p731,
		LastAppliedScore:      &s46,
		LastPriorityChangeAt:  &oldApply,
		DemotedSince:          &oldDemote,
	}, cfg, now)
	if !outDeeper.Changed || outDeeper.ProjectedPriority != 874 {
		t.Fatalf("expected demotion 731->874, got %+v", outDeeper)
	}
	if stDeeper.DemotedSince == nil || !stDeeper.DemotedSince.Equal(now) {
		t.Fatalf("deeper tail demotion must reset DemotedSince to %v, got %v", now, stDeeper.DemotedSince)
	}
}

func TestApplyHysteresis_DeadZoneRecoveryBalanceEvictionProbeExpiryAndAuthLock(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	cfg := telemetry.DefaultScoringConfig() // tailThresh=500, probeP=180, cooldown=30m, authLock=120m

	// 1. Balance-exhausted account squatting at probeP=180 MUST vacate and demote immediately.
	fourDaysAgo := now.Add(-96 * time.Hour)
	p180 := 180
	s70 := 70.35
	outEvict, stEvict := ApplyHysteresis(HysteresisInput{
		AccountID:            165,
		CurrentPriority:      180,
		TargetPriorityRaw:    940,
		DynamicScore:         25.0,
		PrevEMAScore:         70.35,
		HasPrevEMA:           true,
		LastAppliedScore:     &s70,
		IsBalanceExhausted:   true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
	}, AccountScoringState{
		AccountID:             165,
		LastProjectedPriority: 180,
		LastAppliedPriority:   &p180,
		LastAppliedScore:      &s70,
		LastPriorityChangeAt:  &fourDaysAgo,
		ProbeTriggeredAt:      &fourDaysAgo,
	}, cfg, now)
	if !outEvict.Changed || outEvict.ProjectedPriority != 940 || stEvict.ProbeTriggeredAt != nil {
		t.Fatalf("balance-exhausted account squatting at 180 must vacate to 940, got out=%+v probeAt=%v", outEvict, stEvict.ProbeTriggeredAt)
	}

	// 2. AuthLockMinutes (120m) via LastAuthErrorAt blocks anti-starvation even when RecentAuthError=false.
	auth60mAgo := now.Add(-60 * time.Minute)
	demoted50m := now.Add(-50 * time.Minute)
	outLocked, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            418,
		CurrentPriority:      982,
		TargetPriorityRaw:    982,
		DynamicScore:         15.0,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		RecentAuthError:      false,
		ShortWindowRequests:  0,
		ProbeBudgetRemaining: 4,
	}, AccountScoringState{
		AccountID:             418,
		LastProjectedPriority: 982,
		LastPriorityChangeAt:  &demoted50m,
		DemotedSince:          &demoted50m,
		LastAuthErrorAt:       &auth60mAgo,
	}, cfg, now)
	if outLocked.PriorityAction == PriorityActionProbeRecover || outLocked.Changed {
		t.Fatalf("account within 120m AuthLockMinutes must not trigger anti-starvation, got %+v", outLocked)
	}

	// 3. Max probe hold duration (90m) expires non-recovering probe squat at 180.
	probe100mAgo := now.Add(-100 * time.Minute)
	s55 := 55.0
	outExpired, stExpired := ApplyHysteresis(HysteresisInput{
		AccountID:            200,
		CurrentPriority:      180,
		TargetPriorityRaw:    550,
		DynamicScore:         55.0,
		PrevEMAScore:         55.0,
		HasPrevEMA:           true,
		LastAppliedScore:     &s55,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
	}, AccountScoringState{
		AccountID:             200,
		LastProjectedPriority: 180,
		LastAppliedPriority:   &p180,
		LastAppliedScore:      &s55,
		LastPriorityChangeAt:  &probe100mAgo,
		ProbeTriggeredAt:      &probe100mAgo,
		LastProbeRecommended:  &probe100mAgo,
	}, cfg, now)
	if !outExpired.Changed || outExpired.ProjectedPriority != 550 || stExpired.ProbeTriggeredAt != nil {
		t.Fatalf("probe squat >90m with zero recovery must expire and release 180, got out=%+v probeAt=%v", outExpired, stExpired.ProbeTriggeredAt)
	}

	// 4. Mid-band dead-zone escape (stranded account at 305 with SkipPriorityAdjust=true, PeerHasHeadTraffic=true).
	twoDaysAgo := now.Add(-48 * time.Hour)
	p305 := 305
	outMidBand, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            479,
		CurrentPriority:      305,
		TargetPriorityRaw:    239,
		DynamicScore:         72.0,
		SkipPriorityAdjust:   true,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
		MediumWindowRequests: 0,
		LongWindowRequests:   0,
		PeerHasHeadTraffic:   true,
		ProbeBudgetRemaining: 4,
	}, AccountScoringState{
		AccountID:             479,
		LastProjectedPriority: 305,
		LastAppliedPriority:   &p305,
		LastAppliedAt:         &twoDaysAgo,
		LastPriorityChangeAt:  &twoDaysAgo,
	}, cfg, now)
	if !outMidBand.Changed || outMidBand.ProjectedPriority != 180 || outMidBand.PriorityAction != PriorityActionProbeRecover {
		t.Fatalf("stranded idle mid-band account (305) must escape hold_priority toward 180, got %+v", outMidBand)
	}

	// 5. Mid-band dead zone (439 < 500) with PeerHasHeadTraffic=true & Medium=0 recovers toward 180.
	p439 := 439
	demoted2h := now.Add(-2 * time.Hour)
	outMidZone, _ := ApplyHysteresis(HysteresisInput{
		AccountID:            136,
		CurrentPriority:      439,
		TargetPriorityRaw:    462,
		DynamicScore:         62.3,
		AccountRuntimeStatus: "active",
		Schedulable:          true,
		ShortWindowRequests:  0,
		MediumWindowRequests: 0,
		LongWindowRequests:   8,
		PeerHasHeadTraffic:   true,
		ProbeBudgetRemaining: 4,
	}, AccountScoringState{
		AccountID:             136,
		LastProjectedPriority: 439,
		LastAppliedPriority:   &p439,
		LastAppliedAt:         &demoted2h,
		LastPriorityChangeAt:  &demoted2h,
	}, cfg, now)
	if !outMidZone.Changed || outMidZone.ProjectedPriority != 289 || outMidZone.PriorityAction != PriorityActionProbeRecover {
		t.Fatalf("mid-band starved account (439) behind head peers must step toward 180 (439->289), got %+v", outMidZone)
	}
}
