package modelhealth

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

type ModelHealthWatchdogSnapshot struct {
	Enabled, OpsAvailable, ProbesAvailable, Stale bool
	LastRunAt                                     *time.Time
	LastStatus, LastErrorCode                     string
	OLAPDeferredCount                             int64
	ActiveAnomalies, ZombiePlans                  int
}

type ModelHealthWatchdog struct {
	service    *Service
	enabled    func() bool
	runMu      sync.Mutex
	startOnce  sync.Once
	snap       atomic.Pointer[ModelHealthWatchdogSnapshot]
	olapDefer  atomic.Int64
	triggerCh  chan struct{}
	done       chan struct{}
	generation atomic.Uint64
	stopped    atomic.Bool
}

func NewModelHealthWatchdog(s *Service, enabled func() bool) *ModelHealthWatchdog {
	w := &ModelHealthWatchdog{service: s, enabled: enabled, triggerCh: make(chan struct{}, 1), done: make(chan struct{})}
	w.Reset()
	return w
}

func (w *ModelHealthWatchdog) Reset() {
	w.generation.Add(1)
	w.olapDefer.Store(0)
	enabled := w.service.config().EffectiveModelHealth().WatchdogEnabled && w.enabled()
	status := "idle"
	if !enabled {
		status = "disabled"
	}
	w.snap.Store(&ModelHealthWatchdogSnapshot{Enabled: enabled, LastStatus: status})
}

func (w *ModelHealthWatchdog) NotifyConfigChanged() {
	w.generation.Add(1)
	select {
	case w.triggerCh <- struct{}{}:
	default:
	}
}

func (w *ModelHealthWatchdog) Snapshot() ModelHealthWatchdogSnapshot {
	s := *w.snap.Load()
	s.LastRunAt = copyPtr(s.LastRunAt)
	return s
}

func (w *ModelHealthWatchdog) Done() <-chan struct{} { return w.done }
func (w *ModelHealthWatchdog) Start(ctx context.Context) {
	w.startOnce.Do(func() {
		go func() {
			defer close(w.done)
			defer func() { w.stopped.Store(true); w.runMu.Lock(); w.runMu.Unlock() }()
			timer := time.NewTimer(0)
			defer timer.Stop()
			var firstChange time.Time
			for {
				select {
				case <-ctx.Done():
					return
				case <-w.triggerCh:
					if firstChange.IsZero() {
						firstChange = time.Now()
					}
					timer.Reset(min(3*time.Second, time.Until(firstChange.Add(10*time.Second))))
				case <-timer.C:
					firstChange = time.Time{}
					w.run(ctx)
					timer.Reset(time.Duration(w.service.config().EffectiveModelHealth().IntervalMinutes) * time.Minute)
				}
			}
		}()
	})
}

