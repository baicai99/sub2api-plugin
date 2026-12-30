package scoring

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgconn"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sub2api-plugin-host/internal/auth"
	"sub2api-plugin-host/internal/telemetry"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestR8GuardrailAndPolicyCache(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	hash := ComputeDailyPolicyHash(cfg)
	cfg.FinOps = nil
	if ComputeDailyPolicyHash(cfg) != hash {
		t.Fatal("legacy hash")
	}
	f := cfg.EffectiveFinOps()
	cfg.FinOps = &f
	f.Watchdog.GroupOverrides["group:1"] = telemetry.FinOpsGroupOverride{DailyBudgetUSD: r8Pct(99)}
	f.Watchdog.IntervalMinutes = 20
	if ComputeDailyPolicyHash(cfg) != hash {
		t.Fatal("budget invalidated daily")
	}
	f.Watchdog.GroupOverrides["platform:anthropic"] = telemetry.FinOpsGroupOverride{ThinMarginPct: r8Pct(3)}
	f.Watchdog.GroupOverrides["group:1"] = telemetry.FinOpsGroupOverride{ThinMarginPct: r8Pct(8), DeepInversionLossUSD: r8Pct(12)}
	f.Watchdog.GroupOverrides["group:2"] = telemetry.FinOpsGroupOverride{ThinMarginPct: r8Pct(7), DeepInversionLossUSD: r8Pct(10)}
	if ComputeDailyPolicyHash(cfg) == hash {
		t.Fatal("unchanged override hash")
	}
	f.Guardrail.HighROIMarginPct = 20
	th := ResolveFinOpsGuardrailThresholds(f, []string{"group:2", "group:1"}, "anthropic")
	if th.ThinMarginPct != 8 || th.DeepLoss != 10_000_000 || ResolveFinOpsGuardrailThresholds(f, nil, "Anthropic").ThinMarginPct != 3 {
		t.Fatal(th)
	}
	for i, tc := range []struct {
		cost MicroUSD
		want string
	}{{111, FinOpsGuardrailDeepInversionStop}, {106, FinOpsGuardrailNegativeMarginReduce}, {93, FinOpsGuardrailThinMarginCap}, {80, FinOpsGuardrailHighROIPriority}, {84, FinOpsGuardrailPass}} {
		rec, _ := ApplyFinOpsGuardrailWithThresholds(RechargeRecommendation{Tier: RechargeTierStrongTopup}, "full", MicroUSDPtr(100_000_000), MicroUSDPtr(tc.cost*1_000_000), nil, th)
		if rec.FinOpsGuardrail != tc.want || i == 2 && !strings.Contains(rec.Reasons[0], "8%") || i == 3 && !strings.Contains(rec.Reasons[0], "20%") {
			t.Fatal(rec)
		}
	}
	svc, _, _, _, cs := newTestServiceHarness(t)
	for _, thin := range []float64{5, 8.5} {
		if _, err := cs.Update(func(c *telemetry.AccountQualityConfig) { c.FinOps.Guardrail.ThinMarginPct = thin }); err != nil {
			t.Fatal(err)
		}
		day, err := svc.GetDailyReport(context.Background(), "2026-11-22", "UTC", false)
		if err != nil {
			t.Fatal(err)
		}
		period, err := svc.GetPeriodReport(context.Background(), "custom", "2026-11-22", "2026-11-22", "UTC", false)
		if err != nil {
			t.Fatal(err)
		}
		if day.FinOps.GuardrailThresholds.ThinMarginPct != thin || period.FinOps.LowMarginThresholdPct != thin {
			t.Fatal("stale cache", day.FinOps, period.FinOps)
		}
	}
}
func testDetector() detector {
	return detector{telemetry.DefaultFinOpsConfig(), telemetry.FinOpsPolicySnapshot{MinRequests: 10, MinLossUSD: 2, MinActiveHours: 4, MinSpikeCostUSD: 5, SpikeMultiplier: 3, BudgetWarnPct: 80, MinBaselineHitPct: 40, CollapseHitPct: 15, MinDropPP: 25, MinEligibleReqs: 15, MinEligibleTokens: 50000, Previous: map[string]telemetry.FinOpsObservation{}}, &FinOpsWatchdogSnapshot{Capability: "full", CostBasis: "account_cost", DayKey: "2026-12-30"}}
}
func TestR8Detection(t *testing.T) {
	d := testDetector()
	r := watchdogRow{Scope: "account", Key: "finops:account:42", Requests: 20, TodayRequests: 20, Hours: 4, Eligible: 20, Tokens: 100000, Input: 92000, Reads: 8000, BaseTokens: 100000, BaseReads: 65000, BaseEligible: 20, Recent: watchdogCost{8_000_000, 10_000_000}, Hour: watchdogCost{3_000_000, 6_000_000}, Baseline: watchdogCost{4_000_000, 8_000_000}}
	if a := d.margin(r, -2_000_000, 0); !a.Active || a.Critical || a.ConfirmTicks != 2 {
		t.Fatal(a)
	}
	r.Recent.Actual = 4_000_000
	if a := d.margin(r, -6_000_000, 0); !a.Active || !a.Critical || a.ConfirmTicks != 1 {
		t.Fatal(a)
	}
	if b := d.burn(r); !b.Active || b.Critical || b.Details["spike_ratio"] != 3.0 {
		t.Fatal(b)
	}
	if c := d.cache(r); !c.Active || c.Details["extra_uncached_tokens"] != int64(57000) || c.Details["estimated_waste_usd"] != json.Number("2.850000") || c.ConfirmTicks != 2 {
		t.Fatal(c)
	}
	r.Hours = 3
	if !d.cache(r).Active || d.burn(r).Active {
		t.Fatal("cold start")
	}
	r.Hours = 4
	r.BaseReads = 39000
	if d.cache(r).Active {
		t.Fatal("low baseline")
	}
	r.BaseReads = 65000
	d.snapshot.Capability = "actual_only"
	d.snapshot.CostBasis = "actual_cost"
	r.Hour.Actual = 6_000_000
	if b := d.burn(r); !b.Critical || b.Details["cost_basis"] != "actual_cost" || b.ConfirmTicks != 2 {
		t.Fatal(b)
	}
	d.snapshot.Capability = "unavailable"
	if c := d.cache(r); !c.Active || c.Details["estimated_waste_usd"] != nil {
		t.Fatal(c)
	}
	r.Recent = watchdogCost{50000, 70000}
	if d.margin(r, -20000, 0).Active {
		t.Fatal("micro spend")
	}
	r.Scope = "pool"
	r.Hours = 0
	d.cfg.Watchdog.PoolDailyBudgetUSD = r8Pct(100)
	r.Today.Actual = 80_000_000
	if b := d.burn(r); !b.Active || b.Critical || b.ConfirmTicks != 2 {
		t.Fatal(b)
	}
	r.Today.Actual = 100_000_000
	if b := d.burn(r); !b.Critical || b.ConfirmTicks != 1 {
		t.Fatal(b)
	}
	d.policy.Previous[spikeEvent+":"+r.Key] = telemetry.FinOpsObservation{DayKey: "2026-12-29", TriggerBasis: "budget"}
	r.Today.Actual = 0
	if b := d.burn(r); !b.Resolved || b.ResolveTicks != 1 {
		t.Fatal(b)
	}
	if _, ok := safeMargin(watchdogCost{math.MinInt64, 1}); ok {
		t.Fatal("overflow")
	}
}
func TestR8SchemaCAS(t *testing.T) {
	for level := 0; level <= 3; level++ {
		r := new(PostgresFeatureRepo)
		calls := 0
		q := &fakePGQueryer{fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Count(sql, "FROM usage_logs") != 1 || strings.Contains(sql, "account_groups") || !strings.Contains(sql, "BIT_OR") || !strings.Contains(sql, "AS MATERIALIZED") || !strings.Contains(sql, "GROUPING SETS") {
				t.Fatal(sql)
			}
			calls++
			if calls <= level {
				return nil, &pgconn.PgError{Code: "42703"}
			}
			return &fakePGRows{}, nil
		}}
		d, err := r.watchdogQuery(context.Background(), q)
		if err != nil || int(d.Level) != level || calls != level+1 {
			t.Fatal(d, err, calls)
		}
		q.fn = func(string, ...any) (pgRows, error) { return nil, &pgconn.PgError{Code: "57014"} }
		if _, err = r.watchdogQuery(context.Background(), q); err == nil || r.finopsCostSchemaLevel.Load() != int32(level) {
			t.Fatal("timeout changed schema")
		}
	}
}

