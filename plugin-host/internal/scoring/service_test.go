package scoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

type mockFeatureRepo struct {
	mu               sync.Mutex
	opsEnabled       bool
	accounts         []telemetry.AccountRuntimeRow
	accountsErr      error
	usageMulti       map[int64]MultiWindowUsageRow
	errorsMulti      map[int64]MultiWindowErrorRow
	schedTests       map[int64]ScheduledTestAggRow
	hourlyUsage      map[int64][]HourlyUsageRow
	hourlyErrors     map[int64][]HourlyErrorRow
	activeQueryCalls int
	opsCalls         int
	hourlyCalls      int
	lastExemptMulti  *bool
	lastExemptHourly *bool
	hourlyDelay      time.Duration
}

func (m *mockFeatureRepo) Ping(context.Context) error { return nil }
func (m *mockFeatureRepo) IsOpsMonitoringEnabled(context.Context) (bool, error) {
	m.mu.Lock()
	m.opsCalls++
	enabled := m.opsEnabled
	m.mu.Unlock()
	return enabled, nil
}
func (m *mockFeatureRepo) QueryAccountsRuntime(_ context.Context, ids []int64) (map[int64]telemetry.AccountRuntimeRow, error) {
	out := make(map[int64]telemetry.AccountRuntimeRow)
	want := make(map[int64]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	for _, a := range m.accounts {
		if want[a.ID] {
			out[a.ID] = a
		}
	}
	return out, nil
}
func (m *mockFeatureRepo) QueryUsageBatch(context.Context, []int64, time.Time, time.Time) (map[int64]telemetry.UsageAggRow, error) {
	return map[int64]telemetry.UsageAggRow{}, nil
}
func (m *mockFeatureRepo) QueryErrorsBatch(context.Context, []int64, time.Time, time.Time, bool) (map[int64]telemetry.ErrorAggRow, error) {
	return map[int64]telemetry.ErrorAggRow{}, nil
}
func (m *mockFeatureRepo) QueryTimeseriesUsage(context.Context, int64, time.Time, time.Time, int64) ([]telemetry.TimeseriesUsageBucket, error) {
	return nil, nil
}
func (m *mockFeatureRepo) QueryTimeseriesErrors(context.Context, int64, time.Time, time.Time, int64, bool) ([]telemetry.TimeseriesErrorBucket, error) {
	return nil, nil
}
func (m *mockFeatureRepo) QueryErrorBreakdown(context.Context, int64, time.Time, time.Time, bool) ([]telemetry.ErrorBreakdownItem, error) {
	return nil, nil
}
func (m *mockFeatureRepo) QueryModelUsage(context.Context, int64, time.Time, time.Time) ([]telemetry.ModelUsageRow, error) {
	return nil, nil
}
func (m *mockFeatureRepo) QueryModelErrors(context.Context, int64, time.Time, time.Time, bool) ([]telemetry.ModelErrorRow, error) {
	return nil, nil
}
func (m *mockFeatureRepo) QueryRecentErrors(context.Context, int64, time.Time, time.Time, bool, int) ([]telemetry.RecentErrorItem, error) {
	return nil, nil
}
func (m *mockFeatureRepo) QueryAllActiveAccounts(context.Context) ([]telemetry.AccountRuntimeRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeQueryCalls++
	if m.accountsErr != nil {
		return nil, m.accountsErr
	}
	return append([]telemetry.AccountRuntimeRow(nil), m.accounts...), nil
}
func (m *mockFeatureRepo) QueryScheduledTestLatencyBatch(context.Context, []int64, time.Time, time.Time, time.Time) (map[int64]ScheduledTestAggRow, error) {
	if m.schedTests == nil {
		return map[int64]ScheduledTestAggRow{}, nil
	}
	return m.schedTests, nil
}
func (m *mockFeatureRepo) QueryUsageMultiWindowBatch(context.Context, []int64, time.Time, time.Time, time.Time, time.Time, int) (map[int64]MultiWindowUsageRow, error) {
	if m.usageMulti == nil {
		return map[int64]MultiWindowUsageRow{}, nil
	}
	return m.usageMulti, nil
}
func (m *mockFeatureRepo) QueryErrorsMultiWindowBatch(_ context.Context, _ []int64, _, _, _, _ time.Time, _, exemptNonUpstream bool) (map[int64]MultiWindowErrorRow, error) {
	m.mu.Lock()
	v := exemptNonUpstream
	m.lastExemptMulti = &v
	res := m.errorsMulti
	m.mu.Unlock()
	if res == nil {
		return map[int64]MultiWindowErrorRow{}, nil
	}
	return res, nil
}
func (m *mockFeatureRepo) QueryHourlyUsageBatch(context.Context, []int64, time.Time, time.Time) (map[int64][]HourlyUsageRow, error) {
	m.mu.Lock()
	m.hourlyCalls++
	delay := m.hourlyDelay
	res := m.hourlyUsage
	m.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if res == nil {
		return map[int64][]HourlyUsageRow{}, nil
	}
	return res, nil
}
func (m *mockFeatureRepo) QueryHourlyErrorsBatch(_ context.Context, _ []int64, _, _ time.Time, _, exemptNonUpstream bool) (map[int64][]HourlyErrorRow, error) {
	m.mu.Lock()
	v := exemptNonUpstream
	m.lastExemptHourly = &v
	res := m.hourlyErrors
	m.mu.Unlock()
	if res == nil {
		return map[int64][]HourlyErrorRow{}, nil
	}
	return res, nil
}

type mockSyncClient struct {
	hasDefaultKey bool
	lastDryRun    bool
	lastAuth      ForwardedAuth
	lastPlans     []PriorityChangePlan
	execErr       error
	calls         int
}

func (c *mockSyncClient) HasDefaultAPIKey() bool { return c.hasDefaultKey }

func (c *mockSyncClient) ExecutePriorityPlan(
	_ context.Context,
	plan []PriorityChangePlan,
	auth ForwardedAuth,
	dryRun bool,
) ([]PriorityApplyChange, error) {
	c.calls++
	c.lastDryRun = dryRun
	c.lastAuth = auth
	c.lastPlans = append([]PriorityChangePlan(nil), plan...)
	if c.execErr != nil {
		return nil, c.execErr
	}
	out := make([]PriorityApplyChange, 0, len(plan))
	for _, p := range plan {
		ch := PriorityApplyChange{
			AccountID:     p.AccountID,
			AccountName:   p.AccountName,
			OldPriority:   p.OldPriority,
			NewPriority:   p.NewPriority,
			PriorityDelta: p.PriorityDelta,
			DynamicScore:  p.DynamicScore,
		}
		switch {
		case p.SkipReason != "":
			ch.Status = "skipped"
			ch.Reason = p.SkipReason
		case dryRun:
			ch.Status = "dry_run"
			ch.Reason = p.Action
		default:
			ch.Status = "applied"
			ch.Reason = p.Action
			ch.HTTPStatus = 200
		}
		out = append(out, ch)
	}
	return out, nil
}

func newTestServiceHarness(t *testing.T) (*Service, *mockFeatureRepo, *mockSyncClient, *Store, *telemetry.ConfigStore) {
	t.Helper()
	tmp := t.TempDir()
	store, err := NewStore(tmp)
	if err != nil {
		t.Fatal(err)
	}
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmp, "configs", "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	p50 := 520
	p95 := 1100
	lat := int64(650)
	now := time.Date(2026, 11, 24, 18, 30, 0, 0, time.UTC)
	testedAt := now.Add(-10 * time.Minute)

	repo := &mockFeatureRepo{
		opsEnabled: true,
		accounts: []telemetry.AccountRuntimeRow{
			{ID: 101, Name: "claude-01", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 50, Schedulable: true},
			{ID: 102, Name: "openai-02", Platform: "openai", Type: "oauth", Status: "active", Priority: 20, Schedulable: true},
			{ID: 103, Name: "disabled-03", Platform: "anthropic", Type: "api_key", Status: "disabled", Priority: 60, Schedulable: false},
		},
		usageMulti: map[int64]MultiWindowUsageRow{
			101: {
				AccountID: 101,
				Short:     WindowUsageStats{SuccessCount: 30, TTFTSampleCount: 30, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Medium:    WindowUsageStats{SuccessCount: 120, TTFTSampleCount: 120, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Long:      WindowUsageStats{SuccessCount: 500, TTFTSampleCount: 500, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			},
			102: {
				AccountID: 102,
				Short:     WindowUsageStats{SuccessCount: 5, TTFTSampleCount: 5, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Medium:    WindowUsageStats{SuccessCount: 20, TTFTSampleCount: 20, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
				Long:      WindowUsageStats{SuccessCount: 80, TTFTSampleCount: 80, TTFTP50Ms: &p50, TTFTP95Ms: &p95},
			},
		},
		errorsMulti: map[int64]MultiWindowErrorRow{
			102: {
				AccountID: 102,
				Short:     WindowErrorStats{ErrorCount: 10, ClientVisibleErrorCount: 10, Error5xxCount: 10},
				Medium:    WindowErrorStats{ErrorCount: 25, ClientVisibleErrorCount: 25, Error5xxCount: 25},
				Long:      WindowErrorStats{ErrorCount: 40, ClientVisibleErrorCount: 40, Error5xxCount: 40},
			},
		},
		schedTests: map[int64]ScheduledTestAggRow{
			101: {
				AccountID:          101,
				PlanCount:          1,
				HasEnabledPlan:     true,
				LatestLatencyMs:    &lat,
				LatestStatus:       "success",
				LatestCreatedAt:    &testedAt,
				WindowTotalCount:   10,
				WindowSuccessCount: 10,
				AvgLatencyMs:       &lat,
				P50LatencyMs:       &lat,
				P95LatencyMs:       &lat,
			},
		},
	}
	syncClient := &mockSyncClient{}
	svc := NewService(repo, store, cfgStore, syncClient, nil)
	svc.nowFunc = func() time.Time { return now }
	return svc, repo, syncClient, store, cfgStore
}

func TestService_GetOverview_CacheAndFiltering(t *testing.T) {
	svc, repo, _, _, _ := newTestServiceHarness(t)

	resp1, err := svc.GetOverview(context.Background(), OverviewFilter{})
	if err != nil {
		t.Fatalf("GetOverview failed: %v", err)
	}
	// Disabled account excluded by default
	if len(resp1.Accounts) != 2 {
		t.Fatalf("expected 2 active accounts, got %d", len(resp1.Accounts))
	}
	if resp1.Summary.TotalAccounts != 2 {
		t.Fatalf("expected summary total_accounts=2, got %d", resp1.Summary.TotalAccounts)
	}
	if len(resp1.CurvePreview) == 0 {
		t.Fatal("expected non-empty curve_preview")
	}

	// Second call with platform filter should reuse cache (no second DB query)
	resp2, err := svc.GetOverview(context.Background(), OverviewFilter{Platform: "anthropic", IncludeDisabled: true})
	if err != nil {
		t.Fatalf("GetOverview filtered failed: %v", err)
	}
	if repo.activeQueryCalls != 1 {
		t.Fatalf("expected 1 DB query due to 10s overview cache, got %d", repo.activeQueryCalls)
	}
	if len(resp2.Accounts) != 2 { // claude-01 + disabled-03
		t.Fatalf("expected 2 anthropic accounts with include_disabled=true, got %d", len(resp2.Accounts))
	}

	// Refresh=true forces re-query
	if _, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true}); err != nil {
		t.Fatalf("GetOverview refresh failed: %v", err)
	}
	if repo.activeQueryCalls != 2 {
		t.Fatalf("expected 2 DB queries after refresh=true, got %d", repo.activeQueryCalls)
	}
}

func TestService_EnrichBatch_FailOpenAndScoringToggle(t *testing.T) {
	svc, repo, _, _, cfgStore := newTestServiceHarness(t)
	now := svc.nowFunc()
	base := map[string]telemetry.AccountQualityMetric{
		"101": {AccountID: 101, HealthGrade: telemetry.GradeHealthy},
	}

	// 1. Enabled -> enriches metric
	enriched := svc.EnrichBatch(context.Background(), base, nil, now)
	m101 := enriched["101"]
	if m101.DynamicScore == nil || m101.ProjectedPriority == nil || m101.CurrentPriority == nil || m101.ScoreBreakdown == nil {
		t.Fatalf("expected enriched scoring fields, got %+v", m101)
	}

	// 2. DB error -> fail-open returns original metrics untouched
	svc.InvalidateCache()
	repo.accountsErr = errors.New("db timeout")
	fallback := svc.EnrichBatch(context.Background(), base, nil, now)
	if fallback["101"].DynamicScore != nil {
		t.Fatalf("expected fail-open untouched metrics on DB error, got %+v", fallback["101"])
	}
	repo.accountsErr = nil

	// 3. Scoring disabled -> returns original metrics untouched without DB hit
	callsBefore := repo.activeQueryCalls
	cfg := cfgStore.Get()
	cfg.Scoring.Enabled = false
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}
	disabledRes := svc.EnrichBatch(context.Background(), base, nil, now)
	if disabledRes["101"].DynamicScore != nil {
		t.Fatalf("expected untouched metrics when scoring disabled, got %+v", disabledRes["101"])
	}
	if repo.activeQueryCalls != callsBefore {
		t.Fatalf("expected zero DB calls when scoring disabled")
	}
}

func TestService_PreviewCurve_ReadOnlyAndValidation(t *testing.T) {
	svc, _, _, store, _ := newTestServiceHarness(t)

	// Invalid curve -> ErrInvalidArgument
	badCurve := telemetry.DefaultScoringConfig().Curve
	badCurve.PriorityMin = 90
	badCurve.PriorityMax = 10
	if _, err := svc.PreviewCurve(context.Background(), CurvePreviewRequest{Curve: badCurve}); !errors.Is(err, telemetry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad curve, got %v", err)
	}

	// Invalid step -> ErrInvalidArgument
	goodCurve := telemetry.DefaultScoringConfig().Curve
	if _, err := svc.PreviewCurve(context.Background(), CurvePreviewRequest{Curve: goodCurve, Step: 20}); !errors.Is(err, telemetry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad step, got %v", err)
	}

	// Valid preview does NOT create state.json
	res, err := svc.PreviewCurve(context.Background(), CurvePreviewRequest{Curve: goodCurve, Step: 5})
	if err != nil {
		t.Fatalf("PreviewCurve failed: %v", err)
	}
	if len(res.CurvePoints) == 0 {
		t.Fatal("expected curve points")
	}
	if _, err := os.Stat(store.StatePath()); !os.IsNotExist(err) {
		t.Fatalf("PreviewCurve must be strictly read-only and must not mutate state.json")
	}
}

func TestService_ApplyScheduling_DryRunDefaultPinnedAndLiveApply(t *testing.T) {
	svc, _, syncClient, store, cfgStore := newTestServiceHarness(t)

	// Pin account 101 so it is always skipped
	cfg := cfgStore.Get()
	cfg.Scoring.Scheduling.PinnedAccountIDs = []int64{101}
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}

	// 1. Omitted dry_run defaults to true
	rec, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{}, ForwardedAuth{AuthType: "bearer", BearerToken: "tok"}, "manual")
	if err != nil {
		t.Fatalf("dry-run ApplyScheduling failed: %v", err)
	}
	if !rec.DryRun || !syncClient.lastDryRun {
		t.Fatalf("expected dry_run=true by default")
	}
	foundPinned := false
	for _, ch := range rec.Changes {
		if ch.AccountID == 101 && ch.Status == "skipped" && ch.Reason == "pinned" {
			foundPinned = true
		}
	}
	if !foundPinned {
		t.Fatalf("expected pinned account 101 to be skipped with reason=pinned, got %+v", rec.Changes)
	}

	// 2. Live apply without credentials -> ErrAdminCredentialRequired
	live := false
	if _, err := svc.ApplyScheduling(context.Background(), PriorityApplyRequest{DryRun: &live}, ForwardedAuth{AuthType: "ctl_token"}, "manual"); !errors.Is(err, ErrAdminCredentialRequired) {
		t.Fatalf("expected ErrAdminCredentialRequired, got %v", err)
	}

	// 3. Live apply with Bearer auth updates state, writes audit, and triggers priority-applied hook
	hookCalled := false
	svc.SetOnPriorityApplied(func() { hookCalled = true })
	rec2, err := svc.ApplyScheduling(
		context.Background(),
		PriorityApplyRequest{DryRun: &live, ForceIgnoreCooldown: true, Reason: "test live apply"},
		ForwardedAuth{AuthType: "bearer", BearerToken: "admin-jwt"},
		"manual",
	)
	if err != nil {
		t.Fatalf("live ApplyScheduling failed: %v", err)
	}
	if rec2.DryRun {
		t.Fatal("expected dry_run=false")
	}
	if rec2.Summary.Applied > 0 && !hookCalled {
		t.Fatal("expected onPriorityApplied callback to fire when accounts were applied")
	}
	audits, err := store.ListAudit(10)
	if err != nil || len(audits) < 2 {
		t.Fatalf("expected >= 2 audit records persisted, got %d err=%v", len(audits), err)
	}
}

func TestService_DailyReport_ValidationCachingAndLatencySamples(t *testing.T) {
	svc, repo, _, _, _ := newTestServiceHarness(t)

	// Invalid date / TZ / far future rejected
	if _, err := svc.GetDailyReport(context.Background(), "2026-99-99", "Asia/Shanghai", false); !errors.Is(err, telemetry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad date, got %v", err)
	}
	if _, err := svc.GetDailyReport(context.Background(), "2026-11-24", "Mars/Olympus", false); !errors.Is(err, telemetry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad tz, got %v", err)
	}
	if _, err := svc.GetDailyReport(context.Background(), "2026-12-10", "Asia/Shanghai", false); !errors.Is(err, telemetry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for future date, got %v", err)
	}

	// First call computes & persists
	rep1, err := svc.GetDailyReport(context.Background(), "2026-11-24", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("GetDailyReport failed: %v", err)
	}
	if rep1.CacheHit {
		t.Fatal("first daily report must not be cache hit")
	}

	// Second call hits local snapshot cache
	rep2, err := svc.GetDailyReport(context.Background(), "2026-11-24", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("GetDailyReport cached failed: %v", err)
	}
	if !rep2.CacheHit {
		t.Fatal("expected cache hit on second daily call within TTL")
	}
	if repo.hourlyCalls != 1 {
		t.Fatalf("expected 1 hourly DB scan due to snapshot cache, got %d", repo.hourlyCalls)
	}

	dates, err := svc.ListDailyDates()
	if err != nil || len(dates) != 1 || dates[0].Date != "2026-11-24" {
		t.Fatalf("unexpected ListDailyDates result: %+v err=%v", dates, err)
	}

	// Manual latency sample ingest + retrieval
	accepted, err := svc.AddLatencySamples([]ManualLatencySample{
		{AccountID: 101, LatencyMs: 420, Status: "success", Model: "claude-sonnet-4-5"},
	})
	if err != nil || accepted != 1 {
		t.Fatalf("AddLatencySamples failed: accepted=%d err=%v", accepted, err)
	}
	summary, err := svc.GetLatencySamples(101)
	if err != nil || summary.TotalSamples != 1 {
		t.Fatalf("GetLatencySamples failed: %+v err=%v", summary, err)
	}

	// AutoApplyReady dual-gate check & PurgeAll
	if svc.AutoApplyReady() {
		t.Fatal("expected AutoApplyReady=false in default dry_run mode")
	}
	if err := svc.PurgeAll(); err != nil {
		t.Fatalf("PurgeAll failed: %v", err)
	}
	datesAfter, _ := svc.ListDailyDates()
	if len(datesAfter) != 0 {
		t.Fatalf("expected empty daily dates after PurgeAll, got %d", len(datesAfter))
	}
}

func TestService_ProfileHashChange_ResetsEMAPreservesCooldownAndAvoidsFalseBypass(t *testing.T) {
	svc, repo, _, store, cfgStore := newTestServiceHarness(t)
	now := svc.nowFunc()

	// Account 101 currently at priority 15 with a slow 9000ms probe (so under latency_only its score drops ~45 pts vs old EMA=95).
	repo.accounts[0].Priority = 15
	slowLat := int64(9000)
	testedAt := now.Add(-5 * time.Minute)
	repo.schedTests[101] = ScheduledTestAggRow{
		AccountID:          101,
		PlanCount:          1,
		HasEnabledPlan:     true,
		LatestLatencyMs:    &slowLat,
		LatestStatus:       "success",
		LatestCreatedAt:    &testedAt,
		WindowTotalCount:   5,
		WindowSuccessCount: 5,
		AvgLatencyMs:       &slowLat,
		P50LatencyMs:       &slowLat,
		P95LatencyMs:       &slowLat,
	}

	oldHash := cfgStore.Get().EffectiveScoring().ScoringProfileHash()
	recentChange := now.Add(-60 * time.Second) // inside 300s cooldown!
	prevEval := now.Add(-30 * time.Second)
	appliedP := 15
	if err := store.SaveState(ScoringStateFile{
		SchemaVersion:      1,
		UpdatedAt:          prevEval,
		ScoringProfileHash: oldHash,
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:             101,
				EMAScore:              95.0,
				HasEMA:                true,
				LastRawScore:          95.0,
				LastEvaluatedAt:       &prevEval,
				LastProjectedPriority: 15,
				LastAppliedPriority:   &appliedP,
				LastAppliedAt:         &recentChange,
				LastPriorityChangeAt:  &recentChange,
				LastHeadTierIndex:     0,
				LastSeenActiveAt:      &prevEval,
			},
		},
	}); err != nil {
		t.Fatalf("SaveState seed: %v", err)
	}

	// Switch realtime scoring profile to latency_only -> ScoringProfileHash changes!
	cfg := cfgStore.Get()
	cfg.Scoring.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	cfg.Scoring.Latency.AllowDurationFallback = telemetry.BoolPtr(false)
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("save latency_only config: %v", err)
	}
	newHash := cfgStore.Get().EffectiveScoring().ScoringProfileHash()
	if newHash == oldHash {
		t.Fatalf("expected ScoringProfileHash to change after switching dimensions, both %q", newHash)
	}

	resp, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview after profile switch failed: %v", err)
	}
	if resp.DimensionProfile != "latency_only" || resp.ScoringProfileHash != newHash {
		t.Fatalf("unexpected overview profile metadata: profile=%q hash=%q wantHash=%q",
			resp.DimensionProfile, resp.ScoringProfileHash, newHash)
	}

	var item101 *AccountScoringOverviewItem
	for i := range resp.Accounts {
		if resp.Accounts[i].AccountID == 101 {
			item101 = &resp.Accounts[i]
			break
		}
	}
	if item101 == nil {
		t.Fatal("account 101 missing from overview")
	}

	// EMA must have been reset cleanly (alpha=1.0 => EMAScore == RawScore).
	if item101.ScoreBreakdown.EMAAlphaUsed != 1.0 || item101.EMAScore != item101.RawScore {
		t.Fatalf("expected EMA reset on profile change (alpha=1.0, ema==raw), got alpha=%.4f ema=%.2f raw=%.2f",
			item101.ScoreBreakdown.EMAAlphaUsed, item101.EMAScore, item101.RawScore)
	}
	// MUST NOT falsely trigger emergency_score_drop_bypass; preserved LastPriorityChangeAt enforces cooldown!
	if item101.HysteresisStatus == HysteresisEmergencyBypass {
		t.Fatalf("profile change must NOT trigger false emergency_score_drop_bypass, got %+v", item101)
	}
	if item101.HysteresisStatus != HysteresisCooldown || item101.CooldownRemainingSec < 200 {
		t.Fatalf("expected preserved cooldown timestamp (status=cooldown, rem>=200s), got status=%q rem=%d",
			item101.HysteresisStatus, item101.CooldownRemainingSec)
	}

	// Read-only GetOverview must NOT mutate state.json (oldHash still on disk until scheduled tick persists).
	beforeTickState, err := store.LoadState()
	if err != nil {
		t.Fatalf("LoadState after read-only GetOverview: %v", err)
	}
	if beforeTickState.ScoringProfileHash != oldHash {
		t.Fatalf("GetOverview must remain strictly read-only; expected disk hash=%q, got %q", oldHash, beforeTickState.ScoringProfileHash)
	}

	// Scheduled tick persists the new profile hash AND keeps cooldown/applied timestamps intact.
	if err := svc.RunScheduledTick(context.Background()); err != nil {
		t.Fatalf("RunScheduledTick after profile switch failed: %v", err)
	}
	savedState, err := store.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if savedState.ScoringProfileHash != newHash {
		t.Fatalf("expected saved ScoringProfileHash=%q after scheduled tick, got %q", newHash, savedState.ScoringProfileHash)
	}
	st101 := savedState.Accounts["101"]
	if st101.LastPriorityChangeAt == nil || !st101.LastPriorityChangeAt.Equal(recentChange) {
		t.Fatalf("expected LastPriorityChangeAt preserved as %v, got %v", recentChange, st101.LastPriorityChangeAt)
	}
	if st101.LastAppliedAt == nil || !st101.LastAppliedAt.Equal(recentChange) {
		t.Fatalf("expected LastAppliedAt preserved as %v, got %v", recentChange, st101.LastAppliedAt)
	}
	if st101.LastAppliedScore != nil {
		t.Fatalf("expected LastAppliedScore cleared on profile hash change, got %v", *st101.LastAppliedScore)
	}
}

