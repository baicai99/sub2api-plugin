package alerting

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// Older hysteresis, dedupe and escalation fixtures explicitly exercise a
// one-tick policy. New installations use the two-tick default tested below.
func legacyGroupConfirmation(t *testing.T, e *Engine) {
	t.Helper()
	if _, err := e.UpdatePolicy(PolicyUpdateRequest{Rules: map[string]RulePatchInput{EventGroupCapacityRisk: {ConfirmTicks: valuePtr(1)}}}); err != nil {
		t.Fatal(err)
	}
}

func TestR10AlertingBackoffAndConfirm(t *testing.T) {
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	var sends atomic.Int32
	e, d, store, _ := setupTestEngine(t, func(w http.ResponseWriter, _ *http.Request) { sends.Add(1); w.WriteHeader(200) }, &now)
	if DefaultPolicy().Enabled || *e.policy.Rules.GroupCapacityRisk.ConfirmTicks != 2 {
		t.Fatal("unsafe defaults")
	}
	key := EventGroupCapacityRisk + ":group:5"
	tick := func(after time.Duration, available int, want int32) EntityAlertState {
		t.Helper()
		now = now.Add(after)
		e.EvaluateSnapshot(HealthSnapshot{Trigger: "auto", ObservedAt: now, Groups: []GroupSignal{{GroupKey: "group:5", TotalActiveAccounts: 4, AvailableAccounts: available}}})
		if !d.WaitIdle(3*time.Second) || sends.Load() != want {
			t.Fatalf("at %v: got %d sends, want %d", now, sends.Load(), want)
		}
		return store.LoadState(nil).Entities[key]
	}
	tick(0, 1, 0)
	tick(time.Minute, 3, 0)
	tick(time.Minute, 1, 0)
	st := tick(time.Minute, 1, 1)
	fired := now
	for i, minutes := range []int{30, 60, 120, 240, 480} {
		interval := time.Duration(minutes) * time.Minute
		if st.NextReminderAt == nil || !st.NextReminderAt.Equal(now.Add(interval)) {
			t.Fatal(i, st)
		}
		tick(interval-time.Second, 1, int32(i+1))
		st = tick(time.Second, 1, int32(i+2))
		if st.ReminderCount != i+1 {
			t.Fatal(i, st)
		}
	}
	if st.NextReminderAt != nil {
		t.Fatal("reminder cap bypassed")
	}
	if !strings.HasSuffix(store.StatePath(), filepath.Join("alerts", "state.json")) {
		t.Fatal(store.StatePath())
	}
	// Restart from persisted policy and state, retaining only the loopback dispatcher.
	var err error
	store, err = NewStore(filepath.Dir(filepath.Dir(store.StatePath())))
	if err != nil {
		t.Fatal(err)
	}
	e, err = NewEngine(store, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.nowFunc = func() time.Time { return now }
	if st = tick(fired.Add(24*time.Hour).Sub(now), 1, 6); st.ReminderCount != 5 {
		t.Fatal(st)
	}
	if st = tick(time.Minute, 0, 7); st.Severity != SeverityCritical || st.ReminderCount != 0 {
		t.Fatal(st)
	}
	if st = tick(time.Minute, 4, 8); st.State != EntityStateOK || st.NextReminderAt != nil {
		t.Fatal(st)
	}
	if _, err = e.UpdatePolicy(PolicyUpdateRequest{Enabled: valuePtr(false)}); err != nil {
		t.Fatal(err)
	}
	tick(time.Hour, 0, 8)
	tick(time.Hour, 0, 8)
	t.Log("one-tick transient=0, two-tick initial=1, reminders=[30 60 120 240 480] min, restarted count=5, 24h extra=0, escalation=1, disabled=0")
}

func TestR10AlertingStaleArchiveAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	var sends atomic.Int32
	e, d, store, _ := setupTestEngine(t, func(w http.ResponseWriter, _ *http.Request) { sends.Add(1); w.WriteHeader(200) }, &now)
	key := EventFinOpsCacheCollapse + ":finops:account:5"
	tick := func(after time.Duration, kind string, want int32) telemetry.FinOpsState {
		t.Helper()
		now = now.Add(after)
		v := telemetry.FinOpsSignal{EventType: EventFinOpsCacheCollapse, EntityKey: "finops:account:5", Active: kind == "fire", Stale: kind == "idle", Resolved: kind == "healthy", ConfirmTicks: 2, ResolveTicks: 2}
		st := e.EvaluateFinOpsSnapshot(FinOpsAlertSnapshot{ObservedAt: now, Capability: "full", Signals: []telemetry.FinOpsSignal{v}})[key]
		if !d.WaitIdle(3*time.Second) || sends.Load() != want {
			t.Fatalf("%s: got %d, want %d", kind, sends.Load(), want)
		}
		return st
	}
	tick(0, "fire", 0)
	tick(time.Minute, "fire", 1)
	tick(time.Hour, "idle", 1)
	if s := tick(time.Hour, "idle", 1); !s.ObservingStale || !s.Firing {
		t.Fatal(s)
	}
	if s := tick(5*time.Hour, "idle", 1); s.ObservingStale || s.Firing {
		t.Fatal(s)
	}
	if s := store.LoadState(nil).Entities[key]; s.StaleSince != nil || s.LastResolvedAt == nil || s.NotifiedInEpisode || s.NextReminderAt != nil {
		t.Fatal(s)
	}
	tick(time.Minute, "fire", 1)
	tick(time.Minute, "fire", 2)
	tick(time.Minute, "healthy", 2)
	tick(time.Minute, "idle", 2)
	tick(time.Minute, "healthy", 2)
	if s := tick(time.Minute, "healthy", 3); s.Firing {
		t.Fatal(s)
	}
	if _, err := e.UpdatePolicy(PolicyUpdateRequest{Enabled: valuePtr(false)}); err != nil {
		t.Fatal(err)
	}
	tick(time.Hour, "fire", 3)
	tick(time.Hour, "fire", 3)
	t.Log("idle 2 ticks: no recovery, 6h archived silently, consecutive healthy only: 1 recovery, disabled: 0")
}

