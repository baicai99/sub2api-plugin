package modelhealth

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/alerting"
	"sub2api-plugin-host/internal/telemetry"
)

type observer struct {
	calls atomic.Int32
	last  telemetry.ModelHealthEvaluation
}

func (o *observer) FinOpsPolicy() telemetry.FinOpsPolicySnapshot {
	return telemetry.FinOpsPolicySnapshot{Version: 1, MinLossUSD: 2}
}

func (o *observer) EvaluateModelHealth(e telemetry.ModelHealthEvaluation) { o.last = e; o.calls.Add(1) }
func TestWatchdogOLAPPoliteDeferralAndGracefulShutdown(t *testing.T) {
	f := &fakeSource{data: sampleData()}
	s := testService(t, f)
	o := &observer{}
	s.observer = o
	w := NewModelHealthWatchdog(s, func() bool { return true })
	w.run(context.Background())
	if o.calls.Load() != 1 || len(o.last.Cells) != 2 || o.last.Cells[0].TotalRequests != 25 || w.Snapshot().ActiveAnomalies != 1 {
		t.Fatal(o.last, w.Snapshot())
	}
	s.diagnostics = func(time.Time) telemetry.DBDiagnostics { return telemetry.DBDiagnostics{OLAPInflight: 3, OLAPMax: 4} }
	for range 100 {
		w.run(context.Background())
	}
	snap := w.Snapshot()
	if snap.LastStatus != "deferred_olap" || !snap.Stale || snap.ActiveAnomalies != 1 || snap.OLAPDeferredCount != 100 || o.calls.Load() != 1 || f.calls.Load() != 1 {
		t.Fatal(snap)
	}
	s.diagnostics = func(time.Time) telemetry.DBDiagnostics { return telemetry.DBDiagnostics{OLAPMax: 4} }
	started := make(chan struct{})
	f.hook = func(ctx context.Context, q query, bg bool) {
		if !bg || !q.recovered || !q.probeAudit {
			t.Error("invalid watchdog query")
		}
		close(started)
		<-ctx.Done()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.Start(ctx)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no background run")
	}
	cancel()
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("watchdog did not drain")
	}
	w.run(context.Background())
	if o.calls.Load() != 1 || f.calls.Load() != 2 {
		t.Fatal("cancelled tick published an alert")
	}
}

func TestWatchdogResetFencesOldData(t *testing.T) {
	f := &fakeSource{data: sampleData()}
	s := testService(t, f)
	o := &observer{}
	s.observer = o
	w := NewModelHealthWatchdog(s, func() bool { return true })
	f.hook = func(context.Context, query, bool) { w.Reset() }
	w.run(context.Background())
	if o.calls.Load() != 0 || w.Snapshot().LastStatus != "idle" {
		t.Fatal(w.Snapshot())
	}
}

func TestDetachedFlightDrained(t *testing.T) {
	started, done := make(chan struct{}), make(chan struct{})
	s := testService(t, &fakeSource{hook: func(ctx context.Context, _ query, _ bool) { close(started); <-ctx.Done(); close(done) }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	response := make(chan error, 1)
	go func() { _, err := s.matrix(ctx, query{window: "1h"}, s.config()); response <- err }()
	<-started
	cancel()
	if err := <-response; err != context.Canceled {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("caller cancellation reached detached fill")
	default:
	}
	deadline, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := s.Shutdown(deadline); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Fatal("flight outlived shutdown")
	}
}

func TestBalanceFailureMatrixWatchdogEngine(t *testing.T) {
	store, err := alerting.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine, err := alerting.NewEngine(store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	if _, err = engine.UpdatePolicy(alerting.PolicyUpdateRequest{Enabled: &enabled}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		message string
		zombie  bool
	}{{"余额不足 404", false}, {"404", true}} {
		d := sampleData()
		d.plans = []ProbePlanAuditItem{{AccountID: 1, PlanID: 9, ModelID: "old", Enabled: true, ConsecutiveFailures: 10, Fail24h: 10, Total24h: 10, LatestErrorSummary: tc.message}}
		m, p, err := buildMatrix(d, query{}, telemetry.DefaultConfig(), 2)
		if err != nil || len(p.Plans) != 1 {
			t.Fatal(err, p)
		}
		e := evaluation(time.Now(), engine.ModelHealthPolicy().Version, 5, &m, &p)
		if !tc.zombie && (p.Plans[0].Status != "failing" || m.Summary.ZombiePlanCount != 0 || !e.Plans[0].BalanceInsufficient || e.Plans[0].DiagnosisCode != "balance_insufficient") {
			t.Fatal(p, e)
		}
		engine.EvaluateModelHealth(e)
		if engine.IsEntityFiring(alerting.EventProbeZombieStorm, "probe_zombie:account:1:plan:9") != tc.zombie {
			t.Fatal(tc, e)
		}
	}
}
