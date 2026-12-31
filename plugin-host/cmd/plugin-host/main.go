package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sub2api-plugin-host/internal/alerting"
	"sub2api-plugin-host/internal/auth"
	"sub2api-plugin-host/internal/config"
	"sub2api-plugin-host/internal/modelhealth"
	"sub2api-plugin-host/internal/plugin"
	"sub2api-plugin-host/internal/proxy"
	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	logger := initLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 1. Initialize isolated plugin lifecycle manager
	pluginMgr, err := plugin.NewManager(cfg.PluginDataDir, cfg.PluginSourceDir)
	if err != nil {
		logger.Error("failed to initialize plugin manager", "error", err)
		os.Exit(1)
	}
	if autoEnabled, err := pluginMgr.BootstrapFromSource(cfg.AutoEnablePlugins); err != nil {
		logger.Error("failed to auto-enable plugins from source dir", "error", err)
		os.Exit(1)
	} else if len(autoEnabled) > 0 {
		logger.Info("auto-enabled plugins on first boot", "plugins", autoEnabled)
	}

	// 2. Initialize strictly read-only PostgreSQL telemetry pool
	pool, err := telemetry.NewReadOnlyPool(ctx, cfg.BuildDatabaseDSN(), cfg.DatabaseMaxConns, cfg.DatabaseMinConns)
	if err != nil {
		logger.Error("failed to create read-only PostgreSQL pool", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	repo := telemetry.NewPostgresRepo(pool)
	pingCtx, pingCancel := context.WithTimeout(ctx, 3*time.Second)
	if pingErr := repo.Ping(pingCtx); pingErr != nil {
		logger.Warn("PostgreSQL telemetry ping failed at startup (will retry on demand)", "error", pingErr)
	} else {
		logger.Info("connected to Sub2API PostgreSQL in strict read-only mode",
			"host", cfg.DatabaseHost, "port", cfg.DatabasePort, "db", cfg.DatabaseName)
	}
	pingCancel()

	// 3. Initialize isolated account-quality config store & telemetry service
	cfgStore, err := telemetry.NewConfigStore(pluginMgr.ConfigPath(telemetry.PluginIDAccountQuality))
	if err != nil {
		logger.Error("failed to load account-quality config store", "error", err)
		os.Exit(1)
	}
	telemetrySvc := telemetry.NewService(repo, cfgStore)

	// 3.5 Initialize dynamic scoring, daily evaluation, and optional safe priority sync
	scoringRepo := scoring.NewPostgresFeatureRepo(repo)
	scoringStore, err := scoring.NewStore(pluginMgr.DataDir())
	if err != nil {
		logger.Error("failed to initialize scoring store", "error", err)
		os.Exit(1)
	}
	syncClient := scoring.NewSub2APIAdminClient(cfg.Sub2APIUpstreamURL, cfg.Sub2APIAdminAPIKey)
	scoringSvc := scoring.NewService(scoringRepo, scoringStore, cfgStore, syncClient, logger)

	// 3.55 Initialize proactive alerting engine (zero circular import with scoring)
	alertStore, err := alerting.NewStore(pluginMgr.DataDir())
	if err != nil {
		logger.Error("failed to initialize alerting store", "error", err)
		os.Exit(1)
	}
	ssrfGuard, err := alerting.NewSSRFGuard(alerting.SSRFConfig{
		AllowInsecureHTTP: cfg.AlertAllowInsecureHTTP,
		AllowPrivateHosts: cfg.AlertWebhookAllowPrivateHosts,
		Logger:            logger,
	})
	if err != nil {
		logger.Error("failed to initialize alerting SSRF guard", "error", err)
		os.Exit(1)
	}
	alertDispatcher := alerting.NewDispatcher(alertStore, ssrfGuard, logger)
	alertEngine, err := alerting.NewEngine(alertStore, alertDispatcher, logger)
	if err != nil {
		logger.Error("failed to initialize alerting engine", "error", err)
		os.Exit(1)
	}

	pluginEnabledFn := func() bool {
		return pluginMgr.IsEnabled(telemetry.PluginIDAccountQuality)
	}
	pluginEnabledLockFreeFn := func() bool {
		return pluginMgr.IsEnabledLockFree(telemetry.PluginIDAccountQuality)
	}

	// Inject lock-free atomic enabled gate into alerting.Engine so EvaluateSnapshot
	// checks it inside Engine.mu without ever acquiring plugin.Manager.mu (strict Lock DAG).
	alertEngine.SetPluginEnabled(pluginEnabledLockFreeFn)

	scoringSvc.SetPluginEnabled(pluginEnabledLockFreeFn)
	scoringSvc.SetTickObserver(newAlertTickBridge(alertEngine, pluginMgr))
	scoringSvc.SetBlackoutOverrideObserver(alertBlackoutBridge{alertEngine, pluginMgr.IsEnabledLockFree})
	scoringSvc.SetAutoApplyFailureFiringChecker(func() bool {
		return alertEngine.IsEntityFiring(alerting.EventAutoApplyFailure, "scheduler:auto_apply")
	})

	telemetrySvc.SetConfigRiskGateEvaluator(scoringSvc)
	telemetrySvc.SetConfigChangeAuditor(scoringSvc)
	telemetrySvc.SetScoreEnricher(scoringSvc)
	watchdog := scoring.NewFinOpsWatchdog(scoringRepo, cfgStore, repo.Bulkhead(), pluginEnabledLockFreeFn, finopsAlertBridge{alertEngine})
	modelHealthSvc := modelhealth.NewService(scoringRepo, cfgStore, repo.Bulkhead(), modelHealthAlertBridge{alertEngine})
	modelHealthWatchdog := modelhealth.NewModelHealthWatchdog(modelHealthSvc, pluginEnabledLockFreeFn)
	scoringSvc.SetModelHealthBridge(adaptModelHealthBridge(modelHealthWatchdog.BridgeSnapshot))
	modelHealthChanged := func() {
		modelHealthSvc.InvalidateCache()
		modelHealthWatchdog.NotifyConfigChanged()
	}
	alertEngine.SetOnPolicyChanged(modelHealthChanged)
	telemetrySvc.SetOnConfigChanged(func() {
		scoringSvc.InvalidateCache()
		watchdog.NotifyConfigChanged()
		modelHealthChanged()
	})
	scoringSvc.SetOnPriorityApplied(func() {
		telemetrySvc.InvalidateCache()
		modelHealthSvc.InvalidateCache()
	})

	// 3.6 Background scoring & optional opt-in auto-apply / read-only health-inspect scheduler
	scoringScheduler := scoring.NewScheduler(scoringSvc, cfgStore, logger)
	scoringScheduler.SetPluginEnabled(pluginEnabledFn)
	scoringScheduler.SetHealthInspectEnabled(func() bool {
		return pluginEnabledFn() && alertEngine.IsEnabled()
	})

	resetModels := func() {
		modelHealthWatchdog.Reset()
		modelHealthSvc.InvalidateCache()
	}
	bindPluginLifecycleHooks(pluginMgr, telemetrySvc, scoringSvc, scoringScheduler, alertEngine, alertDispatcher, logger, watchdog, resetModels)

	// 4. Initialize Sub2API admin auth verifier
	verifier := auth.NewVerifier(
		cfg.Sub2APIUpstreamURL,
		cfg.PluginCtlToken,
		time.Duration(cfg.AuthCacheTTLSeconds)*time.Second,
	)

	// 5. Build HTTP router with transparent reverse proxy fallback
	mux := http.NewServeMux()

	pluginHandler := plugin.NewHandler(pluginMgr, repo)
	providers := buildDiagnosticsProviders(scoringScheduler, scoringSvc, repo, alertEngine)
	providers.ModelTearingBridge = scoringSvc.ModelTearingBridgeDiagnostics
	providers.FinOpsWatchdog = func() plugin.FinOpsWatchdogDiagnostics {
		s := watchdog.Snapshot()
		return plugin.FinOpsWatchdogDiagnostics{Enabled: s.Enabled, Capability: s.Capability, LastRunAt: s.LastRunAt, LastStatus: s.LastStatus, OLAPDeferredCount: s.OLAPDeferredCount, ActiveAnomalies: len(s.ActiveAnomalies), Stale: s.Stale}
	}
	providers.ModelHealthWatchdog = func() plugin.ModelHealthWatchdogDiagnostics {
		s := modelHealthWatchdog.Snapshot()
		return plugin.ModelHealthWatchdogDiagnostics{
			Enabled: s.Enabled, OpsAvailable: s.OpsAvailable, ProbesAvailable: s.ProbesAvailable,
			LastRunAt: s.LastRunAt, LastStatus: s.LastStatus, LastErrorCode: s.LastErrorCode,
			OLAPDeferredCount: s.OLAPDeferredCount, ActiveAnomalies: s.ActiveAnomalies,
			ZombiePlans: s.ZombiePlans, Stale: s.Stale,
		}
	}
	pluginHandler.SetDiagnosticsProviders(providers)
	pluginHandler.RegisterPublicRoutes(mux)
	pluginHandler.RegisterAdminRoutes(mux, verifier.RequireAdmin)

	telemetryHandler := telemetry.NewHandler(telemetrySvc, pluginMgr)
	telemetryHandler.RegisterRoutes(mux, verifier.RequireAdmin)

	scoringHandler := scoring.NewHandler(scoringSvc, pluginMgr)
	scoringHandler.Watchdog = watchdog
	scoringHandler.RegisterRoutes(mux, verifier.RequireAdmin)

	alertHandler := alerting.NewHandler(alertEngine, pluginMgr)
	alertHandler.RegisterRoutes(mux, verifier.RequireAdmin)
	modelhealth.NewHandler(modelHealthSvc, pluginMgr).RegisterRoutes(mux, verifier.RequireAdmin)

	revProxy, err := proxy.NewReverseProxy(cfg.Sub2APIUpstreamURL, pluginMgr, logger)
	if err != nil {
		logger.Error("failed to create reverse proxy", "error", err)
		os.Exit(1)
	}
	mux.Handle("/", revProxy)

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           scoringHandler.GuardGroupPolicyPaths(mux, verifier.RequireAdmin),
		ReadHeaderTimeout: 15 * time.Second,
		// Do not set WriteTimeout so SSE/streaming LLM calls never get cut off.
		IdleTimeout: 120 * time.Second,
	}

	alertDispatcher.Start()
	background, stopBackground := context.WithCancel(context.WithoutCancel(ctx))
	scoringScheduler.Start(background)
	watchdog.Start(background)
	modelHealthWatchdog.Start(background)

	errCh := make(chan error, 1)
	go func() {
		logger.Info("sub2api-plugin-host listening",
			"version", config.HostVersion,
			"listen_addr", cfg.ListenAddr,
			"upstream", cfg.Sub2APIUpstreamURL,
			"data_dir", cfg.PluginDataDir,
			"enabled_plugins", pluginMgr.EnabledIDs(),
			"scoring_auto_apply_ready", scoringSvc.AutoApplyReady(),
		)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var serverErr error
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining connections...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown error", "error", err)
		}
	case err := <-errCh:
		serverErr = err
		stop()
		drain, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = server.Shutdown(drain)
		cancel()
	}

	// Strict shutdown sequence:
	// [1] HTTP Server already drained above
	// [2] Cancel background jobs and drain detached matrix queries within the shared deadline.
	stopBackground()
	deadline := time.Now().Add(15 * time.Second)
	drainCtx, cancelDrain := context.WithDeadline(context.Background(), deadline)
	if err := modelHealthSvc.Shutdown(drainCtx); err != nil {
		logger.Warn("model queries did not finish before shutdown deadline", "error", err)
	}
	cancelDrain()
	waitForScheduler(scoringScheduler.Done(), time.Until(deadline), logger)
	waitForScheduler(watchdog.Done(), time.Until(deadline), logger)
	waitForScheduler(modelHealthWatchdog.Done(), time.Until(deadline), logger)
	// [3] Drain bounded alert dispatcher queue (up to 10s) before closing PG pool
	alertDispatcher.Shutdown(10 * time.Second)

	if serverErr != nil {
		logger.Error("http server error", "error", serverErr)
		pool.Close()
		os.Exit(1)
	}
	logger.Info("sub2api-plugin-host stopped")
}

