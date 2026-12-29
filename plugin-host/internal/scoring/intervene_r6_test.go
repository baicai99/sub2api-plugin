package scoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/auth"
	"sub2api-plugin-host/internal/telemetry"
)

// Real HTTP adapter and disk-backed stores. The fake repository supplies a
// controllable clock, group memberships, and timestamped telemetry.
type r6Repo struct {
	*groupedMockRepo
	authAt, slowAt   time.Time
	queries          atomic.Int32
	models           atomic.Int32
	block            atomic.Bool
	started, release chan struct{}
}

func (m *r6Repo) QueryAllActiveAccounts(ctx context.Context) ([]telemetry.AccountRuntimeRow, error) {
	m.queries.Add(1)
	a, err := m.mockFeatureRepo.QueryAllActiveAccounts(ctx)
	if m.block.CompareAndSwap(true, false) {
		close(m.started)
		<-m.release
	}
	return a, err
}

func (m *r6Repo) QueryErrorsMultiWindowBatchWithWatermarks(_ context.Context, _ []int64, _, _, _, _ time.Time, _, _ bool, w map[int64]time.Time) (map[int64]MultiWindowErrorRow, error) {
	if m.authAt.Before(w[101]) {
		return nil, nil
	}
	return m.errorsMulti, nil
}

func (m *r6Repo) QueryUsageMultiWindowBatchWithWatermarks(_ context.Context, _ []int64, _, _, _, _ time.Time, _ int, w map[int64]time.Time) (map[int64]MultiWindowUsageRow, error) {
	if !m.slowAt.Before(w[101]) {
		return m.usageMulti, nil
	}
	v := m.usageMulti[101]
	for _, win := range []*WindowUsageStats{&v.Short, &v.Medium, &v.Long} {
		*win = WindowUsageStats{SuccessCount: win.SuccessCount}
	}
	v.BurstTTFTAvgMs = nil
	v.BurstTTFTSampleCount = 0
	v.BurstTTFTSlowCount = 0
	return map[int64]MultiWindowUsageRow{101: v, 102: m.usageMulti[102]}, nil
}

func (m *r6Repo) QueryScheduledTestLatencyBatchWithWatermarks(_ context.Context, _ []int64, _, _, _ time.Time, _ map[int64]time.Time) (map[int64]ScheduledTestAggRow, error) {
	// Deliberately leave stale PG samples for the defensive merge pass.
	return m.schedTests, nil
}

func (m *r6Repo) QueryAccountModelStatsBatch(context.Context, []int64, time.Time, time.Time) ([]AccountModelStatsRow, error) {
	return []AccountModelStatsRow{{AccountID: 101, Model: "m", RequestCount: 10, TTFTSampleCount: 10, TTFTP50Ms: v2IntPtr(50000), TTFTP95Ms: v2IntPtr(60000)}}, nil
}

func (m *r6Repo) QueryAccountModelStatsBatchWithWatermarks(ctx context.Context, ids []int64, a, b time.Time, w map[int64]time.Time) ([]AccountModelStatsRow, error) {
	m.models.Add(1)
	if m.slowAt.Before(w[101]) {
		return nil, nil
	}
	return m.QueryAccountModelStatsBatch(ctx, ids, a, b)
}

type r6Harness struct {
	*Service
	m           *r6Repo
	now         time.Time
	mu          sync.Mutex
	calls       []string
	fail        map[int]string
	beforeReply func(int)
}

func newR6(t *testing.T) *r6Harness {
	t.Helper()
	s, base, _, _, cfg := newTestServiceHarness(t)
	base.accounts = base.accounts[:2]
	base.accounts[1].Platform = base.accounts[0].Platform
	base.accounts[0].ConcurrencyKnown = true
	base.accounts[0].Concurrency = 50
	base.accounts[1].ConcurrencyKnown = true
	base.accounts[1].Concurrency = 2
	base.errorsMulti = map[int64]MultiWindowErrorRow{}
	base.schedTests = map[int64]ScheduledTestAggRow{}
	h := &r6Harness{Service: s, now: s.NowUTC(), m: &r6Repo{groupedMockRepo: &groupedMockRepo{base, map[int64][]int64{101: {7}, 102: {7}}}, started: make(chan struct{}), release: make(chan struct{})}, fail: map[int]string{}}
	s.repo = h.m
	s.nowFunc = func() time.Time { return h.now }
	c := cfg.Get()
	sc := c.EffectiveScoring()
	// R6 exercises legacy 50 -> 2 drain behavior. R7 tests enable the new floor separately.
	zero := 0.0
	sc.V2.DefaultMinAvailableConcurrencyRatioPct = &zero
	sc.Enabled = true
	sc.Scheduling.Mode = "auto"
	sc.Scheduling.OnlySchedulable = false
	c.Scoring = &sc
	if err := cfg.Save(c); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.calls = append(h.calls, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(b)))
		w.Header().Set("Content-Type", "application/json")
		if h.beforeReply != nil {
			h.beforeReply(len(h.calls))
		}
		if resp := h.fail[len(h.calls)]; resp != "" {
			if resp == "500" {
				w.WriteHeader(500)
			}
			_, _ = io.WriteString(w, resp)
			return
		}
		var id int64
		if _, err := fmt.Sscanf(r.URL.Path, "/api/v1/admin/accounts/%d", &id); err != nil {
			t.Error(err)
		}
		var payload map[string]any
		if json.Unmarshal(b, &payload) != nil || len(payload) != 1 {
			t.Errorf("unexpected payload %s", b)
		}
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		for i := range h.m.accounts {
			a := &h.m.accounts[i]
			if a.ID != id {
				continue
			}
			if r.Method == "PUT" {
				a.Priority = int(payload["priority"].(float64))
			} else {
				a.Schedulable = payload["schedulable"].(bool)
			}
		}
		_, _ = io.WriteString(w, `{"code":0}`)
	}))
	t.Cleanup(srv.Close)
	s.syncClient = NewSub2APIAdminClient(srv.URL, "fixture")
	return h
}