func TestService_PreviewCurve_DraftDimensionsWeightsAndMissingSignalHold(t *testing.T) {
	svc, _, _, store, _ := newTestServiceHarness(t)

	// Saved config is default 4-dim; pass draft latency_only + allow_duration_fallback=false.
	// Account 101 has fresh 650ms probe; Account 102 has NO probe (only online usage/errors).
	draftDims := telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	draftWeights := telemetry.ScoringWeightsCfg{
		Reliability: 0,
		TTFT:        0,
		Latency:     1.0,
		Stability:   0,
	}
	noDurFb := false
	resHold, err := svc.PreviewCurve(context.Background(), CurvePreviewRequest{
		Curve:                 telemetry.DefaultScoringConfig().Curve,
		Step:                  5,
		Dimensions:            &draftDims,
		Weights:               &draftWeights,
		AllowDurationFallback: &noDurFb,
	})
	if err != nil {
		t.Fatalf("PreviewCurve draft latency_only failed: %v", err)
	}
	if resHold.ImpactSummary.TotalAccounts != 2 {
		t.Fatalf("expected 2 active accounts in preview, got %d", resHold.ImpactSummary.TotalAccounts)
	}
	if resHold.ImpactSummary.MissingSignalSkippedCount != 1 {
		t.Fatalf("expected MissingSignalSkippedCount=1 (account 102 lacks probe), got %+v", resHold.ImpactSummary)
	}
	if _, err := os.Stat(store.StatePath()); !os.IsNotExist(err) {
		t.Fatal("draft PreviewCurve must stay strictly read-only and never write state.json")
	}

	var sim101, sim102 *SimulatedAccountItem
	for i := range resHold.SimulatedAccounts {
		switch resHold.SimulatedAccounts[i].AccountID {
		case 101:
			sim101 = &resHold.SimulatedAccounts[i]
		case 102:
			sim102 = &resHold.SimulatedAccounts[i]
		}
	}
	if sim101 == nil || sim102 == nil {
		t.Fatalf("expected both accounts 101 & 102 in simulated_accounts, got %+v", resHold.SimulatedAccounts)
	}
	if sim101.DynamicScore < 90.0 || sim101.SimulatedPriority > 20 {
		t.Fatalf("account 101 (650ms probe) expected head score/priority under draft latency_only, got %+v", sim101)
	}
	if sim102.SimulatedPriority != sim102.CurrentPriority || sim102.PriorityDelta != 0 {
		t.Fatalf("account 102 (missing probe) must hold current priority under hold_priority, got %+v", sim102)
	}

	// Switching draft missing_active_data_policy to fallback_prior should NOT skip account 102.
	resFallback, err := svc.PreviewCurve(context.Background(), CurvePreviewRequest{
		Curve:                   telemetry.DefaultScoringConfig().Curve,
		Step:                    5,
		Dimensions:              &draftDims,
		Weights:                 &draftWeights,
		AllowDurationFallback:   &noDurFb,
		MissingActiveDataPolicy: telemetry.MissingPolicyFallbackPrior,
	})
	if err != nil {
		t.Fatalf("PreviewCurve draft fallback_prior failed: %v", err)
	}
	if resFallback.ImpactSummary.MissingSignalSkippedCount != 0 {
		t.Fatalf("expected MissingSignalSkippedCount=0 under fallback_prior, got %+v", resFallback.ImpactSummary)
	}
}

