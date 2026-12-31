package scoring

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
	"sub2api-plugin-host/internal/redact"
	"sub2api-plugin-host/internal/telemetry"
)

type FinOpsWatchdogSnapshot struct {
	Enabled           bool                    `json:"enabled"`
	Capability        string                  `json:"capability"`
	CostBasis         string                  `json:"cost_basis"`
	CostFormula       string                  `json:"cost_formula"`
	Timezone          string                  `json:"timezone"`
	DayKey            string                  `json:"day_key"`
	IntervalMinutes   int                     `json:"interval_minutes"`
	WindowMinutes     int                     `json:"window_minutes"`
	LastRunAt         *time.Time              `json:"last_run_at"`
	NextRunAt         time.Time               `json:"next_run_at"`
	LastStatus        string                  `json:"last_status"`
	Stale             bool                    `json:"stale"`
	CacheHit          bool                    `json:"cache_hit"`
	Throttled         bool                    `json:"throttled"`
	OLAPDeferred      bool                    `json:"olap_deferred"`
	OLAPDeferredCount int64                   `json:"olap_deferred_count"`
	OverflowDegraded  bool                    `json:"overflow_degraded"`
	DegradedReason    string                  `json:"degraded_reason"`
	SuspendedRules    []string                `json:"suspended_rules"`
	PoolSummary       map[string]any          `json:"pool_summary"`
	ActiveAnomalies   []FinOpsWatchdogAnomaly `json:"active_anomalies"`
}
type FinOpsWatchdogAnomaly struct {
	EventType         string               `json:"event_type"`
	EntityScope       string               `json:"entity_scope"`
	EntityKey         string               `json:"entity_key"`
	EntityName        string               `json:"entity_name"`
	AccountID         int64                `json:"account_id"`
	Platform          string               `json:"platform"`
	GroupKeys         []string             `json:"group_keys"`
	GroupKey          string               `json:"group_key"`
	Severity          string               `json:"severity"`
	State             string               `json:"state"`
	Summary           string               `json:"summary"`
	Metrics           FinOpsAnomalyMetrics `json:"metrics"`
	RecommendedAction string               `json:"recommended_action"`
	FirstDetectedAt   *time.Time           `json:"first_detected_at"`
	amount            MicroUSD
}
type FinOpsAlertObserver interface {
	FinOpsPolicy() telemetry.FinOpsPolicySnapshot
	EvaluateFinOpsSnapshot(FinOpsAlertSnapshot) map[string]telemetry.FinOpsState
}
type watchdogSource interface {
	QueryFinOpsWatchdogSnapshot(context.Context, time.Time, time.Time, int) (watchdogData, error)
}
type FinOpsWatchdog struct {
	repo        watchdogSource
	config      func() telemetry.AccountQualityConfig
	enabled     func() bool
	diagnostics func(time.Time) telemetry.DBDiagnostics
	observer    FinOpsAlertObserver
	runMu       sync.Mutex
	snap        atomic.Pointer[FinOpsWatchdogSnapshot]
	refresh     singleflight.Group
	triggerCh   chan struct{}
	done        chan struct{}
	generation  atomic.Uint64
	stopped     atomic.Bool
}

func NewFinOpsWatchdog(repo watchdogSource, store *telemetry.ConfigStore, bh *telemetry.PGBulkhead, enabled func() bool, observer FinOpsAlertObserver) *FinOpsWatchdog {
	w := &FinOpsWatchdog{repo: repo, config: store.Get, enabled: enabled, diagnostics: bh.Diagnostics, observer: observer, triggerCh: make(chan struct{}, 1), done: make(chan struct{})}
	w.Reset()
	return w
}
func (w *FinOpsWatchdog) Reset() {
	w.generation.Add(1)
	wc := w.config().EffectiveFinOps().Watchdog
	status := "idle"
	if !wc.Enabled {
		status = "disabled"
	}
	w.snap.Store(&FinOpsWatchdogSnapshot{Enabled: wc.Enabled, IntervalMinutes: wc.IntervalMinutes, WindowMinutes: wc.WindowMinutes, Capability: "full", LastStatus: status, ActiveAnomalies: []FinOpsWatchdogAnomaly{}, SuspendedRules: []string{}, PoolSummary: map[string]any{}})
}
func (w *FinOpsWatchdog) NotifyConfigChanged() {
	select {
	case w.triggerCh <- struct{}{}:
	default:
	}
}
func (w *FinOpsWatchdog) Done() <-chan struct{} { return w.done }
func (w *FinOpsWatchdog) Start(ctx context.Context) {
	go func() {
		defer close(w.done)
		defer func() { w.stopped.Store(true); w.runMu.Lock(); w.runMu.Unlock() }()
		timer := time.NewTimer(0)
		defer timer.Stop()
		var lastChange time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.triggerCh:
				timer.Reset(max(3*time.Second, time.Until(lastChange.Add(10*time.Second))))
			case <-timer.C:
				lastChange = time.Now()
				w.run(ctx, false)
				timer.Reset(time.Duration(w.config().EffectiveFinOps().Watchdog.IntervalMinutes) * time.Minute)
			}
		}
	}()
}

