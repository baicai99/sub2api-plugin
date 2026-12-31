package scoring

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestR10AuditNoopStripping_24hSim(t *testing.T) {
	s, repo, client, store, cfg := newTestServiceHarness(t)
	client.hasDefaultKey = true
	_, err := cfg.Update(func(c *telemetry.AccountQualityConfig) { c.Scoring.Enabled = true; c.Scoring.Scheduling.Mode = "auto" })
	if err != nil {
		t.Fatal(err)
	}
	now := s.NowUTC()
	s.startedAt = now
	s.nowFunc = func() time.Time { return now }
	repo.accounts = repo.accounts[:1]
	repo.accounts[0].Status = "error"
	repo.schedTests = nil
	ctx := context.Background()
	for tick := 0; tick < 2880; tick++ {
		repo.accounts[0].Priority = 950
		if tick%10 == 0 {
			repo.accounts[0].Priority = 600
		}
		rec, e := s.ApplyScheduling(ctx, PriorityApplyRequest{DryRun: boolPtr(false)}, ForwardedAuth{}, "auto")
		if e != nil || rec == nil || (rec.Summary.Applied == 1) != (tick%10 == 0) || s.heartbeat.NoopTicksSinceLastChange != int64(tick%10) {
			t.Fatalf("tick %d: %+v %v", tick, rec, e)
		}
		now = now.Add(30 * time.Second)
	}
	lines, e := readNonEmptyLines(store.AuditPath())
	info, err := os.Stat(store.AuditPath())
	if e != nil || err != nil || len(lines) != 288 || info.Size() >= 1<<20 {
		t.Fatalf("retention %d %#v %v %v", len(lines), info, err, e)
	}
	for _, line := range lines {
		var r PriorityAuditRecord
		if json.Unmarshal(line, &r) != nil || r.Summary.Applied != 1 || len(r.Changes) != 1 || r.Changes[0].Causal == nil || r.Changes[0].Status != "applied" {
			t.Fatalf("unexpected audit: %s", line)
		}
	}
	t.Logf("ticks=2880 noop=2592 audit=%d bytes=%d retained=100%% heartbeat=%d", len(lines), info.Size(), s.heartbeat.NoopTicksSinceLastChange)
	if _, e := s.ApplyScheduling(ctx, PriorityApplyRequest{DryRun: boolPtr(false)}, ForwardedAuth{}, "auto"); e != nil {
		t.Fatal(e)
	}
	restarted := NewService(repo, store, cfg, client, nil)
	if restarted.heartbeat.NoopTicksSinceLastChange != 10 {
		t.Fatalf("heartbeat after restart: %+v", restarted.heartbeat)
	}
	for i := 0; i < 51; i++ {
		if _, e := s.ApplyScheduling(ctx, PriorityApplyRequest{}, ForwardedAuth{}, "manual"); e != nil {
			t.Fatal(e)
		}
	}
	previews, e := readNonEmptyLines(store.DryRunPath())
	after, e2 := os.Stat(store.AuditPath())
	if e != nil || e2 != nil || len(previews) != 25 || after.Size() != info.Size() {
		t.Fatalf("dry-run isolation %d %v %v", len(previews), e, e2)
	}
	f, e := os.OpenFile(store.AuditPath(), os.O_APPEND|os.O_WRONLY, 0644)
	if e != nil {
		t.Fatal(e)
	}
	_, e = f.WriteString(`{"run_id":"legacy","trigger":"manual","executed_at":"2026-11-23T10:00:00Z","changes":[{"account_id":101,"status":"applied","old_priority":10,"new_priority":1}]}` + "\n{broken\n")
	if e != nil || f.Close() != nil {
		t.Fatal("legacy fixture write")
	}
	page, e := s.ListAuditFiltered(AuditListOptions{ChangesOnly: true})
	if e != nil || page.TotalAvailable != 289 || page.Entries[0].RunID != "legacy" || page.Heartbeat.NoopTicksSinceLastChange != 10 {
		t.Fatalf("legacy read %d %v", page.TotalAvailable, e)
	}
	rb, e := s.RollbackScheduling(ctx, PriorityRollbackRequest{RunID: "legacy"}, ForwardedAuth{})
	if e != nil || len(rb.Changes) != 1 || rb.Changes[0].NewPriority != 10 {
		t.Fatalf("legacy rollback %+v %v", rb, e)
	}
}