func TestR10AlertingPolicyBounds(t *testing.T) {
	e := mhEngine(t)
	h := NewHandler(e, nil)
	for _, body := range []string{
		`{"max_reminders_per_incident":null}`, `{"rules":{"group_capacity_risk":{"confirm_ticks":null}}}`,
		`{"reminder_backoff_multiplier":0.999}`, `{"reminder_backoff_multiplier":4.1}`,
		`{"max_reminders_per_incident":-1}`, `{"max_reminders_per_incident":51}`,
		`{"rules":{"finops_cache_collapse":{"collapse_hit_pct":81}}}`,
		`{"rules":{"finops_cache_collapse":{"stale_expire_hours":49}}}`,
		`{"rules":{"group_capacity_risk":{"confirm_ticks":0}}}`,
		`{"rules":{"group_capacity_risk":{"confirm_ticks":11}}}`,
	} {
		rec := httptest.NewRecorder()
		h.handlePutConfig(rec, httptest.NewRequest("PUT", "/", strings.NewReader(body)))
		if rec.Code != 400 {
			t.Fatal(body, rec.Code)
		}
	}
	version := e.policy.PolicyVersion
	for _, code := range []int{200, 409} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"reminder_backoff_multiplier":4,"max_reminders_per_incident":0,"rules":{"group_capacity_risk":{"confirm_ticks":10},"finops_cache_collapse":{"stale_expire_hours":48}}}`))
		req.Header.Set("If-Match", strconv.FormatInt(version, 10))
		h.handlePutConfig(rec, req)
		if rec.Code != code {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
	if p := e.policy; p.reminderDue(EntityAlertState{}, time.Now()) || p.reminderDelay(50) != 24*time.Hour || e.FinOpsPolicy().StaleExpireHours != 48 {
		t.Fatal(p)
	}
}

func TestR10RejectAmbiguousRulesWithoutVersionChange(t *testing.T) {
	e := mhEngine(t)
	h := NewHandler(e, nil)
	before := e.policy.PolicyVersion
	for _, rules := range []string{`null`, `{" group_capacity_risk ":{"confirm_ticks":2}}`, `{" group_capacity_risk ":{"confirm_ticks":null}}`, `{"group_capacity_risk":null}`, `{"account_auth_dead":{"confirm_ticks":null}}`, `{"account_auth_dead":{"stale_expire_hours":null}}`, `{"finops_cache_collapse":{"STALE_EXPIRE_HOURS": null }}`} {
		w := httptest.NewRecorder()
		h.handlePutConfig(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"rules":`+rules+"}")))
		if w.Code != 400 || e.policy.PolicyVersion != before {
			t.Fatal(rules, w.Code, e.policy.PolicyVersion)
		}
	}
}
