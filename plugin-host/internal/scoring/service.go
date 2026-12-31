package scoring

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"sub2api-plugin-host/internal/plugin"
	"sub2api-plugin-host/internal/telemetry"
)

const (
	overviewCacheTTL               = 10 * time.Second
	previewCacheTTL                = 5 * time.Second
	overviewSingleflightTimeout    = 15 * time.Second
	dailySingleflightTimeout       = 12 * time.Second
	periodCacheTTL                 = 30 * time.Second
	periodSingleflightTimeout      = 30 * time.Second
	autoApplyRecoveryProbeInterval = 2 * time.Minute
	overviewCacheKeyFull           = "full"
	maxApplyAccountIDs             = 200
	maxManualSampleBatch           = 200
	defaultCurveStep               = 2
	overviewCurveStep              = 2
	maxManualLatencyMs             = 300000
	testLookbackDays               = 7
	minTestWindowHours             = 24
)

// Compile-time assertions for cross-package interfaces.
var (
	_ telemetry.ScoreEnricher = (*Service)(nil)
	_ SchedulerRunner         = (*Service)(nil)
)

var (
	// ErrAuditRunNotFound is returned when the requested run_id does not exist in priority-audit.jsonl.
	ErrAuditRunNotFound = errors.New("audit run not found")

	// ErrRollbackConflict is returned when live rollback is requested for a run or account subset
	// that has already been live-rolled back.
	ErrRollbackConflict = errors.New("target audit run or requested accounts already rolled back")

	errAutoApplyPersistenceSaveFailed = errors.New("auto apply persistence save failed")
	errAutoApplyPartialFailure        = errors.New("auto apply partial account failure")
	errPauseNoOp                      = errors.New("scheduling mode already dry_run")
	errPluginDisabled                 = errors.New("scoring plugin disabled")
)

// RollbackConflictError carries structured idempotency conflict details for HTTP 409 responses.
type RollbackConflictError struct {
	TargetRunID        string           `json:"target_run_id"`
	ConflictingIDs     []int64          `json:"conflicting_account_ids"`
	RolledBackAccounts map[int64]string `json:"rolled_back_accounts"`
	RollbackRunIDs     []string         `json:"rollback_run_ids,omitempty"`
	Message            string           `json:"message"`
}

func (e *RollbackConflictError) Error() string {
	if e == nil {
		return ErrRollbackConflict.Error()
	}
	if e.Message != "" {
		return e.Message
	}
	return ErrRollbackConflict.Error()
}

func (e *RollbackConflictError) Unwrap() error {
	return ErrRollbackConflict
}

// OverviewFilter filters GET /api/plugins/account-quality/scoring/overview results.
type OverviewFilter struct {
	Platform        string
	Status          string
	IncludeDisabled bool
	Refresh         bool
}

// LatencySamplesSummary is returned by GET /api/plugins/account-quality/latency-samples.
type LatencySamplesSummary struct {
	UpdatedAt        string                           `json:"updated_at"`
	AccountCount     int                              `json:"account_count"`
	TotalSamples     int                              `json:"total_samples"`
	SamplesByAccount map[string][]ManualLatencySample `json:"samples_by_account"`
}

// Service orchestrates dynamic scoring, curve preview, priority sync, daily reports,
// manual latency sample ingestion, and fail-open telemetry batch enrichment.
type Service struct {
	startedAt            time.Time
	bridgeProvider       ModelHealthBridgeProvider
	bridgeDiagnostics    atomic.Pointer[plugin.ModelTearingBridgeDiagnostics]
	heartbeatMu          sync.RWMutex
	heartbeat            AutoHeartbeatState
	lastHeartbeatFlushAt time.Time
	repo                 FeatureRepository
	store                *Store
	cfgStore             *telemetry.ConfigStore
	syncClient           PrioritySyncClient
	logger               *slog.Logger

	overviewCache  *telemetry.TTLCache[*ScoringOverviewResponse]
	previewCache   *telemetry.TTLCache[[]AccountScoringOverviewItem]
	periodCache    *telemetry.TTLCache[*PeriodReport]
	sfGroup        singleflight.Group
	previewSFGroup singleflight.Group
	whatIfSFGroup  singleflight.Group
	whatIfCache    *telemetry.TTLCache[*WhatIfResponse]
	dailySFGroup   singleflight.Group
	periodSFGroup  singleflight.Group
	nowFunc        func() time.Time

	persistHealth *persistenceHealthTracker

	applyMu                  sync.Mutex
	stateMutationSeq         atomic.Uint64
	recentMutations          []stateMutationRecord
	blackoutOverrideObserver BlackoutOverrideObserver
	replayCache              []PriorityAuditRecord // guarded by applyMu
	hookMu                   sync.RWMutex
	onPriorityApplied        func()
	tickObserver             TickObserver
	pluginEnabled            func() bool
	autoApplyFailureFiring   func() bool
	lastAutoApplyFailed      atomic.Bool

	probeMu           sync.Mutex
	lastAutoProbeAt   time.Time
	autoProbeInterval time.Duration
}

// NewService creates the scoring orchestration service.
func NewService(
	repo FeatureRepository,
	store *Store,
	cfgStore *telemetry.ConfigStore,
	syncClient PrioritySyncClient,
	logger *slog.Logger,
) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	svc := &Service{startedAt: time.Now().UTC(),
		repo:          repo,
		store:         store,
		cfgStore:      cfgStore,
		syncClient:    syncClient,
		logger:        logger,
		overviewCache: telemetry.NewTTLCache[*ScoringOverviewResponse](16),
		whatIfCache:   telemetry.NewTTLCache[*WhatIfResponse](64), previewCache: telemetry.NewTTLCache[[]AccountScoringOverviewItem](32),
		periodCache:       telemetry.NewTTLCache[*PeriodReport](32),
		nowFunc:           func() time.Time { return time.Now().UTC() },
		persistHealth:     newPersistenceHealthTracker(),
		autoProbeInterval: autoApplyRecoveryProbeInterval,
	}
	if store != nil {
		if state := store.LoadStateDetailed(); state.State.AutoHeartbeat != nil {
			svc.heartbeat = *state.State.AutoHeartbeat
			svc.lastHeartbeatFlushAt = state.State.UpdatedAt
		}
		if mgr, ok := syncClient.(RuntimeAdminKeyManager); ok {
			if savedKey, err := store.LoadAdminAPIKey(); err != nil {
				logger.Warn("failed to load persisted admin api key", "error", err)
			} else if savedKey != "" {
				mgr.SetRuntimeAPIKey(savedKey)
			}
		}
	}
	return svc
}

// SetOnPriorityApplied registers a callback triggered after live priority updates succeed
// (used to invalidate telemetrySvc batch cache immediately).
func (s *Service) SetOnPriorityApplied(fn func()) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.onPriorityApplied = fn
}

// SetTickObserver registers a read-only observer notified after scheduled auto-apply or
// read-only health-inspect ticks (strictly invoked after applyMu and hookMu are released).
func (s *Service) SetTickObserver(obs TickObserver) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.tickObserver = obs
}

// SetPluginEnabled binds the authoritative plugin enabled predicate for defense-in-depth gating.
// When unset (nil), defaults to true so standalone unit tests without a plugin.Manager continue working.
func (s *Service) SetPluginEnabled(fn func() bool) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.pluginEnabled = fn
}

func (s *Service) isPluginEnabled() bool {
	s.hookMu.RLock()
	fn := s.pluginEnabled
	s.hookMu.RUnlock()
	if fn == nil {
		return true
	}
	return fn()
}

// SetAutoApplyFailureFiringChecker registers a decoupled predicate reporting whether the
// alerting engine currently has auto_apply_failure in the firing state.
func (s *Service) SetAutoApplyFailureFiringChecker(fn func() bool) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.autoApplyFailureFiring = fn
}

func (s *Service) isAutoApplyFailureFiring() bool {
	s.hookMu.RLock()
	fn := s.autoApplyFailureFiring
	s.hookMu.RUnlock()
	if fn != nil {
		return fn()
	}
	return s.lastAutoApplyFailed.Load()
}

// PersistenceHealth returns a sanitized snapshot of local scoring state & audit persistence health.
func (s *Service) PersistenceHealth() PersistenceHealthSnapshot {
	if s == nil || s.persistHealth == nil {
		return PersistenceHealthSnapshot{StateHealthy: true, AuditHealthy: true}
	}
	return s.persistHealth.Snapshot()
}

func (s *Service) resetAutoProbeThrottle() {
	s.probeMu.Lock()
	s.lastAutoProbeAt = time.Time{}
	s.probeMu.Unlock()
}

func (s *Service) shouldRunAutoProbe(now time.Time) bool {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	interval := s.autoProbeInterval
	if interval <= 0 {
		interval = autoApplyRecoveryProbeInterval
	}
	if !s.lastAutoProbeAt.IsZero() && now.Sub(s.lastAutoProbeAt) < interval {
		return false
	}
	s.lastAutoProbeAt = now
	return true
}

func (s *Service) notifyTickObserver(snap TickSnapshot) {
	s.hookMu.RLock()
	obs := s.tickObserver
	s.hookMu.RUnlock()
	if obs != nil {
		obs.ObserveTick(snap)
	}
}

func (s *Service) notifyPriorityApplied() {
	s.hookMu.RLock()
	fn := s.onPriorityApplied
	s.hookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// InvalidateCache clears all cached scoring snapshots and atomically bumps TTLCache generation
// under lock so in-flight evaluations cannot write stale snapshots back via SetIfGen.
func (s *Service) InvalidateCache() {
	s.overviewCache.Clear()
	if s.whatIfCache != nil {
		s.whatIfCache.Clear()
	}
	if s.previewCache != nil {
		s.previewCache.Clear()
	}
	if s.periodCache != nil {
		s.periodCache.Clear()
	}
}

// DefaultReportTimezone returns the configured default timezone for daily/period reports.
func (s *Service) DefaultReportTimezone() string {
	sc := s.cfgStore.Get().EffectiveScoring()
	return resolveReportTimezone("", sc.Daily.DefaultTimezone)
}

// NowUTC returns the service's current UTC timestamp (respecting test nowFunc overrides).
func (s *Service) NowUTC() time.Time {
	return s.nowFunc().UTC().Truncate(time.Second)
}

// AutoApplyReady reports whether plugin-enabled and opt-in gates for background priority sync are satisfied:
// pluginEnabled() && scoring.enabled == true && scoring.scheduling.mode == "auto" && SUB2API_ADMIN_API_KEY configured.
func (s *Service) AutoApplyReady() bool {
	sc := s.cfgStore.Get().EffectiveScoring()
	return s.isPluginEnabled() &&
		sc.Enabled &&
		sc.Scheduling.Mode == "auto" &&
		s.syncClient != nil &&
		s.syncClient.HasDefaultAPIKey()
}

// PurgeAll deletes all local scoring state, daily snapshots, audit logs, and manual latency samples.
// Bumps store purgeGen BEFORE acquiring applyMu to immediately fence all in-flight non-applyMu writers.
func (s *Service) PurgeAll() error {
	if s.store != nil {
		s.store.BumpPurgeGen()
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	s.InvalidateCache()
	s.heartbeatMu.Lock()
	s.heartbeat = AutoHeartbeatState{}
	s.lastHeartbeatFlushAt = time.Time{}
	s.heartbeatMu.Unlock()
	s.bridgeDiagnostics.Store(nil)
	s.replayCache = nil
	s.recentMutations = nil
	s.stateMutationSeq.Add(1)
	if s.persistHealth != nil {
		s.persistHealth.ResetOnPurge()
	}
	s.lastAutoApplyFailed.Store(false)
	s.resetAutoProbeThrottle()
	if mgr, ok := s.syncClient.(RuntimeAdminKeyManager); ok {
		mgr.SetRuntimeAPIKey("")
	}
	if s.store == nil {
		return nil
	}
	return s.store.PurgeAll()
}

// GetAdminKeyStatus returns non-sensitive metadata about the currently active Sub2API Admin API Key.
func (s *Service) GetAdminKeyStatus() AdminKeyStatus {
	if mgr, ok := s.syncClient.(RuntimeAdminKeyManager); ok {
		source, masked, uiCfg, envCfg := mgr.AdminKeyInfo()
		return AdminKeyStatus{
			Configured:     source != "none",
			Source:         source,
			MaskedKey:      masked,
			UIConfigured:   uiCfg,
			EnvConfigured:  envCfg,
			AutoApplyReady: s.AutoApplyReady(),
		}
	}
	hasKey := s.syncClient != nil && s.syncClient.HasDefaultAPIKey()
	source := "none"
	if hasKey {
		source = "env"
	}
	return AdminKeyStatus{
		Configured:     hasKey,
		Source:         source,
		EnvConfigured:  hasKey,
		AutoApplyReady: s.AutoApplyReady(),
	}
}

// SetAdminAPIKey optionally verifies a Sub2API Admin API Key against Sub2API, persists it locally
// with 0600 permissions, and activates it immediately in memory for background auto-apply.
func (s *Service) SetAdminAPIKey(ctx context.Context, apiKey string, verify bool) (AdminKeyStatus, error) {
	trimmed := strings.TrimSpace(apiKey)
	if trimmed == "" {
		return AdminKeyStatus{}, fmt.Errorf("%w: api_key must not be empty", telemetry.ErrInvalidArgument)
	}
	if len(trimmed) > 512 {
		return AdminKeyStatus{}, fmt.Errorf("%w: api_key is too long", telemetry.ErrInvalidArgument)
	}
	mgr, ok := s.syncClient.(RuntimeAdminKeyManager)
	if !ok {
		return AdminKeyStatus{}, errors.New("runtime admin api key management is not supported")
	}
	var storeGen uint64
	if s.store != nil {
		storeGen = s.store.PurgeGen()
	}
	if verify {
		if err := mgr.VerifyAdminAPIKey(ctx, trimmed); err != nil {
			return AdminKeyStatus{}, err
		}
	}
	// Hold applyMu across local disk save + in-memory activation so PurgeAll() can never race
	// with SetRuntimeAPIKey (upstream VerifyAdminAPIKey remains strictly outside applyMu per Lock DAG).
	s.applyMu.Lock()
	if s.store != nil {
		if err := s.store.SaveAdminAPIKeyIfGen(storeGen, trimmed); err != nil {
			s.applyMu.Unlock()
			return AdminKeyStatus{}, err
		}
	}
	mgr.SetRuntimeAPIKey(trimmed)
	s.applyMu.Unlock()
	s.resetAutoProbeThrottle()
	s.InvalidateCache()
	status := s.GetAdminKeyStatus()
	status.Verified = verify
	return status, nil
}

// ClearAdminAPIKey removes the UI-configured Admin API Key from disk and memory
// (falling back to env SUB2API_ADMIN_API_KEY if configured).
func (s *Service) ClearAdminAPIKey() (AdminKeyStatus, error) {
	s.applyMu.Lock()
	if s.store != nil {
		gen := s.store.PurgeGen()
		if err := s.store.SaveAdminAPIKeyIfGen(gen, ""); err != nil && !errors.Is(err, ErrStorePurged) {
			s.applyMu.Unlock()
			return AdminKeyStatus{}, err
		}
	}
	if mgr, ok := s.syncClient.(RuntimeAdminKeyManager); ok {
		mgr.SetRuntimeAPIKey("")
	}
	s.applyMu.Unlock()
	s.resetAutoProbeThrottle()
	s.InvalidateCache()
	return s.GetAdminKeyStatus(), nil
}

// EnrichBatch implements telemetry.ScoreEnricher with strict fail-open semantics.
// When scoring is disabled or an upstream DB error occurs, returns original metrics untouched.
func (s *Service) EnrichBatch(
	ctx context.Context,
	metrics map[string]telemetry.AccountQualityMetric,
	_ map[int64]telemetry.AccountRuntimeRow,
	_ time.Time,
) map[string]telemetry.AccountQualityMetric {
	if len(metrics) == 0 {
		return metrics
	}
	if !s.cfgStore.Get().EffectiveScoring().Enabled {
		return metrics
	}

	overview, err := s.GetOverview(ctx, OverviewFilter{IncludeDisabled: true})
	if err != nil {
		s.logger.Warn("scoring enrich failed; returning base telemetry metrics", "error", err)
		return metrics
	}

	byID := make(map[int64]AccountScoringOverviewItem, len(overview.Accounts))
	for _, item := range overview.Accounts {
		byID[item.AccountID] = item
	}

	out := make(map[string]telemetry.AccountQualityMetric, len(metrics))
	for k, m := range metrics {
		item, ok := byID[m.AccountID]
		if ok {
			cur := item.CurrentPriority
			score := item.DynamicScore
			proj := item.ProjectedPriority
			delta := item.PriorityDelta
			m.AuthLocked = item.AuthLocked
			m.AuthLockRemainingSec = item.AuthLockRemainingSec
			m.AuthLockUntil = copyStringPtr(item.AuthLockUntil)
			m.LastAuthErrorAt = copyStringPtr(item.LastAuthErrorAt)
			m.AuthResetAt = copyStringPtr(item.AuthResetAt)
			m.CircuitBreakFailCount = item.CircuitBreakFailCount
			m.TTFTCBResetAt = copyStringPtr(item.TTFTCBResetAt)
			m.ManualDrained = item.ManualDrained
			m.ManualDrainedAt = copyStringPtr(item.ManualDrainedAt)
			m.ManualDrainReason = item.ManualDrainReason
			m.PreDrainPriority = copyIntPtr(item.PreDrainPriority)
			m.LastInterventionAction = item.LastInterventionAction
			m.LastInterventionAt = copyStringPtr(item.LastInterventionAt)
			m.Pinned = item.Pinned
			m.CircuitBrokenByPlugin = item.CircuitBrokenByPlugin
			m.CircuitBreakResumeAt = copyStringPtr(item.CircuitBreakResumeAt)
			m.CurrentPriority = &cur
			m.DynamicScore = &score
			m.ProjectedPriority = &proj
			m.PriorityDelta = &delta
			m.LatencyMsLatest = copyInt64Ptr(item.LatencyMsLatest)
			m.LatencyMsAgeSec = copyInt64Ptr(item.LatencyMsAgeSec)
			m.LatencySource = item.LatencySource
			m.ProbeRecommended = item.ProbeRecommended
			m.ScoreBreakdown = item.ScoreBreakdown.ToLite()
			// Do NOT overwrite window-scoped m.TPSPenalty / m.TTFTPenalty with 15m/1h/6h
			// scoring penalties; dynamic scoring penalties stay in m.ScoreBreakdown.
		}
		out[k] = m
	}
	return out
}

// GetOverview returns live pool dynamic scores, curve preview, hysteresis status, and summary KPIs.
func (s *Service) GetOverview(ctx context.Context, filter OverviewFilter) (*ScoringOverviewResponse, error) {
	var full *ScoringOverviewResponse

	if !filter.Refresh {
		if cached, ok := s.overviewCache.Get(overviewCacheKeyFull); ok {
			full = cached
		}
	}

	if full == nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		gen := s.overviewCache.Gen()
		sfKey := fmt.Sprintf("%d:%s", gen, overviewCacheKeyFull)
		if filter.Refresh {
			sfKey = fmt.Sprintf("%d:refresh", gen)
		}
		// Detach caller context inside singleflight so one cancelling HTTP client cannot poison
		// coalesced peers, while still enforcing a bounded evaluation timeout and letting
		// cancelling callers return promptly via select.
		ch := s.sfGroup.DoChan(sfKey, func() (any, error) {
			if !filter.Refresh && s.overviewCache.Gen() == gen {
				if cached, ok := s.overviewCache.Get(overviewCacheKeyFull); ok {
					return cached, nil
				}
			}
			workCtx, cancel := context.WithTimeout(
				telemetry.WithPGClass(context.WithoutCancel(ctx), telemetry.PGClassRealTime),
				overviewSingleflightTimeout,
			)
			defer cancel()
			now := s.nowFunc().UTC().Truncate(time.Second)
			// Strictly read-only: UI refreshes and EnrichBatch must never mutate EMA or state.json.
			evalRes, evalErr := s.evaluatePool(workCtx, now, false, false)
			if evalErr != nil {
				return nil, evalErr
			}
			resp := s.buildOverviewResponse(evalRes, now)
			s.overviewCache.SetIfGen(overviewCacheKeyFull, resp, overviewCacheTTL, gen)
			return resp, nil
		})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-ch:
			if res.Err != nil {
				return nil, res.Err
			}
			full = res.Val.(*ScoringOverviewResponse)
		}
	}

	return filterOverviewResponse(full, filter), nil
}

// PreviewCurve simulates candidate curve or Engine v2 discrete tier parameters
// (and optional draft dimension/weight/v2 overrides) against current pool scores without mutating state.
func (s *Service) PreviewCurve(ctx context.Context, req CurvePreviewRequest) (*CurvePreviewResponse, error) {
	savedAqCfg := s.cfgStore.Get()
	savedSc := savedAqCfg.EffectiveScoring()

	algVer := strings.ToLower(strings.TrimSpace(req.AlgorithmVersion))
	switch algVer {
	case "":
		if req.V2 != nil {
			algVer = telemetry.AlgorithmVersionV2
		} else {
			algVer = savedSc.EffectiveAlgorithmVersion()
		}
	case telemetry.AlgorithmVersionV1, telemetry.AlgorithmVersionV2:
	default:
		return nil, fmt.Errorf("%w: algorithm_version must be v1 or v2 (got %q)", telemetry.ErrInvalidArgument, req.AlgorithmVersion)
	}

	if req.V2 != nil {
		if err := telemetry.ValidateScoringV2Config(*req.V2); err != nil {
			return nil, fmt.Errorf("%w: %v", telemetry.ErrInvalidArgument, err)
		}
	}

	curveProvided := strings.TrimSpace(req.Curve.Type) != "" ||
		req.Curve.PriorityMin != 0 ||
		req.Curve.PriorityMax != 0 ||
		req.Curve.HeadScoreThreshold != 0 ||
		req.Curve.HeadPriorityCeil != 0
	effectiveCurve := req.Curve
	if algVer == telemetry.AlgorithmVersionV1 || curveProvided {
		if err := telemetry.ValidatePriorityCurve(req.Curve); err != nil {
			return nil, fmt.Errorf("%w: %v", telemetry.ErrInvalidArgument, err)
		}
	} else {
		effectiveCurve = savedSc.Curve
	}

	step := req.Step
	if step == 0 {
		step = defaultCurveStep
	}
	if step < 1 || step > 10 {
		return nil, fmt.Errorf("%w: step must be between 1 and 10 (got %d)", telemetry.ErrInvalidArgument, step)
	}
	includeAccounts := true
	if req.IncludeAccounts != nil {
		includeAccounts = *req.IncludeAccounts
	}

	missingPolicyOverride := strings.TrimSpace(req.MissingActiveDataPolicy)
	hasDraftOverrides := req.Dimensions != nil ||
		req.Weights != nil ||
		req.CacheRate != nil ||
		req.TPS != nil ||
		req.TTFTPenalty != nil ||
		req.AllowDurationFallback != nil ||
		missingPolicyOverride != "" ||
		req.V2 != nil ||
		(strings.TrimSpace(req.AlgorithmVersion) != "" && algVer != savedSc.EffectiveAlgorithmVersion())

	if hasDraftOverrides {
		tempAqCfg := savedAqCfg
		tempSc := tempAqCfg.EffectiveScoring()
		tempSc.AlgorithmVersion = algVer
		tempSc.Curve = effectiveCurve
		if req.V2 != nil {
			v2Copy := *req.V2
			tempSc.V2 = &v2Copy
		}
		if req.Dimensions != nil {
			effDims := tempSc.EffectiveDimensions()
			merged := telemetry.ScoringDimensionsCfg{
				Reliability: telemetry.BoolPtr(effDims.Reliability),
				TTFT:        telemetry.BoolPtr(effDims.TTFT),
				Latency:     telemetry.BoolPtr(effDims.Latency),
				Stability:   telemetry.BoolPtr(effDims.Stability),
				CacheRate:   telemetry.BoolPtr(effDims.CacheRate),
			}
			if req.Dimensions.Reliability != nil {
				merged.Reliability = telemetry.BoolPtr(*req.Dimensions.Reliability)
			}
			if req.Dimensions.TTFT != nil {
				merged.TTFT = telemetry.BoolPtr(*req.Dimensions.TTFT)
			}
			if req.Dimensions.Latency != nil {
				merged.Latency = telemetry.BoolPtr(*req.Dimensions.Latency)
			}
			if req.Dimensions.Stability != nil {
				merged.Stability = telemetry.BoolPtr(*req.Dimensions.Stability)
			}
			if req.Dimensions.CacheRate != nil {
				merged.CacheRate = telemetry.BoolPtr(*req.Dimensions.CacheRate)
			}
			tempSc.Dimensions = &merged
		}
		if req.Weights != nil {
			tempSc.Weights = *req.Weights
		}
		if req.CacheRate != nil {
			tempSc.CacheRate = *req.CacheRate
		}
		if req.TPS != nil {
			tempSc.TPS = *req.TPS
			if req.TPS.Enabled != nil {
				v := *req.TPS.Enabled
				tempSc.TPS.Enabled = &v
			}
		}
		if req.TTFTPenalty != nil {
			tempSc.TTFTPenalty = *req.TTFTPenalty
			if req.TTFTPenalty.Enabled != nil {
				v := *req.TTFTPenalty.Enabled
				tempSc.TTFTPenalty.Enabled = &v
			}
		}
		if req.AllowDurationFallback != nil {
			v := *req.AllowDurationFallback
			tempSc.Latency.AllowDurationFallback = &v
		}
		if missingPolicyOverride != "" {
			tempSc.Scheduling.MissingActiveDataPolicy = missingPolicyOverride
		}
		if err := telemetry.ValidateScoringConfig(tempSc); err != nil {
			return nil, fmt.Errorf("%w: %v", telemetry.ErrInvalidArgument, err)
		}
		tempAqCfg.Scoring = &tempSc

		items, err := s.evaluateDraftPreviewCached(ctx, tempAqCfg, tempSc)
		if err != nil {
			return nil, err
		}
		pinnedSet := toPinnedSet(tempSc.Scheduling.PinnedAccountIDs)
		missingPolicy := tempSc.EffectiveMissingActiveDataPolicy()
		holdSet := make(map[int64]bool)
		for _, item := range items {
			b := item.ScoreBreakdown
			if !b.HasActiveEvidence && b.HardCap == nil && b.RuntimePenalty == 0 && b.TPSPenalty == 0 && b.TTFTPenalty == 0 && missingPolicy == telemetry.MissingPolicyHoldPriority {
				holdSet[item.AccountID] = true
			}
		}
		if algVer == telemetry.AlgorithmVersionV2 {
			resp := SimulateV2TierImpact(items, tempSc, effectiveCurve, pinnedSet, holdSet, step, includeAccounts)
			return &resp, nil
		}
		resp := SimulateCurveImpactWithHold(items, effectiveCurve, pinnedSet, holdSet, step, includeAccounts)
		resp.AlgorithmVersion = telemetry.AlgorithmVersionV1
		return &resp, nil
	}

	// Read-only fast path: share overviewCache + sfGroup (PGClassRealTime) without mutating state.json.
	var items []AccountScoringOverviewItem
	if cached, ok := s.overviewCache.Get(overviewCacheKeyFull); ok {
		items = filterAccountsSlice(cached.Accounts, OverviewFilter{IncludeDisabled: false})
	} else {
		overview, err := s.GetOverview(ctx, OverviewFilter{IncludeDisabled: false})
		if err != nil {
			return nil, err
		}
		items = overview.Accounts
	}

	pinnedSet := toPinnedSet(savedSc.Scheduling.PinnedAccountIDs)
	holdSet := make(map[int64]bool)
	for _, item := range items {
		if item.HysteresisStatus == HysteresisInsufficientData {
			holdSet[item.AccountID] = true
		}
	}
	if algVer == telemetry.AlgorithmVersionV2 {
		resp := SimulateV2TierImpact(items, savedSc, effectiveCurve, pinnedSet, holdSet, step, includeAccounts)
		return &resp, nil
	}
	resp := SimulateCurveImpactWithHold(items, effectiveCurve, pinnedSet, holdSet, step, includeAccounts)
	resp.AlgorithmVersion = telemetry.AlgorithmVersionV1
	return &resp, nil
}