type alertTickBridge struct {
	engine  *alerting.Engine
	plugins telemetry.EnabledChecker
}

func newAlertTickBridge(engine *alerting.Engine, plugins telemetry.EnabledChecker) scoring.TickObserver {
	return &alertTickBridge{engine: engine, plugins: plugins}
}

func (b *alertTickBridge) ObserveTick(snap scoring.TickSnapshot) {
	if b == nil || b.engine == nil {
		return
	}
	if b.plugins != nil && !b.plugins.IsEnabled(telemetry.PluginIDAccountQuality) {
		return
	}
	var accounts []alerting.AccountSignal
	if snap.Accounts != nil {
		accounts = make([]alerting.AccountSignal, len(snap.Accounts))
		for i, a := range snap.Accounts {
			accounts[i] = alerting.AccountSignal{
				AccountID:                    a.AccountID,
				Name:                         a.Name,
				Platform:                     a.Platform,
				Status:                       a.Status,
				Schedulable:                  a.Schedulable,
				Priority:                     a.Priority,
				GroupIDs:                     a.GroupIDs,
				GroupKeys:                    a.GroupKeys,
				GroupNames:                   a.GroupNames,
				HealthState:                  a.HealthState,
				AssignedTier:                 a.AssignedTier,
				DynamicScore:                 a.DynamicScore,
				ConfirmedAuthDead:            a.ConfirmedAuthDead,
				IsBalanceExhausted:           a.IsBalanceExhausted,
				SevereTTFTCircuitBreak:       a.SevereTTFTCircuitBreak,
				CircuitBrokenByPlugin:        a.CircuitBrokenByPlugin,
				CircuitBreakReason:           a.CircuitBreakReason,
				CircuitBreakResumeAt:         a.CircuitBreakResumeAt,
				PriorityAction:               a.PriorityAction,
				HysteresisStatus:             a.HysteresisStatus,
				BurstFastDemote:              a.BurstFastDemote,
				BurstSuccesses:               a.BurstSuccesses,
				BurstHardErrors:              a.BurstHardErrors,
				BurstVisibleHardErrors:       a.BurstVisibleHardErrors,
				ShortVisibleHardErrors:       a.ShortVisibleHardErrors,
				ShortTotalRequests:           a.ShortTotalRequests,
				ShortSuccesses:               a.ShortSuccesses,
				ShortAuthErrors:              a.ShortAuthErrors,
				LatestProbeStatus:            a.LatestProbeStatus,
				ShortTTFTAvgMs:               a.ShortTTFTAvgMs,
				TTFTCircuitBreakAvgMs:        a.TTFTCircuitBreakAvgMs,
				TTFTCircuitBreakConfirmTicks: a.TTFTCircuitBreakConfirmTicks,
				IsTempUnschedNow:             a.IsTempUnschedNow,
				ErrorMessage:                 a.ErrorMessage,
				Reasons:                      a.Reasons,
			}
		}
	}
	var groups []alerting.GroupSignal
	if snap.Groups != nil {
		groups = make([]alerting.GroupSignal, len(snap.Groups))
		for i, g := range snap.Groups {
			groups[i] = alerting.GroupSignal(g)
		}
	}
	b.engine.EvaluateSnapshot(alerting.HealthSnapshot{
		ObservedAt:              snap.ObservedAt,
		Trigger:                 snap.Trigger,
		Mode:                    snap.Mode,
		OpsEnabled:              snap.OpsEnabled,
		Accounts:                accounts,
		Groups:                  groups,
		AutoApplyRunID:          snap.AutoApplyRunID,
		AutoApplyError:          snap.AutoApplyError,
		AutoApplyHTTPStatus:     snap.AutoApplyHTTPStatus,
		AutoApplyEligible:       snap.AutoApplyEligible,
		AutoApplyApplied:        snap.AutoApplyApplied,
		AutoApplyFailed:         snap.AutoApplyFailed,
		AutoApplyFailedIDs:      snap.AutoApplyFailedIDs,
		AutoApplyHealthVerified: snap.AutoApplyHealthVerified,
	})
}