func TestR10AuditGuardEdges(t *testing.T) {
	state := emptyScoringState()
	for i, on := range []bool{true, true, false, true} {
		c := &CausalSnapshot{}
		if on {
			c.GuardTags = []string{GuardTagZeroTrafficProbeDamped}
		}
		kept := filterAuditChanges([]PriorityApplyChange{{AccountID: 133, Status: "skipped", Causal: c}}, nil, &state, true)
		if (len(kept) > 0) != (i == 0 || i == 3) || len(kept) > 0 && (kept[0].Status != "blocked_transition" || isRollbackableChange(kept[0])) {
			t.Fatalf("edge %d: %+v", i, kept)
		}
	}
}

func TestR10CausalRedaction(t *testing.T) {
	secret := "sk-test-secret123 Bearer eyJfixture.payload.sig https://u:p@h?token=abc"
	check := func(v any) {
		t.Helper()
		raw, _ := json.Marshal(v)
		for _, s := range []string{"sk-test-secret123", "eyJfixture", "u:p@", "abc"} {
			if strings.Contains(string(raw), s) {
				t.Fatal("credential in causal output")
			}
		}
	}
	check(BuildCausalSnapshot(AccountScoringOverviewItem{Reasons: []string{secret}, ModelTearingEvidence: []ModelTearingEvidenceItem{{Model: secret, Flags: []string{secret}}}}, AccountScoringState{}))
	s, _, client, st, _ := newTestServiceHarness(t)
	client.hasDefaultKey = true
	ctx := context.Background()
	rec, e := s.ApplyScheduling(ctx, PriorityApplyRequest{Reason: secret, DryRun: boolPtr(false), ForceIgnoreCooldown: true}, ForwardedAuth{}, "manual")
	if e != nil || rec.Summary.Applied == 0 {
		t.Fatal(e)
	}
	check(rec)
	rb, e := s.RollbackScheduling(ctx, PriorityRollbackRequest{RunID: rec.RunID, Reason: secret, DryRun: boolPtr(false)}, ForwardedAuth{})
	if e != nil {
		t.Fatal(e)
	}
	check(rb)
	raw, e := os.ReadFile(st.AuditPath())
	if e != nil {
		t.Fatal(e)
	}
	check(string(raw))
}