// ApplyScheduling runs dry-run or live priority projection sync via Sub2API Admin API.
// Defaults dry_run=true when req.DryRun is nil.
func (s *Service) ApplyScheduling(
	ctx context.Context,
	req PriorityApplyRequest,
	auth ForwardedAuth,
	trigger string,
) (*PriorityAuditRecord, error) {
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	if trigger == "" {
		trigger = "manual"
	}

	if trigger == "auto" && !s.isPluginEnabled() {
		return nil, errPluginDisabled
	}

	targetFilter, err := normalizeApplyAccountIDs(req.AccountIDs)
	if err != nil {
		return nil, err
	}

	if !dryRun {
		if auth.BearerToken == "" && auth.APIKey == "" && (s.syncClient == nil || !s.syncClient.HasDefaultAPIKey()) {
			if trigger == "auto" {
				s.lastAutoApplyFailed.Store(true)
				s.notifyTickObserver(TickSnapshot{
					ObservedAt:     s.nowFunc().UTC().Truncate(time.Second),
					Trigger:        "auto",
					Mode:           "auto",
					AutoApplyError: "admin_credential_required",
				})
			}
			return nil, ErrAdminCredentialRequired
		}
	}

	rec, evalRes, execErr, postPersistFailed, ranAt := s.applySchedulingLocked(ctx, req, auth, trigger, dryRun, targetFilter)

	if trigger == "auto" && !dryRun {
		if errors.Is(execErr, errPluginDisabled) || !s.isPluginEnabled() {
			if execErr == nil {
				return rec, errPluginDisabled
			}
			return rec, execErr
		}
		if evalRes != nil {
			snap := buildAutoTickSnapshot(ranAt, evalRes, rec, execErr, postPersistFailed)
			// When auto_apply_failure is firing and this tick had Eligible==0 (zero Sub2API writes),
			// run at most one throttled VerifyDefaultAPIKey probe every 2m to verify real upstream recovery.
			if execErr == nil && !postPersistFailed && rec != nil && rec.Summary.Failed == 0 && rec.Summary.Eligible == 0 && s.isAutoApplyFailureFiring() {
				if verifier, ok := s.syncClient.(defaultKeyVerifier); ok && s.shouldRunAutoProbe(ranAt) {
					probeCtx, probeCancel := context.WithTimeout(context.WithoutCancel(ctx), defaultSyncRequestTimeout)
					probeErr := verifier.VerifyDefaultAPIKey(probeCtx)
					probeCancel()
					if !s.isPluginEnabled() {
						return nil, errPluginDisabled
					}
					if probeErr == nil {
						snap.AutoApplyHealthVerified = true
					} else {
						applyAutoApplyErrorToSnapshot(&snap, probeErr)
						execErr = probeErr
					}
				}
			}
			if !s.isPluginEnabled() {
				return nil, errPluginDisabled
			}
			if snap.AutoApplyError != "" || snap.AutoApplyFailed > 0 {
				s.lastAutoApplyFailed.Store(true)
			} else if snap.AutoApplyHealthVerified {
				s.lastAutoApplyFailed.Store(false)
			}
			s.notifyTickObserver(snap)
		} else if execErr != nil && !errors.Is(execErr, context.Canceled) {
			snap := TickSnapshot{
				ObservedAt: ranAt,
				Trigger:    "auto",
				Mode:       "auto",
			}
			applyAutoApplyErrorToSnapshot(&snap, execErr)
			s.lastAutoApplyFailed.Store(true)
			s.notifyTickObserver(snap)
		}
	}

	if execErr != nil {
		return rec, execErr
	}
	return rec, nil
}

type defaultKeyVerifier interface {
	VerifyDefaultAPIKey(ctx context.Context) error
}

func (s *Service) evaluateDraftPreviewCached(
	ctx context.Context,
	tempAqCfg telemetry.AccountQualityConfig,
	tempSc telemetry.ScoringConfig,
) ([]AccountScoringOverviewItem, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	draftKey := computePreviewDraftHash(tempSc)
	var gen uint64
	if s.previewCache != nil {
		gen = s.previewCache.Gen()
		if cached, ok := s.previewCache.Get(draftKey); ok {
			return cloneAccountOverviewItems(cached), nil
		}
	}
	sfKey := fmt.Sprintf("%d:%s", gen, draftKey)
	ch := s.previewSFGroup.DoChan(sfKey, func() (any, error) {
		if s.previewCache != nil && s.previewCache.Gen() == gen {
			if cached, ok := s.previewCache.Get(draftKey); ok {
				return cached, nil
			}
		}
		workCtx, cancel := context.WithTimeout(
			telemetry.WithPGClass(context.WithoutCancel(ctx), telemetry.PGClassOLAP),
			overviewSingleflightTimeout,
		)
		defer cancel()
		now := s.nowFunc().UTC().Truncate(time.Second)
		evalRes, err := s.evaluatePoolWithConfig(workCtx, tempAqCfg, now, false, false)
		if err != nil {
			return nil, err
		}
		items := filterAccountsSlice(evalRes.items, OverviewFilter{IncludeDisabled: false})
		if s.previewCache != nil {
			s.previewCache.SetIfGen(draftKey, items, previewCacheTTL, gen)
		}
		return items, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return cloneAccountOverviewItems(res.Val.([]AccountScoringOverviewItem)), nil
	}
}

func computePreviewDraftHash(sc telemetry.ScoringConfig) string {
	norm := sc.Clone()
	effDims := norm.EffectiveDimensions()
	norm.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(effDims.Reliability),
		TTFT:        telemetry.BoolPtr(effDims.TTFT),
		Latency:     telemetry.BoolPtr(effDims.Latency),
		Stability:   telemetry.BoolPtr(effDims.Stability),
		CacheRate:   telemetry.BoolPtr(effDims.CacheRate),
	}
	norm.AlgorithmVersion = norm.EffectiveAlgorithmVersion()
	if len(norm.Scheduling.PinnedAccountIDs) > 1 {
		sort.Slice(norm.Scheduling.PinnedAccountIDs, func(i, j int) bool {
			return norm.Scheduling.PinnedAccountIDs[i] < norm.Scheduling.PinnedAccountIDs[j]
		})
	}
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

func cloneAccountOverviewItems(src []AccountScoringOverviewItem) []AccountScoringOverviewItem {
	if src == nil {
		return nil
	}
	out := make([]AccountScoringOverviewItem, len(src))
	for i, it := range src {
		out[i] = cloneAccountOverviewItem(it)
	}
	return out
}

func applySafeGuardToPlans(plans []PriorityChangePlan, hystStates map[int64]AccountScoringState, alertAccounts []AccountAlertSignal) int {
	blocked := 0
	var blockedIDs map[int64]bool
	for i := range plans {
		p := &plans[i]
		if p.SkipReason != "" {
			continue
		}
		if p.TargetSchedulable == nil || *p.TargetSchedulable {
			continue
		}
		// Block new schedulable=false circuit breaks while persistence safe-guard is active.
		p.TargetSchedulable = nil
		if st, ok := hystStates[p.AccountID]; ok {
			clearCircuitBreakFields(&st)
			hystStates[p.AccountID] = st
		}
		if p.NewPriority == p.OldPriority {
			p.SkipReason = "persistence_safe_guard"
			p.Action = PriorityActionKeep
		} else {
			p.Action = PriorityActionDemote
		}
		if blockedIDs == nil {
			blockedIDs = make(map[int64]bool)
		}
		blockedIDs[p.AccountID] = true
		blocked++
	}
	if len(blockedIDs) > 0 {
		for i := range alertAccounts {
			if blockedIDs[alertAccounts[i].AccountID] {
				alertAccounts[i].PriorityAction = ""
				alertAccounts[i].HysteresisStatus = ""
			}
		}
	}
	return blocked
}

func (s *Service) applySchedulingLocked(
	ctx context.Context,
	req PriorityApplyRequest,
	auth ForwardedAuth,
	trigger string,
	dryRun bool,
	targetFilter map[int64]bool,
) (*PriorityAuditRecord, *poolEvalResult, error, bool, time.Time) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	aqCfg := s.cfgStore.Get()
	if trigger == "auto" && !dryRun {
		if !s.isPluginEnabled() {
			return nil, nil, errPluginDisabled, false, time.Time{}
		}
		sc := aqCfg.EffectiveScoring()
		if !sc.Enabled || !strings.EqualFold(strings.TrimSpace(sc.Scheduling.Mode), "auto") || s.syncClient == nil || !s.syncClient.HasDefaultAPIKey() {
			return nil, nil, nil, false, time.Time{}
		}
	}

	now := s.nowFunc().UTC().Truncate(time.Second)
	var (
		storeGen           uint64
		wasSafeGuardActive bool
	)
	if !dryRun && s.store != nil {
		storeGen = s.store.PurgeGen()
		wasSafeGuardActive = s.persistHealth.IsSafeGuardActive()

		// Step A: Attempt to flush any in-memory pendingState held from a prior transient save failure.
		// Fail-closed on any non-purge error and NEVER overwrite the held pendingState with stale disk state.
		if pending, pGen, hasPending := s.persistHealth.PendingState(); hasPending {
			if pGen != storeGen {
				s.persistHealth.ClearPendingState(pGen)
			} else {
				if wErr := s.store.CheckWritableIfGen(storeGen); wErr != nil {
					if errors.Is(wErr, ErrStorePurged) {
						if trigger == "manual" {
							return nil, nil, errPluginDisabled, false, now
						}
						return nil, nil, nil, false, time.Time{}
					}
					s.persistHealth.RecordStateSaveFailure(wErr, now, nil, storeGen)
					pErr := &PersistenceError{
						Op:   "save_state",
						Code: classifyPersistenceErrorCode(wErr),
						Err:  errors.Join(ErrPersistenceUnavailable, wErr),
					}
					return nil, nil, pErr, false, now
				}
				if flushErr := s.store.SaveStateIfGen(storeGen, *pending); flushErr != nil {
					if errors.Is(flushErr, ErrStorePurged) {
						if trigger == "manual" {
							return nil, nil, errPluginDisabled, false, now
						}
						return nil, nil, nil, false, time.Time{}
					}
					s.persistHealth.RecordStateSaveFailure(flushErr, now, nil, storeGen)
					pErr := &PersistenceError{
						Op:   "save_state",
						Code: classifyPersistenceErrorCode(flushErr),
						Err:  errors.Join(ErrPersistenceUnavailable, flushErr),
					}
					return nil, nil, pErr, false, now
				}
				s.persistHealth.ClearPendingState(storeGen)
			}
		}
	} else if s.store != nil {
		storeGen = s.store.PurgeGen()
	}

	// Step B: Strictly read-only pool evaluation (persistState=false) so alerting always gets fresh signals.
	forceIgnoreCooldown := req.ForceIgnoreCooldown && trigger == "manual"
	bypassDwell := trigger == "manual"
	seq := s.stateMutationSeq.Load()
	evalRes, err := func() (*poolEvalResult, error) {
		s.applyMu.Unlock()
		defer s.applyMu.Lock()
		return s.evaluatePoolWithConfigOpts(ctx, aqCfg, now, forceIgnoreCooldown, bypassDwell, targetFilter, false)
	}()
	if err != nil {
		return nil, nil, err, false, now
	}

	// Re-verify plugin enabled AFTER PG evaluation and BEFORE any Sub2API write (closes TOCTOU disable race).
	if !dryRun && !s.isPluginEnabled() {
		return nil, nil, errPluginDisabled, false, time.Time{}
	}

	latest := s.cfgStore.Get().EffectiveScoring()
	digest := evalRes.scCfg.SchedulingControlDigest()
	invalidated := func(cfg telemetry.ScoringConfig) bool {
		return s.store != nil && storeGen != s.store.PurgeGen() ||
			digest == "" || cfg.SchedulingControlDigest() != digest ||
			trigger == "auto" && (!cfg.Enabled || cfg.Scheduling.Mode != "auto" || !s.syncClient.HasDefaultAPIKey())
	}
	if !dryRun && invalidated(latest) {
		if trigger == "manual" && s.store != nil && storeGen != s.store.PurgeGen() {
			return nil, nil, errPluginDisabled, false, now
		}
		if trigger == "manual" {
			return nil, nil, reject(409, "CONFIG_CHANGED", "调度配置已变化，请重新预演后重试"), false, now
		}
		return nil, nil, nil, false, now
	}
	// Step C: Pre-write Fail-Closed persistence gates (strictly BEFORE ExecutePriorityPlan).
	if !dryRun && s.store != nil {
		if evalRes.stateLoadDegraded {
			s.persistHealth.RecordStateLoadDegraded(evalRes.stateLoadErr, now)
			pErr := &PersistenceError{
				Op:   "load_state",
				Code: classifyPersistenceErrorCode(evalRes.stateLoadErr),
				Err:  errors.Join(ErrStateLoadDegraded, evalRes.stateLoadErr),
			}
			return nil, evalRes, pErr, false, now
		}
		if wErr := s.store.CheckWritableIfGen(storeGen); wErr != nil {
			if errors.Is(wErr, ErrStorePurged) {
				if trigger == "manual" {
					return nil, nil, errPluginDisabled, false, now
				}
				return nil, nil, nil, false, time.Time{}
			}
			s.persistHealth.RecordPrecheckFailure(wErr, now)
			pErr := &PersistenceError{
				Op:   "precheck",
				Code: classifyPersistenceErrorCode(wErr),
				Err:  errors.Join(ErrPersistenceUnavailable, wErr),
			}
			return nil, evalRes, pErr, false, now
		}
	}

	ramp := trigger == "auto" && !dryRun && now.Sub(s.startedAt) >= 0 && now.Sub(s.startedAt) < CutoverRampMinutes*time.Minute
	plans := buildPriorityPlans(evalRes.items, evalRes.scCfg, targetFilter, ramp)
	// A deferred write must not restart an already confirmed dwell sequence.
	for _, plan := range plans {
		if plan.SkipReason != GuardTagCutoverRampDeferred {
			continue
		}
		k := strconv.FormatInt(plan.AccountID, 10)
		prev, st := evalRes.initialState.Accounts[k], evalRes.stateFile.Accounts[k]
		st.PendingTargetTier, st.PendingTargetPrio = prev.PendingTargetTier, prev.PendingTargetPrio
		st.PendingDwellTicks, st.PendingCacheOnly = prev.PendingDwellTicks, prev.PendingCacheOnly
		evalRes.stateFile.Accounts[k] = st
	}

	guard := func(id int64) string {
		cfg := s.cfgStore.Get().EffectiveScoring()
		if !s.isPluginEnabled() || invalidated(cfg) {
			return "config_changed_mid_flight"
		}
		if toPinnedSet(cfg.Scheduling.PinnedAccountIDs)[id] {
			return "pinned_mid_flight"
		}
		return ""
	}
	if !dryRun {
		changed, overflow := s.mutatedAccountIDsSinceLocked(seq)
		stale := seq != s.stateMutationSeq.Load()
		if stale {
			// A pre-intervention snapshot cannot resolve the newer emergency alert.
			evalRes.alertAccounts = nil
			evalRes.alertGroups = nil
		}
		if stale && s.store != nil {
			fresh := s.store.LoadStateDetailed()
			if fresh.Degraded {
				return nil, nil, ErrStateLoadDegraded, false, now
			}
			if _, _, pending := s.persistHealth.PendingState(); pending {
				return nil, nil, ErrPersistenceUnavailable, false, now
			}
			if fresh.State.UpdatedAt.After(evalRes.stateFile.UpdatedAt) {
				evalRes.stateFile.UpdatedAt = fresh.State.UpdatedAt
			}
			for key, st := range fresh.State.Accounts {
				if overflow || changed[st.AccountID] {
					evalRes.stateFile.Accounts[key] = st
				}
			}
		}
		pins := toPinnedSet(latest.Scheduling.PinnedAccountIDs)
		beforePins := toPinnedSet(evalRes.scCfg.Scheduling.PinnedAccountIDs)
		for i := range plans {
			p := &plans[i]
			switch {
			case pins[p.AccountID] && !beforePins[p.AccountID]:
				p.SkipReason = "pinned_mid_flight"
			case overflow || changed[p.AccountID]:
				p.SkipReason = "intervened_mid_flight"
			case p.TargetSchedulable != nil && !*p.TargetSchedulable && (stale || evalRes.topologyUnknown):
				p.SkipReason = "topology_changed_mid_flight"
			default:
				continue
			}
			p.TargetSchedulable = nil
			p.NewPriority = p.OldPriority
			p.PriorityDelta = 0
		}
	}
	// Step D: Safe-guard filter — block new auto schedulable=false circuit breaks during probe recovery tick.
	var persistenceWarnings []string
	if !dryRun && trigger == "auto" && wasSafeGuardActive {
		if blocked := applySafeGuardToPlans(plans, evalRes.hystStates, evalRes.alertAccounts); blocked > 0 {
			persistenceWarnings = append(persistenceWarnings, fmt.Sprintf("safe_guard_blocked_circuit_break:%d", blocked))
		}
	}

	// Step E: Execute against Sub2API and persist state + audit with zero silent error swallowing.
	var changes []PriorityApplyChange
	var execErr error
	if s.syncClient != nil {
		if c, ok := s.syncClient.(*Sub2APIAdminClient); ok && !dryRun {
			changes, execErr = c.ExecutePriorityPlanWithGuard(ctx, plans, auth, false, guard)
		} else {
			changes, execErr = s.syncClient.ExecutePriorityPlan(ctx, plans, auth, dryRun)
		}
	} else {
		changes = buildDryRunChangesFallback(plans, dryRun)
		if !dryRun {
			execErr = ErrAdminCredentialRequired
		}
	}
	if changes == nil {
		changes = []PriorityApplyChange{}
	}

	summary := summarizeApplyChanges(plans, changes)
	runID := generateRunID(now)
	kept := filterAuditChanges(changes, plans, &evalRes.stateFile, trigger == "auto" && !dryRun)
	noop := trigger == "auto" && !dryRun && len(kept) == 0 && len(persistenceWarnings) == 0 && execErr == nil
	saveState := true
	if trigger == "auto" && !dryRun {
		hb, due := s.recordAutoHeartbeat(now, runID, noop, summary)
		evalRes.stateFile.AutoHeartbeat = &hb
		saveState = !noop || due || criticalStateChange(evalRes.initialState, evalRes.stateFile)
	}
	stateSaveFailed := false
	auditAppendFailed := false
	storePurgedMidFlight := false

	// Persist updated state.json ONLY on live apply runs (never mutate EMA/state during dry-run preview).
	// Commit hysteresis anchors & timestamps ONLY for accounts whose priority actually applied.
	if !dryRun {
		for _, ch := range changes {
			switch ch.Status {
			case "applied":
				key := strconv.FormatInt(ch.AccountID, 10)
				st := evalRes.stateFile.Accounts[key]
				if appliedHyst, ok := evalRes.hystStates[ch.AccountID]; ok {
					st = appliedHyst
				}
				st.AccountID = ch.AccountID
				newPrio := ch.NewPriority
				appliedScore := ch.DynamicScore
				appliedAt := now
				st.LastAppliedPriority = &newPrio
				st.LastAppliedScore = &appliedScore
				st.LastAppliedAt = &appliedAt
				st.LastCausalBaseline = ch.Causal.baseline()
				st.ActiveEdgeGuardTags = evalRes.stateFile.Accounts[key].ActiveEdgeGuardTags
				st.LastPriorityChangeAt = &appliedAt
				st.LastProjectedPriority = newPrio
				if evalRes.scCfg.EffectiveAlgorithmVersion() != telemetry.AlgorithmVersionV2 {
					st.LastHeadTierIndex = headTierIndex(newPrio, evalRes.scCfg.Curve)
				}
				evalRes.stateFile.Accounts[key] = st
			case "partial_failed":
				// Never commit CircuitBrokenByPlugin=true when Step 2 (schedulable) failed.
				// Only record priority mutation if Step 1 succeeded and compensation failed.
				if isPriorityApplied(ch) {
					key := strconv.FormatInt(ch.AccountID, 10)
					st := evalRes.stateFile.Accounts[key]
					st.AccountID = ch.AccountID
					newPrio := ch.NewPriority
					appliedAt := now
					st.LastAppliedPriority = &newPrio
					st.LastAppliedAt = &appliedAt
					st.LastPriorityChangeAt = &appliedAt
					st.LastProjectedPriority = newPrio
					if evalRes.scCfg.EffectiveAlgorithmVersion() != telemetry.AlgorithmVersionV2 {
						st.LastHeadTierIndex = headTierIndex(newPrio, evalRes.scCfg.Curve)
					}
					evalRes.stateFile.Accounts[key] = st
				}
			}
		}
		ids := make([]int64, 0, len(evalRes.items))
		for _, item := range evalRes.items {
			ids = append(ids, item.AccountID)
		}
		s.recordMutationLocked(ids, trigger, now)
		if evalRes.stateFile.UpdatedAt.Before(now) {
			evalRes.stateFile.UpdatedAt = now
		}
		if s.store != nil && saveState {
			if saveErr := s.store.SaveStateIfGen(storeGen, evalRes.stateFile); saveErr == nil {
				if trigger == "auto" {
					s.heartbeatMu.Lock()
					s.lastHeartbeatFlushAt = now
					s.heartbeatMu.Unlock()
				}
			} else {
				if errors.Is(saveErr, ErrStorePurged) {
					storePurgedMidFlight = true
				} else {
					stateSaveFailed = true
					code := classifyPersistenceErrorCode(saveErr)
					s.persistHealth.RecordStateSaveFailure(saveErr, now, &evalRes.stateFile, storeGen)
					persistenceWarnings = append(persistenceWarnings, "state_save_failed:"+code)
					s.logger.Warn("failed to persist scoring state after apply", "code", code, "error", saveErr)
				}
			}
		}
	}

	actorType := auth.AuthType
	if actorType == "" {
		if trigger == "auto" {
			actorType = "scheduler"
		} else {
			actorType = "unknown"
		}
	}
	reason := sanitizeInterventionReason(req.Reason)
	if reason == "" {
		if dryRun {
			reason = "dry-run priority projection"
		} else {
			reason = "priority sync apply"
		}
	}

	rec := PriorityAuditRecord{
		SchemaVersion: 2, AlgorithmVersion: evalRes.scCfg.EffectiveAlgorithmVersion(), RunID: runID,
		ExecutedAt:          now.Format(time.RFC3339),
		Trigger:             trigger,
		DryRun:              dryRun,
		ActorAuthType:       actorType,
		Reason:              reason,
		ActiveDimensions:    evalRes.scCfg.ActiveDimensionIDs(),
		DimensionProfile:    evalRes.scCfg.DimensionProfile(),
		EffectiveWeights:    evalRes.scCfg.EffectiveWeightsMap(),
		ScoringProfileHash:  evalRes.scCfg.ScoringProfileHash(),
		PersistenceWarnings: persistenceWarnings,
		Summary:             summary,
		Changes:             changes,
	}

	// Keep skipped outcomes in the immediate response for callers and observers. Persist only actionable entries.
	if s.store != nil && !storePurgedMidFlight && (!noop || len(persistenceWarnings) > 0) {
		audit := rec
		audit.Changes = kept
		appendAudit := s.store.AppendAuditIfGen
		if dryRun {
			appendAudit = s.store.AppendDryRunAuditIfGen
		}
		if auditErr := appendAudit(storeGen, audit); auditErr != nil {
			if errors.Is(auditErr, ErrStorePurged) {
				storePurgedMidFlight = true
			} else if !dryRun {
				auditAppendFailed = true
				code := classifyPersistenceErrorCode(auditErr)
				s.persistHealth.RecordAuditAppendFailure(auditErr, now)
				persistenceWarnings = append(persistenceWarnings, "audit_append_failed:"+code)
				rec.PersistenceWarnings = persistenceWarnings
				s.logger.Warn("failed to append priority audit record", "code", code, "error", auditErr)
			} else {
				s.logger.Warn("failed to append dry-run priority audit record", "error", auditErr)
			}
		}
	}

	if !dryRun && s.store != nil && !storePurgedMidFlight && !stateSaveFailed && !auditAppendFailed {
		if wasDegraded := s.persistHealth.RecordFullPersistSuccess(now); wasDegraded {
			s.resetAutoProbeThrottle()
		}
	}

	if !dryRun && (summary.Applied > 0 || summary.PartialFailed > 0) {
		s.InvalidateCache()
		s.notifyPriorityApplied()
	}

	postWritePersistFailed := stateSaveFailed || auditAppendFailed
	return &rec, evalRes, execErr, postWritePersistFailed, now
}

