package modelhealth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

type AlertObserver interface {
	FinOpsPolicy() telemetry.FinOpsPolicySnapshot
	EvaluateModelHealth(telemetry.ModelHealthEvaluation)
}

type Service struct {
	source      source
	config      func() telemetry.AccountQualityConfig
	observer    AlertObserver
	diagnostics func(time.Time) telemetry.DBDiagnostics
	matrices    *telemetry.TTLCache[*ModelMatrixResponse]
	probes      *telemetry.TTLCache[*ModelProbesResponse]
	refreshes   *telemetry.TTLCache[time.Time]
	flights     singleflight.Group
	mu          sync.Mutex
	active      sync.WaitGroup
	lifetime    context.Context
	cancel      context.CancelFunc
}

func NewService(groups *scoring.PostgresFeatureRepo, store *telemetry.ConfigStore, db *telemetry.PGBulkhead, observer AlertObserver) *Service {
	r := &repository{groups: groups, db: db, settings: telemetry.NewTTLCache[bool](1)}
	r.read = r.readTx
	lifetime, cancel := context.WithCancel(context.Background())
	return &Service{source: r, config: store.Get, observer: observer, diagnostics: db.Diagnostics,
		matrices:  telemetry.NewTTLCache[*ModelMatrixResponse](128),
		probes:    telemetry.NewTTLCache[*ModelProbesResponse](64),
		refreshes: telemetry.NewTTLCache[time.Time](256),
		lifetime:  lifetime, cancel: cancel}
}

func (s *Service) InvalidateCache() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.matrices.Clear()
	s.probes.Clear()
	s.refreshes.Clear()
}

// Shutdown cancels and drains detached cache fills before closing the pool.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.active.Wait(); close(done) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

func (s *Service) policy() telemetry.FinOpsPolicySnapshot {
	if s.observer != nil {
		return s.observer.FinOpsPolicy()
	}
	return telemetry.FinOpsPolicySnapshot{MinLossUSD: 2}
}

func cacheKey(scope string, q query, cfg telemetry.AccountQualityConfig, p telemetry.FinOpsPolicySnapshot) string {
	settings, _ := json.Marshal([]any{cfg.Thresholds, cfg.EffectiveModelHealth(), cfg.EffectiveScoring().Reliability.EffectiveExemptNonUpstream(), cfg.EffectiveFinOps().Guardrail, p.Version, p.MinLossUSD})
	hash := sha256.Sum256(settings)
	return fmt.Sprintf("%s|w=%s|rec=%t|g=%s|p=%s|cv=%d|ph=%x", scope, q.window, q.recovered, q.group, q.platform, cfg.ConfigVersion, hash[:6])
}

func (s *Service) compute(ctx context.Context, q query, start, end time.Time, cfg telemetry.AccountQualityConfig, policy telemetry.FinOpsPolicySnapshot, background bool) (*ModelMatrixResponse, *ModelProbesResponse, *BridgeSnapshotData, error) {
	d, err := s.source.load(ctx, q, start, end, cfg.EffectiveScoring().Reliability.EffectiveExemptNonUpstream(), background)
	if err != nil {
		return nil, nil, nil, err
	}
	matrix, probes, err := buildMatrix(d, q, cfg, policy.MinLossUSD)
	if err != nil {
		return nil, nil, nil, err
	}
	matrix.Window, matrix.WindowStart, matrix.WindowEnd = q.window, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339)
	matrix.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	probes.Window, probes.WindowStart, probes.WindowEnd, probes.GeneratedAt = q.window, matrix.WindowStart, matrix.WindowEnd, matrix.GeneratedAt
	var bridge *BridgeSnapshotData
	if background {
		daily := matrix
		var traffic map[int64]int64
		if d.bridge != nil {
			d.usage, d.faults, d.plans = d.bridge.usage, d.bridge.faults, nil
			traffic = d.bridge.traffic
			daily, _, err = buildMatrix(d, q, cfg, policy.MinLossUSD)
			if err != nil {
				return nil, nil, nil, err
			}
		}
		bridge = projectBridge(end, daily.Cells, probes.Plans, traffic)
		if bridge.LastStatus == "error" {
			return nil, nil, nil, scoring.ErrMicroUSDOverflow
		}
	}
	return &matrix, &probes, bridge, nil
}