func TestService_ApplyScheduling_AuditIncludesDimensionMetadata(t *testing.T) {
	svc, _, _, store, cfgStore := newTestServiceHarness(t)

	cfg := cfgStore.Get()
	cfg.Scoring.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(true),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	cfg.Scoring.Weights = telemetry.ScoringWeightsCfg{
		Reliability: 0.60,
		TTFT:        0.20,
		Latency:     0.20,
		Stability:   0.00,
	}
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("save latency_reliability config: %v", err)
	}
	wantHash := cfgStore.Get().EffectiveScoring().ScoringProfileHash()

	rec, err := svc.ApplyScheduling(
		context.Background(),
		PriorityApplyRequest{Reason: "audit metadata check"},
		ForwardedAuth{AuthType: "bearer", BearerToken: "tok"},
		"manual",
	)
	if err != nil {
		t.Fatalf("ApplyScheduling failed: %v", err)
	}

	checkAudit := func(label string, r PriorityAuditRecord) {
		t.Helper()
		if r.DimensionProfile != "latency_reliability" {
			t.Fatalf("%s: expected DimensionProfile=latency_reliability, got %q", label, r.DimensionProfile)
		}
		if len(r.ActiveDimensions) != 2 || r.ActiveDimensions[0] != telemetry.DimReliability || r.ActiveDimensions[1] != telemetry.DimLatency {
			t.Fatalf("%s: unexpected ActiveDimensions: %v", label, r.ActiveDimensions)
		}
		if r.ScoringProfileHash != wantHash || r.ScoringProfileHash == "" {
			t.Fatalf("%s: expected ScoringProfileHash=%q, got %q", label, wantHash, r.ScoringProfileHash)
		}
		if r.EffectiveWeights[telemetry.DimReliability] != 0.75 ||
			r.EffectiveWeights[telemetry.DimLatency] != 0.25 ||
			r.EffectiveWeights[telemetry.DimTTFT] != 0 ||
			r.EffectiveWeights[telemetry.DimStability] != 0 {
			t.Fatalf("%s: unexpected EffectiveWeights: %+v", label, r.EffectiveWeights)
		}
	}

	checkAudit("returned", *rec)
	audits, err := store.ListAudit(5)
	if err != nil || len(audits) == 0 {
		t.Fatalf("ListAudit failed: len=%d err=%v", len(audits), err)
	}
	checkAudit("persisted", audits[0])
}

