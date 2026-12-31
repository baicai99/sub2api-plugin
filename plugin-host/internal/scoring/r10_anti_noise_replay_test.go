package scoring

import (
	"bytes"
	"context"
	"math"
	"os"
	"slices"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func r10Tearing(share float64, multi bool) AccountModelHealthSignal {
	sig := AccountModelHealthSignal{AccountID: 485, HasRevenueBasis: true, CriticalModels: []ModelTearingModelSignal{
		{Model: "gpt-6.3-astra", CellStatus: "critical", Requests24h: 27, RequestSharePct: 27, RevenueSharePct: share, TTFTP95Ms: v2IntPtr(34244)},
	}}
	if multi {
		sig.CriticalModels = append(sig.CriticalModels, ModelTearingModelSignal{Model: "gpt-6.2-sol", CellStatus: "critical", Requests24h: 29, RequestSharePct: 29, RevenueSharePct: 25, TTFTP95Ms: v2IntPtr(72480)})
	}
	return sig
}

func TestR10ProductionSnapshotReplay(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	anti := cfg.EffectiveAntiNoiseV2()
	now := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	t.Run("485-pro-nyro", func(t *testing.T) {
		healthy := func(id int64, score float64) V2TierCandidate {
			c := cacheCandidate(id, score)
			c.Eval.Eval.Breakdown.CacheRateScore = 98
			c.Eval.Eval.Breakdown.EffectiveSamples = 30
			return c
		}
		x, y := healthy(485, 99), healthy(111, 95)
		x.Tearing = assessTearing(r10Tearing(30, false), anti)
		assign := func() map[int64]V2TierAssignment { return AssignV2GroupTiers([]V2TierCandidate{x, y}, cfg) }
		if a := assign()[485]; a.Tier != TierSecondary || !slices.Contains(a.TierReasons, "t1_shortboard_model_tearing") {
			t.Fatal(a)
		}
		x.Tearing = assessTearing(r10Tearing(30, true), anti)
		if a := assign()[485]; a.Tier != TierStandby || !slices.Contains(a.TierReasons, "t2_cap_severe_model_tearing") {
			t.Fatal(a)
		}
		y.Tearing = assessTearing(r10Tearing(25, true), anti)
		a := assign()
		if a[111].Tier != TierPrimary || a[485].Tier != TierStandby || !slices.Contains(a[111].TierReasons, GuardTagT1TearingFallbackLeader) {
			t.Fatal(a)
		}
		svc, _, _, _, _ := newTestServiceHarness(t)
		svc.SetModelHealthBridge(func() ModelHealthBridgeSnapshot {
			return ModelHealthBridgeSnapshot{LastStatus: "ok", GeneratedAt: svc.NowUTC().Add(-16 * time.Minute)}
		})
		if d := svc.ModelTearingBridgeDiagnostics(); d.Status != "stale_bypassed" {
			t.Fatal(d)
		}
		t.Log("single=T2 multi=T3 all-torn=one T1 age=16m stale_bypassed")
	})
	t.Run("478-fast-aigo0", func(t *testing.T) {
		goodAt := now.Add(-24 * time.Hour)
		prev := AccountScoringState{LastProvenGoodAt: &goodAt, LastProvenGoodScore: 99.2, LastProvenGoodTier: TierPrimary}
		in := V2ControlInput{AccountID: 478, CurrentPriority: 50, Assignment: V2TierAssignment{Tier: TierStandby, TargetPriority: 50, GroupHighestActivePri: 10, GroupBestHealthyPri: 10}, AllowColdStartExplore: true, Schedulable: true, ProbeBudgetRemaining: 4, Eval: V2EvalOutput{Health: V2HealthAssessment{State: HealthStateIdle}}}
		for _, p := range []int{1, 10} {
			in.Assignment.GroupHighestActivePri = p
			out, _ := ApplyV2Control(in, prev, cfg, now)
			if out.Hysteresis.ProjectedPriority != p || !out.Hysteresis.ConsumedProbeBudget || !slices.Contains(out.Hysteresis.Reasons, GuardTagProvenGoodExploreAligned) {
				t.Fatal(out)
			}
		}
		for _, block := range []string{"slot", "budget", "tearing"} {
			b := in
			switch block {
			case "slot":
				b.GroupCanariesActive = 1
			case "budget":
				b.ProbeBudgetRemaining = 0
			case "tearing":
				b.ModelTearingBlocked = true
			}
			if o, _ := ApplyV2Control(b, prev, cfg, now); o.ConsumedSlot || o.Hysteresis.ConsumedProbeBudget {
				t.Fatal(block, o)
			}
		}
		_, active := ApplyV2Control(in, prev, cfg, now)
		in.CurrentPriority = 10
		off := cfg.Clone()
		off.AntiNoiseV2.ExploreIdleExtensionEnabled = boolPtr(false)
		if _, st := ApplyV2Control(in, active, off, now.Add(10*time.Minute)); st.ExploreStartedAt != nil || st.ExploreExtended {
			t.Fatal("extension disabled")
		}
		out, extended := ApplyV2Control(in, active, cfg, now.Add(10*time.Minute))
		if !extended.ExploreExtended || out.Hysteresis.Changed || !out.ConsumedSlot || out.Hysteresis.ConsumedProbeBudget {
			t.Fatal(out)
		}
		out, expired := ApplyV2Control(in, extended, cfg, now.Add(20*time.Minute))
		if expired.ExploreStartedAt != nil || expired.ExploreExtended || out.Hysteresis.ProjectedPriority != 50 || expired.ExploreFailCount != 0 || expired.ExploreCooldownUntil == nil || expired.ExploreCooldownUntil.Sub(now) != 65*time.Minute {
			t.Fatal(expired)
		}
		for i, mins := range []int{120, 240, 360} {
			failure := in
			failure.BurstHardErrors = 1
			active.ExploreFailCount = i
			at := now.Add(time.Minute)
			o, st := ApplyV2Control(failure, active, cfg, at)
			if st.LastProvenGoodAt != nil || st.ExploreStartedAt != nil || st.ExploreCooldownUntil == nil || st.ExploreCooldownUntil.Sub(at) != time.Duration(mins)*time.Minute || o.Hysteresis.ProjectedPriority < 200 {
				t.Fatal(st, o)
			}
		}
		in.ShortWindowSuccesses = 2
		in.Assignment.Tier = TierPrimary
		in.Assignment.TargetPriority = 1
		out, graduated := ApplyV2Control(in, extended, cfg, now.Add(12*time.Minute))
		if graduated.ExploreStartedAt != nil || out.Hysteresis.ProjectedPriority != 1 || graduated.ExploreExtended {
			t.Fatal(out)
		}
		t.Log("alignment=10/1 extension=10+10m idle=45m 2 successes=T1 hard-error=T4 backoff=120/240/360m")
	})
	t.Run("143-pro-aigo0", func(t *testing.T) {
		v := cfg.EffectiveV2()
		if v.MinProvenSamples != 2 || anti.OnlineProvenMinSamples != 5 {
			t.Fatal("individual/group thresholds")
		}
		x := cacheCandidate(143, 95)
		for n := 2; n <= 5; n++ {
			x.Eval.Eval.Breakdown.EffectiveSamples = float64(n)
			if v2BuildGroupPoolInfo([]V2TierCandidate{x}, v, false, 5).HasOnlineProven != (n == 5) {
				t.Fatal(n)
			}
		}
		ref := ModelPeerBaselines{ByModel: map[string]ModelPeerRef{"sol": {AccountCount: 2, RefTTFTP95Ms: 1500, PoolTTFTSamples: 6}}}
		for n := int64(1); n <= 3; n++ {
			if _, ok := ComputeAccountModelTTFTRatio([]AccountModelStatsRow{{Model: "sol", TTFTSampleCount: n, TTFTP95Ms: v2IntPtr(15000)}}, ref); ok != (n >= 3) {
				t.Fatal(n)
			}
		}
		prev := now.Add(-45 * time.Minute)
		w := WindowTelemetry{SuccessCount: 1, TTFTSampleCount: 1, TTFTAvgMs: v2IntPtr(13000), TTFTP95Ms: v2IntPtr(13000)}
		ev, _ := EvaluateAccountV2(V2EvalInput{Base: AccountEvalInput{Account: x.Account, Short: w, Medium: w, Long: w}}, AccountScoringState{HasEMA: true, EMAScore: 95, LastEvaluatedAt: &prev}, cfg, now)
		if math.Abs(ev.Eval.Breakdown.EMAAlphaUsed-(1-(1-cfg.EMA.AlphaDown)*math.Exp(-.5))) > .0001 {
			t.Fatal(ev.Eval.Breakdown.EMAAlphaUsed)
		}
		t.Logf("45m alpha=%.4f relativeTTFT=3 individual=2 group=5", ev.Eval.Breakdown.EMAAlphaUsed)
	})
	t.Run("133-loomex", func(t *testing.T) {
		bridge := resolvedModelHealthBridge{Active: true, Accounts: map[int64]AccountModelHealthSignal{133: {Traffic7dSuccessKnown: true, ProbeTotal24h: 100, ProbeFail24h: 86, ProbeFailRate24hPct: 86}}}
		damped := isZeroTrafficZombieProbeDamped(anti, bridge, 133, WindowTelemetry{}, WindowTelemetry{}, true, ScheduledTestAggRow{})
		if !damped || isZeroTrafficZombieProbeDamped(anti, bridge, 133, WindowTelemetry{SuccessCount: 1}, WindowTelemetry{}, true, ScheduledTestAggRow{}) {
			t.Fatal("traffic gate")
		}
		in := V2ControlInput{AccountID: 133, CurrentPriority: 50, ZeroTrafficProbeDamped: damped, AllowColdStartExplore: true, Schedulable: true, ProbeBudgetRemaining: 4, Assignment: V2TierAssignment{GroupBestHealthyPri: 1}}
		var state AccountScoringState
		writes := 0
		for i := 0; i < 432; i++ {
			in.Eval.Health = V2HealthAssessment{State: HealthStateDead, BurstFastDemote: true}
			in.Assignment.Tier, in.Assignment.TargetPriority = TierDead, 950
			if i%7 == 6 {
				in.Eval.Health = V2HealthAssessment{State: HealthStateIdle}
				in.Assignment.Tier, in.Assignment.TargetPriority = TierStandby, 50
			}
			o, st := ApplyV2Control(in, state, cfg, now.Add(time.Duration(i)*30*time.Second))
			if o.Hysteresis.ConsumedProbeBudget || o.ConsumedSlot || i < 2 && o.Hysteresis.Changed {
				t.Fatal(i, o)
			}
			if o.Hysteresis.Changed {
				writes++
				in.CurrentPriority = o.Hysteresis.ProjectedPriority
			}
			state = st
		}
		if writes != 1 {
			t.Fatal(writes)
		}
		t.Logf("3.6h 432 ticks writes=%d probe budget=0", writes)
	})
	t.Run("cutover", func(t *testing.T) {
		sc := cfg.Clone()
		sc.AntiNoiseV2 = nil
		if cfg.ScoringProfileHash() != sc.ScoringProfileHash() {
			t.Fatal("profile version drift")
		}
		items := make([]AccountScoringOverviewItem, 16)
		for i := range items {
			items[i] = AccountScoringOverviewItem{AccountID: int64(i + 1), Status: "active", Schedulable: true, CurrentPriority: 50, ProjectedPriority: 1, PriorityDelta: -49}
		}
		items[13].GuardTags = []string{GuardTagProvenGoodExploreAligned}
		items[14].GuardTags = []string{GuardTagModelTearingBlockedT1}
		items[14].ProjectedPriority, items[14].PriorityDelta = 200, 150
		items[15].HealthState = HealthStateDead
		plans := buildPriorityPlans(items, cfg, nil, true)
		var normal, emergency int
		for _, p := range plans {
			if p.SkipReason != "" {
				continue
			}
			if p.emergency {
				emergency++
			} else {
				normal++
			}
		}
		if normal != 3 || emergency != 1 || plans[13].SkipReason != "" || plans[14].SkipReason != "" {
			t.Fatal(normal, emergency)
		}
		t.Log("startup non-emergency=3/15 urgent=1/1 profile unchanged")
	})
}

func TestR10WhatIfBridgeIsolation(t *testing.T) {
	s, r, _, _ := r7Pool(t, 6)
	if err := s.store.SaveState(emptyScoringState()); err != nil {
		t.Fatal(err)
	}
	if err := s.store.AppendAudit(PriorityAuditRecord{RunID: "fixture"}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.SetModelHealthBridge(func() ModelHealthBridgeSnapshot {
		calls++
		return ModelHealthBridgeSnapshot{GeneratedAt: s.NowUTC(), LastStatus: "ok", Accounts: map[int64]AccountModelHealthSignal{105: r10Tearing(30, true)}}
	})
	paths := []string{s.store.StatePath(), s.store.AuditPath()}
	read := func(path string) ([]byte, time.Time) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return data, fi.ModTime()
	}
	for _, p := range paths {
		orig, at := read(p)
		defer func() {
			data, mtime := read(p)
			if !bytes.Equal(data, orig) || !mtime.Equal(at) {
				t.Error("sandbox modified", p)
			}
		}()
	}
	anti := telemetry.DefaultScoringConfig().EffectiveAntiNoiseV2()
	anti.ModelTearingT1GateEnabled = boolPtr(false)
	anti.ProvenGoodMemoryEnabled = boolPtr(false)
	anti.ExploreIdleExtensionEnabled = boolPtr(false)
	anti.CacheTokenWeightedBaselineEnabled = boolPtr(false)
	anti.CacheSmoothDampingEnabled = boolPtr(false)
	anti.ZeroTrafficProbeDampingEnabled = boolPtr(false)
	anti.OnlineProvenMinSamples = 2
	anti.RelativeTTFTMinSamples = 2
	anti.EMAResetGapMinutes = 30
	out, err := s.RunWhatIf(context.Background(), WhatIfRequest{AntiNoiseV2: &anti})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || r.calls.Load() != 1 || out.AccountDiffSummary.T1TearingBlockedBefore != 1 || out.AccountDiffSummary.T1TearingBlockedAfter != 0 || out.AccountDiffSummary.NetPromotedCount != 1 {
		t.Fatalf("calls=%d, summary=%+v diffs=%+v", calls, out.AccountDiffSummary, out.AccountDiffs)
	}
	for _, d := range out.AccountDiffs {
		if d.AccountID == 105 && (!d.GuardTagsChanged || d.NetPriorityDelta != -49) {
			t.Fatal(d)
		}
	}
	t.Logf("shared snapshot calls=%d blocked=1→0 net promotions=1 writes=0", calls)
}