var windows = map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}

type cached[T any] struct {
	value *T
	hit   bool
	retry int
}

func lookup[T any](s *Service, cache *telemetry.TTLCache[*T], key string, refresh bool) cached[T] {
	if v, ok := cache.Get(key); ok {
		if !refresh {
			return cached[T]{value: v, hit: true}
		}
		if t, recent := s.refreshes.Get(key); recent {
			return cached[T]{v, true, max(1, min(15, int(math.Ceil(time.Until(t.Add(15*time.Second)).Seconds()))))}
		}
	}
	return cached[T]{}
}

// Matrix and probe snapshots have independent caches. A shared work
// deadline lets one caller cancel without cancelling other waiters.
func fetch[T any](ctx context.Context, s *Service, cache *telemetry.TTLCache[*T], scope string, q query, cfg telemetry.AccountQualityConfig, selectResult func(*ModelMatrixResponse, *ModelProbesResponse) *T) (cached[T], error) {
	policy := s.policy()
	key := cacheKey(scope, q, cfg, policy)
	s.mu.Lock()
	gen, refreshGen := cache.Gen(), s.refreshes.Gen()
	s.mu.Unlock()
	if found := lookup(s, cache, key, q.refresh); found.hit {
		return found, nil
	}
	kind := "normal"
	if q.refresh {
		kind = "refresh"
	}
	ch := s.flights.DoChan(fmt.Sprintf("%d:%s:%s", gen, kind, key), func() (any, error) {
		s.mu.Lock()
		if s.lifetime.Err() != nil {
			s.mu.Unlock()
			return nil, context.Canceled
		}
		s.active.Add(1)
		s.mu.Unlock()
		defer s.active.Done()
		if found := lookup(s, cache, key, q.refresh); found.hit {
			return found, nil
		}
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
		defer cancel()
		stop := context.AfterFunc(s.lifetime, cancel)
		defer stop()
		now := time.Now().UTC()
		matrix, probes, _, err := s.compute(work, q, now.Add(-windows[q.window]), now, cfg, policy, false)
		if err != nil {
			return nil, err
		}
		if err := work.Err(); err != nil {
			return nil, err
		}
		ttl := 30 * time.Second
		if windows[q.window] >= 24*time.Hour {
			ttl = time.Minute
		}
		v := selectResult(matrix, probes)
		// A cold normal fill may finish after a refresh for the same key.
		// Never overwrite that newer operator-requested snapshot.
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, fresh := s.refreshes.Get(key); !q.refresh && fresh {
			if latest, ok := cache.Get(key); ok {
				return cached[T]{value: latest, hit: true}, nil
			}
		}
		if cache.SetIfGen(key, v, ttl, gen) && q.refresh {
			s.refreshes.SetIfGen(key, time.Now(), 15*time.Second, refreshGen)
		}
		return cached[T]{value: v}, nil
	})
	select {
	case <-ctx.Done():
		return cached[T]{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return cached[T]{}, res.Err
		}
		return res.Val.(cached[T]), nil
	}
}