func TestService_CacheRate_PreviewOverviewEnrichAndProfileReset(t *testing.T) {
	svc, repo, _, store, cfgStore := newTestServiceHarness(t)
	now := svc.nowFunc()

	// Seed rich cache telemetry on account 101 (80% hit rate) and low cache on account 102 (10% hit rate).
	u101 := repo.usageMulti[101]
	u101.Short.InputTokens, u101.Short.CacheCreationTokens, u101.Short.CacheReadTokens = 10000, 10000, 80000
	u101.Short.CacheEligibleRequests, u101.Short.CacheEligibleInputTokens = 20, 100000
	u101.Medium.InputTokens, u101.Medium.CacheCreationTokens, u101.Medium.CacheReadTokens = 30000, 30000, 240000
	u101.Medium.CacheEligibleRequests, u101.Medium.CacheEligibleInputTokens = 60, 300000
	u101.Long.InputTokens, u101.Long.CacheCreationTokens, u101.Long.CacheReadTokens = 100000, 100000, 800000
	u101.Long.CacheEligibleRequests, u101.Long.CacheEligibleInputTokens = 200, 1000000
	repo.usageMulti[101] = u101

	u102 := repo.usageMulti[102]
	u102.Short.InputTokens, u102.Short.CacheCreationTokens, u102.Short.CacheReadTokens = 70000, 20000, 10000
	u102.Short.CacheEligibleRequests, u102.Short.CacheEligibleInputTokens = 5, 100000
	u102.Medium.InputTokens, u102.Medium.CacheCreationTokens, u102.Medium.CacheReadTokens = 140000, 40000, 20000
	u102.Medium.CacheEligibleRequests, u102.Medium.CacheEligibleInputTokens = 20, 200000
	u102.Long.InputTokens, u102.Long.CacheCreationTokens, u102.Long.CacheReadTokens = 350000, 100000, 50000
	u102.Long.CacheEligibleRequests, u102.Long.CacheEligibleInputTokens = 50, 500000
	repo.usageMulti[102] = u102

	// 1. PreviewCurve with draft dimensions:{cache_rate:true} + custom cache_rate thresholds (read-only).
	draftDims := telemetry.ScoringDimensionsCfg{CacheRate: telemetry.BoolPtr(true)}
	draftCacheCfg := telemetry.ScoringCacheRateCfg{
		GoodPct:        70.0,
		WarnPct:        30.0,
		MinInputTokens: 2048,
		MinRequests:    2,
	}
	prevRes, err := svc.PreviewCurve(context.Background(), CurvePreviewRequest{
		Curve:      telemetry.DefaultScoringConfig().Curve,
		Step:       5,
		Dimensions: &draftDims,
		CacheRate:  &draftCacheCfg,
	})
	if err != nil {
		t.Fatalf("PreviewCurve with draft cache_rate failed: %v", err)
	}
	if len(prevRes.SimulatedAccounts) != 2 {
		t.Fatalf("expected 2 simulated accounts, got %d", len(prevRes.SimulatedAccounts))
	}
	for _, sa := range prevRes.SimulatedAccounts {
		if sa.AccountID == 101 && (sa.CacheHitRatePct == nil || *sa.CacheHitRatePct != 80.0) {
			t.Fatalf("expected simulated acc 101 CacheHitRatePct=80.0, got %v", sa.CacheHitRatePct)
		}
		if sa.AccountID == 102 && (sa.CacheHitRatePct == nil || *sa.CacheHitRatePct != 10.0) {
			t.Fatalf("expected simulated acc 102 CacheHitRatePct=10.0, got %v", sa.CacheHitRatePct)
		}
	}
	if _, err := os.Stat(store.StatePath()); !os.IsNotExist(err) {
		t.Fatal("PreviewCurve with draft cache_rate must not mutate state.json")
	}

	// Invalid draft cache_rate (warn_pct >= good_pct) -> ErrInvalidArgument.
	badCacheCfg := telemetry.ScoringCacheRateCfg{GoodPct: 40.0, WarnPct: 50.0, MinInputTokens: 2048, MinRequests: 2}
	if _, err := svc.PreviewCurve(context.Background(), CurvePreviewRequest{
		Curve:      telemetry.DefaultScoringConfig().Curve,
		Dimensions: &draftDims,
		CacheRate:  &badCacheCfg,
	}); !errors.Is(err, telemetry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for invalid draft cache_rate, got %v", err)
	}

	// 2. Seed old 4-dim EMA state (cache_rate=false), then toggle cache_rate ON -> hash changes & EMA resets cleanly.
	cfgOff := cfgStore.Get()
	cfgOff.Scoring.Dimensions.CacheRate = telemetry.BoolPtr(false)
	if err := cfgStore.Save(cfgOff); err != nil {
		t.Fatalf("disable cache_rate save failed: %v", err)
	}
	oldHash := cfgStore.Get().EffectiveScoring().ScoringProfileHash()
	prevEval := now.Add(-1 * time.Minute)
	if err := store.SaveState(ScoringStateFile{
		SchemaVersion:      1,
		UpdatedAt:          prevEval,
		ScoringProfileHash: oldHash,
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:       101,
				EMAScore:        50.0, // deliberately far from raw so EMA reset (alpha=1.0) is unmistakable
				HasEMA:          true,
				LastRawScore:    50.0,
				LastEvaluatedAt: &prevEval,
			},
		},
	}); err != nil {
		t.Fatalf("SaveState seed: %v", err)
	}

	cfg := cfgStore.Get()
	cfg.Scoring.Dimensions.CacheRate = telemetry.BoolPtr(true)
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("enable cache_rate save failed: %v", err)
	}
	newHash := cfgStore.Get().EffectiveScoring().ScoringProfileHash()
	if newHash == oldHash {
		t.Fatalf("expected ScoringProfileHash to change when toggling cache_rate ON, both %q", newHash)
	}

	// 3. GetOverview exposes CacheHitRatePct, token totals, AvgCacheHitRatePct, and clean EMA reset.
	ov, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview after enabling cache_rate failed: %v", err)
	}
	if ov.DimensionProfile != "all_with_cache" || ov.ScoringProfileHash != newHash {
		t.Fatalf("unexpected overview profile/hash: profile=%q hash=%q want=%q",
			ov.DimensionProfile, ov.ScoringProfileHash, newHash)
	}
	// Pool token-weighted avg cache hit rate: (800000 + 50000) / (1000000 + 500000) = 850000 / 1500000 = 56.67%.
	if ov.Summary.AvgCacheHitRatePct == nil || *ov.Summary.AvgCacheHitRatePct != 56.67 {
		t.Fatalf("expected Summary.AvgCacheHitRatePct == 56.67, got %v", ov.Summary.AvgCacheHitRatePct)
	}

	var acc101 *AccountScoringOverviewItem
	for i := range ov.Accounts {
		if ov.Accounts[i].AccountID == 101 {
			acc101 = &ov.Accounts[i]
			break
		}
	}
	if acc101 == nil {
		t.Fatal("account 101 missing from overview")
	}
	if acc101.ScoreBreakdown.EMAAlphaUsed != 1.0 || acc101.EMAScore != acc101.RawScore {
		t.Fatalf("expected clean EMA reset on cache_rate toggle (alpha=1.0, ema==raw), got alpha=%.4f ema=%.2f raw=%.2f",
			acc101.ScoreBreakdown.EMAAlphaUsed, acc101.EMAScore, acc101.RawScore)
	}
	if acc101.CacheHitRatePct == nil || *acc101.CacheHitRatePct != 80.0 ||
		acc101.InputTokens != 100000 || acc101.CacheCreationTokens != 100000 ||
		acc101.CacheReadTokens != 800000 || acc101.CacheTotalInputTokens != 1000000 {
		t.Fatalf("unexpected acc 101 cache overview fields: %+v", acc101)
	}

	// 4. EnrichBatch exposes ScoreBreakdown.CacheRate on AccountQualityMetric.
	base := map[string]telemetry.AccountQualityMetric{
		"101": {AccountID: 101, HealthGrade: telemetry.GradeHealthy},
		"102": {AccountID: 102, HealthGrade: telemetry.GradeDegraded},
	}
	enriched := svc.EnrichBatch(context.Background(), base, nil, now)
	sb101 := enriched["101"].ScoreBreakdown
	sb102 := enriched["102"].ScoreBreakdown
	if sb101 == nil || sb102 == nil {
		t.Fatalf("expected non-nil ScoreBreakdown on enriched metrics")
	}
	if sb101.CacheRate != acc101.ScoreBreakdown.CacheRateScore || math.Abs(sb101.CacheRate-60.0) > 0.05 {
		t.Fatalf("expected enriched acc 101 (80%% cache at warn anchor) ScoreBreakdown.CacheRate == %.2f (~60.0), got %.2f",
			acc101.ScoreBreakdown.CacheRateScore, sb101.CacheRate)
	}
	if sb102.CacheRate >= 10.0 {
		t.Fatalf("expected enriched acc 102 (10%% cache) ScoreBreakdown.CacheRate < 10, got %.2f", sb102.CacheRate)
	}
}

