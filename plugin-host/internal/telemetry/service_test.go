package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockRepo struct {
	opsEnabled     bool
	accounts       map[int64]AccountRuntimeRow
	usage          map[int64]UsageAggRow
	errors         map[int64]ErrorAggRow
	tsUsage        []TimeseriesUsageBucket
	tsErrors       []TimeseriesErrorBucket
	errorBreakdown []ErrorBreakdownItem
	modelUsage     []ModelUsageRow
	modelErrors    []ModelErrorRow
	recentErrors   []RecentErrorItem
	usageCalls     int

	mu            sync.Mutex
	seenExemptCtx map[string]bool
}

func (m *mockRepo) recordExemptCtx(name string, ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seenExemptCtx == nil {
		m.seenExemptCtx = make(map[string]bool)
	}
	m.seenExemptCtx[name] = exemptNonUpstreamFromCtx(ctx)
}

func (m *mockRepo) Ping(context.Context) error                        { return nil }
func (m *mockRepo) IsOpsMonitoringEnabled(context.Context) (bool, error) { return m.opsEnabled, nil }
func (m *mockRepo) QueryAccountsRuntime(_ context.Context, ids []int64) (map[int64]AccountRuntimeRow, error) {
	out := make(map[int64]AccountRuntimeRow)
	for _, id := range ids {
		if row, ok := m.accounts[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}
func (m *mockRepo) QueryUsageBatch(_ context.Context, _ []int64, _, _ time.Time) (map[int64]UsageAggRow, error) {
	m.mu.Lock()
	m.usageCalls++
	m.mu.Unlock()
	if m.usage == nil {
		return map[int64]UsageAggRow{}, nil
	}
	return m.usage, nil
}
func (m *mockRepo) QueryErrorsBatch(ctx context.Context, _ []int64, _, _ time.Time, _ bool) (map[int64]ErrorAggRow, error) {
	m.recordExemptCtx("QueryErrorsBatch", ctx)
	if m.errors == nil {
		return map[int64]ErrorAggRow{}, nil
	}
	return m.errors, nil
}
func (m *mockRepo) QueryTimeseriesUsage(context.Context, int64, time.Time, time.Time, int64) ([]TimeseriesUsageBucket, error) {
	return m.tsUsage, nil
}
func (m *mockRepo) QueryTimeseriesErrors(ctx context.Context, _ int64, _, _ time.Time, _ int64, _ bool) ([]TimeseriesErrorBucket, error) {
	m.recordExemptCtx("QueryTimeseriesErrors", ctx)
	return m.tsErrors, nil
}
func (m *mockRepo) QueryErrorBreakdown(ctx context.Context, _ int64, _, _ time.Time, _ bool) ([]ErrorBreakdownItem, error) {
	m.recordExemptCtx("QueryErrorBreakdown", ctx)
	return m.errorBreakdown, nil
}
func (m *mockRepo) QueryModelUsage(context.Context, int64, time.Time, time.Time) ([]ModelUsageRow, error) {
	return m.modelUsage, nil
}
func (m *mockRepo) QueryModelErrors(ctx context.Context, _ int64, _, _ time.Time, _ bool) ([]ModelErrorRow, error) {
	m.recordExemptCtx("QueryModelErrors", ctx)
	return m.modelErrors, nil
}
func (m *mockRepo) QueryRecentErrors(ctx context.Context, _ int64, _, _ time.Time, _ bool, _ int) ([]RecentErrorItem, error) {
	m.recordExemptCtx("QueryRecentErrors", ctx)
	return m.recentErrors, nil
}

type stubEnabledChecker struct {
	enabled bool
}

func (s *stubEnabledChecker) IsEnabled(string) bool { return s.enabled }

func TestService_OpsMonitoringDisabledAndCacheInvalidation(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 24, 14, 30, 0, 0, time.UTC)
	repo := &mockRepo{
		opsEnabled: false,
		accounts: map[int64]AccountRuntimeRow{
			101: {ID: 101, Name: "acc-1", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true},
		},
		usage: map[int64]UsageAggRow{
			101: {AccountID: 101, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: intPtr(500), TTFTP50Ms: intPtr(450), TTFTP95Ms: intPtr(900)},
		},
	}
	svc := NewService(repo, store)
	svc.nowFunc = func() time.Time { return now }

	res1, err := svc.GetBatchMetrics(context.Background(), BatchMetricsRequest{
		AccountIDs: []int64{101, 101, -1},
		Window:     "1h",
	})
	if err != nil {
		t.Fatalf("GetBatchMetrics failed: %v", err)
	}
	if res1.CacheHit {
		t.Fatal("first call must not be cache hit")
	}
	if res1.DataCompleteness.OpsMonitoringEnabled {
		t.Fatal("expected ops_monitoring_enabled=false")
	}
	if res1.DataCompleteness.Warning == "" {
		t.Fatal("expected non-empty warning when ops monitoring disabled")
	}
	m101 := res1.Items["101"]
	if m101.ErrorRatePct != nil || m101.SuccessRatePct != nil {
		t.Fatalf("expected nil rates when ops monitoring disabled, got %v / %v", m101.ErrorRatePct, m101.SuccessRatePct)
	}
	if m101.HealthGrade != GradeInsufficient {
		t.Fatalf("expected insufficient grade when ops disabled, got %q", m101.HealthGrade)
	}

	// Second call hits cache
	res2, err := svc.GetBatchMetrics(context.Background(), BatchMetricsRequest{
		AccountIDs: []int64{101},
		Window:     "1h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res2.CacheHit {
		t.Fatal("expected cache hit on identical second call")
	}
	if repo.usageCalls != 1 {
		t.Fatalf("expected 1 repo query due to cache, got %d", repo.usageCalls)
	}

	// Updating config clears cache
	cfg := svc.GetConfig()
	cfg.Thresholds.TTFTP95GoodMs = 800
	if _, err := svc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	res3, err := svc.GetBatchMetrics(context.Background(), BatchMetricsRequest{
		AccountIDs: []int64{101},
		Window:     "1h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res3.CacheHit {
		t.Fatal("expected cache miss after UpdateConfig")
	}
	if res3.Items["101"].HealthGrade != GradeDegraded {
		t.Fatalf("expected degraded after lowering ttft_p95_good_ms to 800 (p95=900), got %q", res3.Items["101"].HealthGrade)
	}
}

func TestService_DetailZeroFilledTimeseriesAndModelMerge(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 24, 14, 30, 0, 0, time.UTC)
	rlReset := now.Add(4 * time.Minute)
	overloadUntil := now.Add(9 * time.Minute)
	lastErrAt := now.Add(-120 * time.Second)

	repo := &mockRepo{
		opsEnabled: true,
		accounts: map[int64]AccountRuntimeRow{
			101: {
				ID:               101,
				Name:             "claude-pro-01",
				Platform:         "anthropic",
				Type:             "oauth",
				Status:           "active",
				Schedulable:      true,
				RateLimitResetAt: &rlReset,
				OverloadUntil:    &overloadUntil,
			},
		},
		usage: map[int64]UsageAggRow{
			101: {AccountID: 101, SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: intPtr(600), TTFTP50Ms: intPtr(550), TTFTP95Ms: intPtr(1200)},
		},
		errors: map[int64]ErrorAggRow{
			101: {
				AccountID:              101,
				ErrorCount:             2,
				RecoveredFailoverCount: 1,
				ClientVisibleErrorCount: 1,
				Error429Count:          2,
				LastErrorAt:            &lastErrAt,
				LastErrorStatus:        intPtr(429),
				LastErrorType:          "rate_limit_error",
				LastErrorRecovered:     true,
				LastErrorSummary:       "rate limited",
			},
		},
		tsUsage: []TimeseriesUsageBucket{
			{BucketIndex: 2, SuccessCount: 10, TTFTAvgMs: intPtr(500), TTFTP50Ms: intPtr(480), TTFTP95Ms: intPtr(900)},
			{BucketIndex: 11, SuccessCount: 10, TTFTAvgMs: intPtr(700), TTFTP50Ms: intPtr(650), TTFTP95Ms: intPtr(1200)},
		},
		tsErrors: []TimeseriesErrorBucket{
			{BucketIndex: 11, ErrorCount: 2, RecoveredFailoverCount: 1},
		},
		modelUsage: []ModelUsageRow{
			{Model: "claude-sonnet-4-5", SuccessCount: 20, TTFTSampleCount: 20, TTFTP50Ms: intPtr(550), TTFTP95Ms: intPtr(1200)},
		},
		modelErrors: []ModelErrorRow{
			{Model: "claude-sonnet-4-5", ErrorCount: 1},
			{Model: "claude-opus-4-5", ErrorCount: 1}, // error-only model must appear!
		},
	}

	svc := NewService(repo, store)
	svc.nowFunc = func() time.Time { return now }

	detail, err := svc.GetAccountDetail(context.Background(), 101, "1h", nil)
	if err != nil {
		t.Fatalf("GetAccountDetail failed: %v", err)
	}
	if len(detail.Timeseries) != 12 {
		t.Fatalf("expected 12 buckets for 1h window, got %d", len(detail.Timeseries))
	}
	if detail.Timeseries[0].ErrorRatePct != nil || detail.Timeseries[0].SuccessCount != 0 {
		t.Fatalf("expected empty zero-filled bucket 0, got %+v", detail.Timeseries[0])
	}
	if detail.Timeseries[11].SuccessCount != 10 || detail.Timeseries[11].ErrorCount != 2 {
		t.Fatalf("unexpected bucket 11: %+v", detail.Timeseries[11])
	}
	if detail.Summary.RuntimeRecoverAt == nil || *detail.Summary.RuntimeRecoverAt != overloadUntil.Format(time.RFC3339) {
		t.Fatalf("expected runtime_recover_at to be latest future timestamp (%s), got %v", overloadUntil.Format(time.RFC3339), detail.Summary.RuntimeRecoverAt)
	}
	if detail.Summary.LastErrorAgeSec == nil || *detail.Summary.LastErrorAgeSec != 120 {
		t.Fatalf("expected last_error_age_sec=120, got %v", detail.Summary.LastErrorAgeSec)
	}
	if len(detail.ModelBreakdown) != 2 {
		t.Fatalf("expected 2 merged models, got %d", len(detail.ModelBreakdown))
	}
	if detail.ModelBreakdown[0].Model != "claude-sonnet-4-5" || detail.ModelBreakdown[0].TotalRequests != 21 {
		t.Fatalf("unexpected top model: %+v", detail.ModelBreakdown[0])
	}
	if detail.ModelBreakdown[1].Model != "claude-opus-4-5" || detail.ModelBreakdown[1].ErrorCount != 1 {
		t.Fatalf("unexpected second model: %+v", detail.ModelBreakdown[1])
	}
}

func TestHandler_PluginDisabledGuardAndConfigValidation(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo := &mockRepo{opsEnabled: true}
	svc := NewService(repo, store)
	checker := &stubEnabledChecker{enabled: false}
	h := NewHandler(svc, checker)

	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// Disabled plugin must return 404 PLUGIN_DISABLED
	req := httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/config", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when disabled, got %d", rec.Code)
	}
	var env map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "PLUGIN_DISABLED" {
		t.Fatalf("expected reason PLUGIN_DISABLED, got %v", env["reason"])
	}

	// Enable plugin -> GET config returns 200
	checker.enabled = true
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when enabled, got %d", rec.Code)
	}

	// Invalid PUT config (good >= warn) returns 400
	badBody := `{"default_window":"1h","auto_refresh_seconds":30,"min_sample_count":5,"thresholds":{"ttft_p95_good_ms":6000,"ttft_p95_warn_ms":5000,"error_rate_good_pct":2.0,"error_rate_warn_pct":10.0}}`
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", bytes.NewBufferString(badBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid thresholds, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestService_BatchMetricsAndDetail_CacheHitRateFields(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq-cache.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)

	repo := &mockRepo{
		opsEnabled: true,
		accounts: map[int64]AccountRuntimeRow{
			101: {ID: 101, Name: "cache-rich", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true},
			102: {ID: 102, Name: "zero-token", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true},
			103: {ID: 103, Name: "zero-cache-healthy", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true},
		},
		usage: map[int64]UsageAggRow{
			101: {
				AccountID:                101,
				SuccessCount:             40,
				TTFTSampleCount:          40,
				TTFTAvgMs:                intPtr(450),
				TTFTP50Ms:                intPtr(400),
				TTFTP95Ms:                intPtr(900),
				InputTokens:              10000,
				CacheCreationTokens:      15000,
				CacheReadTokens:          75000,
				CacheEligibleRequests:    32,
				CacheEligibleInputTokens: 90000,
				CacheHitRequests:         30,
			},
			102: {
				AccountID:       102,
				SuccessCount:    10,
				TTFTSampleCount: 10,
				TTFTP50Ms:       intPtr(400),
				TTFTP95Ms:       intPtr(800),
			},
			103: {
				AccountID:                103,
				SuccessCount:             40,
				TTFTSampleCount:          40,
				TTFTP50Ms:                intPtr(400),
				TTFTP95Ms:                intPtr(850),
				InputTokens:              80000,
				CacheCreationTokens:      20000,
				CacheReadTokens:          0,
				CacheEligibleRequests:    40,
				CacheEligibleInputTokens: 100000,
				CacheHitRequests:         0,
			},
		},
		tsUsage: []TimeseriesUsageBucket{
			{
				BucketIndex:         3,
				SuccessCount:        20,
				TTFTAvgMs:           intPtr(420),
				TTFTP50Ms:           intPtr(400),
				TTFTP95Ms:           intPtr(850),
				InputTokens:         4000,
				CacheCreationTokens: 6000,
				CacheReadTokens:     30000,
			},
			{
				BucketIndex:         11,
				SuccessCount:        20,
				TTFTAvgMs:           intPtr(480),
				TTFTP50Ms:           intPtr(450),
				TTFTP95Ms:           intPtr(900),
				InputTokens:         6000,
				CacheCreationTokens: 9000,
				CacheReadTokens:     45000,
			},
		},
		modelUsage: []ModelUsageRow{
			{
				Model:                 "claude-sonnet-4-5",
				SuccessCount:          40,
				TTFTSampleCount:       40,
				TTFTP50Ms:             intPtr(400),
				TTFTP95Ms:             intPtr(900),
				InputTokens:           10000,
				CacheCreationTokens:   15000,
				CacheReadTokens:       75000,
				CacheEligibleRequests: 32,
			},
		},
		modelErrors: []ModelErrorRow{
			{Model: "claude-opus-4-5", ErrorCount: 2},
		},
	}

	svc := NewService(repo, store)
	svc.nowFunc = func() time.Time { return now }

	batch, err := svc.GetBatchMetrics(context.Background(), BatchMetricsRequest{
		AccountIDs: []int64{101, 102, 103},
		Window:     "1h",
	})
	if err != nil {
		t.Fatalf("GetBatchMetrics failed: %v", err)
	}

	// Thresholds must expose default cache rate thresholds.
	if batch.Thresholds.CacheRateGoodPct != 90.0 ||
		batch.Thresholds.CacheRateWarnPct != 80.0 ||
		batch.Thresholds.CacheRateMinInputTokens != 16384 {
		t.Fatalf("unexpected cache thresholds: %+v", batch.Thresholds)
	}

	// Account 101: 75000 / 100000 = 75.0%, eligible hit = 75000 / 90000 = 83.33%, creation = 15000 / 90000 = 16.67%.
	m101 := batch.Items["101"]
	if m101.CacheHitRatePct == nil || *m101.CacheHitRatePct != 75.0 {
		t.Fatalf("acc 101 CacheHitRatePct = %v, want 75.0", m101.CacheHitRatePct)
	}
	if m101.CacheEligibleHitRatePct == nil || *m101.CacheEligibleHitRatePct != 83.33 {
		t.Fatalf("acc 101 CacheEligibleHitRatePct = %v, want 83.33", m101.CacheEligibleHitRatePct)
	}
	if m101.CacheCreationRatePct == nil || *m101.CacheCreationRatePct != 16.67 {
		t.Fatalf("acc 101 CacheCreationRatePct = %v, want 16.67", m101.CacheCreationRatePct)
	}
	if m101.InputTokens != 10000 ||
		m101.CacheReadTokens != 75000 ||
		m101.CacheCreationTokens != 15000 ||
		m101.CacheTotalInputTokens != 100000 ||
		m101.CacheEligibleRequests != 32 ||
		m101.CacheEligibleInputTokens != 90000 ||
		m101.CacheHitRequests != 30 {
		t.Fatalf("acc 101 token fields mismatch: %+v", m101)
	}

	// Account 102: zero tokens => nil cache hit rates.
	m102 := batch.Items["102"]
	if m102.CacheHitRatePct != nil || m102.CacheEligibleHitRatePct != nil || m102.CacheCreationRatePct != nil {
		t.Fatalf("zero-token account must return nil cache rates, got hit=%v elig=%v create=%v",
			m102.CacheHitRatePct, m102.CacheEligibleHitRatePct, m102.CacheCreationRatePct)
	}
	if m102.CacheTotalInputTokens != 0 {
		t.Fatalf("zero-token account expected CacheTotalInputTokens=0, got %d", m102.CacheTotalInputTokens)
	}

	// Account 103: 0% cache hit rate still gets GradeHealthy (cost metric != outage grade).
	m103 := batch.Items["103"]
	if m103.CacheHitRatePct == nil || *m103.CacheHitRatePct != 0.0 {
		t.Fatalf("acc 103 expected 0.0%% cache hit rate, got %v", m103.CacheHitRatePct)
	}
	if m103.HealthGrade != GradeHealthy {
		t.Fatalf("0%% cache hit rate must NOT downgrade HealthGrade, got %q", m103.HealthGrade)
	}

	// GetAccountDetail populates cache fields in Summary, Timeseries, and ModelBreakdown.
	detail, err := svc.GetAccountDetail(context.Background(), 101, "1h", nil)
	if err != nil {
		t.Fatalf("GetAccountDetail failed: %v", err)
	}
	if detail.Summary.CacheHitRatePct == nil || *detail.Summary.CacheHitRatePct != 75.0 ||
		detail.Summary.CacheTotalInputTokens != 100000 {
		t.Fatalf("detail Summary cache fields mismatch: rate=%v total=%d",
			detail.Summary.CacheHitRatePct, detail.Summary.CacheTotalInputTokens)
	}
	if detail.Timeseries[0].CacheHitRatePct != nil || detail.Timeseries[0].CacheTotalInputTokens != 0 {
		t.Fatalf("expected empty timeseries bucket 0 to have nil CacheHitRatePct and 0 tokens, got %+v", detail.Timeseries[0])
	}
	b3 := detail.Timeseries[3]
	if b3.CacheHitRatePct == nil || *b3.CacheHitRatePct != 75.0 ||
		b3.InputTokens != 4000 || b3.CacheCreationTokens != 6000 || b3.CacheReadTokens != 30000 || b3.CacheTotalInputTokens != 40000 {
		t.Fatalf("unexpected timeseries bucket 3 cache fields: %+v", b3)
	}
	b11 := detail.Timeseries[11]
	if b11.CacheHitRatePct == nil || *b11.CacheHitRatePct != 75.0 || b11.CacheTotalInputTokens != 60000 {
		t.Fatalf("unexpected timeseries bucket 11 cache fields: %+v", b11)
	}

	if len(detail.ModelBreakdown) != 2 {
		t.Fatalf("expected 2 models in breakdown, got %d", len(detail.ModelBreakdown))
	}
	topModel := detail.ModelBreakdown[0]
	if topModel.Model != "claude-sonnet-4-5" ||
		topModel.CacheHitRatePct == nil || *topModel.CacheHitRatePct != 75.0 ||
		topModel.InputTokens != 10000 ||
		topModel.CacheReadTokens != 75000 ||
		topModel.CacheCreationTokens != 15000 ||
		topModel.CacheTotalInputTokens != 100000 ||
		topModel.CacheEligibleRequests != 32 {
		t.Fatalf("unexpected top model cache breakdown: %+v", topModel)
	}
	errOnlyModel := detail.ModelBreakdown[1]
	if errOnlyModel.Model != "claude-opus-4-5" || errOnlyModel.CacheHitRatePct != nil || errOnlyModel.CacheTotalInputTokens != 0 {
		t.Fatalf("error-only model should have nil cache rate and 0 tokens, got %+v", errOnlyModel)
	}
}