func (h *r6Harness) writes() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.calls, "|")
}

func (h *r6Harness) seed(t *testing.T, st AccountScoringState) {
	t.Helper()
	st.AccountID = 101
	f := emptyScoringState()
	f.Accounts["101"] = st
	if err := h.store.SaveState(f); err != nil {
		t.Fatal(err)
	}
}

func (h *r6Harness) state(t *testing.T) AccountScoringState {
	t.Helper()
	f, err := h.store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	return f.Accounts["101"]
}

func liveR6(action string) AccountInterventionRequest {
	return AccountInterventionRequest{AccountID: 101, Action: action, DryRun: boolPtr(false)}
}

func (h *r6Harness) run(t *testing.T, q AccountInterventionRequest, code string) *AccountInterventionResponse {
	t.Helper()
	r, err := h.InterveneAccount(context.Background(), q, ForwardedAuth{})
	var e *interventionError
	if code == "" && err != nil || code != "" && (!errors.As(err, &e) || e.code != code) {
		t.Fatalf("want %s got %v %+v", code, err, r)
	}
	return r
}

func (h *r6Harness) tick(t *testing.T) *PriorityAuditRecord {
	t.Helper()
	h.now = h.now.Add(30 * time.Second)
	rec, err := h.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: boolPtr(false), AccountIDs: []int64{101}}, ForwardedAuth{}, "auto")
	if err != nil || rec == nil {
		t.Fatalf("tick: %v %+v", err, rec)
	}
	return rec
}

func (h *r6Harness) slow() {
	v := WindowUsageStats{SuccessCount: 12, TTFTSampleCount: 12, TTFTAvgMs: v2IntPtr(46000), TTFTP50Ms: v2IntPtr(44000), TTFTP95Ms: v2IntPtr(88000), TTFTSlowCount: 11, TTFTSlowSpanSec: 600}
	h.m.usageMulti[101] = MultiWindowUsageRow{AccountID: 101, Short: v, Medium: v, Long: v, BurstSuccessCount: 3, BurstTTFTSampleCount: 3, BurstTTFTAvgMs: v2IntPtr(50000), BurstTTFTSlowCount: 3}
	h.m.slowAt = h.now.Add(-time.Minute)
}

func TestIntervene_ClearAuthLock_BreaksDeadlockAndRelocksOnNew401(t *testing.T) {
	h := newR6(t)
	old := h.now.Add(-time.Hour)
	h.m.authAt = h.now.Add(-5 * time.Hour)
	h.m.accounts[0].Priority = 950
	delete(h.m.usageMulti, 101)
	e := WindowErrorStats{ErrorCount: 1, ErrorAuthCount: 1, ErrorHardAuthCount: 1, ClientVisibleErrorCount: 1}
	h.m.errorsMulti[101] = MultiWindowErrorRow{Long: e}
	sample := ScheduledTestSample{Status: "failed", CreatedAt: old, ErrorMessage: "401 revoked"}
	h.m.schedTests[101] = ScheduledTestAggRow{WindowTotalCount: 3, WindowFailCount: 3, LatestStatus: "failed", LatestErrorMessage: "401", LatestCreatedAt: &old, RecentSamples: []ScheduledTestSample{sample, sample, sample}}
	if _, err := h.AddLatencySamples([]ManualLatencySample{{AccountID: 101, Status: "failed", ErrorMessage: "401", TestedAt: old}}); err != nil {
		t.Fatal(err)
	}
	h.seed(t, AccountScoringState{LastAuthErrorAt: &old})
	r := h.run(t, liveR6("clear_auth_lock"), "")
	if !r.Before.AuthLocked || r.Before.HealthState != HealthStateDead || h.state(t).AuthResetAt == nil {
		t.Fatalf("%+v", r)
	}
	h.tick(t)
	st := h.state(t)
	if st.LastAuthErrorAt != nil || st.HealthState == HealthStateDead || h.m.accounts[0].Priority == 950 {
		t.Fatalf("relocked %+v", st)
	}
	h.m.authAt = *st.AuthResetAt
	h.m.errorsMulti[101] = MultiWindowErrorRow{Short: e, Medium: e, Long: e}
	h.tick(t)
	if h.state(t).LastAuthErrorAt == nil || h.m.accounts[0].Priority != 950 {
		t.Fatal(h.writes())
	}
}

func TestIntervene_ForceUnbreakCB_PriorityFirstNoBounceAndResetsBackoff(t *testing.T) {
	h := newR6(t)
	h.slow()
	h.m.accounts[0].Priority = 600
	h.m.accounts[0].Schedulable = false
	h.seed(t, AccountScoringState{CircuitBrokenByPlugin: true, CircuitBreakFailCount: 2, PendingTTFTCircuitBreakTicks: 3})
	h.run(t, liveR6("force_unbreak_cb"), "")
	first := h.writes()
	if first != `PUT /api/v1/admin/accounts/101 {"priority":150}|POST /api/v1/admin/accounts/101/schedulable {"schedulable":true}` || h.state(t).CircuitBreakFailCount != 0 {
		t.Fatal(first)
	}
	for i := 0; i < 5; i++ {
		rec := h.tick(t)
		if h.writes() != first || h.state(t).PendingTTFTCircuitBreakTicks != 0 {
			t.Fatalf("tick %d %+v %s", i, rec.Changes, h.writes())
		}
	}
	if h.m.models.Load() < 5 {
		t.Fatal("model watermark omitted")
	}
	h.m.slowAt = h.now
	for i := 0; i < 3; i++ {
		h.tick(t)
		if h.m.accounts[0].Schedulable != (i < 2) {
			t.Fatalf("tick %d %s", i, h.writes())
		}
	}
}