func bindPluginLifecycleHooks(
	pluginMgr *plugin.Manager,
	telemetrySvc *telemetry.Service,
	scoringSvc *scoring.Service,
	scoringScheduler *scoring.Scheduler,
	alertEngine *alerting.Engine,
	alertDispatcher *alerting.Dispatcher,
	logger *slog.Logger,
	watchdog *scoring.FinOpsWatchdog,
	resetModels func(),
) {
	if pluginMgr == nil {
		return
	}
	pluginMgr.SetOnDisable(func(pluginID string) {
		if pluginID != telemetry.PluginIDAccountQuality {
			return
		}
		if resetModels != nil {
			resetModels()
		}
		var purged []alerting.DispatchJob
		if alertDispatcher != nil {
			purged = alertDispatcher.PurgePending()
		}
		if alertEngine != nil {
			alertEngine.CancelPurgedJobs(purged)
			alertEngine.ConvergeAutoApplyFailure("plugin_disabled")
		}
	})
	pluginMgr.SetOnPurgeConfig(func(pluginID string) {
		if pluginID != telemetry.PluginIDAccountQuality {
			return
		}
		var purged []alerting.DispatchJob
		if alertDispatcher != nil {
			purged = alertDispatcher.PurgePending()
			alertDispatcher.ResetQueueDropped()
		}
		if alertEngine != nil {
			alertEngine.CancelPurgedJobs(purged)
		}
		if scoringScheduler != nil {
			scoringScheduler.ResetDiagnostics()
		}
		if telemetrySvc != nil {
			telemetrySvc.ReloadConfig()
		}
		if watchdog != nil {
			watchdog.Reset()
		}
		if resetModels != nil {
			resetModels()
		}
		if scoringSvc != nil {
			if purgeErr := scoringSvc.PurgeAll(); purgeErr != nil && logger != nil {
				logger.Warn("failed to purge scoring data", "error", purgeErr)
			}
		}
		if alertEngine != nil {
			if purgeErr := alertEngine.PurgeAll(); purgeErr != nil && logger != nil {
				logger.Warn("failed to purge alerting data", "error", purgeErr)
			}
		}
	})
}