func TestService_ReadOnlyOverviewAndAnchorProgression(t *testing.T) {
	svc, repo, _, store, cfgStore := newTestServiceHarness(t)
	now := svc.nowFunc()
	hash := cfgStore.Get().EffectiveScoring().ScoringProfileHash()

	// Seed account 101 with prior EMA=70.0 (different from live raw ~96) and legacy applied priority=50.
	prevEval := now.Add(-1 * time.Minute)
	oldApply := now.Add(-10 * time.Minute)
	appliedP := 50
	anchor := 70.0
	if err := store.SaveState(ScoringStateFile{
		SchemaVersion:      1,
		UpdatedAt:          prevEval,
		ScoringProfileHash: hash,
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:             101,
				EMAScore:              70.0,
				HasEMA:                true,
				LastRawScore:          70.0,
				LastEvaluatedAt:       &prevEval,
				LastProjectedPriority: 50,
				LastAppliedPriority:   &appliedP,
				LastAppliedScore:      &anchor,
				LastAppliedAt:         &oldApply,
				LastPriorityChangeAt:  &oldApply,
				LastHeadTierIndex:     -1,
			},
		},
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	// 1. Repeated GetOverview(Refresh: true) MUST be strictly read-only: identical EMA every time, disk untouched.
	var firstEMA float64
	for i := 0; i < 4; i++ {
		ov, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
		if err != nil {
			t.Fatalf("GetOverview #%d failed: %v", i, err)
		}
		var got float64
		for _, a := range ov.Accounts {
			if a.AccountID == 101 {
				got = a.EMAScore
			}
		}
		if i == 0 {
			firstEMA = got
		} else if got != firstEMA {
			t.Fatalf("read-only GetOverview mutated EMA across refreshes: first=%.2f iter%d=%.2f", firstEMA, i, got)
		}
	}
	afterReads, err := store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if afterReads.Accounts["101"].EMAScore != 70.0 {
		t.Fatalf("GetOverview must not overwrite persisted EMA=70.0, got %.2f", afterReads.Accounts["101"].EMAScore)
	}

	// 2. Manual dry-run ApplyScheduling MUST also leave state.json untouched.
	dry := true
	if _, err := svc.ApplyScheduling(
		context.Background(),
		PriorityApplyRequest{DryRun: &dry},
		ForwardedAuth{AuthType: "bearer", BearerToken: "tok"},
		"manual",
	); err != nil {
		t.Fatalf("dry-run ApplyScheduling failed: %v", err)
	}
	afterDry, _ := store.LoadState()
	if afterDry.Accounts["101"].EMAScore != 70.0 {
		t.Fatalf("dry-run ApplyScheduling must not mutate persisted EMA=70.0, got %.2f", afterDry.Accounts["101"].EMAScore)
	}

	// 3. Live ApplyScheduling commits LastAppliedPriority, LastAppliedScore, and LastHeadTierIndex.
	live := false
	rec, err := svc.ApplyScheduling(
		context.Background(),
		PriorityApplyRequest{DryRun: &live, AccountIDs: []int64{101}},
		ForwardedAuth{AuthType: "bearer", BearerToken: "tok"},
		"manual",
	)
	if err != nil {
		t.Fatalf("live ApplyScheduling failed: %v", err)
	}
	if rec.Summary.Applied != 1 {
		t.Fatalf("expected 1 applied change for account 101, got %+v", rec.Summary)
	}
	afterLive, err := store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	st101 := afterLive.Accounts["101"]
	if st101.LastAppliedScore == nil || *st101.LastAppliedScore != firstEMA {
		t.Fatalf("expected LastAppliedScore=%.2f committed, got %v", firstEMA, st101.LastAppliedScore)
	}
	if st101.LastAppliedPriority == nil || *st101.LastAppliedPriority == 50 {
		t.Fatalf("expected LastAppliedPriority updated from 50, got %v", st101.LastAppliedPriority)
	}

	// 4. Verify head-tier hysteresis (MapScoreToPriorityWithState): account at P=1 with score ~91.0 stays at P=1!
	repo.accounts[0].Priority = 1
	p95Slow := 2400 // nudges TTFT slightly so raw score sits around ~91 (within 92 - 1.5 = 90.5 buffer)
	u101 := repo.usageMulti[101]
	u101.Short.TTFTP95Ms, u101.Medium.TTFTP95Ms, u101.Long.TTFTP95Ms = &p95Slow, &p95Slow, &p95Slow
	repo.usageMulti[101] = u101
	tierScore := 91.2
	tierP := 1
	if err := store.SaveState(ScoringStateFile{
		SchemaVersion:      1,
		UpdatedAt:          prevEval,
		ScoringProfileHash: hash,
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:             101,
				EMAScore:              tierScore,
				HasEMA:                true,
				LastRawScore:          tierScore,
				LastEvaluatedAt:       &prevEval,
				LastProjectedPriority: tierP,
				LastAppliedPriority:   &tierP,
				LastAppliedScore:      &tierScore,
				LastPriorityChangeAt:  &oldApply,
				LastHeadTierIndex:     0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	ovTier, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range ovTier.Accounts {
		if a.AccountID == 101 {
			if a.DynamicScore >= 90.5 && a.DynamicScore < 92.0 && a.TargetPriorityRaw != 1 {
				t.Fatalf("expected head-tier hysteresis to keep P=1 at score %.2f (within 92-1.5), got target=%d",
					a.DynamicScore, a.TargetPriorityRaw)
			}
		}
	}
}

func TestDailySnapshot_V2UpgradeAndV130RollbackRoundtrip(t *testing.T) {
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	aqCfg := cfgStore.Get()

	// 1. Seed a real legacy v2 daily snapshot JSON on disk.
	dateStr := "2026-12-20"
	v2Path, err := store.DailyPath(dateStr)
	if err != nil {
		t.Fatal(err)
	}
	v2Payload := `{
  "schema_version": 2,
  "date": "2026-12-20",
  "timezone": "Asia/Shanghai",
  "is_finalized": true,
  "daily_policy_hash": "oldv2hash123",
  "pool_summary": {"total_accounts": 1, "total_requests": 50},
  "accounts": []
}`
	if err := os.WriteFile(v2Path, []byte(v2Payload), 0o644); err != nil {
		t.Fatal(err)
	}

	// Store.LoadDailyReport MUST treat v2 != 3 as clean cache miss (zero error).
	if cached, found, loadErr := store.LoadDailyReport(dateStr, "Asia/Shanghai"); loadErr != nil || found || cached != nil {
		t.Fatalf("expected v2 snapshot to miss cleanly on v1.4.0, got found=%v err=%v", found, loadErr)
	}

	// Calling GetDailyReport lazily recomputes and atomically upgrades the disk snapshot to v3!
	ttft := 600
	base := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 101, Name: "a101", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 10}},
		hourlyUsage: map[int64][]HourlyUsageRow{
			101: {{AccountID: 101, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "25.000000", AccountCostDec: "15.000000", HasActualCost: true, HasAccountCost: true}},
		},
	}
	repo := &finopsMockFeatureRepo{
		mockFeatureRepo: base,
		cap:             FinOpsCapabilityFull,
		breakdown: &DailyFinOpsBreakdown{
			Capability:         FinOpsCapabilityFull,
			CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
			PoolRequests:       100,
			PoolActualCostDec:  "25.000000",
			PoolAccountCostDec: "15.000000",
			HasPoolActualCost:  true,
			HasPoolAccountCost: true,
			Groups:             []DailyFinOpsGroupRow{{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 100, ActualCostDec: "25.000000", AccountCostDec: "15.000000", HasActualCost: true, HasAccountCost: true}},
			Models:             []DailyFinOpsModelRow{{Model: "claude-sonnet-4-5", Requests: 100, ActualCostDec: "25.000000", AccountCostDec: "15.000000", HasActualCost: true, HasAccountCost: true}},
		},
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }

	rep, err := svc.GetDailyReport(context.Background(), dateStr, "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("GetDailyReport v2->v3 upgrade failed: %v", err)
	}
	if rep.SchemaVersion != 3 || !rep.FinOps.ReconciliationOK {
		t.Fatalf("expected upgraded v3 report, got schema=%d recon=%v", rep.SchemaVersion, rep.FinOps.ReconciliationOK)
	}

	// 2. Simulate emergency rollback to v1.3.0:
	//    a) Unmarshal v3 JSON file into a v1.3.0-equivalent struct (without any R4 FinOps fields) -> 0 parse errors.
	//    b) Compare v1.3.0 DailyPolicyHash (v=2|eval=7) against v3 DailyPolicyHash (v=3|eval=8) -> guaranteed mismatch -> clean auto-recompute!
	rawV3, err := os.ReadFile(v2Path)
	if err != nil {
		t.Fatal(err)
	}
	type v130DailySnapshot struct {
		SchemaVersion   int    `json:"schema_version"`
		Date            string `json:"date"`
		Timezone        string `json:"timezone"`
		IsFinalized     bool   `json:"is_finalized"`
		DailyPolicyHash string `json:"daily_policy_hash"`
		PoolSummary     struct {
			TotalAccounts int   `json:"total_accounts"`
			TotalRequests int64 `json:"total_requests"`
		} `json:"pool_summary"`
	}
	var v130Parsed v130DailySnapshot
	if err := json.Unmarshal(rawV3, &v130Parsed); err != nil {
		t.Fatalf("v1.3.0 rollback unmarshal of v3 snapshot MUST succeed with 0 errors, got: %v", err)
	}
	if v130Parsed.SchemaVersion != 3 || v130Parsed.PoolSummary.TotalRequests != 100 {
		t.Fatalf("unexpected v1.3.0 parsed fields: %+v", v130Parsed)
	}

	sc := aqCfg.EffectiveScoring()
	exempt := sc.Reliability.EffectiveExemptNonUpstream()
	wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor := sc.Reliability.EffectiveWeights()
	v130Canonical := fmt.Sprintf(
		"v=%d|eval=%d|exempt=%t|w=%.4f,%.4f,%.4f,%.4f,%.4f,%.4f,%.4f|rec=%t|auth_imm=%t|thr=%d,%d,%.4f,%.4f|lat=%d,%d,%d,%d|daily=%d,%d,%d",
		2, 7, exempt, wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor,
		aqCfg.IncludeRecoveredFailovers, aqCfg.AuthErrorImmediateUnhealthy,
		aqCfg.Thresholds.TTFTP95GoodMs, aqCfg.Thresholds.TTFTP95WarnMs,
		aqCfg.Thresholds.ErrorRateGoodPct, aqCfg.Thresholds.ErrorRateWarnPct,
		sc.Latency.GoodMs, sc.Latency.WarnMs, sc.Latency.DurationGoodMs, sc.Latency.DurationWarnMs,
		sc.Daily.MinRequestsForDecision, sc.Daily.StrongTopupMinRequests, sc.Daily.PeakMinRequests,
	)
	v130Sum := sha256.Sum256([]byte(v130Canonical))
	v130PolicyHash := hex.EncodeToString(v130Sum[:])[:12]
	if v130Parsed.DailyPolicyHash == v130PolicyHash {
		t.Fatalf("v3 DailyPolicyHash (%s) MUST mismatch v1.3.0 hash (%s) for seamless rollback!", v130Parsed.DailyPolicyHash, v130PolicyHash)
	}
}