type r6Observer func(BlackoutOverrideEvent)

func (o r6Observer) ObserveBlackoutOverride(e BlackoutOverrideEvent) { o(e) }

func TestIntervene_ManualDrain_CrossGroupStrictBlackoutGuardAndOverrideAlert(t *testing.T) {
	for _, kind := range []string{"solo", "cross", "quarantine", "temp", "rate", "overload", "drained", "dead"} {
		t.Run(kind, func(t *testing.T) {
			h := newR6(t)
			peer := &h.m.accounts[1]
			until := h.now.Add(time.Hour)
			switch kind {
			case "solo":
				h.m.groups[102] = []int64{8}
			case "cross":
				h.m.groups[101] = []int64{7, 8}
			case "quarantine":
				delete(h.m.usageMulti, 102)
				old := h.now.Add(-time.Minute)
				h.m.schedTests[102] = ScheduledTestAggRow{LatestStatus: "failed", LatestCreatedAt: &old, LatestErrorMessage: "timeout", RecentSamples: []ScheduledTestSample{{Status: "failed", CreatedAt: old, ErrorMessage: "timeout"}}, WindowTotalCount: 1, WindowFailCount: 1}
			case "temp":
				peer.TempUnschedulableUntil = &until
			case "rate":
				peer.RateLimitResetAt = &until
			case "overload":
				peer.OverloadUntil = &until
			case "dead":
				peer.Status = "error"
			case "drained":
				peer.Schedulable = false
				f := emptyScoringState()
				f.Accounts["102"] = AccountScoringState{AccountID: 102, ManualDrainedAt: &until}
				if err := h.store.SaveState(f); err != nil {
					t.Fatal(err)
				}
			}
			q := liveR6("manual_drain")
			r := h.run(t, q, "GROUP_BLACKOUT_GUARD")
			if !r.BlackoutRisk || kind == "cross" && len(r.GroupImpacts) != 2 || h.writes() != "" {
				t.Fatalf("%+v", r)
			}
			q.AcknowledgeBlackoutRisk = true
			h.run(t, q, "GROUP_BLACKOUT_GUARD")
			q.DryRun = nil
			if pre := h.run(t, q, ""); !pre.BlackoutRisk || pre.Status != "preview" {
				t.Fatalf("%+v", pre)
			}
			q.DryRun = boolPtr(false)
			q.Reason = "维护摘流\nBearer abcdefghijk"
			var events int
			h.SetBlackoutOverrideObserver(r6Observer(func(ev BlackoutOverrideEvent) {
				if !h.applyMu.TryLock() {
					t.Fatal("observer under applyMu")
				}
				h.applyMu.Unlock()
				if len(ev.Groups) != 1 || strings.Contains(ev.Reason, "abcdef") {
					t.Fatalf("%+v", ev)
				}
				events++
			}))
			r = h.run(t, q, "")
			logs, err := h.ListAudit(5)
			if err != nil || len(logs) != 1 || !logs[0].ForcedBlackoutOverride || !r.ForcedBlackoutOverride || events != 1 || strings.Contains(h.state(t).ManualDrainReason, "abcdef") {
				t.Fatalf("%+v %v", logs, err)
			}
		})
	}
}

func TestIntervene_ManualDrain_ClearsCBNoAutoReviveAndNativeReenableReconciles(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			h := newR6(t)
			if _, err := h.cfgStore.Update(func(c *telemetry.AccountQualityConfig) { c.Scoring.AlgorithmVersion = version }); err != nil {
				t.Fatal(err)
			}
			h.m.accounts[0].Schedulable = false
			until := h.now.Add(time.Hour)
			h.seed(t, AccountScoringState{CircuitBrokenByPlugin: true, CircuitBreakResumeAt: &until, CanaryStartedAt: &until, ExploreStartedAt: &until})
			h.run(t, liveR6("manual_drain"), "")
			h.now = h.now.Add(2 * time.Hour)
			h.tick(t)
			st := h.state(t)
			if st.ManualDrainedAt == nil || st.CircuitBrokenByPlugin || st.CanaryStartedAt != nil || st.ExploreStartedAt != nil || h.writes() != "" {
				t.Fatalf("%+v %s", st, h.writes())
			}
			h.m.accounts[0].Schedulable = true
			h.tick(t)
			if h.state(t).ManualDrainedAt != nil || !h.m.accounts[0].Schedulable {
				t.Fatal("native restore lost")
			}
		})
	}
	h := newR6(t)
	q := liveR6("manual_drain")
	q.TargetPriority = v2IntPtr(600)
	r := h.run(t, q, "")
	if r.GroupImpacts[0].ConcurrencyDropPct != 96.2 || len(r.Warnings) == 0 {
		t.Fatalf("%+v", r)
	}
	q = liveR6("manual_undrain")
	q.ResetWatermarks = true
	h.run(t, q, "")
	if !strings.HasSuffix(h.writes(), `PUT /api/v1/admin/accounts/101 {"priority":50}|POST /api/v1/admin/accounts/101/schedulable {"schedulable":true}`) {
		t.Fatal(h.writes())
	}
	logs, _ := h.ListAudit(2)
	if strings.Join(logs[0].WatermarksSet, ",") != "auth,ttft_cb" || h.state(t).ManualDrainedAt != nil {
		t.Fatalf("%+v", logs)
	}
}