func TestR10CausalWaterfallIdentity_AllRegimes(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	next := now.Add(time.Hour)
	latency := int64(150)
	w := WindowTelemetry{SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: v2IntPtr(2000), TTFTP50Ms: v2IntPtr(1700), TTFTP95Ms: v2IntPtr(3100), CacheEligibleRequests: 50, CacheEligibleInputTokens: 100000, CacheReadTokens: 90000}
	var prior AccountScoringState
	maxErr := 0.0
	for i, name := range []string{"full", "missing", "imbalance", "bayes", "idle", "tps", "ttft", "runtime", "auth", "floor", "ema45", "ema120", "reset"} {
		x := w
		a := telemetry.AccountRuntimeRow{ID: 143, Status: "active", Schedulable: true, Priority: 10}
		probe := LatencySignal{LatestLatencyMs: &latency, LatestTestedAt: &now, LatestStatus: "success"}
		switch name {
		case "missing":
			probe = LatencySignal{}
		case "imbalance":
			x.CacheReadTokens = 0
		case "bayes":
			x = WindowTelemetry{SuccessCount: 1}
		case "idle":
			x = WindowTelemetry{}
			probe = LatencySignal{}
		case "tps":
			x.TPSSampleCount = 50
			x.TPSOutputTokens = 1000
			x.TPSDecodeMs = 1000000
		case "ttft":
			x.TTFTAvgMs = v2IntPtr(35000)
		case "runtime":
			a.RateLimitResetAt = &next
		case "auth":
			x = WindowTelemetry{ErrorCount: 10, ErrorAuthCount: 10}
		case "floor":
			a.RateLimitResetAt = &next
			a.OverloadUntil = &next
			a.TempUnschedulableUntil = &next
			x.TTFTAvgMs = v2IntPtr(50000)
			x.TPSSampleCount = 50
			x.TPSOutputTokens = 1000
			x.TPSDecodeMs = 1000000
			x.CacheReadTokens = 0
			x.ErrorCount = 100
			x.Error5xxCount = 100
		}
		gap := []time.Duration{45, 120, 121}
		if i >= 10 {
			last := now.Add(-gap[i-10] * time.Minute)
			prior.LastEvaluatedAt = &last
			prior.EMAScore = 30
			prior.HasEMA = true
		}
		ev, _ := EvaluateAccountV2(V2EvalInput{Base: AccountEvalInput{Account: a, OpsMonitoringEnabled: true, AuthImmediateUnhealthy: true, Thresholds: telemetry.DefaultConfig().Thresholds, Short: x, Medium: x, Long: x, Latency: probe}}, prior, cfg, now)
		e := ev.Eval
		c := BuildCausalSnapshot(AccountScoringOverviewItem{ScoreBreakdown: e.Breakdown, DynamicScore: e.DynamicScore, EMAScore: e.EMAScore, RawScore: e.RawScore}, prior)
		sum := 0.0
		for _, d := range c.Contributions {
			sum += d.WeightedPoints
			if i > 0 && d.DeltaVsPrev == nil {
				t.Fatal("missing baseline")
			}
		}
		sum += c.ImbalanceDelta + c.BayesShrinkageDelta - c.RuntimePenalty - c.TPSPenalty - c.TTFTPenalty + c.FloorClampDelta + c.HardCapDelta + c.EMASmoothingDelta
		maxErr = max(maxErr, math.Abs(sum-c.After.Score))
		if len(c.Contributions) != 5 || math.Abs(sum-c.ReconciledScore) > .01 || maxErr > .05 || name == "idle" && c.BayesShrinkageDelta != 72 || name == "ema45" && math.Abs(e.Breakdown.EMAAlphaUsed-(1-.75*math.Exp(-.5))) > .001 || name == "reset" && e.Breakdown.EMAAlphaUsed != 1 {
			t.Fatalf("%s %+v", name, c)
		}
		prior.LastCausalBaseline = c.baseline()
		t.Logf("%s am=%.2f imbalance=%.2f prior=%.2f runtime=%.2f tps=%.2f ttft=%.2f floor=%.2f cap=%.2f ema=%.2f", name, c.WeightedSum, c.ImbalanceDelta, c.BayesShrinkageDelta, c.RuntimePenalty, c.TPSPenalty, c.TTFTPenalty, c.FloorClampDelta, c.HardCapDelta, c.EMASmoothingDelta)
	}
	t.Logf("13 regimes max absolute error=%.5f", maxErr)
}

func TestR10ManualSnapshotReusesEvaluation(t *testing.T) {
	ms := 2100
	a := AccountScoringOverviewItem{AccountID: 1, DynamicScore: 89, EMAScore: 89, RawScore: 90,
		ScoreBreakdown: ScoreBreakdown{HasActiveEvidence: true, ObservedScore: 90, BayesScore: 90, ReliabilityEnabled: true, ReliabilityAvailable: true, ReliabilityScore: 90, ReliabilityWeightEff: 1},
		Causal:         &CausalSnapshot{After: CausalPoint{TTFTP95Ms: &ms}}}
	c := manualSnapshot(PriorityApplyChange{AccountID: 1, OldPriority: 10, NewPriority: 1}, GuardTagManualRollback, "restore", telemetry.DefaultScoringConfig(), []AccountScoringOverviewItem{a})
	if c.Before.Tier != TierSecondary || c.After.Tier != TierPrimary || c.Before.Score != 89 || c.After.Score != 89 || c.ReconciledScore != 89 || c.WeightedSum != 90 || c.Before.TTFTP95Ms == nil || *c.Before.TTFTP95Ms != ms || a.Causal.After.Priority != 0 {
		t.Fatalf("manual audit lost evaluation or modified cache: %+v", c)
	}
}