type gatedDailyFinOpsRepo struct {
	*mockFeatureRepo
	mu          sync.Mutex
	dayCalls    map[string]int
	totalCalls  atomic.Int64
	enteredOnce sync.Once
	entered     chan struct{}
	gate        chan struct{}
}

func (g *gatedDailyFinOpsRepo) QueryDailyUsageAndFinOpsConsistent(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error) {
	g.totalCalls.Add(1)
	g.mu.Lock()
	if g.dayCalls == nil {
		g.dayCalls = make(map[string]int)
	}
	g.dayCalls[dayStart.UTC().Format("2006-01-02")]++
	g.mu.Unlock()

	if g.entered != nil {
		g.enteredOnce.Do(func() { close(g.entered) })
	}
	if g.gate != nil {
		select {
		case <-g.gate:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}

	ttft := 500
	hourly := map[int64][]HourlyUsageRow{
		1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "10.000000", AccountCostDec: "7.000000", HasActualCost: true, HasAccountCost: true}},
	}
	bd := &DailyFinOpsBreakdown{
		Capability:         FinOpsCapabilityFull,
		CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
		PoolRequests:       50,
		PoolActualCostDec:  "10.000000",
		PoolAccountCostDec: "7.000000",
		HasPoolActualCost:  true,
		HasPoolAccountCost: true,
		Groups:             []DailyFinOpsGroupRow{{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 50, ActualCostDec: "10.000000", AccountCostDec: "7.000000", HasActualCost: true, HasAccountCost: true}},
		Models:             []DailyFinOpsModelRow{{Model: "claude-sonnet-4-5", Requests: 50, ActualCostDec: "10.000000", AccountCostDec: "7.000000", HasActualCost: true, HasAccountCost: true}},
	}
	return hourly, bd, nil
}

func TestDailyAndPeriodSF_FirstCallerCancelIsolation(t *testing.T) {
	// AC3: When leader caller A cancels its context while in-flight, A receives context.Canceled,
	// while coalesced peers B & C MUST 100% succeed (for BOTH GetDailyReport and GetPeriodReport)!
	runCase := func(t *testing.T, mode string) {
		tmpDir := t.TempDir()
		cfgStore, _ := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
		store, _ := NewStore(tmpDir)
		base := &mockFeatureRepo{
			opsEnabled: true,
			accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1}},
		}
		repo := &gatedDailyFinOpsRepo{
			mockFeatureRepo: base,
			entered:         make(chan struct{}),
			gate:            make(chan struct{}),
		}
		svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.nowFunc = func() time.Time { return time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC) }

		ctxA, cancelA := context.WithCancel(context.Background())
		errA := make(chan error, 1)
		errB := make(chan error, 1)
		errC := make(chan error, 1)

		invoke := func(ctx context.Context) error {
			if mode == "daily" {
				rep, err := svc.GetDailyReport(ctx, "2026-12-28", "Asia/Shanghai", false)
				if err != nil {
					return err
				}
				if rep == nil || rep.SchemaVersion != 3 {
					return fmt.Errorf("unexpected daily report: %+v", rep)
				}
				return nil
			}
			rep, err := svc.GetPeriodReport(ctx, PeriodPresetToday, "", "", "Asia/Shanghai", false)
			if err != nil {
				return err
			}
			if rep == nil || rep.SchemaVersion != 3 {
				return fmt.Errorf("unexpected period report: %+v", rep)
			}
			return nil
		}

		go func() { errA <- invoke(ctxA) }()
		<-repo.entered
		go func() { errB <- invoke(context.Background()) }()
		go func() { errC <- invoke(context.Background()) }()
		time.Sleep(30 * time.Millisecond)

		// Cancel leader A while B and C are coalesced!
		cancelA()
		if gotA := <-errA; !errors.Is(gotA, context.Canceled) {
			t.Fatalf("%s: expected leader A to receive context.Canceled, got %v", mode, gotA)
		}

		// Release DB gate: peers B and C must both succeed!
		close(repo.gate)
		if gotB := <-errB; gotB != nil {
			t.Fatalf("%s: coalesced waiter B failed after leader A cancelled: %v", mode, gotB)
		}
		if gotC := <-errC; gotC != nil {
			t.Fatalf("%s: coalesced waiter C failed after leader A cancelled: %v", mode, gotC)
		}
		if calls := repo.totalCalls.Load(); calls != 1 {
			t.Fatalf("%s: expected singleflight to coalesce into 1 DB call, got %d", mode, calls)
		}
	}

	t.Run("daily", func(t *testing.T) { runCase(t, "daily") })
	t.Run("period", func(t *testing.T) { runCase(t, "period") })
}