func TestIntervene_TwoStepFailure_CompensationSuccessAndPartialFailed(t *testing.T) {
	for _, fail := range []string{"", "<html>", "not-json"} {
		t.Run("compensation"+fail, func(t *testing.T) {
			h := newR6(t)
			h.m.accounts[0].Schedulable = false
			h.m.accounts[0].Priority = 600
			h.seed(t, AccountScoringState{CircuitBrokenByPlugin: true})
			h.fail[2] = "500"
			code := "INTERVENTION_UPSTREAM_FAILED"
			if fail != "" {
				h.fail[2] = `{"code":500}`
				h.fail[3] = fail
				code = "INTERVENTION_PARTIAL_FAILED"
			}
			r := h.run(t, liveR6("force_unbreak_cb"), code)
			if !r.CompensationAttempted || r.CompensationSucceeded != (fail == "") || r.After.Schedulable || !h.state(t).CircuitBrokenByPlugin || !strings.HasSuffix(h.writes(), `PUT /api/v1/admin/accounts/101 {"priority":600}`) {
				t.Fatalf("%+v %s", r, h.writes())
			}
			if fail == "" {
				if r.Status != "failed" || r.After.Priority != 600 {
					t.Fatal(r)
				}
				return
			}
			if r.Status != "partial_failed" || r.After.Priority != 150 || r.RunID == "" || h.state(t).TTFTCBResetAt != nil {
				t.Fatal(r)
			}
			resp, err := h.RollbackScheduling(context.Background(), PriorityRollbackRequest{RunID: r.RunID, DryRun: boolPtr(false)}, ForwardedAuth{})
			if err != nil || resp == nil || h.m.accounts[0].Priority != 600 || h.m.accounts[0].Schedulable {
				t.Fatalf("%v %+v %s", err, resp, h.writes())
			}
		})
	}
}

func TestSyncClient_WriteResponseStrictValidation_64KiBAndCodeCheck(t *testing.T) {
	for i, tc := range []struct {
		status   int
		ct, body string
		ok       bool
	}{
		{200, "", "", true}, {204, "application/json", "", true}, {200, "application/json", `{"code":0}`, true}, {200, "application/vnd.api+json", `{"id":1}`, true},
		{200, "application/problem+json", `{"id":1}`, false}, {200, "application/+json", `{"code":0}`, false},
		{401, "", "", false}, {500, "", "", false}, {200, "text/html", "", false}, {200, "", "<!DOCTYPE html>", false}, {200, "application/json", `{"code":500}`, false}, {200, "application/json", "", false}, {200, "application/json", strings.Repeat(" ", 65537), false}, {200, "application/json", `{"code":"0"}`, false}, {200, "application/json", `{"code":0}{}`, false},
	} {
		_, err := validateSyncWriteResponse(tc.status, tc.ct, strings.NewReader(tc.body))
		if (err == nil) != tc.ok {
			t.Fatalf("%d %v", i, err)
		}
	}
	for _, body := range []string{"<html>", `{"code":500}`, strings.Repeat(" ", 65537)} {
		for _, action := range []string{"clear_auth_lock", "manual_drain"} {
			h := newR6(t)
			h.fail[1] = body
			r := h.run(t, liveR6(action), "INTERVENTION_UPSTREAM_FAILED")
			if r.Status != "failed" || h.state(t).LastInterventionAt != nil {
				t.Fatal(r)
			}
		}
	}
}

func TestConcurrent_ApplyScheduling_TOCTOU_PinPauseIntervene_ZeroPenetration(t *testing.T) {
	for _, test := range []string{"pin", "pause", "intervene", "cross"} {
		t.Run(test, func(t *testing.T) {
			h := newR6(t)
			h.slow()
			h.seed(t, AccountScoringState{PendingTTFTCircuitBreakTicks: 2})
			h.m.block.Store(true)
			done := make(chan struct{})
			var rec *PriorityAuditRecord
			var err error
			go func() {
				defer close(done)
				rec, err = h.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: boolPtr(false), AccountIDs: []int64{101}}, ForwardedAuth{}, "auto")
			}()
			select {
			case <-h.m.started:
			case <-time.After(3 * time.Second):
				t.Fatal("PG not entered")
			}
			reason := ""
			switch test {
			case "pin":
				if _, e := h.SetAccountPinned(context.Background(), SchedulingPinRequest{AccountID: 101, Pinned: boolPtr(true)}, ForwardedAuth{}); e != nil {
					t.Fatal(e)
				}
				reason = "pinned_mid_flight"
			case "pause":
				if _, e := telemetry.NewService(h.m, h.cfgStore).UpdateConfigJSON([]byte(`{"scoring":{"scheduling":{"mode":"dry_run"}}}`)); e != nil {
					t.Fatal(e)
				}
			case "intervene":
				h.run(t, liveR6("manual_drain"), "")
				reason = "intervened_mid_flight"
			case "cross":
				q := liveR6("manual_drain")
				q.AccountID = 102
				h.run(t, q, "")
				reason = "topology_changed_mid_flight"
			}
			before := h.writes()
			close(h.m.release)
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("apply stuck")
			}
			if err != nil || h.writes() != before || reason != "" && (rec == nil || len(rec.Changes) == 0 || rec.Changes[0].Reason != reason) {
				t.Fatalf("reason %q error %v %+v %s", reason, err, rec, h.writes())
			}
			if test == "intervene" && h.state(t).ManualDrainedAt == nil {
				t.Fatal("state overwritten")
			}
		})
	}
	h := newR6(t)
	results := make(chan error, 2)
	for _, id := range []int64{101, 102} {
		go func() {
			q := liveR6("manual_drain")
			q.AccountID = id
			_, err := h.InterveneAccount(context.Background(), q, ForwardedAuth{})
			results <- err
		}()
	}
	blocked := 0
	for range 2 {
		if err := <-results; err != nil {
			var e *interventionError
			if !errors.As(err, &e) || e.code != "GROUP_BLACKOUT_GUARD" {
				t.Fatal(err)
			}
			blocked++
		}
	}
	if blocked != 1 || strings.Count(h.writes(), "POST") != 1 {
		t.Fatal(h.writes())
	}
}

