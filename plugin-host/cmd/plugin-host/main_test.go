package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/alerting"
	"sub2api-plugin-host/internal/auth"
	"sub2api-plugin-host/internal/modelhealth"
	"sub2api-plugin-host/internal/plugin"
	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

func TestWaitForScheduler_ExitsBeforePoolCloseAndHandlesTimeout(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Nil channel returns immediately.
	if !waitForScheduler(nil, 50*time.Millisecond, logger) {
		t.Fatal("expected nil done channel to return true")
	}

	// 2. Real scoring.Scheduler exits cleanly after ctx cancellation.
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(t.TempDir(), "aq.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sched := scoring.NewScheduler(nil, cfgStore, logger)
	sched.Start(ctx)

	cancel()
	if !waitForScheduler(sched.Done(), time.Second, logger) {
		t.Fatal("expected scheduler to exit before shutdown timeout")
	}

	// 3. Unclosed channel times out cleanly without hanging shutdown.
	never := make(chan struct{})
	if waitForScheduler(never, 20*time.Millisecond, logger) {
		t.Fatal("expected waitForScheduler to return false on timeout")
	}
}

type stubSchedulerRunner struct {
	autoReady    atomic.Bool
	failTicks    atomic.Bool
	scheduledCnt atomic.Int64
	inspectCnt   atomic.Int64
}

func (s *stubSchedulerRunner) AutoApplyReady() bool {
	return s.autoReady.Load()
}

func (s *stubSchedulerRunner) RunScheduledTick(ctx context.Context) error {
	s.scheduledCnt.Add(1)
	if s.failTicks.Load() {
		return errors.New("simulated upstream failure")
	}
	return nil
}

func (s *stubSchedulerRunner) RunHealthInspectTick(ctx context.Context) error {
	s.inspectCnt.Add(1)
	return nil
}

func writeTestAccountQualitySource(t *testing.T, sourceDir string) {
	t.Helper()
	pluginDir := filepath.Join(sourceDir, telemetry.PluginIDAccountQuality)
	assetsDir := filepath.Join(pluginDir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "schema_version": 1,
  "id": "account-quality",
  "name": "Account Quality",
  "version": "1.6.0",
  "frontend": {
    "entry_js": "assets/loader.js",
    "entry_css": "assets/loader.css",
    "mount_routes": ["/admin/accounts", "/admin/settings"]
  }
}`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "loader.js"), []byte("console.log('ok');"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "loader.css"), []byte("body{}"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycle_DisableDrainsAlertsConvergesFailureAndStopsAutoTicks(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	sourceDir := filepath.Join(tmpDir, "source")
	writeTestAccountQualitySource(t, sourceDir)

	mgr, err := plugin.NewManager(dataDir, sourceDir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := mgr.BootstrapFromSource([]string{telemetry.PluginIDAccountQuality}); err != nil {
		t.Fatalf("BootstrapFromSource: %v", err)
	}

	cfgStore, err := telemetry.NewConfigStore(mgr.ConfigPath(telemetry.PluginIDAccountQuality))
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}
	_, err = cfgStore.Update(func(cfg *telemetry.AccountQualityConfig) {
		cfg.Scoring.Enabled = true
		cfg.Scoring.Scheduling.Mode = "auto"
		cfg.Scoring.Scheduling.IntervalSeconds = 15
	})
	if err != nil {
		t.Fatalf("cfgStore.Update: %v", err)
	}

	alertStore, err := alerting.NewStore(mgr.DataDir())
	if err != nil {
		t.Fatalf("alerting.NewStore: %v", err)
	}
	ssrfGuard, err := alerting.NewSSRFGuard(alerting.SSRFConfig{
		AllowInsecureHTTP: true,
		AllowPrivateHosts: []string{"127.0.0.1", "localhost"},
		Logger:            logger,
	})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}

	// Slow webhook so queued alerts are still pending when Disable() runs.
	blockCh := make(chan struct{})
	var webhookHits atomic.Int64
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		select {
		case <-blockCh:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		close(blockCh)
		webhookSrv.Close()
	}()

	if err := alertStore.SaveChannels([]alerting.Channel{{
		ID:          "ch-test-1",
		Name:        "test-webhook",
		Type:        alerting.ChannelTypeWebhook,
		Enabled:     true,
		WebhookURL:  webhookSrv.URL,
		AuthMode:    alerting.AuthModeNone,
		Events:      []string{alerting.EventAutoApplyFailure},
		MinSeverity: alerting.SeverityInfo,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("SaveChannels: %v", err)
	}
	policy, err := alertStore.LoadPolicy()
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	policy.Enabled = true
	policy.Rules.AutoApplyFailure.Enabled = true
	if err := alertStore.SavePolicy(policy); err != nil {
		t.Fatalf("SavePolicy: %v", err)
	}

	dispatcher := alerting.NewDispatcher(alertStore, ssrfGuard, logger)
	engine, err := alerting.NewEngine(alertStore, dispatcher, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	// Lock-free enabled predicate inside Engine.mu (P1-4).
	engine.SetPluginEnabled(func() bool {
		return mgr.IsEnabledLockFree(telemetry.PluginIDAccountQuality)
	})

	runner := &stubSchedulerRunner{}
	runner.autoReady.Store(true)
	sched := scoring.NewScheduler(runner, cfgStore, logger)
	// Fast test tick interval (25ms) so we genuinely execute >= 4 real scheduler cycles (QA P2-1).
	sched.SetTickIntervalForTest(25 * time.Millisecond)
	pluginEnabledFn := func() bool { return mgr.IsEnabled(telemetry.PluginIDAccountQuality) }
	sched.SetPluginEnabled(pluginEnabledFn)
	sched.SetHealthInspectEnabled(func() bool { return pluginEnabledFn() && engine.IsEnabled() })

	var invalidated atomic.Bool
	bindPluginLifecycleHooks(mgr, nil, nil, sched, engine, dispatcher, logger, nil, func() { invalidated.Store(true) })

	// Trigger auto_apply_failure while plugin is enabled (without starting dispatcher worker so queue holds pending jobs).
	bridge := newAlertTickBridge(engine, mgr)
	bridge.ObserveTick(scoring.TickSnapshot{
		ObservedAt:          time.Now().UTC(),
		Trigger:             "auto",
		Mode:                "auto",
		AutoApplyError:      "upstream_auth_failed_401",
		AutoApplyHTTPStatus: http.StatusUnauthorized,
		AutoApplyEligible:   2,
		AutoApplyFailed:     2,
	})

	if !engine.IsEntityFiring(alerting.EventAutoApplyFailure, "scheduler:auto_apply") {
		t.Fatal("expected auto_apply_failure to be firing before Disable")
	}

	// Disable plugin -> must drain pending alerts, cancel inflight attempts & refund quota, and silently converge auto_apply_failure to OK.
	if _, err := mgr.Disable(telemetry.PluginIDAccountQuality); err != nil {
		t.Fatalf("Disable: %v", err)
	}

	if !invalidated.Swap(false) {
		t.Fatal("disable left matrix snapshots active")
	}
	if engine.IsEntityFiring(alerting.EventAutoApplyFailure, "scheduler:auto_apply") {
		t.Fatal("expected auto_apply_failure to be silently converged after Disable")
	}
	if diag := engine.Diagnostics(time.Now().UTC()); diag.FiringCount != 0 {
		t.Fatalf("expected FiringCount=0 after Disable, got %d", diag.FiringCount)
	}

	// Even a direct late EvaluateSnapshot call bypassing bridge must be blocked inside Engine.mu (P1-4).
	engine.EvaluateSnapshot(alerting.HealthSnapshot{
		ObservedAt:          time.Now().UTC(),
		Trigger:             "auto",
		Mode:                "auto",
		AutoApplyError:      "upstream_auth_failed_401",
		AutoApplyHTTPStatus: http.StatusUnauthorized,
		AutoApplyEligible:   1,
		AutoApplyFailed:     1,
	})
	if engine.IsEntityFiring(alerting.EventAutoApplyFailure, "scheduler:auto_apply") {
		t.Fatal("expected EvaluateSnapshot to be blocked inside Engine.mu while plugin disabled")
	}

	// Start dispatcher now: drained pending queue must produce 0 webhook hits.
	dispatcher.Start()
	defer dispatcher.Shutdown(2 * time.Second)
	if !dispatcher.WaitIdle(time.Second) {
		t.Fatal("dispatcher did not become idle")
	}
	if got := webhookHits.Load(); got != 0 {
		t.Fatalf("expected 0 webhook deliveries after PurgePending on Disable, got %d", got)
	}

	// Start scheduler while plugin is disabled: run >= 5 real 25ms cycles (150ms) and verify 0 scheduled & 0 inspect ticks.
	schedCtx, cancelSched := context.WithCancel(context.Background())
	sched.Start(schedCtx)
	time.Sleep(150 * time.Millisecond)
	if runner.scheduledCnt.Load() != 0 || runner.inspectCnt.Load() != 0 {
		cancelSched()
		waitForScheduler(sched.Done(), time.Second, logger)
		t.Fatalf("expected 0 ticks across >=5 real cycles while plugin disabled, got scheduled=%d inspect=%d",
			runner.scheduledCnt.Load(), runner.inspectCnt.Load())
	}

	// Re-enable plugin on the SAME running scheduler and simulate failing ticks -> verify ticks genuinely fire and increment ConsecutiveFailures!
	runner.failTicks.Store(true)
	if _, err := mgr.Enable(telemetry.PluginIDAccountQuality); err != nil {
		cancelSched()
		waitForScheduler(sched.Done(), time.Second, logger)
		t.Fatalf("Enable: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runner.scheduledCnt.Load() >= 2 && sched.Diagnostics().ConsecutiveFailures >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if runner.scheduledCnt.Load() < 2 {
		cancelSched()
		waitForScheduler(sched.Done(), time.Second, logger)
		t.Fatalf("expected scheduler ticks to genuinely execute after Enable, got scheduled=%d", runner.scheduledCnt.Load())
	}
	if cf := sched.Diagnostics().ConsecutiveFailures; cf < 2 {
		cancelSched()
		waitForScheduler(sched.Done(), time.Second, logger)
		t.Fatalf("expected ConsecutiveFailures >= 2 before purge, got %d", cf)
	}

	cancelSched()
	if !waitForScheduler(sched.Done(), time.Second, logger) {
		t.Fatal("scheduler did not stop in time")
	}

	// Uninstall(purge=true) must reset scheduler diagnostics & dispatcher dropped counter so re-install is NOT permanently degraded (P1-4).
	if err := mgr.Uninstall(telemetry.PluginIDAccountQuality, true); err != nil {
		t.Fatalf("Uninstall(purge=true): %v", err)
	}
	if !invalidated.Load() {
		t.Fatal("purge left model matrix cached")
	}
	if st := sched.Diagnostics(); st.ConsecutiveFailures != 0 || st.LastErrorCode != "" || st.LastTickAt != nil {
		t.Fatalf("expected scheduler diagnostics reset after purge, got %+v", st)
	}
	if got := dispatcher.QueueDroppedTotal(); got != 0 {
		t.Fatalf("expected QueueDroppedTotal=0 after purge, got %d", got)
	}

	// Diagnostics handler remains reachable when plugin is uninstalled/disabled and accurately reports plugin_enabled=false & clean health.
	pluginHandler := plugin.NewHandler(mgr, nil)
	pluginHandler.SetDiagnosticsProviders(buildDiagnosticsProviders(sched, nil, nil, engine))
	mux := http.NewServeMux()
	pluginHandler.RegisterPublicRoutes(mux)
	pluginHandler.RegisterAdminRoutes(mux, func(next http.Handler) http.Handler { return next })

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/diagnostics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/plugins/diagnostics when disabled, got %d: %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Status    string `json:"status"`
			Scheduler struct {
				PluginEnabled       bool `json:"plugin_enabled"`
				ConsecutiveFailures int  `json:"consecutive_failures"`
			} `json:"scheduler"`
			Alerting struct {
				FiringCount       int   `json:"firing_count"`
				QueueDroppedTotal int64 `json:"queue_dropped_total"`
			} `json:"alerting"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal diagnostics: %v", err)
	}
	if env.Data.Status != plugin.HealthStatusOK {
		t.Fatalf("expected clean status=ok after purge, got %q", env.Data.Status)
	}
	if env.Data.Scheduler.PluginEnabled || env.Data.Scheduler.ConsecutiveFailures != 0 {
		t.Fatalf("expected scheduler disabled & clean after purge, got %+v", env.Data.Scheduler)
	}
	if env.Data.Alerting.FiringCount != 0 || env.Data.Alerting.QueueDroppedTotal != 0 {
		t.Fatalf("expected alerting clean after purge, got %+v", env.Data.Alerting)
	}
}

