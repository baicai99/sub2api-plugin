package modelhealth

import (
	"context"
	"errors"
	"math"
	"slices"
	"sort"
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
	bridgeSnap atomic.Pointer[BridgeSnapshotData]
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
	w.bridgeSnap.Store(&BridgeSnapshotData{LastStatus: status})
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
	priorBridge := w.bridgeSnap.Load()
	next := *prev
	now := time.Now().UTC()
	publish := func(status *ModelHealthWatchdogSnapshot, bridge *BridgeSnapshotData) bool {
		if w.generation.Load() != gen || ctx.Err() != nil || !w.snap.CompareAndSwap(prev, status) {
			return false
		}
		if bridge == nil {
			bridge = &BridgeSnapshotData{GeneratedAt: now}
		}
		bridge.LastStatus = status.LastStatus
		return w.bridgeSnap.CompareAndSwap(priorBridge, bridge)
	}
	s := w.service
	cfg := s.config()
	mh := cfg.EffectiveModelHealth()
	next.Enabled = mh.WatchdogEnabled && w.enabled()
	if !next.Enabled {
		publish(&ModelHealthWatchdogSnapshot{LastStatus: "disabled"}, nil)
		return
	}
	next.LastRunAt = &now
	next.Stale = true
	diag := s.diagnostics(now)
	if diag.OLAPMax > 1 && diag.OLAPInflight >= int64(diag.OLAPMax-1) {
		next.LastStatus, next.LastErrorCode = "deferred_olap", "olap_busy_deferred"
		next.OLAPDeferredCount = w.olapDefer.Add(1)
		publish(&next, nil)
		return
	}
	policy := s.policy()
	work, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	matrix, probes, bridge, err := s.compute(work, query{recovered: true, probeAudit: true}, now.Add(-time.Duration(mh.WindowMinutes)*time.Minute), now, cfg, policy, true)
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
		if publish(&next, bridge) && s.observer != nil {
			s.observer.EvaluateModelHealth(signals)
		}
		return
	}
	publish(&next, nil)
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

// BridgeSnapshotData and all nested maps and slices are immutable after
// publication. Readers never acquire runMu or consult the database.
type BridgeSnapshotData struct {
	GeneratedAt time.Time
	LastStatus  string
	Accounts    map[int64]BridgeAccountSignal
}
type BridgeAccountSignal struct {
	AccountID, Total24hRequests, Total24hActualCostMicro int64
	HasRevenueBasis                                      bool
	CriticalModels                                       []BridgeModelTearingCell
	Traffic7dSuccessKnown                                bool
	Traffic7dSuccessTotal                                int64
	HasZombiePlan                                        bool
	ZombieModels                                         []string
	ProbeTotal24h, ProbeFail24h                          int64
	ProbeFailRate24hPct                                  float64
}
type BridgeModelTearingCell struct {
	Model, CellStatus                string
	Requests24h                      int64
	RequestSharePct, RevenueSharePct float64
	TTFTP95Ms                        *int
	ErrorRatePct                     *float64
	Flags                            []string
}

func (w *ModelHealthWatchdog) BridgeSnapshot() BridgeSnapshotData {
	if p := w.bridgeSnap.Load(); p != nil {
		return *p
	}
	return BridgeSnapshotData{LastStatus: "idle"}
}

func projectBridge(now time.Time, cells []AccountModelCell, plans []ProbePlanAuditItem, traffic map[int64]int64) *BridgeSnapshotData {
	accounts := make(map[int64]BridgeAccountSignal)
	for _, c := range cells {
		a := accounts[c.AccountID]
		a.AccountID = c.AccountID
		a.Total24hRequests += c.TotalRequests
		if c.ActualCost != nil && *c.ActualCost > 0 {
			if int64(*c.ActualCost) > math.MaxInt64-a.Total24hActualCostMicro {
				return &BridgeSnapshotData{GeneratedAt: now, LastStatus: "error"}
			}
			a.Total24hActualCostMicro += int64(*c.ActualCost)
			a.HasRevenueBasis = true
		}
		accounts[c.AccountID] = a
	}
	for _, c := range cells {
		if c.CellStatus != "critical" {
			continue
		}
		a := accounts[c.AccountID]
		m := BridgeModelTearingCell{Model: c.Model, CellStatus: c.CellStatus, Requests24h: c.TotalRequests, TTFTP95Ms: copyPtr(c.TTFTP95Ms), ErrorRatePct: copyPtr(c.ErrorRatePct), Flags: slices.Clone(c.Flags)}
		if a.Total24hRequests > 0 {
			m.RequestSharePct = 100 * float64(c.TotalRequests) / float64(a.Total24hRequests)
		}
		if a.HasRevenueBasis && c.ActualCost != nil && *c.ActualCost > 0 {
			m.RevenueSharePct = 100 * float64(*c.ActualCost) / float64(a.Total24hActualCostMicro)
		}
		a.CriticalModels = append(a.CriticalModels, m)
		accounts[c.AccountID] = a
	}
	for _, p := range plans {
		if !p.Enabled {
			continue
		}
		a := accounts[p.AccountID]
		a.AccountID = p.AccountID
		a.ProbeTotal24h += p.Total24h
		a.ProbeFail24h += p.Fail24h
		if p.Status == "zombie" {
			a.HasZombiePlan = true
			a.ZombieModels = append(a.ZombieModels, p.ModelID)
		}
		accounts[p.AccountID] = a
	}
	for id, a := range accounts {
		a.Traffic7dSuccessTotal, a.Traffic7dSuccessKnown = traffic[id]
		if a.ProbeTotal24h > 0 {
			a.ProbeFailRate24hPct = 100 * float64(a.ProbeFail24h) / float64(a.ProbeTotal24h)
		}
		slices.Sort(a.ZombieModels)
		a.ZombieModels = slices.Compact(a.ZombieModels)
		sort.Slice(a.CriticalModels, func(i, j int) bool {
			l, r := a.CriticalModels[i], a.CriticalModels[j]
			if l.RevenueSharePct != r.RevenueSharePct {
				return l.RevenueSharePct > r.RevenueSharePct
			}
			if l.RequestSharePct != r.RequestSharePct {
				return l.RequestSharePct > r.RequestSharePct
			}
			return l.Model < r.Model
		})
		accounts[id] = a
	}
	return &BridgeSnapshotData{GeneratedAt: now, Accounts: accounts, LastStatus: "ok"}
}
