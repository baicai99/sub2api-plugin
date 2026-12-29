package telemetry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
)

var (
	ErrAccountNotFound = errors.New("account not found")
	ErrInvalidArgument = errors.New("invalid argument")
	ErrInvalidJSON     = errors.New("invalid json")
)

const (
	defaultBatchSingleflightTimeout  = 10 * time.Second
	defaultDetailSingleflightTimeout = 15 * time.Second
	defaultDetailCacheTTL            = 20 * time.Second
	detailMaxConcurrentQueries       = 4
)

// Service orchestrates read-only telemetry aggregation, caching, singleflight, and config.
type Service struct {
	repo            Repository
	configStore     *ConfigStore
	batchCache      *TTLCache[*BatchMetricsResponse]
	detailCache     *TTLCache[*AccountDetailResponse]
	sfGroup         singleflight.Group
	detailSFGroup   singleflight.Group
	nowFunc         func() time.Time
	batchSFTimeout  time.Duration
	detailSFTimeout time.Duration
	detailCacheTTL  time.Duration

	hookMu          sync.RWMutex
	scoreEnricher   ScoreEnricher
	onConfigChanged func()
}

// NewService creates the account-quality telemetry service.
func NewService(repo Repository, configStore *ConfigStore) *Service {
	return &Service{
		repo:            repo,
		configStore:     configStore,
		batchCache:      NewTTLCache[*BatchMetricsResponse](512),
		detailCache:     NewTTLCache[*AccountDetailResponse](256),
		nowFunc:         func() time.Time { return time.Now().UTC() },
		batchSFTimeout:  defaultBatchSingleflightTimeout,
		detailSFTimeout: defaultDetailSingleflightTimeout,
		detailCacheTTL:  defaultDetailCacheTTL,
	}
}

func (s *Service) effectiveBatchSFTimeout() time.Duration {
	if s.batchSFTimeout > 0 {
		return s.batchSFTimeout
	}
	return defaultBatchSingleflightTimeout
}

func (s *Service) effectiveDetailSFTimeout() time.Duration {
	if s.detailSFTimeout > 0 {
		return s.detailSFTimeout
	}
	return defaultDetailSingleflightTimeout
}

func (s *Service) effectiveDetailCacheTTL() time.Duration {
	if s.detailCacheTTL > 0 {
		return s.detailCacheTTL
	}
	return defaultDetailCacheTTL
}

func (s *Service) clearCaches() {
	s.batchCache.Clear()
	s.detailCache.Clear()
}

// SetScoreEnricher attaches an optional fail-open dynamic score enricher.
func (s *Service) SetScoreEnricher(e ScoreEnricher) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.scoreEnricher = e
}

// SetOnConfigChanged registers an optional hook invoked whenever configuration changes or reloads.
func (s *Service) SetOnConfigChanged(fn func()) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.onConfigChanged = fn
}

// InvalidateCache clears the telemetry batch and detail response caches (e.g., after priority sync).
func (s *Service) InvalidateCache() {
	s.clearCaches()
}

func (s *Service) getScoreEnricher() ScoreEnricher {
	s.hookMu.RLock()
	defer s.hookMu.RUnlock()
	return s.scoreEnricher
}

func (s *Service) notifyConfigChanged() {
	s.hookMu.RLock()
	fn := s.onConfigChanged
	s.hookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// GetConfig returns the current account-quality configuration.
func (s *Service) GetConfig() AccountQualityConfig {
	return s.configStore.Get()
}

// UpdateConfig validates, persists, and clears cached responses so new thresholds take effect immediately.
// Validation errors wrap ErrInvalidArgument; storage/IO errors propagate unwrapped.
func (s *Service) UpdateConfig(cfg AccountQualityConfig) (AccountQualityConfig, error) {
	if err := s.configStore.Save(cfg); err != nil {
		return AccountQualityConfig{}, err
	}
	s.clearCaches()
	s.notifyConfigChanged()
	return s.configStore.Get(), nil
}

// UpdateConfigJSON atomically merges raw JSON config updates onto the latest committed config
// strictly inside ConfigStore.mu, eliminating lock-free RMW races with RollbackScheduling or Pin.
func (s *Service) UpdateConfigJSON(rawBody []byte) (AccountQualityConfig, error) {
	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return AccountQualityConfig{}, fmt.Errorf("%w: empty or null JSON body", ErrInvalidJSON)
	}
	saved, err := s.configStore.UpdateE(func(cfg *AccountQualityConfig) error {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(cfg); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
		}
		if dec.More() {
			return fmt.Errorf("%w: unexpected trailing JSON data", ErrInvalidJSON)
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			return fmt.Errorf("%w: unexpected trailing JSON token", ErrInvalidJSON)
		}
		return nil
	})
	if err != nil {
		return AccountQualityConfig{}, err
	}
	s.clearCaches()
	s.notifyConfigChanged()
	return saved, nil
}