func TestScoringReliabilityCfg_EffectiveWeightsCloneAndProfileHash(t *testing.T) {
	// 1. DefaultScoringConfig calibrated weights
	def := DefaultScoringConfig()
	if !def.Reliability.EffectiveExemptNonUpstream() {
		t.Fatal("default EffectiveExemptNonUpstream must be true")
	}
	if !def.Reliability.UseExplicitZeroWeights {
		t.Fatal("default UseExplicitZeroWeights must be true")
	}
	wAuth, wTo, w5xx, w429, w4xx, wOther, rec := def.Reliability.EffectiveWeights()
	if wAuth != 3.0 || wTo != 2.0 || w5xx != 1.5 || w429 != 0.75 || w4xx != 0.0 || wOther != 0.5 || rec != 0.70 {
		t.Fatalf("unexpected default EffectiveWeights: %.2f %.2f %.2f %.2f %.2f %.2f %.2f",
			wAuth, wTo, w5xx, w429, w4xx, wOther, rec)
	}

	// 2. Uninitialized zero struct (UseExplicitZeroWeights=false) falls back to calibrated defaults
	zeroCfg := ScoringReliabilityCfg{}
	if !zeroCfg.EffectiveExemptNonUpstream() {
		t.Fatal("nil ExemptNonUpstream must default to true")
	}
	wAuth, wTo, w5xx, w429, w4xx, wOther, rec = zeroCfg.EffectiveWeights()
	if wAuth != 3.0 || wTo != 2.0 || w5xx != 1.5 || w429 != 0.75 || w4xx != 0.0 || wOther != 0.5 || rec != 0.70 {
		t.Fatalf("unexpected zero-struct EffectiveWeights: %.2f %.2f %.2f %.2f %.2f %.2f %.2f",
			wAuth, wTo, w5xx, w429, w4xx, wOther, rec)
	}

	// 3. Explicit all-zero with UseExplicitZeroWeights=true honors 0.0 verbatim
	allZero := ScoringReliabilityCfg{UseExplicitZeroWeights: true}
	wAuth, wTo, w5xx, w429, w4xx, wOther, rec = allZero.EffectiveWeights()
	if wAuth != 0 || wTo != 0 || w5xx != 0 || w429 != 0 || w4xx != 0 || wOther != 0 || rec != 0 {
		t.Fatalf("expected all zeros with UseExplicitZeroWeights=true, got %.2f %.2f %.2f %.2f %.2f %.2f %.2f",
			wAuth, wTo, w5xx, w429, w4xx, wOther, rec)
	}

	// 4. Partial zero without UseExplicitZeroWeights honors explicit 0.0 because at least one weight > 0
	partial := ScoringReliabilityCfg{
		WeightAuth:              4.0,
		WeightTimeout:           0.0,
		Weight5xx:               1.5,
		Weight429:               0.0,
		Weight4xx:               0.0,
		WeightOther:             0.0,
		RecoveredFailoverFactor: 0.5,
	}
	wAuth, wTo, w5xx, w429, w4xx, wOther, rec = partial.EffectiveWeights()
	if wAuth != 4.0 || wTo != 0.0 || w5xx != 1.5 || w429 != 0.0 || w4xx != 0.0 || wOther != 0.0 || rec != 0.5 {
		t.Fatalf("partial zero weights not honored verbatim: %.2f %.2f %.2f %.2f %.2f %.2f %.2f",
			wAuth, wTo, w5xx, w429, w4xx, wOther, rec)
	}

	// 5. Negative / NaN / Inf values fall back to defaults; RecoveredFailoverFactor > 1 clamps to 1.0
	bad := ScoringReliabilityCfg{
		WeightAuth:              -1,
		WeightTimeout:           math.NaN(),
		Weight5xx:               math.Inf(1),
		Weight429:               0.0,
		Weight4xx:               -2.0,
		WeightOther:             0.5,
		RecoveredFailoverFactor: 1.5,
		UseExplicitZeroWeights:  true,
	}
	wAuth, wTo, w5xx, w429, w4xx, wOther, rec = bad.EffectiveWeights()
	if wAuth != 3.0 || wTo != 2.0 || w5xx != 1.5 || w429 != 0.0 || w4xx != 0.0 || wOther != 0.5 || rec != 1.0 {
		t.Fatalf("invalid floats did not clamp/default properly: %.2f %.2f %.2f %.2f %.2f %.2f %.2f",
			wAuth, wTo, w5xx, w429, w4xx, wOther, rec)
	}

	// 6. Clone deep-copies ExemptNonUpstream pointer
	cloned := def.Clone()
	*cloned.Reliability.ExemptNonUpstream = false
	if !def.Reliability.EffectiveExemptNonUpstream() {
		t.Fatal("mutating cloned ExemptNonUpstream mutated original")
	}

	// 7. ScoringProfileHash changes when ExemptNonUpstream or reliability weights change
	hBase := def.ScoringProfileHash()
	if hBase == cloned.ScoringProfileHash() {
		t.Fatal("ScoringProfileHash must change when ExemptNonUpstream flips")
	}
	modW := def.Clone()
	modW.Reliability.Weight429 = 0.0
	if hBase == modW.ScoringProfileHash() {
		t.Fatal("ScoringProfileHash must change when reliability weights change")
	}
}