// RollbackScheduling previews (dry_run=true) or executes (dry_run=false) an idempotent reverse
// rollback of a previously applied priority/schedulable audit batch (or selected account subset).
// Live rollbacks always restore OldPriority before OldSchedulable, clean transient plugin state
// (circuit-break/canary/explore/dwell), and default to pausing auto scheduling mode (dry_run)
// to prevent a 60-second background tick from overwriting the restored state.
func (s *Service) RollbackScheduling(
	ctx context.Context,
	req PriorityRollbackRequest,
	auth ForwardedAuth,
) (*PriorityRollbackResponse, error) {
	targetRunID := strings.TrimSpace(req.RunID)
	if targetRunID == "" {
		return nil, fmt.Errorf("%w: run_id must not be empty", telemetry.ErrInvalidArgument)
	}

	dryRun := req.EffectiveDryRun()

	requestedIDs, err := normalizeRollbackAccountIDs(req.AccountIDs)
	if err != nil {
		return nil, err
	}

	if !dryRun {
		if auth.BearerToken == "" && auth.APIKey == "" && (s.syncClient == nil || !s.syncClient.HasDefaultAPIKey()) {
			return nil, ErrAdminCredentialRequired
		}
	}

	if s.store == nil {
		return nil, errors.New("scoring store not initialized")
	}

	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	storeGen := s.store.PurgeGen()
	rbState, err := s.store.GetRollbackState(targetRunID)
	if err != nil {
		return nil, fmt.Errorf("load audit rollback state: %w", err)
	}
	if rbState == nil || rbState.Target == nil {
		return nil, fmt.Errorf("%w: run_id %q not found", ErrAuditRunNotFound, targetRunID)
	}

	target := rbState.Target
	if target.Trigger == "pin" {
		return nil, fmt.Errorf("%w: pin is not rollbackable", telemetry.ErrInvalidArgument)
	}
	if target.DryRun {
		return nil, fmt.Errorf("%w: target run_id %q was a dry-run and cannot be rolled back", telemetry.ErrInvalidArgument, targetRunID)
	}
	if strings.EqualFold(strings.TrimSpace(target.Trigger), "rollback") {
		return nil, fmt.Errorf("%w: target run_id %q is a rollback batch and cannot be rolled back recursively", telemetry.ErrInvalidArgument, targetRunID)
	}

	appliedByID := make(map[int64]PriorityApplyChange)
	appliedOrder := make([]int64, 0, len(target.Changes))
	for _, ch := range target.Changes {
		if !isRollbackableChange(ch) {
			continue
		}
		if _, exists := appliedByID[ch.AccountID]; !exists {
			appliedOrder = append(appliedOrder, ch.AccountID)
		}
		appliedByID[ch.AccountID] = ch
	}
	if len(appliedOrder) == 0 {
		return nil, fmt.Errorf("%w: target run_id %q has no applied changes to roll back", telemetry.ErrInvalidArgument, targetRunID)
	}

	alreadyRolledBack := rbState.RolledBackAccounts
	if alreadyRolledBack == nil {
		alreadyRolledBack = map[int64]string{}
	}

	var candidateOrder []int64
	if len(requestedIDs) > 0 {
		var missingIDs []int64
		for _, id := range requestedIDs {
			if _, ok := appliedByID[id]; !ok {
				missingIDs = append(missingIDs, id)
			}
		}
		if len(missingIDs) > 0 {
			sort.Slice(missingIDs, func(i, j int) bool { return missingIDs[i] < missingIDs[j] })
			return nil, fmt.Errorf("%w: requested account_ids %v were not applied in run_id %q", telemetry.ErrInvalidArgument, missingIDs, targetRunID)
		}
		candidateOrder = requestedIDs
	} else {
		candidateOrder = appliedOrder
	}

	var skippedAlreadyIDs []int64
	eligibleCount := 0
	for _, id := range candidateOrder {
		if _, done := alreadyRolledBack[id]; done {
			skippedAlreadyIDs = append(skippedAlreadyIDs, id)
		} else {
			eligibleCount++
		}
	}
	if len(skippedAlreadyIDs) > 0 {
		sort.Slice(skippedAlreadyIDs, func(i, j int) bool { return skippedAlreadyIDs[i] < skippedAlreadyIDs[j] })
	}
	if eligibleCount == 0 && !dryRun {
		return nil, buildRollbackConflictError(targetRunID, skippedAlreadyIDs, alreadyRolledBack, rbState.RollbackRunIDs)
	}

	plans := make([]PriorityChangePlan, 0, len(candidateOrder))
	for _, id := range candidateOrder {
		orig := appliedByID[id]
		plan := buildReverseRollbackPlan(orig)
		if _, done := alreadyRolledBack[id]; done {
			plan.SkipReason = "already_rolled_back"
		}
		plans = append(plans, plan)
	}

	now := s.nowFunc().UTC().Truncate(time.Second)
	aqCfg := s.cfgStore.Get()
	scCfg := aqCfg.EffectiveScoring()
	modeBefore := scCfg.Scheduling.Mode
	modeAfter := modeBefore
	pauseAuto := req.EffectivePauseAutoMode()
	pinRolledBack := req.EffectivePinRolledBack()

	actorType := auth.AuthType
	if actorType == "" {
		actorType = "unknown"
	}
	reason := sanitizeInterventionReason(req.Reason)
	if reason == "" {
		if dryRun {
			reason = fmt.Sprintf("dry-run rollback preview of %s", targetRunID)
		} else {
			reason = fmt.Sprintf("rollback of %s", targetRunID)
		}
	}

	var (
		changes             []PriorityApplyChange
		execErr             error
		aborted             bool
		abortReason         string
		baseState           ScoringStateFile
		persistenceWarnings []string
		guardrailWarnings   []string
		skippedPinIDs       []int64
	)

	if dryRun {
		if s.syncClient != nil {
			changes, execErr = s.syncClient.ExecutePriorityPlan(ctx, plans, auth, true)
		} else {
			changes = buildDryRunChangesFallback(plans, true)
		}
	} else {
		// Pre-write Step A: flush pendingState if present and same generation.
		// Fail-closed on any non-purge error and preserve the held pendingState intact.
		if pending, pGen, hasPending := s.persistHealth.PendingState(); hasPending {
			if pGen != storeGen {
				s.persistHealth.ClearPendingState(pGen)
			} else {
				if wErr := s.store.CheckWritableIfGen(storeGen); wErr != nil {
					if errors.Is(wErr, ErrStorePurged) {
						return nil, ErrStorePurged
					}
					s.persistHealth.RecordStateSaveFailure(wErr, now, nil, storeGen)
					return nil, &PersistenceError{
						Op:   "save_state",
						Code: classifyPersistenceErrorCode(wErr),
						Err:  errors.Join(ErrPersistenceUnavailable, wErr),
					}
				}
				if flushErr := s.store.SaveStateIfGen(storeGen, *pending); flushErr != nil {
					if errors.Is(flushErr, ErrStorePurged) {
						return nil, ErrStorePurged
					}
					s.persistHealth.RecordStateSaveFailure(flushErr, now, nil, storeGen)
					return nil, &PersistenceError{
						Op:   "save_state",
						Code: classifyPersistenceErrorCode(flushErr),
						Err:  errors.Join(ErrPersistenceUnavailable, flushErr),
					}
				}
				s.persistHealth.ClearPendingState(storeGen)
			}
		}

		// Pre-write Step B: verify state.json readability BEFORE mutating Sub2API.
		stateRes := s.store.LoadStateDetailed()
		if stateRes.Degraded {
			cause := stateRes.PrimaryErr
			if cause == nil || errors.Is(cause, os.ErrNotExist) {
				cause = firstNonNilErr(stateRes.BackupErr, stateRes.PrimaryErr)
			}
			s.persistHealth.RecordStateLoadDegraded(cause, now)
			return nil, &PersistenceError{
				Op:   "load_state",
				Code: classifyPersistenceErrorCode(cause),
				Err:  errors.Join(ErrStateLoadDegraded, cause),
			}
		}
		if stateRes.RecoveredFromBackup {
			s.logger.Warn("corrupt or missing scoring state.json during rollback; recovered from state.json.bak",
				"state_path", s.store.StatePath(),
				"backup_path", s.store.StateBackupPath(),
				"primary_error", stateRes.PrimaryErr,
			)
		}
		s.persistHealth.RecordStateLoadHealthy()
		baseState = stateRes.State
		if baseState.Accounts == nil {
			baseState.Accounts = make(map[string]AccountScoringState)
		}

		// Pre-write Step C: verify scoring directory & audit file writability BEFORE mutating Sub2API.
		if wErr := s.store.CheckWritableIfGen(storeGen); wErr != nil {
			if errors.Is(wErr, ErrStorePurged) {
				return nil, ErrStorePurged
			}
			s.persistHealth.RecordPrecheckFailure(wErr, now)
			return nil, &PersistenceError{
				Op:   "precheck",
				Code: classifyPersistenceErrorCode(wErr),
				Err:  errors.Join(ErrPersistenceUnavailable, wErr),
			}
		}

		// Reserve all capacity reductions before the first write. Never count a
		// planned recovery as a peer: its upstream write might still fail.
		guard := func(id int64) string {
			if !s.isPluginEnabled() || s.store.PurgeGen() != storeGen {
				return "plugin_disabled"
			}
			if target.Trigger == "intervention" && toPinnedSet(s.cfgStore.Get().EffectiveScoring().Scheduling.PinnedAccountIDs)[id] {
				return "pinned_mid_flight"
			}
			return ""
		}
		var pool *poolEvalResult
		for _, plan := range plans {
			if plan.SkipReason != "" {
				continue
			}
			switch guard(plan.AccountID) {
			case "plugin_disabled":
				return nil, reject(404, "PLUGIN_DISABLED", "插件已停用")
			case "pinned_mid_flight":
				return nil, reject(409, "ACCOUNT_PINNED", "请先取消 Pin 固定")
			}
			if plan.TargetSchedulable == nil || *plan.TargetSchedulable {
				continue
			}
			if pool == nil {
				pool, err = s.evaluatePool(telemetry.WithPGClass(ctx, telemetry.PGClassRealTime), now, false, false)
				if err != nil || pool.stateLoadDegraded {
					return nil, reject(503, "TOPOLOGY_UNAVAILABLE", "无法核实分组余量")
				}
			}
			q := AccountInterventionRequest{Action: "manual_drain", AccountID: plan.AccountID}
			preview, _, _, err := previewIntervention(q, pool, baseState.Accounts[strconv.FormatInt(plan.AccountID, 10)], now, false)
			if err != nil {
				return nil, err
			}
			for _, impact := range preview.GroupImpacts {
				for i := range pool.groups {
					if pool.groups[i].GroupKey == impact.GroupKey {
						pool.groups[i].AvailableAccounts = impact.AvailableAfter
						if impact.AvailableConcurrencyAfter != nil {
							pool.groups[i].AvailableConcurrency = impact.AvailableConcurrencyAfter
							pool.groups[i].AvailableConcurrencyRatioPct = impact.AvailableConcurrencyRatioAfter
						}
					}
				}
			}
		}
		changes, aborted, abortReason, execErr = s.executeRollbackSequential(ctx, plans, auth, guard)
	}
	if changes == nil {
		changes = []PriorityApplyChange{}
	}

	var rollbackItems []AccountScoringOverviewItem
	if cached, ok := s.overviewCache.Get(overviewCacheKeyFull); ok && cached != nil {
		rollbackItems = cached.Accounts
	}
	for i := range changes {
		ch := &changes[i]
		ch.Reason = sanitizeCausalText(ch.Reason, 240)
		ch.Causal = manualSnapshot(*ch, GuardTagManualRollback, reason, scCfg, rollbackItems)
	}
	summary := summarizeApplyChanges(plans, changes)
	var (
		rollbackRunID  string
		pausedAutoMode bool
		newlyPinnedIDs []int64
		pinnedAfter    = append([]int64{}, scCfg.Scheduling.PinnedAccountIDs...)
	)

	if !dryRun {
		rollbackRunID = generateRollbackRunID(now)

		// Collect accounts whose live rollback actually mutated Sub2API (applied or partial_failed).
		mutatedChanges := make([]PriorityApplyChange, 0, summary.Applied+summary.PartialFailed)
		mutatedIDs := make([]int64, 0, summary.Applied+summary.PartialFailed)
		for _, ch := range changes {
			if isRollbackableChange(ch) {
				mutatedChanges = append(mutatedChanges, ch)
				mutatedIDs = append(mutatedIDs, ch.AccountID)
			}
		}

		stateSaveFailed := false
		stateSaved := false
		auditAppendFailed := false
		storePurgedMidFlight := false

		// 1. Clean & refresh state.json ONLY for successfully rolled-back / partially mutated accounts.
		if len(mutatedChanges) > 0 {
			for _, ch := range mutatedChanges {
				key := strconv.FormatInt(ch.AccountID, 10)
				st := baseState.Accounts[key]
				if ch.Status == "applied" {
					resetStateForRollback(&st, ch, appliedByID[ch.AccountID], target, scCfg, now)
				} else if isPriorityApplied(ch) {
					newPrio := ch.NewPriority
					ts := now.UTC()
					st.AccountID = ch.AccountID
					st.LastAppliedPriority = &newPrio
					st.LastAppliedAt = &ts
					st.LastPriorityChangeAt = &ts
					st.LastProjectedPriority = newPrio
					st.LastSeenActiveAt = &ts
				}
				st.LastCausalBaseline = ch.Causal.baseline()
				baseState.Accounts[key] = st
			}
			s.recordMutationLocked(mutatedIDs, "rollback", now)
			baseState.UpdatedAt = now
			if saveErr := s.store.SaveStateIfGen(storeGen, baseState); saveErr != nil {
				if errors.Is(saveErr, ErrStorePurged) {
					storePurgedMidFlight = true
				} else {
					stateSaveFailed = true
					code := classifyPersistenceErrorCode(saveErr)
					s.persistHealth.RecordStateSaveFailure(saveErr, now, &baseState, storeGen)
					persistenceWarnings = append(persistenceWarnings, "state_save_failed:"+code)
					s.logger.Warn("failed to persist scoring state after rollback", "code", code, "error", saveErr)
				}
			} else {
				stateSaved = true
			}

			// 2. Decoupled guardrails:
			//    Step 1: pause_auto_mode (ONLY mutates Mode; never fails due to Pin cap).
			//    Step 2: pin_rolled_back (ONLY mutates PinnedAccountIDs; cap-aware up to 500).
			if s.cfgStore != nil {
				if pauseAuto {
					var didPause bool
					updatedCfg, pauseErr := s.cfgStore.UpdateE(func(cfg *telemetry.AccountQualityConfig) error {
						sc := cfg.EffectiveScoring()
						if strings.EqualFold(strings.TrimSpace(sc.Scheduling.Mode), "dry_run") {
							return errPauseNoOp
						}
						sc.Scheduling.Mode = "dry_run"
						cfg.Scoring = &sc
						didPause = true
						return nil
					})
					if pauseErr != nil {
						if !errors.Is(pauseErr, errPauseNoOp) {
							code := classifyPersistenceErrorCode(pauseErr)
							s.persistHealth.RecordConfigSaveFailure(pauseErr, now)
							guardrailWarnings = append(guardrailWarnings, "pause_auto_mode_failed:"+code)
							persistenceWarnings = append(persistenceWarnings, "config_save_failed:"+code)
							s.logger.Warn("failed to persist rollback pause_auto_mode guardrail", "code", code, "error", pauseErr)
						}
					} else {
						modeAfter = updatedCfg.EffectiveScoring().Scheduling.Mode
						pausedAutoMode = didPause
					}
				}

				if pinRolledBack {
					sortedCandidates := append([]int64(nil), mutatedIDs...)
					sort.Slice(sortedCandidates, func(i, j int) bool { return sortedCandidates[i] < sortedCandidates[j] })

					var (
						newlyPinned []int64
						skippedPin  []int64
						noopPinned  []int64
					)
					updatedCfg, pinErr := s.cfgStore.UpdateE(func(cfg *telemetry.AccountQualityConfig) error {
						sc := cfg.EffectiveScoring()
						// HARD INVARIANT: mutate ONLY sc.Scheduling.PinnedAccountIDs; NEVER touch sc.Scheduling.Mode.
						cur := append([]int64(nil), sc.Scheduling.PinnedAccountIDs...)
						existingPin := toPinnedSet(cur)
						newlyPinned = nil
						skippedPin = nil
						for _, id := range sortedCandidates {
							if id <= 0 || existingPin[id] {
								continue
							}
							if len(cur) < telemetry.MaxPinnedAccountIDs {
								existingPin[id] = true
								cur = append(cur, id)
								newlyPinned = append(newlyPinned, id)
							} else {
								existingPin[id] = true
								skippedPin = append(skippedPin, id)
							}
						}
						if len(newlyPinned) == 0 {
							noopPinned = cur
							return errPinNoOp
						}
						sc.Scheduling.PinnedAccountIDs = cur
						cfg.Scoring = &sc
						return nil
					})
					if pinErr != nil {
						if errors.Is(pinErr, errPinNoOp) {
							if noopPinned != nil {
								pinnedAfter = noopPinned
							}
						} else {
							code := classifyPersistenceErrorCode(pinErr)
							s.persistHealth.RecordConfigSaveFailure(pinErr, now)
							guardrailWarnings = append(guardrailWarnings, "pin_rolled_back_failed:"+code)
							persistenceWarnings = append(persistenceWarnings, "config_save_failed:"+code)
							s.logger.Warn("failed to persist rollback pin_rolled_back guardrail", "code", code, "error", pinErr)
						}
					} else {
						pinnedAfter = append([]int64{}, updatedCfg.EffectiveScoring().Scheduling.PinnedAccountIDs...)
						if len(newlyPinned) > 0 {
							newlyPinnedIDs = newlyPinned
						}
					}
					if len(skippedPin) > 0 {
						skippedPinIDs = skippedPin
						totalCandidate := len(newlyPinned) + len(skippedPin)
						guardrailWarnings = append(guardrailWarnings, fmt.Sprintf(
							"pin_limit_reached: pinned %d, skipped %d of %d rolled-back account(s) (max %d pinned)",
							len(newlyPinned), len(skippedPin), totalCandidate, telemetry.MaxPinnedAccountIDs,
						))
					}
				}
			}
		}

		// 3. Persist rollback audit record with trigger="rollback" and rollback_of_run_id.
		auditRec := PriorityAuditRecord{SchemaVersion: 2, AlgorithmVersion: scCfg.EffectiveAlgorithmVersion(),
			RunID:               rollbackRunID,
			ExecutedAt:          now.Format(time.RFC3339),
			Trigger:             "rollback",
			DryRun:              false,
			ActorAuthType:       actorType,
			Reason:              reason,
			RollbackOfRunID:     targetRunID,
			ActiveDimensions:    scCfg.ActiveDimensionIDs(),
			DimensionProfile:    scCfg.DimensionProfile(),
			EffectiveWeights:    scCfg.EffectiveWeightsMap(),
			ScoringProfileHash:  scCfg.ScoringProfileHash(),
			PersistenceWarnings: persistenceWarnings,
			Summary:             summary,
			Changes:             changes,
		}
		if !storePurgedMidFlight {
			if auditErr := s.store.AppendAuditIfGen(storeGen, auditRec); auditErr != nil {
				if errors.Is(auditErr, ErrStorePurged) {
					storePurgedMidFlight = true
				} else {
					auditAppendFailed = true
					code := classifyPersistenceErrorCode(auditErr)
					s.persistHealth.RecordAuditAppendFailure(auditErr, now)
					persistenceWarnings = append(persistenceWarnings, "audit_append_failed:"+code)
					s.logger.Warn("failed to append rollback audit record", "code", code, "error", auditErr)
				}
			}
		}

		if !storePurgedMidFlight && !stateSaveFailed && !auditAppendFailed && len(persistenceWarnings) == 0 {
			_, _, hasPending := s.persistHealth.PendingState()
			if stateSaved || (!s.persistHealth.IsSafeGuardActive() && !hasPending) {
				if wasDegraded := s.persistHealth.RecordFullPersistSuccess(now); wasDegraded {
					s.resetAutoProbeThrottle()
				}
			}
		}

		if summary.Applied > 0 || summary.PartialFailed > 0 || pausedAutoMode || len(newlyPinnedIDs) > 0 {
			s.InvalidateCache()
			s.notifyPriorityApplied()
		}
	}

	if pinnedAfter == nil {
		pinnedAfter = []int64{}
	}
	var alreadyCopy map[int64]string
	if len(alreadyRolledBack) > 0 {
		alreadyCopy = make(map[int64]string, len(alreadyRolledBack))
		for k, v := range alreadyRolledBack {
			alreadyCopy[k] = v
		}
	}

	resp := &PriorityRollbackResponse{
		RunID:                     rollbackRunID,
		TargetRunID:               targetRunID,
		ExecutedAt:                now.Format(time.RFC3339),
		DryRun:                    dryRun,
		ActorAuthType:             actorType,
		Reason:                    reason,
		SchedulingModeBefore:      modeBefore,
		SchedulingModeAfter:       modeAfter,
		PausedAutoMode:            pausedAutoMode,
		AutoModePauseRequested:    pauseAuto,
		PinnedAccountIDs:          pinnedAfter,
		NewlyPinnedAccountIDs:     newlyPinnedIDs,
		SkippedPinAccountIDs:      skippedPinIDs,
		AlreadyRolledBackAccounts: alreadyCopy,
		SkippedAlreadyRolledBack:  skippedAlreadyIDs,
		GuardrailWarnings:         guardrailWarnings,
		PersistenceWarnings:       persistenceWarnings,
		Aborted:                   aborted,
		AbortReason:               abortReason,
		Summary:                   summary,
		Changes:                   changes,
	}

	if execErr != nil {
		return resp, execErr
	}
	return resp, nil
}

var errPinNoOp = errors.New("pin state unchanged")