func (w *ModelHealthWatchdog) run(ctx context.Context) {
	if !w.runMu.TryLock() {
		return
	}
	defer w.runMu.Unlock()
	if w.stopped.Load() || ctx.Err() != nil {
		return
	}
	gen := w.generation.Load()
	prev := w.snap.Load()
	next := *prev
	now := time.Now().UTC()
	s := w.service
	cfg := s.config()
	mh := cfg.EffectiveModelHealth()
	next.Enabled = mh.WatchdogEnabled && w.enabled()
	if !next.Enabled {
		w.snap.CompareAndSwap(prev, &ModelHealthWatchdogSnapshot{LastStatus: "disabled"})
		return
	}
	next.LastRunAt = &now
	next.Stale = true
	diag := s.diagnostics(now)
	if diag.OLAPMax > 1 && diag.OLAPInflight >= int64(diag.OLAPMax-1) {
		next.LastStatus, next.LastErrorCode = "deferred_olap", "olap_busy_deferred"
		next.OLAPDeferredCount = w.olapDefer.Add(1)
		w.snap.CompareAndSwap(prev, &next)
		return
	}
	policy := s.policy()
	work, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	matrix, probes, err := s.compute(work, query{recovered: true, probeAudit: true}, now.Add(-time.Duration(mh.WindowMinutes)*time.Minute), now, cfg, policy, true)
	if ctx.Err() != nil || !w.enabled() || w.generation.Load() != gen || s.config().ConfigVersion != cfg.ConfigVersion {
		return
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded) || pgCode(err) == "57014":
		next.LastStatus, next.LastErrorCode = "timeout", "query_timeout"
	case errors.Is(err, telemetry.ErrOLAPBulkheadBusy):
		next.LastStatus, next.LastErrorCode = "deferred_olap", "olap_busy_deferred"
		next.OLAPDeferredCount = w.olapDefer.Add(1)
	case errors.Is(err, scoring.ErrMicroUSDOverflow):
		next.LastStatus, next.LastErrorCode = "error", "micro_usd_overflow"
	case err != nil:
		next.LastStatus, next.LastErrorCode = "error", "query_error"
	case s.policy().Version != policy.Version:
		next.LastStatus, next.LastErrorCode = "degraded", "policy_version_changed"
	default:
		summary := matrix.Summary
		next.Stale = false
		next.OpsAvailable, next.ProbesAvailable = summary.OpsAvailable, summary.ProbesAvailable
		next.ZombiePlans = summary.ZombiePlanCount
		next.ActiveAnomalies = 0
		for _, row := range matrix.Models {
			next.ActiveAnomalies += row.AnomalyAccountCount
		}
		next.LastStatus, next.LastErrorCode = "ok", ""
		if len(summary.Warnings) > 0 {
			next.LastStatus, next.LastErrorCode = "degraded", summary.Warnings[0]
			if !next.OpsAvailable && !next.ProbesAvailable {
				next.LastErrorCode = "ops_and_probes_unavailable"
			}
		}
		signals := evaluation(now, policy.Version, mh.MinSamples, matrix, probes)
		if w.generation.Load() == gen && ctx.Err() == nil && w.snap.CompareAndSwap(prev, &next) && s.observer != nil {
			s.observer.EvaluateModelHealth(signals)
		}
		return
	}
	w.snap.CompareAndSwap(prev, &next)
}

func evaluation(now time.Time, version int64, minSamples int, m *ModelMatrixResponse, p *ModelProbesResponse) telemetry.ModelHealthEvaluation {
	e := telemetry.ModelHealthEvaluation{Now: now, PolicyVersion: version, MinSamples: minSamples, OpsAvailable: m.Summary.OpsAvailable, ProbesAvailable: m.Summary.ProbesAvailable,
		Cells: make([]telemetry.ModelHealthSignal, 0, len(m.Cells)), Plans: make([]telemetry.ModelProbeSignal, 0, len(p.Plans))}
	for _, c := range m.Cells {
		e.Cells = append(e.Cells, telemetry.ModelHealthSignal{AccountID: c.AccountID, AccountName: c.AccountName, Platform: c.Platform, Model: c.Model, GroupKeys: c.GroupKeys,
			TotalRequests: c.TotalRequests, SuccessCount: c.SuccessCount, VisibleErrorCount: c.VisibleErrorCount, RecoveredErrorCount: c.RecoveredErrorCount,
			ErrorRatePct: c.ErrorRatePct, SilentFailoverRatePct: c.SilentFailoverRatePct, TTFTSampleCount: c.TTFTSampleCount, TTFTP50Ms: c.TTFTP50Ms, TTFTP95Ms: c.TTFTP95Ms,
			Flags: c.Flags, TearingErrorGapPP: c.TearingErrorGapPP, TearingTTFTRatio: c.TearingTTFTRatio})
	}
	for _, a := range p.Plans {
		e.Plans = append(e.Plans, telemetry.ModelProbeSignal{AccountID: a.AccountID, PlanID: a.PlanID, AccountName: a.AccountName, Platform: a.Platform, Model: a.ModelID,
			GroupKeys: a.GroupKeys, Enabled: a.Enabled, ConsecutiveFailures: a.ConsecutiveFailures, Success24h: a.Success24h, Fail24h: a.Fail24h, Traffic7dSuccess: a.Traffic7dSuccess, DiagnosisCode: a.DiagnosisCode,
			BalanceInsufficient: a.DiagnosisCode == telemetry.ExemptReasonBalanceInsufficient})
	}
	return e
}
