package scoring

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sub2api-plugin-host/internal/telemetry"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r7Repo struct {
	*groupedMockRepo
	calls      atomic.Int32
	wrongClass atomic.Bool
	wait       chan struct{}
	entered    chan struct{}
	fail       bool
}

func (r *r7Repo) QueryUsageMultiWindowBatchDualThresholds(ctx context.Context, ids []int64, _, _, _, _ time.Time, _ int, b, c map[int64]int, _ map[int64]time.Time) (map[int64]MultiWindowUsageRow, map[int64]MultiWindowUsageRow, error) {
	r.calls.Add(1)
	if c != nil && telemetry.PGClassFromContext(ctx) != telemetry.PGClassOLAP {
		r.wrongClass.Store(true)
	}
	if r.entered != nil {
		r.entered <- struct{}{}
		<-r.wait
	}
	if r.fail {
		return nil, nil, context.DeadlineExceeded
	}
	load := func(th map[int64]int) map[int64]MultiWindowUsageRow {
		out := map[int64]MultiWindowUsageRow{}
		for _, id := range ids {
			ms := 520
			if id == 101 || id == 102 || id == 104 {
				ms = 12000
			}
			w := WindowUsageStats{SuccessCount: 15, TTFTSampleCount: 15, TTFTAvgMs: &ms, TTFTP50Ms: &ms, TTFTP95Ms: &ms}
			if ms >= th[id] {
				w.TTFTSlowCount = 15
				w.TTFTSlowSpanSec = 600
			}
			out[id] = MultiWindowUsageRow{
				AccountID:            id,
				Short:                w,
				Medium:               w,
				Long:                 w,
				BurstSuccessCount:    3,
				BurstTTFTSampleCount: 3,
				BurstTTFTAvgMs:       &ms,
				BurstTTFTSlowCount:   w.TTFTSlowCount / 5,
			}
		}
		return out
	}
	return load(b), load(c), nil
}

func r7Pool(t *testing.T, n int) (*Service, *r7Repo, http.Handler, *stubEnabledChecker) {
	t.Helper()
	s, base, _, _, cfg := newTestServiceHarness(t)
	r := &r7Repo{groupedMockRepo: &groupedMockRepo{base, map[int64][]int64{}}}
	s.repo = r
	base.accounts = nil
	base.errorsMulti = nil
	base.schedTests = nil
	for i := 0; i < n; i++ {
		id := int64(i + 101)
		size := 5
		if i == 0 {
			size = 100
		}
		r.groups[id] = []int64{int64(1 + i/3)}
		base.accounts = append(base.accounts, telemetry.AccountRuntimeRow{ID: id, Name: fmt.Sprintf("Route-%03d", id), Status: "active", Platform: "openai", Schedulable: true, ConcurrencyKnown: true, Concurrency: size, Priority: 999})
	}
	svc := telemetry.NewService(base, cfg)
	svc.SetConfigRiskGateEvaluator(s)
	svc.SetConfigChangeAuditor(s)
	svc.SetOnConfigChanged(s.InvalidateCache)
	mux := http.NewServeMux()
	enabled := &stubEnabledChecker{enabled: true}
	wrap := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.Header.Get("Authorization") == "" {
				w.WriteHeader(401)
				return
			}
			h.ServeHTTP(w, q)
		})
	}
	h := NewHandler(s, enabled)
	h.RegisterRoutes(mux, wrap)
	telemetry.NewHandler(svc, enabled).RegisterRoutes(mux, wrap)
	return s, r, h.GuardGroupPolicyPaths(mux, wrap), enabled
}

func r7Call(m http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/plugins/account-quality/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	return w
}

func r7Policies() map[string]telemetry.GroupSLAPolicyOverride {
	floor := 30.0
	return map[string]telemetry.GroupSLAPolicyOverride{"group:1": {SLATier: "vip", TTFTCircuitBreakAvgMs: v2IntPtr(8000), MinAvailableConcurrencyFloor: v2IntPtr(50), MinAvailableConcurrencyRatioPct: &floor}, "group:2": {SLATier: "batch", TTFTCircuitBreakAvgMs: v2IntPtr(30000), TTFTCircuitBreakDisableSchedulable: boolPtr(false)}}
}