// SetAccountPinned atomically adds or removes a single account ID from scoring.scheduling.pinned_account_ids.
// Hard invariants:
//   - NEVER acquires s.applyMu (never blocks behind upstream Sub2API HTTP apply/rollback calls).
//   - NEVER mutates scoring.scheduling.mode (serializes cleanly with RollbackScheduling on ConfigStore.mu).
//   - Skips disk fsync and dual cache invalidation on idempotent no-op (changed == false).
//   - Immediately invalidates both scoring and telemetry caches when changed == true.
func (s *Service) SetAccountPinned(_ context.Context, req SchedulingPinRequest, auth ForwardedAuth) (*SchedulingPinResponse, error) {
	if req.AccountID <= 0 {
		return nil, fmt.Errorf("%w: account_id must be a positive integer", telemetry.ErrInvalidArgument)
	}
	if req.Pinned == nil {
		return nil, fmt.Errorf("%w: pinned is required", telemetry.ErrInvalidArgument)
	}
	reason := strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(reason) > 200 {
		return nil, fmt.Errorf("%w: reason must be at most 200 characters", telemetry.ErrInvalidArgument)
	}
	if s.cfgStore == nil {
		return nil, errors.New("config store is not configured")
	}

	reason = sanitizeInterventionReason(reason)
	var gen uint64
	if s.store != nil {
		gen = s.store.PurgeGen()
	}
	cached, _ := s.overviewCache.Get(overviewCacheKeyFull)
	wantPinned := *req.Pinned
	var changed bool
	var noopCfg telemetry.AccountQualityConfig
	_, updatedCfg, err := s.cfgStore.UpdateVersioned(req.ExpectedConfigVersion, func(cfg *telemetry.AccountQualityConfig) error {
		sc := cfg.EffectiveScoring()
		// HARD INVARIANT: mutate ONLY sc.Scheduling.PinnedAccountIDs; NEVER touch sc.Scheduling.Mode!
		cur := append([]int64(nil), sc.Scheduling.PinnedAccountIDs...)
		idx := -1
		for i, id := range cur {
			if id == req.AccountID {
				idx = i
				break
			}
		}
		if wantPinned {
			if idx < 0 {
				cur = append(cur, req.AccountID)
				changed = true
			}
		} else {
			if idx >= 0 {
				cur = append(cur[:idx], cur[idx+1:]...)
				changed = true
			}
		}
		if !changed {
			noopCfg = cfg.Clone()
			return errPinNoOp
		}
		sc.Scheduling.PinnedAccountIDs = cur
		cfg.Scoring = &sc
		return nil
	})
	if err != nil {
		if errors.Is(err, errPinNoOp) {
			updatedCfg = noopCfg
		} else {
			return nil, err
		}
	}

	if changed {
		s.InvalidateCache()
		s.notifyPriorityApplied()
	}

	now := s.nowFunc().UTC().Truncate(time.Second)
	scAfter := updatedCfg.EffectiveScoring()
	pinnedIDs := append([]int64{}, scAfter.Scheduling.PinnedAccountIDs...)
	actorType := strings.TrimSpace(auth.AuthType)
	if actorType == "" {
		actorType = "unknown"
	}
	s.logger.Info("account pin updated",
		"account_id", req.AccountID,
		"pinned", wantPinned,
		"changed", changed,
		"pinned_count", len(pinnedIDs),
		"scheduling_mode", scAfter.Scheduling.Mode,
		"actor_auth_type", actorType,
		"reason", reason,
	)

	resp := &SchedulingPinResponse{ConfigVersion: updatedCfg.ConfigVersion,
		AccountID:        req.AccountID,
		Pinned:           wantPinned,
		Changed:          changed,
		PinnedAccountIDs: pinnedIDs,
		PinnedCount:      len(pinnedIDs),
		SchedulingMode:   scAfter.Scheduling.Mode,
		UpdatedAt:        now.Format(time.RFC3339),
	}
	if changed && s.store != nil {
		now = s.nowFunc().UTC()
		resp.RunID = fmt.Sprintf("pin-%d-%d-%s", now.UnixNano(), req.AccountID, strings.TrimPrefix(generateRunID(now), "apply-"))
		ch := PriorityApplyChange{AccountID: req.AccountID, PriorityApplied: boolPtr(false), SchedulableApplied: boolPtr(false), Status: "applied", Reason: "pinned"}
		if !wantPinned {
			ch.Reason = "unpinned"
		}
		if reason == "" {
			reason = "pin_account"
			if !wantPinned {
				reason = "unpin_account"
			}
		}
		var pinItems []AccountScoringOverviewItem
		if cached != nil {
			pinItems = cached.Accounts
			for _, a := range cached.Accounts {
				if a.AccountID == req.AccountID {
					ch.AccountName = a.Name
					ch.OldPriority = a.CurrentPriority
					ch.NewPriority = a.CurrentPriority
					ch.OldSchedulable = boolPtr(a.Schedulable)
					ch.NewSchedulable = boolPtr(a.Schedulable)
					break
				}
			}
		}
		ch.Causal = manualSnapshot(ch, GuardTagManualPin, reason, updatedCfg.EffectiveScoring(), pinItems)
		rec := PriorityAuditRecord{SchemaVersion: 2, AlgorithmVersion: updatedCfg.EffectiveScoring().EffectiveAlgorithmVersion(), RunID: resp.RunID, Trigger: "pin", ExecutedAt: now.Format(time.RFC3339Nano), PinnedState: &wantPinned, ActorAuthType: actorType, Reason: reason, Changes: []PriorityApplyChange{ch}}
		if err := s.store.AppendAuditIfGen(gen, rec); err != nil && !errors.Is(err, ErrStorePurged) {
			s.persistHealth.RecordAuditAppendFailure(err, now)
			resp.PersistenceWarnings = []string{"audit_append_failed:" + classifyPersistenceErrorCode(err)}
		}
	}
	return resp, nil
}

func (s *Service) executeRollbackSequential(
	ctx context.Context,
	plans []PriorityChangePlan,
	auth ForwardedAuth, guard func(int64) string,
) (changes []PriorityApplyChange, aborted bool, abortReason string, execErr error) {
	changes = make([]PriorityApplyChange, len(plans))
	if s.syncClient == nil {
		return buildDryRunChangesFallback(plans, false), false, "", ErrAdminCredentialRequired
	}
	if ctx == nil {
		ctx = context.Background()
	}

	abortStatus := 0
	for i, item := range plans {
		if item.SkipReason != "" {
			ch := newBaseApplyChange(item)
			ch.Status = "skipped"
			ch.Reason = item.SkipReason
			changes[i] = ch
			continue
		}
		if aborted {
			ch := newBaseApplyChange(item)
			ch.Status = "failed"
			if abortStatus > 0 {
				ch.Reason = fmt.Sprintf("aborted_upstream_auth_%d", abortStatus)
			} else {
				ch.Reason = "aborted_upstream_auth"
			}
			changes[i] = ch
			continue
		}
		if ctx.Err() != nil {
			ch := newBaseApplyChange(item)
			ch.Status = "failed"
			ch.Reason = "context_canceled"
			changes[i] = ch
			continue
		}

		var subChanges []PriorityApplyChange
		var err error
		if client, ok := s.syncClient.(*Sub2APIAdminClient); ok {
			subChanges, err = client.ExecutePriorityPlanWithGuard(ctx, []PriorityChangePlan{item}, auth, false, guard)
		} else if stopped := guard(item.AccountID); stopped != "" {
			ch := newBaseApplyChange(item)
			ch.Status = "skipped"
			ch.Reason = stopped
			changes[i] = ch
			continue
		} else {
			subChanges, err = s.syncClient.ExecutePriorityPlan(ctx, []PriorityChangePlan{item}, auth, false)
		}
		if len(subChanges) > 0 {
			changes[i] = subChanges[0]
		} else {
			ch := newBaseApplyChange(item)
			ch.Status = "failed"
			if err != nil {
				ch.Reason = err.Error()
			} else {
				ch.Reason = "rollback_execution_failed"
			}
			changes[i] = ch
		}

		if err != nil {
			if errors.Is(err, ErrAdminCredentialRequired) {
				return changes, false, "", err
			}
			if isUpstreamAuthError(err) {
				aborted = true
				execErr = err
				var statusErr interface{ HTTPStatusCode() int }
				if errors.As(err, &statusErr) {
					abortStatus = statusErr.HTTPStatusCode()
				}
				if abortStatus > 0 {
					abortReason = fmt.Sprintf("upstream_auth_failed_%d", abortStatus)
				} else {
					abortReason = "upstream_auth_failed"
				}
				continue
			}
			if execErr == nil {
				execErr = err
			}
		}
	}
	return changes, aborted, abortReason, execErr
}

func buildReverseRollbackPlan(orig PriorityApplyChange) PriorityChangePlan {
	plan := PriorityChangePlan{
		AccountID:    orig.AccountID,
		AccountName:  orig.AccountName,
		OldPriority:  orig.OldPriority,
		NewPriority:  orig.OldPriority,
		DynamicScore: orig.DynamicScore,
		Action:       PriorityActionRollback,
	}
	if isPriorityApplied(orig) {
		plan.OldPriority = orig.NewPriority
		plan.NewPriority = orig.OldPriority
		plan.PriorityDelta = orig.OldPriority - orig.NewPriority
	}
	if isSchedulableApplied(orig) && orig.OldSchedulable != nil {
		if orig.NewSchedulable != nil {
			plan.OldSchedulable = *orig.NewSchedulable
		} else {
			plan.OldSchedulable = !*orig.OldSchedulable
		}
		plan.TargetSchedulable = copyBoolPtr(orig.OldSchedulable)
	}
	return plan
}

func resetStateForRollback(st *AccountScoringState, ch, orig PriorityApplyChange, target *PriorityAuditRecord, scCfg telemetry.ScoringConfig, now time.Time) {
	if st == nil {
		return
	}
	newPrio := ch.NewPriority
	ts := now.UTC()

	st.LastAppliedPriority = &newPrio
	st.LastProjectedPriority = newPrio
	if scCfg.EffectiveAlgorithmVersion() == telemetry.AlgorithmVersionV2 {
		v2Cfg := scCfg.EffectiveV2()
		inferredTier := v2InferTierFromPriority(newPrio, v2Cfg.Tiers)
		st.AssignedTier = inferredTier
		st.LastHeadTierIndex = v2HeadTierIndex(inferredTier)
		if orig.Status != "partial_failed" && st.HealthState == HealthStateQuarantined {
			st.HealthState = ""
		}
		if newPrio < v2Cfg.Tiers.Quarantine {
			st.DemotedSince = nil
		}
	} else {
		st.LastHeadTierIndex = headTierIndex(newPrio, scCfg.Curve)
		tailThresh := scCfg.AntiStarvation.DemotedPriorityThreshold
		if tailThresh <= 0 {
			tailThresh = 500
		}
		if newPrio < tailThresh {
			st.DemotedSince = nil
		}
	}
	// Compensation failed only for priority. No control transition was committed.
	if orig.Status == "partial_failed" {
		return
	}
	enabled := ch.NewSchedulable != nil && *ch.NewSchedulable
	if enabled {
		clearDrain(st)
	}
	dead := 950
	if scCfg.EffectiveAlgorithmVersion() == telemetry.AlgorithmVersionV2 {
		dead = scCfg.EffectiveV2().Tiers.Dead
	}
	if (target == nil || target.InterventionAction != "manual_drain") && (enabled || newPrio < dead) {
		st.LastAuthErrorAt = nil
	}
	if target != nil {
		switch target.InterventionAction {
		case "manual_drain":
			clearDrain(st)
		case "manual_undrain":
			if sliceContainsString(target.WatermarksSet, "auth") {
				st.AuthResetAt = nil
			}
			if sliceContainsString(target.WatermarksSet, "ttft_cb") {
				st.TTFTCBResetAt = nil
			}
			if ch.NewSchedulable != nil && !*ch.NewSchedulable {
				st.ManualDrainedAt = &ts
				st.ManualDrainReason = "rollback of manual_undrain"
				st.PreDrainPriority = &ch.OldPriority
			}
		case "clear_auth_lock":
			st.AuthResetAt = nil
		case "force_unbreak_cb":
			st.TTFTCBResetAt = nil
		}
	}
	st.AccountID = ch.AccountID
	st.LastAppliedScore = nil
	st.LastAppliedAt = &ts
	st.LastPriorityChangeAt = &ts
	st.LastSeenActiveAt = &ts

	// Clear dwell, canary, cold-start explore, and circuit-break fields so no stale state lingers.
	st.PendingTargetTier = ""
	st.PendingTargetPrio = 0
	st.PendingDwellTicks = 0
	st.PendingCacheOnly = false
	st.PendingTTFTCircuitBreakTicks = 0

	clearCircuitBreakFields(st)
	st.CircuitBreakFailCount = 0

	st.CanaryStartedAt = nil
	st.CanaryCooldownUntil = nil
	st.CanaryFailCount = 0
	st.CanaryBaselineSucc = 0
	st.CanaryBaselineHardErrs = 0

	st.ExploreStartedAt = nil
	st.ExploreCooldownUntil = nil
	st.ExploreFailCount = 0
	st.ExploreBaselineSucc = 0
	st.ExploreBaselineHardErrs = 0

	st.ProbeTriggeredAt = nil
	st.LastProbeRecommended = nil
}

func normalizeRollbackAccountIDs(raw []int64) ([]int64, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[int64]struct{}, len(raw))
	out := make([]int64, 0, len(raw))
	for _, id := range raw {
		if id <= 0 {
			return nil, fmt.Errorf("%w: account_ids must contain positive integers (got %d)", telemetry.ErrInvalidArgument, id)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) > maxApplyAccountIDs {
		return nil, fmt.Errorf("%w: account_ids exceeds maximum limit of %d", telemetry.ErrInvalidArgument, maxApplyAccountIDs)
	}
	return out, nil
}

func buildRollbackConflictError(
	targetRunID string,
	conflictingIDs []int64,
	alreadyRolledBack map[int64]string,
	rollbackRunIDs []string,
) *RollbackConflictError {
	filteredMap := make(map[int64]string, len(conflictingIDs))
	rbSet := make(map[string]struct{})
	var rbIDs []string
	for _, id := range conflictingIDs {
		if rbRunID, ok := alreadyRolledBack[id]; ok {
			filteredMap[id] = rbRunID
			if _, seen := rbSet[rbRunID]; !seen && rbRunID != "" {
				rbSet[rbRunID] = struct{}{}
				rbIDs = append(rbIDs, rbRunID)
			}
		}
	}
	if len(rbIDs) == 0 && len(rollbackRunIDs) > 0 {
		rbIDs = append([]string(nil), rollbackRunIDs...)
	}
	msg := fmt.Sprintf("target run %s accounts %v already live-rolled back by %v", targetRunID, conflictingIDs, rbIDs)
	return &RollbackConflictError{
		TargetRunID:        targetRunID,
		ConflictingIDs:     append([]int64(nil), conflictingIDs...),
		RolledBackAccounts: filteredMap,
		RollbackRunIDs:     rbIDs,
		Message:            msg,
	}
}

func generateRollbackRunID(now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("rollback-%s-%s", now.UTC().Format("20060102T150405Z"), hex.EncodeToString(b[:]))
}

type sharedDailyContext struct {
	finGroups     map[int64][]int64
	accounts      []telemetry.AccountRuntimeRow
	accountIDs    []int64
	opsEnabled    bool
	hasOpsEnabled bool
	manualFile    LatencySamplesFile
	hasManualFile bool
}

// GetDailyReport computes or serves a cached daily evaluation report for a given calendar date & timezone.
func (s *Service) GetDailyReport(ctx context.Context, dateStr, tzStr string, refresh bool) (*DailyReport, error) {
	aqCfg := s.cfgStore.Get()
	scCfg := aqCfg.EffectiveScoring()
	now := s.nowFunc().UTC().Truncate(time.Second)
	return s.getDailyReport(ctx, aqCfg, scCfg, dateStr, tzStr, refresh, now, nil)
}

type dailyUsageFinOpsProvider interface {
	QueryDailyUsageAndFinOpsConsistent(
		ctx context.Context,
		accountIDs []int64,
		dayStart, dayEnd time.Time,
	) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error)
}

type finOpsCapabilityReporter interface {
	FinOpsCapability() string
}

type finOpsCostFormulaReporter interface {
	FinOpsCostFormula() string
}

func (s *Service) currentRepoFinOpsCapability() string {
	if rep, ok := s.repo.(finOpsCapabilityReporter); ok {
		return rep.FinOpsCapability()
	}
	return ""
}

func (s *Service) currentRepoFinOpsCostFormula() string {
	if rep, ok := s.repo.(finOpsCostFormulaReporter); ok {
		return rep.FinOpsCostFormula()
	}
	return ""
}

func isCachedDailyFinOpsUpToDate(cached *DailyReport, repoCap, repoFormula string) bool {
	if cached == nil {
		return false
	}
	if repoCap != "" && finopsCapabilityRank(cached.FinOpsCapability) < finopsCapabilityRank(repoCap) {
		return false
	}
	if repoFormula != "" && finopsCostFormulaRank(cached.FinOps.CostFormula) < finopsCostFormulaRank(repoFormula) {
		return false
	}
	return true
}

type dailySFResult struct {
	report *DailyReport
}

type periodSFResult struct {
	report    *PeriodReport
	fromCache bool
}

func (s *Service) getDailyReport(
	ctx context.Context,
	aqCfg telemetry.AccountQualityConfig,
	scCfg telemetry.ScoringConfig,
	dateStr, tzStr string,
	refresh bool,
	now time.Time,
	shared *sharedDailyContext,
) (*DailyReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tz := strings.TrimSpace(tzStr)
	if tz == "" {
		tz = scCfg.Daily.DefaultTimezone
	}
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid timezone %q: %v", telemetry.ErrInvalidArgument, tz, err)
	}

	nowLocal := now.In(loc)

	dateStr = strings.TrimSpace(dateStr)
	if dateStr == "" {
		dateStr = nowLocal.Format("2006-01-02")
	}
	if err := ValidateDateKey(dateStr); err != nil {
		return nil, fmt.Errorf("%w: %v", telemetry.ErrInvalidArgument, err)
	}

	parsedDate, _ := time.Parse("2006-01-02", dateStr)
	dayStartLocal := time.Date(parsedDate.Year(), parsedDate.Month(), parsedDate.Day(), 0, 0, 0, 0, loc)
	dayEndLocal := dayStartLocal.AddDate(0, 0, 1)

	todayStartLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	maxAllowedDay := todayStartLocal.AddDate(0, 0, 1)
	if dayStartLocal.After(maxAllowedDay) {
		return nil, fmt.Errorf("%w: date %q cannot be more than 1 day in the future", telemetry.ErrInvalidArgument, dateStr)
	}

	curPolicyHash := ComputeDailyPolicyHash(aqCfg)

	// Check local snapshot cache unless refresh=true.
	if !refresh {
		if cached, ok := s.loadMatchingDailyCache(dateStr, tz, curPolicyHash, scCfg.Daily.TodayCacheTTLSeconds, now, false); ok {
			return cached, nil
		}
	}

	gen := uint64(0)
	if s.periodCache != nil {
		gen = s.periodCache.Gen()
	}
	sfKey := fmt.Sprintf("%d:daily:%s:%s:%s", gen, dateStr, tz, curPolicyHash)
	if refresh {
		sfKey = fmt.Sprintf("%d:daily-refresh:%s:%s:%s", gen, dateStr, tz, curPolicyHash)
	}

	// Detach caller context inside singleflight so cancelling the leader request never poisons
	// coalesced peers, while allowing cancelled waiters to return immediately via select.
	ch := s.dailySFGroup.DoChan(sfKey, func() (any, error) {
		if !refresh {
			if cached, ok := s.loadMatchingDailyCache(dateStr, tz, curPolicyHash, scCfg.Daily.TodayCacheTTLSeconds, now, false); ok {
				return dailySFResult{report: cached}, nil
			}
		}

		workCtx, cancel := context.WithTimeout(
			telemetry.WithPGClass(context.WithoutCancel(ctx), telemetry.PGClassOLAP),
			dailySingleflightTimeout,
		)
		defer cancel()

		var storeGen uint64
		if s.store != nil {
			storeGen = s.store.PurgeGen()
		}

		dayStartUTC := dayStartLocal.UTC()
		dayEndUTC := dayEndLocal.UTC()

		var accounts []telemetry.AccountRuntimeRow
		var accountIDs []int64
		if shared != nil {
			accounts = shared.accounts
			accountIDs = shared.accountIDs
		} else {
			type windowAccountsProvider interface {
				QueryAccountsForWindow(ctx context.Context, start, end time.Time) ([]telemetry.AccountRuntimeRow, error)
			}
			var accErr error
			if wp, ok := s.repo.(windowAccountsProvider); ok {
				accounts, accErr = wp.QueryAccountsForWindow(workCtx, dayStartUTC, dayEndUTC)
				if accErr != nil {
					// Fail-open: never return HTTP 500 if soft-deleted window discovery times out.
					s.logger.Warn("failed to load window accounts for daily report; falling back to active accounts", "date", dateStr, "error", accErr)
					accounts, accErr = s.repo.QueryAllActiveAccounts(workCtx)
				}
			} else {
				accounts, accErr = s.repo.QueryAllActiveAccounts(workCtx)
			}
			if accErr != nil {
				return nil, accErr
			}
			accountIDs = make([]int64, 0, len(accounts))
			for _, a := range accounts {
				accountIDs = append(accountIDs, a.ID)
			}
		}

		exemptEnabled := scCfg.Reliability.EffectiveExemptNonUpstream()

		var (
			opsEnabled             bool
			hourlyUsage            map[int64][]HourlyUsageRow
			finopsBreakdown        *DailyFinOpsBreakdown
			hourlyErrors           map[int64][]HourlyErrorRow
			schedTests             map[int64]ScheduledTestAggRow
			modelStats             []AccountModelStatsRow
			exactQuantiles         []ExactUsageQuantileRow
			exactQuantilesDegraded bool
			exactQuantilesWarning  string
			manualFile             LatencySamplesFile
		)

		type dailyModelAndExactQuantilesProvider interface {
			QueryDailyModelStatsAndExactQuantiles(ctx context.Context, accountIDs []int64, dayStart, dayEnd time.Time) ([]AccountModelStatsRow, []ExactUsageQuantileRow, error)
		}
		type dailyModelStatsProvider interface {
			QueryAccountModelStatsBatch(ctx context.Context, accountIDs []int64, start, end time.Time) ([]AccountModelStatsRow, error)
		}
		type dailyExactQuantilesProvider interface {
			QueryDailyExactQuantilesBatch(ctx context.Context, accountIDs []int64, dayStart, dayEnd time.Time) ([]ExactUsageQuantileRow, error)
		}

		g, gctx := errgroup.WithContext(workCtx)
		g.SetLimit(3)
		if shared != nil && shared.hasOpsEnabled {
			opsEnabled = shared.opsEnabled
		} else {
			g.Go(func() error {
				v, opsErr := s.repo.IsOpsMonitoringEnabled(gctx)
				if opsErr != nil {
					return opsErr
				}
				opsEnabled = v
				return nil
			})
		}
		g.Go(func() error {
			if fp, ok := s.repo.(dailyUsageFinOpsProvider); ok {
				h, bd, uErr := fp.QueryDailyUsageAndFinOpsConsistent(gctx, accountIDs, dayStartUTC, dayEndUTC)
				if uErr != nil {
					return uErr
				}
				hourlyUsage = h
				finopsBreakdown = bd
				return nil
			}
			v, uErr := s.repo.QueryHourlyUsageBatch(gctx, accountIDs, dayStartUTC, dayEndUTC)
			if uErr != nil {
				return uErr
			}
			hourlyUsage = v
			return nil
		})
		g.Go(func() error {
			v, eErr := s.repo.QueryHourlyErrorsBatch(gctx, accountIDs, dayStartUTC, dayEndUTC, aqCfg.IncludeRecoveredFailovers, exemptEnabled)
			if eErr != nil {
				return eErr
			}
			hourlyErrors = v
			return nil
		})
		g.Go(func() error {
			v, sErr := s.repo.QueryScheduledTestLatencyBatch(gctx, accountIDs, dayStartUTC, dayEndUTC, dayStartUTC)
			if sErr != nil {
				return sErr
			}
			schedTests = v
			return nil
		})
		if combined, ok := s.repo.(dailyModelAndExactQuantilesProvider); ok {
			g.Go(func() error {
				ms, eq, cErr := combined.QueryDailyModelStatsAndExactQuantiles(gctx, accountIDs, dayStartUTC, dayEndUTC)
				if cErr != nil {
					exactQuantilesDegraded = true
					exactQuantilesWarning = "单日精确分位与模型基线查询超时，已降级为小时桶近似估算"
					s.logger.Warn("failed to load consolidated daily model stats & exact quantiles", "date", dateStr, "error", cErr)
					return nil
				}
				modelStats = ms
				exactQuantiles = eq
				return nil
			})
		} else {
			g.Go(func() error {
				mp, ok := s.repo.(dailyModelStatsProvider)
				if !ok {
					return nil
				}
				v, mErr := mp.QueryAccountModelStatsBatch(gctx, accountIDs, dayStartUTC, dayEndUTC)
				if mErr != nil {
					// Fail-open: fall back to absolute daily TTFT/cache bounds if model baseline query fails.
					s.logger.Warn("failed to load daily per-model stats", "date", dateStr, "error", mErr)
					return nil
				}
				modelStats = v
				return nil
			})
			g.Go(func() error {
				qp, ok := s.repo.(dailyExactQuantilesProvider)
				if !ok {
					return nil
				}
				v, qErr := qp.QueryDailyExactQuantilesBatch(gctx, accountIDs, dayStartUTC, dayEndUTC)
				if qErr != nil {
					// Fail-open: fall back to hourly rollup if exact quantile query fails.
					exactQuantilesDegraded = true
					exactQuantilesWarning = "单日精确分位查询超时，已降级为小时桶近似估算"
					s.logger.Warn("failed to load daily exact quantiles", "date", dateStr, "error", qErr)
					return nil
				}
				exactQuantiles = v
				return nil
			})
		}
		if shared != nil && shared.hasManualFile {
			manualFile = shared.manualFile
		} else {
			g.Go(func() error {
				if s.store == nil {
					return nil
				}
				v, loadErr := s.store.LoadLatencySamples()
				if loadErr != nil {
					s.logger.Warn("failed to load manual latency samples for daily report", "error", loadErr)
					return nil
				}
				manualFile = v
				return nil
			})
		}
		if waitErr := g.Wait(); waitErr != nil {
			return nil, waitErr
		}

		if !exemptEnabled && len(hourlyErrors) > 0 {
			hourlyErrors = foldHourlyExemptErrors(hourlyErrors)
		}

		manualByID := filterManualSamplesByWindow(manualFile, dayStartUTC, dayEndUTC)
		var groups map[int64][]int64
		if shared != nil {
			groups = shared.finGroups
		} else {
			v, e := s.reportGroups(workCtx, aqCfg, accountIDs)
			if e != nil {
				return nil, e
			}
			groups = v
		}
		report := BuildDailyReport(DailyBuildInput{AccountGroupIDs: groups,
			Date:                 dateStr,
			Timezone:             tz,
			DayStart:             dayStartUTC,
			DayEnd:               dayEndUTC,
			Now:                  now,
			OpsMonitoringEnabled: opsEnabled,
			Config:               aqCfg,
			Accounts:             accounts,
			HourlyUsage:          hourlyUsage,
			HourlyErrors:         hourlyErrors,
			ScheduledTests:       schedTests,
			ManualSamples:        manualByID,
			ModelStats:           modelStats,
			ExactQuantiles:       exactQuantiles,
			FinOpsBreakdown:      finopsBreakdown,
		})
		if report != nil {
			report.CacheHit = false
			report.ExactQuantilesDegraded = exactQuantilesDegraded
			report.ExactQuantilesWarning = exactQuantilesWarning
			// Persist snapshot when using default timezone and generation has not been invalidated mid-flight,
			// so stale pre-invalidation flights or non-default tz queries never overwrite fresh snapshots.
			// Never persist degraded exact-quantile reports to disk cache so historical days self-heal.
			if !exactQuantilesDegraded && s.store != nil && tz == scCfg.Daily.DefaultTimezone && (s.periodCache == nil || s.periodCache.Gen() == gen) {
				if saveErr := s.store.SaveDailyReportIfGen(storeGen, report, scCfg.Daily.RetentionDays); saveErr != nil && !errors.Is(saveErr, ErrStorePurged) {
					s.logger.Warn("failed to persist daily report snapshot", "date", dateStr, "error", saveErr)
				}
			}
		}
		return dailySFResult{report: report}, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		sfRes := res.Val.(dailySFResult)
		if sfRes.report == nil {
			return nil, nil
		}
		cp := *sfRes.report
		return &cp, nil
	}
}