func TestIntervene_IdempotencyReplayConflictAndRestartRecovery(t *testing.T) {
	h := newR6(t)
	q := liveR6("manual_drain")
	q.IdempotencyKey = "idempotent-101"
	var wg sync.WaitGroup
	var hits atomic.Int32
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := h.InterveneAccount(context.Background(), q, ForwardedAuth{})
			if e != nil {
				t.Error(e)
				return
			}
			if r.IdempotentReplay {
				hits.Add(1)
			}
		}()
	}
	wg.Wait()
	if hits.Load() != 11 {
		t.Fatal(hits.Load())
	}
	h.Service = NewService(h.m, h.store, h.cfgStore, h.syncClient, nil)
	h.nowFunc = func() time.Time { return h.now }
	r := h.run(t, q, "")
	logs, _ := h.ListAudit(10)
	if !r.IdempotentReplay || len(logs) != 1 || logs[0].RunID != r.RunID || strings.Count(h.writes(), "POST") != 1 {
		t.Fatal(r)
	}
	q.AccountID = 102
	h.run(t, q, "IDEMPOTENCY_CONFLICT")
	q.AccountID = 101
	q.Action = "manual_undrain"
	h.run(t, q, "IDEMPOTENCY_CONFLICT")
}

func TestIntervene_PersistenceFailClosed_DryRunZeroWrite_AuthGates(t *testing.T) {
	h := newR6(t)
	checker := &stubEnabledChecker{enabled: true}
	mux := http.NewServeMux()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer server.Close()
	NewHandler(h.Service, checker).RegisterRoutes(mux, auth.NewVerifier(server.URL, "fixture", 0).RequireAdmin)
	send := func(body, mode string, status int, reason string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/plugins/account-quality/scheduling/intervene", strings.NewReader(body))
		switch mode {
		case "ctl":
			req.Header.Set("X-Plugin-Ctl-Token", "fixture")
		case "user":
			req.Header.Set("Authorization", "Bearer user")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status || !strings.Contains(w.Body.String(), reason) || status == 409 && !strings.Contains(w.Body.String(), "group_impacts") {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	live := `{"account_id":101,"action":"manual_drain","dry_run":false}`
	send(live, "", 401, "UNAUTHORIZED")
	send(live, "user", 403, "FORBIDDEN")
	checker.enabled = false
	send(live, "ctl", 404, "PLUGIN_DISABLED")
	checker.enabled = true
	send(strings.Repeat("x", 65537), "ctl", 413, "REQUEST_BODY_TOO_LARGE")
	send(`{"account_id":1,"action":"clear_auth_lock","typo":1}`, "ctl", 400, "INVALID_JSON")
	send(`{"account_id":101,"action":"force_unbreak_cb"}`, "ctl", 409, "NOT_CIRCUIT_BROKEN")
	h.m.accounts[0].Status = "disabled"
	send(live, "ctl", 409, "ACCOUNT_RUNTIME_BLOCKED")
	h.m.accounts[0].Status = "active"
	h.m.groups[101] = []int64{7, 8}
	send(live, "ctl", 409, "GROUP_BLACKOUT_GUARD")
	h.m.groups[101] = []int64{7}
	orig := h.syncClient
	h.syncClient = &mockSyncClient{}
	send(live, "ctl", 412, "ADMIN_CREDENTIAL_REQUIRED")
	h.syncClient = orig
	h.store.testCheckWritableHook = func() error { return os.ErrPermission }
	send(live, "ctl", 503, "PERSISTENCE_UNAVAILABLE")
	send(`{"account_id":101,"action":"manual_drain"}`, "ctl", 200, `"status":"preview"`)
	for _, file := range []string{h.store.StatePath(), h.store.AuditPath()} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal(file, err)
		}
	}
	h.store.testCheckWritableHook = nil
	if err := os.WriteFile(h.store.StatePath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	send(live, "ctl", 503, "STATE_LOAD_DEGRADED")
	if h.writes() != "" {
		t.Fatal(h.writes())
	}
}

func TestAudit_PinLogging_AccountFilter_And_RollbackInteraction(t *testing.T) {
	h := newR6(t)
	ctx := context.Background()
	h.m.accounts[0].Schedulable = false
	h.seed(t, AccountScoringState{CircuitBrokenByPlugin: true, CircuitBreakFailCount: 2})
	for _, pin := range []bool{true, false} {
		pr, err := h.SetAccountPinned(ctx, SchedulingPinRequest{AccountID: 101, Pinned: boolPtr(pin), Reason: "api_key=sample-password"}, ForwardedAuth{})
		if err != nil || pr.RunID == "" {
			t.Fatal(pr, err)
		}
		rec, found, err := h.store.GetAuditByRunID(pr.RunID)
		if err != nil || !found || *rec.PinnedState != pin || rec.Trigger != "pin" || isRollbackableChange(rec.Changes[0]) || strings.Contains(rec.Reason, "sample-password") {
			t.Fatal(rec, err)
		}
		if _, err = h.RollbackScheduling(ctx, PriorityRollbackRequest{RunID: pr.RunID}, ForwardedAuth{}); !errors.Is(err, telemetry.ErrInvalidArgument) {
			t.Fatal(err)
		}
		if pin {
			h.tick(t)
			if h.state(t).CircuitBrokenByPlugin || h.state(t).CircuitBreakFailCount != 0 {
				t.Fatal("ghost CB")
			}
		}
	}
	h.m.accounts[0].Schedulable = true
	r := h.run(t, liveR6("manual_drain"), "")
	if h.state(t).ManualDrainedAt == nil {
		t.Fatal(r)
	}
	rb, err := h.RollbackScheduling(ctx, PriorityRollbackRequest{RunID: r.RunID, DryRun: boolPtr(false)}, ForwardedAuth{})
	if err != nil || h.state(t).ManualDrainedAt != nil {
		t.Fatal(rb, err)
	}
	mux := http.NewServeMux()
	NewHandler(h.Service, &stubEnabledChecker{true}).RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })
	for _, id := range []string{"101", "102", "-1", "oops"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/plugins/account-quality/scheduling/audit?account_id="+id+"&trigger=intervention", nil))
		var env struct{ Data AuditListResult }
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if id == "101" {
			if len(env.Data.Entries) != 1 || env.Data.Entries[0].RolledBackByRunID != rb.RunID || *env.Data.AccountID != 101 {
				t.Fatal(w.Body.String())
			}
		} else if id == "102" {
			if w.Code != 200 || len(env.Data.Entries) != 0 {
				t.Fatal(w.Body.String())
			}
		} else if w.Code != 400 {
			t.Fatal(w.Body.String())
		}
	}
	st := AccountScoringState{LastAuthErrorAt: &h.now, AuthResetAt: &h.now, TTFTCBResetAt: &h.now}
	resetStateForRollback(&st, PriorityApplyChange{NewPriority: 50}, PriorityApplyChange{Status: "applied"}, &PriorityAuditRecord{InterventionAction: "clear_auth_lock"}, h.cfgStore.Get().EffectiveScoring(), h.now)
	if st.LastAuthErrorAt != nil || st.AuthResetAt != nil || st.TTFTCBResetAt == nil {
		t.Fatal(st)
	}
}