func TestConfigStore_BackwardCompatOldJSONAndZeroWeightsValidation(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "account-quality.json")
	// Legacy config JSON without exempt_non_upstream or use_explicit_zero_weights
	legacyJSON := `{
  "default_window": "1h",
  "auto_refresh_seconds": 30,
  "include_recovered_failovers": true,
  "auth_error_immediate_unhealthy": true,
  "min_sample_count": 8,
  "thresholds": {
    "ttft_p95_good_ms": 8000,
    "ttft_p95_warn_ms": 20000,
    "error_rate_good_pct": 5.0,
    "error_rate_warn_pct": 15.0
  },
  "scoring": {
    "enabled": true,
    "preset": "balanced",
    "weights": {"reliability": 0.45, "ttft": 0.25, "latency": 0.15, "stability": 0.15},
    "windows": {"short_minutes": 15, "medium_minutes": 60, "long_minutes": 360, "short_weight": 0.5, "medium_weight": 0.3, "long_weight": 0.2, "window_damp_k": 2},
    "latency": {"good_ms": 5000, "warn_ms": 18000, "half_life_hours": 6, "max_age_hours": 48, "fail_cap_non_auth": 55, "fail_cap_auth": 15, "fail_recent_hours": 2, "online_recovery_successes": 2, "duration_good_ms": 20000, "duration_warn_ms": 60000},
    "reliability": {"prior_score": 72, "bayes_k": 8, "weight_auth": 3, "weight_timeout": 2, "weight_5xx": 1.5, "weight_429": 0.75, "weight_4xx": 0.5, "weight_other": 1.0, "recovered_failover_factor": 0.7},
    "ema": {"alpha_up": 0.25, "alpha_down": 0.55, "reset_gap_minutes": 30},
    "curve": {"type": "head_cluster_tail_spread", "priority_min": 1, "priority_max": 1000, "head_score_threshold": 80, "head_priority_ceil": 20, "head_exponent": 1.6, "tail_steepness": 2.4, "head_bucket_mode": "tiered", "head_tier_hysteresis": 1.5},
    "hysteresis": {"min_score_delta": 3, "min_priority_delta": 5, "cooldown_seconds": 300, "max_step_up": 150, "emergency_drop_delta": 20, "emergency_bypass": true},
    "anti_starvation": {"enabled": true, "demoted_priority_threshold": 500, "cooldown_minutes": 30, "probe_priority": 180, "probe_budget_per_hour": 4, "auth_lock_minutes": 120, "probe_cooldown_hours": 6},
    "scheduling": {"mode": "dry_run", "interval_seconds": 60, "max_changes_per_run": 50, "only_schedulable": true, "pinned_account_ids": []},
    "daily": {"default_timezone": "Asia/Shanghai", "retention_days": 90, "today_cache_ttl_seconds": 300, "min_requests_for_decision": 20, "strong_topup_min_requests": 80, "peak_min_requests": 15}
  }
}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("NewConfigStore failed on legacy JSON: %v", err)
	}
	loaded := store.Get()
	if !loaded.EffectiveScoring().Reliability.EffectiveExemptNonUpstream() {
		t.Fatal("legacy config must default ExemptNonUpstream=true")
	}
	if loaded.EffectiveScoring().Reliability.Weight4xx != 0.5 {
		t.Fatalf("legacy config should preserve persisted weight_4xx=0.5, got %.2f", loaded.EffectiveScoring().Reliability.Weight4xx)
	}

	// Save explicit zero weights + exempt_non_upstream=false and verify reload round-trip
	loaded.Scoring.Reliability.ExemptNonUpstream = BoolPtr(false)
	loaded.Scoring.Reliability.UseExplicitZeroWeights = true
	loaded.Scoring.Reliability.Weight429 = 0.0
	loaded.Scoring.Reliability.Weight4xx = 0.0
	loaded.Scoring.Reliability.WeightOther = 0.0
	loaded.Scoring.Reliability.RecoveredFailoverFactor = 0.0
	if err := store.Save(loaded); err != nil {
		t.Fatalf("Save with zero weights failed: %v", err)
	}
	reloadedStore, err := NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	rel := reloadedStore.Get().EffectiveScoring().Reliability
	if rel.EffectiveExemptNonUpstream() {
		t.Fatal("expected reloaded ExemptNonUpstream=false")
	}
	wAuth, wTo, w5xx, w429, w4xx, wOther, rec := rel.EffectiveWeights()
	if wAuth != 3.0 || wTo != 2.0 || w5xx != 1.5 || w429 != 0.0 || w4xx != 0.0 || wOther != 0.0 || rec != 0.0 {
		t.Fatalf("reloaded zero weights mismatch: %.2f %.2f %.2f %.2f %.2f %.2f %.2f",
			wAuth, wTo, w5xx, w429, w4xx, wOther, rec)
	}

	// Validation rejects out-of-range reliability weights
	bad := DefaultScoringConfig()
	bad.Reliability.Weight429 = -0.5
	if err := ValidateScoringConfig(bad); err == nil {
		t.Fatal("expected validation error for negative weight_429")
	}
	bad.Reliability.Weight429 = 20.5
	if err := ValidateScoringConfig(bad); err == nil {
		t.Fatal("expected validation error for weight_429 > 20")
	}
	bad = DefaultScoringConfig()
	bad.Reliability.RecoveredFailoverFactor = 1.1
	if err := ValidateScoringConfig(bad); err == nil {
		t.Fatal("expected validation error for recovered_failover_factor > 1")
	}
}

func TestService_ExemptErrorCountAndDisableExemptionFoldBack(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq-exempt.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	repo := &mockRepo{
		opsEnabled: true,
		accounts: map[int64]AccountRuntimeRow{
			201: {ID: 201, Name: "acc-exempt", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true},
		},
		usage: map[int64]UsageAggRow{
			201: {AccountID: 201, SuccessCount: 100, TTFTSampleCount: 100, TTFTP50Ms: intPtr(400), TTFTP95Ms: intPtr(800)},
		},
		errors: map[int64]ErrorAggRow{
			201: {
				AccountID:              201,
				ErrorCount:             2,
				ClientVisibleErrorCount: 2,
				Error5xxCount:          2,
				ExemptErrorCount:       15,
			},
		},
		tsUsage: []TimeseriesUsageBucket{
			{BucketIndex: 5, SuccessCount: 50},
		},
		tsErrors: []TimeseriesErrorBucket{
			{BucketIndex: 5, ErrorCount: 2, ExemptErrorCount: 15},
		},
		errorBreakdown: []ErrorBreakdownItem{
			{Category: Category5xx, StatusCode: 502, ErrorType: "upstream_error", Count: 7, RecoveredCount: 2, Exempt: false, ExemptReason: ""},
			{Category: CategoryAuth, StatusCode: 403, ErrorType: "upstream_error", Count: 5, RecoveredCount: 1, Exempt: false, ExemptReason: ""},
			{Category: CategoryAuth, StatusCode: 403, ErrorType: "upstream_error", Count: 10, RecoveredCount: 3, Exempt: true, ExemptReason: ExemptReasonBalanceInsufficient},
		},
		modelUsage: []ModelUsageRow{
			{Model: "claude-sonnet-4-5", SuccessCount: 100},
		},
		modelErrors: []ModelErrorRow{
			{Model: "claude-sonnet-4-5", ErrorCount: 2, ExemptErrorCount: 5},
			{Model: "nonexistent-model-404", ErrorCount: 0, ExemptErrorCount: 10},
		},
		recentErrors: []RecentErrorItem{
			{StatusCode: 403, ErrorCategory: CategoryAuth, Exempt: true, ExemptReason: ExemptReasonBalanceInsufficient, Message: "Insufficient account balance"},
		},
	}

	svc := NewService(repo, store)
	svc.nowFunc = func() time.Time { return now }

	// 1. Default (exempt_non_upstream = true): exempt errors excluded from ErrorCount and reported in ExemptErrorCount
	batch, err := svc.GetBatchMetrics(context.Background(), BatchMetricsRequest{AccountIDs: []int64{201}, Window: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	m := batch.Items["201"]
	if m.ErrorCount != 2 || m.ExemptErrorCount != 15 || m.TotalRequests != 102 {
		t.Fatalf("exempt=true batch mismatch: err=%d exempt=%d total=%d", m.ErrorCount, m.ExemptErrorCount, m.TotalRequests)
	}
	if m.HealthGrade != GradeHealthy {
		t.Fatalf("exempt balance errors must not degrade healthy account, got %q", m.HealthGrade)
	}

	detail, err := svc.GetAccountDetail(context.Background(), 201, "1h", nil)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Summary.ErrorCount != 2 || detail.Summary.ExemptErrorCount != 15 {
		t.Fatalf("exempt=true detail summary mismatch: err=%d exempt=%d", detail.Summary.ErrorCount, detail.Summary.ExemptErrorCount)
	}
	if detail.Timeseries[5].ErrorCount != 2 {
		t.Fatalf("exempt=true timeseries bucket 5 err=%d, want 2", detail.Timeseries[5].ErrorCount)
	}
	if len(detail.ModelBreakdown) != 1 || detail.ModelBreakdown[0].Model != "claude-sonnet-4-5" || detail.ModelBreakdown[0].ErrorCount != 2 {
		t.Fatalf("exempt=true model breakdown should exclude exempt-only 404 model, got %+v", detail.ModelBreakdown)
	}
	if !detail.ErrorBreakdown[2].Exempt || detail.ErrorBreakdown[2].ExemptReason != ExemptReasonBalanceInsufficient {
		t.Fatalf("exempt=true breakdown should preserve exempt metadata, got %+v", detail.ErrorBreakdown[2])
	}
	if !detail.RecentErrors[0].Exempt || detail.RecentErrors[0].ExemptReason != ExemptReasonBalanceInsufficient {
		t.Fatalf("exempt=true recent error should preserve exempt metadata, got %+v", detail.RecentErrors[0])
	}
	for _, fn := range []string{"QueryErrorsBatch", "QueryTimeseriesErrors", "QueryErrorBreakdown", "QueryModelErrors", "QueryRecentErrors"} {
		if got, ok := repo.seenExemptCtx[fn]; !ok || !got {
			t.Fatalf("exempt=true expected ctx flag true for %s, got ok=%v val=%v", fn, ok, got)
		}
	}

	// 2. Disable exemption (exempt_non_upstream = false): passes false in ctx, folds fallback cleanly,
	//    preserves recovered + visible == error_count, and merges/re-sorts duplicate breakdown rows.
	cfg := svc.GetConfig()
	cfg.Scoring.Reliability.ExemptNonUpstream = BoolPtr(false)
	if _, err := svc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}

	batch2, err := svc.GetBatchMetrics(context.Background(), BatchMetricsRequest{AccountIDs: []int64{201}, Window: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	m2 := batch2.Items["201"]
	if m2.ErrorCount != 17 || m2.ErrorOtherCount != 15 || m2.ExemptErrorCount != 0 || m2.TotalRequests != 117 {
		t.Fatalf("exempt=false batch fold-back mismatch: err=%d other=%d exempt=%d total=%d",
			m2.ErrorCount, m2.ErrorOtherCount, m2.ExemptErrorCount, m2.TotalRequests)
	}
	if m2.RecoveredFailoverCount+m2.ClientVisibleErrorCount != m2.ErrorCount {
		t.Fatalf("exempt=false broken recovered+visible invariant: %d + %d != %d",
			m2.RecoveredFailoverCount, m2.ClientVisibleErrorCount, m2.ErrorCount)
	}

	detail2, err := svc.GetAccountDetail(context.Background(), 201, "1h", nil)
	if err != nil {
		t.Fatal(err)
	}
	if detail2.Summary.ErrorCount != 17 || detail2.Summary.ErrorOtherCount != 15 || detail2.Summary.ExemptErrorCount != 0 {
		t.Fatalf("exempt=false detail summary fold-back mismatch: err=%d other=%d exempt=%d",
			detail2.Summary.ErrorCount, detail2.Summary.ErrorOtherCount, detail2.Summary.ExemptErrorCount)
	}
	if detail2.Summary.RecoveredFailoverCount+detail2.Summary.ClientVisibleErrorCount != detail2.Summary.ErrorCount {
		t.Fatalf("exempt=false detail summary broken recovered+visible invariant: %d + %d != %d",
			detail2.Summary.RecoveredFailoverCount, detail2.Summary.ClientVisibleErrorCount, detail2.Summary.ErrorCount)
	}
	if detail2.Timeseries[5].ErrorCount != 17 {
		t.Fatalf("exempt=false timeseries bucket 5 err=%d, want 17", detail2.Timeseries[5].ErrorCount)
	}
	if len(detail2.ModelBreakdown) != 2 || detail2.ModelBreakdown[0].ErrorCount != 7 || detail2.ModelBreakdown[1].ErrorCount != 10 {
		t.Fatalf("exempt=false model breakdown should fold back exempt errors, got %+v", detail2.ModelBreakdown)
	}
	// Duplicate (auth, 403, upstream_error) rows (5 + 10 = 15, rec 1 + 3 = 4) must merge and sort before (5xx, 502, count=7).
	if len(detail2.ErrorBreakdown) != 2 {
		t.Fatalf("exempt=false expected 2 merged breakdown rows, got %d: %+v", len(detail2.ErrorBreakdown), detail2.ErrorBreakdown)
	}
	if detail2.ErrorBreakdown[0].StatusCode != 403 || detail2.ErrorBreakdown[0].Count != 15 ||
		detail2.ErrorBreakdown[0].RecoveredCount != 4 || detail2.ErrorBreakdown[0].Exempt || detail2.ErrorBreakdown[0].ExemptReason != "" {
		t.Fatalf("exempt=false breakdown[0] mismatch: %+v", detail2.ErrorBreakdown[0])
	}
	if detail2.ErrorBreakdown[1].StatusCode != 502 || detail2.ErrorBreakdown[1].Count != 7 || detail2.ErrorBreakdown[1].Exempt {
		t.Fatalf("exempt=false breakdown[1] mismatch: %+v", detail2.ErrorBreakdown[1])
	}
	if detail2.RecentErrors[0].Exempt || detail2.RecentErrors[0].ExemptReason != "" {
		t.Fatalf("exempt=false recent error must clear exempt flags, got %+v", detail2.RecentErrors[0])
	}
	for _, fn := range []string{"QueryErrorsBatch", "QueryTimeseriesErrors", "QueryErrorBreakdown", "QueryModelErrors", "QueryRecentErrors"} {
		if got, ok := repo.seenExemptCtx[fn]; !ok || got {
			t.Fatalf("exempt=false expected ctx flag false for %s, got ok=%v val=%v", fn, ok, got)
		}
	}
}

func TestExemptNonUpstreamCtxHelper(t *testing.T) {
	if !exemptNonUpstreamFromCtx(nil) {
		t.Fatal("nil context must default to true")
	}
	if !exemptNonUpstreamFromCtx(context.Background()) {
		t.Fatal("bare context must default to true")
	}
	if exemptNonUpstreamFromCtx(withExemptNonUpstream(context.Background(), false)) {
		t.Fatal("expected false from withExemptNonUpstream(ctx, false)")
	}
	if !exemptNonUpstreamFromCtx(withExemptNonUpstream(context.Background(), true)) {
		t.Fatal("expected true from withExemptNonUpstream(ctx, true)")
	}
}

type blockingTelemetryRepo struct {
	mockRepo

	// Optional synchronization gate for QueryUsageBatch.
	usageStartedOnce sync.Once
	usageStarted     chan struct{}
	usageRelease     chan struct{}

	// Optional concurrency tracker across all 10 GetAccountDetail repo methods.
	queryDelay    time.Duration
	inFlight      atomic.Int64
	maxConcurrent atomic.Int64
	totalCalls    atomic.Int64
	sawDeadline   atomic.Bool
}

func (r *blockingTelemetryRepo) trackEnter(ctx context.Context) error {
	if _, ok := ctx.Deadline(); ok {
		r.sawDeadline.Store(true)
	}
	r.totalCalls.Add(1)
	cur := r.inFlight.Add(1)
	for {
		prev := r.maxConcurrent.Load()
		if cur <= prev || r.maxConcurrent.CompareAndSwap(prev, cur) {
			break
		}
	}
	if r.queryDelay > 0 {
		timer := time.NewTimer(r.queryDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			r.inFlight.Add(-1)
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

func (r *blockingTelemetryRepo) trackExit() {
	r.inFlight.Add(-1)
}

func (r *blockingTelemetryRepo) IsOpsMonitoringEnabled(ctx context.Context) (bool, error) {
	if err := r.trackEnter(ctx); err != nil {
		return false, err
	}
	defer r.trackExit()
	return r.mockRepo.IsOpsMonitoringEnabled(ctx)
}

func (r *blockingTelemetryRepo) QueryAccountsRuntime(ctx context.Context, ids []int64) (map[int64]AccountRuntimeRow, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryAccountsRuntime(ctx, ids)
}

func (r *blockingTelemetryRepo) QueryUsageBatch(ctx context.Context, ids []int64, start, end time.Time) (map[int64]UsageAggRow, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	if r.usageStarted != nil {
		r.usageStartedOnce.Do(func() { close(r.usageStarted) })
	}
	if r.usageRelease != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-r.usageRelease:
		}
	}
	return r.mockRepo.QueryUsageBatch(ctx, ids, start, end)
}

func (r *blockingTelemetryRepo) QueryErrorsBatch(ctx context.Context, ids []int64, start, end time.Time, includeRecovered bool) (map[int64]ErrorAggRow, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryErrorsBatch(ctx, ids, start, end, includeRecovered)
}

func (r *blockingTelemetryRepo) QueryTimeseriesUsage(ctx context.Context, id int64, start, end time.Time, bucket int64) ([]TimeseriesUsageBucket, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryTimeseriesUsage(ctx, id, start, end, bucket)
}

func (r *blockingTelemetryRepo) QueryTimeseriesErrors(ctx context.Context, id int64, start, end time.Time, bucket int64, includeRecovered bool) ([]TimeseriesErrorBucket, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryTimeseriesErrors(ctx, id, start, end, bucket, includeRecovered)
}

func (r *blockingTelemetryRepo) QueryErrorBreakdown(ctx context.Context, id int64, start, end time.Time, includeRecovered bool) ([]ErrorBreakdownItem, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryErrorBreakdown(ctx, id, start, end, includeRecovered)
}

func (r *blockingTelemetryRepo) QueryModelUsage(ctx context.Context, id int64, start, end time.Time) ([]ModelUsageRow, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryModelUsage(ctx, id, start, end)
}

func (r *blockingTelemetryRepo) QueryModelErrors(ctx context.Context, id int64, start, end time.Time, includeRecovered bool) ([]ModelErrorRow, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryModelErrors(ctx, id, start, end, includeRecovered)
}

func (r *blockingTelemetryRepo) QueryRecentErrors(ctx context.Context, id int64, start, end time.Time, includeRecovered bool, limit int) ([]RecentErrorItem, error) {
	if err := r.trackEnter(ctx); err != nil {
		return nil, err
	}
	defer r.trackExit()
	return r.mockRepo.QueryRecentErrors(ctx, id, start, end, includeRecovered, limit)
}

func TestService_GetBatchMetrics_SingleflightCallerCancelDoesNotPoisonPeer(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq-sf-batch.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo := &blockingTelemetryRepo{
		mockRepo: mockRepo{
			opsEnabled: true,
			accounts: map[int64]AccountRuntimeRow{
				101: {ID: 101, Name: "acc-1", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true},
			},
			usage: map[int64]UsageAggRow{
				101: {AccountID: 101, SuccessCount: 42, TTFTSampleCount: 42, TTFTAvgMs: intPtr(500), TTFTP50Ms: intPtr(450), TTFTP95Ms: intPtr(900)},
			},
		},
		usageStarted: make(chan struct{}),
		usageRelease: make(chan struct{}),
	}
	svc := NewService(repo, store)
	req := BatchMetricsRequest{AccountIDs: []int64{101}, Window: "1h"}

	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, callErr := svc.GetBatchMetrics(ctx1, req)
		errCh1 <- callErr
	}()

	<-repo.usageStarted

	type peerResult struct {
		resp *BatchMetricsResponse
		err  error
	}
	peerCh := make(chan peerResult, 1)
	go func() {
		resp, callErr := svc.GetBatchMetrics(context.Background(), req)
		peerCh <- peerResult{resp: resp, err: callErr}
	}()

	// Let peer join the in-flight singleflight call before cancelling caller 1.
	time.Sleep(25 * time.Millisecond)
	cancel1()

	// Caller 1 must exit promptly with context.Canceled even while the shared query is still blocked.
	select {
	case err1 := <-errCh1:
		if !errors.Is(err1, context.Canceled) {
			t.Fatalf("expected caller 1 context.Canceled, got %v", err1)
		}
	case <-time.After(time.Second):
		t.Fatal("caller 1 did not return promptly after cancellation")
	}

	close(repo.usageRelease)

	select {
	case pr := <-peerCh:
		if pr.err != nil {
			t.Fatalf("coalesced peer failed after caller 1 cancel: %v", pr.err)
		}
		if pr.resp == nil || pr.resp.Items["101"].SuccessCount != 42 {
			t.Fatalf("unexpected peer response: %+v", pr.resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced peer timed out")
	}

	if !repo.sawDeadline.Load() {
		t.Fatal("expected detached singleflight context to carry a bounded deadline")
	}
	repo.mu.Lock()
	calls := repo.usageCalls
	repo.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected 1 coalesced QueryUsageBatch call, got %d", calls)
	}

	// Follow-up caller must hit cache populated by the detached singleflight execution.
	res3, err := svc.GetBatchMetrics(context.Background(), req)
	if err != nil {
		t.Fatalf("follow-up GetBatchMetrics failed: %v", err)
	}
	if !res3.CacheHit {
		t.Fatal("expected cache hit on follow-up call")
	}
}

func TestService_GetAccountDetail_CacheSingleflightCancelAndConcurrencyLimit(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq-detail-opt.json"))
	if err != nil {
		t.Fatal(err)
	}
	newRepo := func(delay time.Duration, withGate bool) *blockingTelemetryRepo {
		r := &blockingTelemetryRepo{
			mockRepo: mockRepo{
				opsEnabled: true,
				accounts: map[int64]AccountRuntimeRow{
					101: {ID: 101, Name: "acc-detail", Platform: "anthropic", Type: "oauth", Status: "active", Schedulable: true},
				},
				usage: map[int64]UsageAggRow{
					101: {AccountID: 101, SuccessCount: 25, TTFTSampleCount: 25, TTFTAvgMs: intPtr(600), TTFTP50Ms: intPtr(550), TTFTP95Ms: intPtr(1100)},
				},
			},
			queryDelay: delay,
		}
		if withGate {
			r.usageStarted = make(chan struct{})
			r.usageRelease = make(chan struct{})
		}
		return r
	}

	// 1. Concurrency cap <= 4 across all 10 queries + short TTL cache + invalidation hooks.
	repo := newRepo(20*time.Millisecond, false)
	svc := NewService(repo, store)

	d1, err := svc.GetAccountDetail(context.Background(), 101, "1h", nil)
	if err != nil {
		t.Fatalf("GetAccountDetail #1 failed: %v", err)
	}
	if d1.AccountMeta.ID != 101 || d1.Summary.SuccessCount != 25 {
		t.Fatalf("unexpected detail response: %+v", d1)
	}
	if gotMax := repo.maxConcurrent.Load(); gotMax > detailMaxConcurrentQueries {
		t.Fatalf("detail query fan-out exceeded concurrency limit %d: max=%d", detailMaxConcurrentQueries, gotMax)
	}
	if gotMax := repo.maxConcurrent.Load(); gotMax < 2 {
		t.Fatalf("expected bounded parallelism (>=2), got max=%d", gotMax)
	}
	callsAfterFirst := repo.totalCalls.Load()
	if callsAfterFirst != 10 {
		t.Fatalf("expected 10 repo calls on cold detail load, got %d", callsAfterFirst)
	}

	// Second call hits detailCache with 0 extra DB calls.
	d2, err := svc.GetAccountDetail(context.Background(), 101, "1h", nil)
	if err != nil {
		t.Fatalf("GetAccountDetail #2 failed: %v", err)
	}
	if d2.AccountMeta.ID != 101 {
		t.Fatalf("unexpected cached detail response: %+v", d2)
	}
	if repo.totalCalls.Load() != callsAfterFirst {
		t.Fatalf("expected detail cache hit with 0 extra DB calls, got %d -> %d", callsAfterFirst, repo.totalCalls.Load())
	}

	// InvalidateCache (e.g. after priority applied) clears detailCache too.
	svc.InvalidateCache()
	if _, err := svc.GetAccountDetail(context.Background(), 101, "1h", nil); err != nil {
		t.Fatalf("GetAccountDetail after InvalidateCache failed: %v", err)
	}
	if repo.totalCalls.Load() != callsAfterFirst*2 {
		t.Fatalf("expected detail cache miss after InvalidateCache, calls=%d", repo.totalCalls.Load())
	}

	// UpdateConfig also clears detailCache.
	cfg := svc.GetConfig()
	cfg.MinSampleCount = 10
	if _, err := svc.UpdateConfig(cfg); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	if _, err := svc.GetAccountDetail(context.Background(), 101, "1h", nil); err != nil {
		t.Fatalf("GetAccountDetail after UpdateConfig failed: %v", err)
	}
	if repo.totalCalls.Load() != callsAfterFirst*3 {
		t.Fatalf("expected detail cache miss after UpdateConfig, calls=%d", repo.totalCalls.Load())
	}

	// 2. Singleflight coalescing + caller cancellation isolation on GetAccountDetail.
	gatedRepo := newRepo(0, true)
	svc2 := NewService(gatedRepo, store)

	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, callErr := svc2.GetAccountDetail(ctx1, 101, "1h", nil)
		errCh1 <- callErr
	}()

	<-gatedRepo.usageStarted

	type detailRes struct {
		resp *AccountDetailResponse
		err  error
	}
	peerCh := make(chan detailRes, 1)
	go func() {
		resp, callErr := svc2.GetAccountDetail(context.Background(), 101, "1h", nil)
		peerCh <- detailRes{resp: resp, err: callErr}
	}()

	time.Sleep(25 * time.Millisecond)
	cancel1()

	select {
	case err1 := <-errCh1:
		if !errors.Is(err1, context.Canceled) {
			t.Fatalf("expected caller 1 context.Canceled, got %v", err1)
		}
	case <-time.After(time.Second):
		t.Fatal("detail caller 1 did not return promptly after cancellation")
	}

	close(gatedRepo.usageRelease)

	select {
	case pr := <-peerCh:
		if pr.err != nil {
			t.Fatalf("coalesced detail peer failed after caller 1 cancel: %v", pr.err)
		}
		if pr.resp == nil || pr.resp.AccountMeta.ID != 101 {
			t.Fatalf("unexpected detail peer response: %+v", pr.resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced detail peer timed out")
	}

	if !gatedRepo.sawDeadline.Load() {
		t.Fatal("expected detached detail singleflight context to carry a bounded deadline")
	}
	gatedRepo.mu.Lock()
	uCalls := gatedRepo.usageCalls
	gatedRepo.mu.Unlock()
	if uCalls != 1 {
		t.Fatalf("expected 1 coalesced detail QueryUsageBatch call, got %d", uCalls)
	}
}

func TestService_UpdateConfig_ValidationVsStorageErrors(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "account-quality.json")
	store, err := NewConfigStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(&mockRepo{opsEnabled: true}, store)
	h := NewHandler(svc, &stubEnabledChecker{enabled: true})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 1. Validation error wraps ErrInvalidArgument -> HTTP 400 INVALID_CONFIG.
	badCfg := svc.GetConfig()
	badCfg.MinSampleCount = 0
	_, err = svc.UpdateConfig(badCfg)
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected validation error to wrap ErrInvalidArgument, got %v", err)
	}

	// 2. Storage/IO failure (target path is a non-empty directory so rename fails) propagates unwrapped -> HTTP 500 CONFIG_SAVE_FAILED.
	if err := os.MkdirAll(filepath.Join(cfgPath, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	validCfg := svc.GetConfig()
	validCfg.MinSampleCount = 12
	_, err = svc.UpdateConfig(validCfg)
	if err == nil {
		t.Fatal("expected storage save error when target config path is a directory")
	}
	if errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("storage/IO save error must NOT wrap ErrInvalidArgument, got %v", err)
	}

	body, err := json.Marshal(validCfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/plugins/account-quality/config", bytes.NewReader(body)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 for config storage failure, got %d: %s", rec.Code, rec.Body.String())
	}
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env["reason"] != "CONFIG_SAVE_FAILED" {
		t.Fatalf("expected reason CONFIG_SAVE_FAILED, got %v", env["reason"])
	}
}

func TestScoringProfileHash_IncludesTTFTPenalty(t *testing.T) {
	base := DefaultScoringConfig()
	hBase := base.ScoringProfileHash()

	// Zero-value TTFTPenalty resolves to identical defaults -> no spurious hash mismatch.
	zeroTTFTPen := base.Clone()
	zeroTTFTPen.TTFTPenalty = ScoringTTFTPenaltyCfg{}
	if zeroTTFTPen.ScoringProfileHash() != hBase {
		t.Fatalf("zero-value TTFTPenalty should match default hash: got %q want %q", zeroTTFTPen.ScoringProfileHash(), hBase)
	}

	// Toggling enabled=false changes hash.
	disabled := base.Clone()
	disabled.TTFTPenalty.Enabled = BoolPtr(false)
	hDisabled := disabled.ScoringProfileHash()
	if hDisabled == hBase {
		t.Fatal("disabling TTFTPenalty must change ScoringProfileHash")
	}

	// Changing warn_ms, max_penalty, or min_samples while enabled changes hash.
	modWarn := base.Clone()
	modWarn.TTFTPenalty.WarnMs = 8000
	if modWarn.ScoringProfileHash() == hBase {
		t.Fatal("changing TTFTPenalty.WarnMs must change ScoringProfileHash")
	}

	modMax := base.Clone()
	modMax.TTFTPenalty.MaxPenalty = 20.0
	if modMax.ScoringProfileHash() == hBase {
		t.Fatal("changing TTFTPenalty.MaxPenalty must change ScoringProfileHash")
	}

	modMin := base.Clone()
	modMin.TTFTPenalty.MinSamples = 5
	if modMin.ScoringProfileHash() == hBase {
		t.Fatal("changing TTFTPenalty.MinSamples must change ScoringProfileHash")
	}

	// Modifying thresholds while TTFTPenalty is disabled must not spuriously churn hash.
	disabledMod := disabled.Clone()
	disabledMod.TTFTPenalty.WarnMs = 15000
	disabledMod.TTFTPenalty.MaxPenalty = 50.0
	if disabledMod.ScoringProfileHash() != hDisabled {
		t.Fatal("modifying TTFTPenalty thresholds while disabled should preserve hash")
	}

	// Modifying TTFTPenalty while TTFT dimension itself is disabled must not spuriously churn hash.
	noTTFT := base.Clone()
	noTTFT.Dimensions.TTFT = BoolPtr(false)
	hNoTTFT := noTTFT.ScoringProfileHash()
	noTTFTMod := noTTFT.Clone()
	noTTFTMod.TTFTPenalty.WarnMs = 15000
	if noTTFTMod.ScoringProfileHash() != hNoTTFT {
		t.Fatal("modifying TTFTPenalty while TTFT dimension is disabled should preserve hash")
	}
}

func TestTTLCache_GetReChecksExpiryBeforeEvict(t *testing.T) {
	var mu sync.Mutex
	curTime := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		mu.Lock()
		curTime = curTime.Add(d)
		mu.Unlock()
	}

	c := NewTTLCache[string](16)
	c.nowFunc = getNow

	// 1. Expired entry that is NOT refreshed gets evicted and returns miss.
	c.Set("expired", "old", 10*time.Second)
	advance(15 * time.Second)
	if v, ok := c.Get("expired"); ok || v != "" {
		t.Fatalf("expected cache miss for expired key, got (%q, %v)", v, ok)
	}
	c.mu.RLock()
	_, stillPresent := c.items["expired"]
	c.mu.RUnlock()
	if stillPresent {
		t.Fatal("expected expired key to be deleted from items map")
	}

	// 2. Expired entry concurrently refreshed between RUnlock and Lock must NOT be evicted.
	c.Set("k", "stale", 10*time.Second)
	advance(15 * time.Second)

	atHook := make(chan struct{})
	resumeHook := make(chan struct{})
	c.beforeEvictLock = func() {
		close(atHook)
		<-resumeHook
	}

	type getResult struct {
		val string
		ok  bool
	}
	resCh := make(chan getResult, 1)
	go func() {
		v, ok := c.Get("k")
		resCh <- getResult{val: v, ok: ok}
	}()

	<-atHook
	// Concurrent writer refreshes "k" before the reader acquires write lock.
	c.Set("k", "fresh", 60*time.Second)
	close(resumeHook)

	r := <-resCh
	if !r.ok || r.val != "fresh" {
		t.Fatalf("expected Get to return concurrently refreshed value (fresh, true), got (%q, %v)", r.val, r.ok)
	}

	// Clear hook and confirm the refreshed entry remains intact in cache.
	c.beforeEvictLock = nil
	if v, ok := c.Get("k"); !ok || v != "fresh" {
		t.Fatalf("refreshed entry was erroneously evicted; got (%q, %v)", v, ok)
	}
}

func TestClassifiedEventsCTE_PredicatePushdown(t *testing.T) {
	parts := strings.Split(ClassifiedEventsCTE, "UNION ALL")
	if len(parts) != 2 {
		t.Fatalf("expected ClassifiedEventsCTE to contain exactly 2 UNION ALL branches, got %d", len(parts))
	}
	branch1 := parts[0]

	requiredBranch1Predicates := []string{
		"CROSS JOIN LATERAL jsonb_array_elements(o.upstream_errors) AS ev",
		"AND ($4::BOOL = true OR COALESCE(o.status_code, 0) >= 400)",
		"WHEN (ev->>'account_id') ~ '^0*[0-9]{1,19}$' THEN",
		"WHEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::NUMERIC <= 9223372036854775807",
		"THEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::BIGINT",
		"ELSE NULL",
		") = ANY($1)",
	}
	for _, pred := range requiredBranch1Predicates {
		if !strings.Contains(branch1, pred) {
			t.Fatalf("Branch 1 of ClassifiedEventsCTE missing pushdown predicate:\nwant: %s\nin:\n%s", pred, branch1)
		}
	}

	// Consolidated error detail SQL must embed classifiedEventsCTE exactly once and produce all 5 JSONB aggregates.
	if count := strings.Count(accountDetailErrorsSQL, "WITH raw_events AS"); count != 1 {
		t.Fatalf("expected accountDetailErrorsSQL to contain classifiedEventsCTE once, got %d", count)
	}
	for _, tok := range []string{"summary_agg AS", "latest_err AS", "ts_agg AS", "breakdown_agg AS", "model_agg AS", "recent_agg AS", "summary_json", "ts_json", "breakdown_json", "model_json", "recent_json"} {
		if !strings.Contains(accountDetailErrorsSQL, tok) {
			t.Fatalf("accountDetailErrorsSQL missing required token %q", tok)
		}
	}

	// Consolidated usage detail SQL must materialize usage_logs once and produce all 3 JSONB aggregates.
	if count := strings.Count(accountDetailUsageSQL, "FROM usage_logs"); count != 1 {
		t.Fatalf("expected accountDetailUsageSQL to scan usage_logs once, got %d", count)
	}
	for _, tok := range []string{"WITH base_usage AS MATERIALIZED", "summary_agg AS", "ts_agg AS", "model_agg AS", "summary_json", "ts_json", "model_json"} {
		if !strings.Contains(accountDetailUsageSQL, tok) {
			t.Fatalf("accountDetailUsageSQL missing required token %q", tok)
		}
	}

	// Verify JSONB decoding parity including SanitizeAndTruncate(msg, 300) and RFC3339 formatting.
	longMsg := "  upstream\x00error\n" + strings.Repeat("x", 350)
	errBundle, err := decodeAccountDetailErrorsJSON(
		101,
		[]byte(`{"error_count":3,"recovered_failover_count":1,"client_visible_error_count":2,"error_429_count":2,"error_5xx_count":1,"last_error_at":"2026-12-29T01:02:03.456789Z","last_error_status":429,"last_error_type":"rate_limit_error","last_error_recovered":true,"last_error_summary":"rate limited"}`),
		[]byte(`[{"bucket_idx":11,"error_count":3,"recovered_failover_count":1,"exempt_error_count":0}]`),
		[]byte(`[{"category":"429","status_code":429,"error_type":"rate_limit_error","count":2,"recovered_count":1,"exempt":false,"exempt_reason":""}]`),
		[]byte(`[{"model":"claude-sonnet-4-5","error_count":3,"exempt_error_count":0}]`),
		[]byte(`[{"created_at":"2026-12-29T01:02:03.456789Z","request_id":"req-1","model":"claude-sonnet-4-5","status_code":429,"error_category":"429","error_type":"rate_limit_error","recovered_by_failover":true,"exempt":false,"exempt_reason":"","message":`+mustMarshalJSONString(t, longMsg)+`}]`),
	)
	if err != nil {
		t.Fatalf("decodeAccountDetailErrorsJSON failed: %v", err)
	}
	if errBundle.Summary.AccountID != 101 || errBundle.Summary.ErrorCount != 3 || errBundle.Summary.LastErrorAt == nil {
		t.Fatalf("unexpected decoded error summary: %+v", errBundle.Summary)
	}
	if len(errBundle.Recent) != 1 {
		t.Fatalf("expected 1 recent error, got %d", len(errBundle.Recent))
	}
	if errBundle.Recent[0].OccurredAt != "2026-12-29T01:02:03Z" {
		t.Fatalf("expected RFC3339 UTC OccurredAt, got %q", errBundle.Recent[0].OccurredAt)
	}
	wantSanitized := SanitizeAndTruncate(longMsg, 300)
	if errBundle.Recent[0].Message != wantSanitized {
		t.Fatalf("recent error message not sanitized identically: got %q want %q", errBundle.Recent[0].Message, wantSanitized)
	}

	usageBundle, err := decodeAccountDetailUsageJSON(
		101,
		[]byte(`{"success_count":20,"ttft_sample_count":20,"ttft_avg_ms":600,"ttft_p50_ms":550,"ttft_p95_ms":1200,"output_tokens":5000,"input_tokens":10000,"cache_read_tokens":75000,"cache_creation_tokens":15000,"cache_eligible_requests":18,"cache_eligible_input_tokens":90000,"cache_hit_requests":15}`),
		[]byte(`[{"bucket_idx":2,"success_count":10,"ttft_avg_ms":500,"ttft_p50_ms":480,"ttft_p95_ms":900}]`),
		[]byte(`[{"model":"claude-sonnet-4-5","success_count":20,"ttft_sample_count":20,"ttft_p50_ms":550,"ttft_p95_ms":1200}]`),
	)
	if err != nil {
		t.Fatalf("decodeAccountDetailUsageJSON failed: %v", err)
	}
	if usageBundle.Summary.AccountID != 101 || usageBundle.Summary.SuccessCount != 20 || usageBundle.Summary.TTFTP95Ms == nil || *usageBundle.Summary.TTFTP95Ms != 1200 {
		t.Fatalf("unexpected decoded usage summary: %+v", usageBundle.Summary)
	}
	if len(usageBundle.Timeseries) != 1 || usageBundle.Timeseries[0].BucketIndex != 2 {
		t.Fatalf("unexpected decoded usage timeseries: %+v", usageBundle.Timeseries)
	}
	if len(usageBundle.Models) != 1 || usageBundle.Models[0].Model != "claude-sonnet-4-5" {
		t.Fatalf("unexpected decoded usage models: %+v", usageBundle.Models)
	}
}

func mustMarshalJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type consolidatedMockRepo struct {
	mockRepo
	mu             sync.Mutex
	totalCalls     int
	legacyCalls    int
	seenPGClass    map[string]PGClass
	usageBundle    *AccountDetailUsageBundle
	errorsBundle   *AccountDetailErrorsBundle
}

func (c *consolidatedMockRepo) recordCall(name string, ctx context.Context, legacy bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.totalCalls++
	if legacy {
		c.legacyCalls++
	}
	if c.seenPGClass == nil {
		c.seenPGClass = make(map[string]PGClass)
	}
	c.seenPGClass[name] = PGClassFromContext(ctx)
}

func (c *consolidatedMockRepo) IsOpsMonitoringEnabled(ctx context.Context) (bool, error) {
	c.recordCall("IsOpsMonitoringEnabled", ctx, false)
	return c.mockRepo.IsOpsMonitoringEnabled(ctx)
}

func (c *consolidatedMockRepo) QueryAccountsRuntime(ctx context.Context, ids []int64) (map[int64]AccountRuntimeRow, error) {
	c.recordCall("QueryAccountsRuntime", ctx, false)
	return c.mockRepo.QueryAccountsRuntime(ctx, ids)
}

func (c *consolidatedMockRepo) QueryAccountDetailUsage(ctx context.Context, _ int64, _, _ time.Time, _ int64) (*AccountDetailUsageBundle, error) {
	c.recordCall("QueryAccountDetailUsage", ctx, false)
	return c.usageBundle, nil
}

func (c *consolidatedMockRepo) QueryAccountDetailErrors(ctx context.Context, _ int64, _, _ time.Time, _ int64, _ bool, _ int) (*AccountDetailErrorsBundle, error) {
	c.recordCall("QueryAccountDetailErrors", ctx, false)
	c.recordExemptCtx("QueryAccountDetailErrors", ctx)
	return c.errorsBundle, nil
}

func (c *consolidatedMockRepo) QueryUsageBatch(ctx context.Context, ids []int64, s, e time.Time) (map[int64]UsageAggRow, error) {
	c.recordCall("QueryUsageBatch", ctx, true)
	return c.mockRepo.QueryUsageBatch(ctx, ids, s, e)
}

func (c *consolidatedMockRepo) QueryErrorsBatch(ctx context.Context, ids []int64, s, e time.Time, inc bool) (map[int64]ErrorAggRow, error) {
	c.recordCall("QueryErrorsBatch", ctx, true)
	return c.mockRepo.QueryErrorsBatch(ctx, ids, s, e, inc)
}

func (c *consolidatedMockRepo) QueryTimeseriesUsage(ctx context.Context, id int64, s, e time.Time, b int64) ([]TimeseriesUsageBucket, error) {
	c.recordCall("QueryTimeseriesUsage", ctx, true)
	return c.mockRepo.QueryTimeseriesUsage(ctx, id, s, e, b)
}

func (c *consolidatedMockRepo) QueryTimeseriesErrors(ctx context.Context, id int64, s, e time.Time, b int64, inc bool) ([]TimeseriesErrorBucket, error) {
	c.recordCall("QueryTimeseriesErrors", ctx, true)
	return c.mockRepo.QueryTimeseriesErrors(ctx, id, s, e, b, inc)
}

func (c *consolidatedMockRepo) QueryErrorBreakdown(ctx context.Context, id int64, s, e time.Time, inc bool) ([]ErrorBreakdownItem, error) {
	c.recordCall("QueryErrorBreakdown", ctx, true)
	return c.mockRepo.QueryErrorBreakdown(ctx, id, s, e, inc)
}

func (c *consolidatedMockRepo) QueryModelUsage(ctx context.Context, id int64, s, e time.Time) ([]ModelUsageRow, error) {
	c.recordCall("QueryModelUsage", ctx, true)
	return c.mockRepo.QueryModelUsage(ctx, id, s, e)
}

func (c *consolidatedMockRepo) QueryModelErrors(ctx context.Context, id int64, s, e time.Time, inc bool) ([]ModelErrorRow, error) {
	c.recordCall("QueryModelErrors", ctx, true)
	return c.mockRepo.QueryModelErrors(ctx, id, s, e, inc)
}

func (c *consolidatedMockRepo) QueryRecentErrors(ctx context.Context, id int64, s, e time.Time, inc bool, lim int) ([]RecentErrorItem, error) {
	c.recordCall("QueryRecentErrors", ctx, true)
	return c.mockRepo.QueryRecentErrors(ctx, id, s, e, inc, lim)
}

type classCheckingScoreEnricher struct {
	mu           sync.Mutex
	called       bool
	seenClass    PGClass
	callsBefore  int
	repoToCheck  *consolidatedMockRepo
}

func (e *classCheckingScoreEnricher) EnrichBatch(
	ctx context.Context,
	metrics map[string]AccountQualityMetric,
	_ map[int64]AccountRuntimeRow,
	_ time.Time,
) map[string]AccountQualityMetric {
	e.mu.Lock()
	e.called = true
	e.seenClass = PGClassFromContext(ctx)
	e.repoToCheck.mu.Lock()
	e.callsBefore = e.repoToCheck.totalCalls
	e.repoToCheck.mu.Unlock()
	e.mu.Unlock()
	return metrics
}

func TestGetAccountDetail_ConsolidatedSingleScan(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "aq-consolidated.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	lastErrAt := now.Add(-90 * time.Second)

	accounts := map[int64]AccountRuntimeRow{
		101: {ID: 101, Name: "acc-consolidated", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 10, Schedulable: true},
	}
	usageRow := UsageAggRow{
		AccountID:                101,
		SuccessCount:             40,
		TTFTSampleCount:          40,
		TTFTAvgMs:                intPtr(500),
		TTFTP50Ms:                intPtr(450),
		TTFTP95Ms:                intPtr(950),
		InputTokens:              10000,
		CacheReadTokens:          75000,
		CacheCreationTokens:      15000,
		CacheEligibleRequests:    32,
		CacheEligibleInputTokens: 90000,
		CacheHitRequests:         30,
	}
	errRow := ErrorAggRow{
		AccountID:               101,
		ErrorCount:              2,
		RecoveredFailoverCount:  1,
		ClientVisibleErrorCount: 1,
		Error429Count:           2,
		LastErrorAt:             &lastErrAt,
		LastErrorStatus:         intPtr(429),
		LastErrorType:           "rate_limit_error",
		LastErrorRecovered:      true,
		LastErrorSummary:        "rate limited",
	}
	tsUsage := []TimeseriesUsageBucket{
		{BucketIndex: 3, SuccessCount: 20, TTFTAvgMs: intPtr(480), TTFTP50Ms: intPtr(450), TTFTP95Ms: intPtr(900)},
		{BucketIndex: 11, SuccessCount: 20, TTFTAvgMs: intPtr(520), TTFTP50Ms: intPtr(460), TTFTP95Ms: intPtr(950)},
	}
	tsErrors := []TimeseriesErrorBucket{
		{BucketIndex: 11, ErrorCount: 2, RecoveredFailoverCount: 1},
	}
	breakdown := []ErrorBreakdownItem{
		{Category: Category429, StatusCode: 429, ErrorType: "rate_limit_error", Count: 2, RecoveredCount: 1},
	}
	modelUsage := []ModelUsageRow{
		{Model: "claude-sonnet-4-5", SuccessCount: 40, TTFTSampleCount: 40, TTFTP50Ms: intPtr(450), TTFTP95Ms: intPtr(950)},
	}
	modelErrors := []ModelErrorRow{
		{Model: "claude-sonnet-4-5", ErrorCount: 1},
		{Model: "claude-opus-4-5", ErrorCount: 1},
	}
	recent := []RecentErrorItem{
		{OccurredAt: lastErrAt.Format(time.RFC3339), RequestID: "req-1", Model: "claude-sonnet-4-5", StatusCode: 429, ErrorCategory: Category429, ErrorType: "rate_limit_error", RecoveredByFailover: true, Message: "rate limited"},
	}

	// 1. Legacy 10-query path baseline
	legacyRepo := &mockRepo{
		opsEnabled:     true,
		accounts:       accounts,
		usage:          map[int64]UsageAggRow{101: usageRow},
		errors:         map[int64]ErrorAggRow{101: errRow},
		tsUsage:        tsUsage,
		tsErrors:       tsErrors,
		errorBreakdown: breakdown,
		modelUsage:     modelUsage,
		modelErrors:    modelErrors,
		recentErrors:   recent,
	}
	legacySvc := NewService(legacyRepo, store)
	legacySvc.nowFunc = func() time.Time { return now }
	legacyResp, err := legacySvc.GetAccountDetail(context.Background(), 101, "1h", nil)
	if err != nil {
		t.Fatalf("legacy GetAccountDetail failed: %v", err)
	}

	// 2. Consolidated 4-query path
	cRepo := &consolidatedMockRepo{
		mockRepo: mockRepo{
			opsEnabled: true,
			accounts:   accounts,
		},
		usageBundle: &AccountDetailUsageBundle{
			Summary:    usageRow,
			Timeseries: tsUsage,
			Models:     modelUsage,
		},
		errorsBundle: &AccountDetailErrorsBundle{
			Summary:    errRow,
			Timeseries: tsErrors,
			Breakdown:  breakdown,
			Models:     modelErrors,
			Recent:     recent,
		},
	}
	cSvc := NewService(cRepo, store)
	cSvc.nowFunc = func() time.Time { return now }
	enricher := &classCheckingScoreEnricher{repoToCheck: cRepo}
	cSvc.SetScoreEnricher(enricher)

	consResp, err := cSvc.GetAccountDetail(context.Background(), 101, "1h", nil)
	if err != nil {
		t.Fatalf("consolidated GetAccountDetail failed: %v", err)
	}

	// Verify exactly 4 queries ran and 0 legacy fallback queries ran.
	cRepo.mu.Lock()
	totalCalls := cRepo.totalCalls
	legacyCalls := cRepo.legacyCalls
	seenClasses := make(map[string]PGClass, len(cRepo.seenPGClass))
	for k, v := range cRepo.seenPGClass {
		seenClasses[k] = v
	}
	cRepo.mu.Unlock()

	if totalCalls != 4 {
		t.Fatalf("expected exactly 4 consolidated queries, got %d", totalCalls)
	}
	if legacyCalls != 0 {
		t.Fatalf("expected 0 legacy fallback queries, got %d", legacyCalls)
	}
	for _, fn := range []string{"IsOpsMonitoringEnabled", "QueryAccountsRuntime", "QueryAccountDetailUsage", "QueryAccountDetailErrors"} {
		if got, ok := seenClasses[fn]; !ok || got != PGClassOLAP {
			t.Fatalf("expected %s to run with PGClassOLAP, got ok=%v class=%v", fn, ok, got)
		}
	}
	if got, ok := cRepo.seenExemptCtx["QueryAccountDetailErrors"]; !ok || !got {
		t.Fatalf("expected QueryAccountDetailErrors to receive exemptNonUpstream ctx=true, got ok=%v val=%v", ok, got)
	}

	// Verify enricher ran AFTER all 4 queries finished, using non-OLAP RealTime ctx.
	enricher.mu.Lock()
	if !enricher.called {
		t.Fatal("expected ScoreEnricher.EnrichBatch to be invoked")
	}
	if enricher.seenClass != PGClassRealTime {
		t.Fatalf("expected EnrichBatch to receive PGClassRealTime (non-OLAP ctx), got %v", enricher.seenClass)
	}
	if enricher.callsBefore != 4 {
		t.Fatalf("expected EnrichBatch to run AFTER all 4 OLAP queries completed, saw %d calls", enricher.callsBefore)
	}
	enricher.mu.Unlock()

	// Verify byte-for-byte JSON parity with legacy 10-query output.
	legacyJSON, err := json.Marshal(legacyResp)
	if err != nil {
		t.Fatal(err)
	}
	consJSON, err := json.Marshal(consResp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(legacyJSON, consJSON) {
		t.Fatalf("consolidated AccountDetailResponse diverged from legacy path:\nlegacy: %s\ncons:   %s", legacyJSON, consJSON)
	}
}

func TestClassifiedEventsCTE_OverflowSafeJSONBCasts(t *testing.T) {
	// Must have ZERO bare ^[0-9]+$ patterns anywhere in ClassifiedEventsCTE (prevents SQLSTATE 22003 overflow).
	bareDigitsRe := regexp.MustCompile(`\^\[0-9\]\+\$`)
	if bareDigitsRe.MatchString(ClassifiedEventsCTE) {
		t.Fatalf("ClassifiedEventsCTE must NOT contain bare ^[0-9]+$ regex before ::BIGINT/::INT casts")
	}
	bareBeforeCastRe := regexp.MustCompile(`(?is)\^\[0-9\]\+\$.{0,120}::(BIGINT|INT)\b`)
	if bareBeforeCastRe.MatchString(ClassifiedEventsCTE) {
		t.Fatalf("ClassifiedEventsCTE contains unsafe bare ^[0-9]+$ cast to ::BIGINT/::INT")
	}

	requiredTokens := []string{
		"WHEN (ev->>'account_id') ~ '^0*[0-9]{1,19}$' THEN",
		"WHEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::NUMERIC <= 9223372036854775807",
		"THEN COALESCE(NULLIF(ltrim(ev->>'account_id', '0'), ''), '0')::BIGINT",
		"WHEN (ev->>'upstream_status_code') ~ '^0*[0-9]{1,4}$'",
		"THEN COALESCE(NULLIF(ltrim(ev->>'upstream_status_code', '0'), ''), '0')::INT",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(ClassifiedEventsCTE, tok) {
			t.Fatalf("ClassifiedEventsCTE missing overflow-safe cast token %q", tok)
		}
	}

	// Ensure WHERE pushdown uses ELSE NULL (never ELSE 0) so invalid/overflow IDs never match = ANY($1).
	parts := strings.Split(ClassifiedEventsCTE, "UNION ALL")
	if len(parts) != 2 {
		t.Fatalf("expected 2 UNION ALL branches in ClassifiedEventsCTE, got %d", len(parts))
	}
	whereIdx := strings.Index(parts[0], "WHERE o.created_at")
	if whereIdx < 0 {
		t.Fatalf("missing WHERE clause in Branch 1 of ClassifiedEventsCTE")
	}
	branch1Where := parts[0][whereIdx:]
	if strings.Contains(branch1Where, "ELSE 0") {
		t.Fatalf("Branch 1 WHERE pushdown must use ELSE NULL, not ELSE 0:\n%s", branch1Where)
	}
	if strings.Count(branch1Where, "ELSE NULL") != 2 {
		t.Fatalf("Branch 1 WHERE pushdown nested CASE must have 2 ELSE NULL branches, got %d:\n%s",
			strings.Count(branch1Where, "ELSE NULL"), branch1Where)
	}
}

func TestR10RejectScoringNullCaseInsensitive(t *testing.T) {
	store, err := NewConfigStore(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	before := store.Get().ConfigVersion
	h := NewHandler(NewService(&mockRepo{}, store), nil)
	for _, key := range []string{"Scoring", "SCORING", "sCoRiNg", "scoring"} {
		w := httptest.NewRecorder()
		h.handlePutConfig(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"`+key+`":null}`)))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "INVALID_JSON") || store.Get().ConfigVersion != before {
			t.Fatal(key, w.Code, w.Body.String())
		}
	}
}