// ReloadConfig reloads persisted config (called when plugin config is purged on uninstall).
func (s *Service) ReloadConfig() {
	_ = s.configStore.Reload()
	s.clearCaches()
	s.notifyConfigChanged()
}

// GetBatchMetrics computes or serves cached per-account metrics for up to 200 accounts.
func (s *Service) GetBatchMetrics(ctx context.Context, req BatchMetricsRequest) (*BatchMetricsResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	gen := s.batchCache.Gen()
	cfg := s.configStore.Get()

	windowName := strings.TrimSpace(req.Window)
	if windowName == "" {
		windowName = cfg.DefaultWindow
	}
	spec, err := ParseWindow(windowName)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}

	includeRecovered := cfg.IncludeRecoveredFailovers
	if req.IncludeRecoveredFailovers != nil {
		includeRecovered = *req.IncludeRecoveredFailovers
	}

	accountIDs := normalizeAccountIDs(req.AccountIDs)
	if len(accountIDs) > MaxBatchAccountIDs {
		return nil, fmt.Errorf("%w: account_ids exceeds maximum limit of %d", ErrInvalidArgument, MaxBatchAccountIDs)
	}

	if len(accountIDs) == 0 {
		opsEnabled, err := s.repo.IsOpsMonitoringEnabled(ctx)
		if err != nil {
			return nil, err
		}
		now := s.nowFunc().UTC().Truncate(time.Second)
		return &BatchMetricsResponse{
			Window:           spec.Name,
			WindowStart:      now.Add(-spec.Duration).Format(time.RFC3339),
			WindowEnd:        now.Format(time.RFC3339),
			GeneratedAt:      now.Format(time.RFC3339),
			CacheHit:         false,
			DataCompleteness: buildDataCompleteness(opsEnabled),
			Thresholds:       toBatchThresholds(cfg),
			Items:            map[string]AccountQualityMetric{},
		}, nil
	}

	exemptEnabled := cfg.EffectiveScoring().Reliability.EffectiveExemptNonUpstream()
	cacheKey := buildBatchCacheKey(accountIDs, spec.Name, includeRecovered, exemptEnabled)
	if cached, ok := s.batchCache.Get(cacheKey); ok {
		copied := *cached
		copied.CacheHit = true
		return &copied, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	sfKey := fmt.Sprintf("%d:%s", gen, cacheKey)
	ch := s.sfGroup.DoChan(sfKey, func() (any, error) {
		if s.batchCache.Gen() == gen {
			if cached, ok := s.batchCache.Get(cacheKey); ok {
				copied := *cached
				copied.CacheHit = true
				return &copied, nil
			}
		}

		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.effectiveBatchSFTimeout())
		defer cancel()

		res, err := s.computeBatchMetrics(sfCtx, accountIDs, spec, includeRecovered, cfg)
		if err != nil {
			return nil, err
		}
		s.batchCache.SetIfGen(cacheKey, res, spec.CacheTTL, gen)
		return res, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return nil, r.Err
		}
		copied := *r.Val.(*BatchMetricsResponse)
		return &copied, nil
	}
}