func buildDiagnosticsProviders(
	scoringScheduler *scoring.Scheduler,
	scoringSvc *scoring.Service,
	repo *telemetry.PostgresRepo,
	alertEngine *alerting.Engine,
) plugin.DiagnosticsProviders {
	return plugin.DiagnosticsProviders{
		Scheduler: func() plugin.SchedulerDiagnostics {
			st := scoringScheduler.Diagnostics()
			return plugin.SchedulerDiagnostics{
				PluginEnabled:       st.PluginEnabled,
				Mode:                st.Mode,
				AutoApplyReady:      st.AutoApplyReady,
				LastTickAt:          st.LastTickAt,
				LastSuccessAt:       st.LastSuccessAt,
				ConsecutiveFailures: st.ConsecutiveFailures,
				LastErrorCode:       st.LastErrorCode,
			}
		},
		Persistence: func() plugin.PersistenceDiagnostics {
			if scoringSvc == nil {
				return plugin.PersistenceDiagnostics{StateHealthy: true, AuditHealthy: true}
			}
			ph := scoringSvc.PersistenceHealth()
			return plugin.PersistenceDiagnostics{
				StateHealthy:      ph.StateHealthy,
				AuditHealthy:      ph.AuditHealthy,
				StateLoadDegraded: ph.StateLoadDegraded,
				SafeGuardActive:   ph.SafeGuardActive,
				SafeGuardReason:   ph.SafeGuardReason,
				LastErrorCode:     ph.LastErrorCode,
				LastErrorOp:       ph.LastErrorOp,
				LastErrorAt:       ph.LastErrorAt,
			}
		},
		Database: func() plugin.DatabaseDiagnostics {
			if repo == nil {
				return plugin.DatabaseDiagnostics{Status: plugin.HealthStatusDisabled}
			}
			dbDiag := repo.Diagnostics(time.Now().UTC())
			return plugin.DatabaseDiagnostics{
				PoolAcquired: dbDiag.PoolAcquired,
				PoolMax:      dbDiag.PoolMax,
				OLAPInflight: dbDiag.OLAPInflight,
				OLAPMax:      dbDiag.OLAPMax,
				Timeouts1h:   dbDiag.Timeouts1h,
			}
		},
		Alerting: func() plugin.AlertingDiagnostics {
			if alertEngine == nil {
				return plugin.AlertingDiagnostics{}
			}
			ad := alertEngine.Diagnostics(time.Now().UTC())
			return plugin.AlertingDiagnostics{
				Enabled:             ad.Enabled,
				FiringCount:         ad.FiringCount,
				QueueDroppedTotal:   ad.QueueDroppedTotal,
				DeliveryFailures24h: ad.DeliveryFailures24h,
			}
		},
	}
}

