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
