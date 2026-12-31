package scoring

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func evaluatePoolFromSnapshotV2(
	accounts []telemetry.AccountRuntimeRow,
	usageMap map[int64]MultiWindowUsageRow,
	errorMap map[int64]MultiWindowErrorRow,
	schedTestMap map[int64]ScheduledTestAggRow,
	groupMap map[int64][]int64,
	groupsByID map[int64]GroupMeta,
	topoDegraded bool,
	topoWarning string,
	modelStatsRows []AccountModelStatsRow,
	manualFile LatencySamplesFile,
	stateFile ScoringStateFile,
	opsEnabled bool,
	aqCfg telemetry.AccountQualityConfig,
	scCfg telemetry.ScoringConfig,
	curProfileHash string,
	profileChanged bool,
	testWindowStart, testLookback, now time.Time,
	forceIgnoreCooldown, bypassDwell bool,
	targetFilter map[int64]bool,
	steady bool,
	stateLoadDegraded bool,
	stateLoadErr error, bridges ...resolvedModelHealthBridge,

) (*poolEvalResult, error) {
	bridge := resolvedModelHealthBridge{Status: "unwired"}
	if len(bridges) > 0 {
		bridge = bridges[0]
	}
	exemptEnabled := scCfg.Reliability.EffectiveExemptNonUpstream()
	pinnedSet := toPinnedSet(scCfg.Scheduling.PinnedAccountIDs)
	v2Cfg := scCfg.EffectiveV2()
	probeBudgetRemaining := computeRemainingProbeBudget(stateFile, scCfg.AntiStarvation.ProbeBudgetPerHour, now)
	anti := scCfg.EffectiveAntiNoiseV2()
	modelBaselines := ComputeModelPeerBaselines(modelStatsRows, anti)

	type preparedAcc struct {
		acc            telemetry.AccountRuntimeRow
		idStr          string
		uRow           MultiWindowUsageRow
		eRow           MultiWindowErrorRow
		shortWin       WindowTelemetry
		medWin         WindowTelemetry
		longWin        WindowTelemetry
		latSig         LatencySignal
		prevState      AccountScoringState
		evalOut        V2EvalOutput
		afterEvalState AccountScoringState
		groupKeys      []string
	}

	groupKeysFor := func(acc telemetry.AccountRuntimeRow) []string {
		return resolveAccountGroupKeys(groupMap[acc.ID], acc.Platform)
	}

	// Pass 0: Merge scheduled/manual latency signals and compute per-group passing probe
	// latency medians (zero extra SQL) for group-peer normalized LatencyMS scoring.
	dimsEff := scCfg.EffectiveDimensions()
	halfLifeH := scCfg.Latency.HalfLifeHours
	if halfLifeH <= 0 {
		halfLifeH = 6.0
	}
	maxAgeH := scCfg.Latency.MaxAgeHours
	if maxAgeH < halfLifeH {
		maxAgeH = 48.0
	}
	latSigByID := make(map[int64]LatencySignal, len(accounts))
	gKeysByID := make(map[int64][]string, len(accounts))
	groupProbeVals := make(map[string][]float64)
	for _, acc := range accounts {
		idStr := strconv.FormatInt(acc.ID, 10)
		uRow := usageMap[acc.ID]
		eRow := errorMap[acc.ID]
		shortWin := engApplyExemptPolicyWindow(combineWindowTelemetry(uRow.Short, eRow.Short), exemptEnabled)
		latSig := mergeLatencySignal(
			schedTestMap[acc.ID],
			manualFile.SamplesByAccount[idStr],
			shortWin,
			testWindowStart,
			testLookback,
			now, stateFile.Accounts[idStr].AuthResetAt,
		)
		latSigByID[acc.ID] = latSig
		gKeys := groupKeysFor(acc)
		gKeysByID[acc.ID] = gKeys

		stNorm := strings.ToLower(strings.TrimSpace(acc.Status))
		if dimsEff.Latency && acc.Schedulable && (stNorm == "" || stNorm == "active") {
			if latVal, _, _, ok := ComputeV2ProbeLatencyValue(latSig, now, halfLifeH, maxAgeH); ok && latVal > 0 {
				for _, gk := range gKeys {
					groupProbeVals[gk] = append(groupProbeVals[gk], latVal)
				}
			}
		}
	}
	groupProbeMedians := make(map[string]float64, len(groupProbeVals))
	for gk, vals := range groupProbeVals {
		if len(vals) >= 2 {
			groupProbeMedians[gk] = v2MedianFloat64(vals)
		}
	}
	groupProbeMedianFor := func(gKeys []string) *float64 {
		var meds []float64
		for _, gk := range gKeys {
			if m, ok := groupProbeMedians[gk]; ok && m > 0 {
				meds = append(meds, m)
			}
		}
		if len(meds) == 0 {
			return nil
		}
		v := v2MedianFloat64(meds)
		return &v
	}

	// Pass 1: Stage 2 (Health State) + Stage 3 (Adaptive Pool & Model-Normalized Score).
	prepared := make([]preparedAcc, 0, len(accounts))
	tierCandidates := make([]V2TierCandidate, 0, len(accounts))

	// Pre-count currently active canaries & cold-start explorations per group from persisted state.
	activeCanariesByGroup := make(map[string]int)

	for _, acc := range accounts {
		idStr := strconv.FormatInt(acc.ID, 10)
		uRow := usageMap[acc.ID]
		eRow := errorMap[acc.ID]
		shortWin := engApplyExemptPolicyWindow(combineWindowTelemetry(uRow.Short, eRow.Short), exemptEnabled)
		medWin := engApplyExemptPolicyWindow(combineWindowTelemetry(uRow.Medium, eRow.Medium), exemptEnabled)
		longWin := engApplyExemptPolicyWindow(combineWindowTelemetry(uRow.Long, eRow.Long), exemptEnabled)

		latSig := latSigByID[acc.ID]
		gKeys := gKeysByID[acc.ID]

		prevState := stateFile.Accounts[idStr]
		prevState.AccountID = acc.ID
		if acc.Schedulable {
			clearDrain(&prevState)
		}
		if pinnedSet[acc.ID] {
			clearCircuitBreakFields(&prevState)
			prevState.CircuitBreakFailCount = 0
			prevState.PendingTTFTCircuitBreakTicks = 0
		}
		if profileChanged {
			// Reset EMA, score anchor, tier memory, and dwell counter on profile/version change
			// while preserving cooldown & auth-lock safety timestamps.
			prevState.HasEMA = false
			prevState.EMAScore = 0
			prevState.LastRawScore = 0
			prevState.LastAppliedScore = nil
			prevState.LastHeadTierIndex = -1
			prevState.AssignedTier = ""
			prevState.PendingTargetTier = ""
			prevState.PendingTargetPrio = 0
			prevState.PendingDwellTicks = 0
			prevState.PendingCacheOnly = false
			prevState.PendingTTFTCircuitBreakTicks = 0
		}

		ap := ResolveAccountEffectivePolicy(gKeys, scCfg)
		accountCfg := scCfg
		av := v2Cfg
		av.TTFTCircuitBreakEnabled = &ap.TTFTCircuitBreakEnabled
		av.TTFTCircuitBreakAvgMs = ap.TTFTCircuitBreakAvgMs
		accountCfg.V2 = &av
		v2Out, afterEvalState := EvaluateAccountV2(V2EvalInput{
			Base: AccountEvalInput{
				Account:                  acc,
				OpsMonitoringEnabled:     opsEnabled,
				IncludeRecoveredFailover: aqCfg.IncludeRecoveredFailovers,
				AuthImmediateUnhealthy:   aqCfg.AuthErrorImmediateUnhealthy,
				Thresholds:               aqCfg.Thresholds,
				Short:                    shortWin,
				Medium:                   medWin,
				Long:                     longWin,
				Latency:                  latSig,
			},
			AccountModelStats:      modelBaselines.ByAccount[acc.ID],
			ModelPeerBaselines:     modelBaselines,
			GroupProbeMedianMs:     groupProbeMedianFor(gKeys),
			BurstSuccesses:         uRow.BurstSuccessCount,
			BurstTTFTSampleCount:   uRow.BurstTTFTSampleCount,
			BurstTTFTAvgMs:         uRow.BurstTTFTAvgMs,
			BurstHardErrors:        eRow.BurstHardErrorCount,
			BurstVisibleHardErrors: eRow.BurstVisibleHardErrorCount,
		}, prevState, accountCfg, now)

		// Maintain AuthLock timestamp ONLY on confirmed auth failures (never isolated blips).
		if v2Out.Health.ConfirmedAuthDead {
			t := now
			afterEvalState.LastAuthErrorAt = &t
		} else if shortWin.SuccessCount >= 2 && shortWin.ErrorAuthCount == 0 {
			afterEvalState.LastAuthErrorAt = nil
		}

		if prevState.CanaryStartedAt != nil || prevState.ExploreStartedAt != nil {
			for _, gk := range gKeys {
				activeCanariesByGroup[gk]++
			}
		}

		prepared = append(prepared, preparedAcc{
			acc:            acc,
			idStr:          idStr,
			uRow:           uRow,
			eRow:           eRow,
			shortWin:       shortWin,
			medWin:         medWin,
			longWin:        longWin,
			latSig:         latSig,
			prevState:      prevState,
			evalOut:        v2Out,
			afterEvalState: afterEvalState,
			groupKeys:      gKeys,
		})

		tierCandidates = append(tierCandidates, V2TierCandidate{Tearing: assessTearing(bridge.Accounts[acc.ID], anti),
			Account:       acc,
			GroupIDs:      groupMap[acc.ID],
			Eval:          v2Out,
			PrevTier:      prevState.AssignedTier,
			IsPinned:      pinnedSet[acc.ID],
			CircuitBroken: prevState.CircuitBrokenByPlugin,
		})
	}

	// Pass 2: Stage 4a — Group-Relative 6-Tier Discrete Slot Allocation.
	assignments := AssignV2GroupTiers(tierCandidates, scCfg)

	// Pass 3: Stage 4b — Dwell-Time Anti-Flap Controller & Group-Relative Bounded Canary.
	// Pre-count per-group active schedulable, usable non-DEAD, and already plugin-disabled counts
	// via shared SSOT ClassifyCBUsableMember to enforce BOTH last-in-group blackout protection
	// AND max-group-disable-pct blast-radius cap.
	caps := map[string]*GroupCapacityState{}
	available := map[int64]bool{}
	for i := range prepared {
		p := &prepared[i]
		a := p.acc
		class := ClassifyGroupMemberCapacity(GroupMemberCapacityInput{
			Status: a.Status, RawHealthState: p.evalOut.Health.State,
			Schedulable: a.Schedulable, PrevCBByPlugin: p.prevState.CircuitBrokenByPlugin && !a.Schedulable,
			IsTempUnschedNow: a.TempUnschedulableUntil != nil && a.TempUnschedulableUntil.After(now),
			IsRateLimitedNow: a.RateLimitResetAt != nil && a.RateLimitResetAt.After(now),
			IsOverloadedNow:  a.OverloadUntil != nil && a.OverloadUntil.After(now),
			ManualDrained:    p.prevState.ManualDrainedAt != nil,
		})
		usable, sched, pluginDis := class.UsableNonDead, class.TrulyAvailableSched, class.PluginDisabled
		available[a.ID] = sched
		if strings.EqualFold(a.Status, "disabled") {
			continue
		}
		for _, gk := range p.groupKeys {
			st := caps[gk]
			if st == nil {
				st = &GroupCapacityState{GroupKey: gk}
				caps[gk] = st
			}
			st.TotalActiveAccounts++
			if usable {
				st.UsableNonDead++
			}
			if sched {
				st.RemainingAvailAccs++
			}
			if pluginDis {
				st.PluginDisabledCount++
			}
			if a.ConcurrencyKnown && a.Concurrency > 0 {
				st.ConcurrencyKnownCnt++
				st.TotalConcurrency += a.Concurrency
				if sched {
					st.RemainingAvailConc += a.Concurrency
				}
			}
			st.ConcurrencyCoverage = ComputeConcurrencyCoverage(st.TotalActiveAccounts, st.ConcurrencyKnownCnt, st.TotalConcurrency)
		}
	}
	// Evaluate worst-stalled accounts first when claiming limited group circuit-break slots,
	// then active probes/explorers, then fair LRU order for cold-start exploration candidates
	// (never-explored first -> oldest LastExploredAt -> highest historical EMA -> AccountID ASC),
	// while keeping final items slice in deterministic input order.
	evalOrder := make([]int, len(prepared))
	for i := range prepared {
		evalOrder[i] = i
	}
	sort.SliceStable(evalOrder, func(a, b int) bool {
		pa, pb := &prepared[evalOrder[a]], &prepared[evalOrder[b]]
		if pa.evalOut.Health.SevereTTFTCircuitBreak != pb.evalOut.Health.SevereTTFTCircuitBreak {
			return pa.evalOut.Health.SevereTTFTCircuitBreak
		}
		if pa.evalOut.Health.SevereTTFTCircuitBreak {
			var avgA, avgB int
			if pa.shortWin.TTFTAvgMs != nil {
				avgA = *pa.shortWin.TTFTAvgMs
			}
			if pb.shortWin.TTFTAvgMs != nil {
				avgB = *pb.shortWin.TTFTAvgMs
			}
			if avgA != avgB {
				return avgA > avgB
			}
			return pa.acc.ID < pb.acc.ID
		}
		activeA := pa.prevState.CanaryStartedAt != nil || pa.prevState.ExploreStartedAt != nil
		activeB := pb.prevState.CanaryStartedAt != nil || pb.prevState.ExploreStartedAt != nil
		if activeA != activeB {
			return activeA
		}
		// Fair LRU ordering for unprobed IDLE exploration candidates.
		idleA := pa.evalOut.Health.State == HealthStateIdle && !pa.evalOut.Eval.Breakdown.ProbeAvailable
		idleB := pb.evalOut.Health.State == HealthStateIdle && !pb.evalOut.Eval.Breakdown.ProbeAvailable
		if idleA != idleB {
			return idleA
		}
		if idleA && idleB {
			goodA, goodB := hasValidProvenGoodMemory(pa.prevState, anti, now), hasValidProvenGoodMemory(pb.prevState, anti, now)
			if goodA != goodB {
				return goodA
			}
			if goodA && pa.prevState.LastProvenGoodScore != pb.prevState.LastProvenGoodScore {
				return pa.prevState.LastProvenGoodScore > pb.prevState.LastProvenGoodScore
			}
			aNever := pa.prevState.LastExploredAt == nil
			bNever := pb.prevState.LastExploredAt == nil
			if aNever != bNever {
				return aNever
			}
			if !aNever && !bNever && !pa.prevState.LastExploredAt.Equal(*pb.prevState.LastExploredAt) {
				return pa.prevState.LastExploredAt.Before(*pb.prevState.LastExploredAt)
			}
			if !goodA && pa.prevState.EMAScore != pb.prevState.EMAScore {
				return pa.prevState.EMAScore > pb.prevState.EMAScore
			}
		}
		return pa.acc.ID < pb.acc.ID
	})

	ttftEnabled := dimsEff.TTFT
	pureProbeMode := dimsEff.Latency && !dimsEff.Reliability && !dimsEff.TTFT && !dimsEff.Stability && !dimsEff.CacheRate && !scCfg.EffectiveAllowDurationFallback()
	allowColdStartExplore := !pureProbeMode && v2Cfg.EffectiveColdStartExploreEnabled()
	hasPartialTarget := len(targetFilter) > 0
	items := make([]AccountScoringOverviewItem, len(prepared))
	alertAccounts := make([]AccountAlertSignal, len(prepared))
	topoInputs := make([]GroupTopologyAccountInput, len(prepared))
	hystStates := make(map[int64]AccountScoringState, len(prepared))

	for _, i := range evalOrder {
		p := &prepared[i]
		acc := p.acc
		inTarget := !hasPartialTarget || targetFilter[acc.ID]
		accForceIgnoreCooldown := forceIgnoreCooldown && inTarget
		accBypassDwell := bypassDwell && inTarget
		assign := assignments[acc.ID]
		p.evalOut.Eval.Breakdown.AssignedTier = assign.Tier

		isRateLimited := acc.RateLimitResetAt != nil && acc.RateLimitResetAt.After(now)
		isOverloaded := acc.OverloadUntil != nil && acc.OverloadUntil.After(now)
		isTempUnsched := acc.TempUnschedulableUntil != nil && acc.TempUnschedulableUntil.After(now)
		shortHardErrs := p.shortWin.ErrorAuthCount + p.shortWin.ErrorTimeoutCount + p.shortWin.Error5xxCount
		longHardErrs := p.longWin.ErrorAuthCount + p.longWin.ErrorTimeoutCount + p.longWin.Error5xxCount

		// Check max active canaries/explorations across all groups this account belongs to (excluding self if already probing).
		ap := ResolveAccountEffectivePolicy(p.groupKeys, scCfg)
		hasSlot := true
		maxGrpCanaries := 0
		for _, gk := range p.groupKeys {
			cnt := activeCanariesByGroup[gk]
			if (p.prevState.CanaryStartedAt != nil || p.prevState.ExploreStartedAt != nil) && cnt > 0 {
				cnt--
			}
			if cnt >= ResolveEffectiveGroupPolicy(gk, scCfg).MaxCanariesPerGroup {
				hasSlot = false
			}
			if cnt > maxGrpCanaries {
				maxGrpCanaries = cnt
			}
		}

		groupHasOtherSched := len(p.groupKeys) > 0 && !(topoDegraded && groupMap == nil)
		groupCapExceeded := false
		var blocked []string
		for _, gk := range p.groupKeys {
			st := caps[gk]
			if st == nil {
				groupHasOtherSched = false
				continue
			}
			guard := CanCircuitBreakDisableInGroupV2(*st, ResolveEffectiveGroupPolicy(gk, scCfg), available[acc.ID], acc.Concurrency, acc.ConcurrencyKnown)
			if guard.BlockedByAccountFloor {
				groupHasOtherSched = false
			}
			if !guard.Allowed {
				groupCapExceeded = true
				blocked = mergeStringSlices(blocked, guard.BlockingReasons)
			}
		}
		if steady && p.evalOut.Health.SevereTTFTCircuitBreak {
			p.afterEvalState.PendingTTFTCircuitBreakTicks = max(3, v2Cfg.TTFTCircuitBreakConfirmTicks)
		}
		tearing := tierCandidates[i].Tearing
		tearingBlocked := len(tearing.Evidence) > 0 && !sliceContainsString(assign.TierReasons, GuardTagT1TearingFallbackLeader)
		damped := isZeroTrafficZombieProbeDamped(anti, bridge, acc.ID, p.shortWin, p.longWin, p.evalOut.Eval.Breakdown.ProbeAvailable, schedTestMap[acc.ID]) && !sliceContainsString(p.evalOut.Eval.Reasons, "confirmed_auth_error")
		ctrlOut, finalState := ApplyV2Control(V2ControlInput{ZeroTrafficProbeDamped: damped, ModelTearingBlocked: tearingBlocked,
			EffectiveTTFTCBEnabled: &ap.TTFTCircuitBreakEnabled, EffectiveTTFTCBAvgMs: ap.TTFTCircuitBreakAvgMs, EffectiveTTFTCBDisableSched: &ap.TTFTCircuitBreakDisableSchedulable, GroupHasCanarySlot: &hasSlot, GroupCBBlockingReasons: blocked,
			AccountID:                    acc.ID,
			CurrentPriority:              acc.Priority,
			Assignment:                   assign,
			Eval:                         p.evalOut,
			IsPinned:                     pinnedSet[acc.ID],
			AccountRuntimeStatus:         acc.Status,
			Schedulable:                  acc.Schedulable,
			IsRateLimitedNow:             isRateLimited,
			IsOverloadedNow:              isOverloaded,
			IsTempUnschedNow:             isTempUnsched,
			ShortWindowRequests:          p.shortWin.TotalRequests(),
			ShortWindowSuccesses:         p.shortWin.SuccessCount,
			ShortWindowHardErrors:        shortHardErrs,
			ShortWindowTTFTSamples:       p.shortWin.TTFTSampleCount,
			ShortWindowTTFTAvgMs:         p.shortWin.TTFTAvgMs,
			ShortWindowTTFTSlowCount:     p.shortWin.TTFTSlowCount,
			BurstHardErrors:              p.eRow.BurstHardErrorCount,
			BurstTTFTSamples:             p.uRow.BurstTTFTSampleCount,
			BurstTTFTAvgMs:               p.uRow.BurstTTFTAvgMs,
			BurstTTFTSlowCount:           p.uRow.BurstTTFTSlowCount,
			LongWindowSuccesses:          p.longWin.SuccessCount,
			LongWindowHardErrors:         longHardErrs,
			TTFTEnabled:                  ttftEnabled,
			AllowColdStartExplore:        allowColdStartExplore,
			GroupHasOtherSchedulablePeer: groupHasOtherSched,
			GroupCircuitBreakCapExceeded: groupCapExceeded,
			ForceIgnoreCooldown:          accForceIgnoreCooldown,
			BypassDwell:                  accBypassDwell,
			GroupCanariesActive:          maxGrpCanaries,
			ProbeBudgetRemaining:         probeBudgetRemaining,
		}, p.afterEvalState, scCfg, now)

		if inTarget {
			if ctrlOut.Hysteresis.ConsumedProbeBudget && probeBudgetRemaining > 0 {
				probeBudgetRemaining--
				// Only finalState commits a new probe. A skipped or failed write consumes no future budget.
				var starts []time.Time
				for _, at := range p.prevState.ProbeStarts {
					if !at.Before(now.Add(-time.Hour)) {
						starts = append(starts, at)
					}
				}
				finalState.ProbeStarts = append(starts, now)
			}
			if ctrlOut.ConsumedSlot && p.prevState.CanaryStartedAt == nil && p.prevState.ExploreStartedAt == nil {
				for _, gk := range p.groupKeys {
					activeCanariesByGroup[gk]++
				}
			}
			if ctrlOut.DisabledSchedulable && acc.Schedulable {
				for _, gk := range p.groupKeys {
					st := caps[gk]
					if st == nil {
						continue
					}
					if available[acc.ID] {
						st.RemainingAvailAccs--
						if acc.ConcurrencyKnown && acc.Concurrency > 0 {
							st.RemainingAvailConc -= acc.Concurrency
						}
					}
					st.PluginDisabledCount++
				}
			}
		}

		// Sync displayed health/tier cleanly when holding inside a plugin-managed circuit break
		// or when confirmed circuit break escalates to T5 Quarantine (with or without schedulable=false).
		// Hard DEAD parity: an account that transitioned to HealthStateDead is NEVER treated as live CB.
		livePrevCB := p.prevState.CircuitBrokenByPlugin && !acc.Schedulable && p.evalOut.Health.State != HealthStateDead
		displayHealthState := p.evalOut.Health.State
		displayTier := assign.Tier
		if p.evalOut.Health.State != HealthStateDead &&
			(finalState.CircuitBrokenByPlugin || livePrevCB ||
				ctrlOut.Hysteresis.PriorityAction == PriorityActionCircuitBreak) {
			displayHealthState = HealthStateQuarantined
			displayTier = TierQuarantine
			p.evalOut.Eval.Breakdown.HealthState = displayHealthState
			p.evalOut.Eval.Breakdown.AssignedTier = displayTier
		}

		if displayHealthState != HealthStateDead && displayHealthState != HealthStateQuarantined {
			p.evalOut.Eval.Breakdown.Transition = v2DeferredTransition(acc.Priority, displayTier, ctrlOut, v2Cfg.Tiers)
		}
		seenAt := now
		finalState.AccountID = acc.ID
		finalState.LastSeenActiveAt = &seenAt
		finalState.LastHeadTierIndex = v2HeadTierIndex(displayTier)
		health := p.evalOut.Health
		switch {
		case shortHardErrs > 0 || p.eRow.BurstHardErrorCount > 0 || p.longWin.ErrorAuthCount > 0 || p.medWin.ErrorAuthCount > 0 || health.ConfirmedAuthDead || health.SevereTTFTCircuitBreak || finalState.CircuitBrokenByPlugin || ctrlOut.CanaryState == "explore_aborted" || finalState.ManualDrainedAt != nil || displayHealthState == HealthStateDead || displayHealthState == HealthStateQuarantined:
			clearProvenGood(&finalState)
		case anti.EffectiveProvenGoodMemoryEnabled() && !tearingBlocked && displayHealthState == HealthStateHealthy && !health.OperationalDegraded && p.evalOut.Eval.DynamicScore >= anti.ProvenGoodMinScore && (p.shortWin.SuccessCount > 0 || health.OnlineProven && p.evalOut.Eval.Breakdown.EffectiveSamples >= 2):
			finalState.LastProvenGoodAt = &seenAt
			finalState.LastProvenGoodScore = round2(p.evalOut.Eval.DynamicScore)
			finalState.LastProvenGoodTier = displayTier
		case finalState.LastProvenGoodAt != nil && now.Sub(*finalState.LastProvenGoodAt) > time.Duration(anti.ProvenGoodMemoryHours)*time.Hour:
			clearProvenGood(&finalState)
		}
		hystStates[acc.ID] = finalState

		// For partial manual apply (len(targetFilter) > 0), never mutate stateFile.Accounts
		// for unselected accounts — preserve their original PendingDwellTicks, PendingTargetTier,
		// EMA, and circuit-break/canary state 100% verbatim.
		if inTarget {
			// For accounts not applying a priority/schedulable change in this tick, persist EMA, dwell
			// confirmation progress, circuit-break confirmation progress, manual override clears, and
			// demoted tracking WITHOUT prematurely committing simulated LastPriorityChangeAt / new CircuitBrokenByPlugin.
			obsState := p.afterEvalState
			obsState.LastProvenGoodAt, obsState.LastProvenGoodScore, obsState.LastProvenGoodTier = finalState.LastProvenGoodAt, finalState.LastProvenGoodScore, finalState.LastProvenGoodTier
			if !ctrlOut.Hysteresis.Changed {
				obsState.ExploreExtended = finalState.ExploreExtended
			}
			obsState.AccountID = acc.ID
			obsState.HealthState = displayHealthState
			if obsState.LastProjectedPriority <= 0 {
				obsState.LastProjectedPriority = acc.Priority
			}
			obsState.LastHeadTierIndex = v2HeadTierIndex(v2InferTierFromPriority(acc.Priority, v2Cfg.Tiers))
			obsState.LastSeenActiveAt = &seenAt
			// Propagate dwell & TTFT circuit-break confirmation progress so scheduled ticks accumulate cleanly.
			// When bypassDwell simulated an immediate change that has not yet been applied (e.g. failed upstream),
			// preserve prior dwell progress in obsState rather than clearing it prematurely.
			if accBypassDwell && ctrlOut.Hysteresis.Changed {
				obsState.PendingTargetTier = p.prevState.PendingTargetTier
				obsState.PendingTargetPrio = p.prevState.PendingTargetPrio
				obsState.PendingDwellTicks = p.prevState.PendingDwellTicks
				obsState.PendingCacheOnly = p.prevState.PendingCacheOnly
			} else {
				obsState.PendingTargetTier = finalState.PendingTargetTier
				obsState.PendingTargetPrio = finalState.PendingTargetPrio
				obsState.PendingDwellTicks = finalState.PendingDwellTicks
				obsState.PendingCacheOnly = finalState.PendingCacheOnly
			}
			// When a confirmed circuit-break action is pending apply, preserve prev confirmation count in
			// obsState so dry-run previews stay stably confirmed and transient Admin API failures retry promptly.
			if ctrlOut.Hysteresis.PriorityAction == PriorityActionCircuitBreak {
				obsState.PendingTTFTCircuitBreakTicks = p.prevState.PendingTTFTCircuitBreakTicks
			} else {
				obsState.PendingTTFTCircuitBreakTicks = finalState.PendingTTFTCircuitBreakTicks
			}
			// Propagate manual override clearance when operator re-enabled or disabled an account
			// that was previously circuit-broken by the plugin.
			stNorm := strings.ToLower(strings.TrimSpace(acc.Status))
			if p.prevState.CircuitBrokenByPlugin && !finalState.CircuitBrokenByPlugin && (acc.Schedulable || stNorm == "error" || stNorm == "disabled") {
				obsState.CircuitBrokenByPlugin = false
				obsState.CircuitBrokenAt = nil
				obsState.CircuitBreakResumeAt = nil
				obsState.CircuitBreakReason = ""
				obsState.CanaryFromCircuitBreak = false
			}
			// Propagate cold-start exploration completion when priority stayed identical (e.g. explored at P=1
			// and graduated directly into T1 Primary P=1) or when pinned/disabled cleared an active slot.
			if p.prevState.ExploreStartedAt != nil && finalState.ExploreStartedAt == nil && !ctrlOut.Hysteresis.Changed {
				obsState.ExploreStartedAt = nil
				obsState.ExploreCooldownUntil = finalState.ExploreCooldownUntil
				obsState.LastExploredAt = finalState.LastExploredAt
				obsState.ExploreFailCount = finalState.ExploreFailCount
				obsState.ExploreBaselineSucc = 0
				obsState.ExploreBaselineHardErrs = 0
				obsState.AssignedTier = finalState.AssignedTier
			}
			// Propagate canary completion, abort, expiration, or pin clearance when priority stayed identical
			// so a finished canary cannot permanently wedge the group's MaxCanariesPerGroup slot.
			if p.prevState.CanaryStartedAt != nil && finalState.CanaryStartedAt == nil && !ctrlOut.Hysteresis.Changed {
				obsState.CanaryStartedAt = nil
				obsState.CanaryFromCircuitBreak = false
				obsState.CanaryCooldownUntil = finalState.CanaryCooldownUntil
				obsState.CanaryFailCount = finalState.CanaryFailCount
				obsState.CircuitBreakFailCount = finalState.CircuitBreakFailCount
				obsState.CanaryBaselineSucc = 0
				obsState.CanaryBaselineHardErrs = 0
				obsState.ProbeTriggeredAt = finalState.ProbeTriggeredAt
				obsState.DemotedSince = finalState.DemotedSince
				obsState.AssignedTier = finalState.AssignedTier
			}
			// Reset circuit-break failure backoff once real online healthy traffic succeeds cleanly.
			if p.evalOut.Health.State == HealthStateHealthy && p.shortWin.SuccessCount >= 3 && shortHardErrs == 0 && !p.evalOut.Health.SevereTTFTCircuitBreak {
				obsState.CircuitBreakFailCount = 0
			}
			syncV2DemotedSince(&obsState, p.prevState, acc.Priority, v2Cfg.Tiers.Quarantine, now)
			stateFile.Accounts[p.idStr] = obsState
		}

		passRatePct := computeTestPassRatePct(p.latSig)
		probeRec := p.evalOut.Eval.ProbeRecommended || ctrlOut.Hysteresis.ProbeRecommended
		probeReason := p.evalOut.Eval.ProbeReason
		if probeReason == "" {
			probeReason = ctrlOut.Hysteresis.ProbeReason
		}

		longU := p.uRow.Long
		longTotalInput := telemetry.ComputeCacheTotalInputTokens(longU.InputTokens, longU.CacheCreationTokens, longU.CacheReadTokens)
		// Strict reconciliation: overview CacheHitRatePct matches 6h raw CacheReadTokens / CacheTotalInputTokens,
		// while ScoringCacheHitRatePct carries the 15m/1h/6h adaptive weighted eligible scoring rate.
		cacheHitRatePct := telemetry.ComputeCacheHitRatePct(longU.CacheReadTokens, longTotalInput)
		scoringCacheHitRatePct := copyFloat64Ptr(p.evalOut.Eval.Breakdown.CacheHitRatePct)
		longTPSEff, longTPSAvg, longTPSP50, longTPSSamples, longTPSSrc := telemetry.ResolveEffectiveTPS(
			longU.TPSSampleCount, longU.TPSOutputTokens, longU.TPSDecodeMs, longU.TPSP50,
			longU.E2ETPSSampleCount, longU.E2ETPSOutputTokens, longU.E2ETPSDurationMs,
		)
		effTPS := copyFloat64Ptr(p.evalOut.Eval.Breakdown.TPSValue)
		if effTPS == nil {
			effTPS = longTPSEff
		}
		avgTPS := copyFloat64Ptr(p.evalOut.Eval.Breakdown.TPSAvg)
		if avgTPS == nil {
			avgTPS = longTPSAvg
		}
		p50TPS := copyFloat64Ptr(p.evalOut.Eval.Breakdown.TPSP50)
		if p50TPS == nil {
			p50TPS = longTPSP50
		}
		tpsSrc := p.evalOut.Eval.Breakdown.TPSSource
		if tpsSrc == "" {
			tpsSrc = longTPSSrc
		}
		tpsSamp := p.evalOut.Eval.Breakdown.TPSSampleCount
		if tpsSamp == 0 {
			tpsSamp = longTPSSamples
		}
		tpsOutTok := longU.TPSOutputTokens
		tpsEffMs := longU.TPSDecodeMs
		if tpsSrc == telemetry.TPSSourceE2EFallback || (tpsOutTok == 0 && longU.E2ETPSOutputTokens > 0) {
			tpsOutTok = longU.E2ETPSOutputTokens
			tpsEffMs = longU.E2ETPSDurationMs
		}

		accGroupIDs := append([]int64{}, groupMap[acc.ID]...)
		accGroupNames := resolveAccountGroupNames(accGroupIDs, groupsByID)
		var concPtr *int
		if acc.ConcurrencyKnown {
			c := acc.Concurrency
			concPtr = &c
		}

		items[i] = AccountScoringOverviewItem{MatchedPolicyGroupKey: ap.MatchedPolicyGroupKey, EffectiveTTFTCircuitBreakAvgMs: &ap.TTFTCircuitBreakAvgMs,
			AccountID:        acc.ID,
			Name:             acc.Name,
			Platform:         acc.Platform,
			Type:             acc.Type,
			Status:           acc.Status,
			Schedulable:      acc.Schedulable,
			CurrentPriority:  acc.Priority,
			GroupIDs:         accGroupIDs,
			GroupKeys:        append([]string(nil), p.groupKeys...),
			GroupNames:       accGroupNames,
			Concurrency:      concPtr,
			ConcurrencyKnown: acc.ConcurrencyKnown,
			DynamicScore:     p.evalOut.Eval.DynamicScore,
			RawScore:         p.evalOut.Eval.RawScore,
			EMAScore:         p.evalOut.Eval.EMAScore,
			Confidence:       p.evalOut.Eval.ConfidenceLabel,
			ScoreBreakdown:   p.evalOut.Eval.Breakdown,
			WindowSamples: WindowSampleSummary{
				ShortRequests:  p.shortWin.TotalRequests(),
				MediumRequests: p.medWin.TotalRequests(),
				LongRequests:   p.longWin.TotalRequests(),
			},
			LatencyMsLatest:               copyInt64Ptr(p.evalOut.Eval.LatencyMsLatest),
			LatencyMsAvg:                  copyInt64Ptr(p.latSig.AvgLatencyMs),
			LatencyMsP50:                  copyInt64Ptr(p.latSig.P50LatencyMs),
			LatencyMsP95:                  copyInt64Ptr(p.latSig.P95LatencyMs),
			LatencyMsAgeSec:               copyInt64Ptr(p.evalOut.Eval.LatencyMsAgeSec),
			LatencySource:                 p.evalOut.Eval.LatencySource,
			ScheduledTestPassRatePct:      passRatePct,
			ScheduledTestBalanceFailCount: p.latSig.WindowBalanceFailCount,
			CacheHitRatePct:               cacheHitRatePct,
			ScoringCacheHitRatePct:        scoringCacheHitRatePct,
			InputTokens:                   longU.InputTokens,
			CacheReadTokens:               longU.CacheReadTokens,
			CacheCreationTokens:           longU.CacheCreationTokens,
			CacheTotalInputTokens:         longTotalInput,
			OutputTokens:                  longU.OutputTokens,
			TPSSampleCount:                tpsSamp,
			TPSAvg:                        avgTPS,
			TPSP50:                        p50TPS,
			TPSEffective:                  effTPS,
			TPSSource:                     tpsSrc,
			TPSOutputTokens:               tpsOutTok,
			TPSDecodeMs:                   tpsEffMs,
			TPSPenalty:                    p.evalOut.Eval.Breakdown.TPSPenalty,
			TTFTPenalty:                   p.evalOut.Eval.Breakdown.TTFTPenalty,
			ProbeRecommended:              probeRec,
			ProbeReason:                   probeReason,
			TargetPriorityRaw:             ctrlOut.Hysteresis.TargetPriorityRaw,
			ProjectedPriority:             ctrlOut.Hysteresis.ProjectedPriority,
			PriorityDelta:                 ctrlOut.Hysteresis.PriorityDelta,
			PriorityDirection:             ctrlOut.Hysteresis.PriorityDirection,
			PriorityAction:                ctrlOut.Hysteresis.PriorityAction,
			HysteresisStatus:              ctrlOut.Hysteresis.HysteresisStatus,
			CooldownRemainingSec:          ctrlOut.Hysteresis.CooldownRemainingSec,
			Pinned:                        pinnedSet[acc.ID],
			DemotedSince:                  formatTimeOpt(finalState.DemotedSince),
			LastAppliedAt:                 formatTimeOpt(finalState.LastAppliedAt),
			LastAppliedPriority:           copyIntPtr(finalState.LastAppliedPriority),
			HealthState:                   displayHealthState,
			AssignedTier:                  displayTier,
			GroupLeaderScore:              copyFloat64Ptr(assign.GroupLeaderScore),
			GroupRank:                     assign.GroupRank,
			GroupPoolSize:                 assign.GroupPoolSize,
			GroupPercentile:               assign.GroupPercentile,
			ModelTTFTRatio:                copyFloat64Ptr(p.evalOut.Eval.Breakdown.ModelTTFTRatio),
			DwellProgress:                 ctrlOut.DwellProgress,
			CanaryState:                   ctrlOut.CanaryState,
			CircuitBrokenByPlugin:         p.evalOut.Health.State != HealthStateDead && (finalState.CircuitBrokenByPlugin || livePrevCB),
			CircuitBreakResumeAt:          formatTimeOpt(finalState.CircuitBreakResumeAt),
			CircuitBreakReason:            finalState.CircuitBreakReason,
			TargetSchedulable:             copyBoolPtr(ctrlOut.Hysteresis.TargetSchedulable),
			ShortTTFTAvgMs:                copyIntPtr(p.shortWin.TTFTAvgMs),
			Reasons:                       mergeStringSlices(mergeStringSlices(p.evalOut.Eval.Reasons, assign.TierReasons), ctrlOut.Hysteresis.Reasons),
		}

		item := &items[i]
		item.burstFastDemote = health.BurstFastDemote
		item.GuardTags = collectGuardTags(item.Reasons, damped, item.CircuitBrokenByPlugin || health.SevereTTFTCircuitBreak)
		item.ModelTearingEvidence = tearing.Evidence
		item.ProvenGoodMemory = memoryView(finalState, anti, now)
		item.Causal = BuildCausalSnapshot(*item, p.prevState)
		item.Causal.setWindowMetrics(p.longWin)
		if item.Causal.Before.Tier == "" {
			item.Causal.Before.Tier = v2InferTierFromPriority(item.CurrentPriority, v2Cfg.Tiers)
		}
		setControls(&items[i], p.afterEvalState, p.evalOut.Health.ConfirmedAuthDead, scCfg, now)
		var cbResumeCopy *time.Time
		if finalState.CircuitBreakResumeAt != nil {
			t := finalState.CircuitBreakResumeAt.UTC()
			cbResumeCopy = &t
		}
		confirmTicks := v2Cfg.TTFTCircuitBreakConfirmTicks
		if confirmTicks <= 0 {
			confirmTicks = 3
		}
		alertAccounts[i] = AccountAlertSignal{
			AccountID:                    acc.ID,
			Name:                         acc.Name,
			Platform:                     acc.Platform,
			Status:                       acc.Status,
			Schedulable:                  acc.Schedulable,
			Priority:                     acc.Priority,
			GroupIDs:                     append([]int64(nil), accGroupIDs...),
			GroupKeys:                    append([]string(nil), p.groupKeys...),
			GroupNames:                   append([]string(nil), accGroupNames...),
			HealthState:                  displayHealthState,
			RawHealthState:               p.evalOut.Health.State,
			AssignedTier:                 displayTier,
			DynamicScore:                 p.evalOut.Eval.DynamicScore,
			ConfirmedAuthDead:            p.evalOut.Health.ConfirmedAuthDead,
			IsBalanceExhausted:           p.evalOut.Health.IsBalanceExhausted,
			SevereTTFTCircuitBreak:       p.evalOut.Health.SevereTTFTCircuitBreak,
			CircuitBrokenByPlugin:        livePrevCB,
			CircuitBreakReason:           finalState.CircuitBreakReason,
			CircuitBreakResumeAt:         cbResumeCopy,
			PriorityAction:               ctrlOut.Hysteresis.PriorityAction,
			HysteresisStatus:             ctrlOut.Hysteresis.HysteresisStatus,
			BurstFastDemote:              p.evalOut.Health.BurstFastDemote,
			BurstSuccesses:               p.uRow.BurstSuccessCount,
			BurstHardErrors:              p.eRow.BurstHardErrorCount,
			BurstVisibleHardErrors:       p.eRow.BurstVisibleHardErrorCount,
			ShortVisibleHardErrors:       computeShortVisibleHardErrors(p.shortWin),
			ShortTotalRequests:           p.shortWin.TotalRequests(),
			ShortSuccesses:               p.shortWin.SuccessCount,
			ShortAuthErrors:              p.shortWin.ErrorAuthCount,
			LatestProbeStatus:            p.latSig.LatestStatus,
			ShortTTFTAvgMs:               copyIntPtr(p.shortWin.TTFTAvgMs),
			TTFTCircuitBreakAvgMs:        ap.TTFTCircuitBreakAvgMs,
			TTFTCircuitBreakConfirmTicks: confirmTicks,
			IsRateLimitedNow:             isRateLimited,
			IsOverloadedNow:              isOverloaded,
			ManualDrained:                p.prevState.ManualDrainedAt != nil,
			IsTempUnschedNow:             isTempUnsched,
			ErrorMessage:                 derefString(acc.ErrorMessage),
			Reasons:                      append([]string(nil), items[i].Reasons...),
		}

		var liveCBResumeAt *time.Time
		if livePrevCB {
			if finalState.CircuitBreakResumeAt != nil {
				t := finalState.CircuitBreakResumeAt.UTC()
				liveCBResumeAt = &t
			} else if p.prevState.CircuitBreakResumeAt != nil {
				t := p.prevState.CircuitBreakResumeAt.UTC()
				liveCBResumeAt = &t
			}
		}
		isCBPlanned := p.evalOut.Health.State != HealthStateDead && acc.Schedulable && ctrlOut.DisabledSchedulable
		isCBConfirming := p.evalOut.Health.State != HealthStateDead && !livePrevCB && !isCBPlanned && finalState.PendingTTFTCircuitBreakTicks > 0
		topoInputs[i] = GroupTopologyAccountInput{
			Item:             items[i],
			RuntimeStatus:    acc.Status,
			Schedulable:      acc.Schedulable,
			RawHealthState:   p.evalOut.Health.State,
			PrevCBByPlugin:   p.prevState.CircuitBrokenByPlugin,
			IsCBPlanned:      isCBPlanned,
			IsCBConfirming:   isCBConfirming,
			IsTempUnschedNow: isTempUnsched,
			IsRateLimitedNow: isRateLimited,
			IsOverloadedNow:  isOverloaded,
			ManualDrained:    p.prevState.ManualDrainedAt != nil,
			LiveCBResumeAt:   liveCBResumeAt,
			CanaryActive:     p.prevState.CanaryStartedAt != nil || p.prevState.ExploreStartedAt != nil,
			Concurrency:      acc.Concurrency,
			ConcurrencyKnown: acc.ConcurrencyKnown,
			GroupIDs:         accGroupIDs,
			GroupKeys:        p.groupKeys,
		}
	}

	stateFile.UpdatedAt = now
	if !hasPartialTarget || stateFile.ScoringProfileHash == "" {
		stateFile.ScoringProfileHash = curProfileHash
	}
	topoGroups, topoSummary := BuildGroupSLATopology(topoInputs, groupsByID, scCfg, now)

	return &poolEvalResult{bridge: bridge,
		items:                 items,
		groups:                topoGroups,
		topoInputs:            topoInputs,
		topologyUnknown:       topoDegraded && groupMap == nil,
		groupSummary:          topoSummary,
		groupTopologyDegraded: topoDegraded,
		groupTopologyWarning:  topoWarning,
		stateFile:             stateFile,
		stateLoadDegraded:     stateLoadDegraded,
		stateLoadErr:          stateLoadErr,
		hystStates:            hystStates,
		groupsByID:            groupsByID,
		opsEnabled:            opsEnabled,
		aqCfg:                 aqCfg,
		scCfg:                 scCfg,
		alertAccounts:         alertAccounts,
		alertGroups:           topologySignals(topoGroups, topoInputs),
	}, nil
}