func waitForScheduler(done <-chan struct{}, timeout time.Duration, logger *slog.Logger) bool {
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	default:
	}
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
			return true
		case <-timer.C:
		}
	}
	if logger != nil {
		logger.Warn("timed out waiting for background worker to stop before closing database pool", "timeout", timeout)
	}
	return false
}

func initLogger(level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn", "warning":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lv}))
}

type alertBlackoutBridge struct {
	engine  *alerting.Engine
	enabled func(string) bool
}

func (b alertBlackoutBridge) ObserveBlackoutOverride(ev scoring.BlackoutOverrideEvent) {
	if b.engine == nil || b.enabled == nil || !b.enabled(telemetry.PluginIDAccountQuality) {
		return
	}
	sig := alerting.BlackoutOverrideSignal{ObservedAt: ev.ObservedAt, RunID: ev.RunID, AccountID: ev.AccountID, AccountName: ev.AccountName, ActorAuthType: ev.ActorAuthType, Reason: ev.Reason}
	for _, g := range ev.Groups {
		cp := alerting.BlackoutOverrideGroupSignal(g)
		cp.GroupID = cloneOverrideValue(g.GroupID)
		cp.TotalConcurrency = cloneOverrideValue(g.TotalConcurrency)
		cp.AvailableConcurrencyBefore = cloneOverrideValue(g.AvailableConcurrencyBefore)
		cp.AvailableConcurrencyAfter = cloneOverrideValue(g.AvailableConcurrencyAfter)
		cp.UnavailableAccountIDs = append([]int64(nil), g.UnavailableAccountIDs...)
		sig.Groups = append(sig.Groups, cp)
	}
	b.engine.EmitGroupCapacityRiskOverride(sig)
}
func cloneOverrideValue[T any](v *T) *T {
	if v == nil {
		return nil
	}
	x := *v
	return &x
}

