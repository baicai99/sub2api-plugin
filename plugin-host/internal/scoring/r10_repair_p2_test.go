package scoring

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestR10BoundedGuardFilterAndCanonicalNumbers(t *testing.T) {
	h := newR6(t)
	h.run(t, liveR6("manual_drain"), "")
	handler := NewHandler(h.Service, nil)
	for _, query := range []string{"guard_tag=" + strings.Repeat("manual_pin,", len(AllValidGuardTags)) + "manual_pin", "guard_tag=" + strings.Repeat("manual_pin,", 9999) + "manual_pin", "account_id=%2B101", "account_id=+101", "limit=+", "limit=%2B1", "limit=+1"} {
		w := httptest.NewRecorder()
		handler.handleSchedulingAudit(w, httptest.NewRequest("GET", "/?"+query, nil))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "INVALID_ARGUMENT") {
			t.Errorf("query length %d got %d", len(query), w.Code)
		}
	}
	w := httptest.NewRecorder()
	handler.handleSchedulingAudit(w, httptest.NewRequest("GET", "/?guard_tag=manual_pin,manual_intervention,manual_pin", nil))
	var env struct{ Data AuditListResult }
	if json.Unmarshal(w.Body.Bytes(), &env) != nil || w.Code != 200 || env.Data.GuardTag != "manual_pin,manual_intervention" || len(env.Data.Entries) != 1 {
		t.Fatal(w.Body.String())
	}
	r := httptest.NewRequest("GET", "/?limit=%2B1", nil)
	r.SetPathValue("id", "101")
	w = httptest.NewRecorder()
	handler.handleAccountCausalTimeline(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}

func TestR10AbortedProbeAndT3Cutover(t *testing.T) {
	items := make([]AccountScoringOverviewItem, 9)
	for i := range items {
		items[i] = AccountScoringOverviewItem{AccountID: int64(i + 1), Status: "active", Schedulable: true, CurrentPriority: 1, ProjectedPriority: 200, PriorityDelta: 199}
	}
	items[6].CanaryState = "explore_aborted"
	items[7].CanaryState = "aborted_backoff"
	items[8].GuardTags = []string{GuardTagModelTearingCappedT3}
	items[8].ProjectedPriority = 50
	items[8].PriorityDelta = 49
	plans := buildPriorityPlans(items, telemetry.DefaultScoringConfig(), nil, true)
	writes := 0
	for i, p := range plans {
		if p.SkipReason == "" {
			writes++
		}
		if i >= 6 && (p.SkipReason != "" || p.emergency != (i != 8)) {
			t.Fatal(i, p)
		}
	}
	if writes != 5 {
		t.Fatal(writes)
	}
}

func TestR10DampingUsesFreshBridgeWithoutTearing(t *testing.T) {
	c := telemetry.DefaultScoringConfig().EffectiveAntiNoiseV2()
	c.ModelTearingT1GateEnabled = boolPtr(false)
	now := time.Now()
	sig := r10Tearing(50, true)
	sig.Traffic7dSuccessKnown = true
	sig.HasZombiePlan = true
	snap := ModelHealthBridgeSnapshot{GeneratedAt: now, LastStatus: "ok", Accounts: map[int64]AccountModelHealthSignal{485: sig}}
	damp := func(probe bool) bool {
		b := resolveBridge(&snap, c, now)
		if b.Status != "disabled" || b.Active || len(assessTearing(b.Accounts[485], c).Evidence) > 0 {
			t.Fatal(b)
		}
		return isZeroTrafficZombieProbeDamped(c, b, 485, WindowTelemetry{}, WindowTelemetry{}, probe, ScheduledTestAggRow{WindowTotalCount: 8, WindowFailCount: 8})
	}
	if !damp(false) {
		t.Fatal("lost zombie plan")
	}
	sig.Traffic7dSuccessTotal = 1
	snap.Accounts[485] = sig
	if damp(true) {
		t.Fatal("ignored seven-day success")
	}
	snap.GeneratedAt = now.Add(-16 * time.Minute)
	if !damp(true) {
		t.Fatal("stale bridge did not fall back")
	}
}

