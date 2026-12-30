package alerting

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sub2api-plugin-host/internal/telemetry"
	"testing"
	"time"
)

func TestR8RouteMatrix(t *testing.T) {
	p := []string{"anthropic"}
	g := []string{"group:12"}
	scopes := []*RouteScope{nil, {Platforms: p}, {GroupKeys: g}, {Platforms: p, GroupKeys: g}, {Platforms: p, GroupKeys: g, IncludeGlobalEvents: true}}
	if len(AllRuntimeEventTypes) != 11 {
		t.Fatal(AllRuntimeEventTypes)
	}
	for _, typ := range AllRuntimeEventTypes {
		for _, tc := range []struct{ platform, key, group, want string }{{"Anthropic", "account:2", "group:12", "11111"}, {"openai", "account:3", "group:99", "10000"}, {"openai", "group:12", "group:12", "10100"}, {"anthropic", "account:3", "group:99", "11000"}, {"", "finops:pool", "", "10001"}} {
			for _, action := range []string{ActionFiring, ActionResolved} {
				ev := AlertEventItem{Action: action, Severity: SeverityHigh, EventType: typ, Platform: tc.platform, EntityKey: tc.key, GroupKeys: []string{tc.group}}
				if action == ActionResolved {
					ev.Severity = SeverityInfo
				}
				want := tc.want
				if typ == EventAutoApplyFailure {
					want = "10001"
				}
				for i, s := range scopes {
					if (len(filterEventsForChannel([]AlertEventItem{ev}, Channel{RouteScope: s, MinSeverity: SeverityHigh, Events: []string{typ}})) != 0) != (want[i] == '1') {
						t.Fatal(i, ev)
					}
				}
			}
		}
	}
	for _, s := range []*RouteScope{{Platforms: []string{"bad!"}}, {GroupKeys: []string{"group:0"}}, {Platforms: make([]string, 17)}, {GroupKeys: make([]string, 51)}} {
		if _, err := normalizeRouteScope(s); err == nil {
			t.Fatal(s)
		}
	}
}
func TestR8DomainsRecoveryAndRestart(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.UpdatePolicy(PolicyUpdateRequest{Enabled: valuePtr(true)}); err != nil {
		t.Fatal(err)
	}
	key := "finops:account:42"
	v := telemetry.FinOpsSignal{EntityKey: key, EventType: EventFinOpsNegativeMargin, Active: true, ConfirmTicks: 2, ResolveTicks: 2}
	b := FinOpsAlertSnapshot{Capability: "full", Signals: []telemetry.FinOpsSignal{v}}
	firing := func() bool { return e.IsEntityFiring(EventFinOpsNegativeMargin, key) }
	e.EvaluateFinOpsSnapshot(b)
	if firing() {
		t.Fatal("premature")
	}
	b.Skipped = true
	e.EvaluateFinOpsSnapshot(b)
	b.Skipped = false
	e.EvaluateFinOpsSnapshot(b)
	if !firing() {
		t.Fatal("not confirmed")
	}
	r := e.GetConfig().Runtime
	if r.UnroutedEvents24h != 1 || r.Failed24h != 0 || r.HourlySentCount != 0 || r.FinOpsFiringCount != 1 {
		t.Fatal(r)
	}
	for i := 0; i < 10; i++ {
		e.EvaluateRuntimeTick(HealthSnapshot{Trigger: "health_inspect", Mode: "dry_run", OpsEnabled: true, Accounts: []AccountSignal{{AccountID: 42, Status: "active", Platform: "anthropic", ConfirmedAuthDead: true, GroupIDs: []int64{12}}}})
	}
	for _, cap := range []string{"actual_only", "unavailable"} {
		for i := 0; i < 10; i++ {
			e.EvaluateFinOpsSnapshot(FinOpsAlertSnapshot{Capability: cap})
		}
	}
	if !firing() || !e.IsEntityFiring(EventAccountAuthDead, "account:42") {
		t.Fatal("cross-domain sweep")
	}
	e, err = NewEngine(store, nil, nil)
	if err != nil || !firing() {
		t.Fatal("restart", err)
	}
	b.Signals[0].Active = false
	for i, resolved := range []bool{true, false, true, true} {
		b.Signals[0].Resolved = resolved
		e.EvaluateFinOpsSnapshot(b)
		if firing() != (i != 3) {
			t.Fatal("deadband", i)
		}
	}
	for _, kind := range []string{EventFinOpsCostBurnSpike, EventFinOpsCacheCollapse} {
		b.Signals[0] = telemetry.FinOpsSignal{EntityKey: key, EventType: kind, Active: true, ConfirmTicks: 2}
		e.EvaluateFinOpsSnapshot(b)
		b.Signals[0].Active = false
		e.EvaluateFinOpsSnapshot(b)
		b.Signals[0].Active = true
		e.EvaluateFinOpsSnapshot(b)
		if e.IsEntityFiring(EventType(kind), key) {
			t.Fatal("non-consecutive")
		}
		e.EvaluateFinOpsSnapshot(b)
		if !e.IsEntityFiring(EventType(kind), key) {
			t.Fatal("missing firing")
		}
	}
}
func TestR8ScopeUpdateTestAndCooldown(t *testing.T) {
	c := new(capturedWebhook)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.add(body)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	st, _ := NewStore(t.TempDir())
	guard, _ := NewSSRFGuard(SSRFConfig{AllowInsecureHTTP: true, AllowPrivateHosts: []string{"127.0.0.1"}})
	disp := NewDispatcher(st, guard, nil)
	disp.Start()
	defer disp.Shutdown(2 * time.Second)
	e, _ := NewEngine(st, disp, nil)
	_, err := e.UpdatePolicy(PolicyUpdateRequest{Enabled: valuePtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	scope := &RouteScope{Platforms: []string{" Anthropic ", "anthropic"}, GroupKeys: []string{"group:12"}}
	ch, err := e.CreateChannel(ChannelUpsertRequest{Name: "VIP", Type: ChannelTypeWebhook, WebhookURL: srv.URL + "/hook", MinSeverity: SeverityHigh, RouteScope: scope})
	if err != nil || len(ch.RouteScope.Platforms) != 1 {
		t.Fatal(ch, err)
	}
	ch, err = e.UpdateChannel(ch.ID, ChannelUpsertRequest{Name: "VIP2"})
	if err != nil || ch.RouteScope == nil {
		t.Fatal(ch, err)
	}
	res, err := e.TestChannel(context.Background(), ch.ID, &ChannelUpsertRequest{RouteScope: &RouteScope{GroupKeys: []string{"group:99"}}})
	if err != nil || !strings.Contains(res.RouteScopeSummary, "group:99") {
		t.Fatal(res, err)
	}
	ch, err = e.UpdateChannel(ch.ID, ChannelUpsertRequest{RouteScope: &RouteScope{}})
	if err != nil || ch.RouteScope != nil {
		t.Fatal(ch, err)
	}
	if fi, err := os.Stat(st.ChannelsPath()); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal(fi, err)
	}
	b := FinOpsAlertSnapshot{Capability: "full", Signals: []telemetry.FinOpsSignal{{EventType: EventFinOpsNegativeMargin, EntityKey: "finops:account:42", Platform: "anthropic", Active: true, ConfirmTicks: 2, Details: map[string]any{"gross_margin": -3.0, "secret": "should-not-leak"}}}}
	e.EvaluateFinOpsSnapshot(b)
	e.EvaluateFinOpsSnapshot(b)
	if !disp.WaitIdle(2*time.Second) || c.count() != 2 {
		t.Fatal(c.count())
	}
	e, err = NewEngine(st, disp, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EvaluateFinOpsSnapshot(b)
	if !disp.WaitIdle(2*time.Second) || c.count() != 2 {
		t.Fatal("duplicate after restart")
	}
	b.Signals[0].Critical = true
	e.EvaluateFinOpsSnapshot(b)
	if !disp.WaitIdle(2*time.Second) || c.count() != 3 {
		t.Fatal("upgrade did not pierce cooldown", c.count())
	}
	webhook, _ := json.Marshal(c.last())
	if strings.Contains(string(webhook), "should-not-leak") || !strings.Contains(string(webhook), "gross_margin") {
		t.Fatal("unexpected webhook metrics")
	}
	history, err := e.ListHistory(HistoryFilter{EventType: "finops", Limit: 10})
	raw, _ := json.Marshal(history)
	if err != nil || len(history.Entries) != 2 || history.Entries[0].Entities[0].AccountID != 42 || !strings.Contains(string(raw), "gross_margin") || strings.Contains(string(raw), "should-not-leak") {
		t.Fatal(string(raw), err)
	}
}
func TestR8Adapters(t *testing.T) {
	for _, kind := range []string{ChannelTypeWebhook, ChannelTypeTelegram, ChannelTypeFeishu, ChannelTypeDingTalk} {
		for _, event := range []string{EventFinOpsNegativeMargin, EventFinOpsCostBurnSpike, EventFinOpsCacheCollapse} {
			ch := Channel{Type: kind, WebhookURL: "https://example.invalid/hook", ChatID: "1"}
			b := buildAlertBatch([]AlertEventItem{{EntityKey: "finops:account:42", EntityName: cleanEventText("<x>\n token=private-value"), EventType: event, Severity: SeverityHigh, Action: ActionFiring, GroupKeys: []string{"group:12"}, Summary: "成本 $12.00", Details: map[string]any{"burn_1h_cost": 12}}}, time.Now())
			if kind == ChannelTypeDingTalk {
				b.Title = "通道 [VIP](example)\n**通知** @all"
			}
			req, err := BuildChannelRequest(context.Background(), ch, b, time.Now())
			if err != nil {
				t.Fatal(kind, err)
			}
			data, _ := io.ReadAll(req.Body)
			req.Body.Close()
			body := string(data)
			if strings.Contains(body, "private-value") || strings.Contains(body, "<x>") || !strings.Contains(body, "12.00") {
				t.Fatal(kind, body)
			}
			if kind == ChannelTypeDingTalk {
				var card struct{ Markdown struct{ Text string } }
				if err := json.Unmarshal(data, &card); err != nil || !strings.HasPrefix(card.Markdown.Text, "### 通道 ［VIP］(example) ＊＊通知＊＊ ＠all\n\n") {
					t.Fatalf("unsafe title %q", card.Markdown.Text)
				}
			}
			if kind == ChannelTypeWebhook && (!strings.Contains(body, "group_keys") || !strings.Contains(body, "s2p.alert.v1")) {
				t.Fatal(body)
			}
		}
	}
}
func TestR8PolicyConflict(t *testing.T) {
	st, _ := NewStore(t.TempDir())
	e, _ := NewEngine(st, nil, nil)
	check := &stubPluginChecker{}
	check.enabled.Store(true)
	mux := http.NewServeMux()
	NewHandler(e, check).RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/plugins/account-quality/alerts/config", strings.NewReader(`{"expected_policy_version":1,"rules":{"finops_negative_margin":{"min_loss_usd":3}}}`)))
			if rec.Code == 409 && !strings.Contains(rec.Body.String(), "ALERT_POLICY_VERSION_CONFLICT") {
				t.Error(rec.Body)
			}
			codes <- rec.Code
		}()
	}
	if a, b := <-codes, <-codes; a+b != 609 || e.FinOpsPolicy().MinLossUSD != 3 {
		t.Fatal(a, b)
	}
	for _, patch := range []RulePatchInput{{CollapseHitPct: valuePtr(40.)}, {MinDropPP: valuePtr(41.)}, {MinEligibleReqs: valuePtr(1)}} {
		if _, err := e.UpdatePolicy(PolicyUpdateRequest{Rules: map[string]RulePatchInput{EventFinOpsCacheCollapse: patch}}); err == nil {
			t.Fatal(patch)
		}
	}
}

func TestR8InvalidStoredPolicyFailsClosed(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = st.SavePolicy(DefaultPolicy()); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(st.PolicyPath(), []byte(`{"rules":{"finops_negative_margin":{"min_requests":null}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = st.LoadPolicy(); err == nil {
		t.Fatal("invalid policy accepted")
	}
}