// Embedding forwards only the observer methods required by scoring.
type finopsAlertBridge struct{ *alerting.Engine }

// The matrix needs only the loss threshold and policy version, never the
// FinOps observation history or any dispatch credentials.
type modelHealthAlertBridge struct{ engine *alerting.Engine }

func (b modelHealthAlertBridge) FinOpsPolicy() telemetry.FinOpsPolicySnapshot {
	return b.engine.ModelHealthPolicy()
}

func (b modelHealthAlertBridge) EvaluateModelHealth(ev telemetry.ModelHealthEvaluation) {
	b.engine.EvaluateModelHealth(ev)
}

// adaptModelHealthBridge binds the two DTOs without giving scoring a dependency
// on modelhealth. The watchdog publishes immutable slices and metric pointers.
func adaptModelHealthBridge(read func() modelhealth.BridgeSnapshotData) scoring.ModelHealthBridgeProvider {
	return func() scoring.ModelHealthBridgeSnapshot {
		src := read()
		accounts := make(map[int64]scoring.AccountModelHealthSignal, len(src.Accounts))
		for id, a := range src.Accounts {
			models := make([]scoring.ModelTearingModelSignal, len(a.CriticalModels))
			for i, cell := range a.CriticalModels {
				models[i] = scoring.ModelTearingModelSignal(cell)
			}
			accounts[id] = scoring.AccountModelHealthSignal{
				AccountID: a.AccountID, Total24hRequests: a.Total24hRequests, Total24hActualCostMicro: a.Total24hActualCostMicro,
				HasRevenueBasis: a.HasRevenueBasis, CriticalModels: models,
				Traffic7dSuccessKnown: a.Traffic7dSuccessKnown, Traffic7dSuccessTotal: a.Traffic7dSuccessTotal,
				HasZombiePlan: a.HasZombiePlan, ZombieModels: a.ZombieModels,
				ProbeTotal24h: a.ProbeTotal24h, ProbeFail24h: a.ProbeFail24h, ProbeFailRate24hPct: a.ProbeFailRate24hPct,
			}
		}
		return scoring.ModelHealthBridgeSnapshot{GeneratedAt: src.GeneratedAt, LastStatus: src.LastStatus, Accounts: accounts}
	}
}