func (s *Service) loadMatchingDailyCache(
	dateStr, tz, curPolicyHash string,
	todayTTLSec int,
	now time.Time,
	checkRepoCapability bool,
) (*DailyReport, bool) {
	if s.store == nil {
		return nil, false
	}
	cached, found, loadErr := s.store.LoadDailyReport(dateStr, tz)
	if loadErr != nil {
		s.logger.Warn("failed to read cached daily report; recomputing", "date", dateStr, "error", loadErr)
		return nil, false
	}
	if !found || cached == nil {
		return nil, false
	}
	if cached.ExactQuantilesDegraded {
		return nil, false
	}
	if cached.DailyPolicyHash != curPolicyHash {
		return nil, false
	}
	if checkRepoCapability {
		if !isCachedDailyFinOpsUpToDate(cached, s.currentRepoFinOpsCapability(), s.currentRepoFinOpsCostFormula()) {
			return nil, false
		}
	}
	if cached.IsFinalized {
		cp := *cached
		cp.CacheHit = true
		return &cp, true
	}
	if genAt, parseErr := time.Parse(time.RFC3339, cached.GeneratedAt); parseErr == nil {
		ttl := time.Duration(todayTTLSec) * time.Second
		if ttl > 0 && now.Sub(genAt) < ttl {
			cp := *cached
			cp.CacheHit = true
			return &cp, true
		}
	}
	return nil, false
}