func (s *Service) computeBatchMetrics(
	ctx context.Context,
	accountIDs []int64,
	spec WindowSpec,
	includeRecovered bool,
	cfg AccountQualityConfig,
) (*BatchMetricsResponse, error) {
	now := s.nowFunc().UTC().Truncate(time.Second)
	windowEnd := now
	windowStart := windowEnd.Add(-spec.Duration)

	var (
		opsEnabled bool
		accounts   map[int64]AccountRuntimeRow
		usageMap   map[int64]UsageAggRow
		errorMap   map[int64]ErrorAggRow
	)

	exemptEnabled := cfg.EffectiveScoring().Reliability.EffectiveExemptNonUpstream()
	g, gctx := errgroup.WithContext(ctx)
	qctx := withExemptNonUpstream(gctx, exemptEnabled)
	g.Go(func() error {
		v, err := s.repo.IsOpsMonitoringEnabled(gctx)
		if err != nil {
			return err
		}
		opsEnabled = v
		return nil
	})
	g.Go(func() error {
		v, err := s.repo.QueryAccountsRuntime(gctx, accountIDs)
		if err != nil {
			return err
		}
		accounts = v
		return nil
	})
	g.Go(func() error {
		v, err := s.repo.QueryUsageBatch(gctx, accountIDs, windowStart, windowEnd)
		if err != nil {
			return err
		}
		usageMap = v
		return nil
	})
	g.Go(func() error {
		v, err := s.repo.QueryErrorsBatch(qctx, accountIDs, windowStart, windowEnd, includeRecovered)
		if err != nil {
			return err
		}
		errorMap = v
		return nil
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}

	items := make(map[string]AccountQualityMetric, len(accountIDs))
	for _, id := range accountIDs {
		metric := buildAccountMetric(id, accounts[id], usageMap[id], errorMap[id], opsEnabled, now, cfg)
		items[strconv.FormatInt(id, 10)] = metric
	}

	if enricher := s.getScoreEnricher(); enricher != nil && cfg.EffectiveScoring().Enabled {
		if enriched := enricher.EnrichBatch(ctx, items, accounts, now); enriched != nil {
			items = enriched
		}
	}

	return &BatchMetricsResponse{
		Window:           spec.Name,
		WindowStart:      windowStart.Format(time.RFC3339),
		WindowEnd:        windowEnd.Format(time.RFC3339),
		GeneratedAt:      now.Format(time.RFC3339),
		CacheHit:         false,
		DataCompleteness: buildDataCompleteness(opsEnabled),
		Thresholds:       toBatchThresholds(cfg),
		Items:            items,
	}, nil
}

// GetAccountDetail returns full diagnostic detail for a single account, protected by
// short TTL caching, detached-context singleflight coalescing, and bounded DB concurrency.
func (s *Service) GetAccountDetail(ctx context.Context, accountID int64, windowName string, includeRecoveredOverride *bool) (*AccountDetailResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if accountID <= 0 {
		return nil, fmt.Errorf("%w: account id must be positive", ErrInvalidArgument)
	}
	gen := s.detailCache.Gen()
	cfg := s.configStore.Get()

	windowName = strings.TrimSpace(windowName)
	if windowName == "" {
		windowName = cfg.DefaultWindow
	}
	spec, err := ParseWindow(windowName)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}

	includeRecovered := cfg.IncludeRecoveredFailovers
	if includeRecoveredOverride != nil {
		includeRecovered = *includeRecoveredOverride
	}

	exemptEnabled := cfg.EffectiveScoring().Reliability.EffectiveExemptNonUpstream()
	cacheKey := buildDetailCacheKey(accountID, spec.Name, includeRecovered, exemptEnabled)
	if cached, ok := s.detailCache.Get(cacheKey); ok {
		copied := *cached
		return &copied, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	sfKey := fmt.Sprintf("%d:%s", gen, cacheKey)
	ch := s.detailSFGroup.DoChan(sfKey, func() (any, error) {
		if s.detailCache.Gen() == gen {
			if cached, ok := s.detailCache.Get(cacheKey); ok {
				return cached, nil
			}
		}

		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.effectiveDetailSFTimeout())
		defer cancel()

		res, err := s.computeAccountDetail(sfCtx, accountID, spec, includeRecovered, cfg)
		if err != nil {
			return nil, err
		}
		s.detailCache.SetIfGen(cacheKey, res, s.effectiveDetailCacheTTL(), gen)
		return res, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return nil, r.Err
		}
		copied := *r.Val.(*AccountDetailResponse)
		return &copied, nil
	}
}

