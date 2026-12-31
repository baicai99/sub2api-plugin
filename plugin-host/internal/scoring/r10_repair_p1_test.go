package scoring

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func checkR10Peer(t *testing.T, current, peer, want int) {
	t.Helper()
	now := time.Now().UTC()
	good := now.Add(-time.Hour)
	state := AccountScoringState{LastProvenGoodAt: &good, LastProvenGoodScore: 99.2, LastProvenGoodTier: TierPrimary}
	in := V2ControlInput{AccountID: 478, CurrentPriority: current, Assignment: V2TierAssignment{Tier: TierStandby, TargetPriority: 50, GroupHighestActivePri: peer, GroupBestHealthyPri: 1}, AllowColdStartExplore: true, Schedulable: true, ProbeBudgetRemaining: 4, Eval: V2EvalOutput{Health: V2HealthAssessment{State: HealthStateIdle}}}
	changed := want != current
	for tick := 0; tick < 3; tick++ {
		out, next := ApplyV2Control(in, state, telemetry.DefaultScoringConfig(), now.Add(time.Duration(tick)*65*time.Minute))
		if out.Hysteresis.ProjectedPriority != want || out.Hysteresis.Changed != changed || out.ConsumedSlot != changed || out.Hysteresis.ConsumedProbeBudget != changed || (next.ExploreStartedAt != nil) != changed {
			t.Errorf("current=%d peer=%d want=%d got=%d changed=%v slot=%v budget=%v", current, peer, want, out.Hysteresis.ProjectedPriority, out.Hysteresis.Changed, out.ConsumedSlot, out.Hysteresis.ConsumedProbeBudget)
			return
		}
		if changed {
			break
		}
		state = next
	}
}

func TestR10ExploreNeverOutranksActivePeer(t *testing.T) {
	checkR10Peer(t, 10, 10, 10)
	checkR10Peer(t, 5, 10, 5)
	checkR10Peer(t, 50, 25, 25)
}

func TestR10ExploreIdleAndDegradedPoolHold(t *testing.T) {
	checkR10Peer(t, 50, 0, 50)
	checkR10Peer(t, 50, 200, 50)
}

func TestR10PurgeDoesNotPoisonHealth(t *testing.T) {
	for _, entry := range []string{"config", "pin", "intervention"} {
		t.Run(entry, func(t *testing.T) {
			h := newR6(t)
			gen := h.store.PurgeGen()
			check := func() {
				if p := h.PersistenceHealth(); !p.StateHealthy || !p.AuditHealthy || p.SafeGuardActive {
					t.Errorf("unhealthy after %s: %+v", entry, p)
				}
			}
			purge := func() {
				if e := h.PurgeAll(); e != nil {
					t.Fatal(e)
				}
			}
			switch entry {
			case "config":
				before := h.cfgStore.Get()
				after := before.Clone()
				after.Scoring.Enabled = !before.Scoring.Enabled
				purge()
				h.RecordConfigChangeAudit(before, after, telemetry.UpdateConfigOptions{AuditGeneration: &gen})
			case "pin":
				h.SetOnPriorityApplied(purge)
				r, e := h.SetAccountPinned(context.Background(), SchedulingPinRequest{AccountID: 101, Pinned: boolPtr(true)}, ForwardedAuth{})
				if e != nil || !r.Changed || len(r.PersistenceWarnings) != 0 {
					t.Errorf("pin %+v %v", r, e)
				}
			case "intervention":
				// Purge fences the write before waiting for the intervention's applyMu.
				done := make(chan error, 1)
				h.beforeReply = func(n int) {
					if n != 1 {
						return
					}
					go func() { done <- h.PurgeAll() }()
					deadline := time.Now().Add(3 * time.Second)
					for h.store.PurgeGen() == gen && time.Now().Before(deadline) {
						runtime.Gosched()
					}
				}
				h.SetOnPriorityApplied(check)
				r := h.run(t, liveR6("manual_drain"), "")
				select {
				case e := <-done:
					if e != nil {
						t.Fatal(e)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("purge did not complete")
				}
				if len(r.PersistenceWarnings) != 0 {
					t.Errorf("unexpected persistence warnings: %v", r.PersistenceWarnings)
				}
			}
			check()
			if _, e := os.Stat(h.store.AuditPath()); !os.IsNotExist(e) || h.store.PurgeGen() == gen {
				t.Fatal("stale audit or skipped purge", e)
			}
		})
	}
}

func TestR10PendingStateSurvivesTransientSave(t *testing.T) {
	s, repo, client, store, cfg := newTestServiceHarness(t)
	client.hasDefaultKey = true
	if _, e := cfg.Update(func(c *telemetry.AccountQualityConfig) { c.Scoring.Enabled = true; c.Scoring.Scheduling.Mode = "auto" }); e != nil {
		t.Fatal(e)
	}
	repo.accounts = repo.accounts[:1]
	repo.accounts[0].Status = "error"
	repo.accounts[0].Priority = 950
	repo.schedTests = nil
	now := s.NowUTC()
	s.heartbeat = AutoHeartbeatState{LastAppliedRunID: "prior", LastAppliedAt: &now, NoopTicksSinceLastChange: 7}
	store.testSaveStateHook = func() error { return os.ErrPermission }
	tick := func() {
		r, e := s.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: boolPtr(false)}, ForwardedAuth{}, "auto")
		if e != nil || r == nil {
			t.Fatal(e)
		}
	}
	tick()
	pending, _, ok := s.persistHealth.PendingState()
	if !ok || pending.AutoHeartbeat == nil {
		t.Error("pending state lost heartbeat")
	}
	store.testSaveStateHook = nil
	// Inspect disk immediately after Step A, before the second evaluation can write anything.
	var persisted ScoringStateFile
	store.testLoadStateHook = func() (StateLoadResult, bool) {
		b, e := os.ReadFile(store.StatePath())
		if e != nil || json.Unmarshal(b, &persisted) != nil {
			t.Error("step A did not restore state", e)
		}
		return StateLoadResult{}, false
	}
	tick()
	if h := persisted.AutoHeartbeat; h == nil || h.LastAppliedRunID != "prior" || h.NoopTicksSinceLastChange != 8 || h.LastTickAt == nil || h.LastAppliedAt == nil || h.LastNoopAt == nil {
		t.Errorf("step A lost heartbeat: %+v", h)
	}
	if _, _, ok := s.persistHealth.PendingState(); ok {
		t.Error("pending not cleared")
	}
}

