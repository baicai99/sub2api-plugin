package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func mhEngine(t *testing.T) *Engine {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(st, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.UpdatePolicy(PolicyUpdateRequest{Enabled: valuePtr(true)}); err != nil {
		t.Fatal(err)
	}
	return e
}

func mhTick(errors int64) telemetry.ModelHealthEvaluation {
	return telemetry.ModelHealthEvaluation{OpsAvailable: true, ProbesAvailable: true,
		Cells: []telemetry.ModelHealthSignal{{AccountID: 122, AccountName: "main", Platform: "anthropic", GroupKeys: []string{"group:12"}, Model: "astra", TotalRequests: 25, SuccessCount: 25 - errors, VisibleErrorCount: errors}},
	}
}

func mhPlan() telemetry.ModelProbeSignal {
	return telemetry.ModelProbeSignal{AccountID: 122, PlanID: 42, Platform: "anthropic", GroupKeys: []string{"group:12"}, Model: "ft:gpt-4:org", Enabled: true, ConsecutiveFailures: 10, Fail24h: 10, DiagnosisCode: "persistent_100pct_failure"}
}

func TestDomainModelHealthIsolationFromRuntimeAndFinOps(t *testing.T) {
	e := mhEngine(t)
	runtime := HealthSnapshot{Accounts: []AccountSignal{{AccountID: 77, ConfirmedAuthDead: true}}}
	fin := FinOpsAlertSnapshot{Capability: "full", Signals: []telemetry.FinOpsSignal{{EventType: EventFinOpsNegativeMargin, EntityKey: "finops:account:122", Active: true}}}
	e.EvaluateRuntimeTick(runtime)
	e.EvaluateFinOpsSnapshot(fin)
	tick := mhTick(15)
	tick.Plans = []telemetry.ModelProbeSignal{mhPlan()}
	for i := range 1000 {
		v := mhTick(0).Cells[0]
		v.Model = fmt.Sprintf("healthy-%d", i)
		tick.Cells = append(tick.Cells, v)
	}
	e.EvaluateModelHealth(tick)
	e.EvaluateRuntimeTick(runtime)
	e.EvaluateFinOpsSnapshot(fin)
	if !e.IsEntityFiring(EventAccountAuthDead, "account:77") || !e.IsEntityFiring(EventFinOpsNegativeMargin, "finops:account:122") || e.GetConfig().Runtime.ModelHealthFiringCount != 2 || len(e.state.Entities) != 4 {
		t.Fatal("state contamination", e.GetConfig().Runtime, len(e.state.Entities))
	}
	tick = telemetry.ModelHealthEvaluation{}
	for range 3 {
		e.EvaluateModelHealth(tick)
	}
	if e.GetConfig().Runtime.ModelHealthFiringCount != 2 {
		t.Fatal("missing sources caused recovery")
	}
	tick.OpsAvailable = true
	tick.ProbesAvailable = true
	tick.PolicyVersion = e.ModelHealthPolicy().Version - 1
	e.EvaluateModelHealth(tick)
	if e.GetConfig().Runtime.ModelHealthFiringCount != 2 {
		t.Fatal("stale policy applied")
	}
	tick.PolicyVersion++
	e.EvaluateModelHealth(tick)
	if e.GetConfig().Runtime.ModelHealthFiringCount != 1 || e.IsEntityFiring(EventProbeZombieStorm, "probe_zombie:account:122:plan:42") {
		t.Fatal("deleted plan must resolve in one tick")
	}
	e.EvaluateModelHealth(tick)
	if e.GetConfig().Runtime.ModelHealthFiringCount != 0 {
		t.Fatal("expired model must resolve after two ticks")
	}
}

func TestModelHealthRouteScopeAndHistoryIdentity(t *testing.T) {
	now := time.Now().UTC()
	cap := new(capturedWebhook)
	e, d, _, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		cap.add(data)
		w.WriteHeader(200)
	}, &now)
	scope := &RouteScope{Platforms: []string{"anthropic"}, GroupKeys: []string{"group:12"}}
	if _, err := e.UpdateChannel(e.channels[0].ID, ChannelUpsertRequest{RouteScope: scope}); err != nil {
		t.Fatal(err)
	}
	tick := mhTick(15)
	tick.Cells[0].Model = "ft:gpt-4:org"
	tick.Cells[0].AccountName = "acct token=private-value"
	tick.Plans = []telemetry.ModelProbeSignal{mhPlan()}
	other := tick.Cells[0]
	other.AccountID = 200
	other.Platform = "other"
	tick.Cells = append(tick.Cells, other)
	other.AccountID = 201
	other.Platform = "anthropic"
	other.GroupKeys = []string{"group:99"}
	tick.Cells = append(tick.Cells, other)
	e.EvaluateModelHealth(tick)
	if !d.WaitIdle(3*time.Second) || cap.count() != 1 {
		t.Fatal(cap.count())
	}
	h, err := e.ListHistory(HistoryFilter{EventType: "model_health", Limit: 20})
	if err != nil || len(h.Entries) != 1 || len(h.Entries[0].Entities) != 2 {
		t.Fatal(h, err)
	}
	for _, ent := range h.Entries[0].Entities {
		if ent.AccountID != 122 || ent.Model != "ft:gpt-4:org" || ent.EventType == EventProbeZombieStorm && (ent.PlanID != 42 || ent.Metrics["consecutive_failures"] != float64(10)) {
			t.Fatal(ent)
		}
	}
	raw, _ := json.Marshal(cap.last())
	if strings.Contains(string(raw), "private-value") || strings.Contains(string(raw), "group:99") || strings.Contains(string(raw), "account:200") {
		t.Fatal(string(raw))
	}
	rec := httptest.NewRecorder()
	NewHandler(e, nil).handleGetHistory(rec, httptest.NewRequest("GET", "/?event_type=model_health", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ft:gpt-4:org") {
		t.Fatal(rec.Code, rec.Body)
	}
	id, _, name, _ := parseHistoryIdentity("model_health:account:4:ft:gpt-4:org")
	if id != 4 || name != "ft:gpt-4:org" {
		t.Fatal(id, name)
	}
	for _, key := range []string{"probe_zombie:account:-1:plan:42", "probe_zombie:account:1:plan:0", "probe_zombie:account:2:plan:20:21"} {
		if id, _, _, p := parseHistoryIdentity(key); id != 0 || p != 0 {
			t.Fatal(key)
		}
	}
	if id, _ := historyIdentity("probe_zombie:account:122:plan:42"); id != 122 {
		t.Fatal(id)
	}
	if name := SanitizeModelName("https://example.invalid/private"); strings.Contains(name, "private") {
		t.Fatal(name)
	}
	a, b := SanitizeModelKeySegment("a:b"), SanitizeModelKeySegment("a_b")
	if a == b || strings.Contains(a, ":") || len(SanitizeModelKeySegment(strings.Repeat("x", 150))) > 64 {
		t.Fatal(a, b)
	}
}

