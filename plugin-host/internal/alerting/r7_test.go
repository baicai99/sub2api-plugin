package alerting

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestR7ConcurrencyHysteresis(t *testing.T) {
	for _, trigger := range []string{"auto", "health_inspect"} {
		t.Run(trigger, func(t *testing.T) {
			now := time.Now().UTC()
			e, d, _, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }, &now)
			legacyGroupConfirmation(t, e)
			g := GroupSignal{GroupKey: "group:7", TotalActiveAccounts: 3, AvailableAccounts: 2, ConcurrencyCoverage: "full", TotalConcurrency: 110, TopUnavailableConcurrencyAccounts: []string{"route(并发100)"}}
			test := func(n int, want bool) {
				t.Helper()
				g.AvailableConcurrency = n
				e.EvaluateSnapshot(HealthSnapshot{ObservedAt: now, Trigger: trigger, Groups: []GroupSignal{g}})
				if !d.WaitIdle(3 * time.Second) {
					t.Fatal("dispatch")
				}
				if e.IsEntityFiring(EventGroupCapacityRisk, g.GroupKey) != want {
					t.Fatal(n, e.state.Entities)
				}
				now = now.Add(time.Minute)
			}
			test(39, false)
			test(10, true)
			st := e.state.Entities[EventGroupCapacityRisk+":"+g.GroupKey]
			if st.Severity != SeverityHigh || !strings.Contains(st.LastSummary, "10/110") || !strings.Contains(st.LastSummary, "route") {
				t.Fatal(st)
			}
			test(32, true)
			test(33, false)
			v := 0.4
			g.EffectiveMinAvailConcurrencyRatio = &v
			test(40, true)
			test(49, true)
			test(50, false)
			g.TotalActiveAccounts = 1
			g.AvailableAccounts = 1
			test(110, false)
			e.EmitGroupCapacityRiskOverride(BlackoutOverrideSignal{ObservedAt: now, AccountID: 1, Groups: []BlackoutOverrideGroupSignal{{GroupKey: g.GroupKey, TotalActiveAccounts: 3, AvailableAccountsAfter: 2, FloorBreachRisk: true}}})
			if !d.WaitIdle(3*time.Second) || !e.IsEntityFiring(EventGroupCapacityRisk, g.GroupKey) {
				t.Fatal("floor override skipped")
			}
		})
	}
}

func TestR7LegacyPolicy(t *testing.T) {
	s, e := NewStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = s.SavePolicy(DefaultPolicy()); e != nil {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(s.PolicyPath())
	if strings.Contains(string(raw), "min_available_concurrency_ratio") {
		t.Fatal("unexpected default")
	}
	p, e := s.LoadPolicy()
	if e != nil || p.Rules.GroupCapacityRisk.MinAvailableConcurrencyRatio != nil {
		t.Fatal(e)
	}
	x := 0.0
	p.Rules.GroupCapacityRisk.MinAvailableConcurrencyRatio = &x
	if err := s.SavePolicy(p); err != nil {
		t.Fatal(err)
	}
	p, e = s.LoadPolicy()
	if e != nil || p.Rules.GroupCapacityRisk.MinAvailableConcurrencyRatio == nil || *p.Rules.GroupCapacityRisk.MinAvailableConcurrencyRatio != 0 {
		t.Fatal(e)
	}
}

func TestR7FloorSeverityAndRecovery(t *testing.T) {
	now := time.Now().UTC()
	e, d, _, _ := setupTestEngine(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }, &now)
	legacyGroupConfirmation(t, e)
	g := GroupSignal{GroupKey: "group:77", TotalActiveAccounts: 3, AvailableAccounts: 2, ConcurrencyCoverage: "full", TotalConcurrency: 100, HardConcurrencyFloor: 10, HasCustomConcurrencyAbsFloor: true, HardConcurrencyRatioPct: 25, EffectiveMinAvailConcurrencyRatio: new(float64)}
	tick := func(n int, active bool) {
		t.Helper()
		g.AvailableConcurrency = n
		e.EvaluateSnapshot(HealthSnapshot{ObservedAt: now, Trigger: "auto", Groups: []GroupSignal{g}})
		if !d.WaitIdle(3*time.Second) || e.IsEntityFiring(EventGroupCapacityRisk, g.GroupKey) != active {
			t.Fatal(n, e.state.Entities)
		}
		now = now.Add(time.Minute)
	}
	check := func(want string) {
		st := e.state.Entities[EventGroupCapacityRisk+":"+g.GroupKey]
		if string(st.Severity) != want || strings.Contains(st.LastSummary, "缺失主力") {
			t.Fatal(st)
		}
	}
	tick(20, false)
	tick(9, true)
	check(string(SeverityCritical))
	tick(20, false)
	g.HardConcurrencyFloor = 0
	g.HasCustomConcurrencyAbsFloor = false
	tick(20, false)
	g.EffectiveMinAvailConcurrencyRatio = nil
	tick(20, true)
	check(string(SeverityHigh))
	tick(30, false)
	g.HasCustomConcurrencyRatioFloor = true
	g.HardConcurrencyRatioPct = 40
	tick(39, true)
	check(string(SeverityCritical))
	tick(40, true)
	tick(44, true)
	tick(45, false)
}