// Published snapshots and their nested maps are immutable.
func (w *FinOpsWatchdog) Snapshot() FinOpsWatchdogSnapshot {
	s := *w.snap.Load()
	s.CacheHit = true
	return s
}
func (w *FinOpsWatchdog) Refresh(ctx context.Context) FinOpsWatchdogSnapshot {
	ch := w.refresh.DoChan("refresh", func() (any, error) { return w.run(context.WithoutCancel(ctx), true), nil })
	select {
	case <-ctx.Done():
		return w.Snapshot()
	case res := <-ch:
		return res.Val.(FinOpsWatchdogSnapshot)
	}
}
func (w *FinOpsWatchdog) run(ctx context.Context, manual bool) FinOpsWatchdogSnapshot {
	if !w.runMu.TryLock() {
		return w.Snapshot()
	}
	defer w.runMu.Unlock()
	if w.stopped.Load() || ctx.Err() != nil {
		return w.Snapshot()
	}
	generation := w.generation.Load()
	prev := w.snap.Load()
	s := *prev
	cfg := w.config()
	fc := cfg.EffectiveFinOps()
	wc := fc.Watchdog
	now := time.Now().UTC().Truncate(time.Second)
	publish := func() FinOpsWatchdogSnapshot {
		if generation != w.generation.Load() || !w.snap.CompareAndSwap(prev, &s) {
			return w.Snapshot()
		}
		return s
	}
	s.Enabled = wc.Enabled && w.enabled()
	s.IntervalMinutes = wc.IntervalMinutes
	s.WindowMinutes = wc.WindowMinutes
	s.NextRunAt = now.Add(time.Duration(wc.IntervalMinutes) * time.Minute)
	if !s.Enabled {
		s.LastStatus = "disabled"
		s.Stale = false
		s.ActiveAnomalies = []FinOpsWatchdogAnomaly{}
		s.PoolSummary = map[string]any{}
		return publish()
	}
	if manual && s.LastRunAt != nil && time.Since(*s.LastRunAt) < 15*time.Second {
		s = w.Snapshot()
		s.Throttled = true
		return s
	}
	s.Stale = true
	s.CacheHit = true
	s.OLAPDeferred = false
	diag := w.diagnostics(now)
	if diag.OLAPMax > 1 && diag.OLAPInflight >= int64(diag.OLAPMax-1) {
		s.OLAPDeferred = true
		s.OLAPDeferredCount++
		s.LastStatus = "deferred_olap"
		s.DegradedReason = "olap_busy_deferred"
		return publish()
	}
	tz := resolveReportTimezone("", cfg.EffectiveScoring().Daily.DefaultTimezone)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
		tz = "UTC"
	}
	y, m, day := now.In(loc).Date()
	today := time.Date(y, m, day, 0, 0, 0, 0, loc)
	work, cancel := context.WithTimeout(telemetry.WithPGClass(ctx, telemetry.PGClassOLAP), 10*time.Second)
	defer cancel()
	data, err := w.repo.QueryFinOpsWatchdogSnapshot(work, now, today.UTC(), wc.WindowMinutes)
	if err != nil || work.Err() != nil {
		s.LastStatus = "error"
		s.DegradedReason = "query_error"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(work.Err(), context.DeadlineExceeded) || pgErrorCode(err) == "57014" {
			s.LastStatus = "timeout"
			s.DegradedReason = "query_timeout"
		}
		return publish()
	}
	if generation != w.generation.Load() || !w.enabled() || cfg.ConfigVersion != w.config().ConfigVersion {
		return w.Snapshot()
	}
	s.DayKey = today.Format("2006-01-02")
	s.Timezone = tz
	s.LastRunAt = &now
	s.CacheHit = false
	s.Stale = false
	s.Capability = finopsCapabilityFromLevel(data.Level)
	s.CostFormula = finopsCostFormulaFromLevel(data.Level)
	s.LastStatus = "ok"
	s.CostBasis = "account_cost"
	s.DegradedReason = ""
	s.SuspendedRules = []string{}
	s.OverflowDegraded = false
	if s.Capability != "full" {
		s.LastStatus = "degraded"
		s.CostBasis = "actual_cost"
		s.DegradedReason = "schema_" + s.Capability
		s.SuspendedRules = []string{marginEvent}
		if s.Capability == "unavailable" {
			s.CostBasis = ""
			s.SuspendedRules = append(s.SuspendedRules, spikeEvent)
		}
	}
	d := detector{fc, w.observer.FinOpsPolicy(), &s}
	if !d.evaluate(data.Rows, w.observer) {
		// A concurrent policy update invalidated the observation. Keep the previous evidence.
		return w.Snapshot()
	}
	return publish()
}