func TestModelHealthConfirmHysteresisAndP0Escalation(t *testing.T) {
	now := time.Now().UTC()
	cap := new(capturedWebhook)
	e, d, st, _ := setupTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		cap.add(data)
		w.WriteHeader(200)
	}, &now)
	run := func(n int64, count int) {
		t.Helper()
		e.EvaluateModelHealth(mhTick(n))
		if !d.WaitIdle(3*time.Second) || cap.count() != count {
			t.Fatalf("errors %d, got %d want %d", n, cap.count(), count)
		}
	}
	run(8, 0)
	run(8, 1)
	var err error
	e, err = NewEngine(st, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	run(8, 1)
	run(15, 2)
	if !strings.Contains(fmt.Sprint(cap.last()), "critical") {
		t.Fatal(cap.last())
	}
	run(0, 2)
	run(4, 2) // 16% dead band resets consecutive clean observations
	run(0, 2)
	run(0, 3)
	if !strings.Contains(fmt.Sprint(cap.last()), "resolved") {
		t.Fatal(cap.last())
	}
}

func TestWatchdogWholeAccountCollapseAndAuthDeadSuppression(t *testing.T) {
	e := mhEngine(t)
	tick := mhTick(15)
	for i := range 4 {
		cell := tick.Cells[0]
		cell.Model = fmt.Sprintf("other-%d", i)
		tick.Cells = append(tick.Cells, cell)
	}
	e.EvaluateModelHealth(tick)
	if !e.IsEntityFiring(EventAccountModelDegraded, "model_health:account:122") || len(e.state.Entities) != 1 {
		t.Fatal(e.state)
	}
	tick.Cells = tick.Cells[:3]
	e.EvaluateModelHealth(tick)
	if !e.IsEntityFiring(EventAccountModelDegraded, "model_health:account:122") {
		t.Fatal("premature unfold")
	}
	tick.Cells = tick.Cells[:2]
	e.EvaluateModelHealth(tick)
	if e.IsEntityFiring(EventAccountModelDegraded, "model_health:account:122") || e.GetConfig().Runtime.ModelHealthFiringCount != 2 {
		t.Fatal(e.state)
	}
	e.EvaluateRuntimeTick(HealthSnapshot{Accounts: []AccountSignal{{AccountID: 122, ConfirmedAuthDead: true}}})
	tick.Plans = []telemetry.ModelProbeSignal{mhPlan()}
	done := make(chan struct{})
	go func() { e.EvaluateModelHealth(tick); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("lock reentry")
	}
	if e.GetConfig().Runtime.ModelHealthFiringCount != 0 {
		t.Fatal(e.state)
	}
	tick.Plans[0].DiagnosisCode = "model_not_supported_zero_traffic"
	e.EvaluateModelHealth(tick)
	if !e.IsEntityFiring(EventProbeZombieStorm, "probe_zombie:account:122:plan:42") {
		t.Fatal(e.state)
	}
	tick.Plans[0].Enabled = false
	e.EvaluateModelHealth(tick)
	if e.GetConfig().Runtime.ModelHealthFiringCount != 0 {
		t.Fatal("disabled probe")
	}
}

