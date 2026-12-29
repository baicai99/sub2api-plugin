package scoring

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"sub2api-plugin-host/internal/telemetry"
)

const (
	defaultSchedulerInterval = 60 * time.Second
	minSchedulerInterval     = 10 * time.Second
	maxSchedulerInterval     = 3600 * time.Second
	maxTickDuration          = 45 * time.Second
)

// SchedulerRuntimeStats reports sanitized runtime diagnostics for the background scheduler.
type SchedulerRuntimeStats struct {
	PluginEnabled       bool       `json:"plugin_enabled"`
	Mode                string     `json:"mode"`
	AutoApplyReady      bool       `json:"auto_apply_ready"`
	LastTickAt          *time.Time `json:"last_tick_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	LastErrorCode       string     `json:"last_error_code,omitempty"`
}

// Scheduler runs the optional background priority auto-sync loop.
// It enforces a strict fail-closed plugin enabled gate plus double-gate:
// real auto-apply ticks ONLY execute when pluginEnabled() == true AND
// scoring.enabled == true AND scoring.scheduling.mode == "auto" AND svc.AutoApplyReady().
type Scheduler struct {
	svc      SchedulerRunner
	cfgStore *telemetry.ConfigStore
	logger   *slog.Logger

	startOnce            sync.Once
	done                 chan struct{}
	overrideInterval     time.Duration // optional test-only override
	pluginEnabledMu      sync.RWMutex
	pluginEnabled        func() bool
	healthInspectMu      sync.RWMutex
	healthInspectEnabled func() bool

	diagMu              sync.RWMutex
	lastTickAt          time.Time
	lastSuccessAt       time.Time
	consecutiveFailures int
	lastErrorCode       string
}

// NewScheduler constructs a background priority sync scheduler.
func NewScheduler(svc SchedulerRunner, cfgStore *telemetry.ConfigStore, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{
		svc:      svc,
		cfgStore: cfgStore,
		logger:   logger,
		done:     make(chan struct{}),
	}
}

// SetPluginEnabled binds the authoritative plugin enabled predicate.
// Fail-Closed: when unset (nil), the scheduler executes zero queries and zero writes.
func (s *Scheduler) SetPluginEnabled(fn func() bool) {
	if s == nil {
		return
	}
	s.pluginEnabledMu.Lock()
	s.pluginEnabled = fn
	s.pluginEnabledMu.Unlock()
}

func (s *Scheduler) isPluginEnabled() bool {
	if s == nil {
		return false
	}
	s.pluginEnabledMu.RLock()
	fn := s.pluginEnabled
	s.pluginEnabledMu.RUnlock()
	return fn != nil && fn()
}

// SetHealthInspectEnabled registers an optional predicate that enables read-only
// health inspection ticks when auto-apply is inactive (e.g. dry_run mode with proactive alerting enabled).
func (s *Scheduler) SetHealthInspectEnabled(fn func() bool) {
	if s == nil {
		return
	}
	s.healthInspectMu.Lock()
	s.healthInspectEnabled = fn
	s.healthInspectMu.Unlock()
}

func (s *Scheduler) isHealthInspectEnabled() bool {
	if s == nil {
		return false
	}
	s.healthInspectMu.RLock()
	fn := s.healthInspectEnabled
	s.healthInspectMu.RUnlock()
	return fn != nil && fn()
}

// Diagnostics returns a point-in-time sanitized snapshot of scheduler health for
// /api/plugins/health and /api/plugins/diagnostics.
func (s *Scheduler) Diagnostics() SchedulerRuntimeStats {
	if s == nil {
		return SchedulerRuntimeStats{Mode: "disabled"}
	}
	pluginEnabled := s.isPluginEnabled()
	mode := "disabled"
	if s.cfgStore != nil {
		sc := s.cfgStore.Get().EffectiveScoring()
		if sc.Enabled {
			if strings.EqualFold(strings.TrimSpace(sc.Scheduling.Mode), "auto") {
				mode = "auto"
			} else {
				mode = "dry_run"
			}
		}
	}
	autoReady := pluginEnabled && s.svc != nil && s.svc.AutoApplyReady()

	s.diagMu.RLock()
	lastTick := s.lastTickAt
	lastSucc := s.lastSuccessAt
	consecFail := s.consecutiveFailures
	lastErrCode := s.lastErrorCode
	s.diagMu.RUnlock()

	stats := SchedulerRuntimeStats{
		PluginEnabled:       pluginEnabled,
		Mode:                mode,
		AutoApplyReady:      autoReady,
		ConsecutiveFailures: consecFail,
		LastErrorCode:       lastErrCode,
	}
	if !lastTick.IsZero() {
		t := lastTick.UTC()
		stats.LastTickAt = &t
	}
	if !lastSucc.IsZero() {
		t := lastSucc.UTC()
		stats.LastSuccessAt = &t
	}
	return stats
}

// ResetDiagnostics zeros accumulated runtime tick counters and error metadata
// (invoked during plugin uninstall purge so reinstall never inherits stale degraded health).
func (s *Scheduler) ResetDiagnostics() {
	if s == nil {
		return
	}
	s.diagMu.Lock()
	s.lastTickAt = time.Time{}
	s.lastSuccessAt = time.Time{}
	s.consecutiveFailures = 0
	s.lastErrorCode = ""
	s.diagMu.Unlock()
}

// SetTickIntervalForTest overrides the scheduler tick cadence for deterministic tests.
func (s *Scheduler) SetTickIntervalForTest(d time.Duration) {
	if s == nil {
		return
	}
	s.diagMu.Lock()
	s.overrideInterval = d
	s.diagMu.Unlock()
}

func (s *Scheduler) recordTickSuccess(now time.Time) {
	ts := now.UTC()
	s.diagMu.Lock()
	s.lastTickAt = ts
	s.lastSuccessAt = ts
	s.consecutiveFailures = 0
	s.lastErrorCode = ""
	s.diagMu.Unlock()
}

func (s *Scheduler) recordTickFailure(now time.Time, errCode string) {
	ts := now.UTC()
	if errCode == "" {
		errCode = "internal_error"
	}
	s.diagMu.Lock()
	s.lastTickAt = ts
	s.consecutiveFailures++
	s.lastErrorCode = errCode
	s.diagMu.Unlock()
}

// Start launches the background ticker goroutine. It returns immediately and stops
// cleanly when ctx is canceled, leaking zero goroutines.
func (s *Scheduler) Start(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.startOnce.Do(func() {
		go s.loop(ctx)
	})
}

// Done returns a channel that is closed once the scheduler background goroutine exits.
func (s *Scheduler) Done() <-chan struct{} {
	if s == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return s.done
}

func (s *Scheduler) loop(ctx context.Context) {
	defer close(s.done)

	var warnedNotReady bool
	timer := time.NewTimer(s.nextInterval())
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.runTickIfGated(ctx, &warnedNotReady)
			if ctx.Err() != nil {
				return
			}
			timer.Reset(s.nextInterval())
		}
	}
}

func (s *Scheduler) runTickIfGated(ctx context.Context, warnedNotReady *bool) {
	if !s.isPluginEnabled() {
		*warnedNotReady = false
		return
	}
	if s.svc == nil || s.cfgStore == nil {
		return
	}
	sc := s.cfgStore.Get().EffectiveScoring()
	autoMode := sc.Enabled && strings.EqualFold(strings.TrimSpace(sc.Scheduling.Mode), "auto")
	inspectEnabled := s.isHealthInspectEnabled()

	tickTimeout := s.nextInterval()
	if tickTimeout > maxTickDuration {
		tickTimeout = maxTickDuration
	}
	if tickTimeout < 5*time.Second {
		tickTimeout = 5 * time.Second
	}

	if autoMode && s.svc.AutoApplyReady() {
		*warnedNotReady = false
		tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
		defer cancel()
		err := s.svc.RunScheduledTick(tickCtx)
		if errors.Is(err, errPluginDisabled) {
			return
		}
		now := time.Now().UTC()
		if err == nil {
			s.recordTickSuccess(now)
		} else if !errors.Is(err, context.Canceled) {
			s.recordTickFailure(now, classifySchedulerErrorCode(err))
			s.logger.Warn("scoring scheduled auto-apply tick failed", "error", err)
		}
		return
	}

	if autoMode && !s.svc.AutoApplyReady() {
		if !s.isPluginEnabled() {
			*warnedNotReady = false
			return
		}
		if !*warnedNotReady {
			s.logger.Warn("scoring auto-apply mode enabled but SUB2API_ADMIN_API_KEY is not configured; staying idle in dry-run safety mode")
			*warnedNotReady = true
		}
		s.recordTickFailure(time.Now().UTC(), "admin_credential_required")
		if !inspectEnabled {
			return
		}
		tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
		defer cancel()
		if err := s.svc.RunHealthInspectTick(tickCtx); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, errPluginDisabled) {
			s.logger.Warn("scoring read-only health inspect tick failed", "error", err)
		}
		return
	}

	*warnedNotReady = false
	if !inspectEnabled {
		return
	}

	tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
	defer cancel()
	err := s.svc.RunHealthInspectTick(tickCtx)
	if errors.Is(err, errPluginDisabled) {
		return
	}
	now := time.Now().UTC()
	if err == nil {
		s.recordTickSuccess(now)
	} else if !errors.Is(err, context.Canceled) {
		s.recordTickFailure(now, classifySchedulerErrorCode(err))
		s.logger.Warn("scoring read-only health inspect tick failed", "error", err)
	}
}

func classifySchedulerErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var authErr *UpstreamAuthError
	if errors.As(err, &authErr) && authErr != nil {
		switch authErr.StatusCode {
		case http.StatusUnauthorized:
			return "upstream_auth_failed_401"
		case http.StatusForbidden:
			return "upstream_auth_failed_403"
		case http.StatusLocked:
			return "upstream_auth_failed_423"
		default:
			return "auto_apply_exec_error"
		}
	}
	switch {
	case errors.Is(err, ErrAdminCredentialRequired):
		return "admin_credential_required"
	case errors.Is(err, ErrUpstreamUnreachable):
		return "upstream_unreachable"
	case errors.Is(err, ErrStateLoadDegraded):
		return "state_load_degraded"
	case errors.Is(err, ErrPersistenceUnavailable):
		return "persistence_precheck_failed"
	case errors.Is(err, errAutoApplyPersistenceSaveFailed):
		return "persistence_save_failed"
	case errors.Is(err, errAutoApplyPartialFailure):
		return "auto_apply_exec_error"
	case errors.Is(err, context.DeadlineExceeded):
		return "tick_timeout"
	}
	var pe *PersistenceError
	if errors.As(err, &pe) && pe != nil {
		switch pe.Op {
		case "precheck":
			return "persistence_precheck_failed"
		case "load_state":
			return "state_load_degraded"
		case "save_state", "append_audit":
			return "persistence_save_failed"
		}
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr != nil {
		if pgErr.Code == "57014" {
			return "tick_timeout"
		}
		return "db_query_failed"
	}
	return "internal_error"
}

func (s *Scheduler) nextInterval() time.Duration {
	s.diagMu.RLock()
	override := s.overrideInterval
	s.diagMu.RUnlock()
	if override > 0 {
		return override
	}
	if s.cfgStore == nil {
		return defaultSchedulerInterval
	}
	sec := s.cfgStore.Get().EffectiveScoring().Scheduling.IntervalSeconds
	if sec <= 0 {
		return defaultSchedulerInterval
	}
	d := time.Duration(sec) * time.Second
	if d < minSchedulerInterval {
		return minSchedulerInterval
	}
	if d > maxSchedulerInterval {
		return maxSchedulerInterval
	}
	return d
}