func v2HeadTierIndex(tier string) int {
	switch tier {
	case TierPrimary:
		return 0
	case TierSecondary:
		return 1
	default:
		return -1
	}
}

func v2DeferredTransition(priority int, target string, out V2ControlOutput, tiers telemetry.V2TierPrioritiesCfg) *telemetry.TierTransition {
	h := out.Hysteresis
	if priority <= 0 || h.ProjectedPriority != priority || h.PriorityDelta != 0 || (h.HysteresisStatus != HysteresisCooldown && h.HysteresisStatus != HysteresisDwellConfirming) {
		return nil
	}
	effective := v2InferTierFromPriority(priority, tiers)
	if effective == target || effective == "" || target == "" {
		return nil
	}
	return &telemetry.TierTransition{Effective: effective, Target: target, Status: h.HysteresisStatus, RemainingSec: h.CooldownRemainingSec, Progress: out.DwellProgress}
}

type tearingAssessment struct {
	Share    float64
	Severe   bool
	Evidence []ModelTearingEvidenceItem
}

func assessTearing(sig AccountModelHealthSignal, c telemetry.AntiNoiseV2Config) tearingAssessment {
	var out tearingAssessment
	if !c.EffectiveModelTearingT1GateEnabled() {
		return out
	}
	for _, m := range sig.CriticalModels {
		if m.CellStatus != "critical" || m.Requests24h < int64(c.ModelTearingMinReqs) || !(sig.HasRevenueBasis && m.RevenueSharePct >= c.ModelTearingMinRevenueSharePct || m.RequestSharePct >= c.ModelTearingMinRequestSharePct) {
			continue
		}
		if sig.HasRevenueBasis {
			out.Share += m.RevenueSharePct
		} else {
			out.Share += m.RequestSharePct
		}
		if len(out.Evidence) < 3 {
			out.Evidence = append(out.Evidence, ModelTearingEvidenceItem{Model: sanitizeCausalText(m.Model, 120), Requests24h: m.Requests24h, RequestSharePct: round2(m.RequestSharePct), RevenueSharePct: round2(m.RevenueSharePct), TTFTP95Ms: m.TTFTP95Ms, ErrorRatePct: m.ErrorRatePct, Flags: cleanStrings(m.Flags)})
		}
	}
	out.Severe = len(out.Evidence) >= 2 && out.Share >= c.ModelTearingSevereRevenueSharePct
	return out
}
func isZeroTrafficZombieProbeDamped(c telemetry.AntiNoiseV2Config, b resolvedModelHealthBridge, id int64, short, long WindowTelemetry, probe bool, test ScheduledTestAggRow) bool {
	if !c.EffectiveZeroTrafficProbeDampingEnabled() || short.TotalRequests() != 0 || long.TotalRequests() != 0 {
		return false
	}
	if b.DataFresh || b.Active {
		sig := b.Accounts[id]
		return sig.Traffic7dSuccessKnown && sig.Traffic7dSuccessTotal == 0 && (sig.HasZombiePlan || sig.ProbeTotal24h >= 4 && (sig.ProbeFailRate24hPct >= 50 || sig.ProbeFail24h*2 >= sig.ProbeTotal24h))
	}
	return probe && test.WindowTotalCount >= 5 && test.WindowFailCount*2 >= test.WindowTotalCount
}
func clearProvenGood(st *AccountScoringState) {
	st.LastProvenGoodAt = nil
	st.LastProvenGoodScore = 0
	st.LastProvenGoodTier = ""
}
func hasValidProvenGoodMemory(st AccountScoringState, c telemetry.AntiNoiseV2Config, now time.Time) bool {
	if !c.EffectiveProvenGoodMemoryEnabled() || st.LastProvenGoodAt == nil || st.LastProvenGoodScore < c.ProvenGoodMinScore {
		return false
	}
	age := now.Sub(*st.LastProvenGoodAt)
	return age >= 0 && age <= time.Duration(c.ProvenGoodMemoryHours)*time.Hour
}
func memoryView(st AccountScoringState, c telemetry.AntiNoiseV2Config, now time.Time) *ProvenGoodMemoryView {
	if st.LastProvenGoodAt == nil {
		return nil
	}
	return &ProvenGoodMemoryView{Active: hasValidProvenGoodMemory(st, c, now), LastProvenGoodAt: formatTimeOpt(st.LastProvenGoodAt), Score: st.LastProvenGoodScore, Tier: st.LastProvenGoodTier, RemainingHours: round2(max(0, float64(c.ProvenGoodMemoryHours)-now.Sub(*st.LastProvenGoodAt).Hours())), ExploreExtended: st.ExploreExtended}
}
func collectGuardTags(reasons []string, damped, broken bool) []string {
	tags := map[string]bool{}
	for _, r := range reasons {
		if _, ok := AllValidGuardTags[r]; ok {
			tags[r] = true
		}
		switch r {
		case "t1_shortboard_model_tearing":
			tags[GuardTagModelTearingBlockedT1] = true
		case "t2_cap_severe_model_tearing":
			tags[GuardTagModelTearingCappedT3] = true
		case "group_account_floor_protected", "group_concurrency_floor_protected", "group_concurrency_ratio_protected":
			tags[GuardTagGroupSLAFloorProtected] = true
		}
	}
	if damped {
		tags[GuardTagZeroTrafficProbeDamped] = true
	}
	if broken {
		tags[GuardTagTTFTCircuitBreak] = true
	}
	out := make([]string, 0, len(tags))
	for tag := range tags {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}