func TestModelHealthLatencyAndSilentRecoveryThresholds(t *testing.T) {
	rule := DefaultPolicy().Rules.AccountModelDegraded
	for _, tc := range []struct {
		peers    []int
		p50, p95 int
		active   bool
	}{
		{[]int{10000, 15000}, 15000, 25000, true}, {[]int{10000, 15000}, 15000, 24999, false},
		{[]int{7000, 9000, 19000}, 19000, 20000, true}, {[]int{19000}, 19000, 20000, false},
		{[]int{45000}, 45000, 45000, true}, {[]int{8000}, 8000, 20000, true},
	} {
		v := mhTick(0).Cells[0]
		v.TTFTP50Ms = &tc.p50
		v.TTFTP95Ms = &tc.p95
		v.TTFTSampleCount = 25
		if c := modelCandidate(v, tc.peers, rule, false, 5); c.active != tc.active {
			t.Fatal(tc, c)
		}
	}
	v := mhTick(5).Cells[0]
	v.Flags = []string{"tearing_error"}
	if !modelCandidate(v, nil, rule, true, 5).active {
		t.Fatal("20% tearing")
	}
	v = telemetry.ModelHealthSignal{TotalRequests: 40, SuccessCount: 30, RecoveredErrorCount: 10}
	rule.ErrorRatePct = valuePtr(50.)
	if !modelCandidate(v, nil, rule, true, 5).active || modelCandidate(v, nil, rule, false, 5).active {
		t.Fatal("silent failover threshold")
	}
}

