package modelhealth

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

func TestR10BridgeSnapshot(t *testing.T) {
	d := sampleData()
	costA, costB := scoring.MicroUSD(1_000_000), scoring.MicroUSD(3_000_000)
	p95 := 72480
	d.bridge = &bridgeDataset{usage: []AccountModelCell{
		{AccountID: 1, Model: "A", SuccessCount: 25, ActualCost: &costA, TTFTP95Ms: &p95, TTFTSampleCount: 25},
		{AccountID: 1, Model: "B", SuccessCount: 70, ActualCost: &costB, TTFTP95Ms: &p95, TTFTSampleCount: 70},
		{AccountID: 2, Model: "C", SuccessCount: 12},
	}, faults: []AccountModelCell{{AccountID: 1, Model: "B", VisibleErrorCount: 5}}, traffic: map[int64]int64{1: 150, 3: 0}}
	d.plans = []ProbePlanAuditItem{{PlanID: 1, AccountID: 3, Enabled: true, ModelID: "old", Total24h: 86, Fail24h: 86, ConsecutiveFailures: 86, LatestErrorSummary: "404 model_not_found"},
		{PlanID: 2, AccountID: 3, Enabled: true, ModelID: "new", Total24h: 14, Success24h: 14}}
	f := &fakeSource{data: d}
	s := testService(t, f)
	o := &observer{}
	s.observer = o
	w := NewModelHealthWatchdog(s, func() bool { return true })
	if w.BridgeSnapshot().LastStatus != "idle" {
		t.Fatal("missing warmup")
	}
	w.run(context.Background())
	snap := w.BridgeSnapshot()
	if snap.LastStatus != "ok" || snap.GeneratedAt.IsZero() || f.calls.Load() != 1 || o.last.Cells[0].TotalRequests != 25 {
		t.Fatal(snap, o.last)
	}
	a := snap.Accounts[1]
	if !a.HasRevenueBasis || a.Total24hActualCostMicro != 4_000_000 || a.Total24hRequests != 100 || !a.Traffic7dSuccessKnown || a.Traffic7dSuccessTotal != 150 || len(a.CriticalModels) != 2 || a.CriticalModels[0].Model != "B" || a.CriticalModels[0].RevenueSharePct != 75 || a.CriticalModels[0].RequestSharePct != 75 {
		t.Fatal(a)
	}
	if snap.Accounts[2].Traffic7dSuccessKnown {
		t.Fatal("unqueried traffic treated as zero")
	}
	if z := snap.Accounts[3]; !z.Traffic7dSuccessKnown || z.Traffic7dSuccessTotal != 0 || z.ProbeFailRate24hPct != 86 || !z.HasZombiePlan {
		t.Fatal(z)
	}
	s.diagnostics = func(time.Time) telemetry.DBDiagnostics { return telemetry.DBDiagnostics{OLAPMax: 4, OLAPInflight: 3} }
	w.run(context.Background())
	if v := w.BridgeSnapshot(); v.LastStatus != "deferred_olap" || len(v.Accounts) > 0 {
		t.Fatal(v)
	}
	s.diagnostics = func(time.Time) telemetry.DBDiagnostics { return telemetry.DBDiagnostics{} }
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 1000 {
				v := w.BridgeSnapshot()
				if v.LastStatus == "ok" && v.Accounts[1].Total24hRequests != 100 {
					t.Error("partial snapshot")
				}
			}
		}()
	}
	for range 10 {
		w.Reset()
		w.run(context.Background())
	}
	wg.Wait()
	f.hook = func(context.Context, query, bool) { w.Reset() }
	w.run(context.Background())
	if v := w.BridgeSnapshot(); v.LastStatus != "idle" || len(v.Accounts) != 0 {
		t.Fatal("reset fence", v)
	}
	t.Log("one source load for R9 and R10, independent rolling and 24h matrices, 86% probe failure, 8 concurrent readers")
}