func TestWatermarks_SQLBuilders_ZeroOverheadWhenEmpty_And_DailyLedgerIsolation(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	ids := []int64{102, 101}
	var args [][]any
	fake := &fakePGQueryer{fn: func(_ string, a ...any) (pgRows, error) { args = append(args, a); return &fakePGRows{}, nil }}
	p := &PostgresFeatureRepo{queryer: fake}
	for _, wm := range []map[int64]time.Time{nil, {}, {101: now, 102: now.Add(time.Second)}} {
		if _, err := p.QueryUsageMultiWindowBatchWithWatermarks(ctx, ids, now, now, now, now, 15000, wm); err != nil {
			t.Fatal(err)
		}
		if _, err := p.QueryErrorsMultiWindowBatchWithWatermarks(ctx, ids, now, now, now, now, true, true, wm); err != nil {
			t.Fatal(err)
		}
		if _, err := p.QueryScheduledTestLatencyBatchWithWatermarks(ctx, ids, now, now, now, wm); err != nil {
			t.Fatal(err)
		}
		if _, err := p.QueryAccountModelStatsBatchWithWatermarks(ctx, ids, now, now, wm); err != nil {
			t.Fatal(err)
		}
	}
	for i, n := range []int{6, 7, 4, 3} {
		plain, marked := fake.queries[i], fake.queries[i+8]
		if plain != fake.queries[i+4] || strings.Contains(plain, "wm.reset_at") || len(args[i]) != n || !strings.Contains(marked, fmt.Sprintf("UNNEST($%d::BIGINT[], $%d::TIMESTAMPTZ[])", n+1, n+2)) || len(args[i+8]) != n+2 || !reflect.DeepEqual(args[i+8][n], []int64{101, 102}) || !args[i+8][n+1].([]time.Time)[0].Equal(now) {
			t.Fatalf("query %d binding", i)
		}
		if i == 0 || i == 3 {
			if strings.Count(marked, "u.created_at >= wm.reset_at") != []int{18, 0, 0, 3}[i] {
				t.Fatalf("TTFT coverage %d", i)
			}
			for _, line := range strings.Split(marked, "\n") {
				if strings.Contains(line, "wm.reset_at") && !strings.Contains(line, "first_token_ms") {
					t.Fatal(line)
				}
			}
		}
		if i == 1 && (!strings.Contains(marked, "c.err_category='auth'") || !strings.Contains(marked, "c.created_at < wm.reset_at") || !strings.Contains(marked, "NOT (c.is_exempt AND $7::BOOL)")) {
			t.Fatal("auth filtering")
		}
		if i == 2 && (strings.Count(marked, "LEFT JOIN auth_wm") != 2 || strings.Count(marked, "r.created_at < wm.reset_at") != 2) {
			t.Fatal("probe ranks and aggregate")
		}
	}
	h := newR6(t)
	h.m.accounts[0].ID = 1
	h.m.hourlyErrors = map[int64][]HourlyErrorRow{1: {{AccountID: 1, HourIdx: 10, ErrorCount: 3, ErrorAuthCount: 3}}}
	h.repo = &formulaAwareDailyFinOpsRepo{mockFeatureRepo: h.m.mockFeatureRepo, cap: FinOpsCapabilityFull, formula: FinOpsCostFormulaStatsOrTotalXMultiplier}
	reports := func() (DailyPoolSummary, PeriodPoolSummary) {
		d, e := h.GetDailyReport(ctx, "2026-11-23", "UTC", true)
		if e != nil {
			t.Fatal(e)
		}
		per, e := h.GetPeriodReport(ctx, PeriodPresetCustom, "2026-11-22", "2026-11-23", "UTC", true)
		if e != nil {
			t.Fatal(e)
		}
		return d.PoolSummary, per.PoolSummary
	}
	d1, p1 := reports()
	q := liveR6("clear_auth_lock")
	q.AccountID = 1
	h.run(t, q, "")
	h.m.accounts[0].Schedulable = false
	q.Action = "force_unbreak_cb"
	h.run(t, q, "")
	d2, p2 := reports()
	if d1.TotalErrors == 0 || p1.TotalErrors == 0 || d1.ActualCost == nil || *d1.ActualCost == 0 || p1.ActualCost == nil || *p1.ActualCost == 0 || !reflect.DeepEqual(d1, d2) || !reflect.DeepEqual(p1, p2) {
		t.Fatalf("%+v %+v %+v %+v", d1, d2, p1, p2)
	}
}