func TestLoadLegacyV181PolicyAndStateJSON(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ensureDir(); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		st.PolicyPath():   `{"enabled":true,"policy_version":42,"rules":{"finops_negative_margin":{"min_loss_usd":4}}}`,
		st.StatePath():    `{"entities":{"account_auth_dead:account:2":{"event_type":"account_auth_dead","entity_key":"account:2","state":"firing"}}}`,
		st.ChannelsPath(): `{"channels":[{"id":"old","events":["account_auth_dead","account_balance_exhausted","ttft_circuit_break","group_capacity_risk","burst_hard_error","auto_apply_failure","finops_negative_margin","finops_cost_burn_spike","finops_cache_collapse"]}]}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := NewEngine(st, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := e.GetConfig()
	if cfg.Policy.PolicyVersion != 42 || e.ModelHealthPolicy().MinLossUSD != 4 || !e.IsEntityFiring(EventAccountAuthDead, "account:2") || len(e.channels[0].Events) != 9 || *cfg.Policy.Rules.AccountModelDegraded.TTFTP95Ms != 20000 || *cfg.Policy.Rules.ProbeZombieStorm.MinConsecutiveFailures != 10 {
		t.Fatal(cfg)
	}
}

func TestModelHealthPolicyPatchAndConflict(t *testing.T) {
	e := mhEngine(t)
	changed := 0
	e.SetOnPolicyChanged(func() { changed++; _ = e.ModelHealthPolicy() })
	h := NewHandler(e, nil)
	put := func(version, body string, want int) {
		t.Helper()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(body))
		r.Header.Set("If-Match", version)
		w := httptest.NewRecorder()
		h.handlePutConfig(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body)
		}
	}
	put(`"2"`, `{"rules":{"account_model_degraded":{"min_requests":5,"ttft_p95_ms":3000}}}`, 200)
	put("2", `{"rules":{"probe_zombie_storm":{"min_consecutive_failures":4}}}`, 409)
	put("3", `{"rules":{"account_model_degraded":{"ttft_p95_ms":120000}}}`, 200)
	put("4", `{"rules":{"account_model_degraded":null}}`, 400)
	put("4", `{"rules":{"probe_zombie_storm":{"min_consecutive_failures":null}}}`, 400)
	if changed != 2 {
		t.Fatal(changed)
	}
	for _, bad := range []RulePatchInput{{TTFTP95Ms: valuePtr(2999)}, {TTFTP95Ms: valuePtr(120001)}, {MinRequests: valuePtr(4)}, {ErrorRatePct: valuePtr(math.NaN())}, {TTFTPoolP50Ratio: valuePtr(math.Inf(1))}, {MinConsecutiveFailures: valuePtr(10)}, {MinLossUSD: valuePtr(2.)}} {
		if _, err := e.UpdatePolicy(PolicyUpdateRequest{Rules: map[string]RulePatchInput{EventAccountModelDegraded: bad}}); err == nil {
			t.Fatal(bad)
		}
	}
	if e.ModelHealthPolicy().Version != 4 || changed != 2 {
		t.Fatal("invalid patch touched policy")
	}
}

func TestModelHealthAdapters(t *testing.T) {
	for _, kind := range []string{ChannelTypeFeishu, ChannelTypeDingTalk, ChannelTypeTelegram, ChannelTypeWebhook} {
		for _, event := range []string{EventAccountModelDegraded, EventProbeZombieStorm} {
			b := buildAlertBatch([]AlertEventItem{{EventType: event, Severity: SeverityHigh, Action: ActionFiring, EntityName: "acc", Summary: "测试模型 ft:gpt-4:org"}}, time.Now())
			req, err := BuildChannelRequest(context.Background(), Channel{Type: kind, ChatID: "1", WebhookURL: "https://example.invalid/hook"}, b, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil || !strings.Contains(string(raw), "ft:gpt-4:org") {
				t.Fatal(kind, err)
			}
		}
	}
}
