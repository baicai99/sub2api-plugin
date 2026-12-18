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

	"sub2api-plugin-host/internal/auth"
	"sub2api-plugin-host/internal/config"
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

	telemetrySvc.SetScoreEnricher(scoringSvc)
	telemetrySvc.SetOnConfigChanged(scoringSvc.InvalidateCache)
	scoringSvc.SetOnPriorityApplied(telemetrySvc.InvalidateCache)

	pluginMgr.SetOnPurgeConfig(func(pluginID string) {
		if pluginID == telemetry.PluginIDAccountQuality {
			telemetrySvc.ReloadConfig()
			if purgeErr := scoringSvc.PurgeAll(); purgeErr != nil {
				logger.Warn("failed to purge scoring data", "error", purgeErr)
			}
		}
	})

	// 3.6 Background scoring & optional opt-in auto-apply scheduler (started after router init)
	scoringScheduler := scoring.NewScheduler(scoringSvc, cfgStore, logger)

	// 4. Initialize Sub2API admin auth verifier
	verifier := auth.NewVerifier(
		cfg.Sub2APIUpstreamURL,
		cfg.PluginCtlToken,
		time.Duration(cfg.AuthCacheTTLSeconds)*time.Second,
	)

	// 5. Build HTTP router with transparent reverse proxy fallback
	mux := http.NewServeMux()

	pluginHandler := plugin.NewHandler(pluginMgr, repo)
	pluginHandler.RegisterPublicRoutes(mux)
	pluginHandler.RegisterAdminRoutes(mux, verifier.RequireAdmin)

	telemetryHandler := telemetry.NewHandler(telemetrySvc, pluginMgr)
	telemetryHandler.RegisterRoutes(mux, verifier.RequireAdmin)

	scoringHandler := scoring.NewHandler(scoringSvc, pluginMgr)
	scoringHandler.RegisterRoutes(mux, verifier.RequireAdmin)

	revProxy, err := proxy.NewReverseProxy(cfg.Sub2APIUpstreamURL, pluginMgr, logger)
	if err != nil {
		logger.Error("failed to create reverse proxy", "error", err)
		os.Exit(1)
	}
	mux.Handle("/", revProxy)

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
		// Do not set WriteTimeout so SSE/streaming LLM calls never get cut off.
		IdleTimeout: 120 * time.Second,
	}

	scoringScheduler.Start(ctx)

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
	}

	// Ensure the background scoring scheduler goroutine has fully exited before defer pool.Close().
	waitForScheduler(scoringScheduler.Done(), 15*time.Second, logger)

	if serverErr != nil {
		logger.Error("http server error", "error", serverErr)
		pool.Close()
		os.Exit(1)
	}
	logger.Info("sub2api-plugin-host stopped")
}

func waitForScheduler(done <-chan struct{}, timeout time.Duration, logger *slog.Logger) bool {
	if done == nil {
		return true
	}
	if timeout <= 0 {
		<-done
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		if logger != nil {
			logger.Warn("timed out waiting for scoring scheduler to stop before closing database pool", "timeout", timeout)
		}
		return false
	}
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