// GetPeriodReport loads/computes per-day reports across the resolved period range using a 30s
// in-memory TTLCache, context-isolated singleflight coalescing (DoChan + WithoutCancel),
// bounded concurrency (2 day workers * 3 inner queries <= 6/10 PG connections), and zero-DB
// reuse of finalized matching-policy v3 daily snapshots on disk.
func (s *Service) GetPeriodReport(
	ctx context.Context,
	preset, startDateStr, endDateStr, tzStr string,
	refresh bool,
) (*PeriodReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	aqCfg := s.cfgStore.Get()
	scCfg := aqCfg.EffectiveScoring()
	now := s.nowFunc().UTC().Truncate(time.Second)

	rng, err := ResolvePeriodRange(preset, startDateStr, endDateStr, tzStr, scCfg.Daily.DefaultTimezone, now)
	if err != nil {
		return nil, err
	}

	curPolicyHash := ComputeDailyPolicyHash(aqCfg)
	cacheKey := fmt.Sprintf("period:%s:%s:%s:%s", rng.StartDate, rng.EndDate, rng.Timezone, curPolicyHash)
	gen := uint64(0)
	if s.periodCache != nil {
		gen = s.periodCache.Gen()
		if !refresh {
			if cached, ok := s.periodCache.Get(cacheKey); ok && cached != nil {
				cp := *cached
				cp.Preset = rng.Preset
				cp.CacheHit = true
				return &cp, nil
			}
		}
	}

	sfKey := fmt.Sprintf("%d:%s", gen, cacheKey)
	if refresh {
		sfKey = fmt.Sprintf("%d:period-refresh:%s:%s:%s:%s", gen, rng.StartDate, rng.EndDate, rng.Timezone, curPolicyHash)
	}

	ch := s.periodSFGroup.DoChan(sfKey, func() (any, error) {
		if !refresh && s.periodCache != nil && s.periodCache.Gen() == gen {
			if cached, ok := s.periodCache.Get(cacheKey); ok && cached != nil {
				return periodSFResult{report: cached, fromCache: true}, nil
			}
		}

		workCtx, cancel := context.WithTimeout(
			telemetry.WithPGClass(context.WithoutCancel(ctx), telemetry.PGClassOLAP),
			periodSingleflightTimeout,
		)
		defer cancel()

		var periodStartUTC, periodEndUTC time.Time
		if len(rng.Dates) > 0 && rng.Location != nil {
			ps, _ := time.Parse("2006-01-02", rng.Dates[0])
			pe, _ := time.Parse("2006-01-02", rng.Dates[len(rng.Dates)-1])
			periodStartUTC = time.Date(ps.Year(), ps.Month(), ps.Day(), 0, 0, 0, 0, rng.Location).UTC()
			periodEndUTC = time.Date(pe.Year(), pe.Month(), pe.Day(), 0, 0, 0, 0, rng.Location).AddDate(0, 0, 1).UTC()
		}

		type windowAccountsProvider interface {
			QueryAccountsForWindow(ctx context.Context, start, end time.Time) ([]telemetry.AccountRuntimeRow, error)
		}
		var accounts []telemetry.AccountRuntimeRow
		var accErr error
		if wp, ok := s.repo.(windowAccountsProvider); ok && !periodStartUTC.IsZero() && periodEndUTC.After(periodStartUTC) {
			accounts, accErr = wp.QueryAccountsForWindow(workCtx, periodStartUTC, periodEndUTC)
			if accErr != nil {
				// Fail-open: never return HTTP 500 if soft-deleted window discovery times out on long ranges.
				s.logger.Warn("failed to load window accounts for period report; falling back to active accounts", "preset", rng.Preset, "error", accErr)
				accounts, accErr = s.repo.QueryAllActiveAccounts(workCtx)
			}
		} else {
			accounts, accErr = s.repo.QueryAllActiveAccounts(workCtx)
		}
		if accErr != nil {
			return nil, accErr
		}

		accountIDs := make([]int64, 0, len(accounts))
		for _, a := range accounts {
			accountIDs = append(accountIDs, a.ID)
		}

		dailyReports := make([]*DailyReport, len(rng.Dates))
		isMultiDay := len(rng.Dates) > 1

		// Fast pass: serve finalized matching-policy v3 snapshots (and valid TTL snapshots when !refresh)
		// directly from disk before touching any shared DB queries.
		// On multi-day ranges with refresh=true, immutable finalized v3 snapshots with matching policy
		// are still reused (todayTTLSec=0 skips unfinalized days) unless their recorded FinOpsCapability
		// or CostFormula lags behind the current DB schema capability.
		pendingIdx := make([]int, 0, len(rng.Dates))
		for i, dateStr := range rng.Dates {
			if !refresh {
				if cached, ok := s.loadMatchingDailyCache(dateStr, rng.Timezone, curPolicyHash, scCfg.Daily.TodayCacheTTLSeconds, now, false); ok {
					dailyReports[i] = cached
					continue
				}
			} else if isMultiDay {
				if cached, ok := s.loadMatchingDailyCache(dateStr, rng.Timezone, curPolicyHash, 0, now, true); ok {
					dailyReports[i] = cached
					continue
				}
			}
			pendingIdx = append(pendingIdx, i)
		}

		type periodExactQuantilesProvider interface {
			QueryPeriodExactQuantilesBatch(ctx context.Context, accountIDs []int64, start, end time.Time) ([]ExactUsageQuantileRow, error)
		}
		var (
			periodExactQuantiles []ExactUsageQuantileRow
			periodExactDegraded  bool
			periodExactWarning   string
		)

		// Single-day period ranges (e.g. preset=yesterday / today / 1d custom) already receive
		// exact full-day & pool quantiles from dailyReports[0], avoiding a duplicate DB scan.
		needPeriodExactQuery := isMultiDay && !periodStartUTC.IsZero() && periodEndUTC.After(periodStartUTC)

		groups, groupErr := s.reportGroups(workCtx, aqCfg, accountIDs)
		if groupErr != nil {
			return nil, groupErr
		}
		if len(pendingIdx) > 0 {
			shared := &sharedDailyContext{finGroups: groups,
				accounts:   accounts,
				accountIDs: accountIDs,
			}
			// Pre-fetch opsEnabled, manual latency samples, and (for multi-day ranges) exact period quantiles in parallel.
			preG, preCtx := errgroup.WithContext(workCtx)
			preG.Go(func() error {
				v, oErr := s.repo.IsOpsMonitoringEnabled(preCtx)
				if oErr != nil {
					return oErr
				}
				shared.opsEnabled = v
				shared.hasOpsEnabled = true
				return nil
			})
			preG.Go(func() error {
				if s.store == nil {
					shared.hasManualFile = true
					return nil
				}
				v, loadErr := s.store.LoadLatencySamples()
				if loadErr != nil {
					s.logger.Warn("failed to load manual latency samples for period report", "error", loadErr)
					shared.hasManualFile = true
					return nil
				}
				shared.manualFile = v
				shared.hasManualFile = true
				return nil
			})
			if needPeriodExactQuery {
				preG.Go(func() error {
					qp, ok := s.repo.(periodExactQuantilesProvider)
					if !ok {
						return nil
					}
					v, qErr := qp.QueryPeriodExactQuantilesBatch(preCtx, accountIDs, periodStartUTC, periodEndUTC)
					if qErr != nil {
						periodExactDegraded = true
						periodExactWarning = "周期精确分位查询超时，已降级为日级分位估算"
						s.logger.Warn("failed to load period exact quantiles", "preset", rng.Preset, "error", qErr)
						return nil
					}
					periodExactQuantiles = v
					return nil
				})
			}
			if waitErr := preG.Wait(); waitErr != nil {
				return nil, waitErr
			}

			g, gctx := errgroup.WithContext(workCtx)
			g.SetLimit(2) // Peak DB connections bounded by OLAP bulkhead
			for _, idx := range pendingIdx {
				slot := idx
				d := rng.Dates[slot]
				g.Go(func() error {
					if gErr := gctx.Err(); gErr != nil {
						return gErr
					}
					rep, dErr := s.getDailyReport(gctx, aqCfg, scCfg, d, rng.Timezone, refresh, now, shared)
					if dErr != nil {
						return dErr
					}
					dailyReports[slot] = rep
					return nil
				})
			}
			if waitErr := g.Wait(); waitErr != nil {
				return nil, waitErr
			}
		} else if needPeriodExactQuery {
			if qp, ok := s.repo.(periodExactQuantilesProvider); ok {
				if v, qErr := qp.QueryPeriodExactQuantilesBatch(workCtx, accountIDs, periodStartUTC, periodEndUTC); qErr != nil {
					periodExactDegraded = true
					periodExactWarning = "周期精确分位查询超时，已降级为日级分位估算"
					s.logger.Warn("failed to load period exact quantiles", "preset", rng.Preset, "error", qErr)
				} else {
					periodExactQuantiles = v
				}
			}
		}

		if !periodExactDegraded {
			for _, dr := range dailyReports {
				if dr != nil && dr.ExactQuantilesDegraded {
					periodExactDegraded = true
					periodExactWarning = dr.ExactQuantilesWarning
					break
				}
			}
		}

		rep := BuildPeriodReport(PeriodBuildInput{AccountGroupIDs: groups,
			Preset:         rng.Preset,
			StartDate:      rng.StartDate,
			EndDate:        rng.EndDate,
			Dates:          rng.Dates,
			Timezone:       rng.Timezone,
			Now:            now,
			Config:         aqCfg,
			Accounts:       accounts,
			DailyReports:   dailyReports,
			ExactQuantiles: periodExactQuantiles,
		})
		if rep != nil {
			rep.ExactQuantilesDegraded = periodExactDegraded
			rep.ExactQuantilesWarning = periodExactWarning
		}
		if rep != nil && s.periodCache != nil {
			rep.CacheHit = false
			s.periodCache.SetIfGen(cacheKey, rep, periodCacheTTL, gen)
		}
		return periodSFResult{report: rep, fromCache: false}, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		sfRes := res.Val.(periodSFResult)
		if sfRes.report == nil {
			return nil, nil
		}
		cp := *sfRes.report
		cp.Preset = rng.Preset
		cp.CacheHit = sfRes.fromCache
		return &cp, nil
	}
}

// ListDailyDates lists all locally persisted daily snapshots in reverse chronological order.
func (s *Service) ListDailyDates() ([]DailyDateIndexItem, error) {
	if s.store == nil {
		return []DailyDateIndexItem{}, nil
	}
	return s.store.ListDailyDates()
}

// ListAudit returns up to limit recent priority sync / dry-run audit records.
func (s *Service) ListAudit(limit int) ([]PriorityAuditRecord, error) {
	if s.store == nil {
		return []PriorityAuditRecord{}, nil
	}
	return s.store.ListAudit(limit)
}

// ListAuditFiltered returns paginated audit records optionally filtered by trigger,
// enriched with bidirectional rollback link metadata.
func (s *Service) ListAuditFiltered(opts AuditListOptions) (AuditListResult, error) {
	if s.store == nil {
		trigger := strings.ToLower(strings.TrimSpace(opts.Trigger))
		if trigger == "" {
			trigger = "all"
		}
		limit := opts.Limit
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		offset := opts.Offset
		if offset < 0 {
			offset = 0
		}
		return AuditListResult{
			Limit:   limit,
			Offset:  offset,
			Trigger: trigger,
			Entries: []PriorityAuditRecord{},
		}, nil
	}
	res, e := s.store.ListAuditFiltered(opts)
	if hb := res.Heartbeat; hb != nil {
		s.heartbeatMu.RLock()
		h := s.heartbeat
		s.heartbeatMu.RUnlock()
		hb.LastTickAt, hb.LastNoopAt, hb.LastAppliedAt = formatTimeOpt(h.LastTickAt), formatTimeOpt(h.LastNoopAt), formatTimeOpt(h.LastAppliedAt)
		hb.LastAppliedRunID, hb.NoopTicksSinceLastChange = h.LastAppliedRunID, h.NoopTicksSinceLastChange
	}
	return res, e
}

// AddLatencySamples validates and persists operator/probe latency samples locally, then invalidates cache.
func (s *Service) AddLatencySamples(samples []ManualLatencySample) (int, error) {
	if len(samples) == 0 {
		return 0, fmt.Errorf("%w: samples must not be empty", telemetry.ErrInvalidArgument)
	}
	if len(samples) > maxManualSampleBatch {
		return 0, fmt.Errorf("%w: samples exceeds maximum batch size of %d", telemetry.ErrInvalidArgument, maxManualSampleBatch)
	}
	for i, sample := range samples {
		if sample.AccountID <= 0 {
			return 0, fmt.Errorf("%w: samples[%d].account_id must be positive", telemetry.ErrInvalidArgument, i)
		}
		if sample.LatencyMs < 0 || sample.LatencyMs > maxManualLatencyMs {
			return 0, fmt.Errorf("%w: samples[%d].latency_ms must be between 0 and %d", telemetry.ErrInvalidArgument, i, maxManualLatencyMs)
		}
		if err := validateManualSampleStatus(sample.Status); err != nil {
			return 0, fmt.Errorf("%w: samples[%d].status: %v", telemetry.ErrInvalidArgument, i, err)
		}
	}
	if s.store == nil {
		return 0, fmt.Errorf("scoring store not initialized")
	}
	storeGen := s.store.PurgeGen()
	accepted, err := s.store.AddLatencySamplesIfGen(storeGen, samples, s.nowFunc().UTC())
	if err != nil {
		return 0, err
	}
	s.InvalidateCache()
	return accepted, nil
}

// GetLatencySamples returns stored manual latency samples (optionally filtered to one account).
func (s *Service) GetLatencySamples(accountID int64) (*LatencySamplesSummary, error) {
	if accountID < 0 {
		return nil, fmt.Errorf("%w: account_id must be positive", telemetry.ErrInvalidArgument)
	}
	if s.store == nil {
		return &LatencySamplesSummary{
			SamplesByAccount: map[string][]ManualLatencySample{},
		}, nil
	}
	file, err := s.store.LoadLatencySamples()
	if err != nil {
		return nil, err
	}
	filtered := make(map[string][]ManualLatencySample)
	total := 0
	if accountID > 0 {
		key := strconv.FormatInt(accountID, 10)
		if list, ok := file.SamplesByAccount[key]; ok && len(list) > 0 {
			cp := append([]ManualLatencySample(nil), list...)
			filtered[key] = cp
			total = len(cp)
		}
	} else {
		for k, list := range file.SamplesByAccount {
			cp := append([]ManualLatencySample(nil), list...)
			filtered[k] = cp
			total += len(cp)
		}
	}
	updatedAt := ""
	if !file.UpdatedAt.IsZero() {
		updatedAt = file.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return &LatencySamplesSummary{
		UpdatedAt:        updatedAt,
		AccountCount:     len(filtered),
		TotalSamples:     total,
		SamplesByAccount: filtered,
	}, nil
}

// RunScheduledTick executes one background scoring cycle for SchedulerRunner.
// In auto mode with SUB2API_ADMIN_API_KEY configured, runs live ApplyScheduling("auto").
// Otherwise refreshes EMA state in dry-run mode with zero writes to Sub2API.
func (s *Service) RunScheduledTick(ctx context.Context) error {
	if !s.isPluginEnabled() {
		return errPluginDisabled
	}
	sc := s.cfgStore.Get().EffectiveScoring()
	if !sc.Enabled {
		return nil
	}
	if s.AutoApplyReady() {
		dryRun := false
		rec, err := s.ApplyScheduling(
			telemetry.WithPGClass(ctx, telemetry.PGClassRealTime),
			PriorityApplyRequest{
				DryRun: &dryRun,
				Reason: "scheduled auto-apply",
			},
			ForwardedAuth{AuthType: "scheduler"},
			"auto",
		)
		if err != nil {
			return err
		}
		if rec != nil {
			for _, w := range rec.PersistenceWarnings {
				if strings.HasPrefix(w, "state_save_failed:") || strings.HasPrefix(w, "audit_append_failed:") {
					return errAutoApplyPersistenceSaveFailed
				}
			}
			if rec.Summary.Failed > 0 {
				return errAutoApplyPartialFailure
			}
		}
		return nil
	}
	// In dry-run mode, advance EMA & persist ScoringProfileHash cleanly on the fixed scheduler cadence.
	// Evaluate without blocking interventions. Commit the observation only if
	// its snapshot is still current, never replacing a pending live save.
	seq := s.stateMutationSeq.Load()
	gen := s.overviewCache.Gen()
	var storeGen uint64
	if s.store != nil {
		storeGen = s.store.PurgeGen()
	}
	now := s.nowFunc().UTC().Truncate(time.Second)
	evalRes, err := s.evaluatePool(telemetry.WithPGClass(ctx, telemetry.PGClassRealTime), now, false, false)
	if err != nil {
		return err
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if !s.isPluginEnabled() {
		return errPluginDisabled
	}
	if seq != s.stateMutationSeq.Load() || gen != s.overviewCache.Gen() {
		return nil
	}
	if s.store != nil && !evalRes.stateLoadDegraded {
		if _, _, pending := s.persistHealth.PendingState(); pending {
			return nil
		}
		if err := s.store.SaveStateIfGen(storeGen, evalRes.stateFile); err != nil {
			if !errors.Is(err, ErrStorePurged) {
				s.logger.Warn("failed to persist scoring state", "error", err)
			}
			return nil
		}
		ids := make([]int64, 0, len(evalRes.items))
		for _, a := range evalRes.items {
			ids = append(ids, a.AccountID)
		}
		s.recordMutationLocked(ids, "observation", now)
	}
	resp := s.buildOverviewResponse(evalRes, now)
	s.overviewCache.SetIfGen(overviewCacheKeyFull, resp, overviewCacheTTL, gen)
	return nil
}

// RunHealthInspectTick runs a strictly read-only pool evaluation for proactive alerting when
// auto-apply is disabled (dry_run, !AutoApplyReady(), or !scoring.enabled).
// Guarantees: 0 Sub2API Admin API writes, 0 scoring/state.json writes, 0 priority-audit.jsonl writes,
// and does not acquire applyMu.
func (s *Service) RunHealthInspectTick(ctx context.Context) error {
	if !s.isPluginEnabled() {
		return errPluginDisabled
	}
	now := s.nowFunc().UTC().Truncate(time.Second)
	sc := s.cfgStore.Get().EffectiveScoring()
	missingAutoKey := sc.Enabled && strings.EqualFold(strings.TrimSpace(sc.Scheduling.Mode), "auto") && !s.AutoApplyReady()

	gen := s.overviewCache.Gen()
	evalRes, err := s.evaluatePool(telemetry.WithPGClass(ctx, telemetry.PGClassRealTime), now, false, false)
	if err != nil {
		if missingAutoKey && s.isPluginEnabled() {
			s.lastAutoApplyFailed.Store(true)
			s.notifyTickObserver(TickSnapshot{
				ObservedAt:     now,
				Trigger:        "health_inspect",
				Mode:           "auto",
				AutoApplyError: "admin_credential_required",
			})
		}
		return err
	}
	if evalRes.scCfg.Enabled {
		resp := s.buildOverviewResponse(evalRes, now)
		s.overviewCache.SetIfGen(overviewCacheKeyFull, resp, overviewCacheTTL, gen)
	}
	if !s.isPluginEnabled() {
		return errPluginDisabled
	}
	snap := TickSnapshot{
		ObservedAt: now,
		Trigger:    "health_inspect",
		Mode:       evalRes.scCfg.Scheduling.Mode,
		OpsEnabled: evalRes.opsEnabled,
		Accounts:   cloneAccountAlertSignals(evalRes.alertAccounts),
		Groups:     cloneGroupCapacitySignals(evalRes.alertGroups),
	}
	if missingAutoKey {
		snap.Mode = "auto"
		snap.AutoApplyError = "admin_credential_required"
		s.lastAutoApplyFailed.Store(true)
	}
	s.notifyTickObserver(snap)
	return nil
}

// -----------------------------------------------------------------------------
// Internal Pool Evaluation & Helper Functions
// -----------------------------------------------------------------------------

type poolEvalResult struct {
	initialState          ScoringStateFile
	bridge                resolvedModelHealthBridge
	topoInputs            []GroupTopologyAccountInput
	topologyUnknown       bool
	items                 []AccountScoringOverviewItem
	groups                []GroupSLATopologyItem
	groupSummary          GroupTopologySummary
	groupTopologyDegraded bool
	groupTopologyWarning  string
	stateFile             ScoringStateFile
	stateLoadDegraded     bool
	stateLoadErr          error
	hystStates            map[int64]AccountScoringState
	groupsByID            map[int64]GroupMeta
	opsEnabled            bool
	aqCfg                 telemetry.AccountQualityConfig
	scCfg                 telemetry.ScoringConfig
	alertAccounts         []AccountAlertSignal
	alertGroups           []GroupCapacitySignal
}

func (s *Service) evaluatePool(
	ctx context.Context,
	now time.Time,
	forceIgnoreCooldown bool,
	persistState bool,
) (*poolEvalResult, error) {
	return s.evaluatePoolWithConfigOpts(ctx, s.cfgStore.Get(), now, forceIgnoreCooldown, false, nil, persistState)
}

func (s *Service) evaluatePoolWithConfig(
	ctx context.Context,
	aqCfg telemetry.AccountQualityConfig,
	now time.Time,
	forceIgnoreCooldown bool,
	persistState bool,
) (*poolEvalResult, error) {
	return s.evaluatePoolWithConfigOpts(ctx, aqCfg, now, forceIgnoreCooldown, false, nil, persistState)
}

func (s *Service) evaluatePoolWithConfigOpts(
	ctx context.Context,
	aqCfg telemetry.AccountQualityConfig,
	now time.Time,
	forceIgnoreCooldown bool,
	bypassDwell bool,
	targetFilter map[int64]bool,
	persistState bool,
) (*poolEvalResult, error) {
	snap, err := s.fetchPoolSnapshot(ctx, aqCfg, nil, now)
	if err != nil {
		return nil, err
	}
	res, err := evaluatePoolFromSnapshot(snap, snap.UsageMap, aqCfg, poolEvalOpts{ForceIgnoreCooldown: forceIgnoreCooldown, BypassDwell: bypassDwell, TargetFilter: targetFilter})
	if err == nil {
		res.initialState = snap.StateFile
		s.publishBridgeDiagnostics(res, now)
	}
	if err == nil && persistState && !snap.StateLoadDegraded && s.store != nil {
		if e := s.store.SaveStateIfGen(snap.StateGen, res.stateFile); e != nil && !errors.Is(e, ErrStorePurged) {
			s.logger.Warn("failed to persist scoring state", "error", e)
		}
	}
	return res, err
}

type poolDataSnapshot struct {
	Bridge                             *ModelHealthBridgeSnapshot
	Now, TestWindowStart, TestLookback time.Time
	Accounts                           []telemetry.AccountRuntimeRow
	OpsEnabled                         bool
	UsageMap                           map[int64]MultiWindowUsageRow
	CandUsageMap                       map[int64]MultiWindowUsageRow // What-If 双阈值单扫复用；nil 时回退 UsageMap
	ErrorMap                           map[int64]MultiWindowErrorRow
	SchedTestMap                       map[int64]ScheduledTestAggRow
	GroupMap                           map[int64][]int64
	GroupsByID                         map[int64]GroupMeta
	TopoDegraded                       bool
	TopoWarning                        string
	ModelStatsRows                     []AccountModelStatsRow
	ManualFile                         LatencySamplesFile
	StateFile                          ScoringStateFile // 每次评估前深拷贝，绝不原地修改
	StateLoadDegraded                  bool
	StateLoadErr                       error
	StateGen                           uint64
}

type poolEvalOpts struct {
	ForceIgnoreCooldown bool
	BypassDwell         bool
	TargetFilter        map[int64]bool
	WhatIfSteadyState   bool // true 时对称跳过多 tick CB 确认，产出稳态预期供 Baseline vs Candidate 公平对比
}

func (s *Service) fetchPoolSnapshot(ctx context.Context, aqCfg telemetry.AccountQualityConfig, cand *telemetry.AccountQualityConfig, now time.Time) (*poolDataSnapshot, error) {
	scCfg := aqCfg.EffectiveScoring()
	var candUsageMap map[int64]MultiWindowUsageRow
	isV2 := scCfg.EffectiveAlgorithmVersion() == telemetry.AlgorithmVersionV2

	accounts, err := s.repo.QueryAllActiveAccounts(ctx)
	if err != nil {
		return nil, err
	}
	accountIDs := make([]int64, 0, len(accounts))
	for _, a := range accounts {
		accountIDs = append(accountIDs, a.ID)
	}

	shortStart := now.Add(-time.Duration(scCfg.Windows.ShortMinutes) * time.Minute)
	medStart := now.Add(-time.Duration(scCfg.Windows.MediumMinutes) * time.Minute)
	longStart := now.Add(-time.Duration(scCfg.Windows.LongMinutes) * time.Minute)

	testWindowStart := now.Add(-minTestWindowHours * time.Hour)
	if longStart.Before(testWindowStart) {
		testWindowStart = longStart
	}
	testLookback := now.Add(-testLookbackDays * 24 * time.Hour)

	var (
		opsEnabled        bool
		usageMap          map[int64]MultiWindowUsageRow
		errorMap          map[int64]MultiWindowErrorRow
		schedTestMap      map[int64]ScheduledTestAggRow
		groupMap          map[int64][]int64
		groupsByID        map[int64]GroupMeta
		topoDegraded      bool
		topoWarning       string
		modelStatsRows    []AccountModelStatsRow
		manualFile        LatencySamplesFile
		stateFile         ScoringStateFile
		stateLoadDegraded bool
		stateLoadErr      error
		stateGen          uint64
	)
	if s.store != nil {
		stateGen = s.store.PurgeGen()
	}

	type accountGroupsMetaProvider interface {
		QueryAccountGroupsMeta(ctx context.Context, accountIDs []int64) (*AccountGroupsMetaResult, error)
	}
	type accountGroupsProvider interface {
		QueryAccountGroupsMap(ctx context.Context, accountIDs []int64) (map[int64][]int64, error)
	}
	type modelStatsProvider interface {
		QueryAccountModelStatsBatch(ctx context.Context, accountIDs []int64, start, end time.Time) ([]AccountModelStatsRow, error)
	}

	exemptEnabled := scCfg.Reliability.EffectiveExemptNonUpstream()

	func() {
		if s.store == nil {
			stateFile = ScoringStateFile{SchemaVersion: 1, Accounts: make(map[string]AccountScoringState)}
			return
		}
		res := s.store.LoadStateDetailed()
		if res.Degraded {
			cause := res.PrimaryErr
			if cause == nil || errors.Is(cause, os.ErrNotExist) {
				cause = firstNonNilErr(res.BackupErr, res.PrimaryErr)
			}
			stateLoadDegraded = true
			stateLoadErr = cause
			if cand == nil {
				s.persistHealth.RecordStateLoadDegraded(cause, now)
			}
			s.logger.Warn("failed to load scoring state; continuing read-only in degraded mode without clobbering disk", "error", cause)
			stateFile = emptyScoringState()
			return
		}
		if res.RecoveredFromBackup {
			s.logger.Warn("corrupt or missing scoring state.json; recovered from state.json.bak",
				"state_path", s.store.StatePath(),
				"backup_path", s.store.StateBackupPath(),
				"primary_error", res.PrimaryErr,
			)
		}
		if cand == nil {
			s.persistHealth.RecordStateLoadHealthy()
		}
		stateFile = res.State
		return
	}()

	authWM, ttftWM := map[int64]time.Time{}, map[int64]time.Time{}
	minTime := longStart
	if testLookback.Before(minTime) {
		minTime = testLookback
	}
	for _, id := range accountIDs {
		st := stateFile.Accounts[strconv.FormatInt(id, 10)]
		if st.AuthResetAt != nil && st.AuthResetAt.After(minTime) {
			authWM[id] = *st.AuthResetAt
		}
		if st.TTFTCBResetAt != nil && st.TTFTCBResetAt.After(longStart) {
			ttftWM[id] = *st.TTFTCBResetAt
		}
	}
	marked, _ := s.repo.(WatermarkedFeatureRepository)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	groupsReady := make(chan struct{})
	g.Go(func() error {
		v, err := s.repo.IsOpsMonitoringEnabled(gctx)
		if err != nil {
			return err
		}
		opsEnabled = v
		return nil
	})
	g.Go(func() error {
		var v map[int64]MultiWindowErrorRow
		var err error
		if marked != nil && len(authWM) > 0 {
			v, err = marked.QueryErrorsMultiWindowBatchWithWatermarks(gctx, accountIDs, longStart, medStart, shortStart, now, aqCfg.IncludeRecoveredFailovers, exemptEnabled, authWM)
		} else {
			v, err = s.repo.QueryErrorsMultiWindowBatch(gctx, accountIDs, longStart, medStart, shortStart, now, aqCfg.IncludeRecoveredFailovers, exemptEnabled)
		}
		if err != nil {
			return err
		}
		errorMap = v
		return nil
	})
	g.Go(func() error {
		var v map[int64]ScheduledTestAggRow
		var err error
		if marked != nil && len(authWM) > 0 {
			v, err = marked.QueryScheduledTestLatencyBatchWithWatermarks(gctx, accountIDs, testWindowStart, now, testLookback, authWM)
		} else {
			v, err = s.repo.QueryScheduledTestLatencyBatch(gctx, accountIDs, testWindowStart, now, testLookback)
		}
		if err != nil {
			return err
		}
		schedTestMap = v
		return nil
	})
	g.Go(func() error {
		defer close(groupsReady)
		if mp, ok := s.repo.(accountGroupsMetaProvider); ok {
			res, grpErr := mp.QueryAccountGroupsMeta(gctx, accountIDs)
			if grpErr != nil {
				// Fail-open: never return 500; fall back to platform-level aggregation and surface degraded flag.
				s.logger.Warn("failed to load account groups metadata", "error", grpErr)
				topoDegraded = true
				topoWarning = "分组元数据查询暂时不可用，当前按平台聚合降级展示拓扑"
				return nil
			}
			if res != nil {
				groupMap = res.AccountGroupIDs
				groupsByID = res.GroupsByID
				if res.SchemaFallback == "account_groups_only" {
					topoDegraded = true
					topoWarning = "检测到旧版数据库表结构（缺少 groups 元数据列），分组名称与倍率已降级展示"
				}
			}
			return nil
		}
		gp, ok := s.repo.(accountGroupsProvider)
		if !ok {
			return nil
		}
		v, grpErr := gp.QueryAccountGroupsMap(gctx, accountIDs)
		if grpErr != nil {
			// Fail-open: fall back to platform-level peer priority detection if account_groups query fails.
			s.logger.Warn("failed to load account groups map for peer priority check", "error", grpErr)
			topoDegraded = true
			topoWarning = "分组元数据查询暂时不可用，当前按平台聚合降级展示拓扑"
			return nil
		}
		groupMap = v
		if len(v) > 0 {
			groupsByID = make(map[int64]GroupMeta)
			for _, gids := range v {
				for _, gid := range gids {
					if _, exists := groupsByID[gid]; !exists {
						groupsByID[gid] = GroupMeta{
							ID:             gid,
							Name:           fmt.Sprintf("Group #%d", gid),
							RateMultiplier: 1.0,
							RateKnown:      false,
						}
					}
				}
			}
		}
		return nil
	})
	g.Go(func() error {
		var v map[int64]MultiWindowUsageRow
		var err error
		if dual, ok := s.repo.(GroupAwareUsageRepository); ok {
			select {
			case <-groupsReady:
			case <-gctx.Done():
				return gctx.Err()
			}
			thresholds := func(sc telemetry.ScoringConfig) map[int64]int {
				m := make(map[int64]int, len(accounts))
				for _, acc := range accounts {
					m[acc.ID] = ResolveAccountEffectivePolicy(resolveAccountGroupKeys(groupMap[acc.ID], acc.Platform), sc).TTFTCircuitBreakAvgMs
				}
				return m
			}
			var cm map[int64]int
			if cand != nil {
				cm = thresholds(cand.EffectiveScoring())
			}
			v, candUsageMap, err = dual.QueryUsageMultiWindowBatchDualThresholds(gctx, accountIDs, longStart, medStart, shortStart, now, scCfg.EffectiveV2().TTFTCircuitBreakAvgMs, thresholds(scCfg), cm, ttftWM)
		} else if marked != nil && len(ttftWM) > 0 {
			v, err = marked.QueryUsageMultiWindowBatchWithWatermarks(gctx, accountIDs, longStart, medStart, shortStart, now, scCfg.EffectiveV2().TTFTCircuitBreakAvgMs, ttftWM)
		} else {
			v, err = s.repo.QueryUsageMultiWindowBatch(gctx, accountIDs, longStart, medStart, shortStart, now, scCfg.EffectiveV2().TTFTCircuitBreakAvgMs)
		}
		if err != nil {
			return err
		}
		usageMap = v
		return nil
	})
	if isV2 || cand != nil {
		g.Go(func() error {
			mp, ok := s.repo.(modelStatsProvider)
			if !ok {
				return nil
			}
			var v []AccountModelStatsRow
			var mErr error
			if marked != nil && len(ttftWM) > 0 {
				v, mErr = marked.QueryAccountModelStatsBatchWithWatermarks(gctx, accountIDs, longStart, now, ttftWM)
			} else {
				v, mErr = mp.QueryAccountModelStatsBatch(gctx, accountIDs, longStart, now)
			}
			if mErr != nil {
				// Fail-open: fall back to absolute TTFT/cache thresholds if model stats query fails.
				s.logger.Warn("failed to load per-model stats for v2 peer baselines", "error", mErr)
				return nil
			}
			modelStatsRows = v
			return nil
		})
	}
	g.Go(func() error {
		if s.store == nil {
			return nil
		}
		v, loadErr := s.store.LoadLatencySamples()
		if loadErr != nil {
			s.logger.Warn("failed to load manual latency samples", "error", loadErr)
			return nil
		}
		manualFile = v
		return nil
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}

	return &poolDataSnapshot{Bridge: s.snapshotBridge(), Now: now, TestWindowStart: testWindowStart, TestLookback: testLookback, Accounts: accounts, OpsEnabled: opsEnabled, UsageMap: usageMap, CandUsageMap: candUsageMap, ErrorMap: errorMap, SchedTestMap: schedTestMap, GroupMap: groupMap, GroupsByID: groupsByID, TopoDegraded: topoDegraded, TopoWarning: topoWarning, ModelStatsRows: modelStatsRows, ManualFile: manualFile, StateFile: stateFile, StateLoadDegraded: stateLoadDegraded, StateLoadErr: stateLoadErr, StateGen: stateGen}, nil
}
func evaluatePoolFromSnapshot(snap *poolDataSnapshot, usageMap map[int64]MultiWindowUsageRow, aqCfg telemetry.AccountQualityConfig, opts poolEvalOpts) (*poolEvalResult, error) {
	forceIgnoreCooldown, bypassDwell, targetFilter := opts.ForceIgnoreCooldown, opts.BypassDwell, opts.TargetFilter
	now := snap.Now
	testWindowStart := snap.TestWindowStart
	testLookback := snap.TestLookback
	accounts := snap.Accounts
	opsEnabled := snap.OpsEnabled
	errorMap := snap.ErrorMap
	schedTestMap := snap.SchedTestMap
	groupMap := snap.GroupMap
	groupsByID := snap.GroupsByID
	topoDegraded := snap.TopoDegraded
	topoWarning := snap.TopoWarning
	modelStatsRows := snap.ModelStatsRows
	manualFile := snap.ManualFile
	stateFile := snap.StateFile
	stateLoadDegraded := snap.StateLoadDegraded
	stateLoadErr := snap.StateLoadErr
	stateFile.Accounts = maps.Clone(stateFile.Accounts)
	scCfg := aqCfg.EffectiveScoring()
	curProfileHash := scCfg.ScoringProfileHash()
	isV2 := scCfg.EffectiveAlgorithmVersion() == telemetry.AlgorithmVersionV2

	exemptEnabled := scCfg.Reliability.EffectiveExemptNonUpstream()
	if stateFile.Accounts == nil {
		stateFile.Accounts = make(map[string]AccountScoringState)
	}
	profileChanged := stateFile.ScoringProfileHash != "" && stateFile.ScoringProfileHash != curProfileHash

	if isV2 {
		return evaluatePoolFromSnapshotV2(
			accounts, usageMap, errorMap, schedTestMap, groupMap, groupsByID, topoDegraded, topoWarning, modelStatsRows,
			manualFile, stateFile, opsEnabled, aqCfg, scCfg, curProfileHash,
			profileChanged, testWindowStart, testLookback, now,
			forceIgnoreCooldown, bypassDwell, targetFilter, opts.WhatIfSteadyState,
			stateLoadDegraded, stateLoadErr, resolveBridge(snap.Bridge, scCfg.EffectiveAntiNoiseV2(), now),
		)
	}

	pinnedSet := toPinnedSet(scCfg.Scheduling.PinnedAccountIDs)
	probeBudgetRemaining := computeRemainingProbeBudget(stateFile, scCfg.AntiStarvation.ProbeBudgetPerHour, now)
	probeP := scCfg.AntiStarvation.ProbePriority
	if probeP <= 0 {
		probeP = 180
	}
	peerMinPrioByGroup, peerMinPrioByPlatform := computePeerMinPriorities(accounts, groupMap)
	hasPartialTarget := len(targetFilter) > 0

	items := make([]AccountScoringOverviewItem, 0, len(accounts))
	alertAccounts := make([]AccountAlertSignal, 0, len(accounts))
	topoInputs := make([]GroupTopologyAccountInput, 0, len(accounts))
	hystStates := make(map[int64]AccountScoringState, len(accounts))
	for _, acc := range accounts {
		inTarget := !hasPartialTarget || targetFilter[acc.ID]
		idStr := strconv.FormatInt(acc.ID, 10)
		uRow := usageMap[acc.ID]
		eRow := errorMap[acc.ID]
		shortWin := engApplyExemptPolicyWindow(combineWindowTelemetry(uRow.Short, eRow.Short), exemptEnabled)
		medWin := engApplyExemptPolicyWindow(combineWindowTelemetry(uRow.Medium, eRow.Medium), exemptEnabled)
		longWin := engApplyExemptPolicyWindow(combineWindowTelemetry(uRow.Long, eRow.Long), exemptEnabled)

		manualSamples := manualFile.SamplesByAccount[idStr]
		latSig := mergeLatencySignal(
			schedTestMap[acc.ID],
			manualSamples,
			shortWin,
			testWindowStart,
			testLookback,
			now, stateFile.Accounts[idStr].AuthResetAt,
		)

		prevState := stateFile.Accounts[idStr]
		prevState.AccountID = acc.ID
		if acc.Schedulable {
			clearDrain(&prevState)
		}
		if pinnedSet[acc.ID] {
			clearCircuitBreakFields(&prevState)
			prevState.CircuitBreakFailCount = 0
			prevState.PendingTTFTCircuitBreakTicks = 0
		}
		if profileChanged {
			// Reset EMA, head-tier baseline, and score anchor when scoring dimension/weight profile changes,
			// while preserving priority application & anti-starvation cooldown timestamps.
			prevState.HasEMA = false
			prevState.EMAScore = 0
			prevState.LastRawScore = 0
			prevState.LastAppliedScore = nil
			prevState.LastHeadTierIndex = -1
		}

		evalOut, afterEvalState := EvaluateAccount(AccountEvalInput{
			Account:                  acc,
			OpsMonitoringEnabled:     opsEnabled,
			IncludeRecoveredFailover: aqCfg.IncludeRecoveredFailovers,
			AuthImmediateUnhealthy:   aqCfg.AuthErrorImmediateUnhealthy,
			Thresholds:               aqCfg.Thresholds,
			Short:                    shortWin,
			Medium:                   medWin,
			Long:                     longWin,
			Latency:                  latSig,
		}, prevState, scCfg, now)

		var targetRaw int
		if !profileChanged && acc.Priority > 0 {
			targetRaw = MapScoreToPriorityWithState(evalOut.DynamicScore, acc.Priority, scCfg.Curve)
		} else {
			targetRaw = MapScoreToPriority(evalOut.DynamicScore, scCfg.Curve)
		}

		isRateLimited := acc.RateLimitResetAt != nil && acc.RateLimitResetAt.After(now)
		isOverloaded := acc.OverloadUntil != nil && acc.OverloadUntil.After(now)
		isTempUnsched := acc.TempUnschedulableUntil != nil && acc.TempUnschedulableUntil.After(now)
		longAllAuthFailed := longWin.ErrorAuthCount > 0 && longWin.SuccessCount == 0
		recentAuthErr := aqCfg.AuthErrorImmediateUnhealthy && (shortWin.ErrorAuthCount > 0 || medWin.ErrorAuthCount > 0 || longAllAuthFailed)

		// Track auth error lock timestamp so AuthLockMinutes protects against premature recovery of dead keys.
		if recentAuthErr || sliceContainsString(evalOut.Reasons, "probe_auth_failed") {
			t := now
			afterEvalState.LastAuthErrorAt = &t
		} else if shortWin.SuccessCount >= 2 && shortWin.ErrorAuthCount == 0 {
			afterEvalState.LastAuthErrorAt = nil
		}

		peerMinPrio := resolvePeerMinPriority(acc, groupMap[acc.ID], peerMinPrioByGroup, peerMinPrioByPlatform)
		peerHasHead := peerMinPrio > 0 && peerMinPrio < acc.Priority && peerMinPrio <= probeP

		hystOut, finalState := ApplyHysteresis(HysteresisInput{
			AccountID:            acc.ID,
			CurrentPriority:      acc.Priority,
			TargetPriorityRaw:    targetRaw,
			DynamicScore:         evalOut.DynamicScore,
			PrevEMAScore:         prevState.EMAScore,
			HasPrevEMA:           prevState.HasEMA,
			LastAppliedScore:     copyFloat64Ptr(prevState.LastAppliedScore),
			IsFatal:              evalOut.IsFatal,
			IsBalanceExhausted:   evalOut.IsBalanceExhausted,
			ProbeAllFailed:       evalOut.ProbeAllFailed,
			IsPinned:             pinnedSet[acc.ID],
			SkipPriorityAdjust:   evalOut.SkipPriorityAdjust,
			AccountRuntimeStatus: acc.Status,
			Schedulable:          acc.Schedulable,
			IsRateLimitedNow:     isRateLimited,
			IsOverloadedNow:      isOverloaded,
			IsTempUnschedNow:     isTempUnsched,
			RecentAuthError:      recentAuthErr,
			ShortWindowRequests:  shortWin.TotalRequests(),
			MediumWindowRequests: medWin.TotalRequests(),
			LongWindowRequests:   longWin.TotalRequests(),
			PeerHasHeadTraffic:   peerHasHead,
			ForceIgnoreCooldown:  forceIgnoreCooldown && inTarget,
			ProbeBudgetRemaining: probeBudgetRemaining,
		}, afterEvalState, scCfg, now)

		if inTarget && hystOut.ConsumedProbeBudget && probeBudgetRemaining > 0 {
			probeBudgetRemaining--
		}

		seenAt := now
		finalState.AccountID = acc.ID
		finalState.LastSeenActiveAt = &seenAt
		finalState.LastHeadTierIndex = headTierIndex(hystOut.ProjectedPriority, scCfg.Curve)
		hystStates[acc.ID] = finalState

		// For partial manual apply (len(targetFilter) > 0), preserve unselected accounts'
		// persisted state verbatim instead of advancing EMA or overwriting fields.
		if inTarget {
			// For accounts not applying a priority change in this tick, persist EMA & observed state
			// WITHOUT committing simulated LastPriorityChangeAt / ProbeTriggeredAt / unapplied LastProjectedPriority.
			obsState := afterEvalState
			obsState.AccountID = acc.ID
			if obsState.LastProjectedPriority <= 0 {
				obsState.LastProjectedPriority = acc.Priority
			}
			obsState.LastHeadTierIndex = headTierIndex(acc.Priority, scCfg.Curve)
			obsState.LastSeenActiveAt = &seenAt
			tailThresh := scCfg.AntiStarvation.DemotedPriorityThreshold
			if tailThresh <= 0 {
				tailThresh = 500
			}
			effectiveTailThresh := tailThresh
			if peerHasHead && medWin.TotalRequests() == 0 && probeP+100 < effectiveTailThresh {
				effectiveTailThresh = probeP + 100
			}
			hystUpdateDemotedTracking(&obsState, acc.Priority, effectiveTailThresh, now)
			if obsState.DemotedSince != nil && prevState.DemotedSince == nil &&
				prevState.LastAppliedPriority != nil && *prevState.LastAppliedPriority == acc.Priority {
				if prevState.LastAppliedAt != nil && prevState.LastAppliedAt.Before(now) {
					t := prevState.LastAppliedAt.UTC()
					obsState.DemotedSince = &t
				} else if prevState.LastPriorityChangeAt != nil && prevState.LastPriorityChangeAt.Before(now) {
					t := prevState.LastPriorityChangeAt.UTC()
					obsState.DemotedSince = &t
				}
			}
			stateFile.Accounts[idStr] = obsState
		}

		passRatePct := computeTestPassRatePct(latSig)
		probeRec := evalOut.ProbeRecommended || hystOut.ProbeRecommended
		probeReason := evalOut.ProbeReason
		if probeReason == "" {
			probeReason = hystOut.ProbeReason
		}

		longU := uRow.Long
		longTotalInput := telemetry.ComputeCacheTotalInputTokens(longU.InputTokens, longU.CacheCreationTokens, longU.CacheReadTokens)
		cacheHitRatePct := telemetry.ComputeCacheHitRatePct(longU.CacheReadTokens, longTotalInput)
		scoringCacheHitRatePct := copyFloat64Ptr(evalOut.Breakdown.CacheHitRatePct)
		longTPSEff, longTPSAvg, longTPSP50, longTPSSamples, longTPSSrc := telemetry.ResolveEffectiveTPS(
			longU.TPSSampleCount, longU.TPSOutputTokens, longU.TPSDecodeMs, longU.TPSP50,
			longU.E2ETPSSampleCount, longU.E2ETPSOutputTokens, longU.E2ETPSDurationMs,
		)
		effTPS := copyFloat64Ptr(evalOut.Breakdown.TPSValue)
		if effTPS == nil {
			effTPS = longTPSEff
		}
		avgTPS := copyFloat64Ptr(evalOut.Breakdown.TPSAvg)
		if avgTPS == nil {
			avgTPS = longTPSAvg
		}
		p50TPS := copyFloat64Ptr(evalOut.Breakdown.TPSP50)
		if p50TPS == nil {
			p50TPS = longTPSP50
		}
		tpsSrc := evalOut.Breakdown.TPSSource
		if tpsSrc == "" {
			tpsSrc = longTPSSrc
		}
		tpsSamp := evalOut.Breakdown.TPSSampleCount
		if tpsSamp == 0 {
			tpsSamp = longTPSSamples
		}
		tpsOutTok := longU.TPSOutputTokens
		tpsEffMs := longU.TPSDecodeMs
		if tpsSrc == telemetry.TPSSourceE2EFallback || (tpsOutTok == 0 && longU.E2ETPSOutputTokens > 0) {
			tpsOutTok = longU.E2ETPSOutputTokens
			tpsEffMs = longU.E2ETPSDurationMs
		}

		accGroupIDs := append([]int64{}, groupMap[acc.ID]...)
		gKeys := resolveAccountGroupKeys(accGroupIDs, acc.Platform)
		accGroupNames := resolveAccountGroupNames(accGroupIDs, groupsByID)
		var concPtr *int
		if acc.ConcurrencyKnown {
			c := acc.Concurrency
			concPtr = &c
		}

		v1Item := AccountScoringOverviewItem{
			AccountID:        acc.ID,
			Name:             acc.Name,
			Platform:         acc.Platform,
			Type:             acc.Type,
			Status:           acc.Status,
			Schedulable:      acc.Schedulable,
			CurrentPriority:  acc.Priority,
			GroupIDs:         accGroupIDs,
			GroupKeys:        append([]string(nil), gKeys...),
			GroupNames:       accGroupNames,
			Concurrency:      concPtr,
			ConcurrencyKnown: acc.ConcurrencyKnown,
			DynamicScore:     evalOut.DynamicScore,
			RawScore:         evalOut.RawScore,
			EMAScore:         evalOut.EMAScore,
			Confidence:       evalOut.ConfidenceLabel,
			ScoreBreakdown:   evalOut.Breakdown,
			WindowSamples: WindowSampleSummary{
				ShortRequests:  shortWin.TotalRequests(),
				MediumRequests: medWin.TotalRequests(),
				LongRequests:   longWin.TotalRequests(),
			},
			LatencyMsLatest:               copyInt64Ptr(evalOut.LatencyMsLatest),
			LatencyMsAvg:                  copyInt64Ptr(latSig.AvgLatencyMs),
			LatencyMsP50:                  copyInt64Ptr(latSig.P50LatencyMs),
			LatencyMsP95:                  copyInt64Ptr(latSig.P95LatencyMs),
			LatencyMsAgeSec:               copyInt64Ptr(evalOut.LatencyMsAgeSec),
			LatencySource:                 evalOut.LatencySource,
			ScheduledTestPassRatePct:      passRatePct,
			ScheduledTestBalanceFailCount: latSig.WindowBalanceFailCount,
			CacheHitRatePct:               cacheHitRatePct,
			ScoringCacheHitRatePct:        scoringCacheHitRatePct,
			InputTokens:                   longU.InputTokens,
			CacheReadTokens:               longU.CacheReadTokens,
			CacheCreationTokens:           longU.CacheCreationTokens,
			CacheTotalInputTokens:         longTotalInput,
			OutputTokens:                  longU.OutputTokens,
			TPSSampleCount:                tpsSamp,
			TPSAvg:                        avgTPS,
			TPSP50:                        p50TPS,
			TPSEffective:                  effTPS,
			TPSSource:                     tpsSrc,
			TPSOutputTokens:               tpsOutTok,
			TPSDecodeMs:                   tpsEffMs,
			TPSPenalty:                    evalOut.Breakdown.TPSPenalty,
			TTFTPenalty:                   evalOut.Breakdown.TTFTPenalty,
			ProbeRecommended:              probeRec,
			ProbeReason:                   probeReason,
			TargetPriorityRaw:             targetRaw,
			ProjectedPriority:             hystOut.ProjectedPriority,
			PriorityDelta:                 hystOut.PriorityDelta,
			PriorityDirection:             hystOut.PriorityDirection,
			PriorityAction:                hystOut.PriorityAction,
			HysteresisStatus:              hystOut.HysteresisStatus,
			CooldownRemainingSec:          hystOut.CooldownRemainingSec,
			Pinned:                        pinnedSet[acc.ID],
			DemotedSince:                  formatTimeOpt(finalState.DemotedSince),
			LastAppliedAt:                 formatTimeOpt(finalState.LastAppliedAt),
			LastAppliedPriority:           copyIntPtr(finalState.LastAppliedPriority),
			Reasons:                       mergeStringSlices(evalOut.Reasons, hystOut.Reasons),
		}

		v1AuthDead := evalOut.IsFatal && (sliceContainsString(evalOut.Reasons, "auth_error_detected") || sliceContainsString(evalOut.Reasons, "probe_auth_failed"))
		v1Health := HealthStateHealthy
		if v1AuthDead || evalOut.IsFatal {
			v1Health = HealthStateDead
		} else if evalOut.IsBalanceExhausted {
			v1Health = HealthStateQuarantined
		}
		v1Item.HealthState = v1Health
		v1Item.ScoreBreakdown.PrevEMAScore = prevState.EMAScore
		v1Item.ScoreBreakdown.PriorScore = scCfg.Reliability.PriorScore
		v1Item.Causal = BuildCausalSnapshot(v1Item, prevState)
		v1Item.Causal.setWindowMetrics(longWin)
		setControls(&v1Item, afterEvalState, v1AuthDead, scCfg, now)
		items = append(items, v1Item)
		v2Cfg := scCfg.EffectiveV2()
		confirmTicks := v2Cfg.TTFTCircuitBreakConfirmTicks
		if confirmTicks <= 0 {
			confirmTicks = 3
		}
		alertAccounts = append(alertAccounts, AccountAlertSignal{
			AccountID:                    acc.ID,
			Name:                         acc.Name,
			Platform:                     acc.Platform,
			Status:                       acc.Status,
			Schedulable:                  acc.Schedulable,
			Priority:                     acc.Priority,
			GroupIDs:                     append([]int64(nil), accGroupIDs...),
			GroupKeys:                    append([]string(nil), gKeys...),
			GroupNames:                   append([]string(nil), accGroupNames...),
			HealthState:                  v1Health,
			RawHealthState:               v1Health,
			DynamicScore:                 evalOut.DynamicScore,
			ConfirmedAuthDead:            v1AuthDead,
			IsBalanceExhausted:           evalOut.IsBalanceExhausted,
			PriorityAction:               hystOut.PriorityAction,
			HysteresisStatus:             hystOut.HysteresisStatus,
			BurstSuccesses:               uRow.BurstSuccessCount,
			BurstHardErrors:              eRow.BurstHardErrorCount,
			BurstVisibleHardErrors:       eRow.BurstVisibleHardErrorCount,
			ShortVisibleHardErrors:       computeShortVisibleHardErrors(shortWin),
			ShortTotalRequests:           shortWin.TotalRequests(),
			ShortSuccesses:               shortWin.SuccessCount,
			ShortAuthErrors:              shortWin.ErrorAuthCount,
			LatestProbeStatus:            latSig.LatestStatus,
			ShortTTFTAvgMs:               copyIntPtr(shortWin.TTFTAvgMs),
			TTFTCircuitBreakAvgMs:        v2Cfg.TTFTCircuitBreakAvgMs,
			TTFTCircuitBreakConfirmTicks: confirmTicks,
			IsRateLimitedNow:             isRateLimited,
			IsOverloadedNow:              isOverloaded,
			ManualDrained:                prevState.ManualDrainedAt != nil,
			IsTempUnschedNow:             isTempUnsched,
			ErrorMessage:                 derefString(acc.ErrorMessage),
			Reasons:                      mergeStringSlices(evalOut.Reasons, hystOut.Reasons),
		})
		topoInputs = append(topoInputs, GroupTopologyAccountInput{
			Item:             v1Item,
			RuntimeStatus:    acc.Status,
			Schedulable:      acc.Schedulable,
			RawHealthState:   v1Health,
			IsTempUnschedNow: isTempUnsched,
			IsRateLimitedNow: isRateLimited,
			IsOverloadedNow:  isOverloaded,
			ManualDrained:    prevState.ManualDrainedAt != nil,
			Concurrency:      acc.Concurrency,
			ConcurrencyKnown: acc.ConcurrencyKnown,
			GroupIDs:         accGroupIDs,
			GroupKeys:        gKeys,
		})
	}

	stateFile.UpdatedAt = now
	if !hasPartialTarget || stateFile.ScoringProfileHash == "" {
		stateFile.ScoringProfileHash = curProfileHash
	}
	topoGroups, topoSummary := BuildGroupSLATopology(topoInputs, groupsByID, scCfg, now)

	return &poolEvalResult{bridge: resolvedModelHealthBridge{Status: "disabled"},
		items:                 items,
		groups:                topoGroups,
		topoInputs:            topoInputs,
		topologyUnknown:       topoDegraded && groupMap == nil,
		groupSummary:          topoSummary,
		groupTopologyDegraded: topoDegraded,
		groupTopologyWarning:  topoWarning,
		stateFile:             stateFile,
		stateLoadDegraded:     stateLoadDegraded,
		stateLoadErr:          stateLoadErr,
		hystStates:            hystStates,
		groupsByID:            groupsByID,
		opsEnabled:            opsEnabled,
		aqCfg:                 aqCfg,
		scCfg:                 scCfg,
		alertAccounts:         alertAccounts,
		alertGroups:           topologySignals(topoGroups, topoInputs),
	}, nil
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func computeShortVisibleHardErrors(w WindowTelemetry) int64 {
	authVis := w.ErrorAuthCount - w.ErrorAuthRecovered
	if authVis < 0 {
		authVis = 0
	}
	toVis := w.ErrorTimeoutCount - w.ErrorTimeoutRecovered
	if toVis < 0 {
		toVis = 0
	}
	e5xxVis := w.Error5xxCount - w.Error5xxRecovered
	if e5xxVis < 0 {
		e5xxVis = 0
	}
	return authVis + toVis + e5xxVis
}

func buildGroupCapacitySignals(accounts []AccountAlertSignal, groupsByID map[int64]GroupMeta) []GroupCapacitySignal {
	type accBucket struct {
		platform      string
		key           string
		groupID       *int64
		displayName   string
		totalActive   int
		available     int
		dead          int
		quarantined   int
		circuitBroken int
		unavailable   []int64
	}
	buckets := make(map[string]*accBucket)
	ensureBucket := func(key string, gid *int64, display string) *accBucket {
		b, ok := buckets[key]
		if !ok {
			b = &accBucket{key: key, groupID: gid, displayName: display}
			buckets[key] = b
		}
		return b
	}

	for _, acc := range accounts {
		stNorm := strings.ToLower(strings.TrimSpace(acc.Status))
		if stNorm == "disabled" {
			continue
		}
		health := acc.RawHealthState
		if health == "" {
			health = acc.HealthState
		}
		isAvail := IsAccountTrulyAvailable(stNorm, health, acc.Schedulable, acc.CircuitBrokenByPlugin, acc.IsTempUnschedNow, acc.IsRateLimitedNow, acc.IsOverloadedNow, acc.ManualDrained)
		var targets []*accBucket
		if len(acc.GroupIDs) > 0 {
			for _, gid := range acc.GroupIDs {
				idCopy := gid
				key := CanonicalGroupKey(gid)
				display := fmt.Sprintf("Group #%d", gid)
				if meta, ok := groupsByID[gid]; ok && strings.TrimSpace(meta.Name) != "" {
					display = strings.TrimSpace(meta.Name)
				}
				targets = append(targets, ensureBucket(key, &idCopy, display))
			}
		} else {
			plat := strings.ToLower(strings.TrimSpace(acc.Platform))
			if plat == "" {
				plat = "unknown"
			}
			key := CanonicalPlatformGroupKey(plat)
			targets = append(targets, ensureBucket(key, nil, "Platform:"+plat))
		}

		for _, b := range targets {
			if b.platform == "" {
				b.platform = acc.Platform
				if b.groupID != nil && groupsByID[*b.groupID].Platform != "" {
					b.platform = groupsByID[*b.groupID].Platform
				}
			}
			b.totalActive++
			if isAvail {
				b.available++
			} else {
				b.unavailable = append(b.unavailable, acc.AccountID)
			}
			if health == HealthStateDead {
				b.dead++
			}
			if health == HealthStateQuarantined {
				b.quarantined++
			}
			if acc.CircuitBrokenByPlugin {
				b.circuitBroken++
			}
		}
	}

	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]GroupCapacitySignal, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		out = append(out, GroupCapacitySignal{Platform: b.platform,
			GroupKey:              b.key,
			GroupID:               b.groupID,
			DisplayName:           b.displayName,
			TotalActiveAccounts:   b.totalActive,
			AvailableAccounts:     b.available,
			DeadAccounts:          b.dead,
			QuarantinedAccounts:   b.quarantined,
			CircuitBrokenAccounts: b.circuitBroken,
			UnavailableAccountIDs: b.unavailable,
		})
	}
	return out
}

func applyAutoApplyErrorToSnapshot(snap *TickSnapshot, err error) {
	if snap == nil || err == nil {
		return
	}
	var authErr *UpstreamAuthError
	switch {
	case errors.As(err, &authErr) && authErr != nil:
		snap.AutoApplyHTTPStatus = authErr.StatusCode
		snap.AutoApplyError = fmt.Sprintf("upstream_auth_failed_%d", authErr.StatusCode)
	case errors.Is(err, ErrAdminCredentialRequired):
		snap.AutoApplyError = "admin_credential_required"
	case errors.Is(err, ErrUpstreamUnreachable):
		snap.AutoApplyError = "upstream_unreachable"
	case errors.Is(err, ErrStateLoadDegraded):
		snap.AutoApplyError = "state_load_degraded"
	case errors.Is(err, ErrPersistenceUnavailable):
		snap.AutoApplyError = "persistence_precheck_failed"
	case errors.Is(err, context.DeadlineExceeded):
		snap.AutoApplyError = "tick_timeout"
	default:
		snap.AutoApplyError = "auto_apply_exec_error"
	}
}

func buildAutoTickSnapshot(now time.Time, evalRes *poolEvalResult, rec *PriorityAuditRecord, execErr error, postPersistFailed bool) TickSnapshot {
	accounts := cloneAccountAlertSignals(evalRes.alertAccounts)
	snap := TickSnapshot{
		ObservedAt: now,
		Trigger:    "auto",
		Mode:       evalRes.scCfg.Scheduling.Mode,
		OpsEnabled: evalRes.opsEnabled,
		Accounts:   accounts,
		Groups:     cloneGroupCapacitySignals(evalRes.alertGroups),
	}
	if rec == nil {
		for i := range snap.Accounts {
			snap.Accounts[i].PriorityAction = ""
			snap.Accounts[i].HysteresisStatus = ""
		}
	} else {
		snap.AutoApplyRunID = rec.RunID
		snap.AutoApplyEligible = rec.Summary.Eligible
		snap.AutoApplyApplied = rec.Summary.Applied
		snap.AutoApplyFailed = rec.Summary.Failed
		changeByAcc := make(map[int64]PriorityApplyChange, len(rec.Changes))
		for _, ch := range rec.Changes {
			changeByAcc[ch.AccountID] = ch
			if ch.Status == "failed" || ch.Status == "partial_failed" {
				snap.AutoApplyFailedIDs = append(snap.AutoApplyFailedIDs, ch.AccountID)
			}
		}
		groupsMutated := false
		for i := range snap.Accounts {
			acc := &snap.Accounts[i]
			ch, ok := changeByAcc[acc.AccountID]
			if !ok {
				continue
			}
			switch ch.Status {
			case "applied":
				if ch.NewSchedulable != nil {
					acc.Schedulable = *ch.NewSchedulable
					if !*ch.NewSchedulable {
						acc.CircuitBrokenByPlugin = true
					} else {
						acc.CircuitBrokenByPlugin = false
					}
					groupsMutated = true
				} else if !acc.CircuitBrokenByPlugin {
					acc.PriorityAction = ""
					acc.HysteresisStatus = ""
				}
			case "failed", "partial_failed", "skipped":
				acc.PriorityAction = ""
				acc.HysteresisStatus = ""
			}
		}
		if groupsMutated {
			inputs := append([]GroupTopologyAccountInput(nil), evalRes.topoInputs...)
			for i := range inputs {
				a := snap.Accounts[i]
				inputs[i].Schedulable = a.Schedulable
				inputs[i].PrevCBByPlugin = a.CircuitBrokenByPlugin
			}
			groups, _ := BuildGroupSLATopology(inputs, evalRes.groupsByID, evalRes.scCfg, snap.ObservedAt)
			snap.Groups = topologySignals(groups, inputs)
			if len(inputs) == 0 {
				snap.Groups = buildGroupCapacitySignals(snap.Accounts, evalRes.groupsByID)
			}
		}
	}
	if execErr != nil {
		applyAutoApplyErrorToSnapshot(&snap, execErr)
	} else if postPersistFailed {
		snap.AutoApplyError = "persistence_save_failed"
	}
	if execErr == nil && !postPersistFailed && rec != nil && rec.Summary.Failed == 0 && rec.Summary.Applied > 0 {
		snap.AutoApplyHealthVerified = true
	}
	return snap
}

func cloneAccountAlertSignals(src []AccountAlertSignal) []AccountAlertSignal {
	if src == nil {
		return nil
	}
	out := make([]AccountAlertSignal, len(src))
	for i, s := range src {
		cp := s
		if s.GroupIDs != nil {
			cp.GroupIDs = append([]int64(nil), s.GroupIDs...)
		}
		if s.GroupKeys != nil {
			cp.GroupKeys = append([]string(nil), s.GroupKeys...)
		}
		if s.GroupNames != nil {
			cp.GroupNames = append([]string(nil), s.GroupNames...)
		}
		if s.CircuitBreakResumeAt != nil {
			t := *s.CircuitBreakResumeAt
			cp.CircuitBreakResumeAt = &t
		}
		if s.ShortTTFTAvgMs != nil {
			v := *s.ShortTTFTAvgMs
			cp.ShortTTFTAvgMs = &v
		}
		if s.Reasons != nil {
			cp.Reasons = append([]string(nil), s.Reasons...)
		}
		out[i] = cp
	}
	return out
}

func cloneGroupCapacitySignals(src []GroupCapacitySignal) []GroupCapacitySignal {
	if src == nil {
		return nil
	}
	out := make([]GroupCapacitySignal, len(src))
	for i, g := range src {
		cp := g
		cp.TopUnavailableConcurrencyAccounts = append([]string(nil), g.TopUnavailableConcurrencyAccounts...)
		cp.EffectiveMinAvailAccounts = copyIntPtr(g.EffectiveMinAvailAccounts)
		cp.EffectiveMinAvailRatio = copyFloat64Ptr(g.EffectiveMinAvailRatio)
		cp.EffectiveMinAvailConcurrencyRatio = copyFloat64Ptr(g.EffectiveMinAvailConcurrencyRatio)
		if g.GroupID != nil {
			v := *g.GroupID
			cp.GroupID = &v
		}
		if g.UnavailableAccountIDs != nil {
			cp.UnavailableAccountIDs = append([]int64(nil), g.UnavailableAccountIDs...)
		}
		out[i] = cp
	}
	return out
}

func (s *Service) buildOverviewResponse(res *poolEvalResult, now time.Time) *ScoringOverviewResponse {
	completeness := telemetry.DataCompleteness{OpsMonitoringEnabled: true}
	if !res.opsEnabled {
		completeness = telemetry.DataCompleteness{
			OpsMonitoringEnabled: false,
			Warning:              telemetry.OpsDisabledWarning,
		}
	}
	curvePts := GenerateCurvePoints(res.scCfg.Curve, overviewCurveStep)
	if res.scCfg.EffectiveAlgorithmVersion() == telemetry.AlgorithmVersionV2 {
		curvePts = GenerateV2TierCurvePoints(res.scCfg, overviewCurveStep)
	}
	groups := res.groups
	if groups == nil {
		groups = []GroupSLATopologyItem{}
	}
	return &ScoringOverviewResponse{BridgeStatus: res.bridge.Status, BridgeDegraded: res.bridge.degraded(), ConfigVersion: res.aqCfg.ConfigVersion,
		GeneratedAt:              now.Format(time.RFC3339),
		AlgorithmVersion:         res.scCfg.EffectiveAlgorithmVersion(),
		Mode:                     res.scCfg.Scheduling.Mode,
		AutoApplyReady:           s.AutoApplyReady(),
		ActiveDimensions:         res.scCfg.ActiveDimensionIDs(),
		DisabledDimensions:       res.scCfg.DisabledDimensionIDs(),
		DimensionProfile:         res.scCfg.DimensionProfile(),
		EffectiveWeights:         res.scCfg.EffectiveWeightsMap(),
		ScoringProfileHash:       res.scCfg.ScoringProfileHash(),
		MissingActiveSignalCount: countMissingActiveSignals(res.items),
		DataCompleteness:         completeness,
		Summary:                  computeOverviewSummary(res.items, res.scCfg),
		Groups:                   groups,
		GroupSummary:             res.groupSummary,
		GroupTopologyDegraded:    res.groupTopologyDegraded,
		GroupTopologyWarning:     res.groupTopologyWarning,
		CurvePreview:             curvePts,
		ConfigSnapshot:           res.scCfg.Clone(),
		Accounts:                 res.items,
	}
}

func filterOverviewResponse(full *ScoringOverviewResponse, filter OverviewFilter) *ScoringOverviewResponse {
	filteredAccounts := filterAccountsSlice(full.Accounts, filter)
	isV2 := full.ConfigSnapshot.EffectiveAlgorithmVersion() == telemetry.AlgorithmVersionV2
	filteredGroups, groupSummary := filterAndCloneGroupTopology(full.Groups, full.Accounts, filteredAccounts, filter, isV2)
	var activeDims, disabledDims []string
	if len(full.ActiveDimensions) > 0 {
		activeDims = append([]string(nil), full.ActiveDimensions...)
	}
	if len(full.DisabledDimensions) > 0 {
		disabledDims = append([]string(nil), full.DisabledDimensions...)
	}
	var curvePreview []CurvePoint
	if full.CurvePreview != nil {
		curvePreview = append([]CurvePoint(nil), full.CurvePreview...)
	}
	return &ScoringOverviewResponse{BridgeStatus: full.BridgeStatus, BridgeDegraded: full.BridgeDegraded, ConfigVersion: full.ConfigVersion,
		GeneratedAt:              full.GeneratedAt,
		AlgorithmVersion:         full.AlgorithmVersion,
		Mode:                     full.Mode,
		AutoApplyReady:           full.AutoApplyReady,
		ActiveDimensions:         activeDims,
		DisabledDimensions:       disabledDims,
		DimensionProfile:         full.DimensionProfile,
		EffectiveWeights:         copyFloatMap(full.EffectiveWeights),
		ScoringProfileHash:       full.ScoringProfileHash,
		MissingActiveSignalCount: countMissingActiveSignals(filteredAccounts),
		DataCompleteness:         full.DataCompleteness,
		Summary:                  computeOverviewSummary(filteredAccounts, full.ConfigSnapshot),
		Groups:                   filteredGroups,
		GroupSummary:             groupSummary,
		GroupTopologyDegraded:    full.GroupTopologyDegraded,
		GroupTopologyWarning:     full.GroupTopologyWarning,
		CurvePreview:             curvePreview,
		ConfigSnapshot:           full.ConfigSnapshot.Clone(),
		Accounts:                 filteredAccounts,
	}
}

func countMissingActiveSignals(accounts []AccountScoringOverviewItem) int {
	cnt := 0
	for _, a := range accounts {
		if !a.ScoreBreakdown.HasActiveEvidence {
			cnt++
		}
	}
	return cnt
}

func copyFloatMap(in map[string]float64) map[string]float64 {
	if in == nil {
		return nil
	}
	out := make(map[string]float64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func filterAccountsSlice(accounts []AccountScoringOverviewItem, filter OverviewFilter) []AccountScoringOverviewItem {
	platform := strings.ToLower(strings.TrimSpace(filter.Platform))
	status := strings.ToLower(strings.TrimSpace(filter.Status))

	out := make([]AccountScoringOverviewItem, 0, len(accounts))
	for _, a := range accounts {
		if !filter.IncludeDisabled && status == "" && strings.EqualFold(a.Status, "disabled") {
			continue
		}
		if platform != "" && !strings.EqualFold(a.Platform, platform) {
			continue
		}
		if status != "" && !strings.EqualFold(a.Status, status) {
			continue
		}
		out = append(out, cloneAccountOverviewItem(a))
	}
	return out
}

func computeOverviewSummary(accounts []AccountScoringOverviewItem, scCfg telemetry.ScoringConfig) ScoringOverviewSummary {
	sum := ScoringOverviewSummary{
		TotalAccounts: len(accounts),
	}
	if len(accounts) == 0 {
		return sum
	}
	latencyEnabled := scCfg.EffectiveDimensions().Latency
	staleCutoffSec := int64(scCfg.Latency.HalfLifeHours * 3600)
	var scoreSum float64
	var totalCacheRead, totalCacheInput int64
	var totalTPSOut, totalTPSMs int64
	var tpsWeightedSum float64
	var tpsWeightTotal int64
	tpsWarn := scCfg.TPS.WarnTPS
	if tpsWarn <= 0 {
		tpsWarn = 25.0
	}
	for _, a := range accounts {
		sum.ScoredAccounts++
		scoreSum += a.DynamicScore
		totalCacheRead += a.CacheReadTokens
		totalCacheInput += a.CacheTotalInputTokens
		if a.TPSOutputTokens > 0 && a.TPSDecodeMs > 0 {
			totalTPSOut += a.TPSOutputTokens
			totalTPSMs += a.TPSDecodeMs
		}
		if a.TPSEffective != nil && a.TPSSampleCount > 0 {
			tpsWeightedSum += (*a.TPSEffective) * float64(a.TPSSampleCount)
			tpsWeightTotal += a.TPSSampleCount
			if a.TPSPenalty > 0 || (a.TPSSampleCount >= int64(maxInt(scCfg.TPS.MinSamples, 1)) && *a.TPSEffective < tpsWarn) {
				sum.LowTPSCount++
			}
		}
		if a.Pinned {
			sum.PinnedCount++
		}
		if a.ProbeRecommended {
			sum.ProbeRecommendedCount++
		}
		if a.HysteresisStatus == HysteresisStarvationProbe || a.HysteresisStatus == HysteresisCanaryProbing {
			sum.StarvationProbeCount++
		}
		if a.CircuitBrokenByPlugin || a.HysteresisStatus == HysteresisCircuitBroken {
			sum.CircuitBrokenCount++
		}
		if a.TTFTPenalty > 0 || a.ScoreBreakdown.TTFTPenalty > 0 {
			sum.HighTTFTCount++
		}
		if latencyEnabled && (a.LatencySource == LatencySourceNone || (a.LatencyMsAgeSec != nil && staleCutoffSec > 0 && *a.LatencyMsAgeSec > staleCutoffSec)) {
			sum.StaleLatencyCount++
		}
		schedWouldChange := a.TargetSchedulable != nil && *a.TargetSchedulable != a.Schedulable
		if !a.Pinned && (a.ProjectedPriority != a.CurrentPriority || schedWouldChange) {
			sum.PendingChangesCount++
			if a.PriorityDelta < 0 || (a.TargetSchedulable != nil && *a.TargetSchedulable) {
				sum.PromoteCount++
			} else if a.PriorityDelta > 0 || (a.TargetSchedulable != nil && !*a.TargetSchedulable) {
				sum.DemoteCount++
			}
		}
	}
	if sum.ScoredAccounts > 0 {
		sum.AvgDynamicScore = round2(scoreSum / float64(sum.ScoredAccounts))
	}
	sum.AvgCacheHitRatePct = telemetry.ComputeCacheHitRatePct(totalCacheRead, totalCacheInput)
	if totalTPSOut > 0 && totalTPSMs > 0 {
		sum.AvgTPS = telemetry.ComputeWeightedTPS(totalTPSOut, totalTPSMs)
	} else if tpsWeightTotal > 0 {
		v := round2(tpsWeightedSum / float64(tpsWeightTotal))
		sum.AvgTPS = &v
	}
	return sum
}

func buildPriorityPlans(
	items []AccountScoringOverviewItem,
	scCfg telemetry.ScoringConfig,
	targetFilter map[int64]bool, cutover ...bool,
) []PriorityChangePlan {
	ramp := len(cutover) > 0 && cutover[0]
	plans := make([]PriorityChangePlan, 0, len(items))
	eligibleIndices := make([]int, 0, len(items))

	for _, item := range items {
		if len(targetFilter) > 0 && !targetFilter[item.AccountID] {
			continue
		}
		var targetSched *bool
		if item.TargetSchedulable != nil && *item.TargetSchedulable != item.Schedulable {
			targetSched = copyBoolPtr(item.TargetSchedulable)
		}
		schedChanged := targetSched != nil
		isPluginCBManaged := item.CircuitBrokenByPlugin || (targetSched != nil && *targetSched)

		causal := item.Causal
		if causal == nil {
			causal = BuildCausalSnapshot(item, AccountScoringState{})
		}
		plan := PriorityChangePlan{Causal: causal, emergency: item.CanaryState == "explore_aborted" || item.CanaryState == "aborted_backoff" || item.HealthState == HealthStateDead || item.HealthState == HealthStateQuarantined || item.burstFastDemote,
			AccountID:         item.AccountID,
			AccountName:       item.Name,
			OldPriority:       item.CurrentPriority,
			NewPriority:       item.ProjectedPriority,
			PriorityDelta:     item.PriorityDelta,
			OldSchedulable:    item.Schedulable,
			TargetSchedulable: targetSched,
			DynamicScore:      item.DynamicScore,
			Action:            item.PriorityAction,
		}
		switch {
		case item.ManualDrained:
			plan.NewPriority = item.CurrentPriority
			plan.PriorityDelta = 0
			plan.TargetSchedulable = nil
			plan.Action = PriorityActionKeep
			plan.SkipReason = "manual_drained"
		case item.Pinned:
			plan.NewPriority = item.CurrentPriority
			plan.PriorityDelta = 0
			plan.TargetSchedulable = nil
			plan.Action = PriorityActionPinned
			plan.SkipReason = "pinned"
		case strings.EqualFold(item.Status, "disabled"):
			plan.NewPriority = item.CurrentPriority
			plan.PriorityDelta = 0
			plan.TargetSchedulable = nil
			plan.Action = PriorityActionKeep
			plan.SkipReason = "account_disabled"
		case scCfg.Scheduling.OnlySchedulable && !item.Schedulable && !isPluginCBManaged:
			plan.NewPriority = item.CurrentPriority
			plan.PriorityDelta = 0
			plan.TargetSchedulable = nil
			plan.Action = PriorityActionKeep
			plan.SkipReason = "not_schedulable"
		case item.ProjectedPriority == item.CurrentPriority && !schedChanged:
			plan.TargetSchedulable = nil
			plan.Action = PriorityActionKeep
			if item.HysteresisStatus != "" {
				plan.SkipReason = item.HysteresisStatus
			} else {
				plan.SkipReason = "unchanged"
			}
		default:
			eligibleIndices = append(eligibleIndices, len(plans))
		}
		plans = append(plans, plan)
	}

	// Enforce max_changes_per_run prioritizing circuit-break / schedulable actions and largest |priority_delta| first.
	maxChanges := scCfg.Scheduling.MaxChangesPerRun
	if ramp || maxChanges > 0 && len(eligibleIndices) > maxChanges {
		sort.Slice(eligibleIndices, func(i, j int) bool {
			pi := plans[eligibleIndices[i]]
			pj := plans[eligibleIndices[j]]
			if ramp && pi.rampOrder() != pj.rampOrder() {
				return pi.rampOrder() < pj.rampOrder()
			}
			ci := pi.Action == PriorityActionCircuitBreak || pi.TargetSchedulable != nil
			cj := pj.Action == PriorityActionCircuitBreak || pj.TargetSchedulable != nil
			if ci != cj {
				return ci
			}
			di := absInt(pi.PriorityDelta)
			dj := absInt(pj.PriorityDelta)
			if di != dj {
				return di > dj
			}
			return pi.AccountID < pj.AccountID
		})
		normal := 0
		for pos, idx := range eligibleIndices {
			reason := "max_changes_per_run_exceeded"
			if ramp && plans[idx].rampOrder() != 0 {
				normal++
			}
			if ramp && normal > MaxNonEmergencyChangesPerTick {
				reason = GuardTagCutoverRampDeferred
				c := *plans[idx].Causal
				c.GuardTags = append(append([]string{}, c.GuardTags...), reason)
				c.After.Priority = plans[idx].OldPriority
				plans[idx].Causal = &c
			} else if maxChanges <= 0 || pos < maxChanges {
				continue
			}
			plans[idx].NewPriority = plans[idx].OldPriority
			plans[idx].PriorityDelta = 0
			plans[idx].TargetSchedulable = nil
			plans[idx].Action = PriorityActionKeep
			plans[idx].SkipReason = reason
		}
	}

	return plans
}

func buildDryRunChangesFallback(plans []PriorityChangePlan, dryRun bool) []PriorityApplyChange {
	changes := make([]PriorityApplyChange, 0, len(plans))
	for _, p := range plans {
		ch := newBaseApplyChange(p)
		if p.SkipReason != "" {
			ch.Status = "skipped"
			ch.Reason = p.SkipReason
		} else if dryRun {
			ch.Status = "dry_run"
			ch.Reason = defaultPriorityChangeReasonForPlan(p)
		} else {
			ch.Status = "failed"
			ch.Reason = "sync_client_unavailable"
		}
		changes = append(changes, ch)
	}
	return changes
}

func summarizeApplyChanges(plans []PriorityChangePlan, changes []PriorityApplyChange) PriorityAuditSummary {
	s := PriorityAuditSummary{
		TotalEvaluated: len(plans),
	}
	for _, p := range plans {
		if p.SkipReason == "" {
			s.Eligible++
		}
	}
	for _, ch := range changes {
		switch ch.Status {
		case "applied":
			s.Applied++
		case "dry_run":
			s.DryRunPlanned++
		case "partial_failed":
			s.Failed++
			s.PartialFailed++
		case "failed":
			s.Failed++
		default:
			s.Skipped++
		}
	}
	return s
}

func combineWindowTelemetry(u WindowUsageStats, e WindowErrorStats) WindowTelemetry {
	return WindowTelemetry{
		SuccessCount:             u.SuccessCount,
		ErrorCount:               e.ErrorCount,
		ExemptErrorCount:         e.ExemptErrorCount,
		RecoveredFailoverCount:   e.RecoveredFailoverCount,
		ClientVisibleErrorCount:  e.ClientVisibleErrorCount,
		ErrorAuthCount:           e.ErrorAuthCount,
		ErrorAuthRecovered:       e.ErrorAuthRecovered,
		ErrorHardAuthCount:       e.ErrorHardAuthCount,
		ErrorTimeoutCount:        e.ErrorTimeoutCount,
		ErrorTimeoutRecovered:    e.ErrorTimeoutRecovered,
		Error5xxCount:            e.Error5xxCount,
		Error5xxRecovered:        e.Error5xxRecovered,
		Error429Count:            e.Error429Count,
		Error429Recovered:        e.Error429Recovered,
		ErrorOther4xxCount:       e.ErrorOther4xxCount,
		ErrorOther4xxRecovered:   e.ErrorOther4xxRecovered,
		ErrorOtherCount:          e.ErrorOtherCount,
		ErrorOtherRecovered:      e.ErrorOtherRecovered,
		LastErrorAt:              e.LastErrorAt,
		TTFTSampleCount:          u.TTFTSampleCount,
		TTFTAvgMs:                u.TTFTAvgMs,
		TTFTP50Ms:                u.TTFTP50Ms,
		TTFTP95Ms:                u.TTFTP95Ms,
		TTFTSlowCount:            u.TTFTSlowCount,
		TTFTSlowSpanSec:          u.TTFTSlowSpanSec,
		DurationP50Ms:            u.DurationP50Ms,
		DurationP95Ms:            u.DurationP95Ms,
		OutputTokens:             u.OutputTokens,
		TPSSampleCount:           u.TPSSampleCount,
		TPSP50:                   u.TPSP50,
		TPSOutputTokens:          u.TPSOutputTokens,
		TPSDecodeMs:              u.TPSDecodeMs,
		E2ETPSSampleCount:        u.E2ETPSSampleCount,
		E2ETPSOutputTokens:       u.E2ETPSOutputTokens,
		E2ETPSDurationMs:         u.E2ETPSDurationMs,
		InputTokens:              u.InputTokens,
		CacheReadTokens:          u.CacheReadTokens,
		CacheCreationTokens:      u.CacheCreationTokens,
		CacheEligibleRequests:    u.CacheEligibleRequests,
		CacheEligibleInputTokens: u.CacheEligibleInputTokens,
		LargeCold:                u.LargeCold,
	}
}

func mergeLatencySignal(
	pgRow ScheduledTestAggRow,
	manual []ManualLatencySample,
	shortWin WindowTelemetry,
	windowStart, lookback, now time.Time, resets ...*time.Time,
) LatencySignal {
	stale := func(ts time.Time, status, msg string) bool {
		return len(resets) > 0 && resets[0] != nil && ts.Before(*resets[0]) && status != "success" && !telemetry.IsBalanceInsufficientMessage(msg) && engIsAuthProbeFailure(status, msg)
	}
	if len(resets) > 0 && resets[0] != nil {
		var kept []ScheduledTestSample
		for _, r := range pgRow.RecentSamples {
			if stale(r.CreatedAt, r.Status, r.ErrorMessage) {
				if !r.CreatedAt.Before(windowStart) && pgRow.WindowFailCount > pgRow.WindowBalanceFailCount && pgRow.WindowTotalCount > 0 {
					pgRow.WindowFailCount--
					pgRow.WindowTotalCount--
				}
				continue
			}
			kept = append(kept, r)
		}
		pgRow.RecentSamples = kept
		if pgRow.LatestCreatedAt != nil && stale(*pgRow.LatestCreatedAt, pgRow.LatestStatus, pgRow.LatestErrorMessage) {
			pgRow.LatestCreatedAt = nil
			for _, sample := range kept {
				if pgRow.LatestCreatedAt == nil || sample.CreatedAt.After(*pgRow.LatestCreatedAt) {
					pgRow.LatestCreatedAt = &sample.CreatedAt
					pgRow.LatestLatencyMs = &sample.LatencyMs
					pgRow.LatestStatus = sample.Status
					pgRow.LatestErrorMessage = sample.ErrorMessage
				}
			}
		}
	}
	sig := LatencySignal{
		Source:                 LatencySourceNone,
		WindowTotalCount:       pgRow.WindowTotalCount,
		WindowSuccessCount:     pgRow.WindowSuccessCount,
		WindowFailCount:        pgRow.WindowFailCount,
		WindowBalanceFailCount: pgRow.WindowBalanceFailCount,
		AvgLatencyMs:           copyInt64Ptr(pgRow.AvgLatencyMs),
		P50LatencyMs:           copyInt64Ptr(pgRow.P50LatencyMs),
		P95LatencyMs:           copyInt64Ptr(pgRow.P95LatencyMs),
		RecentBalanceFailCount: pgRow.RecentBalanceFailCount,
		LatestBalanceFailAt:    pgRow.LatestBalanceFailAt,
	}

	// Collect PG latest
	if pgRow.LatestCreatedAt != nil {
		t := pgRow.LatestCreatedAt.UTC()
		sig.LatestTestedAt = &t
		sig.LatestLatencyMs = copyInt64Ptr(pgRow.LatestLatencyMs)
		sig.LatestStatus = pgRow.LatestStatus
		sig.LatestErrorMessage = pgRow.LatestErrorMessage
		sig.Source = LatencySourceScheduledTest
	}

	recent := make([]ScheduledTestSample, 0, len(pgRow.RecentSamples)+len(manual))
	recent = append(recent, pgRow.RecentSamples...)

	var manualWinSuccessLatencies []int64
	var manualWinTotal, manualWinSuccess, manualWinFail, manualWinBalFail int64
	var manualLatest *ManualLatencySample

	for i := range manual {
		m := manual[i]
		ts := m.TestedAt.UTC()
		if stale(ts, m.Status, m.ErrorMessage) || ts.Before(lookback) || ts.After(now.Add(time.Minute)) {
			continue
		}
		isBalFail := m.Status != "success" && telemetry.IsBalanceInsufficientMessage(m.ErrorMessage)
		if !isBalFail {
			recent = append(recent, ScheduledTestSample{
				LatencyMs:    m.LatencyMs,
				Status:       m.Status,
				ErrorMessage: m.ErrorMessage,
				CreatedAt:    ts,
			})
			if manualLatest == nil || ts.After(manualLatest.TestedAt.UTC()) {
				cp := m
				cp.TestedAt = ts
				manualLatest = &cp
			}
		}
		if !ts.Before(windowStart) {
			manualWinTotal++
			if m.Status == "success" {
				manualWinSuccess++
				if m.LatencyMs > 0 {
					manualWinSuccessLatencies = append(manualWinSuccessLatencies, m.LatencyMs)
				}
			} else {
				manualWinFail++
				if isBalFail {
					manualWinBalFail++
				}
			}
		}
	}

	// Pick fresher latest sample between PG scheduled_test_results and local manual samples.
	if manualLatest != nil {
		if sig.LatestTestedAt == nil || !manualLatest.TestedAt.Before(*sig.LatestTestedAt) {
			t := manualLatest.TestedAt.UTC()
			lat := manualLatest.LatencyMs
			sig.LatestTestedAt = &t
			sig.LatestLatencyMs = &lat
			sig.LatestStatus = manualLatest.Status
			sig.LatestErrorMessage = manualLatest.ErrorMessage
			sig.Source = LatencySourceManualSample
		}
	}

	// Merge window aggregates if manual samples exist in window.
	if manualWinTotal > 0 {
		pgSucc := sig.WindowSuccessCount
		sig.WindowTotalCount += manualWinTotal
		sig.WindowSuccessCount += manualWinSuccess
		sig.WindowFailCount += manualWinFail
		sig.WindowBalanceFailCount += manualWinBalFail

		if len(manualWinSuccessLatencies) > 0 {
			sort.Slice(manualWinSuccessLatencies, func(i, j int) bool {
				return manualWinSuccessLatencies[i] < manualWinSuccessLatencies[j]
			})
			manAvg := meanInt64(manualWinSuccessLatencies)
			manP50 := percentileInt64Sorted(manualWinSuccessLatencies, 0.50)
			manP95 := percentileInt64Sorted(manualWinSuccessLatencies, 0.95)

			if pgSucc <= 0 || sig.AvgLatencyMs == nil {
				sig.AvgLatencyMs = &manAvg
				sig.P50LatencyMs = &manP50
				sig.P95LatencyMs = &manP95
			} else {
				totalSucc := float64(pgSucc) + float64(len(manualWinSuccessLatencies))
				wAvg := int64(math.Round((float64(*sig.AvgLatencyMs)*float64(pgSucc) + float64(manAvg)*float64(len(manualWinSuccessLatencies))) / totalSucc))
				sig.AvgLatencyMs = &wAvg
				if sig.P50LatencyMs != nil {
					wP50 := int64(math.Round((float64(*sig.P50LatencyMs)*float64(pgSucc) + float64(manP50)*float64(len(manualWinSuccessLatencies))) / totalSucc))
					sig.P50LatencyMs = &wP50
				} else {
					sig.P50LatencyMs = &manP50
				}
				if sig.P95LatencyMs != nil {
					if manP95 > *sig.P95LatencyMs {
						sig.P95LatencyMs = &manP95
					}
				} else {
					sig.P95LatencyMs = &manP95
				}
			}
		}
	}

	sort.Slice(recent, func(i, j int) bool {
		return recent[i].CreatedAt.After(recent[j].CreatedAt)
	})
	if len(recent) > 5 {
		recent = recent[:5]
	}
	sig.RecentSamples = recent

	// Conservative online recovery count after a failed probe.
	if sig.LatestTestedAt != nil && sig.LatestStatus != "" && sig.LatestStatus != "success" {
		if shortWin.SuccessCount > 0 && shortWin.ErrorAuthCount == 0 && shortWin.ErrorCount == 0 {
			sig.OnlineSuccessPostTest = shortWin.SuccessCount
		}
	}

	return sig
}

func computeTestPassRatePct(sig LatencySignal) *float64 {
	if sig.WindowTotalCount <= 0 {
		return nil
	}
	v := round2(float64(sig.WindowSuccessCount) * 100.0 / float64(sig.WindowTotalCount))
	return &v
}

func computeRemainingProbeBudget(stateFile ScoringStateFile, budgetPerHour int, now time.Time) int {
	if budgetPerHour <= 0 {
		return 0
	}
	used := 0
	cutoff := now.Add(-1 * time.Hour)
	for _, st := range stateFile.Accounts {
		if len(st.ProbeStarts) > 0 {
			for _, at := range st.ProbeStarts {
				if !at.Before(cutoff) {
					used++
				}
			}
		} else if st.ProbeTriggeredAt != nil && !st.ProbeTriggeredAt.Before(cutoff) {
			used++
		}
	}
	rem := budgetPerHour - used
	if rem < 0 {
		return 0
	}
	return rem
}

func filterManualSamplesByWindow(file LatencySamplesFile, start, end time.Time) map[int64][]ManualLatencySample {
	out := make(map[int64][]ManualLatencySample)
	for idStr, list := range file.SamplesByAccount {
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		for _, s := range list {
			ts := s.TestedAt.UTC()
			if !ts.Before(start) && ts.Before(end) {
				out[id] = append(out[id], s)
			}
		}
	}
	return out
}

func normalizeApplyAccountIDs(raw []int64) (map[int64]bool, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[int64]bool, len(raw))
	for _, id := range raw {
		if id <= 0 {
			continue
		}
		out[id] = true
	}
	if len(out) > maxApplyAccountIDs {
		return nil, fmt.Errorf("%w: account_ids exceeds maximum limit of %d", telemetry.ErrInvalidArgument, maxApplyAccountIDs)
	}
	return out, nil
}

func validateManualSampleStatus(status string) error {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "success", "ok", "failed", "error", "timeout":
		return nil
	default:
		return fmt.Errorf("invalid status %q (expected success, failed, error, or timeout)", status)
	}
}

func toPinnedSet(ids []int64) map[int64]bool {
	m := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 {
			m[id] = true
		}
	}
	return m
}

func mergeStringSlices(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range b {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func generateRunID(now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("apply-%s-%s", now.UTC().Format("20060102T150405Z"), hex.EncodeToString(b[:]))
}

func formatTimeOpt(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func copyBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func foldHourlyExemptErrors(in map[int64][]HourlyErrorRow) map[int64][]HourlyErrorRow {
	out := make(map[int64][]HourlyErrorRow, len(in))
	for accID, rows := range in {
		cp := make([]HourlyErrorRow, len(rows))
		for i, r := range rows {
			if r.ExemptErrorCount > 0 {
				r.ErrorCount += r.ExemptErrorCount
				r.ClientVisibleErrorCount += r.ExemptErrorCount
				r.ErrorOtherCount += r.ExemptErrorCount
				r.ExemptErrorCount = 0
			}
			cp[i] = r
		}
		out[accID] = cp
	}
	return out
}

func sliceContainsString(ss []string, target string) bool {
	for _, s := range ss {
		if s == target {
			return true
		}
	}
	return false
}

func computePeerMinPriorities(
	accounts []telemetry.AccountRuntimeRow,
	groupMap map[int64][]int64,
) (byGroup map[int64]int, byPlatform map[string]int) {
	byGroup = make(map[int64]int)
	byPlatform = make(map[string]int)
	for _, acc := range accounts {
		if !acc.Schedulable || !strings.EqualFold(strings.TrimSpace(acc.Status), "active") || acc.Priority <= 0 {
			continue
		}
		plat := strings.ToLower(strings.TrimSpace(acc.Platform))
		if plat != "" {
			if cur, ok := byPlatform[plat]; !ok || acc.Priority < cur {
				byPlatform[plat] = acc.Priority
			}
		}
		for _, gid := range groupMap[acc.ID] {
			if cur, ok := byGroup[gid]; !ok || acc.Priority < cur {
				byGroup[gid] = acc.Priority
			}
		}
	}
	return byGroup, byPlatform
}

func resolvePeerMinPriority(
	acc telemetry.AccountRuntimeRow,
	groups []int64,
	byGroup map[int64]int,
	byPlatform map[string]int,
) int {
	best := 0
	if len(groups) > 0 {
		for _, gid := range groups {
			if p, ok := byGroup[gid]; ok && p > 0 && (best == 0 || p < best) {
				best = p
			}
		}
		return best
	}
	plat := strings.ToLower(strings.TrimSpace(acc.Platform))
	return byPlatform[plat]
}

func (s *Service) reportGroups(ctx context.Context, c telemetry.AccountQualityConfig, ids []int64) (map[int64][]int64, error) {
	if c.FinOps != nil && len(c.FinOps.Watchdog.GroupOverrides) > 0 {
		if q, ok := s.repo.(interface {
			QueryAccountGroupsMap(context.Context, []int64) (map[int64][]int64, error)
		}); ok {
			return q.QueryAccountGroupsMap(ctx, ids)
		}
	}
	return nil, nil
}