func TestR10OverviewCloneIsolation(t *testing.T) {
	ms, pct, at := 800, 90.0, "now"
	evidence := []ModelTearingEvidenceItem{{Flags: []string{"critical"}, TTFTP95Ms: &ms, ErrorRatePct: &pct}}
	a := AccountScoringOverviewItem{GuardTags: []string{"guard"}, ProvenGoodMemory: &ProvenGoodMemoryView{Active: true, LastProvenGoodAt: &at}, ModelTearingEvidence: evidence, Causal: &CausalSnapshot{Before: &CausalPoint{GroupLeaderScore: &pct}, After: CausalPoint{TTFTP95Ms: &ms}, ModelTearingEvidence: evidence, GuardTags: []string{"nested"}, Reasons: []string{"reason"}, Contributions: []CausalContribution{{DeltaVsPrev: &pct}}}}
	b := cloneAccountOverviewItem(a)
	b.GuardTags[0] = ""
	b.ProvenGoodMemory.Active = false
	*b.ProvenGoodMemory.LastProvenGoodAt = ""
	*b.ModelTearingEvidence[0].TTFTP95Ms = 0
	b.ModelTearingEvidence[0].Flags[0] = ""
	*b.Causal.Before.GroupLeaderScore = 0
	*b.Causal.After.TTFTP95Ms = 0
	*b.Causal.ModelTearingEvidence[0].ErrorRatePct = 0
	b.Causal.GuardTags[0] = ""
	b.Causal.Reasons[0] = ""
	*b.Causal.Contributions[0].DeltaVsPrev = 0
	if a.GuardTags[0] != "guard" || !a.ProvenGoodMemory.Active || at != "now" || ms != 800 || pct != 90 || a.ModelTearingEvidence[0].Flags[0] != "critical" || a.Causal.GuardTags[0] != "nested" || a.Causal.Reasons[0] != "reason" {
		t.Fatal("overview mutated")
	}
}

func TestR10ManualAndRollbackRefreshBaseline(t *testing.T) {
	h := newR6(t)
	q := liveR6("manual_drain")
	q.TargetPriority = v2IntPtr(600)
	r := h.run(t, q, "")
	check := func(want int) {
		st := h.state(t)
		next := BuildCausalSnapshot(AccountScoringOverviewItem{}, st)
		if st.LastCausalBaseline == nil || next.Before.Priority != want || next.Before.Tier != v2InferTierFromPriority(want, h.cfgStore.Get().EffectiveScoring().EffectiveV2().Tiers) {
			t.Fatal(want, next.Before)
		}
	}
	check(600)
	if _, e := h.RollbackScheduling(context.Background(), PriorityRollbackRequest{RunID: r.RunID, DryRun: boolPtr(false)}, ForwardedAuth{}); e != nil {
		t.Fatal(e)
	}
	check(r.Before.Priority)
}

func TestR10NoPositiveCausalPenalties(t *testing.T) {
	for _, cap := range []*float64{nil, v2FloatPtr(90), v2FloatPtr(15)} {
		b := ScoreBreakdown{HardCap: cap, HasActiveEvidence: true, ObservedScore: 89.99, BayesScore: 89.99, ReliabilityScore: 89.98, ReliabilityWeightEff: 1}
		raw := 90.0
		if cap != nil {
			raw = min(raw, *cap)
		}
		c := BuildCausalSnapshot(AccountScoringOverviewItem{ScoreBreakdown: b, RawScore: raw, EMAScore: raw, DynamicScore: raw}, AccountScoringState{})
		if c.ImbalanceDelta > 0 || c.HardCapDelta > 0 || cap == nil && c.HardCapDelta != 0 || math.Abs(c.ReconciledScore-c.After.Score) > .05 {
			t.Fatal(c)
		}
	}
}

func TestR10HeartbeatOnlyAdvancesWithWrites(t *testing.T) {
	s := &Service{}
	now := time.Now().UTC()
	s.recordAutoHeartbeat(now, "written", false, PriorityAuditSummary{Applied: 1})
	s.recordAutoHeartbeat(now.Add(time.Minute), "noop", true, PriorityAuditSummary{})
	for _, summary := range []PriorityAuditSummary{{Failed: 1}, {Skipped: 1}} {
		hb, _ := s.recordAutoHeartbeat(now.Add(time.Hour), "ignored", false, summary)
		if hb.LastAppliedRunID != "written" || !hb.LastAppliedAt.Equal(now) || hb.NoopTicksSinceLastChange != 1 {
			t.Fatal(hb)
		}
	}
	hb, _ := s.recordAutoHeartbeat(now.Add(2*time.Hour), "partial", false, PriorityAuditSummary{PartialFailed: 1})
	if hb.LastAppliedRunID != "partial" || hb.NoopTicksSinceLastChange != 0 {
		t.Fatal(hb)
	}
}

func TestR10StepTwoBusinessErrorRedaction(t *testing.T) {
	h := newR6(t)
	h.fail[2] = `{"code":12,"message":"Bearer eyJfixture.payload.sig"}`
	changes, _ := h.syncClient.(*Sub2APIAdminClient).ExecutePriorityPlanWithGuard(context.Background(), []PriorityChangePlan{{AccountID: 101, OldPriority: 10, NewPriority: 600, OldSchedulable: true, TargetSchedulable: boolPtr(false)}}, ForwardedAuth{}, false, nil)
	if len(changes) != 1 || changes[0].Status != "failed" || changes[0].Reason != "upstream_business_error_12; priority_compensated" || strings.Contains(changes[0].Reason, "eyJfixture") {
		t.Fatal(changes)
	}
}