func TestR10PendingStateDeepIsolation(t *testing.T) {
	now := time.Now().UTC()
	score, ms := 96.0, 800
	st := emptyScoringState()
	st.AutoHeartbeat = &AutoHeartbeatState{LastTickAt: &now, LastNoopAt: &now, LastAppliedAt: &now}
	st.Accounts["101"] = AccountScoringState{LastProvenGoodAt: &now, ProbeStarts: []time.Time{now}, ActiveEdgeGuardTags: []string{"edge"}, LastCausalBaseline: &AccountCausalBaseline{Point: CausalPoint{GroupLeaderScore: &score, ErrorRatePct: &score, CacheHitRatePct: &score, TTFTP95Ms: &ms}, DimWeighted: map[string]float64{"ttft": 11}}}
	tracker := newPersistenceHealthTracker()
	tracker.RecordStateSaveFailure(os.ErrPermission, now, &st, 1)
	mutate := func(x *ScoringStateFile) {
		a := x.Accounts["101"]
		b := a.LastCausalBaseline
		a.ProbeStarts[0] = time.Time{}
		a.ActiveEdgeGuardTags[0] = "changed"
		*a.LastProvenGoodAt = time.Time{}
		b.DimWeighted["ttft"] = 0
		*b.Point.GroupLeaderScore = 0
		*b.Point.CacheHitRatePct = 0
		*b.Point.ErrorRatePct = 0
		*b.Point.TTFTP95Ms = 0
		*x.AutoHeartbeat.LastTickAt = time.Time{}
		*x.AutoHeartbeat.LastAppliedAt = time.Time{}
		*x.AutoHeartbeat.LastNoopAt = time.Time{}
	}
	mutate(&st)
	for i := 0; i < 2; i++ {
		held, _, ok := tracker.PendingState()
		if !ok || held.AutoHeartbeat == nil {
			t.Fatal("missing heartbeat")
		}
		h := held.AutoHeartbeat
		a := held.Accounts["101"]
		b := a.LastCausalBaseline
		if h.LastNoopAt.IsZero() || h.LastTickAt.IsZero() || h.LastAppliedAt.IsZero() || a.LastProvenGoodAt.IsZero() || a.ProbeStarts[0].IsZero() || a.ActiveEdgeGuardTags[0] != "edge" || b.DimWeighted["ttft"] != 11 || *b.Point.GroupLeaderScore != 96 || *b.Point.ErrorRatePct != 96 || *b.Point.CacheHitRatePct != 96 || *b.Point.TTFTP95Ms != 800 {
			t.Fatal("pending state aliased", i)
		}
		mutate(held)
	}
}