func TestPeriodSF_10Concurrent30dCoalesceAnd30sTTL(t *testing.T) {
	// AC3: Pre-seed 29 finalized v3 historical days on disk, leave today (day 30) unfinalized.
	// Launch 10 concurrent goroutines calling GetPeriodReport("30d") + /finops/export?scope=period&preset=30d&format=csv:
	//   - Cold-start underlying today DB query count MUST == 1
	//   - Finalized v3 historical day DB queries MUST == 0
	//   - Subsequent repeat call within 30s TTL MUST issue == 0 DB queries (CacheHit == true)
	//   - InvalidateCache() clears periodCache
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	aqCfg := cfgStore.Get()

	loc, _ := time.LoadLocation("Asia/Shanghai")
	nowUTC := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC) // 2026-12-28 14:00 CST
	todayLocal := time.Date(2026, 12, 28, 0, 0, 0, 0, loc)
	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
	}

	// Pre-seed 29 finalized v3 historical snapshots (2026-11-29 .. 2026-12-27).
	ttft := 500
	for d := 29; d >= 1; d-- {
		dayLocal := todayLocal.AddDate(0, 0, -d)
		dateStr := dayLocal.Format("2006-01-02")
		dr := BuildDailyReport(DailyBuildInput{
			Date:                 dateStr,
			Timezone:             "Asia/Shanghai",
			DayStart:             dayLocal.UTC(),
			DayEnd:               dayLocal.AddDate(0, 0, 1).UTC(),
			Now:                  nowUTC,
			OpsMonitoringEnabled: true,
			Config:               aqCfg,
			Accounts:             accounts,
			HourlyUsage: map[int64][]HourlyUsageRow{
				1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "10.000000", AccountCostDec: "7.000000", HasActualCost: true, HasAccountCost: true}},
			},
			FinOpsBreakdown: &DailyFinOpsBreakdown{
				Capability:         FinOpsCapabilityFull,
				CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
				PoolRequests:       50,
				PoolActualCostDec:  "10.000000",
				PoolAccountCostDec: "7.000000",
				HasPoolActualCost:  true,
				HasPoolAccountCost: true,
				Groups:             []DailyFinOpsGroupRow{{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 50, ActualCostDec: "10.000000", AccountCostDec: "7.000000", HasActualCost: true, HasAccountCost: true}},
				Models:             []DailyFinOpsModelRow{{Model: "claude-sonnet-4-5", Requests: 50, ActualCostDec: "10.000000", AccountCostDec: "7.000000", HasActualCost: true, HasAccountCost: true}},
			},
		})
		if !dr.IsFinalized {
			t.Fatalf("expected historical day %s to be finalized", dateStr)
		}
		if err := store.SaveDailyReport(dr, 90); err != nil {
			t.Fatal(err)
		}
	}

	base := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   accounts,
	}
	repo := &gatedDailyFinOpsRepo{
		mockFeatureRepo: base,
		entered:         make(chan struct{}),
		gate:            make(chan struct{}),
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return nowUTC }

	mux := http.NewServeMux()
	NewHandler(svc, &stubEnabledChecker{enabled: true}).RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// Launch 10 concurrent goroutines (5 GetPeriodReport + 5 HTTP /finops/export).
	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			if idx%2 == 0 {
				rep, err := svc.GetPeriodReport(context.Background(), PeriodPreset30D, "", "", "Asia/Shanghai", false)
				if err != nil {
					errs <- err
					return
				}
				if rep.DaysCount != 30 || !rep.FinOps.ReconciliationOK || *rep.PoolSummary.ActualCost != 300_000_000 {
					errs <- fmt.Errorf("unexpected 30d period report: days=%d recon=%v act=%v", rep.DaysCount, rep.FinOps.ReconciliationOK, rep.PoolSummary.ActualCost)
				}
			} else {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/finops/export?scope=period&preset=30d&format=csv&view=accounts&tz=Asia/Shanghai", nil))
				if rec.Code != http.StatusOK {
					errs <- fmt.Errorf("export status %d: %s", rec.Code, rec.Body.String())
				}
			}
		}()
	}

	<-repo.entered
	time.Sleep(40 * time.Millisecond)
	close(repo.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if calls := repo.totalCalls.Load(); calls != 1 {
		t.Fatalf("expected 10 concurrent 30d requests + exports to issue strictly 1 DB query (today only), got %d", calls)
	}
	if activeCalls := base.activeQueryCalls; activeCalls != 1 {
		t.Fatalf("expected strictly 1 QueryAllActiveAccounts call via periodSFGroup, got %d", activeCalls)
	}

	// Repeat request within 30s TTL must hit periodCache with 0 DB queries!
	rep2, err := svc.GetPeriodReport(context.Background(), PeriodPresetCustom, "2026-11-29", "2026-12-28", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("cached repeat GetPeriodReport failed: %v", err)
	}
	if !rep2.CacheHit || rep2.Preset != PeriodPresetCustom {
		t.Fatalf("expected periodCache hit with backfilled Preset=custom, got CacheHit=%v Preset=%q", rep2.CacheHit, rep2.Preset)
	}
	if repo.totalCalls.Load() != 1 || base.activeQueryCalls != 1 {
		t.Fatalf("repeat call within 30s TTL must hit 0 DB queries, got finops=%d accounts=%d", repo.totalCalls.Load(), base.activeQueryCalls)
	}

	// InvalidateCache() clears periodCache so next call re-evaluates.
	svc.InvalidateCache()
	rep3, err := svc.GetPeriodReport(context.Background(), PeriodPreset30D, "", "", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("post-invalidation GetPeriodReport failed: %v", err)
	}
	if rep3.CacheHit {
		t.Fatalf("expected CacheHit=false immediately after InvalidateCache()")
	}
}

type formulaAwareDailyFinOpsRepo struct {
	*mockFeatureRepo
	mu       sync.Mutex
	dayCalls map[string]int
	cap      string
	formula  string
}

func (r *formulaAwareDailyFinOpsRepo) FinOpsCapability() string  { return r.cap }
func (r *formulaAwareDailyFinOpsRepo) FinOpsCostFormula() string { return r.formula }

func (r *formulaAwareDailyFinOpsRepo) QueryDailyUsageAndFinOpsConsistent(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dateKey := dayStart.In(loc).Format("2006-01-02")
	r.mu.Lock()
	if r.dayCalls == nil {
		r.dayCalls = make(map[string]int)
	}
	r.dayCalls[dateKey]++
	r.mu.Unlock()

	ttft := 500
	hourly := map[int64][]HourlyUsageRow{
		1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "20.000000", AccountCostDec: "12.000000", HasActualCost: true, HasAccountCost: true}},
	}
	bd := &DailyFinOpsBreakdown{
		Capability:         r.cap,
		CostFormula:        r.formula,
		PoolRequests:       50,
		PoolActualCostDec:  "20.000000",
		PoolAccountCostDec: "12.000000",
		HasPoolActualCost:  true,
		HasPoolAccountCost: true,
		Groups:             []DailyFinOpsGroupRow{{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 50, ActualCostDec: "20.000000", AccountCostDec: "12.000000", HasActualCost: true, HasAccountCost: true}},
		Models:             []DailyFinOpsModelRow{{Model: "claude-sonnet-4-5", Requests: 50, ActualCostDec: "20.000000", AccountCostDec: "12.000000", HasActualCost: true, HasAccountCost: true}},
	}
	return hourly, bd, nil
}