func (s *Service) matrix(ctx context.Context, q query, cfg telemetry.AccountQualityConfig) (*ModelMatrixResponse, error) {
	result, err := fetch(ctx, s, s.matrices, "matrix", q, cfg, func(m *ModelMatrixResponse, _ *ModelProbesResponse) *ModelMatrixResponse { return m })
	if err != nil {
		return nil, err
	}
	r := *result.value
	r.CacheHit, r.Throttled, r.RetryAfterSeconds = result.hit, result.retry > 0, result.retry
	r.Filters = ModelMatrixFilters{GroupKey: q.group, Platform: q.platform, OnlyAnomalies: q.anomalies, Model: q.model}
	if q.account > 0 {
		r.Filters.AccountID = &q.account
	}
	r.Summary = cloneSummary(r.Summary)
	r.Cells = make([]AccountModelCell, 0, min(len(result.value.Cells), maxCells))
	selected := map[string]bool{}
	for i := range result.value.Cells {
		c := &result.value.Cells[i]
		if q.model != "" && c.Model != q.model || q.account != 0 && c.AccountID != q.account || q.anomalies && severity(c) < 2 {
			continue
		}
		selected[c.Model] = true
		if len(r.Cells) == maxCells {
			r.Summary.Truncated = true
			continue
		}
		r.Cells = append(r.Cells, cloneCell(*c))
	}
	r.Summary.ReturnedCells = len(r.Cells)
	r.Models = make([]ModelAggregateRow, 0, len(result.value.Models))
	for _, a := range result.value.Models {
		if selected[a.Model] {
			r.Models = append(r.Models, cloneAggregate(a))
		}
	}
	return &r, nil
}

func (s *Service) probeReport(ctx context.Context, q query, cfg telemetry.AccountQualityConfig) (*ModelProbesResponse, error) {
	result, err := fetch(ctx, s, s.probes, "probes", q, cfg, func(_ *ModelMatrixResponse, p *ModelProbesResponse) *ModelProbesResponse { return p })
	if err != nil {
		return nil, err
	}
	r := *result.value
	r.CacheHit, r.Throttled, r.RetryAfterSeconds = result.hit, result.retry > 0, result.retry
	r.Warnings = slices.Clone(r.Warnings)
	r.CoverageSummary = cloneCoverage(r.CoverageSummary)
	r.Plans = slices.Clone(r.Plans)
	for i, p := range r.Plans {
		r.Plans[i] = clonePlan(p)
	}
	r.UncoveredModels = slices.Clone(r.UncoveredModels)
	for i, u := range r.UncoveredModels {
		u = cloneUncovered(u)
		for j, a := range u.RecommendedAccounts {
			u.RecommendedAccounts[j] = cloneRecommendation(a)
		}
		r.UncoveredModels[i] = u
	}
	return &r, nil
}

// Return independent snapshots: nested money, percentile pointers and group
// slices must never allow a consumer to mutate a concurrent cached response.
func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneSummary(x ModelMatrixSummary) ModelMatrixSummary {
	x.ProbeCoveragePct = copyPtr(x.ProbeCoveragePct)
	x.UncoveredRevenuePct = copyPtr(x.UncoveredRevenuePct)
	x.UncoveredRequestPct = copyPtr(x.UncoveredRequestPct)
	x.Warnings = slices.Clone(x.Warnings)
	return x
}

func cloneCell(x AccountModelCell) AccountModelCell {
	x.GroupIDs = slices.Clone(x.GroupIDs)
	x.GroupKeys = slices.Clone(x.GroupKeys)
	x.GroupNames = slices.Clone(x.GroupNames)
	x.Flags = slices.Clone(x.Flags)
	x.ErrorRatePct = copyPtr(x.ErrorRatePct)
	x.VisibleErrorRatePct = copyPtr(x.VisibleErrorRatePct)
	x.SilentFailoverRatePct = copyPtr(x.SilentFailoverRatePct)
	x.TopErrorStatus = copyPtr(x.TopErrorStatus)
	x.TTFTAvgMs = copyPtr(x.TTFTAvgMs)
	x.TTFTP50Ms = copyPtr(x.TTFTP50Ms)
	x.TTFTP95Ms = copyPtr(x.TTFTP95Ms)
	x.TPSEffective = copyPtr(x.TPSEffective)
	x.CacheHitRatePct = copyPtr(x.CacheHitRatePct)
	x.SiblingBestErrorRatePct = copyPtr(x.SiblingBestErrorRatePct)
	x.TearingErrorGapPP = copyPtr(x.TearingErrorGapPP)
	x.SiblingBestTTFTP95Ms = copyPtr(x.SiblingBestTTFTP95Ms)
	x.TearingTTFTRatio = copyPtr(x.TearingTTFTRatio)
	x.ModelPoolTTFTP50Ms = copyPtr(x.ModelPoolTTFTP50Ms)
	x.ActualCost = copyPtr(x.ActualCost)
	x.AccountCost = copyPtr(x.AccountCost)
	x.GrossMargin = copyPtr(x.GrossMargin)
	x.GrossMarginPct = copyPtr(x.GrossMarginPct)
	x.Probe = cloneProbe(x.Probe)
	return x
}