func TestBackwardCompat_LoadV150StateConfigAudit(t *testing.T) {
	h := newR6(t)
	path := filepath.Join(t.TempDir(), "account-quality.json")
	for file, data := range map[string]string{
		path:                `{"scoring":{"enabled":true,"algorithm_version":"v2","scheduling":{"mode":"dry_run","pinned_account_ids":[101]}}}`,
		h.store.StatePath(): `{"schema_version":1,"accounts":{"101":{"account_id":101,"has_ema":true,"ema_score":73.5}}}`,
		h.store.AuditPath(): `{"trigger":"manual","run_id":"legacy","changes":[{"account_id":101,"status":"applied","old_priority":50,"new_priority":10}]}`,
	} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := telemetry.NewConfigStore(path)
	if err != nil || !toPinnedSet(cfg.Get().EffectiveScoring().Scheduling.PinnedAccountIDs)[101] {
		t.Fatal(err)
	}
	if st := h.state(t); st.EMAScore != 73.5 || st.AuthResetAt != nil || st.ManualDrainedAt != nil {
		t.Fatal(st)
	}
	logs, err := h.ListAudit(1)
	if err != nil || len(logs) != 1 || !isRollbackableChange(logs[0].Changes[0]) {
		t.Fatal(logs, err)
	}
}

func TestIntervene_ControlFieldsStateOnlyAndPartialReplay(t *testing.T) {
	h := newR6(t)
	h.m.accounts[0].Schedulable = false
	h.m.accounts[0].Priority = 150
	h.seed(t, AccountScoringState{LastAuthErrorAt: &h.now, CircuitBrokenByPlugin: true})
	q := liveR6("clear_auth_lock")
	out := h.run(t, q, "")
	if out.After.Schedulable || out.Status != "applied" || h.writes() != "" || !h.state(t).CircuitBrokenByPlugin {
		t.Fatal(out)
	}
	logs, _ := h.ListAudit(3)
	if len(logs) != 1 || isRollbackableChange(logs[0].Changes[0]) || strings.Join(logs[0].WatermarksSet, ",") != "auth" {
		t.Fatalf("%+v", logs)
	}
	metrics := h.EnrichBatch(context.Background(), map[string]telemetry.AccountQualityMetric{"101": {AccountID: 101}}, nil, h.now)
	if m := metrics["101"]; m.AuthResetAt == nil || m.AuthLocked || !m.CircuitBrokenByPlugin || m.LastInterventionAction != q.Action {
		t.Fatalf("%+v", m)
	}
	q.EnableSchedulable = boolPtr(true)
	if out = h.run(t, q, ""); !out.After.Schedulable || h.state(t).CircuitBrokenByPlugin || !strings.HasPrefix(h.writes(), "POST") {
		t.Fatal(out)
	}
	h = newR6(t)
	h.fail[2] = "<html>"
	h.fail[3] = "500"
	mux := http.NewServeMux()
	NewHandler(h.Service, &stubEnabledChecker{true}).RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })
	var runID string
	for _, status := range []int{502, 200} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/plugins/account-quality/scheduling/intervene", strings.NewReader(`{"account_id":101,"action":"manual_drain","target_priority":600,"dry_run":false,"idempotency_key":"partial-101"}`)))
		var env struct {
			Reason string
			Data   AccountInterventionResponse
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		r := env.Data
		if w.Code != status || r.Status != "partial_failed" || r.RunID == "" || r.After.Priority != 600 || !r.After.Schedulable || r.After.ManualDrained || len(h.calls) != 3 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if status == 502 {
			if env.Reason != "INTERVENTION_PARTIAL_FAILED" {
				t.Fatal(env)
			}
			runID = r.RunID
		} else if !r.IdempotentReplay || runID != r.RunID {
			t.Fatal(env)
		}
	}
}