func TestR7DualSQL(t *testing.T) {
	f := &fakePGQueryer{fn: func(sql string, args ...any) (pgRows, error) {
		if len(args) != 11 || strings.Count(sql, "FROM usage_logs") != 1 || !strings.Contains(sql, "LEFT JOIN UNNEST") || !strings.Contains(sql, "COALESCE(cfg.base_ms, $6)") || !strings.Contains(sql, "COALESCE(cfg.cand_ms, $11)") || !slices.Equal(args[8].([]int), []int{8000, 30000}) || !slices.Equal(args[9].([]int), []int{4000, 15000}) {
			t.Fatal(sql, args)
		}
		return &fakePGRows{}, nil
	}}
	repo := PostgresFeatureRepo{queryer: f}
	now := time.Now()
	_, _, e := repo.QueryUsageMultiWindowBatchDualThresholds(context.Background(), []int64{1, 2}, now, now, now, now, 15000, map[int64]int{1: 8000, 2: 30000}, map[int64]int{1: 4000}, map[int64]time.Time{2: now})
	if e != nil || len(f.queries) != 1 {
		t.Fatal(e)
	}
}

func TestR7SteadyAndFloor(t *testing.T) {
	s, r, _, _ := r7Pool(t, 6)
	q := WhatIfRequest{}
	run := func() *WhatIfResponse {
		d, err := s.RunWhatIf(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := run()
	if d.RiskGate.RequiresConfirmation || d.AccountDiffSummary.NetChangedCount != 0 {
		t.Fatal(d.AccountDiffSummary)
	}
	p := r7Policies()
	q.GroupPolicies = &p
	d = run()
	if d.AccountDiffSummary.NewlyCircuitBrokenCount != 1 || d.AccountDiffSummary.CBBlockedByFloorCount != 1 || d.GroupSLADiffs[0].AvailConcurrencyAfter != 105 || d.AccountDiffs[0].AccountID != 102 || !d.RiskGate.RequiresConfirmation {
		t.Fatalf("%+v %+v %+v", d.AccountDiffSummary, d.GroupSLADiffs, d.AccountDiffs)
	}
	for _, a := range d.AccountDiffs {
		if a.AccountID == 101 && (!a.CBBlockedByFloor || a.CandidateTier != TierQuarantine) || a.AccountID == 104 && a.CandidateCBPlanned {
			t.Fatal(a)
		}
	}
	if r.calls.Load() != 2 || r.wrongClass.Load() {
		t.Fatal("invalid OLAP acquisition")
	}
	q.GroupKeyFilter = "group:2"
	q.OnlyChangedAccounts = boolPtr(true)
	if !run().CacheHit || r.calls.Load() != 2 {
		t.Fatal("projection missed cache")
	}
	x := p["group:1"]
	x.MinAvailableConcurrencyFloor = v2IntPtr(200)
	p["group:1"] = x
	if !slices.Contains(run().RiskGate.Reasons, "concurrency_floor_tightened_breach") {
		t.Fatal("missing EC-9")
	}
}

func TestR7Arbitration(t *testing.T) {
	sc := telemetry.DefaultScoringConfig()
	hash, digest := sc.ScoringProfileHash(), sc.SchedulingControlDigest()
	sc.GroupPolicies = r7Policies()
	a := ResolveAccountEffectivePolicy([]string{"group:2", "group:1"}, sc)
	if a.TTFTCircuitBreakAvgMs != 8000 || a.MatchedPolicyGroupKey != "group:1" || a.TTFTCircuitBreakDisableSchedulable || hash != sc.ScoringProfileHash() || digest == sc.SchedulingControlDigest() {
		t.Fatal(a)
	}
	p := ResolveEffectiveGroupPolicy("group:1", sc)
	st := GroupCapacityState{
		UsableNonDead:       3,
		RemainingAvailAccs:  3,
		TotalConcurrency:    110,
		RemainingAvailConc:  110,
		ConcurrencyCoverage: ComputeConcurrencyCoverage(3, 2, 110),
	}
	g := CanCircuitBreakDisableInGroupV2(st, p, true, 100, true)
	if !g.BlockedByConcurrencyFloor || !g.BlockedByConcurrencyRatio || st.ConcurrencyCoverage != "partial" {
		t.Fatal(g)
	}
	st.ConcurrencyCoverage = ComputeConcurrencyCoverage(0, 0, 0)
	if !CanCircuitBreakDisableInGroupV2(st, p, true, 100, true).Allowed {
		t.Fatal("unknown")
	}
	p.TTFTCircuitBreakMaxGroupDisablePct = 0
	g = CanCircuitBreakDisableInGroupV2(st, p, true, 5, true)
	if g.CBMaxAllowed != 0 || !g.BlockedByCBCap {
		t.Fatal(g)
	}
	s, r, _, _ := r7Pool(t, 6)
	r.groups[101] = []int64{1, 2}
	r.groups[102] = []int64{1, 2}
	pol := r7Policies()
	pol["group:2"] = telemetry.GroupSLAPolicyOverride{MinAvailableConcurrencyFloor: v2IntPtr(20)}
	pol["group:1"] = telemetry.GroupSLAPolicyOverride{
		TTFTCircuitBreakAvgMs:              v2IntPtr(8000),
		TTFTCircuitBreakMaxGroupDisablePct: v2IntPtr(80),
		MinAvailableConcurrencyRatioPct:    new(float64),
	}
	d, e := s.RunWhatIf(context.Background(), WhatIfRequest{GroupPolicies: &pol})
	if e != nil || d.AccountDiffSummary.NewlyCircuitBrokenCount != 1 || d.AccountDiffSummary.CBBlockedByFloorCount != 1 {
		t.Fatal(e, d.AccountDiffSummary)
	}
}

func TestR7ManualAndRollback(t *testing.T) {
	h := newR6(t)
	h.m.accounts[0].Concurrency = 100
	h.m.accounts[1].Concurrency = 5
	a := h.m.accounts[1]
	a.ID = 103
	h.m.accounts = append(h.m.accounts, a)
	h.m.groups[103] = []int64{7}
	if _, e := h.cfgStore.Update(func(c *telemetry.AccountQualityConfig) { c.Scoring.V2.DefaultMinAvailableConcurrencyRatioPct = nil }); e != nil {
		t.Fatal(e)
	}
	q := liveR6("manual_drain")
	q.TargetPriority = v2IntPtr(600)
	if r := h.run(t, q, "GROUP_SLA_FLOOR_GUARD"); !r.FloorBreachRisk || r.BlackoutRisk {
		t.Fatal(r)
	}
	q.AcknowledgeBlackoutRisk = true
	h.run(t, q, "GROUP_SLA_FLOOR_GUARD")
	q.Reason = "紧急维护摘流"
	seen := false
	h.SetBlackoutOverrideObserver(r6Observer(func(e BlackoutOverrideEvent) {
		seen = e.Groups[0].FloorBreachRisk && e.Groups[0].AvailableAccountsAfter == 2
	}))
	if !h.run(t, q, "").ForcedFloorOverride || !seen {
		t.Fatal("no notification")
	}
	u := h.run(t, liveR6("manual_undrain"), "")
	writes := h.writes()
	_, err := h.RollbackScheduling(context.Background(), PriorityRollbackRequest{RunID: u.RunID, DryRun: boolPtr(false)}, ForwardedAuth{})
	var guard *interventionError
	if !errors.As(err, &guard) || guard.code != "GROUP_SLA_FLOOR_GUARD" || writes != h.writes() {
		t.Fatal(err)
	}
}

func TestR7NoSideEffects(t *testing.T) {
	s, r, m, _ := r7Pool(t, 600)
	if err := s.store.SaveState(emptyScoringState()); err != nil {
		t.Fatal(err)
	}
	if err := s.cfgStore.Save(s.cfgStore.Get()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(filepath.Dir(s.store.StatePath()))
	paths := []string{s.store.AuditPath(), filepath.Join(dir, "alerts/state.json"), filepath.Join(dir, "configs/account-quality.json"), s.store.StatePath()}
	for _, p := range paths[:2] {
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte("{}"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	read := func() string {
		out := ""
		for _, p := range paths {
			v, e := os.ReadFile(p)
			if e != nil {
				t.Fatal(e)
			}
			info, _ := os.Stat(p)
			out += string(v) + info.ModTime().String()
		}
		return out
	}
	before := read()
	for i := 0; i < 10; i++ {
		w := r7Call(m, "POST", "scoring/what-if", "{}")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"accounts_truncated":true`) {
			t.Fatal(w.Code)
		}
	}
	if read() != before || r.calls.Load() != 1 || r.wrongClass.Load() || s.syncClient.(*mockSyncClient).calls != 0 {
		t.Fatal("unexpected side effects")
	}
	p := r7Policies()
	d, e := s.RunWhatIf(context.Background(), WhatIfRequest{GroupPolicies: &p})
	if e != nil || len(d.AccountDiffs) != 500 || d.AccountDiffs[0].AccountID != 102 {
		t.Fatal(e)
	}
}

func TestR7SlotsAndTOCTOU(t *testing.T) {
	s, r, m, _ := r7Pool(t, 6)
	r.wait = make(chan struct{})
	r.entered = make(chan struct{}, 5)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"group_policies":{"group:1":{"note":"%d"}}}`, i)
			if w := r7Call(m, "POST", "scoring/what-if", body); w.Code != 200 {
				t.Error(w.Code)
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		select {
		case <-r.entered:
		case <-time.After(3 * time.Second):
			close(r.wait)
			t.Fatal("slot timeout")
		}
	}
	for i := 0; i < 2; i++ {
		if w := r7Call(m, "POST", "scoring/what-if", "{}"); w.Code != 429 {
			t.Error(w.Code)
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		w := r7Call(m, "PUT", "scoring/group-policies/group%3A2", `{"enforce_what_if_gate":true,"policy":{"note":"race"}}`)
		if w.Code != 409 || !strings.Contains(w.Body.String(), "CONFIG_VERSION_CONFLICT") {
			t.Error(w.Body)
		}
	}()
	select {
	case <-r.entered:
	case <-time.After(3 * time.Second):
		close(r.wait)
		t.Fatal("gate timeout")
	}
	_, err := s.SetAccountPinned(context.Background(), SchedulingPinRequest{AccountID: 101, Pinned: boolPtr(true)}, ForwardedAuth{})
	if err != nil {
		t.Error(err)
	}
	close(r.wait)
	wg.Wait()
}

func TestR7ConcurrentCAS(t *testing.T) {
	s, _, m, _ := r7Pool(t, 6)
	var wg sync.WaitGroup
	start := s.cfgStore.Get().ConfigVersion
	var writes atomic.Int64
	pinned := make(chan int64, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				v := s.cfgStore.Get().ConfigVersion
				var w *httptest.ResponseRecorder
				switch i % 5 {
				case 0:
					w = r7Call(m, "POST", "scheduling/pin", fmt.Sprintf(`{"expected_config_version":%d,"account_id":%d,"pinned":true}`, v, 1000+i*10+j))
				case 1:
					w = r7Call(m, "PUT", "config", fmt.Sprintf(`{"expected_config_version":%d,"auto_refresh_seconds":30}`, v))
				case 2:
					w = r7Call(m, "PUT", "scoring/group-policies/group:1", fmt.Sprintf(`{"expected_config_version":%d,"policy":{"note":"%d/%d"}}`, v, i, j))
				case 3:
					w = r7Call(m, "POST", "scoring/what-if", "{}")
				case 4:
					if e := s.RunHealthInspectTick(context.Background()); e != nil {
						t.Error(e)
					}
					continue
				}
				if w.Code == 200 && i%5 < 3 {
					writes.Add(1)
					if i%5 == 0 {
						pinned <- int64(1000 + i*10 + j)
					}
				}
				if w.Code != 200 && !(w.Code == 429 && i%5 == 3) && (w.Code != 409 || !strings.Contains(w.Body.String(), "CONFIG_VERSION_CONFLICT")) {
					t.Error(w.Code, w.Body)
				}
			}
		}(i)
	}
	wg.Wait()
	close(pinned)
	got := s.cfgStore.Get()
	for id := range pinned {
		if !slices.Contains(got.Scoring.Scheduling.PinnedAccountIDs, id) {
			t.Fatalf("lost concurrent pin %d", id)
		}
	}
	v := got.ConfigVersion
	if v != start+writes.Load() {
		t.Fatalf("version %d, initial %d, commits %d", v, start, writes.Load())
	}
	w := r7Call(m, "POST", "scheduling/pin", fmt.Sprintf(`{"expected_config_version":%d,"account_id":101,"pinned":true}`, v))
	if w.Code != 200 || s.cfgStore.Get().ConfigVersion != v+1 {
		t.Fatal(w.Body)
	}
	for _, path := range []string{"config", "scoring/group-policies/group:2"} {
		if w := r7Call(m, "PUT", path, fmt.Sprintf(`{"expected_config_version":%d,"policy":{}}`, v)); w.Code != 409 {
			t.Fatal(w.Body)
		}
	}
	if !slices.Contains(s.cfgStore.Get().Scoring.Scheduling.PinnedAccountIDs, int64(101)) {
		t.Fatal("pin lost")
	}
}

func TestR7GateSecurity(t *testing.T) {
	s, r, m, on := r7Pool(t, 6)
	call := func(method, path, body string, status int, match string) {
		t.Helper()
		w := r7Call(m, method, path, body)
		if w.Code != status || !strings.Contains(w.Body.String(), match) {
			t.Fatalf("%s %d %.250s", path, w.Code, w.Body.String())
		}
	}
	const gp = "scoring/group-policies/"
	const wi = "scoring/what-if"
	for method, path := range map[string]string{"POST": wi, "PUT": gp + "group:1", "DELETE": gp + "group:1"} {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest(method, "/api/plugins/account-quality/"+path, nil))
		if w.Code != 401 {
			t.Fatal(w.Code)
		}
		on.enabled = false
		call(method, path, "{}", 404, "PLUGIN_DISABLED")
		on.enabled = true
		if method != "DELETE" {
			call(method, path, `{"extra":1}`, 400, "INVALID_JSON")
			call(method, path, strings.Repeat(" ", 257<<10), 413, "REQUEST_BODY_TOO_LARGE")
		}
	}
	for _, k := range []string{"../etc", "%2F", "group:0", "group:01", "platform:Bad", "%2e%2e%2Fetc", "%5c", "%00", "group:1/extra"} {
		call("PUT", gp+k, "{}", 400, "INVALID_ARGUMENT")
	}
	call("POST", wi, `{"v2":{"ttft_circuit_break_avg_ms":8000}}`, 200, "candidate_policy_hash")
	call("DELETE", gp+"group:2?unknown=true", "", 400, "INVALID_ARGUMENT")
	call("PUT", gp+"group%3A1", `{"policy":{"ttft_circuit_break_max_group_disable_pct":0,"note":"Bearer syntheticCredential"}}`, 200, "***REDACTED***")
	call("PUT", "config", `{"scoring":{"scheduling":{"mode":"auto"}}}`, 200, "group:1")
	call("PUT", "config", `{"scoring":{"group_policies":{}}}`, 200, `"group_policies":{}`)
	call("PUT", "config", `{"scoring":{"algorithm_version":"v1"},"enforce_what_if_gate":true}`, 409, "algorithm_version_changed")
	call("PUT", "config", `{"scoring":{"algorithm_version":"v1"},"enforce_what_if_gate":true,"high_risk_ack":true,"change_reason":"Bearer syntheticCredential"}`, 200, "config_version")
	raw, _ := os.ReadFile(s.store.AuditPath())
	if !strings.Contains(string(raw), "config_change") || strings.Contains(string(raw), "syntheticCredential") || strings.Contains(fmt.Sprint(s.cfgStore.Get().Scoring.GroupPolicies), "syntheticCredential") {
		t.Fatal("unsafe audit")
	}
	r.fail = true
	call("PUT", "config", `{"scoring":{"scheduling":{"mode":"dry_run"}},"enforce_what_if_gate":true}`, 200, "dry_run")
	call("PUT", gp+"group:2", `{"policy":{"note":"ok"},"enforce_what_if_gate":true}`, 409, `"degraded_olap":true`)
	call("PUT", gp+"group:2", `{"policy":{"note":"ok"},"enforce_what_if_gate":true,"high_risk_ack":true}`, 200, "group:2")
	call("PUT", "config", `{"scoring":{"enabled":false},"enforce_what_if_gate":true}`, 200, "config_version")
	call("DELETE", gp+"group:2?high_risk_ack=true", "", 200, `"changed":true`)
	call("DELETE", gp+"group:2", "", 200, `"changed":false`)
	call("POST", wi, "{}", 503, "SCORING_QUERY_FAILED")
}

func TestR7Latency(t *testing.T) {
	_, _, m, _ := r7Pool(t, 200)
	var miss, hit []time.Duration
	for i := 0; i < 20; i++ {
		body := fmt.Sprintf(`{"group_policies":{"group:1":{"note":"%d"}}}`, i)
		for _, list := range []*[]time.Duration{&miss, &hit} {
			start := time.Now()
			w := r7Call(m, "POST", "scoring/what-if", body)
			if w.Code != 200 {
				t.Fatal(w.Code)
			}
			*list = append(*list, time.Since(start))
		}
	}
	slices.Sort(miss)
	slices.Sort(hit)
	t.Log("200 accounts p95", miss[18], hit[18])
}

func TestR7TopologyDefaults(t *testing.T) {
	total, available := 100, 20
	item := GroupSLATopologyItem{TotalAccounts: 3, AvailableAccounts: 2, AvailableRatioPct: 66.67, TotalConcurrency: &total, AvailableConcurrency: &available, EffectivePolicy: ResolveEffectiveGroupPolicy("group:1", telemetry.DefaultScoringConfig())}
	if level, reasons := evaluateGroupRiskState(item, true, GroupCBCapacity{}); level != GroupRiskWarning || !slices.Contains(reasons, "concurrency_ratio_below_default_floor") {
		t.Fatal(level, reasons)
	}
	item.EffectivePolicy.HasCustomConcurrencyRatioFloor = true
	if level, reasons := evaluateGroupRiskState(item, true, GroupCBCapacity{}); level != GroupRiskCritical {
		t.Fatal(level, reasons)
	}
}

func TestR7GroupGateDefault(t *testing.T) {
	s, r, m, _ := r7Pool(t, 6)
	_, err := s.cfgStore.Update(func(c *telemetry.AccountQualityConfig) { c.Scoring.Scheduling.Mode = "auto" })
	if err != nil {
		t.Fatal(err)
	}
	check := func(method, key, body string, status int, match string) {
		t.Helper()
		before := s.cfgStore.Get().ConfigVersion
		w := r7Call(m, method, "scoring/group-policies/group%3A"+key, body)
		if w.Code != status || !strings.Contains(w.Body.String(), match) || status == 409 && s.cfgStore.Get().ConfigVersion != before {
			t.Fatal(w.Code, w.Body)
		}
	}
	check("PUT", "1", `{"policy":{"ttft_circuit_break_avg_ms":8000},"high_risk_ack":false}`, 409, "HIGH_RISK_CONFIG_CONFIRM_REQUIRED")
	r.fail = true
	check("PUT", "2", `{"policy":{"note":"test"}}`, 409, `"degraded_olap":true`)
	check("PUT", "2", `{"policy":{"note":"test"},"enforce_what_if_gate":false}`, 200, `"changed":true`)
	check("DELETE", "2", "", 409, `"degraded_olap":true`)
	check("DELETE", "2?enforce_what_if_gate=0", "", 400, "INVALID_ARGUMENT")
	check("DELETE", "2?enforce_what_if_gate=false", "", 200, `"changed":true`)
}

func TestR7IndependentConcurrencyFloors(t *testing.T) {
	sc := telemetry.DefaultScoringConfig()
	for _, abs := range []int{10, 0, 30} {
		for _, ratio := range []*float64{nil, new(float64), v2FloatPtr(40)} {
			p := telemetry.GroupSLAPolicyOverride{MinAvailableConcurrencyFloor: &abs, MinAvailableConcurrencyRatioPct: ratio}
			sc.GroupPolicies = map[string]telemetry.GroupSLAPolicyOverride{"group:1": p}
			g := GroupSLATopologyItem{GroupKey: "group:1", TotalAccounts: 3, AvailableAccounts: 3, AvailableRatioPct: 100, TotalConcurrency: v2IntPtr(100), AvailableConcurrency: v2IntPtr(20), ConcurrencyCoverage: "full"}
			risk := func() (string, []string) {
				g.EffectivePolicy = ResolveEffectiveGroupPolicy(g.GroupKey, sc)
				sig := topologySignals([]GroupSLATopologyItem{g}, nil)[0]
				if sig.HasCustomConcurrencyAbsFloor != (abs > 0) || sig.HasCustomConcurrencyRatioFloor != (inherited(ratio, 0) > 0) {
					t.Fatal(sig)
				}
				return evaluateGroupRiskState(g, true, GroupCBCapacity{})
			}
			level, reasons := risk()
			switch {
			case abs > 20 || inherited(ratio, 0) > 20:
				if level != GroupRiskCritical {
					t.Fatal(level, reasons)
				}
			case ratio == nil:
				if level != GroupRiskWarning || !slices.Contains(reasons, "concurrency_ratio_below_default_floor") {
					t.Fatal(level, reasons)
				}
				sc.V2.DefaultMinAvailableConcurrencyRatioPct = new(float64)
				if level, reasons = risk(); level != GroupRiskHealthy {
					t.Fatal(level, reasons)
				}
				sc.V2.DefaultMinAvailableConcurrencyRatioPct = v2FloatPtr(25)
			default:
				if level != GroupRiskHealthy {
					t.Fatal(level, reasons)
				}
				p.AlertMinAvailableConcurrencyRatioPct = v2FloatPtr(30)
				sc.GroupPolicies[g.GroupKey] = p
				if level, reasons = risk(); level != GroupRiskWarning || !slices.Contains(reasons, "concurrency_ratio_warning") {
					t.Fatal(level, reasons)
				}
			}
		}
	}
}

func TestR7MultiGroupFiveDimensionArbitration(t *testing.T) {
	s, r, _, _ := r7Pool(t, 12)
	cfg := s.cfgStore.Get()
	sc := cfg.Scoring
	sc.GroupPolicies = r7Policies()
	a, b := sc.GroupPolicies["group:1"], sc.GroupPolicies["group:2"]
	a.MinAvailableConcurrencyFloor = nil
	a.MinAvailableConcurrencyRatioPct = new(float64)
	a.TTFTCircuitBreakMaxGroupDisablePct = v2IntPtr(80)
	b.MinAvailableConcurrencyFloor = v2IntPtr(20)
	b.MinAvailableConcurrencyRatioPct = new(float64)
	r.groups[101] = []int64{2, 1}
	r.groups[102] = []int64{1, 2}
	now := s.nowFunc().UTC()
	sc.GroupPolicies["group:1"], sc.GroupPolicies["group:2"] = a, b
	snap, e := s.fetchPoolSnapshot(context.Background(), cfg, nil, now)
	if e != nil {
		t.Fatal(e)
	}
	run := func() *poolEvalResult {
		t.Helper()
		sc.GroupPolicies["group:1"], sc.GroupPolicies["group:2"] = a, b
		res, e := evaluatePoolFromSnapshot(snap, snap.UsageMap, cfg, poolEvalOpts{WhatIfSteadyState: true, BypassDwell: true, ForceIgnoreCooldown: true})
		if e != nil {
			t.Fatal(e)
		}
		return res
	}
	if snap.UsageMap[101].Short.TTFTSlowCount != 15 || snap.UsageMap[104].Short.TTFTSlowCount != 0 {
		t.Fatal("8s/30s arbitration")
	}
	disabled := func(res *poolEvalResult) int {
		n := 0
		for _, it := range res.items {
			if it.AccountID == 101 || it.AccountID == 102 {
				if !inherited(it.TargetSchedulable, true) {
					n++
				}
			}
		}
		return n
	}
	if disabled(run()) != 0 {
		t.Fatal("batch veto ignored")
	}
	b.TTFTCircuitBreakDisableSchedulable = boolPtr(true)
	if disabled(run()) != 1 {
		t.Fatal("shared capacity not debited")
	}
	b.MinAvailableConcurrencyFloor = v2IntPtr(10)
	if disabled(run()) != 2 {
		t.Fatal("unexpected debit")
	}
	// Isolate probe-window logic: only a burst exceeds 8s. The full window is clean.
	started := now.Add(-time.Minute)
	snap.StateFile.Accounts = map[string]AccountScoringState{"102": {AccountID: 102, CanaryStartedAt: &started}}
	row := snap.UsageMap[103]
	row.AccountID = 102
	row.BurstTTFTAvgMs = v2IntPtr(12000)
	row.BurstTTFTSlowCount = 2
	snap.UsageMap[102] = row
	if st := run().hystStates[102]; st.CircuitBreakReason != "canary_rebreak_severe_ttft" {
		t.Fatalf("probe: %+v", st)
	}
	a.TTFTCircuitBreakAvgMs = v2IntPtr(15000)
	if run().hystStates[102].CircuitBrokenByPlugin {
		t.Fatal("healthy probe retripped")
	}
	// A quarantine candidate shares group 2 with a running canary, but group 1 is free.
	old := now.Add(-2 * time.Hour)
	snap.Accounts[1].Priority = 600
	snap.StateFile.Accounts = map[string]AccountScoringState{"102": {AccountID: 102, HasEMA: true, EMAScore: 20, LastProjectedPriority: 600, DemotedSince: &old, LastSeenActiveAt: &started}, "105": {AccountID: 105, CanaryStartedAt: &started}}
	snap.UsageMap[102] = MultiWindowUsageRow{AccountID: 102, Long: WindowUsageStats{SuccessCount: 2}}
	snap.ErrorMap = map[int64]MultiWindowErrorRow{102: {Long: WindowErrorStats{ErrorCount: 12, ClientVisibleErrorCount: 12, Error5xxCount: 12}}}
	a.MaxCanariesPerGroup = v2IntPtr(2)
	b.MaxCanariesPerGroup = v2IntPtr(1)
	if run().hystStates[102].CanaryStartedAt != nil {
		t.Fatal("shared slot overbooked")
	}
	b.MaxCanariesPerGroup = v2IntPtr(2)
	if st := run().hystStates[102]; st.CanaryStartedAt == nil {
		t.Fatalf("free slots: %+v", st)
	}
	for i := 0; i < 6; i++ {
		id := int64(101 + i)
		snap.GroupMap[id] = []int64{1, 2}
		snap.Accounts[i].Priority = 999
		row := snap.UsageMap[103]
		row.AccountID = id
		ms := 500
		if i > 0 {
			ms = 2100 + i*80
		}
		for _, w := range []*WindowUsageStats{&row.Short, &row.Medium, &row.Long} {
			w.TTFTP50Ms = &ms
			w.TTFTP95Ms = &ms
			w.TTFTAvgMs = &ms
		}
		snap.UsageMap[id] = row
	}
	snap.ErrorMap = nil
	snap.StateFile.Accounts = nil
	// Both groups see the same measured pool (leader 89.90, runner-up 88.67).
	// The runner-up fails A's minimum and B's one-point gap independently.
	a.HeadMinScore = v2FloatPtr(89)
	a.HeadGapPoints = v2FloatPtr(6)
	b.HeadMinScore = v2FloatPtr(80)
	b.HeadGapPoints = v2FloatPtr(1)
	tier := func() string {
		for _, it := range run().items {
			if it.AccountID == 102 {
				return it.AssignedTier
			}
		}
		t.Fatal("missing 102")
		return ""
	}
	if tier() == TierPrimary {
		t.Fatal("fails minimum in A and gap in B")
	}
	b.HeadGapPoints = v2FloatPtr(6)
	if tier() != TierPrimary {
		t.Fatal("B eligible")
	}
	b.HeadGapPoints = v2FloatPtr(1)
	a.HeadMinScore = v2FloatPtr(80)
	if tier() != TierPrimary {
		t.Fatal("A eligible")
	}
}