func TestPeriodSF_GenPrefixIsolationOnInvalidateCache(t *testing.T) {
	// P2-3: Verify periodSFGroup sfKey incorporates cache generation prefix so an in-flight
	// pre-invalidation GetPeriodReport cannot coalesce with a post-InvalidateCache() call.
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	var callSeq atomic.Int64
	flight1Entered := make(chan struct{})
	flight1Release := make(chan struct{})
	flight2Entered := make(chan struct{})

	base := &mockFeatureRepo{
		opsEnabled: true,
		accounts:   []telemetry.AccountRuntimeRow{{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1}},
	}
	repo := &genTestPeriodRepo{
		mockFeatureRepo: base,
		onCall: func(ctx context.Context) (*DailyFinOpsBreakdown, map[int64][]HourlyUsageRow) {
			seq := callSeq.Add(1)
			if seq == 1 {
				close(flight1Entered)
				<-flight1Release
			} else if seq == 2 {
				close(flight2Entered)
			}
			ttft := 500
			act := "10.000000"
			if seq >= 2 {
				act = "25.000000"
			}
			return &DailyFinOpsBreakdown{
					Capability:         FinOpsCapabilityFull,
					CostFormula:        FinOpsCostFormulaStatsOrTotalXMultiplier,
					PoolRequests:       50,
					PoolActualCostDec:  act,
					PoolAccountCostDec: "7.000000",
					HasPoolActualCost:  true,
					HasPoolAccountCost: true,
				}, map[int64][]HourlyUsageRow{
					1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: act, AccountCostDec: "7.000000", HasActualCost: true, HasAccountCost: true}},
				}
		},
	}

	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC) }

	res1Ch := make(chan *PeriodReport, 1)
	err1Ch := make(chan error, 1)
	go func() {
		rep, err := svc.GetPeriodReport(context.Background(), PeriodPresetToday, "", "", "Asia/Shanghai", false)
		res1Ch <- rep
		err1Ch <- err
	}()
	<-flight1Entered

	// Bump periodCache gen via InvalidateCache() while flight 1 is still running.
	svc.InvalidateCache()

	res2Ch := make(chan *PeriodReport, 1)
	err2Ch := make(chan error, 1)
	go func() {
		rep, err := svc.GetPeriodReport(context.Background(), PeriodPresetToday, "", "", "Asia/Shanghai", false)
		res2Ch <- rep
		err2Ch <- err
	}()

	// Flight 2 MUST NOT wait on flight 1's singleflight key because gen changed!
	select {
	case <-flight2Entered:
	case <-time.After(2 * time.Second):
		close(flight1Release)
		t.Fatalf("post-invalidation GetPeriodReport coalesced onto stale gen singleflight instead of isolating by gen prefix")
	}

	if err := <-err2Ch; err != nil {
		close(flight1Release)
		t.Fatalf("flight 2 failed: %v", err)
	}
	rep2 := <-res2Ch
	if *rep2.PoolSummary.ActualCost != 25_000_000 {
		close(flight1Release)
		t.Fatalf("flight 2 expected fresh $25.00, got %v", rep2.PoolSummary.ActualCost)
	}

	// Release stale flight 1: it completes without poisoning periodCache (SetIfGen rejects old gen).
	close(flight1Release)
	if err := <-err1Ch; err != nil {
		t.Fatalf("flight 1 failed: %v", err)
	}
	<-res1Ch

	if gotCalls := callSeq.Load(); gotCalls != 2 {
		t.Fatalf("expected 2 isolated flights across gen bump, got %d", gotCalls)
	}
	// Subsequent cached read MUST return flight 2's $25.00, NOT stale flight 1's $10.00!
	repCached, err := svc.GetPeriodReport(context.Background(), PeriodPresetToday, "", "", "Asia/Shanghai", false)
	if err != nil {
		t.Fatal(err)
	}
	if !repCached.CacheHit || *repCached.PoolSummary.ActualCost != 25_000_000 {
		t.Fatalf("expected cached post-invalidation $25.00, got hit=%v act=%v", repCached.CacheHit, repCached.PoolSummary.ActualCost)
	}
}

type genTestPeriodRepo struct {
	*mockFeatureRepo
	onCall func(ctx context.Context) (*DailyFinOpsBreakdown, map[int64][]HourlyUsageRow)
}

func (r *genTestPeriodRepo) QueryDailyUsageAndFinOpsConsistent(
	ctx context.Context,
	accountIDs []int64,
	dayStart, dayEnd time.Time,
) (map[int64][]HourlyUsageRow, *DailyFinOpsBreakdown, error) {
	bd, h := r.onCall(ctx)
	return h, bd, nil
}

func TestPeriodRefresh_CostFormulaUpgradeInvalidatesLevel1Snapshot(t *testing.T) {
	// P2-3: Multi-day refresh=true MUST recompute finalized snapshots whose CostFormula lags behind
	// the repo's current formula (e.g. Level-1 total_x_multiplier -> Level-0 account_stats_or_total_x_multiplier),
	// while reusing finalized snapshots already at Level-0.
	tmpDir := t.TempDir()
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(tmpDir, "account-quality.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	aqCfg := cfgStore.Get()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	nowUTC := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "a1", Platform: "anthropic", Status: "active", Schedulable: true, Priority: 1},
	}

	seedFinalizedDay := func(dateStr, formula string) {
		dayLocal, _ := time.ParseInLocation("2006-01-02", dateStr, loc)
		ttft := 500
		dr := BuildDailyReport(DailyBuildInput{
			Date:                 dateStr,
			Timezone:             "Asia/Shanghai",
			DayStart:             dayLocal.UTC(),
			DayEnd:               dayLocal.AddDate(0, 0, 1).UTC(),
			Now:                  nowUTC,
			OpsMonitoringEnabled: true,
			Config:               aqCfg,
			Accounts:             accounts,
			HourlyUsage: map[int64][]HourlyUsageRow{
				1: {{AccountID: 1, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &ttft, TTFTP50Ms: &ttft, TTFTP95Ms: &ttft, ActualCostDec: "10.000000", AccountCostDec: "9.000000", HasActualCost: true, HasAccountCost: true}},
			},
			FinOpsBreakdown: &DailyFinOpsBreakdown{
				Capability:         FinOpsCapabilityFull,
				CostFormula:        formula,
				PoolRequests:       50,
				PoolActualCostDec:  "10.000000",
				PoolAccountCostDec: "9.000000",
				HasPoolActualCost:  true,
				HasPoolAccountCost: true,
				Groups:             []DailyFinOpsGroupRow{{GroupID: 0, GroupName: "未归属分组", Status: "unassigned", IsUnassigned: true, Requests: 50, ActualCostDec: "10.000000", AccountCostDec: "9.000000", HasActualCost: true, HasAccountCost: true}},
				Models:             []DailyFinOpsModelRow{{Model: "claude-sonnet-4-5", Requests: 50, ActualCostDec: "10.000000", AccountCostDec: "9.000000", HasActualCost: true, HasAccountCost: true}},
			},
		})
		if err := store.SaveDailyReport(dr, 90); err != nil {
			t.Fatal(err)
		}
	}

	// Day 1 is Level-1 (total_x_multiplier); Day 2 is already Level-0 (account_stats_or_total_x_multiplier).
	seedFinalizedDay("2026-12-26", FinOpsCostFormulaTotalXMultiplier)
	seedFinalizedDay("2026-12-27", FinOpsCostFormulaStatsOrTotalXMultiplier)

	repo := &formulaAwareDailyFinOpsRepo{
		mockFeatureRepo: &mockFeatureRepo{
			opsEnabled: true,
			accounts:   accounts,
		},
		cap:     FinOpsCapabilityFull,
		formula: FinOpsCostFormulaStatsOrTotalXMultiplier,
	}
	svc := NewService(repo, store, cfgStore, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.nowFunc = func() time.Time { return nowUTC }

	curHash := ComputeDailyPolicyHash(aqCfg)
	// Direct verification of loadMatchingDailyCache with checkRepoCapability=true.
	if _, ok := svc.loadMatchingDailyCache("2026-12-26", "Asia/Shanghai", curHash, 0, nowUTC, true); ok {
		t.Fatalf("expected Level-1 snapshot to miss when checkRepoCapability=true against Level-0 repo")
	}
	if _, ok := svc.loadMatchingDailyCache("2026-12-27", "Asia/Shanghai", curHash, 0, nowUTC, true); !ok {
		t.Fatalf("expected Level-0 snapshot to hit when checkRepoCapability=true against Level-0 repo")
	}

	// Multi-day refresh=true MUST recompute 2026-12-26 (upgrading to $20) while reusing 2026-12-27 ($10) from disk!
	pr, err := svc.GetPeriodReport(context.Background(), PeriodPresetCustom, "2026-12-26", "2026-12-27", "Asia/Shanghai", true)
	if err != nil {
		t.Fatalf("GetPeriodReport refresh=true failed: %v", err)
	}
	if repo.dayCalls["2026-12-26"] != 1 || repo.dayCalls["2026-12-27"] != 0 {
		t.Fatalf("expected 1 DB call for stale Level-1 day 2026-12-26 and 0 for current Level-0 day 2026-12-27, got %+v", repo.dayCalls)
	}
	if *pr.PoolSummary.ActualCost != 30_000_000 { // upgraded $20 + reused $10 = $30
		t.Fatalf("expected combined pool actual_cost=$30.00, got %v", pr.PoolSummary.ActualCost)
	}
	// Upgraded disk snapshot for 2026-12-26 must now carry Level-0 formula!
	upgraded, found, loadErr := store.LoadDailyReport("2026-12-26", "Asia/Shanghai")
	if loadErr != nil || !found || upgraded.FinOps.CostFormula != FinOpsCostFormulaStatsOrTotalXMultiplier {
		t.Fatalf("expected disk snapshot 2026-12-26 upgraded to Level-0 formula, got found=%v err=%v formula=%q", found, loadErr, upgraded.FinOps.CostFormula)
	}
}
