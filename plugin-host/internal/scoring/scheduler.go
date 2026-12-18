package scoring

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

const (
	defaultSchedulerInterval = 60 * time.Second
	minSchedulerInterval     = 10 * time.Second
	maxSchedulerInterval     = 3600 * time.Second
	maxTickDuration          = 45 * time.Second
)

// Scheduler runs the optional background priority auto-sync loop.
// It enforces a strict double-gate: real auto-apply ticks ONLY execute when
// scoring.enabled == true AND scoring.scheduling.mode == "auto" AND svc.AutoApplyReady().
type Scheduler struct {
	svc      SchedulerRunner
	cfgStore *telemetry.ConfigStore
	logger   *slog.Logger

	startOnce        sync.Once
	done             chan struct{}
	overrideInterval time.Duration // optional test-only override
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
	if s.svc == nil || s.cfgStore == nil {
		return
	}
	sc := s.cfgStore.Get().EffectiveScoring()

	// Gate 1: scoring must be enabled and scheduling mode explicitly set to "auto".
	if !sc.Enabled || !strings.EqualFold(strings.TrimSpace(sc.Scheduling.Mode), "auto") {
		*warnedNotReady = false
		return
	}

	// Gate 2: service must have default SUB2API_ADMIN_API_KEY configured (AutoApplyReady).
	if !s.svc.AutoApplyReady() {
		if !*warnedNotReady {
			s.logger.Warn("scoring auto-apply mode enabled but SUB2API_ADMIN_API_KEY is not configured; staying idle in dry-run safety mode")
			*warnedNotReady = true
		}
		return
	}
	*warnedNotReady = false

	tickTimeout := s.nextInterval()
	if tickTimeout > maxTickDuration {
		tickTimeout = maxTickDuration
	}
	if tickTimeout < 5*time.Second {
		tickTimeout = 5 * time.Second
	}

	tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
	defer cancel()

	if err := s.svc.RunScheduledTick(tickCtx); err != nil && !errors.Is(err, context.Canceled) {
		s.logger.Warn("scoring scheduled auto-apply tick failed", "error", err)
	}
}

func (s *Scheduler) nextInterval() time.Duration {
	if s.overrideInterval > 0 {
		return s.overrideInterval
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