func TestIntervene_PersistenceWarningsAndPendingFlush(t *testing.T) {
	h := newR6(t)
	h.store.testSaveStateHook = func() error { return os.ErrPermission }
	q := liveR6("clear_auth_lock")
	q.IdempotencyKey = "pending-101"
	r := h.run(t, q, "")
	if len(r.PersistenceWarnings) != 1 || !strings.HasPrefix(r.PersistenceWarnings[0], "state_save_failed:") {
		t.Fatal(r)
	}
	logs, _ := h.ListAudit(1)
	if len(logs[0].WatermarksSet) != 0 {
		t.Fatal("reported failed save as durable")
	}
	h.run(t, liveR6("manual_drain"), "PERSISTENCE_UNAVAILABLE")
	if !h.run(t, q, "").IdempotentReplay || len(h.calls) != 1 {
		t.Fatal(h.writes())
	}
	h.store.testSaveStateHook = nil
	h.store.testAppendAuditHook = func() error { return os.ErrPermission }
	r = h.run(t, liveR6("manual_drain"), "")
	st := h.state(t)
	if st.AuthResetAt == nil || st.ManualDrainedAt == nil || len(r.PersistenceWarnings) != 1 || !strings.HasPrefix(r.PersistenceWarnings[0], "audit_append_failed:") {
		t.Fatal(st, r)
	}
}

func TestIntervene_AutoGuardAndValidation(t *testing.T) {
	for _, kind := range []string{"rate", "overload", "temp", "quarantine", "cross"} {
		t.Run(kind, func(t *testing.T) {
			h := newR6(t)
			h.slow()
			peer := &h.m.accounts[1]
			future := h.now.Add(time.Hour)
			switch kind {
			case "rate":
				peer.RateLimitResetAt = &future
			case "overload":
				peer.OverloadUntil = &future
			case "temp":
				peer.TempUnschedulableUntil = &future
			case "cross":
				h.m.groups[101] = []int64{7, 8}
			case "quarantine":
				delete(h.m.usageMulti, 102)
				old := h.now.Add(-time.Minute)
				h.m.schedTests[102] = ScheduledTestAggRow{LatestStatus: "failed", LatestCreatedAt: &old, LatestErrorMessage: "timeout", RecentSamples: []ScheduledTestSample{{Status: "failed", CreatedAt: old, ErrorMessage: "timeout"}}, WindowTotalCount: 1, WindowFailCount: 1}
			}
			for range 3 {
				h.tick(t)
			}
			if strings.Contains(h.writes(), "POST") || h.m.accounts[0].Priority != 600 {
				t.Fatal(h.writes())
			}
		})
	}
	h := newR6(t)
	for _, q := range []AccountInterventionRequest{{AccountID: 101, Action: "invalid"}, {AccountID: -1, Action: "manual_drain"}, {AccountID: 101, Action: "manual_drain", TargetPriority: v2IntPtr(1001)}, {AccountID: 101, Action: "manual_drain", Reason: strings.Repeat("字", 201)}, {AccountID: 101, Action: "manual_drain", IdempotencyKey: "short"}} {
		h.run(t, q, "INVALID_ARGUMENT")
	}
	q := liveR6("manual_drain")
	q.AcknowledgeBlackoutRisk = true
	h.run(t, q, "INVALID_ARGUMENT")
	if h.writes() != "" {
		t.Fatal(h.writes())
	}
}

func TestIntervene_GuardBetweenPutAndPost(t *testing.T) {
	h := newR6(t)
	client := h.syncClient.(*Sub2APIAdminClient)
	var checks int
	changes, err := client.ExecutePriorityPlanWithGuard(context.Background(), []PriorityChangePlan{{AccountID: 101, OldPriority: 50, NewPriority: 600, OldSchedulable: true, TargetSchedulable: boolPtr(false)}}, ForwardedAuth{}, false, func(int64) string {
		checks++
		if checks == 2 {
			return "pinned_mid_flight"
		}
		return ""
	})
	if err != nil || len(changes) != 1 || changes[0].Status != "skipped" || changes[0].Reason != "pinned_mid_flight; priority_compensated" || h.m.accounts[0].Priority != 50 || strings.Contains(h.writes(), "POST") {
		t.Fatal(changes, err, h.writes())
	}
}

func TestIntervene_UndrainRollbackRechecksCapacity(t *testing.T) {
	h := newR6(t)
	q := liveR6("manual_drain")
	q.TargetPriority = v2IntPtr(600)
	h.run(t, q, "")
	restored := h.run(t, liveR6("manual_undrain"), "")
	rb := PriorityRollbackRequest{RunID: restored.RunID, DryRun: boolPtr(false)}
	h.m.accounts[1].Schedulable = false
	before := h.writes()
	_, err := h.RollbackScheduling(context.Background(), rb, ForwardedAuth{})
	var e *interventionError
	if !errors.As(err, &e) || e.code != "GROUP_BLACKOUT_GUARD" || before != h.writes() {
		t.Fatalf("%v %s", err, h.writes())
	}
	h.m.accounts[1].Schedulable = true
	if _, err = h.RollbackScheduling(context.Background(), rb, ForwardedAuth{}); err != nil {
		t.Fatal(err)
	}
	st := h.state(t)
	if st.ManualDrainedAt == nil || st.PreDrainPriority == nil || *st.PreDrainPriority != 50 || h.m.accounts[0].Schedulable {
		t.Fatal(st)
	}
}