type testSource func(context.Context) (watchdogData, error)

func (f testSource) QueryFinOpsWatchdogSnapshot(ctx context.Context, _ time.Time, _ time.Time, _ int) (watchdogData, error) {
	return f(ctx)
}

type wdObserver struct{ calls atomic.Int32 }

func (o *wdObserver) FinOpsPolicy() telemetry.FinOpsPolicySnapshot { return testDetector().policy }
func (o *wdObserver) EvaluateFinOpsSnapshot(b FinOpsAlertSnapshot) map[string]telemetry.FinOpsState {
	o.calls.Add(1)
	out := map[string]telemetry.FinOpsState{}
	for _, s := range b.Signals {
		out[s.EventType+":"+s.EntityKey] = telemetry.FinOpsState{Firing: s.Active, Severity: "critical"}
	}
	return out
}
func TestR8WatchdogIsolation(t *testing.T) {
	svc, _, _, _, store := newTestServiceHarness(t)
	svc.persistHealth.RecordAuditAppendFailure(syscall.ENOSPC, time.Now().UTC())
	if !svc.PersistenceHealth().SafeGuardActive || store.Get().EffectiveScoring().Scheduling.Mode != "dry_run" {
		t.Fatal("expected dry run with scheduling writes blocked")
	}
	o := new(wdObserver)
	var calls atomic.Int32
	src := testSource(func(ctx context.Context) (watchdogData, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 10*time.Second || telemetry.PGClassFromContext(ctx) != telemetry.PGClassOLAP {
			t.Error("not bounded OLAP")
		}
		calls.Add(1)
		time.Sleep(30 * time.Millisecond)
		return watchdogData{Rows: []watchdogRow{{Scope: "pool", Key: "finops:pool", Requests: 12, Recent: watchdogCost{0, 7_000_000}}}}, nil
	})
	w := NewFinOpsWatchdog(src, store, nil, func() bool { return true }, o)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if len(w.Refresh(ctx).ActiveAnomalies) != 1 {
				t.Error("missing shared result")
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 || !w.Refresh(ctx).Throttled {
		t.Fatal("singleflight/throttle")
	}
	w.diagnostics = func(time.Time) telemetry.DBDiagnostics { return telemetry.DBDiagnostics{OLAPMax: 4, OLAPInflight: 3} }
	if s := w.run(ctx, false); !s.Stale || s.OLAPDeferredCount != 1 || len(s.ActiveAnomalies) != 1 {
		t.Fatal(s)
	}
	w.diagnostics = (*telemetry.PGBulkhead)(nil).Diagnostics
	w.repo = testSource(func(context.Context) (watchdogData, error) { return watchdogData{}, context.DeadlineExceeded })
	if s := w.run(ctx, false); !s.Stale || s.LastStatus != "timeout" || len(s.ActiveAnomalies) != 1 || o.calls.Load() != 1 {
		t.Fatal(s)
	}
	w.Start(ctx)
	w.NotifyConfigChanged()
	cancel()
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("leaked watchdog")
	}
	w.Reset()
	if s := w.Snapshot(); s.OLAPDeferredCount != 0 || len(s.ActiveAnomalies) != 0 {
		t.Fatal(s)
	}
}
func TestR8WatchdogAuth(t *testing.T) {
	svc, _, _, _, _ := newTestServiceHarness(t)
	checker := &stubEnabledChecker{}
	h := NewHandler(svc, checker)
	for _, tc := range []struct {
		authenticated, enabled bool
		query                  string
		status                 int
	}{{false, true, "", 401}, {true, false, "", 404}, {true, true, "?refresh=bad", 400}, {true, true, "", 200}} {
		mux := http.NewServeMux()
		checker.enabled = tc.enabled
		guard := auth.NewVerifier("", "", 0).RequireAdmin
		if tc.authenticated {
			guard = func(h http.Handler) http.Handler { return h }
		}
		h.RegisterRoutes(mux, guard)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/plugins/account-quality/finops/watchdog"+tc.query, nil))
		if rec.Code != tc.status {
			t.Fatal(rec.Code, rec.Body)
		}
	}
}
func r8Pct(v float64) *float64 { return &v }

func TestR8Detection_NoCrossRuleCoupling(t *testing.T) {
	d := testDetector()
	d.policy.MinRequests = 500
	d.policy.MinActiveHours = 18
	d.cfg.Watchdog.WindowMinutes = 15
	r := watchdogRow{Scope: "account", Requests: 2, Hours: 18, Hour: watchdogCost{Account: 60_000_000}, Baseline: watchdogCost{Account: 36_000_000}}
	if b := d.burn(r); !b.Active || !b.Critical || b.Details["spike_ratio"] != 30.0 {
		t.Error("fixed hourly spike must survive a quiet 15m window", b)
	}
	r.Hours = 2
	r.Requests = 20
	r.BaseEligible, r.Eligible = 25, 20
	r.BaseTokens, r.BaseReads = 100000, 65000
	r.Tokens, r.Reads = 100000, 8000
	d.snapshot.Capability = "unavailable"
	if c := d.cache(r); !c.Active || c.Details["estimated_waste_usd"] != nil {
		t.Error("cache eligibility is independent of cost and margin rules", c)
	}
	r.BaseEligible = 19
	if d.cache(r).Active {
		t.Fatal("cache baseline minimum bypassed")
	}
}