func TestR2BlackoutBridgeNilEngine(t *testing.T) {
	bridge := alertBlackoutBridge{enabled: func(string) bool { return true }}
	bridge.ObserveBlackoutOverride(scoring.BlackoutOverrideEvent{})
}

// Real verifier and plugin manager, with only the upstream role endpoint stubbed.
// A disabled plugin must not leak its installation state to unauthenticated users.
func TestModelsEndpointsAuth401_403_404Disabled(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer member":
			io.WriteString(w, `{"data":{"role":"user"}}`)
		case "Bearer admin":
			io.WriteString(w, `{"data":{"role":"admin"}}`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer upstream.Close()
	mgr, err := plugin.NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	verifier := auth.NewVerifier(upstream.URL, "", 0)
	modelhealth.NewHandler(nil, mgr).RegisterRoutes(mux, verifier.RequireAdmin)
	for _, route := range []string{"matrix", "probes", "export"} {
		for _, test := range []struct {
			role   string
			status int
			reason string
		}{
			{"", 401, "UNAUTHORIZED"}, {"member", 403, "FORBIDDEN"}, {"admin", 404, "PLUGIN_DISABLED"}, {"unavailable", 502, "AUTH_UPSTREAM_ERROR"},
		} {
			t.Run(route+"/"+test.reason, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/models/"+route, nil)
				if test.role != "" {
					req.Header.Set("Authorization", "Bearer "+test.role)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				var body struct {
					Reason string `json:"reason"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != test.status || body.Reason != test.reason {
					t.Fatalf("got %d %s", rec.Code, rec.Body.String())
				}
				if route == "export" {
					for k, v := range map[string]string{"Cache-Control": "no-store", "Pragma": "no-cache", "X-Content-Type-Options": "nosniff"} {
						if rec.Header().Get(k) != v {
							t.Errorf("missing %s on export error", k)
						}
					}
				}
			})
		}
	}
}

func TestModelHealthBridgeRejectsStalePolicyAndDisabledPlugin(t *testing.T) {
	store, err := alerting.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine, err := alerting.NewEngine(store, nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	var enabled atomic.Bool
	engine.SetPluginEnabled(enabled.Load)
	bridge := modelHealthAlertBridge{engine}
	version := bridge.FinOpsPolicy().Version
	var notified atomic.Int64
	engine.SetOnPolicyChanged(func() { notified.Store(bridge.FinOpsPolicy().Version) })
	on := true
	if _, err = engine.UpdatePolicy(alerting.PolicyUpdateRequest{Enabled: &on, ExpectedPolicyVersion: &version}); err != nil {
		t.Fatal(err)
	}
	if notified.Load() != version+1 {
		t.Fatal("change hook missed committed version")
	}
	snap := telemetry.ModelHealthEvaluation{Now: time.Now(), PolicyVersion: version, ProbesAvailable: true, Plans: []telemetry.ModelProbeSignal{{AccountID: 1, PlanID: 2, Model: "legacy", Enabled: true, ConsecutiveFailures: 10, Fail24h: 10}}}
	assertFiring := func(want bool) {
		t.Helper()
		bridge.EvaluateModelHealth(snap)
		if got := engine.IsEntityFiring(alerting.EventProbeZombieStorm, "probe_zombie:account:1:plan:2"); got != want {
			t.Fatalf("enabled=%v version=%d firing=%v", enabled.Load(), snap.PolicyVersion, got)
		}
	}
	enabled.Store(true)
	assertFiring(false)
	enabled.Store(false)
	snap.PolicyVersion = notified.Load()
	assertFiring(false)
	enabled.Store(true)
	assertFiring(true)
}

func TestWaitForSchedulerExhaustedBudget(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	done := make(chan struct{})
	close(done)
	for _, timeout := range []time.Duration{0, -time.Second, time.Nanosecond} {
		logs.Reset()
		for range 100 {
			if !waitForScheduler(done, timeout, logger) || logs.Len() != 0 {
				t.Fatal("closed worker must win", logs.String())
			}
		}
		pending := make(chan struct{})
		result := make(chan bool, 1)
		go func() { result <- waitForScheduler(pending, timeout, logger) }()
		select {
		case ok := <-result:
			if ok || !bytes.Contains(logs.Bytes(), []byte("WARN")) {
				t.Fatal(ok, logs.String())
			}
		case <-time.After(time.Second):
			close(pending)
			t.Fatal("shutdown blocked")
		}
	}
}

func TestR10AuthFailClosedMatrix(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer expired":
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer member":
			io.WriteString(w, `{"data":{"role":"user"}}`)
		case "Bearer admin":
			io.WriteString(w, `{"data":{"role":"admin"}}`)
		case "Bearer locked":
			w.WriteHeader(http.StatusLocked)
		default:
			if r.Header.Get("X-Api-Key") == "invalid" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer upstream.Close()
	mgr, err := plugin.NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	verifier := auth.NewVerifier(upstream.URL, "", 0)
	scoring.NewHandler(nil, mgr).RegisterRoutes(mux, verifier.RequireAdmin)
	for _, route := range []string{"accounts/485/causal-timeline", "scheduling/audit"} {
		for _, tc := range []struct {
			name, header, value string
			status              int
			reason              string
		}{
			{"missing", "", "", 401, "UNAUTHORIZED"},
			{"expired", "Authorization", "Bearer expired", 401, "UNAUTHORIZED"},
			{"invalid-key", "X-Api-Key", "invalid", 403, "FORBIDDEN"},
			{"member", "Authorization", "Bearer member", 403, "FORBIDDEN"},
			{"locked", "Authorization", "Bearer locked", 502, "AUTH_UPSTREAM_ERROR"},
			{"unavailable", "Authorization", "Bearer unavailable", 502, "AUTH_UPSTREAM_ERROR"},
			{"disabled", "Authorization", "Bearer admin", 404, "PLUGIN_DISABLED"},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/"+route, nil)
				if tc.header != "" {
					req.Header.Set(tc.header, tc.value)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				var body struct{ Reason string }
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != tc.status || body.Reason != tc.reason {
					t.Fatalf("got %d %s", rec.Code, rec.Body.String())
				}
				if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
					t.Errorf("missing response protections: %v", rec.Header())
				}
			})
		}
	}
}

// Historical events must remain readable while a fresh pool snapshot is unavailable.
type r10OfflinePool struct{ scoring.FeatureRepository }

func (r10OfflinePool) QueryAllActiveAccounts(context.Context) ([]telemetry.AccountRuntimeRow, error) {
	return nil, errors.New("offline pool")
}

func r10Stores(t *testing.T) (*plugin.Manager, *telemetry.ConfigStore, *scoring.Store) {
	t.Helper()
	source := t.TempDir()
	writeTestAccountQualitySource(t, source)
	mgr, err := plugin.NewManager(t.TempDir(), source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = mgr.BootstrapFromSource([]string{telemetry.PluginIDAccountQuality}); err != nil {
		t.Fatal(err)
	}
	cfg, err := telemetry.NewConfigStore(mgr.ConfigPath(telemetry.PluginIDAccountQuality))
	if err != nil {
		t.Fatal(err)
	}
	store, err := scoring.NewStore(mgr.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	return mgr, cfg, store
}

func TestR10CausalRoutes(t *testing.T) {
	mgr, cfg, store := r10Stores(t)
	now := time.Now().UTC()
	change := func(id int64, tag string) scoring.PriorityApplyChange {
		return scoring.PriorityApplyChange{AccountID: id, AccountName: "sample", Status: "applied", OldPriority: 1, NewPriority: 10,
			Causal: &scoring.CausalSnapshot{SchemaVersion: 2, GuardTags: []string{tag}, Reasons: []string{"test"}}}
	}
	for i, changes := range [][]scoring.PriorityApplyChange{
		{change(485, "model_tearing_blocked_t1")},
		{change(485, "model_tearing_capped_t3")},
		{change(485, "cache_cold_start_damped"), change(143, "model_tearing_blocked_t1")},
	} {
		record := scoring.PriorityAuditRecord{RunID: changes[0].Causal.GuardTags[0], Trigger: "auto", SchemaVersion: 2, ExecutedAt: now.Add(time.Duration(i-3) * time.Minute).Format(time.RFC3339Nano), Summary: scoring.PriorityAuditSummary{Applied: len(changes)}, Changes: changes}
		if err := store.AppendAudit(record); err != nil {
			t.Fatal(err)
		}
	}
	svc := scoring.NewService(r10OfflinePool{}, store, cfg, nil, nil)
	mux := http.NewServeMux()
	control := t.Name()
	scoring.NewHandler(svc, mgr).RegisterRoutes(mux, auth.NewVerifier("", control, 0).RequireAdmin)
	const audit = "scheduling/audit?account_id=485&guard_tag="
	const timeline = "accounts/485/causal-timeline?"
	for _, tc := range []struct {
		path          string
		status, count int
	}{
		{audit + "model_tearing_blocked_t1", 200, 1},
		{audit + "model_tearing_blocked_t1,model_tearing_capped_t3", 200, 2},
		{audit + "manual_pin", 200, 0},
		{audit + "manual_pin,unknown", 400, 0},
		{audit + "manual_pin,", 400, 0},
		{timeline + "limit=0", 400, 0},
		{timeline + "limit=101", 400, 0},
		{timeline + "window=99d", 400, 0},
		{timeline + "limit=1&window=24h", 200, 1},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/"+tc.path, nil)
			req.Header.Set("X-Plugin-Ctl-Token", control)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			var body struct {
				Reason string
				Data   struct {
					Entries []scoring.PriorityAuditRecord
					Events  []scoring.CausalTimelineEvent
				}
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != tc.status || len(body.Data.Entries)+len(body.Data.Events) != tc.count ||
				(tc.status == 400 && body.Reason != "INVALID_ARGUMENT") || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("got %d %s", rec.Code, rec.Body.String())
			}
			if tc.status == 200 && len(body.Data.Events) > 0 && body.Data.Events[0].RunID != "cache_cold_start_damped" {
				t.Error("timeline is not newest first")
			}
		})
	}
}

func TestR10ModelHealthBridge(t *testing.T) {
	now := time.Now().UTC()
	p95, errorRate := 34244, 8.33
	cell := modelhealth.BridgeModelTearingCell{
		Model: "astra", CellStatus: "critical", Requests24h: 24, RequestSharePct: 24, RevenueSharePct: 40,
		TTFTP95Ms: &p95, ErrorRatePct: &errorRate, Flags: []string{"slow"},
	}
	snapshot := modelhealth.BridgeSnapshotData{
		LastStatus: "ok", GeneratedAt: now,
		Accounts: map[int64]modelhealth.BridgeAccountSignal{
			485: {AccountID: 485, Total24hRequests: 100, Total24hActualCostMicro: 5000000, HasRevenueBasis: true,
				CriticalModels: []modelhealth.BridgeModelTearingCell{cell}, Traffic7dSuccessKnown: true, Traffic7dSuccessTotal: 300},
			133: {AccountID: 133, Traffic7dSuccessKnown: true, HasZombiePlan: true, ZombieModels: []string{"sample"},
				ProbeTotal24h: 50, ProbeFail24h: 43, ProbeFailRate24hPct: 86},
		},
	}
	read := adaptModelHealthBridge(func() modelhealth.BridgeSnapshotData { return snapshot })
	got := read()
	if got.LastStatus != "ok" || got.GeneratedAt != now || len(got.Accounts) != 2 {
		t.Fatalf("bad snapshot: %+v", got)
	}
	revenue, probe := got.Accounts[485], got.Accounts[133]
	if !revenue.HasRevenueBasis || revenue.Total24hRequests != 100 || revenue.Total24hActualCostMicro != 5000000 || revenue.Traffic7dSuccessTotal != 300 || len(revenue.CriticalModels) != 1 || !reflect.DeepEqual(revenue.CriticalModels[0], scoring.ModelTearingModelSignal(cell)) {
		t.Fatalf("bad revenue signal: %+v", revenue)
	}
	if !probe.HasZombiePlan || !probe.Traffic7dSuccessKnown || probe.ProbeTotal24h != 50 || probe.ProbeFail24h != 43 || probe.ProbeFailRate24hPct != 86 || len(probe.ZombieModels) != 1 || probe.ZombieModels[0] != "sample" {
		t.Fatalf("bad probe signal: %+v", probe)
	}
	snapshot = modelhealth.BridgeSnapshotData{LastStatus: "disabled"}
	if reset := read(); reset.LastStatus != "disabled" || len(reset.Accounts) != 0 {
		t.Fatalf("retained stale snapshot: %+v", reset)
	}
}

func TestR10BridgeDiagnostics(t *testing.T) {
	mgr, err := plugin.NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := telemetry.NewConfigStore(mgr.ConfigPath(telemetry.PluginIDAccountQuality))
	if err != nil {
		t.Fatal(err)
	}
	svc := scoring.NewService(nil, nil, cfg, nil, nil)
	h := plugin.NewHandler(mgr, nil)
	h.SetDiagnosticsProviders(plugin.DiagnosticsProviders{ModelTearingBridge: svc.ModelTearingBridgeDiagnostics})
	mux := http.NewServeMux()
	control := t.Name()
	h.RegisterAdminRoutes(mux, auth.NewVerifier("", control, 0).RequireAdmin)
	now := time.Now().UTC()
	for _, tc := range []struct {
		status string
		at     time.Time
		want   string
	}{
		{"", time.Time{}, "unwired"},
		{"idle", time.Time{}, "warming_bypassed"},
		{"ok", now, "active"},
		{"ok", now.Add(-16 * time.Minute), "stale_bypassed"},
		{"timeout", now, "degraded_bypassed"},
		{"disabled", time.Time{}, "disabled"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			if tc.status != "" {
				svc.SetModelHealthBridge(adaptModelHealthBridge(func() modelhealth.BridgeSnapshotData {
					return modelhealth.BridgeSnapshotData{LastStatus: tc.status, GeneratedAt: tc.at}
				}))
			}
			req := httptest.NewRequest(http.MethodGet, "/api/plugins/diagnostics", nil)
			req.Header.Set("X-Plugin-Ctl-Token", control)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			var body struct {
				Data struct {
					Bridge plugin.ModelTearingBridgeDiagnostics `json:"model_tearing_bridge"`
				}
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 || body.Data.Bridge.Status != tc.want {
				t.Fatalf("diagnostics got %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestR10AntiNoiseConfigRiskGate(t *testing.T) {
	mgr, cfg, store := r10Stores(t)
	svc := scoring.NewService(r10OfflinePool{}, store, cfg, nil, nil)
	ts := telemetry.NewService(nil, cfg)
	ts.SetConfigRiskGateEvaluator(svc)
	ts.SetConfigChangeAuditor(svc)
	mux := http.NewServeMux()
	control := t.Name()
	telemetry.NewHandler(ts, mgr).RegisterRoutes(mux, auth.NewVerifier("", control, 0).RequireAdmin)
	before := cfg.Get()
	if before.ConfigVersion <= 0 {
		t.Fatal("missing initial config version")
	}
	change := func(ack bool, code int, reason string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"expected_config_version": before.ConfigVersion, "high_risk_ack": ack,
			"scoring": map[string]any{"anti_noise_v2": map[string]any{"explore_idle_extension_enabled": false}},
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", bytes.NewReader(body))
		req.Header.Set("X-Plugin-Ctl-Token", control)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var result struct{ Reason string }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != code || result.Reason != reason {
			t.Fatalf("config status %d reason %q, want %d %s", rec.Code, result.Reason, code, reason)
		}
	}
	// An unavailable pool requires explicit confirmation even on a sparse PUT.
	change(false, 409, "HIGH_RISK_CONFIG_CONFIRM_REQUIRED")
	if cfg.Get().ConfigVersion != before.ConfigVersion {
		t.Fatal("gate changed config")
	}
	change(true, 200, "")
	change(true, 409, "CONFIG_VERSION_CONFLICT")
	after := cfg.Get()
	a, b := before.EffectiveScoring(), after.EffectiveScoring()
	if b.EffectiveAntiNoiseV2().EffectiveExploreIdleExtensionEnabled() || a.ScoringProfileHash() != b.ScoringProfileHash() || a.SchedulingControlDigest() == b.SchedulingControlDigest() {
		t.Fatal("wrong policy or EMA identity")
	}
	rows, err := store.ListAudit(10)
	if err != nil || len(rows) != 1 || rows[0].Trigger != "config_change" || !rows[0].HighRiskAck || !slices.Contains(rows[0].ChangedSections, "anti_noise_v2") {
		t.Fatalf("audit %+v, %v", rows, err)
	}
}