func (d detector) evaluate(rows []watchdogRow, observer FinOpsAlertObserver) bool {
	s := d.snapshot
	batch := FinOpsAlertSnapshot{ObservedAt: *s.LastRunAt, Capability: s.Capability, PolicyVersion: d.policy.Version, Preserve: map[string]bool{}}
	index := make(map[string]watchdogRow, len(rows))
	pool := map[string]any{"has_sufficient_samples": false}
	for _, r := range rows {
		recent, ok := safeMargin(r.Recent)
		today, valid := safeMargin(r.Today)
		if r.Overflow || !ok || !valid {
			batch.Preserve[r.Key] = true
			s.OverflowDegraded = true
			s.LastStatus = "degraded"
			s.DegradedReason = "micro_usd_overflow"
			continue
		}
		r.Name = redact.Credentials(r.Name)
		if strings.Contains(r.Name, "://") {
			r.Name = r.Key
		}
		if len([]rune(r.Name)) > 120 {
			r.Name = string([]rune(r.Name)[:120])
		}
		index[r.Key] = r
		if r.Scope == "pool" {
			pool["today_requests"] = r.TodayRequests
			pool["recent_requests"] = r.Requests
			pool["baseline_active_hours"] = r.Hours
			pool["has_sufficient_samples"] = r.Requests >= int64(d.policy.MinRequests) && r.Hours >= d.policy.MinActiveHours
			if s.Capability != "unavailable" {
				pool["today_actual_cost"] = r.Today.Actual
				pool["recent_actual_cost"] = r.Recent.Actual
			}
			if s.Capability == "full" {
				pool["today_account_cost"] = r.Today.Account
				pool["recent_account_cost"] = r.Recent.Account
				pool["today_gross_margin"] = today
				pool["recent_gross_margin"] = recent
				pool["today_gross_margin_pct"] = ComputeMarginPct(&r.Today.Actual, &r.Today.Account)
				pool["recent_gross_margin_pct"] = ComputeMarginPct(&r.Recent.Actual, &r.Recent.Account)
			}
		}
		if s.Capability == "full" {
			batch.Signals = append(batch.Signals, d.margin(r, recent, today))
		}
		if s.Capability != "unavailable" {
			b := d.burn(r)
			batch.Signals = append(batch.Signals, b)
			if r.Scope == "pool" {
				for _, k := range []string{"burn_1h_cost", "baseline_hourly_avg_cost", "daily_budget_usd"} {
					pool[k] = b.Details[k]
				}
				pool["burn_spike_ratio"] = b.Details["spike_ratio"]
				pool["daily_budget_used_pct"] = b.Details["budget_used_pct"]
			}
		}
		if r.Scope != "pool" {
			batch.Signals = append(batch.Signals, d.cache(r))
		}
	}
	states := observer.EvaluateFinOpsSnapshot(batch)
	if len(batch.Signals) > 0 && len(states) == 0 {
		return false
	}
	active := []FinOpsWatchdogAnomaly{}
	for _, a := range s.ActiveAnomalies {
		if batch.Preserve[a.EntityKey] {
			active = append(active, a)
			s.Stale = true
		}
	}
	pending := 0
	for _, v := range batch.Signals {
		st := states[v.EventType+":"+v.EntityKey]
		if st.Pending {
			pending++
		}
		if !st.Firing {
			continue
		}
		r := index[v.EntityKey]
		action := "intervene_account"
		if r.Scope == "group" {
			action = "review_group_policy"
		} else if r.Scope == "pool" {
			action = "review_pool_pricing"
		}
		a := FinOpsWatchdogAnomaly{EventType: v.EventType,
			EntityScope:       r.Scope,
			EntityKey:         r.Key,
			EntityName:        r.Name,
			Platform:          r.Platform,
			AccountID:         r.AccountID,
			GroupKeys:         r.GroupKeys,
			GroupKey:          r.GroupKey,
			Severity:          st.Severity,
			State:             "active",
			Summary:           v.Summary,
			Metrics:           v.Details,
			RecommendedAction: action,
			FirstDetectedAt:   st.FirstFiredAt,
		}
		if st.ObservingStale {
			a.State = "observing"
		}
		a.amount = anomalyAmount(v)
		active = append(active, a)
	}
	sort.SliceStable(active, func(i, j int) bool {
		a, b := active[i], active[j]
		if a.Severity != b.Severity {
			return severityOrder(a.Severity) > severityOrder(b.Severity)
		}
		if a.amount != b.amount {
			return a.amount > b.amount
		}
		return a.EntityKey < b.EntityKey
	})
	critical := 0
	for _, a := range active {
		if a.Severity == "critical" {
			critical++
		}
	}
	pool["pending_confirm_count"] = pending
	pool["critical_anomaly_count"] = critical
	pool["active_anomaly_count"] = len(active)
	if pool["has_sufficient_samples"] == false && s.DegradedReason == "" {
		s.DegradedReason = "insufficient_samples"
	}
	s.PoolSummary = pool
	s.ActiveAnomalies = active
	return true
}
func severityOrder(v string) int {
	switch v {
	case "critical":
		return 3
	case "high":
		return 2
	case "warning":
		return 1
	}
	return 0
}