func TestR10BridgeTrafficAllModels(t *testing.T) {
	now := time.Now()
	calls := 0
	r := repository{read: func(_ context.Context, sql string, args []any, scan func(pgx.Rows) error) error {
		calls++
		if sql != trafficSQL || len(args) != 3 {
			return fmt.Errorf("unexpected query")
		}
		return scan(mockRows{scan: func(v ...any) error {
			*v[0].(*int64) = 1
			*v[1].(*string) = "unprobed"
			*v[2].(*int64) = 17
			return nil
		}})
	}}
	plans := []ProbePlanAuditItem{{AccountID: 1, ModelID: "probed"}, {AccountID: 2, ModelID: "probed"}}
	daily := &bridgeDataset{traffic: map[int64]int64{}}
	if err := r.trafficWithDaily(context.Background(), now.Add(-time.Hour), now, plans, nil, true, daily); err != nil {
		t.Fatal(err)
	}
	if n, ok := daily.traffic[2]; !ok || n != 0 || daily.traffic[1] != 17 || plans[0].Traffic7dSuccess != 0 || calls != 1 {
		t.Fatal(daily, plans, calls)
	}
}

func TestR10BridgeDualWindowSQL(t *testing.T) {
	r := repository{db: telemetry.NewPGBulkhead(nil, 1), settings: telemetry.NewTTLCache[bool](1)}
	now := time.Now()
	start := now.Add(-time.Hour)
	usage, faults := 0, 0
	r.read = func(_ context.Context, sql string, args []any, scan func(pgx.Rows) error) error {
		switch {
		case sql == accountSQL:
			return scan(mockRows{scan: func(v ...any) error { *v[0].(*int64) = 1; return nil }})
		case strings.Contains(sql, "ops_monitoring_enabled"), strings.Contains(sql, "scheduled_test_plans"):
			return nil
		case strings.Contains(sql, "FROM usage_logs"):
			usage++
			if len(args) != 4 || args[3] != start || !strings.Contains(sql, "bridge_day OR created_at >= $4") || strings.Count(sql, "FROM usage_logs") != 1 {
				return fmt.Errorf("usage bindings")
			}
		case sql == errorDailySQL:
			faults++
			if len(args) != 6 || args[5] != start || !strings.Contains(sql, "WHERE created_at >= $6") {
				return fmt.Errorf("fault bindings")
			}
		default:
			return fmt.Errorf("unexpected extra query")
		}
		if args[1] != now.Add(-24*time.Hour) {
			return fmt.Errorf("not a full day")
		}
		for _, day := range []bool{false, true} {
			if err := scan(mockRows{scan: func(v ...any) error {
				*v[len(v)-1].(*bool) = day
				if len(v) == 27 {
					*v[1].(*int64) = 1
					*v[2].(*string) = "m"
					*v[24].(*string) = "1"
					*v[25].(*string) = "1"
				} else if len(v) == 15 {
					*v[0].(*int64) = 1
					*v[1].(*string) = "m"
				} else {
					return fmt.Errorf("columns %d", len(v))
				}
				return nil
			}}); err != nil {
				return err
			}
		}
		return nil
	}
	d, err := r.load(context.Background(), query{recovered: true, probeAudit: true}, start, now, true, true)
	if err != nil || usage != 1 || faults != 1 || len(d.usage) != 1 || len(d.faults) != 1 || len(d.bridge.usage) != 1 || len(d.bridge.faults) != 1 {
		t.Fatal(err, d)
	}
}

func TestR10BridgeOnlyConsumesThreeGroups(t *testing.T) {
	for level := int32(0); level < 4; level++ {
		sql := usageWindowSQL(level, true)
		if !strings.Contains(sql, "(VALUES (true,false), (false,false), (false,true)) AS windows(bridge_day, pool_total)") || strings.Contains(sql, "GROUPING SETS") || strings.Count(sql, "FROM usage_logs") != 1 {
			t.Fatal(level, sql)
		}
		if !strings.Contains(usageWindowSQL(level, false), "GROUPING SETS ((account_id, model_norm), (model_norm))") {
			t.Fatal("foreground aggregation changed")
		}
	}
}