func (s *Service) computeAccountDetail(
	ctx context.Context,
	accountID int64,
	spec WindowSpec,
	includeRecovered bool,
	cfg AccountQualityConfig,
) (*AccountDetailResponse, error) {
	now := s.nowFunc().UTC().Truncate(time.Second)
	windowEnd := now
	windowStart := windowEnd.Add(-spec.Duration)
	bucketSeconds := int64(spec.BucketDuration.Seconds())
	ids := []int64{accountID}

	var (
		opsEnabled     bool
		accounts       map[int64]AccountRuntimeRow
		usageMap       map[int64]UsageAggRow
		errorMap       map[int64]ErrorAggRow
		tsUsage        []TimeseriesUsageBucket
		tsErrors       []TimeseriesErrorBucket
		errorBreakdown []ErrorBreakdownItem
		modelUsage     []ModelUsageRow
		modelErrors    []ModelErrorRow
		recentErrors   []RecentErrorItem
	)

	exemptEnabled := cfg.EffectiveScoring().Reliability.EffectiveExemptNonUpstream()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(detailMaxConcurrentQueries)
	olapCtx := WithPGClass(gctx, PGClassOLAP)
	qctx := withExemptNonUpstream(olapCtx, exemptEnabled)
	g.Go(func() error {
		if err := olapCtx.Err(); err != nil {
			return err
		}
		v, err := s.repo.IsOpsMonitoringEnabled(olapCtx)
		if err != nil {
			return err
		}
		opsEnabled = v
		return nil
	})
	g.Go(func() error {
		if err := olapCtx.Err(); err != nil {
			return err
		}
		v, err := s.repo.QueryAccountsRuntime(olapCtx, ids)
		if err != nil {
			return err
		}
		accounts = v
		return nil
	})
	if usageProvider, ok := s.repo.(accountDetailUsageProvider); ok {
		g.Go(func() error {
			if err := olapCtx.Err(); err != nil {
				return err
			}
			bundle, err := usageProvider.QueryAccountDetailUsage(olapCtx, accountID, windowStart, windowEnd, bucketSeconds)
			if err != nil {
				return err
			}
			if bundle != nil {
				usageMap = map[int64]UsageAggRow{accountID: bundle.Summary}
				tsUsage = bundle.Timeseries
				modelUsage = bundle.Models
			}
			return nil
		})
	} else {
		g.Go(func() error {
			if err := olapCtx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryUsageBatch(olapCtx, ids, windowStart, windowEnd)
			if err != nil {
				return err
			}
			usageMap = v
			return nil
		})
		g.Go(func() error {
			if err := olapCtx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryTimeseriesUsage(olapCtx, accountID, windowStart, windowEnd, bucketSeconds)
			if err != nil {
				return err
			}
			tsUsage = v
			return nil
		})
		g.Go(func() error {
			if err := olapCtx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryModelUsage(olapCtx, accountID, windowStart, windowEnd)
			if err != nil {
				return err
			}
			modelUsage = v
			return nil
		})
	}
	if errProvider, ok := s.repo.(accountDetailErrorsProvider); ok {
		g.Go(func() error {
			if err := qctx.Err(); err != nil {
				return err
			}
			bundle, err := errProvider.QueryAccountDetailErrors(qctx, accountID, windowStart, windowEnd, bucketSeconds, includeRecovered, 20)
			if err != nil {
				return err
			}
			if bundle != nil {
				errorMap = map[int64]ErrorAggRow{accountID: bundle.Summary}
				tsErrors = bundle.Timeseries
				errorBreakdown = bundle.Breakdown
				modelErrors = bundle.Models
				recentErrors = bundle.Recent
			}
			return nil
		})
	} else {
		g.Go(func() error {
			if err := qctx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryErrorsBatch(qctx, ids, windowStart, windowEnd, includeRecovered)
			if err != nil {
				return err
			}
			errorMap = v
			return nil
		})
		g.Go(func() error {
			if err := qctx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryTimeseriesErrors(qctx, accountID, windowStart, windowEnd, bucketSeconds, includeRecovered)
			if err != nil {
				return err
			}
			tsErrors = v
			return nil
		})
		g.Go(func() error {
			if err := qctx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryErrorBreakdown(qctx, accountID, windowStart, windowEnd, includeRecovered)
			if err != nil {
				return err
			}
			errorBreakdown = v
			return nil
		})
		g.Go(func() error {
			if err := qctx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryModelErrors(qctx, accountID, windowStart, windowEnd, includeRecovered)
			if err != nil {
				return err
			}
			modelErrors = v
			return nil
		})
		g.Go(func() error {
			if err := qctx.Err(); err != nil {
				return err
			}
			v, err := s.repo.QueryRecentErrors(qctx, accountID, windowStart, windowEnd, includeRecovered, 20)
			if err != nil {
				return err
			}
			recentErrors = v
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	accRow, exists := accounts[accountID]
	if !exists {
		return nil, ErrAccountNotFound
	}

	summary := buildAccountMetric(accountID, accRow, usageMap[accountID], errorMap[accountID], opsEnabled, now, cfg)
	if enricher := s.getScoreEnricher(); enricher != nil && cfg.EffectiveScoring().Enabled {
		key := strconv.FormatInt(accountID, 10)
		single := map[string]AccountQualityMetric{key: summary}
		if enriched := enricher.EnrichBatch(ctx, single, accounts, now); enriched != nil {
			if m, ok := enriched[key]; ok {
				summary = m
			}
		}
	}
	timeseries := buildZeroFilledTimeseries(windowStart, spec, tsUsage, tsErrors, opsEnabled, exemptEnabled)
	modelBreakdown := buildTopModelBreakdown(modelUsage, modelErrors, opsEnabled, exemptEnabled, 10)

	if errorBreakdown == nil {
		errorBreakdown = make([]ErrorBreakdownItem, 0)
	} else if !exemptEnabled {
		errorBreakdown = mergeNonExemptErrorBreakdown(errorBreakdown)
	}
	if recentErrors == nil {
		recentErrors = make([]RecentErrorItem, 0)
	} else if !exemptEnabled {
		cp := make([]RecentErrorItem, len(recentErrors))
		for i, item := range recentErrors {
			item.Exempt = false
			item.ExemptReason = ""
			cp[i] = item
		}
		recentErrors = cp
	}

	return &AccountDetailResponse{
		Window:           spec.Name,
		WindowStart:      windowStart.Format(time.RFC3339),
		WindowEnd:        windowEnd.Format(time.RFC3339),
		GeneratedAt:      now.Format(time.RFC3339),
		DataCompleteness: buildDataCompleteness(opsEnabled),
		AccountMeta:      toAccountMeta(accRow),
		Summary:          summary,
		Timeseries:       timeseries,
		ErrorBreakdown:   errorBreakdown,
		ModelBreakdown:   modelBreakdown,
		RecentErrors:     recentErrors,
	}, nil
}

func buildAccountMetric(
	accountID int64,
	acc AccountRuntimeRow,
	usage UsageAggRow,
	errAgg ErrorAggRow,
	opsEnabled bool,
	now time.Time,
	cfg AccountQualityConfig,
) AccountQualityMetric {
	successCount := usage.SuccessCount
	exemptEnabled := cfg.EffectiveScoring().Reliability.EffectiveExemptNonUpstream()
	errorCount := errAgg.ErrorCount
	clientVisibleCount := errAgg.ClientVisibleErrorCount
	errorOtherCount := errAgg.ErrorOtherCount
	exemptErrorCount := errAgg.ExemptErrorCount
	if !exemptEnabled && exemptErrorCount > 0 {
		// Defensive fallback for mock/synthetic repos that do not apply SQL exemptEnabled ctx.
		errorCount += exemptErrorCount
		clientVisibleCount += exemptErrorCount
		errorOtherCount += exemptErrorCount
		exemptErrorCount = 0
	}
	totalRequests := successCount + errorCount

	errRatePct, succRatePct := ComputeRates(totalRequests, errorCount, opsEnabled)

	runtimeStatus := acc.Status
	if runtimeStatus == "" {
		runtimeStatus = "active"
	}

	isRateLimited := acc.RateLimitResetAt != nil && acc.RateLimitResetAt.After(now)
	isOverloaded := acc.OverloadUntil != nil && acc.OverloadUntil.After(now)
	isTempUnsched := acc.TempUnschedulableUntil != nil && acc.TempUnschedulableUntil.After(now)

	var recoverAt *time.Time
	for _, candidate := range []*time.Time{acc.RateLimitResetAt, acc.OverloadUntil, acc.TempUnschedulableUntil} {
		if candidate != nil && candidate.After(now) {
			if recoverAt == nil || candidate.After(*recoverAt) {
				t := candidate.UTC()
				recoverAt = &t
			}
		}
	}

	tpsEffective, tpsAvg, tpsP50, tpsSamples, tpsSource := ResolveEffectiveTPS(
		usage.TPSSampleCount, usage.TPSOutputTokens, usage.TPSDecodeMs, usage.TPSP50,
		usage.E2ETPSSampleCount, usage.E2ETPSOutputTokens, usage.E2ETPSDurationMs,
	)

	grade, score, reasons := EvaluateHealth(GradeInput{
		OpsMonitoringEnabled: opsEnabled,
		AccountRuntimeStatus: runtimeStatus,
		IsRateLimitedNow:     isRateLimited,
		IsOverloadedNow:      isOverloaded,
		IsTempUnschedNow:     isTempUnsched,
		TotalRequests:        totalRequests,
		ErrorAuthCount:       errAgg.ErrorAuthCount,
		ErrorRatePct:         errRatePct,
		TTFTSampleCount:      usage.TTFTSampleCount,
		TTFTAvgMs:            usage.TTFTAvgMs,
		TTFTP50Ms:            usage.TTFTP50Ms,
		TTFTP95Ms:            usage.TTFTP95Ms,
		TPSSampleCount:       tpsSamples,
		TPSEffective:         tpsEffective,
		TPSSource:            tpsSource,
		Config:               cfg,
	})
	if reasons == nil {
		reasons = make([]string, 0)
	}

	var tpsPenalty float64
	tpsCfg := cfg.EffectiveScoring().TPS
	if tpsCfg.EffectiveEnabled() && tpsEffective != nil && tpsSamples >= int64(maxInt(tpsCfg.MinSamples, 1)) {
		warnTPS := tpsCfg.WarnTPS
		if warnTPS <= 0 {
			warnTPS = 25.0
		}
		if *tpsEffective < warnTPS {
			tpsPenalty = ComputeTPSPenalty(*tpsEffective, warnTPS, tpsCfg.MaxPenalty, float64(tpsSamples), tpsSource)
		}
	}

	var ttftPenalty float64
	ttftPenCfg := cfg.EffectiveScoring().TTFTPenalty
	if ttftPenCfg.EffectiveEnabled() && usage.TTFTAvgMs != nil && usage.TTFTSampleCount >= int64(ttftPenCfg.EffectiveMinSamples()) && *usage.TTFTAvgMs > ttftPenCfg.EffectiveWarnMs() {
		ttftPenalty = ComputeTTFTPenalty(float64(*usage.TTFTAvgMs), float64(ttftPenCfg.EffectiveWarnMs()), ttftPenCfg.EffectiveMaxPenalty(), float64(usage.TTFTSampleCount))
	}

	var (
		lastErrAtStr  *string
		lastErrAgeSec *int64
	)
	if errAgg.LastErrorAt != nil {
		t := errAgg.LastErrorAt.UTC()
		s := t.Format(time.RFC3339)
		lastErrAtStr = &s
		age := int64(now.Sub(t).Seconds())
		if age < 0 {
			age = 0
		}
		lastErrAgeSec = &age
	}

	var recoverAtStr *string
	if recoverAt != nil {
		s := recoverAt.Format(time.RFC3339)
		recoverAtStr = &s
	}

	totalInput := ComputeCacheTotalInputTokens(usage.InputTokens, usage.CacheCreationTokens, usage.CacheReadTokens)

	return AccountQualityMetric{
		AccountID:                accountID,
		HealthGrade:              grade,
		HealthScore:              score,
		HealthReasons:            reasons,
		TotalRequests:            totalRequests,
		SuccessCount:             successCount,
		ErrorCount:               errorCount,
		RecoveredFailoverCount:   errAgg.RecoveredFailoverCount,
		ClientVisibleErrorCount:  clientVisibleCount,
		ErrorRatePct:             errRatePct,
		SuccessRatePct:           succRatePct,
		Error429Count:            errAgg.Error429Count,
		ErrorAuthCount:           errAgg.ErrorAuthCount,
		Error5xxCount:            errAgg.Error5xxCount,
		ErrorTimeoutCount:        errAgg.ErrorTimeoutCount,
		ErrorOther4xxCount:       errAgg.ErrorOther4xxCount,
		ErrorOtherCount:          errorOtherCount,
		ExemptErrorCount:         exemptErrorCount,
		TTFTSampleCount:          usage.TTFTSampleCount,
		TTFTAvgMs:                usage.TTFTAvgMs,
		TTFTP50Ms:                usage.TTFTP50Ms,
		TTFTP95Ms:                usage.TTFTP95Ms,
		TTFTP99Ms:                usage.TTFTP99Ms,
		DurationP50Ms:            usage.DurationP50Ms,
		DurationP95Ms:            usage.DurationP95Ms,
		OutputTokens:             usage.OutputTokens,
		TPSSampleCount:           tpsSamples,
		TPSAvg:                   tpsAvg,
		TPSP50:                   tpsP50,
		TPSEffective:             tpsEffective,
		TPSSource:                tpsSource,
		TPSPenalty:               tpsPenalty,
		TTFTPenalty:              ttftPenalty,
		CacheHitRatePct:          ComputeCacheHitRatePct(usage.CacheReadTokens, totalInput),
		CacheEligibleHitRatePct:  ComputeCacheHitRatePct(usage.CacheReadTokens, usage.CacheEligibleInputTokens),
		CacheCreationRatePct:     ComputeCacheHitRatePct(usage.CacheCreationTokens, usage.CacheEligibleInputTokens),
		InputTokens:              usage.InputTokens,
		CacheReadTokens:          usage.CacheReadTokens,
		CacheCreationTokens:      usage.CacheCreationTokens,
		CacheTotalInputTokens:    totalInput,
		CacheEligibleRequests:    usage.CacheEligibleRequests,
		CacheEligibleInputTokens: usage.CacheEligibleInputTokens,
		CacheHitRequests:         usage.CacheHitRequests,
		LastErrorAt:              lastErrAtStr,
		LastErrorAgeSec:          lastErrAgeSec,
		LastErrorStatus:          errAgg.LastErrorStatus,
		LastErrorType:            errAgg.LastErrorType,
		LastErrorRecovered:       errAgg.LastErrorRecovered,
		LastErrorSummary:         SanitizeAndTruncate(errAgg.LastErrorSummary, 200),
		AccountRuntimeStatus:     runtimeStatus,
		IsRateLimitedNow:         isRateLimited,
		IsOverloadedNow:          isOverloaded,
		IsTempUnschedNow:         isTempUnsched,
		RuntimeRecoverAt:         recoverAtStr,
	}
}

func buildZeroFilledTimeseries(
	windowStart time.Time,
	spec WindowSpec,
	usageBuckets []TimeseriesUsageBucket,
	errorBuckets []TimeseriesErrorBucket,
	opsEnabled bool,
	exemptEnabled bool,
) []TimeseriesPoint {
	usageByIdx := make(map[int]TimeseriesUsageBucket, len(usageBuckets))
	for _, b := range usageBuckets {
		usageByIdx[b.BucketIndex] = b
	}
	errByIdx := make(map[int]TimeseriesErrorBucket, len(errorBuckets))
	for _, b := range errorBuckets {
		errByIdx[b.BucketIndex] = b
	}

	points := make([]TimeseriesPoint, spec.BucketCount)
	for i := 0; i < spec.BucketCount; i++ {
		u := usageByIdx[i]
		e := errByIdx[i]
		errCnt := e.ErrorCount
		if !exemptEnabled && e.ExemptErrorCount > 0 {
			errCnt += e.ExemptErrorCount
		}
		total := u.SuccessCount + errCnt
		totalInput := ComputeCacheTotalInputTokens(u.InputTokens, u.CacheCreationTokens, u.CacheReadTokens)
		_, tsTPSAvg, tsTPSP50, tsTPSSamples, _ := ResolveEffectiveTPS(
			u.TPSSampleCount, u.TPSOutputTokens, u.TPSDecodeMs, u.TPSP50,
			u.E2ETPSSampleCount, u.E2ETPSOutputTokens, u.E2ETPSDurationMs,
		)
		points[i] = TimeseriesPoint{
			Bucket:                 windowStart.Add(time.Duration(i) * spec.BucketDuration).UTC().Format(time.RFC3339),
			SuccessCount:           u.SuccessCount,
			ErrorCount:             errCnt,
			RecoveredFailoverCount: e.RecoveredFailoverCount,
			ErrorRatePct:           ComputeSingleErrorRate(total, errCnt, opsEnabled),
			TTFTAvgMs:              u.TTFTAvgMs,
			TTFTP50Ms:              u.TTFTP50Ms,
			TTFTP95Ms:              u.TTFTP95Ms,
			OutputTokens:           u.OutputTokens,
			TPSSampleCount:         tsTPSSamples,
			TPSAvg:                 tsTPSAvg,
			TPSP50:                 tsTPSP50,
			CacheHitRatePct:        ComputeCacheHitRatePct(u.CacheReadTokens, totalInput),
			InputTokens:            u.InputTokens,
			CacheReadTokens:        u.CacheReadTokens,
			CacheCreationTokens:    u.CacheCreationTokens,
			CacheTotalInputTokens:  totalInput,
		}
	}
	return points
}

func buildTopModelBreakdown(
	usageRows []ModelUsageRow,
	errorRows []ModelErrorRow,
	opsEnabled bool,
	exemptEnabled bool,
	topN int,
) []ModelBreakdownItem {
	merged := make(map[string]*ModelBreakdownItem, len(usageRows)+len(errorRows))
	for _, u := range usageRows {
		name := u.Model
		if name == "" {
			name = "unknown"
		}
		totalInput := ComputeCacheTotalInputTokens(u.InputTokens, u.CacheCreationTokens, u.CacheReadTokens)
		mTPSEff, mTPSAvg, mTPSP50, mTPSSamples, mTPSSrc := ResolveEffectiveTPS(
			u.TPSSampleCount, u.TPSOutputTokens, u.TPSDecodeMs, u.TPSP50,
			u.E2ETPSSampleCount, u.E2ETPSOutputTokens, u.E2ETPSDurationMs,
		)
		merged[name] = &ModelBreakdownItem{
			Model:                 name,
			SuccessCount:          u.SuccessCount,
			TTFTSampleCount:       u.TTFTSampleCount,
			TTFTAvgMs:             u.TTFTAvgMs,
			TTFTP50Ms:             u.TTFTP50Ms,
			TTFTP95Ms:             u.TTFTP95Ms,
			OutputTokens:          u.OutputTokens,
			TPSSampleCount:        mTPSSamples,
			TPSAvg:                mTPSAvg,
			TPSP50:                mTPSP50,
			TPSEffective:          mTPSEff,
			TPSSource:             mTPSSrc,
			CacheHitRatePct:       ComputeCacheHitRatePct(u.CacheReadTokens, totalInput),
			InputTokens:           u.InputTokens,
			CacheReadTokens:       u.CacheReadTokens,
			CacheCreationTokens:   u.CacheCreationTokens,
			CacheTotalInputTokens: totalInput,
			CacheEligibleRequests: u.CacheEligibleRequests,
		}
	}
	for _, e := range errorRows {
		errCnt := e.ErrorCount
		if !exemptEnabled && e.ExemptErrorCount > 0 {
			errCnt += e.ExemptErrorCount
		}
		if errCnt == 0 {
			continue
		}
		name := e.Model
		if name == "" {
			name = "unknown"
		}
		item, ok := merged[name]
		if !ok {
			item = &ModelBreakdownItem{Model: name}
			merged[name] = item
		}
		item.ErrorCount += errCnt
	}

	list := make([]ModelBreakdownItem, 0, len(merged))
	for _, item := range merged {
		item.TotalRequests = item.SuccessCount + item.ErrorCount
		item.ErrorRatePct = ComputeSingleErrorRate(item.TotalRequests, item.ErrorCount, opsEnabled)
		list = append(list, *item)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].TotalRequests != list[j].TotalRequests {
			return list[i].TotalRequests > list[j].TotalRequests
		}
		return list[i].Model < list[j].Model
	})
	if topN > 0 && len(list) > topN {
		list = list[:topN]
	}
	return list
}

func toAccountMeta(acc AccountRuntimeRow) AccountMeta {
	return AccountMeta{
		ID:                      acc.ID,
		Name:                    acc.Name,
		Platform:                acc.Platform,
		Type:                    acc.Type,
		Status:                  acc.Status,
		Priority:                acc.Priority,
		Schedulable:             acc.Schedulable,
		ErrorMessage:            acc.ErrorMessage,
		RateLimitResetAt:        formatTimePtr(acc.RateLimitResetAt),
		OverloadUntil:           formatTimePtr(acc.OverloadUntil),
		TempUnschedulableUntil:  formatTimePtr(acc.TempUnschedulableUntil),
		TempUnschedulableReason: acc.TempUnschedulableReason,
		LastUsedAt:              formatTimePtr(acc.LastUsedAt),
	}
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func buildDataCompleteness(opsEnabled bool) DataCompleteness {
	if opsEnabled {
		return DataCompleteness{OpsMonitoringEnabled: true, Warning: ""}
	}
	return DataCompleteness{OpsMonitoringEnabled: false, Warning: OpsDisabledWarning}
}

func toBatchThresholds(cfg AccountQualityConfig) BatchThresholds {
	sc := cfg.EffectiveScoring()
	cr := sc.CacheRate
	tps := sc.TPS
	return BatchThresholds{
		MinSampleCount:              cfg.MinSampleCount,
		AuthErrorImmediateUnhealthy: cfg.AuthErrorImmediateUnhealthy,
		TTFTP95GoodMs:               cfg.Thresholds.TTFTP95GoodMs,
		TTFTP95WarnMs:               cfg.Thresholds.TTFTP95WarnMs,
		ErrorRateGoodPct:            cfg.Thresholds.ErrorRateGoodPct,
		ErrorRateWarnPct:            cfg.Thresholds.ErrorRateWarnPct,
		CacheRateGoodPct:            cr.GoodPct,
		CacheRateWarnPct:            cr.WarnPct,
		CacheRateMinInputTokens:     cr.MinInputTokens,
		TPSEnabled:                  tps.EffectiveEnabled(),
		TPSGood:                     tps.GoodTPS,
		TPSWarn:                     tps.WarnTPS,
		TPSMaxPenalty:               tps.MaxPenalty,
		TPSMinSamples:               tps.MinSamples,
	}
}

func normalizeAccountIDs(raw []int64) []int64 {
	seen := make(map[int64]struct{}, len(raw))
	out := make([]int64, 0, len(raw))
	for _, id := range raw {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func mergeNonExemptErrorBreakdown(items []ErrorBreakdownItem) []ErrorBreakdownItem {
	if len(items) == 0 {
		return make([]ErrorBreakdownItem, 0)
	}
	type key struct {
		category   string
		statusCode int
		errorType  string
	}
	byKey := make(map[key]*ErrorBreakdownItem, len(items))
	for _, item := range items {
		k := key{category: item.Category, statusCode: item.StatusCode, errorType: item.ErrorType}
		if existing, ok := byKey[k]; ok {
			existing.Count += item.Count
			existing.RecoveredCount += item.RecoveredCount
		} else {
			byKey[k] = &ErrorBreakdownItem{
				Category:       item.Category,
				StatusCode:     item.StatusCode,
				ErrorType:      item.ErrorType,
				Count:          item.Count,
				RecoveredCount: item.RecoveredCount,
			}
		}
	}
	out := make([]ErrorBreakdownItem, 0, len(byKey))
	for _, item := range byKey {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].StatusCode != out[j].StatusCode {
			return out[i].StatusCode < out[j].StatusCode
		}
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].ErrorType < out[j].ErrorType
	})
	return out
}

func buildBatchCacheKey(sortedIDs []int64, window string, includeRecovered bool, exemptEnabled bool) string {
	var sb strings.Builder
	for i, id := range sortedIDs {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatInt(id, 10))
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return fmt.Sprintf("%s:%t:%t:%s", window, includeRecovered, exemptEnabled, hex.EncodeToString(sum[:8]))
}

func buildDetailCacheKey(accountID int64, window string, includeRecovered bool, exemptEnabled bool) string {
	return fmt.Sprintf("%d:%s:%t:%t", accountID, window, includeRecovered, exemptEnabled)
}