func cloneAggregate(x ModelAggregateRow) ModelAggregateRow {
	x.Platforms = slices.Clone(x.Platforms)
	x.ErrorRatePct = copyPtr(x.ErrorRatePct)
	x.VisibleErrorRatePct = copyPtr(x.VisibleErrorRatePct)
	x.TTFTAvgMs = copyPtr(x.TTFTAvgMs)
	x.TTFTP50Ms = copyPtr(x.TTFTP50Ms)
	x.TTFTP95Ms = copyPtr(x.TTFTP95Ms)
	x.TPSEffective = copyPtr(x.TPSEffective)
	x.CacheHitRatePct = copyPtr(x.CacheHitRatePct)
	x.ActualCost = copyPtr(x.ActualCost)
	x.AccountCost = copyPtr(x.AccountCost)
	x.GrossMargin = copyPtr(x.GrossMargin)
	x.GrossMarginPct = copyPtr(x.GrossMarginPct)
	x.RevenueSharePct = copyPtr(x.RevenueSharePct)
	x.RequestSharePct = copyPtr(x.RequestSharePct)
	return x
}

func cloneCoverage(x ProbeCoverageSummary) ProbeCoverageSummary {
	x.RequestCoveragePct = copyPtr(x.RequestCoveragePct)
	x.RevenueCoveragePct = copyPtr(x.RevenueCoveragePct)
	x.UncoveredRevenuePct = copyPtr(x.UncoveredRevenuePct)
	x.UncoveredRequestPct = copyPtr(x.UncoveredRequestPct)
	return x
}

func clonePlan(x ProbePlanAuditItem) ProbePlanAuditItem {
	x.GroupKeys = slices.Clone(x.GroupKeys)
	x.GroupNames = slices.Clone(x.GroupNames)
	x.LatestLatencyMs = copyPtr(x.LatestLatencyMs)
	x.LastRunAt = copyPtr(x.LastRunAt)
	x.LastFailureAt = copyPtr(x.LastFailureAt)
	return x
}

func cloneUncovered(x UncoveredModelItem) UncoveredModelItem {
	x.Platforms = slices.Clone(x.Platforms)
	x.RequestSharePct = copyPtr(x.RequestSharePct)
	x.ActualCost = copyPtr(x.ActualCost)
	x.RevenueSharePct = copyPtr(x.RevenueSharePct)
	x.RecommendedAccounts = slices.Clone(x.RecommendedAccounts)
	return x
}

func cloneRecommendation(x RecommendedAccountRef) RecommendedAccountRef {
	x.GroupKeys = slices.Clone(x.GroupKeys)
	x.GroupNames = slices.Clone(x.GroupNames)
	return x
}

func cloneProbe(x CellProbeSummary) CellProbeSummary {
	x.PlanID = copyPtr(x.PlanID)
	x.Enabled = copyPtr(x.Enabled)
	x.LatestLatencyMs = copyPtr(x.LatestLatencyMs)
	x.LastRunAt = copyPtr(x.LastRunAt)
	return x
}
